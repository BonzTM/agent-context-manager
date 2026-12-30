package store

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// report appends a message that acm captured capturedMinute minutes after the
// fixture start. A non-negative eventMinute is the host's own time for it.
func (f *rehomeFixture) report(t *testing.T, conversation, external string, role core.Role, capturedMinute, eventMinute int) string {
	t.Helper()
	f.now = rehomeStart.Add(time.Duration(capturedMinute) * time.Minute)
	in := core.MessageInput{ConversationID: conversation, Role: role, Content: "text " + external, ExternalID: external}
	if eventMinute >= 0 {
		in.EventAt = rehomeStart.Add(time.Duration(eventMinute) * time.Minute)
	}
	out, err := f.AppendBatch(t.Context(), core.BatchInput{ConversationID: conversation, Messages: []core.MessageInput{in}})
	if err != nil {
		t.Fatal(err)
	}
	return out[0].Message.ID
}

func sharedSession(t *testing.T) (source, target *rehomeFixture, id string) {
	t.Helper()
	source, target = newRehomeFixture(t), newRehomeFixture(t)
	id = target.conversation(t, "s")
	source.conversation(t, "s")
	return source, target, id
}

func (f *rehomeFixture) setTime(t *testing.T, message, eventAt string) {
	t.Helper()
	if _, err := f.db.SQL().ExecContext(t.Context(), "UPDATE message_meta SET event_at = ? WHERE message_id = ?", eventAt, message); err != nil {
		t.Fatal(err)
	}
}

