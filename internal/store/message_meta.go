package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// messageMeta is the side table of messages. Most of the history has no row in it,
// so every read uses joinMeta, and the columns below supply the defaults.
const messageMeta = "message_meta"

const (
	metaOrigin  = "COALESCE(mm.origin, 'unknown')"
	metaAgentID = "COALESCE(mm.agent_id, '')"
	metaTurnID  = "COALESCE(mm.turn_id, '')"
	metaEventAt = "COALESCE(mm.event_at, '')"

	joinMeta = " LEFT JOIN message_meta mm ON mm.message_id = m.id"
	// fromMessages is the source of every query that reads messageColumns directly.
	fromMessages = " FROM messages m" + joinMeta
)

// saveMeta stores the metadata of m, if there is any.
func saveMeta(ctx context.Context, tx *sql.Tx, m *core.Message) error {
	if (m.Origin == "" || m.Origin == core.OriginUnknown) && m.AgentID == "" && m.TurnID == "" && m.EventAt.IsZero() {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO message_meta (message_id, conversation_id, origin, agent_id, turn_id, event_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (message_id) DO UPDATE SET origin = excluded.origin, agent_id = excluded.agent_id,
    turn_id = excluded.turn_id, event_at = excluded.event_at`,
		m.ID, m.ConversationID, string(m.Origin), m.AgentID, m.TurnID, fmtOptionalTime(m.EventAt)); err != nil {
		return fmt.Errorf("store: save message metadata: %w", err)
	}
	return nil
}

// isTaskReport recognizes the background-task reports of Claude Code in rows that
// earlier releases stored. The host writes the tag, so this is not a guess.
const isTaskReport = "m.role = 'user' AND substr(m.content, 1, 19) = '<task-notification>'"

// classifyReports labels the task reports that where selects as automation. A
// known origin stays. schema is "main" or an attached database.
func classifyReports(ctx context.Context, tx *sql.Tx, schema, where string, args ...any) error {
	//nolint:gosec // G202: the schema and the condition are constants of this package.
	if _, err := tx.ExecContext(ctx, "INSERT INTO "+schema+`.message_meta (message_id, conversation_id, origin)
SELECT m.id, m.conversation_id, 'automation' FROM `+schema+".messages m WHERE "+where+" AND "+isTaskReport+`
ON CONFLICT (message_id) DO UPDATE SET origin = excluded.origin WHERE origin = 'unknown'`, args...); err != nil {
		return fmt.Errorf("store: classify stored task reports: %w", err)
	}
	return nil
}
