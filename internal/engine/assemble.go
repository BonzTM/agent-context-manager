package engine

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// RenderedItem is one entry of an assembled active window, ready to send to a
// model: a raw message or a summary rendered as a self-describing pseudo-message.
type RenderedItem struct {
	Type                core.ContextItemType
	RefID               string
	Role                core.Role
	Content             string
	Tokens              int
	RenderedTokens      int
	Depth               int
	EarliestSeq         int64
	LatestSeq           int64
	RepresentedMessages int
	IsSummary           bool
	HasOffloadReference bool
}

// Assemble renders the conversation's active window: the persisted context
// items plus any messages ingested since the window was last persisted, so the
// assembled view always reflects what the model would currently see. Before any
// compaction it is simply the raw messages in order.
func (c *Compactor) Assemble(ctx context.Context, conversationID string) ([]RenderedItem, error) {
	w, err := c.buildWindow(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	messages, summaries, err := c.loadWindow(ctx, w)
	if err != nil {
		return nil, err
	}
	out := make([]RenderedItem, len(w))
	for i, it := range w {
		if it.typ == core.ContextMessage {
			out[i] = c.messageItem(messages[it.refID])
		} else {
			out[i] = c.summaryItem(summaries[it.refID])
		}
	}
	return out, nil
}

// loadWindow loads every body of the window in one query per kind.
func (c *Compactor) loadWindow(ctx context.Context, w []windowItem) (map[string]core.Message, map[string]core.Summary, error) {
	var messageIDs, summaryIDs []string
	for _, it := range w {
		if it.typ == core.ContextMessage {
			messageIDs = append(messageIDs, it.refID)
		} else {
			summaryIDs = append(summaryIDs, it.refID)
		}
	}
	messages := make(map[string]core.Message, len(messageIDs))
	if len(messageIDs) > 0 {
		loaded, err := c.store.MessagesByID(ctx, messageIDs)
		if err != nil {
			return nil, nil, err
		}
		for _, m := range loaded {
			messages[m.ID] = m
		}
	}
	summaries := make(map[string]core.Summary, len(summaryIDs))
	if len(summaryIDs) > 0 {
		loaded, err := c.store.SummariesByID(ctx, summaryIDs)
		if err != nil {
			return nil, nil, err
		}
		for _, sum := range loaded {
			summaries[sum.ID] = sum
		}
	}
	return messages, summaries, nil
}

func (c *Compactor) summaryItem(s core.Summary) RenderedItem {
	content := renderSummary(s)
	return RenderedItem{
		Type: core.ContextSummary, RefID: s.ID, Role: core.RoleUser, Content: content,
		Tokens: s.TokenCount, RenderedTokens: c.counter.Count(content), Depth: s.Depth,
		EarliestSeq: s.EarliestSeq, LatestSeq: s.LatestSeq, RepresentedMessages: s.DescendantMessageCount,
		IsSummary: true, HasOffloadReference: hasOffloadReference(content),
	}
}

func (c *Compactor) messageItem(m core.Message) RenderedItem {
	return RenderedItem{
		Type: core.ContextMessage, RefID: m.ID, Role: m.Role, Content: m.Content,
		Tokens: m.TokenCount, RenderedTokens: c.counter.Count(m.Content),
		EarliestSeq: m.Seq, LatestSeq: m.Seq, RepresentedMessages: 1,
		HasOffloadReference: hasOffloadReference(m.Content),
	}
}

func hasOffloadReference(content string) bool {
	return strings.Contains(content, "[large content offloaded ->")
}

// renderSummary wraps a summary as a self-describing pseudo-message so the model
// can reason about its age, scope, and how to drill down (acm expand <id>).
func renderSummary(s core.Summary) string {
	return fmt.Sprintf("<summary id=%q depth=%d messages=%d seq=%d-%d>\n%s\n</summary>",
		s.ID, s.Depth, s.DescendantMessageCount, s.EarliestSeq, s.LatestSeq, s.Content)
}

// Expansion is the direct, one-level expansion of a summary: its source
// messages (leaf) or child summaries (condensed).
type Expansion struct {
	Summary  core.Summary
	Messages []core.Message
	Children []core.Summary
}

// Expand returns the direct sources of a summary, reversing one level of
// compaction.
func (c *Compactor) Expand(ctx context.Context, summaryID string) (Expansion, error) {
	s, err := c.store.GetSummary(ctx, summaryID)
	if err != nil {
		return Expansion{}, err
	}
	if s.Kind == core.SummaryLeaf {
		msgs, mErr := c.store.SummaryMessages(ctx, summaryID)
		if mErr != nil {
			return Expansion{}, mErr
		}
		if mErr = c.store.MarkSummaryExpanded(ctx, summaryID); mErr != nil {
			return Expansion{}, mErr
		}
		return Expansion{Summary: s, Messages: msgs}, nil
	}
	children, cErr := c.store.SummaryChildren(ctx, summaryID)
	if cErr != nil {
		return Expansion{}, cErr
	}
	if cErr = c.store.MarkSummaryExpanded(ctx, summaryID); cErr != nil {
		return Expansion{}, cErr
	}
	return Expansion{Summary: s, Children: children}, nil
}

// ExpandToMessages walks the DAG beneath a summary down to every verbatim source
// message, deduplicated and ordered by sequence — full lossless recovery.
func (c *Compactor) ExpandToMessages(ctx context.Context, summaryID string) ([]core.Message, error) {
	seen := make(map[string]bool)
	var out []core.Message

	var walk func(id string) error
	walk = func(id string) error {
		s, err := c.store.GetSummary(ctx, id)
		if err != nil {
			return err
		}
		if s.Kind == core.SummaryLeaf {
			msgs, mErr := c.store.SummaryMessages(ctx, id)
			if mErr != nil {
				return mErr
			}
			for _, m := range msgs {
				if !seen[m.ID] {
					seen[m.ID] = true
					out = append(out, m)
				}
			}
			return nil
		}
		children, cErr := c.store.SummaryChildren(ctx, id)
		if cErr != nil {
			return cErr
		}
		for _, ch := range children {
			if wErr := walk(ch.ID); wErr != nil {
				return wErr
			}
		}
		return nil
	}

	if err := walk(summaryID); err != nil {
		return nil, err
	}
	if err := c.store.MarkSummaryExpanded(ctx, summaryID); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b core.Message) int { return cmp.Compare(a.Seq, b.Seq) })
	return out, nil
}

// ExpandQuery expands a summary to its source messages and returns those whose
// content contains query (case-insensitive) — focused lossless recall.
func (c *Compactor) ExpandQuery(ctx context.Context, summaryID, query string) ([]core.Message, error) {
	msgs, err := c.ExpandToMessages(ctx, summaryID)
	if err != nil {
		return nil, err
	}
	if query == "" {
		return msgs, nil
	}
	needle := strings.ToLower(query)
	var out []core.Message
	for _, m := range msgs {
		if strings.Contains(strings.ToLower(m.Content), needle) {
			out = append(out, m)
		}
	}
	return out, nil
}
