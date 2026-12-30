package install

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeAcm records each invocation as "<args>\t<stdin>" and answers
// opencode-context with a fixed plan, whose recovery text ends with its receipt, and
// PreCompact with guidance. It fails when the plugin lets another
// project's CLAUDE_PROJECT_DIR through or runs it outside the location.
const fakeAcm = `#!/bin/sh
if [ -n "$CLAUDE_PROJECT_DIR" ] || [ "$(basename "$PWD")" != project ]; then exit 3; fi
input=$(cat)
printf '%s\t%s\n' "$*" "$input" >> "$ACM_FAKE_LOG"
case "$input" in *'"recovery_receipt":{"epoch":7}'*) : > "$ACM_FAKE_LOG.claimed"; exit 0 ;; esac
if [ "$1" = "opencode-context" ]; then
  if [ -e "$ACM_FAKE_LOG.claimed" ]; then sed 's/"recovery_text":"[^"]*","recovery_receipt":{[^}]*},//' "$ACM_FAKE_PLAN"; else cat "$ACM_FAKE_PLAN"; fi
fi
case "$*" in *PreCompact) echo "Notes for the summary" ;; esac
`

const fakePlan = `{"version":1,"fresh_tail_messages":2,"fresh_message_ids":["msg_old_fresh:text:1"],` +
	`"summary_refs":["sum_1"],"archive_placeholder":"[Archived by acm: sum_1]","summary_text":"summary of old turns",` +
	`"recall_text":"<acm-recall>hit</acm-recall>","recovery_text":"<acm-recovery>was doing</acm-recovery>","recovery_receipt":{"epoch":7},"resume_note":"[Archived by acm: resume note]"}`

type replayCall struct {
	args  string
	input string
}

type replayOutput struct {
	Request struct {
		System   []map[string]any `json:"system"`
		Messages []struct {
			ID      string           `json:"id"`
			Role    string           `json:"role"`
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	} `json:"request"`
	Recoveries []int `json:"recoveries"`
	Compaction struct {
		System []map[string]any `json:"system"`
	} `json:"compaction"`
}

// runReplay executes the embedded plugin under Bun against the recorded events
// with a fake acm on PATH, returning the recorded acm calls and hook output.
func runReplay(t *testing.T) ([]replayCall, replayOutput) {
	t.Helper()
	return runReplayWith(t, fakePlan)
}

func runReplayWith(t *testing.T, plan string) ([]replayCall, replayOutput) {
	t.Helper()
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "bin")
	writeTestFile(t, filepath.Join(bin, "acm"), fakeAcm, 0o755)
	logPath, planPath := filepath.Join(tmp, "calls.log"), filepath.Join(tmp, "plan.json")
	writeTestFile(t, planPath, plan, 0o644)
	out := replay(t, tmp, bin, "ACM_FAKE_LOG="+logPath, "ACM_FAKE_PLAN="+planPath, "CLAUDE_PROJECT_DIR="+tmp)
	return readCalls(t, logPath), out
}

// replay runs the harness with the acm in bin and the project tmp/project.
func replay(t *testing.T, tmp, bin string, env ...string) replayOutput {
	t.Helper()
	bun, err := exec.LookPath("bun")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("bun not on PATH; CI must replay the OpenCode plugin")
		}
		t.Skip("bun not on PATH; skipping OpenCode plugin replay")
	}
	project, pluginPath := filepath.Join(tmp, "project"), filepath.Join(tmp, "server.ts")
	if err = os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, pluginPath, opencodePluginSrc, 0o644)
	harness, err := filepath.Abs(filepath.Join("testdata", "opencode_replay.ts"))
	if err != nil {
		t.Fatal(err)
	}
	events, err := filepath.Abs(filepath.Join("testdata", "opencode-events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bun, harness, pluginPath, events, project)
	cmd.Env = append(append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH")), env...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("replay failed: %v\n%s", err, out)
	}
	var result replayOutput
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("decode replay output: %v\n%s", err, out)
	}
	return result
}

