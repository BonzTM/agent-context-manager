// Package engine implements the LCM compaction loop and active-window assembly
// over the store. It realizes the Voltropy paper's mechanics: a two-threshold
// budget, leaf+condensed summarization into a DAG, an escalating size-guarded
// summarizer, a protected fresh tail, and large-file offload — all deterministic
// and engine-owned, with lossless pointers preserved so any summary can be
// expanded back to its source.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// Store is the persistence surface the engine needs. It is a consumer-defined
// interface; *store.SQLite satisfies it.
type Store interface {
	WindowEntries(ctx context.Context, conversationID string) ([]core.WindowEntry, error)
	MessagesByID(ctx context.Context, ids []string) ([]core.Message, error)
	SummariesByID(ctx context.Context, ids []string) ([]core.Summary, error)
	SourceMessages(ctx context.Context, summaryIDs []string) ([]core.Message, error)
	GetSummary(ctx context.Context, id string) (core.Summary, error)
	CreateLeafSummary(ctx context.Context, in core.LeafSummaryInput) (core.Summary, error)
	CreateCondensedSummary(ctx context.Context, in core.CondensedSummaryInput) (core.Summary, error)
	SummaryMessages(ctx context.Context, summaryID string) ([]core.Message, error)
	SummaryChildren(ctx context.Context, summaryID string) ([]core.Summary, error)
	MarkSummaryExpanded(ctx context.Context, summaryID string) error
	ReplaceContextItems(ctx context.Context, conversationID string, items []core.ContextItem) error
	CreateLargeFile(ctx context.Context, lf core.LargeFile) (core.LargeFile, error)
	GetLargeFile(ctx context.Context, id string) (core.LargeFile, error)
	ListUpgradeCandidates(ctx context.Context, conversationID string, target core.SummaryQuality, limit int) ([]core.Summary, error)
	ListUnknownSummaries(ctx context.Context, conversationID string) ([]string, error)
	ClassifySummary(ctx context.Context, summaryID string, provenance core.SummaryProvenance) error
	CountUpgradeCandidates(ctx context.Context, conversationID string, target core.SummaryQuality) (int, error)
	UpgradeSummary(ctx context.Context, in core.SummaryUpgrade) (bool, error)
	RecordUpgradeAttempt(ctx context.Context, summaryID string) error
}

// Config tunes the compaction loop. Defaults come from DefaultConfig; fractions
// are of ModelContextTokens.
type Config struct {
	ModelContextTokens    int
	SoftFraction          float64 // begin compacting above this
	HardFraction          float64 // warn when a finished pass is still above this
	FreshTailMessages     int     // most recent conversational messages kept raw
	FreshTailTokens       int     // minimum recent conversational tokens kept raw
	LeafChunkTokens       int     // max source tokens folded into one leaf
	LeafTargetTokens      int     // target size of a leaf summary
	CondensedTargetTokens int     // target size of a condensed summary
	CondenseFanout        int     // condense once this many same-depth summaries stack up
	CondenseChunkTokens   int     // max source tokens folded into one condensed summary
	MaxDepth              int     // deepest condensed level
	TruncateTokens        int     // deterministic fallback truncation (Algorithm 3, level 3)
	LargeFileThreshold    int     // message token count above which content is offloaded
	MaxIterations         int     // safety bound on the loop
}

// DefaultConfig returns sensible defaults tuned for a ~200K-token model window.
func DefaultConfig() Config {
	return Config{
		ModelContextTokens:    200_000,
		SoftFraction:          0.6,
		HardFraction:          0.8,
		FreshTailMessages:     8,
		FreshTailTokens:       4_000,
		LeafChunkTokens:       4_000,
		LeafTargetTokens:      600,
		CondensedTargetTokens: 1_000,
		CondenseFanout:        4,
		CondenseChunkTokens:   8_000,
		MaxDepth:              3,
		TruncateTokens:        512,
		LargeFileThreshold:    25_000,
		MaxIterations:         200,
	}
}

// Compactor runs compaction and assembles windows for one store.
type Compactor struct {
	store      Store
	summarizer core.Summarizer
	counter    core.TokenCounter
	clock      core.Clock
	cfg        Config
	filesDir   string
	redact     func(string) string
	logger     *slog.Logger
}

