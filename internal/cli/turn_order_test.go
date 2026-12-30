package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/store"
	"github.com/bonztm/agent-context-manager/internal/testutil"
)

const helperProcessEnv = "ACM_TEST_HELPER_PROCESS"

// TestMain lets the test binary act as the acm command, so tests can run hooks
// as real parallel processes.
func TestMain(m *testing.M) {
	if os.Getenv(helperProcessEnv) == "1" {
		os.Exit(Execute(context.Background(), os.Args[1:]))
	}
	os.Exit(m.Run())
}

// hostSession drives acm hooks the way a host does: it appends transcript lines
// and fires hooks on a shared fake clock.
type hostSession struct {
	t          *testing.T
	agent      core.Agent
	session    string
	db         string
	transcript string
	clock      *testutil.FakeClock
}

func newHostSession(t *testing.T, agent core.Agent) *hostSession {
	t.Helper()
	fake := testutil.NewFakeClock(time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC))
	dir := t.TempDir()
	h := &hostSession{t: t, agent: agent, session: "s1", db: filepath.Join(dir, "acm.db"), transcript: filepath.Join(dir, "session.jsonl"), clock: fake}
	h.write("")
	return h
}

// acm runs a command on the clock of the session.
func (h *hostSession) acm(stdin string, args ...string) string {
	h.t.Helper()
	return runRoot(h.t, newRootCmdWith(newApp(h.clock)), h.db, stdin, args...)
}

// stamp advances time and returns it in the host's format.
func (h *hostSession) stamp() string {
	h.clock.Advance(1500 * time.Millisecond)
	return h.clock.Now().Format("2006-01-02T15:04:05.000Z")
}

