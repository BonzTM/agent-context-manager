// Package agents adapts each host coding agent (Claude Code, Codex, OpenCode,
// Antigravity) to acm's core. It parses hook payloads into ingestible messages
// (capture), formats recalled context for injection ("push"), and generates the
// per-agent integration assets that acm init writes.
//
// Capture is hook-payload based, plus transcript reconciliation where a hook
// alone cannot see the assistant's turns: Claude Code and Antigravity Stop
// hooks carry a transcript path, which is re-read idempotently to capture
// assistant text; Codex's agent-turn-complete payload carries the turn's final
// assistant message directly.
package agents

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// Hook event names acm understands. These match the event identifiers Claude
// Code, Codex, and Antigravity use; OpenCode capture flows through the plugin
// via acm ingest.
const (
	EventUserPromptSubmit = "UserPromptSubmit"
	// EventPreInvocation fires before each Antigravity model call; acm gates
	// capture and recall on invocationNum == 0 so a turn is processed once.
	EventPreInvocation = "PreInvocation"
	EventPostToolUse   = "PostToolUse"
	// EventStop fires when a Claude Code, Codex, or Antigravity turn ends; its
	// payload carries the transcript path from which assistant text is reconciled.
	EventStop         = "Stop"
	EventSessionStart = "SessionStart"
	// EventTurnComplete is Codex's agent-turn-complete notify event, which
	// carries the turn's user input messages and the final assistant message.
	EventTurnComplete = "agent-turn-complete"
)

type antigravityToolCall struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// rawHook is the union of fields acm reads across agents' hook payloads. Unknown
// fields are ignored; absent fields stay zero.
type rawHook struct {
	SessionID                 string               `json:"session_id"`
	ConversationID            string               `json:"conversationId"`
	ThreadID                  string               `json:"thread-id"`
	TurnID                    string               `json:"turn-id"`
	HookTurnID                string               `json:"turn_id"`
	ToolUseID                 string               `json:"tool_use_id"`
	Cwd                       string               `json:"cwd"`
	WorkspacePaths            []string             `json:"workspacePaths"`
	Prompt                    string               `json:"prompt"`
	LastUserInput             string               `json:"lastUserInput"`
	InvocationNum             int                  `json:"invocationNum"`
	InitialNumSteps           int                  `json:"initialNumSteps"`
	StepIdx                   int                  `json:"stepIdx"`
	ToolName                  string               `json:"tool_name"`
	ToolInput                 json.RawMessage      `json:"tool_input"`
	ToolResponse              json.RawMessage      `json:"tool_response"`
	ToolOutput                json.RawMessage      `json:"tool_output"`
	ToolCall                  *antigravityToolCall `json:"toolCall"`
	HookError                 string               `json:"error"`
	TranscriptPath            string               `json:"transcript_path"`
	AntigravityTranscriptPath string               `json:"transcriptPath"`
	LastAssistantMessage      string               `json:"last-assistant-message"`
	InputMessages             []string             `json:"input-messages"`
}

// HookWorkDir extracts the project working directory carried by a hook payload.
// Workspace roots (workspacePaths[0]) take precedence over cwd so a fresh .acm/
// directory lands at the workspace root rather than a nested subdirectory.
func HookWorkDir(payload []byte) string {
	var h rawHook
	if json.Unmarshal(payload, &h) != nil {
		return ""
	}
	for _, path := range h.WorkspacePaths {
		if trimmed := strings.TrimSpace(path); trimmed != "" {
			return trimmed
		}
	}
	return strings.TrimSpace(h.Cwd)
}

// Capture parses a hook payload for the given agent and event into an ingestion
// request. The returned request may have zero messages (events with nothing to
// capture, e.g. a bare Stop or a mid-turn PreInvocation). An error is returned
// only on malformed JSON or transcript read failure.
func Capture(agent core.Agent, event string, payload []byte) (core.IngestRequest, error) {
	var h rawHook
	if err := json.Unmarshal(payload, &h); err != nil {
		return core.IngestRequest{}, fmt.Errorf("agents: parse hook payload: %w", err)
	}

	req := core.IngestRequest{
		Agent:     agent,
		SessionID: firstNonEmpty(h.SessionID, h.ThreadID, h.ConversationID),
	}
	msgs, err := captureEventMessages(agent, event, h, payload)
	if err != nil {
		return core.IngestRequest{}, err
	}
	req.Messages = msgs
	return req, nil
}

func captureEventMessages(agent core.Agent, event string, h rawHook, payload []byte) ([]core.IngestMessage, error) {
	switch event {
	case EventUserPromptSubmit:
		return captureUserPrompt(h, payload), nil
	case EventPreInvocation:
		return capturePreInvocation(h, payload)
	case EventPostToolUse:
		return capturePostToolUse(h, payload), nil
	case EventStop:
		return captureStop(agent, h)
	case EventTurnComplete:
		return captureTurnComplete(h), nil
	default:
		// SessionStart and unknown events carry nothing to capture here.
		return nil, nil
	}
}

