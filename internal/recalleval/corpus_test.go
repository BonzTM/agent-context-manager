package recalleval_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/recalleval"
)

// A rate of at most 5% says nothing about fewer than 20 prompts.
const minNoNeedPrompts = 20

func TestEachSplitCoversEveryHostCategoryAndEvidenceKind(t *testing.T) {
	for _, split := range splits() {
		hosts, categories, evidence := make(map[recalleval.Host]bool), make(map[string]bool), make(map[string]bool)
		noNeed := 0
		corpus := loadCorpus(t, split)
		for _, scenario := range corpus.Scenarios {
			hosts[scenario.Host] = true
			for _, step := range allSteps(scenario) {
				if step.Probe != nil {
					categories[step.Probe.Category] = true
					if len(step.Probe.Need) == 0 {
						noNeed++
					}
				}
				if step.Compact != nil {
					for kind := range step.Compact.Evidence {
						evidence[kind] = true
					}
				}
			}
		}
		requireAll(t, split+" host", hosts, recalleval.Hosts())
		requireAll(t, split+" category", categories, recalleval.Categories())
		requireAll(t, split+" evidence", evidence, recalleval.EvidenceKinds())
		if noNeed < minNoNeedPrompts {
			t.Errorf("%s has %d prompts that need nothing, want at least %d", split, noNeed, minNoNeedPrompts)
		}
	}
}

// A lexical gap must be real, or an easy case would hide behind the label.
func TestLexicalGapsShareNoSearchTermWithTheirSource(t *testing.T) {
	for _, split := range splits() {
		for _, scenario := range loadCorpus(t, split).Scenarios {
			for _, step := range allSteps(scenario) {
				if step.Probe == nil || step.Probe.Category != recalleval.CategoryLexicalGap {
					continue
				}
				if step.Probe.ExpectedMiss == "" {
					t.Errorf("%s: %q is not marked as an expected miss", scenario.ID, step.User)
				}
				terms := agents.RecallTerms(step.User)
				for _, source := range sourcesOf(scenario, step.Probe.Need) {
					fields := strings.FieldsFunc(strings.ToLower(source), func(r rune) bool { return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789", r) })
					for _, term := range terms {
						if slices.Contains(fields, term) {
							t.Errorf("%s: %q shares %q with its source", scenario.ID, step.User, term)
						}
					}
				}
			}
		}
	}
}

// The held-out split must not repeat the questions of the tune split.
func TestHeldOutPromptsAreNotRewordedTunePrompts(t *testing.T) {
	const maxShared = 0.5
	for _, tune := range probePrompts(loadCorpus(t, "tune")) {
		for _, held := range probePrompts(loadCorpus(t, "heldout")) {
			a, b := agents.RecallTerms(tune), agents.RecallTerms(held)
			shared := 0
			for _, term := range a {
				if slices.Contains(b, term) {
					shared++
				}
			}
			if smaller := min(len(a), len(b)); smaller >= 3 && float64(shared) >= maxShared*float64(smaller) {
				t.Errorf("%q and %q share %d of %d terms", tune, held, shared, smaller)
			}
		}
	}
}

func TestDecodeCorpusRejectsBadScenarios(t *testing.T) {
	const lexicon = `"lexicon":{"components":["c"],"settings":["s"],"files":["f"],"commands":["m"],"requests":["%[1]s %[2]s"],"findings":["%[1]s %[2]s %[3]s %[4]d"]}`
	corpus := func(host, steps string) string {
		return `{"split":"x","project":"p",` + lexicon + `,"scenarios":[{"id":"a","host":"` + host + `","facts":{"F":["a fact"]},"sessions":[{"id":"s","start":"startup","steps":[` + steps + `]}]}]}`
	}
	if _, err := recalleval.DecodeCorpus([]byte(corpus("codex", `{"user":"hello","probe":{"category":"no_need"}},{"filler":{"turns":1,"seed":1}}`))); err != nil {
		t.Fatalf("valid corpus: %v", err)
	}
	cases := map[string]string{
		"no JSON":                   `{`,
		"unknown field":             `{"splits":"x"}`,
		"empty lexicon":             `{"split":"x"}`,
		"unknown host":              corpus("other", `{"user":"hello"}`),
		"empty step":                corpus("codex", `{}`),
		"two members":               corpus("codex", `{"user":"a","assistant":"b"}`),
		"unknown category":          corpus("codex", `{"user":"a","probe":{"category":"x"}}`),
		"unknown fact":              corpus("codex", `{"user":"a","probe":{"category":"no_need","need":["G"]}}`),
		"probe on a reply":          corpus("codex", `{"assistant":"a","probe":{"category":"no_need"}}`),
		"miss without a fact":       corpus("codex", `{"user":"a","probe":{"category":"lexical_gap","expected_miss":"why"}}`),
		"compaction on antigravity": corpus("antigravity", `{"compact":{"trigger":"auto","summary":"","evidence":{}}}`),
		"unknown evidence":          corpus("codex", `{"compact":{"trigger":"auto","summary":"","evidence":{"x":["F"]}}}`),
		"unknown evidence fact":     corpus("codex", `{"compact":{"trigger":"auto","summary":"","evidence":{"request":["G"]}}}`),
		"too many filler turns":     corpus("codex", `{"filler":{"turns":1000,"seed":1}}`),
		"too many bulk lines":       corpus("codex", `{"filler":{"turns":1,"seed":1,"lines":999999}}`),
		"unknown bulk kind":         corpus("codex", `{"tool":{"name":"Bash","input":{},"bulk":{"kind":"x","lines":1,"seed":1}}}`),
		"plant outside the bulk":    corpus("codex", `{"tool":{"name":"Bash","input":{},"bulk":{"kind":"log","lines":1,"seed":1,"at":1}}}`),
	}
	for name, content := range cases {
		if _, err := recalleval.DecodeCorpus([]byte(content)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func allSteps(scenario recalleval.Scenario) []recalleval.Step {
	var out []recalleval.Step
	for _, session := range scenario.Sessions {
		out = append(out, session.Steps...)
	}
	return out
}

func requireAll[K comparable](t *testing.T, what string, got map[K]bool, want []K) {
	t.Helper()
	for _, key := range want {
		if !got[key] {
			t.Errorf("no scenario for %s %v", what, key)
		}
	}
}

// sourcesOf returns the messages that contain a phrase of one of the facts.
func sourcesOf(scenario recalleval.Scenario, facts []string) []string {
	var out []string
	for _, step := range allSteps(scenario) {
		for _, text := range []string{step.User, step.Assistant} {
			for _, fact := range facts {
				if strings.Contains(strings.ToLower(text), strings.ToLower(scenario.Facts[fact][0])) {
					out = append(out, text)
				}
			}
		}
	}
	return out
}

func probePrompts(corpus recalleval.Corpus) []string {
	var out []string
	for _, scenario := range corpus.Scenarios {
		for _, step := range allSteps(scenario) {
			if step.Probe != nil && step.Probe.Category != recalleval.CategoryAutomation {
				out = append(out, step.User)
			}
		}
	}
	return out
}
