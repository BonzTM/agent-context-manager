package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/store"
)

const defaultPruneLimit = 1_000

// Prune plan statuses.
const (
	pruneEligible   = "eligible"
	prunePinned     = "pinned"
	pruneInUse      = "in-use"
	pruneUnexpanded = "unexpanded"
)

type pruneOptions struct {
	olderThan       time.Duration
	apply           bool
	requireExpanded bool
	force           bool
	backup          string
	limit           int
}

func newPruneCmd(a *app) *cobra.Command {
	options := pruneOptions{}
	cmd := &cobra.Command{
		Use:     "prune",
		GroupID: groupCompaction,
		Short:   "Preview or delete old conversations with backup-first safeguards",
		Long: "Selects conversations with no activity within --older-than. Activity is a new\n" +
			"message or an 'acm expand' of one of its summaries. Pinned conversations are\n" +
			"never selected. Without --apply nothing is deleted.\n\n" +
			"WARNING: --apply permanently removes the verbatim messages, summaries, search\n" +
			"entries and offloaded files of every eligible conversation from this database.\n" +
			"Afterwards only the verified backup holds them.",
		Example: `  acm prune
  acm prune --older-than 2160h --apply
  acm prune --require-expanded`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if options.olderThan <= 0 || options.limit <= 0 || options.limit > defaultPruneLimit {
				return usagef("prune: --older-than must be positive and --max-conversations must be 1..1000")
			}
			return runPrune(cmd, a, options)
		},
	}
	cmd.Flags().DurationVar(&options.olderThan, "older-than", 30*24*time.Hour, "select conversations inactive for this duration")
	cmd.Flags().BoolVar(&options.apply, "apply", false, "create a verified backup and delete eligible conversations")
	cmd.Flags().BoolVar(&options.requireExpanded, "require-expanded", false, "keep also every conversation that has a never-expanded summary")
	cmd.Flags().BoolVar(&options.force, "force", false, "ignore expansion state; pins still win")
	cmd.Flags().StringVar(&options.backup, "backup", "", "pre-delete backup path (default: project backups directory)")
	cmd.Flags().IntVar(&options.limit, "max-conversations", defaultPruneLimit, "maximum conversations considered")
	return cmd
}

func runPrune(cmd *cobra.Command, a *app, options pruneOptions) error {
	ctx := cmd.Context()
	sq, db, err := a.newStore(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	before := a.clock.Now().Add(-options.olderThan)
	candidates, err := sq.ListPruneCandidates(ctx, before, options.limit)
	if err != nil {
		return err
	}
	eligible := printPrunePlan(cmd, candidates, options, before)
	if len(eligible) > 0 {
		printPruneLoss(cmd, eligible, options.apply)
	}
	if !options.apply || len(eligible) == 0 {
		fmt.Fprintf(cmd.OutOrStdout(), "mode=%s eligible=%d considered=%d\n", pruneMode(options.apply), len(eligible), len(candidates))
		return nil
	}
	return applyPrune(cmd, a, sq, db, eligible, options, before)
}

func applyPrune(cmd *cobra.Command, a *app, sq *store.SQLite, db *store.DB, eligible []core.PruneCandidate, options pruneOptions, before time.Time) error {
	ctx, backupPath := cmd.Context(), options.backup
	if backupPath == "" {
		stamp := a.clock.Now().UTC().Format("20060102-150405.000000000")
		backupPath = filepath.Join(filepath.Dir(a.cfg.DBPath), "backups", "pre-prune-"+stamp+".db")
	}
	if err := backupDatabase(ctx, db, backupPath); err != nil {
		return err
	}
	ids := make([]string, len(eligible))
	for i, candidate := range eligible {
		ids[i] = candidate.Conversation.ID
	}
	result, err := sq.DeleteConversations(ctx, ids, store.PruneGuard{InactiveBefore: before, IgnoreExpansions: options.force})
	if err != nil {
		return err
	}
	if err := removeOffloads(result.OffloadPaths); err != nil {
		return fmt.Errorf("prune: database committed but offload cleanup failed; restore %s if rollback is required: %w", backupPath, err)
	}
	if skipped := len(ids) - result.Deleted; skipped > 0 {
		fmt.Fprintf(cmd.OutOrStdout(), "kept %d conversations that were used or pinned during the run\n", skipped)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "backup=%s deleted=%d offloads=%d mode=apply\n", backupPath, result.Deleted, len(result.OffloadPaths))
	return nil
}

func printPrunePlan(cmd *cobra.Command, candidates []core.PruneCandidate, options pruneOptions, before time.Time) []core.PruneCandidate {
	var eligible []core.PruneCandidate
	for _, candidate := range candidates {
		status := pruneStatus(candidate, options, before)
		if status == pruneEligible {
			eligible = append(eligible, candidate)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s updated=%s messages=%d summaries=%d unexpanded=%d status=%s\n",
			candidate.Conversation.ID, candidate.Conversation.UpdatedAt.UTC().Format(time.RFC3339),
			candidate.MessageCount, candidate.SummaryCount, candidate.UnexpandedSummary, status)
	}
	return eligible
}

// pruneStatus decides whether an inactive conversation may be deleted. An
// expansion is evidence that somebody still uses the history, so a recent one
// keeps the conversation. The absence of an expansion says nothing.
func pruneStatus(candidate core.PruneCandidate, options pruneOptions, before time.Time) string {
	switch {
	case candidate.Pinned:
		return prunePinned
	case options.force:
		return pruneEligible
	case !candidate.LastExpanded.Before(before):
		return pruneInUse
	case options.requireExpanded && candidate.UnexpandedSummary > 0:
		return pruneUnexpanded
	default:
		return pruneEligible
	}
}

func printPruneLoss(cmd *cobra.Command, eligible []core.PruneCandidate, apply bool) {
	messages, summaries := 0, 0
	for _, candidate := range eligible {
		messages += candidate.MessageCount
		summaries += candidate.SummaryCount
	}
	verb := "--apply would permanently remove"
	if apply {
		verb = "permanently removing"
	}
	fmt.Fprintf(cmd.OutOrStdout(), "WARNING: %s %d conversations: %d verbatim messages, %d summaries, and their search entries and offloaded files.\n"+
		"acm grep, expand, describe and recall cannot find them afterwards; only the pre-prune backup keeps them.\n",
		verb, len(eligible), messages, summaries)
}

func removeOffloads(paths []string) error {
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove %s: %w", path, err)
		}
	}
	return nil
}

func pruneMode(apply bool) string {
	if apply {
		return "apply"
	}
	return "dry-run"
}
