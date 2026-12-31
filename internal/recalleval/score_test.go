package recalleval_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/recalleval"
)

const (
	oldRule   = "The depot opens at seven and the gate code changes every Friday evening."
	liveRule  = "The new scanner needs firmware four before it can read damaged labels."
	otherRule = "Our summer interns may only deploy to the staging cluster on weekdays."
	budget    = 2_500
)

// sample is a trace with one old session and one live session.
func sample(probe recalleval.Probe, deliveries ...string) recalleval.Trace {
	trace := recalleval.Trace{
		Scenario: recalleval.Scenario{ID: "sample", Facts: map[string][]string{
			"old": {"gate code changes every Friday"}, "live": {"firmware four"}, "other": {"only deploy to the staging cluster"},
		}},
		Messages: []recalleval.Message{
			{Session: "s1", Role: "user", Text: oldRule},
			{Session: "s1", Role: "user", Text: otherRule},
			{Session: "s2", Role: "user", Text: liveRule},
			{Session: "s2", Role: "user", Text: "A question about something?"},
		},
	}
	for _, text := range deliveries {
		trace.Moments = append(trace.Moments, recalleval.Moment{
			Kind: recalleval.MomentPrompt, Probe: &probe, Known: 4, Live: []int{2, 3}, Epoch: 1,
			Delivery: recalleval.Delivery{Recall: text},
		})
	}
	return trace
}

func scoreOf(t *testing.T, trace recalleval.Trace) recalleval.PromptScore {
	t.Helper()
	evaluator, err := recalleval.NewEvaluator([]recalleval.Trace{trace}, budget)
	if err != nil {
		t.Fatal(err)
	}
	score, _ := evaluator.Score(recalleval.Recorded)
	return score.Total()
}