func (f *rehomeFixture) boundaries(t *testing.T) []string {
	t.Helper()
	got, err := queryStrings(t.Context(), f.db.SQL(), "SELECT boundary_seq FROM host_compactions ORDER BY epoch")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func assertOrder(t *testing.T, f *rehomeFixture, id string, want ...string) {
	t.Helper()
	if got := f.externalIDs(t, id); !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestRehomeOrdersABackfilledSideByEventTime(t *testing.T) {
	for _, backfilledTarget := range []bool{false, true} {
		live, backfilled, id := sharedSession(t)
		for turn := range 4 { // prompts 1, 3 and 4 live; the rest an hour later
			name := strconv.Itoa(turn + 1)
			if turn == 1 {
				backfilled.report(t, id, "p"+name, core.RoleUser, 100, 10*turn)
			} else {
				live.report(t, id, "p"+name, core.RoleUser, 10*turn, -1)
			}
			backfilled.report(t, id, "a"+name, core.RoleAssistant, 100, 10*turn+5)
		}
		live.now = rehomeStart.Add(22 * time.Minute)
		must(t, live.OpenHostCompaction(t.Context(), id, "auto"))
		source, target := live, backfilled
		if !backfilledTarget {
			source, target = backfilled, live
		}
		rehome(t, source, target, false, id)
		assertOrder(t, target, id, "p1", "a1", "p2", "a2", "p3", "a3", "p4", "a4")
		if got := target.boundaries(t); !slices.Equal(got, []string{"5"}) {
			t.Fatalf("boundary = %v, want 5 (p3)", got)
		}
		target.assertHealthy(t)
	}
}

func TestRehomeComparesTimesAcrossFormats(t *testing.T) {
	source, target, id := sharedSession(t)
	one := target.report(t, id, "m1", core.RoleUser, 0, 0)
	three := target.report(t, id, "m3", core.RoleUser, 1, 1)
	two := source.report(t, id, "m2", core.RoleUser, 5, 5)
	four := source.report(t, id, "m4", core.RoleUser, 6, 6)
	target.setTime(t, one, "2026-01-02T03:04:05Z")
	source.setTime(t, two, "2026-01-02T05:04:05.1+02:00")
	target.setTime(t, three, "2026-01-02T03:04:05.12Z")
	source.setTime(t, four, "2026-01-02T03:04:05.120000001Z")
	rehome(t, source, target, false, id)
	assertOrder(t, target, id, "m1", "m2", "m3", "m4")
}

func TestRehomeKeepsEachSidesOwnOrder(t *testing.T) {
	source, target, id := sharedSession(t)
	// Equal times: the target's rows come first and nothing is reordered.
	for _, name := range []string{"t2", "t1"} {
		target.report(t, id, name, core.RoleUser, 0, 0)
	}
	for _, name := range []string{"s2", "s1"} {
		source.report(t, id, name, core.RoleUser, 0, 0)
	}
	rehome(t, source, target, false, id)
	assertOrder(t, target, id, "t2", "t1", "s2", "s1")
}

func TestRehomeKeepsOrderAroundSharedMessages(t *testing.T) {
	source, target, id := sharedSession(t)
	target.report(t, id, "p1", core.RoleUser, 0, -1)
	target.report(t, id, "p2", core.RoleUser, 10, -1)
	summarized := source.report(t, id, "p1", core.RoleUser, 0, 0)
	other := source.report(t, id, "p2", core.RoleUser, 10, 10)
	source.leaf(t, id, summarized, other)
	source.report(t, id, "late", core.RoleAssistant, 20, 5) // placed after the summary
	rehome(t, source, target, false, id)
	assertOrder(t, target, id, "p1", "p2", "late")
}

func TestRehomeKeepsMetadataThatOnlyTheSourceKnows(t *testing.T) {
	source, target, id := sharedSession(t)
	shared := target.report(t, id, "answer", core.RoleAssistant, 100, -1) // backfilled without a time
	target.report(t, id, "p2", core.RoleUser, 10, 10)
	source.report(t, id, "answer", core.RoleAssistant, 100, 5)
	source.report(t, id, "p1", core.RoleUser, 0, 0)
	if _, err := target.db.SQL().ExecContext(t.Context(),
		"INSERT INTO message_meta (message_id, conversation_id, turn_id) VALUES (?, ?, 'target-turn')", shared, id); err != nil {
		t.Fatal(err)
	}
	rehome(t, source, target, false, id)
	message, err := target.GetMessage(t.Context(), shared)
	if err != nil || message.TurnID != "target-turn" || !message.EventAt.Equal(rehomeStart.Add(5*time.Minute)) {
		t.Fatalf("metadata = %q %v, %v", message.TurnID, message.EventAt, err)
	}
	assertOrder(t, target, id, "p1", "p2", "answer") // the target's own order stays
}

func TestRehomeRenumbersACompactionMovedWithoutMessages(t *testing.T) {
	source, target, id := sharedSession(t)
	for minute, name := range []string{"m1", "m2", "m3"} {
		target.report(t, id, name, core.RoleUser, minute, -1)
	}
	source.report(t, id, "m3", core.RoleUser, 2, -1)
	source.now = rehomeStart.Add(3 * time.Minute)
	must(t, source.OpenHostCompaction(t.Context(), id, "auto"))
	rehome(t, source, target, false, id)
	if got := target.boundaries(t); !slices.Equal(got, []string{"3"}) {
		t.Fatalf("boundary = %v, want 3", got)
	}
}

func TestRehomeMergeRebuildsWindowSpansAndCursors(t *testing.T) {
	source, target, id := sharedSession(t)
	first, third := target.report(t, id, "m1", core.RoleUser, 0, 0), target.report(t, id, "m3", core.RoleUser, 20, 20)
	second, fourth := source.report(t, id, "m2", core.RoleAssistant, 100, 10), source.report(t, id, "m4", core.RoleAssistant, 100, 30)
	wide, late := target.leaf(t, id, first, third), source.leaf(t, id, fourth)
	target.window(t, id, core.ContextItem{Type: core.ContextSummary, RefID: wide})
	source.window(t, id, core.ContextItem{Type: core.ContextMessage, RefID: second}, core.ContextItem{Type: core.ContextSummary, RefID: late})
	for offset, f := range []*rehomeFixture{source, target} {
		_, err := f.db.SQL().ExecContext(t.Context(), `INSERT INTO transcript_cursors (conversation_id, path, byte_offset, fingerprint, updated_at)
VALUES (?1, '/both', ?2, 'f', ''), (?1, '/only-' || ?2, 9, 'f', '')`, id, offset)
		must(t, err)
	}
	rehome(t, source, target, false, id)
	assertOrder(t, target, id, "m1", "m2", "m3", "m4")
	if refs := target.windowRefs(t, id); !slices.Equal(refs, []string{wide, second, late}) {
		t.Fatalf("window = %v", refs)
	}
	for summary, want := range map[string][2]int64{wide: {1, 3}, late: {4, 4}} {
		got, err := target.GetSummary(t.Context(), summary)
		if err != nil || got.EarliestSeq != want[0] || got.LatestSeq != want[1] {
			t.Fatalf("span = %d-%d, %v, want %v", got.EarliestSeq, got.LatestSeq, err, want)
		}
	}
	cursors, err := queryStrings(t.Context(), target.db.SQL(), "SELECT path || ':' || byte_offset FROM transcript_cursors ORDER BY path")
	if err != nil || !slices.Equal(cursors, []string{"/both:1", "/only-0:9", "/only-1:9"}) {
		t.Fatalf("cursors = %v, %v", cursors, err)
	}
	target.assertHealthy(t)
}

func TestRehomeKeepsOffloadsOutsideTheFilesDirectory(t *testing.T) {
	source, target := newRehomeFixture(t), newRehomeFixture(t)
	id := source.conversation(t, "s")
	path := filepath.Join(filepath.Dir(source.path), "outside.txt")
	message := source.report(t, id, "m", core.RoleTool, 0, -1)
	must(t, os.WriteFile(path, []byte("user data"), 0o600))
	_, err := source.CreateLargeFile(t.Context(), core.LargeFile{ConversationID: id, MessageID: message, StorageURI: path})
	must(t, err)
	rehome(t, source, target, false, id)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("user file removed: %v", err)
	}
}
