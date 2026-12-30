package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// maxTwinCandidates bounds how many recent rows of a turn are compared with a
// turn-slot message.
const maxTwinCandidates = 16

// AppendBatch appends messages in one transaction. See core.Store.
//
// New rows are first inserted after the last stored row, so each input sees the
// ones before it, and are then moved to their place in time order if needed.
func (s *SQLite) AppendBatch(ctx context.Context, in core.BatchInput) (out []core.AppendOutcome, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin tx: %w", err)
	}
	defer rollbackOnErr(tx, &err)

	now := s.clock.Now().UTC()
	tail, err := lastRow(ctx, tx, in.ConversationID)
	if err != nil {
		return nil, err
	}
	out, err = appendAll(ctx, tx, in, tail.seq, now)
	if err != nil {
		return nil, err
	}
	if in.Reorder {
		err = sortByTime(ctx, tx, in.ConversationID, out)
	} else {
		err = placeNewRows(ctx, tx, in.ConversationID, tail, out)
	}
	if err != nil {
		return nil, err
	}
	for _, hint := range in.OriginHints {
		if err = applyOriginHint(ctx, tx, in.ConversationID, hint); err != nil {
			return nil, err
		}
	}
	if in.DryRun {
		return out, nil // the deferred rollback discards everything
	}
	if in.Cursor != nil {
		if err = saveCursor(ctx, tx, in.ConversationID, *in.Cursor, now); err != nil {
			return nil, err
		}
	}
	if cErr := tx.Commit(); cErr != nil {
		return nil, fmt.Errorf("store: commit: %w", cErr)
	}
	return out, nil
}

func appendAll(ctx context.Context, tx *sql.Tx, in core.BatchInput, lastSeq int64, now time.Time) ([]core.AppendOutcome, error) {
	out := make([]core.AppendOutcome, 0, len(in.Messages))
	created := false
	named := namedIDs(in)
	for _, message := range in.Messages {
		if message.ConversationID != in.ConversationID {
			return nil, errors.New("store: batch message belongs to another conversation")
		}
		existing, externalID, err := findStored(ctx, tx, message)
		if err == nil && existing == nil && in.MatchImported {
			existing, err = findImported(ctx, tx, message, externalID, named)
		}
		if err != nil {
			return nil, err
		}
		if existing != nil {
			if err := enrichStored(ctx, tx, existing, message); err != nil {
				return nil, err
			}
			out = append(out, core.AppendOutcome{Message: *existing})
			continue
		}
		message.ExternalID = externalID
		lastSeq++
		created = true
		stored := newMessage(message, lastSeq, now)
		if err := insertMessage(ctx, tx, stored); err != nil {
			return nil, err
		}
		out = append(out, core.AppendOutcome{Message: stored, Created: true})
	}
	if created {
		if _, err := tx.ExecContext(ctx,
			"UPDATE conversations SET updated_at = ? WHERE id = ?", fmtTime(now), in.ConversationID); err != nil {
			return nil, fmt.Errorf("store: touch conversation: %w", err)
		}
	}
	return out, nil
}

// newMessage builds the row to insert. The identity hash covers the complete
// redacted payload, so Raw is reduced only after the hash is known.
func newMessage(in core.MessageInput, seq int64, now time.Time) core.Message {
	idHash := core.IdentityHash(in.ExternalID, string(in.Role), in.Content, in.Raw)
	captured := now
	if !in.CapturedAt.IsZero() {
		captured = in.CapturedAt.UTC()
	}
	origin := in.Origin
	if origin == "" {
		origin = core.OriginUnknown
	}
	return core.Message{
		ID:             core.DeriveMessageID(in.ConversationID, idHash),
		ConversationID: in.ConversationID,
		Seq:            seq,
		Role:           in.Role,
		Content:        in.Content,
		TokenCount:     in.TokenCount,
		ToolName:       in.ToolName,
		ExternalID:     in.ExternalID,
		IdentityHash:   idHash,
		Raw:            reduceRaw(in.Raw, in.Content),
		CreatedAt:      captured,
		Origin:         origin,
		AgentID:        in.AgentID,
		TurnID:         in.TurnID,
		EventAt:        in.EventAt.UTC(),
	}
}

