// Package privacy applies project capture exclusions and deterministic secret
// redaction before data reaches persistence, FTS, summaries, or backups.
package privacy

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/bonztm/agent-context-manager/internal/core"
)

const (
	acmArchivePrefix = "[Archived by acm:"
	acmRecallPrefix  = "<acm-recall>"
	acmRecoverPrefix = "<acm-recovery>"
	// openCodeCheckpoint opens the summary that OpenCode shows as a user message.
	openCodeCheckpoint = "<conversation-checkpoint>"
)

// Policy is an immutable, validated capture policy.
type Policy struct {
	redact                bool
	ignoreSessionGlobs    []string
	statelessSessionGlobs []string
	toolGlobs             []string
	pathGlobs             []string
	excludedClass         map[string]bool
	allowedValues         []string
	detectors             *detectorSet
}

// SessionMode controls recall and persistence for a host session.
type SessionMode string

const (
	// SessionCapture persists messages and permits recall.
	SessionCapture SessionMode = "capture"
	// SessionIgnore permits neither recall nor persistence.
	SessionIgnore SessionMode = "ignore"
	// SessionStateless permits recall but does not persist.
	SessionStateless SessionMode = "stateless"
)

// Mode returns the deterministic policy mode for sessionID. Ignore takes
// precedence when patterns overlap.
func (policy *Policy) Mode(sessionID string) SessionMode {
	if matchesAny(policy.ignoreSessionGlobs, sessionID) {
		return SessionIgnore
	}
	if matchesAny(policy.statelessSessionGlobs, sessionID) {
		return SessionStateless
	}
	return SessionCapture
}

// Apply implements core.MessagePolicy.
func (policy *Policy) Apply(request core.IngestRequest) (core.IngestRequest, core.PolicyDecision, error) {
	if policy.Mode(request.SessionID) != SessionCapture {
		return request, core.PolicyDecision{SessionExcluded: true, MessagesExcluded: len(request.Messages)}, nil
	}
	filtered := request
	filtered.Title, _ = policy.RedactText(request.Title)
	filtered.SessionID, _ = policy.RedactIdentifier(request.SessionID)
	filtered.Messages = make([]core.IngestMessage, 0, len(request.Messages))
	var decision core.PolicyDecision
	for _, message := range request.Messages {
		redacted, excluded, failed := policy.applyMessage(message)
		switch {
		case excluded:
			decision.MessagesExcluded++
			continue
		case failed:
			decision.MessagesFailed++
		case redacted != message:
			decision.MessagesRedacted++
		}
		filtered.Messages = append(filtered.Messages, redacted)
	}
	return filtered, decision, nil
}

func (policy *Policy) excludeMessage(message core.IngestMessage) bool {
	if syntheticContext(message) || matchesAny(policy.toolGlobs, message.ToolName) || policy.rawContainsExcludedPath(message.Raw) {
		return true
	}
	for class := range policy.excludedClass {
		if class == classPersonal {
			if policy.detectors.personal.MatchString(message.Content) || policy.detectors.personal.MatchString(message.Raw) {
				return true
			}
			continue
		}
		if policy.containsClass(class, message.Content) || policy.containsClass(class, message.Raw) {
			return true
		}
	}
	return false
}

// syntheticContext recognizes text that acm or a host generated from messages that
// are already stored.
func syntheticContext(message core.IngestMessage) bool {
	trimmed := strings.TrimSpace(message.Content)
	return strings.HasPrefix(trimmed, acmArchivePrefix) || strings.HasPrefix(trimmed, acmRecallPrefix) ||
		strings.HasPrefix(trimmed, acmRecoverPrefix) ||
		(message.Role == core.RoleUser && strings.HasPrefix(trimmed, openCodeCheckpoint))
}

func (policy *Policy) redactMessage(message core.IngestMessage) core.IngestMessage {
	redacted := message
	redacted.Content, _ = policy.redactText(message.Content)
	redacted.Raw, _ = policy.redactText(message.Raw)
	redacted.ToolName, _ = policy.redactText(message.ToolName)
	return policy.redactIdentifiers(redacted)
}

func (policy *Policy) redactIdentifiers(message core.IngestMessage) core.IngestMessage {
	message.ExternalID, _ = policy.RedactIdentifier(message.ExternalID)
	message.TurnID, _ = policy.RedactIdentifier(message.TurnID)
	message.AgentID, _ = policy.RedactIdentifier(message.AgentID)
	return message
}

func (policy *Policy) rawContainsExcludedPath(raw string) bool {
	if raw == "" || len(policy.pathGlobs) == 0 {
		return false
	}
	var root any
	if json.Unmarshal([]byte(raw), &root) != nil {
		return false
	}
	stack := []any{root}
	for len(stack) > 0 {
		last := len(stack) - 1
		value := stack[last]
		stack = stack[:last]
		switch typed := value.(type) {
		case map[string]any:
			for key, child := range typed {
				if text, ok := child.(string); ok && pathKey(key) && matchesAny(policy.pathGlobs, text) {
					return true
				}
				stack = append(stack, child)
			}
		case []any:
			stack = append(stack, typed...)
		}
	}
	return false
}

func pathKey(key string) bool {
	lower := strings.ToLower(key)
	return strings.Contains(lower, "path") || strings.Contains(lower, "file") || lower == "cwd"
}

func matchesAny(patterns []string, value string) bool {
	for _, pattern := range patterns {
		matched, err := filepath.Match(pattern, value)
		if err == nil && matched {
			return true
		}
	}
	return false
}
