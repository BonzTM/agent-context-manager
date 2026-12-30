package store

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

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
// part of the session, it renumbers the union by the time each message occurred.
func (r *rehomer) copyMessages(ctx context.Context, tx *sql.Tx, id string) (inserted int64, merged bool, err error) {
	if err = completeMeta(ctx, tx, id); err != nil {
		return 0, false, err
	}
	existing, err := listOrder(ctx, tx, rehomeTarget, id)
	if err != nil {
		return 0, false, err
	}
	source, err := listOrder(ctx, tx, rehomeSource, id)
	if err != nil {
		return 0, false, err
	}
	if !hasMissing(existing, source) {
		return 0, len(existing) > 0, r.copyCompactions(ctx, tx, id, len(existing) > 0)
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
	return inserted, true, renumber(ctx, tx, id, interleave(existing, source))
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

// completeMeta fills what the target does not know about messages that both
// databases hold. The target's own values win, as they do when a message is
// reported twice to one database. Event times must be complete before ordering.
func completeMeta(ctx context.Context, tx *sql.Tx, id string) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO target.message_meta (message_id, conversation_id, origin, agent_id, turn_id, event_at)
SELECT s.message_id, s.conversation_id, s.origin, s.agent_id, s.turn_id, s.event_at
FROM main.message_meta s JOIN target.messages t ON t.id = s.message_id WHERE s.conversation_id = ?
ON CONFLICT (message_id) DO UPDATE SET
  origin = CASE WHEN origin = 'unknown' THEN excluded.origin ELSE origin END,
  agent_id = CASE WHEN agent_id = '' THEN excluded.agent_id ELSE agent_id END,
  turn_id = CASE WHEN turn_id = '' THEN excluded.turn_id ELSE turn_id END,
  event_at = CASE WHEN event_at = '' THEN excluded.event_at ELSE event_at END`, id)
	if err != nil {
		return fmt.Errorf("store: complete message metadata: %w", err)
	}
	return nil
}

// copyCompactions moves compactions when no message moves with them. Their
// boundaries use the source's numbering, and the caller resets boundaries only
// after it has added messages or summaries.
func (r *rehomer) copyCompactions(ctx context.Context, tx *sql.Tx, id string, merged bool) error {
	if !merged {
		return nil
	}
	added, err := r.insertMissing(ctx, tx, "host_compactions", id)
	if err != nil || added == 0 {
		return err
	}
	return resetBoundaries(ctx, tx, id)
}

// listOrder returns the messages that one database holds, in its own order, with
// the time each occurred. That is the host's event time, or else the capture time,
// as for messages that are appended. Times are parsed, because their text differs
// in precision and zone.
func listOrder(ctx context.Context, tx *sql.Tx, schema, id string) ([]orderRow, error) {
	query := strings.ReplaceAll(`SELECT m.id, m.seq, m.created_at, COALESCE(mm.event_at, '')
FROM {schema}.messages m LEFT JOIN {schema}.message_meta mm ON mm.message_id = m.id
WHERE m.conversation_id = ? ORDER BY m.seq`, "{schema}", schema)
	rows, err := tx.QueryContext(ctx, query, id)
	if err != nil {
		return nil, fmt.Errorf("store: list message order: %w", err)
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

func messageSet(rows []orderRow) map[string]bool {
	set := make(map[string]bool, len(rows))
	for _, row := range rows {
		set[row.id] = true
	}
	return set
}

func hasMissing(target, source []orderRow) bool {
	held := messageSet(target)
	return slices.ContainsFunc(source, func(row orderRow) bool { return !held[row.id] })
}

// interleave merges the order of two databases by time. Neither side is
// reordered, because each recorded its own turn order. Messages that both hold
// therefore divide the sides into sections, and only sections are merged. At
// equal times the target comes first. If the sides disagree on the order of
// shared messages, the target decides.
func interleave(target, source []orderRow) []string {
	inTarget, inSource := messageSet(target), messageSet(source)
	merged := make([]string, 0, len(target)+len(source))
	placed := make(map[string]bool, len(inTarget))
	var section []orderRow // target messages since the last shared one
	next := 0
	for _, row := range target {
		if !inSource[row.id] {
			section = append(section, row)
			continue
		}
		var pending []orderRow
		if !placed[row.id] {
			pending, next = sourceSection(source, next, row.id, inTarget, placed)
		}
		merged = append(mergeSections(merged, section, pending), row.id)
		section = nil
	}
	var rest []orderRow
	for _, row := range source[next:] {
		if !inTarget[row.id] {
			rest = append(rest, row)
		}
	}
	return mergeSections(merged, section, rest)
}

// sourceSection returns the source's own messages from next up to the shared
// message id, and the index after it. It marks the shared messages it passes.
func sourceSection(source []orderRow, next int, id string, inTarget, placed map[string]bool) ([]orderRow, int) {
	var section []orderRow
	for ; next < len(source); next++ {
		row := source[next]
		if !inTarget[row.id] {
			section = append(section, row)
			continue
		}
		placed[row.id] = true
		if row.id == id {
			return section, next + 1
		}
	}
	return section, next
}

func mergeSections(merged []string, target, source []orderRow) []string {
	for len(target) > 0 && len(source) > 0 {
		if source[0].at.Before(target[0].at) {
			merged, source = append(merged, source[0].id), source[1:]
		} else {
			merged, target = append(merged, target[0].id), target[1:]
		}
	}
	for _, row := range slices.Concat(target, source) {
		merged = append(merged, row.id)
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
// messages new sequence numbers: the last message that occurred before it started.
func resetBoundaries(ctx context.Context, tx *sql.Tx, id string) error {
	messages, err := listOrder(ctx, tx, rehomeTarget, id)
	if err != nil {
		return err
	}
	epochs, err := queryStrings(ctx, tx, "SELECT epoch FROM target.host_compactions WHERE conversation_id = ?", id)
	if err != nil {
		return err
	}
	for _, text := range epochs {
		epoch, pErr := strconv.ParseInt(text, 10, 64)
		if pErr != nil {
			return fmt.Errorf("store: read compaction epoch: %w", pErr)
		}
		boundary := int64(0)
		for _, message := range messages {
			if message.at.UnixMilli() <= epoch { // an epoch is a start in Unix milliseconds
				boundary = message.seq
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE target.host_compactions SET boundary_seq = ? WHERE conversation_id = ? AND epoch = ?",
			boundary, id, epoch); err != nil {
			return fmt.Errorf("store: reset compaction boundaries: %w", err)
		}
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