// insertMessage writes the row, and triggers add it to the search indexes. Until
// the storage upgrade is complete the old index still serves searches, so it gets
// the row too.
func insertMessage(ctx context.Context, tx *sql.Tx, m core.Message) error {
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO messages ("+messageRowColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		m.ID, m.ConversationID, m.Seq, string(m.Role), m.Content, m.TokenCount,
		m.ToolName, m.ExternalID, m.IdentityHash, m.Raw, fmtTime(m.CreatedAt)); err != nil {
		return fmt.Errorf("store: insert message: %w", err)
	}
	if err := saveMeta(ctx, tx, &m); err != nil {
		return err
	}
	layout, err := searchLayout(ctx, tx, "main")
	if err != nil || layout == LayoutReady {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO messages_fts (content, message_id, conversation_id, role) VALUES (?, ?, ?, ?)",
		m.Content, m.ID, m.ConversationID, string(m.Role)); err != nil {
		return fmt.Errorf("store: index message: %w", err)
	}
	return nil
}

// findStored returns the stored row for in, or nil and the external ID to store
// it under.
func findStored(ctx context.Context, tx *sql.Tx, in core.MessageInput) (*core.Message, string, error) {
	if in.Slot == core.SlotTurn && in.ExternalID != "" {
		return findSlot(ctx, tx, in)
	}
	hash := core.IdentityHash(in.ExternalID, string(in.Role), in.Content, in.Raw)
	existing, err := byIdentity(ctx, tx, in.ConversationID, hash)
	if err != nil || existing != nil {
		return existing, in.ExternalID, err
	}
	switch {
	case in.Slot == core.SlotTurn:
		existing, err = findTwin(ctx, tx, in, hash)
	case in.FinalSlotID != "":
		existing, err = claimFinal(ctx, tx, in, hash)
	}
	return existing, in.ExternalID, err
}

// namedIDs collects every message and turn ID that a backfill batch names.
func namedIDs(in core.BatchInput) map[string]bool {
	if !in.MatchImported {
		return nil
	}
	named := make(map[string]bool, 2*len(in.Messages))
	for _, message := range in.Messages {
		named[message.ExternalID], named[message.FinalSlotID], named[message.TurnID] = true, true, true
	}
	for _, hint := range in.OriginHints {
		named[hint.TurnID] = true
	}
	return named
}

// findImported finds an answer that an older version recovered under an ID that the
// complete transcripts do not name, without its host time. A row with a known turn,
// or with a named ID, is the answer of that turn, also when the text is equal. The
// caller stores the time, so each such row matches one transcript entry.
func findImported(ctx context.Context, tx *sql.Tx, in core.MessageInput, externalID string, named map[string]bool) (*core.Message, error) {
	if in.Role != core.RoleAssistant || in.EventAt.IsZero() || strings.TrimSpace(in.Content) == "" {
		return nil, nil //nolint:nilnil // nil means "no imported answer", which is not an error
	}
	rows, err := queryMessages(ctx, tx, selectMessages+" WHERE m.conversation_id = ? AND m.role = ? AND m.content = ? AND "+
		metaEventAt+" = '' AND "+metaTurnID+" = '' AND "+metaAgentID+" = ? ORDER BY m.seq",
		in.ConversationID, string(in.Role), in.Content, in.AgentID)
	if err != nil {
		return nil, err
	}
	hash := core.IdentityHash(externalID, string(in.Role), in.Content, in.Raw)
	for i := range rows {
		if rows[i].ExternalID == "" || named[rows[i].ExternalID] {
			continue
		}
		if claimed, aErr := addAlias(ctx, tx, &rows[i], hash); aErr != nil || claimed {
			return &rows[i], aErr
		}
	}
	return nil, nil //nolint:nilnil // nil means "no unclaimed answer", which is not an error
}

