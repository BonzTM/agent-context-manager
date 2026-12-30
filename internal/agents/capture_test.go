package agents

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
)

func TestCaptureClaudeUserPrompt(t *testing.T) {
	payload := []byte(`{"session_id":"s1","turn_id":"turn-1","hook_event_name":"UserPromptSubmit","prompt":"refactor the auth module"}`)
	req, err := Capture(core.AgentClaude, EventUserPromptSubmit, payload)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if req.SessionID != "s1" || len(req.Messages) != 1 {
		t.Fatalf("unexpected request: %+v", req)
	}
	if req.Messages[0].Role != core.RoleUser || req.Messages[0].Content != "refactor the auth module" {
		t.Fatalf("unexpected message: %+v", req.Messages[0])
	}
	if req.Messages[0].ExternalID != "turn-1:input:0" {
		t.Fatalf("external id = %q", req.Messages[0].ExternalID)
	}
}

func TestCaptureClaudePostToolUse(t *testing.T) {
	payload := []byte(`{"session_id":"s1","tool_use_id":"tool-1","tool_name":"Bash","tool_input":{"command":"ls"},"tool_response":{"stdout":"a\nb"}}`)
	req, err := Capture(core.AgentClaude, EventPostToolUse, payload)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if len(req.Messages) != 1 || req.Messages[0].Role != core.RoleTool {
		t.Fatalf("expected one tool message: %+v", req)
	}
	if req.Messages[0].ToolName != "Bash" {
		t.Fatalf("tool name = %q", req.Messages[0].ToolName)
	}
	if req.Messages[0].ExternalID != "tool-1" {
		t.Fatalf("external id = %q", req.Messages[0].ExternalID)
	}
}

func TestCaptureCodexTurnComplete(t *testing.T) {
	payload := []byte(`{"thread-id":"t1","turn-id":"u1","input-messages":["do the thing"],"last-assistant-message":"did the thing"}`)
	req, err := Capture(core.AgentCodex, EventTurnComplete, payload)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if req.SessionID != "t1" {
		t.Fatalf("session id = %q, want t1", req.SessionID)
	}
	if len(req.Messages) != 2 {
		t.Fatalf("expected user+assistant messages, got %d", len(req.Messages))
	}
	if req.Messages[0].Role != core.RoleUser || req.Messages[1].Role != core.RoleAssistant {
		t.Fatalf("unexpected roles: %+v", req.Messages)
	}
	if req.Messages[1].ExternalID != "u1" {
		t.Fatalf("assistant external id = %q, want turn id u1", req.Messages[1].ExternalID)
	}
	if req.Messages[0].ExternalID != "u1:input:0" {
		t.Fatalf("user external id = %q, want turn input id", req.Messages[0].ExternalID)
	}
}

func TestCaptureStopHasNoMessages(t *testing.T) {
	req, err := Capture(core.AgentClaude, EventStop, []byte(`{"session_id":"s1"}`))
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if len(req.Messages) != 0 {
		t.Fatalf("expected no messages for Stop, got %d", len(req.Messages))
	}
}

func TestCaptureMalformedJSON(t *testing.T) {
	if _, err := Capture(core.AgentClaude, EventUserPromptSubmit, []byte("{not json")); err == nil {
		t.Fatal("expected error for malformed payload")
	}
}

func TestCaptureClaudeStopWithoutTranscriptIsEmpty(t *testing.T) {
	req, err := Capture(core.AgentClaude, EventStop, []byte(`{"session_id":"s1"}`))
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if len(req.Messages) != 0 {
		t.Fatalf("expected no messages, got %d", len(req.Messages))
	}
}

