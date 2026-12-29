package cli

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/config"
	"github.com/bonztm/agent-context-manager/internal/store"
)

// Evidence that ties a recorded directory to a project.
const (
	whyRecorded        = "recorded"
	whyMap             = "map"
	whyBelowRepository = "below-repository"
	whyLayout          = "worktree-layout"
	whyRemote          = "codex-remote"
)

const (
	maxNeighborEntries = 5_000 // directory entries read per parent
	maxRolloutsPerDir  = 16
)

// projectMatch is the project of a directory and the evidence for it. An empty
// root means that the evidence names no project, or more than one.
type projectMatch struct {
	root string
	why  string
}

// projectMapping is one --map rule.
type projectMapping struct {
	prefix string
	root   string
}

// projectResolver maps recorded directories to projects and remembers answers,
// because a pooled database repeats a few directories many times.
type projectResolver struct {
	matches  map[string]projectMatch
	mappings []projectMapping
	used     map[string]bool
	repos    map[string]config.Project // existing repositories by root
	rollouts map[string][]string       // Codex transcripts by recorded directory
	home     string
}

// newProjectResolver learns which repositories exist: those that the recorded
// directories are in, their neighbors, and the neighbors and children of the
// database's own directory.
func newProjectResolver(databaseRoot string, dirs []store.WorkDirCount, mappings []projectMapping) *projectResolver {
	resolver := &projectResolver{
		matches: make(map[string]projectMatch), mappings: mappings, used: make(map[string]bool),
		repos: make(map[string]config.Project), rollouts: make(map[string][]string), home: homeRoot(),
	}
	parents := map[string]bool{databaseRoot: true, filepath.Dir(databaseRoot): true}
	for _, dir := range dirs {
		if dir.Rollout != "" && len(resolver.rollouts[dir.Dir]) < maxRolloutsPerDir {
			resolver.rollouts[dir.Dir] = append(resolver.rollouts[dir.Dir], dir.Rollout)
		}
		// All repositories must be known before any inference, or an answer
		// would depend on the order of the directories.
		root := resolver.recorded(dir.Dir).root
		if root == "" {
			root = resolver.repositoryAround(dir.Dir)
		}
		if root != "" {
			resolver.addRepository(root)
			parents[filepath.Dir(root)] = true
		}
	}
	for parent := range parents {
		resolver.addNeighbors(parent)
	}
	return resolver
}

func homeRoot() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	if resolved, rErr := filepath.EvalSymlinks(home); rErr == nil {
		return resolved
	}
	return home
}

// addRepository ignores a repository at $HOME. It surrounds every project, so
// it is evidence for none.
func (r *projectResolver) addRepository(dir string) {
	project, err := config.ResolveProject(dir)
	if err == nil && project.CommonDir != "" && project.Root != r.home {
		r.repos[project.Root] = project
	}
}

func (r *projectResolver) addNeighbors(parent string) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, entry := range entries[:min(len(entries), maxNeighborEntries)] {
		dir := filepath.Join(parent, entry.Name())
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			r.addRepository(dir)
		}
	}
}

// resolve prefers what still exists, then the user's rules, then inference.
func (r *projectResolver) resolve(dir string) projectMatch {
	if match, ok := r.matches[dir]; ok {
		return match
	}
	match := r.recorded(dir)
	if match.root == "" {
		match = r.mapped(dir)
	}
	if match.root == "" && filepath.IsAbs(dir) {
		if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
			match = r.infer(dir)
		}
	}
	r.matches[dir] = match
	return match
}

// recorded resolves a directory that still exists. One outside git counts only
// when it already has acm state.
func (r *projectResolver) recorded(dir string) projectMatch {
	if !filepath.IsAbs(dir) || !isExistingDir(dir) {
		return projectMatch{}
	}
	project, err := config.ResolveProject(dir)
	if err != nil || (project.CommonDir == "" && !isExistingDir(filepath.Join(project.Root, config.DirName))) {
		return projectMatch{}
	}
	return projectMatch{root: project.Root, why: whyRecorded}
}

func (r *projectResolver) mapped(dir string) projectMatch {
	for _, mapping := range r.mappings { // longest prefix first
		relative, err := filepath.Rel(mapping.prefix, dir)
		if err == nil && filepath.IsLocal(relative) {
			r.used[mapping.prefix] = true
			return projectMatch{root: mapping.root, why: whyMap}
		}
	}
	return projectMatch{}
}

func (r *projectResolver) unusedMaps() []projectMapping {
	return slices.DeleteFunc(slices.Clone(r.mappings), func(mapping projectMapping) bool { return r.used[mapping.prefix] })
}

