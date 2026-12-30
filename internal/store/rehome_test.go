package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

var rehomeStart = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// rehomeFixture is a database whose clock the test controls.
type rehomeFixture struct {
	*SQLite

	db   *DB
	path string
	now  time.Time
}

func (f *rehomeFixture) Now() time.Time { return f.now }

func newRehomeFixture(t *testing.T) *rehomeFixture {
	t.Helper()
	fixture := &rehomeFixture{path: filepath.Join(t.TempDir(), ".acm", "acm.db"), now: rehomeStart}
	db, err := Open(t.Context(), fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.MigrateUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	fixture.db, fixture.SQLite = db, NewSQLite(db, fixture)
	return fixture
}

func (f *rehomeFixture) conversation(t *testing.T, session string) string {
	t.Helper()
	conversation, err := f.EnsureConversation(t.Context(), core.ConversationInput{Agent: core.AgentClaude, SessionID: session, Title: session})
	if err != nil {
		t.Fatal(err)
	}
	return conversation.ID
}

// add appends a message captured minute minutes after the fixture start.
func (f *rehomeFixture) add(t *testing.T, conversation, external string, minute int) string {
	t.Helper()
	f.now = rehomeStart.Add(time.Duration(minute) * time.Minute)
	message, _, err := f.AppendMessage(t.Context(), core.MessageInput{
		ConversationID: conversation, Role: core.RoleUser, Content: "text " + external,
		ExternalID: external, Raw: fmt.Sprintf(`{"id":%q}`, external), TokenCount: 2, TurnID: external,
	})
	if err != nil {
		t.Fatal(err)
	}
	return message.ID
}

func (f *rehomeFixture) leaf(t *testing.T, conversation string, messages ...string) string {
	t.Helper()
	summary, err := f.CreateLeafSummary(t.Context(), core.LeafSummaryInput{
		ConversationID: conversation, Content: "summary of " + strings.Join(messages, " "), TokenCount: 1,
		SourceMessageIDs: messages, EarliestSeq: 1, LatestSeq: int64(len(messages)), DescendantMessageCount: len(messages),
	})
	if err != nil {
		t.Fatal(err)
	}
	return summary.ID
}

func (f *rehomeFixture) window(t *testing.T, conversation string, items ...core.ContextItem) {
	t.Helper()
	if err := f.ReplaceContextItems(t.Context(), conversation, items); err != nil {
		t.Fatal(err)
	}
}

func (f *rehomeFixture) externalIDs(t *testing.T, conversation string) []string {
	t.Helper()
	messages, err := f.ListMessages(t.Context(), conversation, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(messages))
	for index, message := range messages {
		if message.Seq != int64(index+1) {
			t.Fatalf("message %s has seq %d at position %d", message.ExternalID, message.Seq, index+1)
		}
		ids = append(ids, message.ExternalID)
	}
	return ids
}

func (f *rehomeFixture) windowRefs(t *testing.T, conversation string) []string {
	t.Helper()
	items, err := f.ListContextItems(t.Context(), conversation)
	if err != nil {
		t.Fatal(err)
	}
	refs := make([]string, 0, len(items))
	for _, item := range items {
		refs = append(refs, item.RefID)
	}
	return refs
}

// dump renders every row of one conversation, so two databases can be compared
// without naming columns that later migrations add.
func (f *rehomeFixture) dump(t *testing.T, conversation string) map[string][]string {
	t.Helper()
	dump := make(map[string][]string)
	for table, rule := range rehomeTables {
		columns, err := storedColumns(t.Context(), f.db.SQL(), rehomeSource, table)
		if err != nil {
			t.Fatal(err)
		}
		columns = slices.DeleteFunc(columns, func(name string) bool { return slices.Contains(rule.exempt, name) })
		rows, err := queryStrings(t.Context(), f.db.SQL(), "SELECT json_array("+strings.Join(columns, ",")+") FROM "+table+
			" WHERE "+rule.where+" ORDER BY 1", conversation)
		if err != nil {
			t.Fatal(err)
		}
		dump[table] = rows
	}
	return dump
}

func (f *rehomeFixture) assertHealthy(t *testing.T) {
	t.Helper()
	health, err := CheckHealth(t.Context(), f.db)
	if err != nil || !health.OK() {
		t.Fatalf("health = %+v, %v", health, err)
	}
	broken, err := queryStrings(t.Context(), f.db.SQL(), "SELECT \"table\" FROM pragma_foreign_key_check")
	if err != nil || len(broken) > 0 {
		t.Fatalf("foreign keys broken in %v, %v", broken, err)
	}
}

func (f *rehomeFixture) count(t *testing.T) int64 {
	t.Helper()
	count, err := CountConversations(t.Context(), f.db)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func rehome(t *testing.T, source, target *rehomeFixture, keep bool, ids ...string) RehomeResult {
	t.Helper()
	result, err := Rehome(t.Context(), source.path, target.path, RehomeOptions{ConversationIDs: ids, KeepSource: keep})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// fullConversation uses every table that a conversation can own.
func fullConversation(t *testing.T, f *rehomeFixture, session string) string {
	t.Helper()
	id := f.conversation(t, session)
	first, second, third := f.add(t, id, session+"-1", 1), f.add(t, id, session+"-2", 2), f.add(t, id, session+"-3", 3)
	left, right := f.leaf(t, id, first), f.leaf(t, id, second)
	parent, err := f.CreateCondensedSummary(t.Context(), core.CondensedSummaryInput{
		ConversationID: id, Depth: 1, Content: "condensed " + session, ChildSummaryIDs: []string{left, right}, EarliestSeq: 1, LatestSeq: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.window(t, id, core.ContextItem{Type: core.ContextSummary, RefID: parent.ID}, core.ContextItem{Type: core.ContextMessage, RefID: third})
	path := filepath.Join(filepath.Dir(f.path), "files", id, first+".txt")
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("text "+session+"-1"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, fileErr := f.CreateLargeFile(t.Context(), core.LargeFile{ConversationID: id, MessageID: first, StorageURI: path, ByteSize: 9})
	_, aliasErr := f.db.SQL().ExecContext(t.Context(), "INSERT INTO message_aliases (conversation_id, identity_hash, message_id) VALUES (?, ?, ?)", id, "alias-"+session, first)
	_, cursorErr := f.db.SQL().ExecContext(t.Context(), "INSERT INTO transcript_cursors (conversation_id, path, byte_offset, fingerprint, updated_at) VALUES (?, ?, 1, 'f', '')", id, "/t/"+session+".jsonl")
	if err := errors.Join(fileErr, aliasErr, cursorErr, f.SetConversationPin(t.Context(), id, true), f.MarkSummaryExpanded(t.Context(), parent.ID),
		f.CompleteHostCompaction(t.Context(), id, "auto", "host summary "+session)); err != nil {
		t.Fatal(err)
	}
	if claimed, err := f.ClaimRecovery(t.Context(), core.RecoveryClaim{ConversationID: id, Event: "SessionStart", ItemIDs: []string{third}}); err != nil || !claimed {
		t.Fatalf("claim = %t, %v", claimed, err)
	}
	return id
}

func TestRehomeMovesCompleteConversations(t *testing.T) {
	source, target := newRehomeFixture(t), newRehomeFixture(t)
	moved, stays := fullConversation(t, source, "moved"), fullConversation(t, source, "stays")
	want, untouched := source.dump(t, moved), source.dump(t, stays)
	for table, rows := range want {
		if len(rows) == 0 {
			t.Fatalf("fixture has no %s rows", table)
		}
	}

	if got := rehome(t, source, target, true, moved); got.Copied != 1 || got.Messages != 3 || got.Files != 1 || got.Removed != 0 {
		t.Fatalf("keep-source result = %+v", got)
	}
	if source.count(t) != 2 {
		t.Fatal("--keep-source removed rows")
	}
	// The second run is what follows an interruption between copy and removal.
	if got := rehome(t, source, target, false, moved); got.Merged != 1 || got.Messages != 0 || got.Removed != 1 {
		t.Fatalf("second result = %+v", got)
	}
	if got := target.dump(t, moved); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("target rows differ\n got %v\nwant %v", got, want)
	}
	if got := source.dump(t, stays); fmt.Sprint(got) != fmt.Sprint(untouched) {
		t.Fatal("unrelated conversation changed")
	}
	if source.count(t) != 1 {
		t.Fatal("moved conversation is still in the source")
	}
	source.assertHealthy(t)
	target.assertHealthy(t)
	assertMovedFile(t, source, target, moved)

	hits, err := target.SearchMessages(t.Context(), core.SearchQuery{Text: "moved", Limit: 10})
	if err != nil || len(hits) != 3 {
		t.Fatalf("search in target found %d messages, %v", len(hits), err)
	}
}

func assertMovedFile(t *testing.T, source, target *rehomeFixture, id string) {
	t.Helper()
	uris, err := queryStrings(t.Context(), target.db.SQL(), "SELECT storage_uri FROM large_files WHERE conversation_id = ?", id)
	if err != nil || len(uris) != 1 {
		t.Fatalf("target files = %v, %v", uris, err)
	}
	if relative, rErr := filepath.Rel(filepath.Dir(target.path), uris[0]); rErr != nil || !filepath.IsLocal(relative) {
		t.Fatalf("storage_uri %s is outside the target", uris[0])
	}
	if content, rErr := os.ReadFile(uris[0]); rErr != nil || string(content) != "text moved-1" {
		t.Fatalf("moved file = %q, %v", content, rErr)
	}
	assertOwnerOnly(t, uris[0])
	if _, sErr := os.Stat(filepath.Join(filepath.Dir(source.path), "files", id)); !os.IsNotExist(sErr) {
		t.Fatalf("source file directory remains: %v", sErr)
	}
}

func TestRehomeRebuildsAMissingOffloadFromItsMessage(t *testing.T) {
	source, target := newRehomeFixture(t), newRehomeFixture(t)
	id := fullConversation(t, source, "moved")
	if err := os.RemoveAll(filepath.Join(filepath.Dir(source.path), "files")); err != nil {
		t.Fatal(err)
	}
	if got := rehome(t, source, target, false, id); got.Removed != 1 {
		t.Fatalf("result = %+v", got)
	}
	assertMovedFile(t, source, target, id)
}

func TestRehomeMergesASessionHeldByBothDatabases(t *testing.T) {
	source, target := newRehomeFixture(t), newRehomeFixture(t)
	id := target.conversation(t, "s")
	target.conversation(t, "other")
	source.conversation(t, "s")
	one, four := target.add(t, id, "m1", 1), target.add(t, id, "m4", 4)
	two, three := source.add(t, id, "m2", 2), source.add(t, id, "m3", 3)
	source.add(t, id, "m4", 4) // captured by both
	last := source.add(t, id, "m5", 5)
	covering := source.leaf(t, id, two, three)
	narrow := target.leaf(t, id, one)
	target.window(t, id, core.ContextItem{Type: core.ContextSummary, RefID: narrow}, core.ContextItem{Type: core.ContextMessage, RefID: four})
	source.window(t, id, core.ContextItem{Type: core.ContextSummary, RefID: covering})

	got := rehome(t, source, target, false, id)
	if got.Merged != 1 || got.Messages != 3 || got.Removed != 1 {
		t.Fatalf("result = %+v", got)
	}
	if order := target.externalIDs(t, id); !slices.Equal(order, []string{"m1", "m2", "m3", "m4", "m5"}) {
		t.Fatalf("merged order = %v", order)
	}
	if refs := target.windowRefs(t, id); !slices.Equal(refs, []string{narrow, covering, four, last}) {
		t.Fatalf("merged window = %v", refs)
	}
	summary, err := target.GetSummary(t.Context(), covering)
	if err != nil || summary.EarliestSeq != 2 || summary.LatestSeq != 3 {
		t.Fatalf("summary span = %d-%d, %v", summary.EarliestSeq, summary.LatestSeq, err)
	}
	target.assertHealthy(t)
}

func TestRehomeKeepsBothCopiesOfAConflict(t *testing.T) {
	source, target := newRehomeFixture(t), newRehomeFixture(t)
	id, clean := source.conversation(t, "s"), source.conversation(t, "clean")
	target.conversation(t, "s")
	source.add(t, id, "m1", 1)
	source.add(t, id, "m2", 2)
	source.add(t, clean, "c1", 1)
	target.add(t, id, "m1", 1)
	if _, err := target.db.SQL().ExecContext(t.Context(), "UPDATE messages SET content = 'other'"); err != nil {
		t.Fatal(err)
	}
	before := target.dump(t, id)
	if got := rehome(t, source, target, false, id, clean); got.Conflicts != 1 || got.Copied != 1 || got.Removed != 1 {
		t.Fatalf("result = %+v", got)
	}
	if fmt.Sprint(target.dump(t, id)) != fmt.Sprint(before) || len(source.externalIDs(t, id)) != 2 {
		t.Fatal("a conflicting conversation was changed")
	}
}

func TestRehomeLeavesAConversationThatChangedAfterTheCopy(t *testing.T) {
	source, target := newRehomeFixture(t), newRehomeFixture(t)
	id := source.conversation(t, "s")
	source.add(t, id, "m1", 1)
	rehome(t, source, target, true, id)

	conn, err := source.db.SQL().Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	mover := &rehomer{conn: conn}
	if err := mover.attach(t.Context(), target.path); err != nil {
		t.Fatal(err)
	}
	// A live hook appends between the copy and the removal.
	if _, err := conn.ExecContext(t.Context(), `INSERT INTO messages (id, conversation_id, seq, role, content, identity_hash, created_at)
VALUES ('msg_late', ?, 2, 'user', 'late', 'late', '2026-01-02T03:04:05Z')`, id); err != nil {
		t.Fatal(err)
	}
	var result RehomeResult
	if err := mover.removeSource(t.Context(), []string{id}, &result); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if result.Removed != 0 || result.ChangedInPlay != 1 || source.count(t) != 1 {
		t.Fatalf("result = %+v", result)
	}
}

func TestRehomeRefusesASchemaItDoesNotKnow(t *testing.T) {
	for name, change := range map[string]string{
		"extra column": "ALTER TABLE messages ADD COLUMN later TEXT",
		"extra table":  "CREATE TABLE message_labels (message_id TEXT)",
	} {
		t.Run(name, func(t *testing.T) {
			source, target := newRehomeFixture(t), newRehomeFixture(t)
			id := source.conversation(t, "s")
			if _, err := source.db.SQL().ExecContext(t.Context(), change); err != nil {
				t.Fatal(err)
			}
			if _, err := Rehome(t.Context(), source.path, target.path, RehomeOptions{ConversationIDs: []string{id}}); err == nil {
				t.Fatal("unknown schema was accepted")
			}
			if source.count(t) != 1 || target.count(t) != 0 {
				t.Fatal("a refused relocation changed a database")
			}
		})
	}
}

func TestRehomeCopiesColumnsAddedToBothDatabases(t *testing.T) {
	source, target := newRehomeFixture(t), newRehomeFixture(t)
	id := source.conversation(t, "s")
	source.add(t, id, "m1", 1)
	for _, fixture := range []*rehomeFixture{source, target} {
		if _, err := fixture.db.SQL().ExecContext(t.Context(), "ALTER TABLE messages ADD COLUMN later TEXT NOT NULL DEFAULT 'unset'"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := source.db.SQL().ExecContext(t.Context(), "UPDATE messages SET later = 'kept'"); err != nil {
		t.Fatal(err)
	}
	rehome(t, source, target, false, id)
	values, err := queryStrings(t.Context(), target.db.SQL(), "SELECT later FROM messages")
	if err != nil || !slices.Equal(values, []string{"kept"}) {
		t.Fatalf("new column = %v, %v", values, err)
	}
}

func TestRehomeStopsOnCancellation(t *testing.T) {
	source, target := newRehomeFixture(t), newRehomeFixture(t)
	id := source.conversation(t, "s")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Rehome(ctx, source.path, target.path, RehomeOptions{ConversationIDs: []string{id}}); err == nil {
		t.Fatal("cancelled relocation succeeded")
	}
	if source.count(t) != 1 {
		t.Fatal("cancelled relocation removed the source")
	}
}

func TestListRehomeConversationsReadsRecordedDirectories(t *testing.T) {
	fixture := newRehomeFixture(t)
	id, silent := fixture.conversation(t, "s"), fixture.conversation(t, "silent")
	for index, raw := range []string{
		`{"cwd":"/b","transcript_path":"/t"}`, `{"cwd":"/a","workspacePaths":["/w"]}`, `{"cwd":"/b","n":2}`, `{"cwd":""}`, `not json`, ``,
	} {
		if _, _, err := fixture.AppendMessage(t.Context(), core.MessageInput{ConversationID: id, Role: core.RoleUser, Content: "x", ExternalID: strconv.Itoa(index), Raw: raw}); err != nil {
			t.Fatal(err)
		}
	}
	db, err := OpenReadOnly(t.Context(), fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	got, err := ListRehomeConversations(t.Context(), db)
	if err != nil || len(got) != 2 {
		t.Fatalf("conversations = %+v, %v", got, err)
	}
	for _, conversation := range got {
		want := []WorkDirCount{{Dir: "/b", Messages: 2}, {Dir: "/w", Messages: 1}}
		if conversation.ID == silent {
			want = nil
		}
		if !slices.Equal(conversation.WorkDirs, want) {
			t.Fatalf("directories = %v, want %v", conversation.WorkDirs, want)
		}
	}
	first, err := FirstWorkDirs(t.Context(), db, 10)
	if err != nil || !slices.Equal(first, []string{"/b"}) {
		t.Fatalf("first directories = %v, %v", first, err)
	}
}

func TestRehomeDeletesEveryRelocatedTable(t *testing.T) {
	// Triggers on message_docs clear the message indexes.
	if want := len(rehomeTables) + len([]string{"summaries_fts", messageDocs}); len(rehomeDeleteOrder) != want {
		t.Fatalf("delete order names %d tables, want %d", len(rehomeDeleteOrder), want)
	}
	for table := range rehomeTables {
		if !slices.Contains(rehomeDeleteOrder, table) {
			t.Errorf("delete order lacks %s", table)
		}
	}
}

func TestLegacyDatabasePath(t *testing.T) {
	for path, want := range map[string]string{
		"/p/app/.acm/acm.db": "", "/p/c#app/.acm/acm.db": "/p/c", "/p/a?b/.acm/acm.db": "/p/a",
		"/p/a%20b/.acm/acm.db": "/p/a b/.acm/acm.db", "/p/100%/.acm/acm.db": "",
	} {
		if got := LegacyDatabasePath(path); got != want {
			t.Errorf("LegacyDatabasePath(%q) = %q, want %q", path, got, want)
		}
	}
}

var _ core.Clock = (*rehomeFixture)(nil)