func TestCaptureAntigravityPreInvocationDebouncesAndCaptures(t *testing.T) {
	first := []byte(`{"conversationId":"conv-ag-1","invocationNum":0,"initialNumSteps":1,"lastUserInput":"implement antigravity support","workspacePaths":["/repo"]}`)
	req, err := Capture(core.AgentAntigravity, EventPreInvocation, first)
	if err != nil {
		t.Fatalf("capture first invocation: %v", err)
	}
	if req.SessionID != "conv-ag-1" || len(req.Messages) != 1 {
		t.Fatalf("unexpected request: %+v", req)
	}
	if req.Messages[0].Role != core.RoleUser || req.Messages[0].Content != "implement antigravity support" {
		t.Fatalf("unexpected message: %+v", req.Messages[0])
	}
	if req.Messages[0].ExternalID != "antigravity:step:1:input:0" {
		t.Fatalf("external id = %q", req.Messages[0].ExternalID)
	}

	midTurn := []byte(`{"conversationId":"conv-ag-1","invocationNum":2,"initialNumSteps":5,"lastUserInput":"implement antigravity support"}`)
	req, err = Capture(core.AgentAntigravity, EventPreInvocation, midTurn)
	if err != nil {
		t.Fatalf("capture mid-turn invocation: %v", err)
	}
	if len(req.Messages) != 0 {
		t.Fatalf("mid-turn PreInvocation should produce no messages, got %+v", req.Messages)
	}
}

func TestCaptureAntigravityPreInvocationFallsBackToTranscript(t *testing.T) {
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	lines := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","content":"<USER_REQUEST>\nfirst prompt\n</USER_REQUEST>\n<ADDITIONAL_METADATA>ignored</ADDITIONAL_METADATA>"}`,
		`{"step_index":2,"type":"USER_INPUT","content":"<USER_REQUEST>\nlatest prompt\n</USER_REQUEST>"}`,
	}, "\n")
	if err := os.WriteFile(transcript, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	payload := fmt.Sprintf(`{"conversationId":"conv-ag-2","invocationNum":0,"initialNumSteps":3,"transcriptPath":%q}`, transcript)
	req, err := Capture(core.AgentAntigravity, EventPreInvocation, []byte(payload))
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if len(req.Messages) != 1 || req.Messages[0].Content != "latest prompt" {
		t.Fatalf("unexpected messages: %+v", req.Messages)
	}
}

func TestCaptureAntigravityPostToolUse(t *testing.T) {
	payload := []byte(`{"conversationId":"conv-ag-1","stepIdx":7,"toolCall":{"id":"toolu_01","name":"run_command","args":{"CommandLine":"go test ./..."}},"error":"exit status 1"}`)
	req, err := Capture(core.AgentAntigravity, EventPostToolUse, payload)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if req.SessionID != "conv-ag-1" || len(req.Messages) != 1 {
		t.Fatalf("unexpected request: %+v", req)
	}
	msg := req.Messages[0]
	if msg.Role != core.RoleTool || msg.ToolName != "run_command" || msg.ExternalID != "toolu_01" {
		t.Fatalf("unexpected message: %+v", msg)
	}
	if !strings.Contains(msg.Content, `"CommandLine":"go test ./..."`) || !strings.Contains(msg.Content, `"error":"exit status 1"`) {
		t.Fatalf("tool content missing args or error: %q", msg.Content)
	}
}

func TestHookWorkDirPrefersWorkspacePathsOverCwd(t *testing.T) {
	payload := []byte(`{"workspacePaths":["/workspace/root","/workspace/other"],"cwd":"/workspace/root/sub"}`)
	if got := HookWorkDir(payload); got != "/workspace/root" {
		t.Fatalf("HookWorkDir = %q, want /workspace/root", got)
	}
	cwdOnly := []byte(`{"workspacePaths":[],"cwd":"/fallback/cwd"}`)
	if got := HookWorkDir(cwdOnly); got != "/fallback/cwd" {
		t.Fatalf("HookWorkDir = %q, want /fallback/cwd", got)
	}
	if got := HookWorkDir([]byte("{bad")); got != "" {
		t.Fatalf("HookWorkDir invalid JSON = %q, want empty", got)
	}
}