// TestOpencodePluginWorksWithTheRealBinary joins both sides of the protocol. The
// session has no summary yet, which is when a plan has nothing to list.
func TestOpencodePluginWorksWithTheRealBinary(t *testing.T) {
	if _, err := exec.LookPath("bun"); err != nil {
		t.Skip("bun not on PATH; skipping OpenCode plugin replay")
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "bin")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", filepath.Join(bin, "acm"), "../../cmd/acm")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build acm: %v\n%s", err, out)
	}
	out := replay(t, tmp, bin, "HOME="+filepath.Join(tmp, "home"), "ACM_DB=", "CLAUDE_PROJECT_DIR=")
	if fmt.Sprint(out.Recoveries) != "[1 1 0 0]" {
		t.Fatalf("recovery parts per request = %v, want [1 1 0 0]", out.Recoveries)
	}
	anchor := out.Request.Messages[len(out.Request.Messages)-1].Content
	text, ok := anchor[len(anchor)-1]["text"].(string)
	if !ok || !strings.HasPrefix(text, "<acm-recovery>\n") || !strings.Contains(text, "echo acm-probe-ok") || strings.Contains(text, "background task finished") {
		t.Fatalf("recovery part = %v", anchor)
	}
	if len(out.Compaction.System) != 1 {
		t.Fatalf("guidance = %v", out.Compaction.System)
	}
}

func TestOpencodePluginAcceptsNullLists(t *testing.T) {
	_, out := runReplayWith(t, `{"version":1,"fresh_tail_messages":8,"fresh_message_ids":null,"summary_refs":null,"recall_text":"<acm-recall>hit</acm-recall>"}`)
	anchor := out.Request.Messages[len(out.Request.Messages)-1].Content
	if len(anchor) != 2 || anchor[1]["text"] != "<acm-recall>hit</acm-recall>" {
		t.Fatalf("the plan was discarded: %v", anchor)
	}
}

func writeTestFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func readCalls(t *testing.T, path string) []replayCall {
	t.Helper()
	text := strings.TrimSpace(readFile(t, path))
	calls := make([]replayCall, 0, strings.Count(text, "\n")+1)
	for line := range strings.SplitSeq(text, "\n") {
		args, input, _ := strings.Cut(line, "\t")
		calls = append(calls, replayCall{args: args, input: input})
	}
	return calls
}

