package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// verify proves that the target holds everything the source has for one
// conversation: every row by key, every message by its captured columns, and
// every offloaded file by content hash.
func (r *rehomer) verify(ctx context.Context, tx *sql.Tx, id string) error {
	for table, rule := range rehomeTables {
		if table == "context_items" {
			continue // the merged window is derived; its messages are checked here
		}
		columns := rule.keys
		if table == "messages" {
			columns = slices.Concat(rule.keys, messageEvidence)
		}
		missing, err := exists(ctx, tx, "SELECT EXISTS (SELECT 1 FROM main."+table+" s WHERE "+rule.where+
			" AND NOT EXISTS (SELECT 1 FROM target."+table+" t WHERE "+equalColumns(columns)+"))", id)
		if err != nil {
			return err
		}
		if missing {
			return fmt.Errorf("%w: %s rows of %s are missing or different", errRehomeUnverified, table, id)
		}
	}
	conflict, err := rawConflict(ctx, tx, id)
	if err != nil {
		return err
	}
	if conflict {
		return fmt.Errorf("%w: payloads of %s are different", errRehomeUnverified, id)
	}
	return verifyFiles(ctx, tx, id)
}

type offloadedFile struct {
	id, uri, content string
	hasContent       bool
}

func listOffloads(ctx context.Context, tx *sql.Tx, id string) ([]offloadedFile, error) {
	rows, err := tx.QueryContext(ctx, `SELECT f.id, f.storage_uri, m.content
FROM main.large_files f LEFT JOIN main.messages m ON m.id = f.message_id WHERE f.conversation_id = ?`, id)
	if err != nil {
		return nil, fmt.Errorf("store: list offloaded files: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var files []offloadedFile
	for rows.Next() {
		var file offloadedFile
		var content sql.NullString
		if err := rows.Scan(&file.id, &file.uri, &content); err != nil {
			return nil, fmt.Errorf("store: scan offloaded file: %w", err)
		}
		file.content, file.hasContent = content.String, content.Valid
		files = append(files, file)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate offloaded files: %w", err)
	}
	return files, nil
}

// copyFiles places every offloaded file of the conversation in the target's
// files directory and points the target row at it. A file that is gone from
// disk is rebuilt from its message, which still holds the full content.
func (r *rehomer) copyFiles(ctx context.Context, tx *sql.Tx, id string) (int, error) {
	files, err := listOffloads(ctx, tx, id)
	if err != nil {
		return 0, err
	}
	for _, file := range files {
		// Base keeps a stored value from naming a place outside the directory.
		destination := filepath.Join(r.filesDir, filepath.Base(id), filepath.Base(file.uri))
		if err := placeOffload(file, destination); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE target.large_files SET storage_uri = ? WHERE id = ?", destination, file.id); err != nil {
			return 0, fmt.Errorf("store: update offload location: %w", err)
		}
	}
	return len(files), nil
}

func placeOffload(file offloadedFile, destination string) error {
	if err := os.MkdirAll(filepath.Dir(destination), 0o750); err != nil {
		return fmt.Errorf("store: create offload directory: %w", err)
	}
	source, err := os.Open(file.uri)
	if errors.Is(err, os.ErrNotExist) {
		if !file.hasContent {
			return fmt.Errorf("%w: offloaded file %s is missing and has no source message", errRehomeUnverified, file.id)
		}
		return writeAtomically(destination, strings.NewReader(file.content))
	}
	if err != nil {
		return fmt.Errorf("store: open offloaded file: %w", err)
	}
	defer func() { _ = source.Close() }()
	return writeAtomically(destination, source)
}

// writeAtomically replaces path only after the new content is on disk.
func writeAtomically(path string, content io.Reader) (err error) {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".rehome-*")
	if err != nil {
		return fmt.Errorf("store: create offload copy: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(temporary.Name()))
		}
	}()
	_, copyErr := io.Copy(temporary, content)
	if err = errors.Join(copyErr, temporary.Sync(), temporary.Close()); err != nil {
		return fmt.Errorf("store: write offload copy: %w", err)
	}
	if err = os.Rename(temporary.Name(), path); err != nil {
		return fmt.Errorf("store: publish offload copy: %w", err)
	}
	return nil
}

func verifyFiles(ctx context.Context, tx *sql.Tx, id string) error {
	files, err := listOffloads(ctx, tx, id)
	if err != nil {
		return err
	}
	for _, file := range files {
		var moved string
		if err := tx.QueryRowContext(ctx, "SELECT storage_uri FROM target.large_files WHERE id = ?", file.id).Scan(&moved); err != nil {
			return fmt.Errorf("store: read offload location: %w", err)
		}
		want, err := offloadHash(file)
		if err != nil {
			return err
		}
		got, err := fileHash(moved)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if got != want {
			return fmt.Errorf("%w: offloaded file %s differs", errRehomeUnverified, file.id)
		}
	}
	return nil
}

func offloadHash(file offloadedFile) (string, error) {
	hash, err := fileHash(file.uri)
	if errors.Is(err, os.ErrNotExist) && file.hasContent {
		sum := sha256.Sum256([]byte(file.content))
		return hex.EncodeToString(sum[:]), nil
	}
	return hash, err
}

func fileHash(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("store: open offloaded file: %w", err)
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", fmt.Errorf("store: hash offloaded file: %w", err)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// removeOffloadedFiles deletes relocated files that are inside the source's own
// files directory, then each conversation directory that became empty.
func removeOffloadedFiles(root string, paths []string) error {
	for _, path := range paths {
		relative, err := filepath.Rel(root, path)
		if err != nil || !filepath.IsLocal(relative) {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("store: remove relocated file: %w", err)
		}
		if entries, err := os.ReadDir(filepath.Dir(path)); err == nil && len(entries) == 0 {
			if err := os.Remove(filepath.Dir(path)); err != nil {
				return fmt.Errorf("store: remove empty offload directory: %w", err)
			}
		}
	}
	return nil
}
