package cli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/bonztm/agent-context-manager/internal/config"
	"github.com/bonztm/agent-context-manager/internal/store"
)

func newRehomeCmd(a *app) *cobra.Command {
	var apply, keepSource bool
	var mapRules []string
	cmd := &cobra.Command{
		Use:     "rehome",
		GroupID: groupDiagnostics,
		Short:   "Preview or move conversations into the database of their own project",
		Long: "Repairs databases that mix projects or were stranded in linked git worktrees.\n" +
			"Each conversation belongs to the project in which most of its messages were\n" +
			"recorded, according to the directory in the stored host events. A directory\n" +
			"that is gone, such as a deleted worktree, is matched by the repository around\n" +
			"it, by a known worktree layout, or by the remote in the Codex rollout, but\n" +
			"only when the evidence names one repository. --map settles the rest. Other\n" +
			"conversations stay where they are, except in a linked worktree's database,\n" +
			"which belongs to this project.\n\n" +
			"The default is a dry run that prints only counts, sizes, paths and reasons, and\n" +
			"lists the directories that stay unresolved. --apply\n" +
			"copies complete conversations, verifies the copies, and then removes them from\n" +
			"the source. It can be interrupted and repeated. A conversation that exists in\n" +
			"both databases is merged in the order of their event times. When one message has different\n" +
			"content in the two databases, the conversation stays and the command fails.\n\n" +
			"To repair another database, for example in a subdirectory, name it with --db.",
		Example: "  acm rehome\n  acm rehome --apply\n  acm --db ~/git/.acm/acm.db rehome --apply --keep-source\n" +
			"  acm rehome --map /old/app-worktrees=/src/app",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			mappings, err := parseProjectMappings(mapRules)
			if err != nil {
				return err
			}
			plan, err := planRehome(cmd.Context(), a.cfg, mappings)
			if err != nil {
				return err
			}
			return runRehome(cmd, plan, apply, keepSource)
		},
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "move the conversations (default is a dry run)")
	cmd.Flags().BoolVar(&keepSource, "keep-source", false, "with --apply, copy without removing anything from the source")
	cmd.Flags().StringArrayVar(&mapRules, "map", nil, "assign recorded directories under a path to a project: <old-path-prefix>=<project-root> (repeatable)")
	return cmd
}

func runRehome(cmd *cobra.Command, plan rehomePlan, apply, keepSource bool) error {
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	planned := printRehomePlan(out, plan)
	if !apply {
		_, err := fmt.Fprintf(out, "mode=dry-run movable=%d\n", planned)
		return err
	}
	left := 0
	emptied := make(map[string]bool)
	defer func() { printRehomeRemains(out, emptied) }()
	for _, move := range plan.moves {
		if move.root == "" {
			continue
		}
		result, mErr := applyRehomeMove(ctx, move, keepSource)
		if result.Removed > 0 {
			emptied[move.origin] = true
		}
		if mErr != nil {
			return fmt.Errorf("rehome: stopped; every conversation is still complete in at least one database, so run the command again: %w", mErr)
		}
		left += result.Conflicts + result.ChangedInPlay
		fmt.Fprintf(out, "done from=%q to=%q copied=%d merged=%d messages=%d files=%d kept_files=%d removed=%d conflicts=%d changed=%d\n",
			move.origin, move.root, result.Copied, result.Merged, result.Messages, result.Files, result.FilesKept, result.Removed, result.Conflicts, result.ChangedInPlay)
	}
	if left > 0 {
		return fmt.Errorf("rehome: %d conversation(s) stay in the source; repeat the command for changed ones, conflicts need a manual decision", left)
	}
	_, err := fmt.Fprintln(out, "mode=apply complete")
	return err
}

// printRehomeRemains says where moved text can still be read from the disk.
func printRehomeRemains(out io.Writer, sources map[string]bool) {
	if len(sources) == 0 {
		return
	}
	for _, source := range slices.Sorted(maps.Keys(sources)) {
		fmt.Fprintf(out, "WARNING: %q still holds the moved text in free pages, until 'acm --db %q scrub --apply' or a VACUUM runs there.\n", source, source)
	}
	fmt.Fprintln(out, "WARNING: offloaded files that were moved are deleted from the source, but not overwritten.")
}

