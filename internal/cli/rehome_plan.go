package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"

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
}

// projectResolver maps recorded directories to projects and remembers answers,
// because a pooled database repeats a few directories many times.
type projectResolver struct {
	roots map[string]string
}

func newProjectResolver() *projectResolver {
	return &projectResolver{roots: make(map[string]string)}
}

// root returns the project root of dir, or "" when dir proves no project: it is
// gone, or it is outside git and has no acm state.
func (r *projectResolver) root(dir string) string {
	if root, ok := r.roots[dir]; ok {
		return root
	}
	root := ""
	if filepath.IsAbs(dir) && isExistingDir(dir) {
		project, err := config.ResolveProject(dir)
		if err == nil && (project.CommonDir != "" || isExistingDir(filepath.Join(project.Root, config.DirName))) {
			root = project.Root
		}
	}
	r.roots[dir] = root
	return root
}

// assignProject picks the project that most messages of a conversation were
// recorded in. The earliest one wins a tie. Directories that prove no project
// vote for staying, so a short visit elsewhere never moves a conversation whose
// own directory is gone.
func assignProject(dirs []store.WorkDirCount, resolve func(string) string) string {
	votes := make(map[string]int64, len(dirs))
	order := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		root := resolve(dir.Dir)
		if _, seen := votes[root]; !seen {
			order = append(order, root)
		}
		votes[root] += dir.Messages
	}
	winner := ""
	for index, root := range order {
		if index == 0 || votes[root] > votes[winner] {
			winner = root
		}
	}
	return winner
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

func planRehome(ctx context.Context, cfg config.Config) ([]rehomeMove, error) {
	origins, err := rehomeOrigins(cfg)
	if err != nil {
		return nil, err
	}
	resolver := newProjectResolver()
	var moves []rehomeMove
	for _, origin := range origins {
		conversations, err := readRehomeConversations(ctx, origin.path)
		if err != nil {
			return nil, err
		}
		moves = append(moves, planOrigin(origin, conversations, resolver)...)
	}
	return moves, nil
}

func readRehomeConversations(ctx context.Context, path string) ([]store.RehomeConversation, error) {
	db, err := store.OpenReadOnly(ctx, path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	return store.ListRehomeConversations(ctx, db)
}

func planOrigin(origin rehomeOrigin, conversations []store.RehomeConversation, resolver *projectResolver) []rehomeMove {
	groups := make(map[string]*rehomeMove)
	var order []string
	for _, conversation := range conversations {
		root := assignProject(conversation.WorkDirs, resolver.root)
		if root == "" {
			root = origin.fallback
		}
		if root != "" && sameFile(config.Project{Root: root}.DBPath(), origin.path) {
			root = ""
		}
		move := groups[root]
		if move == nil {
			move = &rehomeMove{origin: origin.path, root: root}
			groups[root] = move
			order = append(order, root)
		}
		move.ids = append(move.ids, conversation.ID)
		move.messages += conversation.Messages
		move.bytes += conversation.Bytes
	}
	slices.Sort(order)
	moves := make([]rehomeMove, 0, len(order))
	for _, root := range order {
		moves = append(moves, *groups[root])
	}
	return moves
}

func sameFile(left, right string) bool {
	if filepath.Clean(left) == filepath.Clean(right) {
		return true
	}
	leftInfo, leftErr := os.Stat(left)
	rightInfo, rightErr := os.Stat(right)
	return leftErr == nil && rightErr == nil && os.SameFile(leftInfo, rightInfo)
}
