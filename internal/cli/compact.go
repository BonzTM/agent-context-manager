package cli

import (
	"cmp"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/engine"
)

func newCompactCmd(a *app) *cobra.Command {
	cfg := engine.DefaultConfig()
	options := compactOptions{}
	cmd := &cobra.Command{
		Use:     "compact [conversation-id...]",
		GroupID: groupCompaction,
		Short:   "Compact conversations into the summary DAG under the token budget",
		Long: "Runs the compaction loop: folds the oldest spans (outside the protected fresh\n" +
			"tail) into leaf and condensed summaries until the active window is under the\n" +
			"soft token threshold. The verbatim originals are preserved and remain\n" +
			"recoverable with 'acm expand'. With no arguments, every conversation is\n" +
			"compacted; otherwise only the given conversation ids.\n\n" +
			"Summarizers:\n" +
			"  deterministic  (default) verbatim extracts, offline, no model call\n" +
			"  claude|codex   reuse the host agent's own model in headless mode; an error\n" +
			"                 falls back to deterministic and is reported with a count\n\n" +
			"A summary that exists is never rebuilt by a normal run. With --upgrade, no\n" +
			"compaction happens; instead existing summaries are regenerated in place from\n" +
			"their original messages, newest first. Ids and links stay valid, a failed call\n" +
			"leaves the summary as it was, and a model summary is never replaced by a\n" +
			"deterministic one. Repeat the command to continue where it stopped.\n\n" +
			"The budget defaults target a ~200K-token model window; tune with the flags\n" +
			"below. For real compression the leaf chunk size should exceed the summary\n" +
			"target so many input tokens fold into a smaller summary.",
		Example: `  acm compact
  acm compact conv_1a2b3c --summarizer claude
  acm compact --upgrade --summarizer claude --max-upgrades 20
  acm compact --model-context-tokens 1000000 --soft-fraction 0.5`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if vErr := cfg.Validate(); vErr != nil {
				return usageError{vErr}
			}
			return runCompact(cmd, a, cfg, options, args)
		},
	}
	bindEngineFlags(cmd, &cfg)
	cmd.Flags().StringVar(&options.summarizer, "summarizer", core.SummarizerDeterministic, "summarizer: deterministic|claude|codex")
	cmd.Flags().BoolVar(&options.upgrade, "upgrade", false, "regenerate existing lower-quality summaries in place instead of compacting")
	cmd.Flags().IntVar(&options.maxUpgrades, "max-upgrades", 0, "summaries tried by one --upgrade run, at most 10000 (default 50 with a model, 5000 without)")
	return cmd
}

func bindEngineFlags(cmd *cobra.Command, cfg *engine.Config) {
	flags := cmd.Flags()
	flags.IntVar(&cfg.ModelContextTokens, "model-context-tokens", cfg.ModelContextTokens, "the host model's context window in tokens")
	flags.Float64Var(&cfg.SoftFraction, "soft-fraction", cfg.SoftFraction, "compact when the window exceeds this fraction of the model window")
	flags.Float64Var(&cfg.HardFraction, "hard-fraction", cfg.HardFraction, "warn when a finished pass is still above this fraction of the model window")
	flags.IntVar(&cfg.FreshTailMessages, "fresh-tail", cfg.FreshTailMessages, "most recent messages always kept raw")
	flags.IntVar(&cfg.FreshTailTokens, "fresh-tail-tokens", cfg.FreshTailTokens, "minimum recent conversational tokens kept raw")
	flags.IntVar(&cfg.LeafChunkTokens, "leaf-chunk-tokens", cfg.LeafChunkTokens, "max source tokens folded into one leaf summary")
	flags.IntVar(&cfg.LeafTargetTokens, "leaf-target-tokens", cfg.LeafTargetTokens, "target size of a leaf summary (keep well under leaf-chunk-tokens)")
	flags.IntVar(&cfg.CondensedTargetTokens, "condensed-target-tokens", cfg.CondensedTargetTokens, "target size of a condensed summary")
	flags.IntVar(&cfg.CondenseFanout, "condense-fanout", cfg.CondenseFanout, "same-depth summaries folded into one condensed node")
	flags.IntVar(&cfg.CondenseChunkTokens, "condense-chunk-tokens", cfg.CondenseChunkTokens, "maximum source tokens folded into one condensed node")
	flags.IntVar(&cfg.MaxDepth, "max-depth", cfg.MaxDepth, "maximum condensed-summary depth")
	flags.IntVar(&cfg.TruncateTokens, "truncate-tokens", cfg.TruncateTokens, "deterministic fallback summary size")
	flags.IntVar(&cfg.LargeFileThreshold, "large-file-threshold", cfg.LargeFileThreshold, "offload compacted messages above this token count (0 disables)")
	flags.IntVar(&cfg.MaxIterations, "max-iterations", cfg.MaxIterations, "maximum compaction operations per conversation")
}

const (
	defaultModelUpgrades         = 50
	defaultDeterministicUpgrades = 5_000
)

type compactOptions struct {
	summarizer  string
	upgrade     bool
	maxUpgrades int
}

