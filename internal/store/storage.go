package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"modernc.org/sqlite"
)

// SearchLayout says which full-text tables a search reads.
type SearchLayout string

// Search layouts. A database starts as pending when it holds messages that
// migration 10 found, and becomes ready once every message is in the new indexes.
const (
	LayoutPending SearchLayout = "pending"
	LayoutReady   SearchLayout = "ready"
)

// Keys of the meta table that hold the state of the storage upgrade. The index
// position is a messages rowid. The raw range holds message_docs ids, and it is
// absent when no stored payload has to be reduced.
const (
	layoutKey      = "fts_layout"
	indexCursorKey = "fts_upgrade_rowid"
	rawCursorKey   = "raw_upgrade_docid"
	rawEndKey      = "raw_upgrade_end"
)

const (
	legacyIndex = "messages_fts"
	talkIndex   = "messages_fts_talk"
	toolIndex   = "messages_fts_tool"
	// The text and the terms of the old index, until the upgrade has removed them.
	retiredText  = "messages_fts_retired_content"
	retiredTerms = "messages_fts_retired_data"
)

// querier is the read surface that *sql.DB, *sql.Conn and *sql.Tx share.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// searchLayout reads the layout of one schema ("main" or an attached name). A
// writer reads it inside its own transaction, because another process can switch
// the layout at any time.
func searchLayout(ctx context.Context, q querier, schema string) (SearchLayout, error) {
	var layout SearchLayout
	err := q.QueryRowContext(ctx, "SELECT value FROM "+schema+".meta WHERE key = ?", layoutKey).Scan(&layout)
	if err != nil {
		return "", fmt.Errorf("store: read search layout: %w", err)
	}
	if layout != LayoutPending && layout != LayoutReady {
		return "", fmt.Errorf("store: unknown search layout %q; update acm", layout)
	}
	return layout, nil
}

// metaInt reads a numeric meta value. ok is false when the key is absent.
func metaInt(ctx context.Context, q querier, schema, key string) (value int64, ok bool, err error) {
	err = q.QueryRowContext(ctx, "SELECT CAST(value AS INTEGER) FROM "+schema+".meta WHERE key = ?", key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("store: read %s: %w", key, err)
	}
	return value, true, nil
}

func setMetaInt(ctx context.Context, tx *sql.Tx, schema, key string, value int64) error {
	//nolint:gosec // G202: the schema name is a constant of this package.
	if _, err := tx.ExecContext(ctx, "INSERT INTO "+schema+`.meta (key, value) VALUES (?, CAST(? AS TEXT))
ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value); err != nil {
		return fmt.Errorf("store: save %s: %w", key, err)
	}
	return nil
}

func hasTable(ctx context.Context, q querier, name string) (bool, error) {
	var found bool
	if err := q.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = ?)", name).Scan(&found); err != nil {
		return false, fmt.Errorf("store: look for table %s: %w", name, err)
	}
	return found, nil
}

// adoptLayout gives a database without messages the new layout at once, so only
// existing history needs an upgrade.
func (d *DB) adoptLayout(ctx context.Context) (err error) {
	if empty, eErr := pendingAndEmpty(ctx, d.sql); eErr != nil || !empty {
		return eErr
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin layout switch: %w", err)
	}
	defer rollbackOnErr(tx, &err)
	// Another process can have captured a message since the first check.
	empty, err := pendingAndEmpty(ctx, tx)
	if err != nil || !empty {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DROP TABLE "+legacyIndex); err != nil {
		return fmt.Errorf("store: drop empty search index: %w", err)
	}
	if err = setLayoutReady(ctx, tx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("store: commit layout switch: %w", err)
	}
	return nil
}

func pendingAndEmpty(ctx context.Context, q querier) (bool, error) {
	layout, err := searchLayout(ctx, q, "main")
	if err != nil || layout == LayoutReady {
		return false, err
	}
	var empty bool
	if err := q.QueryRowContext(ctx, "SELECT NOT EXISTS (SELECT 1 FROM messages)").Scan(&empty); err != nil {
		return false, fmt.Errorf("store: look for messages: %w", err)
	}
	return empty, nil
}

func setLayoutReady(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, "UPDATE meta SET value = ? WHERE key = ?", LayoutReady, layoutKey); err != nil {
		return fmt.Errorf("store: switch search layout: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM meta WHERE key = ?", indexCursorKey); err != nil {
		return fmt.Errorf("store: clear index position: %w", err)
	}
	return nil
}

// StorageStatus reports how far the storage upgrade is.
type StorageStatus struct {
	Layout    SearchLayout
	Messages  int64
	Indexed   int64 // messages in the new indexes
	RawLeft   int64 // stored payloads that may still repeat the message text
	Retired   bool  // the old index still occupies space
	FileBytes int64
	FreeBytes int64 // unused pages, which only VACUUM returns to the disk
}

// Done reports whether nothing is left to upgrade.
func (s StorageStatus) Done() bool {
	return s.Layout == LayoutReady && s.RawLeft == 0 && !s.Retired
}

// StorageStatus reads the state of the storage upgrade. It costs index scans only.
func (s *SQLite) StorageStatus(ctx context.Context) (StorageStatus, error) {
	var status StorageStatus
	var err error
	if status.Layout, err = searchLayout(ctx, s.db, "main"); err != nil {
		return status, err
	}
	retired, err := retiredTable(ctx, s.db)
	if err != nil {
		return status, err
	}
	status.Retired = retired != ""
	if err = s.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM messages), (SELECT COUNT(*) FROM message_docs),
    page_count * page_size, freelist_count * page_size
FROM pragma_page_count, pragma_freelist_count, pragma_page_size`).Scan(
		&status.Messages, &status.Indexed, &status.FileBytes, &status.FreeBytes); err != nil {
		return status, fmt.Errorf("store: read storage status: %w", err)
	}
	if status.Layout == LayoutPending {
		status.RawLeft = status.Messages
		return status, nil
	}
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM message_docs
WHERE docid > (SELECT CAST(value AS INTEGER) FROM meta WHERE key = ?)
  AND docid <= (SELECT CAST(value AS INTEGER) FROM meta WHERE key = ?)`, rawCursorKey, rawEndKey).Scan(&status.RawLeft)
	if err != nil {
		return status, fmt.Errorf("store: count stored payloads: %w", err)
	}
	return status, nil
}

// isBusy reports whether err means that another process holds the lock.
func isBusy(err error) bool {
	const sqliteBusy = 5
	var sqliteErr *sqlite.Error
	return errors.As(err, &sqliteErr) && sqliteErr.Code()&0xff == sqliteBusy
}
