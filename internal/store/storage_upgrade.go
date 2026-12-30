package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"
)

// UpgradePhase names the work of one storage upgrade step.
type UpgradePhase string

// Upgrade phases, in the order in which they run.
const (
	PhaseIndex   UpgradePhase = "index"   // add old messages to the new indexes
	PhaseSwitch  UpgradePhase = "switch"  // search the new indexes from now on
	PhaseRetire  UpgradePhase = "retire"  // free the old index
	PhasePayload UpgradePhase = "payload" // drop message text from stored payloads
	PhaseDone    UpgradePhase = "done"
)

const (
	// maxStepRows bounds the rows of one step, whatever the caller asks for.
	maxStepRows = 500
	// indexScanFactor bounds the already indexed rows that one step may skip.
	indexScanFactor = 4
	// retiredBlocksPerRow scales the row limit for index blocks, which are at most
	// one page each.
	retiredBlocksPerRow = 2
)

// StepLimits bounds one step, and thereby how long it holds the write lock. One
// row that is larger than Bytes is still processed, alone.
type StepLimits struct {
	Rows  int
	Bytes int64
}

// StorageStep reports what one step did.
type StorageStep struct {
	Phase  UpgradePhase
	Rows   int
	Locked time.Duration
}

// UpgradeStorageStep does one small part of the storage upgrade in one
// transaction. All progress is stored in that transaction, so an interrupted
// upgrade continues where it stopped, in any process. The caller repeats it until
// the phase is PhaseDone.
func (s *SQLite) UpgradeStorageStep(ctx context.Context, limits StepLimits) (step StorageStep, err error) {
	if limits.Rows < 1 || limits.Bytes < 1 {
		return step, errors.New("store: storage step limits must be positive")
	}
	limits.Rows = min(limits.Rows, maxStepRows)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return step, fmt.Errorf("store: begin storage step: %w", err)
	}
	defer rollbackOnErr(tx, &err)
	start := time.Now()
	if step, err = runStorageStep(ctx, tx, limits); err != nil {
		return step, err
	}
	if err = tx.Commit(); err != nil {
		return step, fmt.Errorf("store: commit storage step: %w", err)
	}
	step.Locked = time.Since(start)
	return step, nil
}

// TryUpgradeStorageStep is UpgradeStorageStep for a hook: it skips the step, and
// reports ok = false, when another process holds the lock.
func (s *SQLite) TryUpgradeStorageStep(ctx context.Context, limits StepLimits) (step StorageStep, ok bool, err error) {
	var previous int
	if err = s.db.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&previous); err != nil {
		return step, false, fmt.Errorf("store: read busy timeout: %w", err)
	}
	if err = s.setBusyTimeout(ctx, 0); err != nil {
		return step, false, err
	}
	defer func() { err = errors.Join(err, s.setBusyTimeout(context.WithoutCancel(ctx), previous)) }()
	step, err = s.UpgradeStorageStep(ctx, limits)
	if isBusy(err) {
		return StorageStep{}, false, nil
	}
	return step, err == nil, err
}

func (s *SQLite) setBusyTimeout(ctx context.Context, millis int) error {
	var value int
	if err := s.db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d", millis)).Scan(&value); err != nil {
		return fmt.Errorf("store: set busy timeout: %w", err)
	}
	return nil
}

func runStorageStep(ctx context.Context, tx *sql.Tx, limits StepLimits) (StorageStep, error) {
	layout, err := searchLayout(ctx, tx, "main")
	if err != nil {
		return StorageStep{}, err
	}
	if layout == LayoutPending {
		return indexStep(ctx, tx, limits)
	}
	table, err := retiredTable(ctx, tx)
	if err != nil {
		return StorageStep{}, err
	}
	if table != "" {
		rows, rErr := retireStep(ctx, tx, table, limits)
		return StorageStep{Phase: PhaseRetire, Rows: rows}, rErr
	}
	return payloadStep(ctx, tx, limits)
}

// storedRow is a message that a step has to index.
type storedRow struct {
	rowID   int64
	id      string
	tool    bool
	indexed bool
	bytes   int64
}

