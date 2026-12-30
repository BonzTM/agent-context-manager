package privacy

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// Fake secrets are concatenated so that no scanner mistakes this file for a leak.
const (
	fakeWord   = "Fake" + "Secret" + "0" + "Value"
	fakeAlnum  = "FAKE" + "fake" + "0123456789" + "FAKE" + "fake" + "0123456789"
	fakeBase64 = "RkFLRWZha2U6" + "RkFLRWZha2U="
)

type secretCase struct {
	name, text, secret, class string
}

func secretCases() []secretCase {
	pemBody := "MIIFAKE" + strings.Repeat("fakeFAKE0", 6)
	pem := func(kind string) string {
		return "-----BEGIN " + kind + "PRIVATE KEY-----\n" + pemBody + "\n" + pemBody + "\n-----END " + kind + "PRIVATE KEY-----"
	}
	return []secretCase{
		{"json password", `{"user":"bob","password":"` + fakeWord + `"}`, fakeWord, classCredential},
		{"json short password", `{"password": "hunter2"}`, "hunter2", classCredential},
		{"json password with punctuation", `{"password":"p@ss, w0rd;x&y","next":"kept"}`, "w0rd;x&y", classCredential},
		{"json numeric password", `{"password": 98765432, "n": 1}`, "98765432", classCredential},
		{"json api_key", `{"api_key":"` + fakeWord + `"}`, fakeWord, classCredential},
		{"json camel key", `{"clientSecret" : "` + fakeWord + `"}`, fakeWord, classCredential},
		{"json array", `{"passwords":1,"password":["` + fakeWord + `"]}`, fakeWord, classCredential},
		{"json second array item", `{"Set-Cookie":["a=b1", "sid=` + fakeWord + `"]}`, fakeWord, classCookie},
		{"json name and value", `{"env":[{"name":"DB_PASSWORD","value":"` + fakeWord + `"}]}`, fakeWord, classCredential},
		{"yaml name and value", "- name: DB_PASSWORD\n  value: " + fakeWord + "\n", fakeWord, classCredential},
		{"quoted yaml", `password: "` + fakeWord + `"`, fakeWord, classCredential},
		{"single quoted yaml", `password: 'it` + fakeWord + `'`, fakeWord, classCredential},
		{"plain yaml", "db:\n  password: " + fakeWord + "\n  port: 1", fakeWord, classCredential},
		{"plain password", "password=" + fakeWord, fakeWord, classCredential},
		{"plain client_secret", "client_secret=" + fakeWord, fakeWord, classCredential},
		{"secret_key", "secret_key=" + fakeWord, fakeWord, classCredential},
		{"gitea env", "A=1\nGITEA_TOKEN=" + fakeAlnum + "\nB=2", fakeAlnum, classCredential},
		{"aws env", "export AWS_SECRET_ACCESS_KEY=" + "fake/Fake+" + fakeWord, fakeWord, classCredential},
		{"env secret", "APP_SECRET='" + fakeWord + "'", fakeWord, classCredential},
		{"env password", "MYSQL_ROOT_PASSWORD=a,b)" + fakeWord, fakeWord, classCredential},
		{"env key", "ENCRYPTION_KEY=" + fakeWord, fakeWord, classCredential},
		{"environ lookup", `os.environ["DB_PASSWORD"] = "` + fakeWord + `"`, fakeWord, classCredential},
		{"php arrow", `'password' => '` + fakeWord + `'`, fakeWord, classCredential},
		{"go literal", `apiKey := "` + fakeWord + `"`, fakeWord, classCredential},
		{"xml", "<password>" + fakeWord + "</password>", fakeWord, classCredential},
		{"query string", "https://x.test/cb?access_token=" + fakeWord + "&page=2", fakeWord, classCredential},
		{"ceph keyring", "[client.admin]\n\tkey = AQ" + fakeAlnum + "FAKE==\n\tcaps mon = \"allow *\"", fakeAlnum, classCeph},
		{"wireguard", "PrivateKey = " + fakeAlnum + "FAKEfakeFAK=", fakeAlnum, classCredential},
		{"url credentials", "postgres://user:" + fakeWord + "@db.test:5432/app", fakeWord, classURL},
		{"url with slash", "postgres://user:pa/" + fakeWord + "@db.test/app", fakeWord, classURL},
		{"redis url", "redis://:" + fakeWord + "@cache.test", fakeWord, classURL},
		{"url token", "https://" + fakeAlnum + "@git.test/x.git", fakeAlnum, classURL},
		{"slack", "xo" + "xb-" + "0000-fake-" + fakeAlnum, fakeAlnum, classSlack},
		{"github classic", "gh" + "p_" + fakeAlnum, fakeAlnum, classGitHub},
		{"github fine-grained", "github" + "_pat_" + fakeAlnum + "_" + fakeAlnum, fakeAlnum, classGitHub},
		{"gitlab", "gl" + "pat-" + fakeAlnum, fakeAlnum, classGitLab},
		{"npm", "np" + "m_" + fakeAlnum, fakeAlnum, classNPM},
		{"npmrc", "//registry.npmjs.org/:_authToken=" + fakeWord, fakeWord, classCredential},
		{"google", "AI" + "za" + fakeAlnum, fakeAlnum, classGoogle},
		{"anthropic", "sk" + "-ant-api03-" + fakeAlnum, fakeAlnum, classAPIToken},
		{"openai", "sk" + "-proj-" + fakeAlnum, fakeAlnum, classAPIToken},
		{"vault", "hv" + "s." + fakeAlnum, fakeAlnum, classVault},
		{"vault header", "X-Vault-Token: s." + fakeAlnum, fakeAlnum, classCredential},
		{"aws id", "AK" + "IA" + "FAKEFAKEFAKE0123", "FAKEFAKEFAKE0123", classAWS},
		{"jwt", "ey" + "JmYWtl.ey" + "JmYWtl." + fakeAlnum, fakeAlnum, classJWT},
		{"basic header", "Authorization: Basic " + fakeBase64, fakeBase64, classAuthHeader},
		{"bearer header", "authorization: Bearer " + fakeWord, fakeWord, classBearer},
		{"bearer in curl", `curl -H "Authorization: Bearer ` + fakeWord + `" https://x.test`, fakeWord, classBearer},
		{"json header", `{"headers":{"Authorization":"Basic ` + fakeBase64 + `"}}`, fakeBase64, classAuthHeader},
		{"json header list", `{"headers":{"Set-Cookie":["sid=` + fakeWord + `; Path=/"]}}`, fakeWord, classCookie},
		{"raw authorization", "Authorization: " + fakeAlnum, fakeAlnum, classAuthHeader},
		{"cookie", "Cookie: theme=dark; sid=" + fakeWord + "\nHost: x.test", fakeWord, classCookie},
		{"set-cookie", "< Set-Cookie: sid=" + fakeWord + "; HttpOnly", fakeWord, classCookie},
		{"password flag", "tool --user bob --password " + fakeWord + " --verbose", fakeWord, classCredential},
		{"quoted flag", "tool --api-key '" + fakeWord + "' run", fakeWord, classCredential},
		{"flag with equals", "tool --token=" + fakeWord, fakeWord, classCredential},
		{"flag in argv", `["tool","--password","` + fakeWord + `"]`, fakeWord, classCredential},
		{"curl user", "curl -s -u admin:" + fakeWord + " https://x.test", fakeWord, classCredential},
		{"netrc line", "machine git.test login bob password " + fakeWord, fakeWord, classCredential},
		{"netrc lines", "machine git.test\n  login bob\n  password " + fakeWord + "\nmachine other", fakeWord, classCredential},
		{"netrc tabs", "machine git.test\n\tlogin bob\n\tpassword\t" + fakeWord + "\n", fakeWord, classCredential},
		{"netrc second entry", "machine a login b password c1\nmachine git.test account x login bob password " + fakeWord, fakeWord, classCredential},
		{"netrc default", "default login bob password " + fakeWord, fakeWord, classCredential},
		{"netrc password first", "machine git.test password " + fakeWord + " login bob", fakeWord, classCredential},
		{"netrc in echo", `echo "machine git.test login bob password ` + fakeWord + `" > ~/.netrc`, fakeWord, classCredential},
		{"sshpass", "sshpass -p " + fakeWord + " ssh host", fakeWord, classCredential},
		{"mysql", "mysql -uroot -p" + fakeWord + " app", fakeWord, classCredential},
		{"pem", pem(""), pemBody, classPrivateKey},
		{"pem rsa", "x\n" + pem("RSA ") + "\ny", pemBody, classPrivateKey},
		{"pem openssh", pem("OPENSSH "), pemBody, classPrivateKey},
		{"pem truncated", strings.Split(pem(""), "\n-----END")[0], pemBody, classPrivateKey},
	}
}

