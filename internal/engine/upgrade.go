package engine

import (
	"context"
	"fmt"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// maxConsecutiveFailures stops an upgrade run when the summarizer is evidently
// unavailable, instead of waiting for a timeout on every remaining node.
const maxConsecutiveFailures = 3

// UpgradeResult reports what an Upgrade pass did.
type UpgradeResult struct {
	Attempted int
	Upgraded  int
	Unchanged int // attempted, but the node was kept as it was
	Remaining int // nodes this summarizer could still upgrade
	// Stopped is true when the pass ended early after repeated failures.
	Stopped bool
	Fallbacks
}

// Merge adds the counts of another pass.
func (r *UpgradeResult) Merge(other UpgradeResult) {
	r.Attempted += other.Attempted
	r.Upgraded += other.Upgraded
	r.Unchanged += other.Unchanged
	r.Remaining += other.Remaining
	r.Stopped = r.Stopped || other.Stopped
	if r.FallbackCount == 0 {
		r.FallbackReason = other.FallbackReason
	}
	r.FallbackCount += other.FallbackCount
}

// Upgrade regenerates up to limit existing nodes of a conversation, or of every
// conversation when the ID is empty, with the configured summarizer and from
// their original messages. A node keeps its ID,
// coverage, and edges, so pointers to it stay valid. A node is replaced only by a
// strictly better kind of summary; a failed call leaves it as it was. Every node
// is committed on its own, so an interrupted run resumes where it stopped.
func (c *Compactor) Upgrade(ctx context.Context, conversationID string, limit int) (UpgradeResult, error) {
	if err := c.cfg.Validate(); err != nil {
		return UpgradeResult{}, err
	}
	target := c.summarizer.Provenance().Quality
	nodes, err := c.store.ListUpgradeCandidates(ctx, conversationID, target, limit)
	if err != nil {
		return UpgradeResult{}, err
	}
	var res UpgradeResult
	failures := 0
	for _, node := range nodes {
		made, upgraded, uErr := c.upgradeNode(ctx, node, target, &res.Fallbacks)
		if uErr != nil {
			return res, uErr
		}
		res.Attempted++
		if upgraded {
			res.Upgraded++
		} else {
			res.Unchanged++
		}
		if !made.failed {
			failures = 0
			continue
		}
		if failures++; failures == maxConsecutiveFailures {
			res.Stopped = true
			break
		}
	}
	res.Remaining, err = c.store.CountUpgradeCandidates(ctx, conversationID, target)
	return res, err
}

// PendingUpgrades reports how many existing nodes the configured summarizer could
// improve.
func (c *Compactor) PendingUpgrades(ctx context.Context, conversationID string) (int, error) {
	return c.store.CountUpgradeCandidates(ctx, conversationID, c.summarizer.Provenance().Quality)
}

func (c *Compactor) upgradeNode(ctx context.Context, node core.Summary, target core.SummaryQuality, fallbacks *Fallbacks) (madeSummary, bool, error) {
	messages, err := c.store.SourceMessages(ctx, []string{node.ID})
	if err != nil {
		return madeSummary{}, false, err
	}
	if len(messages) == 0 {
		return madeSummary{}, false, fmt.Errorf("engine: summary %s has no source messages: %w", node.ID, core.ErrNotFound)
	}
	limit, err := c.replacedTokens(ctx, node, messages)
	if err != nil {
		return madeSummary{}, false, err
	}
	made, err := c.summarizeMessages(ctx, node.Kind, node.Depth, messages, limit, fallbacks)
	if err != nil {
		return madeSummary{}, false, err
	}
	if made.provenance.Quality < target {
		return made, false, c.store.RecordUpgradeAttempt(ctx, node.ID)
	}
	upgraded, err := c.store.UpgradeSummary(ctx, core.SummaryUpgrade{
		ID: node.ID, Content: made.text, TokenCount: made.tokens, SummaryProvenance: made.provenance,
	})
	return made, upgraded, err
}

// replacedTokens is the size of what a node stands for one level down.
func (c *Compactor) replacedTokens(ctx context.Context, node core.Summary, messages []core.Message) (int, error) {
	total := 0
	if node.Kind == core.SummaryLeaf {
		for _, m := range messages {
			total += m.TokenCount
		}
		return total, nil
	}
	children, err := c.store.SummaryChildren(ctx, node.ID)
	if err != nil {
		return 0, err
	}
	for _, child := range children {
		total += child.TokenCount
	}
	return total, nil
}
