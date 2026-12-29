package store

import (
	"context"
	"database/sql"
	"fmt"
	"runtime"
)

// WorkDirCount is a session directory recorded by a host and how many messages
// carry it.
type WorkDirCount struct {
	Dir      string
	Messages int64
	// Rollout is a Codex transcript path recorded with this directory, or "".
	Rollout string
}

// RehomeConversation describes a conversation without any of its text.
type RehomeConversation struct {
	ID       string
	Messages int64
	Bytes    int64
	WorkDirs []WorkDirCount // in order of first use
}

// recordedWorkDir reads the session directory from a message's raw host event.
// It mirrors agents.HookWorkDir: the workspace root comes before the cwd.
const recordedWorkDir = `CASE WHEN json_valid(m.raw) THEN COALESCE(
  NULLIF(json_extract(m.raw, '$.workspacePaths[0]'), ''), NULLIF(json_extract(m.raw, '$.cwd'), '')) END`

// OpenReadOnly opens an existing database without creating, migrating or
// securing anything, for previews and diagnostics.
func OpenReadOnly(ctx context.Context, path string) (*DB, error) {
	sqldb, err := sql.Open("sqlite", fileURI(path, runtime.GOOS == "windows")+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite read-only: %w", err)
	}
	sqldb.SetMaxOpenConns(maxConns)
	pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := sqldb.PingContext(pingCtx); err != nil {
		_ = sqldb.Close()
		return nil, fmt.Errorf("store: ping sqlite read-only: %w", err)
	}
	return &DB{sql: sqldb, path: path}, nil
}

// ListRehomeConversations returns every conversation with its size and recorded
// directories. A file without acm's schema has none.
func ListRehomeConversations(ctx context.Context, db *DB) ([]RehomeConversation, error) {
	ready, err := hasConversations(ctx, db)
	if err != nil || !ready {
		return nil, err
	}
	conversations, err := listConversationSizes(ctx, db)
	if err != nil {
		return nil, err
	}
	index := make(map[string]*RehomeConversation, len(conversations))
	for i := range conversations {
		index[conversations[i].ID] = &conversations[i]
	}
	return conversations, addWorkDirs(ctx, db, index)
}

func hasConversations(ctx context.Context, db *DB) (bool, error) {
	var ready bool
	err := db.sql.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'conversations')").Scan(&ready)
	if err != nil {
		return false, fmt.Errorf("store: inspect schema: %w", err)
	}
	return ready, nil
}

func listConversationSizes(ctx context.Context, db *DB) ([]RehomeConversation, error) {
	rows, err := db.sql.QueryContext(ctx, `
SELECT c.id, COUNT(m.id), COALESCE(SUM(octet_length(m.content) + octet_length(m.raw)), 0)
FROM conversations c LEFT JOIN messages m ON m.conversation_id = c.id
GROUP BY c.id ORDER BY c.created_at, c.id`)
	if err != nil {
		return nil, fmt.Errorf("store: list conversation sizes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var conversations []RehomeConversation
	for rows.Next() {
		var conversation RehomeConversation
		if err := rows.Scan(&conversation.ID, &conversation.Messages, &conversation.Bytes); err != nil {
			return nil, fmt.Errorf("store: scan conversation size: %w", err)
		}
		conversations = append(conversations, conversation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate conversation sizes: %w", err)
	}
	return conversations, nil
}

func addWorkDirs(ctx context.Context, db *DB, index map[string]*RehomeConversation) error {
	rows, err := db.sql.QueryContext(ctx, `
SELECT conversation_id, dir, COUNT(*), COALESCE(MAX(rollout), '') FROM (
  SELECT m.conversation_id, m.seq, `+recordedWorkDir+` AS dir,
    CASE WHEN c.agent = 'codex' AND json_valid(m.raw) THEN json_extract(m.raw, '$.transcript_path') END AS rollout
  FROM messages m JOIN conversations c ON c.id = m.conversation_id WHERE m.raw <> '')
WHERE dir IS NOT NULL GROUP BY conversation_id, dir ORDER BY conversation_id, MIN(seq)`)
	if err != nil {
		return fmt.Errorf("store: list session directories: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var dir WorkDirCount
		if err := rows.Scan(&id, &dir.Dir, &dir.Messages, &dir.Rollout); err != nil {
			return fmt.Errorf("store: scan session directory: %w", err)
		}
		if conversation := index[id]; conversation != nil {
			conversation.WorkDirs = append(conversation.WorkDirs, dir)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: iterate session directories: %w", err)
	}
	return nil
}

// FirstWorkDirs returns the first recorded directory of each of the most recent
// conversations. It is the cheap check that acm doctor uses.
func FirstWorkDirs(ctx context.Context, db *DB, limit int) ([]string, error) {
	return queryStrings(ctx, db.sql, `
SELECT dir FROM (
  SELECT (SELECT `+recordedWorkDir+` FROM messages m
    WHERE m.conversation_id = c.id AND m.raw <> '' AND `+recordedWorkDir+` IS NOT NULL
    ORDER BY m.seq LIMIT 1) AS dir
  FROM conversations c ORDER BY c.updated_at DESC LIMIT ?)
WHERE dir IS NOT NULL`, limit)
}

// CountConversations returns the number of conversations, or zero for a file
// without acm's schema.
func CountConversations(ctx context.Context, db *DB) (int64, error) {
	ready, err := hasConversations(ctx, db)
	if err != nil || !ready {
		return 0, err
	}
	var count int64
	if err := db.sql.QueryRowContext(ctx, "SELECT COUNT(*) FROM conversations").Scan(&count); err != nil {
		return 0, fmt.Errorf("store: count conversations: %w", err)
	}
	return count, nil
}
