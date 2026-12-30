package store

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

var baseTime = time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC)

func eventMessage(conv core.Conversation, id string, second int) core.MessageInput {
	return core.MessageInput{
		ConversationID: conv.ID, Role: core.RoleAssistant, Content: id, TokenCount: 1,
		ExternalID: id, EventAt: baseTime.Add(time.Duration(second) * time.Second),
	}
}

func mustAppend(t *testing.T, sq *SQLite, conv core.Conversation, in core.BatchInput) []core.AppendOutcome {
	t.Helper()
	in.ConversationID = conv.ID
	out, err := sq.AppendBatch(context.Background(), in)
	if err != nil {
		t.Fatalf("append batch: %v", err)
	}
	return out
}

func storedOrder(t *testing.T, sq *SQLite, conv core.Conversation) []string {
	t.Helper()
	messages, err := sq.ListMessages(context.Background(), conv.ID, 0, 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	order := make([]string, 0, len(messages))
	for i, m := range messages {
		if m.Seq != int64(i+1) {
			t.Fatalf("message %s has seq %d, want dense numbering", m.ExternalID, m.Seq)
		}
		order = append(order, m.ExternalID)
	}
	return order
}

func assertStored(t *testing.T, sq *SQLite, conv core.Conversation, want ...string) {
	t.Helper()
	if got := storedOrder(t, sq, conv); !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestAppendBatchOrdersByEventTime(t *testing.T) {
	t.Parallel()
	sq := openTestStore(t)
	conv := mustConversation(t, sq)
	mustAppend(t, sq, conv, core.BatchInput{Messages: []core.MessageInput{
		eventMessage(conv, "e10", 10), eventMessage(conv, "e20", 20), eventMessage(conv, "e30", 30),
	}})
	out := mustAppend(t, sq, conv, core.BatchInput{Messages: []core.MessageInput{
		eventMessage(conv, "e25", 25), eventMessage(conv, "e05", 5), eventMessage(conv, "e10b", 10), eventMessage(conv, "e40", 40),
	}})
	assertStored(t, sq, conv, "e05", "e10", "e10b", "e20", "e25", "e30", "e40")
	if out[0].Message.Seq != 5 || out[1].Message.Seq != 1 {
		t.Fatalf("outcomes report seq %d and %d, want final positions 5 and 1", out[0].Message.Seq, out[1].Message.Seq)
	}
}

func TestLateRowNeverMovesSummarizedRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sq := openTestStore(t)
	conv := mustConversation(t, sq)
	out := mustAppend(t, sq, conv, core.BatchInput{Messages: []core.MessageInput{
		eventMessage(conv, "e10", 10), eventMessage(conv, "e20", 20), eventMessage(conv, "e30", 30), eventMessage(conv, "e40", 40),
	}})
	summary, err := sq.CreateLeafSummary(ctx, core.LeafSummaryInput{
		ConversationID: conv.ID, Content: "summary", SourceMessageIDs: []string{out[0].Message.ID, out[1].Message.ID},
		EarliestSeq: 1, LatestSeq: 2, DescendantMessageCount: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = sq.ReplaceContextItems(ctx, conv.ID, []core.ContextItem{
		{Type: core.ContextSummary, RefID: summary.ID},
		{Type: core.ContextMessage, RefID: out[2].Message.ID},
		{Type: core.ContextMessage, RefID: out[3].Message.ID},
	}); err != nil {
		t.Fatal(err)
	}
	mustAppend(t, sq, conv, core.BatchInput{Messages: []core.MessageInput{eventMessage(conv, "e05", 5), eventMessage(conv, "e35", 35)}})
	assertStored(t, sq, conv, "e10", "e20", "e05", "e30", "e35", "e40")

	items, err := sq.ListContextItems(ctx, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].RefID != summary.ID {
		t.Fatalf("window = %+v, want the raw rows released so they are listed again in order", items)
	}
}

// A compaction can finish with a window it computed before a late row arrived.
func TestReplaceContextItemsKeepsAConcurrentLateRowVisible(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sq := openTestStore(t)
	conv := mustConversation(t, sq)
	out := mustAppend(t, sq, conv, core.BatchInput{Messages: []core.MessageInput{eventMessage(conv, "e10", 10), eventMessage(conv, "e30", 30)}})
	late := mustAppend(t, sq, conv, core.BatchInput{Messages: []core.MessageInput{eventMessage(conv, "e20", 20)}})
	if err := sq.ReplaceContextItems(ctx, conv.ID, []core.ContextItem{
		{Type: core.ContextMessage, RefID: out[0].Message.ID}, {Type: core.ContextMessage, RefID: out[1].Message.ID},
	}); err != nil {
		t.Fatal(err)
	}
	items, err := sq.ListContextItems(ctx, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 || items[0].RefID != out[0].Message.ID || items[1].RefID != late[0].Message.ID || items[2].RefID != out[1].Message.ID {
		t.Fatalf("window = %+v, want the late row in its place", items)
	}
}

func TestAppendBatchIsAtomic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sq := openTestStore(t)
	conv := mustConversation(t, sq)
	foreign := eventMessage(conv, "e2", 2)
	foreign.ConversationID = "conv_other"
	_, err := sq.AppendBatch(ctx, core.BatchInput{
		ConversationID: conv.ID, Messages: []core.MessageInput{eventMessage(conv, "e1", 1), foreign},
		Cursor: &core.TranscriptCursor{Path: "/t", Offset: 9},
	})
	if err == nil {
		t.Fatal("expected an error for a message of another conversation")
	}
	assertStored(t, sq, conv)
	cursor, err := sq.TranscriptCursor(ctx, conv.ID, "/t")
	if err != nil || cursor.Offset != 0 {
		t.Fatalf("cursor = %+v err=%v, want it unmoved by a failed batch", cursor, err)
	}
}

func TestDryRunStoresNothing(t *testing.T) {
	t.Parallel()
	sq := openTestStore(t)
	conv := mustConversation(t, sq)
	out := mustAppend(t, sq, conv, core.BatchInput{DryRun: true, Messages: []core.MessageInput{eventMessage(conv, "e1", 1)}})
	if len(out) != 1 || !out[0].Created {
		t.Fatalf("dry run outcome = %+v, want one row that would be created", out)
	}
	assertStored(t, sq, conv)
}

func TestMigrationKeepsOldRowsReadable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "acm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	migrateTo(t, db, 6)
	id := core.DeriveConversationID(core.AgentClaude, "s")
	contents := []string{"typed", "<task-notification>x", "see <task-notification>"}
	statements := make([]string, 0, len(contents)+1)
	statements = append(statements, fmt.Sprintf(`INSERT INTO conversations (id, agent, session_id, created_at, updated_at) VALUES ('%s','claude-code','s','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, id))
	for i, content := range contents {
		statements = append(statements, fmt.Sprintf(`INSERT INTO messages (id, conversation_id, seq, role, content, identity_hash, created_at)
VALUES ('m%d','%s',%d,'user','%s','h%d','2026-01-01T00:00:00Z')`, i, id, i+1, content, i))
	}
	for _, statement := range statements {
		if _, err = db.SQL().ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.MigrateUp(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sq := NewSQLite(db, core.SystemClock{})
	unknown := core.OriginUnknown
	assertOldOrigins(t, sq, id, unknown, unknown, unknown)
	// The storage upgrade labels the reports, not the migration.
	if _, err = sq.UpgradeStorageStep(ctx, StepLimits{Rows: 2, Bytes: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	assertOldOrigins(t, sq, id, unknown, core.OriginAutomation, unknown)
}

func assertOldOrigins(t *testing.T, sq *SQLite, conversation string, want ...core.Origin) {
	t.Helper()
	messages, err := sq.ListMessages(t.Context(), conversation, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	origins := make([]core.Origin, 0, len(messages))
	for _, m := range messages {
		origins = append(origins, m.Origin)
		if !m.EventAt.IsZero() || !m.OccurredAt().Equal(m.CreatedAt) {
			t.Fatalf("old row time = %v, want the capture time", m.OccurredAt())
		}
	}
	if !slices.Equal(origins, want) {
		t.Fatalf("origins = %v, want %v", origins, want)
	}
}
