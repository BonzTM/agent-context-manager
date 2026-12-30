package summarize

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// lineMark stands for a line break in a statement, because a summary keeps every
// statement on one line. A break that only wraps a line becomes a space.
const lineMark = " ⏎ "

// longLineRunes is the length from which a line break is taken for a hard wrap.
const longLineRunes = 50

type pieceKind int

const (
	pieceSentence pieceKind = iota
	pieceItem
	pieceQuote
	pieceCode
	pieceHeading
)

// piece is the smallest part of a message that is not split further.
type piece struct {
	kind   pieceKind
	text   string
	source string // the text with its line breaks
	glue   string // what separates it from the piece before it
	indent int    // the level of a heading
	first  bool   // starts a paragraph, list item, quotation, or code block
	spaced bool   // follows a blank line
}

var (
	itemStart    = regexp.MustCompile(`^(?:[-*+•]|\d{1,3}[.)]|[a-zA-Z]\))\s+\S`)
	headingStart = regexp.MustCompile(`^(#{1,6})\s+\S`)
	fenceStart   = regexp.MustCompile("^(```+|~~~+)")
)

// pieceReader splits a message into blocks and the blocks into pieces.
type pieceReader struct {
	pieces []piece
	block  piece // the open block, without its text
	lines  []string
	spaced bool
}

func splitPieces(content string) []piece {
	reader := &pieceReader{}
	lines := strings.Split(content, "\n")
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if fence := fenceStart.FindString(trimmed); fence != "" {
			end := closingFence(lines, i+1, fence)
			reader.addCode(lines[i:end])
			i = end - 1
			continue
		}
		reader.addLine(trimmed, indentOf(lines[i]))
	}
	reader.flush()
	return reader.pieces
}

// closingFence returns the index after the fence that closes a code block, or
// after the last line when none does.
func closingFence(lines []string, from int, fence string) int {
	for i := from; i < len(lines); i++ {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), fence) {
			return i + 1
		}
	}
	return len(lines)
}

func indentOf(line string) int {
	width := 0
	for _, r := range line {
		switch r {
		case ' ':
			width++
		case '\t':
			width += 4
		default:
			return width
		}
	}
	return width
}

func (r *pieceReader) addCode(lines []string) {
	r.flush()
	trimmed := make([]string, len(lines))
	for i, line := range lines {
		trimmed[i] = strings.TrimSpace(line)
	}
	r.pieces = append(r.pieces, piece{kind: pieceCode, text: strings.Join(trimmed, lineMark), source: strings.Join(trimmed, "\n"), glue: " ", first: true, spaced: r.spaced})
	r.spaced = false
}

func (r *pieceReader) addLine(line string, indent int) {
	heading := headingStart.FindStringSubmatch(line)
	quoted := strings.HasPrefix(line, ">")
	switch {
	case line == "":
		r.flush()
		r.spaced = true
	case heading != nil:
		r.open(pieceHeading, len(heading[1]), line)
		r.flush()
	case quoted && r.block.kind == pieceQuote && len(r.lines) > 0:
		r.lines = append(r.lines, line)
	case quoted:
		r.open(pieceQuote, indent, line)
	case itemStart.MatchString(line):
		r.open(pieceItem, indent, line)
	case len(r.lines) > 0 && r.block.kind != pieceQuote:
		r.lines = append(r.lines, line)
	default:
		r.open(pieceSentence, indent, line)
	}
}

func (r *pieceReader) open(kind pieceKind, indent int, line string) {
	r.flush()
	r.block = piece{kind: kind, indent: indent, first: true, spaced: r.spaced, glue: lineMark}
	if kind == pieceItem {
		r.block.glue = " "
	}
	r.lines = append(r.lines, line)
	r.spaced = false
}

func (r *pieceReader) flush() {
	if len(r.lines) == 0 {
		return
	}
	next := r.block
	if next.kind != pieceSentence {
		next.text, next.source = strings.Join(r.lines, " "), strings.Join(r.lines, "\n")
		r.pieces = append(r.pieces, next)
	} else {
		for _, run := range unwrap(r.lines) {
			for _, sentence := range splitSentences(run) {
				next.text, next.source = sentence, sentence
				r.pieces = append(r.pieces, next)
				next.first, next.spaced, next.glue = false, false, " "
			}
			next.glue = lineMark
		}
	}
	r.lines = nil
}

// unwrap joins the lines of a paragraph that continue each other. People also
// write one request per line without punctuation; those lines stay apart.
func unwrap(lines []string) []string {
	runs := []string{lines[0]}
	for i := 1; i < len(lines); i++ {
		last := &runs[len(runs)-1]
		switch {
		case endsSentence(lines[i-1]):
			runs = append(runs, lines[i])
		case continuesLine(lines[i-1], lines[i]):
			*last += " " + lines[i]
		case prohibits(lines[i-1]):
			*last += lineMark + lines[i]
		default:
			runs = append(runs, lines[i])
		}
	}
	return runs
}

func continuesLine(line, next string) bool {
	first, _ := utf8.DecodeRuneInString(next)
	return !unicode.IsUpper(first) || utf8.RuneCountInString(line) >= longLineRunes || danglingWords[lastWord(line)]
}

// danglingWords cannot end a statement.
var danglingWords = wordSet("a an the to of in on at by for from with and or nor but if when that which must should never always not is are be")

func endsSentence(text string) bool {
	return strings.ContainsRune(".!?:;…", lastRune(strings.TrimRight(text, " \t\"'`*_)]”’")))
}

func lastRune(text string) rune {
	r, _ := utf8.DecodeLastRuneInString(text)
	return r
}

// splitSentences cuts text after sentence punctuation that is followed by white
// space and is not inside quotation marks, brackets, or inline code. The pieces
// are substrings of the text.
func splitSentences(text string) []string {
	var out []string
	start := 0
	nesting := newNesting(text)
	for i, r := range text {
		nesting.see(r)
		if !strings.ContainsRune(".!?", r) || nesting.inside() || !strings.HasPrefix(text[i+1:], " ") || endsWithAbbreviation(text[start:i+1]) {
			continue
		}
		out = append(out, strings.TrimSpace(text[start:i+1]))
		start = i + 1
	}
	if rest := strings.TrimSpace(text[start:]); rest != "" {
		out = append(out, rest)
	}
	return out
}

// nesting tracks quotation marks, brackets, and inline code. A mark that has no
// partner in the text is ignored.
type nesting struct {
	pairs  [][2]rune
	closer rune
}

func newNesting(text string) *nesting {
	n := &nesting{}
	for _, pair := range [][2]rune{{'"', '"'}, {'`', '`'}, {'“', '”'}, {'(', ')'}, {'[', ']'}} {
		opened, closed := strings.Count(text, string(pair[0])), strings.Count(text, string(pair[1]))
		if opened == closed && (pair[0] != pair[1] || opened%2 == 0) {
			n.pairs = append(n.pairs, pair)
		}
	}
	return n
}

func (n *nesting) see(r rune) {
	if n.closer != 0 {
		if r == n.closer {
			n.closer = 0
		}
		return
	}
	for _, pair := range n.pairs {
		if r == pair[0] {
			n.closer = pair[1]
		}
	}
}

func (n *nesting) inside() bool { return n.closer != 0 }

// endsWithAbbreviation also covers list numbers such as "1.".
func endsWithAbbreviation(text string) bool {
	lower := strings.ToLower(text)
	for _, abbreviation := range abbreviations {
		if strings.HasSuffix(lower, abbreviation) {
			return true
		}
	}
	return strings.Trim(text, "0123456789. ") == ""
}
