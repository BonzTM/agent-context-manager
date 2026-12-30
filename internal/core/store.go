package core

import (
	"context"
	"errors"
	"time"
)

// Sentinel errors returned by Store implementations. Callers match with
// errors.Is, never on error strings.
var (
	// ErrNotFound is returned when a requested entity does not exist.
	ErrNotFound = errors.New("core: not found")
	// ErrConflict is returned on a constraint violation that is not an expected
	// idempotent duplicate.
	ErrConflict = errors.New("core: conflict")
)

// SearchMode selects how SearchMessages interprets the query text.
type SearchMode string

// Search modes.
const (
	// SearchFTS (the default) runs a tokenized full-text MATCH ranked by bm25.
	SearchFTS SearchMode = ""
	// SearchSubstr runs a case-insensitive literal substring scan.
	SearchSubstr SearchMode = "substr"
)

// ConversationInput is the upsert payload for EnsureConversation.
type ConversationInput struct {
	Agent     Agent
	SessionID string
	Title     string
}

// MessageInput is the append payload for one message. TokenCount is supplied
// by the caller (the service computes it via the token counter) so the store
// stays free of counting policy.
type MessageInput struct {
	ConversationID string
	Role           Role
	Content        string
	TokenCount     int
	ToolName       string
	ExternalID     string
	Raw            string
	Origin         Origin // empty means OriginUnknown
	AgentID        string
	TurnID         string
	EventAt        time.Time // orders the message; zero falls back to CapturedAt
	CapturedAt     time.Time // zero means the store clock
	Slot           SlotKind
	FinalSlotID    string
}

// SlotKind says what a message's external ID identifies.
type SlotKind int

// Slot kinds. A zero SlotKind is the ordinary case.
const (
	// SlotEvent means the external ID identifies one host event.
	SlotEvent SlotKind = iota
	// SlotTurn means the external ID names a position in a turn (its prompt or
	// its final answer), which a host can fill more than once and can report
	// through more than one channel. Equal text in the same turn is the same
	// message; different text is a different message.
	SlotTurn
)

// OriginHint is host evidence about the origin of an already captured prompt.
// Empty Content applies to every prompt of the turn.
type OriginHint struct {
	TurnID  string
	Content string
	Origin  Origin
	EventAt time.Time
}

// TranscriptCursor records how far a host transcript has been read. Offset
// counts uncompressed bytes. Fingerprint hashes the bytes just before Offset, so
// a truncated or replaced file is detected and a moved copy is not. State is
// opaque parser state at Offset.
type TranscriptCursor struct {
	Path        string
	Offset      int64
	Fingerprint string
	State       string
}

// BatchInput is an atomic append: messages, origin evidence, and the transcript
// position they were read from commit together or not at all.
type BatchInput struct {
	ConversationID string
	Messages       []MessageInput
	OriginHints    []OriginHint
	Cursor         *TranscriptCursor
	DryRun         bool // report the outcome, then roll back
}

// AppendOutcome is the stored row for one input and whether it was new.
type AppendOutcome struct {
	Message Message
	Created bool
}

// SearchQuery parameterizes SearchMessages. An empty ConversationID searches
// across all conversations.
type SearchQuery struct {
	Text           string
	Mode           SearchMode
	ConversationID string
	Limit          int
	// Any ORs the query terms instead of ANDing them. Use it for broad recall
	// (matching any salient word of a prompt); leave false for precise grep.
	Any bool
	// TalkOnly searches what people and models said and leaves out tool rows.
	TalkOnly bool
}

// TermStats says how common terms are among the searchable messages.
type TermStats struct {
	// Documents is the number of messages that Frequency refers to.
	Documents int64
	// Frequency maps each requested term to the number of messages that hold it.
	Frequency map[string]int64
}

// SearchHit is one ranked search result. A lower Score is better. Message.Raw is
// empty; load the message by ID to read it.
type SearchHit struct {
	Message Message
	Snippet string
	Score   float64
}

// SummaryHit is one ranked summary search result.
type SummaryHit struct {
	Summary Summary
	Snippet string
	Score   float64
	Active  bool
}

// Store is acm's persistence contract, defined here by its consumer (the core
// service) and implemented by internal/store. Methods take a context first and
// wrap storage errors; lookups that miss return ErrNotFound.
type Store interface {
	// EnsureConversation returns the existing conversation for (Agent,
	// SessionID) or creates it. It is idempotent.
	EnsureConversation(ctx context.Context, in ConversationInput) (Conversation, error)
	// ConversationBySession loads a conversation by (Agent, SessionID).
	ConversationBySession(ctx context.Context, agent Agent, sessionID string) (Conversation, error)
	// ListConversations returns conversations ordered by creation time. An empty
	// agent includes every supported host.
	ListConversations(ctx context.Context, agent Agent) ([]Conversation, error)
	// AppendMessage appends a message, returning it and whether it was newly
	// created (false means an identical message already existed — idempotent).
	AppendMessage(ctx context.Context, in MessageInput) (msg Message, created bool, err error)
	// AppendBatch appends messages in one transaction and returns one outcome per
	// input, in order. A message whose event time precedes stored messages is
	// placed before them, but never before a summarized message.
	AppendBatch(ctx context.Context, in BatchInput) ([]AppendOutcome, error)
	// GetMessage loads a message by ID.
	GetMessage(ctx context.Context, id string) (Message, error)
	// ListMessages returns messages in a conversation with seq greater than
	// afterSeq, ordered by seq ascending, up to limit (limit <= 0 means all).
	ListMessages(ctx context.Context, conversationID string, afterSeq int64, limit int) ([]Message, error)
	// SearchMessages returns ranked hits for the query.
	SearchMessages(ctx context.Context, q SearchQuery) ([]SearchHit, error)
	// Stats reports aggregate counts.
	Stats(ctx context.Context) (Stats, error)
}
