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
	kindDirective   statementKind = iota // explicit user rule
	kindQuestion                         // question, whoever asked it
	kindInstruction                      // softer user preference
	kindOpen                             // unresolved or hedged statement
	kindError                            // error line in tool output
	kindDecision                         // stated decision or constraint
	kindRequest                          // any other user statement
	kindToolCall                         // tool signature with elided output
	kindNarrative                        // any other assistant statement
	kindAutomation                       // user-role message that no person wrote
	kindCount
)

// statement is one verbatim substring of an original message, labeled with who
// said it and what it is. The text is never rewritten.
type statement struct {
	kind  statementKind
	label string
	agent string // subagent that produced it; empty for the main agent
	text  string
	note  string // what was left out right after text, in acm's own words
}

const (
	toolSignatureRunes = 150
	maxToolErrors      = 3
	automationRunes    = 150
)

var (
	directiveCues = []string{
		"must", "mustn't", "never", "always", "do not", "don't", "make sure", "ensure",
		"required", "requirement", "forbidden", "not allowed", "under no circumstances", "important", "critical",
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
	var out []statement
	fenced := false
	for line := range strings.SplitSeq(source.Content, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
			continue
		}
		if line == "" {
			continue
		}
		if fenced {
			out = append(out, classify(source.Role, line))
			continue
		}
		for _, sentence := range splitSentences(line) {
			out = append(out, classify(source.Role, sentence))
		}
	}
	return out
}

// classify labels a statement by role and form. Doubt wins over certainty: a
// question or a hedged claim is never labeled as a decision.
func classify(role core.Role, text string) statement {
	lower := normalizeCue(text)
	who := string(role)
	fromUser := role != core.RoleAssistant
	switch {
	case isQuestion(text):
		return statement{kind: kindQuestion, label: who + " question", text: text}
	case fromUser && hasCue(lower, directiveCues):
		return statement{kind: kindDirective, label: who + " directive", text: text}
	case hasCue(lower, openCues):
		return statement{kind: kindOpen, label: who + " unresolved", text: text}
	case fromUser && hasCue(lower, instructionCues):
		return statement{kind: kindInstruction, label: who + " instruction", text: text}
	case hasCue(lower, decisionCues):
		return statement{kind: kindDecision, label: who + " decision", text: text}
	case hasCue(lower, directiveCues):
		return statement{kind: kindDecision, label: who + " constraint", text: text}
	case fromUser:
		return statement{kind: kindRequest, label: who, text: text}
	default:
		return statement{kind: kindNarrative, label: who, text: text}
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
	if !hasCue(lower, errorCues) {
		return false
	}
	for _, mark := range noErrorMarks {
		if strings.Contains(lower, mark) {
			return false
		}
	}
	return true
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

// splitSentences cuts a line after sentence punctuation that is followed by
// white space. The pieces are substrings of the line.
func splitSentences(line string) []string {
	var out []string
	start := 0
	for i := 0; i+1 < len(line); i++ {
		if !strings.ContainsRune(".!?", rune(line[i])) || line[i+1] != ' ' || endsWithAbbreviation(line[start:i+1]) {
			continue
		}
		out = append(out, strings.TrimSpace(line[start:i+1]))
		start = i + 1
	}
	if rest := strings.TrimSpace(line[start:]); rest != "" {
		out = append(out, rest)
	}
	return out
}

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

// cutRunes returns at most limit runes of text and how many were left out.
func cutRunes(text string, limit int) (string, int) {
	total := utf8.RuneCountInString(text)
	if total <= limit {
		return text, 0
	}
	return string([]rune(text)[:max(limit, 0)]) + "…", total - max(limit, 0)
}
