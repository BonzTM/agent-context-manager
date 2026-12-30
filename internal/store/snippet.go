package store

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// snippetTokens is the length of a full-text snippet, as in acm 1.4.
	snippetTokens = 12
	// snippetRunes bounds a snippet that is cut by length instead of by token.
	snippetRunes = 200
	// snippetLead is the text shown before a substring match.
	snippetLead = 60
)

// token is one word of a text, as the unicode61 tokenizer of FTS5 splits it.
type token struct {
	start, end int
	matched    string // the query term, or ""
}

// searchTerms returns the folded query terms.
func searchTerms(text string) map[string]bool {
	terms := make(map[string]bool)
	for _, field := range searchFields(text) {
		terms[foldTerm(field)] = true
	}
	return terms
}

// termSnippet returns the part of content that holds the most different terms,
// with each match in brackets. A contentless index has no text, so the snippet()
// function of FTS5 returns NULL there. This function chooses the same window
// (fts5SnippetFunction in https://sqlite.org/src/file?name=ext/fts5/fts5_aux.c).
func termSnippet(content string, terms map[string]bool) string {
	found := scanMatches(content, terms)
	if len(found.matches) == 0 {
		return truncate(content, snippetRunes)
	}
	start := found.bestStart()
	var out strings.Builder
	index, position := 0, 0
	for word := range tokens(content, terms) {
		if index == start && start > 0 {
			out.WriteString("…")
			position = word.start
		}
		if index >= start {
			out.WriteString(content[position:word.start] + bracketed(content, word))
			position = word.end
		}
		if index++; index == start+snippetTokens {
			break
		}
	}
	if start+snippetTokens >= found.count {
		out.WriteString(content[position:])
	} else {
		out.WriteString("…")
	}
	return out.String()
}

func bracketed(content string, word token) string {
	if word.matched == "" {
		return content[word.start:word.end]
	}
	return "[" + content[word.start:word.end] + "]"
}

// match is a query term at a token position.
type match struct {
	position int
	term     string
}

// matchScan is what one pass over a text finds, in token positions.
type matchScan struct {
	matches   []match
	sentences []int // tokens that start the text or follow "." or ":" and a space
	count     int
}

func scanMatches(content string, terms map[string]bool) matchScan {
	var found matchScan
	for word := range tokens(content, terms) {
		if found.count == 0 || startsSentence(content[:word.start]) {
			found.sentences = append(found.sentences, found.count)
		}
		if word.matched != "" {
			found.matches = append(found.matches, match{position: found.count, term: word.matched})
		}
		found.count++
	}
	return found
}

// startsSentence needs white space after the mark, so "1.5" is not two sentences.
func startsSentence(before string) bool {
	text := strings.TrimRight(before, " \t\r\n")
	return len(text) < len(before) && (strings.HasSuffix(text, ".") || strings.HasSuffix(text, ":"))
}

// Scores of FTS5: a new term outweighs everything, and a window that starts a
// sentence beats one that does not.
const (
	newTermScore       = 1000
	textStartScore     = 120
	sentenceStartScore = 100
)

// bestStart returns the first token of the window with the best score.
func (m matchScan) bestStart() int {
	best, start, sentence := 0, 0, 0
	for index, instance := range m.matches {
		score, last := m.windowScore(index, instance.position)
		if score > best {
			best, start = score, m.centered(instance.position, last)
		}
		for sentence+1 < len(m.sentences) && m.sentences[sentence+1] <= instance.position {
			sentence++
		}
		opening := m.sentences[sentence]
		if m.count <= snippetTokens || opening >= instance.position {
			continue
		}
		first := sort.Search(len(m.matches), func(i int) bool { return m.matches[i].position >= opening })
		score, _ = m.windowScore(first, opening)
		if opening == 0 {
			score += textStartScore
		} else {
			score += sentenceStartScore
		}
		if score > best {
			best, start = score, opening
		}
	}
	return start
}

