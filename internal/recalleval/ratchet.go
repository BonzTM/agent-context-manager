package recalleval

import (
	"errors"
	"fmt"
)

// Ratchet records what an accepted build reached on one split
// (testdata/ratchet.json). A later build must not be worse. It does not say that
// the build is good: only the Gate does.
type Ratchet struct {
	Corpus          string `json:"corpus_sha256"`
	LiveDuplicates  int    `json:"live_duplicates"`
	Repeats         int    `json:"repeats"`
	FalseInjections int    `json:"false_injections"`
	UsefulItems     int    `json:"useful_items"`
	Items           int    `json:"items"`
	FactsFound      int    `json:"facts_found"`
	FactsNeeded     int    `json:"facts_needed"`
}

// Validate rejects a ratchet that cannot judge anything.
func (ratchet Ratchet) Validate() error {
	if ratchet.Corpus == "" || ratchet.Items <= 0 || ratchet.FactsNeeded <= 0 {
		return errors.New("recalleval: the ratchet lacks a corpus, items or needed facts")
	}
	return nil
}

// Check compares a score with the record on every measure of the gate.
func (ratchet Ratchet) Check(current Score) []Check {
	is := current.Total()
	return []Check{
		atMost("live duplicates", is.LiveDuplicates, ratchet.LiveDuplicates),
		atMost("repeats in an epoch", is.Repeats, ratchet.Repeats),
		atMost("false injections", is.FalseInjections, ratchet.FalseInjections),
		notWorse("useful share", ratchet.UsefulItems, ratchet.Items, is.UsefulItems, is.Items),
		notWorse("needed facts found", ratchet.FactsFound, ratchet.FactsNeeded, is.FactsFound, is.FactsNeeded),
	}
}

// notWorse needs a sample, like better.
func notWorse(name string, wasPart, wasAll, isPart, isAll int) Check {
	return Check{
		Name: name, Got: ratio(isPart, isAll), Want: "at least " + ratio(wasPart, wasAll),
		Pass: isAll > 0 && isPart*wasAll >= wasPart*isAll,
	}
}

// FailureText describes a failed check. For a hidden split it holds only the
// name, because a visible number invites tuning on it.
func (check Check) FailureText(hidden bool) string {
	if hidden {
		return check.Name
	}
	return fmt.Sprintf("%s: %s, want %s", check.Name, check.Got, check.Want)
}
