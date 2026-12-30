package install

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/core"
)

// TestUpgradeAddsNewHooksAndKeepsTheRest starts from an installation by acm 1.4.
func TestUpgradeAddsNewHooksAndKeepsTheRest(t *testing.T) {
	for agent, file := range map[core.Agent]string{core.AgentClaude: ".claude/settings.json", core.AgentCodex: ".codex/hooks.json"} {
		t.Run(string(agent), func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, filepath.FromSlash(file))
			command := func(event string) string {
				return `{"type":"command","command":"/opt/bin/acm hook --agent ` + string(agent) + ` --event ` + event + `","timeout":9}`
			}
			before := `{"other":{"keep":1},"hooks":{"PreCompact":[{"hooks":[{"type":"command","command":"mine"}]}],` +
				`"Stop":[{"hooks":[` + command("Stop") + `]}],"UserPromptSubmit":[{"hooks":[` + command("UserPromptSubmit") + `]}],` +
				`"PostToolUse":[{"matcher":"Bash","hooks":[` + command("PostToolUse") + `]}],` +
				`"SessionStart":[{"matcher":"startup","hooks":[` + command("SessionStart") + `]}]}}`
			if err := writeText(path, before); err != nil {
				t.Fatal(err)
			}
			result, err := Run(agent, home, true)
			if err != nil {
				t.Fatal(err)
			}
			first := readFile(t, path)
			var config struct {
				Other map[string]int              `json:"other"`
				Hooks map[string][]map[string]any `json:"hooks"`
			}
			if err := json.Unmarshal([]byte(first), &config); err != nil {
				t.Fatal(err)
			}
			for _, spec := range agents.HookSpecs(agent) {
				want := map[string]int{"PreCompact": 2, "SessionStart": 2}[spec.Event]
				if got := len(config.Hooks[spec.Event]); got != max(want, 1) {
					t.Errorf("%s has %d entries, want %d", spec.Event, got, max(want, 1))
				}
			}
			// The user's entry keeps its position, on which Codex bases its trust.
			if config.Other["keep"] != 1 || !strings.Contains(asJSON(t, config.Hooks["PreCompact"][0]), `"mine"`) || strings.Count(first, "timeout") != 4 {
				t.Fatalf("existing entries changed:\n%s", first)
			}
			if noted := strings.Contains(strings.Join(result.Notes, "\n"), "/hooks"); noted != (agent == core.AgentCodex) {
				t.Fatalf("trust note present = %t", noted)
			}
			if _, err := Run(agent, home, true); err != nil || readFile(t, path) != first {
				t.Fatalf("second run changed the file: %v", err)
			}
		})
	}
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
