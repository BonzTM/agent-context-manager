package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// ErrScrubConflict means a row changed or disappeared between the read and the
// rewrite of a scrub batch. The caller reads the batch again.
var ErrScrubConflict = errors.New("store: row changed during scrub")

const (
	scrubBusyTimeoutMillis = 60_000
	mergeStepPages         = 1000
)

// ScrubTarget names one table whose text a scrub inspects. Row identity is the
// rowid for paging plus the key column, which detects renumbered rows.
type ScrubTarget struct {
	Table   string
	key     string
	Columns []string
	// appendOnly is true when stored text never changes in place, except to a
	// form derived from the same row.
	appendOnly bool
}

// ScrubTargets lists every table that stores captured text, in scrub order.
// messages_fts and summaries_fts hold their own copy of the text, so they are
// targets too; messages_fts is gone after the storage upgrade and then has no rows.
// The other message indexes follow messages.content by trigger.
func ScrubTargets() []ScrubTarget {
	return []ScrubTarget{
		{Table: "conversations", key: "id", Columns: []string{"title", "session_id"}},
		{Table: "messages", key: "id", Columns: []string{"content", "raw", "tool_name", "external_id"}, appendOnly: true},
		{Table: messageMeta, key: "message_id", Columns: []string{"turn_id", "agent_id"}},
		{Table: "summaries", key: "id", Columns: []string{"content"}},
		{Table: "large_files", key: "id", Columns: []string{"exploration_summary"}},
		{Table: "host_compactions", key: "epoch", Columns: []string{"summary"}},
		{Table: "messages_fts", key: "message_id", Columns: []string{"content"}, appendOnly: true},
		{Table: "summaries_fts", key: "summary_id", Columns: []string{"content"}},
	}
}

// ScrubRow is one row of a target. Values follow ScrubTarget.Columns.
type ScrubRow struct {
	RowID  int64
	Key    string
	Values []string
}

// ScrubChange replaces the values of a row that ScrubBatch returned.
type ScrubChange struct {
	Before ScrubRow
	After  []string
}

// ScrubMark names the last row of a target that a scrub has checked.
type ScrubMark struct {
	RowID int64
	Key   string
}

// ScrubBatch reads the rows after a rowid until it holds maxRows rows or
// maxBytes of text. One oversized row is still returned, alone.
func (s *SQLite) ScrubBatch(ctx context.Context, target ScrubTarget, after int64, maxRows, maxBytes int) ([]ScrubRow, error) {
	if gone, err := targetGone(ctx, s.db, target); err != nil || gone {
		return nil, err
	}
	//nolint:gosec // G202: table and column names come from the fixed ScrubTargets list.
	query := "SELECT rowid, " + target.key + ", " + strings.Join(target.Columns, ", ") +
		" FROM " + target.Table + " WHERE rowid > ? ORDER BY rowid LIMIT ?"
	rows, err := s.db.QueryContext(ctx, query, after, maxRows)
	if err != nil {
		return nil, fmt.Errorf("store: read %s for scrub: %w", target.Table, err)
	}
	defer func() { _ = rows.Close() }()
	var batch []ScrubRow
	for size := 0; size < maxBytes && rows.Next(); {
		row, scanErr := scanScrubRow(rows, len(target.Columns))
		if scanErr != nil {
			return nil, fmt.Errorf("store: scan %s for scrub: %w", target.Table, scanErr)
		}
		for _, value := range row.Values {
			size += len(value)
		}
		batch = append(batch, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate %s for scrub: %w", target.Table, err)
	}
	return batch, nil
}

// targetGone reports whether the storage upgrade has removed the target. The
// end-of-turn hook of a running agent can do that at any time.
func targetGone(ctx context.Context, q querier, target ScrubTarget) (bool, error) {
	if target.Table != legacyIndex {
		return false, nil
	}
	found, err := hasTable(ctx, q, legacyIndex)
	return !found, err
}

func scanScrubRow(rows *sql.Rows, columns int) (ScrubRow, error) {
	row := ScrubRow{Values: make([]string, columns)}
	destinations := make([]any, 0, columns+2)
	destinations = append(destinations, &row.RowID, &row.Key)
	for index := range row.Values {
		destinations = append(destinations, &row.Values[index])
	}
	err := rows.Scan(destinations...)
	return row, err
}

// ApplyScrubBatch rewrites the changed rows in one transaction. Message ids and identity hashes stay as they are, so ingesting
// the same source event again still finds the existing row.
func (s *SQLite) ApplyScrubBatch(ctx context.Context, target ScrubTarget, changes []ScrubChange) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin scrub batch: %w", err)
	}
	defer rollbackOnErr(tx, &err)
	gone, err := targetGone(ctx, tx, target)
	if err != nil {
		return err
	}
	if gone {
		return ErrScrubConflict
	}
	for _, change := range changes {
		if err = rewriteScrubRow(ctx, tx, target, change); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("store: commit scrub batch: %w", err)
	}
	return nil
}

