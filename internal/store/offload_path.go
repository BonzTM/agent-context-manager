package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// offloadDir is the directory beside the database that holds offloaded files.
const offloadDir = "files"

// The shapes of the IDs that core derives.
var (
	conversationIDShape = regexp.MustCompile(`^conv_[0-9a-f]{24}$`)
	messageIDShape      = regexp.MustCompile(`^msg_[0-9a-f]{24}$`)
)

// OffloadCleanup counts what RemoveOffloads did. Kept are recorded paths that are
// not acm's own files, so acm must not delete them.
type OffloadCleanup struct {
	Removed int
	Kept    int
}

// OffloadDir returns the directory for offloaded files of a database.
func OffloadDir(databasePath string) string {
	return filepath.Join(filepath.Dir(databasePath), offloadDir)
}

// IsOffloadFile reports whether acm may delete path. It must be exactly
// <filesDir>/<conversation-id>/<message-id>.txt and a regular file. A symbolic
// link below filesDir fails, because it could lead to a file of the user.
func IsOffloadFile(filesDir, conversationID, messageID, path string) bool {
	if !namesOffload(filesDir, conversationID, messageID, path) {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	root, rootErr := filepath.EvalSymlinks(filesDir)
	resolved, pathErr := filepath.EvalSymlinks(path)
	return rootErr == nil && pathErr == nil && resolved == offloadPath(root, conversationID, messageID)
}

func namesOffload(filesDir, conversationID, messageID, path string) bool {
	return conversationIDShape.MatchString(conversationID) && messageIDShape.MatchString(messageID) &&
		filepath.IsAbs(path) && filepath.Clean(path) == offloadPath(filesDir, conversationID, messageID)
}

func offloadPath(filesDir, conversationID, messageID string) string {
	return filepath.Join(filesDir, conversationID, messageID+".txt")
}

// RemoveOffloads deletes the files of deleted conversations, and each
// conversation directory that this leaves empty. A file that is already gone
// counts as neither removed nor kept.
func RemoveOffloads(filesDir string, offloads []core.Offload) (OffloadCleanup, error) {
	var cleanup OffloadCleanup
	for _, offload := range offloads {
		path := currentOffloadPath(filesDir, offload)
		if !IsOffloadFile(filesDir, offload.ConversationID, offload.MessageID, path) {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				cleanup.Kept++
			}
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return cleanup, fmt.Errorf("store: remove offloaded file: %w", err)
		}
		cleanup.Removed++
		if err := removeEmptyDir(filepath.Dir(path)); err != nil {
			return cleanup, err
		}
	}
	return cleanup, nil
}

// currentOffloadPath finds the file of a database whose directory was moved or is
// now reached through another path. acm records absolute paths, so the recorded
// one then ends in files/<conversation-id>/<message-id>.txt below the old place.
func currentOffloadPath(filesDir string, offload core.Offload) string {
	recorded := filepath.Clean(offload.Path)
	oldFiles := filepath.Dir(filepath.Dir(recorded))
	if filepath.Base(oldFiles) == offloadDir && namesOffload(oldFiles, offload.ConversationID, offload.MessageID, recorded) {
		moved := offloadPath(filesDir, offload.ConversationID, offload.MessageID)
		if _, err := os.Lstat(moved); err == nil {
			return moved
		}
	}
	return recorded
}

func removeEmptyDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) || len(entries) > 0 {
		return nil
	}
	if err != nil {
		return fmt.Errorf("store: read offload directory: %w", err)
	}
	if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("store: remove empty offload directory: %w", err)
	}
	return nil
}

// sameDir reports whether two paths name one directory.
func sameDir(left, right string) bool {
	if left == right {
		return true
	}
	leftInfo, leftErr := os.Stat(left)
	rightInfo, rightErr := os.Stat(right)
	return leftErr == nil && rightErr == nil && os.SameFile(leftInfo, rightInfo)
}

func selectOffloads(ctx context.Context, tx *sql.Tx, conversationID string) ([]core.Offload, error) {
	rows, err := tx.QueryContext(ctx, "SELECT conversation_id, message_id, storage_uri FROM large_files WHERE conversation_id = ?", conversationID)
	if err != nil {
		return nil, fmt.Errorf("store: list deleted offloads: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var offloads []core.Offload
	for rows.Next() {
		var offload core.Offload
		if err := rows.Scan(&offload.ConversationID, &offload.MessageID, &offload.Path); err != nil {
			return nil, fmt.Errorf("store: scan deleted offload: %w", err)
		}
		offloads = append(offloads, offload)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate deleted offloads: %w", err)
	}
	return offloads, nil
}