// findSlot resolves a message whose external ID names a turn slot. The slot's
// first text is stored under the plain ID and any different text under an ID
// qualified by content.
func findSlot(ctx context.Context, tx *sql.Tx, in core.MessageInput) (*core.Message, string, error) {
	first, err := byIdentity(ctx, tx, in.ConversationID, core.IdentityHash(in.ExternalID, "", "", ""))
	if err != nil {
		return nil, "", err
	}
	if first != nil && sameText(first.Content, in.Content) {
		return first, in.ExternalID, nil
	}
	qualifiedID := core.SlotContentID(in.ExternalID, in.Content)
	hashes := []string{core.IdentityHash(qualifiedID, "", "", "")}
	if in.Raw != "" {
		// Claude Code prompts stored before schema 7 are keyed by their raw payload.
		hashes = append(hashes, core.IdentityHash("", string(in.Role), in.Content, in.Raw))
	}
	for _, hash := range hashes {
		existing, bErr := byIdentity(ctx, tx, in.ConversationID, hash)
		if bErr != nil || existing != nil {
			return existing, "", bErr
		}
	}
	twin, err := findTwin(ctx, tx, in, hashes[0])
	if err != nil || twin != nil {
		return twin, "", err
	}
	if first == nil {
		return nil, in.ExternalID, nil
	}
	return nil, qualifiedID, nil
}

// byIdentity finds a message by its own identity hash or by an alias.
func byIdentity(ctx context.Context, tx *sql.Tx, conversationID, hash string) (*core.Message, error) {
	queries := []string{
		selectMessages + " WHERE m.conversation_id = ? AND m.identity_hash = ?",
		"SELECT " + messageColumns + " FROM message_aliases a JOIN messages m ON m.id = a.message_id" + joinMeta + `
WHERE a.conversation_id = ? AND a.identity_hash = ?`,
	}
	for _, query := range queries {
		m, err := scanMessage(tx.QueryRowContext(ctx, query, conversationID, hash))
		if err == nil {
			return &m, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("store: probe message: %w", err)
		}
	}
	return nil, nil //nolint:nilnil // nil means "not stored", which is not an error
}

// claimFinal matches transcript text with the final answer a hook payload already
// stored for the same turn. Each stored answer is claimed once, so repeated equal
// text in a turn keeps its own row.
func claimFinal(ctx context.Context, tx *sql.Tx, in core.MessageInput, hash string) (*core.Message, error) {
	for _, slotID := range []string{in.FinalSlotID, core.SlotContentID(in.FinalSlotID, in.Content)} {
		final, err := byIdentity(ctx, tx, in.ConversationID, core.IdentityHash(slotID, "", "", ""))
		if err != nil {
			return nil, err
		}
		if final == nil || final.AgentID != in.AgentID || !sameText(final.Content, in.Content) {
			continue
		}
		claimed, err := addAlias(ctx, tx, final, hash)
		if err != nil || claimed {
			return final, err
		}
	}
	return nil, nil //nolint:nilnil // nil means "no unclaimed answer", which is not an error
}

// findTwin matches a turn-slot message with a row that another channel stored
// for the same turn. A final answer without a usable turn ID matches the text
// stored since the last prompt.
func findTwin(ctx context.Context, tx *sql.Tx, in core.MessageInput, hash string) (*core.Message, error) {
	const byTurn = selectMessages + " WHERE " + inTurn + " AND m.role = ? AND " + metaAgentID + " = ? ORDER BY m.seq DESC LIMIT ?"
	const sincePrompt = selectMessages + ` WHERE m.conversation_id = ? AND m.seq > COALESCE((SELECT seq FROM messages
WHERE conversation_id = ? AND role = 'user' ORDER BY seq DESC LIMIT 1), 0) AND m.role = ? AND ` + metaAgentID + ` = ? ORDER BY m.seq DESC LIMIT ?`
	rows, err := queryMessages(ctx, tx, byTurn, in.ConversationID, in.TurnID, string(in.Role), in.AgentID, maxTwinCandidates)
	if err != nil {
		return nil, err
	}
	if in.Role == core.RoleAssistant {
		recent, rErr := queryMessages(ctx, tx, sincePrompt, in.ConversationID, in.ConversationID, string(in.Role), in.AgentID, maxTwinCandidates)
		if rErr != nil {
			return nil, rErr
		}
		rows = append(rows, recent...)
	}
	for i := range rows {
		if !sameText(rows[i].Content, in.Content) {
			continue
		}
		claimed, aErr := addAlias(ctx, tx, &rows[i], hash)
		if aErr != nil || claimed {
			return &rows[i], aErr
		}
	}
	return nil, nil //nolint:nilnil // nil means "no twin", which is not an error
}

// selectMessages starts a query whose rows scanMessage reads.
const selectMessages = "SELECT " + messageColumns + fromMessages

// inTurn selects the messages of one conversation and turn. It compares columns of
// message_meta, so the search starts at the turn index.
const inTurn = "mm.conversation_id = ? AND mm.turn_id = ? AND mm.turn_id <> ''"

