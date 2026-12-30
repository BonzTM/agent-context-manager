package summarize

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/tokens"
)

const (
	// maxStatementRunes caps every statement except explicit directives,
	// instructions, and questions, whose exact wording matters.
	maxStatementRunes = 300
	// minFooterTarget is the smallest budget that can spare tokens to report
	// what was left out.
	minFooterTarget = 100
	footerReserve   = 30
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

// readSources reads every source and drops statements that repeat an earlier one.
func readSources(sources []core.SummarySource) []statement {
	seen := make(map[string]bool)
	var out []statement
	for _, source := range sources {
		for _, item := range readStatements(source) {
			key := item.label + "\x00" + item.agent + "\x00" + item.text + "\x00" + item.note
			if !seen[key] {
				seen[key] = true
				out = append(out, item)
			}
		}
	}
	return out
}

func (e *extraction) fill() {
	byKind := make([][]int, kindCount)
	for index, item := range e.statements {
		byKind[item.kind] = append(byKind[item.kind], index)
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

// take adds statements, oldest first, while the used budget stays within limit.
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
		item.text, _ = cutRunes(item.text, max(room, minUsefulTokens*charsPerToken))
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
	text := s.text
	if s.kind != kindDirective && s.kind != kindInstruction && s.kind != kindQuestion {
		var cut int
		if text, cut = cutRunes(text, maxStatementRunes); cut > 0 {
			text += fmt.Sprintf(" [+%d chars]", cut)
		}
	}
	line := "- " + s.label
	if s.agent != "" {
		line += " (subagent " + s.agent + ")"
	}
	line += ": " + text
	if s.note != "" {
		line += " " + s.note
	}
	return line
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
