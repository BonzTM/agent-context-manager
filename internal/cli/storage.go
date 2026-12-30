package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/bonztm/agent-context-manager/internal/store"
)

const (
	upgradeStepRows  = 250
	upgradeStepBytes = 512 << 10
	hookStepRows     = 100
	hookStepBytes    = 512 << 10
	// The pause after a step lets waiting hooks take the lock: SQLite polls a busy
	// database at intervals of up to 100 ms. It is as long as the step, within bounds.
	minUpgradePause = 20 * time.Millisecond
	maxUpgradePause = 200 * time.Millisecond
	// reclaimHint is the unused space from which doctor suggests --reclaim.
	reclaimHint = 64 << 20
)

func newStorageCmd(a *app) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "storage",
		GroupID: groupDiagnostics,
		Short:   "Upgrade how the database stores and indexes messages",
		Args:    cobra.NoArgs,
		RunE:    func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newStorageUpgradeCmd(a))
	return cmd
}

func newStorageUpgradeCmd(a *app) *cobra.Command {
	u := &storageUpgrade{app: a}
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Store message text once and make search faster",
		Long: "Databases from acm 1.4 and earlier hold the text of each message three times:\n" +
			"in the message, in the search index and in the stored hook payload. This command\n" +
			"builds smaller indexes, removes the old one, and drops the repeated text from\n" +
			"the payloads. No message, id or summary changes.\n\n" +
			"It is safe while agents work: each step holds the write lock for a fraction of a\n" +
			"second, and hooks run in between. You can stop it at any time and run it again;\n" +
			"it continues where it stopped. The end-of-turn hook also does one small step.\n\n" +
			"WARNING: after the upgrade, acm 1.4 and earlier can no longer capture into this\n" +
			"database. Update every installed copy of acm first.\n\n" +
			"The file keeps its size, and acm reuses the freed space. --reclaim returns that\n" +
			"space to the disk with VACUUM.\n\n" +
			"WARNING: VACUUM locks the database, and a hook waits only 5 seconds before it\n" +
			"loses its message. Stop your agents first. --reclaim refuses to run after a\n" +
			"capture in the last 5 minutes, unless you pass --allow-active. It needs free\n" +
			"disk space of about twice the final size.",
		Example: "  acm storage upgrade\n  acm storage upgrade --reclaim",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			u.out = cmd.OutOrStdout()
			return u.run(cmd.Context())
		},
	}
	cmd.Flags().BoolVar(&u.reclaim, "reclaim", false, "afterwards return unused space to the disk (locks the database)")
	cmd.Flags().BoolVar(&u.allowActive, "allow-active", false, "with --reclaim: run although an agent captured a message recently")
	return cmd
}

// storageUpgrade runs one 'acm storage upgrade'.
type storageUpgrade struct {
	app                  *app
	store                *store.SQLite
	out                  io.Writer
	reclaim, allowActive bool
	longest              time.Duration
	lastProgress         time.Time
}

func (u *storageUpgrade) run(ctx context.Context) error {
	sq, db, err := u.app.newStore(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	u.store = sq
	start := time.Now()
	u.lastProgress = start
	if err = u.upgrade(ctx); err != nil {
		return fmt.Errorf("storage: upgrade incomplete, run it again to continue: %w", err)
	}
	status, err := sq.StorageStatus(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(u.out, "storage upgrade complete: messages=%d duration=%s longest_lock=%s\n",
		status.Messages, time.Since(start).Round(time.Millisecond), u.longest.Round(time.Millisecond))
	if u.reclaim {
		return u.reclaimSpace(ctx, status)
	}
	fmt.Fprintf(u.out, "file=%d MiB unused=%d MiB\n", status.FileBytes>>20, status.FreeBytes>>20)
	if status.FreeBytes >= reclaimHint {
		fmt.Fprintln(u.out, "To return the unused space to the disk, stop your agents and run 'acm storage upgrade --reclaim'.")
	}
	return nil
}

// upgrade ends because every step moves a stored position or removes rows.
func (u *storageUpgrade) upgrade(ctx context.Context) error {
	limits := store.StepLimits{Rows: upgradeStepRows, Bytes: upgradeStepBytes}
	for {
		step, err := u.store.UpgradeStorageStep(ctx, limits)
		if err != nil {
			return err
		}
		if step.Phase == store.PhaseDone {
			return nil
		}
		u.longest = max(u.longest, step.Locked)
		if err := u.progress(ctx, step.Phase); err != nil {
			return err
		}
		if err := pause(ctx, min(max(step.Locked, minUpgradePause), maxUpgradePause)); err != nil {
			return err
		}
	}
}

// progress logs counts to stderr, at most once per interval.
func (u *storageUpgrade) progress(ctx context.Context, phase store.UpgradePhase) error {
	if time.Since(u.lastProgress) < progressInterval {
		return nil
	}
	u.lastProgress = time.Now()
	status, err := u.store.StorageStatus(ctx)
	if err != nil {
		return err
	}
	u.app.logger.Info("storage upgrade: progress", "phase", phase,
		"indexed", status.Indexed, "messages", status.Messages, "payloads_left", status.RawLeft)
	return nil
}

func (u *storageUpgrade) reclaimSpace(ctx context.Context, before store.StorageStatus) error {
	if err := u.app.checkVacuum(ctx, u.store, u.allowActive); err != nil {
		return fmt.Errorf("storage: the upgrade is complete, but no space was reclaimed: %w", err)
	}
	u.app.logger.Warn("storage: VACUUM locks the database now; a hook waits at most 5s and then loses its message")
	start := time.Now()
	if err := u.store.Reclaim(ctx); err != nil {
		return fmt.Errorf("storage: the upgrade is complete, but no space was reclaimed: %w", err)
	}
	reportVacuumLock(u.out, time.Since(start))
	after, err := u.store.StorageStatus(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(u.out, "file=%d MiB, before=%d MiB\n", after.FileBytes>>20, before.FileBytes>>20)
	return nil
}

func pause(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// advanceStorageUpgrade does one small upgrade step after a captured turn, so that
// a small database upgrades itself. It never waits for the lock, and a failure
// never affects the hook.
func (a *app) advanceStorageUpgrade(ctx context.Context, sq *store.SQLite) {
	if _, _, err := sq.TryUpgradeStorageStep(ctx, store.StepLimits{Rows: hookStepRows, Bytes: hookStepBytes}); err != nil {
		a.logger.Warn("storage upgrade step failed", "error", err)
	}
}

func printStorageStatus(out io.Writer, status store.StorageStatus) {
	if status.Done() {
		fmt.Fprintf(out, "storage:        upgraded, unused=%d MiB\n", status.FreeBytes>>20)
		return
	}
	fmt.Fprintf(out, "storage:        upgrade open: indexed %d/%d messages, %d payloads left; run 'acm storage upgrade'\n",
		status.Indexed, status.Messages, status.RawLeft)
}
