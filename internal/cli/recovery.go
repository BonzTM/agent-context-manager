package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/core"
	opencodectx "github.com/bonztm/agent-context-manager/internal/opencode"
	"github.com/bonztm/agent-context-manager/internal/privacy"
	"github.com/bonztm/agent-context-manager/internal/store"
	"github.com/bonztm/agent-context-manager/internal/tokens"
)

const (
	maxHostSummaryBytes = 256 << 10
	// transcriptLag accepts a compaction entry stamped slightly before the hook.
	transcriptLag = 2 * time.Second
	// unknownStart is how old a compaction in the transcript may be when no hook
	// reported its start.
	unknownStart = 15 * time.Minute
	// maxReceiptItems is more than any recovery block can quote.
	maxReceiptItems = 256
)

// handleCompaction runs the three events around a host compaction. A compaction
// inside a subagent is not recorded, because the state belongs to the main agent.
func (a *app) handleCompaction(ctx context.Context, event string, capture agents.HookCapture, receivedAt time.Time) (string, error) {
	if capture.SessionID == "" || capture.Agent == core.AgentAntigravity {
		return "", nil
	}
	mode := a.policy.Mode(capture.SessionID)
	record := mode == privacy.SessionCapture && !capture.FromSubagent
	var output string
	var err error
	switch event {
	case agents.EventPreCompact:
		if record {
			err = a.withStore(ctx, func(sq *store.SQLite) error { return a.openCompaction(ctx, sq, capture, receivedAt) })
		}
		if err == nil && mode != privacy.SessionIgnore && agents.GuidesCompaction(capture.Agent) {
			output = agents.CompactionGuidance
		}
	case agents.EventPostCompact:
		if record {
			err = a.withStore(ctx, func(sq *store.SQLite) error { return a.completeCompaction(ctx, sq, capture) })
		}
	case agents.EventSessionStart:
		if !record || capture.SessionSource != agents.SourceCompact || !a.databaseExists() {
			return "", nil
		}
		err = a.withStore(ctx, func(sq *store.SQLite) (rErr error) {
			output, rErr = a.recoverSession(ctx, sq, capture, receivedAt)
			return rErr
		})
	}
	return output, err
}

func (a *app) withStore(ctx context.Context, work func(*store.SQLite) error) error {
	sq, db, err := a.newStore(ctx)
	if err != nil {
		return hookFailure{stage: "store", err: err}
	}
	defer func() { _ = db.Close() }()
	if err := work(sq); err != nil && !errors.Is(err, core.ErrNotFound) {
		return hookFailure{stage: "recovery", err: err}
	}
	return nil // without a stored conversation there is nothing to recover
}

func (a *app) databaseExists() bool {
	_, err := os.Stat(a.cfg.DBPath)
	return err == nil
}

// conversationID derives the ID under which capture stored the session.
func (a *app) conversationID(agent core.Agent, sessionID string) string {
	redacted, _ := a.policy.RedactIdentifier(sessionID)
	return core.DeriveConversationID(agent, redacted)
}

// openCompaction stores the latest turn first, so the boundary covers it.
func (a *app) openCompaction(ctx context.Context, sq *store.SQLite, capture agents.HookCapture, receivedAt time.Time) error {
	a.catchUp(ctx, sq, capture, receivedAt)
	return sq.OpenHostCompaction(ctx, a.conversationID(capture.Agent, capture.SessionID), capture.CompactTrigger)
}

// catchUp stores new transcript text and reports false when more of it remains. A
// failure costs only the newest text.
func (a *app) catchUp(ctx context.Context, sq *store.SQLite, capture agents.HookCapture, receivedAt time.Time) bool {
	_, caughtUp, err := a.ingestHook(ctx, sq, capture, receivedAt)
	if err != nil {
		a.logger.Warn("transcript catch-up failed", "session", capture.SessionID, "error", err)
	}
	return caughtUp
}

func (a *app) completeCompaction(ctx context.Context, sq *store.SQLite, capture agents.HookCapture) error {
	summary, err := a.permittedSummary(capture)
	if err != nil {
		return err
	}
	return sq.CompleteHostCompaction(ctx, a.conversationID(capture.Agent, capture.SessionID), capture.CompactTrigger, summary)
}

// permittedSummary applies the capture policy to the host's summary, which can
// repeat anything from the conversation. An excluded summary becomes empty.
func (a *app) permittedSummary(capture agents.HookCapture) (string, error) {
	request, decision, err := a.policy.Apply(core.IngestRequest{
		Agent: capture.Agent, SessionID: capture.SessionID,
		Messages: []core.IngestMessage{{Role: core.RoleAssistant, Content: capture.CompactSummary}},
	})
	if err != nil {
		return "", fmt.Errorf("apply privacy policy to host summary: %w", err)
	}
	a.recordFailedRedaction(capture.Agent, agents.EventPostCompact, decision.MessagesFailed)
	if len(request.Messages) == 0 {
		return "", nil
	}
	summary := request.Messages[0].Content
	if len(summary) > maxHostSummaryBytes {
		summary = strings.ToValidUTF8(summary[:maxHostSummaryBytes], "")
	}
	return summary, nil
}

