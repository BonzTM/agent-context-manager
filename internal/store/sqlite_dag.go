package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/bonztm/agent-context-manager/internal/core"
)

const (
	// summaryRowColumns are the columns of the summaries table itself.
	summaryRowColumns = "id, conversation_id, kind, depth, content, token_count, source_count, descendant_message_count, earliest_seq, latest_seq, created_at"
	// summaryColumns is what scanSummary reads. A query selects them from summaries s
	// with joinSummaryMeta.
	summaryColumns = "s.id, s.conversation_id, s.kind, s.depth, s.content, s.token_count, s.source_count, s.descendant_message_count, s.earliest_seq, s.latest_seq, s.created_at, " +
		metaSummarizer + ", " + metaModel + ", " + metaQuality
)

// rollbackOnErr is the canonical deferred-rollback helper. A rollback after a
// successful Commit returns ErrTxDone and is expected; any other rollback
// failure is surfaced only when the operation otherwise succeeded so it never
// masks the real error. Use as: defer rollbackOnErr(tx, &err) with a named err.
func rollbackOnErr(tx *sql.Tx, err *error) {
	if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) && *err == nil {
		*err = fmt.Errorf("store: rollback: %w", rbErr)
	}
}

// CreateLeafSummary inserts a leaf summary over the given messages, with its
// lossless message pointers and FTS row, in one transaction. It is idempotent:
// an identical summary (same derived ID) is returned untouched.
func (s *SQLite) CreateLeafSummary(ctx context.Context, in core.LeafSummaryInput) (core.Summary, error) {
	return s.createSummary(ctx, core.Summary{
		ID:                     core.DeriveSummaryID(in.ConversationID, core.SummaryLeaf, 0, in.SourceMessageIDs),
		ConversationID:         in.ConversationID,
		Kind:                   core.SummaryLeaf,
		Depth:                  0,
		Content:                in.Content,
		TokenCount:             in.TokenCount,
		DescendantMessageCount: in.DescendantMessageCount,
		EarliestSeq:            in.EarliestSeq,
		LatestSeq:              in.LatestSeq,
		SummaryProvenance:      in.SummaryProvenance,
	}, summarySources{
		ids:  in.SourceMessageIDs,
		span: "SELECT MIN(seq), MAX(seq) FROM messages WHERE id IN (SELECT value FROM json_each(?))",
		link: "INSERT OR IGNORE INTO summary_messages (summary_id, message_id) VALUES (?, ?)",
	})
}

// CreateCondensedSummary inserts a condensed summary over child summaries, with
// its DAG edges and FTS row, in one transaction. It is idempotent.
func (s *SQLite) CreateCondensedSummary(ctx context.Context, in core.CondensedSummaryInput) (core.Summary, error) {
	return s.createSummary(ctx, core.Summary{
		ID:                     core.DeriveSummaryID(in.ConversationID, core.SummaryCondensed, in.Depth, in.ChildSummaryIDs),
		ConversationID:         in.ConversationID,
		Kind:                   core.SummaryCondensed,
		Depth:                  in.Depth,
		Content:                in.Content,
		TokenCount:             in.TokenCount,
		DescendantMessageCount: in.DescendantMessageCount,
		EarliestSeq:            in.EarliestSeq,
		LatestSeq:              in.LatestSeq,
		SummaryProvenance:      in.SummaryProvenance,
	}, summarySources{
		ids:  in.ChildSummaryIDs,
		span: "SELECT MIN(earliest_seq), MAX(latest_seq) FROM summaries WHERE id IN (SELECT value FROM json_each(?))",
		link: "INSERT OR IGNORE INTO summary_parents (parent_id, child_id) VALUES (?, ?)",
	})
}

// summarySources are the rows that a summary covers.
type summarySources struct {
	ids  []string
	span string // selects the seq range of ids, given as a JSON array
	link string // links the summary ID to one source ID
}

