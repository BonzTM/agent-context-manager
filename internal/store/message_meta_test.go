package store

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// A migration runs inside the first hook after an update. ADD COLUMN checks every
// row of a STRICT table, and an index or an UPDATE reads every row too, so none of
// them may touch messages or summaries, which hold gigabytes of released history.
func TestNewMigrationsDoNotScanTheHistory(t *testing.T) {
	const lastReleased = "migrations/0006_"
	scans := regexp.MustCompile(`(?i)(ALTER TABLE|UPDATE|DELETE FROM)\s+(messages|summaries)\b|INDEX\s+\w+\s+ON\s+(messages|summaries)\b`)
	if !scans.MatchString("CREATE INDEX i ON messages (seq)") || !scans.MatchString("ALTER TABLE messages ADD COLUMN x") || scans.MatchString("CREATE INDEX i ON message_meta (x)") {
		t.Fatal("the pattern is wrong")
	}
	files, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file[:len(lastReleased)] <= lastReleased {
			continue
		}
		content, err := fs.ReadFile(migrationsFS, file)
		if err != nil {
			t.Fatal(err)
		}
		up, _, _ := strings.Cut(string(content), "-- +goose Down")
		for line := range strings.Lines(up) {
			if !strings.HasPrefix(line, "--") && scans.MatchString(line) {
				t.Errorf("%s scans the history: %s", file, line)
			}
		}
	}
}

func TestMetadataIsStoredOnlyWhenKnownAndEnriched(t *testing.T) {
	sq, db := openStore(t, filepath.Join(t.TempDir(), "acm.db"))
	conversation := mustConversation(t, sq)
	in := core.MessageInput{ConversationID: conversation.ID, Role: core.RoleUser, Content: "text", ExternalID: "e"}
	rows := func() string {
		t.Helper()
		values, err := queryStrings(t.Context(), db.sql, "SELECT conversation_id || '|' || origin || '|' || agent_id || '|' || turn_id || '|' || event_at FROM message_meta")
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(values, "\n")
	}
	message, _, err := sq.AppendMessage(t.Context(), in)
	if err != nil || message.Origin != core.OriginUnknown || rows() != "" {
		t.Fatalf("message = %+v, rows = %q, %v", message, rows(), err)
	}
	in.Origin, in.TurnID, in.AgentID, in.EventAt = core.OriginHuman, "t1", "a1", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if _, created, aErr := sq.AppendMessage(t.Context(), in); aErr != nil || created {
		t.Fatalf("created=%t, %v", created, aErr)
	}
	if got, want := rows(), conversation.ID+"|human|a1|t1|2026-01-02T03:04:05Z"; got != want {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	stored, err := sq.GetMessage(t.Context(), message.ID)
	if err != nil || stored.Origin != core.OriginHuman || stored.TurnID != "t1" || stored.AgentID != "a1" || !stored.EventAt.Equal(in.EventAt) {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	if _, err := db.sql.ExecContext(t.Context(), "DELETE FROM messages"); err != nil || rows() != "" {
		t.Fatalf("metadata outlived its message: %q, %v", rows(), err)
	}
}

func TestTurnLookupUsesTheTurnIndex(t *testing.T) {
	_, db := openStore(t, filepath.Join(t.TempDir(), "acm.db"))
	rows, err := db.sql.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+selectMessages+" WHERE "+inTurn+" AND m.role = 'user' ORDER BY m.seq", "c", "t")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(plan, func(step string) bool { return strings.Contains(step, "idx_message_meta_turn") }) {
		t.Fatalf("plan = %v", plan)
	}
}

// A moved conversation can come from a database that has not classified its rows.
func TestRehomeCopiesMetadataAndClassifiesReports(t *testing.T) {
	source, target := newRehomeFixture(t), newRehomeFixture(t)
	id := source.conversation(t, "s")
	appendShared(t, source, id, core.MessageInput{Role: core.RoleUser, Content: "typed", Origin: core.OriginHuman, TurnID: "t1"})
	appendShared(t, source, id, core.MessageInput{Role: core.RoleUser, Content: "<task-notification>done"})
	rehome(t, source, target, false, id)
	messages, err := target.ListMessages(t.Context(), id, 0, 0)
	if err != nil || len(messages) != 2 {
		t.Fatalf("%d messages, %v", len(messages), err)
	}
	if messages[0].Origin != core.OriginHuman || messages[0].TurnID != "t1" || messages[1].Origin != core.OriginAutomation {
		t.Fatalf("metadata = %q %q %q", messages[0].Origin, messages[0].TurnID, messages[1].Origin)
	}
	source.assertHealthy(t)
	target.assertHealthy(t)
	if left, err := queryStrings(t.Context(), source.db.sql, "SELECT message_id FROM message_meta"); err != nil || len(left) != 0 {
		t.Fatalf("source keeps %v, %v", left, err)
	}
}

// The target keeps its own text of a summary that both databases hold, so it must
// also keep what it knows about that text.
func TestRehomeKeepsProvenanceWithItsText(t *testing.T) {
	source, target := newRehomeFixture(t), newRehomeFixture(t)
	id := fullConversation(t, source, "moved")
	rehome(t, source, target, true, id)
	leaves, err := source.ListConversationSummaries(t.Context(), id)
	if err != nil || len(leaves) != 3 {
		t.Fatalf("%d summaries, %v", len(leaves), err)
	}
	upgraded := core.SummaryUpgrade{ID: leaves[0].ID, Content: "better", TokenCount: 1, Summarizer: "claude", Quality: core.QualityModel}
	if replaced, uErr := source.UpgradeSummary(t.Context(), upgraded); uErr != nil || !replaced {
		t.Fatalf("replaced=%t, %v", replaced, uErr)
	}
	// An earlier release wrote this row, so it has no metadata.
	if _, dErr := target.db.sql.ExecContext(t.Context(), "DELETE FROM summary_meta WHERE summary_id = ?", upgraded.ID); dErr != nil {
		t.Fatal(dErr)
	}
	if got := rehome(t, source, target, false, id); got.Removed != 1 {
		t.Fatalf("result = %+v", got)
	}
	kept, err := target.GetSummary(t.Context(), upgraded.ID)
	if err != nil || kept.Content != leaves[0].Content || kept.Quality != core.QualityUnknown || kept.Summarizer != "" {
		t.Fatalf("summary = %+v, %v", kept, err)
	}
	target.assertHealthy(t)
}

func TestFailedUpgradeKeepsTheDerivedQuality(t *testing.T) {
	sq, db := openStore(t, filepath.Join(t.TempDir(), "acm.db"))
	conversation := mustConversation(t, sq)
	old := createLeaf(t, sq, conversation.ID, "old", core.SummaryProvenance{})
	for _, statement := range []string{"DELETE FROM summary_meta", "UPDATE summaries SET content = '[leaf summary depth=0 sources=1] x'"} {
		if _, err := db.sql.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := sq.RecordUpgradeAttempt(t.Context(), old.ID); err != nil {
			t.Fatal(err)
		}
	}
	got, err := queryStrings(t.Context(), db.sql, "SELECT summarizer || quality || upgrade_attempts FROM summary_meta")
	if err != nil || !slices.Equal(got, []string{"deterministic12"}) {
		t.Fatalf("metadata = %v, %v", got, err)
	}
}
