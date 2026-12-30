package agents

import (
	"cmp"
	"slices"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// The numbers below were tuned on the tune split of the recall evaluation. The
// reasons are in docs/recall-evaluation.md.
const (
	// minRecallTerms and minRecallCoverage are the relevance floor: how many
	// different query terms a passage holds, and which share of their weight.
	minRecallTerms    = 2
	minRecallCoverage = 0.45
	// absentFactor reduces the weight of a term that no message holds. Such a term
	// can mean a new subject, but also another word for a known one.
	absentFactor = 0.5
	// maxRareMessages is how many messages may hold an identifier that is relevant
	// without any other match.
	maxRareMessages = 3
	// relativeFloor is the least score, compared with the best one.
	relativeFloor = 0.5

	automationFactor  = 0.5
	conversationBonus = 0.05
	recencyBonus      = 0.05
	recencyDays       = 30
	identifierBonus   = 0.25
	maxRankedHits     = 12
)

// rankRecall returns the relevant hits, best first. An empty result is normal.
func rankRecall(hits []RecallHit, query RecallQuery, conversationID string, now time.Time) []RecallHit {
	var people, automated []RecallHit
	for _, hit := range hits {
		if hit.Kind == RecallMessage && onlyAsks(hit.Content) {
			continue
		}
		hit.passage = query.bestPassage(hit.Content)
		if hit.Automated {
			hit.passage.coverage *= automationFactor
		}
		if !hit.passage.relevant() {
			continue
		}
		hit.score = hit.rankScore(conversationID, now)
		if hit.Automated {
			automated = append(automated, hit)
		} else {
			people = append(people, hit)
		}
	}
	ranked := people
	if len(ranked) == 0 {
		ranked = automated
	}
	slices.SortFunc(ranked, RecallHit.compareRank)
	for i, hit := range ranked {
		if i == maxRankedHits || hit.score < relativeFloor*ranked[0].score {
			return ranked[:i]
		}
	}
	return ranked
}

func (p passage) relevant() bool {
	return p.identifier || (p.termCount() >= minRecallTerms && p.coverage >= minRecallCoverage)
}

func (hit RecallHit) rankScore(conversationID string, now time.Time) float64 {
	score := hit.passage.coverage
	if hit.passage.identifier {
		score += identifierBonus
	}
	if hit.ConversationID == conversationID {
		score += conversationBonus
	}
	days := max(now.Sub(hit.At).Hours()/24, 0)
	return score + recencyBonus/(1+days/recencyDays)
}

// compareRank puts the better hit first. Among equal hits a message comes before a
// summary, because it is the source, and a later statement before an earlier one.
func (hit RecallHit) compareRank(other RecallHit) int {
	const tie = 1e-3 // recency differs a little between any two messages
	if difference := other.score - hit.score; difference > tie || difference < -tie {
		return cmp.Compare(other.score, hit.score)
	}
	return cmp.Or(
		cmp.Compare(hit.Kind, other.Kind), // "message" < "summary"
		other.compareAge(hit),
		cmp.Compare(hit.ID, other.ID),
	)
}

// supersededBy reports whether the user said something later that matches exactly
// the same words of the prompt. The later of two contradicting decisions is then the
// only one shown. A remark of the assistant is no decision. A statement in the live
// context is no evidence either, because the user often repeats a subject there.
func (hit RecallHit) supersededBy(other RecallHit) bool {
	return other.Role == core.RoleUser && !other.Present && hit.passage.terms == other.passage.terms &&
		hit.passage.identifier == other.passage.identifier && hit.compareAge(other) < 0
}
