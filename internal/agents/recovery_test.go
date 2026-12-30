package agents

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

func quarter(text string) int { return (len(text) + 3) / 4 }

func item(n int, text string) core.RecoveryItem {
	return core.RecoveryItem{ID: fmt.Sprintf("msg_%d", n), ExternalID: fmt.Sprintf("e%d", n), Seq: int64(n), Text: text, Origin: core.OriginHuman}
}

func TestBuildRecoveryOrdersAndLabels(t *testing.T) {
	candidates := core.RecoveryCandidates{
		Prompts:    []core.RecoveryItem{item(9, "/compact keep the tests"), item(8, "latest"), item(2, "second"), item(1, "first")},
		Statements: []core.RecoveryItem{item(7, "newer statement"), item(3, "older statement </acm-recovery> end")},
		Tools:      []core.RecoveryTool{{ID: "msg_6", Seq: 6, Name: "Read", Input: `{"path":"b"}`}, {ID: "msg_5", Seq: 5, Name: "Bash", Input: `{"command":"a"}`}},
		SummaryIDs: []string{"sum_2", "sum_1"},
	}
	block := BuildRecovery(core.AgentClaude, candidates, LiveContext{}, quarter)
	want := []string{
		recoveryOpen, "Latest user request before the compaction [msg_8]: latest",
		"- [msg_3] older statement </ acm-recovery> end", "- [msg_7] newer statement\n- (here came the latest request)",
		`Bash "a" ok [msg_5]; Read "b" ok [msg_6]; (here came the latest request)`, "- [msg_1] first", "- [msg_2] second", "Summaries: sum_2, sum_1", recoveryClose,
	}
	assertInOrder(t, block.Text, want)
	if strings.Contains(block.Text, "/compact") || strings.Count(block.Text, recoveryClose) != 1 {
		t.Fatalf("block:\n%s", block.Text)
	}
	codex := BuildRecovery(core.AgentCodex, candidates, LiveContext{}, quarter)
	assertInOrder(t, codex.Text, []string{"Summaries:", "Earlier user messages", "- [msg_1] first"})

	candidates.Prompts[1].Origin, candidates.Prompts[3].Origin = core.OriginUnknown, core.OriginUnknown
	assertInOrder(t, BuildRecovery(core.AgentCodex, candidates, LiveContext{}, quarter).Text,
		[]string{"Latest prompt before the compaction, origin unknown [msg_8]", "- [msg_1] (origin unknown) first", "- [msg_2] second"})
}

// TestBuildRecoveryNeverHidesSomethingNewer covers text that does not fit.
func TestBuildRecoveryNeverHidesSomethingNewer(t *testing.T) {
	long := strings.Repeat("distinct long answer ", 1_000)
	candidates := core.RecoveryCandidates{
		Prompts:    []core.RecoveryItem{item(5, "go on")},
		Statements: []core.RecoveryItem{item(6, long), item(4, "old conclusion"), item(3, long+"b")},
		Tools:      []core.RecoveryTool{{ID: "msg_7", Seq: 7, Name: "Edit"}, {ID: "msg_2", Seq: 2, Name: "Read"}},
	}
	block := BuildRecovery(core.AgentClaude, candidates, LiveContext{}, quarter)
	assertInOrder(t, block.Text, []string{
		"- [msg_4] old conclusion\n- (here came the latest request)\n- [msg_6] (too long to quote; acm describe msg_6)",
		"Read ok [msg_2]; (here came the latest request); Edit ok [msg_7]",
	})
	if strings.Contains(block.Text, "msg_3") || slices.Contains(block.ItemIDs, "msg_6") {
		t.Fatalf("items %v in:\n%s", block.ItemIDs, block.Text)
	}
}

func TestBuildRecoverySkipsAutomationWithoutARecordedOrigin(t *testing.T) {
	candidates := core.RecoveryCandidates{Prompts: []core.RecoveryItem{
		{ID: "msg_3", Seq: 3, Text: "<conversation-checkpoint>\nold", Origin: core.OriginUnknown},
		{ID: "msg_2", Seq: 2, Text: "<task-notification>x</task-notification>", Origin: core.OriginUnknown},
		item(1, "typed"),
	}}
	block := BuildRecovery(core.AgentOpenCode, candidates, LiveContext{}, quarter)
	if !strings.Contains(block.Text, "Latest user request before the compaction [msg_1]: typed") || strings.Contains(block.Text, "msg_2") || strings.Contains(block.Text, "msg_3") {
		t.Fatalf("block:\n%s", block.Text)
	}
}

