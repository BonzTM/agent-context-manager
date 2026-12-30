package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/testutil"
)

const panicText = "FAKE captured text"

// faultyClock panics once, at its nth reading. The hook, the service, the store and
// the engine read the clock, also inside transactions, so a sweep over n reaches
// every layer.
type faultyClock struct {
	*testutil.FakeClock

	left int
}

func (c *faultyClock) Now() time.Time {
	if c.left--; c.left == 0 {
		panic(panicText)
	}
	return c.FakeClock.Now()
}

// runFaulty runs acm with a panic at the nth clock reading and reports whether it
// came that far.
func (h *hostSession) runFaulty(n int, stdin string, args ...string) (result acmResult, panicked bool) {
	h.t.Helper()
	faulty := &faultyClock{FakeClock: h.clock, left: n}
	a := newApp(faulty)
	root := newRootCmdWith(a)
	var stdout, stderr bytes.Buffer
	root.SetIn(strings.NewReader(stdin))
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	code := a.execute(h.t.Context(), root, append([]string{"--db", h.db}, args...))
	if strings.Contains(stderr.String()+stdout.String(), panicText) {
		h.t.Fatalf("n=%d: the panic value was printed: %s%s", n, stdout.String(), stderr.String())
	}
	return acmResult{code: code, stdout: strings.TrimSpace(stdout.String()), stderr: stderr.String()}, faulty.left <= 0
}

func (h *hostSession) rows() []string {
	h.t.Helper()
	messages := h.messages()
	rows := make([]string, 0, len(messages))
	for _, message := range messages {
		rows = append(rows, string(message.Role)+" "+message.Content)
	}
	return rows
}

type panicCase struct {
	agent  core.Agent
	event  string
	fields map[string]any
	line   func(h *hostSession) string
	silent string // the output that lets the host continue
}

func panicCases() map[string]panicCase {
	claude := func(h *hostSession) string { return h.claudeText("a1", "from the transcript") }
	codex := func(h *hostSession) string {
		return fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","id":"a1","role":"assistant","content":[{"type":"output_text","text":"from the transcript"}]}}`, h.stamp())
	}
	antigravity := func(h *hostSession) string {
		return fmt.Sprintf(`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"from the transcript"}`, h.stamp())
	}
	return map[string]panicCase{
		"claude prompt":      {core.AgentClaude, "UserPromptSubmit", map[string]any{"prompt": "hook message", "prompt_id": "p1"}, claude, ""},
		"claude stop":        {core.AgentClaude, "Stop", map[string]any{"last_assistant_message": "hook message", "prompt_id": "p1"}, claude, ""},
		"codex prompt":       {core.AgentCodex, "UserPromptSubmit", map[string]any{"prompt": "hook message", "turn_id": "p1"}, codex, ""},
		"antigravity prompt": {core.AgentAntigravity, "PreInvocation", map[string]any{"lastUserInput": "hook message", "initialNumSteps": 9}, antigravity, "{}"},
	}
}

func TestPanicNeverReachesTheHost(t *testing.T) {
	for name, test := range panicCases() {
		t.Run(name, func(t *testing.T) {
			stages := map[string]bool{}
			for n := 1; ; n++ {
				h := newHostSession(t, test.agent)
				h.write(test.line(h))
				payload := h.payload(test.fields)
				args := []string{"hook", "--agent", string(test.agent), "--event", test.event}
				result, panicked := h.runFaulty(n, payload, args...)
				if result.code != exitOK || result.stdout != test.silent {
					t.Fatalf("n=%d: exit %d, printed %q", n, result.code, result.stdout)
				}
				if !panicked {
					break
				}
				record := h.lastFailure()
				if record.Panic != "string" || !strings.Contains(record.Location, "faultyClock") {
					t.Fatalf("n=%d: record = %+v", n, record)
				}
				stages[record.Stage] = true
				if (record.Stage == "transcript" || record.Stage == "capture") && !slices.Contains(h.contents(), "hook message") {
					t.Fatalf("n=%d: a panic in step %s lost the hook's message: %q", n, record.Stage, h.contents())
				}
				// The host's next event finds a database that lacks and repeats nothing.
				h.acm(payload, args...)
				if got := h.contents(); !slices.Equal(got, []string{"from the transcript", "hook message"}) {
					t.Fatalf("n=%d: rows after the next hook = %q", n, got)
				}
				if h.query("PRAGMA integrity_check") != "ok" {
					t.Fatalf("n=%d: damaged database", n)
				}
			}
			if !stages["transcript"] || len(stages) < 2 {
				t.Fatalf("the sweep reached only %v", stages)
			}
		})
	}
}

// contents lists the stored texts, sorted, because a message that overtook its
// transcript in the same instant can come first.
func (h *hostSession) contents() []string {
	h.t.Helper()
	messages := h.messages()
	texts := make([]string, 0, len(messages))
	for _, message := range messages {
		texts = append(texts, message.Content)
	}
	slices.Sort(texts)
	return texts
}

func (h *hostSession) lastFailure() hookFailureRecord {
	h.t.Helper()
	content, err := os.ReadFile(filepath.Join(filepath.Dir(h.db), hookFailuresName))
	if err != nil {
		h.t.Fatal(err)
	}
	if strings.Contains(string(content), panicText) {
		h.t.Fatalf("the panic value was recorded: %s", content)
	}
	lines := strings.Split(strings.TrimSpace(string(content)), "\n")
	var record hookFailureRecord
	if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
		h.t.Fatal(err)
	}
	return record
}

