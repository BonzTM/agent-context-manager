// Package agents adapts each host coding agent (Claude Code, Codex, OpenCode,
// Antigravity) to acm's core. It parses hook payloads into ingestible messages
// (capture), formats recalled context for injection ("push"), and generates the
// per-agent integration assets that acm init writes.
//
// Capture is hook-payload based, plus transcript reconciliation where a hook
// alone cannot see the assistant's text: Claude Code, Codex, and Antigravity
// payloads carry a transcript path, whose new part is read at every hook so
// text is stored before the tool result that follows it. Stop and
// agent-turn-complete payloads also carry the turn's final message, which covers
// a transcript that the host has not finished writing.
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
	// EventPostToolUseFailure is Claude Code's event for a tool call that failed;
	// PostToolUse does not fire for it.
	EventPostToolUseFailure = "PostToolUseFailure"
	// EventStop fires when a Claude Code, Codex, or Antigravity turn ends; its
	// payload carries the transcript path, and the final assistant message on
	// Claude Code and Codex.
	EventStop = "Stop"
	// EventSubagentStop fires on Claude Code and Codex when a subagent ends; its
	// payload carries the subagent's final message.
	EventSubagentStop = "SubagentStop"
	// EventSessionStart matters to acm only with source "compact".
	EventSessionStart = "SessionStart"
	// EventPreCompact and EventPostCompact surround a compaction by the host.
	EventPreCompact  = "PreCompact"
	EventPostCompact = "PostCompact"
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
	Result                    string               `json:"result"`
	HookError                 string               `json:"error"`
	RootConversationID        string               `json:"rootConversationId"`
	TranscriptPath            string               `json:"transcript_path"`
	AntigravityTranscriptPath string               `json:"transcriptPath"`
	NotifyAssistantMessage    string               `json:"last-assistant-message"`
	LastAssistantMessage      string               `json:"last_assistant_message"`
	PromptID                  string               `json:"prompt_id"`
	AgentID                   string               `json:"agent_id"`
	InputMessages             []string             `json:"input-messages"`
	AgentType                 string               `json:"agent_type"`
	AgentTranscriptPath       string               `json:"agent_transcript_path"`
	Source                    string               `json:"source"`
	Trigger                   string               `json:"trigger"`
	CompactSummary            string               `json:"compact_summary"`
	ContextWindow             struct {
		Size int `json:"context_window_size"`
	} `json:"context_window"`
}

// decodeHook reads a payload. A known field of an unexpected type is skipped, so
// a host that changes one field does not stop the capture of the others.
func decodeHook(payload []byte) (rawHook, error) {
	var h rawHook
	err := json.Unmarshal(payload, &h)
	var mismatch *json.UnmarshalTypeError
	if errors.As(err, &mismatch) && mismatch.Field != "" {
		err = nil
	}
	return h, err
}

// HookWorkDir extracts the project working directory carried by a hook payload.
// Workspace roots (workspacePaths[0]) take precedence over cwd so a fresh .acm/
// directory lands at the workspace root rather than a nested subdirectory.
func HookWorkDir(payload []byte) string {
	h, err := decodeHook(payload)
	if err != nil {
		return ""
	}
	for _, path := range h.WorkspacePaths {
		if trimmed := strings.TrimSpace(path); trimmed != "" {
			return trimmed
		}
	}
	return strings.TrimSpace(h.Cwd)
}

// turnID is the host's ID of the turn the hook fired in, or "".
func (h rawHook) turnID() string {
	return firstNonEmpty(h.HookTurnID, h.TurnID, h.PromptID)
}

// HookCapture is what a hook payload contributes: the messages it carries, and
// the transcript to reconcile before them. Transcript.Path is empty when the
// payload names none.
type HookCapture struct {
	core.IngestRequest
	Event      string
	Transcript TranscriptSource
	// FromSubagent is true when the hook fired inside a subagent.
	FromSubagent bool
	// WindowTokens is the context window the host reports; zero when it does not.
	WindowTokens int
	// SessionSource says how a session started: startup, resume, clear, compact
	// or fork.
	SessionSource string
	// CompactTrigger and CompactSummary describe a host compaction.
	CompactTrigger string
	CompactSummary string
}

