package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/testutil"
)

func openUpgradeStore(t *testing.T) (*SQLite, *DB) {
	t.Helper()
	db, err := Open(t.Context(), filepath.Join(t.TempDir(), "acm.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err = db.MigrateUp(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return NewSQLite(db, testutil.NewFakeClock(time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC))), db
}

func createLeaf(t *testing.T, sq *SQLite, conversationID, externalID string, provenance core.SummaryProvenance) core.Summary {
	t.Helper()
	message, _, err := sq.AppendMessage(t.Context(), core.MessageInput{
		ConversationID: conversationID, Role: core.RoleUser, Content: "original " + externalID, TokenCount: 3, ExternalID: externalID,
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	sum, err := sq.CreateLeafSummary(t.Context(), core.LeafSummaryInput{
		ConversationID: conversationID, Content: "before " + externalID, TokenCount: 2, SourceMessageIDs: []string{message.ID},
		EarliestSeq: message.Seq, LatestSeq: message.Seq, DescendantMessageCount: 1, SummaryProvenance: provenance,
	})
	if err != nil {
		t.Fatalf("create leaf: %v", err)
	}
	return sum
}

func TestUpgradeSummaryOnlyRaisesQuality(t *testing.T) {
	sq, _ := openUpgradeStore(t)
	conv := mustConversation(t, sq)
	for _, test := range []struct {
		name     string
		from, to core.SummaryQuality
		want     bool
	}{
		{"unknown to extractive", core.QualityUnknown, core.QualityExtractive, false},
		{"unknown to model", core.QualityUnknown, core.QualityModel, true},
		{"preview to extractive", core.QualityPreview, core.QualityExtractive, true},
		{"extractive to model", core.QualityExtractive, core.QualityModel, true},
		{"model to extractive", core.QualityModel, core.QualityExtractive, false},
		{"model to model", core.QualityModel, core.QualityModel, false},
	} {
		sum := createLeaf(t, sq, conv.ID, test.name, core.SummaryProvenance{Quality: test.from})
		replaced, err := sq.UpgradeSummary(t.Context(), core.SummaryUpgrade{
			ID: sum.ID, Content: "after", TokenCount: 1, Quality: test.to,
		})
		if err != nil || replaced != test.want {
			t.Errorf("%s: replaced = %t err=%v, want %t", test.name, replaced, err, test.want)
		}
	}
}

// The rowids of the two tables diverge after VACUUM or a prune; the index row
// must be found anyway, and only that row may change.
func TestUpgradeSummaryKeepsIndexInStepWhenRowIDsDiverge(t *testing.T) {
	sq, db := openUpgradeStore(t)
	conv := mustConversation(t, sq)
	first := createLeaf(t, sq, conv.ID, "alpha", core.SummaryProvenance{})
	second := createLeaf(t, sq, conv.ID, "bravo", core.SummaryProvenance{})
	if _, err := db.SQL().ExecContext(t.Context(), "UPDATE summaries SET rowid = rowid + 1000"); err != nil {
		t.Fatalf("shift rowids: %v", err)
	}
	if replaced, err := sq.UpgradeSummary(t.Context(), core.SummaryUpgrade{
		ID: second.ID, Content: "zebrafish", TokenCount: 1, Quality: core.QualityModel,
	}); err != nil || !replaced {
		t.Fatalf("replaced = %t err=%v", replaced, err)
	}
	for query, want := range map[string]string{"zebrafish": second.ID, "bravo": "", "alpha": first.ID} {
		hits, err := sq.SearchSummaries(t.Context(), core.SearchQuery{Text: query})
		if err != nil {
			t.Fatalf("search: %v", err)
		}
		got := ""
		if len(hits) > 0 {
			got = hits[0].Summary.ID
		}
		if got != want || len(hits) > 1 {
			t.Errorf("search %q = %q (%d hits), want %q", query, got, len(hits), want)
		}
	}
	if health, err := CheckHealth(t.Context(), db); err != nil || !health.OK() {
		t.Fatalf("health = %+v err=%v", health, err)
	}
}

func TestMigrationClassifiesEarlierSummaries(t *testing.T) {
	db, err := Open(t.Context(), filepath.Join(t.TempDir(), "acm.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	migrateTo(t, db, 6)
	const insertConversation = `INSERT INTO conversations (id, agent, session_id, created_at, updated_at) VALUES ('conv_1', 'codex', 's', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`
	const insertSummary = `INSERT INTO summaries (id, conversation_id, kind, depth, content, created_at) VALUES (?, 'conv_1', ?, ?, ?, '2026-01-01T00:00:00Z')`
	if _, err = db.SQL().ExecContext(t.Context(), insertConversation); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	rows := []struct {
		id, kind, content string
		depth             int
		want              core.SummaryQuality
	}{
		{"sum_preview", "leaf", "[leaf summary depth=0 sources=2]\n- user: a", 0, core.QualityPreview},
		{"sum_condensed", "condensed", "[condensed summary depth=2 sources=4]\n- x", 2, core.QualityPreview},
		{"sum_model", "leaf", "The user asked about [leaf summary depth=0 sources=2].", 0, core.QualityUnknown},
	}
	for _, row := range rows {
		if _, err = db.SQL().ExecContext(t.Context(), insertSummary, row.id, row.kind, row.depth, row.content); err != nil {
			t.Fatalf("insert %s: %v", row.id, err)
		}
	}
	if err = db.MigrateUp(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sq := NewSQLite(db, testutil.NewFakeClock(time.Unix(0, 0)))
	for _, row := range rows {
		sum, gErr := sq.GetSummary(t.Context(), row.id)
		if gErr != nil || sum.Quality != row.want || sum.Content != row.content {
			t.Errorf("%s = %+v err=%v, want quality %d and unchanged text", row.id, sum, gErr, row.want)
		}
	}
}

func migrateTo(t *testing.T, db *DB, version int64) {
	t.Helper()
	gooseMu.Lock()
	defer gooseMu.Unlock()
	goose.SetBaseFS(migrationsFS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect(migrationsDialect); err != nil {
		t.Fatalf("dialect: %v", err)
	}
	if err := goose.UpToContext(t.Context(), db.sql, "migrations", version); err != nil {
		t.Fatalf("migrate to %d: %v", version, err)
	}
}

func TestDeleteConversationsSkipsOneThatBecameActiveOrPinned(t *testing.T) {
	sq, _ := openUpgradeStore(t)
	conv := mustConversation(t, sq)
	updated := conv.UpdatedAt
	result, err := sq.DeleteConversations(context.Background(), []string{conv.ID}, PruneGuard{InactiveBefore: updated})
	if err != nil || result.Deleted != 0 {
		t.Fatalf("active conversation: %+v err=%v", result, err)
	}
	if err = sq.SetConversationPin(t.Context(), conv.ID, true); err != nil {
		t.Fatalf("pin: %v", err)
	}
	if result, err = sq.DeleteConversations(t.Context(), []string{conv.ID}, PruneGuard{InactiveBefore: updated.Add(time.Hour)}); err != nil || result.Deleted != 0 {
		t.Fatalf("pinned conversation: %+v err=%v", result, err)
	}
	if err = sq.SetConversationPin(t.Context(), conv.ID, false); err != nil {
		t.Fatalf("unpin: %v", err)
	}
	if result, err = sq.DeleteConversations(t.Context(), []string{conv.ID}, PruneGuard{InactiveBefore: updated.Add(time.Hour)}); err != nil || result.Deleted != 1 {
		t.Fatalf("inactive conversation: %+v err=%v", result, err)
	}
}

func TestWindowEntriesReportsADanglingItem(t *testing.T) {
	sq, _ := openUpgradeStore(t)
	conv := mustConversation(t, sq)
	if err := sq.ReplaceContextItems(t.Context(), conv.ID, []core.ContextItem{{Type: core.ContextSummary, RefID: "sum_gone"}}); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if _, err := sq.WindowEntries(t.Context(), conv.ID); err == nil {
		t.Fatal("a window item without a target was accepted")
	}
}

// A pass that started from an older window can drop a summary that another pass
// has stored since. The messages beneath it must come back raw.
func TestReplaceContextItemsRestoresMessagesOfADroppedSummary(t *testing.T) {
	sq, _ := openUpgradeStore(t)
	conv := mustConversation(t, sq)
	dropped := createLeaf(t, sq, conv.ID, "alpha", core.SummaryProvenance{})
	kept := createLeaf(t, sq, conv.ID, "bravo", core.SummaryProvenance{})
	for _, window := range [][]core.ContextItem{
		{{Type: core.ContextSummary, RefID: dropped.ID}, {Type: core.ContextSummary, RefID: kept.ID}},
		{{Type: core.ContextSummary, RefID: kept.ID}},
	} {
		if err := sq.ReplaceContextItems(t.Context(), conv.ID, window); err != nil {
			t.Fatalf("replace: %v", err)
		}
	}
	entries, err := sq.WindowEntries(t.Context(), conv.ID)
	if err != nil || len(entries) != 2 || entries[0].Type != core.ContextMessage || entries[0].EarliestSeq != 1 || entries[1].RefID != kept.ID {
		t.Fatalf("window = %+v err=%v, want the first message raw, then the kept summary", entries, err)
	}
}

func TestDeleteConversationsRechecksExpansions(t *testing.T) {
	sq, _ := openUpgradeStore(t)
	conv := mustConversation(t, sq)
	sum := createLeaf(t, sq, conv.ID, "alpha", core.SummaryProvenance{})
	clock, ok := sq.clock.(*testutil.FakeClock)
	if !ok {
		t.Fatalf("clock = %T", sq.clock)
	}
	clock.Advance(2 * time.Hour)
	if err := sq.MarkSummaryExpanded(t.Context(), sum.ID); err != nil {
		t.Fatalf("expand: %v", err)
	}
	guard := PruneGuard{InactiveBefore: clock.Now().Add(-time.Hour)}
	if result, err := sq.DeleteConversations(t.Context(), []string{conv.ID}, guard); err != nil || result.Deleted != 0 {
		t.Fatalf("a conversation in use was deleted: %+v err=%v", result, err)
	}
	guard.IgnoreExpansions = true
	if result, err := sq.DeleteConversations(t.Context(), []string{conv.ID}, guard); err != nil || result.Deleted != 1 {
		t.Fatalf("forced delete: %+v err=%v", result, err)
	}
}

// The damage a capture could cause before both halves of the window were read in
// one transaction: a repeated message, and one that a summary covers already.
func TestDamagedWindowIsRepaired(t *testing.T) {
	sq, db := openUpgradeStore(t)
	conv := mustConversation(t, sq)
	sum := createLeaf(t, sq, conv.ID, "alpha", core.SummaryProvenance{})
	covered, err := sq.SummaryMessages(t.Context(), sum.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := sq.AppendMessage(t.Context(), core.MessageInput{ConversationID: conv.ID, Role: core.RoleUser, Content: "bravo", ExternalID: "bravo"})
	if err != nil {
		t.Fatal(err)
	}
	for ordinal, item := range []core.ContextItem{
		{Type: core.ContextSummary, RefID: sum.ID},
		{Type: core.ContextMessage, RefID: covered[0].ID},
		{Type: core.ContextMessage, RefID: raw.ID},
		{Type: core.ContextMessage, RefID: raw.ID},
	} {
		if _, err = db.SQL().ExecContext(t.Context(), "INSERT INTO context_items (conversation_id, ordinal, item_type, ref_id) VALUES (?, ?, ?, ?)",
			conv.ID, ordinal, string(item.Type), item.RefID); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := sq.WindowEntries(t.Context(), conv.ID)
	if err != nil || len(entries) != 2 || entries[0].RefID != sum.ID || entries[1].RefID != raw.ID || entries[1].Persisted {
		t.Fatalf("entries = %+v err=%v, want the summary and one unpersisted message", entries, err)
	}
	if err = sq.ReplaceContextItems(t.Context(), conv.ID, []core.ContextItem{
		{Type: core.ContextSummary, RefID: sum.ID}, {Type: core.ContextMessage, RefID: raw.ID}, {Type: core.ContextMessage, RefID: raw.ID},
	}); err != nil {
		t.Fatal(err)
	}
	if items, lErr := sq.ListContextItems(t.Context(), conv.ID); lErr != nil || len(items) != 2 {
		t.Fatalf("stored window = %+v err=%v, want each item once", items, lErr)
	}
}

// A writer on a second connection stores late rows while the window is read.
func TestWindowEntriesAreOneSnapshot(t *testing.T) {
	sq, db := openUpgradeStore(t)
	conv := mustConversation(t, sq)
	at := func(second int) core.MessageInput {
		id := fmt.Sprintf("e%06d", second)
		return core.MessageInput{ConversationID: conv.ID, Role: core.RoleUser, Content: id, ExternalID: id, EventAt: time.Unix(int64(second), 0)}
	}
	items := make([]core.ContextItem, 0, 40)
	for i := range 40 {
		message, _, err := sq.AppendMessage(t.Context(), at((i+1)*1000))
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, core.ContextItem{Type: core.ContextMessage, RefID: message.ID})
	}
	var path string
	if err := db.SQL().QueryRowContext(t.Context(), "SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	other, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	writer := NewSQLite(other, sq.clock)
	done := make(chan error, 1)
	go func() {
		for i := range 60 {
			if _, _, wErr := writer.AppendMessage(t.Context(), at(20_001+i)); wErr != nil {
				done <- wErr
				return
			}
			if wErr := writer.ReplaceContextItems(t.Context(), conv.ID, items); wErr != nil {
				done <- wErr
				return
			}
		}
		done <- nil
	}()
	for running := true; running; {
		select {
		case wErr := <-done:
			if wErr != nil {
				t.Fatal(wErr)
			}
			running = false
		default:
		}
		entries, rErr := sq.WindowEntries(t.Context(), conv.ID)
		if rErr != nil {
			t.Fatal(rErr)
		}
		seen := make(map[string]bool)
		for _, entry := range entries {
			if seen[entry.RefID] {
				t.Fatalf("message %s is in the window twice", entry.RefID)
			}
			seen[entry.RefID] = true
		}
	}
}
