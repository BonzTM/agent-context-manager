package cli

import (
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

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/core"
	opencodectx "github.com/bonztm/agent-context-manager/internal/opencode"
	"github.com/bonztm/agent-context-manager/internal/store"
	"github.com/bonztm/agent-context-manager/internal/testutil"
	"github.com/bonztm/agent-context-manager/internal/tokens"
)

const humanRequest = "Make the config parser reject duplicate keys.\nKeep the public API as it is."

// run fires a hook and returns what the host reads.
func (h *hostSession) run(event string, fields map[string]any) string {
	h.t.Helper()
	h.clock.Advance(100_000_000)
	return strings.TrimSpace(h.acm(h.payload(fields), "hook", "--agent", string(h.agent), "--event", event))
}

// injected decodes hook output and returns the text the host shows its model.
func injected(t *testing.T, output string) string {
	t.Helper()
	if output == "" {
		return ""
	}
	var decoded struct {
		Output struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(output), &decoded); err != nil || decoded.Output.Event != "SessionStart" {
		t.Fatalf("hook output is not one SessionStart object: %v\n%.300s", err, output)
	}
	return decoded.Output.Context
}

func (h *hostSession) query(statement string) string {
	h.t.Helper()
	db, err := store.Open(h.t.Context(), h.db)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var value string
	if err := db.SQL().QueryRowContext(h.t.Context(), statement).Scan(&value); err != nil {
		h.t.Fatal(err)
	}
	return value
}

// work plays a turn: a human request, a statement, two tools, then automation.
func (h *hostSession) work() {
	h.t.Helper()
	h.run("UserPromptSubmit", map[string]any{"prompt": humanRequest, "prompt_id": "p1", "turn_id": "p1"})
	switch h.agent {
	case core.AgentClaude:
		h.write(h.claudePrompt(humanRequest, `"promptSource":"typed",`), h.claudeText("a1", "The lexer drops the second key, so the check belongs in the decoder."))
		h.run("PostToolUseFailure", map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "go test ./config"}, "tool_use_id": "t1", "error": "exit 1"})
	default:
		h.write(
			fmt.Sprintf(`{"type":"event_msg","timestamp":%q,"payload":{"type":"task_started","turn_id":"p1","turn_attribution":{"turn_trigger":"user"}}}`, h.stamp()),
			fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","id":"a1","role":"assistant","content":[{"type":"output_text","text":"The lexer drops the second key, so the check belongs in the decoder."}]}}`, h.stamp()))
		h.run("PostToolUse", map[string]any{"tool_name": "shell", "tool_input": map[string]any{"command": "go test ./config"}, "tool_use_id": "t1", "tool_response": "Process exited with code 1\nFAIL"})
	}
	h.run("PostToolUse", map[string]any{"tool_name": "Edit", "tool_input": map[string]any{"file_path": "config/decode.go", "old_string": "x"}, "tool_use_id": "t2", "tool_response": map[string]any{"ok": true}})
	h.run("UserPromptSubmit", map[string]any{"prompt": "<task-notification>nightly job finished</task-notification>", "prompt_id": "p2", "turn_id": "p2"})
}

func assertQuotes(t *testing.T, block string) {
	t.Helper()
	for _, want := range []string{
		"<acm-recovery>\n", "not verified facts", "Latest user request before the compaction [msg_", humanRequest,
		"The lexer drops the second key", `"go test ./config" failed [msg_`, `Edit "config/decode.go"`,
	} {
		if !strings.Contains(block, want) {
			t.Errorf("block lacks %q:\n%s", want, block)
		}
	}
	if !strings.HasSuffix(block, "\n</acm-recovery>") {
		t.Errorf("block is not closed:\n%s", block)
	}
}

