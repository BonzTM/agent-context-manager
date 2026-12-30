package agents

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// SourceCompact is the SessionStart source that follows a host compaction.
const SourceCompact = "compact"

const (
	recoveryOpen  = "<acm-recovery>"
	recoveryClose = "</acm-recovery>"
	recoveryIntro = "The host compacted this conversation. The lines below are earlier statements, not verified facts.\n" +
		`Full text: acm describe <msg-id>, acm expand <sum-id>, acm grep "<text>".`

	recoveryCatchingUp = "acm is still reading the transcript of this session. The agent's recent statements and tool calls are left out, because the stored ones can be old."

	// maxPromptRunes is where an earlier user message loses its middle.
	maxPromptRunes = 1_200
	// minCutRunes is the least text worth quoting when a message is cut.
	minCutRunes = 80
	// assumedTail is how many messages Claude Code is assumed to keep verbatim
	// when its transcript does not say.
	assumedTail = 8
)

// CompactionGuidance is what the host's own summarizer is asked to respect.
const CompactionGuidance = `Notes for the summary:
- Quote user constraints and corrections exactly.
- When a doubt was resolved, record the doubt together with its resolution.
- Mark anything untested, including "cannot be done", as open.
- Keep file paths, identifiers, commands and error text exact. Do not add names that do not appear in the conversation.
- State the approach in progress and the next step.
- The user's own compaction instructions take priority over these notes.`

// GuidesCompaction reports whether PreCompact output reaches the host's
// summarizer. Codex ignores it, and Antigravity has no such event.
func GuidesCompaction(agent core.Agent) bool {
	return agent == core.AgentClaude || agent == core.AgentOpenCode
}

// LiveContext is what the host still holds after its compaction. Recovery does
// not repeat it.
type LiveContext struct {
	Summary     string          // the host's summary
	MessageIDs  map[string]bool // stored messages known to be kept verbatim
	ExternalIDs map[string]bool // the same by host ID
	Texts       []string        // text the host kept verbatim
	// TailUnknown is true when the host usually keeps recent messages but did not
	// say which.
	TailUnknown bool
	// CatchingUp is true while acm still reads the session's transcript, so that the
	// newest stored statements can be old.
	CatchingUp bool
	Epoch      int64 // the compaction that this describes
}

// RecoveryBlock is the text to inject and the stored messages it quotes.
type RecoveryBlock struct {
	Text    string
	ItemIDs []string
}

// recoveryProfile is a host's budget. Shares are percentages; what a section
// leaves over moves to the next one.
type recoveryProfile struct {
	budget  int
	measure func(string) int
	request int
	prose   int
	tools   int
	prompts int
	last    int // pointers
	// promptsLast puts the earlier user messages at the end.
	promptsLast bool
}

func profileFor(agent core.Agent, countTokens func(string) int) recoveryProfile {
	profile := recoveryProfile{budget: 1_800, measure: hostTokens(countTokens), request: 15, prose: 45, tools: 15, prompts: 20, last: 5}
	switch agent {
	case core.AgentClaude:
		profile.budget, profile.measure = 8_000, utf16Length
	case core.AgentCodex:
		// Codex keeps the user messages itself, so they matter least here.
		profile.prose, profile.prompts, profile.promptsLast = 55, 10, true
	default:
	}
	return profile
}

// hostTokens guards an estimate made for English. Codex measures its limit from
// bytes, so text in other scripts costs more than its characters suggest.
func hostTokens(count func(string) int) func(string) int {
	return func(text string) int { return max(count(text), (len(text)+3)/4) }
}

// utf16Length counts characters as Claude Code, a JavaScript program, does.
func utf16Length(text string) int {
	length := 0
	for _, r := range text {
		length += max(utf16.RuneLen(r), 1)
	}
	return length
}

