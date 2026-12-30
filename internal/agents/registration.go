package agents

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// HookSpec is one hook that acm registers with a host. The installer, the
// generated snippets and doctor all read this list.
type HookSpec struct {
	Event   string
	Matcher string // empty registers no matcher
	// Subject is a value the matcher must select, when only that value matters.
	Subject string
}

// Command is the shell command that the host runs.
func (s HookSpec) Command(agent core.Agent) string {
	return "acm hook --agent " + string(agent) + " --event " + s.Event
}

// Selects reports whether an existing entry's matcher covers what acm needs. A
// matcher that a user narrowed for another event is left alone.
func (s HookSpec) Selects(matcher string) bool {
	if s.Subject == "" || matcher == "" || matcher == "*" {
		return true
	}
	pattern, err := regexp.Compile("^(?:" + strings.ReplaceAll(matcher, ",", "|") + ")$")
	return err == nil && pattern.MatchString(s.Subject)
}

// HookSpecs lists the hooks of a host that uses Claude Code's hook schema
// ({"hooks": {event: [{matcher, hooks: [...]}]}}). It is empty for the others.
func HookSpecs(agent core.Agent) []HookSpec {
	switch agent {
	case core.AgentClaude:
		return []HookSpec{
			{Event: EventUserPromptSubmit},
			{Event: EventPostToolUse, Matcher: "*"},
			{Event: EventPostToolUseFailure, Matcher: "*"},
			{Event: EventStop},
			{Event: EventSubagentStop},
			{Event: EventPreCompact},
			{Event: EventPostCompact},
			{Event: EventSessionStart, Matcher: SourceCompact, Subject: SourceCompact},
		}
	case core.AgentCodex:
		// PostToolUse without a matcher fires for every tool, also for a failed one.
		return []HookSpec{
			{Event: EventUserPromptSubmit},
			{Event: EventPostToolUse},
			{Event: EventStop},
			{Event: EventSubagentStop},
			{Event: EventPreCompact},
			{Event: EventPostCompact},
			{Event: EventSessionStart, Matcher: "^" + SourceCompact + "$", Subject: SourceCompact},
		}
	default:
		return nil
	}
}

type snippetCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

type snippetEntry struct {
	Matcher string           `json:"matcher,omitempty"`
	Hooks   []snippetCommand `json:"hooks"`
}

// hookSnippet renders the settings that `acm init` writes for manual merging.
func hookSnippet(agent core.Agent, allow ...string) (string, error) {
	type permissions struct {
		Allow []string `json:"allow"`
	}
	snippet := struct {
		Permissions *permissions              `json:"permissions,omitempty"`
		Hooks       map[string][]snippetEntry `json:"hooks"`
	}{Hooks: map[string][]snippetEntry{}}
	if len(allow) > 0 {
		snippet.Permissions = &permissions{Allow: allow}
	}
	for _, spec := range HookSpecs(agent) {
		snippet.Hooks[spec.Event] = []snippetEntry{{
			Matcher: spec.Matcher, Hooks: []snippetCommand{{Type: "command", Command: spec.Command(agent)}},
		}}
	}
	encoded, err := json.MarshalIndent(snippet, "", "  ")
	return string(encoded) + "\n", err
}
