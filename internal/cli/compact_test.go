package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/store"
)

func installStubClaude(t *testing.T, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("stub CLI is a POSIX shell script")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\ncat >/dev/null\n"+script+"\n"), 0o700); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func describeSummaryJSON(t *testing.T, dbPath, id string) core.Summary {
	t.Helper()
	var sum core.Summary
	if err := json.Unmarshal([]byte(runACM(t, dbPath, "", "describe", id, "--json")), &sum); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	return sum
}

func TestCompactUpgradeRegeneratesInPlace(t *testing.T) {
	installStubClaude(t, `case " $* " in *" --safe-mode "*) echo "model wrote zebrafish";; *) exit 9;; esac`)
	dbPath := filepath.Join(t.TempDir(), "acm.db")
	conversation := ingestLifecycleConversation(t, dbPath, "s", "sealed-marker", true)
	id := summaryForMarker(t, dbPath, "sealed-marker")

	note := runACM(t, dbPath, "", "compact", conversation, "--summarizer", "claude")
	if !strings.Contains(note, "1 existing summaries") || !strings.Contains(note, "--upgrade --summarizer claude") {
		t.Fatalf("compact did not say that existing summaries were left alone: %q", note)
	}
	out := runACM(t, dbPath, "", "compact", "--upgrade", "--summarizer", "claude")
	if !strings.Contains(out, "summarizer=claude model=haiku attempted=1 upgraded=1 unchanged=0 remaining=0") {
		t.Fatalf("upgrade output = %q", out)
	}
	upgraded := describeSummaryJSON(t, dbPath, id)
	if upgraded.Content != "model wrote zebrafish" || upgraded.Summarizer != core.SummarizerClaude || upgraded.Quality != core.QualityModel {
		t.Fatalf("upgraded node = %+v", upgraded)
	}
	if found := runACM(t, dbPath, "", "grep", "zebrafish"); !strings.Contains(found, id) {
		t.Fatalf("upgraded text is not searchable: %q", found)
	}
	if expanded := runACM(t, dbPath, "", "expand", id, "--messages"); !strings.Contains(expanded, "sealed-marker") {
		t.Fatalf("pointer to the original was lost: %q", expanded)
	}
	again := runACM(t, dbPath, "", "compact", "--upgrade")
	if !strings.Contains(again, "attempted=0") || describeSummaryJSON(t, dbPath, id).Content != upgraded.Content {
		t.Fatalf("a deterministic upgrade touched a model summary: %q", again)
	}
}

func TestCompactUpgradeWithFailingCLIChangesNothing(t *testing.T) {
	installStubClaude(t, `echo "not logged in" >&2; exit 1`)
	dbPath := filepath.Join(t.TempDir(), "acm.db")
	ingestLifecycleConversation(t, dbPath, "s", "sealed-marker", true)
	id := summaryForMarker(t, dbPath, "sealed-marker")
	before := describeSummaryJSON(t, dbPath, id)

	out := runACM(t, dbPath, "", "compact", "--upgrade", "--summarizer", "claude")
	if !strings.Contains(out, "upgraded=0 unchanged=1 remaining=1") || !strings.Contains(out, "warning: 1 results") || !strings.Contains(out, "not logged in") {
		t.Fatalf("failure is not reported with a count: %q", out)
	}
	if after := describeSummaryJSON(t, dbPath, id); after != before {
		t.Fatalf("failed upgrade changed the node:\n%+v\n%+v", before, after)
	}
}

func TestOfflineUpgradeReportsSummariesOfUnknownOrigin(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "acm.db")
	conversation := ingestLifecycleConversation(t, dbPath, "s", "sealed-marker", true)
	id := summaryForMarker(t, dbPath, "sealed-marker")
	db, err := store.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.SQL().ExecContext(t.Context(), "DELETE FROM summary_meta; UPDATE summaries SET content = 'The user described the history.'") // as a model wrote it for acm 1.4
	if err = errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	before := describeSummaryJSON(t, dbPath, id)
	out := runACM(t, dbPath, "", "compact", "--upgrade", conversation)
	if !strings.Contains(out, "attempted=0") || !strings.Contains(out, "skipped=1: their origin is not recorded") {
		t.Fatalf("output = %q", out)
	}
	if after := describeSummaryJSON(t, dbPath, id); after != before {
		t.Fatalf("a summary of unknown origin changed: %+v", after)
	}
}

func TestCompactReportsFallbackCount(t *testing.T) {
	installStubClaude(t, "exit 1")
	dbPath := filepath.Join(t.TempDir(), "acm.db")
	conversation := ingestLifecycleConversation(t, dbPath, "s", "sealed-marker", false)
	runACM(t, dbPath, `{"agent":"codex","session_id":"s","messages":[{"role":"user","content":"`+strings.Repeat("history ", 3_000)+`","external_id":"m2"}]}`, "ingest")
	out := runACM(t, dbPath, "", "compact", conversation, "--summarizer", "claude",
		"--soft-fraction", "0.01", "--fresh-tail", "0", "--fresh-tail-tokens", "0")
	if !strings.Contains(out, "warning: ") || !strings.Contains(out, "did not come from the claude summarizer") {
		t.Fatalf("fallback was silent: %q", out)
	}
}

func TestCompactRejectsMisusedUpgradeLimit(t *testing.T) {
	for _, args := range [][]string{{"--max-upgrades", "5"}, {"--upgrade", "--max-upgrades", "-1"}, {"--upgrade", "--max-upgrades", "10001"}} {
		root := newRootCmd()
		root.SetOut(&bytes.Buffer{})
		root.SetErr(&bytes.Buffer{})
		root.SetArgs(append([]string{"--db", filepath.Join(t.TempDir(), "acm.db"), "compact"}, args...))
		if err := root.ExecuteContext(t.Context()); err == nil {
			t.Errorf("compact %v was accepted", args)
		}
	}
}

func TestMapSingleResponseProcessorIsIsolated(t *testing.T) {
	installStubClaude(t, `case " $* " in *" --safe-mode "*"--no-session-persistence"*) echo '{"ok":true}';; *) exit 9;; esac`)
	dir := t.TempDir()
	input, output := filepath.Join(dir, "in.jsonl"), filepath.Join(dir, "out.jsonl")
	if err := os.WriteFile(input, []byte("{\"id\":1}\n"), 0o600); err != nil {
		t.Fatalf("write input: %v", err)
	}
	out := runACM(t, filepath.Join(dir, "acm.db"), "", "map", "--input", input, "--output", output, "--processor", "claude", "--require", "ok")
	if !strings.Contains(out, "1 ok") {
		t.Fatalf("map output = %q", out)
	}
}
