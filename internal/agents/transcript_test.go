package agents

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/bonztm/agent-context-manager/internal/core"
)

const oneTurnRollout = `{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1"}}
{"type":"response_item","payload":{"type":"message","role":"assistant","id":"a1","content":[{"type":"output_text","text":"compressed answer"}]}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-1"}}
`

// readWhole reads a transcript from the start.
func readWhole(agent core.Agent, path string) ([]core.IngestMessage, TranscriptReport, error) {
	batch, err := ReadTranscript(agent, TranscriptSource{Path: path}, core.TranscriptCursor{}, math.MaxInt64)
	return batch.Messages, batch.Report, err
}

func writeCompressedRollout(t *testing.T, path string) {
	t.Helper()
	writeZstd(t, path, oneTurnRollout)
}

func writeZstd(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = encoder.Close() }()
	if err := os.WriteFile(path, encoder.EncodeAll([]byte(content), nil), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertOneTurn(t *testing.T, messages []core.IngestMessage, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(messages) != 1 || messages[0].ExternalID != "a1" || messages[0].FinalSlotID != "turn-1" || messages[0].Content != "compressed answer" {
		t.Fatalf("unexpected messages: %+v", messages)
	}
}

func TestCodexRolloutReadsCompressedCopy(t *testing.T) {
	recorded := filepath.Join(t.TempDir(), "sessions", "2026", "06", "25", "rollout-x.jsonl")
	writeCompressedRollout(t, recorded+".zst")

	messages, _, err := readWhole(core.AgentCodex, recorded)
	assertOneTurn(t, messages, err)
}

func TestCodexRolloutReadsArchivedCopy(t *testing.T) {
	home := t.TempDir()
	recorded := filepath.Join(home, "sessions", "2026", "06", "25", "rollout-x.jsonl")
	writeCompressedRollout(t, filepath.Join(home, "archived_sessions", "rollout-x.jsonl.zst"))

	messages, _, err := readWhole(core.AgentCodex, recorded)
	assertOneTurn(t, messages, err)
}

func TestMissingRolloutWrapsNotExist(t *testing.T) {
	recorded := filepath.Join(t.TempDir(), "sessions", "2026", "06", "25", "gone.jsonl")

	_, _, err := readWhole(core.AgentCodex, recorded)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist", err)
	}
}

func TestCorruptCompressedRolloutIsAnError(t *testing.T) {
	recorded := filepath.Join(t.TempDir(), "rollout-x.jsonl")
	if err := os.WriteFile(recorded+".zst", []byte("not zstd"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, err := readWhole(core.AgentCodex, recorded)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want a read error that is not os.ErrNotExist", err)
	}
}

func TestClaudeTranscriptHasNoCodexFallbacks(t *testing.T) {
	recorded := filepath.Join(t.TempDir(), "transcript.jsonl")
	writeCompressedRollout(t, recorded+".zst")

	_, _, err := readWhole(core.AgentClaude, recorded)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist", err)
	}
}

func TestAntigravityTranscriptPrefersFullCopy(t *testing.T) {
	dir := t.TempDir()
	compact := filepath.Join(dir, "transcript.jsonl")
	full := filepath.Join(dir, "transcript_full.jsonl")
	compactLines := `{"step_index":0,"type":"USER_INPUT","content":"<USER_REQUEST>\nhi\n</USER_REQUEST>"}
{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_file"}]}
{"step_index":2,"type":"PLANNER_RESPONSE","content":"truncated preview","truncated_fields":["content"]}
`
	fullLines := `{"step_index":0,"type":"USER_INPUT","content":"<USER_REQUEST>\nhi\n</USER_REQUEST>"}
{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_file"}]}
{"step_index":2,"type":"PLANNER_RESPONSE","content":"full untruncated assistant reply"}
not valid json
`
	if err := os.WriteFile(compact, []byte(compactLines), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(fullLines), 0o600); err != nil {
		t.Fatal(err)
	}

	messages, report, err := readWhole(core.AgentAntigravity, compact)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(messages) != 1 || messages[0].Content != "full untruncated assistant reply" || messages[0].ExternalID != "antigravity:step:2" {
		t.Fatalf("unexpected messages: %+v", messages)
	}
	if report.Malformed != 1 || report.Assistant != 1 {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestAntigravityTranscriptFallsBackToCompactCopy(t *testing.T) {
	compact := filepath.Join(t.TempDir(), "transcript.jsonl")
	lines := `{"step_index":5,"type":"PLANNER_RESPONSE","content":"compact answer"}` + "\n"
	if err := os.WriteFile(compact, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	messages, _, err := readWhole(core.AgentAntigravity, compact)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(messages) != 1 || messages[0].Content != "compact answer" || messages[0].ExternalID != "antigravity:step:5" {
		t.Fatalf("unexpected messages: %+v", messages)
	}
}