// recoverSession returns the hook output for a session that was just compacted.
func (a *app) recoverSession(ctx context.Context, sq *store.SQLite, capture agents.HookCapture, receivedAt time.Time) (string, error) {
	caughtUp := a.catchUp(ctx, sq, capture, receivedAt)
	conversationID := a.conversationID(capture.Agent, capture.SessionID)
	compaction, pending, err := sq.PendingRecovery(ctx, conversationID, false)
	if err != nil || !pending {
		return "", err
	}
	live := agents.LiveContext{Summary: compaction.Summary}
	if capture.Agent == core.AgentClaude {
		if live, err = a.claudeLiveContext(ctx, sq, conversationID, capture.Transcript.Path, compaction); err != nil {
			return "", err
		}
	}
	live.CatchingUp, live.Epoch = !caughtUp, compaction.Epoch
	block, err := a.claimRecovery(ctx, sq, capture.Agent, live, core.RecoveryClaim{
		ConversationID: conversationID, Event: agents.EventSessionStart,
	})
	if err != nil || block == "" {
		return "", err
	}
	output, err := agents.AdditionalContextJSONForAgent(capture.Agent, agents.EventSessionStart, block)
	return string(output), err
}

// claudeLiveContext completes the stored summary with what the transcript says
// about the messages that Claude Code kept. It never waits for the transcript.
func (a *app) claudeLiveContext(ctx context.Context, sq *store.SQLite, conversationID, transcript string, compaction core.HostCompaction) (agents.LiveContext, error) {
	live := agents.LiveContext{Summary: compaction.Summary, TailUnknown: true}
	since := a.clock.Now().Add(-unknownStart)
	if compaction.Epoch > 0 {
		since = time.UnixMilli(compaction.Epoch).Add(-transcriptLag)
	}
	tail, err := agents.ReadCompactionTail(transcript, since)
	if err != nil {
		a.logger.Debug("compaction not read from transcript", "error", err)
		return live, nil
	}
	if !tail.Found {
		return live, nil
	}
	live.TailUnknown, live.Texts = false, tail.Texts
	if live.Summary == "" {
		live.Summary = tail.Summary
	}
	ids, err := sq.MessagesBySource(ctx, conversationID, tail.PreservedIDs)
	live.MessageIDs = setOf(ids)
	return live, err
}

// recoverOpenCode returns the block for a request after a compaction. It is not
// marked as delivered here: the plugin can still discard the plan or time out. The
// plugin repeats the text for the rest of the turn, because OpenCode does not keep
// edits of a request.
func (a *app) recoverOpenCode(ctx context.Context, sq *store.SQLite, input openCodeContextInput) (string, *opencodectx.RecoveryReceipt, error) {
	conversationID := a.conversationID(core.AgentOpenCode, input.SessionID)
	compaction, pending, err := sq.PendingRecovery(ctx, conversationID, true)
	if err != nil || !pending {
		return "", nil, err
	}
	live := agents.LiveContext{Summary: compaction.Summary, ExternalIDs: setOf(input.LiveMessageIDs)}
	block, err := buildRecovery(ctx, sq, core.AgentOpenCode, conversationID, live, compaction.BoundarySeq)
	if err != nil || block.Text == "" {
		return "", nil, err
	}
	return block.Text, &opencodectx.RecoveryReceipt{Epoch: compaction.Epoch, ItemIDs: block.ItemIDs}, nil
}

// confirmOpenCodeRecovery records a recovery that the plugin put into a request.
func (a *app) confirmOpenCodeRecovery(ctx context.Context, input openCodeContextInput) error {
	receipt := input.RecoveryReceipt
	if receipt.Epoch <= 0 || len(receipt.ItemIDs) > maxReceiptItems || a.policy.Mode(input.SessionID) != privacy.SessionCapture {
		return errors.New("opencode-context: invalid recovery receipt")
	}
	return a.withStore(ctx, func(sq *store.SQLite) error {
		_, err := sq.ClaimRecovery(ctx, core.RecoveryClaim{
			ConversationID: a.conversationID(core.AgentOpenCode, input.SessionID), Epoch: receipt.Epoch,
			Event: "context", ItemIDs: receipt.ItemIDs, CompletedOnly: true,
		})
		return err
	})
}

func buildRecovery(ctx context.Context, sq *store.SQLite, agent core.Agent, conversationID string, live agents.LiveContext, maxSeq int64) (agents.RecoveryBlock, error) {
	candidates, err := sq.RecoveryCandidates(ctx, conversationID, maxSeq)
	if err != nil {
		return agents.RecoveryBlock{}, err
	}
	return agents.BuildRecovery(agent, candidates, live, tokens.Heuristic{}.Count), nil
}

// claimRecovery builds the block and returns it only if this process is the one
// that marks the compaction as recovered.
func (a *app) claimRecovery(ctx context.Context, sq *store.SQLite, agent core.Agent, live agents.LiveContext, claim core.RecoveryClaim) (string, error) {
	block, err := buildRecovery(ctx, sq, agent, claim.ConversationID, live, 0)
	if err != nil || block.Text == "" {
		return "", err
	}
	claim.ItemIDs = block.ItemIDs
	if live.CatchingUp {
		claim.Epoch = live.Epoch
		return showPartRecovery(ctx, sq, claim, block.Text)
	}
	claimed, err := sq.ClaimRecovery(ctx, claim)
	if err != nil || !claimed {
		return "", err
	}
	return block.Text, nil
}

// showPartRecovery leaves the compaction pending, so that a later SessionStart event
// can still bring the complete block. Recording the items keeps a repeated event
// from showing the same part again, and recall from repeating it.
func showPartRecovery(ctx context.Context, sq *store.SQLite, claim core.RecoveryClaim, text string) (string, error) {
	added, err := sq.ClaimRecall(ctx, core.RecallClaim{
		ConversationID: claim.ConversationID, Epoch: claim.Epoch, Event: claim.Event, ItemIDs: claim.ItemIDs,
	})
	if err != nil || len(added) == 0 {
		return "", err
	}
	return text, nil
}

func setOf(ids []string) map[string]bool {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}
