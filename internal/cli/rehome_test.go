package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/config"
	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/privacy"
	"github.com/bonztm/agent-context-manager/internal/store"
)

// isolatedWorkspace gives the test its own home and no inherited scope.
func isolatedWorkspace(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(config.EnvDBPath, "")
	t.Setenv(config.EnvClaudeProjectDir, "")
	return makeDir(t, home, "work")
}

func makeDir(t *testing.T, parts ...string) string {
	t.Helper()
	dir := filepath.Join(parts...)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	full := slices.Concat([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-C", dir}, args)
	cmd := exec.CommandContext(t.Context(), "git", full...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func makeRepo(t *testing.T, parts ...string) string {
	t.Helper()
	dir := makeDir(t, parts...)
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
	return dir
}

func databaseOf(root string) string {
	return filepath.Join(root, config.DirName, config.DBFileName)
}

func storedMessages(t *testing.T, dbPath string) int64 {
	t.Helper()
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		return 0
	}
	db, err := store.OpenReadOnly(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	stats, err := store.NewSQLite(db, core.SystemClock{}).Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return stats.Messages
}

func assertStored(t *testing.T, root string, want int64) {
	t.Helper()
	if got := storedMessages(t, databaseOf(root)); got != want {
		t.Fatalf("%s holds %d messages, want %d", root, got, want)
	}
}

func assertNoState(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, config.DirName)); !os.IsNotExist(err) {
		t.Fatalf("%s has its own state directory: %v", dir, err)
	}
}

func promptPayload(session, cwd, prompt string) string {
	return fmt.Sprintf(`{"session_id":%q,"cwd":%q,"prompt":%q,"turn_id":%q}`, session, cwd, prompt, prompt)
}

func TestHookPayloadSelectsTheProjectForEveryHost(t *testing.T) {
	work := isolatedWorkspace(t)
	repo := makeRepo(t, work, "repo")
	tree := filepath.Join(work, "tree")
	runGit(t, repo, "worktree", "add", "-q", tree)
	other := makeRepo(t, work, "other")
	t.Setenv(config.EnvClaudeProjectDir, other)
	t.Chdir(other)

	workspace := fmt.Sprintf(`{"conversationId":"ag","invocationNum":0,"initialNumSteps":1,"lastUserInput":"hello","workspacePaths":[%q],"cwd":%q}`, tree, other)
	notify := fmt.Sprintf(`{"thread-id":"cx2","turn-id":"t","cwd":%q,"input-messages":["hello"],"last-assistant-message":"hi"}`, tree)
	for index, host := range []struct {
		agent, event, payload string
		stored                int64
	}{
		{"claude-code", "UserPromptSubmit", promptPayload("cl", tree, "hello"), 1},
		{"codex", "UserPromptSubmit", promptPayload("cx", tree, "hello"), 2},
		{"codex", "agent-turn-complete", notify, 4},
		{"opencode", "UserPromptSubmit", promptPayload("oc", tree, "hello"), 5},
		{"antigravity", "PreInvocation", workspace, 6},
	} {
		runACMWithoutDBFlag(t, host.payload, "hook", "--agent", host.agent, "--event", host.event)
		if got := storedMessages(t, databaseOf(repo)); got != host.stored {
			t.Fatalf("case %d (%s %s): repository holds %d messages, want %d", index, host.agent, host.event, got, host.stored)
		}
	}
	assertNoState(t, tree)
	assertNoState(t, other)
}

func TestHookWithoutUsableDirectoryUsesTheEnvironment(t *testing.T) {
	work := isolatedWorkspace(t)
	repo := makeRepo(t, work, "repo")
	t.Setenv(config.EnvClaudeProjectDir, repo)
	t.Chdir(work)
	for index, cwd := range []string{"", "relative", filepath.Join(work, "gone")} {
		runACMWithoutDBFlag(t, promptPayload("s", cwd, fmt.Sprint("p", index)), "hook", "--agent", "claude-code", "--event", "UserPromptSubmit")
	}
	assertStored(t, repo, 3)
	assertNoState(t, work)
}

func TestSessionKeepsItsDatabaseInsideARepository(t *testing.T) {
	work := isolatedWorkspace(t)
	repo, other := makeRepo(t, work, "repo"), makeRepo(t, work, "other")
	for index, cwd := range []string{repo, makeDir(t, repo, "a", "b"), other} {
		runACMWithoutDBFlag(t, promptPayload("s", cwd, fmt.Sprint("p", index)), "hook", "--agent", "claude-code", "--event", "UserPromptSubmit")
	}
	assertStored(t, repo, 2)
	assertStored(t, other, 1) // moving to another repository starts capture there
}

func TestIngestAndOpenCodeContextShareTheWorktreeDatabase(t *testing.T) {
	work := isolatedWorkspace(t)
	repo := makeRepo(t, work, "repo")
	tree := filepath.Join(work, "tree")
	runGit(t, repo, "worktree", "add", "-q", tree)
	t.Chdir(tree) // the plugin runs acm in the OpenCode location
	runACMWithoutDBFlag(t, `{"agent":"opencode","session_id":"s","messages":[{"role":"user","content":"hello","external_id":"m1"}]}`, "ingest")
	plan := decodeOpenCodePlan(t, runACMWithoutDBFlag(t, `{"session_id":"s","prompt":"hello"}`, "opencode-context"))
	if len(plan.FreshMessageIDs) != 1 {
		t.Fatalf("plan does not see the ingested message: %+v", plan)
	}
	assertStored(t, repo, 1)
	assertNoState(t, tree)
}

func TestWorktreeAndMainPoliciesBothApply(t *testing.T) {
	work := isolatedWorkspace(t)
	repo := makeRepo(t, work, "repo")
	tree := filepath.Join(work, "tree")
	runGit(t, repo, "worktree", "add", "-q", tree)
	for dir, rule := range map[string]string{repo: "main-*", tree: "tree-*", work: "pool-*"} {
		if err := os.WriteFile(filepath.Join(dir, privacy.FileName), []byte(`ignore_sessions = ["`+rule+"\"]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, session := range []string{"main-1", "tree-1", "pool-1", "kept"} {
		runACMWithoutDBFlag(t, promptPayload(session, tree, "hello"), "hook", "--agent", "codex", "--event", "UserPromptSubmit")
	}
	assertStored(t, repo, 1)
}

// seedPrompt stores a prompt the way an older release did, in a fixed database.
func seedPrompt(t *testing.T, dbPath, session, cwd, prompt string) {
	t.Helper()
	runACM(t, dbPath, promptPayload(session, cwd, prompt), "hook", "--agent", "claude-code", "--event", "UserPromptSubmit")
}

func TestRehomeSplitsAPooledDatabase(t *testing.T) {
	work := isolatedWorkspace(t)
	one, two := makeRepo(t, work, "one"), makeRepo(t, work, "two#2")
	plain := makeDir(t, work, "plain")
	pool := databaseOf(work)
	seedPrompt(t, pool, "s1", makeDir(t, one, "sub"), "alpha-text")
	seedPrompt(t, pool, "s1", two, "one visit elsewhere")
	seedPrompt(t, pool, "s1", one, "alpha again")
	seedPrompt(t, pool, "s2", two, "beta-text")
	seedPrompt(t, pool, "s3", plain, "gamma-text")
	seedPrompt(t, pool, "s4", filepath.Join(work, "deleted"), "delta-text")
	runACM(t, pool, `{"agent":"opencode","session_id":"s5","messages":[{"role":"user","content":"epsilon-text"}]}`, "ingest")

	preview := runACM(t, pool, "", "rehome")
	if !strings.Contains(preview, "mode=dry-run movable=2") || strings.Contains(preview, "-text") {
		t.Fatalf("unexpected preview:\n%s", preview)
	}
	assertNoState(t, one)
	assertStored(t, work, 7)
	if doctor := runACM(t, pool, "", "doctor"); !strings.Contains(doctor, "2 conversation(s) here started in 2 other project(s)") {
		t.Fatalf("doctor does not warn about the pool:\n%s", doctor)
	}

	const remains = "still holds the moved text in free pages"
	if copied := runACM(t, pool, "", "rehome", "--apply", "--keep-source"); strings.Contains(copied, remains) {
		t.Fatalf("a copy removes nothing:\n%s", copied)
	}
	moved := runACM(t, pool, "", "rehome", "--apply")
	if strings.Count(moved, remains) != 1 || !strings.Contains(moved, "scrub --apply") || !strings.Contains(moved, "not overwritten") {
		t.Fatalf("the output does not name the remains once:\n%s", moved)
	}
	assertStored(t, work, 3)
	assertStored(t, one, 3)
	assertStored(t, two, 1)
	if again := runACM(t, pool, "", "rehome", "--apply"); strings.Contains(again, "done ") || strings.Contains(again, remains) {
		t.Fatalf("second run moved something:\n%s", again)
	}
	t.Chdir(one)
	if found := runACMWithoutDBFlag(t, "", "grep", "alpha"); strings.Count(found, "msg_") != 2 {
		t.Fatalf("moved text is not searchable:\n%s", found)
	}
	if doctor := runACMWithoutDBFlag(t, "", "doctor"); !strings.Contains(doctor, "status:         ok") || strings.Contains(doctor, "warning:") {
		t.Fatalf("target is not healthy:\n%s", doctor)
	}
}

func TestRehomeImportsStrandedWorktreeDatabases(t *testing.T) {
	work := isolatedWorkspace(t)
	repo := makeRepo(t, work, "repo")
	tree := filepath.Join(work, "tree")
	runGit(t, repo, "worktree", "add", "-q", tree)
	seedPrompt(t, databaseOf(tree), "s1", tree, "one")
	runACM(t, databaseOf(tree), `{"agent":"opencode","session_id":"s2","messages":[{"role":"user","content":"no directory"}]}`, "ingest")
	t.Chdir(tree)
	if doctor := runACMWithoutDBFlag(t, "", "doctor"); !strings.Contains(doctor, "1 stranded database(s) hold 2 conversation(s)") {
		t.Fatalf("doctor does not warn about the worktree:\n%s", doctor)
	}
	runACMWithoutDBFlag(t, "", "rehome", "--apply")
	assertStored(t, repo, 2)
	assertStored(t, tree, 0)
	if doctor := runACMWithoutDBFlag(t, "", "doctor"); strings.Contains(doctor, "warning:") {
		t.Fatalf("doctor still warns:\n%s", doctor)
	}
}

func TestRehomeImportsTheFileATruncatedPathCreated(t *testing.T) {
	work := isolatedWorkspace(t)
	repo := makeRepo(t, work, "c#app")
	legacy := filepath.Join(work, "c") // what older releases opened for c#app
	seedPrompt(t, legacy, "s1", repo, "one")
	t.Chdir(repo)
	runACMWithoutDBFlag(t, "", "stats")
	runACMWithoutDBFlag(t, "", "rehome", "--apply")
	assertStored(t, repo, 1)
	if got := storedMessages(t, legacy); got != 0 {
		t.Fatalf("truncated file still holds %d messages", got)
	}
}

func TestRehomeReportsConflictsAsFailure(t *testing.T) {
	work := isolatedWorkspace(t)
	repo := makeRepo(t, work, "repo")
	for dbPath, content := range map[string]string{databaseOf(work): "first", databaseOf(repo): "second"} {
		payload, err := json.Marshal(ingestPayload{Agent: string(core.AgentCodex), SessionID: "s", Messages: []ingestMessagePayload{
			{Role: "user", Content: content, ExternalID: "m", Raw: fmt.Sprintf(`{"cwd":%q}`, repo)},
		}})
		if err != nil {
			t.Fatal(err)
		}
		runACM(t, dbPath, string(payload), "ingest")
	}
	root := newRootCmd()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"--db", databaseOf(work), "rehome", "--apply"})
	if err := root.ExecuteContext(context.Background()); err == nil || !strings.Contains(out.String(), "conflicts=1") {
		t.Fatalf("conflict was not reported: %v\n%s", err, out.String())
	}
	assertStored(t, work, 1)
	assertStored(t, repo, 1)
}

func TestAssignProject(t *testing.T) {
	resolve := func(dir string) projectMatch {
		return map[string]projectMatch{"/a": {"A", "recorded"}, "/a/sub": {"A", "below-repository"}, "/b": {"B", "recorded"}}[dir]
	}
	for name, test := range map[string]struct {
		dirs []store.WorkDirCount
		want string
	}{
		"none":                {nil, ""},
		"majority by project": {[]store.WorkDirCount{{Dir: "/b", Messages: 3}, {Dir: "/a", Messages: 2}, {Dir: "/a/sub", Messages: 2}}, "A"},
		"tie goes to first":   {[]store.WorkDirCount{{Dir: "/b", Messages: 1}, {Dir: "/a", Messages: 1}}, "B"},
		"mostly deleted":      {[]store.WorkDirCount{{Dir: "/a", Messages: 1}, {Dir: "/gone", Messages: 5}}, ""},
	} {
		if got := assignProject(test.dirs, resolve); got.root != test.want || (name == "majority by project" && got.why != "below-repository+recorded") {
			t.Errorf("%s: got %+v, want %q", name, got, test.want)
		}
	}
}
