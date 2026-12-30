package privacy

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// planted returns a fake secret that is unique for its position.
func planted(position string) string { return "Fake" + "7Leak" + position + "0123" }

// longDocument builds a structured text of count entries. The first, middle and
// last one hold a planted secret, and filler goes into the entries between them.
type longDocument struct {
	name       string
	head, tail string
	entry      func(index int, secret string) string
	between    string
}

func longDocuments() []longDocument {
	format := func(layout string) func(int, string) string {
		return func(index int, secret string) string { return fmt.Sprintf(layout, index, secret) }
	}
	value := func(layout string) func(int, string) string {
		return func(_ int, secret string) string { return fmt.Sprintf(layout, secret) }
	}
	documents := []longDocument{
		{"yaml map", "credentials:\n", "\nport: 1\n", format("  key%d: %s"), "\n"},
		{"yaml nested map", "secrets:\n", "\n", format("  app%d:\n    db: %s"), "\n"},
		{"brace map", "secrets = {\n", "\n}\n", format("  key%d: \"%s\","), "\n"},
		{"json map", `{"secrets":{"z":1`, `}}`, format(`,"key%d":"%s"`), ""},
		{"json list", `{"passwords":["x"`, `]}`, value(`,"%s"`), ""},
		{"json pairs", `{"env":[{}`, `]}`, format(`,{"n":%d,"name":"DB_PASSWORD","value":"%s"}`), ""},
		{"yaml pairs", "env:\n", "\n", format("- n: %d\n- name: DB_PASSWORD\n  value: %s"), "\n"},
		{"env file", "", "\n", format("APP%d_PASSWORD=%s"), "\n"},
		{"one long line", "", "", format("a%d_token=%s"), "&"},
		{"block scalar", "password: |\n", "\nport: 1\n", format("  %d \"quoted\" %s"), "\n"},
		{"block scalar crlf", "password: |\r\n", "\r\nport: 1\r\n", format("  %d \"quoted\" %s"), "\r\n"},
		{"block scalar with templates", "password: |\n", "\n", format("  ${X%d} %s"), "\n"},
		{"flags", "tool", "\n", format(" --n %d --password %s"), ""},
		{"netrc", "", "\n", format("machine h%d.test login bob password %s"), "\n"},
		{"urls", "", "\n", format("https://u%d:%s@h.test/p"), " "},
		{"xml", "<x>", "</x>", format("<n>%d</n><password>%s</password>"), "\n"},
		{"kubernetes", "kind: Secret\ndata:\n", "\n", format("  key%d: %s"), "\n"},
	}
	keys := []string{"secrets", "credentials", "token", "api_key", "passwords"}
	documents = slices.Grow(documents, 3*len(keys))
	for _, key := range keys {
		documents = append(documents,
			longDocument{"list below " + key, key + ":\n", "\nport: 1\n", value("  - %s"), "\n"},
			longDocument{"flush list below " + key, key + ":\n", "\nport: 1\n", value("- %s"), "\n"},
			longDocument{"inline list of " + key, key + ": [\"x\"", "]\n", value(", \"%s\""), ""})
	}
	return documents
}

func (d longDocument) build(count int, filler string) (text string, secrets []string) {
	marks := map[int]string{0: planted("first"), count / 2: planted("middle"), count - 1: planted("last")}
	var output strings.Builder
	output.WriteString(d.head)
	for index := range count {
		if index > 0 {
			output.WriteString(d.between)
		}
		secret, ok := marks[index]
		if ok {
			secrets = append(secrets, secret)
		} else {
			secret = filler
		}
		output.WriteString(d.entry(index, secret))
	}
	output.WriteString(d.tail)
	return output.String(), secrets
}

func assertRedacted(t *testing.T, policy *Policy, text string, secrets []string) {
	t.Helper()
	redacted, _ := mustRedact(t, policy, text)
	for _, secret := range secrets {
		if at := strings.Index(redacted, secret); at >= 0 {
			t.Fatalf("%s survived at %d of %d", secret, at, len(redacted))
		}
	}
	if json.Valid([]byte(text)) && !json.Valid([]byte(redacted)) {
		t.Fatal("JSON became invalid")
	}
	if again, _ := mustRedact(t, policy, redacted); again != redacted {
		t.Fatal("not idempotent")
	}
}

func escapeTimes(t *testing.T, text string, depth int) string {
	t.Helper()
	for range depth {
		text = escapeJSON(t, text)
	}
	return text
}

func TestLongStructuresAreRedactedToTheEnd(t *testing.T) {
	policy := defaultPolicy(t)
	for _, document := range longDocuments() {
		for depth := range 3 {
			t.Run(fmt.Sprintf("%s/%d", document.name, depth), func(t *testing.T) {
				text, secrets := document.build(1500, "my-app-secret-é1")
				escaped := escapeTimes(t, text, depth)
				assertRedacted(t, policy, escaped, secrets)
				assertRedacted(t, policy, `{"out":"`+escapeJSON(t, escaped)+`"}`, secrets)
			})
		}
	}
}

