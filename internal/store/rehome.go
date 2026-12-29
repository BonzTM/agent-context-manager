package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Schema names on the relocation connection. The source is SQLite's main
// database; the target is attached.
const (
	rehomeSource = "main"
	rehomeTarget = "target"
	// rehomeDeleteBatch bounds how long one delete transaction holds the locks.
	rehomeDeleteBatch = 50
)

// ErrRehomeConflict reports a message that both databases hold under one ID
// with different content. Neither copy can be dropped without losing data.
var ErrRehomeConflict = errors.New("store: conversation differs between databases")

var errRehomeUnverified = errors.New("store: relocated conversation failed verification")

// RehomeOptions selects the conversations to relocate.
type RehomeOptions struct {
	ConversationIDs []string
	KeepSource      bool
}

// RehomeResult counts what one relocation did.
type RehomeResult struct {
	Copied        int // conversations that are now complete in the target
	Merged        int // of those, conversations the target already had
	Messages      int64
	Files         int
	Removed       int // conversations removed from the source
	Conflicts     int // conversations left in the source because no complete copy is possible
	ChangedInPlay int // conversations left because the source changed during the move
}

// rehomer moves complete conversations over one pinned connection.
type rehomer struct {
	conn     *sql.Conn
	columns  map[string]string
	filesDir string // target offload directory
	srcFiles string
}

// Rehome copies complete conversations from the database at sourcePath to the
// one at targetPath and removes them from the source only after the committed
// copy was verified. Both databases must exist and be migrated. Every
// conversation is copied in its own transaction, and deletion follows in later
// transactions, so an interrupted run loses nothing and can be repeated.
func Rehome(ctx context.Context, sourcePath, targetPath string, options RehomeOptions) (result RehomeResult, err error) {
	source, err := Open(ctx, sourcePath)
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, source.Close()) }()
	conn, err := source.sql.Conn(ctx)
	if err != nil {
		return result, fmt.Errorf("store: pin relocation connection: %w", err)
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	mover := &rehomer{
		conn:     conn,
		filesDir: filepath.Join(filepath.Dir(targetPath), "files"),
		srcFiles: filepath.Join(filepath.Dir(sourcePath), "files"),
	}
	if err = mover.attach(ctx, targetPath); err != nil {
		return result, err
	}
	return mover.run(ctx, options)
}

func (r *rehomer) attach(ctx context.Context, targetPath string) error {
	uri := fileURI(targetPath, runtime.GOOS == "windows") + "?mode=rw"
	if _, err := r.conn.ExecContext(ctx, "ATTACH DATABASE ? AS "+rehomeTarget, uri); err != nil {
		return fmt.Errorf("store: attach relocation target: %w", err)
	}
	// The source rows are deleted after the target commit, so that commit must
	// reach the disk first. The usual synchronous=NORMAL does not promise it.
	for _, schema := range []string{rehomeSource, rehomeTarget} {
		if _, err := r.conn.ExecContext(ctx, "PRAGMA "+schema+".synchronous = FULL"); err != nil {
			return fmt.Errorf("store: make relocation durable: %w", err)
		}
	}
	columns, err := loadRehomeColumns(ctx, r.conn)
	r.columns = columns
	return err
}

func (r *rehomer) run(ctx context.Context, options RehomeOptions) (RehomeResult, error) {
	var result RehomeResult
	driftBefore, err := r.searchDrift(ctx)
	if err != nil {
		return result, err
	}
	copied := make([]string, 0, len(options.ConversationIDs))
	for _, id := range options.ConversationIDs {
		err := r.copyConversation(ctx, id, &result)
		if errors.Is(err, ErrRehomeConflict) || errors.Is(err, errRehomeUnverified) {
			result.Conflicts++
			continue
		}
		if err != nil {
			return result, err
		}
		copied = append(copied, id)
	}
	driftAfter, err := r.searchDrift(ctx)
	if err != nil {
		return result, err
	}
	if driftAfter != driftBefore {
		return result, fmt.Errorf("%w: target full-text index is incomplete", errRehomeUnverified)
	}
	if options.KeepSource {
		return result, nil
	}
	for start := 0; start < len(copied); start += rehomeDeleteBatch {
		batch := copied[start:min(start+rehomeDeleteBatch, len(copied))]
		if err := r.removeSource(ctx, batch, &result); err != nil {
			return result, err
		}
	}
	return result, nil
}

