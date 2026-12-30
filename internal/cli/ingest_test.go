package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/store"
)

// acmResult is what a caller of the acm process sees.
type acmResult struct {
	code           int
	stdout, stderr string
}

func executeACM(t *testing.T, stdin io.Reader, args ...string) acmResult {
	t.Helper()
	a := newApp(core.SystemClock{})
	root := newRootCmdWith(a)
	var stdout, stderr bytes.Buffer
	root.SetIn(stdin)
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	code := a.execute(t.Context(), root, args)
	return acmResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func listMessages(t *testing.T, dbPath string, agent core.Agent, session string) []core.Message {
	t.Helper()
	db, err := store.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	messages, err := store.NewSQLite(db, core.SystemClock{}).ListMessages(t.Context(), core.DeriveConversationID(agent, session), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return messages
}

// An installed OpenCode plugin can be newer or older than the binary, and it
// ignores the exit code. An unknown member must therefore never cost a message.
func TestIngestStoresAMessageWithUnknownMembers(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "acm.db")
	payload := `{"agent":"opencode","session_id":"s","plugin_version":9,"messages":[
		{"role":"user","content":"keep me","external_id":"m1","parts":[{"a":1}],"Origin":"human"},
		{"role":"assistant","content":"me too","externalid":"m2","parts":[]}]}`
	got := executeACM(t, strings.NewReader(payload), "--db", dbPath, "ingest")
	if got.code != exitOK || !strings.Contains(got.stdout, "appended 2") {
		t.Fatalf("result = %+v, want both messages stored", got)
	}
	const names = `members="[messages[].Origin messages[].externalid messages[].parts plugin_version]"`
	if !strings.Contains(got.stderr, "level=WARN") || !strings.Contains(got.stderr, names) {
		t.Fatalf("stderr = %q, want one warning with %s", got.stderr, names)
	}
	if strings.Contains(got.stderr, "keep me") {
		t.Fatalf("the warning quotes the message: %q", got.stderr)
	}
}

func TestIngestLimitsTheWarningAboutUnknownMembers(t *testing.T) {
	members := map[string]any{"agent": "codex", "session_id": "s", "messages": []any{}}
	for i := range 50 {
		members[strings.Repeat("x", 500+i)] = i
	}
	raw, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	got := executeACM(t, bytes.NewReader(raw), "--db", filepath.Join(t.TempDir(), "acm.db"), "ingest")
	if got.code != exitOK || len(got.stderr) > 1_000 {
		t.Fatalf("code %d with %d bytes on stderr, want success and a short warning", got.code, len(got.stderr))
	}
}

func TestIngestStoresDamagedText(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "acm.db")
	payload := `{"agent":"opencode","session_id":"s","messages":[{"role":"tool","content":"cut \ud83d here ` + "\xff" + `"}]}`
	if got := executeACM(t, strings.NewReader(payload), "--db", dbPath, "ingest"); got.code != exitOK || got.stderr != "" {
		t.Fatalf("result = %+v, want a stored message", got)
	}
	messages := listMessages(t, dbPath, core.AgentOpenCode, "s")
	if len(messages) != 1 || messages[0].Content != "cut \ufffd here \ufffd" {
		t.Fatalf("stored = %+v", messages)
	}
}

func TestIngestRejectsAPayloadWithoutOneMeaning(t *testing.T) {
	tests := map[string]string{
		"duplicate member":            `{"agent":"codex","session_id":"a","session_id":"b","messages":[]}`,
		"duplicate message member":    `{"agent":"codex","session_id":"a","messages":[{"role":"user","content":"SYNTHETIC","content":"y"}]}`,
		"duplicate of unknown member": `{"agent":"codex","session_id":"a","messages":[],"x":1,"x":2}`,
		"second value":                `{"agent":"codex","session_id":"a","messages":[]} {}`,
		"wrong type":                  `{"agent":"codex","session_id":"a","messages":"SYNTHETIC"}`,
		"no input":                    ``,
	}
	for name, payload := range tests {
		t.Run(name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "acm.db")
			got := executeACM(t, strings.NewReader(payload), "--db", dbPath, "ingest")
			if got.code != exitFailure || !strings.Contains(got.stderr, "parse ingest payload") {
				t.Fatalf("result = %+v, want a failure", got)
			}
			if strings.Contains(got.stderr, "SYNTHETIC") {
				t.Fatalf("the error quotes the payload: %q", got.stderr)
			}
			if store.IsDatabaseFile(dbPath) {
				t.Fatal("a rejected payload created a database")
			}
		})
	}
}

// endlessSpace is a producer that never stops.
type endlessSpace struct{ read int64 }

func (e *endlessSpace) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	e.read += int64(len(p))
	return len(p), nil
}

func TestIngestBoundsItsInput(t *testing.T) {
	producer := &endlessSpace{}
	got := executeACM(t, producer, "--db", filepath.Join(t.TempDir(), "acm.db"), "ingest")
	if got.code != exitFailure || !strings.Contains(got.stderr, "exceeds 67108864 bytes") {
		t.Fatalf("result = %+v, want a clear limit", got)
	}
	if producer.read > 2*maxStdinBytes {
		t.Fatalf("read %d bytes", producer.read)
	}
	if raw, err := readBounded(strings.NewReader("1234"), 4); err != nil || string(raw) != "1234" {
		t.Fatalf("input at the limit = %q, %v", raw, err)
	}
}