func captureUserPrompt(h rawHook, payload []byte) []core.IngestMessage {
	if h.Prompt == "" {
		return nil
	}
	return []core.IngestMessage{{
		Role:       core.RoleUser,
		Content:    h.Prompt,
		ExternalID: inputMessageID(firstNonEmpty(h.HookTurnID, h.TurnID), 0),
		Raw:        string(payload),
	}}
}

func capturePreInvocation(h rawHook, payload []byte) ([]core.IngestMessage, error) {
	if h.InvocationNum > 0 {
		return nil, nil
	}
	prompt := strings.TrimSpace(h.LastUserInput)
	transcriptPath := firstNonEmpty(h.AntigravityTranscriptPath, h.TranscriptPath)
	if prompt == "" && transcriptPath != "" {
		var err error
		prompt, err = ExtractLatestAntigravityUserInput(transcriptPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if prompt == "" {
		return nil, nil
	}
	return []core.IngestMessage{{
		Role:       core.RoleUser,
		Content:    prompt,
		ExternalID: antigravityInputID(h.InitialNumSteps),
		Raw:        string(payload),
	}}, nil
}

func capturePostToolUse(h rawHook, payload []byte) []core.IngestMessage {
	if h.ToolName != "" {
		return []core.IngestMessage{{
			Role:       core.RoleTool,
			ToolName:   h.ToolName,
			Content:    formatTool(h.ToolName, h.ToolInput, toolOutput(h)),
			ExternalID: h.ToolUseID,
			Raw:        string(payload),
		}}
	}
	if h.ToolCall == nil || h.ToolCall.Name == "" {
		return nil
	}
	return []core.IngestMessage{{
		Role:       core.RoleTool,
		ToolName:   h.ToolCall.Name,
		Content:    formatTool(h.ToolCall.Name, h.ToolCall.Args, antigravityToolOutput(h.HookError)),
		ExternalID: firstNonEmpty(h.ToolCall.ID, antigravityStepID(h.StepIdx)),
		Raw:        string(payload),
	}}
}

func captureStop(agent core.Agent, h rawHook) ([]core.IngestMessage, error) {
	transcriptPath := firstNonEmpty(h.TranscriptPath, h.AntigravityTranscriptPath)
	if transcriptPath == "" {
		return nil, nil
	}
	msgs, _, err := ReconcileTranscriptAssistant(agent, transcriptPath)
	if err != nil {
		return nil, err
	}
	return msgs, nil
}

func captureTurnComplete(h rawHook) []core.IngestMessage {
	msgs := make([]core.IngestMessage, 0, len(h.InputMessages)+1)
	for i, m := range h.InputMessages {
		if m != "" {
			msgs = append(msgs, core.IngestMessage{
				Role:       core.RoleUser,
				Content:    m,
				ExternalID: inputMessageID(h.TurnID, i),
			})
		}
	}
	if h.LastAssistantMessage != "" {
		msgs = append(msgs, core.IngestMessage{
			Role:       core.RoleAssistant,
			Content:    h.LastAssistantMessage,
			ExternalID: h.TurnID, // stable per turn, so re-notify dedupes
		})
	}
	return msgs
}

func antigravityInputID(initialNumSteps int) string {
	if initialNumSteps <= 0 {
		return ""
	}
	return fmt.Sprintf("antigravity:step:%d:input:0", initialNumSteps)
}

func antigravityStepID(stepIdx int) string {
	if stepIdx <= 0 {
		return ""
	}
	return fmt.Sprintf("antigravity:step:%d", stepIdx)
}

func antigravityToolOutput(hookErr string) json.RawMessage {
	if hookErr == "" {
		return nil
	}
	encoded, err := json.Marshal(struct {
		Error string `json:"error"`
	}{Error: hookErr})
	if err != nil {
		return nil
	}
	return encoded
}

func inputMessageID(turnID string, index int) string {
	if turnID == "" {
		return ""
	}
	return fmt.Sprintf("%s:input:%d", turnID, index)
}

func toolOutput(h rawHook) json.RawMessage {
	if len(h.ToolResponse) > 0 {
		return h.ToolResponse
	}
	return h.ToolOutput
}

func formatTool(name string, input, output json.RawMessage) string {
	in := "{}"
	if len(input) > 0 {
		in = string(input)
	}
	out := ""
	if len(output) > 0 {
		out = string(output)
	}
	return fmt.Sprintf("[tool %s]\ninput: %s\noutput: %s", name, in, out)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
