package store

import (
	"strings"
	"testing"
)

func TestReduceRaw(t *testing.T) {
	long := strings.Repeat("abcdefgh ", 10)
	tool := `{"command":"` + long + `"}`
	content := "[tool Bash]\ninput: " + tool + "\noutput: " + `{"result":"` + long + `\u003cb\u003e"}`
	for _, test := range []struct{ name, raw, content, want string }{
		{"prompt", `{"cwd":"/w","prompt":"` + long + `","n":1}`, long, `{"cwd":"/w","n":1,"_acm_omitted":["prompt"]}`},
		{"escaped prompt", `{"prompt":"` + long + `\u0041\n"}`, long + "A\n", `{"_acm_omitted":["prompt"]}`},
		{"trimmed prompt differs", `{"lastUserInput":"` + long + `  "}`, long, ""},
		{"tool input", `{ "tool_input" : ` + tool + `, "keep" : [1, 2] }`, content, `{"keep":[1, 2],"_acm_omitted":["tool_input"]}`},
		{"nested arguments", `{"toolCall":{"name":"x","args":` + tool + `}}`, content, `{"toolCall":{"name":"x"},"_acm_omitted":["toolCall.args"]}`},
		{"result encoded by Go", `{"result":"` + long + `<b>"}`, content, `{"_acm_omitted":["result"]}`},
		{"redacted differently", `{"tool_input":{"command":"` + long + `[REDACTED:credential]"}}`, content, ""},
		{"path in the text stays", `{"transcript_path":"` + long + `"}`, long, ""},
		{"short value stays", `{"tool_input":{},"pad":"` + long + `"}`, "input: {}", ""},
		{"marker from the host", `{"_acm_omitted":[],"prompt":"` + long + `"}`, long, ""},
		{"duplicate name", `{"prompt":"x","prompt":"` + long + `"}`, long, ""},
		{"not an object", `["` + long + `"]`, long, ""},
		{"not JSON", long + long, long, ""},
		{"trailing data", `{"prompt":"` + long + `"} x`, long, ""},
		{"no content", `{"prompt":"` + long + `"}`, "", ""},
		{"empty", "", long, ""},
	} {
		want := test.want
		if want == "" {
			want = test.raw
		}
		got := reduceRaw(test.raw, test.content)
		if got != want {
			t.Errorf("%s: %s\nwant %s", test.name, got, want)
		}
		if again := reduceRaw(got, test.content); again != got {
			t.Errorf("%s: a second reduction gives %s", test.name, again)
		}
	}
}
