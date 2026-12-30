package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/privacy"
	"github.com/bonztm/agent-context-manager/internal/store"
)

// scrubMarker is part of every fake secret, so one search proves absence.
const scrubMarker = "Fake" + "9Leak"

func fakeSecretText() string {
	body := scrubMarker + "0123456789" + "abcdefABCDEF"
	return strings.Join([]string{
		`{"password":"` + body + `","api_key":"` + body + `"}`,
		`password: "` + body + `"`,
		"GITEA_TOKEN=" + body,
		"AWS_SECRET_ACCESS_KEY=" + body,
		"secret_key=" + body,
		"\tkey = AQ" + body + "==",
		"postgres://user:" + body + "@db.test/app",
		"xo" + "xb-0000-" + body,
		"Authorization: Basic " + body + "=",
		"Set-Cookie: sid=" + body + "; Path=/",
		"tool --password " + body,
		"-----BEGIN PRIVATE KEY-----\n" + body + "\n-----END PRIVATE KEY-----",
	}, "\n")
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// assertNoSecretBytes searches every file below root. The comparison ignores
// case because the full-text index stores folded terms.
func assertNoSecretBytes(t *testing.T, root string) {
	t.Helper()
	needle := bytes.ToLower([]byte(scrubMarker))
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(bytes.ToLower(content), needle) {
			t.Errorf("secret bytes remain in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func holdDatabaseOpen(t *testing.T, dbPath string) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestCaptureNeverStoresSecretsOnAnyHost(t *testing.T) {
	secret := fakeSecretText()
	nested := mustJSON(t, map[string]string{"inner": mustJSON(t, map[string]string{"text": secret})})
	transcript := func(t *testing.T, lines ...any) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "transcript.jsonl")
		var content strings.Builder
		for _, line := range lines {
			content.WriteString(mustJSON(t, line) + "\n")
		}
		if err := os.WriteFile(path, []byte(content.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	toolEvent := map[string]any{
		"session_id": "s", "tool_use_id": "u1", "tool_name": "Bash",
		"tool_input": map[string]any{"command": secret}, "tool_response": map[string]any{"stdout": nested},
	}
	stringOutput := map[string]any{
		"session_id": "s", "tool_use_id": "u2", "tool_name": "Read", "tool_input": map[string]any{"argv": []string{"x", "--password", scrubMarker + "1"}},
		"tool_response": secret,
	}
	prompt := map[string]any{"session_id": "s", "turn_id": "t1", "prompt": secret}
	type event struct {
		name    string
		payload any
	}
	tests := map[string][]event{
		"claude-code": {
			{"PostToolUse", toolEvent},
			{"PostToolUse", stringOutput},
			{"UserPromptSubmit", prompt},
			{"Stop", map[string]any{"session_id": "s", "transcript_path": transcript(t, map[string]any{
				"type": "assistant", "uuid": "a1", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": secret}}},
			})}},
		},
		"codex": {
			{"PostToolUse", toolEvent},
			{"UserPromptSubmit", prompt},
			{"agent-turn-complete", map[string]any{"thread-id": "s", "turn-id": "t2", "input-messages": []string{secret}, "last-assistant-message": nested}},
		},
		"antigravity": {
			{"PreInvocation", map[string]any{"conversationId": "s", "invocationNum": 0, "initialNumSteps": 1, "lastUserInput": secret}},
			{"PostToolUse", map[string]any{
				"conversationId": "s", "stepIdx": 2, "error": secret,
				"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": secret, "nested": nested}},
			}},
		},
	}
	for agent, events := range tests {
		t.Run(agent, func(t *testing.T) {
			root := t.TempDir()
			dbPath := filepath.Join(root, "acm.db")
			for _, event := range events {
				runACM(t, dbPath, mustJSON(t, event.payload), "hook", "--agent", agent, "--event", event.name)
			}
			assertScrubStored(t, dbPath, len(events))
			assertRawIsJSON(t, dbPath)
			assertNoSecretBytes(t, root)
		})
	}
}

func TestIngestNeverStoresSecretsForOpenCode(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "acm.db")
	secret := fakeSecretText()
	runACM(t, dbPath, mustJSON(t, map[string]any{
		"agent": "opencode", "session_id": "password=" + scrubMarker + "1", "title": "Fix GITEA_TOKEN=" + scrubMarker + "2",
		"messages": []any{
			map[string]any{"role": "user", "content": secret + strings.Repeat(" filler", 2000), "external_id": "secret=" + scrubMarker + "3"},
			map[string]any{"role": "tool", "content": secret, "tool_name": "run password=" + scrubMarker + "4", "raw": mustJSON(t, map[string]string{"o": secret})},
		},
	}), "ingest")
	assertScrubStored(t, dbPath, 2)
	compactWithOffload(t, dbPath)
	if files, err := filepath.Glob(filepath.Join(root, "files", "*", "*.txt")); err != nil || len(files) == 0 {
		t.Fatalf("no offloaded file to check: %v %v", files, err)
	}
	assertNoSecretBytes(t, root)
}

func compactWithOffload(t *testing.T, dbPath string) {
	t.Helper()
	for _, id := range queryStrings(t, dbPath, "SELECT id FROM conversations") {
		runACM(t, dbPath, "", "compact", id, "--large-file-threshold", "500",
			"--model-context-tokens", "4000", "--soft-fraction", "0.1", "--fresh-tail", "0", "--fresh-tail-tokens", "0",
			"--leaf-chunk-tokens", "300", "--leaf-target-tokens", "250", "--condensed-target-tokens", "40",
			"--condense-chunk-tokens", "300", "--truncate-tokens", "200")
	}
}

func queryStrings(t *testing.T, dbPath, query string, args ...any) []string {
	t.Helper()
	db := holdDatabaseOpen(t, dbPath)
	defer func() { _ = db.Close() }()
	rows, err := db.SQL().QueryContext(t.Context(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return values
}

func assertScrubStored(t *testing.T, dbPath string, atLeast int) {
	t.Helper()
	if got := len(queryStrings(t, dbPath, "SELECT id FROM messages WHERE content LIKE '%[REDACTED:%'")); got < atLeast {
		t.Fatalf("messages with a redaction marker = %d, want at least %d", got, atLeast)
	}
}

func assertRawIsJSON(t *testing.T, dbPath string) {
	t.Helper()
	for _, raw := range queryStrings(t, dbPath, "SELECT raw FROM messages WHERE raw <> ''") {
		if !json.Valid([]byte(raw)) {
			t.Errorf("stored raw payload is not valid JSON: %s", raw)
		}
	}
}

const dirtyPayload = `{"agent":"opencode","session_id":"dirty","title":%s,"messages":[
 {"role":"user","content":%s,"external_id":"m1"},
 {"role":"tool","content":%s,"tool_name":"Bash","external_id":"m2","raw":%s},
 {"role":"assistant","content":"plain neighbor text","external_id":"m3"}]}`

// seedDirtyDatabase stores secrets the way an older version did, then restores
// the default policy. It returns the ingest payload.
func seedDirtyDatabase(t *testing.T, root string) string {
	t.Helper()
	dbPath := filepath.Join(root, "acm.db")
	policy := filepath.Join(root, privacy.FileName)
	if err := os.WriteFile(policy, []byte("redact = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secret := fakeSecretText()
	payload := fmt.Sprintf(dirtyPayload, mustJSON(t, "title password="+scrubMarker+"5"),
		mustJSON(t, secret+strings.Repeat(" filler", 2000)), mustJSON(t, secret),
		mustJSON(t, mustJSON(t, map[string]string{"o": secret})))
	runACM(t, dbPath, payload, "ingest")
	compactWithOffload(t, dbPath)
	if err := os.Remove(policy); err != nil {
		t.Fatal(err)
	}
	assertSeededEverywhere(t, dbPath)
	return payload
}

// assertSeededEverywhere keeps the absence checks honest: every place that a
// scrub cleans must hold the secret first.
func assertSeededEverywhere(t *testing.T, dbPath string) {
	t.Helper()
	for _, query := range []string{
		"SELECT id FROM conversations WHERE title LIKE '%' || ? || '%'",
		"SELECT id FROM messages WHERE content LIKE '%' || ? || '%'",
		"SELECT id FROM messages WHERE raw LIKE '%' || ? || '%'",
		"SELECT id FROM summaries WHERE content LIKE '%' || ? || '%'",
		"SELECT id FROM large_files WHERE exploration_summary LIKE '%' || ? || '%'",
		"SELECT summary_id FROM summaries_fts WHERE content LIKE '%' || ? || '%'",
	} {
		if len(queryStrings(t, dbPath, query, scrubMarker)) == 0 {
			t.Fatalf("seed is missing for %s", query)
		}
	}
	files, err := filepath.Glob(filepath.Join(filepath.Dir(dbPath), "files", "*", "*.txt"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no offloaded file: %v %v", files, err)
	}
	if content, err := os.ReadFile(files[0]); err != nil || !strings.Contains(string(content), scrubMarker) {
		t.Fatalf("offloaded file lacks the secret: %v", err)
	}
}

func TestScrubDryRunReportsOnlyCountsAndChangesNothing(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "acm.db")
	seedDirtyDatabase(t, root)
	const digest = "SELECT id || hex(content) || hex(raw) FROM messages"
	before := queryStrings(t, dbPath, digest)

	output := runACM(t, dbPath, "", "scrub")
	if strings.Contains(output, scrubMarker) {
		t.Fatal("dry run printed a value")
	}
	for _, want := range []string{
		"conversations: scanned=1 matched=1", "messages: scanned=3 matched=2", "messages_fts: scanned=0 matched=0",
		"offloaded files: scanned=1 matched=1", "credential=", "private-key=", "mode=dry-run", "No backup is made",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("output lacks %q:\n%s", want, output)
		}
	}
	if after := queryStrings(t, dbPath, digest); strings.Join(after, "") != strings.Join(before, "") {
		t.Fatal("dry run changed messages")
	}
}

func TestScrubApplyRemovesSecretBytesAndKeepsIdentity(t *testing.T) {
	for _, state := range storageStates() {
		t.Run(state.name, func(t *testing.T) { checkScrubApply(t, state) })
	}
}

func checkScrubApply(t *testing.T, state storageState) {
	t.Helper()
	root := t.TempDir()
	dbPath := filepath.Join(root, "acm.db")
	payload := seedDirtyDatabase(t, root)
	state.apply(t, dbPath)
	const identity = "SELECT id || identity_hash || seq FROM messages ORDER BY id"
	before := queryStrings(t, dbPath, identity)
	// An open second connection keeps the WAL file on disk after the scrub.
	holdDatabaseOpen(t, dbPath)

	output := runACM(t, dbPath, "", "scrub", "--apply", "--allow-active")
	if strings.Contains(output, scrubMarker) || !strings.Contains(output, "mode=apply") {
		t.Fatalf("unexpected apply output (value leaked: %t)", strings.Contains(output, scrubMarker))
	}
	if _, err := os.Stat(dbPath + "-wal"); err != nil {
		t.Fatalf("test needs a WAL file to inspect: %v", err)
	}
	assertNoSecretBytes(t, root)

	if after := queryStrings(t, dbPath, identity); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("identity changed:\n%v\n%v", before, after)
	}
	if again := runACM(t, dbPath, payload, "ingest"); !strings.Contains(again, "appended 0, deduped 3") {
		t.Fatalf("re-ingest = %q", again)
	}
	assertNoSecretBytes(t, root)
	assertRawIsJSON(t, dbPath)
	if found := runACM(t, dbPath, "", "grep", "neighbor"); !strings.Contains(found, "msg_") {
		t.Fatalf("search index lost text: %q", found)
	}
	if found := runACM(t, dbPath, "", "grep", scrubMarker+"0123456789abcdefABCDEF"); !strings.Contains(found, "no matches") {
		t.Fatal("search index still finds the secret")
	}
	health, err := store.CheckHealth(t.Context(), holdDatabaseOpen(t, dbPath))
	if err != nil || !health.OK() {
		t.Fatalf("health = %+v, %v", health, err)
	}
	if second := runACM(t, dbPath, "", "scrub"); !strings.Contains(second, "mode=dry-run matched=0") {
		t.Fatalf("second scrub = %q", second)
	}
}

func TestScrubApplyErasesTextOfDeletedConversations(t *testing.T) {
	for _, state := range storageStates() {
		t.Run(state.name, func(t *testing.T) {
			root := t.TempDir()
			dbPath := filepath.Join(root, "acm.db")
			seedDirtyDatabase(t, root)
			state.apply(t, dbPath)
			output := runACM(t, dbPath, "", "prune", "--older-than", "1ns", "--force", "--apply", "--backup", filepath.Join(t.TempDir(), "b.db"))
			if !strings.Contains(output, "deleted=1") {
				t.Fatalf("prune = %q", output)
			}
			runACM(t, dbPath, "", "scrub", "--apply", "--allow-active")
			assertNoSecretBytes(t, root)
		})
	}
}

func TestScrubBackupIsExplicitAndOldBackupsAreReported(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "acm.db")
	seedDirtyDatabase(t, root)
	if err := runACMError(t, dbPath, "scrub", "--backup", filepath.Join(root, "x.db")); err == nil {
		t.Fatal("--backup without --apply was accepted")
	}
	if output := runACM(t, dbPath, "", "scrub"); strings.Contains(output, "earlier backup") {
		t.Fatalf("reported a backup that does not exist: %q", output)
	}
	backup := filepath.Join(root, "backups", "before.db")
	output := runACM(t, dbPath, "", "scrub", "--apply", "--allow-active", "--backup", backup)
	if !strings.Contains(output, "still holds the secrets") || !strings.Contains(output, "1 earlier backup(s)") {
		t.Fatalf("output lacks backup warnings: %q", output)
	}
	if got := queryStrings(t, backup, "SELECT id FROM messages"); len(got) != 3 {
		t.Fatalf("backup holds %d messages, want 3", len(got))
	}
}

func TestScrubRefusesDisabledRedaction(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, privacy.FileName), []byte("redact = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runACMError(t, filepath.Join(root, "acm.db"), "scrub"); err == nil {
		t.Fatal("scrub ran without rules")
	}
}

func TestScrubContinuesAnInterruptedRun(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "acm.db")
	seedDirtyDatabase(t, root)
	policy, err := privacy.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	db := holdDatabaseOpen(t, dbPath)
	sq := store.NewSQLite(db, core.SystemClock{})
	target := store.ScrubTargets()[0]
	s := &scrubber{store: sq, policy: policy, apply: true}
	var tally scrubTally
	if _, _, err := s.scrubBatch(t.Context(), target, 0, &tally); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := s.scrubBatch(ctx, store.ScrubTargets()[1], 0, &tally); err == nil {
		t.Fatal("cancelled batch reported success")
	}

	output := runACM(t, dbPath, "", "scrub", "--apply", "--allow-active")
	if !strings.Contains(output, "continuing an interrupted scrub at conversations") || !strings.Contains(output, "conversations: scanned=0") {
		t.Fatalf("did not resume: %q", output)
	}
	assertNoSecretBytes(t, root)
	if output := runACM(t, dbPath, "", "scrub", "--apply", "--allow-active"); strings.Contains(output, "continuing") {
		t.Fatalf("cursor survived a completed run: %q", output)
	}
}

