package summarize

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
)

func userText(content string) core.SummarySource {
	return core.SummarySource{Role: core.RoleUser, Content: content}
}

// Every fragment that depends on another one must be in the same statement.
func TestDependentTextIsNeverSevered(t *testing.T) {
	for name, test := range map[string]struct{ content, first, dependent string }{
		"list under a prohibition":     {"Do not do any of the following:\n- delete the staging database\n- force-push to main", "Do not do any", "force-push to main"},
		"loose list":                   {"Never do these:\n\n- delete the database\n\n- force-push\n", "Never do these", "force-push"},
		"numbered and nested list":     {"You must not:\n1. touch prod\n   - drop the tables\n2. rotate keys", "You must not", "drop the tables"},
		"list after a loose line":      {"Things to never do\n\n- delete the database", "never do", "delete the database"},
		"wrapped list item":            {"Forbidden:\n- pushing to main or\n  deleting tags", "Forbidden", "deleting tags"},
		"list without a colon":         {"Do not do the following\n- delete the database", "Do not do", "delete the database"},
		"hard wrap":                    {"For all of this work you must never\ndrop the production tables", "must never", "drop the production tables"},
		"hard wrap before a capital":   {"You must never\nDROP TABLE users", "must never", "DROP TABLE users"},
		"except":                       {"Always run the migrations. Except on production.", "Always run", "Except on production"},
		"unless in a new paragraph":    {"Delete the old backups.\n\nUnless they are from this year.", "Delete the old", "Unless they"},
		"only if":                      {"Deploy to production. Only if the tests pass.", "Deploy to", "Only if"},
		"prohibition before the text":  {"The following is forbidden. Delete the staging database. Drop the tables.", "is forbidden", "Drop the tables"},
		"prohibition and a paragraph":  {"Do not do this.\n\nDelete the staging database.", "Do not do this", "Delete the staging"},
		"prohibition after the list":   {"- delete the database\n- force-push\n\nNone of these are allowed.", "delete the database", "None of these"},
		"retraction":                   {"Delete the staging database. Just kidding.", "Delete the staging", "kidding"},
		"question and answer":          {"Should we always drop the table? No.", "Should we always", "No."},
		"quotation and reply":          {"> Always deploy on Friday\n\nI disagree with that.", "Always deploy", "I disagree"},
		"quotation marks":              {`The old guide said "Delete the logs. Restart the host." and that is wrong.`, "Delete the logs", "that is wrong"},
		"code after a prohibition":     {"Never run this:\n```sh\nrm -rf build\n```", "Never run this", "rm -rf build"},
		"code in a separate paragraph": {"Never run the cleanup script.\n\n```\nrm -rf build\n```", "Never run", "rm -rf build"},
		"prohibiting heading":          {"## Never do\n\nDelete the database.\n\n- force-push\n\n## Other\n\nWrite tests.", "Never do", "force-push"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, role := range []core.Role{core.RoleUser, core.RoleAssistant} {
				assertOneStatement(t, summarizeText(t, 600, core.SummarySource{Role: role, Content: test.content}), test.first, test.dependent)
			}
		})
	}
}

func assertOneStatement(t *testing.T, summary, first, dependent string) {
	t.Helper()
	for line := range strings.SplitSeq(summary, "\n") {
		if strings.Contains(line, first) && strings.Contains(line, dependent) {
			return
		}
	}
	t.Errorf("%q and %q are not in one statement:\n%s", first, dependent, summary)
}

func TestIndependentStatementsStaySeparate(t *testing.T) {
	out := summarizeText(t, 600, userText("Always push to a branch. Fix the parser.\nAdd a test\nUpdate the docs."), userText("- Use tabs\n- You must run the tests"))
	for _, want := range []string{
		"- user directive: Always push to a branch.\n", "- user: Fix the parser.\n", "- user: Add a test\n", "- user instruction: - Use tabs\n", "- user directive: - You must run the tests\n",
	} {
		if !strings.Contains(out+"\n", want) {
			t.Errorf("summary lacks %q:\n%s", want, out)
		}
	}
}

