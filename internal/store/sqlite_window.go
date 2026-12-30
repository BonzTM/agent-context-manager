package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// messageBodyColumns selects a message without its raw host payload, which
// compaction never reads and which can be as large as the content itself.
func messageBodyColumns() string {
	return strings.Replace(messageColumns, "m.raw", "'' AS raw", 1)
}

// WindowEntries returns the persisted active window followed by every message
// stored after it, as metadata only. Both parts come from one read transaction: a
// capture that renumbers rows in between would otherwise make a message appear
// twice. A stored window that is damaged in that way is returned repaired, with
// its last entry marked as not persisted so that the next pass writes it back.
func (s *SQLite) WindowEntries(ctx context.Context, conversationID string) (entries []core.WindowEntry, err error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("store: begin window read: %w", err)
	}
	defer rollbackOnErr(tx, &err)
	stored, err := persistedEntries(ctx, tx, conversationID)
	if err != nil {
		return nil, err
	}
	entries, err = repairEntries(ctx, tx, stored)
	if err != nil {
		return nil, err
	}
	var lastSeq int64
	for i := range entries {
		entries[i].Persisted = i < len(entries)-1 || len(entries) == len(stored)
		lastSeq = max(lastSeq, entries[i].LatestSeq)
	}
	tail, err := entriesAfter(ctx, tx, conversationID, lastSeq)
	if err != nil {
		return nil, err
	}
	return append(entries, tail...), nil
}

// repairEntries drops entries that repeat an earlier one and messages that a
// summary in the window already covers.
func repairEntries(ctx context.Context, tx *sql.Tx, stored []core.WindowEntry) ([]core.WindowEntry, error) {
	seen := make(map[string]bool, len(stored))
	entries := make([]core.WindowEntry, 0, len(stored))
	for _, entry := range stored {
		if !seen[entry.RefID] {
			seen[entry.RefID] = true
			entries = append(entries, entry)
		}
	}
	covered, err := coveredMessages(ctx, tx, spanningSummaries(entries))
	if err != nil || len(covered) == 0 {
		return entries, err
	}
	return slices.DeleteFunc(entries, func(entry core.WindowEntry) bool { return covered[entry.RefID] }), nil
}

// spanningSummaries returns the summaries whose range holds a raw message of the
// window. That is rare, so a healthy window costs no further query.
func spanningSummaries(entries []core.WindowEntry) []string {
	var ids []string
	for _, root := range entries {
		if root.Type == core.ContextSummary && slices.ContainsFunc(entries, func(entry core.WindowEntry) bool {
			return entry.Type == core.ContextMessage && entry.EarliestSeq >= root.EarliestSeq && entry.EarliestSeq <= root.LatestSeq
		}) {
			ids = append(ids, root.RefID)
		}
	}
	return ids
}

func coveredMessages(ctx context.Context, tx *sql.Tx, summaryIDs []string) (map[string]bool, error) {
	if len(summaryIDs) == 0 {
		return nil, nil
	}
	encoded, err := jsonIDs(summaryIDs)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `
WITH RECURSIVE tree(id) AS (
    SELECT value FROM json_each(?)
    UNION
    SELECT sp.child_id FROM summary_parents sp JOIN tree t ON sp.parent_id = t.id
)
SELECT sm.message_id FROM summary_messages sm JOIN tree t ON sm.summary_id = t.id`, encoded)
	if err != nil {
		return nil, fmt.Errorf("store: list covered messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	covered := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: scan covered message: %w", err)
		}
		covered[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate covered messages: %w", err)
	}
	return covered, nil
}

func persistedEntries(ctx context.Context, tx *sql.Tx, conversationID string) ([]core.WindowEntry, error) {
	const query = `
SELECT ci.item_type, ci.ref_id, COALESCE(m.role, ''),
       COALESCE(m.token_count, s.token_count), COALESCE(m.seq, s.earliest_seq),
       COALESCE(m.seq, s.latest_seq), COALESCE(s.depth, 0)
FROM context_items ci
LEFT JOIN messages m ON ci.item_type = 'message' AND m.id = ci.ref_id
LEFT JOIN summaries s ON ci.item_type = 'summary' AND s.id = ci.ref_id
WHERE ci.conversation_id = ?
ORDER BY ci.ordinal`
	rows, err := tx.QueryContext(ctx, query, conversationID)
	if err != nil {
		return nil, fmt.Errorf("store: list window entries: %w", err)
	}
	return scanWindowEntries(rows)
}

