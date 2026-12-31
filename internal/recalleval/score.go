package recalleval

import (
	"fmt"
	"slices"
	"strings"
)

// Policy decides what the model receives at one moment.
type Policy func(trace Trace, moment Moment) Delivery

// Recorded returns what the build under test delivered.
func Recorded(_ Trace, moment Moment) Delivery { return moment.Delivery }

// Nothing never injects.
func Nothing(Trace, Moment) Delivery { return Delivery{} }

const (
	recencyItems = 5
	recencyRunes = 300
)

// Recency injects the newest messages that the host no longer shows.
func Recency(trace Trace, moment Moment) Delivery {
	if moment.Kind == MomentOther {
		return Delivery{}
	}
	var text strings.Builder
	for i, items := moment.Known-1, 0; i >= 0 && items < recencyItems; i-- {
		if slices.Contains(moment.Live, i) {
			continue
		}
		text.WriteString("- " + firstRunes(trace.Messages[i].Text, recencyRunes) + "\n")
		items++
	}
	return Delivery{Recall: text.String()}
}

// PromptScore counts the results of one prompt category. It holds counts and no
// averages, so a reader can always see the size of the sample.
type PromptScore struct {
	Prompts         int `json:"prompts"`
	NoNeedPrompts   int `json:"no_need_prompts"`
	FalseInjections int `json:"false_injections"`
	Items           int `json:"items"`
	UsefulItems     int `json:"useful_items"`
	LiveDuplicates  int `json:"live_duplicates"`
	Repeats         int `json:"repeats"`
	FactsNeeded     int `json:"facts_needed"`
	FactsFound      int `json:"facts_found"`
	// FactsCut are needed facts that are not visible although their message was
	// injected. The model needs one more command to read them.
	FactsCut int `json:"facts_cut"`
	// ExpectedMisses are needed facts that lexical search cannot find. They are
	// not part of FactsNeeded.
	ExpectedMisses      int `json:"expected_misses"`
	ExpectedMissesFound int `json:"expected_misses_found"`
	ForbiddenShown      int `json:"forbidden_shown"`
	Chars               int `json:"chars"`
	MaxChars            int `json:"max_chars"`
}

func (score *PromptScore) add(other PromptScore) {
	score.Prompts += other.Prompts
	score.NoNeedPrompts += other.NoNeedPrompts
	score.FalseInjections += other.FalseInjections
	score.Items += other.Items
	score.UsefulItems += other.UsefulItems
	score.LiveDuplicates += other.LiveDuplicates
	score.Repeats += other.Repeats
	score.FactsNeeded += other.FactsNeeded
	score.FactsFound += other.FactsFound
	score.FactsCut += other.FactsCut
	score.ExpectedMisses += other.ExpectedMisses
	score.ExpectedMissesFound += other.ExpectedMissesFound
	score.ForbiddenShown += other.ForbiddenShown
	score.Chars += other.Chars
	score.MaxChars = max(score.MaxChars, other.MaxChars)
}

// EvidenceScore counts the evidence of one kind after compaction.
type EvidenceScore struct {
	Total int `json:"total"`
	// Host is what the summary and the kept messages of the host still show.
	Host int `json:"host"`
	// Added is what only acm brings back.
	Added int `json:"added"`
}

// RecoveryScore counts the text delivered directly after a compaction.
type RecoveryScore struct {
	Compactions    int                      `json:"compactions"`
	Delivered      int                      `json:"delivered"`
	Chars          int                      `json:"chars"`
	LiveDuplicates int                      `json:"live_duplicates"`
	Evidence       map[string]EvidenceScore `json:"evidence"`
}

// Score is the result of one policy on one split.
type Score struct {
	Prompts  map[string]PromptScore `json:"prompts"`
	Recovery RecoveryScore          `json:"recovery"`
}

// Total adds the counts of every category. Only the gate and the comparison of
// policies use it.
func (score Score) Total() PromptScore {
	var total PromptScore
	for _, category := range score.Prompts {
		total.add(category)
	}
	return total
}

// ProbeResult is the detail of one labelled prompt.
type ProbeResult struct {
	Scenario string
	Prompt   string
	Category string
	Score    PromptScore
}