func TestScrubRecoversInterruptedFileSwap(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "files", "conv")
	if err := os.MkdirAll(directory, 0o750); err != nil {
		t.Fatal(err)
	}
	secret := "password=" + scrubMarker + "6"
	for name, content := range map[string]string{
		"lost.txt" + scrubOldSuffix: secret, "lost.txt" + scrubNewSuffix: "partial",
		"done.txt": "clean", "done.txt" + scrubOldSuffix: secret,
	} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(directory, "link.txt")); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}

	runACM(t, filepath.Join(root, "acm.db"), "", "scrub", "--apply", "--allow-active")
	if content, err := os.ReadFile(filepath.Join(directory, "lost.txt")); err != nil || string(content) != "password=[REDACTED:credential]" {
		t.Fatalf("recovered file = %q, %v", content, err)
	}
	if leftovers, err := filepath.Glob(filepath.Join(directory, "*.scrub-*")); err != nil || len(leftovers) != 0 {
		t.Fatalf("leftovers = %v, %v", leftovers, err)
	}
	if content, err := os.ReadFile(outside); err != nil || string(content) != secret {
		t.Fatalf("scrub followed a symbolic link: %v", err)
	}
}

func runACMError(t *testing.T, dbPath string, args ...string) error {
	t.Helper()
	root := newRootCmd()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"--db", dbPath}, args...))
	return root.ExecuteContext(t.Context())
}