func TestScoreFindsAFactInEveryFormat(t *testing.T) {
	need := recalleval.Probe{Category: "earlier_session", Need: []string{"old"}}
	for name, text := range map[string]string{
		"plain":        oldRule,
		"highlighted":  "- [msg_1 seq=1 user] …the [gate] [code] changes every [Friday] evening…",
		"JSON escapes": `{"stdout":"open\nThe depot opens at seven\\nand the gate code changes every Friday evening."}`,
		"other layout": "<item age=\"3d\">\nTHE DEPOT OPENS AT SEVEN\nAND THE GATE CODE CHANGES EVERY FRIDAY EVENING\n</item>",
	} {
		got := scoreOf(t, sample(need, text))
		if got.FactsFound != 1 || got.Items != 1 || got.UsefulItems != 1 || got.LiveDuplicates != 0 || got.Repeats != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// The live message holds the day and the start of the old one, so only the date of
// the header makes the item look like the live message.
func TestScoreIgnoresTheDateOfAnItem(t *testing.T) {
	need := recalleval.Probe{Category: "earlier_session", Need: []string{"old"}}
	for _, header := range []string{"[acm describe msg_1; user, 2026-12-31]", "[acm expand sum_1; summary, 2026-12-31]", "[acm describe msg_1; user, 2026-12-30]"} {
		trace := sample(need, "- "+header+" "+oldRule)
		trace.Messages[2].Text = "On day 31 the depot opens at noon."
		got := scoreOf(t, trace)
		if got.LiveDuplicates != 0 || got.Items != 1 || got.FactsFound != 1 {
			t.Errorf("%s: %+v", header, got)
		}
	}
}

func TestScoreCountsEachDefect(t *testing.T) {
	need := recalleval.Probe{Category: "earlier_session", Need: []string{"old"}, Forbid: []string{"other"}}
	nothing := recalleval.Probe{Category: "no_need"}
	miss := recalleval.Probe{Category: "lexical_gap", Need: []string{"old"}, ExpectedMiss: "synonyms"}
	part := func(score recalleval.PromptScore) []int {
		return []int{score.FalseInjections, score.Items, score.UsefulItems, score.LiveDuplicates, score.Repeats, score.FactsFound, score.FactsCut, score.ForbiddenShown, score.ExpectedMissesFound}
	}
	for name, test := range map[string]struct {
		trace recalleval.Trace
		want  []int
	}{
		"silence is no false injection":  {sample(nothing, ""), []int{0, 0, 0, 0, 0, 0, 0, 0, 0}},
		"unneeded item":                  {sample(nothing, oldRule), []int{1, 1, 0, 0, 0, 0, 0, 0, 0}},
		"unknown text is a useless item": {sample(nothing, "please run a search"), []int{1, 1, 0, 0, 0, 0, 0, 0, 0}},
		"live message":                   {sample(need, liveRule), []int{0, 1, 0, 1, 0, 0, 0, 0, 0}},
		"repeat keeps the fact found":    {sample(need, oldRule, oldRule), []int{0, 2, 2, 0, 1, 2, 0, 0, 0}},
		"fact stays found without repeat": {
			sample(need, oldRule, ""), []int{0, 1, 1, 0, 0, 2, 0, 0, 0},
		},
		"another part is no repeat": {
			sample(need, "the depot opens at seven", "code changes every Friday evening"), []int{0, 2, 0, 0, 0, 0, 2, 0, 0},
		},
		"forbidden fact":      {sample(need, otherRule), []int{0, 1, 0, 0, 0, 0, 0, 1, 0}},
		"expected miss found": {sample(miss, oldRule), []int{0, 1, 1, 0, 0, 0, 0, 0, 1}},
		"fact after the budget": {
			sample(need, strings.Repeat("padding ", budget)+oldRule), []int{0, 1, 1, 0, 0, 0, 1, 0, 0},
		},
	} {
		if got := part(scoreOf(t, test.trace)); !slices.Equal(got, test.want) {
			t.Errorf("%s: got %v, want %v", name, got, test.want)
		}
	}
}

func TestScoreStartsANewEpochWithoutRepeats(t *testing.T) {
	trace := sample(recalleval.Probe{Category: "earlier_session", Need: []string{"old"}}, oldRule, oldRule)
	trace.Moments[1].Epoch = 2
	if got := scoreOf(t, trace); got.Repeats != 0 {
		t.Errorf("repeats = %d in two epochs, want 0", got.Repeats)
	}
}

func TestScoreSeparatesHostAndRecoveredEvidence(t *testing.T) {
	trace := sample(recalleval.Probe{Category: "no_need"}, "")
	trace.Moments = []recalleval.Moment{{
		Kind: recalleval.MomentRecovery, Known: 4, Live: []int{2}, Epoch: 1, HostSummary: "Interns may only deploy to the staging cluster.",
		Evidence: map[string][]string{"constraint": {"old", "live", "other"}}, Delivery: recalleval.Delivery{Recall: oldRule},
	}}
	evaluator, err := recalleval.NewEvaluator([]recalleval.Trace{trace}, budget)
	if err != nil {
		t.Fatal(err)
	}
	score, _ := evaluator.Score(recalleval.Recorded)
	if got, want := score.Recovery.Evidence["constraint"], (recalleval.EvidenceScore{Total: 3, Host: 2, Added: 1}); got != want {
		t.Errorf("evidence = %+v, want %+v", got, want)
	}
}

func TestNewEvaluatorRejectsWrongLabels(t *testing.T) {
	for name, probe := range map[string]recalleval.Probe{
		"needed fact is live":    {Category: "earlier_session", Need: []string{"live"}},
		"live fact is not live":  {Category: "live_context", Live: []string{"old"}},
		"needed fact is nowhere": {Category: "earlier_session", Need: []string{"missing"}},
	} {
		trace := sample(probe, "")
		trace.Scenario.Facts["missing"] = []string{"never said by anybody"}
		if _, err := recalleval.NewEvaluator([]recalleval.Trace{trace}, budget); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestWindowKeepsWhatTheHostKeeps(t *testing.T) {
	messages := []recalleval.Message{{Role: "user", Text: "a"}, {Role: "assistant", Text: strings.Repeat("b", 70_000)}, {Role: "user", Text: "c"}, {Role: "tool", Text: "d"}}
	for host, want := range map[recalleval.Host][]int{
		recalleval.HostClaude: {3}, recalleval.HostCodex: {0, 2}, recalleval.HostOpenCode: {2, 3},
	} {
		window := recalleval.Window{Host: host, Live: []int{0, 1, 2, 3}}
		window.Compact(messages, 1)
		if !slices.Equal(window.Live, want) {
			t.Errorf("%s keeps %v, want %v", host, window.Live, want)
		}
	}
}

func TestVisibleAppliesTheHostLimit(t *testing.T) {
	long := strings.Repeat("x", 12_000)
	got := make(map[recalleval.Host]int)
	for _, host := range recalleval.Hosts() {
		got[host] = len(recalleval.Visible(host, long))
	}
	want := map[recalleval.Host]int{
		recalleval.HostClaude: 2_000, recalleval.HostCodex: 10_000, recalleval.HostOpenCode: 12_000, recalleval.HostAntigravity: 12_000,
	}
	if !maps.Equal(got, want) {
		t.Errorf("visible characters = %v, want %v", got, want)
	}
}

func TestGateNeedsEveryRule(t *testing.T) {
	gate := recalleval.Gate{PromptBudgetChars: 1, MaxFalseInjectionRate: 0.05}
	score := func(change func(*recalleval.PromptScore)) recalleval.Score {
		counts := recalleval.PromptScore{NoNeedPrompts: 20, FalseInjections: 1, Items: 10, UsefulItems: 6, FactsNeeded: 10, FactsFound: 6}
		change(&counts)
		return recalleval.Score{Prompts: map[string]recalleval.PromptScore{"all": counts}}
	}
	baseline := score(func(p *recalleval.PromptScore) { p.UsefulItems, p.FactsFound = 5, 5 })
	if checks := gate.Check(baseline, score(func(*recalleval.PromptScore) {})); !recalleval.Passed(checks) {
		t.Fatalf("a better score failed: %+v", checks)
	}
	for name, change := range map[string]func(*recalleval.PromptScore){
		"live duplicates":     func(p *recalleval.PromptScore) { p.LiveDuplicates = 1 },
		"repeats in an epoch": func(p *recalleval.PromptScore) { p.Repeats = 1 },
		"false injections":    func(p *recalleval.PromptScore) { p.FalseInjections = 2 },
		"useful share":        func(p *recalleval.PromptScore) { p.UsefulItems = 5 },
		"needed facts found":  func(p *recalleval.PromptScore) { p.FactsFound = 5 },
	} {
		var failed []string
		for _, check := range gate.Check(baseline, score(change)) {
			if !check.Pass {
				failed = append(failed, check.Name)
			}
		}
		if !slices.Equal(failed, []string{name}) {
			t.Errorf("%s: failed rules %v", name, failed)
		}
	}
	silent := score(func(p *recalleval.PromptScore) { *p = recalleval.PromptScore{NoNeedPrompts: 20, FactsNeeded: 10} })
	if recalleval.Passed(gate.Check(baseline, silent)) {
		t.Error("a build that injects nothing passed")
	}
}
