package cli

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bonztm/agent-context-manager/internal/config"
	"github.com/bonztm/agent-context-manager/internal/store"
)

// rehomeOrigin is a database to read. A conversation without a usable recorded
// directory goes to fallback, or stays when fallback is empty.
type rehomeOrigin struct {
	path     string
	fallback string
}

// rehomeMove is a set of conversations with one origin and one destination. An
// empty root means they stay.
type rehomeMove struct {
	origin   string
	root     string
	ids      []string
	messages int64
	bytes    int64
	why      map[string]int // conversations by evidence
}

// unresolvedDir is a recorded directory that keeps conversations in place.
type unresolvedDir struct {
	origin        string
	dir           string
	conversations int
}

// rehomePlan is everything the dry run shows.
type rehomePlan struct {
	moves      []rehomeMove
	unresolved []unresolvedDir
	// unusedMaps are --map rules that matched no recorded directory.
	unusedMaps []projectMapping
}

// Reasons for conversations that no directory assigns.
const (
	whyNoDirectory      = "no-directory"
	whyUnresolved       = "unresolved"
	whyThisProject      = "this-project"
	whyWorktreeDatabase = "worktree-database"
)

// assignProject picks the project that most messages of a conversation were
// recorded in, and names the evidence. The earliest project wins a tie.
// Directories without a project vote for staying, so a short visit elsewhere
// never moves a conversation whose own directory is unknown.
func assignProject(dirs []store.WorkDirCount, resolve func(string) projectMatch) projectMatch {
	votes := make(map[string]int64, len(dirs))
	reasons := make(map[string][]string, len(dirs))
	order := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		match := resolve(dir.Dir)
		if _, seen := votes[match.root]; !seen {
			order = append(order, match.root)
		}
		votes[match.root] += dir.Messages
		if match.why != "" && !slices.Contains(reasons[match.root], match.why) {
			reasons[match.root] = append(reasons[match.root], match.why)
		}
	}
	winner := ""
	for index, root := range order {
		if index == 0 || votes[root] > votes[winner] {
			winner = root
		}
	}
	slices.Sort(reasons[winner])
	return projectMatch{root: winner, why: strings.Join(reasons[winner], "+")}
}

// rehomeOrigins lists the current database, the file an older release opened
// for its path, and the databases stranded in linked worktrees. Worktrees are
// included only when the current database is the project's canonical one.
func rehomeOrigins(cfg config.Config) ([]rehomeOrigin, error) {
	origins := []rehomeOrigin{{path: cfg.DBPath}}
	if legacy := store.LegacyDatabasePath(cfg.DBPath); legacy != "" {
		origins = append(origins, rehomeOrigin{path: legacy})
	}
	project, err := config.ResolveProject(cfg.ProjectRoot)
	if err != nil {
		return nil, err
	}
	if sameFile(project.DBPath(), cfg.DBPath) {
		for _, tree := range project.LinkedWorktrees() {
			origins = append(origins, rehomeOrigin{path: filepath.Join(tree, config.DirName, config.DBFileName), fallback: project.Root})
		}
	}
	return slices.DeleteFunc(origins, func(origin rehomeOrigin) bool {
		return !store.IsDatabaseFile(origin.path)
	}), nil
}

func planRehome(ctx context.Context, cfg config.Config, mappings []projectMapping) (rehomePlan, error) {
	origins, err := rehomeOrigins(cfg)
	if err != nil {
		return rehomePlan{}, err
	}
	contents := make([][]store.RehomeConversation, len(origins))
	var dirs []store.WorkDirCount
	for index, origin := range origins {
		if contents[index], err = readRehomeConversations(ctx, origin.path); err != nil {
			return rehomePlan{}, err
		}
		for _, conversation := range contents[index] {
			dirs = append(dirs, conversation.WorkDirs...)
		}
	}
	resolver := newProjectResolver(cfg.ProjectRoot, dirs, mappings)
	var plan rehomePlan
	for index, origin := range origins {
		plan.addOrigin(origin, contents[index], resolver)
	}
	plan.unusedMaps = resolver.unusedMaps()
	return plan, nil
}

func readRehomeConversations(ctx context.Context, path string) ([]store.RehomeConversation, error) {
	db, err := store.OpenReadOnly(ctx, path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	return store.ListRehomeConversations(ctx, db)
}

func (plan *rehomePlan) addOrigin(origin rehomeOrigin, conversations []store.RehomeConversation, resolver *projectResolver) {
	groups := make(map[string]*rehomeMove)
	blocked := make(map[string]int)
	for _, conversation := range conversations {
		match := assignConversation(origin, conversation, resolver)
		if match.why == whyUnresolved {
			for _, dir := range conversation.WorkDirs {
				if resolver.resolve(dir.Dir).root == "" {
					blocked[dir.Dir]++
				}
			}
		}
		move := groups[match.root]
		if move == nil {
			move = &rehomeMove{origin: origin.path, root: match.root, why: make(map[string]int)}
			groups[match.root] = move
		}
		move.ids = append(move.ids, conversation.ID)
		move.messages += conversation.Messages
		move.bytes += conversation.Bytes
		move.why[match.why]++
	}
	for _, root := range slices.Sorted(maps.Keys(groups)) {
		plan.moves = append(plan.moves, *groups[root])
	}
	for _, dir := range slices.Sorted(maps.Keys(blocked)) {
		plan.unresolved = append(plan.unresolved, unresolvedDir{origin: origin.path, dir: dir, conversations: blocked[dir]})
	}
}

// assignConversation decides one conversation. An empty root means it stays.
func assignConversation(origin rehomeOrigin, conversation store.RehomeConversation, resolver *projectResolver) projectMatch {
	match := assignProject(conversation.WorkDirs, resolver.resolve)
	switch {
	case match.root == "" && origin.fallback != "":
		match = projectMatch{root: origin.fallback, why: whyWorktreeDatabase}
	case match.root == "" && len(conversation.WorkDirs) == 0:
		return projectMatch{why: whyNoDirectory}
	case match.root == "":
		return projectMatch{why: whyUnresolved}
	}
	if sameFile(config.Project{Root: match.root}.DBPath(), origin.path) {
		return projectMatch{why: whyThisProject}
	}
	return match
}

func sameFile(left, right string) bool {
	if filepath.Clean(left) == filepath.Clean(right) {
		return true
	}
	leftInfo, leftErr := os.Stat(left)
	rightInfo, rightErr := os.Stat(right)
	return leftErr == nil && rightErr == nil && os.SameFile(leftInfo, rightInfo)
}
