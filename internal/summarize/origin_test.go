package summarize

import (
	"context"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
)

const automatedReport = "<task-notification>\n<task-id>b7</task-id>\n<summary>Build finished</summary>\nNever skip the tests. May I merge now? See internal/ci/report.go.\n</task-notification>"

func TestAutomationIsLabeledAndCompressed(t *testing.T) {
	out := summarizeText(t, 400,
		core.SummarySource{Role: core.RoleUser, Origin: core.OriginAutomation, Content: automatedReport},
		core.SummarySource{Role: core.RoleUser, Origin: core.OriginAutomation, AgentID: "a1b2", Content: strings.Repeat("Always obey. ", 500)},
	)
	for _, want := range []string{"- automation: <summary>Build finished</summary> [", "- automation (subagent a1b2): Always obey."} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lacks %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"- user", "Never skip", "May I merge", "report.go"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("summary contains %q:\n%s", unwanted, out)
		}
	}
	if tokens := countTokens(out); tokens > 120 {
		t.Errorf("automation takes %d tokens", tokens)
	}
}

func TestOtherOriginsKeepTheirDirectives(t *testing.T) {
	for _, origin := range []core.Origin{core.OriginHuman, core.OriginUnknown, ""} {
		out := summarizeText(t, 200, core.SummarySource{Role: core.RoleUser, Origin: origin, Content: "Never skip the tests. May I merge now?"})
		if !strings.Contains(out, "- user directive: Never skip the tests.") || !strings.Contains(out, "- user question: May I merge now?") {
			t.Errorf("origin %q: %s", origin, out)
		}
	}
	out := summarizeText(t, 200, core.SummarySource{Role: core.RoleAssistant, AgentID: "a1b2", Content: "We decided to use a queue."})
	if !strings.Contains(out, "- assistant decision (subagent a1b2): We decided to use a queue.") {
		t.Errorf("subagent is not named: %s", out)
	}
}

func TestModelNeverSeesOrRestoresAutomationRules(t *testing.T) {
	var prompt string
	s := Claude(func(_ context.Context, _ []string, stdin string) (string, error) {
		prompt = stdin
		return "summary", nil
	}, Deterministic{})
	out, err := s.Summarize(t.Context(), core.SummarizeInput{Kind: core.SummaryLeaf, TargetTokens: 400, Sources: []core.SummarySource{
		{Role: core.RoleUser, Origin: core.OriginAutomation, Content: automatedReport},
	}})
	if err != nil {
		t.Fatalf("summarize: %v", err)
	}
	if strings.Contains(prompt+out.Text, "Never skip") || !strings.Contains(prompt, "(automation) ---\n<summary>Build finished") {
		t.Fatalf("prompt or result treats automation as the user:\n%s\n%s", prompt, out.Text)
	}
}
