package core

import (
	"context"
	"time"
)

// SummaryKind distinguishes a leaf summary (directly over raw messages) from a
// condensed summary (over other summaries), forming the levels of the DAG.
type SummaryKind string

// Summary kinds.
const (
	SummaryLeaf      SummaryKind = "leaf"
	SummaryCondensed SummaryKind = "condensed"
)

// SummaryQuality ranks how a summary's text was produced. A node is only ever
// replaced by a strictly higher rank, which is what keeps a model summary from
// being overwritten by a deterministic one.
type SummaryQuality int

// Summary qualities, lowest first. The numbers are persisted.
const (
	// QualityUnknown marks a node written before provenance was recorded whose
	// text does not identify its producer. It may be a model summary.
	QualityUnknown SummaryQuality = 0
	// QualityPreview is a truncated head of each source, or of all sources.
	QualityPreview SummaryQuality = 1
	// QualityExtractive is a selection of verbatim statements by type.
	QualityExtractive SummaryQuality = 2
	// QualityModel is text written by a language model.
	QualityModel SummaryQuality = 3
)

// Summarizer names recorded in SummaryProvenance.
const (
	SummarizerDeterministic = "deterministic"
	SummarizerTruncation    = "truncation"
	SummarizerClaude        = "claude"
	SummarizerCodex         = "codex"
)

// SummaryProvenance records what produced a summary's text.
type SummaryProvenance struct {
	Summarizer string
	Model      string // empty when no model was involved
	Quality    SummaryQuality
}

// Summary is a node in the summary DAG. It compresses a span of the
// conversation while lossless pointers (summary_messages / summary_parents)
// preserve the path back to the verbatim originals.
type Summary struct {
	ID                     string
	ConversationID         string
	Kind                   SummaryKind
	Depth                  int
	Content                string
	TokenCount             int
	SourceCount            int // direct children (messages for leaf, summaries for condensed)
	DescendantMessageCount int // raw messages ultimately covered
	EarliestSeq            int64
	LatestSeq              int64
	CreatedAt              time.Time
	SummaryProvenance
}

// SummaryUpgrade replaces the text of an existing node. Its ID, sources, edges,
// and coverage are fixed by construction and cannot be changed.
type SummaryUpgrade struct {
	ID         string
	Content    string
	TokenCount int
	SummaryProvenance
}

// ContextItemType tags an entry in the assembled active window.
type ContextItemType string

// Context item types.
const (
	ContextMessage ContextItemType = "message"
	ContextSummary ContextItemType = "summary"
)

// ContextItem is one ordered entry in a conversation's active window: either a
// raw message or a summary pointer that stands in for a compacted span.
type ContextItem struct {
	Ordinal int
	Type    ContextItemType
	RefID   string
}

// WindowEntry is a context item joined with the metadata compaction needs. It
// deliberately carries no body.
type WindowEntry struct {
	Type        ContextItemType
	RefID       string
	Role        Role // messages only
	TokenCount  int
	EarliestSeq int64
	LatestSeq   int64
	Depth       int  // summaries only
	Persisted   bool // stored in context_items, as opposed to arrived since
}

// LargeFile is an offloaded oversized payload: the verbatim content lives on
// disk at StorageURI, with only an exploration summary kept inline. Extractor
// records how that summary was produced (a type-aware deterministic extractor,
// the configured summarizer, or the truncation fallback).
type LargeFile struct {
	ID                 string
	ConversationID     string
	MessageID          string
	StorageURI         string
	ByteSize           int64
	TokenCount         int
	ExplorationSummary string
	Extractor          string
	CreatedAt          time.Time
}

// LeafSummaryInput is the payload for creating a leaf summary over messages.
type LeafSummaryInput struct {
	ConversationID         string
	Content                string
	TokenCount             int
	SourceMessageIDs       []string
	EarliestSeq            int64
	LatestSeq              int64
	DescendantMessageCount int
	SummaryProvenance
}

// CondensedSummaryInput is the payload for creating a condensed summary over
// child summaries at Depth-1.
type CondensedSummaryInput struct {
	ConversationID         string
	Depth                  int
	Content                string
	TokenCount             int
	ChildSummaryIDs        []string
	EarliestSeq            int64
	LatestSeq              int64
	DescendantMessageCount int
	SummaryProvenance
}

// SummarySource is one original message handed to a Summarizer. The role is
// kept apart from the text so that a summary can say who made a statement.
type SummarySource struct {
	Role     Role
	Origin   Origin
	AgentID  string // host subagent id; empty for the main agent
	ToolName string
	Content  string
}

// Automated reports whether no person wrote a user-role message. An unknown
// origin does not count as automated.
func (s SummarySource) Automated() bool {
	return s.Role == RoleUser && s.Origin == OriginAutomation
}

// Speaker names who produced the message, for use in summary text.
func (s SummarySource) Speaker() string {
	name := string(s.Role)
	if s.Automated() {
		name = "automation"
	}
	if s.AgentID != "" {
		name += " (subagent " + s.AgentID + ")"
	}
	return name
}

// SummarizeInput asks a Summarizer to compress Sources to roughly TargetTokens.
// Sources are always original messages, also for condensed nodes: a summary is
// never built from the text of another summary. The engine owns the
// escalation/size-guard policy around this call.
type SummarizeInput struct {
	Kind         SummaryKind
	Depth        int
	Sources      []SummarySource
	TargetTokens int
}

// SummarizeResult is a summary with the provenance of the text actually
// returned. FallbackReason is set when the requested summarizer failed and a
// lesser one produced the text instead.
type SummarizeResult struct {
	Text string
	SummaryProvenance
	FallbackReason string
}

// Summarizer produces a summary of the source texts. Implementations may be
// deterministic (no LLM) or LLM-backed; the engine treats them uniformly.
type Summarizer interface {
	Summarize(ctx context.Context, in SummarizeInput) (SummarizeResult, error)
	// Provenance reports what the summarizer records when it succeeds.
	Provenance() SummaryProvenance
}
