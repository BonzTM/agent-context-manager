package store

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
)

func seedScrubStore(t *testing.T) *SQLite {
	t.Helper()
	db, err := Open(t.Context(), filepath.Join(t.TempDir(), "acm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err = db.MigrateUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	sq := NewSQLite(db, core.SystemClock{})
	conversation, err := sq.EnsureConversation(t.Context(), core.ConversationInput{Agent: core.AgentCodex, SessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b", "c"} {
		if _, _, err = sq.AppendMessage(t.Context(), core.MessageInput{
			ConversationID: conversation.ID, Role: core.RoleUser, Content: "content " + id, ExternalID: id,
		}); err != nil {
			t.Fatal(err)
		}
	}
	return sq
}

func messageTarget(t *testing.T) ScrubTarget {
	t.Helper()
	for _, target := range ScrubTargets() {
		if target.Table == "messages" {
			return target
		}
	}
	t.Fatal("no messages target")
	return ScrubTarget{}
}

func TestScrubBatchHonorsRowAndByteLimits(t *testing.T) {
	sq := seedScrubStore(t)
	for _, limits := range []struct{ rows, bytes, want int }{{2, 1 << 20, 2}, {10, 1, 1}, {10, 1 << 20, 3}} {
		batch, err := sq.ScrubBatch(t.Context(), messageTarget(t), 0, limits.rows, limits.bytes)
		if err != nil || len(batch) != limits.want {
			t.Fatalf("limits %+v: %d rows, %v", limits, len(batch), err)
		}
	}
}

func TestApplyScrubBatchRejectsChangedRowAndRollsBack(t *testing.T) {
	sq, target := seedScrubStore(t), messageTarget(t)
	batch, err := sq.ScrubBatch(t.Context(), target, 0, 10, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	rewritten := []string{"clean", "", "", "", "", ""}
	stale := batch[1]
	stale.Values = []string{"other", "", "", "", "", ""}
	cursor := ScrubCursor{Fingerprint: "f", Table: target.Table, RowID: batch[2].RowID, Key: batch[2].Key}
	err = sq.ApplyScrubBatch(t.Context(), target, []ScrubChange{{batch[0], rewritten}, {stale, rewritten}}, cursor)
	if !errors.Is(err, ErrScrubConflict) {
		t.Fatalf("err = %v, want conflict", err)
	}
	message, err := sq.GetMessage(t.Context(), batch[0].Key)
	if err != nil || message.Content != "content a" {
		t.Fatalf("partial batch survived: %q %v", message.Content, err)
	}
	if _, ok, err := sq.LoadScrubCursor(t.Context(), "f"); ok || err != nil {
		t.Fatalf("cursor survived rollback: %t %v", ok, err)
	}
}

func TestLoadScrubCursorRejectsStaleState(t *testing.T) {
	sq, target := seedScrubStore(t), messageTarget(t)
	batch, err := sq.ScrubBatch(t.Context(), target, 0, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	valid := ScrubCursor{Fingerprint: "f", Table: target.Table, RowID: batch[0].RowID, Key: batch[0].Key}
	renumbered, missing, unknown := valid, valid, valid
	renumbered.Key, missing.RowID, unknown.Table = "msg_other", 999, "gone"
	for name, test := range map[string]struct {
		cursor      ScrubCursor
		fingerprint string
		want        bool
	}{
		"valid": {valid, "f", true}, "other rules": {valid, "g", false}, "renumbered row": {renumbered, "f", false},
		"missing row": {missing, "f", false}, "unknown table": {unknown, "f", false},
	} {
		t.Run(name, func(t *testing.T) {
			if err := sq.ApplyScrubBatch(t.Context(), target, nil, test.cursor); err != nil {
				t.Fatal(err)
			}
			if _, ok, err := sq.LoadScrubCursor(t.Context(), test.fingerprint); ok != test.want || err != nil {
				t.Fatalf("ok = %t, err = %v; want %t", ok, err, test.want)
			}
		})
	}
}

// The end-of-turn hook can retire the old index while a scrub works on it.
func TestScrubContinuesWhenTheOldIndexIsRetired(t *testing.T) {
	sq, db := openStore(t, newLegacyDatabase(t))
	var target ScrubTarget
	for _, candidate := range ScrubTargets() {
		if candidate.Table == legacyIndex {
			target = candidate
		}
	}
	batch, err := sq.ScrubBatch(t.Context(), target, 0, 2, 1<<20)
	if err != nil || len(batch) != 2 {
		t.Fatalf("%d rows, %v", len(batch), err)
	}
	cursor := ScrubCursor{Fingerprint: "f", Table: target.Table, RowID: batch[1].RowID, Key: batch[1].Key}
	if err := sq.ApplyScrubBatch(t.Context(), target, []ScrubChange{{batch[0], []string{"clean"}}}, cursor); err != nil {
		t.Fatal(err)
	}
	stepUntil(t, sq, PhaseSwitch)
	if err := sq.ApplyScrubBatch(t.Context(), target, []ScrubChange{{batch[1], []string{"clean"}}}, cursor); !errors.Is(err, ErrScrubConflict) {
		t.Fatalf("err = %v, want conflict", err)
	}
	if rest, err := sq.ScrubBatch(t.Context(), target, 0, 10, 1<<20); err != nil || len(rest) != 0 {
		t.Fatalf("%d rows, %v", len(rest), err)
	}
	if last, err := sq.LastRowID(t.Context(), target); err != nil || last != 0 {
		t.Fatalf("last row = %d, %v", last, err)
	}
	if _, ok, err := sq.LoadScrubCursor(t.Context(), "f"); !ok || err != nil {
		t.Fatalf("position lost: %t, %v", ok, err)
	}
	if err := sq.PurgeSearchIndexes(t.Context()); err != nil {
		t.Fatal(err)
	}
	if table, err := retiredTable(t.Context(), db.sql); err != nil || table != "" {
		t.Fatalf("old text is left in %q, %v", table, err)
	}
}
