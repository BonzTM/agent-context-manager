package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/store"
)

func writeRollout(t *testing.T, path, dir, remote string) string {
	t.Helper()
	makeDir(t, filepath.Dir(path))
	content := fmt.Sprintf(`{"type":"session_meta","payload":{"cwd":%q,"git":{"repository_url":%q}}}`+"\n", dir, remote)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func makeRepoWithOrigin(t *testing.T, origin string, parts ...string) string {
	t.Helper()
	dir := makeRepo(t, parts...)
	runGit(t, dir, "remote", "add", "origin", origin)
	return dir
}

func TestInferDeletedDirectories(t *testing.T) {
	work := isolatedWorkspace(t)
	home := filepath.Dir(work)
	runGit(t, home, "init", "-q") // a home repository surrounds every path
	app := makeRepoWithOrigin(t, "git@example.invalid:o/app.git", work, "app")
	api := makeRepoWithOrigin(t, "https://example.invalid/o/api.git", work, "api")
	makeRepo(t, work, "twin")
	makeRepo(t, work, "other", "twin")
	seen := makeRepoWithOrigin(t, "https://example.invalid/o/copy.git", work, "other", "seen")
	makeRepoWithOrigin(t, "https://example.invalid/o/copy.git", work, "other", "clone")

	rollouts := makeDir(t, home, "rollouts")
	gone := func(parts ...string) string { return filepath.Join(append([]string{home}, parts...)...) }
	for name, test := range map[string]struct {
		dir, remote string
		want        projectMatch
	}{
		"below":                     {filepath.Join(app, ".worktrees", "feat", "x"), "", projectMatch{app, whyBelowRepository}},
		"below with same remote":    {filepath.Join(app, "a"), "https://user:fake@example.invalid/o/app", projectMatch{app, whyBelowRepository}},
		"below with other remote":   {filepath.Join(app, "b"), "https://example.invalid/o/api", projectMatch{}},
		"below with unknown remote": {filepath.Join(app, "c"), "https://example.invalid/o/gone", projectMatch{}},
		"t3 layout":                 {gone(".t3", "worktrees", "app", "id1"), "", projectMatch{app, whyLayout}},
		"t3 layout subdirectory":    {gone(".t3", "worktrees", "app", "id1", "sub"), "", projectMatch{app, whyLayout}},
		"t3 container":              {gone(".t3", "worktrees", "app"), "", projectMatch{}},
		"codex layout":              {gone(".codex", "worktrees", "id1", "api"), "", projectMatch{api, whyLayout}},
		"moved repository":          {gone("old", "api", ".claude", "worktrees", "id"), "", projectMatch{api, whyLayout}},
		"unknown name":              {gone(".t3", "worktrees", "nothing", "id"), "", projectMatch{}},
		"two repositories, one name": {
			gone(".t3", "worktrees", "twin", "id"), "", projectMatch{},
		},
		"layout against remote":  {gone(".t3", "worktrees", "app", "id2"), "https://example.invalid/o/api", projectMatch{}},
		"remote only":            {gone("anywhere", "x"), "ssh://git@example.invalid/o/API.git", projectMatch{api, whyRemote}},
		"remote of two clones":   {gone("anywhere", "y"), "https://example.invalid/o/copy", projectMatch{}},
		"no evidence below home": {gone("anywhere", "z"), "", projectMatch{}},
		"relative":               {"relative/dir", "", projectMatch{}},
	} {
		t.Run(name, func(t *testing.T) {
			record := store.WorkDirCount{Dir: test.dir, Messages: 1}
			if test.remote != "" {
				record.Rollout = writeRollout(t, filepath.Join(rollouts, strings.ReplaceAll(name, " ", "-")), test.dir, test.remote)
			}
			resolver := newProjectResolver(work, []store.WorkDirCount{{Dir: seen, Messages: 1}, record}, nil)
			if got := resolver.resolve(test.dir); got != test.want {
				t.Fatalf("resolve(%s) = %+v, want %+v", test.dir, got, test.want)
			}
		})
	}
}

func TestInferIgnoresARolloutOfAnotherDirectory(t *testing.T) {
	work := isolatedWorkspace(t)
	makeRepoWithOrigin(t, "https://example.invalid/o/app", work, "app")
	dir := filepath.Join(work, "gone")
	rollout := writeRollout(t, filepath.Join(work, "r.jsonl"), filepath.Join(work, "elsewhere"), "https://example.invalid/o/app")
	resolver := newProjectResolver(work, []store.WorkDirCount{{Dir: dir, Rollout: rollout}}, nil)
	if got := resolver.resolve(dir); got.root != "" {
		t.Fatalf("resolve = %+v", got)
	}
}

func TestParseProjectMappings(t *testing.T) {
	work := isolatedWorkspace(t)
	app, api := makeRepo(t, work, "app"), makeRepo(t, work, "api")
	sub := makeDir(t, app, "sub")
	for _, rules := range [][]string{
		{"/old"},
		{"=" + app},
		{"/old="},
		{"relative=" + app},
		{"/old=" + filepath.Join(work, "gone")},
		{"/old=" + sub},
		{"/old=" + app, "/old/=" + api},
	} {
		if _, err := parseProjectMappings(rules); err == nil {
			t.Errorf("rules %v were accepted", rules)
		}
	}
	mappings, err := parseProjectMappings([]string{"/old=" + app, "/old/api=~/work/api"})
	if err != nil || !slices.Equal(mappings, []projectMapping{{"/old/api", api}, {"/old", app}}) {
		t.Fatalf("mappings = %+v, %v", mappings, err)
	}
	resolver := newProjectResolver(work, nil, mappings)
	for dir, want := range map[string]string{"/old/api/x": api, "/old/apix": app, "/old": app, "/older": "", app: app} {
		if got := resolver.resolve(dir); got.root != want {
			t.Errorf("resolve(%s) = %+v, want %s", dir, got, want)
		}
	}
	if len(resolver.unusedMaps()) != 0 {
		t.Fatalf("unused = %v", resolver.unusedMaps())
	}
}

func TestRehomeExplainsInferenceAndAppliesMaps(t *testing.T) {
	work := isolatedWorkspace(t)
	app := makeRepo(t, work, "app")
	pool, lost := databaseOf(work), filepath.Join(work, "app-lost")
	seedPrompt(t, pool, "s1", filepath.Join(app, ".claude", "worktrees", "a"), "one")
	seedPrompt(t, pool, "s2", app, "two")
	seedPrompt(t, pool, "s3", filepath.Join(lost, "x"), "three")

	preview := runACM(t, pool, "", "rehome", "--map", "/nowhere="+app)
	for _, want := range []string{
		"why=below-repository:1,recorded:1", "why=unresolved:1", "movable=2", `unused map="/nowhere"`,
		fmt.Sprintf("unresolved from=%q dir=%q conversations=1", pool, filepath.Join(lost, "x")),
	} {
		if !strings.Contains(preview, want) {
			t.Errorf("preview lacks %q:\n%s", want, preview)
		}
	}
	mapped := runACM(t, pool, "", "rehome", "--apply", "--map", lost+"="+app)
	if !strings.Contains(mapped, "map:1") || strings.Contains(mapped, "unresolved") {
		t.Fatalf("map was not applied:\n%s", mapped)
	}
	assertStored(t, app, 3)
	assertStored(t, work, 0)
}