// indexStep indexes and classifies the next old messages, or switches the layout when none is
// left. Rows are read in storage order, which is the fastest order on a cold disk.
// VACUUM can renumber rows, and then the count shows the gap and the scan repeats.
func indexStep(ctx context.Context, tx *sql.Tx, limits StepLimits) (StorageStep, error) {
	step := StorageStep{Phase: PhaseIndex}
	cursor, _, err := metaInt(ctx, tx, "main", indexCursorKey)
	if err != nil {
		return step, err
	}
	rows, atEnd, err := unindexedRows(ctx, tx, cursor, limits)
	if err != nil {
		return step, err
	}
	last := cursor
	if len(rows) > 0 {
		last = rows[len(rows)-1].rowID
	}
	if err = classifyReports(ctx, tx, "main", "m.rowid > ? AND m.rowid <= ?", cursor, last); err != nil {
		return step, err
	}
	// Triggers index new captures, so rows that arrived since the last step must not
	// delay the switch. Otherwise an agent that never pauses would postpone it forever.
	if atEnd && !slices.ContainsFunc(rows, func(row storedRow) bool { return !row.indexed }) {
		return switchStep(ctx, tx)
	}
	for _, row := range rows {
		if row.indexed {
			continue
		}
		// The trigger on message_docs adds the text to the index.
		if _, err = tx.ExecContext(ctx, "INSERT INTO message_docs (message_id, tool) VALUES (?, ?)", row.id, row.tool); err != nil {
			return step, fmt.Errorf("store: index stored message: %w", err)
		}
		step.Rows++
	}
	return step, setMetaInt(ctx, tx, "main", indexCursorKey, last)
}

