package agents

import (
	"cmp"
	"math"
	"math/bits"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bonztm/agent-context-manager/internal/core"
)

const (
	maxRecallTerms       = 12
	maxRecallIdentifiers = 4
	minIdentifierRunes   = 4
	maxIdentifierParts   = 12
	// maxPromptBytes bounds the text that is searched for terms. A prompt states
	// its subject early; what follows is usually pasted material.
	maxPromptBytes = 16 << 10
	// maxPostings bounds the index entries that a search reads, and with them its
	// time in a large history.
	maxPostings = 6_000
)

// RecallQuery is what a prompt asks the history for.
type RecallQuery struct {
	terms       []string
	identifiers []identifier
	// weights holds the inverse document frequency of each term, and total their
	// sum.
	weights     []float64
	total       float64
	frequencies []int64
	// asked marks the terms of the questions in the prompt, and askedTotal is their
	// weight. Zero means that there is no question with enough terms.
	asked      uint64
	askedTotal float64
}

// identifier is a name such as import_cursor_v3 or OPS-20418. The tokenizer splits
// it, so a match needs all parts next to each other.
type identifier struct {
	text  string
	parts []string
}

// NewRecallQuery extracts the terms and identifiers of a prompt.
func NewRecallQuery(prompt string) RecallQuery {
	if len(prompt) > maxPromptBytes {
		prompt = strings.ToValidUTF8(prompt[:maxPromptBytes], "")
	}
	query := RecallQuery{terms: recallTerms(prompt), identifiers: recallIdentifiers(prompt)}
	query.asked = query.termsOf(questionsIn(prompt))
	return query
}

func (q RecallQuery) termsOf(text string) uint64 {
	var set uint64
	for word := range core.Words(text) {
		if at := slices.Index(q.terms, word.Folded); at >= 0 {
			set |= 1 << at
		}
	}
	return set
}

// questionsIn returns the sentences that end with a question mark. The sentences
// around a question describe the work of the user, not what the user looks for.
func questionsIn(prompt string) string {
	var questions strings.Builder
	start := 0
	for at := 1; at <= len(prompt); at++ {
		if at < len(prompt) && !startsSentence(prompt, at) {
			continue
		}
		if sentence := strings.TrimSpace(prompt[start:at]); strings.HasSuffix(sentence, "?") {
			questions.WriteString(sentence + " ")
		}
		start = at
	}
	return questions.String()
}

// Empty reports whether the prompt is too vague to search for.
func (q RecallQuery) Empty() bool { return len(q.terms) < 2 && len(q.identifiers) == 0 }

// RecallTerms extracts a bounded set of useful search terms from a prompt. A
// prompt with fewer than two of them produces none.
func RecallTerms(prompt string) []string {
	if terms := recallTerms(prompt); len(terms) >= 2 {
		return terms
	}
	return nil
}

func recallTerms(prompt string) []string {
	terms := make([]string, 0, maxRecallTerms)
	for word := range core.Words(prompt) {
		if !useRecallTerm(word.Folded) || slices.Contains(terms, word.Folded) {
			continue
		}
		if terms = append(terms, word.Folded); len(terms) == maxRecallTerms {
			break
		}
	}
	return terms
}

