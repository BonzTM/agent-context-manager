package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A summary can join lines, so a name and a value that stand apart in a message
// become an assignment. The text must be redacted after it is built.
func TestSummariesAreRedactedAfterTheyAreBuilt(t *testing.T) {
	const value = "Fake9Secret0Value"
	bin := t.TempDir()
	stub := "#!/bin/sh\ncat >/dev/null\necho 'The user set password=" + value + " for staging.'\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dbPath := filepath.Join(t.TempDir(), "acm.db")
	payload := `{"agent":"codex","session_id":"s","messages":[
{"role":"user","content":"first","external_id":"1"},{"role":"assistant","content":"` + strings.Repeat("filler ", 4000) + `","external_id":"2"},
{"role":"user","content":"next","external_id":"3"},{"role":"assistant","content":"done","external_id":"4"}]}`
	runACM(t, dbPath, payload, "ingest")
	compact := []string{"compact", "--summarizer", "claude", "--model-context-tokens", "8000", "--soft-fraction", "0.2", "--fresh-tail", "1", "--fresh-tail-tokens", "0"}
	runACM(t, dbPath, "", compact...)
	summaries := queryStrings(t, dbPath, "SELECT content FROM summaries")
	if len(summaries) == 0 || strings.Contains(strings.Join(summaries, ""), value) || !strings.Contains(summaries[0], "password=[REDACTED") {
		t.Fatalf("summaries = %q", summaries)
	}
}