func TestClaudeRecoveryInBothEventOrders(t *testing.T) {
	secret := "AKIA" + strings.Repeat("FAKE", 4)
	for _, order := range [][]string{{"PostCompact", "SessionStart"}, {"SessionStart", "PostCompact"}} {
		t.Run(order[0]+" first", func(t *testing.T) {
			h := newHostSession(t, core.AgentClaude)
			h.work()
			if got := h.run("PreCompact", map[string]any{"trigger": "auto", "custom_instructions": nil}); got != agents.CompactionGuidance {
				t.Fatalf("PreCompact printed %q", got)
			}
			// The host writes the boundary and keeps nothing verbatim here.
			h.write(fmt.Sprintf(`{"type":"system","subtype":"compact_boundary","timestamp":%q,"compactMetadata":{"trigger":"auto","preservedMessages":{"uuids":[]}}}`, h.stamp()))
			var block string
			for _, event := range order {
				output := h.run(event, map[string]any{"source": "compact", "trigger": "auto", "compact_summary": "We edited the parser with key " + secret})
				if event == "SessionStart" {
					block = injected(t, output)
				} else if output != "" {
					t.Fatalf("PostCompact printed %q", output)
				}
			}
			assertQuotes(t, block)
			if strings.Contains(block, "nightly job") {
				t.Fatalf("automation was presented:\n%s", block)
			}
			if again := h.run("SessionStart", map[string]any{"source": "compact"}); again != "" {
				t.Fatalf("recovery was injected twice: %s", again)
			}
			if got := h.query("SELECT COUNT(*) FROM host_compactions"); got != "1" {
				t.Fatalf("one compaction was counted %s times", got)
			}
			summary := h.query("SELECT summary FROM host_compactions")
			if strings.Contains(summary, secret) || !strings.Contains(summary, "[REDACTED:") {
				t.Fatal("the secret in the host summary was stored")
			}
			if got := h.query("SELECT (SELECT COUNT(*) FROM messages_fts_talk('edited')) + (SELECT COUNT(*) FROM messages_fts_tool('edited'))"); got != "0" {
				t.Fatal("the host summary was indexed")
			}
			if h.query("SELECT COUNT(*) FROM recall_injections") == "0" {
				t.Fatal("the injected items were not recorded")
			}
			h.run("UserPromptSubmit", map[string]any{"prompt": block, "prompt_id": "p3"})
			if got := h.query("SELECT COUNT(*) FROM messages WHERE content LIKE '%<acm-recovery>%'"); got != "0" {
				t.Fatal("acm captured its own recovery block")
			}
		})
	}
}

func TestClaudeRecoveryLeavesOutWhatTheHostKept(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	h.run("UserPromptSubmit", map[string]any{"prompt": humanRequest, "prompt_id": "p1"})
	h.write(
		h.claudePrompt(humanRequest, `"promptSource":"typed",`),
		h.claudeText("a1", "First I traced where the decoder loses the duplicate key entirely."),
		h.claudeText("a2", "The summary repeats this sentence about moving the check into the decoder word for word."),
		h.claudeText("a3", "This last statement is still verbatim in the context of the host."))
	h.run("PreCompact", map[string]any{"trigger": "manual"})
	h.write(
		fmt.Sprintf(`{"type":"system","subtype":"compact_boundary","timestamp":%q,"compactMetadata":{"preservedMessages":{"uuids":["a3"]}}}`, h.stamp()),
		`{"type":"user","isCompactSummary":true,"message":{"role":"user","content":"1. The summary repeats this sentence about moving the check into the decoder word for word. 2. More."}}`)
	block := injected(t, h.run("SessionStart", map[string]any{"source": "compact"}))
	if !strings.Contains(block, "First I traced") || !strings.Contains(block, humanRequest) {
		t.Fatalf("block lost new information:\n%s", block)
	}
	if strings.Contains(block, "The summary repeats") || strings.Contains(block, "still verbatim") {
		t.Fatalf("block repeats what the host kept:\n%s", block)
	}
}

func TestRecoveryAfterEachOfTwoCompactions(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	h.work()
	for round := range 2 {
		h.run("PreCompact", map[string]any{"trigger": "auto"})
		h.run("PostCompact", map[string]any{"trigger": "auto", "compact_summary": fmt.Sprintf("round %d", round)})
		if block := injected(t, h.run("SessionStart", map[string]any{"source": "compact"})); !strings.Contains(block, humanRequest) {
			t.Fatalf("round %d has no request:\n%s", round, block)
		}
	}
	if got := h.query("SELECT COUNT(DISTINCT epoch) FROM recall_injections"); got != "2" {
		t.Fatalf("epochs = %s, want 2", got)
	}
}

