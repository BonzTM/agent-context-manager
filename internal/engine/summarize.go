package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/explore"
)

const explorationTokens = 200

// madeSummary is summary text that passed the size guard.
type madeSummary struct {
	text       string
	tokens     int
	provenance core.SummaryProvenance
	// failed is true when the requested summarizer itself could not answer, as
	// opposed to answering at too great a length.
	failed bool
}

// summarizeMessages summarizes original messages to a text smaller than
// limitTokens, the size of what the summary replaces.
func (c *Compactor) summarizeMessages(ctx context.Context, kind core.SummaryKind, depth int, messages []core.Message, limitTokens int, fallbacks *Fallbacks) (madeSummary, error) {
	sources, err := c.sources(ctx, messages, fallbacks)
	if err != nil {
		return madeSummary{}, err
	}
	in := core.SummarizeInput{Kind: kind, Depth: depth, Sources: sources, TargetTokens: c.targetTokens(kind)}
	return c.summarizeWithGuard(ctx, in, limitTokens, fallbacks)
}

func (c *Compactor) targetTokens(kind core.SummaryKind) int {
	if kind == core.SummaryLeaf {
		return c.cfg.LeafTargetTokens
	}
	return c.cfg.CondensedTargetTokens
}

// summarizeWithGuard implements the paper's escalation (Algorithm 3): normal,
// then aggressive (half target), then a deterministic truncation that always
// terminates — accepting the first result that is genuinely smaller than what it
// replaces.
func (c *Compactor) summarizeWithGuard(ctx context.Context, in core.SummarizeInput, limitTokens int, fallbacks *Fallbacks) (madeSummary, error) {
	normal, failed := in.TargetTokens, false
	for _, target := range []int{normal, max(normal/2, c.cfg.TruncateTokens)} {
		in.TargetTokens = target
		result, err := c.summarizer.Summarize(ctx, in)
		if err != nil {
			return madeSummary{}, fmt.Errorf("engine: summarize: %w", err)
		}
		failed = failed || result.FallbackReason != ""
		text := c.redact(result.Text)
		if tokens := c.counter.Count(text); tokens < limitTokens {
			fallbacks.add(result.FallbackReason)
			return madeSummary{text: text, tokens: tokens, provenance: result.SummaryProvenance, failed: failed}, nil
		}
	}
	fallbacks.add("the summary was not smaller than what it replaces")
	text := c.redact(truncateToTokens(joinSources(in.Sources), c.cfg.TruncateTokens))
	return madeSummary{
		text: text, tokens: c.counter.Count(text), failed: failed,
		provenance: core.SummaryProvenance{Summarizer: core.SummarizerTruncation, Quality: core.QualityPreview},
	}, nil
}

func joinSources(sources []core.SummarySource) string {
	lines := make([]string, len(sources))
	for i, source := range sources {
		lines[i] = source.Speaker() + ": " + source.Content
	}
	return strings.Join(lines, "\n")
}

// sources prepares messages for summarization. Oversized content is offloaded to
// disk and replaced by an exploration placeholder, so huge payloads never enter a
// summary or the active window.
func (c *Compactor) sources(ctx context.Context, messages []core.Message, fallbacks *Fallbacks) ([]core.SummarySource, error) {
	sources := make([]core.SummarySource, len(messages))
	for i, m := range messages {
		sources[i] = messageSource(m)
		if !c.mustOffload(m) {
			continue
		}
		file, err := c.offload(ctx, m, fallbacks)
		if err != nil {
			return nil, err
		}
		sources[i].Content = offloadReference(file)
	}
	return sources, nil
}

func offloadReference(file core.LargeFile) string {
	return fmt.Sprintf("[large content offloaded -> %s (~%d tokens) at %s]\nexploration: %s",
		file.ID, file.TokenCount, file.StorageURI, file.ExplorationSummary)
}

func messageSource(m core.Message) core.SummarySource {
	return core.SummarySource{Role: m.Role, Origin: m.Origin, AgentID: m.AgentID, ToolName: m.ToolName, Content: m.Content}
}

func (c *Compactor) mustOffload(m core.Message) bool {
	return c.filesDir != "" && c.cfg.LargeFileThreshold > 0 && m.TokenCount > c.cfg.LargeFileThreshold
}

// offload writes a message's verbatim content to filesDir and records a
// large_files row with an exploration summary. A message is offloaded once: every
// later summary over it uses the recorded file. The stored URI is a real path the
// agent can read directly.
func (c *Compactor) offload(ctx context.Context, m core.Message, fallbacks *Fallbacks) (core.LargeFile, error) {
	recorded, err := c.store.GetLargeFile(ctx, core.DeriveFileID(m.ConversationID, m.ID))
	if err == nil && fileExists(recorded.StorageURI) {
		return recorded, nil
	}
	path, err := c.writeOffload(m)
	if err != nil {
		return core.LargeFile{}, err
	}
	exploration, extractor, err := c.explore(ctx, m, fallbacks)
	if err != nil {
		return core.LargeFile{}, err
	}
	return c.store.CreateLargeFile(ctx, core.LargeFile{
		ConversationID:     m.ConversationID,
		MessageID:          m.ID,
		StorageURI:         path,
		ByteSize:           int64(len(m.Content)),
		TokenCount:         m.TokenCount,
		ExplorationSummary: c.redact(exploration),
		Extractor:          extractor,
	})
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func (c *Compactor) writeOffload(m core.Message) (string, error) {
	dir := filepath.Join(c.filesDir, m.ConversationID)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("engine: create files dir: %w", err)
	}
	path := filepath.Join(dir, m.ID+".txt")
	if err := os.WriteFile(path, []byte(m.Content), 0o600); err != nil {
		return "", fmt.Errorf("engine: write large file: %w", err)
	}
	return path, nil
}

// explore describes oversized content. Structured content (JSON, CSV, SQL, code)
// gets a type-aware description with no model call; everything else goes to the
// configured summarizer.
func (c *Compactor) explore(ctx context.Context, m core.Message, fallbacks *Fallbacks) (text, extractor string, err error) {
	if description, kind, ok := explore.Describe(m.Content); ok {
		return description, kind, nil
	}
	result, err := c.summarizer.Summarize(ctx, core.SummarizeInput{
		Kind:         core.SummaryLeaf,
		Sources:      []core.SummarySource{messageSource(m)},
		TargetTokens: explorationTokens,
	})
	if err != nil {
		return "", "", fmt.Errorf("engine: explore large content: %w", err)
	}
	fallbacks.add(result.FallbackReason)
	return result.Text, "summarizer", nil
}
