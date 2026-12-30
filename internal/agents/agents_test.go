package agents

import (
	"encoding/json"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
)

func TestAdditionalContextJSON(t *testing.T) {
	raw, err := AdditionalContextJSON("UserPromptSubmit", "hello")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.HookSpecificOutput.HookEventName != "UserPromptSubmit" || out.HookSpecificOutput.AdditionalContext != "hello" {
		t.Fatalf("unexpected output: %+v", out)
	}
}

func TestAdditionalContextJSONForAntigravity(t *testing.T) {
	raw, err := AdditionalContextJSONForAgent(core.AgentAntigravity, EventPreInvocation, "<acm-recall>\nhit\n</acm-recall>")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatalf("unmarshal generic: %v", err)
	}
	if len(generic) != 1 || generic["injectSteps"] == nil {
		t.Fatalf("antigravity hook output must contain only injectSteps, got: %s", raw)
	}
	var out struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal typed: %v", err)
	}
	if len(out.InjectSteps) != 1 || out.InjectSteps[0].SystemMessage.SystemMessage != "<acm-recall>\nhit\n</acm-recall>" {
		t.Fatalf("unexpected antigravity output: %+v", out)
	}
}

func TestBuildInit(t *testing.T) {
	for _, agent := range []core.Agent{core.AgentClaude, core.AgentCodex, core.AgentOpenCode, core.AgentAntigravity} {
		plan, err := BuildInit(agent)
		if err != nil {
			t.Fatalf("BuildInit(%s): %v", agent, err)
		}
		if len(plan.Assets) == 0 {
			t.Fatalf("BuildInit(%s): no assets", agent)
		}
		if plan.Instructions == "" {
			t.Fatalf("BuildInit(%s): no instructions", agent)
		}
		for _, as := range plan.Assets {
			if as.RelPath == "" || as.Content == "" {
				t.Fatalf("BuildInit(%s): empty asset %+v", agent, as)
			}
		}
	}
	if _, err := BuildInit("bogus"); err == nil {
		t.Fatal("expected error for unknown agent")
	}
}
