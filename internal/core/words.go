package core

import (
	"iter"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Word is one word of a text. Start and End are byte offsets.
type Word struct {
	Start, End int
	Folded     string
}

// Words yields the words of text as the unicode61 tokenizer of FTS5 splits them,
// so that Go code and the full-text index agree on what a word is.
func Words(text string) iter.Seq[Word] {
	return func(yield func(Word) bool) {
		start := -1
		for index, r := range text {
			if isWordRune(r) || (start >= 0 && isCombining(r)) {
				if start < 0 {
					start = index
				}
				continue
			}
			if start >= 0 {
				if !yield(Word{Start: start, End: index, Folded: FoldWord(text[start:index])}) {
					return
				}
				start = -1
			}
		}
		if start >= 0 {
			yield(Word{Start: start, End: len(text), Folded: FoldWord(text[start:])})
		}
	}
}

// isWordRune follows the default categories of unicode61: L*, N* and Co.
func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Co, r)
}

func isCombining(r rune) bool { return r >= 0x0300 && r <= 0x036F }

// FoldWord folds case and the diacritics of Latin letters, as unicode61 does. A
// letter outside the table keeps its mark.
func FoldWord(word string) string {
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