// Evaluator scores policies on recorded traces.
type Evaluator struct {
	traces  []Trace
	indexes []*sourceIndex
	budget  int
}

// NewEvaluator checks the labels and prepares the traces. budget limits the
// recall characters of a prompt in which a fact counts as found.
func NewEvaluator(traces []Trace, budget int) (*Evaluator, error) {
	evaluator := &Evaluator{traces: traces, indexes: make([]*sourceIndex, len(traces)), budget: budget}
	for i, trace := range traces {
		if err := checkLabels(trace); err != nil {
			return nil, err
		}
		evaluator.indexes[i] = newSourceIndex(trace.Messages)
	}
	return evaluator, nil
}

// Score applies one policy. The details hold each labelled prompt in order.
func (evaluator *Evaluator) Score(policy Policy) (Score, []ProbeResult) {
	score := Score{
		Prompts:  make(map[string]PromptScore),
		Recovery: RecoveryScore{Evidence: make(map[string]EvidenceScore)},
	}
	var details []ProbeResult
	for i, trace := range evaluator.traces {
		scorer := traceScorer{trace: trace, index: evaluator.indexes[i], budget: evaluator.budget, epochs: make(map[int]*epoch)}
		for _, moment := range trace.Moments {
			delivery := policy(trace, moment)
			if moment.Kind == MomentRecovery {
				scorer.recovery(&score.Recovery, moment, delivery)
				continue
			}
			result := scorer.prompt(moment, delivery)
			total := score.Prompts[moment.category()]
			total.add(result)
			score.Prompts[moment.category()] = total
			if moment.Probe != nil {
				details = append(details, ProbeResult{
					Scenario: trace.Scenario.ID, Category: moment.Probe.Category,
					Prompt: trace.Messages[moment.Known-1].Text, Score: result,
				})
			}
		}
	}
	return score, details
}

// epoch is the injected text that one context window still holds.
type epoch struct {
	shown shownRuns
	text  []string
}

type traceScorer struct {
	trace  Trace
	index  *sourceIndex
	budget int
	epochs map[int]*epoch
}

func (scorer *traceScorer) epoch(id int) *epoch {
	if scorer.epochs[id] == nil {
		scorer.epochs[id] = &epoch{shown: make(shownRuns)}
	}
	return scorer.epochs[id]
}

// remember adds delivered text to the window. The separator is no word that
// words can return, so a phrase never spans two deliveries.
func (window *epoch) remember(text []string, items []unit) {
	for _, item := range items {
		window.shown.add(item)
	}
	window.text = append(append(window.text, "\x00"), text...)
}

func (scorer *traceScorer) prompt(moment Moment, delivery Delivery) PromptScore {
	recall := deliveredWords(delivery.Recall)
	window := scorer.epoch(moment.Epoch)
	live := liveSet(moment.Live)
	score := PromptScore{Chars: delivery.chars(), MaxChars: delivery.chars()}
	if moment.Kind == MomentPrompt {
		score.Prompts = 1
	}
	units := scorer.index.units(recall, moment.Known, live)
	for _, item := range units {
		if live[item.source] || scorer.showsAny(item.words, moment.Probe, probeLive) {
			score.LiveDuplicates++
		}
		if window.shown.repeats(item) {
			score.Repeats++
		}
	}
	window.remember(deliveredWords(firstRunes(delivery.Recall, scorer.budget)+"\n"+delivery.Window), units)
	if moment.Probe != nil {
		scorer.label(&score, *moment.Probe, units, recall, window.text)
	}
	return score
}

func (scorer *traceScorer) label(score *PromptScore, probe Probe, units []unit, recall, visible []string) {
	score.Items = len(units)
	if len(units) == 0 && len(recall) > 0 {
		score.Items = 1 // text without a known source is an item that helps nobody
	}
	for _, item := range units {
		if scorer.showsAny(item.words, &probe, probeNeed) {
			score.UsefulItems++
		}
	}
	if len(probe.Need) == 0 {
		score.NoNeedPrompts = 1
		if len(recall) > 0 {
			score.FalseInjections = 1
		}
	}
	found := scorer.count(visible, probe.Need)
	if probe.ExpectedMiss != "" {
		score.ExpectedMisses, score.ExpectedMissesFound = len(probe.Need), found
	} else {
		score.FactsNeeded, score.FactsFound = len(probe.Need), found
	}
	score.FactsCut = scorer.cut(units, visible, probe.Need)
	score.ForbiddenShown = scorer.count(recall, probe.Forbid)
}

