// Package recalleval measures automatic recall and post-compaction recovery.
//
// The package itself is pure: it expands synthetic scenarios, attributes
// injected text to its source messages, scores a recorded trace and applies a
// gate. Its tests replay the scenarios through a real acm binary. No production
// package imports it. See docs/recall-evaluation.md.
package recalleval

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// Host names the agent whose event shapes a scenario uses.
type Host string

// The hosts that acm supports.
const (
	HostClaude      Host = "claude-code"
	HostCodex       Host = "codex"
	HostOpenCode    Host = "opencode"
	HostAntigravity Host = "antigravity"
)

// Hosts returns every supported host.
func Hosts() []Host {
	return []Host{HostClaude, HostCodex, HostOpenCode, HostAntigravity}
}

// Prompt categories. Background is the category of every unlabelled prompt.
const (
	CategoryBackground = "background"
	CategoryNoNeed     = "no_need"
	CategoryAutomation = "automation"
	CategoryLexicalGap = "lexical_gap"
)

// Categories returns the labelled categories that each split must contain.
func Categories() []string {
	return []string{
		"after_compaction", CategoryAutomation, "earlier_session", CategoryLexicalGap, "live_context", CategoryNoNeed,
		"paraphrase", "rare_identifier", "repeated_topic", "resumed_session", "reversed_decision", "tool_only",
	}
}

// EvidenceKinds returns the categories of recovery evidence.
func EvidenceKinds() []string {
	return []string{"constraint", "failed_attempt", "identifier", "open_question", "request", "resolution"}
}

// Corpus is one split of the evaluation set.
type Corpus struct {
	Split     string     `json:"split"`
	Project   string     `json:"project"`
	Lexicon   Lexicon    `json:"lexicon"`
	Scenarios []Scenario `json:"scenarios"`
}

// Scenario is one project history on one host.
type Scenario struct {
	ID       string              `json:"id"`
	Host     Host                `json:"host"`
	Facts    map[string][]string `json:"facts"` // every phrase must appear for the fact to be present
	Sessions []Session           `json:"sessions"`
}

// Session is one run of the host. A repeated ID with start "resume" continues it.
type Session struct {
	ID    string `json:"id"`
	Start string `json:"start"`
	Steps []Step `json:"steps"`
}

// Step holds exactly one of its members. Probe labels a user step.
type Step struct {
	User      string      `json:"user,omitempty"`
	Probe     *Probe      `json:"probe,omitempty"`
	Assistant string      `json:"assistant,omitempty"`
	Tool      *Tool       `json:"tool,omitempty"`
	Filler    *Filler     `json:"filler,omitempty"`
	Compact   *Compaction `json:"compact,omitempty"`
}

// Probe labels what a prompt needs, what is already live and what must not appear.
type Probe struct {
	Category string   `json:"category"`
	Need     []string `json:"need,omitempty"`
	Live     []string `json:"live,omitempty"`
	Forbid   []string `json:"forbid,omitempty"`
	// ExpectedMiss says why this build's kind of search cannot find the fact.
	ExpectedMiss string `json:"expected_miss,omitempty"`
}

// Tool is one tool call. Bulk is expanded into Output.
type Tool struct {
	Name   string            `json:"name"`
	Input  map[string]string `json:"input"`
	Output string            `json:"output,omitempty"`
	Bulk   *Bulk             `json:"bulk,omitempty"`
}

// Bulk describes generated output with one optional planted line.
type Bulk struct {
	Kind  string `json:"kind"`
	Lines int    `json:"lines"`
	Seed  uint64 `json:"seed"`
	Plant string `json:"plant,omitempty"`
	At    int    `json:"at,omitempty"`
}

// Filler describes generated turns of ordinary work.
type Filler struct {
	Turns int    `json:"turns"`
	Seed  uint64 `json:"seed"`
	// Sentences and Lines set the size of a reply and of a tool output. Zero
	// selects a short varying size.
	Sentences int `json:"sentences,omitempty"`
	Lines     int `json:"lines,omitempty"`
}