// searchDrift is the number of target rows without a full-text row.
func (r *rehomer) searchDrift(ctx context.Context) (int64, error) {
	var drift int64
	err := r.conn.QueryRowContext(ctx, `SELECT
  ABS((SELECT COUNT(*) FROM target.messages) - (SELECT COUNT(*) FROM target.messages_fts)) +
  ABS((SELECT COUNT(*) FROM target.summaries) - (SELECT COUNT(*) FROM target.summaries_fts))`).Scan(&drift)
	if err != nil {
		return 0, fmt.Errorf("store: compare target full-text rows: %w", err)
	}
	return drift, nil
}

func (r *rehomer) copyConversation(ctx context.Context, id string, result *RehomeResult) (err error) {
	tx, err := r.conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin relocation: %w", err)
	}
	defer rollbackOnErr(tx, &err)
	if err = rejectConflicts(ctx, tx, id); err != nil {
		return err
	}
	existed, err := exists(ctx, tx, "SELECT EXISTS (SELECT 1 FROM target.conversations WHERE id = ?)", id)
	if err != nil {
		return err
	}
	messages, err := r.copyRows(ctx, tx, id)
	if err != nil {
		return err
	}
	files, err := r.copyFiles(ctx, tx, id)
	if err != nil {
		return err
	}
	if err = r.verify(ctx, tx, id); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("store: commit relocation: %w", err)
	}
	result.Copied++
	if existed {
		result.Merged++
	}
	result.Messages += messages
	result.Files += files
	return nil
}

func (r *rehomer) copyRows(ctx context.Context, tx *sql.Tx, id string) (int64, error) {
	if err := r.upsertConversation(ctx, tx, id); err != nil {
		return 0, err
	}
	messages, merged, err := r.copyMessages(ctx, tx, id)
	if err != nil {
		return 0, err
	}
	summaries, err := r.copySummaries(ctx, tx, id)
	if err != nil {
		return 0, err
	}
	for _, table := range []string{"summary_messages", "summary_parents", "conversation_pins", "summary_expansions", "large_files"} {
		if _, err := r.insertMissing(ctx, tx, table, id); err != nil {
			return 0, err
		}
	}
	switch {
	case !merged:
		_, err = r.insertMissing(ctx, tx, "context_items", id)
	case messages > 0 || summaries > 0:
		err = mergeWindow(ctx, tx, id)
	}
	return messages, err
}

func (r *rehomer) upsertConversation(ctx context.Context, tx *sql.Tx, id string) error {
	if _, err := r.insertMissing(ctx, tx, "conversations", id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
UPDATE target.conversations AS t SET
  title = CASE WHEN t.title <> '' THEN t.title ELSE s.title END,
  created_at = MIN(t.created_at, s.created_at),
  updated_at = MAX(t.updated_at, s.updated_at)
FROM main.conversations AS s WHERE s.id = t.id AND t.id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: merge conversation: %w", err)
	}
	return nil
}

func (r *rehomer) copySummaries(ctx context.Context, tx *sql.Tx, id string) (int64, error) {
	// The index row is written first, while the target still lacks the summary.
	if _, err := tx.ExecContext(ctx, `
INSERT INTO target.summaries_fts (content, summary_id, conversation_id, depth)
SELECT s.content, s.id, s.conversation_id, s.depth FROM main.summaries s
WHERE s.conversation_id = ? AND NOT EXISTS (SELECT 1 FROM target.summaries t WHERE t.id = s.id)`, id); err != nil {
		return 0, fmt.Errorf("store: index relocated summaries: %w", err)
	}
	return r.insertMissing(ctx, tx, "summaries", id)
}