// createSummary stores sum with the links to its sources, or returns the stored
// summary with the same ID. It sets the source count, the current seq range and
// the creation time.
func (s *SQLite) createSummary(ctx context.Context, sum core.Summary, sources summarySources) (out core.Summary, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return core.Summary{}, fmt.Errorf("store: begin tx: %w", err)
	}
	defer rollbackOnErr(tx, &err)

	stored, gErr := scanSummary(tx.QueryRowContext(ctx, selectSummaries+" WHERE s.id = ?", sum.ID))
	switch {
	case gErr == nil:
		sum = stored
	case !errors.Is(gErr, sql.ErrNoRows):
		return core.Summary{}, fmt.Errorf("store: probe summary: %w", gErr)
	default:
		sum.SourceCount = len(sources.ids)
		sum.CreatedAt = s.clock.Now().UTC()
		if iErr := insertLinkedSummary(ctx, tx, &sum, sources); iErr != nil {
			return core.Summary{}, iErr
		}
	}
	if cErr := tx.Commit(); cErr != nil {
		return core.Summary{}, fmt.Errorf("store: commit: %w", cErr)
	}
	return sum, nil
}

// insertLinkedSummary updates the seq range of sum, then inserts it and its links.
func insertLinkedSummary(ctx context.Context, tx *sql.Tx, sum *core.Summary, sources summarySources) error {
	if err := currentSpan(ctx, tx, sources.span, sources.ids, sum); err != nil {
		return err
	}
	if err := insertSummary(ctx, tx, *sum); err != nil {
		return err
	}
	for _, id := range sources.ids {
		if _, err := tx.ExecContext(ctx, sources.link, sum.ID, id); err != nil {
			return fmt.Errorf("store: link summary source: %w", err)
		}
	}
	return nil
}

func insertSummary(ctx context.Context, tx *sql.Tx, sum core.Summary) error {
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO summaries ("+summaryRowColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		sum.ID, sum.ConversationID, string(sum.Kind), sum.Depth, sum.Content, sum.TokenCount,
		sum.SourceCount, sum.DescendantMessageCount, sum.EarliestSeq, sum.LatestSeq, fmtTime(sum.CreatedAt)); err != nil {
		return fmt.Errorf("store: insert summary: %w", err)
	}
	if err := saveProvenance(ctx, tx, sum.ID, sum.SummaryProvenance); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO summaries_fts (content, summary_id, conversation_id, depth) VALUES (?, ?, ?, ?)",
		sum.Content, sum.ID, sum.ConversationID, sum.Depth); err != nil {
		return fmt.Errorf("store: index summary: %w", err)
	}
	return nil
}

