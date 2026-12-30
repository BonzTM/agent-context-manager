package privacy

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
)

const panicTrigger = "npm_" + "trigger0trigger0trigger0"

// panickingPolicy has a detector that fails and quotes the text, on demand.
func panickingPolicy(t *testing.T, config diskPolicy) *Policy {
	t.Helper()
	policy, err := newPolicy(config)
	if err != nil {
		t.Fatal(err)
	}
	for index := range policy.detectors.shapes {
		if policy.detectors.shapes[index].class == classNPM {
			policy.detectors.shapes[index].accept = func(value string) bool { panic("quoted: " + value) }
		}
	}
	return policy
}

func TestApplySurvivesAPanicInADetector(t *testing.T) {
	for name, config := range map[string]diskPolicy{"redaction": {}, "exclusion": {ExcludeContentClasses: []string{classNPM}}} {
		t.Run(name, func(t *testing.T) {
			policy := panickingPolicy(t, config)
			raw := `{"o":"` + panicTrigger + `"}`
			filtered, decision, err := policy.Apply(core.IngestRequest{
				Agent: core.AgentCodex, SessionID: "s", Title: "t " + panicTrigger,
				Messages: []core.IngestMessage{
					{Role: core.RoleUser, Content: "before", ExternalID: "1"},
					{Role: core.RoleTool, Content: panicTrigger, Raw: raw, ToolName: "Bash", ExternalID: "2", TurnID: "turn", AgentID: "agent"},
					{Role: core.RoleTool, Content: "short", Raw: raw},
					{Role: core.RoleTool, Content: "other", Raw: raw},
					{Role: core.RoleAssistant, Content: "after password=" + fakeWord, ExternalID: "4"},
				},
			})
			if err != nil || len(filtered.Messages) != 5 || decision.MessagesFailed != 3 || decision.MessagesRedacted != 1 {
				t.Fatalf("%d messages, %+v, %v", len(filtered.Messages), decision, err)
			}
			encoded, err := json.Marshal(filtered)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), "trigger0") || strings.Contains(string(encoded), fakeWord) {
				t.Fatalf("original text is left: %s", encoded)
			}
			failed := filtered.Messages[1]
			want := core.IngestMessage{Role: core.RoleTool, Content: FailedText, Raw: failedRaw, ToolName: FailedText, ExternalID: "2", TurnID: "turn", AgentID: "agent"}
			if failed != want {
				t.Fatalf("message = %+v", failed)
			}
			if filtered.Messages[2].ExternalID == filtered.Messages[3].ExternalID || filtered.Messages[2].ExternalID == "" {
				t.Fatal("two failed messages without an ID would be stored as one")
			}
		})
	}
}

func TestIdentifierSurvivesAPanicInADetector(t *testing.T) {
	policy := panickingPolicy(t, diskPolicy{})
	first, _ := policy.RedactIdentifier(panicTrigger + "1")
	second, _ := policy.RedactIdentifier(panicTrigger + "2")
	if strings.Contains(first, "trigger") || first == second {
		t.Fatalf("identifiers = %q, %q", first, second)
	}
}

func TestTryRedactTextReportsAFailureWithoutTheText(t *testing.T) {
	policy := panickingPolicy(t, diskPolicy{})
	redacted, _, err := policy.TryRedactText(panicTrigger)
	if !errors.Is(err, ErrDetectorFailed) || redacted != "" || strings.Contains(err.Error(), "trigger") {
		t.Fatalf("redacted = %q, err = %v", redacted, err)
	}
	if text, _ := policy.RedactText(panicTrigger); text != FailedText {
		t.Fatalf("text = %q", text)
	}
}
