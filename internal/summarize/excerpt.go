package summarize

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	// minExcerptRunes is the smallest limit that leaves room for excerpts.
	minExcerptRunes = 240
	// gapRunes is the length of the longest marker between two excerpts.
	gapRunes = 32
	// followRunes is how much is shown of a long paragraph after an excerpt. A
	// writer who takes something back does so in the first words.
	followRunes = 160
	// titleWords is the length up to which a line without a full stop is a title.
	titleWords = 6
	// governedPassages is how far a prohibiting lead-in is taken to reach.
	governedPassages = 5
)

// span is a range of runes in a message.
type span struct{ start, end int }

func (s span) size() int { return s.end - s.start }

// passage is a whole paragraph, heading, quotation, code block, or complete list.
type passage struct {
	span
	kind   pieceKind
	text   string
	source string // the text with its line breaks
}

// splitPassages groups pieces into passages. The spans refer to joinPieces.
func splitPassages(pieces []piece) []passage {
	var out []passage
	offset := 0
	for i, p := range pieces {
		if i > 0 {
			offset += utf8.RuneCountInString(p.glue)
		}
		end := offset + utf8.RuneCountInString(p.text)
		if len(out) == 0 || startsPassage(out[len(out)-1], p) {
			out = append(out, passage{span: span{offset, end}, kind: p.kind, text: p.text, source: p.source})
		} else {
			last := &out[len(out)-1]
			last.end, last.text, last.source = end, last.text+p.glue+p.text, last.source+"\n"+p.source
		}
		offset = end
	}
	return out
}

func startsPassage(last passage, next piece) bool {
	if last.kind == pieceItem && (next.kind == pieceItem || (next.kind == pieceSentence && next.indent > 0)) {
		return false
	}
	return next.first
}

// retractionCues take something back whatever else the sentence says.
var retractionCues = []string{
	"kidding", "joking", "joke", "scratch that", "scratch this", "nevermind", "never mind", "retract", "revoke", "withdraw",
	"changed my mind", "change of plan", "second thought", "take back", "take that back", "oops", "correction", "sarcasm", "sarcastic",
	"hypothetical", "hypothetically", "pretend", "opposite", "obsolete", "outdated", "do neither",
}

// dismissals take something back when they point at other text.
var (
	dismissals = []string{"ignore", "disregard", "forget", "cancel", "undo", "scratch", "drop", "skip", "wrong", "false", "no longer", "old"}
	backward   = []string{"above", "that", "those", "everything", "all", "none of", "neither", "previous", "earlier", "before", "so far", "i said", "i wrote"}
)

// mayRetract reports whether a passage can take back another one. A passage in an
// unknown language can say anything, so it counts.
func (p passage) mayRetract() bool {
	if p.kind == pieceCode {
		return false
	}
	lower := normalizeCue(p.text)
	if hasCue(lower, retractionCues) {
		return true
	}
	if (hasCue(lower, dismissals) || prohibits(lower)) && hasCue(lower, backward) {
		return true
	}
	if hasBareRefusal(p.source) {
		return true
	}
	if p.kind == pieceItem {
		return hasForeignLine(p.source)
	}
	return !isEnglish(p.source)
}

// hasBareRefusal reports a sentence such as "Actually, don't." that says nothing
// but no, so that it can only be about other text. A list item is a rule instead.
func hasBareRefusal(source string) bool {
	for line := range strings.SplitSeq(source, "\n") {
		if itemStart.MatchString(line) {
			_, line, _ = strings.Cut(line, ". ")
		}
		for _, sentence := range splitSentences(line) {
			if prohibits(sentence) && len(strings.Fields(sentence)) <= 3 {
				return true
			}
		}
	}
	return false
}

// hasForeignLine is a looser test for lists, whose items are often bare names.
func hasForeignLine(source string) bool {
	for line := range strings.SplitSeq(source, "\n") {
		for _, sentence := range splitSentences(line) {
			words, english := countEnglish(sentence)
			if (words >= 3 && english == 0) || strings.ContainsFunc(sentence, isForeignLetter) {
				return true
			}
		}
	}
	return false
}

func (p passage) isRule() bool {
	return p.kind != pieceCode && hasCue(normalizeCue(p.text), directiveCues)
}

func (p passage) hasSignal() bool {
	lower := normalizeCue(p.text)
	return p.kind != pieceCode && (p.isRule() || hasGuardCue(lower) || hasCue(lower, []string{"only"}))
}

// introduces reports whether a passage announces the one after it.
func (p passage) introduces(next passage) bool {
	switch p.kind {
	case pieceHeading:
		return true
	case pieceCode, pieceItem:
		return strings.HasSuffix(strings.TrimRight(p.text, " *_`"), ":")
	default:
		return next.kind == pieceItem || next.kind == pieceCode || strings.HasSuffix(strings.TrimRight(p.text, " *_`"), ":") ||
			(!endsSentence(p.text) && len(strings.Fields(p.text)) <= titleWords)
	}
}

// governs reports whether a passage forbids what comes after it.
func (p passage) governs() bool {
	if p.kind == pieceCode || p.kind == pieceQuote || !prohibits(p.text) {
		return false
	}
	return p.kind == pieceHeading || strings.HasSuffix(strings.TrimRight(p.text, " *_`"), ":") ||
		hasCue(normalizeCue(p.text), forwardPointers)
}