// Capture parses a hook payload for the given agent and event. The result may
// have zero messages (events with nothing to capture, e.g. a bare Stop or a
// mid-turn PreInvocation). An error is returned only on malformed JSON or a
// failure to read the prompt.
func Capture(agent core.Agent, event string, payload []byte) (HookCapture, error) {
	h, err := decodeHook(payload)
	if err != nil {
		return HookCapture{}, fmt.Errorf("agents: parse hook payload: %w", err)
	}
	msgs, err := captureEventMessages(agent, event, h, payload)
	if err != nil {
		return HookCapture{}, err
	}
	for i := range msgs {
		msgs[i].TurnID = h.turnID()
		msgs[i].AgentID = h.AgentID
	}
	return HookCapture{
		Agent:      agent,
		SessionID:  firstNonEmpty(h.SessionID, h.ThreadID, h.ConversationID),
		Messages:   msgs,
		Event:      event,
		Transcript: transcriptSource(agent, event, h),

		FromSubagent:   h.AgentID != "",
		WindowTokens:   h.ContextWindow.Size,
		SessionSource:  h.Source,
		CompactTrigger: compactTrigger(h.Trigger),
		CompactSummary: h.CompactSummary,
	}, nil
}

// PayloadTranscript returns the transcript named by a stored hook payload.
func PayloadTranscript(agent core.Agent, payload []byte) TranscriptSource {
	h, err := decodeHook(payload)
	if err != nil {
		return TranscriptSource{}
	}
	return transcriptSource(agent, "", h)
}

// compactTrigger keeps only the documented values, so no other text is stored.
func compactTrigger(trigger string) string {
	if trigger == "manual" || trigger == "auto" {
		return trigger
	}
	return ""
}

// transcriptSource locates the payload's transcript. A Codex subagent hook names
// the subagent's own rollout; a Claude Code one names the main transcript. A
// Codex SubagentStop names both, and only agent_transcript_path is the
// subagent's.
func transcriptSource(agent core.Agent, event string, h rawHook) TranscriptSource {
	source := TranscriptSource{Path: firstNonEmpty(h.TranscriptPath, h.AntigravityTranscriptPath)}
	if agent == core.AgentCodex {
		source.AgentID = h.AgentID
		if event == EventSubagentStop {
			source.Path = h.AgentTranscriptPath
		}
	}
	return source
}

func captureEventMessages(agent core.Agent, event string, h rawHook, payload []byte) ([]core.IngestMessage, error) {
	switch event {
	case EventUserPromptSubmit:
		return captureUserPrompt(agent, h, payload), nil
	case EventPreInvocation:
		return capturePreInvocation(h, payload)
	case EventPostToolUse, EventPostToolUseFailure:
		return capturePostToolUse(h, payload), nil
	case EventStop:
		return captureStop(agent, h, payload), nil
	case EventSubagentStop:
		return captureSubagentStop(agent, h, payload), nil
	case EventTurnComplete:
		return captureTurnComplete(h), nil
	default:
		// Session, compaction and unknown events carry no message.
		return nil, nil
	}
}

// captureUserPrompt names the prompt by its turn. A host that gives no turn ID
// leaves only the payload to identify the event, so the same prompt sent twice in a
// session is stored once: it cannot be told from a replay of the first event.
func captureUserPrompt(agent core.Agent, h rawHook, payload []byte) []core.IngestMessage {
	if h.Prompt == "" {
		return nil
	}
	return []core.IngestMessage{{
		Role:       core.RoleUser,
		Content:    h.Prompt,
		ExternalID: inputMessageID(h.turnID(), 0),
		Raw:        string(payload),
		Origin:     promptOrigin(agent, h.Prompt),
		Slot:       core.SlotTurn,
	}}
}

