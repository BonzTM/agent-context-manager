package agents

import (
	"strings"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// automationTags are the wrappers Claude Code puts around prompts that no person
// typed. A `<system-reminder>` prefix is not one of them: SDK clients prepend it
// to typed prompts.
var automationTags = []string{
	"task-notification", "scheduled-task", "ci-monitor-event",
	"cross-session-message", "agent-message", "teammate-message",
}

// promptOrigin classifies a prompt by its text alone. Text can prove automation
// but never a human: the transcript supplies that evidence later.
func promptOrigin(agent core.Agent, prompt string) core.Origin {
	if agent != core.AgentClaude {
		return core.OriginUnknown
	}
	rest, found := strings.CutPrefix(strings.TrimSpace(prompt), "<")
	if !found {
		return core.OriginUnknown
	}
	for _, tag := range automationTags {
		if after, ok := strings.CutPrefix(rest, tag); ok && after != "" && strings.ContainsAny(after[:1], "> \t\r\n") {
			return core.OriginAutomation
		}
	}
	return core.OriginUnknown
}

// openCodeCheckpoint opens the summary that OpenCode shows its model as a user
// message after a compaction.
const openCodeCheckpoint = "<conversation-checkpoint>"

func isCheckpoint(text string) bool {
	return strings.HasPrefix(strings.TrimSpace(text), openCodeCheckpoint)
}

// Speaker names who said a message: its role, or "automation" for a user-role
// message that no person wrote. Rows from before acm 1.5 have no origin, so the
// text decides too.
func Speaker(message core.Message) string {
	if message.Role == core.RoleUser && isAutomation(message.Origin, message.Content) {
		return string(core.OriginAutomation)
	}
	return string(message.Role)
}

func isAutomation(origin core.Origin, text string) bool {
	return origin == core.OriginAutomation || isCheckpoint(text) || promptOrigin(core.AgentClaude, text) == core.OriginAutomation
}

// claudeOrigin maps the origin.kind, turnOrigin and promptSource of a transcript
// user entry, the most specific first. No documentation defines them; the values
// were observed in transcripts. The source "sdk" proves nothing: the desktop app
// sends typed prompts with it, and a script can run `claude -p`.
func claudeOrigin(kind, turnOrigin, source string) core.Origin {
	switch kind {
	case "human":
		return core.OriginHuman
	case "", "unclassified":
	default:
		return core.OriginAutomation
	}
	switch turnOrigin {
	case "human":
		return core.OriginHuman
	case "host_synthetic", "auto_continuation", "scheduled", "task_notification", "peer", "system":
		return core.OriginAutomation
	}
	switch source {
	case "typed", "queued", "suggestion_accepted":
		return core.OriginHuman
	case "system":
		return core.OriginAutomation
	default:
		return core.OriginUnknown
	}
}

// codexOrigin maps a rollout's turn_trigger. The automation values are the ones
// Codex itself reports as automation (ext/guardian-reviewer/src/reporting.rs).
// `codex exec` runs for people and for scripts alike, so it stays unknown.
func codexOrigin(trigger string) core.Origin {
	switch trigger {
	case "composer", "user":
		return core.OriginHuman
	case "automation", "mcp_event",
		"automation_cron_scheduled", "automation_cron_run_now",
		"automation_heartbeat_scheduled", "automation_heartbeat_run_now":
		return core.OriginAutomation
	default:
		return core.OriginUnknown
	}
}

// antigravityOrigin maps the source of a transcript USER_INPUT step.
func antigravityOrigin(source string) core.Origin {
	if source == "USER_EXPLICIT" {
		return core.OriginHuman
	}
	return core.OriginUnknown
}
