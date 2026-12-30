package store

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// snippetTokens is the length of a full-text snippet, as in acm 1.4.
	snippetTokens = 12
	// snippetLeadTokens is how many words before the first match a snippet shows.
	snippetLeadTokens = 3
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
// function of FTS5 returns NULL there.
func termSnippet(content string, terms map[string]bool) string {
	start, found := snippetStart(content, terms)
	if !found {
		return truncate(content, snippetRunes)
	}
	var out strings.Builder
	if start > 0 {
		out.WriteString("…")
	}
	text, position, count := content[start:], 0, 0
	for word := range tokens(text, terms) {
		out.WriteString(text[position:word.start])
		if word.matched == "" {
			out.WriteString(text[word.start:word.end])
		} else {
			out.WriteString("[" + text[word.start:word.end] + "]")
		}
		position = word.end
		if count++; count == snippetTokens {
			break
		}
	}
	if count < snippetTokens {
		out.WriteString(text[position:]) // only punctuation is left
	} else if position < len(text) {
		out.WriteString("…")
	}
	return out.String()
}

// snippetStart finds the first window of tokens with the most different terms,
// and returns the offset where a snippet that shows it starts.
func snippetStart(content string, terms map[string]bool) (start int, found bool) {
	window := make([]token, 0, snippetTokens)
	best := 0
	for word := range tokens(content, terms) {
		if len(window) == snippetTokens {
			window = append(window[:0], window[1:]...)
		}
		window = append(window, word)
		if word.matched == "" {
			continue // only a match can improve the window
		}
		if score := distinctMatches(window); score > best {
			best, start = score, leadStart(window)
			if best == len(terms) {
				break
			}
		}
	}
	return start, best > 0
}

func distinctMatches(window []token) int {
	seen := make(map[string]bool, len(window))
	for _, word := range window {
		if word.matched != "" {
			seen[word.matched] = true
		}
	}
	return len(seen)
}

// leadStart returns where a snippet of a window begins: up to snippetLeadTokens
// before the first match. The window ends with a match, which must stay inside.
func leadStart(window []token) int {
	first := slices.IndexFunc(window, func(word token) bool { return word.matched != "" })
	return window[max(first-snippetLeadTokens, 0)].start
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