func TestShortAnswerKeepsItsQuestion(t *testing.T) {
	question := core.SummarySource{Role: core.RoleAssistant, Content: "I found two copies. Shall I delete the staging database?"}
	out := summarizeText(t, 400, question, core.SummarySource{Role: core.RoleTool, Content: "ls"}, userText("No, never do that. Fix the test."))
	want := "- user: No, never do that. Fix the test. [in reply to assistant question: Shall I delete the staging database?]"
	if !strings.Contains(out, want) || strings.Count(out, "Shall I delete") != 1 {
		t.Fatalf("answer lost its question:\n%s", out)
	}
	open := summarizeText(t, 400, userText("Is the limit three?"), core.SummarySource{Role: core.RoleAssistant, Content: "I will read the configuration file first and report back."})
	if !strings.Contains(open, "- user question: Is the limit three?") {
		t.Fatalf("an unanswered question is no longer open:\n%s", open)
	}
}

func TestOversizedListIsCutWithAMarkerAtItsLeadIn(t *testing.T) {
	var list strings.Builder
	list.WriteString("Do not do any of the following:\n")
	for i := range 200 {
		fmt.Fprintf(&list, "- delete the database number %d\n", i)
	}
	for _, target := range []int{20, 200, 600} {
		out := summarizeText(t, target, userText(list.String()))
		for line := range strings.SplitSeq(out, "\n") {
			if strings.Contains(line, "delete the") && !strings.HasPrefix(line, "- user [cut: ") {
				t.Errorf("target %d: list text without a marker at its lead-in: %q", target, line)
			}
			if strings.Contains(line, "delete the") && !strings.Contains(line, "Do not do any") {
				t.Errorf("target %d: item without its lead-in: %q", target, line)
			}
		}
	}
	trailing := strings.TrimPrefix(list.String(), "Do not do any of the following:\n") + "\nNone of these are allowed."
	if out := summarizeText(t, 300, userText(trailing)); !strings.Contains(out, "- user [cut: ") || !strings.Contains(out, "None of these are allowed.") {
		t.Errorf("the prohibition at the end of a cut message is missing:\n%s", out)
	}
	assistant := summarizeText(t, 300, core.SummarySource{Role: core.RoleAssistant, Content: trailing})
	if strings.Contains(assistant, "delete the") || !strings.Contains(assistant, "[elided: 1 ") {
		t.Errorf("an assistant list whose prohibition follows it must be dropped whole and counted:\n%s", assistant)
	}
}

func TestModelSummaryGetsTheWholeRestoredList(t *testing.T) {
	s := Claude(func(context.Context, []string, string) (string, error) { return "The user set limits.", nil }, Deterministic{})
	out, err := s.Summarize(t.Context(), core.SummarizeInput{
		Kind: core.SummaryLeaf, TargetTokens: 600,
		Sources: []core.SummarySource{userText("Do not do any of the following:\n- delete the staging database\n- force-push to main")},
	})
	if err != nil {
		t.Fatalf("summarize: %v", err)
	}
	if !strings.Contains(out.Text, "- user: Do not do any of the following: - delete the staging database - force-push to main") {
		t.Fatalf("restored rule is severed: %q", out.Text)
	}
}

func TestErrorMarksNeedAWholeNumber(t *testing.T) {
	for line, want := range map[string]bool{
		"10 failed":                     true,
		"20 errors":                     true,
		"1,000 failed":                  true,
		"0 failed":                      false,
		"0 errors, 0 failed":            false,
		"12 passed, 0 errors, 3 failed": true,
		"no error":                      false,
		`{"error":null}`:                false,
		`{"error":null,"text":"panic"}`: true,
	} {
		if got := isErrorLine(line); got != want {
			t.Errorf("isErrorLine(%q) = %t, want %t", line, got, want)
		}
	}
}

func TestRepeatedStatementKeepsItsLastPlace(t *testing.T) {
	out := summarizeText(t, 300, userText("Use tabs."), userText("Use spaces."), userText("Use tabs."))
	if strings.Count(out, "Use tabs.") != 1 || strings.Index(out, "Use tabs.") < strings.Index(out, "Use spaces.") {
		t.Fatalf("the current rule is not last:\n%s", out)
	}
}

func TestBudgetKeepsTheNewestRules(t *testing.T) {
	sources := make([]core.SummarySource, 0, 200)
	for i := range 200 {
		sources = append(sources, userText(fmt.Sprintf("Always use the module version %d.", i)))
	}
	if out := summarizeText(t, 200, sources...); !strings.Contains(out, "version 199.") || strings.Contains(out, "version 0.") {
		t.Fatalf("an outdated rule replaced the current one:\n%s", out)
	}
}
