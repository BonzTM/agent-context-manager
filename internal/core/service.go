package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// Clock is the time seam: production wires SystemClock, tests a fake. It is kept
// here (consumer-defined) so core never reads the wall clock ambiently.
type Clock interface {
	Now() time.Time
}

// SystemClock is the production Clock. It always reports UTC so persisted
// timestamps are timezone-free.
type SystemClock struct{}

// Now returns the current UTC time.
func (SystemClock) Now() time.Time { return time.Now().UTC() }

// TokenCounter estimates the token cost of a string. The interface is
// consumer-defined here; internal/tokens supplies the implementation.
type TokenCounter interface {
	Count(string) int
}

// Service is acm's application core: it turns ingestion requests into stored,
// token-counted, deduplicated messages and answers retrieval queries. It holds
// no global state and is safe for sequential use per process invocation.
type Service struct {
	store   Store
	clock   Clock
	counter TokenCounter
	logger  *slog.Logger
	policy  MessagePolicy
}

// NewService wires the core service. logger may be nil (a no-op logger is used).
func NewService(store Store, clock Clock, counter TokenCounter, logger *slog.Logger, policies ...MessagePolicy) *Service {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	var policy MessagePolicy
	if len(policies) > 0 {
		policy = policies[0]
	}
	return &Service{store: store, clock: clock, counter: counter, logger: logger, policy: policy}
}

// IngestMessage is one message in an ingestion request, in source order.
type IngestMessage struct {
	Role       Role
	Content    string
	ToolName   string
	ExternalID string
	Raw        string
	Origin     Origin    // empty means unknown
	AgentID    string    // host subagent id, when the message is not the main agent's
	TurnID     string    // host turn id, when known
	EventAt    time.Time // host event time, when known
	CapturedAt time.Time // when the capture process received it; zero means now
	Slot       SlotKind
	// FinalSlotID is set on assistant text read from a transcript: the external ID
	// under which a hook payload stores the same turn's final answer.
	FinalSlotID string
}

// IngestRequest captures one or more messages for a single agent session.
type IngestRequest struct {
	Agent       Agent
	SessionID   string
	Title       string
	Messages    []IngestMessage
	OriginHints []OriginHint
	Cursor      *TranscriptCursor // saved with the messages it produced
	DryRun      bool              // report what would be stored without storing it
}

// PolicyDecision reports only counts and exclusion state; it never carries
// sensitive values into logs or diagnostics.
type PolicyDecision struct {
	SessionExcluded  bool
	MessagesExcluded int
	MessagesRedacted int
}

// MessagePolicy transforms or excludes untrusted capture input before any
// conversation, message, FTS, summary, offload, or backup persistence occurs.
type MessagePolicy interface {
	Apply(IngestRequest) (IngestRequest, PolicyDecision, error)
}

// IngestResult reports what an ingestion produced.
type IngestResult struct {
	ConversationID string
	Appended       int // newly stored messages
	Deduped        int // messages that already existed
	Tokens         int // tokens across newly stored messages
	Excluded       int
	Redacted       int
}

// Ingest ensures the conversation exists and appends each message, computing
// token counts and skipping duplicates. It is safe to call repeatedly with
// overlapping message sets (e.g. transcript re-reads): only new messages land.
// The messages, origin hints, and cursor of one request commit together.
func (s *Service) Ingest(ctx context.Context, req IngestRequest) (IngestResult, error) {
	if !req.Agent.Valid() {
		return IngestResult{}, fmt.Errorf("ingest: invalid agent %q", req.Agent)
	}
	if req.SessionID == "" {
		return IngestResult{}, errors.New("ingest: empty session id")
	}
	originalMessages := len(req.Messages)
	req, decision, err := s.applyPolicy(req)
	if err != nil {
		return IngestResult{}, err
	}
	res := IngestResult{Excluded: decision.MessagesExcluded, Redacted: decision.MessagesRedacted}
	if decision.SessionExcluded || (originalMessages > 0 && len(req.Messages) == 0 && req.Cursor == nil) {
		return res, nil
	}
	conversationID, ok, err := s.conversationFor(ctx, req)
	if err != nil || !ok {
		return res, err
	}
	res.ConversationID = conversationID

	inputs, err := s.messageInputs(conversationID, req.Messages)
	if err != nil {
		return IngestResult{}, err
	}
	outcomes, err := s.store.AppendBatch(ctx, BatchInput{
		ConversationID: conversationID, Messages: inputs,
		OriginHints: req.OriginHints, Cursor: req.Cursor, DryRun: req.DryRun,
	})
	if err != nil {
		return IngestResult{}, fmt.Errorf("ingest: append messages: %w", err)
	}
	for _, outcome := range outcomes {
		if outcome.Created {
			res.Appended++
			res.Tokens += outcome.Message.TokenCount
		} else {
			res.Deduped++
		}
	}
	s.logger.Debug("ingested",
		"conversation", conversationID, "agent", req.Agent,
		"appended", res.Appended, "deduped", res.Deduped, "excluded", res.Excluded, "redacted", res.Redacted, "tokens", res.Tokens)
	return res, nil
}