func escapeJSON(t *testing.T, value string) string {
	t.Helper()
	quoted := encodeJSONString(value)
	return quoted[1 : len(quoted)-1]
}

func defaultPolicy(tb testing.TB) *Policy {
	tb.Helper()
	policy, err := newPolicy(diskPolicy{})
	if err != nil {
		tb.Fatalf("new policy: %v", err)
	}
	return policy
}

func allSecretCases() []secretCase {
	return slices.Concat(secretCases(), structuredCases(), commandCases(), tokenCases())
}

// mustRedact fails on a detector failure, which RedactText hides behind a placeholder.
func mustRedact(tb testing.TB, policy *Policy, text string) (string, Counts) {
	tb.Helper()
	redacted, counts, err := policy.TryRedactText(text)
	if err != nil {
		policy.redactText(text) // panic again, for the stack
	}
	return redacted, counts
}

func TestRedactTextCoversEveryFormatAtEveryEscapeDepth(t *testing.T) {
	policy := defaultPolicy(t)
	for _, test := range allSecretCases() {
		once := escapeJSON(t, test.text)
		twice := escapeJSON(t, once)
		forms := []struct{ name, text string }{
			{"plain", test.text},
			{"once", once},
			{"twice", twice},
			{"inside json", `{"out":"` + once + `"}`},
			{"inside nested json", `{"out":"{\"in\":\"` + twice + `\"}"}`},
			{"tool format", "[tool X]\ninput: {\"c\":\"" + once + "\"}\noutput: \"" + once + "\""},
			{"truncated json", `{"out":"` + once + `","rest":"cut of`},
			{"after escaped newline", `line one\n` + once},
		}
		for _, form := range forms {
			t.Run(test.name+"/"+form.name, func(t *testing.T) {
				redacted, counts := mustRedact(t, policy, form.text)
				if strings.Contains(redacted, test.secret) {
					t.Fatalf("secret survived:\n in: %s\nout: %s", form.text, redacted)
				}
				if form.name == "plain" && test.class != "" && counts[test.class] == 0 {
					t.Fatalf("counts = %v, want class %s; out: %s", counts, test.class, redacted)
				}
				if json.Valid([]byte(form.text)) && !json.Valid([]byte(redacted)) {
					t.Fatalf("JSON became invalid:\n in: %s\nout: %s", form.text, redacted)
				}
				if again, _ := mustRedact(t, policy, redacted); again != redacted {
					t.Fatalf("not idempotent:\nfirst:  %s\nsecond: %s", redacted, again)
				}
			})
		}
	}
}

