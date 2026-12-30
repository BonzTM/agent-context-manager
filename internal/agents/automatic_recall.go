package agents

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

const (
	recallMessageCandidates = 40
	recallSummaryCandidates = 10
	recallLiveCandidates    = 20
	// summaryIDPrefix starts every ID of core.DeriveSummaryID.
	summaryIDPrefix = "sum_"
)

// AutomaticRecallStore is the bounded retrieval surface used by host adapters.
type AutomaticRecallStore interface {
	TermStats(ctx context.Context, terms []string) (core.TermStats, error)
	SearchOutside(ctx context.Context, query core.SearchQuery, live core.LiveScope) ([]core.SearchHit, error)
	SearchMessages(ctx context.Context, query core.SearchQuery) ([]core.SearchHit, error)
	SearchSummaries(ctx context.Context, query core.SearchQuery) ([]core.SummaryHit, error)
	CoveredMessages(ctx context.Context, summaryID string, messageIDs []string) ([]string, error)
	InjectedTexts(ctx context.Context, conversationID string, epoch int64) ([]string, error)
	TailStart(ctx context.Context, conversationID string, maxSeq int64, count int) (int64, error)
}

// AutomaticRecallRequest supplies all policy and time inputs explicitly.
type AutomaticRecallRequest struct {
	Agent          core.Agent
	ConversationID string
	Query          RecallQuery
	State          core.RecallState
	// Live describes what the host still shows beside the messages after its last
	// compaction.
	Live LiveContext
	// PromptStored says that the prompt itself is among the searchable messages.
	PromptStored bool
	Limit        int
	Now          time.Time
}

// AutomaticRecall returns what the history adds to a prompt, best first. No result
// is the normal case.
func AutomaticRecall(ctx context.Context, store AutomaticRecallStore, request AutomaticRecallRequest) ([]RecallHit, error) {
	if request.Limit < 0 {
		return nil, errors.New("agents: invalid automatic recall limit")
	}
	if request.Limit == 0 || request.Query.Empty() || request.State.Prompt.Origin == core.OriginAutomation {
		return nil, nil
	}
	r := recall{store: store, AutomaticRecallRequest: request}
	if !r.keepsInjections() {
		r.State.Injected = nil
	}
	if err := r.weigh(ctx); err != nil {
		return nil, err
	}
	live, err := r.liveScope(ctx)
	if err != nil {
		return nil, err
	}
	hits, err := r.candidates(ctx, live)
	if err != nil || len(rankRecall(hits, r.Query, r.ConversationID, r.Now)) == 0 {
		return nil, err
	}
	present, err := r.present(ctx, live)
	if err != nil {
		return nil, err
	}
	ranked := rankRecall(append(hits, present...), r.Query, r.ConversationID, r.Now)
	return r.choose(ctx, ranked, present)
}

// recall is one run of the pipeline.
type recall struct {
	store AutomaticRecallStore
	AutomaticRecallRequest
}

// keepsInjections reports whether the context still holds the earlier injections.
// OpenCode drops them after each request. There only a recovery block counts, which
// the plugin repeats until the next prompt.
func (r *recall) keepsInjections() bool {
	return r.Agent != core.AgentOpenCode || r.State.Compaction.RecoveredAt.After(r.State.Prompt.CreatedAt)
}

func (r *recall) weigh(ctx context.Context) error {
	stats, err := r.store.TermStats(ctx, r.Query.searchTerms())
	if err != nil {
		return fmt.Errorf("agents: weigh terms: %w", err)
	}
	own := int64(0)
	if r.PromptStored {
		own = 1
	}
	r.Query = r.Query.weigh(stats, own)
	return nil
}