// applyPolicy filters messages and redacts origin hints the same way, so a hint
// still equals the redacted prompt it describes.
func (s *Service) applyPolicy(req IngestRequest) (IngestRequest, PolicyDecision, error) {
	if s.policy == nil {
		return req, PolicyDecision{}, nil
	}
	filtered, decision, err := s.policy.Apply(req)
	if err != nil && req.Cursor != nil {
		filtered, decision = s.applyPolicyPerMessage(req)
	} else if err != nil {
		return req, decision, fmt.Errorf("ingest: apply privacy policy: %w", err)
	}
	filtered.OriginHints = make([]OriginHint, 0, len(req.OriginHints))
	for _, hint := range req.OriginHints {
		probe := IngestRequest{Agent: req.Agent, SessionID: req.SessionID, Messages: []IngestMessage{{Role: RoleUser, Content: hint.Content}}}
		redacted, _, hErr := s.policy.Apply(probe)
		if hErr != nil || len(redacted.Messages) != 1 {
			continue // the prompt itself was excluded or unredactable, so there is no row to label
		}
		hint.Content = redacted.Messages[0].Content
		filtered.OriginHints = append(filtered.OriginHints, hint)
	}
	return filtered, decision, nil
}

// applyPolicyPerMessage drops only the messages the policy cannot process. A
// transcript is re-read until its cursor moves, so failing the whole request on
// one such message would block every later message of the session.
func (s *Service) applyPolicyPerMessage(req IngestRequest) (IngestRequest, PolicyDecision) {
	filtered := req
	filtered.Messages = make([]IngestMessage, 0, len(req.Messages))
	var total PolicyDecision
	for i, message := range req.Messages {
		single := req
		single.Messages = []IngestMessage{message}
		result, decision, err := s.policy.Apply(single)
		if err != nil {
			s.logger.Warn("privacy policy rejected a message; it was not stored", "index", i, "role", message.Role, "error", err)
			total.MessagesExcluded++
			continue
		}
		total.SessionExcluded = total.SessionExcluded || decision.SessionExcluded
		total.MessagesExcluded += decision.MessagesExcluded
		total.MessagesRedacted += decision.MessagesRedacted
		filtered.Messages = append(filtered.Messages, result.Messages...)
	}
	return filtered, total
}

// conversationFor returns the conversation to append to. ok is false when there
// is nothing to append and no conversation yet: reading a transcript that holds
// no messages, or a dry run, must not create one.
func (s *Service) conversationFor(ctx context.Context, req IngestRequest) (id string, ok bool, err error) {
	if req.DryRun || (req.Cursor != nil && len(req.Messages) == 0) {
		conv, lErr := s.store.ConversationBySession(ctx, req.Agent, req.SessionID)
		if errors.Is(lErr, ErrNotFound) {
			return "", false, nil
		}
		if lErr != nil {
			return "", false, fmt.Errorf("ingest: load conversation: %w", lErr)
		}
		return conv.ID, true, nil
	}
	conv, err := s.store.EnsureConversation(ctx, ConversationInput{
		Agent: req.Agent, SessionID: req.SessionID, Title: req.Title,
	})
	if err != nil {
		return "", false, fmt.Errorf("ingest: ensure conversation: %w", err)
	}
	return conv.ID, true, nil
}

func (s *Service) messageInputs(conversationID string, messages []IngestMessage) ([]MessageInput, error) {
	inputs := make([]MessageInput, 0, len(messages))
	for i, m := range messages {
		if !m.Role.Valid() {
			return nil, fmt.Errorf("ingest: message %d has invalid role %q", i, m.Role)
		}
		if m.Origin != "" && !m.Origin.Valid() {
			return nil, fmt.Errorf("ingest: message %d has invalid origin %q", i, m.Origin)
		}
		inputs = append(inputs, MessageInput{
			ConversationID: conversationID,
			Role:           m.Role,
			Content:        m.Content,
			TokenCount:     s.counter.Count(m.Content),
			ToolName:       m.ToolName,
			ExternalID:     m.ExternalID,
			Raw:            m.Raw,
			Origin:         m.Origin,
			AgentID:        m.AgentID,
			TurnID:         m.TurnID,
			EventAt:        m.EventAt,
			CapturedAt:     m.CapturedAt,
			Slot:           m.Slot,
			FinalSlotID:    m.FinalSlotID,
		})
	}
	return inputs, nil
}

// Search returns ranked message hits for the query.
func (s *Service) Search(ctx context.Context, q SearchQuery) ([]SearchHit, error) {
	hits, err := s.store.SearchMessages(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	return hits, nil
}

// DescribeMessage loads a single message by ID for drill-down.
func (s *Service) DescribeMessage(ctx context.Context, id string) (Message, error) {
	msg, err := s.store.GetMessage(ctx, id)
	if err != nil {
		return Message{}, fmt.Errorf("describe: %w", err)
	}
	return msg, nil
}

// Stats reports aggregate store counts.
func (s *Service) Stats(ctx context.Context) (Stats, error) {
	st, err := s.store.Stats(ctx)
	if err != nil {
		return Stats{}, fmt.Errorf("stats: %w", err)
	}
	return st, nil
}