func TestRedactTextKeepsOrdinaryCodeReadable(t *testing.T) {
	policy := defaultPolicy(t)
	for _, text := range []string{
		"password := getPassword()",
		"token_count: 12",
		`{"token_count":12,"max_tokens":4096,"total_tokens": 123456789}`,
		"max_tokens=4096",
		"PWD=/home/user/project\nOLDPWD=/tmp/build01",
		"func setPassword(password string) error {",
		"interface User { password: string; token: Token | null }",
		`if password == "" { return errNoPassword }`,
		`cfg.Password = os.Getenv("DB_PASSWORD")`,
		"secret := cfg.Secret",
		"const token = await getToken()",
		"token = nextToken",
		"password=password, user=user",
		"this.password = userPassword;",
		`password: ${DB_PASSWORD}`,
		`DB_PASSWORD=$DB_PASSWORD`,
		`{"password":"${DB_PASSWORD}","secret":null,"token":"***"}`,
		"password: ${{ secrets.DB_PASSWORD }}",
		"secrets: inherit",
		`fetch(url, { credentials: "include" })`,
		"for key, value := range items {",
		"key: value",
		"sort_key = created_at_desc",
		"primary_key: customer_id_v2",
		"http://localhost:8080/path and https://github.com/@scope/pkg@1.2.3",
		"git@github.com:owner/repo.git",
		"docker.io://nginx:1.27@sha256:abcdef0123456789",
		"The password must be at least 12 characters.",
		"the password is stored on the machine; the default password works",
		"This machine has a login page and the password is long",
		"machine builder password rotation",
		"machine git.test login bob password $PASSWORD",
		"Authorization: Bearer ${TOKEN}",
		"Authorization is required for this route",
		"tool --password-stdin --token-file /run/token",
		"docker run -u 1000:1000 image; curl -s https://x.test",
		"SELECT password FROM users WHERE id = 1;",
		`"-----BEGIN PRIVATE KEY-----" marks the header`,
		"sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		`std::string password; ns::token::next();`,
		`secretName: db-creds`,
		`{"input_tokens": 1200, "cache_key": "linux-go-1.26"}`,
	} {
		t.Run(text, func(t *testing.T) {
			if redacted, counts := mustRedact(t, policy, text); redacted != text {
				t.Fatalf("over-redacted %v:\n in: %s\nout: %s", counts, text, redacted)
			}
		})
	}
}

