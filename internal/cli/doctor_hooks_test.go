package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/install"
)

func writeFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckClaudeHooks(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	settings := filepath.Join(home, ".claude", "settings.json")
	writeFixture(t, settings, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"other"}]}]}}`)
	if findings, err := checkClaudeHooks(project, home); err != nil || findings != nil {
		t.Fatalf("without acm: %v, %v", findings, err)
	}
	old := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"acm hook --agent claude-code --event Stop"}]}],` +
		`"SessionStart":[{"matcher":"startup","hooks":[{"type":"command","command":"acm hook --agent claude-code --event SessionStart"}]}]}}`
	writeFixture(t, settings, old)
	findings, err := checkClaudeHooks(project, home)
	if err != nil || len(findings) != len(agents.HookSpecs(core.AgentClaude))-1 {
		t.Fatalf("old installation: %v, %v", findings, err)
	}
	if !containsFinding(findings, "SessionStart ACM hook is missing; run 'acm init claude-code --global'") {
		t.Fatalf("a SessionStart hook without \"compact\" was accepted: %v", findings)
	}
	if _, err := install.Run(core.AgentClaude, home, true); err != nil {
		t.Fatal(err)
	}
	if findings, err := checkClaudeHooks(project, home); err != nil || len(findings) != 0 {
		t.Fatalf("after the upgrade: %v, %v", findings, err)
	}
	writeFixture(t, filepath.Join(project, ".claude", "settings.json"), "{broken")
	if _, err := checkClaudeHooks(project, home); err == nil {
		t.Fatal("a broken settings file gave no error")
	}
}

func TestCodexTrustWarning(t *testing.T) {
	home := t.TempDir()
	if _, err := install.Run(core.AgentCodex, home, true); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".codex")
	if got := codexTrustWarning(dir); !strings.Contains(got, "SessionStart") || !strings.Contains(got, "/hooks") {
		t.Fatalf("warning = %q", got)
	}
	var state strings.Builder
	for _, spec := range agents.HookSpecs(core.AgentCodex) {
		fmt.Fprintf(&state, "[hooks.state.%q]\ntrusted_hash = \"h\"\n", fmt.Sprintf("%s:%s:0:0", filepath.Join(dir, "hooks.json"), snakeCase(spec.Event)))
	}
	writeFixture(t, filepath.Join(dir, "config.toml"), state.String())
	if got := codexTrustWarning(dir); got != "" {
		t.Fatalf("warning for trusted hooks: %q", got)
	}
	writeFixture(t, filepath.Join(dir, "config.toml"), strings.Replace(state.String(), "trusted_hash = \"h\"\n", "trusted_hash = \"h\"\nenabled = false\n", 1))
	if got := codexTrustWarning(dir); !strings.Contains(got, "UserPromptSubmit.") {
		t.Fatalf("a disabled hook was not reported: %q", got)
	}
}

func TestCheckOpenCodePlugin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENCODE_CONFIG_DIR", filepath.Join(home, "opencode"))
	if findings, err := checkOpenCodePlugin(home); err != nil || findings != nil {
		t.Fatalf("not installed: %v, %v", findings, err)
	}
	if _, err := install.Run(core.AgentOpenCode, home, true); err != nil {
		t.Fatal(err)
	}
	if findings, err := checkOpenCodePlugin(home); err != nil || findings != nil {
		t.Fatalf("current: %v, %v", findings, err)
	}
	writeFixture(t, filepath.Join(home, "opencode", "plugins", "acm", "server.ts"), "// old")
	if findings, err := checkOpenCodePlugin(home); err != nil || len(findings) != 1 {
		t.Fatalf("outdated: %v, %v", findings, err)
	}
}

func TestDoctorReportsFailedHooks(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := newHostSession(t, core.AgentCodex)
	h.acm("{broken", "hook", "--agent", "codex", "--event", "Stop")
	if out := h.acm("", "doctor"); !strings.Contains(out, `1 hook(s) failed in the last 7 days`) || !strings.Contains(out, `codex Stop at`) || !strings.Contains(out, "status:         ok") {
		t.Fatalf("doctor:\n%s", out)
	}
	h.clock.Advance(hookFailuresReported + time.Second)
	if out := h.acm("", "doctor"); strings.Contains(out, "failed in the last") {
		t.Fatalf("an old failure is still reported:\n%s", out)
	}
}

func TestHookFailureRecordStaysSmall(t *testing.T) {
	path := filepath.Join(t.TempDir(), hookFailuresName)
	for range 2_000 {
		if err := appendHookFailure(path, hookFailureRecord{Agent: core.AgentCodex, Event: "Stop", Stage: "store"}); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 || info.Size() > maxHookFailuresBytes+200 || info.Mode().Perm() != 0o600 {
		t.Fatalf("info = %+v, %v", info, err)
	}
}

func TestOversizedHookPayloadIsARecordedFailure(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	h.acm("", "stats") // creates the state directory
	producer := &endlessSpace{}
	got := executeACM(t, producer, "--db", h.db, "hook", "--agent", "claude-code", "--event", "PostToolUse")
	if got.code != exitOK || got.stdout != "" || !strings.Contains(got.stderr, "exceeds 67108864 bytes") {
		t.Fatalf("result = %+v, want exit 0 and the cause on stderr", got)
	}
	if producer.read > 2*maxStdinBytes {
		t.Fatalf("read %d bytes", producer.read)
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(h.db), hookFailuresName))
	if err != nil {
		t.Fatal(err)
	}
	record := string(raw)
	if !strings.Contains(record, `"event":"PostToolUse","stage":"payload"`) {
		t.Fatalf("failure record = %q", record)
	}
}
