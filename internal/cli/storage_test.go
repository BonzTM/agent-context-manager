package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/store"
	"github.com/bonztm/agent-context-manager/internal/testutil"
)

// storageState brings a filled database into one stage of the storage upgrade.
type storageState struct {
	name  string
	apply func(t *testing.T, dbPath string)
}

func storageStates() []storageState {
	until := func(phase store.UpgradePhase) func(*testing.T, string) {
		return func(t *testing.T, dbPath string) {
			t.Helper()
			revertStorage(t, dbPath)
			stepStorage(t, dbPath, phase)
		}
	}
	return []storageState{
		{"ready", func(*testing.T, string) {}},
		{"pending", revertStorage},
		{"indexing", until(store.PhaseIndex)},
		{"retiring", until(store.PhaseSwitch)},
		{"reducing", until(store.PhasePayload)},
	}
}

func revertStorage(t *testing.T, dbPath string) {
	t.Helper()
	db := holdDatabaseOpen(t, dbPath)
	defer func() { _ = db.Close() }()
	for _, statement := range testutil.LegacySearchLayout() {
		if _, err := db.SQL().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

// stepStorage does upgrade steps of one row, up to the first step of phase.
func stepStorage(t *testing.T, dbPath string, phase store.UpgradePhase) {
	t.Helper()
	db := holdDatabaseOpen(t, dbPath)
	defer func() { _ = db.Close() }()
	sq := store.NewSQLite(db, core.SystemClock{})
	for range 1000 {
		step, err := sq.UpgradeStorageStep(t.Context(), store.StepLimits{Rows: 1, Bytes: 1})
		if err != nil {
			t.Fatal(err)
		}
		if step.Phase == phase {
			return
		}
	}
	t.Fatalf("no step did phase %s", phase)
}

func seedStorage(t *testing.T, messages int) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "acm.db")
	var items strings.Builder
	for index := range messages {
		if index > 0 {
			items.WriteByte(',')
		}
		role := "user"
		if index%2 == 1 {
			role = "tool"
		}
		fmt.Fprintf(&items, `{"role":%q,"content":"stored word%d","external_id":"e%d"}`, role, index, index)
	}
	runACM(t, dbPath, fmt.Sprintf(`{"agent":"claude-code","session_id":"old","messages":[%s]}`, items.String()), "ingest")
	revertStorage(t, dbPath)
	return dbPath
}

