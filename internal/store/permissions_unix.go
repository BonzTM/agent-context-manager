//go:build !windows

package store

import (
	"errors"
	"fmt"
	"os"
)

// secureDatabaseFile creates the database owner-only before SQLite opens it,
// and repairs the mode of an existing one.
func secureDatabaseFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("store: create database file: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("store: secure database file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("store: close database file: %w", err)
	}
	return nil
}

func secureSQLiteFiles(path string) error {
	for _, candidate := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(candidate, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("store: secure %s: %w", candidate, err)
		}
	}
	return nil
}