// BuildRecovery renders what the agent was doing before the compaction, within
// the host's budget. It returns an empty block when there is nothing to add.
func BuildRecovery(agent core.Agent, candidates core.RecoveryCandidates, live LiveContext, countTokens func(string) int) RecoveryBlock {
	intro := recoveryIntro
	if live.CatchingUp {
		intro += "\n" + recoveryCatchingUp
		candidates.Statements, candidates.Tools = nil, nil
	}
	b := &recoveryBuilder{profile: profileFor(agent, countTokens), known: newReferences(append([]string{live.Summary}, live.Texts...))}
	b.free = b.profile.budget - b.cost(recoveryOpen) - b.cost(intro) - b.cost(recoveryClose)
	total := b.free
	share := func(percent int) { b.allowance += total * percent / 100 }

	prompts := slices.DeleteFunc(slices.Clone(candidates.Prompts), func(item core.RecoveryItem) bool {
		return isCompactCommand(item.Text) || isAutomation(item.Origin, item.Text)
	})
	share(b.profile.request)
	request, rest := b.request(prompts, live)
	share(b.profile.prose)
	prose := b.quotes("Earlier assistant statements, oldest first:", withoutLive(candidates.Statements, live, tailStart(candidates, live)), false)
	share(b.profile.tools)
	tools := b.tools(agent, candidates.Tools, live)
	share(b.profile.prompts)
	earlier := b.quotes("Earlier user messages, oldest first:", withoutLive(rest, live, 0), true)
	share(b.profile.last)
	pointers := b.pointers(candidates.SummaryIDs)

	if len(b.items) == 0 {
		return RecoveryBlock{}
	}
	sections := []string{recoveryOpen, intro, request, prose, tools, earlier, pointers, recoveryClose}
	if b.profile.promptsLast {
		sections[5], sections[6] = pointers, earlier
	}
	sections = slices.DeleteFunc(sections, func(section string) bool { return section == "" })
	return RecoveryBlock{Text: strings.Join(sections, "\n"), ItemIDs: b.items}
}

// recoveryBuilder spends the budget section by section.
type recoveryBuilder struct {
	profile   recoveryProfile
	known     []reference // text the agent already has, or gets from this block
	allowance int         // what the sections so far may still spend
	free      int
	items     []string
	latest    int64 // seq of the quoted latest request, or 0
}

// cost includes the line break that joins text to the rest.
func (b *recoveryBuilder) cost(text string) int { return b.profile.measure(text) + 1 }

func (b *recoveryBuilder) fits(text string) bool {
	return b.cost(text) <= min(b.allowance, b.free)
}

func (b *recoveryBuilder) spend(text string) {
	b.allowance -= b.cost(text)
	b.free -= b.cost(text)
}

// request quotes the latest prompt. It is shown although the host's summary may
// repeat it, because a paraphrase does not say which request came last.
func (b *recoveryBuilder) request(prompts []core.RecoveryItem, live LiveContext) (string, []core.RecoveryItem) {
	if len(prompts) == 0 {
		return "", nil
	}
	latest, rest := prompts[0], prompts[1:]
	if live.holds(latest.ID, latest.ExternalID) {
		return "", rest
	}
	label := "Latest user request before the compaction ["
	if latest.Origin != core.OriginHuman {
		label = "Latest prompt before the compaction, origin unknown ["
	}
	line, ok := b.fitText(label+latest.ID+"]: ", latest, 0)
	if !ok {
		return "", rest
	}
	b.add(line, latest.ID)
	b.latest = latest.Seq
	b.known = append(b.known, newReferences([]string{latest.Text})...)
	return line, rest
}

func (b *recoveryBuilder) add(line, id string) {
	b.spend(line)
	b.items = append(b.items, id)
}

// quotes selects items newest first and lists them oldest first. A long prompt loses
// its middle. A statement is quoted completely or left out in favor of an older one
// that fits, but the newest is then at least named, so that an older one never looks
// like the last word.
func (b *recoveryBuilder) quotes(label string, items []core.RecoveryItem, prompts bool) string {
	free, allowance := b.free, b.allowance
	if !b.fits(label) {
		return ""
	}
	b.spend(label)
	var lines []string
	newer := 0
	for _, item := range items {
		if repeats(item.Text, b.known) {
			continue
		}
		line, complete := b.quote(item, prompts)
		if !complete && !prompts && len(lines) == 0 {
			line = "- [" + item.ID + "] (too long to quote; acm describe " + item.ID + ")"
		}
		if line == "" || !b.fits(line) {
			continue
		}
		b.spend(line)
		lines = append(lines, line)
		if item.Seq > b.latest {
			newer = len(lines)
		}
		if complete {
			b.items = append(b.items, item.ID)
			b.known = append(b.known, newReferences([]string{item.Text})...)
		}
	}
	if len(lines) == 0 {
		b.free, b.allowance = free, allowance
		return ""
	}
	if !prompts { // every earlier prompt is older than the latest
		lines = b.markRequest(lines, newer, "- (here came the latest request)")
	}
	slices.Reverse(lines)
	return label + "\n" + strings.Join(lines, "\n")
}

// quote renders one item, or reports false when it does not fit.
func (b *recoveryBuilder) quote(item core.RecoveryItem, prompt bool) (string, bool) {
	prefix := "- [" + item.ID + "] "
	if !prompt {
		whole := prefix + quoted(item.Text)
		if !b.fits(whole) {
			return "", false
		}
		return whole, true
	}
	if item.Origin != core.OriginHuman {
		prefix += "(origin unknown) "
	}
	cut, ok := b.fitText(prefix, item, maxPromptRunes)
	if !ok {
		return "", false
	}
	return cut, true
}

