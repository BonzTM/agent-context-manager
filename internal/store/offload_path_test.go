package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

type offloadCase struct {
	name    string
	path    func(f *rehomeFixture, conversation, message string) string
	prepare func(t *testing.T, f *rehomeFixture, conversation, path string)
	kept    bool
}

func writeOffload(t *testing.T, path string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o750))
	must(t, os.WriteFile(path, []byte("text m"), 0o600))
}

func ownOffload(f *rehomeFixture, conversation, message string) string {
	return offloadPath(OffloadDir(f.path), conversation, message)
}

func under(parts ...string) func(*rehomeFixture, string, string) string {
	return func(f *rehomeFixture, _, _ string) string {
		return filepath.Join(append([]string{OffloadDir(f.path)}, parts...)...)
	}
}

// offloadCases records a path and places a file there. A kept file is the user's.
var offloadCases = []offloadCase{
	{name: "own file", path: ownOffload},
	{name: "file in files", path: under("notes.txt"), kept: true},
	{name: "deep file", path: under("other", "deep", "notes.txt"), kept: true},
	{name: "outside", path: under("..", "outside.txt"), kept: true},
	{name: "other name in own directory", kept: true, path: func(f *rehomeFixture, conversation, _ string) string {
		return filepath.Join(OffloadDir(f.path), conversation, "notes.txt")
	}},
	{name: "file of another message", kept: true, path: func(f *rehomeFixture, conversation, _ string) string {
		return ownOffload(f, conversation, core.DeriveMessageID(conversation, "other"))
	}},
	{name: "linked file", kept: true, path: ownOffload, prepare: func(t *testing.T, f *rehomeFixture, _, path string) {
		t.Helper()
		user := filepath.Join(filepath.Dir(f.path), "user.txt")
		must(t, os.Rename(path, user))
		linkOrSkip(t, user, path)
	}},
	{name: "linked directory", kept: true, path: ownOffload, prepare: func(t *testing.T, f *rehomeFixture, _, path string) {
		t.Helper()
		user := filepath.Join(filepath.Dir(f.path), "user")
		must(t, os.Rename(filepath.Dir(path), user))
		linkOrSkip(t, user, filepath.Dir(path))
	}},
}

func linkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

func (c offloadCase) seed(t *testing.T, f *rehomeFixture) (conversation, path string) {
	t.Helper()
	conversation = f.conversation(t, "s")
	message := f.add(t, conversation, "m", 0)
	path = c.path(f, conversation, message)
	writeOffload(t, path)
	if c.prepare != nil {
		c.prepare(t, f, conversation, path)
	}
	_, err := f.CreateLargeFile(t.Context(), core.LargeFile{ConversationID: conversation, MessageID: message, StorageURI: path})
	must(t, err)
	return conversation, path
}

func (c offloadCase) check(t *testing.T, path string, removed, kept int) {
	t.Helper()
	_, err := os.Stat(path)
	if c.kept && (err != nil || kept != 1 || removed != 0) {
		t.Fatalf("user file: %v, removed=%d kept=%d", err, removed, kept)
	}
	if !c.kept && (!os.IsNotExist(err) || kept != 0 || removed != 1) {
		t.Fatalf("own file: %v, removed=%d kept=%d", err, removed, kept)
	}
	if _, err := os.Stat(filepath.Dir(path)); !c.kept && !os.IsNotExist(err) {
		t.Fatalf("empty conversation directory remains: %v", err)
	}
}

func prune(t *testing.T, f *rehomeFixture, conversation, filesDir string) OffloadCleanup {
	t.Helper()
	result, err := f.DeleteConversations(t.Context(), []string{conversation}, PruneGuard{InactiveBefore: f.now.Add(time.Hour)})
	must(t, err)
	cleanup, err := RemoveOffloads(filesDir, result.Offloads)
	must(t, err)
	return cleanup
}

func TestPruneRemovesOnlyOwnOffloads(t *testing.T) {
	for _, test := range offloadCases {
		t.Run(test.name, func(t *testing.T) {
			f := newRehomeFixture(t)
			conversation, path := test.seed(t, f)
			cleanup := prune(t, f, conversation, OffloadDir(f.path))
			test.check(t, path, cleanup.Removed, cleanup.Kept)
		})
	}
}

func TestRehomeRemovesOnlyOwnOffloads(t *testing.T) {
	for _, test := range offloadCases {
		t.Run(test.name, func(t *testing.T) {
			source, target := newRehomeFixture(t), newRehomeFixture(t)
			conversation, path := test.seed(t, source)
			result := rehome(t, source, target, false, conversation)
			if result.Removed != 1 {
				t.Fatalf("result = %+v", result)
			}
			test.check(t, path, 1-result.FilesKept, result.FilesKept)
		})
	}
}

func TestOffloadsOfAMovedDatabaseAreRemoved(t *testing.T) {
	f := newRehomeFixture(t)
	conversation, path := offloadCases[0].seed(t, f)
	moved := filepath.Join(t.TempDir(), "files") // a database can live outside .acm
	must(t, os.Rename(OffloadDir(f.path), moved))
	writeOffload(t, filepath.Join(moved, conversation, "notes.txt"))
	if cleanup := prune(t, f, conversation, moved); cleanup != (OffloadCleanup{Removed: 1}) {
		t.Fatalf("cleanup = %+v", cleanup)
	}
	if _, err := os.Stat(filepath.Join(moved, conversation, filepath.Base(path))); !os.IsNotExist(err) {
		t.Fatalf("moved file remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(moved, conversation, "notes.txt")); err != nil {
		t.Fatalf("a directory with a user file was cleared: %v", err)
	}
}

func TestOffloadsThatAreGoneAreNotCounted(t *testing.T) {
	f := newRehomeFixture(t)
	conversation, path := offloadCases[0].seed(t, f)
	must(t, os.Remove(path))
	if cleanup := prune(t, f, conversation, OffloadDir(f.path)); cleanup != (OffloadCleanup{}) {
		t.Fatalf("cleanup = %+v", cleanup)
	}
}

func TestIsOffloadFileRequiresDerivedIDs(t *testing.T) {
	files := filepath.Join(t.TempDir(), "files")
	conversation := core.DeriveConversationID(core.AgentCodex, "s")
	message := core.DeriveMessageID(conversation, "m")
	path := offloadPath(files, conversation, message)
	writeOffload(t, path)
	writeOffload(t, filepath.Join(files, "conv_x", "msg_y.txt"))
	if !IsOffloadFile(files, conversation, message, path) {
		t.Fatal("own file was refused")
	}
	if IsOffloadFile(files, "conv_x", "msg_y", filepath.Join(files, "conv_x", "msg_y.txt")) ||
		IsOffloadFile(files, "..", message, path) || IsOffloadFile(files, conversation, "", path) {
		t.Fatal("a foreign ID was accepted")
	}
}