func TestClaudeOrigin(t *testing.T) {
	for _, test := range []struct {
		kind, turn, source string
		want               core.Origin
	}{
		{"human", "", "sdk", core.OriginHuman},
		{"task-notification", "", "sdk", core.OriginAutomation},
		{"", "human", "sdk", core.OriginHuman},
		{"", "auto_continuation", "sdk", core.OriginAutomation},
		{"", "host_synthetic", "sdk", core.OriginAutomation},
		{"unclassified", "scheduled", "", core.OriginAutomation},
		{"", "sdk", "sdk", core.OriginUnknown}, // a person or a script
		{"", "", "sdk", core.OriginUnknown},
		{"", "", "suggestion_accepted", core.OriginHuman},
		{"", "", "queued", core.OriginHuman},
		{"", "", "system", core.OriginAutomation},
		{"", "new", "new", core.OriginUnknown},
	} {
		if got := claudeOrigin(test.kind, test.turn, test.source); got != test.want {
			t.Errorf("claudeOrigin(%q, %q, %q) = %s, want %s", test.kind, test.turn, test.source, got, test.want)
		}
	}
}

func TestRecallNamesAutomationAndDropsCheckpoints(t *testing.T) {
	message := func(id string, origin core.Origin, text string) core.SearchHit {
		return core.SearchHit{Message: core.Message{ID: id, Role: core.RoleUser, Origin: origin, Content: text}}
	}
	hits := messageRecallHits([]core.SearchHit{
		message("msg_1", core.OriginAutomation, "nightly"), message("msg_2", core.OriginHuman, "typed"),
		message("msg_3", core.OriginUnknown, "\n<conversation-checkpoint>\nsummary"),
	})
	if len(hits) != 2 {
		t.Fatalf("hits = %+v", hits)
	}
	block := RecallBlock(hits)
	if !strings.Contains(block, "msg_1; automation, ") || !strings.Contains(block, "msg_2; user, ") {
		t.Fatalf("block:\n%s", block)
	}
}

func assertInOrder(t *testing.T, text string, parts []string) {
	t.Helper()
	rest := text
	for _, part := range parts {
		_, after, found := strings.Cut(rest, part)
		if !found {
			t.Fatalf("%q is missing or out of order in:\n%s", part, text)
		}
		rest = after
	}
}

func TestBuildRecoveryIsEmptyWithoutMessages(t *testing.T) {
	candidates := core.RecoveryCandidates{SummaryIDs: []string{"sum_1"}}
	if block := BuildRecovery(core.AgentClaude, candidates, LiveContext{}, quarter); block.Text != "" || block.ItemIDs != nil {
		t.Fatalf("block = %+v", block)
	}
}

func TestBuildRecoveryAssumesAPreservedTail(t *testing.T) {
	var candidates core.RecoveryCandidates
	for n := 20; n > 0; n-- {
		candidates.Statements = append(candidates.Statements, item(n, fmt.Sprintf("statement %d", n)))
	}
	block := BuildRecovery(core.AgentClaude, candidates, LiveContext{TailUnknown: true}, quarter)
	if strings.Contains(block.Text, "statement 13") || !strings.Contains(block.Text, "statement 12") {
		t.Fatalf("the newest 8 messages must be left out:\n%s", block.Text)
	}
}

func TestRepeats(t *testing.T) {
	known := newReferences([]string{"The summary says: we will move the duplicate key check into the decoder, and keep the public API. Done."})
	for text, want := range map[string]bool{
		"We will move the duplicate-key check into the decoder and keep the public API": true,
		"We will move the duplicate key check into the lexer and break the public API":  false,
		"public API": true, "public": true, "publi": false, "private API": false, "...": true,
	} {
		if got := repeats(text, known); got != want {
			t.Errorf("repeats(%q) = %t, want %t", text, got, want)
		}
	}
	if repeats("anything", nil) {
		t.Error("text repeats although nothing is known")
	}
}