// liveScope decides which messages of the session the model still sees. Rows of a
// subagent count like the others: its conclusion reached the main agent as a tool
// result, and what led to it is replaced by that conclusion. A resumed session is
// restored by its host, so it needs no exception.
func (r *recall) liveScope(ctx context.Context) (core.LiveScope, error) {
	scope := core.LiveScope{ConversationID: r.ConversationID, IDs: sortedKeys(r.Live.MessageIDs)}
	boundary := r.State.Compaction.BoundarySeq
	switch {
	case r.Agent == core.AgentOpenCode:
		// acm itself replaces older messages here, so the caller names the rest.
		start, err := r.store.TailStart(ctx, r.ConversationID, 0, assumedTail)
		if err != nil {
			return scope, fmt.Errorf("agents: find live tail: %w", err)
		}
		if prompt := r.State.Prompt.Seq; prompt > 0 {
			start = min(start, prompt)
		}
		scope.AfterSeq = max(start-1, 0)
	case r.State.Compaction.Epoch == 0:
		scope.AfterSeq = 0
	case r.Agent == core.AgentCodex:
		scope.AfterSeq, scope.Role = boundary, core.RoleUser
	default:
		scope.AfterSeq = boundary
		if !r.Live.TailUnknown {
			break
		}
		start, err := r.store.TailStart(ctx, r.ConversationID, boundary, assumedTail)
		if err != nil {
			return scope, fmt.Errorf("agents: find preserved tail: %w", err)
		}
		if start > 0 {
			scope.AfterSeq = start - 1
		}
	}
	return scope, nil
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func (r *recall) candidates(ctx context.Context, live core.LiveScope) ([]RecallHit, error) {
	query := core.SearchQuery{Text: r.Query.searchText(), Limit: recallMessageCandidates, Any: true, TalkOnly: true}
	messages, err := r.store.SearchOutside(ctx, query, live)
	if err != nil {
		return nil, fmt.Errorf("agents: search messages: %w", err)
	}
	query.Limit = recallSummaryCandidates
	summaries, err := r.store.SearchSummaries(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("agents: search summaries: %w", err)
	}
	summaries = slices.DeleteFunc(summaries, func(hit core.SummaryHit) bool { return r.showsSummary(hit, live) })
	return append(messageRecallHits(messages), summaryRecallHits(summaries)...), nil
}

// showsSummary reports whether a summary repeats something live. On Codex every
// summary of the session can quote a user message, and those stay in the context.
func (r *recall) showsSummary(hit core.SummaryHit, live core.LiveScope) bool {
	if hit.Summary.ConversationID != r.ConversationID {
		return false
	}
	return hit.Summary.LatestSeq > live.AfterSeq || live.Role != "" || (r.Agent == core.AgentOpenCode && hit.Active)
}

// present finds what the context already says about the subject.
func (r *recall) present(ctx context.Context, live core.LiveScope) ([]RecallHit, error) {
	hits, err := r.store.SearchMessages(ctx, core.SearchQuery{
		Text: r.Query.searchText(), ConversationID: r.ConversationID, Limit: recallLiveCandidates, Any: true, TalkOnly: true,
	})
	if err != nil {
		return nil, fmt.Errorf("agents: search live messages: %w", err)
	}
	hits = slices.DeleteFunc(hits, func(hit core.SearchHit) bool {
		message := hit.Message
		isLive := message.Seq > live.AfterSeq || message.Role == live.Role || slices.Contains(live.IDs, message.ID)
		return !isLive || message.ID == r.State.Prompt.ID
	})
	present := messageRecallHits(hits)
	for i := range present {
		present[i].Present = true
	}
	return present, nil
}

// choose takes the best hits. A hit that the model already has uses up a place,
// so that a repeated question does not bring in weaker and weaker matches.
func (r *recall) choose(ctx context.Context, ranked, present []RecallHit) ([]RecallHit, error) {
	texts := append([]string{r.Live.Summary}, r.Live.Texts...)
	if len(r.State.Injected) > 0 {
		injected, err := r.store.InjectedTexts(ctx, r.ConversationID, r.State.Compaction.Epoch)
		if err != nil {
			return nil, fmt.Errorf("agents: load earlier injections: %w", err)
		}
		texts = append(texts, injected...)
	}
	for _, hit := range present {
		texts = append(texts, hit.Content)
	}
	known := newReferences(texts)
	var places, chosen []RecallHit
	for _, hit := range ranked {
		if len(places) == min(r.Limit, MaxRecallItems) {
			break
		}
		if slices.ContainsFunc(places, hit.supersededBy) {
			continue
		}
		duplicate, err := r.duplicates(ctx, hit, places)
		if err != nil {
			return nil, err
		}
		if duplicate {
			continue
		}
		places = append(places, hit)
		if hit.Present || slices.Contains(r.State.Injected, hit.ID) || repeats(hit.passage.text, known) {
			continue
		}
		known = append(known, newReferences([]string{hit.passage.text})...)
		chosen = append(chosen, hit)
	}
	return chosen, nil
}

// duplicates reports whether a summary and one of its own sources would both be
// shown, now or in an earlier injection. At most one summary is shown.
func (r *recall) duplicates(ctx context.Context, hit RecallHit, places []RecallHit) (bool, error) {
	shown := slices.Clone(r.State.Injected)
	var summaries []string
	for _, place := range places {
		shown = append(shown, place.ID)
		if place.Kind == RecallSummary {
			summaries = append(summaries, place.ID)
		}
	}
	if hit.Kind == RecallSummary {
		if len(summaries) > 0 {
			return true, nil
		}
		covered, err := r.store.CoveredMessages(ctx, hit.ID, shown)
		return len(covered) > 0, err
	}
	for _, id := range shown {
		if id == hit.ID || !strings.HasPrefix(id, summaryIDPrefix) {
			continue
		}
		covered, err := r.store.CoveredMessages(ctx, id, []string{hit.ID})
		if err != nil || len(covered) > 0 {
			return true, err
		}
	}
	return false, nil
}
