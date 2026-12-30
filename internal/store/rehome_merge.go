package store

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// messageEvidence are the captured columns that make two rows the same message.
// Position, estimates and labels may differ between two captures of one event. The
// raw payload counts too, but one database can hold it complete and the other
// reduced, so rawConflict compares it.
var messageEvidence = []string{"role", "content", "tool_name", "external_id", "identity_hash"}

func rejectConflicts(ctx context.Context, tx *sql.Tx, id string) error {
	conflict, err := exists(ctx, tx, `SELECT EXISTS (
SELECT 1 FROM main.messages s JOIN target.messages t ON t.id = s.id
WHERE s.conversation_id = ? AND NOT (`+equalColumns(messageEvidence)+"))", id)
	if err != nil {
		return err
	}
	if !conflict {
		conflict, err = rawConflict(ctx, tx, id)
	}
	if err != nil {
		return err
	}
	if conflict {
		return fmt.Errorf("%w: %s", ErrRehomeConflict, id)
	}
	return nil
}

// rawConflict reports whether a message that both databases hold has payloads that
// still differ after both are reduced.
func rawConflict(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT s.content, s.raw, t.content, t.raw
FROM main.messages s JOIN target.messages t ON t.id = s.id
WHERE s.conversation_id = ? AND t.raw IS NOT s.raw`, id)
	if err != nil {
		return false, fmt.Errorf("store: compare payloads: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var sourceContent, sourceRaw, targetContent, targetRaw string
		if err := rows.Scan(&sourceContent, &sourceRaw, &targetContent, &targetRaw); err != nil {
			return false, fmt.Errorf("store: scan payloads: %w", err)
		}
		if reduceRaw(sourceRaw, sourceContent) != reduceRaw(targetRaw, targetContent) {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("store: iterate payloads: %w", err)
	}
	return false, nil
}

func equalColumns(columns []string) string {
	terms := make([]string, 0, len(columns))
	for _, column := range columns {
		terms = append(terms, "t."+column+" IS s."+column)
	}
	return strings.Join(terms, " AND ")
}

// copyMessages inserts the messages the target lacks. When both databases hold
// part of the session, it renumbers the union by capture time.
func (r *rehomer) copyMessages(ctx context.Context, tx *sql.Tx, id string) (inserted int64, merged bool, err error) {
	existing, err := listOrdered(ctx, tx, "SELECT id, created_at FROM target.messages WHERE conversation_id = ? ORDER BY seq", id)
	if err != nil {
		return 0, false, err
	}
	missing, err := listOrdered(ctx, tx, `SELECT id, created_at FROM main.messages s WHERE conversation_id = ?
AND NOT EXISTS (SELECT 1 FROM target.messages t WHERE t.id = s.id) ORDER BY seq`, id)
	if err != nil || len(missing) == 0 {
		return 0, len(existing) > 0, err
	}
	if err = prepareIndex(ctx, tx, id); err != nil {
		return 0, false, err
	}
	if len(existing) == 0 {
		inserted, err = r.insertMissing(ctx, tx, "messages", id)
		return inserted, false, err
	}
	// Free the positive sequence numbers, so UNIQUE (conversation_id, seq) holds
	// while the source rows arrive with their own numbers.
	if _, err = tx.ExecContext(ctx, "UPDATE target.messages SET seq = -seq - 1 WHERE conversation_id = ?", id); err != nil {
		return 0, true, fmt.Errorf("store: park message order: %w", err)
	}
	inserted, err = r.insertMissing(ctx, tx, "messages", id)
	if err != nil {
		return 0, true, err
	}
	return inserted, true, renumber(ctx, tx, id, interleave(existing, missing))
}

// prepareIndex readies the target for new messages. Its triggers index them, but
// the old index needs its own rows while the target still searches it. Otherwise
// payloads of a source that is not upgraded are queued for reduction.
func prepareIndex(ctx context.Context, tx *sql.Tx, id string) error {
	layout, err := searchLayout(ctx, tx, rehomeTarget)
	if err != nil {
		return err
	}
	if layout == LayoutReady {
		return queuePayloads(ctx, tx, id)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO target.messages_fts (content, message_id, conversation_id, role)
SELECT s.content, s.id, s.conversation_id, s.role FROM main.messages s
WHERE s.conversation_id = ? AND NOT EXISTS (SELECT 1 FROM target.messages t WHERE t.id = s.id)`, id); err != nil {
		return fmt.Errorf("store: index relocated messages: %w", err)
	}
	return nil
}

