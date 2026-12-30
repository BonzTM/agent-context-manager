package cli

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/privacy"
	"github.com/bonztm/agent-context-manager/internal/store"
)

// failingPolicy fails for texts that contain a marker, like a detector that panics.
type failingPolicy struct{ *privacy.Policy }

const failMarker = "breaks-a-detector"

func (p failingPolicy) TryRedactText(value string) (string, privacy.Counts, error) {
	if strings.Contains(value, failMarker) {
		return "", privacy.Counts{}, privacy.ErrDetectorFailed
	}
	return p.Policy.TryRedactText(value)
}

func TestScrubLeavesAndReportsTextThatADetectorCannotCheck(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "acm.db")
	kept := failMarker + " password=" + scrubMarker + "1"
	runACM(t, dbPath, `{"agent":"codex","session_id":"s","messages":[{"role":"user","content":"x","external_id":"1"}]}`, "ingest")
	conversation := core.DeriveConversationID(core.AgentCodex, "s")
	sq := store.NewSQLite(holdDatabaseOpen(t, dbPath), core.SystemClock{})
	for id, content := range map[string]string{"2": kept, "3": "password=" + scrubMarker + "2"} {
		if _, _, err := sq.AppendMessage(t.Context(), core.MessageInput{ConversationID: conversation, Role: core.RoleUser, Content: content, ExternalID: id}); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(root, "files", testConversation, testMessage+"7.txt")
	writeTestFile(t, file, kept, 0o600)
	recordOffloads(t, dbPath, file)

	s := newTestScrubber(t, root)
	policy, loadErr := privacy.Load(root)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	s.policy = failingPolicy{policy}
	err := s.run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "2 row(s) or file(s)") || strings.Contains(err.Error(), scrubMarker) {
		t.Fatalf("err = %v", err)
	}
	assertFile(t, file, kept, 0o600)
	contents := strings.Join(queryStrings(t, dbPath, "SELECT content FROM messages ORDER BY external_id"), "|")
	if contents != "x|"+kept+"|password=[REDACTED:credential]" {
		t.Fatalf("messages = %s", contents)
	}
}

func TestDoctorAndScrubReportMessagesWithoutText(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	dbPath := filepath.Join(root, "acm.db")
	payload := mustJSON(t, map[string]any{"agent": "codex", "session_id": "s", "messages": []any{
		map[string]string{"role": "assistant", "content": privacy.FailedText, "external_id": "1"},
	}})
	runACM(t, dbPath, payload, "ingest")
	if output := runACM(t, dbPath, "", "doctor"); !strings.Contains(output, "1 message(s) have no text") {
		t.Errorf("doctor = %q", output)
	}
	if output := runACM(t, dbPath, "", "scrub"); !strings.Contains(output, "1 message(s) were stored without their text") {
		t.Errorf("scrub = %q", output)
	}
}

func TestFailedRedactionIsRecordedAsAHookFailure(t *testing.T) {
	root := t.TempDir()
	a := &app{clock: core.SystemClock{}, logger: slog.New(slog.DiscardHandler)}
	a.cfg.DBPath = filepath.Join(root, "acm.db")
	a.recordFailedRedaction(core.AgentCodex, "capture", 0)
	if warning := a.hookFailureWarning(); warning != "" {
		t.Fatalf("warning without a failure: %q", warning)
	}
	a.recordFailedRedaction(core.AgentCodex, "capture", 2)
	if warning := a.hookFailureWarning(); !strings.Contains(warning, `in step "redaction"`) {
		t.Fatalf("warning = %q", warning)
	}
}

func TestHookStoresTheReportedLongList(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "acm.db")
	var list strings.Builder
	list.WriteString("secrets:\n")
	for range 1500 {
		list.WriteString("- my-app-" + scrubMarker + "\n")
	}
	payload := mustJSON(t, map[string]any{"session_id": "s", "tool_use_id": "u", "tool_name": "Bash", "tool_input": map[string]string{}, "tool_response": list.String()})
	runACM(t, dbPath, payload, "hook", "--agent", "codex", "--event", "PostToolUse")
	assertScrubStored(t, dbPath, 1)
	assertNoSecretBytes(t, root)
	if _, err := os.Stat(filepath.Join(root, hookFailuresName)); !os.IsNotExist(err) {
		t.Fatalf("a hook failure was recorded: %v", err)
	}
}

func TestScrubFindsOffloadsOfAMovedDatabase(t *testing.T) {
	parent := t.TempDir()
	before, after := filepath.Join(parent, "before"), filepath.Join(parent, "after")
	if err := os.Mkdir(before, 0o750); err != nil {
		t.Fatal(err)
	}
	seedDirtyDatabase(t, before)
	if err := os.Rename(before, after); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(after, "acm.db")
	output := runACM(t, dbPath, "", "scrub", "--apply", "--allow-active")
	if !strings.Contains(output, "offloaded files: scanned=1 matched=1") || strings.Contains(output, "missing") {
		t.Fatalf("output = %q", output)
	}
	assertNoSecretBytes(t, after)

	if err := os.RemoveAll(filepath.Join(after, "files")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"scrub"}, {"scrub", "--apply", "--allow-active"}} {
		if output := runACM(t, dbPath, "", args...); !strings.Contains(output, "1 recorded offloaded file(s) are missing") {
			t.Fatalf("%v = %q", args, output)
		}
	}
}

func TestScrubRecoversASwapOfAMovedDatabase(t *testing.T) {
	root := t.TempDir()
	seedDirtyDatabase(t, root)
	files, err := filepath.Glob(filepath.Join(root, "files", "*", "*.txt"))
	if err != nil || len(files) != 1 {
		t.Fatalf("files = %v, %v", files, err)
	}
	if err := os.Rename(files[0], files[0]+scrubOldSuffix); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(root, moved); err != nil {
		t.Skipf("cannot move the directory: %v", err)
	}
	output := runACM(t, filepath.Join(moved, "acm.db"), "", "scrub", "--apply", "--allow-active")
	if !strings.Contains(output, "offloaded files: scanned=1 matched=1") {
		t.Fatalf("output = %q", output)
	}
	assertNoSecretBytes(t, moved)
}
