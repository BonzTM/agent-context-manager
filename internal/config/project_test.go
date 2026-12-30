package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// isolate gives a test an empty home and no inherited scope, and returns a
// workspace directory below that home.
func isolate(t *testing.T) string {
	t.Helper()
	home := canonicalPath(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(EnvDBPath, "")
	t.Setenv(EnvClaudeProjectDir, "")
	return mkdir(t, home, "work")
}

func mkdir(t *testing.T, parts ...string) string {
	t.Helper()
	dir := filepath.Join(parts...)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	return dir
}

func write(t *testing.T, path, content string) {
	t.Helper()
	mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// git runs the real git so the fixtures have the layout git writes.
func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	full := slices.Concat([]string{
		"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false",
		"-c", "protocol.file.allow=always", "-c", "init.defaultBranch=main", "-C", dir,
	}, args)
	cmd := exec.CommandContext(t.Context(), "git", full...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func newRepo(t *testing.T, parts ...string) string {
	t.Helper()
	dir := mkdir(t, parts...)
	git(t, dir, "init", "-q")
	git(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
	return dir
}

func assertRoot(t *testing.T, start, want string) {
	t.Helper()
	project, err := ResolveProject(start)
	if err != nil {
		t.Fatal(err)
	}
	if project.Root != want {
		t.Fatalf("root of %s = %s, want %s", start, project.Root, want)
	}
}

func TestLinkedWorktreeSharesMainCheckout(t *testing.T) {
	work := isolate(t)
	repo := newRepo(t, work, "repo")
	tree := filepath.Join(work, "trees", "one")
	git(t, repo, "worktree", "add", "-q", tree)
	mkdir(t, tree, DirName) // stray database from an older release
	assertRoot(t, mkdir(t, tree, "sub"), repo)
	assertRoot(t, mkdir(t, repo, "sub"), repo)

	project, err := ResolveProject(repo)
	if err != nil {
		t.Fatal(err)
	}
	if got := project.LinkedWorktrees(); !slices.Equal(got, []string{tree}) {
		t.Fatalf("LinkedWorktrees = %v, want [%s]", got, tree)
	}
	if err := os.RemoveAll(tree); err != nil {
		t.Fatal(err)
	}
	if got := project.LinkedWorktrees(); len(got) != 0 {
		t.Fatalf("removed worktree still listed: %v", got)
	}
}

func TestRepositoryIgnoresStateAboveAndBelowItsRoot(t *testing.T) {
	work := isolate(t)
	mkdir(t, work, DirName)
	repo := newRepo(t, work, "repo")
	nested := newRepo(t, repo, "vendor", "nested")
	mkdir(t, repo, "sub", DirName)
	assertRoot(t, filepath.Join(repo, "sub"), repo)
	assertRoot(t, mkdir(t, nested, "deep"), nested)
	assertRoot(t, filepath.Join(repo, ".git", "refs"), repo)
}

func TestSubmoduleIsItsOwnProjectSharedByWorktrees(t *testing.T) {
	work := isolate(t)
	library := newRepo(t, work, "library")
	super := newRepo(t, work, "super")
	git(t, super, "submodule", "--quiet", "add", library, "libs/sub")
	git(t, super, "commit", "-q", "-m", "add submodule")
	sub := filepath.Join(super, "libs", "sub")
	assertRoot(t, sub, sub)

	tree := filepath.Join(work, "super-tree")
	git(t, super, "worktree", "add", "-q", tree)
	git(t, tree, "submodule", "--quiet", "update", "--init")
	assertRoot(t, filepath.Join(tree, "libs", "sub"), sub)

	subTree := filepath.Join(work, "sub-tree")
	git(t, sub, "worktree", "add", "-q", subTree)
	assertRoot(t, subTree, sub)
}

func TestBareCommonDirectory(t *testing.T) {
	work := isolate(t)
	source := newRepo(t, work, "source")
	bare := filepath.Join(work, "store.git")
	git(t, work, "clone", "-q", "--bare", source, bare)
	one, two := filepath.Join(work, "one"), filepath.Join(work, "two")
	git(t, bare, "worktree", "add", "-q", "-b", "one", one)
	git(t, bare, "worktree", "add", "-q", "-b", "two", two)
	for _, start := range []string{one, two, bare} {
		assertRoot(t, start, bare)
	}

	wrapper := mkdir(t, work, "wrapper")
	git(t, work, "clone", "-q", "--bare", source, filepath.Join(wrapper, ".bare"))
	write(t, filepath.Join(wrapper, ".git"), "gitdir: ./.bare\n")
	feature := filepath.Join(wrapper, "feature")
	git(t, wrapper, "worktree", "add", "-q", "-b", "feature", feature)
	assertRoot(t, feature, wrapper)
	assertRoot(t, wrapper, wrapper)
}

func TestDamagedGitMetadataNeverJoinsAParentProject(t *testing.T) {
	work := isolate(t)
	mkdir(t, work, DirName)
	for name, content := range map[string]string{
		"garbage": "not a git file", "empty": "", "dangling": "gitdir: ../missing/.git/worktrees/x\n", "blank": "gitdir: \n",
	} {
		dir := mkdir(t, work, name)
		write(t, filepath.Join(dir, ".git"), content)
		assertRoot(t, mkdir(t, dir, "sub"), dir)
	}
	noCommon := mkdir(t, work, "no-common")
	admin := mkdir(t, work, "admin")
	write(t, filepath.Join(admin, "commondir"), "../nowhere\n")
	write(t, filepath.Join(noCommon, ".git"), "gitdir: "+admin+"\n")
	assertRoot(t, noCommon, noCommon)

	noHead := mkdir(t, work, "no-head")
	mkdir(t, noHead, ".git")
	assertRoot(t, mkdir(t, noHead, "sub"), noHead)
}

func TestEmptyGitDirectoryDoesNotHideTheRepository(t *testing.T) {
	repo := newRepo(t, isolate(t), "repo")
	mkdir(t, repo, "sub", ".git")
	assertRoot(t, filepath.Join(repo, "sub"), repo)
}

func TestOutsideGitTheWalkStopsBelowHome(t *testing.T) {
	work := isolate(t)
	home := filepath.Dir(work)
	mkdir(t, home, DirName)
	mkdir(t, home, ".git") // an unusable home repository must not pool projects
	plain := mkdir(t, work, "plain", "deep")
	assertRoot(t, plain, plain)
	assertRoot(t, home, home)
	mkdir(t, work, "plain", DirName)
	assertRoot(t, plain, filepath.Join(work, "plain"))
}

func TestSymlinkedStartDirectoryHasOneIdentity(t *testing.T) {
	work := isolate(t)
	repo := newRepo(t, work, "repo")
	mkdir(t, repo, "sub")
	link := filepath.Join(work, "link")
	if err := os.Symlink(filepath.Join(repo, "sub"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	assertRoot(t, link, repo)
}

func TestStartDirectoryPrecedence(t *testing.T) {
	work := isolate(t)
	payload, environment, cwd := newRepo(t, work, "payload"), newRepo(t, work, "env"), newRepo(t, work, "cwd")
	t.Chdir(cwd)
	assertLoaded := func(opts Options, want string) {
		t.Helper()
		cfg, err := Load(opts)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.ProjectRoot != want || cfg.DBPath != filepath.Join(want, DirName, DBFileName) {
			t.Fatalf("resolved %+v, want root %s", cfg, want)
		}
	}
	assertLoaded(Options{}, cwd)
	t.Setenv(EnvClaudeProjectDir, environment)
	assertLoaded(Options{}, environment)
	assertLoaded(Options{WorkDir: payload}, payload)
}

func TestPolicyDirsCoverCheckoutRootAndHome(t *testing.T) {
	work := isolate(t)
	repo := newRepo(t, work, "repos", "repo")
	tree := filepath.Join(work, "trees", "one")
	git(t, repo, "worktree", "add", "-q", tree)
	cfg, err := Load(Options{WorkDir: tree})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{tree, repo, filepath.Dir(repo), filepath.Dir(work)} {
		if !slices.Contains(cfg.PolicyDirs, want) {
			t.Fatalf("PolicyDirs %v lacks %s", cfg.PolicyDirs, want)
		}
	}
	if slices.Contains(cfg.PolicyDirs, filepath.Dir(filepath.Dir(work))) {
		t.Fatalf("PolicyDirs %v crosses home", cfg.PolicyDirs)
	}
}

func TestCoreWorktreeParsing(t *testing.T) {
	for content, want := range map[string]string{
		"[core]\n\tbare = false\n\tworktree = ../../../sub\n": "../../../sub",
		"[core]\n\tWorkTree = \"../a b\"\n":                   "../a b",
		"[other]\n\tworktree = x\n":                           "",
		"":                                                    "",
	} {
		if got := gitConfigValue(content, "core", "worktree"); got != want {
			t.Fatalf("core.worktree of %q = %q, want %q", content, got, want)
		}
	}
}
