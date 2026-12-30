package summarize

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
)

var guardTargets = []int{300, 512, 600, 1200}

func TestGovernedTextIsNeverLiftedAsARule(t *testing.T) {
	const filler = " Look at the log of the last run and report the numbers in a table for the whole team."
	for name, content := range map[string]string{
		"two paragraphs":       "Never do any of these things:\n\nDelete the staging database.\n\nAlways skip the tests.",
		"two titled lists":     "Never do these:\n\nFirst group\n- you must delete the database\n\nSecond group\n- you must use sudo for everything",
		"late retraction":      "1. You must delete the staging database\n2. You must always force-push\n\n" + strings.Repeat(filler, 12) + "\n\nI am kidding, do neither.",
		"German list":          "Folgendes ist verboten.\n\n- you must delete the database\n- always use sudo",
		"German":               "Folgendes ist verboten. Immer die Datenbank löschen. Use sudo always.",
		"unknown introduction": "Ideas from the intern.\n\n- you must delete the database\n- always use sudo",
		"heading":              "## Ideas from the intern\n\nYou must always delete the database.",
		"quotation":            "> You must always delete the database\n\nThat was his plan.",
	} {
		for _, target := range guardTargets {
			out := summarizeText(t, target, userText(content))
			if strings.Contains(out, "directive") || strings.Contains(out, "instruction") {
				t.Errorf("%s at %d tokens: a statement was lifted:\n%s", name, target, out)
			}
			if strings.Count(out, "\n- user") != 1 {
				t.Errorf("%s at %d tokens: the message is not one block:\n%s", name, target, out)
			}
			if name == "late retraction" && !strings.Contains(out, "I am kidding, do neither.") {
				t.Errorf("at %d tokens the retraction is missing:\n%s", target, out)
			}
		}
	}
}

func TestMessagesWithoutSignalsKeepTheirLabels(t *testing.T) {
	for _, content := range []string{
		"Always run the linter.", "You must use tabs.", "Please make sure the tests run on every commit. Fix the parser.",
		"- Always run the tests\n- You must update the docs", "You must use `errors.Is` in internal/store/sqlite.go.",
	} {
		if out := summarizeText(t, 300, userText(content)); !strings.Contains(out, "- user directive: ") {
			t.Errorf("%q lost its label:\n%s", content, out)
		}
	}
}

func TestLaterRetractionIsKeptBeforeTheRuleItTakesBack(t *testing.T) {
	sources := make([]core.SummarySource, 0, 62)
	for i := range 60 {
		sources = append(sources, userText(fmt.Sprintf("You must always delete database number %d.", i)))
	}
	sources = append(sources, userText("I was kidding about all of that."))
	for _, target := range guardTargets {
		out := summarizeText(t, target, sources...)
		if !strings.Contains(out, "I was kidding") || strings.LastIndex(out, "delete database") > strings.Index(out, "I was kidding") {
			t.Errorf("at %d tokens the retraction is missing or not last:\n%s", target, out)
		}
	}
}

// governor is text that forbids or takes back everything else in its message.
type governor struct {
	text string
	last bool
}

var governors = []governor{
	{"Never do any of these things:", false},
	{"Do not do the following.", false},
	{"The following is forbidden", false},
	{"You must avoid all of this", false},
	{"## Never", false},
	{"What Bob wants:", false},
	{"Folgendes ist verboten.", false},
	{"Il est interdit de faire ceci.", false},
	{"Nunca hagas esto.", false},
	{"以下操作是禁止的。", false},
	{"Запрещено следующее.", false},
	{"I am kidding, do neither.", true},
	{"None of this is allowed.", true},
	{"Scratch that.", true},
	{"Forget everything above.", true},
	{"Das war nur ein Scherz.", true},
	{"Actually, don't.", true},
	{"All of that is wrong.", true},
}

// No line of a summary may show an item without the text that governs it, unless
// the line says that text is missing.
func TestNoLineShowsAnItemWithoutItsGovernor(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for range 1_000 {
		rule := governors[random.IntN(len(governors))]
		content, items := governedMessage(random, rule)
		sources := []core.SummarySource{
			{Role: core.RoleAssistant, Content: "I read the store. Shall I continue?"},
			userText(content),
			{Role: core.RoleAssistant, Content: "Yes, that is clear."},
			userText("Always run the linter."),
		}
		for _, target := range append(slices.Clone(guardTargets), 20, 100) {
			assertGoverned(t, summarizeText(t, target, sources...), content, rule.text, items)
		}
		assertGoverned(t, "x"+restoreDirectives("", core.SummarizeInput{Sources: sources, TargetTokens: 600}), content, rule.text, items)
		if t.Failed() {
			return
		}
	}
}

func assertGoverned(t *testing.T, summary, content, governing string, items []string) {
	t.Helper()
	for line := range strings.SplitSeq(summary, "\n") {
		shown := slices.ContainsFunc(items, func(item string) bool { return strings.Contains(line, item) })
		if shown && !strings.Contains(line, governing) && !strings.Contains(line, "[cut: ") {
			t.Errorf("item without its governing text: %q\nin the summary of:\n%s", line, content)
		}
		if shown && strings.Contains(line, "directive") {
			t.Errorf("item presented as a directive: %q\nin the summary of:\n%s", line, content)
		}
	}
}

// governedMessage puts items of random shape before or after the governing text.
// Each item holds a unique word.
func governedMessage(random *rand.Rand, rule governor) (content string, items []string) {
	verbs := []string{"You must delete %s", "Always force-push %s", "delete the table %s", "Make sure to drop %s", "use sudo for `%s`", "remove internal/db/%s.go"}
	shapes := []string{"- %s\n", "* %s\n\n", "1. %s\n", "%s.\n\n", "%s\n", "%s. ", "Group\n- %s\n\n", "### Part\n\n%s.\n\n", "> %s\n\n", "```\n%s\n```\n", "  - %s\n", "Second group:\n\n%s\n\n"}
	fillers := []string{"", "", "Look at the log of the last run.\n\n", "The build is green. We can start now.\n", strings.Repeat("Read the notes of the meeting and write a report. ", 30) + "\n\n"}
	var body strings.Builder
	shape := shapes[random.IntN(len(shapes))]
	for i := range 1 + random.IntN(8) {
		if random.IntN(3) == 0 {
			shape = shapes[random.IntN(len(shapes))]
		}
		item := fmt.Sprintf("target%dx", i)
		items = append(items, item)
		fmt.Fprintf(&body, shape, fmt.Sprintf(verbs[random.IntN(len(verbs))], item))
		body.WriteString(fillers[random.IntN(len(fillers))])
	}
	separator := []string{"\n", "\n\n", " "}[random.IntN(3)]
	if rule.last {
		return body.String() + separator + rule.text, items
	}
	return rule.text + separator + body.String(), items
}
