package store

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/testutil"
)

func appendTo(t *testing.T, sq *SQLite, in core.MessageInput) core.Message {
	t.Helper()
	message, _, err := sq.AppendMessage(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	return message
}

// The search must skip live messages before it applies the limit, in the old and
// in the new index.
func TestSearchOutsideSkipsLiveMessages(t *testing.T) {
	sq, _ := openStore(t, newLegacyDatabase(t))
	current, err := sq.EnsureConversation(t.Context(), core.ConversationInput{Agent: core.AgentCodex, SessionID: "current"})
	if err != nil {
		t.Fatal(err)
	}
	add := func(conversation string, role core.Role, content string) core.Message {
		return appendTo(t, sq, core.MessageInput{ConversationID: conversation, Role: role, Content: content, ExternalID: content})
	}
	older := add(legacyConversation, core.RoleAssistant, "zircon in another session with many more words around it than the others")
	first := add(current.ID, core.RoleAssistant, "zircon first")
	user := add(current.ID, core.RoleUser, "zircon question")
	last := add(current.ID, core.RoleAssistant, "zircon last")
	add(legacyConversation, core.RoleTool, "zircon tool output")

	check := func(t *testing.T) {
		t.Helper()
		for name, test := range map[string]struct {
			live core.LiveScope
			want []string
		}{
			"complete session":  {core.LiveScope{ConversationID: current.ID}, []string{older.ID}},
			"after a boundary":  {core.LiveScope{ConversationID: current.ID, AfterSeq: user.Seq}, []string{older.ID, first.ID, user.ID}},
			"boundary and role": {core.LiveScope{ConversationID: current.ID, AfterSeq: user.Seq, Role: core.RoleUser}, []string{older.ID, first.ID}},
			"boundary and ids":  {core.LiveScope{ConversationID: current.ID, AfterSeq: last.Seq, IDs: []string{first.ID, user.ID}}, []string{older.ID, last.ID}},
			"unknown session":   {core.LiveScope{ConversationID: "conv_none"}, []string{older.ID, first.ID, user.ID, last.ID}},
		} {
			hits, err := sq.SearchOutside(t.Context(), core.SearchQuery{Text: "zircon", Any: true, Limit: 10}, test.live)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, hit := range hits {
				got = append(got, hit.Message.ID)
			}
			slices.Sort(got)
			slices.Sort(test.want)
			if !slices.Equal(got, test.want) {
				t.Errorf("%s: got %v, want %v", name, got, test.want)
			}
		}
		hits, err := sq.SearchOutside(t.Context(), core.SearchQuery{Text: "zircon", Any: true, Limit: 1}, core.LiveScope{ConversationID: current.ID})
		if err != nil || len(hits) != 1 || hits[0].Message.ID != older.ID {
			t.Errorf("the live messages used up the limit: %v, %v", hits, err)
		}
	}
	t.Run("pending", check)
	finishUpgrade(t, sq)
	t.Run("ready", check)
}

func TestRecallStateFollowsFinishedCompactions(t *testing.T) {
	f := newRecoveryFixture(t)
	state := func() core.RecallState {
		t.Helper()
		got, err := f.RecallState(t.Context(), f.id)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := state(); got.Compaction.Epoch != 0 || got.Prompt.ID != "" || got.Injected != nil {
		t.Fatalf("empty session = %+v", got)
	}
	prompt := f.add(t, core.MessageInput{Role: core.RoleUser, Content: "prompt", Origin: core.OriginAutomation})
	f.add(t, core.MessageInput{Role: core.RoleUser, Content: "task", AgentID: "sub"})
	if got := state().Prompt; got.ID != prompt.ID || got.Origin != core.OriginAutomation {
		t.Fatalf("prompt = %+v, want the one of the main agent", got)
	}
	if _, err := f.ClaimRecall(t.Context(), core.RecallClaim{ConversationID: f.id, Event: "e", ItemIDs: []string{"msg_a"}}); err != nil {
		t.Fatal(err)
	}
	if err := f.OpenHostCompaction(t.Context(), f.id, "auto"); err != nil {
		t.Fatal(err)
	}
	if got := state(); got.Compaction.Epoch != 0 || !slices.Equal(got.Injected, []string{"msg_a"}) {
		t.Fatalf("an unfinished compaction counted: %+v", got)
	}
	f.clock.Advance(time.Second)
	if err := f.CompleteHostCompaction(t.Context(), f.id, "auto", "summary"); err != nil {
		t.Fatal(err)
	}
	if got := state(); got.Compaction.Epoch == 0 || got.Compaction.BoundarySeq != 2 || len(got.Injected) != 0 {
		t.Fatalf("finished compaction = %+v", got)
	}
}

func TestClaimRecallGivesEachItemOnce(t *testing.T) {
	f := newRecoveryFixture(t)
	message := f.add(t, core.MessageInput{Role: core.RoleUser, Content: "stored text"})
	claim := core.RecallClaim{ConversationID: f.id, Event: "UserPromptSubmit", ItemIDs: []string{message.ID, "sum_gone"}}
	var mu sync.Mutex
	var claimed []string
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			ids, err := f.ClaimRecall(t.Context(), claim)
			mu.Lock()
			defer mu.Unlock()
			claimed = append(claimed, ids...)
			if err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	slices.Sort(claimed)
	if !slices.Equal(claimed, []string{message.ID, "sum_gone"}) {
		t.Fatalf("claimed = %v", claimed)
	}
	if texts, err := f.InjectedTexts(t.Context(), f.id, 0); err != nil || !slices.Equal(texts, []string{"stored text"}) {
		t.Fatalf("texts = %v, %v", texts, err)
	}
	claim.Epoch = 7
	if ids, err := f.ClaimRecall(t.Context(), claim); err != nil || len(ids) != 2 {
		t.Fatalf("new context window: %v, %v", ids, err)
	}
	claim.ConversationID = "conv_none"
	if _, err := f.ClaimRecall(t.Context(), claim); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown session: %v", err)
	}
}

func TestTailStartCountsTheMainAgent(t *testing.T) {
	f := newRecoveryFixture(t)
	for _, agent := range []string{"", "", "sub", "sub", "", "sub"} {
		f.add(t, core.MessageInput{Role: core.RoleAssistant, Content: strings.Repeat("x", f.n+1), AgentID: agent})
	}
	for name, test := range map[string]struct {
		maxSeq int64
		count  int
		want   int64
	}{"newest": {0, 2, 2}, "up to a boundary": {4, 1, 2}, "more than there are": {0, 9, 1}, "before the first": {-1, 3, 0}} {
		if got, err := f.TailStart(t.Context(), f.id, test.maxSeq, test.count); err != nil || got != test.want {
			t.Errorf("%s: %d, %v, want %d", name, got, err, test.want)
		}
	}
}

func TestCoveredMessagesWalksTheTree(t *testing.T) {
	f := newRecoveryFixture(t)
	first := f.add(t, core.MessageInput{Role: core.RoleUser, Content: "one"})
	second := f.add(t, core.MessageInput{Role: core.RoleUser, Content: "two"})
	leaf, err := f.CreateLeafSummary(t.Context(), core.LeafSummaryInput{
		ConversationID: f.id, Content: "leaf", TokenCount: 1, SourceMessageIDs: []string{first.ID}, EarliestSeq: 1, LatestSeq: 1, DescendantMessageCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	root, err := f.CreateCondensedSummary(t.Context(), core.CondensedSummaryInput{
		ConversationID: f.id, Depth: 1, Content: "root", TokenCount: 1, ChildSummaryIDs: []string{leaf.ID}, EarliestSeq: 1, LatestSeq: 1, DescendantMessageCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	covered, err := f.CoveredMessages(t.Context(), root.ID, []string{second.ID, first.ID})
	if err != nil || !slices.Equal(covered, []string{first.ID}) {
		t.Fatalf("covered = %v, %v", covered, err)
	}
	if covered, err := f.CoveredMessages(t.Context(), root.ID, nil); err != nil || len(covered) != 0 {
		t.Fatalf("no messages: %v, %v", covered, err)
	}
}

var _ core.Clock = (*testutil.FakeClock)(nil)
