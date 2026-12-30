package summarize

import (
	"cmp"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// statementKind orders statements by how much a reader loses when one is
// missing. Lower kinds are kept first.
type statementKind int

const (
	kindDirective   statementKind = iota // explicit user rule, or a user message kept whole
	kindQuestion                         // question, whoever asked it
	kindInstruction                      // softer user preference, or a whole message without a known rule word
	kindOpen                             // unresolved or hedged statement
	kindError                            // error line in tool output
	kindDecision                         // stated decision or constraint
	kindRequest                          // any other user statement
	kindToolCall                         // tool signature with elided output
	kindNarrative                        // any other assistant statement
	kindAutomation                       // user-role message that no person wrote
	kindCount
)

// statement is a verbatim part of an original message, labeled with who said it
// and what it is. Apart from line breaks the text is never rewritten.
type statement struct {
	kind   statementKind
	label  string
	agent  string // subagent that produced it; empty for the main agent
	text   string
	note   string   // context or what was left out, in acm's own words
	cut    string   // marker that text is incomplete; shown before the text
	lead   string   // lead-in of a list
	items  []string // items of that list
	atomic bool     // must not be cut
	asks   bool     // ends with a question
	// guarded marks a whole message that must not be taken apart.
	guarded bool
	pieces  []piece      // the parts of a guarded message
	plan    *excerptPlan // set once the message has been cut
	rule    bool         // holds an English rule, limit, or retraction
	spoken  bool         // from the user role and not automated
}

const (
	toolSignatureRunes = 150
	maxToolErrors      = 3
	automationRunes    = 150
)

var (
	directiveCues = []string{
		"must", "mustn't", "you may not", "never", "always", "do not", "don't", "make sure", "ensure",
		"required", "requirement", "forbidden", "prohibited", "not allowed", "under no circumstances", "important", "critical",
	}
	instructionCues = []string{
		"should", "shouldn't", "use", "avoid", "prefer", "only", "keep", "instead", "stop", "remember", "no longer", "cannot",
	}
	openCues = []string{
		"might", "may be", "maybe", "perhaps", "probably", "possibly", "likely", "i think", "i suspect", "could be",
		"seems", "appears to", "unclear", "unknown", "not sure", "unresolved", "unverified", "hypothesis", "todo",
		"fixme", "not yet", "still failing", "still fails", "still need", "still needs", "blocked", "pending",
		"remaining", "open question", "needs investigation",
	}
	decisionCues = []string{
		"decided", "decision", "we'll use", "we will use", "going with", "go with", "chose", "chosen", "picked",
		"settled on", "agreed", "approved", "rejected",
	}
	errorCues = []string{
		"error", "errors", "failed", "fail", "failure", "fatal", "panic", "exception", "traceback", "denied",
		"not found", "undefined",
	}
	// noErrorMarks are ways output reports the absence of an error.
	noErrorMarks = []string{
		"0 error", "no error", "0 failed", "0 failure", "0 fail", "without error",
		`error":null`, `error": null`, `error":false`, `error": false`, `error":""`, `error": ""`,
	}
	abbreviations = []string{"e.g.", "i.e.", "etc.", "vs.", "cf.", "approx."}
)

// readStatements splits one message into labeled statements.
func readStatements(source core.SummarySource) []statement {
	var out []statement
	switch {
	case source.Automated():
		out = automationStatement(source.Content)
	case source.Role == core.RoleTool:
		out = toolStatements(source)
	default:
		out = spokenStatements(source)
	}
	for i := range out {
		out[i].agent = source.AgentID
		out[i].spoken = source.Role == core.RoleUser && !source.Automated()
	}
	return out
}

// automationStatement keeps one line of a message that a scheduler, a background
// task, or another session delivered in the user role. Its rules and questions are
// not the user's, so none is read from it.
func automationStatement(content string) []statement {
	line := automationLine(content)
	if line == "" {
		return nil
	}
	text, cut := cutRunes(line, automationRunes)
	item := statement{kind: kindAutomation, label: "automation", text: text}
	if rest := utf8.RuneCountInString(strings.TrimSpace(content)) - utf8.RuneCountInString(line) + cut; rest > 0 {
		item.note = fmt.Sprintf("[%d more chars elided]", rest)
	}
	return []statement{item}
}

// automationLine picks the line that says most: the report's own summary, else
// the first line of prose, else the first line.
func automationLine(content string) string {
	first, prose := "", ""
	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
			continue
		case strings.HasPrefix(line, "<summary>"):
			return line
		case prose == "" && !strings.HasPrefix(line, "<"):
			prose = line
		}
		first = cmp.Or(first, line)
	}
	return cmp.Or(prose, first)
}

