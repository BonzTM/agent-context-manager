package summarize

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
)

const plainParagraph = "Read the notes of the meeting and write a report. "

var gapMarker = regexp.MustCompile(`\[cut: \d+ chars missing\]`)

func longParagraph(sentences int) string {
	return strings.TrimSpace(strings.Repeat(plainParagraph, sentences))
}

func TestLongMessageKeepsItsRulesInContext(t *testing.T) {
	filler := longParagraph(60)
	content := strings.Join([]string{
		filler, "## Safety", "Never do any of these things:", "- delete the staging database\n- force-push to main", "Ask before you start.", filler,
		"You must run the linter.", filler,
	}, "\n\n")
	out := summarizeText(t, 600, userText(content))
	for _, want := range []string{
		"## Safety ⏎ Never do any of these things: - delete the staging database - force-push to main ⏎ Ask before you start.",
		"You must run the linter.", "- user [cut: parts of ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lacks %q:\n%s", want, out)
		}
	}
	if len(gapMarker.FindAllString(out, -1)) < 2 || strings.Contains(out, "directive:") {
		t.Errorf("gaps are not marked, or a rule was lifted:\n%s", out)
	}
	if tokens := countTokens(out); tokens > 600 {
		t.Errorf("summary has %d tokens", tokens)
	}
}

func TestRetractionIsShownOrNoExcerptIs(t *testing.T) {
	filler := longParagraph(60)
	for _, retraction := range []string{"I was kidding about the database.", "Das war nur ein Scherz.", "Ignore everything I wrote above."} {
		content := strings.Join([]string{filler, "You must delete the database.", filler, retraction, filler}, "\n\n")
		if out := summarizeText(t, 600, userText(content)); !strings.Contains(out, "delete the database") || !strings.Contains(out, retraction) {
			t.Errorf("rule and retraction are not both shown:\n%s", out)
		}
		huge := retraction + " " + longParagraph(80)
		content = strings.Join([]string{filler, "You must delete the database.", filler, huge, filler}, "\n\n")
		if out := summarizeText(t, 600, userText(content)); strings.Contains(out, "delete the database") {
			t.Errorf("a rule is shown although its possible retraction did not fit:\n%s", out)
		}
	}
}

func TestLongMessagesShareTheBudget(t *testing.T) {
	filler := longParagraph(60)
	sources := make([]core.SummarySource, 0, 3)
	for i := range 3 {
		sources = append(sources, userText(fmt.Sprintf("%s\n\nYou must never drop table number %d.\n\n%s", filler, i, filler)))
	}
	out := summarizeText(t, 1000, sources...)
	for i := range 3 {
		if !strings.Contains(out, fmt.Sprintf("You must never drop table number %d.", i)) {
			t.Errorf("message %d lost its rule:\n%s", i, out)
		}
	}
}

// In a long message every shown item is in one excerpt with its governing text, or
// its excerpt starts with a marker. When an excerpt shows an item that a later
// passage takes back, that passage is shown too.
func TestLongMessageShowsItemsOnlyInContext(t *testing.T) {
	random := rand.New(rand.NewPCG(3, 4))
	excerpted := 0
	for range 250 {
		rule := governors[random.IntN(len(governors))]
		block, items := governedMessage(random, rule)
		parts := make([]string, 0, 7)
		for range 1 + random.IntN(3) {
			parts = append(parts, longParagraph(1+random.IntN(60)))
		}
		parts = append(parts, block)
		for range 1 + random.IntN(3) {
			parts = append(parts, longParagraph(1+random.IntN(60)))
		}
		content := strings.Join(parts, "\n\n")
		for _, target := range guardTargets {
			for line := range strings.SplitSeq(summarizeText(t, target, userText(content)), "\n") {
				excerpted += assertItemsInContext(t, line, content, rule, items)
			}
		}
		if t.Failed() {
			return
		}
	}
	if excerpted < 100 {
		t.Fatalf("only %d excerpts held an item; the test proves little", excerpted)
	}
}

func assertItemsInContext(t *testing.T, line, content string, rule governor, items []string) (excerpted int) {
	t.Helper()
	for index, segment := range gapMarker.Split(line, -1) {
		if !slices.ContainsFunc(items, func(item string) bool { return strings.Contains(segment, item) }) {
			continue
		}
		if index > 0 {
			excerpted++
		}
		if strings.Contains(line, "directive") {
			t.Errorf("item presented as a directive: %q\nin the summary of:\n%s", line, content)
		}
		if index == 0 && !strings.Contains(segment, rule.text) && !strings.Contains(line, "[cut: ") {
			t.Errorf("item without governing text or marker: %q\nin the summary of:\n%s", line, content)
		}
		if index > 0 && rule.last && !strings.Contains(line, rule.text) {
			t.Errorf("excerpt without the retraction: %q\nin the summary of:\n%s", line, content)
		}
		if index > 0 && !rule.last && !strings.Contains(segment, rule.text) && !strings.HasPrefix(line[strings.Index(line, segment)-1:], "]") {
			t.Errorf("excerpt without governing text or marker: %q\nin the summary of:\n%s", line, content)
		}
	}
	return excerpted
}
