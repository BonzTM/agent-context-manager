package summarize

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

func TestExecRunnerRejectsOversizedOutput(t *testing.T) {
	skipWithoutShell(t)
	started := time.Now()
	out, err := execRunner(context.Background(), []string{"sh", "-c", "yes"}, "", execLimits{timeout: 30 * time.Second, maxOutput: 4096})
	if !errors.Is(err, ErrModelOutputTooLarge) || out != "" {
		t.Fatalf("out=%d bytes err=%v, want ErrModelOutputTooLarge", len(out), err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("an endless writer was stopped only after %s", elapsed)
	}
}

func TestExecRunnerAcceptsOutputAtTheLimit(t *testing.T) {
	skipWithoutShell(t)
	out, err := execRunner(context.Background(), []string{"sh", "-c", "printf 12345678"}, "", execLimits{timeout: 5 * time.Second, maxOutput: 8})
	if err != nil || out != "12345678" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

// The stubs record what a nested CLI would see. A prompt larger than Linux's
// 128 KiB limit for one argument proves that it does not travel in argv.
func TestNestedCallsAreIsolatedAndPromptUsesStdin(t *testing.T) {
	skipWithoutShell(t)
	bin, record := t.TempDir(), t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("ACM_STUB_RECORD", record)
	const stub = "#!/bin/sh\nname=$(basename \"$0\")\nprintf '%s\\n' \"$@\" > \"$ACM_STUB_RECORD/$name.argv\"\ncat > \"$ACM_STUB_RECORD/$name.stdin\"\npwd > \"$ACM_STUB_RECORD/$name.cwd\"\necho summary\n"
	required := map[string][]string{
		"claude": {"--safe-mode", "--no-session-persistence", "--strict-mcp-config", "--disable-slash-commands", "--tools"},
		"codex":  {"--ephemeral", "--ignore-user-config", "--ignore-rules", "--disable", "hooks", "--sandbox", "read-only", "-"},
	}
	marker := strings.Repeat("payload-marker ", 20_000)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("working directory: %v", err)
	}
	for name, flags := range required {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(stub), 0o700); err != nil {
			t.Fatalf("write stub: %v", err)
		}
		summarizer := map[string]*CLISummarizer{"claude": Claude(ExecRunner, Deterministic{}), "codex": Codex(ExecRunner, Deterministic{})}[name]
		out, err := summarizer.Summarize(context.Background(), core.SummarizeInput{Kind: core.SummaryLeaf, Sources: userSources(marker), TargetTokens: 100})
		if err != nil || out.Quality != core.QualityModel {
			t.Fatalf("%s: result %+v err=%v", name, out, err)
		}
		argv := strings.Split(readRecord(t, record, name+".argv"), "\n")
		for _, flag := range flags {
			if !slices.Contains(argv, flag) {
				t.Errorf("%s argv lacks %s: %q", name, flag, argv)
			}
		}
		if strings.Contains(strings.Join(argv, " "), "payload-marker") || !strings.Contains(readRecord(t, record, name+".stdin"), "payload-marker") {
			t.Errorf("%s prompt was not passed on stdin only", name)
		}
		if got := strings.TrimSpace(readRecord(t, record, name+".cwd")); got == cwd || got == "" {
			t.Errorf("%s ran in the project directory %q", name, got)
		}
	}
}

func readRecord(t *testing.T, dir, name string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	return string(content)
}

func skipWithoutShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("stub CLI is a POSIX shell script")
	}
}

func TestPromptEchoNeverReachesAnError(t *testing.T) {
	skipWithoutShell(t)
	const prompt = "line one of the talk\nthe secret plan is to rename the module\n"
	for name, test := range map[string]struct{ script, want string }{
		"plain echo":       {"cat >&2; exit 3", "withheld"},
		"prefixed echo":    {"sed 's/^/user> /' >&2; exit 3", "withheld"},
		"huge echo":        {"cat >/dev/null; yes 'the secret plan is to rename the module' | head -n 20000 >&2; exit 3", "withheld"},
		"reason after it":  {"cat >&2; echo 'usage limit reached' >&2; exit 3", "usage limit reached"},
		"very long reason": {"cat >/dev/null; printf 'x%.0s' $(seq 5000) >&2; exit 3", "xxx…"},
		"silent":           {"exit 3", "exit status 3"},
	} {
		_, runErr := execRunner(t.Context(), []string{"sh", "-c", test.script}, prompt, execLimits{timeout: 10 * time.Second, maxOutput: 1024})
		streamErr := ExecJSONLines(t.Context(), []string{"sh", "-c", test.script}, prompt, 10*time.Second, 5, 1024, func([]byte) error { return nil })
		for _, err := range []error{runErr, streamErr} {
			if err == nil || !strings.Contains(err.Error(), test.want) || !strings.Contains(err.Error(), "exit status 3") {
				t.Errorf("%s: error = %.300v, want exit status and %q", name, err, test.want)
				continue
			}
			if strings.Contains(err.Error(), "secret plan") || strings.Contains(err.Error(), "line one") || len(err.Error()) > 400 {
				t.Errorf("%s: error carries conversation text or is too long: %.300v", name, err)
			}
		}
	}
}