// cut counts the facts that a source of an injected item holds and the visible
// text lacks.
func (scorer *traceScorer) cut(units []unit, visible, facts []string) int {
	count := 0
	for _, fact := range facts {
		phrases := scorer.trace.Scenario.Facts[fact]
		if !showsFact(visible, phrases) && slices.ContainsFunc(units, func(item unit) bool {
			return showsFact(scorer.index.texts[item.source], phrases)
		}) {
			count++
		}
	}
	return count
}

func probeNeed(probe Probe) []string { return probe.Need }
func probeLive(probe Probe) []string { return probe.Live }

func (scorer *traceScorer) showsAny(text []string, probe *Probe, facts func(Probe) []string) bool {
	return probe != nil && scorer.count(text, facts(*probe)) > 0
}

func (scorer *traceScorer) count(text, facts []string) int {
	found := 0
	for _, fact := range facts {
		if showsFact(text, scorer.trace.Scenario.Facts[fact]) {
			found++
		}
	}
	return found
}

func (scorer *traceScorer) recovery(score *RecoveryScore, moment Moment, delivery Delivery) {
	text := deliveredWords(delivery.text())
	live := liveSet(moment.Live)
	score.Compactions++
	score.Chars += delivery.chars()
	if len(text) > 0 {
		score.Delivered++
	}
	units := scorer.index.units(text, moment.Known, live)
	for _, item := range units {
		if live[item.source] {
			score.LiveDuplicates++
		}
	}
	host := hostText(scorer.trace, moment)
	for kind, facts := range moment.Evidence {
		evidence := score.Evidence[kind]
		for _, fact := range facts {
			phrases := scorer.trace.Scenario.Facts[fact]
			evidence.Total++
			switch {
			case showsFact(host, phrases):
				evidence.Host++
			case showsFact(text, phrases):
				evidence.Added++
			}
		}
		score.Evidence[kind] = evidence
	}
	scorer.epoch(moment.Epoch).remember(text, units)
}

// hostText is everything that the host itself still shows the model.
func hostText(trace Trace, moment Moment) []string {
	out := words(moment.HostSummary)
	for _, i := range moment.Live {
		out = append(append(out, "\x00"), words(trace.Messages[i].Text)...)
	}
	return out
}

func liveSet(live []int) map[int]bool {
	set := make(map[int]bool, len(live))
	for _, i := range live {
		set[i] = true
	}
	return set
}

// checkLabels rejects a label that the replay contradicts. A wrong label would
// silently turn a good result into a bad one.
func checkLabels(trace Trace) error {
	for _, moment := range trace.Moments {
		if moment.Probe == nil && moment.Evidence == nil {
			continue
		}
		if err := checkMoment(trace, moment); err != nil {
			return fmt.Errorf("recalleval: scenario %s, message %q: %w", trace.Scenario.ID, firstRunes(trace.Messages[moment.Known-1].Text, 60), err)
		}
	}
	return nil
}

func checkMoment(trace Trace, moment Moment) error {
	host := hostText(trace, moment)
	history := hostText(trace, Moment{Live: indexes(moment.Known)})
	facts := trace.Scenario.Facts
	for _, kind := range EvidenceKinds() {
		for _, id := range moment.Evidence[kind] {
			if !showsFact(history, facts[id]) {
				return fmt.Errorf("evidence %s is in no earlier message", id)
			}
		}
	}
	if moment.Probe == nil {
		return nil
	}
	for _, id := range moment.Probe.Need {
		if !showsFact(history, facts[id]) {
			return fmt.Errorf("needed fact %s is in no earlier message", id)
		}
		if showsFact(host, facts[id]) {
			return fmt.Errorf("needed fact %s is still live", id)
		}
	}
	for _, id := range moment.Probe.Live {
		if !showsFact(host, facts[id]) {
			return fmt.Errorf("live fact %s is not live", id)
		}
	}
	return nil
}

func indexes(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}