func TestPanicOnOpenCode(t *testing.T) {
	const ingest = `{"agent":"opencode","session_id":"s1","messages":[{"role":"user","origin":"human","content":"hello","external_id":"m1"}]}`
	const request = `{"session_id":"s1","prompt":"where does the duplicate key decoder live","live_message_ids":["x"],"confirms_recovery":true}`
	commands := map[string]struct {
		stdin string
		args  []string
		codes []int
	}{
		"hook":    {`{"session_id":"s1","compact_summary":"short"}`, []string{"hook", "--agent", "opencode", "--event", "PostCompact"}, []int{exitOK}},
		"ingest":  {ingest, []string{"ingest"}, []int{exitFailure}},
		"context": {request, []string{"opencode-context"}, []int{exitOK, exitFailure}},
	}
	for name, command := range commands {
		t.Run(name, func(t *testing.T) {
			reached := false
			for n := 1; ; n++ {
				h := newHostSession(t, core.AgentOpenCode)
				if name != "ingest" {
					h.acm(ingest, "ingest")
				}
				if name == "context" {
					h.acm(`{"session_id":"s1","compact_summary":"short"}`, "hook", "--agent", "opencode", "--event", "PostCompact")
				}
				result, panicked := h.runFaulty(n, command.stdin, command.args...)
				if !panicked {
					break
				}
				reached = true
				if !slices.Contains(command.codes, result.code) {
					t.Fatalf("n=%d: exit %d; stderr: %s", n, result.code, result.stderr)
				}
				if result.code == exitOK && name == "context" {
					decodeOpenCodePlan(t, result.stdout) // still a complete plan
				} else if result.stdout != "" {
					t.Fatalf("n=%d: printed %q", n, result.stdout)
				}
				if result.code == exitFailure && !strings.Contains(result.stderr, "panic (string) at ") {
					t.Fatalf("n=%d: unclear error: %s", n, result.stderr)
				}
				h.acm(command.stdin, command.args...)
				if rows := h.rows(); !slices.Equal(rows, []string{"user hello"}) {
					t.Fatalf("n=%d: rows = %q", n, rows)
				}
			}
			if !reached {
				t.Fatal("no panic was injected")
			}
		})
	}
}

func TestPanicOutsideTheGuardLetsTheHostContinue(t *testing.T) {
	for _, test := range []struct {
		args       []string
		code       int
		wantStdout string
	}{
		{[]string{"hook", "--agent", "antigravity", "--event", "Stop"}, exitOK, "{}\n"},
		{[]string{"hook", "--agent", "codex", "--event", "Stop"}, exitOK, ""},
		{[]string{"grep", "hook"}, exitFailure, ""},
	} {
		a := newApp(core.SystemClock{})
		root := newRootCmdWith(a)
		root.PersistentPreRun, root.PersistentPreRunE = nil, nil
		root.PersistentPreRunE = panicBeforeRun
		var stdout, stderr bytes.Buffer
		root.SetOut(&stdout)
		root.SetErr(&stderr)
		if code := a.execute(t.Context(), root, test.args); code != test.code || stdout.String() != test.wantStdout || strings.Contains(stderr.String(), panicText) {
			t.Errorf("acm %q: exit %d, stdout %q, stderr %s", test.args, code, stdout.String(), stderr.String())
		}
	}
}

func TestDoctorNamesThePlaceOfAPanic(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := newHostSession(t, core.AgentCodex)
	h.runFaulty(1, `{"session_id":"s1"}`, "hook", "--agent", "codex", "--event", "Stop")
	if out := h.acm("", "doctor"); !strings.Contains(out, "with a panic (string) at internal/cli.(*faultyClock).Now") {
		t.Fatalf("doctor:\n%s", out)
	}
}

func TestRecoveryDuringCatchUpOmitsOldStatements(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	h.run("UserPromptSubmit", map[string]any{"prompt": humanRequest, "prompt_id": "p1"})
	for i := range 400 {
		h.write(h.claudeText(fmt.Sprintf("a%03d", i), fmt.Sprintf("statement %03d ", i)+strings.Repeat(fmt.Sprintf("w%d ", i), 1_000)))
	}
	h.write(h.claudeText("last", "The newest statement."))
	slow := steppingClock{FakeClock: h.clock, step: maxCatchUpTime}
	start := func() string {
		payload := h.payload(map[string]any{"source": "compact"})
		return injected(t, strings.TrimSpace(runRoot(t, newRootCmdWith(newApp(slow)), h.db, payload, "hook", "--agent", "claude-code", "--event", "SessionStart")))
	}
	h.write(fmt.Sprintf(`{"type":"system","subtype":"compact_boundary","timestamp":%q,"compactMetadata":{"preservedMessages":{"uuids":[]}}}`, h.stamp()))
	part := start()
	if !strings.Contains(part, "still reading the transcript") || !strings.Contains(part, humanRequest) || strings.Contains(part, "statement") && strings.Contains(part, "Earlier assistant") {
		t.Fatalf("block during catch-up:\n%.800s", part)
	}
	var full string
	for range 20 {
		if full = start(); full != "" {
			break
		}
	}
	if !strings.Contains(full, "The newest statement.") || strings.Contains(full, "still reading") {
		t.Fatalf("block after catch-up:\n%.800s", full)
	}
	if again := start(); again != "" {
		t.Fatalf("the complete block came twice:\n%.300s", again)
	}
}

func panicBeforeRun(*cobra.Command, []string) error { panic(panicText) }
