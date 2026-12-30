package recalleval_test

import (
	"slices"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/recalleval"
)

func TestRatchetRejectsEachRegression(t *testing.T) {
	ratchet := recalleval.Ratchet{Corpus: "x", LiveDuplicates: 1, Repeats: 1, FalseInjections: 1, UsefulItems: 6, Items: 8, FactsFound: 5, FactsNeeded: 9}
	tests := []struct {
		name   string
		change func(*recalleval.PromptScore)
		failed []string
	}{
		{"equal", func(*recalleval.PromptScore) {}, nil},
		{"better", func(s *recalleval.PromptScore) { s.LiveDuplicates, s.UsefulItems, s.FactsFound = 0, 8, 9 }, nil},
		{"fewer items, same share", func(s *recalleval.PromptScore) { s.UsefulItems, s.Items = 3, 4 }, nil},
		{"live duplicate", func(s *recalleval.PromptScore) { s.LiveDuplicates++ }, []string{"live duplicates"}},
		{"repeat", func(s *recalleval.PromptScore) { s.Repeats++ }, []string{"repeats in an epoch"}},
		{"false injection", func(s *recalleval.PromptScore) { s.FalseInjections++ }, []string{"false injections"}},
		{"useless item", func(s *recalleval.PromptScore) { s.Items++ }, []string{"useful share"}},
		{"lost fact", func(s *recalleval.PromptScore) { s.FactsFound-- }, []string{"needed facts found"}},
		{"silence", func(s *recalleval.PromptScore) { *s = recalleval.PromptScore{FactsNeeded: 9} }, []string{"useful share", "needed facts found"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			score := recalleval.PromptScore{LiveDuplicates: 1, Repeats: 1, FalseInjections: 1, UsefulItems: 6, Items: 8, FactsFound: 5, FactsNeeded: 9}
			test.change(&score)
			var failed []string
			for _, check := range ratchet.Check(recalleval.Score{Prompts: map[string]recalleval.PromptScore{"a": score}}) {
				if !check.Pass {
					failed = append(failed, check.FailureText(true))
				}
			}
			if !slices.Equal(failed, test.failed) {
				t.Fatalf("failed = %q, want %q", failed, test.failed)
			}
		})
	}
	if (recalleval.Ratchet{}).Validate() == nil {
		t.Fatal("an empty ratchet was accepted")
	}
}