// New builds a Compactor. filesDir is where offloaded large files are written
// (empty disables offload). redact runs on every text that is built from messages,
// because joined lines can form a credential that no message shows; nil keeps the
// text. logger may be nil.
func New(store Store, summarizer core.Summarizer, counter core.TokenCounter, clock core.Clock, cfg Config, filesDir string, redact func(string) string, logger *slog.Logger) *Compactor {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	if redact == nil {
		redact = func(text string) string { return text }
	}
	return &Compactor{
		store:      store,
		summarizer: summarizer,
		counter:    counter,
		clock:      clock,
		cfg:        cfg,
		filesDir:   filesDir,
		redact:     redact,
		logger:     logger,
	}
}

// Result reports what a Compact pass did.
type Result struct {
	BeforeTokens int
	AfterTokens  int
	Leaves       int
	Condensed    int
	Compacted    bool
	// Reused counts nodes that already existed for the same sources, so that no
	// summarizer ran for them.
	Reused int
	Fallbacks
}

// Fallbacks counts the summaries that a lesser method than the requested one
// produced, and keeps the first reason.
type Fallbacks struct {
	FallbackCount  int
	FallbackReason string
}

func (f *Fallbacks) add(reason string) {
	if reason == "" {
		return
	}
	if f.FallbackCount == 0 {
		f.FallbackReason = reason
	}
	f.FallbackCount++
}

// windowItem is one entry in the in-memory active window during compaction.
type windowItem struct {
	typ         core.ContextItemType
	refID       string
	role        core.Role
	tokens      int
	earliestSeq int64
	latestSeq   int64
	depth       int  // 0 for messages and leaf summaries
	persisted   bool // already part of the stored window
}

// Compact brings a conversation's active window under the soft threshold by
// folding the oldest compactible spans into the summary DAG, protecting the
// fresh tail. It is idempotent: a window already under threshold is left as-is
// (beyond persisting the initial seeding).
func (c *Compactor) Compact(ctx context.Context, conversationID string) (Result, error) {
	return c.compactWindow(ctx, conversationID, false)
}

// ArchiveToFreshTail folds every compactible message outside the protected
// fresh tail. Owning hosts use it before replacing archived prompt content.
func (c *Compactor) ArchiveToFreshTail(ctx context.Context, conversationID string) (Result, error) {
	return c.compactWindow(ctx, conversationID, true)
}

func (c *Compactor) compactWindow(ctx context.Context, conversationID string, archiveAll bool) (Result, error) {
	if err := c.cfg.Validate(); err != nil {
		return Result{}, err
	}
	w, err := c.buildWindow(ctx, conversationID)
	if err != nil {
		return Result{}, err
	}

	res := Result{BeforeTokens: windowTokens(w)}
	loaded := &loadedMessages{bySummary: make(map[string][]core.Message)}
	soft := int(c.cfg.SoftFraction * float64(c.cfg.ModelContextTokens))
	for range c.cfg.MaxIterations {
		if !archiveAll && windowTokens(w) <= soft {
			break
		}
		reduced, ok, rErr := c.reduceWindow(ctx, conversationID, w, loaded, &res)
		if rErr != nil {
			return Result{}, rErr
		}
		if !ok {
			break // cannot reduce further without touching the fresh tail / max depth
		}
		w = reduced
	}

	// Every hook that ends a turn runs a pass, and most change nothing.
	if slices.ContainsFunc(w, func(it windowItem) bool { return !it.persisted }) {
		if pErr := c.persist(ctx, conversationID, w); pErr != nil {
			return Result{}, pErr
		}
	}
	res.AfterTokens = windowTokens(w)
	res.Compacted = res.Leaves > 0 || res.Condensed > 0
	if hard := int(c.cfg.HardFraction * float64(c.cfg.ModelContextTokens)); !archiveAll && hard > 0 && res.AfterTokens > hard {
		c.logger.Warn("window still above hard threshold after compaction",
			"conversation", conversationID, "tokens", res.AfterTokens, "hard", hard,
			"hint", "lower --leaf-target-tokens/--condensed-target-tokens or raise --fresh-tail limits")
	}
	c.logger.Debug("compacted", "conversation", conversationID, "archive_all", archiveAll,
		"before", res.BeforeTokens, "after", res.AfterTokens, "leaves", res.Leaves, "condensed", res.Condensed)
	return res, nil
}