func printRehomePlan(out io.Writer, plan rehomePlan) int {
	planned := 0
	for _, move := range plan.moves {
		if move.root == "" {
			fmt.Fprintf(out, "stay from=%q conversations=%d messages=%d bytes=%d why=%s\n", move.origin, len(move.ids), move.messages, move.bytes, formatReasons(move.why))
			continue
		}
		planned += len(move.ids)
		fmt.Fprintf(out, "move from=%q to=%q conversations=%d messages=%d bytes=%d why=%s\n", move.origin, move.root, len(move.ids), move.messages, move.bytes, formatReasons(move.why))
	}
	for _, dir := range plan.unresolved {
		fmt.Fprintf(out, "unresolved from=%q dir=%q conversations=%d\n", dir.origin, dir.dir, dir.conversations)
	}
	for _, mapping := range plan.unusedMaps {
		fmt.Fprintf(out, "unused map=%q\n", mapping.prefix)
	}
	return planned
}

// formatReasons renders reason:count pairs in a stable order.
func formatReasons(reasons map[string]int) string {
	parts := make([]string, 0, len(reasons))
	for _, reason := range slices.Sorted(maps.Keys(reasons)) {
		parts = append(parts, fmt.Sprintf("%s:%d", reason, reasons[reason]))
	}
	return strings.Join(parts, ",")
}

func applyRehomeMove(ctx context.Context, move rehomeMove, keepSource bool) (store.RehomeResult, error) {
	target := config.Project{Root: move.root}.DBPath()
	for _, path := range []string{move.origin, target} {
		if err := migrateDatabase(ctx, path); err != nil {
			return store.RehomeResult{}, err
		}
	}
	return store.Rehome(ctx, move.origin, target, store.RehomeOptions{ConversationIDs: move.ids, KeepSource: keepSource})
}

func migrateDatabase(ctx context.Context, path string) error {
	db, err := store.Open(ctx, path)
	if err != nil {
		return err
	}
	if err := db.MigrateUp(ctx); err != nil {
		_ = db.Close()
		return err
	}
	return db.Close()
}

// maxScopeConversations bounds the doctor's look for mixed projects.
const maxScopeConversations = 1_000

// scopeWarnings reports databases that acm rehome can repair. It is advisory:
// a check that cannot run becomes a warning instead of a failure.
func (a *app) scopeWarnings(ctx context.Context, db *store.DB) []string {
	origins, err := rehomeOrigins(a.cfg)
	if err != nil {
		return []string{"cannot look for stranded databases: " + err.Error()}
	}
	var warnings []string
	databases, conversations := 0, int64(0)
	for _, origin := range origins {
		if sameFile(origin.path, a.cfg.DBPath) {
			continue
		}
		count, cErr := countStranded(ctx, origin.path)
		if cErr != nil {
			warnings = append(warnings, "cannot read a stranded database: "+cErr.Error())
			continue
		}
		if count > 0 {
			databases, conversations = databases+1, conversations+count
		}
	}
	if databases > 0 {
		warnings = append(warnings, fmt.Sprintf("%d stranded database(s) hold %d conversation(s) of this project; run 'acm rehome'", databases, conversations))
	}
	return append(warnings, a.pooledWarnings(ctx, db)...)
}

func countStranded(ctx context.Context, path string) (int64, error) {
	db, err := store.OpenReadOnly(ctx, path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = db.Close() }()
	return store.CountConversations(ctx, db)
}

func (a *app) pooledWarnings(ctx context.Context, db *store.DB) []string {
	dirs, err := store.FirstWorkDirs(ctx, db, maxScopeConversations)
	if err != nil {
		return []string{"cannot look for mixed projects: " + err.Error()}
	}
	recorded := make([]store.WorkDirCount, 0, len(dirs))
	for _, dir := range dirs {
		recorded = append(recorded, store.WorkDirCount{Dir: dir})
	}
	resolver := newProjectResolver(a.cfg.ProjectRoot, recorded, nil)
	projects, conversations := make(map[string]bool), 0
	for _, dir := range dirs {
		root := resolver.resolve(dir).root
		if root == "" || sameFile(filepath.Join(root, config.DirName, config.DBFileName), a.cfg.DBPath) {
			continue
		}
		projects[root] = true
		conversations++
	}
	if len(projects) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("%d conversation(s) here started in %d other project(s); run 'acm rehome'", conversations, len(projects))}
}
