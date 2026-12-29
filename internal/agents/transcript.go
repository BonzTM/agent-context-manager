package agents

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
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

const (
	// transcriptMaxLine bounds one transcript line. Lines carry whole turns
	// including tool payloads, so allow large ones; a longer line is skipped and
	// reported as malformed.
	transcriptMaxLine = 16 * 1024 * 1024
	// transcriptZstdMaxWindow bounds decoder memory for compressed Codex rollouts.
	transcriptZstdMaxWindow = 64 * 1024 * 1024
	// transcriptFingerprintBytes is how much text before a cursor identifies the
	// file it belongs to.
	transcriptFingerprintBytes = 4096
	// TranscriptBatchBytes is how much transcript one read consumes before its
	// messages and cursor are stored.
	TranscriptBatchBytes = 32 * 1024 * 1024
)

// TranscriptReport describes reconciliation work without exposing transcript
// contents in logs or diagnostics.
type TranscriptReport struct {
	Lines     int
	Malformed int
	Assistant int
	Restarted bool // the cursor did not match the file, so it was read from the start
}

// TranscriptSource locates a transcript named by a hook payload. AgentID is set
// when the whole file belongs to a subagent.
type TranscriptSource struct {
	Path    string
	AgentID string
}

// TranscriptBatch is what one bounded read produced. More is true when the
// transcript continues past Cursor.
type TranscriptBatch struct {
	Messages []core.IngestMessage
	Hints    []core.OriginHint
	Cursor   core.TranscriptCursor
	Report   TranscriptReport
	More     bool
}

// ReadTranscript parses the part of a host transcript after cursor, up to about
// maxBytes. It returns assistant text with stable source IDs and evidence about
// prompt origins. A cursor that does not match the file (truncated, replaced)
// restarts from the beginning. The error wraps os.ErrNotExist when no copy of
// the transcript exists.
func ReadTranscript(agent core.Agent, source TranscriptSource, cursor core.TranscriptCursor, maxBytes int64) (TranscriptBatch, error) {
	var batch TranscriptBatch
	file, start, restarted, err := openTranscriptAt(agent, source.Path, cursor)
	if err != nil {
		return batch, fmt.Errorf("agents: open transcript: %w", err)
	}
	defer func() { _ = file.Close() }()
	if restarted {
		cursor = core.TranscriptCursor{}
	}
	parser := newTranscriptParser(agent, source.AgentID, cursor.State)
	batch.Report.Restarted = restarted

	offset, window := start.offset, start.window
	lines := bufio.NewReaderSize(file, 64*1024)
	for {
		if offset-start.offset >= maxBytes {
			batch.More = true
			break
		}
		line, rErr := readTranscriptLine(lines)
		if rErr != nil {
			return batch, fmt.Errorf("agents: read transcript: %w", rErr)
		}
		if line.size == 0 || (!line.terminated && !json.Valid(line.text)) {
			break // end of file, or an entry the host is still writing
		}
		offset += line.size
		window = slideWindow(window, line.tail)
		batch.add(parser, line)
	}
	batch.Cursor = core.TranscriptCursor{
		Path: source.Path, Offset: offset, Fingerprint: fingerprint(window), State: parser.state(),
	}
	return batch, nil
}

func (b *TranscriptBatch) add(parser *transcriptParser, line transcriptLine) {
	b.Report.Lines++
	if line.oversized {
		b.Report.Malformed++
		return
	}
	text := bytes.TrimSpace(line.text)
	if len(text) == 0 {
		return
	}
	entry, err := parser.parse(text)
	if err != nil {
		b.Report.Malformed++
		return
	}
	if entry.message != nil {
		b.Messages = append(b.Messages, *entry.message)
		b.Report.Assistant++
	}
	if entry.hint != nil {
		b.Hints = append(b.Hints, *entry.hint)
	}
}

// transcriptLine is one raw line. size counts every byte consumed, including the
// newline; text is empty for an oversized line. tail is the line's last bytes.
type transcriptLine struct {
	text       []byte
	tail       []byte
	size       int64
	terminated bool
	oversized  bool
}

// readTranscriptLine reads one line in bounded memory. A zero size means EOF.
func readTranscriptLine(r *bufio.Reader) (transcriptLine, error) {
	var line transcriptLine
	for {
		chunk, err := r.ReadSlice('\n')
		line.size += int64(len(chunk))
		line.tail = slideWindow(line.tail, chunk)
		if len(line.text)+len(chunk) > transcriptMaxLine {
			line.oversized, line.text = true, nil
		}
		if !line.oversized {
			line.text = append(line.text, chunk...)
		}
		switch {
		case err == nil:
			line.terminated = true
			return line, nil
		case errors.Is(err, io.EOF):
			return line, nil
		case !errors.Is(err, bufio.ErrBufferFull):
			return line, err
		}
	}
}

// slideWindow returns the last transcriptFingerprintBytes of window+next.
func slideWindow(window, next []byte) []byte {
	if len(next) >= transcriptFingerprintBytes {
		return append(window[:0], next[len(next)-transcriptFingerprintBytes:]...)
	}
	if drop := len(window) + len(next) - transcriptFingerprintBytes; drop > 0 {
		window = window[:copy(window, window[drop:])]
	}
	return append(window, next...)
}

func fingerprint(window []byte) string {
	sum := sha256.Sum256(window)
	return hex.EncodeToString(sum[:])
}

// transcriptStart is where reading begins and the text just before it.
type transcriptStart struct {
	offset int64
	window []byte
}

// openTranscriptAt opens the transcript positioned at cursor. It verifies the
// text before the cursor and otherwise starts over, which is always safe because
// ingestion is idempotent.
func openTranscriptAt(agent core.Agent, path string, cursor core.TranscriptCursor) (io.ReadCloser, transcriptStart, bool, error) {
	file, err := openTranscript(agent, path)
	if err != nil || cursor.Offset <= 0 {
		return file, transcriptStart{}, false, err
	}
	window, err := seekPast(file, cursor.Offset)
	if err == nil && fingerprint(window) == cursor.Fingerprint {
		return file, transcriptStart{offset: cursor.Offset, window: window}, false, nil
	}
	_ = file.Close()
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, transcriptStart{}, false, err
	}
	file, err = openTranscript(agent, path)
	return file, transcriptStart{}, true, err
}

// seekPast moves file to offset and returns the text just before it. A
// compressed file has no random access, so it is decoded up to that point.
func seekPast(file io.Reader, offset int64) ([]byte, error) {
	size := min(offset, transcriptFingerprintBytes)
	if seeker, ok := file.(io.Seeker); ok {
		if _, err := seeker.Seek(offset-size, io.SeekStart); err != nil {
			return nil, err
		}
	} else if _, err := io.CopyN(io.Discard, file, offset-size); err != nil {
		return nil, err
	}
	window := make([]byte, size)
	_, err := io.ReadFull(file, window)
	return window, err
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
