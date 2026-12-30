package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/bonztm/agent-context-manager/internal/privacy"
	"github.com/bonztm/agent-context-manager/internal/store"
)

const (
	scrubBatchRows    = 500
	scrubBatchBytes   = 8 << 20
	scrubBatchRetries = 3
	progressInterval  = 5 * time.Second
	activeWindow      = 5 * time.Minute
	hookBusyWait      = 5 * time.Second // the store's busy timeout
	vacuumCopies      = 2
)

func newScrubCmd(a *app) *cobra.Command {
	var apply, allowActive bool
	var backup string
	cmd := &cobra.Command{
		Use:     "scrub",
		GroupID: groupDiagnostics,
		Short:   "Find and remove secrets that are already stored",
		Long: "Scans stored messages, summaries, titles, search indexes and offloaded files\n" +
			"with the project's current redaction rules. The default is a dry run. The output\n" +
			"holds only counts per table and class, never a value.\n\n" +
			"WARNING: --apply cannot be undone. Stop your agents first: the final VACUUM\n" +
			"locks the database, and a hook waits only 5 seconds before it loses its message.\n" +
			"--apply refuses to run after a capture in the last 5 minutes, unless you pass\n" +
			"--allow-active. All other steps take short locks. VACUUM needs free disk space\n" +
			"of about twice the database size.\n\n" +
			"--apply rewrites matches in place, keeps message ids, cleans the search\n" +
			"indexes, and rewrites the database file so that old bytes are gone from it.\n" +
			"An interrupted run continues where it stopped.\n\n" +
			"No backup is made, because a backup would keep the secrets. Use --backup to make\n" +
			"one anyway, and delete it when you have checked the result.\n" +
			"Rotate every credential that was stored; a scrub does not make it safe again.",
		Example: "  acm scrub\n  acm scrub --apply\n  acm scrub --apply --backup /secure/before-scrub.db",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if backup != "" && !apply {
				return errors.New("scrub: --backup requires --apply")
			}
			s := &scrubber{app: a, policy: a.policy, apply: apply, allowActive: allowActive, out: cmd.OutOrStdout()}
			return runScrub(cmd, s, backup)
		},
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "rewrite stored data (default: dry run)")
	cmd.Flags().BoolVar(&allowActive, "allow-active", false, "with --apply: run although an agent captured a message recently")
	cmd.Flags().StringVar(&backup, "backup", "", "with --apply: first write a database copy, which still holds the secrets, to this path")
	return cmd
}

// scrubber runs one scrub over an open store.
type scrubber struct {
	app    *app
	store  *store.SQLite
	policy *privacy.Policy
	apply  bool
	// allowActive skips the check for a recent capture.
	allowActive  bool
	out          io.Writer
	lastProgress time.Time
}