func (h *hostSession) write(lines ...string) {
	h.t.Helper()
	f, err := os.OpenFile(h.transcript, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, line := range lines {
		if line == "" {
			continue
		}
		if _, err := f.WriteString(line + "\n"); err != nil {
			h.t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		h.t.Fatal(err)
	}
}

func (h *hostSession) hook(event string, fields map[string]any) {
	h.t.Helper()
	h.clock.Advance(100 * time.Millisecond)
	h.acm(h.payload(fields), "hook", "--agent", string(h.agent), "--event", event)
}

func (h *hostSession) payload(fields map[string]any) string {
	h.t.Helper()
	if h.agent == core.AgentAntigravity {
		fields["conversationId"], fields["transcriptPath"] = h.session, h.transcript
	} else {
		fields["session_id"], fields["transcript_path"] = h.session, h.transcript
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		h.t.Fatal(err)
	}
	return string(raw)
}

func (h *hostSession) messages() []core.Message {
	h.t.Helper()
	db, err := store.Open(h.t.Context(), h.db)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	messages, err := store.NewSQLite(db, h.clock).ListMessages(h.t.Context(), core.DeriveConversationID(h.agent, h.session), 0, 0)
	if err != nil {
		h.t.Fatal(err)
	}
	return messages
}

// assertOrder compares stored messages in seq order, as "role text"; tool rows
// are named by external ID.
func (h *hostSession) assertOrder(want ...string) {
	h.t.Helper()
	messages := h.messages()
	got := make([]string, 0, len(messages))
	for _, m := range messages {
		text := m.Content
		if m.Role == core.RoleTool {
			text = m.ExternalID
		}
		got = append(got, string(m.Role)+" "+text)
	}
	if !slices.Equal(got, want) {
		h.t.Fatalf("stored order:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func (h *hostSession) claudeText(uuid, text string) string {
	return fmt.Sprintf(`{"type":"assistant","uuid":%q,"timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`, uuid, h.stamp(), text)
}

// claudePrompt is a transcript entry for prompt p1.
func (h *hostSession) claudePrompt(text, extra string) string {
	return fmt.Sprintf(`{"type":"user","uuid":"u1","promptId":"p1","timestamp":%q,%s"message":{"role":"user","content":%q}}`, h.stamp(), extra, text)
}

func (h *hostSession) codexText(id, phase, text string) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"message","role":"assistant","id":%q,"phase":%q,"content":[{"type":"output_text","text":%q}]}}`, h.stamp(), id, phase, text)
}

func tool(id string) map[string]any {
	return map[string]any{"tool_name": "Bash", "tool_use_id": id, "tool_input": map[string]any{}, "tool_response": "ok"}
}

func with(fields map[string]any, key string, value any) map[string]any {
	fields[key] = value
	return fields
}

func TestClaudeTurnIsStoredInOrder(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	h.hook("UserPromptSubmit", map[string]any{"prompt_id": "p1", "prompt": "fix the build"})
	h.write(h.claudePrompt("fix the build", `"origin":{"kind":"human"},`), h.claudeText("a1", "looking at the log"))
	h.hook("PostToolUse", with(tool("t1"), "prompt_id", "p1"))
	h.hook("PostToolUse", with(tool("t2"), "prompt_id", "p1"))
	h.write(h.claudeText("a2", "patching now"))
	h.hook("PostToolUse", with(with(tool("t3"), "prompt_id", "p1"), "agent_id", "sub-1"))
	h.write(h.claudeText("a3", "all green"))
	h.hook("Stop", map[string]any{"prompt_id": "p1", "last_assistant_message": "all green"})

	h.assertOrder("user fix the build", "assistant looking at the log", "tool t1", "tool t2",
		"assistant patching now", "tool t3", "assistant all green")
	messages := h.messages()
	if messages[0].Origin != core.OriginHuman || messages[0].TurnID != "p1" {
		t.Fatalf("prompt origin/turn = %q/%q, want human/p1", messages[0].Origin, messages[0].TurnID)
	}
	if messages[5].AgentID != "sub-1" || messages[2].AgentID != "" {
		t.Fatalf("agent ids = %q and %q, want only the subagent's call labelled", messages[5].AgentID, messages[2].AgentID)
	}
	if messages[1].EventAt.IsZero() || !messages[2].EventAt.IsZero() {
		t.Fatal("event_at must be set exactly for rows the host timestamps")
	}
}

// The host can write the transcript after it fires the hook.
func TestClaudeLateTranscriptTextMovesIntoPlace(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	h.hook("UserPromptSubmit", map[string]any{"prompt_id": "p1", "prompt": "first"})
	late := h.claudeText("a1", "before the tool")
	h.hook("PostToolUse", with(tool("t1"), "prompt_id", "p1"))
	final := h.claudeText("a2", "final answer")
	h.hook("Stop", map[string]any{"prompt_id": "p1", "last_assistant_message": "final answer"})
	h.assertOrder("user first", "tool t1", "assistant final answer")

	h.hook("UserPromptSubmit", map[string]any{"prompt_id": "p2", "prompt": "second"})
	h.write(h.claudePrompt("first", ""), late, final)
	h.hook("PostToolUse", with(tool("t2"), "prompt_id", "p2"))
	h.assertOrder("user first", "assistant before the tool", "tool t1", "assistant final answer", "user second", "tool t2")

	// Compaction after the first Stop had persisted a window without the late row.
	window := h.acm("", "window", core.DeriveConversationID(h.agent, h.session))
	if !strings.Contains(window, "before the tool") {
		t.Fatalf("late row missing from the active window:\n%s", window)
	}
}

func TestClaudePromptsThatShareAPromptIDAreAllKept(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	report := "<task-notification>\n<status>completed</status>\n</task-notification>"
	h.hook("UserPromptSubmit", map[string]any{"prompt_id": "p1", "prompt": "start"})
	h.hook("UserPromptSubmit", map[string]any{"prompt_id": "p1", "prompt": report})
	h.hook("UserPromptSubmit", map[string]any{"prompt_id": "p1", "prompt": "from a peer"})
	h.hook("UserPromptSubmit", map[string]any{"prompt_id": "p1", "prompt": report}) // redelivery
	h.write(
		h.claudePrompt("start", `"promptSource":"typed",`),
		h.claudePrompt("from a peer", `"isMeta":true,"origin":{"kind":"peer"},`),
	)
	h.hook("Stop", map[string]any{"prompt_id": "p1"})

	h.assertOrder("user start", "user "+report, "user from a peer")
	messages := h.messages()
	origins := make([]core.Origin, 0, len(messages))
	for _, m := range messages {
		origins = append(origins, m.Origin)
	}
	want := []core.Origin{core.OriginHuman, core.OriginAutomation, core.OriginAutomation}
	if !slices.Equal(origins, want) {
		t.Fatalf("origins = %v, want %v", origins, want)
	}
}

func TestClaudePromptStoredBeforePromptIDsStillDedupes(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	payload := h.payload(map[string]any{"prompt_id": "p1", "prompt": "old prompt"})
	legacy, err := json.Marshal(map[string]any{"agent": "claude-code", "session_id": h.session, "messages": []map[string]any{
		{"role": "user", "content": "old prompt", "raw": payload},
	}})
	if err != nil {
		t.Fatal(err)
	}
	h.acm(string(legacy), "ingest")
	h.acm(payload, "hook", "--agent", "claude-code", "--event", "UserPromptSubmit")
	h.assertOrder("user old prompt")
}

func TestClaudeRepeatedTextIsKept(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	h.hook("UserPromptSubmit", map[string]any{"prompt_id": "p1", "prompt": "go"})
	h.write(h.claudePrompt("go", ""), h.claudeText("a1", "Done."))
	h.hook("PostToolUse", with(tool("t1"), "prompt_id", "p1"))
	h.hook("Stop", map[string]any{"prompt_id": "p1", "last_assistant_message": "Finished."})
	h.hook("UserPromptSubmit", map[string]any{"prompt_id": "p2", "prompt": "again"})
	h.hook("Stop", map[string]any{"prompt_id": "p2", "last_assistant_message": "Done."})
	h.assertOrder("user go", "assistant Done.", "tool t1", "assistant Finished.", "user again", "assistant Done.")
}

func TestClaudeFailedToolIsCaptured(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	h.hook("PostToolUseFailure", map[string]any{"tool_name": "Bash", "tool_use_id": "t1", "tool_input": map[string]any{}, "error": "exit status 1"})
	h.assertOrder("tool t1")
	if content := h.messages()[0].Content; !strings.Contains(content, "exit status 1") {
		t.Fatalf("failed tool content = %q, want the error", content)
	}
}

func TestCodexTurnIsStoredInOrder(t *testing.T) {
	h := newHostSession(t, core.AgentCodex)
	h.write(fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1","turn_attribution":{"turn_trigger":"automation_heartbeat_scheduled"}}}`, h.stamp()))
	h.hook("UserPromptSubmit", map[string]any{"turn_id": "turn-1", "prompt": "check the queue"})
	h.write(h.codexText("m1", "commentary", "reading the queue"))
	h.hook("PostToolUse", with(tool("call_1"), "turn_id", "turn-1"))
	h.write(h.codexText("m2", "commentary", "one item left"))
	h.hook("PostToolUse", with(tool("call_2"), "turn_id", "turn-1"))
	h.hook("UserPromptSubmit", map[string]any{"turn_id": "turn-1", "prompt": "steer: be brief"})
	h.write(h.codexText("m3", "final_answer", "queue is empty"))
	h.hook("Stop", map[string]any{"turn_id": "turn-1", "last_assistant_message": "queue is empty"})
	notify := `{"type":"agent-turn-complete","thread-id":"s1","turn-id":"turn-1","input-messages":["check the queue","steer: be brief"],"last-assistant-message":"queue is empty"}`
	h.acm("", "hook", "--agent", "codex", "--event", "agent-turn-complete", notify)

	h.assertOrder("user check the queue", "assistant reading the queue", "tool call_1", "assistant one item left",
		"tool call_2", "user steer: be brief", "assistant queue is empty")
	if origin := h.messages()[0].Origin; origin != core.OriginAutomation {
		t.Fatalf("heartbeat prompt origin = %q, want automation", origin)
	}
}