func spokenStatements(source core.SummarySource) []statement {
	pieces := splitPieces(source.Content)
	if whole, ok := describeGuarded(source.Role, source.Content, pieces); ok {
		return []statement{whole}
	}
	units := groupPieces(pieces)
	out := make([]statement, len(units))
	for i := range units {
		out[i] = describeUnit(source.Role, &units[i])
	}
	return out
}

// describeUnit labels a unit by its own words. Code and quotations are context:
// their words are not the speaker's.
func describeUnit(role core.Role, u *unit) statement {
	described := make([]statement, 0, len(u.pieces))
	for _, p := range u.pieces {
		if p.kind != pieceCode && p.kind != pieceQuote {
			described = append(described, classify(role, p.text))
		}
	}
	out := combine(role, described)
	out.text, out.atomic, out.asks = joinPieces(u.pieces), u.atomic, isQuestion(u.last().text)
	out.lead, out.items = u.split()
	return out
}

// combine gives a unit the strongest kind of its parts. Doubt still wins in what
// an assistant says, and a question among a user's rules stays visible.
func combine(role core.Role, parts []statement) statement {
	if len(parts) == 0 {
		return statement{kind: plainKind(role), label: string(role) + " quotation"}
	}
	best, doubt := parts[0], statement{kind: kindCount}
	for _, part := range parts {
		if part.kind < best.kind {
			best = part
		}
		if (part.kind == kindQuestion || part.kind == kindOpen) && part.kind < doubt.kind {
			doubt = part
		}
	}
	switch {
	case doubt.kind == kindCount:
	case role == core.RoleAssistant:
		best = doubt
	case doubt.kind == kindQuestion && best.kind == kindDirective:
		best.label += ", question"
	}
	return statement{kind: best.kind, label: best.label, rule: best.kind == kindDirective}
}

func plainKind(role core.Role) statementKind {
	if role == core.RoleAssistant {
		return kindNarrative
	}
	return kindRequest
}

// classify labels a piece of text by role and form. Doubt wins over certainty: a
// question or a hedged claim is never labeled as a decision.
func classify(role core.Role, text string) statement {
	lower := normalizeCue(text)
	who := string(role)
	fromUser := role != core.RoleAssistant
	switch {
	case isQuestion(text):
		return statement{kind: kindQuestion, label: who + " question"}
	case fromUser && hasCue(lower, directiveCues):
		return statement{kind: kindDirective, label: who + " directive"}
	case hasCue(lower, openCues):
		return statement{kind: kindOpen, label: who + " unresolved"}
	case fromUser && hasCue(lower, instructionCues):
		return statement{kind: kindInstruction, label: who + " instruction"}
	case hasCue(lower, decisionCues):
		return statement{kind: kindDecision, label: who + " decision"}
	case hasCue(lower, directiveCues):
		return statement{kind: kindDecision, label: who + " constraint"}
	default:
		return statement{kind: plainKind(role), label: who}
	}
}

// toolStatements keeps the call signature and the first error lines of a tool
// result, and states how much output was left out.
func toolStatements(source core.SummarySource) []statement {
	name := "tool"
	if source.ToolName != "" {
		name += " " + source.ToolName
	}
	input, output := splitToolContent(source.Content)
	var failures []statement
	lines := 0
	for line := range outputLines(output) {
		lines++
		if len(failures) < maxToolErrors && isErrorLine(line) {
			failures = append(failures, statement{kind: kindError, label: name + " error", text: excerptError(line)})
		}
	}
	signature, _ := cutRunes(input, toolSignatureRunes)
	call := statement{kind: kindToolCall, label: name, text: signature}
	if lines > 0 {
		call.note = elidedOutput(lines, utf8.RuneCountInString(output))
	}
	return append([]statement{call}, failures...)
}