func recallIdentifiers(prompt string) []identifier {
	var found []identifier
	for field := range strings.FieldsSeq(prompt) {
		text := strings.TrimFunc(field, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
		if !isIdentifier(text) {
			continue
		}
		var parts []string
		for word := range core.Words(text) {
			parts = append(parts, word.Folded)
		}
		if len(parts) > maxIdentifierParts || slices.ContainsFunc(found, func(known identifier) bool { return slices.Equal(known.parts, parts) }) {
			continue
		}
		if found = append(found, identifier{text: text, parts: parts}); len(found) == maxRecallIdentifiers {
			break
		}
	}
	return found
}

// isIdentifier accepts names that ordinary prose does not contain. A hyphen or a
// slash between plain words ("follow-up", "and/or") is prose, and so is a number
// without a letter, such as a year.
func isIdentifier(text string) bool {
	if utf8.RuneCountInString(text) < minIdentifierRunes || strings.Contains(text, "://") {
		return false
	}
	var letter, digit, inner bool
	previous := ' '
	slashes := 0
	for _, r := range text {
		letter = letter || unicode.IsLetter(r)
		digit = digit || unicode.IsNumber(r)
		inner = inner || r == '_' || r == '.' || (unicode.IsUpper(r) && unicode.IsLower(previous))
		if r == '/' {
			slashes++
		}
		previous = r
	}
	return letter && (digit || inner || slashes > 1)
}

// searchTerms returns the distinct words whose frequency the ranking needs.
func (q RecallQuery) searchTerms() []string {
	terms := slices.Clone(q.terms)
	for _, name := range q.identifiers {
		terms = append(terms, name.text)
	}
	return terms
}

// weigh returns the query with its weights. own is the number of counted messages that are the
// prompt itself, which holds every term.
func (q RecallQuery) weigh(stats core.TermStats, own int64) RecallQuery {
	documents := max(stats.Documents-own, 0)
	q.weights, q.total, q.askedTotal = make([]float64, len(q.terms)), 0, 0
	q.frequencies = make([]int64, len(q.terms))
	for i, term := range q.terms {
		frequency := max(stats.Frequency[term]-own, 0)
		q.frequencies[i] = frequency
		q.weights[i] = inverseFrequency(documents, frequency)
		if frequency == 0 {
			q.weights[i] *= absentFactor
		}
		q.total += q.weights[i]
		if q.asked&(1<<i) != 0 {
			q.askedTotal += q.weights[i]
		}
	}
	if bits.OnesCount64(q.asked) < minRecallTerms {
		q.askedTotal = 0
	}
	q.identifiers = slices.DeleteFunc(slices.Clone(q.identifiers), func(name identifier) bool {
		frequency := stats.Frequency[name.text] - own
		return frequency < 1 || frequency > maxRareMessages
	})
	return q
}

// inverseFrequency is the term weight of BM25 with a positive floor, as Lucene
// uses it: ln(1 + (N - df + 0.5) / (df + 0.5)).
func inverseFrequency(documents, frequency int64) float64 {
	frequency = min(frequency, documents)
	return math.Log(1 + (float64(documents-frequency)+0.5)/(float64(frequency)+0.5))
}

// searchText returns the words to search for, the rarest first. It leaves out the
// most common ones that cannot carry an item over the relevance floor, and then
// everything beyond maxPostings. Common words cost the most time and say least.
func (q RecallQuery) searchText() string {
	order := make([]int, len(q.terms))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(q.frequencies[a], q.frequencies[b]) })
	spare := minRecallCoverage * q.total
	if q.askedTotal > 0 {
		spare = minRecallCoverage * q.askedTotal
	}
	for len(order) > 1 && q.weights[order[len(order)-1]] < spare {
		spare -= q.weights[order[len(order)-1]]
		order = order[:len(order)-1]
	}
	var words []string
	postings := int64(0)
	for _, i := range order {
		if postings += q.frequencies[i]; postings > maxPostings && len(words) > 0 {
			break
		}
		words = append(words, q.terms[i])
	}
	for _, name := range q.identifiers {
		words = append(words, name.parts...)
	}
	return strings.Join(words, " ")
}

func useRecallTerm(term string) bool {
	if utf8.RuneCountInString(term) < 3 {
		return slices.Contains([]string{"go", "db", "ci", "ui", "pr"}, term)
	}
	return !recallStopwords[term]
}

// recallStopwords are English function words and the filler of requests. The word
// list of Snowball (https://snowballstem.org/algorithms/english/stop.txt) is the
// base; a contraction is stored without its apostrophe parts.
var recallStopwords = wordSet(`
about above after again against all also and any are aren because been before being below between both but can
cannot could couldn did didn does doesn doing don down during each few for from further had hadn has hasn have
haven having her here hers herself him himself his how into isn its itself just let more most mustn myself nor
not now off once only other ought our ours ourselves out over own same shan she should shouldn some such than
that the their theirs them themselves then there these they this those through too under until very was wasn
were weren what when where which while who whom why will with won would wouldn yes you your yours yourself
yourselves back explain fix like okay please pick thanks want use used using make may might must shall
get got still yet ever`)

func wordSet(words string) map[string]bool {
	set := make(map[string]bool)
	for word := range strings.FieldsSeq(words) {
		set[word] = true
	}
	return set
}
