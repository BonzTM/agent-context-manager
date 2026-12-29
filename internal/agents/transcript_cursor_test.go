package agents

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
)

func claudeEntry(id int) string {
	return fmt.Sprintf(`{"type":"assistant","uuid":"a%d","timestamp":"2026-06-18T12:00:00.%03dZ","message":{"role":"assistant","content":[{"type":"text","text":"text %d"}]}}`+"\n", id, id%1000, id)
}

func writeTranscript(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFrom(t *testing.T, agent core.Agent, path string, cursor core.TranscriptCursor) TranscriptBatch {
	t.Helper()
	batch, err := ReadTranscript(agent, TranscriptSource{Path: path}, cursor, math.MaxInt64)
	if err != nil {
		t.Fatalf("read transcript: %v", err)
	}
	return batch
}

func assertIDs(t *testing.T, batch TranscriptBatch, want ...string) {
	t.Helper()
	got := make([]string, 0, len(batch.Messages))
	for _, m := range batch.Messages {
		got = append(got, m.ExternalID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("messages = %v, want %v", got, want)
	}
}

func TestReadTranscriptResumesAtCursor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeTranscript(t, path, claudeEntry(1)+claudeEntry(2))
	first := readFrom(t, core.AgentClaude, path, core.TranscriptCursor{})
	assertIDs(t, first, "a1", "a2")

	writeTranscript(t, path, claudeEntry(1)+claudeEntry(2)+claudeEntry(3))
	second := readFrom(t, core.AgentClaude, path, first.Cursor)
	assertIDs(t, second, "a3")
	if second.Report.Restarted || second.Report.Lines != 1 {
		t.Fatalf("resumed read = %+v, want one new line", second.Report)
	}
	assertIDs(t, readFrom(t, core.AgentClaude, path, second.Cursor))
}

func TestReadTranscriptLeavesAPartialLineForLater(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	entry := claudeEntry(2)
	writeTranscript(t, path, claudeEntry(1)+entry[:40])
	first := readFrom(t, core.AgentClaude, path, core.TranscriptCursor{})
	assertIDs(t, first, "a1")
	if first.Report.Malformed != 0 {
		t.Fatalf("a line still being written was reported malformed: %+v", first.Report)
	}
	writeTranscript(t, path, claudeEntry(1)+entry)
	assertIDs(t, readFrom(t, core.AgentClaude, path, first.Cursor), "a2")
}

func TestReadTranscriptRestartsWhenTheFileChanged(t *testing.T) {
	for name, content := range map[string]string{
		"truncated":                claudeEntry(7),
		"replaced by a longer one": claudeEntry(7) + claudeEntry(8) + claudeEntry(9) + claudeEntry(10),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.jsonl")
			writeTranscript(t, path, claudeEntry(1)+claudeEntry(2)+claudeEntry(3))
			cursor := readFrom(t, core.AgentClaude, path, core.TranscriptCursor{}).Cursor
			writeTranscript(t, path, content)
			batch := readFrom(t, core.AgentClaude, path, cursor)
			if !batch.Report.Restarted || len(batch.Messages) != strings.Count(content, "\n") {
				t.Fatalf("got %d messages, restarted=%v; want the whole new file", len(batch.Messages), batch.Report.Restarted)
			}
		})
	}
}

// Codex compresses and archives a rollout; the text and so the cursor stay valid.
func TestReadTranscriptResumesInAnArchivedCompressedCopy(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "sessions", "2026", "06", "25", "rollout-x.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(oneTurnRollout, "\n")
	writeTranscript(t, path, lines[0])
	cursor := readFrom(t, core.AgentCodex, path, core.TranscriptCursor{}).Cursor
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	writeCompressedRollout(t, filepath.Join(home, "archived_sessions", "rollout-x.jsonl.zst"))

	batch := readFrom(t, core.AgentCodex, path, cursor)
	assertIDs(t, batch, "a1")
	if batch.Report.Restarted || batch.Messages[0].TurnID != "turn-1" {
		t.Fatalf("restarted=%v turn=%q; want a resumed read that remembers the turn", batch.Report.Restarted, batch.Messages[0].TurnID)
	}
}

func TestReadTranscriptPassesTheOldLineLimit(t *testing.T) {
	const filler = 100_500
	path := filepath.Join(t.TempDir(), "long.jsonl")
	writeTranscript(t, path, claudeEntry(1)+strings.Repeat("{\"type\":\"progress\"}\n", filler)+claudeEntry(2))
	batch := readFrom(t, core.AgentClaude, path, core.TranscriptCursor{})
	assertIDs(t, batch, "a1", "a2")
	if batch.Report.Lines != filler+2 {
		t.Fatalf("lines = %d, want %d", batch.Report.Lines, filler+2)
	}
}

func TestReadTranscriptIsBoundedPerBatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeTranscript(t, path, claudeEntry(1)+claudeEntry(2)+claudeEntry(3))
	var cursor core.TranscriptCursor
	for id := 1; id <= 3; id++ {
		batch, err := ReadTranscript(core.AgentClaude, TranscriptSource{Path: path}, cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		assertIDs(t, batch, fmt.Sprintf("a%d", id))
		if !batch.More {
			t.Fatal("a bounded read must report that more may follow")
		}
		cursor = batch.Cursor
	}
}

func TestReadTranscriptSkipsAnOversizedLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	var content bytes.Buffer
	content.WriteString(claudeEntry(1))
	content.Write(bytes.Repeat([]byte("x"), transcriptMaxLine+1))
	content.WriteString("\n" + claudeEntry(2))
	writeTranscript(t, path, content.String())
	batch := readFrom(t, core.AgentClaude, path, core.TranscriptCursor{})
	assertIDs(t, batch, "a1", "a2")
	if batch.Report.Malformed != 1 {
		t.Fatalf("malformed = %d, want 1", batch.Report.Malformed)
	}
	assertIDs(t, readFrom(t, core.AgentClaude, path, batch.Cursor))
}

func TestClaudeStringContentIsNotMalformed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeTranscript(t, path, `{"type":"user","promptId":"p1","origin":{"kind":"human"},"message":{"role":"user","content":"typed text"}}
{"type":"user","promptId":"p1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}
{"type":"assistant","uuid":"a1","message":{"role":"assistant","content":"plain text"}}
{"type":"system","content":null}
{broken
`)
	batch := readFrom(t, core.AgentClaude, path, core.TranscriptCursor{})
	assertIDs(t, batch, "a1")
	if batch.Report.Malformed != 1 {
		t.Fatalf("malformed = %d, want only the broken line", batch.Report.Malformed)
	}
	if len(batch.Hints) != 1 || batch.Hints[0].Content != "typed text" || batch.Hints[0].Origin != core.OriginHuman {
		t.Fatalf("origin hints = %+v", batch.Hints)
	}
}

func TestPromptOriginFromText(t *testing.T) {
	for prompt, want := range map[string]core.Origin{
		"<task-notification>\ndone":                     core.OriginAutomation,
		`<cross-session-message from="x">hi`:            core.OriginAutomation,
		"<scheduled-task name=\"n\">":                   core.OriginAutomation,
		"<system-reminder>x</system-reminder>\nfix it":  core.OriginUnknown,
		"<task-notifications-are-broken> please look":   core.OriginUnknown,
		"why does <task-notification> show up in chat?": core.OriginUnknown,
		"<":     core.OriginUnknown,
		"hello": core.OriginUnknown,
	} {
		if got := promptOrigin(core.AgentClaude, prompt); got != want {
			t.Errorf("promptOrigin(%q) = %q, want %q", prompt, got, want)
		}
	}
}
