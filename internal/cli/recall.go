package cli

import (
	"context"
	"slices"

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/engine"
	opencodectx "github.com/bonztm/agent-context-manager/internal/opencode"
	"github.com/bonztm/agent-context-manager/internal/privacy"
	"github.com/bonztm/agent-context-manager/internal/store"
)

// recallForHook returns the block for a prompt event, or "" as usual. The host
// keeps the text of a hook, so each item is recorded before it is shown.
func (a *app) recallForHook(ctx context.Context, sq *store.SQLite, capture agents.HookCapture, event string, limit int) (string, error) {
	request, active, err := a.recallRequest(ctx, sq, capture.Agent, capture.SessionID, capture.Messages[0].Content, limit)
	if err != nil || !active {
		return "", err
	}
	if capture.Agent == core.AgentClaude && request.State.Compaction.Epoch > 0 {
		request.Live, err = a.claudeLiveContext(ctx, sq, request.ConversationID, capture.Transcript.Path, request.State.Compaction)
		if err != nil {
			return "", err
		}
	}
	hits, err := agents.AutomaticRecall(ctx, sq, request)
	if err != nil || len(hits) == 0 || !request.PromptStored {
		return agents.RecallBlock(hits), err
	}
	return a.claimRecall(ctx, sq, request, event, hits)
}

// recallRequest loads what recall needs to know about the session. It reports
// false when the prompt or the policy rules recall out.
func (a *app) recallRequest(ctx context.Context, sq *store.SQLite, agent core.Agent, sessionID, prompt string, limit int) (agents.AutomaticRecallRequest, bool, error) {
	mode := a.policy.Mode(sessionID)
	query := agents.NewRecallQuery(prompt)
	if mode == privacy.SessionIgnore || limit == 0 || query.Empty() {
		return agents.AutomaticRecallRequest{}, false, nil
	}
	conversationID := a.conversationID(agent, sessionID)
	state, err := sq.RecallState(ctx, conversationID)
	return agents.AutomaticRecallRequest{
		Agent: agent, ConversationID: conversationID, Query: query, State: state,
		PromptStored: mode == privacy.SessionCapture && state.Prompt.ID != "",
		Limit:        limit, Now: a.clock.Now(),
	}, err == nil, err
}

// claimRecall records the hits and renders the ones that no other hook of the
// session has shown in the meantime.
func (a *app) claimRecall(ctx context.Context, sq *store.SQLite, request agents.AutomaticRecallRequest, event string, hits []agents.RecallHit) (string, error) {
	hits = agents.FitRecall(hits)
	claim := core.RecallClaim{ConversationID: request.ConversationID, Epoch: request.State.Compaction.Epoch, Event: event}
	for _, hit := range hits {
		claim.ItemIDs = append(claim.ItemIDs, hit.ID)
	}
	claimed, err := sq.ClaimRecall(ctx, claim)
	if err != nil {
		return "", err
	}
	hits = slices.DeleteFunc(hits, func(hit agents.RecallHit) bool { return !slices.Contains(claimed, hit.ID) })
	return agents.RecallBlock(hits), nil
}

// recallForOpenCode returns the block for one request. It records nothing, because
// OpenCode does not keep the edits of a request.
func (a *app) recallForOpenCode(ctx context.Context, sq *store.SQLite, input openCodeContextInput, window []engine.RenderedItem, plan opencodectx.Plan) (string, error) {
	request, active, err := a.recallRequest(ctx, sq, core.AgentOpenCode, input.SessionID, input.Prompt, agents.MaxRecallItems)
	if err != nil || !active {
		return "", err
	}
	request.Live.MessageIDs = make(map[string]bool, len(window))
	for _, item := range window {
		if item.Type == core.ContextMessage {
			request.Live.MessageIDs[item.RefID] = true
		}
	}
	if plan.RecoveryReceipt != nil {
		// The same request shows this recovery, which is not confirmed yet.
		request.State.Compaction.RecoveredAt = a.clock.Now()
		request.State.Injected = slices.Concat(request.State.Injected, plan.RecoveryReceipt.ItemIDs)
		request.Live.Texts = append(request.Live.Texts, plan.RecoveryText)
	}
	hits, err := agents.AutomaticRecall(ctx, sq, request)
	return agents.RecallBlock(hits), err
}
