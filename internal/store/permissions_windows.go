package store

import (
	"fmt"
	"os"
)

// secureDatabaseFile only creates the file. Windows has no owner-only mode:
// os.Chmod changes nothing there but the read-only attribute. Access is decided
// by the ACL that the file inherits from its directory.
func secureDatabaseFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("store: create database file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("store: close database file: %w", err)
	}
	return nil
}

// secureSQLiteFiles does nothing. A chmod would add no protection, and it can
// fail with a sharing violation because SQLite has the files open.
func secureSQLiteFiles(string) error { return nil }