func TestReportedListDoesNotPanic(t *testing.T) {
	policy := defaultPolicy(t)
	for _, key := range []string{"secrets", "credentials", "token", "api_key", "passwords"} {
		var text strings.Builder
		text.WriteString(key + ":\n")
		for index := range 1500 {
			fmt.Fprintf(&text, "- my-app-secret-%d\n", index)
		}
		redacted, _ := mustRedact(t, policy, text.String())
		if left := strings.Count(redacted, "my-app-secret-"); left != 0 {
			t.Errorf("%s: %d entries stayed", key, left)
		}
	}
}

// Every size around a former limit moves each entry boundary across it.
func TestSizesAroundPowersOfTwo(t *testing.T) {
	policy := defaultPolicy(t)
	for _, limit := range []int{64, 128, 1024, 16 << 10} {
		for size := limit - 12; size <= limit+12; size++ {
			secret := planted("edge")
			for name, text := range map[string]string{
				"list":       "secrets:\n- " + strings.Repeat("é", size/2) + strings.Repeat("x", size%2) + "\n- " + secret + "\n",
				"map":        "secrets:\n  a: " + strings.Repeat("x", size) + "\n  b: " + secret + "\n",
				"braces":     `secrets = { a: "` + strings.Repeat("é", size/2) + `", b: "` + secret + `" }`,
				"spaces":     "password:" + strings.Repeat(" ", size) + secret,
				"key spaces": "password" + strings.Repeat(" ", size) + "= " + secret,
				"json space": `{"password"` + strings.Repeat(" ", size) + `:"` + secret + `"}`,
				"key":        strings.Repeat("a", size) + "_password=" + secret,
				"json key":   `{"` + strings.Repeat("a.", size/2) + `password":"` + secret + `"}`,
				"flag":       "--" + strings.Repeat("a", size) + "-password " + secret,
				"weak":       `token="` + strings.Repeat("x1", size/2) + secret + `"`,
				"url":        "https://bob:" + strings.Repeat("x", size) + secret + "@h.test",
				"header":     "Authorization: Bearer " + strings.Repeat("x", size) + secret,
				"block":      "password: |\n  " + strings.Repeat("é", size/2) + "\n  " + secret + "\n",
				"indent":     strings.Repeat(" ", size) + "password: |\n" + strings.Repeat(" ", size+2) + secret + "\n",
			} {
				redacted, _ := mustRedact(t, policy, text)
				if strings.Contains(redacted, secret) {
					t.Errorf("%s of %d: the secret survived", name, size)
				}
				if again, _ := mustRedact(t, policy, redacted); again != redacted {
					t.Errorf("%s of %d: not idempotent", name, size)
				}
			}
		}
	}
}

func TestExcludedPathIsFoundInLargePayloads(t *testing.T) {
	policy, err := newPolicy(diskPolicy{ExcludePaths: []string{"/private/*"}})
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"file_path":"/private/x","n":[` + strings.Repeat("1,", 30_000) + `1]}`
	assertMessageExcluded(t, policy, core.IngestMessage{Role: core.RoleTool, Content: "x", Raw: raw})
}

func plainFiller(filler string) string {
	return strings.Map(func(c rune) rune {
		if c > 127 || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return c
		}
		return '_'
	}, strings.ToValidUTF8(filler, "é"))
}

func FuzzLongStructures(f *testing.F) {
	documents := longDocuments()
	for shape := range documents {
		f.Add(uint8(shape), uint16(300), uint8(shape%3), "my-app-secret-é")
	}
	policy := defaultPolicy(f)
	f.Fuzz(func(t *testing.T, shape uint8, count uint16, depth uint8, filler string) {
		if len(filler) > 256 {
			filler = filler[:256]
		}
		text, secrets := documents[int(shape)%len(documents)].build(3+int(count)%1200, "v"+plainFiller(filler))
		text = escapeTimes(t, text, int(depth)%3)
		assertRedacted(t, policy, text, secrets)
		assertRedacted(t, policy, `{"out":`+encodeJSONString(text)+`}`, secrets)
	})
}

// FuzzPaddedStructures moves arbitrary text across every offset of a document.
func FuzzPaddedStructures(f *testing.F) {
	f.Add("secrets:\n- ", "é", uint16(8190), "\n- x")
	f.Add(`{"secrets":{"a":"`, `\"`, uint16(4096), `"}}`)
	f.Add("password: |\n  ", "a\n  ", uint16(1000), "\nb: 1")
	f.Add("token=\\\"", "token=\\\"", uint16(900), " (")
	policy := defaultPolicy(f)
	f.Fuzz(func(t *testing.T, head, unit string, count uint16, tail string) {
		if len(unit) > 64 || len(head) > 512 || len(tail) > 512 {
			return
		}
		text := head + strings.Repeat(unit, int(count)%(1+(64<<10)/max(len(unit), 1))) + tail
		for _, input := range []string{text, encodeJSONString(text), `{"password":` + encodeJSONString(text) + `}`} {
			assertRedacted(t, policy, input, nil)
		}
	})
}