func runCompact(cmd *cobra.Command, a *app, cfg engine.Config, options compactOptions, ids []string) error {
	if options.maxUpgrades < 0 || (options.maxUpgrades > 0 && !options.upgrade) {
		return usagef("compact: --max-upgrades must be positive and needs --upgrade")
	}
	summarizer, err := summarizerByName(options.summarizer)
	if err != nil {
		return err
	}
	comp, sq, db, err := a.newEngine(cmd.Context(), cfg, summarizer)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if options.upgrade {
		return upgradeSummaries(cmd, comp, summarizer.Provenance(), ids, options.upgradeLimit(summarizer.Provenance()))
	}
	if len(ids) == 0 {
		if ids, err = sq.ListConversationIDs(cmd.Context()); err != nil {
			return err
		}
	}
	if err := compactConversations(cmd, comp, summarizer.Provenance(), ids); err != nil {
		return err
	}
	if model, ok := summarizer.(interface{ Suspended() bool }); ok && model.Suspended() {
		fmt.Fprintf(cmd.OutOrStdout(), "warning: the %s summarizer failed several times in a row and was not called again; the other summaries are deterministic\n",
			summarizer.Provenance().Summarizer)
	}
	return nil
}

func (options compactOptions) upgradeLimit(provenance core.SummaryProvenance) int {
	switch {
	case options.maxUpgrades > 0:
		return options.maxUpgrades
	case provenance.Quality == core.QualityModel:
		return defaultModelUpgrades
	default:
		return defaultDeterministicUpgrades
	}
}

func compactConversations(cmd *cobra.Command, comp *engine.Compactor, provenance core.SummaryProvenance, ids []string) error {
	out := cmd.OutOrStdout()
	if len(ids) == 0 {
		fmt.Fprintln(out, "no conversations to compact")
		return nil
	}
	older := 0
	for _, id := range ids {
		res, err := comp.Compact(cmd.Context(), id)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%s: %d -> %d tokens (leaves +%d, condensed +%d)\n",
			id, res.BeforeTokens, res.AfterTokens, res.Leaves, res.Condensed)
		printFallbacks(cmd, provenance, res.Fallbacks)
		pending, err := comp.PendingUpgrades(cmd.Context(), id)
		if err != nil {
			return err
		}
		older += pending
	}
	if older > 0 && provenance.Quality == core.QualityModel {
		fmt.Fprintf(out, "note: %d existing summaries are not known to come from a model and were left as they are; to regenerate them run: acm compact --upgrade --summarizer %s\n",
			older, provenance.Summarizer)
	}
	return nil
}

func printFallbacks(cmd *cobra.Command, provenance core.SummaryProvenance, fallbacks engine.Fallbacks) {
	if fallbacks.FallbackCount > 0 {
		fmt.Fprintf(cmd.OutOrStdout(), "warning: %d results did not come from the %s summarizer as requested; first reason: %s\n",
			fallbacks.FallbackCount, provenance.Summarizer, fallbacks.FallbackReason)
	}
}

// upgradeSummaries spends one shared limit over the given conversations, or over
// the whole database when none is given.
func upgradeSummaries(cmd *cobra.Command, comp *engine.Compactor, provenance core.SummaryProvenance, ids []string, limit int) error {
	if len(ids) == 0 {
		ids = []string{""}
	}
	unknown, err := unknownSummaries(cmd, comp, provenance, ids)
	if err != nil {
		return err
	}
	defer func() { printUnknownSummaries(cmd, unknown) }()
	var total engine.UpgradeResult
	for _, id := range ids {
		if limit == total.Attempted || total.Stopped {
			pending, err := comp.PendingUpgrades(cmd.Context(), id)
			if err != nil {
				return err
			}
			total.Remaining += pending
			continue
		}
		res, err := comp.Upgrade(cmd.Context(), id, limit-total.Attempted)
		total.Merge(res)
		if err != nil {
			printUpgrade(cmd, provenance, total)
			return err
		}
	}
	printUpgrade(cmd, provenance, total)
	if total.Stopped {
		return fmt.Errorf("compact: stopped because the %s summarizer kept failing: %s", provenance.Summarizer, total.FallbackReason)
	}
	return nil
}

// unknownSummaries prepares an offline upgrade: it counts the summaries that only
// a model may replace. A model upgrade takes all of them.
func unknownSummaries(cmd *cobra.Command, comp *engine.Compactor, provenance core.SummaryProvenance, ids []string) (int, error) {
	if provenance.Quality == core.QualityModel {
		return 0, nil
	}
	total := 0
	for _, id := range ids {
		unknown, err := comp.ClassifyLegacy(cmd.Context(), id)
		if err != nil {
			return total, err
		}
		total += unknown
	}
	return total, nil
}

func printUnknownSummaries(cmd *cobra.Command, unknown int) {
	if unknown > 0 {
		fmt.Fprintf(cmd.OutOrStdout(), "skipped=%d: their origin is not recorded, so a model may have written them; to regenerate them run: acm compact --upgrade --summarizer claude|codex\n", unknown)
	}
}

func printUpgrade(cmd *cobra.Command, provenance core.SummaryProvenance, res engine.UpgradeResult) {
	fmt.Fprintf(cmd.OutOrStdout(), "summarizer=%s model=%s attempted=%d upgraded=%d unchanged=%d remaining=%d\n",
		provenance.Summarizer, cmp.Or(provenance.Model, "none"), res.Attempted, res.Upgraded, res.Unchanged, res.Remaining)
	printFallbacks(cmd, provenance, res.Fallbacks)
}
