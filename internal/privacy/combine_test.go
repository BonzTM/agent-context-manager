package privacy

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
)

func policyDir(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func applyContent(t *testing.T, policy *Policy, message core.IngestMessage) (string, bool) {
	t.Helper()
	out, _, err := policy.Apply(core.IngestRequest{SessionID: "plain", Messages: []core.IngestMessage{message}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Messages) == 0 {
		return "", false
	}
	return out.Messages[0].Content, true
}

func TestLoadCombinedAppliesTheMostRestrictiveSettingsInEitherOrder(t *testing.T) {
	first := policyDir(t, "redact = false\nignore_sessions = [\"a-*\"]\nexclude_tools = [\"Read\"]\n"+
		"exclude_content_classes = [\"personal-data\"]\nallow_values = [\"shared-value\", \"first-value\"]\n")
	second := policyDir(t, "stateless_sessions = [\"a-*\", \"b-*\"]\nexclude_paths = [\"/private/*\"]\nallow_values = [\"shared-value\"]\n")
	for _, dirs := range [][]string{{first, second}, {second, first}, {t.TempDir(), first, second}} {
		policy, err := LoadCombined(dirs)
		if err != nil {
			t.Fatal(err)
		}
		if policy.Mode("a-1") != SessionIgnore || policy.Mode("b-1") != SessionStateless {
			t.Fatalf("session rules were weakened: a=%s b=%s", policy.Mode("a-1"), policy.Mode("b-1"))
		}
		excluded := []core.IngestMessage{
			{ToolName: "Read", Content: "x"},
			{Content: "mail person@example.com"},
			{Content: "x", Raw: `{"file_path":"/private/x"}`},
		}
		for _, message := range excluded {
			if _, kept := applyContent(t, policy, message); kept {
				t.Fatalf("message was not excluded: %+v", message)
			}
		}
		if got, _ := applyContent(t, policy, core.IngestMessage{Content: "password=first-value"}); strings.Contains(got, "first-value") {
			t.Fatal("a value allowed by one policy only was not redacted")
		}
		if got, _ := applyContent(t, policy, core.IngestMessage{Content: "password=shared-value"}); !strings.Contains(got, "shared-value") {
			t.Fatal("a value allowed by every policy was redacted")
		}
	}
}

func TestLoadCombinedWithoutFilesUsesSecureDefaults(t *testing.T) {
	policy, err := LoadCombined([]string{t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := applyContent(t, policy, core.IngestMessage{Content: "password=not-a-real-one"}); strings.Contains(got, "not-a-real-one") {
		t.Fatal("default policy did not redact")
	}
}

func TestLoadCombinedRejectsAnyInvalidPolicy(t *testing.T) {
	if _, err := LoadCombined([]string{policyDir(t, "redact = true\n"), policyDir(t, "redact = [")}); err == nil {
		t.Fatal("invalid policy was ignored")
	}
}

// A new policy key must get a rule in restrict before this count changes.
func TestCombineCoversEveryPolicyKey(t *testing.T) {
	if got := reflect.TypeFor[diskPolicy]().NumField(); got != 8 {
		t.Fatalf("diskPolicy has %d keys, restrict handles 8", got)
	}
}
