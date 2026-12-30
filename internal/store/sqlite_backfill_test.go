package store

import (
	"testing"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// Older versions appended recovered answers after the whole conversation, without
// the time at which the host produced them.
func importedAtTheEnd(t *testing.T) (*SQLite, core.Conversation) {
	t.Helper()
	sq := openTestStore(t)
	conv := mustConversation(t, sq)
	imported := eventMessage(conv, "old-final", 0)
	imported.EventAt = time.Time{}
	imported.CapturedAt, imported.Content = baseTime.AddDate(0, 2, 0), "the final answer"
	mustAppend(t, sq, conv, core.BatchInput{Messages: []core.MessageInput{
		eventMessage(conv, "e10", 10), eventMessage(conv, "e20", 20), eventMessage(conv, "e30", 30), imported,
	}})
	return sq, conv
}

func TestBackfillSortsRowsAroundAnOldImport(t *testing.T) {
	t.Parallel()
	sq, conv := importedAtTheEnd(t)
	final := eventMessage(conv, "turn-1", 15)
	final.Content = "the final answer"
	batch := core.BatchInput{Reorder: true, MatchImported: true, Messages: []core.MessageInput{
		eventMessage(conv, "e05", 5), final, eventMessage(conv, "e25", 25),
	}}
	out := mustAppend(t, sq, conv, batch)
	if out[1].Created {
		t.Fatal("the imported answer was stored a second time")
	}
	assertStored(t, sq, conv, "e05", "e10", "old-final", "e20", "e25", "e30")
	mustAppend(t, sq, conv, batch)
	assertStored(t, sq, conv, "e05", "e10", "old-final", "e20", "e25", "e30")
}

// An imported row matches one transcript entry only, so real repeats stay.
func TestBackfillKeepsRealRepeats(t *testing.T) {
	t.Parallel()
	sq, conv := importedAtTheEnd(t)
	first, second := eventMessage(conv, "turn-1", 15), eventMessage(conv, "turn-2", 25)
	first.Content, second.Content = "the final answer", "the final answer"
	mustAppend(t, sq, conv, core.BatchInput{Reorder: true, MatchImported: true, Messages: []core.MessageInput{first, second}})
	assertStored(t, sq, conv, "e10", "old-final", "e20", "turn-2", "e30")
}

func TestBackfillLeavesSummarizedRowsInPlace(t *testing.T) {
	t.Parallel()
	sq := openTestStore(t)
	conv := mustConversation(t, sq)
	out := mustAppend(t, sq, conv, core.BatchInput{Messages: []core.MessageInput{
		eventMessage(conv, "e10", 10), eventMessage(conv, "e20", 20), eventMessage(conv, "e30", 30),
	}})
	if _, err := sq.CreateLeafSummary(t.Context(), core.LeafSummaryInput{
		ConversationID: conv.ID, Content: "summary", SourceMessageIDs: []string{out[0].Message.ID, out[1].Message.ID},
		EarliestSeq: 1, LatestSeq: 2, DescendantMessageCount: 2,
	}); err != nil {
		t.Fatal(err)
	}
	mustAppend(t, sq, conv, core.BatchInput{Reorder: true, MatchImported: true, Messages: []core.MessageInput{eventMessage(conv, "e05", 5)}})
	assertStored(t, sq, conv, "e10", "e20", "e05", "e30")
}

// Two turns can end with the same words. The stored answer of one turn must not
// stand in for the missing answer of the other.
func TestBackfillNeverTakesTheAnswerOfAnotherTurn(t *testing.T) {
	t.Parallel()
	const done = "Done, all tests pass."
	stored := func(conv core.Conversation, id, turn string) core.MessageInput {
		return core.MessageInput{ConversationID: conv.ID, Role: core.RoleAssistant, Content: done, ExternalID: id, TurnID: turn}
	}
	entry := func(conv core.Conversation, turn string, second int) core.MessageInput {
		in := eventMessage(conv, "msg-"+turn, second)
		in.Content, in.TurnID, in.FinalSlotID = done, turn, turn
		return in
	}
	for name, test := range map[string]struct {
		id, turn string
		hints    []core.OriginHint
		only     bool // the transcript has no answer for the stored turn
		complete bool
	}{
		"hook answer with its turn":   {id: "turn-b", turn: "turn-b", complete: true},
		"older answer without a turn": {id: "turn-b", complete: true},
		"turn without an answer":      {id: "turn-b", hints: []core.OriginHint{{TurnID: "turn-b"}}, only: true, complete: true},
		"incomplete transcripts":      {id: "turn-x", only: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sq := openTestStore(t)
			conv := mustConversation(t, sq)
			mustAppend(t, sq, conv, core.BatchInput{Messages: []core.MessageInput{stored(conv, test.id, test.turn)}})
			entries := []core.MessageInput{entry(conv, "turn-a", 1)}
			if !test.only {
				entries = append(entries, entry(conv, "turn-b", 9))
			}
			out := mustAppend(t, sq, conv, core.BatchInput{Reorder: true, MatchImported: test.complete, Messages: entries, OriginHints: test.hints})
			if !out[0].Created {
				t.Fatal("the answer of turn A was lost")
			}
			if len(out) == 2 && out[1].Created {
				t.Fatal("the answer of turn B was stored twice")
			}
		})
	}
}