func entriesAfter(ctx context.Context, tx *sql.Tx, conversationID string, afterSeq int64) ([]core.WindowEntry, error) {
	const query = `
SELECT 'message', id, role, token_count, seq, seq, 0
FROM messages WHERE conversation_id = ? AND seq > ? ORDER BY seq`
	rows, err := tx.QueryContext(ctx, query, conversationID, afterSeq)
	if err != nil {
		return nil, fmt.Errorf("store: list new window entries: %w", err)
	}
	return scanWindowEntries(rows)
}

// scanWindowEntries consumes and closes rows. A context item whose target is
// gone has no token count; it is an error rather than a silent hole.
func scanWindowEntries(rows *sql.Rows) ([]core.WindowEntry, error) {
	defer func() { _ = rows.Close() }()
	var entries []core.WindowEntry
	for rows.Next() {
		var (
			entry             core.WindowEntry
			itemType, role    string
			tokens, from, end sql.NullInt64
		)
		if err := rows.Scan(&itemType, &entry.RefID, &role, &tokens, &from, &end, &entry.Depth); err != nil {
			return nil, fmt.Errorf("store: scan window entry: %w", err)
		}
		if !tokens.Valid {
			return nil, fmt.Errorf("store: window entry %s %q: %w", itemType, entry.RefID, core.ErrNotFound)
		}
		entry.Type, entry.Role = core.ContextItemType(itemType), core.Role(role)
		entry.TokenCount, entry.EarliestSeq, entry.LatestSeq = int(tokens.Int64), from.Int64, end.Int64
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate window entries: %w", err)
	}
	return entries, nil
}

// MessagesByID loads messages in one query, ordered by seq and without their
// raw payload. A missing ID is an error.
func (s *SQLite) MessagesByID(ctx context.Context, ids []string) ([]core.Message, error) {
	query := "SELECT " + messageBodyColumns() + fromMessages + `
WHERE m.id IN (SELECT value FROM json_each(?)) ORDER BY m.seq`
	messages, err := s.queryByIDs(ctx, query, ids)
	if err != nil {
		return nil, err
	}
	if len(messages) != len(ids) {
		return nil, fmt.Errorf("store: loaded %d of %d messages: %w", len(messages), len(ids), core.ErrNotFound)
	}
	return messages, nil
}

// SourceMessages returns every original message beneath the given summaries, at
// any depth, once each and ordered by seq, without raw payloads.
func (s *SQLite) SourceMessages(ctx context.Context, summaryIDs []string) ([]core.Message, error) {
	query := `
WITH RECURSIVE tree(id) AS (
    SELECT value FROM json_each(?)
    UNION
    SELECT sp.child_id FROM summary_parents sp JOIN tree t ON sp.parent_id = t.id
)
SELECT ` + messageBodyColumns() + fromMessages + `
WHERE m.id IN (SELECT sm.message_id FROM summary_messages sm JOIN tree t ON sm.summary_id = t.id)
ORDER BY m.seq`
	return s.queryByIDs(ctx, query, summaryIDs)
}

func (s *SQLite) queryByIDs(ctx context.Context, query string, ids []string) ([]core.Message, error) {
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, fmt.Errorf("store: encode ids: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, query, string(encoded))
	if err != nil {
		return nil, fmt.Errorf("store: load messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var messages []core.Message
	for rows.Next() {
		message, sErr := scanMessage(rows)
		if sErr != nil {
			return nil, fmt.Errorf("store: scan message: %w", sErr)
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate messages: %w", err)
	}
	return messages, nil
}

// SummariesByID loads summaries in one query, ordered by coverage. A missing ID
// is an error.
func (s *SQLite) SummariesByID(ctx context.Context, ids []string) ([]core.Summary, error) {
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, fmt.Errorf("store: encode ids: %w", err)
	}
	const query = selectSummaries + " WHERE s.id IN (SELECT value FROM json_each(?)) ORDER BY s.earliest_seq"
	rows, err := s.db.QueryContext(ctx, query, string(encoded))
	if err != nil {
		return nil, fmt.Errorf("store: load summaries: %w", err)
	}
	summaries, err := scanSummaries(rows)
	if err != nil {
		return nil, err
	}
	if len(summaries) != len(ids) {
		return nil, fmt.Errorf("store: loaded %d of %d summaries: %w", len(summaries), len(ids), core.ErrNotFound)
	}
	return summaries, nil
}

// scanSummaries consumes and closes rows.
func scanSummaries(rows *sql.Rows) ([]core.Summary, error) {
	defer func() { _ = rows.Close() }()
	var summaries []core.Summary
	for rows.Next() {
		summary, err := scanSummary(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan summary: %w", err)
		}
		summaries = append(summaries, summary)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate summaries: %w", err)
	}
	return summaries, nil
}
