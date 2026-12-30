package agents

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// maxTargetRunes bounds the part of a tool call that names what it acted on.
const maxTargetRunes = 120

// targetFields are the input fields that name what a tool acted on.
var targetFields = []string{
	"command", "cmd", "file_path", "filePath", "path", "notebook_path", "pattern", "query", "url", "description",
}

// exitStatus matches how Codex words the exit status in tool output. The words
// come from the strings of codex-cli 0.180.0; no documentation defines them.
var exitStatus = regexp.MustCompile(`(?:Process exited with code |Exit code: |\\?"exit_code\\?":\s*)(-?\d+)`)

// toolLine names one tool call, its target and its outcome when that is known.
func toolLine(agent core.Agent, call core.RecoveryTool) string {
	parts := []string{call.Name}
	if target := toolTarget(call.Input); target != "" {
		parts = append(parts, `"`+target+`"`)
	}
	if outcome := toolOutcome(agent, call.Output); outcome != "" {
		parts = append(parts, outcome)
	}
	return strings.Join(append(parts, "["+call.ID+"]"), " ")
}

// toolTarget returns the first naming field of a tool input that may be cut off.
func toolTarget(input string) string {
	decoder := json.NewDecoder(strings.NewReader(input))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return ""
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return ""
		}
		var value any
		err = decoder.Decode(&value)
		name, isName := key.(string)
		if isName && slices.Contains(targetFields, name) {
			if err != nil {
				return "" // the value itself is cut off
			}
			if target := targetText(value); target != "" {
				return target
			}
		}
		if err != nil {
			return ""
		}
	}
	return ""
}

func targetText(value any) string {
	switch typed := value.(type) {
	case string:
		return truncateRunes(oneLine(typed), maxTargetRunes)
	case []any: // Codex can send a command as an argument list
		words := make([]string, 0, len(typed))
		for _, word := range typed {
			if text, ok := word.(string); ok {
				words = append(words, text)
			}
		}
		return truncateRunes(oneLine(strings.Join(words, " ")), maxTargetRunes)
	default:
		return ""
	}
}

// toolOutcome is "ok", "failed", or empty without evidence. acm stores a failure
// report as {"error": ...}. Claude Code sends PostToolUse only after success.
func toolOutcome(agent core.Agent, output string) string {
	if strings.HasPrefix(output, `{"error":"`) && !strings.HasPrefix(output, `{"error":""`) {
		return "failed"
	}
	if agent == core.AgentClaude {
		return "ok"
	}
	if match := exitStatus.FindStringSubmatch(output); match != nil {
		if match[1] == "0" {
			return "ok"
		}
		return "failed"
	}
	return ""
}