// reduceWindow folds one block of messages into a leaf, or else one run of
// summaries into a condensed summary. ok is false when nothing can be folded.
func (c *Compactor) reduceWindow(ctx context.Context, conversationID string, w []windowItem, loaded *loadedMessages, res *Result) (reduced []windowItem, ok bool, err error) {
	protected := protectedSet(w, c.cfg.FreshTailMessages, c.cfg.FreshTailTokens)
	if start, end, found := findMessageBlock(w, protected, c.cfg.LeafChunkTokens); found {
		leaf, lErr := c.makeLeaf(ctx, conversationID, w[start:end], loaded, res)
		if lErr != nil {
			return nil, false, lErr
		}
		res.Leaves++
		return replaceRange(w, start, end, leaf), true, nil
	}
	if start, end, found := condenseRun(w, c.cfg.CondenseFanout, c.cfg.MaxDepth, c.cfg.CondenseChunkTokens); found {
		condensed, cErr := c.makeCondensed(ctx, conversationID, w[start:end], loaded, res)
		if cErr != nil {
			return nil, false, cErr
		}
		res.Condensed++
		return replaceRange(w, start, end, condensed), true, nil
	}
	return nil, false, nil
}

// buildWindow reconstructs the conversation's active window: the persisted
// context items (if any), extended with every message that arrived after the
// last persisted item so the window always tracks the live conversation. With
// no persisted window it is simply all messages in order.
func (c *Compactor) buildWindow(ctx context.Context, conversationID string) ([]windowItem, error) {
	entries, err := c.store.WindowEntries(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	w := make([]windowItem, len(entries))
	for i, entry := range entries {
		if entry.Type != core.ContextMessage && entry.Type != core.ContextSummary {
			return nil, fmt.Errorf("engine: unknown context item type %q", entry.Type)
		}
		w[i] = windowItem{
			typ: entry.Type, refID: entry.RefID, role: entry.Role, tokens: entry.TokenCount,
			earliestSeq: entry.EarliestSeq, latestSeq: entry.LatestSeq, depth: entry.Depth,
			persisted: entry.Persisted,
		}
	}
	return w, nil
}

func (c *Compactor) persist(ctx context.Context, conversationID string, w []windowItem) error {
	items := make([]core.ContextItem, 0, len(w))
	for i, it := range w {
		items = append(items, core.ContextItem{Ordinal: i, Type: it.typ, RefID: it.refID})
	}
	return c.store.ReplaceContextItems(ctx, conversationID, items)
}

func (c *Compactor) makeLeaf(ctx context.Context, conversationID string, block []windowItem, loaded *loadedMessages, res *Result) (windowItem, error) {
	ids := refIDs(block)
	existing, err := c.existingSummary(ctx, core.DeriveSummaryID(conversationID, core.SummaryLeaf, 0, ids))
	if err != nil || existing != nil {
		return reuse(existing, res), err
	}
	messages, err := c.store.MessagesByID(ctx, ids)
	if err != nil {
		return windowItem{}, err
	}
	made, err := c.summarizeMessages(ctx, core.SummaryLeaf, 0, messages, windowTokens(block), &res.Fallbacks)
	if err != nil {
		return windowItem{}, err
	}
	sum, err := c.store.CreateLeafSummary(ctx, core.LeafSummaryInput{
		ConversationID:         conversationID,
		Content:                made.text,
		TokenCount:             made.tokens,
		SourceMessageIDs:       ids,
		EarliestSeq:            block[0].earliestSeq,
		LatestSeq:              block[len(block)-1].latestSeq,
		DescendantMessageCount: len(block),
		SummaryProvenance:      made.provenance,
	})
	if err != nil {
		return windowItem{}, err
	}
	loaded.put(sum.ID, messages)
	return summaryItem(sum), nil
}

// makeCondensed summarizes the original messages beneath the block, not the text
// of its summaries, so that an omission or error in one level is not carried into
// the next.
func (c *Compactor) makeCondensed(ctx context.Context, conversationID string, block []windowItem, loaded *loadedMessages, res *Result) (windowItem, error) {
	ids, depth := refIDs(block), block[0].depth+1
	existing, err := c.existingSummary(ctx, core.DeriveSummaryID(conversationID, core.SummaryCondensed, depth, ids))
	if err != nil || existing != nil {
		return reuse(existing, res), err
	}
	messages := loaded.take(ids)
	if messages == nil {
		if messages, err = c.store.SourceMessages(ctx, ids); err != nil {
			return windowItem{}, err
		}
	}
	made, err := c.summarizeMessages(ctx, core.SummaryCondensed, depth, messages, windowTokens(block), &res.Fallbacks)
	if err != nil {
		return windowItem{}, err
	}
	sum, err := c.store.CreateCondensedSummary(ctx, core.CondensedSummaryInput{
		ConversationID:         conversationID,
		Depth:                  depth,
		Content:                made.text,
		TokenCount:             made.tokens,
		ChildSummaryIDs:        ids,
		EarliestSeq:            block[0].earliestSeq,
		LatestSeq:              block[len(block)-1].latestSeq,
		DescendantMessageCount: len(messages),
		SummaryProvenance:      made.provenance,
	})
	if err != nil {
		return windowItem{}, err
	}
	loaded.put(sum.ID, messages)
	return summaryItem(sum), nil
}

func refIDs(block []windowItem) []string {
	ids := make([]string, len(block))
	for i, it := range block {
		ids[i] = it.refID
	}
	return ids
}

// existingSummary returns the node already built from the same sources, or nil.
// IDs derive from sources, so summarizing again would only discard the result.
func (c *Compactor) existingSummary(ctx context.Context, id string) (*core.Summary, error) {
	sum, err := c.store.GetSummary(ctx, id)
	if errors.Is(err, core.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &sum, nil
}

func reuse(sum *core.Summary, res *Result) windowItem {
	if sum == nil {
		return windowItem{}
	}
	res.Reused++
	return summaryItem(*sum)
}

func summaryItem(sum core.Summary) windowItem {
	return windowItem{
		typ: core.ContextSummary, refID: sum.ID, tokens: sum.TokenCount,
		earliestSeq: sum.EarliestSeq, latestSeq: sum.LatestSeq, depth: sum.Depth,
	}
}

// --- pure window helpers ---

func windowTokens(w []windowItem) int {
	total := 0
	for _, it := range w {
		total += it.tokens
	}
	return total
}

// protectedSet preserves recent conversational turns by both message count and
// token floor. Tool results stay eligible for early compaction and offload.
func protectedSet(w []windowItem, freshTail, freshTokens int) map[int]bool {
	protected := make(map[int]bool)
	if freshTail <= 0 && freshTokens <= 0 {
		return protected
	}
	seen, tokenTotal := 0, 0
	for i := len(w) - 1; i >= 0 && (seen < freshTail || tokenTotal < freshTokens); i-- {
		if isConversationalMessage(w[i]) {
			protected[i] = true
			seen++
			tokenTotal += w[i].tokens
		}
	}
	return protected
}

func isConversationalMessage(item windowItem) bool {
	return item.typ == core.ContextMessage && item.role != core.RoleTool
}

// findMessageBlock returns the first maximal run of consecutive, unprotected
// message items, capped at leafChunkTokens.
func findMessageBlock(w []windowItem, protected map[int]bool, leafChunkTokens int) (start, end int, ok bool) {
	i := 0
	for i < len(w) && (w[i].typ != core.ContextMessage || protected[i]) {
		i++
	}
	if i >= len(w) {
		return 0, 0, false
	}
	end = i
	tok := 0
	for end < len(w) && w[end].typ == core.ContextMessage && !protected[end] {
		tok += w[end].tokens
		end++
		if tok >= leafChunkTokens {
			break
		}
	}
	return i, end, true
}

// condenseRun returns the first exactly fanout-sized run below maxDepth whose
// total source size stays within chunkTokens.
func condenseRun(w []windowItem, fanout, maxDepth, chunkTokens int) (start, end int, ok bool) {
	i := 0
	for i < len(w) {
		if w[i].typ != core.ContextSummary {
			i++
			continue
		}
		d := w[i].depth
		j, tokens := i, 0
		for j < len(w) && j-i < fanout && w[j].typ == core.ContextSummary && w[j].depth == d {
			if tokens+w[j].tokens > chunkTokens {
				break
			}
			tokens += w[j].tokens
			j++
		}
		if d < maxDepth && j-i == fanout {
			return i, j, true
		}
		i++
	}
	return 0, 0, false
}

// replaceRange returns a new window with w[start:end] replaced by item.
func replaceRange(w []windowItem, start, end int, item windowItem) []windowItem {
	out := make([]windowItem, 0, len(w)-(end-start)+1)
	out = append(out, w[:start]...)
	out = append(out, item)
	out = append(out, w[end:]...)
	return out
}

func truncateToTokens(s string, targetTokens int) string {
	maxChars := targetTokens * 4
	r := []rune(s)
	if len(r) <= maxChars {
		return s
	}
	return string(r[:maxChars]) + "…"
}