func TestCodexRecovery(t *testing.T) {
	h := newHostSession(t, core.AgentCodex)
	h.work()
	for _, event := range []string{"PreCompact", "PostCompact"} {
		if got := h.run(event, map[string]any{"turn_id": "p1", "trigger": "auto"}); got != "" {
			t.Fatalf("%s printed %q; Codex must read nothing", event, got)
		}
	}
	block := injected(t, h.run("SessionStart", map[string]any{"source": "compact"}))
	assertQuotes(t, block)
	if again := h.run("SessionStart", map[string]any{"source": "compact"}); again != "" {
		t.Fatalf("recovery was injected twice: %s", again)
	}
}

// openCodePlan asks for a plan as the plugin does.
func openCodePlan(t *testing.T, db string, live ...string) opencodectx.Plan {
	t.Helper()
	input, err := json.Marshal(map[string]any{"session_id": "s1", "prompt": "continue", "live_message_ids": live, "confirms_recovery": live != nil})
	if err != nil {
		t.Fatal(err)
	}
	return decodeOpenCodePlan(t, runACM(t, db, string(input), "opencode-context"))
}

func confirmRecovery(t *testing.T, db string, plan opencodectx.Plan) {
	t.Helper()
	input, err := json.Marshal(map[string]any{"session_id": "s1", "recovery_receipt": plan.RecoveryReceipt})
	if err != nil {
		t.Fatal(err)
	}
	if out := runACM(t, db, string(input), "opencode-context"); out != "" {
		t.Fatalf("a confirmation printed %q", out)
	}
}

func TestOpenCodeRecovery(t *testing.T) {
	h := newHostSession(t, core.AgentOpenCode)
	ingest := func(role, origin, id, content string) {
		t.Helper()
		h.stamp()
		payload, err := json.Marshal(map[string]any{"agent": "opencode", "session_id": "s1", "messages": []map[string]any{
			{"role": role, "origin": origin, "external_id": id, "content": content, "tool_name": map[bool]string{true: "shell"}[role == "tool"]},
		}})
		if err != nil {
			t.Fatal(err)
		}
		h.acm(string(payload), "ingest")
	}
	ingest("user", "human", "m1", humanRequest)
	ingest("assistant", "", "m2", "The lexer drops the second key, so the check belongs in the decoder.")
	ingest("tool", "", "t1", "[tool shell]\ninput: {\"command\":\"go test ./config\"}\noutput: {\"error\":\"exit 1\"}")
	ingest("assistant", "", "m3:text:1", "This text is still part of the next request.")
	ingest("user", "automation", "m4", "nightly job finished")

	if got := h.run("PreCompact", map[string]any{}); got != agents.CompactionGuidance {
		t.Fatalf("PreCompact printed %q", got)
	}
	if got := openCodePlan(t, h.db, "m1").RecoveryText; got != "" {
		t.Fatalf("recovery before the compaction ended:\n%s", got)
	}
	if got := h.run("PostCompact", map[string]any{"trigger": "auto", "compact_summary": "short"}); got != "" {
		t.Fatalf("PostCompact printed %q", got)
	}
	ingest("user", "human", "m5", "a prompt typed after the compaction")
	if got := openCodePlan(t, h.db).RecoveryText; got != "" {
		t.Fatal("a plugin without recovery support got a recovery it cannot confirm")
	}
	if lost := openCodePlan(t, h.db, "m3", "m5"); lost.RecoveryReceipt == nil {
		t.Fatal("no recovery after the compaction")
	}
	// The plugin discarded that plan, so the next one must bring the text again.
	plan := openCodePlan(t, h.db, "m3", "m5")
	block := plan.RecoveryText
	confirmRecovery(t, h.db, plan)
	for _, want := range []string{humanRequest, "The lexer drops", `shell "go test ./config" failed`} {
		if !strings.Contains(block, want) {
			t.Errorf("block lacks %q:\n%s", want, block)
		}
	}
	for _, unwanted := range []string{"still part of", "typed after", "nightly job"} {
		if strings.Contains(block, unwanted) {
			t.Errorf("block holds %q:\n%s", unwanted, block)
		}
	}
	if again := openCodePlan(t, h.db, "m3", "m5").RecoveryText; again != "" {
		t.Fatalf("recovery was offered after its confirmation:\n%s", again)
	}
}

