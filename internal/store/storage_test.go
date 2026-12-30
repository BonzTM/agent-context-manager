package store

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/testutil"
)

const (
	legacyConversation = "conv_old"
	legacyMessages     = 12
	// legacyFTSInsert is the statement that acm 1.4 runs after each message insert.
	legacyFTSInsert = "INSERT INTO messages_fts (content, message_id, conversation_id, role) VALUES (?, ?, ?, ?)"
)

var smallSteps = StepLimits{Rows: 5, Bytes: 1 << 20}

func openStore(t *testing.T, path string) (*SQLite, *DB) {
	t.Helper()
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.MigrateUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	return NewSQLite(db, core.SystemClock{}), db
}

func legacyInput(index int) core.MessageInput {
	text := strings.Repeat(fmt.Sprintf("payload%d ", index), 12)
	if index%3 == 0 {
		input, output := fmt.Sprintf(`{"command":%q}`, text), fmt.Sprintf(`{"stdout":%q}`, text)
		return core.MessageInput{
			ConversationID: legacyConversation, Role: core.RoleTool, ToolName: "Bash",
			Content: "[tool Bash]\ninput: " + input + "\noutput: common shared " + output,
			Raw:     fmt.Sprintf(`{"cwd":"/work","tool_input":%s,"tool_response":%s,"transcript_path":"/t.jsonl"}`, input, output),
		}
	}
	content := fmt.Sprintf("common talk%d %s", index, text)
	raw, err := json.Marshal(map[string]string{"cwd": "/work", "prompt": content, "transcript_path": "/t.jsonl"})
	if err != nil {
		panic(err)
	}
	return core.MessageInput{ConversationID: legacyConversation, Role: core.RoleUser, Content: content, Raw: string(raw)}
}

// oldBinaryAppend stores a message exactly like acm 1.4.
func oldBinaryAppend(ctx context.Context, db *DB, seq int, in core.MessageInput) (err error) {
	hash := core.IdentityHash(in.ExternalID, string(in.Role), in.Content, in.Raw)
	id := core.DeriveMessageID(in.ConversationID, hash)
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackOnErr(tx, &err)
	if _, err = tx.ExecContext(ctx, `INSERT INTO messages (id, conversation_id, seq, role, content, token_count, tool_name, external_id, identity_hash, raw, created_at)
VALUES (?, ?, ?, ?, ?, 1, ?, '', ?, ?, '2026-01-01T00:00:00Z')`, id, in.ConversationID, seq, string(in.Role), in.Content, in.ToolName, hash, in.Raw); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, legacyFTSInsert, in.Content, id, in.ConversationID, string(in.Role)); err != nil {
		return err
	}
	return tx.Commit()
}

