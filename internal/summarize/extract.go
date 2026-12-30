package summarize

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/tokens"
)

const (
	// maxStatementRunes caps every statement except directives, instructions,
	// and questions.
	maxStatementRunes = 300
	// minFooterTarget is the smallest budget that can spare tokens to report
	// what was left out.
	minFooterTarget = 100
	footerReserve   = 30
	// minStatementTokens is the length that a rule may have in any budget.
	minStatementTokens = 40
	// minUsefulTokens is the smallest budget a cut statement is still worth.
	minUsefulTokens = 6
)

// kindShare is the part of the budget that may be used up once a kind has been
// filled, so that many statements of one kind cannot crowd out the others. What
// a kind leaves unused passes to the next; a second pass spends the rest.
var kindShare = [kindCount]float64{
	kindDirective: 0.45, kindQuestion: 0.55, kindInstruction: 0.62, kindOpen: 0.70, kindError: 0.78,
	kindDecision: 0.86, kindRequest: 0.92, kindToolCall: 0.96, kindNarrative: 0.99,
	kindAutomation: 1,
}

// extraction selects verbatim statements for a token budget.
type extraction struct {
	statements []statement
	chosen     map[int]string // statement index -> rendered line
	budget     int
	used       int
}

// extract renders the statements of the sources that fit target tokens. It only
// selects and cuts text; it never rewrites any.
func extract(in core.SummarizeInput, target int) string {
	header := fmt.Sprintf("[%s summary depth=%d sources=%d verbatim]", in.Kind, in.Depth, len(in.Sources))
	budget := target - countTokens(header)
	if target >= minFooterTarget {
		budget -= footerReserve
	}
	selection := &extraction{statements: readSources(in.Sources), chosen: make(map[int]string), budget: budget}
	selection.fill()
	lines := append([]string{header}, selection.lines()...)
	if refs := references(in.Sources, strings.Join(lines, "\n"), selection.budget-selection.used); refs != "" {
		lines = append(lines, refs)
	}
	if footer := selection.footer(); footer != "" && target >= minFooterTarget {
		lines = append(lines, footer)
	}
	return strings.Join(lines, "\n")
}

// readSources reads every source, gives an answer its question, and keeps only the
// last of equal statements, because what was said last holds.
func readSources(sources []core.SummarySource) []statement {
	statements := readConversation(sources)
	last := make(map[string]int)
	for index, item := range statements {
		last[item.key()] = index
	}
	out := make([]statement, 0, len(last))
	for index, item := range statements {
		if last[item.key()] == index {
			out = append(out, item)
		}
	}
	return out
}

func (s statement) key() string {
	return strings.Join([]string{s.label, s.agent, s.text, s.note}, "\x00")
}

// readConversation reads the sources in order. An answer means nothing without
// its question, so it takes the question along.
func readConversation(sources []core.SummarySource) []statement {
	var out []statement
	var asker core.SummarySource
	asked := false
	for _, source := range sources {
		statements := readStatements(source)
		if source.Role == core.RoleTool || source.Automated() || len(statements) == 0 {
			out = append(out, statements...)
			continue
		}
		if asked && source.Role != asker.Role && source.AgentID == asker.AgentID && isAnswer(source.Role, statements[0]) {
			question := lastQuestion(out)
			statements[0].note = replyNote(out[question])
			statements[0].kind = min(statements[0].kind, kindQuestion)
			if out[question].kind == kindQuestion {
				out = slices.Delete(out, question, question+1)
			}
		}
		out = append(out, statements...)
		asker, asked = source, statements[len(statements)-1].asks
	}
	return out
}

// lastQuestion returns the index of the last statement that asks something.
func lastQuestion(statements []statement) int {
	for index := len(statements) - 1; index > 0; index-- {
		if statements[index].asks {
			return index
		}
	}
	return 0
}

// isAnswer reports whether a statement answers the question before it. A user who
// is asked something answers it; an assistant often starts to work instead.
func isAnswer(role core.Role, first statement) bool {
	if first.kind == kindQuestion {
		return false
	}
	return role == core.RoleUser || answers[firstWord(first.text)] || len(strings.Fields(first.text)) <= 4
}

func replyNote(question statement) string {
	text, _ := cutRunes(question.text, maxStatementRunes)
	return fmt.Sprintf("[in reply to %s: %s]", question.label, text)
}

func (e *extraction) fill() {
	byKind := make([][]int, kindCount)
	for index := range e.statements {
		item, ok := e.statements[index].fit(e.statementLimit(e.statements[index].kind))
		if !ok {
			continue // counted as elided
		}
		e.statements[index] = item
		byKind[item.kind] = append(byKind[item.kind], index)
	}
	// A later rule or decision can replace an earlier one, so the newest go first.
	for _, kind := range []statementKind{kindDirective, kindInstruction, kindDecision} {
		slices.Reverse(byKind[kind])
	}
	for kind, indexes := range byKind {
		e.take(indexes, int(kindShare[kind]*float64(e.budget)))
	}
	for _, indexes := range byKind {
		e.take(indexes, e.budget)
	}
	if len(e.chosen) == 0 {
		e.takeHead(byKind)
	}
}