// splitToolContent separates the input and output of a captured tool event
// ("[tool X]\ninput: …\noutput: …"). Text in any other shape is all output,
// except for its first line.
func splitToolContent(content string) (input, output string) {
	if _, rest, ok := strings.Cut(content, "\ninput: "); ok {
		input, output, _ = strings.Cut(rest, "\noutput: ")
		return strings.TrimSpace(input), output
	}
	input, output, _ = strings.Cut(content, "\n")
	return strings.TrimSpace(input), output
}

// outputLines yields the non-empty lines of tool output. Hosts deliver output as
// JSON, so an escaped newline separates lines as well as a real one.
func outputLines(output string) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for line := range strings.SplitSeq(output, "\n") {
			for part := range strings.SplitSeq(line, `\n`) {
				part = strings.TrimSpace(part)
				if part != "" && !yield(part) {
					return
				}
			}
		}
	}
}

func isErrorLine(line string) bool {
	lower := strings.ToLower(line)
	return hasCue(lower, errorCues) && hasCue(withoutNoErrorMarks(lower), errorCues)
}

// withoutNoErrorMarks blanks the parts of a line that report no error, so that
// "0 errors, 3 failed" is judged by the rest. "10 failed" holds no such part.
func withoutNoErrorMarks(lower string) string {
	for _, mark := range noErrorMarks {
		for offset := 0; ; {
			index := strings.Index(lower[offset:], mark)
			if index < 0 {
				break
			}
			start, end := offset+index, offset+index+len(mark)
			offset = end
			if continuesNumberOrWord(lower[:start]) {
				continue
			}
			for end < len(lower) && lower[end] >= 'a' && lower[end] <= 'z' {
				end++
			}
			lower = lower[:start] + strings.Repeat(" ", end-start) + lower[end:]
		}
	}
	return lower
}

// continuesNumberOrWord reports whether text ends in a word or in the first part
// of a number such as "1," or "2.".
func continuesNumberOrWord(text string) bool {
	last, size := utf8.DecodeLastRuneInString(text)
	if last == ',' || last == '.' {
		last, _ = utf8.DecodeLastRuneInString(text[:len(text)-size])
		return unicode.IsDigit(last)
	}
	return isWordRune(last)
}

// excerptError keeps the part of an overlong output line that holds the error.
func excerptError(line string) string {
	runes := []rune(line)
	if len(runes) <= maxStatementRunes {
		return line
	}
	at := len(runes)
	lower := []rune(strings.ToLower(line))
	for _, cue := range errorCues {
		if index := strings.Index(string(lower), cue); index >= 0 {
			at = min(at, utf8.RuneCountInString(string(lower)[:index]))
		}
	}
	start := min(max(at-maxStatementRunes/4, 0), len(runes)-maxStatementRunes)
	excerpt := string(runes[start:start+maxStatementRunes-2]) + "…"
	if start > 0 {
		excerpt = "…" + excerpt
	}
	return excerpt
}

func isQuestion(text string) bool {
	return strings.HasSuffix(strings.TrimRight(text, " \t\"'`*_)]”’"), "?")
}

func normalizeCue(text string) string {
	return strings.ReplaceAll(strings.ToLower(text), "’", "'")
}

// hasCue reports whether lower contains any cue as whole words.
func hasCue(lower string, cues []string) bool {
	for _, cue := range cues {
		if containsWord(lower, cue) {
			return true
		}
	}
	return false
}

func containsWord(text, word string) bool {
	for offset := 0; ; {
		index := strings.Index(text[offset:], word)
		if index < 0 {
			return false
		}
		start, end := offset+index, offset+index+len(word)
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		after, _ := utf8.DecodeRuneInString(text[end:])
		if !isWordRune(before) && !isWordRune(after) {
			return true
		}
		offset = end
	}
}

func isWordRune(r rune) bool {
	return r != utf8.RuneError && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_')
}

// cutRunes returns at most limit runes of text and how many were left out.
func cutRunes(text string, limit int) (string, int) {
	total := utf8.RuneCountInString(text)
	if total <= limit {
		return text, 0
	}
	return string([]rune(text)[:max(limit, 0)]) + "…", total - max(limit, 0)
}
