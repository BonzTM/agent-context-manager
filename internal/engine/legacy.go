package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// minLegacyRunes is the shortest cut text that proves a truncation. The default
// of acm 1.4 and earlier cut after 2,048 characters.
const minLegacyRunes = 512

// ClassifyLegacy finds the summaries of unknown origin that acm 1.4 and earlier
// made by truncation, and records that, so that an offline upgrade can replace
// them. It returns how many summaries stay unknown: they can come from a model.
//
// The earlier truncation joined the sources and cut the text. A summary counts as
// one only when it repeats that text exactly. A condensed summary cannot be
// recognized after one of its children was regenerated.
func (c *Compactor) ClassifyLegacy(ctx context.Context, conversationID string) (unknown int, err error) {
	ids, err := c.store.ListUnknownSummaries(ctx, conversationID)
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		truncation, tErr := c.isLegacyTruncation(ctx, id)
		if tErr != nil {
			return 0, tErr
		}
		if !truncation {
			unknown++
			continue
		}
		provenance := core.SummaryProvenance{Summarizer: core.SummarizerTruncation, Quality: core.QualityPreview}
		if cErr := c.store.ClassifySummary(ctx, id, provenance); cErr != nil {
			return 0, cErr
		}
	}
	return unknown, nil
}

func (c *Compactor) isLegacyTruncation(ctx context.Context, id string) (bool, error) {
	node, err := c.store.GetSummary(ctx, id)
	if err != nil {
		return false, err
	}
	sources, err := c.legacySources(ctx, node)
	if err != nil {
		return false, err
	}
	return repeatsSources(node.Content, sources, c.counter), nil
}

// legacySources renders the sources of a node as acm 1.4 did.
func (c *Compactor) legacySources(ctx context.Context, node core.Summary) ([]string, error) {
	if node.Kind == core.SummaryCondensed {
		children, err := c.store.SummaryChildren(ctx, node.ID)
		sources := make([]string, len(children))
		for i, child := range children {
			sources[i] = child.Content
		}
		return sources, err
	}
	messages, err := c.store.SummaryMessages(ctx, node.ID)
	if err != nil {
		return nil, err
	}
	sources := make([]string, len(messages))
	for i, m := range messages {
		content := m.Content
		file, fErr := c.store.GetLargeFile(ctx, core.DeriveFileID(m.ConversationID, m.ID))
		if fErr == nil {
			content = offloadReference(file)
		} else if !errors.Is(fErr, core.ErrNotFound) {
			return nil, fErr
		}
		sources[i] = fmt.Sprintf("%s: %s", m.Role, content)
	}
	return sources, nil
}

// repeatsSources reports whether text is the earlier truncation of sources.
func repeatsSources(text string, sources []string, counter core.TokenCounter) bool {
	joined := strings.Join(sources, "\n")
	if text == joined {
		// Short sources were kept whole. A summarizer's answer had to be smaller than
		// its input, so a text of this size cannot be one.
		input := 0
		for _, source := range sources {
			input += counter.Count(source)
		}
		return text != "" && counter.Count(text) >= input
	}
	head, cut := strings.CutSuffix(text, "…")
	length := utf8.RuneCountInString(head)
	return cut && length >= minLegacyRunes && length%4 == 0 && strings.HasPrefix(joined, head)
}