// ListConversationIDs returns all conversation IDs, oldest first.
func (s *SQLite) ListConversationIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM conversations ORDER BY created_at ASC")
	if err != nil {
		return nil, fmt.Errorf("store: list conversations: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []string
	for rows.Next() {
		var id string
		if sErr := rows.Scan(&id); sErr != nil {
			return nil, fmt.Errorf("store: scan conversation id: %w", sErr)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate conversations: %w", err)
	}
	return out, nil
}

// SearchSummaries runs an FTS MATCH over summary content and returns ranked
// hits, mirroring SearchMessages for the DAG so grep covers compacted spans
// too. Substring mode falls back to a case-insensitive scan.
func (s *SQLite) SearchSummaries(ctx context.Context, q core.SearchQuery) ([]core.SummaryHit, error) {
	query, args := summarySearch(q)
	if query == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: search summaries: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []core.SummaryHit
	for rows.Next() {
		var hit core.SummaryHit
		if hit.Summary, err = scanSummary(rows, &hit.Snippet, &hit.Score, &hit.Active); err != nil {
			return nil, fmt.Errorf("store: scan summary hit: %w", err)
		}
		if hit.Snippet == "" {
			hit.Snippet = truncate(hit.Summary.Content, 200)
		}
		out = append(out, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate summary hits: %w", err)
	}
	return out, nil
}

// summaryActive reports whether a summary is part of its conversation's window.
const summaryActive = "EXISTS (SELECT 1 FROM context_items ci WHERE ci.item_type = 'summary' AND ci.ref_id = s.id) AS active"

// summarySearch builds the query for q. It returns "" when q has nothing to
// search for.
func summarySearch(q core.SearchQuery) (query string, args []any) {
	text, order := q.Text, "s.conversation_id, s.earliest_seq"
	if q.Mode == core.SearchSubstr {
		query = "SELECT " + summaryColumns + ", '' AS snip, 0.0 AS score, " + summaryActive + fromSummaries +
			" WHERE instr(lower(s.content), lower(?)) > 0"
	} else {
		text = ftsMatchExpr(q.Text, q.Any)
		query = "SELECT " + summaryColumns + ", snippet(summaries_fts, 0, '[', ']', '…', 12) AS snip, rank AS score, " + summaryActive +
			" FROM summaries_fts JOIN summaries s ON s.id = summaries_fts.summary_id" + joinSummaryMeta +
			" WHERE summaries_fts MATCH ?"
		// Ordering by rank alone lets FTS5 sort before the join and the snippet run.
		order = "rank"
	}
	if text == "" {
		return "", nil
	}
	args = append(args, text)
	if q.ConversationID != "" {
		query += " AND s.conversation_id = ?"
		args = append(args, q.ConversationID)
	}
	limit := q.Limit
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	return query + " ORDER BY " + order + " LIMIT ?", append(args, limit)
}

// GetSummary loads a summary by ID.
func (s *SQLite) GetSummary(ctx context.Context, id string) (core.Summary, error) {
	sum, err := scanSummary(s.db.QueryRowContext(ctx, selectSummaries+" WHERE s.id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return core.Summary{}, core.ErrNotFound
	}
	if err != nil {
		return core.Summary{}, fmt.Errorf("store: get summary: %w", err)
	}
	return sum, nil
}

// SummaryMessages returns the source messages of a leaf summary, ordered by seq.
func (s *SQLite) SummaryMessages(ctx context.Context, summaryID string) ([]core.Message, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+messageColumns+" FROM summary_messages sm JOIN messages m ON m.id = sm.message_id"+joinMeta+" WHERE sm.summary_id = ? ORDER BY m.seq ASC",
		summaryID)
	if err != nil {
		return nil, fmt.Errorf("store: summary messages: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []core.Message
	for rows.Next() {
		m, sErr := scanMessage(rows)
		if sErr != nil {
			return nil, fmt.Errorf("store: scan message: %w", sErr)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate summary messages: %w", err)
	}
	return out, nil
}

// SummaryChildren returns the child summaries of a condensed summary, ordered by
// their earliest covered position.
func (s *SQLite) SummaryChildren(ctx context.Context, summaryID string) ([]core.Summary, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+summaryColumns+" FROM summary_parents sp JOIN summaries s ON s.id = sp.child_id"+joinSummaryMeta+" WHERE sp.parent_id = ? ORDER BY s.earliest_seq ASC",
		summaryID)
	if err != nil {
		return nil, fmt.Errorf("store: summary children: %w", err)
	}
	return scanSummaries(rows)
}

// ListContextItems returns the conversation's active window in order.
func (s *SQLite) ListContextItems(ctx context.Context, conversationID string) ([]core.ContextItem, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT ordinal, item_type, ref_id FROM context_items WHERE conversation_id = ? ORDER BY ordinal ASC", conversationID)
	if err != nil {
		return nil, fmt.Errorf("store: list context items: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []core.ContextItem
	for rows.Next() {
		var (
			it      core.ContextItem
			typeStr string
		)
		if sErr := rows.Scan(&it.Ordinal, &typeStr, &it.RefID); sErr != nil {
			return nil, fmt.Errorf("store: scan context item: %w", sErr)
		}
		it.Type = core.ContextItemType(typeStr)
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate context items: %w", err)
	}
	return out, nil
}

// ReplaceContextItems atomically replaces a conversation's active window. A
// message that a concurrent capture stored where the new window would hide it is
// added to the window. An item that is listed twice is stored once.
func (s *SQLite) ReplaceContextItems(ctx context.Context, conversationID string, items []core.ContextItem) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin tx: %w", err)
	}
	defer rollbackOnErr(tx, &err)

	items, err = keepHiddenRows(ctx, tx, conversationID, uniqueItems(items))
	if err != nil {
		return err
	}
	if _, dErr := tx.ExecContext(ctx, "DELETE FROM context_items WHERE conversation_id = ?", conversationID); dErr != nil {
		return fmt.Errorf("store: clear context items: %w", dErr)
	}
	insert, pErr := tx.PrepareContext(ctx,
		"INSERT INTO context_items (conversation_id, ordinal, item_type, ref_id) VALUES (?, ?, ?, ?)")
	if pErr != nil {
		return fmt.Errorf("store: prepare context item: %w", pErr)
	}
	defer func() { _ = insert.Close() }()
	for i, it := range items {
		if _, iErr := insert.ExecContext(ctx, conversationID, i, string(it.Type), it.RefID); iErr != nil {
			return fmt.Errorf("store: insert context item: %w", iErr)
		}
	}
	if cErr := tx.Commit(); cErr != nil {
		return fmt.Errorf("store: commit: %w", cErr)
	}
	return nil
}

func uniqueItems(items []core.ContextItem) []core.ContextItem {
	seen := make(map[string]bool, len(items))
	unique := make([]core.ContextItem, 0, len(items))
	for _, item := range items {
		if !seen[item.RefID] {
			seen[item.RefID] = true
			unique = append(unique, item)
		}
	}
	return unique
}

// CreateLargeFile records an offloaded large file. It is idempotent on the
// derived ID; an existing row keeps its original created_at, which is what the
// returned value reports.
func (s *SQLite) CreateLargeFile(ctx context.Context, lf core.LargeFile) (core.LargeFile, error) {
	now := s.clock.Now().UTC()
	if lf.ID == "" {
		lf.ID = core.DeriveFileID(lf.ConversationID, lf.MessageID)
	}
	var createdAt string
	if err := s.db.QueryRowContext(ctx,
		`INSERT INTO large_files (id, conversation_id, message_id, storage_uri, byte_size, token_count, exploration_summary, extractor, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (id) DO UPDATE SET
		   storage_uri = excluded.storage_uri,
		   byte_size = excluded.byte_size,
		   token_count = excluded.token_count,
		   exploration_summary = excluded.exploration_summary,
		   extractor = excluded.extractor
		 RETURNING created_at`,
		lf.ID, lf.ConversationID, lf.MessageID, lf.StorageURI, lf.ByteSize, lf.TokenCount, lf.ExplorationSummary, lf.Extractor, fmtTime(now)).
		Scan(&createdAt); err != nil {
		return core.LargeFile{}, fmt.Errorf("store: upsert large file: %w", err)
	}
	t, err := parseTime(createdAt)
	if err != nil {
		return core.LargeFile{}, err
	}
	lf.CreatedAt = t
	return lf, nil
}

// GetLargeFile loads an offloaded large file by ID.
func (s *SQLite) GetLargeFile(ctx context.Context, id string) (core.LargeFile, error) {
	var (
		lf        core.LargeFile
		createdAt string
	)
	err := s.db.QueryRowContext(ctx,
		"SELECT id, conversation_id, message_id, storage_uri, byte_size, token_count, exploration_summary, extractor, created_at FROM large_files WHERE id = ?", id).
		Scan(&lf.ID, &lf.ConversationID, &lf.MessageID, &lf.StorageURI, &lf.ByteSize, &lf.TokenCount, &lf.ExplorationSummary, &lf.Extractor, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return core.LargeFile{}, core.ErrNotFound
	}
	if err != nil {
		return core.LargeFile{}, fmt.Errorf("store: get large file: %w", err)
	}
	t, err := parseTime(createdAt)
	if err != nil {
		return core.LargeFile{}, err
	}
	lf.CreatedAt = t
	return lf, nil
}

// scanSummary reads summaryColumns, and the columns after them into extra.
func scanSummary(sc rowScanner, extra ...any) (core.Summary, error) {
	var (
		sum       core.Summary
		kind      string
		createdAt string
	)
	columns := append([]any{
		&sum.ID, &sum.ConversationID, &kind, &sum.Depth, &sum.Content, &sum.TokenCount,
		&sum.SourceCount, &sum.DescendantMessageCount, &sum.EarliestSeq, &sum.LatestSeq, &createdAt,
		&sum.Summarizer, &sum.Model, &sum.Quality,
	}, extra...)
	if err := sc.Scan(columns...); err != nil {
		return core.Summary{}, err
	}
	sum.Kind = core.SummaryKind(kind)
	t, err := parseTime(createdAt)
	if err != nil {
		return core.Summary{}, err
	}
	sum.CreatedAt = t
	return sum, nil
}