func assertUpgraded(t *testing.T, dbPath string) {
	t.Helper()
	db := holdDatabaseOpen(t, dbPath)
	status, err := store.NewSQLite(db, core.SystemClock{}).StorageStatus(t.Context())
	if err != nil || !status.Done() {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if health, err := store.CheckHealth(t.Context(), db); err != nil || !health.OK() {
		t.Fatalf("health = %+v, %v", health, err)
	}
}

func TestStorageUpgradeCommand(t *testing.T) {
	dbPath := seedStorage(t, 20)
	t.Setenv("HOME", t.TempDir())
	if output := runACM(t, dbPath, "", "doctor"); !strings.Contains(output, "indexed 0/20 messages, 20 payloads left; run 'acm storage upgrade'") {
		t.Fatalf("doctor = %q", output)
	}
	output := runACM(t, dbPath, "", "storage", "upgrade")
	if !strings.Contains(output, "storage upgrade complete: messages=20") || !strings.Contains(output, "longest_lock=") {
		t.Fatalf("upgrade = %q", output)
	}
	assertUpgraded(t, dbPath)
	if output := runACM(t, dbPath, "", "doctor"); !strings.Contains(output, "storage:        upgraded") {
		t.Fatalf("doctor = %q", output)
	}
	if output := runACM(t, dbPath, "", "storage", "upgrade"); !strings.Contains(output, "complete: messages=20") {
		t.Fatalf("second upgrade = %q", output)
	}
}

func TestStorageReclaimRefusesWhileAnAgentIsActive(t *testing.T) {
	dbPath := seedStorage(t, 200)
	if err := runACMError(t, dbPath, "storage", "upgrade", "--reclaim"); err == nil || !strings.Contains(err.Error(), "stop your agents") {
		t.Fatalf("err = %v", err)
	}
	assertUpgraded(t, dbPath) // the refusal concerns only the VACUUM
	if output := runACM(t, dbPath, "", "storage", "upgrade", "--reclaim", "--allow-active"); !strings.Contains(output, "database locked for") {
		t.Fatalf("reclaim = %q", output)
	}
	if free := queryStrings(t, dbPath, "SELECT freelist_count FROM pragma_freelist_count"); free[0] != "0" {
		t.Fatalf("unused pages = %s", free[0])
	}
	if output := runACM(t, dbPath, "", "grep", "word7"); !strings.Contains(output, "[word7]") {
		t.Fatalf("grep = %q", output)
	}
}

func TestStorageUpgradeStopsOnCancellationAndContinues(t *testing.T) {
	dbPath := seedStorage(t, 20)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	root := newRootCmd()
	root.SetArgs([]string{"--db", dbPath, "storage", "upgrade"})
	if err := root.ExecuteContext(ctx); err == nil {
		t.Fatal("cancelled upgrade succeeded")
	}
	runACM(t, dbPath, "", "storage", "upgrade")
	assertUpgraded(t, dbPath)
}

// Every host event that ends a turn moves the upgrade on, so a small database
// needs no command.
func TestEndOfTurnHooksFinishTheUpgrade(t *testing.T) {
	for _, host := range []struct{ agent, event, payload string }{
		{"claude-code", "Stop", `{"session_id":"s","last_assistant_message":"answer %d","prompt_id":"p%d"}`},
		{"codex", "Stop", `{"session_id":"s","last_assistant_message":"answer %d","turn_id":"p%d"}`},
		{"codex", "agent-turn-complete", `{"thread-id":"s","last-assistant-message":"answer %d","turn-id":"p%d"}`},
		{"antigravity", "Stop", `{"conversationId":"s","note":"%d %d"}`},
	} {
		t.Run(host.agent+" "+host.event, func(t *testing.T) {
			dbPath := seedStorage(t, 20)
			for turn := range 8 {
				runACM(t, dbPath, fmt.Sprintf(host.payload, turn, turn), "hook", "--agent", host.agent, "--event", host.event)
			}
			assertUpgraded(t, dbPath)
		})
	}
}

func TestParallelHooksDuringTheUpgrade(t *testing.T) {
	const workers, each = 4, 6
	dbPath := seedStorage(t, 1500)
	acm := func(stdin string, args ...string) error {
		cmd := exec.CommandContext(t.Context(), os.Args[0], append([]string{"--db", dbPath}, args...)...)
		cmd.Env = append(os.Environ(), helperProcessEnv+"=1")
		cmd.Stdin = strings.NewReader(stdin)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		return nil
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := acm("", "storage", "upgrade"); err != nil {
			t.Errorf("upgrade: %v", err)
		}
	})
	for worker := range workers {
		wg.Go(func() {
			for index := range each {
				payload := fmt.Sprintf(`{"session_id":"live%d","tool_name":"Bash","tool_use_id":"t%d","tool_input":{},"tool_response":{"o":"livecapture"}}`, worker, index)
				if err := acm(payload, "hook", "--agent", "claude-code", "--event", "PostToolUse"); err != nil {
					t.Errorf("hook: %v", err)
				}
			}
		})
	}
	wg.Wait()
	assertUpgraded(t, dbPath)
	var results grepResult
	if err := json.Unmarshal([]byte(runACM(t, dbPath, "", "grep", "livecapture", "--limit", "100", "--json")), &results); err != nil || len(results.Messages) != workers*each {
		t.Fatalf("found %d captures, %v", len(results.Messages), err)
	}
}

func TestBackupIsSearchableInEveryStorageState(t *testing.T) {
	for _, state := range storageStates() {
		t.Run(state.name, func(t *testing.T) {
			dbPath := seedStorage(t, 6)
			runACM(t, dbPath, "", "storage", "upgrade")
			state.apply(t, dbPath)
			backup := filepath.Join(t.TempDir(), "backup.db")
			runACM(t, dbPath, "", "backup", backup)
			for _, args := range [][]string{{"grep", "word3"}, {"grep", "--substr", "WORD3"}} {
				if output := runACM(t, backup, "", args...); !strings.Contains(output, "msg_") {
					t.Fatalf("%v = %q", args, output)
				}
			}
			runACM(t, backup, "", "storage", "upgrade")
			assertUpgraded(t, backup)
		})
	}
}

// Backfill reads the transcript path from the stored payload, so a reduced payload
// must keep it.
func TestBackfillReadsReducedPayloads(t *testing.T) {
	h := newHostSession(t, core.AgentClaude)
	prompt := strings.TrimSpace(strings.Repeat("long prompt ", 20))
	first, lost := h.stamp(), h.claudeText("a1", "lost text")
	h.write(h.claudePrompt(prompt, ""), lost)
	raw := h.payload(map[string]any{"prompt": prompt})
	message := fmt.Sprintf(`{"agent":"claude-code","session_id":"s1","messages":[
		{"role":"user","content":%q,"external_id":"p1:input:0","event_at":%q,"raw":%q}]}`, prompt, first, raw)
	runACM(t, h.db, message, "ingest")
	if stored := queryStrings(t, h.db, "SELECT raw FROM messages"); strings.Contains(stored[0], "long prompt") || !strings.Contains(stored[0], "_acm_omitted") {
		t.Fatalf("raw = %s", stored[0])
	}
	if again := runACM(t, h.db, message, "ingest"); !strings.Contains(again, "appended 0, deduped 1") {
		t.Fatalf("replay = %q", again)
	}
	runACM(t, h.db, "", "backfill", "--apply")
	h.assertOrder("user "+prompt, "assistant lost text")
}