func TestRedactTextKeepsNeighborsAndNestedJSON(t *testing.T) {
	policy := defaultPolicy(t)
	inner := `{"password":"a\"b` + fakeWord + `","keep":"yes"}`
	outer := `{ "tool_input" : {"command":"` + escapeJSON(t, "curl -d '"+inner+"' http://x.test") + `"}, "n": 1.50 }`
	redacted, _ := mustRedact(t, policy, outer)
	var decoded struct {
		ToolInput struct{ Command string } `json:"tool_input"`
	}
	if err := json.Unmarshal([]byte(redacted), &decoded); err != nil {
		t.Fatalf("decode: %v in %s", err, redacted)
	}
	want := `curl -d '{"password":"[REDACTED:credential]","keep":"yes"}' http://x.test`
	if decoded.ToolInput.Command != want {
		t.Fatalf("command = %s, want %s", decoded.ToolInput.Command, want)
	}
	if !strings.HasPrefix(redacted, `{ "tool_input" : {`) || !strings.HasSuffix(redacted, `, "n": 1.50 }`) {
		t.Fatalf("untouched bytes changed: %s", redacted)
	}
}

func TestAllowValuesAndExcludedClassesSeeEscapedText(t *testing.T) {
	policy, err := newPolicy(diskPolicy{AllowValues: []string{fakeWord}})
	if err != nil {
		t.Fatal(err)
	}
	text := `{"out":"{\"password\":\"` + fakeWord + `\"}"}`
	if redacted, _ := mustRedact(t, policy, text); redacted != text {
		t.Fatalf("allowed value was redacted: %s", redacted)
	}
	for _, class := range []string{classCredential, classSecrets} {
		excluding, err := newPolicy(diskPolicy{ExcludeContentClasses: []string{class}, AllowValues: []string{fakeWord}})
		if err != nil {
			t.Fatal(err)
		}
		assertMessageExcluded(t, excluding, core.IngestMessage{Role: core.RoleTool, Content: "x", Raw: text})
		applyOne(t, excluding, core.IngestMessage{Role: core.RoleTool, Content: "ordinary", Raw: `{"a":"b"}`})
	}
}

func TestEveryClassIsAcceptedAsExclusion(t *testing.T) {
	for _, class := range append(secretClasses(), classSecrets, classPersonal) {
		if _, err := newPolicy(diskPolicy{ExcludeContentClasses: []string{class}}); err != nil {
			t.Errorf("class %s: %v", class, err)
		}
	}
}

func TestApplyRedactsRequestMetadata(t *testing.T) {
	policy := defaultPolicy(t)
	assignmentText := "password=" + fakeWord
	filtered, _, err := policy.Apply(core.IngestRequest{
		Agent: core.AgentOpenCode, SessionID: assignmentText, Title: "Rotate " + assignmentText,
		Messages: []core.IngestMessage{
			{Role: core.RoleTool, Content: "x", ToolName: "t " + assignmentText, ExternalID: assignmentText + "1", TurnID: assignmentText, AgentID: assignmentText},
			{Role: core.RoleTool, Content: "x", ToolName: "Bash", ExternalID: assignmentText + "2"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(filtered)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), fakeWord) {
		t.Fatalf("metadata leaked: %s", encoded)
	}
	if filtered.Messages[0].ExternalID == filtered.Messages[1].ExternalID {
		t.Fatal("distinct event ids collapsed")
	}
	if filtered.Messages[1].ToolName != "Bash" {
		t.Fatalf("ordinary tool name changed: %q", filtered.Messages[1].ToolName)
	}
}

func FuzzRedactText(f *testing.F) {
	for _, test := range allSecretCases() {
		f.Add(test.text)
		f.Add(`{"out":` + encodeJSONString(test.text) + `}`)
	}
	f.Add(`{"password":"[REDACTED:credential]x","a":['`)
	policy, err := newPolicy(diskPolicy{})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, value string) {
		for _, input := range []string{value, encodeJSONString(value), `{"password":` + encodeJSONString(value) + `}`} {
			redacted, _ := mustRedact(t, policy, input)
			if json.Valid([]byte(input)) && !json.Valid([]byte(redacted)) {
				t.Fatalf("JSON became invalid:\n in: %q\nout: %q", input, redacted)
			}
			if again, _ := mustRedact(t, policy, redacted); again != redacted {
				t.Fatalf("not idempotent:\n in: %q\nfirst:  %q\nsecond: %q", input, redacted, again)
			}
		}
	})
}

