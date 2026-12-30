package summarize

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
)

func summarizeText(t *testing.T, target int, sources ...core.SummarySource) string {
	t.Helper()
	out, err := Deterministic{}.Summarize(context.Background(), core.SummarizeInput{
		Kind: core.SummaryLeaf, Sources: sources, TargetTokens: target,
	})
	if err != nil {
		t.Fatalf("summarize: %v", err)
	}
	if out.SummaryProvenance != (Deterministic{}).Provenance() {
		t.Fatalf("provenance = %+v", out.SummaryProvenance)
	}
	return out.Text
}

func TestDeterministicLabelsStatementsByRoleAndForm(t *testing.T) {
	out := summarizeText(t, 600,
		core.SummarySource{Role: core.RoleUser, Content: "Always push to a branch. Prefer small commits. Should we use SQLite or Postgres?"},
		core.SummarySource{Role: core.RoleAssistant, Content: "We decided to keep cobra. I suspect the cache is stale. Is the schema final? The parser is in `internal/parse/lexer.go`."},
		core.SummarySource{Role: core.RoleUser, Content: "Add a retry to the client"},
	)
	for _, want := range []string{
		"- user directive: Always push to a branch.",
		"- user instruction: Prefer small commits.",
		"- user question: Should we use SQLite or Postgres?",
		"- assistant decision: We decided to keep cobra.",
		"- assistant unresolved: I suspect the cache is stale.",
		"- assistant question: Is the schema final?",
		"- user: Add a retry to the client",
		"internal/parse/lexer.go",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lacks %q:\n%s", want, out)
		}
	}
}

func TestDeterministicNeverLabelsDoubtAsDecision(t *testing.T) {
	for _, text := range []string{
		"We decided on Postgres, right?",
		"We probably decided on Postgres.",
		"It is unclear whether Postgres was chosen.",
	} {
		if got := classify(core.RoleAssistant, text); got.kind == kindDecision {
			t.Errorf("%q labeled %q", text, got.label)
		}
	}
	if got := classify(core.RoleAssistant, "We decided on Postgres."); got.kind != kindDecision {
		t.Errorf("a plain decision was labeled %q", got.label)
	}
}

func TestDeterministicEveryLineIsVerbatim(t *testing.T) {
	original := "Always  keep double  spaces. Then e.g. this stays whole. Version 1.2 works!"
	out := summarizeText(t, 400, core.SummarySource{Role: core.RoleUser, Content: original})
	for line := range strings.SplitSeq(out, "\n") {
		_, text, ok := strings.Cut(line, ": ")
		if !strings.HasPrefix(line, "- ") || !ok {
			continue
		}
		if !strings.Contains(original, text) {
			t.Errorf("line is not a piece of the source: %q", line)
		}
	}
	if !strings.Contains(out, "Then e.g. this stays whole.") {
		t.Errorf("sentence was cut at an abbreviation:\n%s", out)
	}
}

func TestDeterministicElidesToolOutputButKeepsCommandAndError(t *testing.T) {
	content := "[tool Bash]\ninput: {\"command\":\"go test ./internal/store\"}\noutput: \"" +
		strings.Repeat(`ok ordinary line\n`, 500) + `--- FAIL: TestStore (0.01s)\n` + strings.Repeat(`ok ordinary line\n`, 500) + `0 errors\n"`
	out := summarizeText(t, 300, core.SummarySource{Role: core.RoleTool, ToolName: "Bash", Content: content})
	for _, want := range []string{`go test ./internal/store`, "- tool Bash error: --- FAIL: TestStore (0.01s)", "[output elided: 1003 lines,"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "ordinary line") || strings.Contains(out, "error: 0 errors") {
		t.Errorf("summary kept bulk output or a non-error:\n%s", out)
	}
}

func TestDeterministicLongErrorLineKeepsTheError(t *testing.T) {
	line := strings.Repeat("x", 5_000) + " fatal: disk full " + strings.Repeat("y", 5_000)
	out := summarizeText(t, 400, core.SummarySource{Role: core.RoleTool, ToolName: "Bash", Content: "[tool Bash]\ninput: ls\noutput: " + line})
	if !strings.Contains(out, "fatal: disk full") {
		t.Fatalf("error text was cut away:\n%.400s", out)
	}
}

func TestDeterministicStaysInBudgetAndReportsElision(t *testing.T) {
	sources := make([]core.SummarySource, 0, 400)
	for i := range 200 {
		sources = append(sources,
			core.SummarySource{Role: core.RoleUser, Content: fmt.Sprintf("Always check module %d. What about module %d?", i, i)},
			core.SummarySource{Role: core.RoleAssistant, Content: fmt.Sprintf("Working on step %d with care.", i)})
	}
	for _, target := range []int{120, 600, 1000} {
		out := summarizeText(t, target, sources...)
		if got := countTokens(out); got > target {
			t.Errorf("target %d: summary has %d tokens", target, got)
		}
		if !strings.Contains(out, "[elided: ") || !strings.Contains(out, "directives") {
			t.Errorf("target %d: elision is not reported", target)
		}
		if !strings.Contains(out, "user question") {
			t.Errorf("target %d: directives crowded out every question", target)
		}
	}
}

func TestDeterministicTinyBudgetStillSaysSomething(t *testing.T) {
	out := summarizeText(t, 20, core.SummarySource{Role: core.RoleUser, Content: "sealed-marker " + strings.Repeat("history ", 600)})
	if !strings.Contains(out, "sealed-marker") || countTokens(out) > 60 {
		t.Fatalf("tiny summary = %q", out)
	}
}

func TestDeterministicEmptyInput(t *testing.T) {
	if out := summarizeText(t, 100); out != "" {
		t.Fatalf("expected empty summary, got %q", out)
	}
	if out := summarizeText(t, 100, core.SummarySource{Role: core.RoleUser}); !strings.Contains(out, "sources=1") {
		t.Fatalf("a source without text lost its header: %q", out)
	}
}

func TestReferenceTokens(t *testing.T) {
	var got []string
	for ref := range referenceTokens("see internal/a.go, /etc/hosts and and/or `Store.Get` 1.2 (docs/adr/0003.md).") {
		got = append(got, ref)
	}
	want := "internal/a.go /etc/hosts Store.Get docs/adr/0003.md"
	if strings.Join(got, " ") != want {
		t.Fatalf("refs = %q, want %q", got, want)
	}
}
