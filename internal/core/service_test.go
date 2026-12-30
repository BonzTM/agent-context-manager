package core_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/store"
	"github.com/bonztm/agent-context-manager/internal/testutil"
	"github.com/bonztm/agent-context-manager/internal/tokens"
)

func newTestService(t *testing.T) *core.Service {
	t.Helper()
	service, _ := newStoredService(t)
	return service
}

func newStoredService(t *testing.T) (*core.Service, *store.SQLite) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "acm.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err = db.MigrateUp(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	clock := testutil.NewFakeClock(time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC))
	sq := store.NewSQLite(db, clock)
	return core.NewService(sq, clock, tokens.Heuristic{}, nil), sq
}

func TestIngestIsIdempotent(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)

	req := core.IngestRequest{
		Agent:     core.AgentClaude,
		SessionID: "session-1",
		Messages: []core.IngestMessage{
			{Role: core.RoleUser, Content: "refactor the auth module", ExternalID: "m1"},
			{Role: core.RoleAssistant, Content: "done, here is the diff", ExternalID: "m2"},
		},
	}

	first, err := svc.Ingest(ctx, req)
	if err != nil {
		t.Fatalf("first ingest: %v", err)
	}
	if first.Appended != 2 || first.Deduped != 0 {
		t.Fatalf("first ingest = %+v, want appended 2 deduped 0", first)
	}
	if first.Tokens <= 0 {
		t.Fatalf("expected positive token count, got %d", first.Tokens)
	}

	// Re-ingesting the same messages (e.g. a transcript re-read) must add nothing.
	second, err := svc.Ingest(ctx, req)
	if err != nil {
		t.Fatalf("second ingest: %v", err)
	}
	if second.Appended != 0 || second.Deduped != 2 {
		t.Fatalf("second ingest = %+v, want appended 0 deduped 2", second)
	}
	if second.ConversationID != first.ConversationID {
		t.Fatalf("conversation id changed: %q vs %q", second.ConversationID, first.ConversationID)
	}

	st, err := svc.Stats(ctx)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if st.Conversations != 1 || st.Messages != 2 {
		t.Fatalf("stats = %+v, want 1 conversation 2 messages", st)
	}
}

func TestIngestPreservesEqualContentFromDistinctRawEvents(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)

	req := core.IngestRequest{
		Agent:     core.AgentCodex,
		SessionID: "session-repeated-content",
		Messages: []core.IngestMessage{
			{Role: core.RoleUser, Content: "yes", Raw: `{"turn_id":"turn-1","prompt":"yes"}`},
			{Role: core.RoleUser, Content: "yes", Raw: `{"turn_id":"turn-2","prompt":"yes"}`},
		},
	}
	first, err := svc.Ingest(ctx, req)
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	if first.Appended != 2 || first.Deduped != 0 {
		t.Fatalf("first ingest = %+v, want two distinct events", first)
	}
	second, err := svc.Ingest(ctx, req)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if second.Appended != 0 || second.Deduped != 2 {
		t.Fatalf("replay = %+v, want both events deduped", second)
	}
}

func TestIngestRejectsInvalidAgent(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	if _, err := svc.Ingest(ctx, core.IngestRequest{Agent: "bogus", SessionID: "s"}); err == nil {
		t.Fatal("expected error for invalid agent")
	}
}

func TestSearchAndDescribe(t *testing.T) {
	ctx := context.Background()
	svc, sq := newStoredService(t)

	res, err := svc.Ingest(ctx, core.IngestRequest{
		Agent:     core.AgentOpenCode,
		SessionID: "s2",
		Messages: []core.IngestMessage{
			{Role: core.RoleUser, Content: "please optimize the database query", ExternalID: "a"},
			{Role: core.RoleAssistant, Content: "I added an index on tenant_id", ExternalID: "b"},
		},
	})
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}

	hits, err := sq.SearchMessages(ctx, core.SearchQuery{Text: "database"})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("fts hits = %d, want 1", len(hits))
	}
	if hits[0].Message.ConversationID != res.ConversationID {
		t.Fatalf("hit conversation mismatch")
	}

	// Substring search finds the index mention.
	sub, err := sq.SearchMessages(ctx, core.SearchQuery{Text: "tenant_id", Mode: core.SearchSubstr})
	if err != nil {
		t.Fatalf("substr search: %v", err)
	}
	if len(sub) != 1 {
		t.Fatalf("substr hits = %d, want 1", len(sub))
	}

	got, err := sq.GetMessage(ctx, sub[0].Message.ID)
	if err != nil {
		t.Fatalf("describe: %v", err)
	}
	if got.Content != "I added an index on tenant_id" {
		t.Fatalf("describe content = %q", got.Content)
	}
}

