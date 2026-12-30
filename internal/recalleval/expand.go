package recalleval

import (
	"errors"
	"fmt"
	"strings"
)

const (
	maxBulkLines   = 2_000
	maxFillerTurns = 60
	maxSentences   = 100
)

// Lexicon gives generated work the vocabulary of the project, so that ordinary
// messages resemble the ones that hold a fact.
type Lexicon struct {
	Components []string `json:"components"`
	Settings   []string `json:"settings"`
	Files      []string `json:"files"`
	Commands   []string `json:"commands"`
	Requests   []string `json:"requests"` // %[1]s is a component, %[2]s a file
	Findings   []string `json:"findings"` // %[1]s component, %[2]s setting, %[3]s file, %[4]d number
}

func (lexicon Lexicon) validate() error {
	for _, words := range [][]string{
		lexicon.Components, lexicon.Settings, lexicon.Files, lexicon.Commands, lexicon.Requests, lexicon.Findings,
	} {
		if len(words) == 0 {
			return errors.New("recalleval: every lexicon list needs an entry")
		}
	}
	return nil
}

// sequence is splitmix64. The corpus digest depends on it, so it must not vary
// with a Go release.
type sequence struct{ state uint64 }

func (s *sequence) next() uint64 {
	s.state += 0x9e3779b97f4a7c15
	z := s.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// number returns a value from 0 to limit-1.
func (s *sequence) number(limit int) int { return int(s.next()&0x7fffffff) % limit }

func (s *sequence) pick(words []string) string {
	return words[s.number(len(words))]
}

func expandSteps(steps []Step, lexicon Lexicon) ([]Step, error) {
	out := make([]Step, 0, len(steps))
	for _, step := range steps {
		switch {
		case step.Filler != nil:
			turns, err := fillerTurns(*step.Filler, lexicon)
			if err != nil {
				return nil, err
			}
			out = append(out, turns...)
		case step.Tool != nil && step.Tool.Bulk != nil:
			text, err := bulkText(*step.Tool.Bulk, lexicon)
			if err != nil {
				return nil, err
			}
			tool := *step.Tool
			tool.Output, tool.Bulk = tool.Output+text, nil
			out = append(out, Step{Tool: &tool})
		default:
			out = append(out, step)
		}
	}
	return out, nil
}

func fillerTurns(filler Filler, lexicon Lexicon) ([]Step, error) {
	if filler.Turns < 1 || filler.Turns > maxFillerTurns || filler.Sentences < 0 || filler.Sentences > maxSentences || filler.Lines < 0 {
		return nil, fmt.Errorf("filler needs 1..%d turns and 0..%d sentences, got %+v", maxFillerTurns, maxSentences, filler)
	}
	seq := &sequence{state: filler.Seed}
	out := make([]Step, 0, 3*filler.Turns)
	for range filler.Turns {
		component, file := seq.pick(lexicon.Components), seq.pick(lexicon.Files)
		lines := orDefault(filler.Lines, 20+seq.number(120))
		output, err := bulkText(Bulk{Kind: seq.pick([]string{"test", "log", "search"}), Lines: lines, Seed: seq.next()}, lexicon)
		if err != nil {
			return nil, err
		}
		out = append(out,
			Step{User: fmt.Sprintf(seq.pick(lexicon.Requests), component, file)},
			Step{Tool: &Tool{Name: "Bash", Input: map[string]string{"command": seq.pick(lexicon.Commands) + " " + file}, Output: output}},
			Step{Assistant: fillerReply(seq, lexicon, component, file, orDefault(filler.Sentences, 3+seq.number(3)))},
		)
	}
	return out, nil
}

func orDefault(value, fallback int) int {
	if value == 0 {
		return fallback
	}
	return value
}

func fillerReply(seq *sequence, lexicon Lexicon, component, file string, count int) string {
	sentences := make([]string, 0, count)
	for range count {
		sentences = append(sentences, fmt.Sprintf(seq.pick(lexicon.Findings), component, seq.pick(lexicon.Settings), file, 2+seq.number(90)))
		component = seq.pick(lexicon.Components)
	}
	return strings.Join(sentences, " ")
}

func bulkText(bulk Bulk, lexicon Lexicon) (string, error) {
	if bulk.Lines < 1 || bulk.Lines > maxBulkLines || bulk.At < 0 || bulk.At >= bulk.Lines {
		return "", fmt.Errorf("bulk needs 1..%d lines and a planted line inside them", maxBulkLines)
	}
	seq := &sequence{state: bulk.Seed}
	lines := make([]string, 0, bulk.Lines)
	for i := range bulk.Lines {
		if bulk.Plant != "" && i == bulk.At {
			lines = append(lines, bulk.Plant)
			continue
		}
		line, err := bulkLine(bulk.Kind, i, seq, lexicon)
		if err != nil {
			return "", err
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n"), nil
}

func bulkLine(kind string, index int, seq *sequence, lexicon Lexicon) (string, error) {
	component, setting, file := seq.pick(lexicon.Components), seq.pick(lexicon.Settings), seq.pick(lexicon.Files)
	switch kind {
	case "test":
		return fmt.Sprintf("ok   %s case_%03d_%s (%d.%02ds)", file, index, strings.ReplaceAll(component, " ", "_"), seq.number(4), seq.number(100)), nil
	case "log":
		return fmt.Sprintf("10:%02d:%02d.%03d level=info component=%q msg=%q %s=%d", index/60%60, index%60, seq.number(1000), component, "checked "+setting, strings.ReplaceAll(setting, " ", "_"), seq.number(5000)), nil
	case "search":
		return fmt.Sprintf("%s:%d: // %s reads the %s", file, 1+seq.number(900), component, setting), nil
	default:
		return "", fmt.Errorf("unknown bulk kind %q", kind)
	}
}