func queryMessages(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]core.Message, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: query messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []core.Message
	for rows.Next() {
		m, sErr := scanMessage(rows)
		if sErr != nil {
			return nil, fmt.Errorf("store: scan message: %w", sErr)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate messages: %w", err)
	}
	return out, nil
}

// addAlias records hash as a second identity of m. It reports false when m
// already has one.
func addAlias(ctx context.Context, tx *sql.Tx, m *core.Message, hash string) (bool, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO message_aliases (conversation_id, identity_hash, message_id)
SELECT ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM message_aliases WHERE message_id = ?)`,
		m.ConversationID, hash, m.ID, m.ID)
	if err != nil {
		return false, fmt.Errorf("store: alias message: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: alias message: %w", err)
	}
	return n == 1, nil
}

// enrichStored fills in metadata that the first report of a message lacked. It
// never replaces a known value and never touches content.
func enrichStored(ctx context.Context, tx *sql.Tx, m *core.Message, in core.MessageInput) error {
	changed := false
	if m.Origin == core.OriginUnknown && in.Origin != "" && in.Origin != core.OriginUnknown {
		m.Origin, changed = in.Origin, true
	}
	if m.EventAt.IsZero() && !in.EventAt.IsZero() {
		m.EventAt, changed = in.EventAt.UTC(), true
	}
	if m.TurnID == "" && in.TurnID != "" {
		m.TurnID, changed = in.TurnID, true
	}
	if m.AgentID == "" && in.AgentID != "" {
		m.AgentID, changed = in.AgentID, true
	}
	if !changed {
		return nil
	}
	return saveMeta(ctx, tx, m)
}

// applyOriginHint labels the prompts of a turn that have no known origin. When
// the text differs (a host can rewrite a prompt before it logs it), only human
// evidence for a turn with a single prompt is conclusive.
func applyOriginHint(ctx context.Context, tx *sql.Tx, conversationID string, hint core.OriginHint) error {
	if hint.TurnID == "" || !hint.Origin.Valid() || hint.Origin == core.OriginUnknown {
		return nil
	}
	prompts, err := queryMessages(ctx, tx,
		selectMessages+" WHERE "+inTurn+" AND m.role = 'user' ORDER BY m.seq", conversationID, hint.TurnID)
	if err != nil {
		return err
	}
	onlyPrompt := len(prompts) == 1 && hint.Origin == core.OriginHuman
	for i := range prompts {
		if hint.Content != "" && !onlyPrompt && !sameText(prompts[i].Content, hint.Content) {
			continue
		}
		if err := enrichStored(ctx, tx, &prompts[i], core.MessageInput{Origin: hint.Origin, EventAt: hint.EventAt}); err != nil {
			return err
		}
	}
	return nil
}

func sameText(a, b string) bool {
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

// TranscriptCursor returns the saved read position for a transcript, or a cursor
// at the start when there is none.
func (s *SQLite) TranscriptCursor(ctx context.Context, conversationID, path string) (core.TranscriptCursor, error) {
	cursor := core.TranscriptCursor{Path: path}
	err := s.db.QueryRowContext(ctx,
		"SELECT byte_offset, fingerprint, state FROM transcript_cursors WHERE conversation_id = ? AND path = ?",
		conversationID, path).Scan(&cursor.Offset, &cursor.Fingerprint, &cursor.State)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return cursor, fmt.Errorf("store: load transcript cursor: %w", err)
	}
	return cursor, nil
}

// saveCursor overwrites the stored position. Parallel hooks can finish out of
// order and move it back; that only repeats reads, because appends are idempotent.
func saveCursor(ctx context.Context, tx *sql.Tx, conversationID string, cursor core.TranscriptCursor, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `
INSERT INTO transcript_cursors (conversation_id, path, byte_offset, fingerprint, state, updated_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (conversation_id, path) DO UPDATE SET
    byte_offset = excluded.byte_offset, fingerprint = excluded.fingerprint,
    state = excluded.state, updated_at = excluded.updated_at`,
		conversationID, cursor.Path, cursor.Offset, cursor.Fingerprint, cursor.State, fmtTime(now)); err != nil {
		return fmt.Errorf("store: save transcript cursor: %w", err)
	}
	return nil
}
