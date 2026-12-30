package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/store"
	"github.com/bonztm/agent-context-manager/internal/testutil"
)

const (
	quotaRule   = "The zircon quota is forty tenants per shard."
	quotaPrompt = "What is the zircon quota for each shard?"
)

// remember stores a statement of an earlier session.
func (h *hostSession) remember(session, role, text string) {
	h.t.Helper()
	h.clock.Advance(1_000_000_000)
	payload, err := json.Marshal(map[string]any{"agent": h.agent, "session_id": session, "messages": []map[string]string{{"role": role, "content": text, "external_id": session + text}}})
	if err != nil {
		h.t.Fatal(err)
	}
	runACM(h.t, h.db, string(payload), "ingest")
}

// ask sends a prompt through the prompt event of the host and returns the text
// that the model receives.
func (h *hostSession) ask(id, prompt string) string {
	h.t.Helper()
	if h.agent != core.AgentAntigravity {
		return recalled(h.t, h.run("UserPromptSubmit", map[string]any{"prompt": prompt, "prompt_id": id, "turn_id": id}))
	}
	output := h.run("PreInvocation", map[string]any{"conversationId": h.session, "invocationNum": 0, "lastUserInput": prompt, "initialNumSteps": h.clock.Now().Unix()})
	if output == "{}" {
		return ""
	}
	var decoded struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	decoder := json.NewDecoder(strings.NewReader(output))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil || len(decoded.InjectSteps) != 1 {
		h.t.Fatalf("output is not one injected step: %v\n%s", err, output)
	}
	return decoded.InjectSteps[0].SystemMessage.SystemMessage
}

func recalled(t *testing.T, output string) string {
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
	if err := json.Unmarshal([]byte(output), &decoded); err != nil || decoded.Output.Event != "UserPromptSubmit" {
		t.Fatalf("hook output is not one UserPromptSubmit object: %v\n%.300s", err, output)
	}
	return decoded.Output.Context
}

func (h *hostSession) failures() string {
	content, err := os.ReadFile(filepath.Join(filepath.Dir(h.db), hookFailuresName))
	if err != nil && !os.IsNotExist(err) {
		h.t.Fatal(err)
	}
	return string(content)
}

func TestRecallOnEachHookHost(t *testing.T) {
	for _, agent := range []core.Agent{core.AgentClaude, core.AgentCodex, core.AgentAntigravity} {
		t.Run(string(agent), func(t *testing.T) {
			h := newHostSession(t, agent)
			h.remember("earlier", "user", quotaRule)
			if got := h.ask("p0", "Thanks, go on."); got != "" {
				t.Fatalf("a prompt without a subject got %q", got)
			}
			if got := h.ask("p1", quotaPrompt); !strings.Contains(got, "] "+quotaRule+"\n") {
				t.Fatalf("recall = %q", got)
			}
			if got := h.ask("p2", quotaPrompt+" Again, please."); got != "" {
				t.Fatalf("the statement came twice: %q", got)
			}
			if got := h.failures(); got != "" {
				t.Fatalf("failures: %s", got)
			}
		})
	}
}

func TestRecallLeavesOutLiveStatements(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	h.ask("p1", "Remember: "+quotaRule)
	for i := range 12 { // more than a fresh tail
		h.ask(fmt.Sprint("n", i), fmt.Sprintf("Please rename variable number %d.", i))
	}
	if got := h.ask("p2", quotaPrompt); got != "" {
		t.Fatalf("a live statement came back: %q", got)
	}
}

func TestRecallAfterACompaction(t *testing.T) {
	for agent, kept := range map[core.Agent]bool{core.AgentClaude: false, core.AgentCodex: true} {
		t.Run(string(agent), func(t *testing.T) {
			h := newHostSession(t, agent)
			h.remember("earlier", "assistant", "The basalt retention is ninety days for audit rows.")
			h.ask("p1", "Remember: "+quotaRule)
			if got := h.ask("p2", "What is the basalt retention for audit rows?"); !strings.Contains(got, "ninety days") {
				t.Fatalf("recall before the compaction = %q", got)
			}
			for i := range 45 { // the recovery block quotes at most 40 prompts
				h.ask(fmt.Sprint("n", i), fmt.Sprintf("Please rename variable number %d. %s", i, strings.Repeat("Mind the callers. ", 60)))
			}
			h.run("PreCompact", map[string]any{"trigger": "auto"})
			h.run("PostCompact", map[string]any{"trigger": "auto", "compact_summary": "Variables were renamed."})
			h.run("SessionStart", map[string]any{"source": "compact"})
			if got := h.ask("p3", "What is the basalt retention for audit rows?"); !strings.Contains(got, "ninety days") {
				t.Errorf("the compaction removed the earlier injection, but recall = %q", got)
			}
			got := h.ask("p4", quotaPrompt)
			if strings.Contains(got, quotaRule) == kept {
				t.Errorf("the host keeps the prompt: %v, recall = %q", kept, got)
			}
		})
	}
}

func TestRecallKeepsTheMessagesThatClaudePreserved(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	h.ask("p1", "Please note the limits.")
	h.write(h.claudeText("kept-entry", quotaRule))
	for i := range 12 {
		h.ask(fmt.Sprint("n", i), fmt.Sprintf("Please rename variable number %d.", i))
	}
	h.run("PreCompact", map[string]any{"trigger": "auto"})
	h.write(fmt.Sprintf(`{"type":"system","subtype":"compact_boundary","timestamp":%q,"compactMetadata":{"preservedMessages":{"uuids":[%q]}}}`, h.stamp(), "kept-entry"))
	h.run("PostCompact", map[string]any{"trigger": "auto", "compact_summary": "Variables were renamed."})
	if got := h.ask("p2", quotaPrompt); got != "" {
		t.Fatalf("a preserved message came back: %q", got)
	}
	if got := h.query("SELECT COUNT(*) FROM messages WHERE content = '" + quotaRule + "'"); got != "1" {
		t.Fatalf("the statement was stored %s times", got)
	}
}