func TestAntigravityHasNoRecovery(t *testing.T) {
	h := newHostSession(t, core.AgentAntigravity)
	h.run("PreInvocation", map[string]any{"lastUserInput": humanRequest, "invocationNum": 0, "initialNumSteps": 1})
	for _, event := range []string{"SessionStart", "PreCompact", "PostCompact"} {
		if got := h.run(event, map[string]any{"source": "compact"}); got != "{}" {
			t.Fatalf("%s printed %q, want {}", event, got)
		}
	}
	if got := h.query("SELECT COUNT(*) FROM host_compactions"); got != "0" {
		t.Fatal("Antigravity got compaction state")
	}
}

func TestNoRecoveryForOtherSessionStarts(t *testing.T) {
	for _, agent := range []core.Agent{core.AgentClaude, core.AgentCodex} {
		h := newHostSession(t, agent)
		h.work()
		h.run("PreCompact", map[string]any{"trigger": "auto"})
		for _, source := range []string{"startup", "resume", "clear", "fork", ""} {
			if got := h.run("SessionStart", map[string]any{"source": source}); got != "" {
				t.Errorf("%s: source %q printed %s", agent, source, got)
			}
		}
	}
}

func TestRecoveryRespectsPolicyAndSubagents(t *testing.T) {
	for name, test := range map[string]struct {
		policy   string
		agentID  string
		guidance string
	}{
		"ignored session":   {policy: `ignore_sessions = ["s1"]`},
		"stateless session": {policy: `stateless_sessions = ["s1"]`, guidance: agents.CompactionGuidance},
		"inside a subagent": {agentID: "sub", guidance: agents.CompactionGuidance},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHostSession(t, core.AgentClaude)
			h.work()
			if err := os.WriteFile(filepath.Join(filepath.Dir(h.db), ".acm-policy.toml"), []byte(test.policy), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := h.run("PreCompact", map[string]any{"agent_id": test.agentID}); got != test.guidance {
				t.Fatalf("PreCompact printed %q", got)
			}
			h.run("PostCompact", map[string]any{"agent_id": test.agentID, "compact_summary": "x"})
			if got := h.run("SessionStart", map[string]any{"agent_id": test.agentID, "source": "compact"}); got != "" {
				t.Fatalf("recovery: %s", got)
			}
			if got := h.query("SELECT COUNT(*) FROM host_compactions"); got != "0" {
				t.Fatal("compaction state was stored")
			}
		})
	}
}

func TestRecoveryBudgetsHoldWithHugeInput(t *testing.T) {
	for name, filler := range map[string]string{"words": "lorem ipsum %d dolor ", "wide script": "漢字の長い文章%d、", "emoji": "🧭%d🧭 "} {
		for _, agent := range []core.Agent{core.AgentClaude, core.AgentCodex, core.AgentOpenCode} {
			t.Run(name+"/"+string(agent), func(t *testing.T) {
				h := newHostSession(t, agent)
				h.seedHuge(filler)
				var block string
				if agent == core.AgentOpenCode {
					h.run("PostCompact", map[string]any{"compact_summary": strings.Repeat("s ", 50_000)})
					block = openCodePlan(t, h.db, "none").RecoveryText
				} else {
					block = injected(t, h.run("SessionStart", map[string]any{"source": "compact"}))
				}
				if !strings.Contains(block, "HEAD") || !strings.Contains(block, "TAIL") || !strings.Contains(block, "middle cut; acm describe msg_") {
					t.Fatalf("the huge request lost its ends:\n%.500s", block)
				}
				if agent == core.AgentClaude {
					if units := len(utf16Units(block)); units > 8_000 {
						t.Fatalf("block has %d characters, want at most 8000", units)
					}
				} else if count := max(tokens.Heuristic{}.Count(block), (len(block)+3)/4); count > 1_800 {
					t.Fatalf("block has %d tokens, want at most 1800", count)
				}
				t.Logf("%s: %d characters, %d bytes, %d estimated tokens", agent, len(utf16Units(block)), len(block), tokens.Heuristic{}.Count(block))
			})
		}
	}
}