// windowScore scores the window that starts at a token. first is the index of its
// first match. last is the position of its last match.
func (m matchScan) windowScore(first, start int) (score, last int) {
	seen := make(map[string]bool, snippetTokens)
	for _, instance := range m.matches[first:] {
		if instance.position >= start+snippetTokens {
			break
		}
		if seen[instance.term] {
			score++
		} else {
			score += newTermScore
		}
		seen[instance.term] = true
		last = instance.position
	}
	return score, last
}

// centered places the matches in the middle of the window.
func (m matchScan) centered(first, last int) int {
	start := first - (snippetTokens-(last+1-first))/2
	return max(min(start, m.count-snippetTokens), 0)
}

// tokens yields the words of text in order.
func tokens(text string, terms map[string]bool) func(yield func(token) bool) {
	return func(yield func(token) bool) {
		start := -1
		emit := func(end int) bool {
			word := token{start: start, end: end}
			start = -1
			if folded := foldTerm(text[word.start:end]); terms[folded] {
				word.matched = folded
			}
			return yield(word)
		}
		for index, r := range text {
			switch {
			case isTokenRune(r) || (start >= 0 && isCombining(r)):
				if start < 0 {
					start = index
				}
			case start >= 0:
				if !emit(index) {
					return
				}
			}
		}
		if start >= 0 {
			emit(len(text))
		}
	}
}

// isTokenRune follows the default categories of unicode61: L*, N* and Co.
func isTokenRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Co, r)
}

func isCombining(r rune) bool { return r >= 0x0300 && r <= 0x036F }

// foldTerm folds case and the diacritics of Latin letters, as unicode61 does. A
// letter outside the table only costs a highlight, never a hit.
func foldTerm(word string) string {
	return strings.Map(func(r rune) rune {
		if r < utf8.RuneSelf {
			return unicode.ToLower(r)
		}
		if isCombining(r) {
			return -1
		}
		r = unicode.ToLower(r)
		if base, ok := latinBase[r]; ok {
			return base
		}
		return r
	}, word)
}

// latinBase maps the accented letters of Latin-1 and Latin Extended-A.
var latinBase = foldTable(map[rune]string{
	'a': "àáâãäåāăą", 'c': "çćĉċč", 'd': "ď", 'e': "èéêëēĕėęě", 'g': "ĝğġģ", 'h': "ĥ",
	'i': "ìíîïĩīĭį", 'j': "ĵ", 'k': "ķ", 'l': "ĺļľ", 'n': "ñńņň", 'o': "òóôõöōŏő",
	'r': "ŕŗř", 's': "śŝşš", 't': "ţť", 'u': "ùúûüũūŭůűų", 'w': "ŵ", 'y': "ýÿŷ", 'z': "źżž",
})

func foldTable(groups map[rune]string) map[rune]rune {
	table := make(map[rune]rune)
	for base, accented := range groups {
		for _, r := range accented {
			table[r] = base
		}
	}
	return table
}

// substringSnippet shows the text around the first match of a literal search.
func substringSnippet(content, needle string) string {
	at := strings.Index(asciiLower(content), asciiLower(needle))
	if at < 0 {
		return truncate(content, snippetRunes)
	}
	start := at
	for range snippetLead {
		if start == 0 {
			break
		}
		_, size := utf8.DecodeLastRuneInString(content[:start])
		start -= size
	}
	if start == 0 {
		return truncate(content, snippetRunes)
	}
	return "…" + truncate(content[start:], snippetRunes)
}

// asciiLower folds like lower() in SQLite, and keeps every byte position.
func asciiLower(text string) string {
	folded := []byte(text)
	for index, b := range folded {
		if b >= 'A' && b <= 'Z' {
			folded[index] = b + 'a' - 'A'
		}
	}
	return string(folded)
}

func truncate(s string, limit int) string {
	count := 0
	for index := range s {
		if count == limit {
			return s[:index] + "…"
		}
		count++
	}
	return s
}