// insertMissing copies every column of the conversation's rows in table that
// the target does not have. An existing target row wins.
func (r *rehomer) insertMissing(ctx context.Context, tx *sql.Tx, table, id string) (int64, error) {
	columns := r.columns[table]
	result, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO target."+table+" ("+columns+") SELECT "+columns+
		" FROM main."+table+" WHERE "+rehomeTables[table].owner(rehomeSource), id)
	if err != nil {
		return 0, fmt.Errorf("store: copy %s: %w", table, err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: count copied %s: %w", table, err)
	}
	return count, nil
}

// removeSource deletes verified conversations. Verification is repeated under
// the write lock, because a live session can append to the source after the copy.
func (r *rehomer) removeSource(ctx context.Context, ids []string, result *RehomeResult) (err error) {
	tx, err := r.conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin source removal: %w", err)
	}
	defer rollbackOnErr(tx, &err)
	complete := make([]string, 0, len(ids))
	changed := 0
	for _, id := range ids {
		vErr := r.verify(ctx, tx, id)
		if errors.Is(vErr, errRehomeUnverified) {
			changed++
			continue
		}
		if vErr != nil {
			return vErr
		}
		complete = append(complete, id)
	}
	paths, err := deleteSourceRows(ctx, tx, complete)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("store: commit source removal: %w", err)
	}
	result.Removed += len(complete)
	result.ChangedInPlay += changed
	if r.srcFiles == r.filesDir {
		return nil // both databases share the directory, so the files are in use
	}
	return removeOffloadedFiles(r.srcFiles, paths)
}

func deleteSourceRows(ctx context.Context, tx *sql.Tx, ids []string) ([]string, error) {
	var paths []string
	for _, id := range ids {
		found, err := selectOffloadPaths(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		paths = append(paths, found...)
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, fmt.Errorf("store: encode conversation IDs: %w", err)
	}
	// One statement per table: each full-text delete scans the whole index.
	for _, statement := range []string{
		"DELETE FROM main.messages_fts WHERE conversation_id IN (SELECT value FROM json_each(?))",
		"DELETE FROM main.summaries_fts WHERE conversation_id IN (SELECT value FROM json_each(?))",
		"DELETE FROM main.conversations WHERE id IN (SELECT value FROM json_each(?))",
	} {
		if _, err := tx.ExecContext(ctx, statement, string(encoded)); err != nil {
			return nil, fmt.Errorf("store: remove relocated conversations: %w", err)
		}
	}
	return paths, nil
}

// LegacyDatabasePath returns the file that releases before the DSN fix opened
// for path, or "" when it is the same file. Those releases passed the path to
// SQLite unescaped, so it ended at "#" or "?" and "%HH" was decoded.
func LegacyDatabasePath(path string) string {
	legacy := path
	if end := strings.IndexAny(legacy, "?#"); end >= 0 {
		legacy = legacy[:end]
	}
	if decoded, err := url.PathUnescape(legacy); err == nil {
		legacy = decoded
	}
	if legacy == path || legacy == "" {
		return ""
	}
	return legacy
}

// IsDatabaseFile reports whether path is a regular file with a SQLite header.
func IsDatabaseFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	const magic = "SQLite format 3\x00"
	header := make([]byte, len(magic))
	n, err := file.Read(header)
	return err == nil && string(header[:n]) == magic
}

func exists(ctx context.Context, tx *sql.Tx, query string, args ...any) (bool, error) {
	var found bool
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&found); err != nil {
		return false, fmt.Errorf("store: probe relocation row: %w", err)
	}
	return found, nil
}

// orderedMessage is the part of a message that decides its merged position.
type orderedMessage struct {
	id      string
	created time.Time
}
