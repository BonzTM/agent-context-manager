package privacy

import (
	"strings"
	"testing"
	"time"
)

// A list that never closes must not be searched to the end for each of its names.
func TestUnclosedFlowListsStayLinear(t *testing.T) {
	policy := defaultPolicy(t)
	started := time.Now()
	policy.RedactText(strings.Repeat("passwords: [a,", 2<<20/14))
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("2 MiB took %s", elapsed)
	}
	got, _ := policy.RedactText("passwords: [" + fakeWord + ", " + fakeWord + "2]\nuser: ada")
	if strings.Contains(got, fakeWord) || !strings.Contains(got, "user: ada") {
		t.Fatalf("closed list = %q", got)
	}
}

func TestUnclosedFenceKeepsTheTextAfterItsValue(t *testing.T) {
	policy := defaultPolicy(t)
	const rest = "\nordinary text\nand more of it"
	for name, text := range map[string]string{
		"same line":  `password = """` + fakeWord + rest,
		"next line":  "password = \"\"\"\n" + fakeWord + rest,
		"code fence": "password: ```" + fakeWord + rest,
		"escaped":    `password = \"\"\"\n` + fakeWord + `\nordinary text` + rest,
	} {
		got, _ := policy.RedactText(text)
		if strings.Contains(got, fakeWord) || !strings.HasSuffix(got, rest) {
			t.Errorf("%s = %q", name, got)
		}
	}
	got, _ := policy.RedactText("password = \"\"\"\nfirst\n" + fakeWord + "\n\"\"\"\nafter")
	if strings.Contains(got, fakeWord) || !strings.HasSuffix(got, "after") {
		t.Errorf("closed fence = %q", got)
	}
}

func TestDeploymentTargetIsNotTheSecret(t *testing.T) {
	policy := defaultPolicy(t)
	got, _ := policy.RedactText("vercel env add API_KEY production " + fakeWord)
	if strings.Contains(got, fakeWord) || !strings.Contains(got, "API_KEY production ") {
		t.Fatalf("got %q", got)
	}
}