// queuePayloads extends the range of payloads to reduce over the documents that the
// next copied messages get.
func queuePayloads(ctx context.Context, tx *sql.Tx, id string) error {
	layout, err := searchLayout(ctx, tx, rehomeSource)
	if err != nil {
		return err
	}
	_, reducing, err := metaInt(ctx, tx, rehomeSource, rawEndKey)
	if err != nil || (layout == LayoutReady && !reducing) {
		return err
	}
	var last, count int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT seq FROM target.sqlite_sequence WHERE name = 'message_docs'), 0),
    (SELECT COUNT(*) FROM main.messages WHERE conversation_id = ?)`, id).Scan(&last, &count); err != nil {
		return fmt.Errorf("store: read last document: %w", err)
	}
	if _, queued, err := metaInt(ctx, tx, rehomeTarget, rawEndKey); err != nil {
		return err
	} else if !queued {
		if err := setMetaInt(ctx, tx, rehomeTarget, rawCursorKey, last); err != nil {
			return err
		}
	}
	return setMetaInt(ctx, tx, rehomeTarget, rawEndKey, last+count)
}

// orderedMessage is the part of a message that decides its merged position.
type orderedMessage struct {
	id      string
	created time.Time
}

func listOrdered(ctx context.Context, tx *sql.Tx, query, id string) ([]orderedMessage, error) {
	rows, err := tx.QueryContext(ctx, query, id)
	if err != nil {
		return nil, fmt.Errorf("store: list message order: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var messages []orderedMessage
	for rows.Next() {
		var message orderedMessage
		var created string
		if sErr := rows.Scan(&message.id, &created); sErr != nil {
			return nil, fmt.Errorf("store: scan message order: %w", sErr)
		}
		if message.created, err = parseTime(created); err != nil {
			return nil, err
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate message order: %w", err)
	}
	return messages, nil
}

// interleave merges two sequences by capture time. It never reorders messages
// within one sequence, because each database recorded its own turn order.
func interleave(first, second []orderedMessage) []string {
	merged := make([]string, 0, len(first)+len(second))
	for len(first) > 0 && len(second) > 0 {
		if second[0].created.Before(first[0].created) {
			merged, second = append(merged, second[0].id), second[1:]
		} else {
			merged, first = append(merged, first[0].id), first[1:]
		}
	}
	for _, message := range slices.Concat(first, second) {
		merged = append(merged, message.id)
	}
	return merged
}

func renumber(ctx context.Context, tx *sql.Tx, conversationID string, ids []string) error {
	// Move every row out of the final range before the final numbers are set.
	if _, err := tx.ExecContext(ctx, `
UPDATE target.messages SET seq = -(SELECT 2 * MAX(ABS(seq)) + 2 FROM target.messages WHERE conversation_id = ?1) - seq
WHERE conversation_id = ?1 AND seq >= 0`, conversationID); err != nil {
		return fmt.Errorf("store: park relocated order: %w", err)
	}
	statement, err := tx.PrepareContext(ctx, "UPDATE target.messages SET seq = ? WHERE id = ?")
	if err != nil {
		return fmt.Errorf("store: prepare message order: %w", err)
	}
	defer func() { _ = statement.Close() }()
	for index, id := range ids {
		if _, err := statement.ExecContext(ctx, index+1, id); err != nil {
			return fmt.Errorf("store: set message order: %w", err)
		}
	}
	return nil
}

// mergeWindow rebuilds the derived parts of a conversation that both databases
// held: the sequence span of each summary, and the active window. The window
// keeps the widest summaries of both windows plus every message they do not
// cover, in message order.
func mergeWindow(ctx context.Context, tx *sql.Tx, id string) error {
	sequences, err := messageSequences(ctx, tx, id)
	if err != nil {
		return err
	}
	coverage, err := summaryCoverage(ctx, tx, id)
	if err != nil {
		return err
	}
	if err = updateSpans(ctx, tx, coverage, sequences); err != nil {
		return err
	}
	roots, err := queryStrings(ctx, tx, `SELECT ref_id FROM target.context_items WHERE conversation_id = ?1 AND item_type = ?2
UNION SELECT ref_id FROM main.context_items WHERE conversation_id = ?1 AND item_type = ?2`, id, string(core.ContextSummary))
	if err != nil {
		return err
	}
	persisted, err := exists(ctx, tx, `SELECT EXISTS (SELECT 1 FROM target.context_items WHERE conversation_id = ?1)
OR EXISTS (SELECT 1 FROM main.context_items WHERE conversation_id = ?1)`, id)
	if err != nil || !persisted {
		return err // the engine builds a missing window from the messages
	}
	return replaceWindow(ctx, tx, id, planWindow(roots, coverage, sequences))
}

// resetBoundaries finds each compaction's boundary again after a merge gave the
// messages new sequence numbers: the last message captured before it started.
func resetBoundaries(ctx context.Context, tx *sql.Tx, id string) error {
	_, err := tx.ExecContext(ctx, `