// seedHuge stores text of many sizes, and a request far above every budget.
func (h *hostSession) seedHuge(filler string) {
	h.t.Helper()
	var messages []map[string]any
	add := func(role, origin, content string) {
		messages = append(messages, map[string]any{"role": role, "origin": origin, "content": content, "external_id": fmt.Sprintf("m%d", len(messages)), "tool_name": "Write"})
	}
	numbered := func(n int) string {
		var text strings.Builder
		for i := range n {
			fmt.Fprintf(&text, filler, len(messages)*10_000+i)
		}
		return text.String()
	}
	for i := range 60 {
		add("assistant", "", numbered(5+i*3))
		add("tool", "", "[tool Write]\ninput: {\"file_path\":\"src/"+strings.Repeat("deep/", i)+"a.go\",\"content\":\""+strings.Repeat("x", 50_000)+"\"}\noutput: ok")
		add("user", "human", numbered(5+i*20))
	}
	add("user", "human", "HEAD "+numbered(3_000)+" TAIL")
	payload, err := json.Marshal(map[string]any{"agent": h.agent, "session_id": h.session, "messages": messages})
	if err != nil {
		h.t.Fatal(err)
	}
	h.acm(string(payload), "ingest")
}

func utf16Units(text string) []byte {
	units := make([]byte, 0, len(text))
	for _, r := range text {
		units = append(units, 0)
		if r > 0xFFFF {
			units = append(units, 0)
		}
	}
	return units
}

// TestHooksNeverBreakTheHost runs acm as a host does and checks the exit status.
func TestHooksNeverBreakTheHost(t *testing.T) {
	t.Parallel()
	secret := "ghp_" + strings.Repeat("FAKE", 9)
	events := map[core.Agent][]string{
		core.AgentClaude:      {"UserPromptSubmit", "PostToolUse", "PostToolUseFailure", "Stop", "SubagentStop", "PreCompact", "PostCompact", "SessionStart"},
		core.AgentCodex:       {"UserPromptSubmit", "PostToolUse", "Stop", "SubagentStop", "PreCompact", "PostCompact", "SessionStart", "agent-turn-complete"},
		core.AgentOpenCode:    {"PreCompact", "PostCompact"},
		core.AgentAntigravity: {"PreInvocation", "PostToolUse", "Stop"},
	}
	payloads := map[string]string{
		"not json": `{"session_id": "` + secret, "empty": ``, "array": `[]`, "null": `null`, "no session": `{}`,
		"wrong types":        `{"session_id":"s","source":7,"trigger":{},"compact_summary":[],"context_window":"big","prompt":1}`,
		"missing transcript": `{"session_id":"s","source":"compact","transcript_path":"/nonexistent/t.jsonl"}`,
	}
	slots := make(chan struct{}, 8)
	for _, damaged := range []bool{false, true} {
		for agent, names := range events {
			for _, event := range names {
				for name, payload := range payloads {
					if damaged && !strings.HasPrefix(payload, `{"session_id":"s"`) {
						continue // never gets as far as the database
					}
					t.Run(fmt.Sprintf("damaged=%t/%s/%s/%s", damaged, agent, event, name), func(t *testing.T) {
						t.Parallel()
						slots <- struct{}{}
						defer func() { <-slots }()
						assertHarmlessHook(t, damaged, agent, event, payload)
					})
				}
			}
		}
	}
}

