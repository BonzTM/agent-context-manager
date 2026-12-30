package store

import (
	"context"
	"fmt"
)

// Health is the result of CheckHealth: SQLite's own integrity verdict plus
// row-count parity between the base tables and their FTS indexes (a drifted
// FTS index silently degrades grep and recall).
type Health struct {
	Integrity      string // "ok" or SQLite's first integrity_check finding
	Layout         SearchLayout
	MessageRows    int64
	MessageFTSRows int64 // rows of the index that searches read
	MessageDocs    int64 // messages that the new indexes should hold
	DocRows        int64 // messages that the new indexes do hold
	MetaOrphans    int64 // metadata rows without a message or summary
	SummaryRows    int64
	SummaryFTSRows int64
}

// OK reports whether every check passed. A pending storage upgrade is healthy.
func (h Health) OK() bool {
	return h.Integrity == "ok" &&
		h.MessageRows == h.MessageFTSRows &&
		h.MessageDocs == h.DocRows &&
		h.MetaOrphans == 0 &&
		h.SummaryRows == h.SummaryFTSRows
}

// CheckHealth runs PRAGMA integrity_check, which since SQLite 3.44 also verifies
// the structure of FTS5 tables, and compares base-table row counts against their
// FTS mirrors. FTS5 keeps one docsize row for each document, and counting those
// does not read the text.
func CheckHealth(ctx context.Context, d *DB) (Health, error) {
	var h Health
	if err := d.sql.QueryRowContext(ctx, "PRAGMA integrity_check(1)").Scan(&h.Integrity); err != nil {
		return Health{}, fmt.Errorf("store: integrity check: %w", err)
	}
	err := NewSQLite(d, nil).withLayout(ctx, func(layout SearchLayout) error {
		h.Layout = layout
		return countRows(ctx, d.sql, &h)
	})
	return h, err
}

func countRows(ctx context.Context, q querier, h *Health) error {
	const newIndexRows = "(SELECT COUNT(*) FROM messages_fts_talk_docsize) + (SELECT COUNT(*) FROM messages_fts_tool_docsize)"
	searched := newIndexRows
	if h.Layout == LayoutPending {
		searched = "(SELECT COUNT(*) FROM messages_fts_docsize)"
	}
	if err := q.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM messages), "+searched+`,
    (SELECT COUNT(*) FROM message_docs), `+newIndexRows+`,
    (SELECT COUNT(*) FROM message_meta mm WHERE NOT EXISTS (SELECT 1 FROM messages m WHERE m.id = mm.message_id))
        + (SELECT COUNT(*) FROM summary_meta sx WHERE NOT EXISTS (SELECT 1 FROM summaries s WHERE s.id = sx.summary_id)),
    (SELECT COUNT(*) FROM summaries), (SELECT COUNT(*) FROM summaries_fts_docsize)`).Scan(
		&h.MessageRows, &h.MessageFTSRows, &h.MessageDocs, &h.DocRows, &h.MetaOrphans, &h.SummaryRows, &h.SummaryFTSRows); err != nil {
		return fmt.Errorf("store: count indexed rows: %w", err)
	}
	return nil
}
