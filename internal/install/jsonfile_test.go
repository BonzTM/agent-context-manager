package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
)

func writeHostConfig(t *testing.T, content string, names ...string) (home, path string) {
	t.Helper()
	home = t.TempDir()
	path = filepath.Join(append([]string{home}, names...)...)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, content, 0o600)
	return home, path
}

// assertOnlyInsertions fails when text lost or changed a byte of original.
func assertOnlyInsertions(t *testing.T, original, text string) {
	t.Helper()
	rest := text
	for i := range len(original) {
		_, after, found := strings.Cut(rest, original[i:i+1])
		if !found {
			t.Fatalf("original text is not a subsequence from offset %d:\n%s", i, text)
		}
		rest = after
	}
}

func TestInstallKeepsTheUsersTextAsItIs(t *testing.T) {
	const settings = "{\r\n" +
		"\t\"zeta\": 12345678901234567890,\r\n" +
		"\t\"statusLine\": {\"command\": \"a && b <c>\", \"padding\": 1.0},\r\n" +
		"\t\"hooks\": {\r\n" +
		"\t\t\"Stop\": [ {\"hooks\": [{\"type\": \"command\", \"command\": \"echo done\"}]} ],\r\n" +
		"\t\t\"PreCompact\": []\r\n" +
		"\t},\r\n" +
		"\t\"permissions\": {\"deny\": [\"Read(.env)\"]},\r\n" +
		"\t\"alpha\": 1e2\r\n" +
		"}"
	home, path := writeHostConfig(t, settings, ".claude", "settings.json")
	if _, err := Run(core.AgentClaude, home, true); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, path)
	assertOnlyInsertions(t, settings, got)
	for _, want := range []string{
		"\t\"zeta\": 12345678901234567890,\r\n",
		`"command": "a && b <c>", "padding": 1.0`,
		`{"deny": ["Read(.env)"],"allow":["Bash(acm:*)"]}`,
		"\t\t\"UserPromptSubmit\": [\r\n\t\t\t{\r\n",
		"\t\"alpha\": 1e2\r\n}",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Count(got, "\n") != strings.Count(got, "\r\n") {
		t.Errorf("line endings are mixed:\n%q", got)
	}
}

func TestInstallWritesAReadableNewFile(t *testing.T) {
	for _, content := range []string{"", " \n", "{}"} {
		home, path := writeHostConfig(t, content, ".codex", "hooks.json")
		if _, err := Run(core.AgentCodex, home, true); err != nil {
			t.Fatal(err)
		}
		const start = `{
  "hooks": {
    "UserPromptSubmit": [
      {
        "hooks": [
          {
            "command": "acm hook --agent codex --event UserPromptSubmit",
            "type": "command"
          }
        ]
      }
    ],
    "PostToolUse": [
`
		if got := readFile(t, path); !strings.HasPrefix(got, start) {
			t.Errorf("content %q: got:\n%s", content, got)
		}
	}
}

func TestInstallAddsAfterTheUsersHooks(t *testing.T) {
	const hooks = `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo a"}]},{"hooks":[]}]}}`
	home, path := writeHostConfig(t, hooks, ".codex", "hooks.json")
	if _, err := Run(core.AgentCodex, home, true); err != nil {
		t.Fatal(err)
	}
	const want = `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo a"}]},{"hooks":[]},{"hooks":[{"command":"acm hook --agent codex --event Stop","type":"command"}]}]`
	if got := readFile(t, path); !strings.HasPrefix(got, want) {
		t.Fatalf("got:\n%s", got)
	}
}

func TestInstallRefusesAFileWithoutOneMeaning(t *testing.T) {
	tests := map[string]struct{ content, reason string }{
		"duplicate at the top":  {`{"model":"a","model":"b"}`, "duplicate"},
		"duplicate deep inside": {`{"env":{"A":"1","A":"2"}}`, "duplicate"},
		"damaged text":          {"{\"model\":\"\xff\"}", "UTF-8"},
		"comment":               {"{\n// mine\n}", "invalid character"},
		"array":                 {`[]`, "array"},
		"null":                  {`null`, "null"},
		"hooks of another type": {`{"hooks":"off"}`, `"hooks" is not an object`},
		"event of another type": {`{"hooks":{"Stop":{"hooks":[]}}}`, `"hooks.Stop" is not an array`},
		"trailing text":         {`{} {}`, "after top-level value"},
	}
	for name, test := range tests {
		for agent, file := range map[core.Agent][]string{
			core.AgentClaude: {".claude", "settings.json"},
			core.AgentCodex:  {".codex", "hooks.json"},
		} {
			t.Run(name+" "+string(agent), func(t *testing.T) {
				home, path := writeHostConfig(t, test.content, file...)
				_, err := Run(agent, home, true)
				if err == nil || !strings.Contains(err.Error(), test.reason) || !strings.Contains(err.Error(), path) {
					t.Fatalf("error = %v, want %q and the path", err, test.reason)
				}
				if got := readFile(t, path); got != test.content {
					t.Fatalf("the refused file changed:\n%s", got)
				}
			})
		}
	}
}

func TestInstallAntigravityRefusesABlockOfAnotherType(t *testing.T) {
	const content = `{"acm":[],"other":{"a":1}}`
	home, path := writeHostConfig(t, content, ".gemini", "config", "hooks.json")
	if _, err := Run(core.AgentAntigravity, home, true); err == nil {
		t.Fatal("expected an error")
	}
	if got := readFile(t, path); got != content {
		t.Fatalf("the refused file changed:\n%s", got)
	}
}