func TestScrubApplyRefusesWhileAnAgentIsActive(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "acm.db")
	seedDirtyDatabase(t, root)
	const digest = "SELECT hex(content) FROM messages"
	before := queryStrings(t, dbPath, digest)
	err := runACMError(t, dbPath, "scrub", "--apply")
	if err == nil || !strings.Contains(err.Error(), "--allow-active") || !strings.Contains(err.Error(), "nothing changed") {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if after := queryStrings(t, dbPath, digest); strings.Join(after, "") != strings.Join(before, "") {
		t.Fatal("a refused scrub changed messages")
	}

	db := holdDatabaseOpen(t, dbPath)
	if _, err := db.SQL().ExecContext(t.Context(), "UPDATE conversations SET updated_at = '2020-01-01T00:00:00Z'"); err != nil {
		t.Fatal(err)
	}
	if output := runACM(t, dbPath, "", "scrub", "--apply"); !strings.Contains(output, "database locked for") {
		t.Fatalf("output lacks the lock time: %q", output)
	}
	assertNoSecretBytes(t, root)
}

func TestScrubReportsLongLockAndFullDisk(t *testing.T) {
	var out bytes.Buffer
	s := &scrubber{out: &out}
	reportVacuumLock(s.out, hookBusyWait-1)
	if strings.Contains(out.String(), "WARNING") {
		t.Fatalf("short lock warned: %q", out.String())
	}
	reportVacuumLock(s.out, hookBusyWait)
	if !strings.Contains(out.String(), "WARNING") {
		t.Fatalf("long lock did not warn: %q", out.String())
	}
	if err := checkDiskSpace(100, 199); err == nil {
		t.Fatal("accepted a disk that is too full")
	}
	if err := checkDiskSpace(100, 200); err != nil {
		t.Fatal(err)
	}
}

func TestScrubProgressIsThrottledCounts(t *testing.T) {
	var log bytes.Buffer
	s := &scrubber{app: &app{logger: slog.New(slog.NewTextHandler(&log, nil))}}
	s.progress("messages", 500, 9000, scrubTally{matched: 7})
	s.progress("messages", 1000, 9000, scrubTally{matched: 8})
	if got := log.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "row=500 last_row=9000 matched=7") {
		t.Fatalf("progress = %q", got)
	}
}