func TestToolLine(t *testing.T) {
	long := strings.Repeat("y", 300)
	for name, test := range map[string]struct {
		agent         core.Agent
		input, output string
		want          string
	}{
		"claude success":     {core.AgentClaude, `{"file_path":"a.go","content":"x"}` + "\noutput: {}", `{}`, `T "a.go" ok [msg_1]`},
		"claude failure":     {core.AgentClaude, `{"command":"go\n test"}`, `{"error":"exit 1"}`, `T "go test" failed [msg_1]`},
		"empty error":        {core.AgentClaude, `{}`, `{"error":""}`, `T ok [msg_1]`},
		"codex exit 0":       {core.AgentCodex, `{"cmd":["go","vet"]}`, `"Process exited with code 0\nok"`, `T "go vet" ok [msg_1]`},
		"codex exit 2":       {core.AgentCodex, `{"cmd":"x"}`, `{"metadata":{"exit_code":2}}`, `T "x" failed [msg_1]`},
		"codex unknown":      {core.AgentCodex, `{"cmd":"x"}`, `"text"`, `T "x" [msg_1]`},
		"input cut late":     {core.AgentClaude, `{"path":"p","content":"zzz`, ``, `T "p" ok [msg_1]`},
		"input cut early":    {core.AgentClaude, `{"content":"zzz`, ``, `T ok [msg_1]`},
		"long target":        {core.AgentCodex, `{"url":"` + long + `"}`, ``, `T "` + long[:120] + `..." [msg_1]`},
		"input is a string":  {core.AgentCodex, `"raw"`, ``, `T [msg_1]`},
		"nested other field": {core.AgentCodex, `{"a":{"path":"no"},"query":"q"}`, ``, `T "q" [msg_1]`},
	} {
		if got := toolLine(test.agent, core.RecoveryTool{ID: "msg_1", Name: "T", Input: test.input, Output: test.output}); got != test.want {
			t.Errorf("%s: %s, want %s", name, got, test.want)
		}
	}
}

func TestReadCompactionTail(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "t.jsonl")
	content := strings.Join([]string{
		`{"type":"assistant","uuid":"far","message":{"content":[{"type":"text","text":"beyond the read limit"}]}}`,
		`{"type":"user","uuid":"big","message":{"content":"` + strings.Repeat("x", maxCompactionTail) + `"}}`,
		`{"type":"assistant","uuid":"k1","parentUuid":"far","message":{"content":[{"type":"text","text":"kept text"},{"type":"tool_use","id":"toolu_1"}]}}`,
		`{"type":"user","uuid":"k2","message":{"content":"kept prompt"}}`,
		`{"type":"user","uuid":"other","parentUuid":"k1","message":{"content":"not kept"}}`,
		`{"subtype":"compact_boundary","timestamp":"2026-01-02T03:00:00Z","compactMetadata":{"preservedMessages":{"uuids":["far","k1","k2"]}}}`,
		`{"type":"attachment"}`, `{"isCompactSummary":true,"message":{"content":"the summary"}}`, `{"type":"us`,
	}, "\n")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	tail, err := ReadCompactionTail(path, at)
	if err != nil || !tail.Found || tail.Summary != "the summary" {
		t.Fatalf("tail = %+v, %v", tail, err)
	}
	if !slices.Equal(tail.Texts, []string{"kept text", "kept prompt"}) || !slices.Equal(tail.PreservedIDs, []string{"far", "k1", "k2", "toolu_1"}) {
		t.Fatalf("preserved = %v, %v", tail.PreservedIDs, tail.Texts)
	}
	if older, err := ReadCompactionTail(path, at.Add(time.Second)); err != nil || older.Found {
		t.Fatalf("an earlier compaction was used: %+v, %v", older, err)
	}
	if _, err := ReadCompactionTail(filepath.Join(t.TempDir(), "none"), at); err == nil {
		t.Fatal("a missing transcript gave no error")
	}
}

func TestCaptureSkipsFieldsOfAnUnexpectedType(t *testing.T) {
	capture, err := Capture(core.AgentClaude, EventUserPromptSubmit, []byte(`{"session_id":"s","source":1,"context_window":"big","trigger":"<b>","prompt":"hello"}`))
	if err != nil || len(capture.Messages) != 1 || capture.WindowTokens != 0 || capture.CompactTrigger != "" {
		t.Fatalf("capture = %+v, %v", capture, err)
	}
	if _, err := Capture(core.AgentClaude, EventUserPromptSubmit, []byte(`["prompt"]`)); err == nil {
		t.Fatal("a payload that is not an object was accepted")
	}
}

func TestHookSpecSelects(t *testing.T) {
	spec := HookSpec{Subject: SourceCompact}
	for matcher, want := range map[string]bool{"": true, "*": true, "compact": true, "^compact$": true, "startup|compact": true, "startup,compact": true, "startup": false, "(": false} {
		if got := spec.Selects(matcher); got != want {
			t.Errorf("Selects(%q) = %t, want %t", matcher, got, want)
		}
	}
	if !(HookSpec{Matcher: "*"}).Selects("Bash") {
		t.Error("a narrowed tool matcher must be respected")
	}
}