func capturePreInvocation(h rawHook, payload []byte) ([]core.IngestMessage, error) {
	if h.InvocationNum > 0 {
		return nil, nil
	}
	// lastUserInput is documented as the most recent user prompt.
	prompt := antigravityPrompt{text: strings.TrimSpace(h.LastUserInput), origin: core.OriginHuman}
	transcriptPath := firstNonEmpty(h.AntigravityTranscriptPath, h.TranscriptPath)
	if prompt.text == "" && transcriptPath != "" {
		var err error
		prompt, err = latestAntigravityPrompt(transcriptPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if prompt.text == "" {
		return nil, nil
	}
	if h.RootConversationID != "" && h.RootConversationID != h.ConversationID {
		prompt.origin = core.OriginAutomation // a parent agent prompts its subagents
	}
	return []core.IngestMessage{{
		Role:       core.RoleUser,
		Content:    prompt.text,
		ExternalID: antigravityInputID(h.InitialNumSteps),
		Raw:        string(payload),
		Origin:     prompt.origin,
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
		Content:    formatTool(h.ToolCall.Name, h.ToolCall.Args, toolResultOutput(h.Result, h.HookError)),
		ExternalID: firstNonEmpty(h.ToolCall.ID, antigravityStepID(h.StepIdx)),
		Raw:        string(payload),
	}}
}

// captureStop stores the final answer the payload carries. The transcript holds
// the same text, but a host can fire Stop before it has written it.
func captureStop(agent core.Agent, h rawHook, payload []byte) []core.IngestMessage {
	if strings.TrimSpace(h.LastAssistantMessage) == "" {
		return nil
	}
	message := core.IngestMessage{
		Role: core.RoleAssistant, Content: h.LastAssistantMessage,
		ExternalID: h.turnID(), Slot: core.SlotTurn,
	}
	if agent == core.AgentClaude {
		message.ExternalID = claudeFinalID(h.turnID())
	}
	if message.ExternalID == "" {
		message.Raw = string(payload)
	}
	return []core.IngestMessage{message}
}

// captureSubagentStop stores a subagent's conclusion. Claude Code also fires the
// event for internal agents such as prompt suggestions, with an empty agent type.
func captureSubagentStop(agent core.Agent, h rawHook, payload []byte) []core.IngestMessage {
	if h.AgentID == "" || (agent == core.AgentClaude && h.AgentType == "") {
		return nil
	}
	messages := captureStop(agent, h, payload)
	for i := range messages {
		if agent == core.AgentClaude {
			// The prompt ID belongs to the main turn, which has its own answer.
			messages[i].ExternalID = claudeFinalID(firstNonEmpty(h.turnID(), h.SessionID) + ":agent:" + h.AgentID)
			messages[i].Raw = ""
		}
	}
	return messages
}

func captureTurnComplete(h rawHook) []core.IngestMessage {
	msgs := make([]core.IngestMessage, 0, len(h.InputMessages)+1)
	for i, m := range h.InputMessages {
		if m != "" {
			msgs = append(msgs, core.IngestMessage{
				Role:       core.RoleUser,
				Content:    m,
				ExternalID: inputMessageID(h.TurnID, i),
				Slot:       core.SlotTurn,
			})
		}
	}
	if h.NotifyAssistantMessage != "" {
		msgs = append(msgs, core.IngestMessage{
			Role:       core.RoleAssistant,
			Content:    h.NotifyAssistantMessage,
			ExternalID: h.TurnID, // shared with Stop, so either channel dedupes
			Slot:       core.SlotTurn,
		})
	}
	return msgs
}

// claudeFinalID is the external ID of the final answer that a Claude Code Stop
// payload carries for a prompt.
func claudeFinalID(promptID string) string {
	if promptID == "" {
		return ""
	}
	return promptID + ":final"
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

// toolResultOutput renders the result and error of a payload that has no
// structured tool output.
func toolResultOutput(result, hookErr string) json.RawMessage {
	if result == "" && hookErr == "" {
		return nil
	}
	encoded, err := json.Marshal(struct {
		Result string `json:"result,omitempty"`
		Error  string `json:"error,omitempty"`
	}{Result: result, Error: hookErr})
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
	if len(h.ToolOutput) > 0 {
		return h.ToolOutput
	}
	return toolResultOutput(h.Result, h.HookError)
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