func TestAutomatedPromptsGetNoRecall(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	h.remember("earlier", "user", quotaRule)
	if got := h.ask("p1", "<task-notification>zircon quota shard tenants</task-notification>"); got != "" {
		t.Errorf("Claude Code notification got %q", got)
	}
	h = newHostSession(t, core.AgentCodex)
	h.remember("earlier", "user", quotaRule)
	h.write(fmt.Sprintf(`{"type":"event_msg","timestamp":%q,"payload":{"type":"task_started","turn_id":"p1","turn_attribution":{"turn_trigger":"automation_cron_scheduled"}}}`, h.stamp()))
	if got := h.ask("p1", quotaPrompt); got != "" {
		t.Errorf("Codex automation got %q", got)
	}
}

func TestSubagentPromptGetsNoRecall(t *testing.T) {
	h := newHostSession(t, core.AgentCodex)
	h.remember("earlier", "user", quotaRule)
	if got := h.run("UserPromptSubmit", map[string]any{"prompt": quotaPrompt, "turn_id": "p1", "agent_id": "sub"}); got != "" {
		t.Fatalf("subagent got %q", got)
	}
}

func TestRecallNeverShowsToolOutput(t *testing.T) {
	h := newHostSession(t, core.AgentCodex)
	h.remember("earlier", "tool", "zircon quota shard: forty tenants")
	if got := h.ask("p1", quotaPrompt); got != "" {
		t.Fatalf("tool output was injected: %q", got)
	}
	if got := runACM(t, h.db, "", "grep", "zircon"); !strings.Contains(got, "forty tenants") {
		t.Fatalf("acm grep lost the tool output: %q", got)
	}
}

func TestLaterDecisionReplacesTheEarlierOne(t *testing.T) {
	h := newHostSession(t, core.AgentCodex)
	h.remember("one", "assistant", "I keep the zircon quota at forty.")
	h.remember("two", "user", "The zircon quota is ninety from now on.")
	got := h.ask("p1", "What is the zircon quota?")
	if !strings.Contains(got, "ninety") || strings.Contains(got, "forty") {
		t.Fatalf("recall = %q", got)
	}
}

func TestRecallWorksDuringTheStorageUpgrade(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	h.remember("earlier", "user", quotaRule)
	h.remember("earlier", "tool", "zircon quota shard output")
	h.exec(testutil.LegacySearchLayout()...)
	if got := h.ask("p1", quotaPrompt); !strings.Contains(got, quotaRule) || strings.Contains(got, "output") {
		t.Fatalf("recall = %q", got)
	}
}

func (h *hostSession) exec(statements ...string) {
	h.t.Helper()
	db, err := store.Open(h.t.Context(), h.db)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, statement := range statements {
		if _, err := db.SQL().ExecContext(h.t.Context(), statement); err != nil {
			h.t.Fatal(err)
		}
	}
}

// A broken recall costs the recall and nothing else.
func TestRecallFailureKeepsTheCapture(t *testing.T) {
	h := newHostSession(t, core.AgentAntigravity)
	h.remember("earlier", "user", quotaRule)
	h.exec("DROP TABLE recall_injections")
	if got := h.ask("p1", quotaPrompt); got != "" {
		t.Fatalf("recall = %q", got)
	}
	if got := h.query("SELECT COUNT(*) FROM messages"); got != "2" {
		t.Fatalf("%s messages, want the prompt captured", got)
	}
	if got := h.failures(); !strings.Contains(got, `"stage":"recall"`) || strings.Contains(got, "zircon") {
		t.Fatalf("failure record = %q", got)
	}
}

func TestOpenCodeRecall(t *testing.T) {
	h := newHostSession(t, core.AgentOpenCode)
	h.remember("earlier", "user", quotaRule)
	plan := func(prompt string) string {
		t.Helper()
		body, err := json.Marshal(map[string]any{"session_id": h.session, "prompt": prompt})
		if err != nil {
			t.Fatal(err)
		}
		return decodeOpenCodePlan(t, runACM(t, h.db, string(body), "opencode-context")).RecallText
	}
	h.remember(h.session, "user", quotaPrompt)
	first := plan(quotaPrompt)
	if !strings.Contains(first, quotaRule) {
		t.Fatalf("recall = %q", first)
	}
	// The host drops the text after each request, so the next one needs it again.
	if second := plan(quotaPrompt); second != first {
		t.Fatalf("second request = %q", second)
	}
	h.remember(h.session, "user", "The basalt retention is ninety days.")
	if got := plan("What is the basalt retention?"); got != "" {
		t.Fatalf("a live statement came back: %q", got)
	}
	automated := `{"agent":"opencode","session_id":"s1","messages":[{"role":"user","content":"zircon quota shard","external_id":"auto","origin":"automation"}]}`
	h.clock.Advance(1_000_000_000)
	runACM(t, h.db, automated, "ingest")
	if got := plan("zircon quota shard"); got != "" {
		t.Fatalf("an automated prompt got %q", got)
	}
	h.exec("DROP TABLE recall_injections")
	h.remember(h.session, "user", quotaPrompt+" ")
	body := fmt.Sprintf(`{"session_id":%q,"prompt":%q}`, h.session, quotaPrompt)
	if got := decodeOpenCodePlan(t, runACM(t, h.db, body, "opencode-context")); got.Version != 1 || got.RecallText != "" {
		t.Fatalf("a failed recall broke the plan: %+v", got)
	}
}