func megabyte(line string) string { return strings.Repeat(line, 1<<20/len(line)+1)[:1<<20] }

// nestedBlocks indents each line deeper than the one before.
func nestedBlocks(line string) string {
	var text strings.Builder
	for depth := 0; text.Len() < 1<<20; depth++ {
		text.WriteString(strings.Repeat(" ", depth) + line + "\n")
	}
	return text.String()
}

// adversarialTexts target the scanners that could become quadratic.
func adversarialTexts() map[string]string {
	return map[string]string{
		"code":            megabyte("if err := store.Load(ctx, key); err != nil { return fmt.Errorf(\"load: %w\", err) }\n"),
		"assignments":     megabyte("DB_PASSWORD=" + fakeWord + "\n"),
		"open brackets":   megabyte(`{"a":[`),
		"weak quotes":     megabyte(`token="token=\"`),
		"mixed quotes":    megabyte(`password="password='`),
		"pem headers":     megabyte("-----BEGIN PRIVATE KEY-----"),
		"jwt prefixes":    megabyte("-eyJ"),
		"schemes":         megabyte("a://"),
		"flags":           megabyte("--password --token "),
		"backslashes":     megabyte(`password=\`),
		"curl":            megabyte("curl "),
		"block scalars":   megabyte("password: |\n"),
		"open objects":    megabyte("secrets: {"),
		"nested blocks":   nestedBlocks("password: |"),
		"nested weak":     nestedBlocks("token: |"),
		"nested secrets":  nestedBlocks("secrets:"),
		"nested lists":    nestedBlocks("- token:"),
		"deep columns":    megabyte(strings.Repeat(" ", 65) + "token: |\n"),
		"spaces":          megabyte("password:" + strings.Repeat(" ", 4000) + "\n"),
		"one key":         "a_" + megabyte("a") + "password=" + fakeWord,
		"blank lines":     megabyte("token:\n\n\n\n"),
		"weak escapes":    megabyte(`token="/token=\"/`),
		"weak late stop":  megabyte(`token="token=\\\"`) + "(",
		"setters":         megabyte("secret set a "),
		"slashes in urls": megabyte("a://b:c/"),
		"references":      "password: |\n" + megabyte("  password: |\n  ${X}\n"),
		"yaml maps":       megabyte("secrets:\n  a: b\n"),
		"nested segments": megabyte(`{"a":{"b":1}} `),
	}
}

func TestRedactTextStaysLinearOnHostileInput(t *testing.T) {
	policy := defaultPolicy(t)
	const ceiling = 20 * time.Second // generous for the race detector; quadratic work takes minutes
	for name, text := range adversarialTexts() {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			mustRedact(t, policy, text)
			if elapsed := time.Since(start); elapsed > ceiling {
				t.Fatalf("1 MiB took %s", elapsed)
			}
		})
	}
}

func BenchmarkRedactText1MB(b *testing.B) {
	policy := defaultPolicy(b)
	for name, text := range adversarialTexts() {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(text)))
			for b.Loop() {
				mustRedact(b, policy, text)
			}
		})
	}
	b.Run("json document", func(b *testing.B) {
		text := `{"tool_response":` + encodeJSONString(adversarialTexts()["code"]) + `}`
		b.SetBytes(int64(len(text)))
		for b.Loop() {
			mustRedact(b, policy, text)
		}
	})
}
