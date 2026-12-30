package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// orderRow is the ordering key of a stored message.
type orderRow struct {
	id  string
	seq int64
	at  time.Time
}

const selectOrder = "SELECT m.id, m.seq, m.created_at, " + metaEventAt + fromMessages

func scanOrderRow(sc rowScanner) (orderRow, error) {
	var row orderRow
	var createdAt, eventAt string
	if err := sc.Scan(&row.id, &row.seq, &createdAt, &eventAt); err != nil {
		return orderRow{}, err
	}
	if eventAt == "" {
		eventAt = createdAt
	}
	at, err := parseTime(eventAt)
	row.at = at
	return row, err
}

// lastRow returns the conversation's newest row, or a zero row when it is empty.
func lastRow(ctx context.Context, tx *sql.Tx, conversationID string) (orderRow, error) {
	row, err := scanOrderRow(tx.QueryRowContext(ctx,
		selectOrder+" WHERE m.conversation_id = ? ORDER BY m.seq DESC LIMIT 1", conversationID))
	if errors.Is(err, sql.ErrNoRows) {
		return orderRow{}, nil
	}
	if err != nil {
		return orderRow{}, fmt.Errorf("store: load last message: %w", err)
	}
	return row, nil
}

// placeNewRows moves rows just appended after tail to their place in time order
// and updates out with their final positions. Rows covered by a summary keep
// their seq, because summaries record seq ranges: a row older than the summarized
// history goes directly after it.
func placeNewRows(ctx context.Context, tx *sql.Tx, conversationID string, tail orderRow, out []core.AppendOutcome) error {
	added := make([]orderRow, 0, len(out))
	for _, outcome := range out {
		if outcome.Created {
			added = append(added, orderRow{id: outcome.Message.ID, seq: outcome.Message.Seq, at: outcome.Message.OccurredAt()})
		}
	}
	if len(added) == 0 {
		return nil
	}
	sorted := slices.IsSortedFunc(added, compareTime)
	slices.SortStableFunc(added, compareTime)
	if sorted && (tail.seq == 0 || !added[0].at.Before(tail.at)) {
		return nil
	}
	existing, err := movableRows(ctx, tx, conversationID, tail.seq, added[0].at)
	if err != nil {
		return err
	}
	moved, err := renumberRows(ctx, tx, mergeByTime(existing, added))
	if err != nil {
		return err
	}
	updatePositions(out, moved)
	return releaseWindow(ctx, tx, conversationID, moved)
}

// sortByTime puts all rows after the summarized history in time order and updates
// out with their final positions. Rows of the same time keep their order.
func sortByTime(ctx context.Context, tx *sql.Tx, conversationID string, out []core.AppendOutcome) error {
	floor, err := summarizedSeq(ctx, tx, conversationID)
	if err != nil {
		return err
	}
	rows, err := orderedRows(ctx, tx, conversationID, floor)
	if err != nil {
		return err
	}
	if slices.IsSortedFunc(rows, compareTime) {
		return nil
	}
	slices.SortStableFunc(rows, compareTime)
	moved, err := renumberRows(ctx, tx, rows)
	if err != nil {
		return err
	}
	updatePositions(out, moved)
	return releaseWindow(ctx, tx, conversationID, moved)
}

