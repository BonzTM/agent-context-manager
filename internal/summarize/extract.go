package summarize

import (
	"cmp"
	"fmt"
	"math"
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
	footerReserve   = 36
	// minStatementTokens is the length that a rule may have in any budget.
	minStatementTokens = 40
	// markerTokens is what the label and marker of a cut message take.
	markerTokens = 14
	// minUsefulTokens is the smallest budget a cut statement is still worth.
	minUsefulTokens = 6
)

// kindShare is the part of the budget that may be used up once a kind has been
// filled, so that many statements of one kind cannot crowd out the others. What
// a kind leaves unused passes to the next; a second pass spends the rest.
var kindShare = [kindCount]float64{
	kindDirective: 0.55, kindQuestion: 0.63, kindInstruction: 0.69, kindOpen: 0.76, kindError: 0.83,
	kindDecision: 0.89, kindRequest: 0.94, kindToolCall: 0.97, kindNarrative: 0.99,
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
	label, text := question.label, question.text
	if fitted, ok := question.fit(maxStatementRunes); ok {
		label, text = strings.TrimSpace(label+" "+fitted.cut), fitted.text
	}
	return fmt.Sprintf("[in reply to %s: %s]", label, text)
}

func (e *extraction) fill() {
	if e.cost(func(statement) bool { return true }) <= e.budget {
		for index := range e.statements {
			e.choose(index, e.statements[index].render())
		}
		return
	}
	byKind := e.fitByKind()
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

func (e *extraction) choose(index int, line string) {
	e.chosen[index] = line
	e.used += countTokens(line)
}

func (e *extraction) cost(counted func(statement) bool) int {
	total := 0
	for _, item := range e.statements {
		if counted(item) {
			total += countTokens(item.render())
		}
	}
	return total
}

// fitByKind cuts overlong statements and returns the usable ones by kind, in the
// order in which they are to be taken.
func (e *extraction) fitByKind() [][]int {
	isRule := func(item statement) bool { return item.kind == kindDirective || item.guarded }
	ruleLimit := e.fairLimit(isRule)
	byKind := make([][]int, kindCount)
	for index, item := range e.statements {
		limit := ruleLimit
		if !isRule(item) {
			limit = e.statementLimit(item.kind)
		}
		fitted, ok := item.fit(limit)
		if !ok {
			continue // counted as elided
		}
		e.statements[index] = fitted
		byKind[item.kind] = append(byKind[item.kind], index)
	}
	// A later rule or decision can replace an earlier one, so the newest go first.
	for _, kind := range []statementKind{kindDirective, kindInstruction, kindDecision} {
		slices.Reverse(byKind[kind])
	}
	return byKind
}

// fairLimit divides the share of the rules: each statement gets what it needs up to
// one limit, and what short ones leave goes to the long ones. When there are too many
// for a useful limit, the newest are taken first.
func (e *extraction) fairLimit(isRule func(statement) bool) int {
	var costs []int
	for _, item := range e.statements {
		if isRule(item) {
			costs = append(costs, countTokens(item.render()))
		}
	}
	slices.Sort(costs)
	left := int(kindShare[kindDirective] * float64(e.budget))
	for i, cost := range costs {
		if share := left / (len(costs) - i); cost > share {
			return max(share-markerTokens, minStatementTokens) * charsPerToken
		}
		left -= cost
	}
	return math.MaxInt
}

// statementLimit is the longest text of one other statement. Questions and wishes may
// use a third of the budget, because their exact wording matters.
func (e *extraction) statementLimit(kind statementKind) int {
	limit := max(e.budget/3, minStatementTokens) * charsPerToken
	if kind == kindInstruction || kind == kindQuestion {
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
		cost := countTokens(line)
		if e.used+cost > limit && e.statements[index].guarded {
			line, cost = e.shorten(e.statements[index], limit-e.used)
		}
		if e.used+cost <= limit {
			e.choose(index, line)
			continue
		}
		if e.statements[index].kind == kindDirective {
			return // an older rule must not stay without what may have replaced it
		}
	}
}

// shorten cuts a whole message to the tokens that are left.
func (e *extraction) shorten(item statement, tokens int) (line string, cost int) {
	cut, _ := item.fit(max(tokens-markerTokens, minUsefulTokens) * charsPerToken)
	line = cut.render()
	return line, countTokens(line)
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
		room = max(room, minUsefulTokens*charsPerToken)
		if item.guarded {
			room += gapRunes // the marker in the text may exceed so small a budget
		}
		item, ok := item.fit(room)
		if !ok {
			continue
		}
		e.choose(indexes[0], item.render())
		return
	}
}

// lines returns the chosen statements: first what the user said, in the order it was
// said, because a later message can take back an earlier one; then the rest, most
// important kind first and in conversation order within a kind.
func (e *extraction) lines() []string {
	indexes := make([]int, 0, len(e.chosen))
	for index := range e.chosen {
		indexes = append(indexes, index)
	}
	slices.SortFunc(indexes, func(a, b int) int {
		return cmp.Or(cmp.Compare(e.statements[a].rank(), e.statements[b].rank()), cmp.Compare(a, b))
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
	messages, directives, questions := 0, 0, 0
	for index, item := range e.statements {
		if _, done := e.chosen[index]; done {
			continue
		}
		switch {
		case item.guarded:
			messages++
		case item.kind == kindDirective:
			directives++
		case item.kind == kindQuestion:
			questions++
		}
	}
	return fmt.Sprintf("[elided: %d statements, including %d whole user messages, %d directives and %d questions]", missing, messages, directives, questions)
}

func (s statement) rank() statementKind {
	if s.spoken {
		return kindDirective
	}
	return s.kind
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
	if s.guarded {
		return s.shorten(limit), true
	}
	if utf8.RuneCountInString(s.text) <= limit {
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
		if source.Automated() || isGuarded(source) {
			continue // a bare path would say nothing about what the message says of it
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