// markRequest inserts an entry where the latest request came among entries that are
// ordered newest first. It uses only space that the selection left, because a quote
// is worth more. newer is the number of entries after the request.
func (b *recoveryBuilder) markRequest(entries []string, newer int, marker string) []string {
	if b.latest == 0 || newer == len(entries) || !b.fits(marker) {
		return entries
	}
	b.spend(marker)
	return slices.Insert(entries, newer, marker)
}

// fitText renders prefix and the item's text, without its middle when it is
// longer than limit runes (0 means no limit) or than the allowance.
func (b *recoveryBuilder) fitText(prefix string, item core.RecoveryItem, limit int) (string, bool) {
	text := []rune(quoted(item.Text))
	if limit == 0 || len(text) <= limit {
		if whole := prefix + string(text); b.fits(whole) {
			return whole, true
		}
		limit = len(text)
	}
	cut := func(kept int) string {
		head := (kept + 1) / 2
		return prefix + string(text[:head]) + " [... middle cut; acm describe " + item.ID + " ...] " + string(text[len(text)-(kept-head):])
	}
	// The largest kept length that fits, by binary search.
	low, high := 0, min(limit, len(text))
	for low < high {
		middle := (low + high + 1) / 2
		if b.fits(cut(middle)) {
			low = middle
		} else {
			high = middle - 1
		}
	}
	return cut(low), low >= minCutRunes
}

func (b *recoveryBuilder) tools(agent core.Agent, calls []core.RecoveryTool, live LiveContext) string {
	const label = "Recent tool calls, oldest first: "
	free, allowance := b.free, b.allowance
	if !b.fits(label) {
		return ""
	}
	b.spend(label)
	var parts []string
	newer := 0
	for _, call := range calls {
		if live.holds(call.ID, call.ExternalID) {
			continue
		}
		part := quoted(toolLine(agent, call))
		if !b.fits(part + ";") {
			break // a gap in the trail would misstate the order of work
		}
		b.add(part+";", call.ID)
		parts = append(parts, part)
		if call.Seq > b.latest {
			newer = len(parts)
		}
	}
	if len(parts) == 0 {
		b.free, b.allowance = free, allowance
		return ""
	}
	parts = b.markRequest(parts, newer, "(here came the latest request)")
	slices.Reverse(parts)
	return label + strings.Join(parts, "; ")
}

func (b *recoveryBuilder) pointers(ids []string) string {
	line := ""
	for _, id := range ids {
		longer := "Summaries: " + id
		if line != "" {
			longer = line + ", " + id
		}
		if !b.fits(longer) {
			break
		}
		line = longer
	}
	return line
}

// quoted keeps the text from closing the block early.
func quoted(text string) string {
	return strings.ReplaceAll(strings.TrimSpace(text), recoveryClose, "</ acm-recovery>")
}

// isCompactCommand recognizes the prompt that asked for the compaction.
func isCompactCommand(prompt string) bool {
	command, _, _ := strings.Cut(strings.TrimSpace(prompt), " ")
	return command == "/compact"
}

func (live LiveContext) holds(id, externalID string) bool {
	return live.MessageIDs[id] || live.ExternalIDs[externalID] || live.ExternalIDs[stripSegment(externalID)]
}

// stripSegment maps "<message id>:text:<n>", under which the OpenCode plugin
// stores a later text of one message, to the message ID.
func stripSegment(externalID string) string {
	id, _, _ := strings.Cut(externalID, ":text:")
	return id
}

func withoutLive(items []core.RecoveryItem, live LiveContext, tail int64) []core.RecoveryItem {
	return slices.DeleteFunc(slices.Clone(items), func(item core.RecoveryItem) bool {
		return live.holds(item.ID, item.ExternalID) || (tail > 0 && item.Seq >= tail)
	})
}

// tailStart is the seq of the first message in the assumed tail, or 0.
func tailStart(candidates core.RecoveryCandidates, live LiveContext) int64 {
	if !live.TailUnknown {
		return 0
	}
	var seqs []int64
	for _, item := range slices.Concat(candidates.Prompts, candidates.Statements) {
		seqs = append(seqs, item.Seq)
	}
	for _, call := range candidates.Tools {
		seqs = append(seqs, call.Seq)
	}
	if len(seqs) == 0 {
		return 0
	}
	slices.SortFunc(seqs, func(a, b int64) int { return cmp.Compare(b, a) })
	return seqs[min(assumedTail, len(seqs))-1]
}