// newLegacyDatabase writes a database with the schema and the rows of acm 1.4.
func newLegacyDatabase(t *testing.T) string {
	t.Helper()
	const lastReleasedMigration = 6
	path := filepath.Join(t.TempDir(), "acm.db")
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	moveSchema(t, db, lastReleasedMigration)
	if _, err := db.sql.ExecContext(t.Context(), `INSERT INTO conversations (id, agent, session_id, created_at, updated_at)
VALUES (?, 'claude-code', 's', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, legacyConversation); err != nil {
		t.Fatal(err)
	}
	for index := range legacyMessages {
		if err := oldBinaryAppend(t.Context(), db, index+1, legacyInput(index)); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func moveSchema(t *testing.T, db *DB, version int64) {
	t.Helper()
	gooseMu.Lock()
	defer gooseMu.Unlock()
	goose.SetBaseFS(migrationsFS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect(migrationsDialect); err != nil {
		t.Fatal(err)
	}
	current, err := goose.GetDBVersionContext(t.Context(), db.sql)
	if err != nil {
		t.Fatal(err)
	}
	move := goose.UpToContext
	if current > version {
		move = goose.DownToContext
	}
	if err := move(t.Context(), db.sql, "migrations", version); err != nil {
		t.Fatal(err)
	}
}

func finishUpgrade(t *testing.T, sq *SQLite) {
	t.Helper()
	for range 1000 {
		step, err := sq.UpgradeStorageStep(t.Context(), smallSteps)
		if err != nil {
			t.Fatal(err)
		}
		if step.Phase == PhaseDone {
			return
		}
	}
	t.Fatal("upgrade does not end")
}

func assertStoreHealthy(t *testing.T, db *DB) {
	t.Helper()
	if health, err := CheckHealth(t.Context(), db); err != nil || !health.OK() {
		t.Fatalf("health = %+v, %v", health, err)
	}
}

func hitIDs(t *testing.T, sq *SQLite, q core.SearchQuery) []string {
	t.Helper()
	q.Limit = 100
	hits, err := sq.SearchMessages(t.Context(), q)
	if err != nil {
		t.Fatalf("search %+v: %v", q, err)
	}
	ids := make([]string, 0, len(hits))
	for _, hit := range hits {
		ids = append(ids, hit.Message.ID)
	}
	slices.Sort(ids)
	return ids
}

var parityQueries = []core.SearchQuery{
	{Text: "common"},
	{Text: "common", TalkOnly: true},
	{Text: "payload3 payload4", Any: true},
	{Text: "payload3 payload4", Any: true, TalkOnly: true},
	{Text: "common", ConversationID: legacyConversation},
	{Text: "common", ConversationID: legacyConversation, TalkOnly: true},
	{Text: "common", ConversationID: "conv_other"},
	{Text: "PAYLOAD5", Mode: core.SearchSubstr},
	{Text: "payload3", Mode: core.SearchSubstr, TalkOnly: true},
	{Text: "absent"},
}

func searchAll(t *testing.T, sq *SQLite) [][]string {
	t.Helper()
	results := make([][]string, 0, len(parityQueries))
	for _, query := range parityQueries {
		results = append(results, hitIDs(t, sq, query))
	}
	return results
}

func TestNewDatabaseStartsUpgraded(t *testing.T) {
	sq, db := openStore(t, filepath.Join(t.TempDir(), "acm.db"))
	status, err := sq.StorageStatus(t.Context())
	if err != nil || !status.Done() {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if found, err := hasTable(t.Context(), db.sql, legacyIndex); err != nil || found {
		t.Fatalf("old index exists: %t %v", found, err)
	}
}

// Every step is followed by a new process, which checks that search, health,
// replay and new captures work in that state.
func TestUpgradeResumesAfterAnInterruptionAtEveryStep(t *testing.T) {
	path := newLegacyDatabase(t)
	sq, _ := openStore(t, path)
	want := searchAll(t, sq)
	if len(want[0]) != legacyMessages || len(want[1]) != 8 {
		t.Fatalf("fixture finds %d and %d messages", len(want[0]), len(want[1]))
	}
	seen := make(map[UpgradePhase]bool)
	for number := range 200 {
		next, db := openStore(t, path)
		if got := searchAll(t, next); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("results differ before step %d:\n got %v\nwant %v", number, got, want)
		}
		assertStoreHealthy(t, db)
		captureDuringUpgrade(t, next, number)
		step, err := next.UpgradeStorageStep(t.Context(), StepLimits{Rows: 3, Bytes: 1 << 20})
		if err != nil {
			t.Fatal(err)
		}
		seen[step.Phase] = true
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if step.Phase == PhaseDone {
			break
		}
	}
	for _, phase := range []UpgradePhase{PhaseIndex, PhaseSwitch, PhaseRetire, PhasePayload, PhaseDone} {
		if !seen[phase] {
			t.Errorf("no step did phase %s", phase)
		}
	}
	status, err := sq.StorageStatus(t.Context())
	if err != nil || !status.Done() || status.Indexed != status.Messages {
		t.Fatalf("status = %+v, %v", status, err)
	}
	assertPayloadsReduced(t, sq)
}

// captureDuringUpgrade replays an old event, which must not be stored again, and
// adds a message to another conversation.
func captureDuringUpgrade(t *testing.T, sq *SQLite, number int) {
	t.Helper()
	if _, created, err := sq.AppendMessage(t.Context(), legacyInput(number%legacyMessages)); err != nil || created {
		t.Fatalf("replay at step %d: created=%t, %v", number, created, err)
	}
	conversation, err := sq.EnsureConversation(t.Context(), core.ConversationInput{Agent: core.AgentCodex, SessionID: "live"})
	if err != nil {
		t.Fatal(err)
	}
	word := fmt.Sprintf("live%d", number)
	if _, created, err := sq.AppendMessage(t.Context(), core.MessageInput{ConversationID: conversation.ID, Role: core.RoleUser, Content: word}); err != nil || !created {
		t.Fatalf("capture at step %d: created=%t, %v", number, created, err)
	}
	if got := hitIDs(t, sq, core.SearchQuery{Text: word}); len(got) != 1 {
		t.Fatalf("capture at step %d is found %d times", number, len(got))
	}
}

func assertPayloadsReduced(t *testing.T, sq *SQLite) {
	t.Helper()
	messages, err := sq.ListMessages(t.Context(), legacyConversation, 0, 0)
	if err != nil || len(messages) != legacyMessages {
		t.Fatalf("%d messages, %v", len(messages), err)
	}
	for index, message := range messages {
		in := legacyInput(index)
		if message.Content != in.Content || message.IdentityHash != core.IdentityHash("", string(in.Role), in.Content, in.Raw) {
			t.Fatalf("message %d changed", index)
		}
		if strings.Contains(message.Raw, "payload") || !strings.Contains(message.Raw, `"transcript_path":"/t.jsonl"`) || !strings.Contains(message.Raw, omittedKey) {
			t.Fatalf("raw %d = %s", index, message.Raw)
		}
	}
}

func TestCancelledStepChangesNothing(t *testing.T) {
	sq, _ := openStore(t, newLegacyDatabase(t))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := sq.UpgradeStorageStep(ctx, smallSteps); err == nil {
		t.Fatal("cancelled step succeeded")
	}
	if status, err := sq.StorageStatus(t.Context()); err != nil || status.Indexed != 0 {
		t.Fatalf("status = %+v, %v", status, err)
	}
}

func TestStepLimits(t *testing.T) {
	sq, _ := openStore(t, newLegacyDatabase(t))
	if _, err := sq.UpgradeStorageStep(t.Context(), StepLimits{}); err == nil {
		t.Fatal("empty limits were accepted")
	}
	if step, err := sq.UpgradeStorageStep(t.Context(), StepLimits{Rows: 100, Bytes: 1}); err != nil || step.Rows != 1 {
		t.Fatalf("a row above the byte limit: %+v, %v", step, err)
	}
	if step, err := sq.UpgradeStorageStep(t.Context(), StepLimits{Rows: 4, Bytes: 1 << 20}); err != nil || step.Rows != 4 {
		t.Fatalf("row limit: %+v, %v", step, err)
	}
}

// An acm 1.4 process can still write while the upgrade is open. The triggers index
// its rows. After the switch it must fail and store nothing.
func TestOldBinaryIsHandledBeforeTheSwitchAndFailsAfterIt(t *testing.T) {
	sq, db := openStore(t, newLegacyDatabase(t))
	if _, err := sq.UpgradeStorageStep(t.Context(), smallSteps); err != nil {
		t.Fatal(err)
	}
	in := core.MessageInput{ConversationID: legacyConversation, Role: core.RoleUser, Content: "oldwriter"}
	if err := oldBinaryAppend(t.Context(), db, legacyMessages+1, in); err != nil {
		t.Fatal(err)
	}
	// acm 1.4 prunes with these two statements and does not know the new indexes.
	for _, statement := range []string{"DELETE FROM messages_fts WHERE message_id = ?", "DELETE FROM messages WHERE id = ?"} {
		if _, err := db.sql.ExecContext(t.Context(), statement, messageIDOf(legacyInput(0))); err != nil {
			t.Fatal(err)
		}
	}
	finishUpgrade(t, sq)
	assertStoreHealthy(t, db)
	if got := hitIDs(t, sq, core.SearchQuery{Text: "oldwriter"}); len(got) != 1 {
		t.Fatalf("old writer's message is found %d times", len(got))
	}
	in.Content = "toolate"
	if err := oldBinaryAppend(t.Context(), db, legacyMessages+2, in); err == nil || !strings.Contains(err.Error(), "no such table: messages_fts") {
		t.Fatalf("old writer after the switch: %v", err)
	}
	if got := hitIDs(t, sq, core.SearchQuery{Text: "toolate", Mode: core.SearchSubstr}); len(got) != 0 {
		t.Fatal("failed capture left a row")
	}
	assertStoreHealthy(t, db)
}

func messageIDOf(in core.MessageInput) string {
	return core.DeriveMessageID(in.ConversationID, core.IdentityHash(in.ExternalID, string(in.Role), in.Content, in.Raw))
}

// VACUUM can renumber messages, so a saved position can point behind rows that are
// not indexed.
func TestUpgradeFindsRowsBehindItsPosition(t *testing.T) {
	sq, db := openStore(t, newLegacyDatabase(t))
	if _, err := db.sql.ExecContext(t.Context(), "INSERT INTO meta (key, value) VALUES (?, '10')", indexCursorKey); err != nil {
		t.Fatal(err)
	}
	if _, err := sq.UpgradeStorageStep(t.Context(), smallSteps); err != nil {
		t.Fatal(err)
	}
	if err := sq.Reclaim(t.Context()); err != nil {
		t.Fatal(err)
	}
	finishUpgrade(t, sq)
	assertStoreHealthy(t, db)
	if got := hitIDs(t, sq, core.SearchQuery{Text: "common"}); len(got) != legacyMessages {
		t.Fatalf("found %d messages", len(got))
	}
}

func TestDocumentIDsSurviveVacuumAfterDeletes(t *testing.T) {
	sq, db := openStore(t, newLegacyDatabase(t))
	finishUpgrade(t, sq)
	if _, err := db.sql.ExecContext(t.Context(), "DELETE FROM messages WHERE seq < 5"); err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(t.TempDir(), "copy.db")
	if _, err := db.sql.ExecContext(t.Context(), "VACUUM INTO ?", copyPath); err != nil {
		t.Fatal(err)
	}
	if err := sq.Reclaim(t.Context()); err != nil {
		t.Fatal(err)
	}
	copied, copiedDB := openStore(t, copyPath)
	for name, target := range map[string]*SQLite{"vacuum": sq, "vacuum into": copied} {
		for index := range legacyMessages {
			want := []string{messageIDOf(legacyInput(index))}
			if index < 4 {
				want = []string{}
			}
			if got := hitIDs(t, target, core.SearchQuery{Text: fmt.Sprintf("payload%d", index)}); !slices.Equal(got, want) {
				t.Errorf("%s: payload%d finds %v, want %v", name, index, got, want)
			}
		}
	}
	assertStoreHealthy(t, copiedDB)
}

func TestHookStepSkipsABusyDatabase(t *testing.T) {
	path := newLegacyDatabase(t)
	sq, _ := openStore(t, path)
	_, other := openStore(t, path)
	tx, err := other.sql.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := sq.TryUpgradeStorageStep(t.Context(), smallSteps); ok || err != nil {
		t.Fatalf("busy database: ok=%t, %v", ok, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if step, ok, err := sq.TryUpgradeStorageStep(t.Context(), smallSteps); !ok || err != nil || step.Rows != smallSteps.Rows {
		t.Fatalf("free database: %+v ok=%t, %v", step, ok, err)
	}
	var timeout int
	if err := sq.db.QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&timeout); err != nil || timeout != 5000 {
		t.Fatalf("busy timeout = %d, %v", timeout, err)
	}
}

func TestChangedTextIsIndexedAgain(t *testing.T) {
	for _, upgraded := range []bool{false, true} {
		sq, db := openStore(t, newLegacyDatabase(t))
		finishUpgrade(t, sq)
		if !upgraded {
			revertLayout(t, db)
			if _, err := sq.UpgradeStorageStep(t.Context(), StepLimits{Rows: 100, Bytes: 1 << 20}); err != nil {
				t.Fatal(err)
			}
		}
		for _, index := range []int{3, 4} { // a tool row and a talk row
			if _, err := db.sql.ExecContext(t.Context(), "UPDATE messages SET content = 'rewritten' WHERE id = ?", messageIDOf(legacyInput(index))); err != nil {
				t.Fatal(err)
			}
		}
		for table, word := range map[string]string{toolIndex: "payload3", talkIndex: "payload4"} {
			if got := countMatches(t, db, table, word); got != 0 {
				t.Errorf("upgraded=%t: %s still finds the old text", upgraded, table)
			}
			if got := countMatches(t, db, table, "rewritten"); got != 1 {
				t.Errorf("upgraded=%t: %s finds the new text %d times", upgraded, table, got)
			}
		}
	}
}

func countMatches(t *testing.T, db *DB, table, word string) int {
	t.Helper()
	var count int
	if err := db.sql.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table+" WHERE "+table+" MATCH ?", word).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func revertLayout(t *testing.T, db *DB) {
	t.Helper()
	for _, statement := range testutil.LegacySearchLayout() {
		if _, err := db.sql.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStorageMigrationCanBeTakenBack(t *testing.T) {
	const before = 8
	for _, upgraded := range []bool{false, true} {
		path := newLegacyDatabase(t)
		sq, db := openStore(t, path)
		if upgraded {
			finishUpgrade(t, sq)
		}
		moveSchema(t, db, before)
		if got := countMatches(t, db, legacyIndex, "common"); got != legacyMessages {
			t.Fatalf("upgraded=%t: old index finds %d messages", upgraded, got)
		}
		again, _ := openStore(t, path)
		finishUpgrade(t, again)
		if got := hitIDs(t, again, core.SearchQuery{Text: "common"}); len(got) != legacyMessages {
			t.Fatalf("upgraded=%t: found %d messages", upgraded, len(got))
		}
	}
}

func TestUnknownLayoutIsRefused(t *testing.T) {
	sq, db := openStore(t, filepath.Join(t.TempDir(), "acm.db"))
	if _, err := db.sql.ExecContext(t.Context(), "UPDATE meta SET value = 'future' WHERE key = ?", layoutKey); err != nil {
		t.Fatal(err)
	}
	if _, err := sq.SearchMessages(t.Context(), core.SearchQuery{Text: "x"}); err == nil || !strings.Contains(err.Error(), "update acm") {
		t.Fatalf("err = %v", err)
	}
}