// Stop, notify, and the rollout report one final answer under two ids, in any
// order. Rows stored by earlier versions use the turn id.
func TestCodexFinalAnswerIsStoredOnce(t *testing.T) {
	started := `{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1"}}`
	stop := map[string]any{"turn_id": "turn-1", "last_assistant_message": "the answer"}
	notify := `{"thread-id":"s1","turn-id":"turn-1","input-messages":[],"last-assistant-message":"the answer"}`
	steps := map[string]func(h *hostSession){
		"stop": func(h *hostSession) { h.hook("Stop", stop) },
		"notify": func(h *hostSession) {
			h.acm("", "hook", "--agent", "codex", "--event", "agent-turn-complete", notify)
		},
		"rollout": func(h *hostSession) { h.write(started, h.codexText("m1", "final_answer", "the answer")) },
	}
	for _, order := range [][]string{
		{"notify", "stop", "rollout", "stop"},
		{"stop", "rollout", "notify", "stop"},
		{"rollout", "stop", "notify", "stop"},
		{"rollout", "notify", "stop", "stop"},
	} {
		t.Run(strings.Join(order, "-"), func(t *testing.T) {
			h := newHostSession(t, core.AgentCodex)
			for _, step := range order {
				steps[step](h)
			}
			h.assertOrder("assistant the answer")
		})
	}
}