// rewriteScrubRow updates a row only while it still holds the values that were
// inspected.
func rewriteScrubRow(ctx context.Context, tx *sql.Tx, target ScrubTarget, change ScrubChange) error {
	args := make([]any, 0, 2*len(target.Columns)+1)
	for _, value := range change.After {
		args = append(args, value)
	}
	args = append(args, change.Before.RowID)
	for _, value := range change.Before.Values {
		args = append(args, value)
	}
	//nolint:gosec // G202: table and column names come from the fixed ScrubTargets list.
	query := "UPDATE " + target.Table + " SET " + strings.Join(target.Columns, " = ?, ") + " = ? WHERE rowid = ? AND " +
		strings.Join(target.Columns, " = ? AND ") + " = ?"
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("store: scrub %s row: %w", target.Table, err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: count scrubbed %s row: %w", target.Table, err)
	}
	if count != 1 {
		return ErrScrubConflict
	}
	return nil
}

// MarkHolds reports whether every row up to mark is one that the scrub has
// checked, so that only later rows are left. New rows get a higher rowid than all
// others, unless the last row was deleted before them or VACUUM renumbered rows; the
// marked row then has another key. Targets whose rows change in place never hold.
func (s *SQLite) MarkHolds(ctx context.Context, target ScrubTarget, mark ScrubMark) (bool, error) {
	if !target.appendOnly || mark.RowID == 0 {
		return false, nil
	}
	if gone, err := targetGone(ctx, s.db, target); err != nil || gone {
		return gone, err
	}
	var key string
	err := s.db.QueryRowContext(ctx, "SELECT "+target.key+" FROM "+target.Table+" WHERE rowid = ?", mark.RowID).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return key == mark.Key, wrapLifecycleError(err, "check scrub mark")
}

// DataVersion changes when another connection has committed to the database
// (https://www.sqlite.org/pragma.html#pragma_data_version).
func (s *SQLite) DataVersion(ctx context.Context) (int64, error) {
	var version int64
	err := s.db.QueryRowContext(ctx, "PRAGMA data_version").Scan(&version)
	return version, wrapLifecycleError(err, "read data version")
}

// PrepareScrub makes SQLite overwrite freed bytes with zeros on this
// connection and wait longer for concurrent hooks.
func (s *SQLite) PrepareScrub(ctx context.Context) error {
	for _, pragma := range []string{"PRAGMA secure_delete = ON", fmt.Sprintf("PRAGMA busy_timeout = %d", scrubBusyTimeoutMillis)} {
		var value int
		if err := s.db.QueryRowContext(ctx, pragma).Scan(&value); err != nil {
			return fmt.Errorf("store: %s: %w", pragma, err)
		}
	}
	return nil
}

// PurgeSearchIndexes merges each full-text index into one segment, and removes an
// old index that a storage upgrade has retired. An FTS5 update only marks old terms
// as deleted, and a full merge is what drops them. The secure-delete option is not
// a substitute: FTS5 does not support it for contentless-delete tables.
// The old index is merged first and drained last. If another process retires it in
// between, it is already clean or still gets drained.
func (s *SQLite) PurgeSearchIndexes(ctx context.Context) error {
	for _, index := range []string{legacyIndex, talkIndex, toolIndex, "summaries_fts"} {
		if err := s.mergeIndex(ctx, index); err != nil {
			return err
		}
	}
	return s.drainRetiredIndex(ctx, StepLimits{Rows: maxStepRows, Bytes: 1 << 20})
}

// mergeIndex works in small steps, so captures continue in between. A negative
// page count starts a full merge and a positive one continues it; a step that
// changes fewer than two rows had nothing left to do
// (https://www.sqlite.org/fts5.html#the_merge_command).
func (s *SQLite) mergeIndex(ctx context.Context, index string) error {
	statement := "INSERT INTO " + index + " (" + index + ", rank) VALUES ('merge', ?)"
	for pages := -mergeStepPages; ; pages = mergeStepPages {
		found, err := hasTable(ctx, s.db, index)
		if err != nil || !found {
			return err
		}
		done, err := s.mergeStep(ctx, statement, pages)
		if err != nil {
			if still, tErr := hasTable(ctx, s.db, index); tErr == nil && !still {
				return nil
			}
			return fmt.Errorf("store: merge search index %s: %w", index, err)
		}
		if done {
			return nil
		}
	}
}