func ingestedMessage(t *testing.T, call replayCall) map[string]any {
	t.Helper()
	var payload struct {
		SessionID string           `json:"session_id"`
		Messages  []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal([]byte(call.input), &payload); err != nil || len(payload.Messages) != 1 {
		t.Fatalf("bad ingest payload %q: %v", call.input, err)
	}
	if payload.SessionID != "ses_test" {
		t.Fatalf("ingest routed to session %q, want ses_test", payload.SessionID)
	}
	return payload.Messages[0]
}

func optionalField(t *testing.T, msg map[string]any, key string) string {
	t.Helper()
	value, present := msg[key]
	if !present {
		return ""
	}
	text, ok := value.(string)
	if !ok {
		t.Fatalf("%s = %v, want a string", key, value)
	}
	return text
}

func TestOpencodePluginCapturesV2Events(t *testing.T) {
	calls, _ := runReplay(t)
	want := []struct{ args, role, id, content, origin, eventAt string }{
		{args: "doctor"},
		{args: "ingest", role: "user", id: "msg_user1", content: "Use the bash tool to run: echo acm-probe-ok", origin: "human"},
		{args: "ingest", role: "tool", id: "toolu_1", content: "[tool shell]\ninput: {\"command\":\"echo acm-probe-ok\"}\noutput: acm-probe-ok\n"},
		{args: "ingest", role: "assistant", id: "msg_step2", content: "done\nsecond block"},
		{args: "ingest", role: "tool", id: "toolu_2", content: "[tool read]\ninput: {}\noutput: {\"error\":\"file not found\"}"},
		{args: "ingest", role: "user", id: "msg_synthetic", content: "background task finished", origin: "automation", eventAt: "2026-06-21T00:00:01.000Z"},
		// Text is stored before the result of the tool call that follows it, and
		// text after a call in the same step is a separate message.
		{args: "ingest", role: "assistant", id: "msg_step4", content: "checking the file", eventAt: "2026-06-21T00:00:02.000Z"},
		{args: "ingest", role: "assistant", id: "msg_step4:text:1", content: "now the second one", eventAt: "2026-06-21T00:00:03.000Z"},
		{args: "ingest", role: "tool", id: "toolu_3", content: "[tool read]\ninput: {\"path\":\"a.txt\"}\noutput: contents", eventAt: "2026-06-21T00:00:04.000Z"},
		{args: "hook --agent opencode --event PostCompact"},
		// The context hook ingests its anchor before planning; the acmContext
		// part already on the anchor is not part of the captured prompt.
		{args: "ingest", role: "user", id: "msg_new", content: "new question"},
		{args: "opencode-context"},
		{args: "opencode-context"}, // the receipt
		{args: "ingest", role: "user", id: "msg_new", content: "new question"},
		{args: "opencode-context"},
		{args: "ingest", role: "user", id: "msg_next", content: "next question"},
		{args: "opencode-context"},
		{args: "opencode-context"}, // a request that holds only OpenCode's checkpoint
		{args: "hook --agent opencode --event PreCompact"},
	}
	if len(calls) != len(want) {
		t.Fatalf("got %d acm calls, want %d: %+v", len(calls), len(want), calls)
	}
	for i, w := range want {
		if calls[i].args != w.args {
			t.Fatalf("call %d: args %q, want %q", i, calls[i].args, w.args)
		}
		if w.role == "" {
			continue
		}
		msg := ingestedMessage(t, calls[i])
		if msg["role"] != w.role || msg["external_id"] != w.id || msg["content"] != w.content {
			t.Fatalf("call %d: got %v, want role=%s id=%s content=%q", i, msg, w.role, w.id, w.content)
		}
		if got := optionalField(t, msg, "origin"); got != w.origin {
			t.Fatalf("call %d: origin %q, want %q", i, got, w.origin)
		}
		if got := optionalField(t, msg, "event_at"); got != w.eventAt {
			t.Fatalf("call %d: event_at %q, want %q", i, got, w.eventAt)
		}
	}
}

func TestOpencodePluginReportsCompactionAndRepeatsRecoveryForOneTurn(t *testing.T) {
	calls, out := runReplay(t)
	var completed map[string]any
	for _, call := range calls {
		if strings.HasSuffix(call.args, "PostCompact") {
			if err := json.Unmarshal([]byte(call.input), &completed); err != nil {
				t.Fatal(err)
			}
		}
	}
	if completed["session_id"] != "ses_test" || completed["compact_summary"] != "host summary" || completed["trigger"] != "auto" {
		t.Fatalf("PostCompact payload = %v", completed)
	}
	// Two requests of the turn that received it, the next turn, a checkpoint.
	if fmt.Sprint(out.Recoveries) != "[1 1 0 0]" {
		t.Fatalf("recovery parts per request = %v, want [1 1 0 0]", out.Recoveries)
	}
	if last := calls[len(calls)-2].input; !strings.Contains(last, `"prompt":""`) {
		t.Fatalf("a checkpoint was used as the recall query: %s", last)
	}
	for _, call := range calls[:len(calls)-2] {
		if call.args == "opencode-context" && !strings.Contains(call.input, "recovery_receipt") && !strings.Contains(call.input, `"live_message_ids":["msg_old","msg_old_fresh","msg_a1","call_1"`) {
			t.Fatalf("plan request lacks the live messages: %s", call.input)
		}
	}
}

func TestOpencodePluginAppliesContextPlan(t *testing.T) {
	_, out := runReplay(t)
	msgs := out.Request.Messages
	if len(msgs) != 6 {
		t.Fatalf("got %d messages, want 6", len(msgs))
	}
	const placeholder = "[Archived by acm: sum_1]"
	assertParts(t, "archived user", msgs[0].Content, `[{"text":"`+placeholder+`","type":"text"}]`)
	assertParts(t, "fresh assistant", msgs[1].Content, `[{"text":"kept verbatim","type":"text"}]`)
	assertParts(t, "archived tool call", msgs[2].Content, `[{"id":"call_1","input":{"path":"a.txt"},"name":"read","type":"tool-call"}]`)
	assertParts(t, "archived tool result", msgs[3].Content,
		`[{"id":"call_1","name":"read","result":{"type":"text","value":"`+placeholder+`"},"type":"tool-result"}]`)
	assertParts(t, "recent assistant", msgs[4].Content, `[{"text":"recent answer","type":"text"}]`)
	assertParts(t, "anchor", msgs[5].Content, `[{"text":"new question","type":"text"},`+
		`{"metadata":{"acmContext":"retrieved-context"},"text":"<acm-recall>hit</acm-recall>","type":"text"},`+
		`{"metadata":{"acmContext":"recovery"},"text":"<acm-recovery>was doing</acm-recovery>","type":"text"},`+
		`{"metadata":{"acmContext":"archive-summary"},"text":"summary of old turns","type":"text"}]`)
	if len(out.Request.System) != 2 {
		t.Fatalf("system hint not added exactly once: %v", out.Request.System)
	}
	if hint, ok := out.Request.System[1]["text"].(string); !ok || !strings.HasPrefix(hint, "[Archived by acm:") {
		t.Fatalf("system hint missing: %v", out.Request.System)
	}
	if len(out.Compaction.System) != 1 || out.Compaction.System[0]["text"] != "Notes for the summary" {
		t.Fatalf("compaction guidance missing: %v", out.Compaction.System)
	}
}

func assertParts(t *testing.T, label string, parts []map[string]any, want string) {
	t.Helper()
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(parts); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(buf.String()); got != want {
		t.Fatalf("%s:\n got  %s\n want %s", label, got, want)
	}
}
