package summarize

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// Grouping dependent text is a heuristic, and a heuristic for language always has
// gaps. The guard makes a gap harmless: a message that could change the meaning of
// one of its own sentences is not taken apart at all. It stays one block under the
// speaker's plain name, so that no line of a summary states as a rule what the
// message forbids, limits, or takes back.

// guardCues are words that can turn the meaning of other text in the message.
var guardCues = append([]string{
	// negation and prohibition
	"dont", "cant", "wont", "shouldnt", "mustnt", "refrain", "forbid", "forbids", "prohibit", "prohibits", "ban", "bans",
	"disallow", "off limits", "off-limits", "taboo", "hardly", "rarely", "zero", "instead of", "rather than", "nobody", "nowhere",
	// limits
	"except", "excepting", "exception", "exceptions", "excluding", "unless", "until", "only if", "only when", "apart from", "aside from",
	// retraction and doubt about what was said
	"kidding", "joking", "joke", "scratch", "ignore", "disregard", "forget", "retract", "revoke", "cancel", "withdraw", "undo",
	"nevermind", "changed my mind", "second thought", "oops", "correction", "sarcasm", "sarcastic", "hypothetical", "hypothetically",
	"pretend", "suppose", "opposite", "reverse", "used to", "no longer", "obsolete", "outdated",
	// judgement of what follows or precedes
	"bad", "mistake", "mistakes", "dangerous", "harmful", "illegal", "unacceptable", "false", "untrue",
}, prohibitions...)

// describeGuarded returns the whole message as one unlabeled statement when it
// must not be taken apart, and false when its sentences may be judged one by one.
// A message without any English rule word ranks below the rules, so that text in an
// unknown language or plain chatter does not crowd them out.
func describeGuarded(role core.Role, content string, pieces []piece) (statement, bool) {
	if role == core.RoleAssistant || len(pieces) == 0 || !needsGuard(content, pieces) {
		return statement{}, false
	}
	lower := normalizeCue(content)
	kind := kindInstruction
	rule := hasGuardCue(lower) || hasCue(lower, directiveCues)
	if rule {
		kind = kindDirective
	}
	return statement{
		kind: kind, label: string(role), guarded: true, rule: rule,
		pieces: pieces, text: joinPieces(pieces), asks: isQuestion(pieces[len(pieces)-1].text),
	}, true
}

func isGuarded(source core.SummarySource) bool {
	if source.Role == core.RoleTool {
		return false
	}
	_, guarded := describeGuarded(source.Role, source.Content, splitPieces(source.Content))
	return guarded
}

func needsGuard(content string, pieces []piece) bool {
	return hasGuardCue(normalizeCue(content)) || hasOpenLeadIn(pieces) || !isEnglish(content)
}

func hasGuardCue(lower string) bool {
	return strings.Contains(lower, "n't") || hasCue(lower, guardCues)
}

// hasOpenLeadIn reports whether some part of a message can govern another part
// by its position alone: words before a colon, a heading, a quotation, or
// prose next to a list or a code block. Whatever such text says, it is not judged by its words.
func hasOpenLeadIn(pieces []piece) bool {
	prose, governed := false, false
	for _, p := range pieces {
		switch p.kind {
		case pieceItem:
			governed = true
		case pieceSentence:
			prose = true
		case pieceHeading, pieceQuote:
			return true
		case pieceCode:
			governed = true
			continue
		}
		if strings.Contains(strings.TrimRight(p.text, " *_`")+" ", ": ") {
			return true
		}
	}
	return prose && governed
}

// englishWords recognize English text. The labels understand no other language.
// Words that are also common in another language written in Latin letters ("die",
// "also", "in", "me") are left out.
var englishWords = wordSet("the and of to is are was were be been this that these those it its you your we our they their he she i my " +
	"with for from by on at as or if then than when where which who what why how there here have has had do does did will would " +
	"can could should must may might shall not all any each every some more most other only just always never please let us " +
	"use add fix run make keep write read update delete remove change move rename create build test tests check show look see " +
	"put set get take give go start stop open close call find follow prefer avoid merge push commit deploy release install " +
	"working work file files code change changes step next first last new old after before again about into out up down " +
	"thanks thank great good nice ok okay yes")

func isPlainWord(text string) bool {
	return text != "" && !strings.ContainsFunc(text, func(r rune) bool { return r != '\'' && !unicode.IsLetter(r) })
}

// isEnglish reports whether every line and sentence holds an English word, one word
// in six of the message is one, and no letter is from another script. Lines count
// on their own, because a line break can separate two languages. A line of names
// only is taken for a foreign one, which costs no more than its label.
func isEnglish(content string) bool {
	words, english, fence := 0, 0, ""
	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSpace(line)
		if mark := fenceStart.FindString(line); mark != "" || fence != "" {
			if fence == "" {
				fence = mark
			} else if strings.HasPrefix(line, fence) {
				fence = ""
			}
			continue
		}
		for _, sentence := range splitSentences(line) {
			sentenceWords, sentenceEnglish := countEnglish(sentence)
			if (sentenceWords > 0 && sentenceEnglish == 0) || strings.ContainsFunc(sentence, isForeignLetter) {
				return false
			}
			words += sentenceWords
			english += sentenceEnglish
		}
	}
	return english > 0 && english*6 >= words
}

func isForeignLetter(r rune) bool { return unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) }

// countEnglish counts the plain words of text, without code, numbers, and paths.
func countEnglish(text string) (words, english int) {
	for field := range strings.FieldsSeq(normalizeCue(text)) {
		field = strings.TrimFunc(field, func(r rune) bool { return !unicode.IsLetter(r) && !strings.ContainsRune("_/`", r) })
		if !isPlainWord(field) {
			continue
		}
		words++
		if englishWords[field] {
			english++
		}
	}
	return words, english
}

// shorten cuts a guarded message to limit runes. It keeps the start, the end, and
// excerpts around rules and limits, or only the start and the end when excerpts do
// not fit. The label and every gap say how much is missing.
func (s statement) shorten(limit int) statement {
	if s.plan == nil {
		if utf8.RuneCountInString(s.text) <= limit {
			return s
		}
		s.plan = planExcerpts(s.pieces)
	}
	runes := s.plan.text
	if len(runes) <= limit {
		s.text, s.cut = string(runes), ""
		return s
	}
	text, ok := s.plan.excerpts(limit)
	if !ok {
		room := max(limit-gapRunes, 3)
		head := room * 2 / 3
		text = renderSpans(runes, []span{{0, head}, {len(runes) - (room - head), len(runes)}})
	}
	s.text = text
	s.cut = fmt.Sprintf("[cut: parts of %d chars]", len(runes))
	return s
}
