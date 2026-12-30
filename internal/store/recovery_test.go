package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/testutil"
)

type recoveryFixture struct {
	*SQLite
	clock *testutil.FakeClock
	id    string
	n     int
}

func newRecoveryFixture(t *testing.T) *recoveryFixture {
	t.Helper()
	db, err := Open(t.Context(), filepath.Join(t.TempDir(), "acm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err = db.MigrateUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	clock := testutil.NewFakeClock(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	f := &recoveryFixture{SQLite: NewSQLite(db, clock), clock: clock}
	conversation, err := f.EnsureConversation(t.Context(), core.ConversationInput{Agent: core.AgentClaude, SessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	f.id = conversation.ID
	return f
}

func (f *recoveryFixture) add(t *testing.T, in core.MessageInput) core.Message {
	t.Helper()
	f.clock.Advance(time.Second)
	f.n++
	in.ConversationID = f.id
	if in.ExternalID == "" {
		in.ExternalID = fmt.Sprintf("e%d", f.n)
	}
	message, _, err := f.AppendMessage(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	return message
}

func (f *recoveryFixture) claim(t *testing.T, completedOnly bool, items ...string) bool {
	t.Helper()
	claimed, err := f.ClaimRecovery(t.Context(), core.RecoveryClaim{ConversationID: f.id, Event: "SessionStart", ItemIDs: items, CompletedOnly: completedOnly})
	if err != nil {
		t.Fatal(err)
	}
	return claimed
}

func (f *recoveryFixture) compactions(t *testing.T) []string {
	t.Helper()
	rows, err := queryStrings(t.Context(), f.db, `SELECT trigger || '|' || boundary_seq || '|' || summary || '|' ||
(completed_at <> '') || '|' || (recovered_at <> '') FROM host_compactions ORDER BY epoch`)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestHostCompactionBothEventOrders(t *testing.T) {
	want := []string{"auto|1|summary|1|1"}
	for name, order := range map[string]string{"completed first": "PCS", "recovered first": "PSC"} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			f.add(t, core.MessageInput{Role: core.RoleUser, Content: "go"})
			for _, step := range order {
				f.clock.Advance(time.Second)
				switch step {
				case 'P':
					must(t, f.OpenHostCompaction(t.Context(), f.id, "auto"))
				case 'C':
					must(t, f.CompleteHostCompaction(t.Context(), f.id, "auto", "summary"))
				case 'S':
					if !f.claim(t, false) {
						t.Fatal("first recovery was refused")
					}
				}
			}
			if got := f.compactions(t); !slices.Equal(got, want) {
				t.Fatalf("rows = %v, want %v", got, want)
			}
			if f.claim(t, false) {
				t.Fatal("one compaction was recovered twice")
			}
		})
	}
}

func TestHostCompactionMissingEventsNeverBlockRecovery(t *testing.T) {
	f := newRecoveryFixture(t)
	f.add(t, core.MessageInput{Role: core.RoleUser, Content: "go"})
	if !f.claim(t, false, "msg_a") {
		t.Fatal("recovery needs a PreCompact row")
	}
	// A subagent that works on in the background does not mean a new compaction.
	f.add(t, core.MessageInput{Role: core.RoleTool, Content: "x", AgentID: "sub"})
	if f.claim(t, false) {
		t.Fatal("a repeated event recovered twice")
	}
	f.add(t, core.MessageInput{Role: core.RoleTool, Content: "x"})
	if !f.claim(t, false, "msg_a") {
		t.Fatal("a second compaction without PreCompact was not recovered")
	}
	epochs, err := queryStrings(t.Context(), f.db, "SELECT DISTINCT epoch FROM recall_injections WHERE item_id = 'msg_a'")
	if err != nil || len(epochs) != 2 {
		t.Fatalf("injection epochs = %v, %v", epochs, err)
	}
}

func TestHostCompactionAbandonedAndLateReports(t *testing.T) {
	f := newRecoveryFixture(t)
	must(t, f.OpenHostCompaction(t.Context(), f.id, "manual"))
	must(t, f.OpenHostCompaction(t.Context(), f.id, "auto"))
	if got := f.compactions(t); !slices.Equal(got, []string{"auto|0||0|0"}) {
		t.Fatalf("an abandoned start stayed: %v", got)
	}
	if f.claim(t, true) {
		t.Fatal("an unfinished compaction was recovered although completion is required")
	}
	f.clock.Advance(maxCompactionTime + time.Second)
	must(t, f.CompleteHostCompaction(t.Context(), f.id, "auto", "late"))
	must(t, f.CompleteHostCompaction(t.Context(), f.id, "auto", "late"))
	if got := f.compactions(t); !slices.Equal(got, []string{"auto|0||0|0", "auto|0|late|1|0"}) {
		t.Fatalf("rows = %v", got)
	}
	if claimed, err := f.ClaimRecovery(t.Context(), core.RecoveryClaim{ConversationID: f.id, Epoch: 1, CompletedOnly: true}); err != nil || claimed {
		t.Fatalf("a claim for another compaction = %t, %v", claimed, err)
	}
	if !f.claim(t, true) || f.claim(t, true) {
		t.Fatal("a finished compaction must be recovered exactly once")
	}
}

func TestHostCompactionUnknownConversation(t *testing.T) {
	f := newRecoveryFixture(t)
	for name, err := range map[string]error{
		"open":     f.OpenHostCompaction(t.Context(), "conv_none", "auto"),
		"complete": f.CompleteHostCompaction(t.Context(), "conv_none", "auto", ""),
	} {
		if !errors.Is(err, core.ErrNotFound) {
			t.Errorf("%s: err = %v, want ErrNotFound", name, err)
		}
	}
}

func TestRecoveryCandidatesChooseMainAgentAndHumanPrompts(t *testing.T) {
	f := newRecoveryFixture(t)
	user := func(text string, origin core.Origin) {
		f.add(t, core.MessageInput{Role: core.RoleUser, Content: text, Origin: origin})
	}
	user("unknown one", core.OriginUnknown)
	user("scheduled", core.OriginAutomation)
	got, err := f.RecoveryCandidates(t.Context(), f.id, 0)
	must(t, err)
	if len(got.Prompts) != 1 || got.Prompts[0].Origin != core.OriginUnknown || got.Prompts[0].Text != "unknown one" {
		t.Fatalf("prompts without a human = %+v", got.Prompts)
	}
	user("typed", core.OriginHuman)
	user("newer, origin not known", core.OriginUnknown)
	boundary := f.add(t, core.MessageInput{Role: core.RoleAssistant, Content: "mine"})
	f.add(t, core.MessageInput{Role: core.RoleAssistant, Content: "sub", AgentID: "a"})
	f.add(t, core.MessageInput{Role: core.RoleTool, ToolName: "Bash", Content: "[tool Bash]\ninput: {\"command\":\"ls\"}\noutput: {\"error\":\"no\"}"})
	user(strings.Repeat("é", 50_000), core.OriginHuman)
	got, err = f.RecoveryCandidates(t.Context(), f.id, 0)
	must(t, err)
	if len(got.Prompts) != 4 || len([]rune(got.Prompts[0].Text)) != 20_001 || got.Prompts[1].Origin != core.OriginUnknown || got.Prompts[2].Text != "typed" {
		t.Fatalf("a newer prompt of unknown origin is hidden: %d prompts", len(got.Prompts))
	}
	if len(got.Statements) != 1 || got.Statements[0].Text != "mine" {
		t.Fatalf("statements = %+v", got.Statements)
	}
	if len(got.Tools) != 1 || got.Tools[0].Input != "{\"command\":\"ls\"}\noutput: {\"error\":\"no\"}" || got.Tools[0].Output != `{"error":"no"}` {
		t.Fatalf("tools = %+v", got.Tools)
	}
	bounded, err := f.RecoveryCandidates(t.Context(), f.id, boundary.Seq)
	must(t, err)
	if len(bounded.Prompts) != 3 || len(bounded.Tools) != 0 {
		t.Fatalf("messages after the boundary were read: %+v", bounded)
	}
}

func TestMessagesBySourceFollowsAliases(t *testing.T) {
	f := newRecoveryFixture(t)
	final := f.add(t, core.MessageInput{Role: core.RoleAssistant, Content: "done", ExternalID: "p1:final", TurnID: "p1", Slot: core.SlotTurn})
	f.add(t, core.MessageInput{Role: core.RoleAssistant, Content: "done", ExternalID: "uuid-1", TurnID: "p1", FinalSlotID: "p1:final"})
	ids, err := f.MessagesBySource(t.Context(), f.id, []string{"uuid-1", "absent"})
	if err != nil || !slices.Equal(ids, []string{final.ID}) {
		t.Fatalf("ids = %v, %v; want %s", ids, err, final.ID)
	}
}

func TestDeletingConversationRemovesRecoveryState(t *testing.T) {
	f := newRecoveryFixture(t)
	must(t, f.CompleteHostCompaction(t.Context(), f.id, "", "s"))
	f.claim(t, true, "msg_a")
	f.clock.Advance(time.Hour)
	_, err := f.DeleteConversations(t.Context(), []string{f.id}, PruneGuard{InactiveBefore: f.clock.Now()})
	must(t, err)
	left, err := queryStrings(t.Context(), f.db, "SELECT epoch FROM host_compactions UNION ALL SELECT epoch FROM recall_injections")
	if err != nil || len(left) != 0 {
		t.Fatalf("rows left = %v, %v", left, err)
	}
}

func TestRehomeMergeRecomputesCompactionBoundary(t *testing.T) {
	source, target := newRehomeFixture(t), newRehomeFixture(t)
	id := source.conversation(t, "s")
	target.conversation(t, "s")
	source.add(t, id, "s-1", 1)
	must(t, source.OpenHostCompaction(t.Context(), id, "auto"))
	target.add(t, id, "s-0", 0)
	rehome(t, source, target, false, id)
	boundary, err := queryStrings(t.Context(), target.db.SQL(), "SELECT boundary_seq FROM host_compactions")
	if err != nil || !slices.Equal(boundary, []string{"2"}) {
		t.Fatalf("boundary = %v, %v; want 2 after the merge", boundary, err)
	}
}