// statementLimit is the longest text of one statement. Rules and questions may
// use a third of the budget, because their exact wording matters.
func (e *extraction) statementLimit(kind statementKind) int {
	limit := max(e.budget/3, minStatementTokens) * charsPerToken
	if kind == kindDirective || kind == kindInstruction || kind == kindQuestion {
		return limit
	}
	return min(limit, maxStatementRunes)
}

// take adds statements in the given order while the used budget stays within limit.
func (e *extraction) take(indexes []int, limit int) {
	for _, index := range indexes {
		if limit-e.used < minUsefulTokens {
			return
		}
		if _, done := e.chosen[index]; done {
			continue
		}
		line := e.statements[index].render()
		if cost := countTokens(line); e.used+cost <= limit {
			e.chosen[index] = line
			e.used += cost
		}
	}
}

// takeHead cuts the most important statement to fit when none fits whole, so
// that a summary always says something about its sources.
func (e *extraction) takeHead(byKind [][]int) {
	for _, indexes := range byKind {
		if len(indexes) == 0 {
			continue
		}
		item := e.statements[indexes[0]]
		room := max(e.budget, minUsefulTokens)*charsPerToken - len(item.label) - len(item.agent)
		item, ok := item.fit(max(room, minUsefulTokens*charsPerToken))
		if !ok {
			continue
		}
		line := item.render()
		e.chosen[indexes[0]] = line
		e.used += countTokens(line)
		return
	}
}

// lines returns the chosen statements, most important kind first and in
// conversation order within a kind.
func (e *extraction) lines() []string {
	indexes := make([]int, 0, len(e.chosen))
	for index := range e.chosen {
		indexes = append(indexes, index)
	}
	slices.SortFunc(indexes, func(a, b int) int {
		return cmp.Or(cmp.Compare(e.statements[a].kind, e.statements[b].kind), cmp.Compare(a, b))
	})
	lines := make([]string, len(indexes))
	for i, index := range indexes {
		lines[i] = e.chosen[index]
	}
	return lines
}

// footer reports what was left out. Rules and questions are counted apart,
// because their absence changes what a reader may conclude.
func (e *extraction) footer() string {
	missing := len(e.statements) - len(e.chosen)
	if missing == 0 {
		return ""
	}
	directives, questions := 0, 0
	for index, item := range e.statements {
		if _, done := e.chosen[index]; done {
			continue
		}
		switch item.kind {
		case kindDirective:
			directives++
		case kindQuestion:
			questions++
		default:
		}
	}
	return fmt.Sprintf("[elided: %d statements, including %d directives and %d questions]", missing, directives, questions)
}

func (s statement) render() string {
	line := "- " + s.label
	if s.agent != "" {
		line += " (subagent " + s.agent + ")"
	}
	if s.cut != "" {
		line += " " + s.cut
	}
	line += ": " + s.text
	if s.note != "" {
		line += " " + s.note
	}
	return line
}

// fit cuts a statement to limit runes and puts a marker before its text, where a
// reader sees it first. A list keeps its lead-in and loses whole items. ok is
// false for a statement that would mean something else when cut.
func (s statement) fit(limit int) (fitted statement, ok bool) {
	total := utf8.RuneCountInString(s.text)
	if total <= limit {
		return s, true
	}
	if s.atomic {
		return s, false
	}
	if len(s.items) > 0 && utf8.RuneCountInString(s.lead) <= limit {
		shown := 0
		s.text = s.lead
		for _, item := range s.items {
			if utf8.RuneCountInString(s.text)+utf8.RuneCountInString(item)+1 > limit {
				break
			}
			s.text += " " + item
			shown++
		}
		s.text += " …"
		s.cut = fmt.Sprintf("[cut: %d of %d list items]", shown, len(s.items))
		return s, true
	}
	var missing int
	s.text, missing = cutRunes(s.text, limit)
	s.cut = fmt.Sprintf("[cut: %d more chars]", missing)
	return s, true
}

func elidedOutput(lines, chars int) string {
	return fmt.Sprintf("[output elided: %d lines, %d chars]", lines, chars)
}

// references lists file paths and code identifiers that the chosen statements do
// not mention already, most frequent first.
func references(sources []core.SummarySource, shown string, budget int) string {
	const label = "- refs: "
	counts := make(map[string]int)
	var order []string
	for _, source := range sources {
		text := source.Content
		if source.Automated() {
			continue
		}
		if source.Role == core.RoleTool {
			text, _ = splitToolContent(text)
		}
		for ref := range referenceTokens(text) {
			if counts[ref] == 0 {
				order = append(order, ref)
			}
			counts[ref]++
		}
	}
	slices.SortStableFunc(order, func(a, b string) int { return cmp.Compare(counts[b], counts[a]) })
	line := ""
	for _, ref := range order {
		if strings.Contains(shown, ref) {
			continue
		}
		next := line + ", " + ref
		if line == "" {
			next = label + ref
		}
		if countTokens(next) > budget {
			break
		}
		line = next
	}
	return line
}

func countTokens(text string) int { return tokens.Heuristic{}.Count(text) }