// assertHarmlessHook runs one hook in its own project directory.
func assertHarmlessHook(t *testing.T, damaged bool, agent core.Agent, event, payload string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), ".acm")
	db := filepath.Join(dir, "acm.db")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if damaged {
		writeFixture(t, db, strings.Repeat("not a database ", 100))
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "--db", db, "hook", "--agent", string(agent), "--event", event)
	// The race detector otherwise waits one second at every exit.
	cmd.Env = append(os.Environ(), helperProcessEnv+"=1", "GORACE=atexit_sleep_ms=0")
	cmd.Stdin = strings.NewReader(payload)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("exit status: %v", err)
	}
	allowed := []string{""}
	if agent == core.AgentAntigravity {
		allowed = []string{"{}"}
	} else if event == "PreCompact" {
		allowed = append(allowed, agents.CompactionGuidance)
	}
	if got := strings.TrimSpace(string(out)); !slices.Contains(allowed, got) {
		t.Fatalf("printed %q", got)
	}
	if json.Valid([]byte(payload)) {
		return
	}
	recorded, err := os.ReadFile(filepath.Join(dir, hookFailuresName))
	if err != nil || !strings.Contains(string(recorded), `"stage":"payload"`) || strings.Contains(string(recorded), "FAKE") {
		t.Fatalf("failure record = %.200q, %v", recorded, err)
	}
}

func TestSessionStartDoesNotCreateADatabase(t *testing.T) {
	db := filepath.Join(t.TempDir(), "acm.db")
	if got := runACM(t, db, `{"session_id":"s","source":"compact"}`, "hook", "--agent", "codex", "--event", "SessionStart"); got != "" {
		t.Fatalf("printed %q", got)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("stat = %v, want no database", err)
	}
}

func TestSubagentConclusionIsStoredOnce(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	h.work()
	conclusion := map[string]any{"agent_id": "sub1", "agent_type": "Explore", "prompt_id": "p1", "last_assistant_message": "The parser has three callers."}
	h.run("SubagentStop", conclusion)
	h.run("SubagentStop", conclusion)
	// Claude Code runs the event for its own helper agents too, without a type.
	h.run("SubagentStop", map[string]any{"agent_id": "x", "agent_type": "", "last_assistant_message": "suggestion"})
	h.run("Stop", map[string]any{"prompt_id": "p1", "last_assistant_message": "All done."})
	if got := h.query("SELECT group_concat(COALESCE(agent_id, '') || ':' || content) FROM messages m LEFT JOIN message_meta mm ON mm.message_id = m.id WHERE role = 'assistant' AND (COALESCE(agent_id, '') <> '' OR content = 'All done.')"); got != "sub1:The parser has three callers.,:All done." {
		t.Fatalf("stored answers = %q", got)
	}
}

