package store

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestFileURI(t *testing.T) {
	for _, test := range []struct {
		path    string
		windows bool
		want    string
	}{
		{"/a/b.db", false, "file:///a/b.db"},
		{"/a #?%20/é.db", false, "file:///a%20%23%3F%2520/%C3%A9.db"},
		{`/a\b.db`, false, "file:///a%5Cb.db"},
		{"rel/b.db", false, "file:rel/b.db"},
		{`C:\Users\a #1\b.db`, true, "file:///C:/Users/a%20%231/b.db"},
		{`\\server\share\b.db`, true, "file:////server/share/b.db"},
	} {
		if got := fileURI(test.path, test.windows); got != test.want {
			t.Errorf("fileURI(%q, %t) = %q, want %q", test.path, test.windows, got, test.want)
		}
	}
}

func TestOpenUsesTheSecuredFileForSpecialPaths(t *testing.T) {
	names := []string{"c# app", "100%", "a%20b", "a%23b", "with space", "naïve-日本", "a&_pragma=foreign_keys(0)", "semi;colon+plus"}
	if runtime.GOOS != "windows" {
		names = append(names, "why?mode=memory", `back\slash`)
	}
	root := t.TempDir()
	for _, name := range names {
		path := filepath.Join(root, name, ".acm", "acm.db")
		db, err := Open(t.Context(), path)
		if err != nil {
			t.Fatalf("open %q: %v", name, err)
		}
		assertOpenedFile(t, db, path)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(names) {
		t.Fatalf("found %d entries for %d projects: %v", len(entries), len(names), entries)
	}
}

func assertOpenedFile(t *testing.T, db *DB, path string) {
	t.Helper()
	var opened string
	var foreignKeys int
	if err := db.SQL().QueryRowContext(t.Context(), "SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&opened); err != nil {
		t.Fatal(err)
	}
	if err := db.SQL().QueryRowContext(t.Context(), "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.Stat(opened)
	if err != nil || !os.SameFile(want, got) {
		t.Fatalf("SQLite opened %q, secured %q (%v)", opened, path, err)
	}
	if foreignKeys != 1 {
		t.Fatalf("path %q changed connection options", path)
	}
	assertFileMode(t, path, 0o600)
}