// unindexedRows returns the next rows up to the limits. atEnd reports that no row
// follows them.
func unindexedRows(ctx context.Context, tx *sql.Tx, after int64, limits StepLimits) (out []storedRow, atEnd bool, err error) {
	scanLimit := limits.Rows * indexScanFactor
	rows, err := tx.QueryContext(ctx, `SELECT m.rowid, m.id, m.role = 'tool', octet_length(m.content),
    EXISTS (SELECT 1 FROM message_docs d WHERE d.message_id = m.id)
FROM messages m WHERE m.rowid > ? ORDER BY m.rowid LIMIT ?`, after, scanLimit)
	if err != nil {
		return nil, false, fmt.Errorf("store: list messages to index: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var pending int
	var size int64
	for pending < limits.Rows && size < limits.Bytes {
		if !rows.Next() {
			atEnd = len(out) < scanLimit
			break
		}
		var row storedRow
		if err := rows.Scan(&row.rowID, &row.id, &row.tool, &row.bytes, &row.indexed); err != nil {
			return nil, false, fmt.Errorf("store: scan message to index: %w", err)
		}
		if !row.indexed {
			if pending > 0 && size+row.bytes > limits.Bytes {
				break
			}
			pending++
			size += row.bytes
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("store: iterate messages to index: %w", err)
	}
	return out, atEnd, nil
}

// switchStep makes the new indexes authoritative and drops the old one, so an
// older acm fails with an error instead of writing to an index that nobody
// searches. Dropping the text and the terms would read all their pages under the
// write lock. They are therefore set aside under new names, and retireStep removes
// them in parts. FTS5 drops the rest of its tables only if they exist.
func switchStep(ctx context.Context, tx *sql.Tx) (StorageStep, error) {
	step := StorageStep{Phase: PhaseSwitch}
	var complete bool
	var last int64
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM messages) = (SELECT COUNT(*) FROM message_docs),
    (SELECT COALESCE(MAX(docid), 0) FROM message_docs)`).Scan(&complete, &last); err != nil {
		return step, fmt.Errorf("store: compare message index: %w", err)
	}
	if !complete {
		step.Phase = PhaseIndex
		return step, setMetaInt(ctx, tx, "main", indexCursorKey, 0)
	}
	for _, statement := range []string{
		"ALTER TABLE messages_fts_content RENAME TO " + retiredText,
		"ALTER TABLE messages_fts_data RENAME TO " + retiredTerms,
		"DROP TABLE " + legacyIndex,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return step, fmt.Errorf("store: retire search index: %w", err)
		}
	}
	if err := setMetaInt(ctx, tx, "main", rawCursorKey, 0); err != nil {
		return step, err
	}
	if err := setMetaInt(ctx, tx, "main", rawEndKey, last); err != nil {
		return step, err
	}
	return step, setLayoutReady(ctx, tx)
}

// retiredTable returns the next table of the old index to remove, or "".
func retiredTable(ctx context.Context, q querier) (string, error) {
	for _, table := range []string{retiredText, retiredTerms} {
		found, err := hasTable(ctx, q, table)
		if err != nil {
			return "", err
		}
		if found {
			return table, nil
		}
	}
	return "", nil
}

// retireStep deletes part of a retired table, and drops the table when it is empty.
func retireStep(ctx context.Context, tx *sql.Tx, table string, limits StepLimits) (int, error) {
	limit := limits.Rows
	if table == retiredTerms {
		limit *= retiredBlocksPerRow
	}
	//nolint:gosec // G202: the table name is a constant of this package.
	result, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE id IN (SELECT id FROM "+table+" ORDER BY id LIMIT ?)", limit)
	if err != nil {
		return 0, fmt.Errorf("store: empty %s: %w", table, err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: count rows of %s: %w", table, err)
	}
	if deleted == 0 {
		if _, err := tx.ExecContext(ctx, "DROP TABLE "+table); err != nil {
			return 0, fmt.Errorf("store: drop %s: %w", table, err)
		}
	}
	return int(deleted), nil
}

// storedPayload is a message whose raw payload a step has to reduce.
type storedPayload struct {
	docID            int64
	id, content, raw string
}

// payloadStep reduces the payloads that were stored before the layout switch.
// Identity hashes stay as they are, because they cover the complete payload.
func payloadStep(ctx context.Context, tx *sql.Tx, limits StepLimits) (StorageStep, error) {
	step := StorageStep{Phase: PhasePayload}
	end, found, err := metaInt(ctx, tx, "main", rawEndKey)
	if err != nil {
		return step, err
	}
	if !found {
		step.Phase = PhaseDone
		return step, nil
	}
	cursor, _, err := metaInt(ctx, tx, "main", rawCursorKey)
	if err != nil {
		return step, err
	}
	payloads, err := payloadsBetween(ctx, tx, cursor, end, limits)
	if err != nil {
		return step, err
	}
	if len(payloads) == 0 {
		_, err = tx.ExecContext(ctx, "DELETE FROM meta WHERE key IN (?, ?)", rawCursorKey, rawEndKey)
		return step, wrapLifecycleError(err, "finish payload reduction")
	}
	for _, payload := range payloads {
		reduced := reduceRaw(payload.raw, payload.content)
		if reduced == payload.raw {
			continue
		}
		if _, err = tx.ExecContext(ctx, "UPDATE messages SET raw = ? WHERE id = ?", reduced, payload.id); err != nil {
			return step, fmt.Errorf("store: reduce stored payload: %w", err)
		}
	}
	step.Rows = len(payloads)
	return step, setMetaInt(ctx, tx, "main", rawCursorKey, payloads[len(payloads)-1].docID)
}

func payloadsBetween(ctx context.Context, tx *sql.Tx, after, end int64, limits StepLimits) ([]storedPayload, error) {
	rows, err := tx.QueryContext(ctx, `SELECT d.docid, m.id, CASE WHEN m.raw = '' THEN '' ELSE m.content END, m.raw
FROM message_docs d JOIN messages m ON m.id = d.message_id
WHERE d.docid > ? AND d.docid <= ? ORDER BY d.docid LIMIT ?`, after, end, limits.Rows)
	if err != nil {
		return nil, fmt.Errorf("store: list stored payloads: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []storedPayload
	for size := int64(0); size < limits.Bytes && rows.Next(); {
		var payload storedPayload
		if err := rows.Scan(&payload.docID, &payload.id, &payload.content, &payload.raw); err != nil {
			return nil, fmt.Errorf("store: scan stored payload: %w", err)
		}
		size += int64(len(payload.content) + len(payload.raw))
		out = append(out, payload)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate stored payloads: %w", err)
	}
	return out, nil
}

// drainRetiredIndex removes the old index, if there is one. It holds a copy of
// the message text, so a scrub must not leave it behind.
func (s *SQLite) drainRetiredIndex(ctx context.Context, limits StepLimits) error {
	for {
		table, err := retiredTable(ctx, s.db)
		if err != nil || table == "" {
			return err
		}
		// Every step deletes rows or drops the table, so this ends.
		if _, err = s.UpgradeStorageStep(ctx, limits); err != nil {
			return err
		}
	}
}

// Reclaim returns unused pages to the disk. VACUUM locks the database for its
// whole duration.
func (s *SQLite) Reclaim(ctx context.Context) error {
	if err := s.setBusyTimeout(ctx, scrubBusyTimeoutMillis); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "VACUUM"); err != nil {
		return fmt.Errorf("store: vacuum: %w", err)
	}
	// Another open connection can keep the WAL in use. The next checkpoint then
	// shrinks the file, so this is not a failure.
	var busy, logFrames, checkpointed int
	if err := s.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
		return fmt.Errorf("store: checkpoint after vacuum: %w", err)
	}
	return nil
}
