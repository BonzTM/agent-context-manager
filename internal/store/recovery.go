package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// maxCompactionTime is how long a started compaction waits for its completion
// report. A later report belongs to a compaction whose start was missed.
const maxCompactionTime = 15 * time.Minute

const compactionColumns = "conversation_id, epoch, trigger, boundary_seq, summary, completed_at, recovered_at"

// OpenHostCompaction records that the host starts to compact. It replaces an
// earlier start that never finished. It returns ErrNotFound when nothing of the
// session was captured.
func (s *SQLite) OpenHostCompaction(ctx context.Context, conversationID, trigger string) error {
	return s.inConversation(ctx, conversationID, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM host_compactions WHERE conversation_id = ? AND completed_at = '' AND recovered_at = ''", conversationID); err != nil {
			return fmt.Errorf("store: drop abandoned compaction: %w", err)
		}
		_, err := s.insertCompaction(ctx, tx, core.HostCompaction{ConversationID: conversationID, Trigger: trigger})
		return err
	})
}

// CompleteHostCompaction stores the host's summary, which must be redacted, on
// the compaction in progress. It creates one when the start was missed.
func (s *SQLite) CompleteHostCompaction(ctx context.Context, conversationID, trigger, summary string) error {
	return s.inConversation(ctx, conversationID, func(tx *sql.Tx) error {
		now := s.clock.Now()
		newest, err := newestCompaction(ctx, tx, conversationID, false)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return err
		}
		switch {
		case err == nil && !newest.CompletedAt.IsZero() && summary != "" && newest.Summary == summary:
			return nil // the host reported it twice
		case err != nil || !newest.CompletedAt.IsZero() || now.Sub(time.UnixMilli(newest.Epoch)) > maxCompactionTime:
			_, err = s.insertCompaction(ctx, tx, core.HostCompaction{
				ConversationID: conversationID, Trigger: trigger, Summary: summary, CompletedAt: now,
			})
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE host_compactions SET summary = ?, completed_at = ?,
trigger = CASE WHEN trigger = '' THEN ? ELSE trigger END WHERE conversation_id = ? AND epoch = ?`,
			summary, fmtTime(now), trigger, conversationID, newest.Epoch); err != nil {
			return fmt.Errorf("store: complete compaction: %w", err)
		}
		return nil
	})
}

// PendingRecovery returns the compaction that still needs a recovery block. The
// result has a zero Epoch when the host compacted without any record of it.
func (s *SQLite) PendingRecovery(ctx context.Context, conversationID string, completedOnly bool) (core.HostCompaction, bool, error) {
	return pendingRecovery(ctx, s.db, conversationID, completedOnly)
}

// ClaimRecovery marks the pending compaction as recovered and records the
// injected items. It reports false when another process was faster, and the
// caller must then inject nothing.
func (s *SQLite) ClaimRecovery(ctx context.Context, claim core.RecoveryClaim) (claimed bool, err error) {
	err = s.inConversation(ctx, claim.ConversationID, func(tx *sql.Tx) error {
		pending, ok, pErr := pendingRecovery(ctx, tx, claim.ConversationID, claim.CompletedOnly)
		if pErr != nil || !ok || (claim.Epoch != 0 && claim.Epoch != pending.Epoch) {
			return pErr
		}
		if pending.Epoch == 0 {
			if pending.Epoch, pErr = s.insertCompaction(ctx, tx, core.HostCompaction{ConversationID: claim.ConversationID}); pErr != nil {
				return pErr
			}
		}
		now := fmtTime(s.clock.Now())
		if _, pErr = tx.ExecContext(ctx, "UPDATE host_compactions SET recovered_at = ? WHERE conversation_id = ? AND epoch = ?",
			now, claim.ConversationID, pending.Epoch); pErr != nil {
			return fmt.Errorf("store: mark recovery: %w", pErr)
		}
		for _, id := range claim.ItemIDs {
			injection := core.RecallClaim{ConversationID: claim.ConversationID, Epoch: pending.Epoch, Event: claim.Event}
			if _, pErr = recordInjection(ctx, tx, injection, id, now); pErr != nil {
				return pErr
			}
		}
		claimed = true
		return nil
	})
	return claimed && err == nil, err
}

// inConversation runs change in a transaction, or returns ErrNotFound when the
// conversation does not exist.
func (s *SQLite) inConversation(ctx context.Context, conversationID string, change func(*sql.Tx) error) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin compaction record: %w", err)
	}
	defer rollbackOnErr(tx, &err)
	found, err := exists(ctx, tx, "SELECT EXISTS (SELECT 1 FROM conversations WHERE id = ?)", conversationID)
	if err != nil {
		return err
	}
	if !found {
		return core.ErrNotFound
	}
	if err = change(tx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("store: commit compaction record: %w", err)
	}
	return nil
}

func (s *SQLite) insertCompaction(ctx context.Context, tx *sql.Tx, c core.HostCompaction) (epoch int64, err error) {
	err = tx.QueryRowContext(ctx, `INSERT INTO host_compactions (`+compactionColumns+`)
SELECT ?1, MAX(?2, COALESCE((SELECT MAX(epoch) + 1 FROM host_compactions WHERE conversation_id = ?1), 0)), ?3,
       COALESCE((SELECT MAX(seq) FROM messages WHERE conversation_id = ?1), 0), ?4, ?5, ''
RETURNING epoch`, c.ConversationID, s.clock.Now().UnixMilli(), c.Trigger, c.Summary, fmtOptionalTime(c.CompletedAt)).Scan(&epoch)
	if err != nil {
		return 0, fmt.Errorf("store: record compaction: %w", err)
	}
	return epoch, nil
}

// rowReader is the read surface that a database and a transaction share.
type rowReader interface {
	rowQuerier
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func newestCompaction(ctx context.Context, db rowReader, conversationID string, completedOnly bool) (core.HostCompaction, error) {
	return scanCompaction(db.QueryRowContext(ctx, "SELECT "+compactionColumns+` FROM host_compactions
WHERE conversation_id = ? AND (completed_at <> '' OR NOT ?) ORDER BY epoch DESC LIMIT 1`, conversationID, completedOnly))
}

func scanCompaction(row rowScanner) (core.HostCompaction, error) {
	var c core.HostCompaction
	var completed, recovered string
	err := row.Scan(&c.ConversationID, &c.Epoch, &c.Trigger, &c.BoundarySeq, &c.Summary, &completed, &recovered)
	if errors.Is(err, sql.ErrNoRows) {
		return c, core.ErrNotFound
	}
	if err != nil {
		return c, fmt.Errorf("store: load compaction: %w", err)
	}
	if c.CompletedAt, err = parseOptionalTime(completed); err != nil {
		return c, err
	}
	c.RecoveredAt, err = parseOptionalTime(recovered)
	return c, err
}

func pendingRecovery(ctx context.Context, db rowReader, conversationID string, completedOnly bool) (core.HostCompaction, bool, error) {
	newest, err := newestCompaction(ctx, db, conversationID, completedOnly)
	switch {
	case errors.Is(err, core.ErrNotFound):
		return core.HostCompaction{}, !completedOnly, nil
	case err != nil:
		return core.HostCompaction{}, false, err
	case newest.RecoveredAt.IsZero():
		return newest, true, nil
	case completedOnly:
		return core.HostCompaction{}, false, nil
	}
	// A repeated event for a recovered compaction follows it directly. Work of
	// the main agent in between means a new compaction whose start was missed.
	worked, err := workedSince(ctx, db, conversationID, newest.RecoveredAt)
	return core.HostCompaction{}, worked, err
}

func workedSince(ctx context.Context, db rowReader, conversationID string, since time.Time) (bool, error) {
	var created string
	err := db.QueryRowContext(ctx, "SELECT m.created_at"+fromMessages+`
WHERE m.conversation_id = ? AND m.role IN ('user', 'tool') AND `+metaAgentID+` = '' ORDER BY m.seq DESC LIMIT 1`, conversationID).Scan(&created)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: load latest activity: %w", err)
	}
	at, err := parseTime(created)
	return at.After(since), err
}
