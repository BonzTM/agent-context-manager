package summarize

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// scope is what a unit still waits for.
type scope int

const (
	scopeNone      scope = iota
	scopeParagraph       // the rest of the paragraph
	scopeBlock           // the next block, whatever it is
	scopeList            // the rest of the list
	scopeSection         // everything up to the next heading
)

// unit is a run of pieces that must stay together, because one of them changes
// what another one means. When in doubt pieces are joined: that costs only
// budget, while a prohibition without its list says the opposite.
type unit struct {
	pieces []piece
	scope  scope
	atomic bool // the decisive part is at the end, so the unit cannot be cut
}

var (
	prohibitions = []string{
		"not", "never", "no", "none", "nothing", "neither", "nor", "without", "avoid", "forbidden", "prohibited",
		"banned", "disallowed", "stop", "refuse", "wrong", "against", "cannot", "don'ts", "out of scope", "deprecated",
	}
	// pointers refer to other text.
	pointers = []string{
		"following", "below", "above", "this", "these", "those", "that", "such", "it", "them", "they", "things",
		"either", "any", "ones", "same",
	}
	// forwardPointers can refer to text that is still to come.
	forwardPointers = []string{"following", "below", "this", "these", "such", "things", "any of", "either", "ones"}
	// dependents open a sentence that qualifies the one before it.
	dependents = wordSet("except excepting excluding unless until but however only instead otherwise and or nor if when while " +
		"because so though although besides apart aside this that these those it they none neither either both all same " +
		"such which where actually wait sorry correction scratch ignore disregard no, yes, not, e.g. i.e. with without even")
	// itemDependents do the same at the start of a list item.
	itemDependents = wordSet("except excepting excluding unless but however otherwise and or nor")
	answers        = wordSet("yes no yep yeah nope correct right wrong exactly ok okay sure both neither either please agreed go not never don't")
)

func wordSet(words string) map[string]bool {
	set := make(map[string]bool)
	for word := range strings.FieldsSeq(words) {
		set[word] = true
	}
	return set
}

// groupPieces joins the pieces of a message into units.
func groupPieces(pieces []piece) []unit {
	var units []unit
	for _, next := range pieces {
		if len(units) == 0 {
			units = append(units, startUnit(next))
			continue
		}
		if start := listToQualify(units, next); start >= 0 {
			units = append(units[:start], mergeUnits(units[start:], next))
			continue
		}
		if current := &units[len(units)-1]; current.takes(next) {
			current.add(next)
			continue
		}
		units = append(units, startUnit(next))
	}
	return units
}

func startUnit(first piece) unit {
	started := unit{pieces: []piece{first}}
	switch {
	case first.kind == pieceHeading && prohibits(first.text):
		started.scope = scopeSection
	case leadsIn(first):
		started.scope = scopeBlock
	}
	return started
}

// leadsIn reports whether a piece says something about the text after it.
func leadsIn(p piece) bool {
	if p.kind == pieceCode || p.kind == pieceQuote {
		return false
	}
	text := strings.TrimRight(p.text, " *_`")
	return strings.HasSuffix(text, ":") || (p.kind == pieceSentence && prohibits(text) && hasCue(normalizeCue(text), forwardPointers))
}

func (u *unit) last() piece { return u.pieces[len(u.pieces)-1] }

// takes reports whether next belongs to the unit.
func (u *unit) takes(next piece) bool {
	last := u.last()
	if next.kind == pieceHeading {
		return u.scope == scopeSection && next.indent > u.pieces[0].indent
	}
	if next.kind == pieceCode || u.scope == scopeSection || u.scope == scopeBlock {
		return true
	}
	if u.scope == scopeList && (next.kind == pieceItem || next.indent > 0) {
		return true
	}
	switch next.kind {
	case pieceItem:
		return u.takesItem(next, last)
	case pieceQuote:
		return last.kind == pieceQuote
	default:
		return u.takesSentence(next, last)
	}
}