// infer assigns a deleted directory when all evidence names one repository.
// Each source may be silent. Two repositories, or a rollout remote that differs
// from the candidate's origin, leave the directory unresolved.
func (r *projectResolver) infer(dir string) projectMatch {
	below := r.repositoryAround(dir)
	layout := r.only(func(root string, _ config.Project) bool {
		return slices.Contains(layoutRepositories(dir), filepath.Base(root))
	})
	remotes := r.rolloutRemotes(dir)
	remote := r.only(func(_ string, project config.Project) bool {
		return slices.Contains(remotes, project.Origin())
	})
	var match projectMatch
	for _, candidate := range []projectMatch{{below, whyBelowRepository}, {layout, whyLayout}, {remote, whyRemote}} {
		if candidate.root == "" {
			continue
		}
		if match.root != "" && match.root != candidate.root {
			return projectMatch{}
		}
		if match.root == "" {
			match = candidate
		}
	}
	if origin := r.repos[match.root].Origin(); origin != "" && len(remotes) > 0 && !slices.Contains(remotes, origin) {
		return projectMatch{}
	}
	return match
}

// repositoryAround finds the repository that contained a deleted directory.
func (r *projectResolver) repositoryAround(dir string) string {
	if !filepath.IsAbs(dir) {
		return ""
	}
	for parent := filepath.Dir(dir); parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
		if !isExistingDir(parent) {
			continue
		}
		project, err := config.ResolveProject(parent)
		if err != nil || project.CommonDir == "" || project.Root == r.home {
			return ""
		}
		return project.Root
	}
	return ""
}

// only returns the single repository that satisfies match, or "".
func (r *projectResolver) only(match func(string, config.Project) bool) string {
	found := ""
	for root, project := range r.repos {
		if !match(root, project) {
			continue
		}
		if found != "" {
			return ""
		}
		found = root
	}
	return found
}

// layoutRepositories returns the segments that name the repository in the
// worktree layouts of the supported tools:
//
//	~/.t3/worktrees/<repo>/<id>, ~/.codex/worktrees/<id>/<repo>,
//	<repo>/.claude/worktrees/<id>, <repo>/.worktrees/<branch>
func layoutRepositories(dir string) []string {
	segments := strings.Split(filepath.ToSlash(dir), "/")
	at := func(index int) string {
		if index < 0 || index >= len(segments) {
			return ""
		}
		return segments[index]
	}
	var names []string
	for index, segment := range segments[:len(segments)-1] {
		name := ""
		switch {
		case segment == ".worktrees":
			name = at(index - 1)
		case segment != "worktrees":
		case at(index-1) == ".t3" && at(index+2) != "":
			name = at(index + 1)
		case at(index-1) == ".codex":
			name = at(index + 2)
		case at(index-1) == ".claude":
			name = at(index - 2)
		}
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

// rolloutRemotes reads the remotes that Codex recorded for sessions that started
// in dir. A rollout that is gone or unreadable is no evidence.
func (r *projectResolver) rolloutRemotes(dir string) []string {
	var remotes []string
	for _, path := range r.rollouts[dir] {
		origin, err := agents.ReadRolloutOrigin(path)
		if err != nil || filepath.Clean(origin.Dir) != filepath.Clean(dir) {
			continue
		}
		if remote := config.NormalizeRemote(origin.RepositoryURL); remote != "" && !slices.Contains(remotes, remote) {
			remotes = append(remotes, remote)
		}
	}
	return remotes
}

// parseProjectMappings validates --map rules and orders them so that the most
// specific prefix is tried first.
func parseProjectMappings(rules []string) ([]projectMapping, error) {
	mappings := make([]projectMapping, 0, len(rules))
	for _, rule := range rules {
		prefix, root, ok := strings.Cut(rule, "=")
		if !ok || prefix == "" || root == "" {
			return nil, fmt.Errorf("rehome: --map %q must be <old-path-prefix>=<project-root>", rule)
		}
		prefix, root = filepath.Clean(expandHome(prefix)), expandHome(root)
		if !filepath.IsAbs(prefix) || !filepath.IsAbs(root) || !isExistingDir(root) {
			return nil, fmt.Errorf("rehome: --map %q needs two absolute paths and an existing project root", rule)
		}
		project, err := config.ResolveProject(root)
		if err != nil {
			return nil, err
		}
		if !sameFile(project.Root, root) {
			return nil, fmt.Errorf("rehome: --map target %q is not a project root; its project is %q", root, project.Root)
		}
		for _, other := range mappings {
			if other.prefix == prefix && other.root != project.Root {
				return nil, fmt.Errorf("rehome: --map names two projects for %q", prefix)
			}
		}
		mappings = append(mappings, projectMapping{prefix: prefix, root: project.Root})
	}
	slices.SortStableFunc(mappings, func(a, b projectMapping) int { return cmp.Compare(len(b.prefix), len(a.prefix)) })
	return mappings, nil
}

// expandHome handles "~/", which a shell does not expand after "=".
func expandHome(path string) string {
	rest, ok := strings.CutPrefix(path, "~/")
	if !ok {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	return filepath.Join(home, rest)
}