func (s *SQLite) mergeStep(ctx context.Context, statement string, pages int) (done bool, err error) {
	var before, after int64
	if err := s.db.QueryRowContext(ctx, "SELECT total_changes()").Scan(&before); err != nil {
		return false, err
	}
	if _, err := s.db.ExecContext(ctx, statement, pages); err != nil {
		return false, err
	}
	if err := s.db.QueryRowContext(ctx, "SELECT total_changes()").Scan(&after); err != nil {
		return false, err
	}
	return after-before < 2, nil
}

// LastActivity returns when a message was last captured; it is zero for an
// empty database.
func (s *SQLite) LastActivity(ctx context.Context) (time.Time, error) {
	var latest sql.NullString
	if err := s.db.QueryRowContext(ctx, "SELECT MAX(updated_at) FROM conversations").Scan(&latest); err != nil {
		return time.Time{}, fmt.Errorf("store: read last activity: %w", err)
	}
	if !latest.Valid {
		return time.Time{}, nil
	}
	return parseTime(latest.String)
}

// LiveBytes returns the size that the database file has after VACUUM.
func (s *SQLite) LiveBytes(ctx context.Context) (int64, error) {
	var bytes int64
	err := s.db.QueryRowContext(ctx, `SELECT (page_count - freelist_count) * page_size
FROM pragma_page_count, pragma_freelist_count, pragma_page_size`).Scan(&bytes)
	return bytes, wrapLifecycleError(err, "read database size")
}

// LastRowID returns the highest rowid of a target, to report progress against.
func (s *SQLite) LastRowID(ctx context.Context, target ScrubTarget) (int64, error) {
	if gone, err := targetGone(ctx, s.db, target); err != nil || gone {
		return 0, err
	}
	var last int64
	err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(rowid), 0) FROM "+target.Table).Scan(&last)
	return last, wrapLifecycleError(err, "read last row of "+target.Table)
}

// EraseFreedBytes removes old bytes from the database file and its WAL: it
// empties the WAL, rewrites the file without free pages, then empties the WAL
// again because VACUUM itself writes through it.
func (s *SQLite) EraseFreedBytes(ctx context.Context) error {
	if err := s.truncateWAL(ctx); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "VACUUM"); err != nil {
		return fmt.Errorf("store: vacuum: %w", err)
	}
	return s.truncateWAL(ctx)
}

func (s *SQLite) truncateWAL(ctx context.Context) error {
	var busy, logFrames, checkpointed int
	if err := s.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
		return fmt.Errorf("store: truncate WAL: %w", err)
	}
	if busy != 0 {
		return errors.New("store: truncate WAL: another process is using the database")
	}
	return nil
}

// RecordedOffloads returns up to limit recorded offload files after a large-file
// id, with the id to continue from.
func (s *SQLite) RecordedOffloads(ctx context.Context, afterID string, limit int) (offloads []core.Offload, lastID string, err error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, conversation_id, message_id, storage_uri FROM large_files WHERE id > ? ORDER BY id LIMIT ?", afterID, limit)
	if err != nil {
		return nil, "", fmt.Errorf("store: list offload files: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var offload core.Offload
		if err := rows.Scan(&lastID, &offload.ConversationID, &offload.MessageID, &offload.Path); err != nil {
			return nil, "", fmt.Errorf("store: scan offload file: %w", err)
		}
		offloads = append(offloads, offload)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("store: iterate offload files: %w", err)
	}
	return offloads, lastID, nil
}

// SetOffloadSize records the size of the rewritten offload file of a message.
func (s *SQLite) SetOffloadSize(ctx context.Context, conversationID, messageID string, size int64) error {
	_, err := s.db.ExecContext(ctx, "UPDATE large_files SET byte_size = ? WHERE conversation_id = ? AND message_id = ?", size, conversationID, messageID)
	return wrapLifecycleError(err, "set offload size")
}

// CountMessagesWithContent counts the messages whose whole text is content.
func (s *SQLite) CountMessagesWithContent(ctx context.Context, content string) (int64, error) {
	var count int64
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM messages WHERE content = ?", content).Scan(&count)
	return count, wrapLifecycleError(err, "count messages")
}
