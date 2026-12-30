// Package core holds acm's domain model and the consumer-defined Store contract.
// It depends only on the standard library; the SQLite implementation lives in
// internal/store and imports core, never the other way around.
package core

import "time"

// Agent identifies the host coding agent a conversation belongs to. The values
// are stable string identifiers (not iota) so they round-trip through the
// database and JSON unambiguously.
type Agent string

// Supported host agents.
const (
	AgentClaude      Agent = "claude-code"
	AgentCodex       Agent = "codex"
	AgentOpenCode    Agent = "opencode"
	AgentAntigravity Agent = "antigravity"
)

// Valid reports whether a is a recognized agent.
func (a Agent) Valid() bool {
	switch a {
	case AgentClaude, AgentCodex, AgentOpenCode, AgentAntigravity:
		return true
	default:
		return false
	}
}

// Role is the author role of a message, mirroring the OpenAI/Anthropic message
// roles the host agents emit.
type Role string

// Message roles.
const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// Valid reports whether r is a recognized role.
func (r Role) Valid() bool {
	switch r {
	case RoleSystem, RoleUser, RoleAssistant, RoleTool:
		return true
	default:
		return false
	}
}

// Origin says who produced a user-role message. Hosts deliver scheduled tasks,
// background-agent reports, and cross-session messages through the same channel
// as typed prompts, so the role alone does not identify a human.
type Origin string

// Message origins. OriginUnknown is also the value for non-user roles.
const (
	OriginHuman      Origin = "human"
	OriginAutomation Origin = "automation"
	OriginUnknown    Origin = "unknown"
)

// Valid reports whether o is a recognized origin.
func (o Origin) Valid() bool {
	switch o {
	case OriginHuman, OriginAutomation, OriginUnknown:
		return true
	default:
		return false
	}
}

// Conversation is one agent session. It is keyed in the store by (Agent,
// SessionID); the ID is derived deterministically from that pair so repeated
// ingestion of the same session is idempotent.
type Conversation struct {
	ID        string
	Agent     Agent
	SessionID string
	Title     string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Message is a single verbatim turn in a conversation. Content is the canonical
// text; Raw, when present, holds the original event JSON so nothing the agent
// emitted is lost. ID and IdentityHash are derived so re-ingesting the same
// source line does not create duplicates.
type Message struct {
	ID             string
	ConversationID string
	Seq            int64
	Role           Role
	Content        string
	TokenCount     int
	ToolName       string
	ExternalID     string
	IdentityHash   string
	Raw            string
	CreatedAt      time.Time // when acm captured the message
	Origin         Origin
	AgentID        string    // host subagent id; empty for the main agent
	TurnID         string    // host turn id; empty when the host gives none
	EventAt        time.Time // host event time; zero when the host gives none
}

// OccurredAt is the best known time of the message: the host event time, or the
// capture time when the host gave none.
func (m Message) OccurredAt() time.Time {
	if m.EventAt.IsZero() {
		return m.CreatedAt
	}
	return m.EventAt
}

// Stats summarizes what the store currently holds.
type Stats struct {
	Conversations int64
	Messages      int64
	TotalTokens   int64
}

// ConversationRoleCounts is an aggregate used by integration diagnostics to
// detect sessions that capture prompts but no assistant completions.
type ConversationRoleCounts struct {
	ConversationID string
	Agent          Agent
	Users          int
	Assistants     int
	Tools          int
	UpdatedAt      time.Time
}

// PruneCandidate describes a retention-eligible conversation without loading
// message bodies.
type PruneCandidate struct {
	Conversation      Conversation
	Pinned            bool
	MessageCount      int
	SummaryCount      int
	UnexpandedSummary int
	LastExpanded      time.Time // zero when no summary was ever expanded
}

// DeleteConversationsResult lists external files whose owning database rows
// were deleted and must be removed after the transaction commits.
type DeleteConversationsResult struct {
	Deleted  int
	Offloads []Offload
}

// Offload is the recorded location of a message's offloaded content.
type Offload struct {
	ConversationID string
	MessageID      string
	Path           string
}
