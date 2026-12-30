package config

import (
	"path/filepath"
	"testing"
)

func TestNormalizeRemote(t *testing.T) {
	const want = "example.invalid/owner/app"
	for remote, expected := range map[string]string{
		"https://example.invalid/Owner/app.git":         want,
		"https://user:fake@example.invalid/owner/app/":  want,
		"git@example.invalid:owner/app.git":             want,
		"ssh://git@example.invalid:22/owner/app.git":    want,
		"file:///srv/app.git":                           "",
		"/srv/app.git":                                  "",
		`C:\src\app`:                                    "",
		"../app":                                        "",
		"https://example.invalid":                       "",
		"https://user:fake%zz@example.invalid/owner/ap": "",
		"": "",
	} {
		if got := NormalizeRemote(remote); got != expected {
			t.Errorf("NormalizeRemote(%q) = %q, want %q", remote, got, expected)
		}
	}
}

func TestProjectOriginIsSharedByWorktrees(t *testing.T) {
	work := isolate(t)
	repo, tree := newRepo(t, work, "repo"), filepath.Join(work, "tree")
	git(t, repo, "remote", "add", "origin", "git@example.invalid:owner/app.git")
	git(t, repo, "worktree", "add", "-q", tree)
	for _, dir := range []string{repo, tree} {
		project, err := ResolveProject(dir)
		if err != nil || project.Origin() != "example.invalid/owner/app" {
			t.Fatalf("origin of %s = %q, %v", dir, project.Origin(), err)
		}
	}
}
