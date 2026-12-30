package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// positioned is a message or window item with its place in the conversation.
type positioned struct {
	id    string
	seq   int64 // last seq it covers
	first int64
}

// keepHiddenRows returns the window with every message added that it would hide.
// A pass computes its window from a snapshot. A row captured since then can have
// landed inside a span that the pass has summarized: no summary covers it, and it
// is not after the window's last item either, so nothing else would show it.
func keepHiddenRows(ctx context.Context, tx *sql.Tx, conversationID string, items []core.ContextItem) ([]core.ContextItem, error) {
	hidden, err := hiddenRows(ctx, tx, conversationID, items)
	if err != nil || len(hidden) == 0 {
		return items, err
	}
	// A damaged window can have held a message that a summary covers as well.
	covered, err := coveredMessages(ctx, tx, summaryRefs(items))
	if err != nil {
		return nil, err
	}
	hidden = slices.DeleteFunc(hidden, func(row positioned) bool { return covered[row.id] })
	starts, err := itemStarts(ctx, tx, items)
	if err != nil {
		return nil, err
	}
	out := make([]core.ContextItem, 0, len(items)+len(hidden))
	for _, item := range items {
		for len(hidden) > 0 && hidden[0].seq < starts[item.RefID] {
			out = append(out, core.ContextItem{Type: core.ContextMessage, RefID: hidden[0].id})
			hidden = hidden[1:]
		}
		out = append(out, item)
	}
	for _, row := range hidden {
		out = append(out, core.ContextItem{Type: core.ContextMessage, RefID: row.id})
	}
	return out, nil
}

func summaryRefs(items []core.ContextItem) []string {
	var ids []string
	for _, item := range items {
		if item.Type == core.ContextSummary {
			ids = append(ids, item.RefID)
		}
	}
	return ids
}

// hiddenRows returns, in seq order, the messages that neither the window nor a
// summary in it covers. It checks what can differ from the stored window: its raw
// messages, and the rows after the part where both windows hold the same
// summaries. Only the window's other summaries can cover those.
func hiddenRows(ctx context.Context, tx *sql.Tx, conversationID string, items []core.ContextItem) ([]positioned, error) {
	stored, err := queryPositions(ctx, tx, `
SELECT s.id, s.latest_seq, s.earliest_seq FROM context_items ci JOIN summaries s ON s.id = ci.ref_id
WHERE ci.conversation_id = ? AND ci.item_type = 'summary'`, conversationID)
	if err != nil {
		return nil, err
	}
	var messages, summaries []string
	for _, item := range items {
		if item.Type == core.ContextMessage {
			messages = append(messages, item.RefID)
		} else {
			summaries = append(summaries, item.RefID)
		}
	}
	unchanged := unchangedUpTo(stored, summaries)
	covering := slices.DeleteFunc(summaries, func(id string) bool {
		return slices.ContainsFunc(stored, func(root positioned) bool { return root.id == id && root.seq <= unchanged })
	})
	messageIDs, err := jsonIDs(messages)
	if err != nil {
		return nil, err
	}
	summaryIDs, err := jsonIDs(covering)
	if err != nil {
		return nil, err
	}
	return queryPositions(ctx, tx, `
WITH RECURSIVE tree(id) AS (
    SELECT value FROM json_each(?1)
    UNION
    SELECT sp.child_id FROM summary_parents sp JOIN tree t ON sp.parent_id = t.id
), shown(id) AS (
    SELECT value FROM json_each(?2)
    UNION
    SELECT sm.message_id FROM summary_messages sm JOIN tree t ON sm.summary_id = t.id
)
SELECT id, seq, seq FROM messages
WHERE conversation_id = ?3 AND seq > ?4 AND id NOT IN (SELECT id FROM shown)
UNION
SELECT m.id, m.seq, m.seq FROM context_items ci JOIN messages m ON m.id = ci.ref_id
WHERE ci.conversation_id = ?3 AND ci.item_type = 'message' AND m.id NOT IN (SELECT id FROM shown)
ORDER BY 2`, summaryIDs, messageIDs, conversationID, unchanged)
}

// unchangedUpTo returns the last seq before which both windows hold the same
// summaries.
func unchangedUpTo(stored []positioned, summaries []string) int64 {
	var last int64
	for _, root := range stored {
		last = max(last, root.seq)
	}
	for _, root := range stored {
		if !slices.Contains(summaries, root.id) {
			last = min(last, root.first-1)
		}
	}
	return last
}

func itemStarts(ctx context.Context, tx *sql.Tx, items []core.ContextItem) (map[string]int64, error) {
	refs := make([]string, len(items))
	for i, item := range items {
		refs[i] = item.RefID
	}
	encoded, err := jsonIDs(refs)
	if err != nil {
		return nil, err
	}
	rows, err := queryPositions(ctx, tx, `
SELECT id, seq, seq FROM messages WHERE id IN (SELECT value FROM json_each(?1))
UNION ALL
SELECT id, latest_seq, earliest_seq FROM summaries WHERE id IN (SELECT value FROM json_each(?1))`, encoded)
	if err != nil {
		return nil, err
	}
	starts := make(map[string]int64, len(rows))
	for _, row := range rows {
		starts[row.id] = row.first
	}
	return starts, nil
}

func queryPositions(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]positioned, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: check active window: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []positioned
	for rows.Next() {
		var row positioned
		if err := rows.Scan(&row.id, &row.seq, &row.first); err != nil {
			return nil, fmt.Errorf("store: scan active window: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate active window: %w", err)
	}
	return out, nil
}

func jsonIDs(ids []string) (string, error) {
	if ids == nil {
		return "[]", nil
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return "", fmt.Errorf("store: encode ids: %w", err)
	}
	return string(encoded), nil
}

// currentSpan returns the seq range that a query of MIN and MAX finds for the
// given IDs. A capture can move rows between the time a pass reads them and the
// time it stores their summary, so the range the pass knows can be out of date.
func currentSpan(ctx context.Context, tx *sql.Tx, query string, ids []string, sum *core.Summary) error {
	encoded, err := jsonIDs(ids)
	if err != nil {
		return err
	}
	var first, last sql.NullInt64
	if err := tx.QueryRowContext(ctx, query, encoded).Scan(&first, &last); err != nil {
		return fmt.Errorf("store: load summary range: %w", err)
	}
	if first.Valid && last.Valid {
		sum.EarliestSeq, sum.LatestSeq = first.Int64, last.Int64
	}
	return nil
}
