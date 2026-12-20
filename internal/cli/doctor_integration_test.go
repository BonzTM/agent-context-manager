package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckCodexFilesHealthy(t *testing.T) {
	home := t.TempDir()
	installHealthyCodexFixture(t, home)

	report, err := checkCodexFiles(home)
	if err != nil {
		t.Fatalf("check Codex files: %v", err)
	}
	if !report.CodexDetected || len(report.Findings) != 0 || report.Executable == "" {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestCheckCodexFilesRejectsNestedNotify(t *testing.T) {
	home := t.TempDir()
	installHealthyCodexFixture(t, home)
	config := "[hooks.state]\nnotify = [\"acm\", \"hook\", \"--agent\", \"codex\", \"--event\", \"agent-turn-complete\"]\n"
	if err := os.WriteFile(filepath.Join(home, ".codex", "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	report, err := checkCodexFiles(home)
	if err != nil {
		t.Fatalf("check Codex files: %v", err)
	}
	if !containsFinding(report.Findings, "top-level ACM notify") {
		t.Fatalf("nested notify findings = %+v", report.Findings)
	}
}

func TestDoctorReturnsErrorForNestedNotify(t *testing.T) {
	home := t.TempDir()
	installHealthyCodexFixture(t, home)
	t.Setenv("HOME", home)
	config := "[hooks.state]\nnotify = [\"acm\", \"hook\", \"--agent\", \"codex\", \"--event\", \"agent-turn-complete\"]\n"
	if err := os.WriteFile(filepath.Join(home, ".codex", "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	root := newRootCmd()
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&output)
	root.SetArgs([]string{"--db", filepath.Join(t.TempDir(), "acm.db"), "doctor"})
	if err := root.ExecuteContext(context.Background()); err == nil {
		t.Fatal("doctor accepted nested Codex notify")
	}
	if !strings.Contains(output.String(), "PROBLEMS FOUND") {
		t.Fatalf("doctor output = %q", output.String())
	}
}

func TestDoctorDetectsCodexAssistantRoleGap(t *testing.T) {
	home := t.TempDir()
	installHealthyCodexFixture(t, home)
	t.Setenv("HOME", home)
	dbPath := filepath.Join(t.TempDir(), "acm.db")
	payload := `{"agent":"codex","session_id":"gap","messages":[{"role":"user","content":"uncaptured answer","external_id":"turn-1:input:0"}]}`
	runACM(t, dbPath, payload, "ingest")

	root := newRootCmd()
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&output)
	root.SetArgs([]string{"--db", dbPath, "doctor"})
	if err := root.ExecuteContext(context.Background()); err == nil {
		t.Fatal("doctor accepted a Codex conversation with no assistant rows")
	}
	if !strings.Contains(output.String(), "assistant=0") {
		t.Fatalf("doctor output = %q", output.String())
	}
}

func installHealthyCodexFixture(t *testing.T, home string) {
	t.Helper()
	codexDir := filepath.Join(home, ".codex")
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "acm"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	config := "notify = [\"acm\", \"hook\", \"--agent\", \"codex\", \"--event\", \"agent-turn-complete\"]\n"
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	hooks := `{"hooks":{"UserPromptSubmit":[{"hooks":[{"command":"acm hook --agent codex --event UserPromptSubmit"}]}],"PostToolUse":[{"hooks":[{"command":"acm hook --agent codex --event PostToolUse"}]}],"Stop":[{"hooks":[{"command":"acm hook --agent codex --event Stop"}]}]}}`
	if err := os.WriteFile(filepath.Join(codexDir, "hooks.json"), []byte(hooks), 0o600); err != nil {
		t.Fatal(err)
	}
}

func containsFinding(findings []string, want string) bool {
	for _, finding := range findings {
		if strings.Contains(finding, want) {
			return true
		}
	}
	return false
}

func TestDoctorAntigravityHealthyAndRoleGap(t *testing.T) {
	home := t.TempDir()
	installHealthyAntigravityFixture(t, home)
	t.Setenv("HOME", home)
	dbPath := filepath.Join(t.TempDir(), "acm.db")

	// Healthy setup with no role gaps must succeed.
	root := newRootCmd()
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&output)
	root.SetArgs([]string{"--db", dbPath, "doctor"})
	if err := root.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("doctor failed on healthy Antigravity setup: %v\n%s", err, output.String())
	}
	if !strings.Contains(output.String(), "antigravity:") {
		t.Fatalf("doctor output missing antigravity summary:\n%s", output.String())
	}

	// Add an Antigravity conversation with a user prompt and no assistant turn -> doctor must flag it.
	payload := `{"agent":"antigravity","session_id":"ag-gap","messages":[{"role":"user","content":"uncaptured reply","external_id":"antigravity:step:1:input:0"}]}`
	runACM(t, dbPath, payload, "ingest")

	root2 := newRootCmd()
	var output2 bytes.Buffer
	root2.SetOut(&output2)
	root2.SetErr(&output2)
	root2.SetArgs([]string{"--db", dbPath, "doctor"})
	if err := root2.ExecuteContext(context.Background()); err == nil {
		t.Fatalf("doctor accepted Antigravity conversation with no assistant rows:\n%s", output2.String())
	}
	if !strings.Contains(output2.String(), "Antigravity conversation(s) have prompts but no assistant capture") {
		t.Fatalf("doctor output missing Antigravity role gap finding:\n%s", output2.String())
	}
}

func TestCheckAntigravityHooksFlagsMissingAndDisabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks.json")
	content := `{"acm":{"enabled":false,"PreInvocation":[{"type":"command","command":"acm hook --agent antigravity --event PreInvocation"}]}}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	detected, findings, err := inspectAntigravityHooksFile(path)
	if err != nil {
		t.Fatalf("inspectAntigravityHooksFile: %v", err)
	}
	if !detected {
		t.Fatal("expected acm hook block to be detected")
	}
	for _, want := range []string{"disabled", "PostToolUse", "Stop"} {
		if !containsFinding(findings, want) {
			t.Fatalf("findings %+v missing %q", findings, want)
		}
	}
}

func TestDoctorAntigravityProjectHooksSucceedWithoutGlobalConfig(t *testing.T) {
	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "acm"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	projectRoot := t.TempDir()
	agentsDir := filepath.Join(projectRoot, ".agents")
	if err := os.MkdirAll(agentsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hooks := `{"acm":{"PreInvocation":[{"type":"command","command":"acm hook --agent antigravity --event PreInvocation"}],"PostToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"acm hook --agent antigravity --event PostToolUse"}]}],"Stop":[{"type":"command","command":"acm hook --agent antigravity --event Stop"}]}}`
	if err := os.WriteFile(filepath.Join(agentsDir, "hooks.json"), []byte(hooks), 0o600); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(projectRoot, ".acm", "acm.db")
	payload := `{"agent":"antigravity","session_id":"ag-proj","messages":[{"role":"user","content":"hello","external_id":"antigravity:step:1:input:0"},{"role":"assistant","content":"hi","external_id":"antigravity:step:2"}]}`
	runACM(t, dbPath, payload, "ingest")

	root := newRootCmd()
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&output)
	root.SetArgs([]string{"--db", dbPath, "doctor"})
	if err := root.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("doctor failed with valid project-level Antigravity hooks: %v\n%s", err, output.String())
	}
	if !strings.Contains(output.String(), "antigravity:") {
		t.Fatalf("doctor output missing antigravity summary:\n%s", output.String())
	}
}

func TestDoctorAntigravityReportsMissingHooksWhenNeitherProjectNorGlobalExists(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	projectRoot := t.TempDir()
	dbPath := filepath.Join(projectRoot, ".acm", "acm.db")
	payload := `{"agent":"antigravity","session_id":"ag-missing","messages":[{"role":"user","content":"hello","external_id":"antigravity:step:1:input:0"},{"role":"assistant","content":"hi","external_id":"antigravity:step:2"}]}`
	runACM(t, dbPath, payload, "ingest")

	root := newRootCmd()
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&output)
	root.SetArgs([]string{"--db", dbPath, "doctor"})
	if err := root.ExecuteContext(context.Background()); err == nil {
		t.Fatalf("doctor succeeded despite missing both project and global Antigravity hooks:\n%s", output.String())
	}
	if !strings.Contains(output.String(), ".agents/hooks.json or ~/.gemini/config/hooks.json") {
		t.Fatalf("doctor output missing expected hook locations:\n%s", output.String())
	}
}

func installHealthyAntigravityFixture(t *testing.T, home string) {
	t.Helper()
	cfgDir := filepath.Join(home, ".gemini", "config")
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "acm"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	hooks := `{"acm":{"PreInvocation":[{"type":"command","command":"acm hook --agent antigravity --event PreInvocation"}],"PostToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"acm hook --agent antigravity --event PostToolUse"}]}],"Stop":[{"type":"command","command":"acm hook --agent antigravity --event Stop"}]}}`
	if err := os.WriteFile(filepath.Join(cfgDir, "hooks.json"), []byte(hooks), 0o600); err != nil {
		t.Fatal(err)
	}
}
