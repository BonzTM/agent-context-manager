// Package store is the SQLite-backed persistence layer for acm. It owns opening
// the per-project database with deliberate pool limits and PRAGMAs, applying
// the embedded goose migrations, and the typed queries that back the lossless
// store and summary DAG.
//
// SQLite is single-writer: the pool is capped at one connection so reads and
// writes serialize within a process, per golang/services/database.md ("set all
// four pool limits; SQLite is single-writer"). Because multiple acm processes
// can write the same database concurrently (agent hooks fire in parallel),
// every transaction starts as BEGIN IMMEDIATE (_txlock=immediate): the write
// lock is taken up front, where the busy timeout applies, instead of on a
// deferred read->write upgrade, which fails immediately with
// SQLITE_BUSY_SNAPSHOT and would lose the write. WAL + the busy timeout keep
// concurrent processes responsive.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	// modernc.org/sqlite registers the pure-Go "sqlite" driver, so acm builds
	// with CGO_ENABLED=0 and ships a static binary (no libsqlite3, no cgo).
	"modernc.org/sqlite"
)

// maxConns caps the pool at a single connection. SQLite allows one writer at a
// time; serializing through one connection trades read concurrency (irrelevant
// for a local single-user tool) for the elimination of lock contention.
const maxConns = 1

// pingTimeout bounds the connectivity check so Open fails fast rather than
// hanging on a wedged filesystem.
const pingTimeout = 5 * time.Second

// busyRetryDelay spaces connection attempts while another process holds the lock.
const busyRetryDelay = 10 * time.Millisecond

// DB is an open handle to an acm SQLite database. It wraps the *sql.DB pool and
// is safe for concurrent use by the standard library's connection pool.
type DB struct {
	sql  *sql.DB
	path string
}

// Open opens (creating the parent directory and file as needed) the SQLite
// database at path, applies the four pool limits and connection PRAGMAs, and
// verifies connectivity with a bounded ping. The special path ":memory:" opens
// a shared-cache in-memory database for tests.
func Open(ctx context.Context, path string) (*DB, error) {
	if path == "" {
		return nil, errors.New("store: empty database path")
	}
	if path != ":memory:" {
		if err := prepareDatabaseFile(path); err != nil {
			return nil, err
		}
	}

	sqldb, err := sql.Open("sqlite", dsnFor(path))
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite: %w", err)
	}

	// All four pool limits are set explicitly (never the database/sql defaults).
	// With a single connection the lifetimes only need to prevent needless churn
	// of a local file handle, so they are disabled (0 == no expiry) deliberately.
	sqldb.SetMaxOpenConns(maxConns)
	sqldb.SetMaxIdleConns(maxConns)
	sqldb.SetConnMaxLifetime(0)
	sqldb.SetConnMaxIdleTime(0)

	pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := pingUntilFree(pingCtx, sqldb); err != nil {
		_ = sqldb.Close()
		return nil, fmt.Errorf("store: ping sqlite: %w", err)
	}
	if path != ":memory:" {
		if err := secureSQLiteFiles(path); err != nil {
			_ = sqldb.Close()
			return nil, err
		}
	}
	return &DB{sql: sqldb, path: path}, nil
}

// prepareDatabaseFile creates the state directory and an owner-only database file.
func prepareDatabaseFile(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("store: create db dir: %w", err)
	}
	if err := ensureSelfIgnore(dir); err != nil {
		return err
	}
	return secureDatabaseFile(path)
}

// pingUntilFree connects, retrying while the database is locked. SQLite does not
// apply the busy timeout to the switch to WAL mode, so parallel hooks that open a
// new database would otherwise fail at once and lose their capture.
func pingUntilFree(ctx context.Context, db *sql.DB) error {
	const sqliteBusy = 5
	for {
		err := db.PingContext(ctx)
		var sqliteErr *sqlite.Error
		if err == nil || !errors.As(err, &sqliteErr) || sqliteErr.Code()&0xff != sqliteBusy {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(busyRetryDelay):
		}
	}
}

// ensureSelfIgnore writes a `*`-only .gitignore into a freshly ensured .acm
// state directory so per-project databases never end up committed. Directories
// with any other name (an explicit --db elsewhere) are left alone, and an
// existing .gitignore is never touched.
func ensureSelfIgnore(dir string) error {
	if filepath.Base(dir) != ".acm" {
		return nil
	}
	ignorePath := filepath.Join(dir, ".gitignore")
	if _, err := os.Stat(ignorePath); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("store: stat %s: %w", ignorePath, err)
	}
	if err := os.WriteFile(ignorePath, []byte("*\n"), 0o600); err != nil {
		return fmt.Errorf("store: write %s: %w", ignorePath, err)
	}
	return nil
}

// dsnFor builds a modernc DSN that starts every transaction as BEGIN IMMEDIATE
// (so concurrent processes queue on the busy timeout instead of failing a
// deferred read->write upgrade) and turns on foreign keys, WAL journaling, a
// busy timeout, and NORMAL synchronous mode via the driver's _pragma params.
func dsnFor(path string) string {
	const pragmas = "_txlock=immediate" +
		"&_pragma=busy_timeout(5000)" +
		"&_pragma=journal_mode(WAL)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=synchronous(1)"
	if path == ":memory:" {
		// Shared cache keeps the in-memory DB alive across the single pooled
		// connection for the lifetime of the handle.
		return "file::memory:?cache=shared&" + pragmas
	}
	return fileURI(path, runtime.GOOS == "windows") + "?" + pragmas
}

// fileURI converts a filename to a SQLite URI filename. SQLite ends the name at
// "?" or "#" and decodes %HH, so an unescaped path can name another file. See
// https://www.sqlite.org/uri.html section 3.1 for the Windows drive rule.
func fileURI(path string, windows bool) string {
	if windows {
		path = strings.ReplaceAll(path, `\`, "/")
		if len(path) >= 3 && path[1] == ':' && path[2] == '/' {
			path = "/" + path
		}
	}
	prefix := "file:"
	if strings.HasPrefix(path, "/") {
		prefix = "file://"
	}
	return prefix + (&url.URL{Path: path}).EscapedPath()
}

// SQL returns the underlying pool for query execution by sibling files.
func (d *DB) SQL() *sql.DB { return d.sql }

// Path returns the database path Open was called with.
func (d *DB) Path() string { return d.path }

// Close releases the pool.
func (d *DB) Close() error {
	if err := d.sql.Close(); err != nil {
		return fmt.Errorf("store: close: %w", err)
	}
	return nil
}
