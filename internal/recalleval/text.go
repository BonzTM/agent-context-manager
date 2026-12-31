package recalleval

import (
	"hash/fnv"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// minRun is the shortest shared run of words that names a source. The snippets
// of acm 1.4.0 have 12 words; a shorter run is often ordinary phrasing.
const minRun = 5

// escapes matches JSON escapes. Tool output is stored as JSON and can be shown
// raw, decoded or encoded a second time.
var escapes = regexp.MustCompile(`\\+(?:[nrt]|u[0-9a-fA-F]{4})`)

// words reduces text to lower-case words. Case, punctuation, search highlights,
// line breaks and JSON escapes therefore never influence a match.
func words(text string) []string {
	return strings.FieldsFunc(strings.ToLower(escapes.ReplaceAllString(text, " ")), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
}

// itemDate matches the date in the header of a recalled item. acm writes it, so it
// is no text of a message.
var itemDate = regexp.MustCompile(`(\[acm (?:describe|expand) [^\]\n]*), \d{4}-\d{2}-\d{2}\]`)

// deliveredWords returns the words of injected text without the dates that acm
// adds. With them, the result depends on the day: on the 31st, the date and the
// start of an item could match a message that contains the number 31.
func deliveredWords(text string) []string {
	return words(itemDate.ReplaceAllString(text, "$1]"))
}

func containsRun(text, run []string) bool {
	for start := 0; len(run) > 0 && start+len(run) <= len(text); start++ {
		if slices.Equal(text[start:start+len(run)], run) {
			return true
		}
	}
	return false
}

// showsFact reports whether every phrase of a fact appears in the text.
func showsFact(text, phrases []string) bool {
	for _, phrase := range phrases {
		if !containsRun(text, words(phrase)) {
			return false
		}
	}
	return len(phrases) > 0
}

func runKey(run []string) uint64 {
	hash := fnv.New64a()
	for _, word := range run {
		// A hash never returns a write error (hash.Hash).
		_, _ = hash.Write([]byte(word + "\x00"))
	}
	return hash.Sum64()
}

type position struct{ message, offset int }

// sourceIndex finds the messages that a piece of injected text came from.
type sourceIndex struct {
	texts [][]string
	runs  map[uint64][]position
}

func newSourceIndex(messages []Message) *sourceIndex {
	index := &sourceIndex{texts: make([][]string, len(messages)), runs: make(map[uint64][]position)}
	for m, message := range messages {
		index.texts[m] = words(message.Text)
		for offset := 0; offset+minRun <= len(index.texts[m]); offset++ {
			key := runKey(index.texts[m][offset : offset+minRun])
			index.runs[key] = append(index.runs[key], position{message: m, offset: offset})
		}
	}
	return index
}

// unit is one injected item: all text of one delivery that has the same source.
type unit struct {
	source int
	words  []string
}

// units splits injected text by source. It walks the text and takes the longest
// run that a message before limit contains. When a live and an older message
// contain the same run, the older one wins: a build that filters by message
// cannot know that two messages share a sentence. A probe names the live facts
// for which that is not good enough.
func (index *sourceIndex) units(text []string, limit int, live map[int]bool) []unit {
	var out []unit
	for start := 0; start+minRun <= len(text); {
		source, length := index.longest(text[start:], limit, live)
		if length == 0 {
			start++
			continue
		}
		run := text[start : start+length]
		if at := slices.IndexFunc(out, func(u unit) bool { return u.source == source }); at >= 0 {
			out[at].words = append(out[at].words, run...)
		} else {
			out = append(out, unit{source: source, words: slices.Clone(run)})
		}
		start += length
	}
	return out
}

func (index *sourceIndex) longest(text []string, limit int, live map[int]bool) (source, length int) {
	for _, at := range index.runs[runKey(text[:minRun])] {
		if at.message >= limit {
			continue
		}
		shared := sharedPrefix(text, index.texts[at.message][at.offset:])
		if shared > length || (shared == length && shared > 0 && live[source] && !live[at.message]) {
			source, length = at.message, shared
		}
	}
	if length < minRun {
		return 0, 0
	}
	return source, length
}

func sharedPrefix(a, b []string) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

// repeatShare is the part of a unit that must have been shown before.
const repeatShare = 0.6

// shownRuns remembers which text of each source a context window has received.
// Another part of the same message is new, and so is a similar text of another
// message.
type shownRuns map[int]map[uint64]bool

func (shown shownRuns) add(item unit) {
	if shown[item.source] == nil {
		shown[item.source] = make(map[uint64]bool)
	}
	for start := 0; start+minRun <= len(item.words); start++ {
		shown[item.source][runKey(item.words[start:start+minRun])] = true
	}
}

func (shown shownRuns) repeats(item unit) bool {
	total, seen := 0, 0
	for start := 0; start+minRun <= len(item.words); start++ {
		total++
		if shown[item.source][runKey(item.words[start:start+minRun])] {
			seen++
		}
	}
	return total > 0 && float64(seen) >= repeatShare*float64(total)
}
