package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/bonztm/agent-context-manager/internal/core"
)

const (
	recoveryPrompts    = 40
	recoveryStatements = 60
	recoveryTools      = 15
	recoverySummaries  = 3
	maxSourceIDs       = 5_000
)

// recoveryText returns long text without its middle. The parts are larger than
// any recovery block, so a reader always sees its own cut, never this one.
const recoveryText = `CASE WHEN length(content) > 20000 THEN substr(content, 1, 10000) || char(10) || substr(content, -10000) ELSE content END`

// RecoveryCandidates reads the newest messages of the main agent up to maxSeq
// (0 means all). Subagent rows are skipped: their results reach the main agent as
// tool output.
func (s *SQLite) RecoveryCandidates(ctx context.Context, conversationID string, maxSeq int64) (core.RecoveryCandidates, error) {
	var out core.RecoveryCandidates
	var err error
	for _, origin := range []core.Origin{core.OriginHuman, core.OriginUnknown} {
		out.PromptsUnknown = origin == core.OriginUnknown
		out.Prompts, err = s.recoveryItems(ctx, "m.role = 'user' AND "+metaOrigin+" = ?", recoveryPrompts, conversationID, maxSeq, string(origin))
		if err != nil {
			return out, err
		}
		if len(out.Prompts) > 0 {
			break
		}
	}
	if out.Statements, err = s.recoveryItems(ctx, "m.role = ?", recoveryStatements, conversationID, maxSeq, string(core.RoleAssistant)); err != nil {
		return out, err
	}
	if out.Tools, err = s.recoveryTools(ctx, conversationID, maxSeq); err != nil {
		return out, err
	}
	out.SummaryIDs, err = queryStrings(ctx, s.db, `SELECT ref_id FROM context_items
WHERE conversation_id = ? AND item_type = ? ORDER BY ordinal DESC LIMIT ?`, conversationID, string(core.ContextSummary), recoverySummaries)
	return out, err
}

func (s *SQLite) recoveryItems(ctx context.Context, filter string, limit int, conversationID string, maxSeq int64, value string) ([]core.RecoveryItem, error) {
	//nolint:gosec // G202: filter is one of the literals in RecoveryCandidates.
	rows, err := s.db.QueryContext(ctx, "SELECT m.id, m.external_id, m.seq, "+recoveryText+fromMessages+`
WHERE m.conversation_id = ?1 AND (?2 = 0 OR m.seq <= ?2) AND `+metaAgentID+` = '' AND `+filter+" ORDER BY m.seq DESC LIMIT ?", conversationID, maxSeq, value, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list recovery messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	items := make([]core.RecoveryItem, 0, limit)
	for rows.Next() {
		var item core.RecoveryItem
		if err := rows.Scan(&item.ID, &item.ExternalID, &item.Seq, &item.Text); err != nil {
			return nil, fmt.Errorf("store: scan recovery message: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate recovery messages: %w", err)
	}
	return items, nil
}

// recoveryTools relies on the "[tool X]\ninput: ...\noutput: ..." text that every
// capture path stores.
func (s *SQLite) recoveryTools(ctx context.Context, conversationID string, maxSeq int64) ([]core.RecoveryTool, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT m.id, m.external_id, m.seq, m.tool_name,
       substr(content, instr(content, char(10) || 'input: ') + 8, 8000),
       CASE instr(content, char(10) || 'output: ') WHEN 0 THEN '' ELSE substr(content, instr(content, char(10) || 'output: ') + 9, 400) END
`+fromMessages+` WHERE m.conversation_id = ?1 AND (?2 = 0 OR m.seq <= ?2) AND m.role = 'tool' AND `+metaAgentID+` = ''
ORDER BY m.seq DESC LIMIT ?3`, conversationID, maxSeq, recoveryTools)
	if err != nil {
		return nil, fmt.Errorf("store: list recovery tools: %w", err)
	}
	defer func() { _ = rows.Close() }()
	tools := make([]core.RecoveryTool, 0, recoveryTools)
	for rows.Next() {
		var tool core.RecoveryTool
		if err := rows.Scan(&tool.ID, &tool.ExternalID, &tool.Seq, &tool.Name, &tool.Input, &tool.Output); err != nil {
			return nil, fmt.Errorf("store: scan recovery tool: %w", err)
		}
		tools = append(tools, tool)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate recovery tools: %w", err)
	}
	return tools, nil
}

// MessagesBySource returns the IDs of the messages that were stored under any of
// the given host IDs, also when the host reported one through two channels.
func (s *SQLite) MessagesBySource(ctx context.Context, conversationID string, externalIDs []string) ([]string, error) {
	if len(externalIDs) > maxSourceIDs {
		externalIDs = externalIDs[len(externalIDs)-maxSourceIDs:]
	}
	hashes := make([]string, 0, len(externalIDs))
	for _, id := range externalIDs {
		hashes = append(hashes, core.IdentityHash(id, "", "", ""))
	}
	encoded, err := json.Marshal(hashes)
	if err != nil {
		return nil, fmt.Errorf("store: encode source ids: %w", err)
	}
	return queryStrings(ctx, s.db, `
SELECT id FROM messages WHERE conversation_id = ?1 AND identity_hash IN (SELECT value FROM json_each(?2))
UNION SELECT message_id FROM message_aliases WHERE conversation_id = ?1 AND identity_hash IN (SELECT value FROM json_each(?2))`,
		conversationID, string(encoded))
}
