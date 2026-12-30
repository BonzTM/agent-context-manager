package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrScrubConflict means a row changed or disappeared between the read and the
// rewrite of a scrub batch. The caller reads the batch again.
var ErrScrubConflict = errors.New("store: row changed during scrub")

const (
	scrubBusyTimeoutMillis = 60_000
	scrubCursorKey         = "scrub_cursor"
	mergeStepPages         = 1000
)

// ScrubTarget names one table whose text a scrub inspects. Row identity is the
// rowid for paging plus the key column, which detects renumbered rows.
type ScrubTarget struct {
	Table   string
	key     string
	Columns []string
}

// ScrubTargets lists every table that stores captured text, in scrub order.
// messages_fts and summaries_fts hold their own copy of the text, so they are
// targets too; messages_fts is gone after the storage upgrade and then has no rows.
// The other message indexes follow messages.content by trigger.
func ScrubTargets() []ScrubTarget {
	return []ScrubTarget{
		{Table: "conversations", key: "id", Columns: []string{"title", "session_id"}},
		{Table: "messages", key: "id", Columns: []string{"content", "raw", "tool_name", "external_id"}},
		{Table: messageMeta, key: "message_id", Columns: []string{"turn_id", "agent_id"}},
		{Table: "summaries", key: "id", Columns: []string{"content"}},
		{Table: "large_files", key: "id", Columns: []string{"exploration_summary"}},
		{Table: "host_compactions", key: "epoch", Columns: []string{"summary"}},
		{Table: "messages_fts", key: "message_id", Columns: []string{"content"}},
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

// ScrubCursor records the last completed row of an interrupted scrub.
type ScrubCursor struct {
	Fingerprint string `json:"fingerprint"`
	Table       string `json:"table"`
	RowID       int64  `json:"rowid"`
	Key         string `json:"key"`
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

// ApplyScrubBatch rewrites the changed rows and advances the cursor in one
// transaction. Message ids and identity hashes stay as they are, so ingesting
// the same source event again still finds the existing row.
func (s *SQLite) ApplyScrubBatch(ctx context.Context, target ScrubTarget, changes []ScrubChange, cursor ScrubCursor) (err error) {
	encoded, err := json.Marshal(cursor)
	if err != nil {
		return fmt.Errorf("store: encode scrub cursor: %w", err)
	}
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
	if _, err = tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES (?, ?)
ON CONFLICT (key) DO UPDATE SET value = excluded.value`, scrubCursorKey, string(encoded)); err != nil {
		return fmt.Errorf("store: save scrub cursor: %w", err)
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

// LoadScrubCursor returns the cursor of an interrupted scrub. ok is false when
// there is none, when other rules wrote it, or when its row no longer has the
// same rowid (VACUUM may renumber rows); the caller then starts over.
func (s *SQLite) LoadScrubCursor(ctx context.Context, fingerprint string) (cursor ScrubCursor, ok bool, err error) {
	var encoded string
	err = s.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = ?", scrubCursorKey).Scan(&encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return cursor, false, nil
	}
	if err != nil {
		return cursor, false, fmt.Errorf("store: load scrub cursor: %w", err)
	}
	if unreadable := json.Unmarshal([]byte(encoded), &cursor); unreadable != nil {
		// A damaged cursor only costs a scan from the start.
		cursor = ScrubCursor{}
	}
	if cursor.Fingerprint != fingerprint {
		return ScrubCursor{}, false, nil
	}
	for _, target := range ScrubTargets() {
		if target.Table == cursor.Table {
			return s.checkScrubCursor(ctx, target, cursor)
		}
	}
	return ScrubCursor{}, false, nil
}

func (s *SQLite) checkScrubCursor(ctx context.Context, target ScrubTarget, cursor ScrubCursor) (ScrubCursor, bool, error) {
	if gone, err := targetGone(ctx, s.db, target); err != nil || gone {
		return cursor, gone, err // the rows went away with the table, so continue after it
	}
	var key string
	err := s.db.QueryRowContext(ctx, "SELECT "+target.key+" FROM "+target.Table+" WHERE rowid = ?", cursor.RowID).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return ScrubCursor{}, false, nil
	}
	if err != nil {
		return ScrubCursor{}, false, fmt.Errorf("store: check scrub cursor: %w", err)
	}
	return cursor, key == cursor.Key, nil
}

// ClearScrubCursor forgets the resume point after a completed scrub.
func (s *SQLite) ClearScrubCursor(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM meta WHERE key = ?", scrubCursorKey)
	return wrapLifecycleError(err, "clear scrub cursor")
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

// OffloadPaths returns up to limit offloaded file paths after a large-file id,
// with the id to continue from.
func (s *SQLite) OffloadPaths(ctx context.Context, afterID string, limit int) (paths []string, lastID string, err error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, storage_uri FROM large_files WHERE id > ? ORDER BY id LIMIT ?", afterID, limit)
	if err != nil {
		return nil, "", fmt.Errorf("store: list offload paths: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var path string
		if err := rows.Scan(&lastID, &path); err != nil {
			return nil, "", fmt.Errorf("store: scan offload path: %w", err)
		}
		paths = append(paths, path)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("store: iterate offload paths: %w", err)
	}
	return paths, lastID, nil
}

// SetOffloadSize records the size of a rewritten offloaded file.
func (s *SQLite) SetOffloadSize(ctx context.Context, path string, size int64) error {
	_, err := s.db.ExecContext(ctx, "UPDATE large_files SET byte_size = ? WHERE storage_uri = ?", size, path)
	return wrapLifecycleError(err, "set offload size")
}
