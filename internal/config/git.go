package config

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The files parsed here are documented in gitrepository-layout(5). They are
// read directly because a hook must not pay for, or depend on, a git process.
const (
	gitEntry          = ".git"
	gitFilePrefix     = "gitdir:"
	maxGitFileBytes   = 1 << 20
	maxLinkedWorktree = 1_000
)

// gitCheckout is what a directory's git metadata says about it.
type gitCheckout struct {
	dir       string // directory that holds the .git entry, or the git directory itself
	gitDir    string
	commonDir string
	linked    bool // gitDir is a per-worktree directory of commonDir
	viaFile   bool // .git is a file, as in worktrees and submodules
	damaged   bool // git metadata exists but cannot be followed
}

// findCheckout walks up from start to the nearest git repository. A .git file
// that cannot be followed ends the walk. A .git directory without HEAD is not a
// repository to git, so the walk continues, but it is the answer when nothing
// better is found.
func findCheckout(start string) (gitCheckout, bool) {
	var incomplete gitCheckout
	dir := start
	for range maxAncestorHops {
		checkout, found := inspectCheckout(dir)
		if found && (!checkout.damaged || checkout.viaFile) {
			return checkout, true
		}
		if found && incomplete.dir == "" {
			incomplete = checkout
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return incomplete, incomplete.dir != ""
}

func inspectCheckout(dir string) (gitCheckout, bool) {
	entry := filepath.Join(dir, gitEntry)
	info, err := os.Stat(entry)
	switch {
	case err == nil && info.IsDir():
		if !isRegular(filepath.Join(entry, "HEAD")) {
			return gitCheckout{dir: dir, damaged: true}, true
		}
		return gitCheckout{dir: dir, gitDir: entry, commonDir: entry}, true
	case err == nil && info.Mode().IsRegular():
		return inspectGitFile(dir, entry), true
	case isGitDir(dir):
		return gitCheckout{dir: dir, gitDir: dir, commonDir: dir}, true
	default:
		return gitCheckout{}, false
	}
}

func inspectGitFile(dir, entry string) gitCheckout {
	checkout := gitCheckout{dir: dir, viaFile: true}
	gitDir, ok := readGitFile(entry)
	if !ok || !isDir(gitDir) {
		checkout.damaged = true
		return checkout
	}
	checkout.gitDir, checkout.commonDir = gitDir, gitDir
	common, ok := readPathFile(filepath.Join(gitDir, "commondir"), gitDir)
	if !ok {
		return checkout
	}
	if !isGitDir(common) {
		checkout.damaged = true
		return checkout
	}
	checkout.commonDir, checkout.linked = common, true
	return checkout
}

func (c gitCheckout) project() Project {
	return Project{Root: c.root(), Checkout: c.dir, CommonDir: c.commonDir}
}

func (c gitCheckout) root() string {
	switch {
	case c.linked, c.dir == c.gitDir:
		return mainCheckout(c.commonDir)
	case c.viaFile && strings.Contains(filepath.ToSlash(c.gitDir), "/modules/"):
		return submoduleRoot(c.dir)
	default:
		return c.dir
	}
}

// mainCheckout returns the main working tree of a common directory. A bare
// repository has none, so its worktrees share the bare directory itself, or the
// directory whose .git file points at it.
func mainCheckout(commonDir string) string {
	parent := filepath.Dir(commonDir)
	if filepath.Base(commonDir) == gitEntry {
		return parent
	}
	if target, ok := readGitFile(filepath.Join(parent, gitEntry)); ok && target == commonDir {
		return parent
	}
	if tree := configuredWorktree(commonDir); isDir(tree) {
		return canonicalPath(tree)
	}
	return commonDir
}

// submoduleRoot treats a submodule as its own project. Inside a linked worktree
// of the superproject it maps to the same submodule of the main checkout.
func submoduleRoot(dir string) string {
	enclosing, found := findCheckout(filepath.Dir(dir))
	if !found || enclosing.damaged {
		return dir
	}
	root := enclosing.root()
	if root == enclosing.dir {
		return dir
	}
	relative, err := filepath.Rel(enclosing.dir, dir)
	if err != nil {
		return dir
	}
	mapped := filepath.Join(root, relative)
	if _, err := os.Stat(filepath.Join(mapped, gitEntry)); err != nil {
		return dir
	}
	return mapped
}

// LinkedWorktrees returns the existing linked worktrees of the project's
// repository that resolve to the project's root.
func (p Project) LinkedWorktrees() []string {
	if p.CommonDir == "" {
		return nil
	}
	entries, err := os.ReadDir(filepath.Join(p.CommonDir, "worktrees"))
	if err != nil {
		return nil
	}
	var trees []string
	for _, entry := range entries[:min(len(entries), maxLinkedWorktree)] {
		admin := filepath.Join(p.CommonDir, "worktrees", entry.Name())
		gitFile, ok := readPathFile(filepath.Join(admin, "gitdir"), admin)
		if !ok {
			continue
		}
		tree := filepath.Dir(gitFile)
		resolved, rErr := ResolveProject(tree)
		if rErr == nil && isDir(tree) && resolved.Root == p.Root && resolved.Checkout != p.Root {
			trees = append(trees, resolved.Checkout)
		}
	}
	return trees
}

// isGitDir applies git's own test for a repository directory.
func isGitDir(dir string) bool {
	return isRegular(filepath.Join(dir, "HEAD")) && isDir(filepath.Join(dir, "objects")) && isDir(filepath.Join(dir, "refs"))
}

func readGitFile(path string) (string, bool) {
	if !isRegular(path) {
		return "", false
	}
	content, ok := readSmallFile(path)
	if !ok {
		return "", false
	}
	target, ok := strings.CutPrefix(content, gitFilePrefix)
	if !ok {
		return "", false
	}
	return resolveGitPath(target, filepath.Dir(path))
}

func readPathFile(path, base string) (string, bool) {
	content, ok := readSmallFile(path)
	if !ok {
		return "", false
	}
	return resolveGitPath(content, base)
}

func resolveGitPath(value, base string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsRune(value, 0) {
		return "", false
	}
	path := filepath.FromSlash(value)
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}
	return canonicalPath(path), true
}

func readSmallFile(path string) (string, bool) {
	file, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(io.LimitReader(file, maxGitFileBytes))
	return string(content), err == nil
}

// configuredWorktree reads core.worktree, which git sets for submodules.
func configuredWorktree(commonDir string) string {
	for _, name := range []string{"config", "config.worktree"} {
		content, ok := readSmallFile(filepath.Join(commonDir, name))
		if !ok {
			continue
		}
		if value := gitConfigValue(content, "core", "worktree"); value != "" {
			if path, valid := resolveGitPath(value, commonDir); valid {
				return path
			}
		}
	}
	return ""
}

// gitConfigValue returns the first value of key in section. The section name is
// lower case and includes a subsection as git writes it.
func gitConfigValue(content, wantSection, wantKey string) string {
	section := ""
	for line := range strings.Lines(content) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			section = strings.ToLower(strings.Trim(line, "[] \t"))
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || section != wantSection || !strings.EqualFold(strings.TrimSpace(key), wantKey) {
			continue
		}
		value = strings.TrimSpace(value)
		if unquoted, err := strconv.Unquote(value); err == nil {
			return unquoted
		}
		return value
	}
	return ""
}