func TestDescribeMissingReturnsNotFound(t *testing.T) {
	ctx := context.Background()
	_, sq := newStoredService(t)
	_, err := sq.GetMessage(ctx, "msg_does_not_exist")
	if !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("err = %v, want errors.Is core.ErrNotFound (the sentinel must survive wrapping)", err)
	}
}

// stubPolicy redacts "secret" and rejects any request containing "poison".
type stubPolicy struct{}

func (stubPolicy) Apply(req core.IngestRequest) (core.IngestRequest, core.PolicyDecision, error) {
	out := req
	out.Messages = nil
	for _, m := range req.Messages {
		if strings.Contains(m.Content, "poison") {
			return req, core.PolicyDecision{}, errors.New("too many redactions")
		}
		m.Content = strings.ReplaceAll(m.Content, "secret", "[R]")
		out.Messages = append(out.Messages, m)
	}
	return out, core.PolicyDecision{}, nil
}

func newPolicyService(t *testing.T) (*core.Service, *store.SQLite) {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "acm.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.MigrateUp(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sq := store.NewSQLite(db, core.SystemClock{})
	return core.NewService(sq, core.SystemClock{}, tokens.Heuristic{}, nil, stubPolicy{}), sq
}

// One message the policy cannot process must not stop a transcript for good.
func TestIngestWithCursorSkipsOnlyRejectedMessages(t *testing.T) {
	svc, sq := newPolicyService(t)
	req := core.IngestRequest{Agent: core.AgentClaude, SessionID: "s", Messages: []core.IngestMessage{
		{Role: core.RoleAssistant, Content: "one", ExternalID: "a1"},
		{Role: core.RoleAssistant, Content: "poison", ExternalID: "a2"},
		{Role: core.RoleTool, Content: "three", ExternalID: "t1"},
	}}
	if _, err := svc.Ingest(t.Context(), req); err == nil {
		t.Fatal("a direct ingest must report the policy failure")
	}
	req.Cursor = &core.TranscriptCursor{Path: "/t", Offset: 7}
	res, err := svc.Ingest(t.Context(), req)
	if err != nil || res.Appended != 2 || res.Excluded != 1 {
		t.Fatalf("result = %+v err=%v, want 2 appended and 1 excluded", res, err)
	}
	cursor, err := sq.TranscriptCursor(t.Context(), res.ConversationID, "/t")
	if err != nil || cursor.Offset != 7 {
		t.Fatalf("cursor = %+v err=%v, want offset 7", cursor, err)
	}
}

func TestOriginHintMatchesARedactedPrompt(t *testing.T) {
	svc, sq := newPolicyService(t)
	res, err := svc.Ingest(t.Context(), core.IngestRequest{
		Agent: core.AgentClaude, SessionID: "s",
		Messages: []core.IngestMessage{
			{Role: core.RoleUser, Content: "use secret", ExternalID: "p:input:0", TurnID: "p", Slot: core.SlotTurn},
			{Role: core.RoleUser, Content: "other", ExternalID: "p:input:0", TurnID: "p", Slot: core.SlotTurn},
		},
		OriginHints: []core.OriginHint{{TurnID: "p", Content: "use secret", Origin: core.OriginHuman}},
	})
	if err != nil {
		t.Fatal(err)
	}
	messages, err := sq.ListMessages(t.Context(), res.ConversationID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 || messages[0].Origin != core.OriginHuman || messages[1].Origin != core.OriginUnknown {
		t.Fatalf("messages = %+v, want only the matching prompt labelled human", messages)
	}
}

func TestIngestCountsMessagesStoredWithAPlaceholder(t *testing.T) {
	_, sq := newPolicyService(t)
	svc := core.NewService(sq, core.SystemClock{}, tokens.Heuristic{}, nil, placeholderPolicy{})
	res, err := svc.Ingest(t.Context(), core.IngestRequest{
		Agent: core.AgentCodex, SessionID: "failed", Cursor: &core.TranscriptCursor{Path: "/t", Offset: 9},
		Messages: []core.IngestMessage{{Role: core.RoleUser, Content: "a", ExternalID: "1"}, {Role: core.RoleUser, Content: "b", ExternalID: "2"}},
	})
	if err != nil || res.Appended != 2 || res.Failed != 2 {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if cursor, err := sq.TranscriptCursor(t.Context(), res.ConversationID, "/t"); err != nil || cursor.Offset != 9 {
		t.Fatalf("cursor = %+v, %v; want it to advance", cursor, err)
	}
}

// placeholderPolicy stands for a policy whose detector failed on every message.
type placeholderPolicy struct{}

func (placeholderPolicy) Apply(req core.IngestRequest) (core.IngestRequest, core.PolicyDecision, error) {
	out := req
	out.Messages = slices.Clone(req.Messages)
	for i := range out.Messages {
		out.Messages[i].Content = "placeholder"
	}
	return out, core.PolicyDecision{MessagesFailed: len(out.Messages)}, nil
}
