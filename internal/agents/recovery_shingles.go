package agents

import (
	"hash/fnv"
	"strings"
	"unicode"
)

const (
	shingleTokens = 8
	// repeatShare is the share of an item's shingles in known text at which the
	// item adds nothing.
	repeatShare       = 0.8
	maxReferenceBytes = 64 << 10
	maxItemBytes      = 8 << 10
)

// reference is known text, prepared for comparison.
type reference struct {
	shingles map[uint64]struct{}
	words    string // normalized tokens between single spaces
}

func newReferences(texts []string) []reference {
	references := make([]reference, 0, len(texts))
	for _, text := range texts {
		if tokens := normalizedTokens(text, maxReferenceBytes); len(tokens) > 0 {
			references = append(references, reference{shingles: shingles(tokens), words: spaced(tokens)})
		}
	}
	return references
}

// repeats reports whether one of the references already holds the item. The
// measure is asymmetric: a short item inside a long summary is a repeat.
func repeats(item string, references []reference) bool {
	tokens := normalizedTokens(item, maxItemBytes)
	if len(tokens) == 0 {
		return true // nothing to say
	}
	own, words := shingles(tokens), spaced(tokens)
	for _, known := range references {
		if len(own) == 0 {
			if strings.Contains(known.words, words) {
				return true
			}
			continue
		}
		shared := 0
		for shingle := range own {
			if _, ok := known.shingles[shingle]; ok {
				shared++
			}
		}
		if float64(shared) >= repeatShare*float64(len(own)) {
			return true
		}
	}
	return false
}

func normalizedTokens(text string, maxBytes int) []string {
	if len(text) > maxBytes {
		text = strings.ToValidUTF8(text[:maxBytes], "")
	}
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

func spaced(tokens []string) string { return " " + strings.Join(tokens, " ") + " " }

// shingles hashes every run of shingleTokens tokens.
func shingles(tokens []string) map[uint64]struct{} {
	set := make(map[uint64]struct{}, max(len(tokens)-shingleTokens+1, 0))
	for start := 0; start+shingleTokens <= len(tokens); start++ {
		hash := fnv.New64a()
		// Writing to a hash never fails.
		_, _ = hash.Write([]byte(strings.Join(tokens[start:start+shingleTokens], " ")))
		set[hash.Sum64()] = struct{}{}
	}
	return set
}
