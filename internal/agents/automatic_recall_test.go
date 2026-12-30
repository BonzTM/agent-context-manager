package agents

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// recallStore is a history of messages and one summary that covers some of them.
type recallStore struct {
	AutomaticRecallStore
	messages []core.Message
	live     []core.Message
	summary  core.Summary
	covered  []string
	injected []string
	failure  error
}

func (s recallStore) TermStats(_ context.Context, terms []string) (core.TermStats, error) {
	stats := core.TermStats{Documents: 100, Frequency: make(map[string]int64)}
	for _, term := range terms {
		stats.Frequency[term] = 5
	}
	return stats, s.failure
}

func (s recallStore) SearchOutside(context.Context, core.SearchQuery, core.LiveScope) ([]core.SearchHit, error) {
	return searchHits(s.messages), nil
}

func (s recallStore) SearchMessages(context.Context, core.SearchQuery) ([]core.SearchHit, error) {
	return searchHits(s.live), nil
}

func searchHits(messages []core.Message) []core.SearchHit {
	hits := make([]core.SearchHit, 0, len(messages))
	for _, message := range messages {
		message.CreatedAt, message.Seq = recallNow, 1
		hits = append(hits, core.SearchHit{Message: message})
	}
	return hits
}

func (s recallStore) SearchSummaries(context.Context, core.SearchQuery) ([]core.SummaryHit, error) {
	if s.summary.ID == "" {
		return nil, nil
	}
	s.summary.CreatedAt = recallNow
	return []core.SummaryHit{{Summary: s.summary}}, nil
}

func (s recallStore) CoveredMessages(_ context.Context, summaryID string, ids []string) ([]string, error) {
	if summaryID != "sum_1" {
		return nil, nil
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !slices.Contains(s.covered, id) }), nil
}

func (s recallStore) InjectedTexts(context.Context, string, int64) ([]string, error) {
	return s.injected, nil
}

func TestAutomaticRecallShowsNothingTwice(t *testing.T) {
	source := core.Message{ID: "msg_1", Role: core.RoleAssistant, Content: "The zircon quota is forty tenants, which is the limit of the shard and never changes."}
	summary := core.Summary{ID: "sum_1", ConversationID: "other", Content: "They discussed the zircon quota and settled on a number."}
	copied := core.Message{ID: "msg_2", Role: core.RoleAssistant, Content: source.Content}
	for name, test := range map[string]struct {
		store    recallStore
		injected []string
		live     LiveContext
		want     string
	}{
		"message and unrelated summary":  {store: recallStore{messages: []core.Message{source}, summary: summary}, want: "msg_1,sum_1"},
		"summary of the shown message":   {store: recallStore{messages: []core.Message{source}, summary: summary, covered: []string{"msg_1"}}, want: "msg_1"},
		"source of an injected summary":  {store: recallStore{messages: []core.Message{source}, covered: []string{"msg_1"}, injected: []string{summary.Content}}, injected: []string{"sum_1"}},
		"summary of an injected message": {store: recallStore{summary: summary, covered: []string{"msg_1"}, injected: []string{source.Content}}, injected: []string{"msg_1"}},
		"injected before":                {store: recallStore{messages: []core.Message{source}}, injected: []string{"msg_1"}},
		"equal text in two messages":     {store: recallStore{messages: []core.Message{source, copied}}, want: "msg_1"},
		"text of an earlier injection":   {store: recallStore{messages: []core.Message{copied}, injected: []string{source.Content}}, injected: []string{"msg_1"}},
		"text of a live message":         {store: recallStore{messages: []core.Message{source}, live: []core.Message{copied}}},
		"text in the host summary":       {store: recallStore{messages: []core.Message{source}}, live: LiveContext{Summary: "So far: " + source.Content}},
	} {
		request := AutomaticRecallRequest{
			Agent: core.AgentClaude, ConversationID: "current", Query: NewRecallQuery("What is the zircon quota?"),
			State: core.RecallState{Injected: test.injected}, Live: test.live, Limit: 10, Now: recallNow,
		}
		hits, err := AutomaticRecall(t.Context(), test.store, request)
		if err != nil {
			t.Fatal(err)
		}
		if got := rankedIDs(hits); got != test.want {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
	}
}

func TestAutomaticRecallReportsFailures(t *testing.T) {
	failure := errors.New("disk gone")
	request := AutomaticRecallRequest{Query: NewRecallQuery("zircon quota"), Limit: 1}
	if _, err := AutomaticRecall(t.Context(), recallStore{failure: failure}, request); !errors.Is(err, failure) {
		t.Fatalf("error = %v", err)
	}
	request.Limit = -1
	if _, err := AutomaticRecall(t.Context(), recallStore{}, request); err == nil {
		t.Fatal("a negative limit was accepted")
	}
	request.Limit = 0
	if hits, err := AutomaticRecall(t.Context(), recallStore{failure: failure}, request); err != nil || hits != nil {
		t.Fatalf("recall is off, but %v, %v", hits, err)
	}
}