func TestCodexSubagentStopReadsOnlyTheSubagentRollout(t *testing.T) {
	h := newHostSession(t, core.AgentCodex)
	h.work()
	h.write(fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","id":"a9","role":"assistant","content":[{"type":"output_text","text":"main text"}]}}`, h.stamp()))
	h.run("SubagentStop", map[string]any{"turn_id": "s9", "agent_id": "sub1", "agent_type": "worker", "agent_transcript_path": nil, "last_assistant_message": "found it"})
	h.run("Stop", map[string]any{"turn_id": "p2"})
	if got := h.query("SELECT group_concat(COALESCE(agent_id, '') || ':' || content) FROM messages m LEFT JOIN message_meta mm ON mm.message_id = m.id WHERE content IN ('main text', 'found it')"); got != "sub1:found it,:main text" && got != ":main text,sub1:found it" {
		t.Fatalf("rows = %q", got)
	}
}

func TestReportedWindowLowersTheCompactionBudget(t *testing.T) {
	for window, want := range map[int]bool{0: false, 10_000: true} {
		h := newHostSession(t, core.AgentClaude)
		messages := make([]map[string]any, 40)
		for i := range messages {
			messages[i] = map[string]any{"role": "user", "external_id": fmt.Sprintf("p%d", i), "content": fmt.Sprintf("prompt %d ", i) + strings.Repeat("detail ", 300)}
		}
		payload, err := json.Marshal(map[string]any{"agent": h.agent, "session_id": h.session, "messages": messages})
		if err != nil {
			t.Fatal(err)
		}
		h.acm(string(payload), "ingest")
		h.run("Stop", map[string]any{"context_window": map[string]any{"context_window_size": window}})
		if got := h.query("SELECT COUNT(*) > 0 FROM summaries") == "1"; got != want {
			t.Errorf("window %d: summaries exist = %t, want %t", window, got, want)
		}
	}
}

func TestParallelSessionStartsInjectOnce(t *testing.T) {
	h := newHostSession(t, core.AgentCodex)
	h.work()
	payload := h.payload(map[string]any{"source": "compact"})
	outputs := make([]string, 6)
	var wg sync.WaitGroup
	for i := range outputs {
		wg.Go(func() {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "--db", h.db, "hook", "--agent", "codex", "--event", "SessionStart")
			cmd.Env = append(os.Environ(), helperProcessEnv+"=1")
			cmd.Stdin = strings.NewReader(payload)
			out, err := cmd.Output()
			if err != nil {
				t.Errorf("hook %d: %v", i, err)
			}
			outputs[i] = strings.TrimSpace(string(out))
		})
	}
	wg.Wait()
	if empty := slices.DeleteFunc(slices.Clone(outputs), func(out string) bool { return out != "" }); len(empty) != len(outputs)-1 {
		t.Fatalf("%d of %d hooks injected the recovery, want 1", len(outputs)-len(empty), len(outputs))
	}
}

// steppingClock moves on by step at every reading, like a slow machine.
type steppingClock struct {
	*testutil.FakeClock

	step time.Duration
}

func (c steppingClock) Now() time.Time {
	c.Advance(c.step)
	return c.FakeClock.Now()
}

func TestLongTranscriptIsStoredOverSeveralHooks(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	const lines = 400
	want := make([]string, 0, lines+2)
	for i := range lines {
		text := fmt.Sprintf("answer %03d ", i) + strings.Repeat("detail ", 700)
		h.write(h.claudeText(fmt.Sprintf("a%03d", i), text))
		want = append(want, "assistant "+text)
	}
	slow := steppingClock{FakeClock: h.clock, step: maxCatchUpTime}
	hook := func(event, prompt string) int {
		t.Helper()
		payload := h.payload(map[string]any{"prompt": prompt, "prompt_id": "p1", "last_assistant_message": "final", "context_window": map[string]any{"context_window_size": 10_000}})
		runRoot(t, newRootCmdWith(newApp(slow)), h.db, payload, "hook", "--agent", "claude-code", "--event", event)
		return len(h.messages())
	}
	first := hook("UserPromptSubmit", "p1")
	if first < 2 || first > lines {
		t.Fatalf("the first hook stored %d rows, want a part of the %d lines and the prompt", first, lines)
	}
	if hook("Stop", ""); h.query("SELECT COUNT(*) FROM summaries") != "0" {
		t.Fatal("the conversation was summarized before its older part arrived")
	}
	for range lines {
		if hook("PreCompact", "") == lines+2 {
			break
		}
	}
	h.assertOrder(append(want, "user p1", "assistant final")...)
}

func TestCommandsNameAutomation(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	h.work()
	found := h.acm("", "grep", "nightly")
	if !strings.Contains(found, " automation]") || strings.Contains(found, " user]") {
		t.Fatalf("grep:\n%s", found)
	}
	if out := h.acm("", "describe", strings.Fields(found)[0]); !strings.Contains(out, "origin:       automation") {
		t.Fatalf("describe:\n%s", out)
	}
}

func TestOpenCodeCheckpointIsNotStoredAsAPrompt(t *testing.T) {
	h := newHostSession(t, core.AgentOpenCode)
	h.acm(`{"agent":"opencode","session_id":"s1","messages":[{"role":"user","content":"<conversation-checkpoint>\nold","external_id":"c1"},{"role":"user","content":"why <conversation-checkpoint>?","external_id":"u1"}]}`, "ingest")
	h.assertOrder("user why <conversation-checkpoint>?")
}
