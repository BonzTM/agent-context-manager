package recalleval

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
)

// Gate holds the thresholds as data (testdata/gate.json).
type Gate struct {
	// Enforce is the one switch. While it is false the gate must fail, and a
	// build that passes it fails the test until someone sets the switch.
	Enforce               bool    `json:"enforce"`
	PromptBudgetChars     int     `json:"prompt_budget_chars"`
	MaxLiveDuplicates     int     `json:"max_live_duplicates"`
	MaxRepeats            int     `json:"max_repeats"`
	MaxFalseInjectionRate float64 `json:"max_false_injection_rate"`
}

// Validate rejects a gate that cannot judge anything.
func (gate Gate) Validate() error {
	if gate.PromptBudgetChars <= 0 || gate.MaxLiveDuplicates < 0 || gate.MaxRepeats < 0 ||
		gate.MaxFalseInjectionRate < 0 || gate.MaxFalseInjectionRate >= 1 {
		return fmt.Errorf("recalleval: invalid gate %+v", gate)
	}
	return nil
}

// Check is one rule of the gate and its result.
type Check struct {
	Name string
	Got  string
	Want string
	Pass bool
}

// Check compares a score with the thresholds and the recorded baseline.
func (gate Gate) Check(baseline, current Score) []Check {
	was, is := baseline.Total(), current.Total()
	return []Check{
		atMost("live duplicates", is.LiveDuplicates, gate.MaxLiveDuplicates),
		atMost("repeats in an epoch", is.Repeats, gate.MaxRepeats),
		{
			Name: "false injections", Got: ratio(is.FalseInjections, is.NoNeedPrompts),
			Want: fmt.Sprintf("at most %.1f%%", 100*gate.MaxFalseInjectionRate),
			Pass: is.NoNeedPrompts > 0 && float64(is.FalseInjections) <= gate.MaxFalseInjectionRate*float64(is.NoNeedPrompts),
		},
		better("useful share", was.UsefulItems, was.Items, is.UsefulItems, is.Items),
		better("needed facts found", was.FactsFound, was.FactsNeeded, is.FactsFound, is.FactsNeeded),
	}
}

// Passed reports whether every rule holds.
func Passed(checks []Check) bool {
	return len(checks) > 0 && !slices.ContainsFunc(checks, func(check Check) bool { return !check.Pass })
}

func atMost(name string, got, limit int) Check {
	return Check{Name: name, Got: strconv.Itoa(got), Want: fmt.Sprintf("at most %d", limit), Pass: got <= limit}
}

// better needs a sample: a build that injects nothing has no useful share, and
// that is not an improvement.
func better(name string, wasPart, wasAll, isPart, isAll int) Check {
	return Check{
		Name: name, Got: ratio(isPart, isAll), Want: "more than " + ratio(wasPart, wasAll),
		Pass: isAll > 0 && (wasAll == 0 || isPart*wasAll > wasPart*isAll),
	}
}

func ratio(part, all int) string {
	if all == 0 {
		return "0/0"
	}
	return fmt.Sprintf("%d/%d (%.1f%%)", part, all, 100*float64(part)/float64(all))
}

// Table renders a score with one row for each category.
func (score Score) Table() string {
	var out strings.Builder
	table := tabwriter.NewWriter(&out, 0, 4, 2, ' ', 0)
	row := func(cells ...any) {
		// A strings.Builder never returns a write error.
		_, _ = fmt.Fprintln(table, join(cells))
	}
	row("category", "prompts", "false inj.", "useful items", "facts found", "cut", "expected misses", "live dup.", "repeats", "forbidden", "chars/prompt", "max")
	for _, name := range sortedKeys(score.Prompts) {
		p := score.Prompts[name]
		row(name, p.Prompts, ratio(p.FalseInjections, p.NoNeedPrompts), ratio(p.UsefulItems, p.Items), ratio(p.FactsFound, p.FactsNeeded), p.FactsCut,
			ratio(p.ExpectedMissesFound, p.ExpectedMisses), p.LiveDuplicates, p.Repeats, p.ForbiddenShown, p.Chars/max(p.Prompts, 1), p.MaxChars)
	}
	r := score.Recovery
	row()
	row("recovery evidence", "total", "host keeps", "acm adds")
	for _, kind := range sortedKeys(r.Evidence) {
		row(kind, r.Evidence[kind].Total, r.Evidence[kind].Host, r.Evidence[kind].Added)
	}
	row(fmt.Sprintf("compactions %d, with a delivery %d, characters %d, live duplicates %d", r.Compactions, r.Delivered, r.Chars, r.LiveDuplicates))
	_ = table.Flush()
	return out.String()
}

func join(cells []any) string {
	texts := make([]string, len(cells))
	for i, cell := range cells {
		texts[i] = fmt.Sprint(cell)
	}
	return strings.Join(texts, "\t")
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