func runScrub(cmd *cobra.Command, s *scrubber, backup string) error {
	a := s.app
	if !a.policy.RedactionEnabled() {
		return fmt.Errorf("scrub: %s sets redact = false, so there are no rules to apply", privacy.FileName)
	}
	ctx := cmd.Context()
	sq, db, err := a.newStore(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	s.store = sq
	if s.apply {
		if pErr := s.preflight(ctx); pErr != nil {
			return fmt.Errorf("scrub: nothing changed: %w", pErr)
		}
	}
	if backup != "" {
		if bErr := backupDatabase(ctx, db, backup); bErr != nil {
			return bErr
		}
		fmt.Fprintf(cmd.OutOrStdout(), "backup=%s (WARNING: it still holds the secrets; offloaded files are not in it)\n", backup)
	}
	if err := s.run(ctx); err != nil {
		if s.apply {
			return fmt.Errorf("scrub: incomplete, run it again to continue: %w", err)
		}
		return fmt.Errorf("scrub: %w", err)
	}
	return nil
}

func (s *scrubber) run(ctx context.Context) error {
	if s.apply {
		if err := s.store.PrepareScrub(ctx); err != nil {
			return err
		}
	}
	matched, err := s.scrubTables(ctx)
	if err != nil {
		return err
	}
	files, err := s.scrubFiles(ctx)
	if err != nil {
		return err
	}
	s.report("offloaded files", files)
	matched += files.matched
	if s.apply {
		if err := s.finalize(ctx); err != nil {
			return err
		}
	}
	return s.summarize(matched)
}

// finalize always runs with --apply, even without a match: an earlier
// interrupted run or a prune can have left old text in free pages. The cursor
// goes last, so a refusal here does not cost another scan.
func (s *scrubber) finalize(ctx context.Context) error {
	s.app.logger.Info("scrub: cleaning search indexes")
	if err := s.store.PurgeSearchIndexes(ctx); err != nil {
		return err
	}
	if err := s.preflight(ctx); err != nil {
		return err
	}
	s.app.logger.Warn("scrub: VACUUM locks the database now; a hook waits at most 5s and then loses its message")
	start := time.Now()
	if err := s.store.EraseFreedBytes(ctx); err != nil {
		return err
	}
	reportVacuumLock(s.out, time.Since(start))
	return s.store.ClearScrubCursor(ctx)
}

func reportVacuumLock(out io.Writer, locked time.Duration) {
	fmt.Fprintf(out, "database locked for %s by the final VACUUM\n", locked.Round(time.Millisecond))
	if locked >= hookBusyWait {
		fmt.Fprintf(out, "WARNING: hooks wait only %s, so a message captured in that time can be missing.\n", hookBusyWait)
	}
}

// preflight refuses --apply while an agent is active or the disk is too full.
func (s *scrubber) preflight(ctx context.Context) error {
	return s.app.checkVacuum(ctx, s.store, s.allowActive)
}

// checkVacuum refuses a VACUUM while an agent is active or the disk is too full.
func (a *app) checkVacuum(ctx context.Context, sq *store.SQLite, allowActive bool) error {
	if !allowActive {
		last, err := sq.LastActivity(ctx)
		if err != nil {
			return err
		}
		if age := a.clock.Now().Sub(last); age < activeWindow {
			return fmt.Errorf("an agent captured a message %s ago; stop your agents and wait %s, or pass --allow-active and accept that a hook can lose its message during VACUUM",
				age.Round(time.Second), activeWindow)
		}
	}
	live, err := sq.LiveBytes(ctx)
	if err != nil {
		return err
	}
	free, known, err := freeDiskBytes(filepath.Dir(a.cfg.DBPath))
	if err != nil {
		return fmt.Errorf("check free disk space: %w", err)
	}
	if !known {
		a.logger.Warn("free disk space cannot be checked on this platform", "needed_bytes", vacuumCopies*live)
		return nil
	}
	return checkDiskSpace(live, free)
}

// checkDiskSpace needs room for the temporary copy and for the WAL
// (https://www.sqlite.org/lang_vacuum.html).
func checkDiskSpace(live int64, free uint64) error {
	if needed := uint64(max(live, 0)) * vacuumCopies; free < needed {
		return fmt.Errorf("VACUUM needs about %d MiB of free disk space, and %d MiB is free", needed>>20, free>>20)
	}
	return nil
}

func (s *scrubber) summarize(matched int) error {
	fmt.Fprintf(s.out, "mode=%s matched=%d\n", pruneMode(s.apply), matched)
	if !s.apply && matched > 0 {
		fmt.Fprintln(s.out, "Run 'acm scrub --apply' to rewrite these. No backup is made unless you pass --backup, because a backup keeps the secrets.")
	}
	if matched > 0 {
		fmt.Fprintln(s.out, "Rotate the affected credentials.")
	}
	directory := filepath.Join(filepath.Dir(s.app.cfg.DBPath), "backups")
	backups, err := filepath.Glob(filepath.Join(directory, "*"))
	if err != nil {
		return fmt.Errorf("list backups: %w", err)
	}
	if len(backups) > 0 {
		fmt.Fprintf(s.out, "WARNING: %d earlier backup(s) in %s were not changed and can still hold old secrets. Delete them when you no longer need them.\n", len(backups), directory)
	}
	return nil
}

// scrubTally counts one table or the offloaded files.
type scrubTally struct {
	scanned, matched int
	classes          privacy.Counts
}

func (t *scrubTally) add(counts privacy.Counts) {
	if t.classes == nil {
		t.classes = privacy.Counts{}
	}
	for class, count := range counts {
		t.classes[class] += count
	}
}

func (s *scrubber) report(name string, tally scrubTally) {
	fmt.Fprintf(s.out, "%s: scanned=%d matched=%d", name, tally.scanned, tally.matched)
	for _, class := range slices.Sorted(maps.Keys(tally.classes)) {
		fmt.Fprintf(s.out, " %s=%d", class, tally.classes[class])
	}
	fmt.Fprintln(s.out)
}

func (s *scrubber) scrubTables(ctx context.Context) (matched int, err error) {
	targets := store.ScrubTargets()
	first, cursor, err := s.resumePoint(ctx, targets)
	if err != nil {
		return 0, err
	}
	for index, target := range targets[first:] {
		after := int64(0)
		if index == 0 {
			after = cursor.RowID
		}
		s.app.logger.Info("scrub: scanning", "table", target.Table)
		tally, err := s.scrubTable(ctx, target, after)
		if err != nil {
			return matched, err
		}
		s.report(target.Table, tally)
		matched += tally.matched
	}
	return matched, nil
}

// resumePoint returns the first target to scan. A dry run always scans all.
func (s *scrubber) resumePoint(ctx context.Context, targets []store.ScrubTarget) (int, store.ScrubCursor, error) {
	if !s.apply {
		return 0, store.ScrubCursor{}, nil
	}
	cursor, ok, err := s.store.LoadScrubCursor(ctx, s.policy.Fingerprint())
	if err != nil || !ok {
		return 0, store.ScrubCursor{}, err
	}
	index := slices.IndexFunc(targets, func(target store.ScrubTarget) bool { return target.Table == cursor.Table })
	fmt.Fprintf(s.out, "continuing an interrupted scrub at %s; counts cover only the remaining rows\n", cursor.Table)
	return max(index, 0), cursor, nil
}

func (s *scrubber) scrubTable(ctx context.Context, target store.ScrubTarget, after int64) (scrubTally, error) {
	var tally scrubTally
	total, err := s.store.LastRowID(ctx, target)
	if err != nil {
		return tally, err
	}
	for {
		last, done, err := s.scrubBatch(ctx, target, after, &tally)
		if err != nil || done {
			return tally, err
		}
		after = last
		s.progress(target.Table, last, total, tally)
	}
}

// progress logs counts to stderr, at most once per interval.
func (s *scrubber) progress(table string, row, total int64, tally scrubTally) {
	now := time.Now()
	if now.Sub(s.lastProgress) < progressInterval {
		return
	}
	s.lastProgress = now
	s.app.logger.Info("scrub: progress", "table", table, "row", row, "last_row", total, "matched", tally.matched)
}

// scrubBatch processes one batch. It reads and inspects without a lock, and
// retries when a concurrent writer changed a row in between.
func (s *scrubber) scrubBatch(ctx context.Context, target store.ScrubTarget, after int64, tally *scrubTally) (last int64, done bool, err error) {
	for range scrubBatchRetries {
		var rows []store.ScrubRow
		rows, err = s.store.ScrubBatch(ctx, target, after, scrubBatchRows, scrubBatchBytes)
		if err != nil || len(rows) == 0 {
			return after, true, err
		}
		changes, counts := s.inspect(target, rows)
		final := rows[len(rows)-1]
		if s.apply {
			err = s.store.ApplyScrubBatch(ctx, target, changes, store.ScrubCursor{
				Fingerprint: s.policy.Fingerprint(), Table: target.Table, RowID: final.RowID, Key: final.Key,
			})
		}
		if errors.Is(err, store.ErrScrubConflict) {
			continue
		}
		if err != nil {
			return after, true, err
		}
		tally.scanned += len(rows)
		tally.matched += len(changes)
		tally.add(counts)
		return final.RowID, false, nil
	}
	return after, true, err
}

func (s *scrubber) inspect(target store.ScrubTarget, rows []store.ScrubRow) ([]store.ScrubChange, privacy.Counts) {
	var changes []store.ScrubChange
	var tally scrubTally
	for _, row := range rows {
		after := make([]string, len(row.Values))
		for index, value := range row.Values {
			redacted, counts := s.redactColumn(target.Columns[index], row.Key, value)
			after[index] = redacted
			tally.add(counts)
		}
		if !slices.Equal(after, row.Values) {
			changes = append(changes, store.ScrubChange{Before: row, After: after})
		}
	}
	return changes, tally.classes
}

func (s *scrubber) redactColumn(column, key, value string) (string, privacy.Counts) {
	switch column {
	case "external_id":
		return s.policy.RedactIdentifier(value)
	case "session_id":
		redacted, counts := s.policy.RedactIdentifier(value)
		if redacted != value {
			// Session ids are unique per agent, and capture may already have
			// stored this session under the shorter redacted id.
			redacted += "-" + key
		}
		return redacted, counts
	default:
		return s.policy.RedactText(value)
	}
}