// Compaction is a native compaction of the host.
type Compaction struct {
	Trigger string `json:"trigger"`
	Summary string `json:"summary"`
	// Keep is the number of newest messages that Claude Code keeps verbatim.
	Keep int `json:"keep,omitempty"`
	// StartFirst fires SessionStart before PostCompact. The documentation of the
	// hosts does not define the order, so the corpus contains both.
	StartFirst bool                `json:"start_first,omitempty"`
	Evidence   map[string][]string `json:"evidence"` // evidence kind to fact IDs
}

// DecodeCorpus parses, expands and validates one split.
func DecodeCorpus(content []byte) (Corpus, error) {
	var corpus Corpus
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&corpus); err != nil {
		return Corpus{}, fmt.Errorf("recalleval: decode corpus: %w", err)
	}
	if err := corpus.Lexicon.validate(); err != nil {
		return Corpus{}, err
	}
	for i := range corpus.Scenarios {
		if err := expandScenario(&corpus.Scenarios[i], corpus.Lexicon); err != nil {
			return Corpus{}, fmt.Errorf("recalleval: scenario %s: %w", corpus.Scenarios[i].ID, err)
		}
	}
	return corpus, nil
}

// Digest identifies the expanded corpus, so a changed generator also changes it.
func (corpus Corpus) Digest() (string, error) {
	content, err := json.Marshal(corpus)
	if err != nil {
		return "", fmt.Errorf("recalleval: encode corpus: %w", err)
	}
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:]), nil
}

func expandScenario(scenario *Scenario, lexicon Lexicon) error {
	if !slices.Contains(Hosts(), scenario.Host) {
		return fmt.Errorf("unknown host %q", scenario.Host)
	}
	for i := range scenario.Sessions {
		steps, err := expandSteps(scenario.Sessions[i].Steps, lexicon)
		if err != nil {
			return fmt.Errorf("session %s: %w", scenario.Sessions[i].ID, err)
		}
		scenario.Sessions[i].Steps = steps
		for j, step := range steps {
			if err := scenario.validateStep(step); err != nil {
				return fmt.Errorf("session %s step %d: %w", scenario.Sessions[i].ID, j, err)
			}
		}
	}
	return nil
}

func (scenario *Scenario) validateStep(step Step) error {
	members := 0
	for _, present := range []bool{step.User != "", step.Assistant != "", step.Tool != nil, step.Compact != nil} {
		if present {
			members++
		}
	}
	if members != 1 {
		return fmt.Errorf("want exactly one member, got %d", members)
	}
	if step.Probe != nil {
		return scenario.validateProbe(step)
	}
	if step.Compact != nil {
		return scenario.validateCompaction(*step.Compact)
	}
	return nil
}

func (scenario *Scenario) validateProbe(step Step) error {
	probe := step.Probe
	if step.User == "" {
		return errors.New("only a user step can have a probe")
	}
	if !slices.Contains(Categories(), probe.Category) {
		return fmt.Errorf("unknown category %q", probe.Category)
	}
	if probe.ExpectedMiss != "" && len(probe.Need) == 0 {
		return errors.New("an expected miss needs a fact")
	}
	return scenario.requireFacts(slices.Concat(probe.Need, probe.Live, probe.Forbid))
}

func (scenario *Scenario) validateCompaction(compaction Compaction) error {
	if scenario.Host == HostAntigravity {
		return errors.New("antigravity documents no compaction event")
	}
	for kind, facts := range compaction.Evidence {
		if !slices.Contains(EvidenceKinds(), kind) {
			return fmt.Errorf("unknown evidence kind %q", kind)
		}
		if err := scenario.requireFacts(facts); err != nil {
			return err
		}
	}
	return nil
}

func (scenario *Scenario) requireFacts(ids []string) error {
	for _, id := range ids {
		if len(scenario.Facts[id]) == 0 {
			return fmt.Errorf("unknown fact %q", id)
		}
	}
	return nil
}