func (u *unit) takesItem(next, last piece) bool {
	if last.kind == pieceSentence && u.pieces[0].kind != pieceItem {
		return !endsSentence(last.text) || (!next.spaced && prohibits(last.text))
	}
	return next.indent > u.pieces[0].indent || itemDependents[firstWord(itemText(next.text))]
}

func (u *unit) takesSentence(next, last piece) bool {
	first, _ := utf8.DecodeRuneInString(next.text)
	switch {
	case last.kind == pieceQuote, dependents[firstWord(next.text)]:
		return true
	case last.kind == pieceItem && next.indent > u.pieces[0].indent:
		return true
	case last.kind == pieceCode && unicode.IsLower(first):
		return true
	case next.first:
		return false
	default:
		return u.scope == scopeParagraph || isFragment(next.text) || isFragment(last.text) ||
			(isQuestion(last.text) && !isQuestion(next.text))
	}
}

func (u *unit) add(next piece) {
	u.pieces = append(u.pieces, next)
	switch {
	case u.scope == scopeSection:
	case next.kind == pieceItem && u.pieces[0].kind != pieceItem:
		u.scope = scopeList
	case u.scope == scopeList && next.indent > 0:
	case leadsIn(next):
		u.scope = scopeBlock
	case next.kind == pieceSentence && (u.scope == scopeBlock || u.scope == scopeParagraph):
		u.scope = scopeParagraph
	default:
		u.scope = scopeNone
	}
}

// listToQualify returns the first unit of a list that next speaks about ("None of
// these are allowed."), or -1.
func listToQualify(units []unit, next piece) int {
	if next.kind != pieceSentence || next.indent > 0 || !prohibits(next.text) || !hasCue(normalizeCue(next.text), pointers) {
		return -1
	}
	start := len(units)
	for start > 0 && units[start-1].pieces[0].kind == pieceItem {
		start--
	}
	if start == len(units) {
		return -1
	}
	return start
}

func mergeUnits(units []unit, next piece) unit {
	merged := unit{atomic: true}
	for _, item := range units {
		merged.pieces = append(merged.pieces, item.pieces...)
	}
	merged.pieces = append(merged.pieces, next)
	return merged
}

// isFragment reports whether a sentence is too short to stand alone: a single
// word, or a few words that negate or point to something.
func isFragment(text string) bool {
	lower := normalizeCue(text)
	words := len(strings.Fields(text))
	return words <= 1 || (words <= 3 && (prohibits(text) || hasCue(lower, pointers) || hasCue(lower, []string{"kidding"})))
}

func prohibits(text string) bool {
	lower := normalizeCue(text)
	return strings.Contains(lower, "n't") || hasCue(lower, prohibitions)
}

func firstWord(text string) string {
	fields := strings.Fields(normalizeCue(strings.TrimLeft(text, " (-–—…*_\"'")))
	if len(fields) == 0 {
		return ""
	}
	word := fields[0]
	if dependents[word] {
		return word
	}
	return strings.TrimRight(word, ",.!;:")
}

func lastWord(text string) string {
	fields := strings.Fields(normalizeCue(text))
	if len(fields) == 0 {
		return ""
	}
	return fields[len(fields)-1]
}

func itemText(text string) string {
	_, rest, _ := strings.Cut(text, " ")
	return strings.TrimSpace(rest)
}

func joinPieces(pieces []piece) string {
	var text strings.Builder
	for i, p := range pieces {
		if i > 0 {
			text.WriteString(p.glue)
		}
		text.WriteString(p.text)
	}
	return text.String()
}

// split returns the lead-in of a unit and its list items, each with the pieces
// that belong to it. Without a lead-in there are no items.
func (u *unit) split() (lead string, items []string) {
	var starts []int
	for i, p := range u.pieces {
		if p.kind == pieceItem {
			starts = append(starts, i)
		}
	}
	if len(starts) == 0 || starts[0] == 0 {
		return "", nil
	}
	for i, start := range starts {
		end := len(u.pieces)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		items = append(items, joinPieces(u.pieces[start:end]))
	}
	return joinPieces(u.pieces[:starts[0]]), items
}
