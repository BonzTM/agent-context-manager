package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/bonztm/agent-context-manager/internal/core"
)

const (
	// recentPrompts bounds the search for the newest prompt of the main agent
	// among the prompts of its subagents.
	recentPrompts = 8
	// maxInjectedTexts bounds the earlier injections that are compared by text.
	maxInjectedTexts     = 64
	maxInjectedTextRunes = 8_192
)

// RecallState loads the state of a session. It is empty for an unknown session.
func (s *SQLite) RecallState(ctx context.Context, conversationID string) (core.RecallState, error) {
	var state core.RecallState
	var err error
	state.Compaction, err = scanCompaction(s.db.QueryRowContext(ctx, "SELECT "+compactionColumns+` FROM host_compactions
WHERE conversation_id = ? AND (completed_at <> '' OR recovered_at <> '') ORDER BY epoch DESC LIMIT 1`, conversationID))
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return state, err
	}
	if state.Prompt, err = s.latestPrompt(ctx, conversationID); err != nil {
		return state, err
	}
	state.Injected, err = queryStrings(ctx, s.db,
		"SELECT item_id FROM recall_injections WHERE conversation_id = ? AND epoch = ?", conversationID, state.Compaction.Epoch)
	return state, err
}

func (s *SQLite) latestPrompt(ctx context.Context, conversationID string) (core.Message, error) {
	prompts, err := s.queryHits(ctx, "SELECT "+messageBodyColumns()+", 0.0"+fromMessages+`
WHERE m.conversation_id = ? AND m.role = 'user' ORDER BY m.seq DESC LIMIT ?`, conversationID, recentPrompts)
	if err != nil {
		return core.Message{}, err
	}
	for _, prompt := range prompts {
		if prompt.Message.AgentID == "" {
			return prompt.Message, nil
		}
	}
	return core.Message{}, nil
}

// TailStart returns the seq of the oldest of the newest count messages of the main
// agent up to maxSeq (0 means all), or 0 when there is none. It is the only recall
// query that filters by agent_id in SQL.
func (s *SQLite) TailStart(ctx context.Context, conversationID string, maxSeq int64, count int) (int64, error) {
	var start int64
	err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MIN(seq), 0) FROM (SELECT m.seq"+fromMessages+`
WHERE m.conversation_id = ?1 AND (?2 = 0 OR m.seq <= ?2) AND `+metaAgentID+` = '' ORDER BY m.seq DESC LIMIT ?3)`,
		conversationID, maxSeq, count).Scan(&start)
	if err != nil {
		return 0, fmt.Errorf("store: find start of tail: %w", err)
	}
	return start, nil
}

// SearchOutside searches what people and models said, without the live messages.
// The filter runs before the limit, so a long session cannot hide older hits.
func (s *SQLite) SearchOutside(ctx context.Context, q core.SearchQuery, live core.LiveScope) ([]core.SearchHit, error) {
	expr := ftsMatchExpr(q.Text, q.Any)
	if expr == "" || q.Limit <= 0 {
		return nil, nil
	}
	if live.IDs == nil {
		live.IDs = []string{}
	}
	ids, err := json.Marshal(live.IDs)
	if err != nil {
		return nil, fmt.Errorf("store: encode live ids: %w", err)
	}
	const outside = ` MATCH ? AND NOT (m.conversation_id = ? AND (m.seq > ? OR m.role = ?))
AND m.id NOT IN (SELECT value FROM json_each(?)) AND m.role <> 'tool' ORDER BY `
	args := []any{expr, live.ConversationID, live.AfterSeq, string(live.Role), string(ids), q.Limit}
	var hits []core.SearchHit
	err = s.withLayout(ctx, func(layout SearchLayout) (err error) {
		from := talkIndex + " CROSS JOIN message_docs d ON d.docid = " + talkIndex + ".rowid CROSS JOIN messages m ON m.id = d.message_id" + joinMeta
		index := talkIndex
		if layout == LayoutPending {
			index = legacyIndex
			from = legacyIndex + " CROSS JOIN messages m ON m.id = " + legacyIndex + ".message_id" + joinMeta
		}
		hits, err = s.queryHits(ctx, "SELECT "+messageBodyColumns()+", "+index+".rank FROM "+from+
			" WHERE "+index+outside+index+".rank LIMIT ?", args...)
		return err
	})
	return hits, err
}

// CoveredMessages returns which of the messages lie beneath a summary, at any depth.
func (s *SQLite) CoveredMessages(ctx context.Context, summaryID string, messageIDs []string) ([]string, error) {
	encoded, err := json.Marshal(messageIDs)
	if err != nil {
		return nil, fmt.Errorf("store: encode ids: %w", err)
	}
	return queryStrings(ctx, s.db, `
WITH RECURSIVE tree(id) AS (
    SELECT ?1
    UNION
    SELECT sp.child_id FROM summary_parents sp JOIN tree t ON sp.parent_id = t.id
)
SELECT DISTINCT sm.message_id FROM summary_messages sm JOIN tree t ON sm.summary_id = t.id
WHERE sm.message_id IN (SELECT value FROM json_each(?2))`, summaryID, string(encoded))
}

// InjectedTexts returns the start of the newest items that a context window
// received. Two messages can hold the same text under different IDs.
func (s *SQLite) InjectedTexts(ctx context.Context, conversationID string, epoch int64) ([]string, error) {
	return queryStrings(ctx, s.db, `
SELECT substr(COALESCE(m.content, s.content), 1, ?) FROM (
    SELECT item_id, injected_at FROM recall_injections
    WHERE conversation_id = ? AND epoch = ? ORDER BY injected_at DESC, item_id LIMIT ?) i
LEFT JOIN messages m ON m.id = i.item_id
LEFT JOIN summaries s ON s.id = i.item_id
WHERE COALESCE(m.content, s.content) IS NOT NULL`, maxInjectedTextRunes, conversationID, epoch, maxInjectedTexts)
}

// ClaimRecall records the items and returns the ones that the context window did
// not have yet. When two hooks run at once, only one of them gets an item.
func (s *SQLite) ClaimRecall(ctx context.Context, claim core.RecallClaim) (claimed []string, err error) {
	err = s.inConversation(ctx, claim.ConversationID, func(tx *sql.Tx) error {
		for _, id := range claim.ItemIDs {
			added, aErr := recordInjection(ctx, tx, claim, id, fmtTime(s.clock.Now()))
			if aErr != nil {
				return aErr
			}
			if added {
				claimed = append(claimed, id)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

func recordInjection(ctx context.Context, tx *sql.Tx, claim core.RecallClaim, id, now string) (added bool, err error) {
	result, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO recall_injections
(conversation_id, item_id, epoch, event, injected_at) VALUES (?, ?, ?, ?, ?)`, claim.ConversationID, id, claim.Epoch, claim.Event, now)
	if err != nil {
		return false, fmt.Errorf("store: record injection: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: count injections: %w", err)
	}
	return rows > 0, nil
}