func TestCodexSubagentRolloutIsLabelled(t *testing.T) {
	h := newHostSession(t, core.AgentCodex)
	h.write(h.codexText("m1", "commentary", "subagent text"))
	h.hook("PostToolUse", with(with(tool("call_1"), "turn_id", "turn-9"), "agent_id", "agent-7"))
	for _, m := range h.messages() {
		if m.AgentID != "agent-7" {
			t.Fatalf("%s row agent_id = %q, want agent-7", m.Role, m.AgentID)
		}
	}
	h.assertOrder("assistant subagent text", "tool call_1")
}

func TestAntigravityTurnIsStoredInOrder(t *testing.T) {
	h := newHostSession(t, core.AgentAntigravity)
	step := func(index int, kind, content string) string {
		h.stamp()
		return fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":%q,"status":"DONE","created_at":%q,"content":%q}`,
			index, kind, h.clock.Now().Truncate(time.Second).Format(time.RFC3339), content)
	}
	h.hook("PreInvocation", map[string]any{"invocationNum": 0, "initialNumSteps": 1, "lastUserInput": "list the files"})
	h.write(step(1, "PLANNER_RESPONSE", "listing"), step(2, "GENERIC", "raw step"))
	h.hook("PostToolUse", map[string]any{"stepIdx": 2, "result": "a.txt", "toolCall": map[string]any{"id": "toolu_1", "name": "run_command", "args": map[string]any{}}})
	h.write(step(3, "PLANNER_RESPONSE", "one file"))
	h.hook("Stop", map[string]any{"fullyIdle": true})

	h.assertOrder("user list the files", "assistant listing", "tool toolu_1", "assistant one file")
	messages := h.messages()
	if messages[0].Origin != core.OriginHuman {
		t.Fatalf("prompt origin = %q, want human", messages[0].Origin)
	}
	if !strings.Contains(messages[2].Content, `"result":"a.txt"`) {
		t.Fatalf("tool result missing: %q", messages[2].Content)
	}
}

// OpenCode has no transcript file; its plugin sends event times through ingest.
func TestIngestOrdersOpenCodeRowsByEventTime(t *testing.T) {
	h := newHostSession(t, core.AgentOpenCode)
	ingest := func(role, content, id, at string) {
		h.acm(fmt.Sprintf(`{"agent":"opencode","session_id":"s1","messages":[{"role":%q,"content":%q,"external_id":%q,"event_at":%q}]}`, role, content, id, at), "ingest")
	}
	ingest("user", "go", "m1", "2026-06-18T11:00:00.000Z")
	ingest("tool", "result", "t1", "2026-06-18T11:00:02.000Z")
	ingest("assistant", "text", "m2", "2026-06-18T11:00:01.000Z")
	h.assertOrder("user go", "assistant text", "tool t1")
}

