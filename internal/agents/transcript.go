package agents

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// transcriptScanBuffer bounds a single transcript line. Claude Code lines carry
// whole assistant turns including tool payloads, so allow large ones.
// transcriptZstdMaxWindow bounds decoder memory for compressed Codex rollouts.
const (
	transcriptScanBuffer    = 16 * 1024 * 1024
	transcriptMaxLines      = 100_000
	transcriptZstdMaxWindow = 64 * 1024 * 1024
)

// TranscriptReport describes bounded reconciliation work without exposing
// transcript contents in logs or diagnostics.
type TranscriptReport struct {
	Lines        int
	Malformed    int
	Assistant    int
	LimitReached bool
}

// transcriptLine is the subset of a Claude Code transcript JSONL entry that
// assistant-text capture needs. Unknown fields are ignored.
type transcriptLine struct {
	Type    string `json:"type"`
	UUID    string `json:"uuid"`
	Message struct {
		Role    string        `json:"role"`
		Content []textContent `json:"content"`
	} `json:"message"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type codexTranscriptLine struct {
	Type    string `json:"type"`
	Payload struct {
		Type    string        `json:"type"`
		Role    string        `json:"role"`
		ID      string        `json:"id"`
		Content []textContent `json:"content"`
	} `json:"payload"`
}

type codexEventLine struct {
	Type    string `json:"type"`
	Payload struct {
		Type   string `json:"type"`
		TurnID string `json:"turn_id"`
	} `json:"payload"`
}

type antigravityTranscriptLine struct {
	StepIndex *int   `json:"step_index"`
	Type      string `json:"type"`
	Content   string `json:"content"`
}

type codexTranscriptState struct {
	turnID  string
	pending core.IngestMessage
}

// ReconcileTranscriptAssistant reads a supported host transcript and returns
// final assistant text with stable source IDs plus bounded scan diagnostics.
// The error wraps os.ErrNotExist when no copy of the transcript exists.
func ReconcileTranscriptAssistant(agent core.Agent, path string) ([]core.IngestMessage, TranscriptReport, error) {
	f, err := openTranscript(agent, path)
	if err != nil {
		return nil, TranscriptReport{}, fmt.Errorf("agents: open transcript: %w", err)
	}
	defer func() { _ = f.Close() }()

	var out []core.IngestMessage
	var report TranscriptReport
	var codexState codexTranscriptState
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), transcriptScanBuffer)
	for sc.Scan() {
		if report.Lines == transcriptMaxLines {
			report.LimitReached = true
			break
		}
		report.Lines++
		raw := sc.Bytes()
		if len(raw) == 0 {
			continue
		}
		message, relevant, malformed := parseTranscriptRecord(agent, raw, &codexState)
		if malformed {
			report.Malformed++
			continue
		}
		if !relevant {
			continue
		}
		out = append(out, message)
		report.Assistant++
	}
	if err := sc.Err(); err != nil {
		return nil, report, fmt.Errorf("agents: read transcript: %w", err)
	}
	if message, ok := codexState.finish(); agent == core.AgentCodex && ok {
		out = append(out, message)
		report.Assistant++
	}
	return out, report, nil
}

// openTranscript opens the first existing copy of a transcript. Codex
// compresses older rollouts in place (<path>.zst) and moves archived threads
// to <codex home>/archived_sessions/. Antigravity writes truncated previews to
// transcript.jsonl alongside full untruncated entries in transcript_full.jsonl,
// so the full copy is tried first. The error wraps os.ErrNotExist when none
// exists.
func openTranscript(agent core.Agent, path string) (io.ReadCloser, error) {
	candidates := []string{path}
	switch agent {
	case core.AgentCodex:
		candidates = codexRolloutCandidates(path)
	case core.AgentAntigravity:
		candidates = antigravityTranscriptCandidates(path)
	case core.AgentClaude, core.AgentOpenCode:
	}
	for _, candidate := range candidates {
		f, err := os.Open(candidate)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !strings.HasSuffix(candidate, ".zst") {
			return f, nil
		}
		return newZstdReadCloser(f)
	}
	return nil, fmt.Errorf("%s: %w", path, os.ErrNotExist)
}

func antigravityTranscriptCandidates(path string) []string {
	if filepath.Base(path) != "transcript.jsonl" {
		return []string{path}
	}
	return []string{filepath.Join(filepath.Dir(path), "transcript_full.jsonl"), path}
}

// codexRolloutCandidates lists where a Codex rollout recorded at path may now
// live, in lookup order.
func codexRolloutCandidates(path string) []string {
	candidates := []string{path, path + ".zst"}
	if archived, ok := archivedRolloutPath(path); ok {
		candidates = append(candidates, archived, archived+".zst")
	}
	return candidates
}

// archivedRolloutPath maps <home>/sessions/YYYY/MM/DD/<file> to
// <home>/archived_sessions/<file>.
func archivedRolloutPath(path string) (string, bool) {
	sessions := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(path))))
	if filepath.Base(sessions) != "sessions" {
		return "", false
	}
	return filepath.Join(filepath.Dir(sessions), "archived_sessions", filepath.Base(path)), true
}

// zstdReadCloser streams a zstd-compressed file and closes both the decoder
// and the file.
type zstdReadCloser struct {
	decoder *zstd.Decoder
	file    *os.File
}

func newZstdReadCloser(f *os.File) (io.ReadCloser, error) {
	decoder, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(transcriptZstdMaxWindow))
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("decode %s: %w", f.Name(), err)
	}
	return zstdReadCloser{decoder: decoder, file: f}, nil
}

func (z zstdReadCloser) Read(p []byte) (int, error) {
	return z.decoder.Read(p)
}

func (z zstdReadCloser) Close() error {
	z.decoder.Close()
	return z.file.Close()
}

func parseTranscriptRecord(agent core.Agent, raw []byte, codexState *codexTranscriptState) (core.IngestMessage, bool, bool) {
	switch agent {
	case core.AgentClaude:
		return parseClaudeTranscriptLine(raw)
	case core.AgentCodex:
		return codexState.consume(raw)
	case core.AgentAntigravity:
		return parseAntigravityTranscriptLine(raw)
	default:
		return core.IngestMessage{}, false, false
	}
}

func parseAntigravityTranscriptLine(raw []byte) (core.IngestMessage, bool, bool) {
	var line antigravityTranscriptLine
	if err := json.Unmarshal(raw, &line); err != nil {
		return core.IngestMessage{}, false, true
	}
	if line.Type != "PLANNER_RESPONSE" {
		return core.IngestMessage{}, false, false
	}
	content := strings.TrimSpace(line.Content)
	if content == "" {
		return core.IngestMessage{}, false, false
	}
	externalID := ""
	if line.StepIndex != nil {
		externalID = fmt.Sprintf("antigravity:step:%d", *line.StepIndex)
	}
	return transcriptMessage([]string{content}, externalID, raw)
}

// ExtractLatestAntigravityUserInput scans an Antigravity transcript (bounded by
// transcriptMaxLines) and returns the latest USER_INPUT prompt text with host
// wrapper tags stripped.
func ExtractLatestAntigravityUserInput(path string) (string, error) {
	f, err := openTranscript(core.AgentAntigravity, path)
	if err != nil {
		return "", fmt.Errorf("agents: open transcript: %w", err)
	}
	defer func() { _ = f.Close() }()

	var latest string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), transcriptScanBuffer)
	for range transcriptMaxLines {
		if !sc.Scan() {
			break
		}
		var line antigravityTranscriptLine
		if json.Unmarshal(sc.Bytes(), &line) != nil || line.Type != "USER_INPUT" {
			continue
		}
		if text := unwrapAntigravityUserRequest(line.Content); text != "" {
			latest = text
		}
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("agents: read transcript: %w", err)
	}
	return latest, nil
}

func unwrapAntigravityUserRequest(raw string) string {
	const (
		openTag  = "<USER_REQUEST>"
		closeTag = "</USER_REQUEST>"
	)
	if _, rest, found := strings.Cut(raw, openTag); found {
		if body, _, closed := strings.Cut(rest, closeTag); closed {
			return strings.TrimSpace(body)
		}
	}
	cleaned := stripXMLTagBlock(raw, "<ADDITIONAL_METADATA>", "</ADDITIONAL_METADATA>")
	cleaned = stripXMLTagBlock(cleaned, "<USER_SETTINGS_CHANGE>", "</USER_SETTINGS_CHANGE>")
	return strings.TrimSpace(cleaned)
}

func stripXMLTagBlock(text, openTag, closeTag string) string {
	const maxBlocks = 16
	for range maxBlocks {
		before, rest, found := strings.Cut(text, openTag)
		if !found {
			break
		}
		_, after, closed := strings.Cut(rest, closeTag)
		if !closed {
			break
		}
		text = before + after
	}
	return text
}

func parseClaudeTranscriptLine(raw []byte) (core.IngestMessage, bool, bool) {
	var line transcriptLine
	if err := json.Unmarshal(raw, &line); err != nil {
		return core.IngestMessage{}, false, true
	}
	if line.Type != "assistant" || line.Message.Role != "assistant" {
		return core.IngestMessage{}, false, false
	}
	parts := textParts(line.Message.Content)
	return transcriptMessage(parts, line.UUID, raw)
}

func (state *codexTranscriptState) consume(raw []byte) (core.IngestMessage, bool, bool) {
	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return core.IngestMessage{}, false, true
	}
	switch envelope.Type {
	case "event_msg":
		return state.consumeEvent(raw)
	case "response_item":
		return state.consumeResponse(raw)
	default:
		return core.IngestMessage{}, false, false
	}
}

func (state *codexTranscriptState) consumeEvent(raw []byte) (core.IngestMessage, bool, bool) {
	var line codexEventLine
	if err := json.Unmarshal(raw, &line); err != nil {
		return core.IngestMessage{}, false, true
	}
	switch line.Payload.Type {
	case "task_started":
		state.turnID = line.Payload.TurnID
		state.pending = core.IngestMessage{}
	case "task_complete":
		return state.finishResult()
	}
	return core.IngestMessage{}, false, false
}

func (state *codexTranscriptState) consumeResponse(raw []byte) (core.IngestMessage, bool, bool) {
	var line codexTranscriptLine
	if err := json.Unmarshal(raw, &line); err != nil {
		return core.IngestMessage{}, false, true
	}
	if line.Type != "response_item" || line.Payload.Type != "message" || line.Payload.Role != "assistant" {
		return core.IngestMessage{}, false, false
	}
	parts := textParts(line.Payload.Content)
	message, relevant, malformed := transcriptMessage(parts, line.Payload.ID, raw)
	if relevant {
		state.pending = message
	}
	return core.IngestMessage{}, false, malformed
}

func (state *codexTranscriptState) finishResult() (core.IngestMessage, bool, bool) {
	message, ok := state.finish()
	return message, ok, false
}

func (state *codexTranscriptState) finish() (core.IngestMessage, bool) {
	if state.pending.Content == "" {
		return core.IngestMessage{}, false
	}
	if state.turnID != "" {
		state.pending.ExternalID = state.turnID
	}
	message := state.pending
	state.pending = core.IngestMessage{}
	state.turnID = ""
	return message, true
}

func textParts(content []textContent) []string {
	parts := make([]string, 0, len(content))
	for _, item := range content {
		if item.Type == "text" || item.Type == "output_text" {
			if item.Text != "" {
				parts = append(parts, item.Text)
			}
		}
	}
	return parts
}

func transcriptMessage(parts []string, externalID string, raw []byte) (core.IngestMessage, bool, bool) {
	if len(parts) == 0 {
		return core.IngestMessage{}, false, false
	}
	if externalID == "" {
		externalID = fmt.Sprintf("transcript-%x", sha256.Sum256(raw))
	}
	return core.IngestMessage{
		Role: core.RoleAssistant, Content: strings.Join(parts, "\n"), ExternalID: externalID,
	}, true, false
}