UPDATE target.host_compactions AS c SET boundary_seq = COALESCE((SELECT MAX(m.seq) FROM target.messages m
  WHERE m.conversation_id = c.conversation_id AND unixepoch(m.created_at, 'subsec') * 1000 <= c.epoch), 0)
WHERE c.conversation_id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: reset compaction boundaries: %w", err)
	}
	return nil
}

func messageSequences(ctx context.Context, tx *sql.Tx, id string) (map[string]int64, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id, seq FROM target.messages WHERE conversation_id = ?", id)
	if err != nil {
		return nil, fmt.Errorf("store: list merged messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	sequences := make(map[string]int64)
	for rows.Next() {
		var message string
		var seq int64
		if err := rows.Scan(&message, &seq); err != nil {
			return nil, fmt.Errorf("store: scan merged message: %w", err)
		}
		sequences[message] = seq
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate merged messages: %w", err)
	}
	return sequences, nil
}

// summaryCoverage maps each summary to the messages below it in the DAG.
func summaryCoverage(ctx context.Context, tx *sql.Tx, id string) (map[string]map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `
WITH RECURSIVE below(root, id) AS (
  SELECT id, id FROM target.summaries WHERE conversation_id = ?
  UNION
  SELECT below.root, p.child_id FROM below JOIN target.summary_parents p ON p.parent_id = below.id)
SELECT DISTINCT below.root, m.message_id FROM below JOIN target.summary_messages m ON m.summary_id = below.id`, id)
	if err != nil {
		return nil, fmt.Errorf("store: list summary coverage: %w", err)
	}
	defer func() { _ = rows.Close() }()
	coverage := make(map[string]map[string]bool)
	for rows.Next() {
		var root, message string
		if err := rows.Scan(&root, &message); err != nil {
			return nil, fmt.Errorf("store: scan summary coverage: %w", err)
		}
		if coverage[root] == nil {
			coverage[root] = make(map[string]bool)
		}
		coverage[root][message] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate summary coverage: %w", err)
	}
	return coverage, nil
}

func updateSpans(ctx context.Context, tx *sql.Tx, coverage map[string]map[string]bool, sequences map[string]int64) error {
	for summary, messages := range coverage {
		first, last := span(messages, sequences)
		if _, err := tx.ExecContext(ctx, "UPDATE target.summaries SET earliest_seq = ?, latest_seq = ? WHERE id = ?", first, last, summary); err != nil {
			return fmt.Errorf("store: update summary span: %w", err)
		}
	}
	return nil
}

func span(messages map[string]bool, sequences map[string]int64) (first, last int64) {
	for message := range messages {
		seq := sequences[message]
		if first == 0 || seq < first {
			first = seq
		}
		last = max(last, seq)
	}
	return first, last
}

type windowEntry struct {
	kind  core.ContextItemType
	ref   string
	first int64
}

func planWindow(roots []string, coverage map[string]map[string]bool, sequences map[string]int64) []windowEntry {
	roots = slices.Clone(roots)
	slices.SortFunc(roots, func(a, b string) int {
		return cmp.Or(cmp.Compare(len(coverage[b]), len(coverage[a])), cmp.Compare(a, b))
	})
	covered := make(map[string]bool, len(sequences))
	entries := make([]windowEntry, 0, len(roots)+len(sequences))
	for _, root := range roots {
		if !addsCoverage(coverage[root], covered) {
			continue
		}
		maps.Copy(covered, coverage[root])
		first, _ := span(coverage[root], sequences)
		entries = append(entries, windowEntry{kind: core.ContextSummary, ref: root, first: first})
	}
	for message, seq := range sequences {
		if !covered[message] {
			entries = append(entries, windowEntry{kind: core.ContextMessage, ref: message, first: seq})
		}
	}
	slices.SortFunc(entries, func(a, b windowEntry) int { return cmp.Or(cmp.Compare(a.first, b.first), cmp.Compare(a.ref, b.ref)) })
	return entries
}

func addsCoverage(messages, covered map[string]bool) bool {
	for message := range messages {
		if !covered[message] {
			return true
		}
	}
	return false
}

func replaceWindow(ctx context.Context, tx *sql.Tx, id string, entries []windowEntry) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM target.context_items WHERE conversation_id = ?", id); err != nil {
		return fmt.Errorf("store: clear merged window: %w", err)
	}
	for ordinal, entry := range entries {
		if _, err := tx.ExecContext(ctx, "INSERT INTO target.context_items (conversation_id, ordinal, item_type, ref_id) VALUES (?, ?, ?, ?)",
			id, ordinal, string(entry.kind), entry.ref); err != nil {
			return fmt.Errorf("store: write merged window: %w", err)
		}
	}
	return nil
}