func TestIngestRejectsInvalidMetadata(t *testing.T) {
	for name, field := range map[string]string{"origin": `"origin":"robot"`, "event_at": `"event_at":"yesterday"`} {
		root := newRootCmd()
		root.SetIn(strings.NewReader(`{"agent":"codex","session_id":"s","messages":[{"role":"user","content":"x",` + field + `}]}`))
		root.SetArgs([]string{"--db", filepath.Join(t.TempDir(), "acm.db"), "ingest"})
		if err := root.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("invalid %s: err = %v", name, err)
		}
	}
}

func TestUnreadableTranscriptDoesNotBlockCapture(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	h.transcript = t.TempDir() // a directory: opens, cannot be read
	h.hook("PostToolUse", tool("t1"))
	h.transcript = filepath.Join(t.TempDir(), "gone.jsonl")
	h.hook("Stop", map[string]any{"prompt_id": "p1", "last_assistant_message": "still stored"})
	h.assertOrder("tool t1", "assistant still stored")
}

// Rows recovered from an old transcript take their event-time position.
func TestBackfillPlacesRowsByEventTime(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	first := h.stamp()
	lost := h.claudeText("a1", "lost text")
	second := h.stamp()
	h.write(h.claudePrompt("one", ""), lost)
	raw := h.payload(map[string]any{"prompt": "one"})
	h.acm(fmt.Sprintf(`{"agent":"claude-code","session_id":"s1","messages":[
		{"role":"user","content":"one","external_id":"p1:input:0","event_at":%q,"raw":%q},
		{"role":"user","content":"two","external_id":"p2:input:0","event_at":%q}]}`, first, raw, second), "ingest")

	dry := h.acm("", "backfill", "--agent", "claude-code")
	if !strings.Contains(dry, "missing=1 appended=0") {
		t.Fatalf("dry run = %q", dry)
	}
	h.assertOrder("user one", "user two")
	h.acm("", "backfill", "--apply")
	h.assertOrder("user one", "assistant lost text", "user two")
}

// TestParallelHookProcesses fires one turn's hooks as real processes at the same
// time, against a database none of them has created yet.
func TestParallelHookProcesses(t *testing.T) {
	const tools = 12
	h := newHostSession(t, core.AgentClaude)
	past := h.clock.Now().Format("2006-01-02T15:04:05.000Z") // earlier than the helpers' real clock
	h.write(fmt.Sprintf(`{"type":"user","promptId":"p1","timestamp":%q,"message":{"role":"user","content":"go"}}`, past))
	for i := range 5 {
		h.write(fmt.Sprintf(`{"type":"assistant","uuid":"a%d","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":"text %d"}]}}`, i, past, i))
	}
	var wg sync.WaitGroup
	failures := make([]string, tools)
	for i := range tools {
		payload := h.payload(with(tool(fmt.Sprintf("t%02d", i)), "prompt_id", "p1"))
		wg.Go(func() {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "--db", h.db, "hook", "--agent", "claude-code", "--event", "PostToolUse")
			cmd.Env = append(os.Environ(), helperProcessEnv+"=1")
			cmd.Stdin = strings.NewReader(payload)
			if out, err := cmd.CombinedOutput(); err != nil {
				failures[i] = fmt.Sprintf("%v: %s", err, out)
			}
		})
	}
	wg.Wait()
	for i, failure := range failures {
		if failure != "" {
			t.Errorf("hook %d: %s", i, failure)
		}
	}
	assertParallelRows(t, h.messages(), tools)
}

func assertParallelRows(t *testing.T, messages []core.Message, tools int) {
	t.Helper()
	if len(messages) != 5+tools {
		t.Fatalf("stored %d rows, want %d", len(messages), 5+tools)
	}
	for i := range 5 {
		if want := fmt.Sprintf("text %d", i); messages[i].Content != want {
			t.Fatalf("row %d = %q, want %q before every tool result", i, messages[i].Content, want)
		}
	}
	seen := map[string]bool{}
	for i, m := range messages[5:] {
		seen[m.ExternalID] = true
		if i > 0 && m.OccurredAt().Before(messages[4+i].OccurredAt()) {
			t.Fatalf("tool rows are not in the order their hooks started: %s", m.ExternalID)
		}
	}
	if len(seen) != tools {
		t.Fatalf("stored %d distinct tool calls, want %d", len(seen), tools)
	}
}
