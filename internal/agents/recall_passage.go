package agents

import (
	"math/bits"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bonztm/agent-context-manager/internal/core"
)

const (
	maxPassageRunes = 350
	// maxPassageScan and maxPassageMatches bound the work for one message, because
	// a prompt can hold a pasted file.
	maxPassageScan    = 64 << 10
	maxPassageMatches = 512
)

// passage is the part of a text that would be shown, and what it matches.
type passage struct {
	text       string
	terms      uint64 // bit set over the query terms
	identifier bool   // it holds a rare identifier of the prompt
	coverage   float64
}

// termMatch is one query word in a text.
type termMatch struct {
	index      int // word position
	start, end int
	folded     string
	term       uint64
	identifier int // byte offset behind the identifier that starts here, or 0
}

// bestPassage selects the part of content that covers most of the query. The
// score belongs to the part that is shown, so a long text that mentions every term
// somewhere has no advantage over a short answer.
func (q RecallQuery) bestPassage(content string) passage {
	content = strings.TrimSpace(content)
	matches := q.matches(content)
	if len(matches) == 0 {
		return passage{}
	}
	if utf8.RuneCountInString(content) <= maxPassageRunes {
		return q.score(content, matches, 0, len(content))
	}
	var best passage
	previous := -1
	for i, match := range matches {
		start := passageStart(content, match.start)
		if start == previous {
			continue
		}
		previous = start
		first := i
		for first > 0 && matches[first-1].start >= start {
			first--
		}
		candidate := q.score(content, matches[first:], start, passageEnd(content, start))
		if candidate.better(best) {
			best = candidate
		}
	}
	return best
}

func (p passage) better(other passage) bool {
	if p.identifier != other.identifier {
		return p.identifier
	}
	return p.coverage > other.coverage
}

func (q RecallQuery) matches(content string) []termMatch {
	lookup := make(map[string]uint64, len(q.terms))
	for i, term := range q.terms {
		lookup[term] = 1 << i
	}
	for _, name := range q.identifiers {
		for _, part := range name.parts {
			lookup[part] |= 0
		}
	}
	if len(content) > maxPassageScan {
		content = content[:maxPassageScan]
	}
	var found []termMatch
	index := 0
	for word := range core.Words(content) {
		if term, ok := lookup[word.Folded]; ok {
			found = append(found, termMatch{index: index, start: word.Start, end: word.End, folded: word.Folded, term: term})
			if len(found) == maxPassageMatches {
				break
			}
		}
		index++
	}
	for i := range found {
		found[i].identifier = q.identifierAt(found[i:])
	}
	return found
}

// identifierAt returns the end of the rare identifier that starts at the first
// match, or 0.
func (q RecallQuery) identifierAt(matches []termMatch) int {
	for _, name := range q.identifiers {
		if len(name.parts) > len(matches) {
			continue
		}
		whole := true
		for i, part := range name.parts {
			whole = whole && matches[i].folded == part && matches[i].index == matches[0].index+i
		}
		if whole {
			return matches[len(name.parts)-1].end
		}
	}
	return 0
}

// score describes the passage from start to end. matches begin inside it.
func (q RecallQuery) score(content string, matches []termMatch, start, end int) passage {
	var result passage
	for _, match := range matches {
		if match.end > end {
			break
		}
		result.terms |= match.term
		result.identifier = result.identifier || (match.identifier > 0 && match.identifier <= end)
	}
	result.coverage = q.coverage(result.terms)
	result.text = oneLine(content[start:end])
	if start > 0 {
		result.text = "… " + result.text
	}
	if end < len(content) {
		result.text += " …"
	}
	return result
}

// coverage is the share of the query weight that the terms hold: of the complete
// prompt or of its questions, whichever is higher.
func (q RecallQuery) coverage(terms uint64) float64 {
	covered, asked := 0.0, 0.0
	for i, weight := range q.weights {
		if terms&(1<<i) == 0 {
			continue
		}
		covered += weight
		if q.asked&(1<<i) != 0 {
			asked += weight
		}
	}
	share := 0.0
	if q.total > 0 {
		share = covered / q.total
	}
	if q.askedTotal > 0 && bits.OnesCount64(terms&q.asked) >= minRecallTerms {
		share = max(share, asked/q.askedTotal)
	}
	return share
}

func (p passage) termCount() int { return bits.OnesCount64(p.terms) }

// passageStart returns the start of the sentence around a match. In a very long
// sentence it returns a word shortly before the match.
func passageStart(content string, match int) int {
	const reach, lead = maxPassageRunes / 2, maxPassageRunes / 6
	word := match
	for at := match; at > 0; at-- {
		if match-at > reach {
			return word
		}
		if startsSentence(content, at) {
			return at
		}
		if isSpace(content[at-1]) && match-at <= lead {
			word = at
		}
		if at == 1 {
			return 0
		}
	}
	return 0
}

func startsSentence(content string, at int) bool {
	if content[at-1] == '\n' {
		return true
	}
	return at > 1 && isSpace(content[at-1]) && strings.IndexByte(".!?", content[at-2]) >= 0
}

func isSpace(b byte) bool { return b == ' ' || b == '\n' || b == '\t' || b == '\r' }

// passageEnd returns the last end of a word within the length limit.
func passageEnd(content string, start int) int {
	runes, space := 0, start
	for offset, r := range content[start:] {
		if runes == maxPassageRunes {
			if space > start {
				return space
			}
			return start + offset
		}
		if unicode.IsSpace(r) {
			space = start + offset
		}
		runes++
	}
	return len(content)
}

// onlyAsks reports whether a text consists of questions. A question repeats the
// words of the next one, but it holds no answer.
func onlyAsks(content string) bool {
	content = strings.TrimSpace(content)
	if !strings.HasSuffix(content, "?") {
		return false
	}
	sentences := strings.FieldsFunc(content, func(r rune) bool { return r == '\n' })
	return !slices.ContainsFunc(sentences, func(line string) bool {
		for at := 1; at < len(line); at++ {
			if startsSentence(line, at) && line[at-2] != '?' {
				return true
			}
		}
		return !strings.HasSuffix(strings.TrimSpace(line), "?")
	})
}
