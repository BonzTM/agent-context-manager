package agents

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"time"
)

// maxCompactionTail bounds how much of the end of a transcript is read. In
// observed transcripts the summary and nearly all preserved messages are in the
// last 100 KB; older preserved messages are still known by their IDs.
const maxCompactionTail = 2 << 20

// CompactionTail is what a Claude Code transcript says about a compaction: the
// summary and which messages stayed in context verbatim. The fields it comes from
// (compactMetadata.preservedMessages, isCompactSummary) were observed in
// transcripts and are not documented, so Found can always be false.
type CompactionTail struct {
	Found        bool
	Summary      string
	PreservedIDs []string // transcript entry and tool call IDs
	Texts        []string
}

type compactionLine struct {
	UUID             string    `json:"uuid"`
	Subtype          string    `json:"subtype"`
	Timestamp        time.Time `json:"timestamp"`
	IsCompactSummary bool      `json:"isCompactSummary"`
	CompactMetadata  struct {
		PreservedMessages struct {
			UUIDs []string `json:"uuids"`
		} `json:"preservedMessages"`
	} `json:"compactMetadata"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// ReadCompactionTail finds the newest compaction in a Claude Code transcript. It
// ignores one that is older than since, because the host may not have written the
// current one yet.
func ReadCompactionTail(path string, since time.Time) (CompactionTail, error) {
	lines, err := lastLines(path, maxCompactionTail)
	if err != nil {
		return CompactionTail{}, err
	}
	for i, line := range slices.Backward(lines) {
		if !bytes.Contains(line, []byte(`"compact_boundary"`)) {
			continue
		}
		var boundary compactionLine
		if json.Unmarshal(line, &boundary) != nil || boundary.Subtype != "compact_boundary" {
			continue
		}
		if boundary.Timestamp.Before(since) {
			return CompactionTail{}, nil
		}
		tail := CompactionTail{Found: true, PreservedIDs: boundary.CompactMetadata.PreservedMessages.UUIDs}
		tail.addPreserved(lines)
		tail.Summary = compactSummary(lines[i+1:])
		return tail, nil
	}
	return CompactionTail{}, nil
}

func lastLines(path string, limit int64) ([][]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("agents: open transcript tail: %w", err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("agents: inspect transcript tail: %w", err)
	}
	start := max(info.Size()-limit, 0)
	content, err := io.ReadAll(io.NewSectionReader(file, start, limit))
	if err != nil {
		return nil, fmt.Errorf("agents: read transcript tail: %w", err)
	}
	lines := bytes.Split(content, []byte("\n"))
	if start > 0 {
		lines = lines[1:] // the first one is incomplete
	}
	return lines, nil
}

func compactSummary(lines [][]byte) string {
	for _, line := range lines {
		if !bytes.Contains(line, []byte(`"isCompactSummary"`)) {
			continue
		}
		var entry compactionLine
		if json.Unmarshal(line, &entry) == nil && entry.IsCompactSummary {
			text, _ := entry.text()
			return text
		}
	}
	return ""
}

// addPreserved collects the text and the tool call IDs of the preserved entries.
func (t *CompactionTail) addPreserved(lines [][]byte) {
	preserved := make(map[string]bool, len(t.PreservedIDs))
	for _, id := range t.PreservedIDs {
		preserved[id] = true
	}
	for _, line := range lines {
		if !namesPreserved(line, preserved) {
			continue
		}
		var entry compactionLine
		if json.Unmarshal(line, &entry) != nil || !preserved[entry.UUID] {
			continue
		}
		text, tools := entry.text()
		if text != "" {
			t.Texts = append(t.Texts, text)
		}
		t.PreservedIDs = append(t.PreservedIDs, tools...)
	}
}

// namesPreserved finds a preserved ID without parsing the line, because lines
// with tool output can be large.
func namesPreserved(line []byte, preserved map[string]bool) bool {
	key := []byte(`"uuid":"`)
	for {
		_, rest, found := bytes.Cut(line, key)
		if !found {
			return false
		}
		id, after, closed := bytes.Cut(rest, []byte(`"`))
		if closed && preserved[string(id)] {
			return true
		}
		line = after
	}
}

func (entry compactionLine) text() (string, []string) {
	var content messageContent
	if len(entry.Message.Content) == 0 || json.Unmarshal(entry.Message.Content, &content) != nil {
		return "", nil
	}
	var parts []struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	}
	if json.Unmarshal(entry.Message.Content, &parts) != nil {
		return content.text, nil // plain text has no tool calls
	}
	var tools []string
	for _, part := range parts {
		if part.Type == "tool_use" && part.ID != "" {
			tools = append(tools, part.ID)
		}
	}
	return content.text, tools
}