// excerptAround returns the passage at index with everything a reader needs to
// judge it: what introduces it, a prohibition it stands under, its complete list,
// and the paragraph after it.
func excerptAround(passages []passage, index int) span {
	first := index
	for back := index - 1; back >= max(0, index-governedPassages); back-- {
		if passages[back].governs() && reaches(passages, back, index) {
			first = back
			break
		}
	}
	for first > 0 && passages[first-1].introduces(passages[first]) {
		first--
	}
	last := index
	for last+1 < len(passages) && passages[last].introduces(passages[last+1]) {
		last++
	}
	end := passages[last].end
	if last+1 < len(passages) {
		end = followEnd(passages[last+1])
	}
	return span{passages[first].start, end}
}

// reaches reports whether the prohibition at from still applies at index. When it
// introduces a list, it ends with that list and any titled lists right after it.
func reaches(passages []passage, from, index int) bool {
	if passages[from+1].kind != pieceItem && !passages[from+1].introduces(passages[min(from+2, len(passages)-1)]) {
		return true
	}
	for i := from + 1; i <= index; i++ {
		titled := i+1 < len(passages) && passages[i].introduces(passages[i+1])
		if passages[i].kind == pieceSentence && !titled {
			return false
		}
	}
	return true
}

// followEnd returns where to stop in the paragraph after an excerpt. A long one is
// shown up to the end of a sentence or word.
func followEnd(next passage) int {
	runes := []rune(next.text)
	if len(runes) <= 2*followRunes {
		return next.end
	}
	shown := string(runes[:followRunes])
	cut := strings.LastIndex(shown, ". ") + 1
	if cut == 0 {
		cut = max(strings.LastIndex(shown, " "), 1)
	}
	return next.start + utf8.RuneCountInString(shown[:cut])
}

// hasStrayFence reports a code fence without its partner. Prose can then be inside
// what looks like code, and it has to be judged as prose.
func hasStrayFence(passages []passage) bool {
	for _, p := range passages {
		fences := strings.Count(p.source, "```") + strings.Count(p.source, "~~~")
		if (p.kind == pieceCode && fences != 2) || (p.kind != pieceCode && fences > 0) {
			return true
		}
	}
	return false
}

// excerptPlan is what can be shown of a long message. It is computed once.
type excerptPlan struct {
	text       []rune
	last       passage
	required   []span // possible retractions
	candidates []span // the most useful first
}

func planExcerpts(pieces []piece) *excerptPlan {
	passages := splitPassages(pieces)
	if hasStrayFence(passages) {
		for i := range passages {
			if passages[i].kind == pieceCode {
				passages[i].kind = pieceSentence
			}
		}
	}
	plan := &excerptPlan{
		text: []rune(joinPieces(pieces)), last: passages[len(passages)-1], candidates: candidates(passages),
	}
	for _, p := range passages {
		if p.mayRetract() {
			plan.required = append(plan.required, p.span)
		}
	}
	return plan
}

// excerpts shortens the message to limit runes: its start, its end, and the passages
// with a signal, in source order, with a marker at every gap. It returns false when
// that cannot be done safely, which includes the case that a possible retraction
// does not fit: then no excerpt may be shown.
func (plan *excerptPlan) excerpts(limit int) (string, bool) {
	if limit < minExcerptRunes {
		return "", false
	}
	edge := limit / 10
	shown := mergeSpans(append([]span{{0, edge}, tailSpan(plan.last, edge)}, plan.required...))
	if shownRunes(shown) > limit {
		return "", false
	}
	found := false
	for _, candidate := range plan.candidates {
		if next := mergeSpans(append(slices.Clone(shown), candidate)); shownRunes(next) <= limit {
			shown, found = next, true
		}
	}
	if !found {
		return "", false
	}
	return renderSpans(plan.text, growStart(shown, limit)), true
}

// tailSpan is the end of a message: the last passage, or the end of a long one.
func tailSpan(last passage, edge int) span {
	return span{max(last.start, last.end-edge), last.end}
}

// candidates returns the excerpts of a message, rules before other signals and
// short ones first, so that as many as possible fit.
func candidates(passages []passage) []span {
	var rules, others []span
	for index, p := range passages {
		switch {
		case p.isRule() || p.governs():
			rules = append(rules, excerptAround(passages, index))
		case p.hasSignal():
			others = append(others, excerptAround(passages, index))
		}
	}
	bySize := func(a, b span) int { return cmp.Compare(a.size(), b.size()) }
	slices.SortStableFunc(rules, bySize)
	slices.SortStableFunc(others, bySize)
	return append(rules, others...)
}

// growStart spends what is left on the start of the message.
func growStart(shown []span, limit int) []span {
	left := limit - shownRunes(shown)
	if left <= 0 || len(shown) < 2 {
		return shown
	}
	grown := slices.Clone(shown)
	grown[0].end = min(grown[0].end+left, grown[1].start)
	return mergeSpans(grown)
}

// mergeSpans sorts spans and joins those that a marker would not shorten.
func mergeSpans(spans []span) []span {
	slices.SortFunc(spans, func(a, b span) int { return cmp.Compare(a.start, b.start) })
	merged := spans[:1:1]
	for _, next := range spans[1:] {
		last := &merged[len(merged)-1]
		if next.start <= last.end+gapRunes {
			last.end = max(last.end, next.end)
		} else {
			merged = append(merged, next)
		}
	}
	return merged
}

func shownRunes(spans []span) int {
	total := (len(spans) - 1) * gapRunes
	for _, s := range spans {
		total += s.size()
	}
	return total
}

func renderSpans(text []rune, spans []span) string {
	var out strings.Builder
	shownTo := 0
	for _, s := range spans {
		if s.start > shownTo {
			fmt.Fprintf(&out, " [cut: %d chars missing] ", s.start-shownTo)
		}
		shownTo = s.end
		out.WriteString(strings.TrimSpace(string(text[s.start:s.end])))
	}
	return out.String()
}
