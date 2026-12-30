package recalleval

import "slices"

// Message is one message of the host, in the order in which it happened.
type Message struct {
	Session string
	Role    string
	Text    string
}

// MomentKind says why the host asked acm for context.
type MomentKind string

// The moments at which acm can add text to the context of the model.
const (
	MomentPrompt   MomentKind = "prompt"
	MomentRecovery MomentKind = "recovery"
	MomentOther    MomentKind = "other"
)

// Delivery is the text that the model receives from acm at one moment.
type Delivery struct {
	Recall string
	// Window replaces archived messages. Only OpenCode receives it. It is no
	// recall item, but its text can hold a fact and costs characters.
	Window string
}

func (delivery Delivery) chars() int {
	return len([]rune(delivery.Recall)) + len([]rune(delivery.Window))
}

func (delivery Delivery) text() string { return delivery.Recall + "\n" + delivery.Window }

// Moment records one opportunity to deliver context.
type Moment struct {
	Kind  MomentKind
	Probe *Probe
	// Known is the number of messages that existed, the prompt included.
	Known int
	// Live lists the messages that the host sends to the model verbatim.
	Live []int
	// Epoch identifies a context window. Injected text stays in it until the
	// next compaction. On OpenCode each request has its own epoch, because the
	// host does not keep injected text.
	Epoch int
	// HostSummary and Evidence describe a compaction.
	HostSummary string
	Evidence    map[string][]string
	Delivery    Delivery
}

func (moment Moment) category() string {
	if moment.Probe == nil {
		return CategoryBackground
	}
	return moment.Probe.Category
}

// Trace is the replay of one scenario.
type Trace struct {
	Scenario Scenario
	Messages []Message
	Moments  []Moment
}

// Window follows which messages one host session holds verbatim.
type Window struct {
	Host Host
	Live []int
}

// openCodeKeptChars approximates the 15,000 recent tokens that OpenCode keeps
// beside its summary (docs/research/2026-12-lcm-comparison.md).
const openCodeKeptChars = 60_000

// Compact drops the messages that the native compaction of the host removes.
func (window *Window) Compact(messages []Message, keep int) {
	switch window.Host {
	case HostCodex:
		// Codex keeps the user messages in replacement_history.
		window.Live = slices.DeleteFunc(window.Live, func(i int) bool { return messages[i].Role != "user" })
	case HostOpenCode:
		start, chars := len(window.Live), 0
		for start > 0 && chars+len(messages[window.Live[start-1]].Text) <= openCodeKeptChars {
			start--
			chars += len(messages[window.Live[start]].Text)
		}
		window.Live = slices.Clone(window.Live[start:])
	case HostClaude, HostAntigravity:
		window.Live = slices.Clone(window.Live[max(len(window.Live)-keep, 0):])
	}
}

// Visible applies the documented limit of the host for injected text. Claude
// Code replaces longer text with a preview of 2,000 characters. Codex limits a
// message to about 2,500 tokens.
func Visible(host Host, text string) string {
	const claudeLimit, claudePreview, codexLimit = 10_000, 2_000, 10_000
	switch {
	case host == HostClaude && len([]rune(text)) > claudeLimit:
		return firstRunes(text, claudePreview)
	case host == HostCodex:
		return firstRunes(text, codexLimit)
	default:
		return text
	}
}

func firstRunes(text string, limit int) string {
	runes := []rune(text)
	return string(runes[:min(len(runes), limit)])
}
