package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// maxAncestorHops bounds every upward directory walk.
const maxAncestorHops = 256

// Project is the capture scope that owns a start directory.
type Project struct {
	// Root is the directory that owns the project's single .acm state directory.
	Root string
	// Checkout is the working tree that contains the start directory. It differs
	// from Root only for linked git worktrees and their submodules.
	Checkout string
	// CommonDir is the git common directory, or "" when git does not define Root.
	CommonDir string
}

// DBPath returns the canonical database path of the project.
func (p Project) DBPath() string { return filepath.Join(p.Root, DirName, DBFileName) }

// ResolveProject maps a directory to its project. In a git repository the root
// is the main checkout, found through the git common directory, so every linked
// worktree shares one database and nothing above the repository is considered.
// Elsewhere it is the nearest ancestor that already has a .acm directory. That
// walk stops below $HOME, because a .acm in the home directory would otherwise
// pool every unrelated project. An empty startDir means the working directory.
func ResolveProject(startDir string) (Project, error) {
	start, err := canonicalStartDir(startDir)
	if err != nil {
		return Project{}, err
	}
	checkout, found := findCheckout(start)
	if found && !checkout.damaged {
		return checkout.project(), nil
	}
	limit := ""
	if found && (checkout.dir != canonicalHome() || checkout.dir == start) {
		// A repository whose metadata is unusable still bounds the project, so a
		// broken checkout never falls into a parent directory's database.
		limit = checkout.dir
	}
	root := findStateRoot(start, limit)
	return Project{Root: root, Checkout: root}, nil
}

// findStateRoot returns the nearest ancestor of start that has a .acm
// directory. The walk includes limit and never includes $HOME, unless start is
// $HOME. Without a match it returns limit, or start when there is no limit.
func findStateRoot(start, limit string) string {
	home := canonicalHome()
	fallback := start
	if limit != "" {
		fallback = limit
	}
	dir := start
	for range maxAncestorHops {
		if dir == home && dir != start {
			return fallback
		}
		if isDir(filepath.Join(dir, DirName)) {
			return dir
		}
		parent := filepath.Dir(dir)
		if dir == limit || parent == dir {
			return fallback
		}
		dir = parent
	}
	return fallback
}

// policyDirs lists every directory whose privacy policy applies to a session
// that starts in start: the ancestors of start and of the project root, up to
// and including $HOME. Policies above the root stay in force because older
// releases could resolve the project to one of those directories.
func policyDirs(start, root string) []string {
	dirs := ancestors(start, canonicalHome())
	seen := make(map[string]bool, len(dirs))
	for _, dir := range dirs {
		seen[dir] = true
	}
	for _, dir := range ancestors(root, canonicalHome()) {
		if !seen[dir] {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

func ancestors(dir, last string) []string {
	var dirs []string
	for range maxAncestorHops {
		dirs = append(dirs, dir)
		parent := filepath.Dir(dir)
		if dir == last || parent == dir {
			break
		}
		dir = parent
	}
	return dirs
}

// canonicalStartDir returns an absolute path with symlinks resolved, so one
// project reached through two paths has one identity. A path that does not
// exist is only made absolute.
func canonicalStartDir(startDir string) (string, error) {
	if startDir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("config: getwd: %w", err)
		}
		startDir = cwd
	}
	abs, err := filepath.Abs(startDir)
	if err != nil {
		return "", fmt.Errorf("config: resolve start directory: %w", err)
	}
	return canonicalPath(abs), nil
}

func canonicalPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

// canonicalHome returns "" when the home directory is unknown.
func canonicalHome() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return canonicalPath(home)
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isRegular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
