package cli

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/core"
)

func TestExitCodes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tests := []struct {
		name string
		args []string
		want int
	}{
		{"success", []string{"stats"}, exitOK},
		{"help", []string{"grep", "--help"}, exitOK},
		{"no command", nil, exitOK},
		{"not found", []string{"expand", "sum_missing"}, exitFailure},
		{"rejected input", []string{"ingest"}, exitFailure},
		{"unknown command", []string{"grpe", "x"}, exitUsage},
		{"unknown subcommand", []string{"storage", "upgrde"}, exitUsage},
		{"unknown flag", []string{"stats", "--nope"}, exitUsage},
		{"unknown global flag", []string{"--nope", "stats"}, exitUsage},
		{"missing flag value", []string{"grep", "x", "--limit"}, exitUsage},
		{"flag value of another type", []string{"grep", "x", "--limit", "many"}, exitUsage},
		{"missing argument", []string{"expand"}, exitUsage},
		{"too many arguments", []string{"stats", "x"}, exitUsage},
		{"log level", []string{"--log-level", "loud", "stats"}, exitUsage},
		{"init agent", []string{"init", "nobody"}, exitUsage},
		{"prune range", []string{"prune", "--older-than", "-1h"}, exitUsage},
		{"scrub combination", []string{"scrub", "--backup", "x"}, exitUsage},
		{"backfill range", []string{"backfill", "--max-transcripts", "0"}, exitUsage},
		{"backfill agent", []string{"backfill", "--agent", "opencode"}, exitUsage},
		{"carry-over range", []string{"carry-over", "a", "b", "--max-summaries", "0"}, exitUsage},
		{"compact summarizer", []string{"compact", "--summarizer", "nobody"}, exitUsage},
		{"compact budget", []string{"compact", "--soft-fraction", "7"}, exitUsage},
		{"compact combination", []string{"compact", "--max-upgrades", "3"}, exitUsage},
		{"rehome rule", []string{"rehome", "--map", "x"}, exitUsage},
		{"map paths", []string{"map"}, exitUsage},
		{"map processor", []string{"map", "--input", "a", "--output", "b", "--processor", "nobody"}, exitUsage},
		{"map limit", []string{"map", "--input", "a", "--output", "b", "--concurrency", "999"}, exitUsage},
		{"map same file", []string{"map", "--input", "a", "--output", "a"}, exitUsage},
		{"map agent limit", []string{"map", "--input", "a", "--output", "b", "--processor", "codex-agent", "--max-turns", "9999"}, exitUsage},
		{"map missing input", []string{"map", "--input", filepath.Join(t.TempDir(), "none"), "--output", "b"}, exitFailure},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("ACM_DB", filepath.Join(t.TempDir(), "acm.db"))
			got := executeACM(t, strings.NewReader(""), test.args...)
			if got.code != test.want {
				t.Fatalf("acm %q exited %d, want %d; stderr: %s", test.args, got.code, test.want, got.stderr)
			}
			if (got.stderr != "") != (test.want != exitOK) {
				t.Fatalf("acm %q wrote %q to stderr", test.args, got.stderr)
			}
		})
	}
}

// A wrong level in the environment is no wrong use of the command line.
func TestWrongLogLevelInTheEnvironmentIsAFailure(t *testing.T) {
	t.Setenv("ACM_LOG_LEVEL", "loud")
	got := executeACM(t, strings.NewReader(""), "--db", filepath.Join(t.TempDir(), "acm.db"), "stats")
	if got.code != exitFailure {
		t.Fatalf("exit code = %d, want %d", got.code, exitFailure)
	}
}

func hookEvents(agent core.Agent) []string {
	events := []string{
		agents.EventUserPromptSubmit, agents.EventPreInvocation, agents.EventPostToolUse, agents.EventPostToolUseFailure,
		agents.EventStop, agents.EventSubagentStop, agents.EventPreCompact, agents.EventPostCompact,
		agents.EventSessionStart, agents.EventTurnComplete, "AnEventOfANewerHost",
	}
	for _, spec := range agents.HookSpecs(agent) {
		if !slices.Contains(events, spec.Event) {
			events = append(events, spec.Event)
		}
	}
	return events
}

// Exit status 2 from a hook blocks the prompt or the end of the turn in Claude Code
// and Codex, and also the compaction in Claude Code.
func TestHookNeverExitsWithTheBlockingStatus(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "acm.db")
	for _, agent := range []core.Agent{core.AgentClaude, core.AgentCodex, core.AgentOpenCode, core.AgentAntigravity} {
		for _, event := range hookEvents(agent) {
			valid := []string{"hook", "--agent", string(agent), "--event", event}
			with := func(extra ...string) []string { return slices.Concat(valid, extra) }
			wrong := map[string][]string{
				"unknown flag":            with("--nope"),
				"unknown flag with value": with("--nope", "x"),
				"flag of another type":    with("--recall", "many"),
				"flag out of range":       with("--recall", "99"),
				"missing flag value":      with("--recall"),
				"too many arguments":      with("{}", "{}"),
				"unknown log level":       with("--log-level", "loud"),
				"unknown flag before":     slices.Concat([]string{"--nope"}, valid),
				"unknown agent":           {"hook", "--agent", "nobody", "--event", event},
				"no agent":                {"hook", "--event", event},
				"no event":                {"hook", "--agent", string(agent)},
			}
			for name, args := range wrong {
				got := executeACM(t, strings.NewReader("{}"), slices.Concat([]string{"--db", dbPath}, args)...)
				if got.code != exitFailure {
					t.Errorf("%s: acm %q exited %d, want %d", name, args, got.code, exitFailure)
				}
			}
			for _, payload := range []string{"", "{", "[]", "{}"} {
				got := executeACM(t, strings.NewReader(payload), slices.Concat([]string{"--db", dbPath}, valid)...)
				if got.code != exitOK {
					t.Errorf("payload %q: acm %q exited %d, want %d", payload, valid, got.code, exitOK)
				}
			}
		}
	}
}

func TestPanicIsAFailure(t *testing.T) {
	a := newApp(core.SystemClock{})
	root := newRootCmdWith(a)
	var stderr strings.Builder
	root.SetErr(&stderr)
	root.AddCommand(&cobra.Command{Use: "boom", Run: func(*cobra.Command, []string) { panic("FAKE captured text") }})
	code := a.execute(t.Context(), root, []string{"--db", filepath.Join(t.TempDir(), "acm.db"), "boom"})
	if code != exitFailure || !strings.Contains(stderr.String(), "panic (string) at internal/cli.TestPanicIsAFailure") || strings.Contains(stderr.String(), "FAKE") {
		t.Fatalf("exit code = %d, stderr = %q; Go's own status 2 would mean wrong usage", code, stderr.String())
	}
}