func orderedRows(ctx context.Context, tx *sql.Tx, conversationID string, after int64) ([]orderRow, error) {
	rows, err := tx.QueryContext(ctx, selectOrder+" WHERE m.conversation_id = ? AND m.seq > ? ORDER BY m.seq", conversationID, after)
	if err != nil {
		return nil, fmt.Errorf("store: list messages to sort: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []orderRow
	for rows.Next() {
		row, sErr := scanOrderRow(rows)
		if sErr != nil {
			return nil, fmt.Errorf("store: scan message order: %w", sErr)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate message order: %w", err)
	}
	return out, nil
}

func updatePositions(out []core.AppendOutcome, moved map[string]int64) {
	for i := range out {
		if seq, ok := moved[out[i].Message.ID]; ok {
			out[i].Message.Seq = seq
		}
	}
}

func compareTime(a, b orderRow) int { return a.at.Compare(b.at) }

// movableRows returns the unsummarized rows up to lastSeq that follow the newest
// row not later than since, in seq order.
func movableRows(ctx context.Context, tx *sql.Tx, conversationID string, lastSeq int64, since time.Time) ([]orderRow, error) {
	floor, err := summarizedSeq(ctx, tx, conversationID)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, selectOrder+" WHERE m.conversation_id = ? AND m.seq > ? AND m.seq <= ? ORDER BY m.seq DESC", conversationID, floor, lastSeq)
	if err != nil {
		return nil, fmt.Errorf("store: list movable messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []orderRow
	for rows.Next() {
		row, sErr := scanOrderRow(rows)
		if sErr != nil {
			return nil, fmt.Errorf("store: scan message order: %w", sErr)
		}
		if !row.at.After(since) {
			break
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate message order: %w", err)
	}
	slices.Reverse(out)
	return out, nil
}

// summarizedSeq returns the highest seq covered by a summary, or 0. The join
// covers a summary whose recorded range is stale because rows moved while it was
// being written. The newest leaf is chosen first, so the join runs once.
func summarizedSeq(ctx context.Context, tx *sql.Tx, conversationID string) (int64, error) {
	var seq int64
	err := tx.QueryRowContext(ctx, `
SELECT MAX(s.latest_seq, COALESCE((SELECT MAX(m.seq) FROM summary_messages sm JOIN messages m ON m.id = sm.message_id
    WHERE sm.summary_id = s.id), 0))
FROM (SELECT id, latest_seq FROM summaries WHERE conversation_id = ? AND depth = 0 ORDER BY latest_seq DESC LIMIT 1) s`, conversationID).Scan(&seq)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("store: load summarized range: %w", err)
	}
	return seq, nil
}

// mergeByTime inserts each added row after the last existing row that is not
// later than it. Existing rows keep their relative order.
func mergeByTime(existing, added []orderRow) []orderRow {
	merged := make([]orderRow, 0, len(existing)+len(added))
	next := 0
	for _, row := range added {
		end := next
		for i := len(existing) - 1; i >= next; i-- {
			if !existing[i].at.After(row.at) {
				end = i + 1
				break
			}
		}
		merged = append(merged, existing[next:end]...)
		merged = append(merged, row)
		next = end
	}
	return append(merged, existing[next:]...)
}

// renumberRows assigns the rows' own seq values in ascending order to the given
// order and returns the new seq of each row that changed. It goes through
// negative values because (conversation_id, seq) is unique.
func renumberRows(ctx context.Context, tx *sql.Tx, ordered []orderRow) (map[string]int64, error) {
	seqs := make([]int64, 0, len(ordered))
	for _, row := range ordered {
		seqs = append(seqs, row.seq)
	}
	slices.Sort(seqs)
	moved := make(map[string]int64)
	for i, row := range ordered {
		if row.seq != seqs[i] {
			moved[row.id] = seqs[i]
		}
	}
	for _, sign := range []int64{-1, 1} {
		for id, seq := range moved {
			if _, err := tx.ExecContext(ctx, "UPDATE messages SET seq = ? WHERE id = ?", sign*seq, id); err != nil {
				return nil, fmt.Errorf("store: place message: %w", err)
			}
		}
	}
	return moved, nil
}

// releaseWindow drops raw messages at or after the first moved row from the
// persisted active window. The engine appends every message after the window's
// last item, so they return in their new order, together with the new rows.
func releaseWindow(ctx context.Context, tx *sql.Tx, conversationID string, moved map[string]int64) error {
	if len(moved) == 0 {
		return nil
	}
	var first int64
	for _, seq := range moved {
		if first == 0 || seq < first {
			first = seq
		}
	}
	return releaseWindowFrom(ctx, tx, conversationID, first)
}

func releaseWindowFrom(ctx context.Context, tx *sql.Tx, conversationID string, seq int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM context_items
WHERE conversation_id = ? AND item_type = ? AND ref_id IN (SELECT id FROM messages WHERE conversation_id = ? AND seq >= ?)`,
		conversationID, string(core.ContextMessage), conversationID, seq); err != nil {
		return fmt.Errorf("store: release active window: %w", err)
	}
	return nil
}
