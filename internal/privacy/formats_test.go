package privacy

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

const (
	fakeHex   = "0fa4e" + "0fa4e" + "0fa4e" + "0fa4e" + "0fa4e" + "0fa4e" + "0fa4e" + "0fa4e"
	fakeLower = "fake0fake1fake2fake3" + "fake4fake5fake6fake7"
)

func structuredCases() []secretCase {
	pem := "-----BEGIN RSA PRIVATE KEY-----\n" + strings.Repeat(fakeAlnum+"\n", 4) + "-----END RSA PRIVATE KEY-----\n"
	encoded := base64.StdEncoding.EncodeToString([]byte(pem))
	tail := encoded[60:120]
	return []secretCase{
		{"kubeconfig yaml", "users:\n- name: a\n  user:\n    client-key-data: " + encoded + "\n", tail, classPrivateKey},
		{"kubeconfig json", `{"user":{"client-key-data":"` + encoded + `"}}`, tail, ""},
		{"key data without pem", "client-key-data: " + fakeAlnum, fakeAlnum, classCredential},
		{"wrapped base64 pem", encoded[:76] + "\n" + encoded[76:152] + "\n" + encoded[152:], encoded[160:200], classPrivateKey},
		{"block literal", "db:\n  password: |\n    " + fakeWord + "\n  port: 1\n", fakeWord, classCredential},
		{"block folded", "password: >-\n  first\n  " + fakeWord + "\nport: 1\n", fakeWord, classCredential},
		{"block in list", "- password: |2-\n    " + fakeWord + "\n- other: 1", fakeWord, classCredential},
		{"value on next line", "password:\n  " + fakeWord + "\nport: 1", fakeWord, classCredential},
		{"plural string", `{"credentials":"` + fakeWord + `"}`, fakeWord, classCredential},
		{"plural passwords", `{"passwords": ["x1", "` + fakeWord + `"]}`, fakeWord, classCredential},
		{"plural secrets", `{"secrets":{"db":"` + fakeWord + `"}}`, fakeWord, classCredential},
		{"plural nested", `{"secrets":{"prod":{"db":["` + fakeWord + `"]}}}`, fakeWord, classCredential},
		{"plural tokens", `{"tokens":["` + fakeWord + `"]}`, fakeWord, classCredential},
		{"plural tokens object", `{"tokens":{"ci":"` + fakeWord + `"}}`, fakeWord, classCredential},
		{"plural api keys", `{"api_keys":["` + fakeWord + `"]}`, fakeWord, classCredential},
		{"plural in code", `secrets = { db: "` + fakeWord + `" }`, fakeWord, classCredential},
		{"plural yaml list", "passwords:\n  - x1\n  - " + fakeWord + "\nport: 1", fakeWord, classCredential},
		{"plural yaml flush list", "passwords:\n- '" + fakeWord + "'\n", fakeWord, classCredential},
		{"plural yaml map", "credentials:\n  db: " + fakeWord + "\n", fakeWord, classCredential},
		{"xml attribute", `<user name="bob" password="` + fakeWord + `"/>`, fakeWord, classCredential},
		{"xml spaced attribute", `<user password = '` + fakeWord + `' />`, fakeWord, classCredential},
		{"xml key and value", `<add key="DbPassword" value="` + fakeWord + `" />`, fakeWord, classCredential},
		{"kubernetes secret yaml", "apiVersion: v1\ndata:\n  anything: " + fakeBase64 + "\nkind: Secret\n", fakeBase64, classCredential},
		{"kubernetes secret json", `{"data":{"anything":"` + fakeBase64 + `"},"kind":"Secret"}`, fakeBase64, classCredential},
		{"docker config", `.dockerconfigjson: ` + fakeAlnum, fakeAlnum, classCredential},
		{"jwk", `{"kty":"OKP","crv":"Ed25519","d":"` + fakeAlnum + `","x":"pub"}`, fakeAlnum, classPrivateKey},
		{"sql identified by", "CREATE USER bob IDENTIFIED BY '" + fakeWord + "';", fakeWord, classCredential},
		{"sql password", "ALTER ROLE bob WITH PASSWORD '" + fakeWord + "';", fakeWord, classCredential},
		{"ado pwd", "Server=db;Uid=bob;Pwd=" + "hunter2" + ";", "hunter2", classCredential},
		{"pgpass", "cat ~/.pgpass\ndb.test:5432:app:bob:" + fakeWord + "\n", fakeWord, classCredential},
		{"redis conf", "requirepass " + fakeWord, fakeWord, classCredential},
		{"password hash", "bob:$2y$10$" + fakeAlnum + ":1", fakeAlnum, classCredential},
	}
}

func commandCases() []secretCase {
	return []secretCase{
		{"redis-cli", "redis-cli -h cache.test -a " + fakeWord + " ping", fakeWord, classCredential},
		{"redis-cli argv", `["redis-cli","-a","` + fakeWord + `"]`, fakeWord, classCredential},
		{"setx", "setx GITEA_TOKEN " + fakeWord, fakeWord, classCredential},
		{"setx quoted", `setx API_KEY "` + fakeWord + `" /M`, fakeWord, classCredential},
		{"fish", "set -x GITEA_TOKEN " + fakeWord, fakeWord, classCredential},
		{"fish global", "set -gx DB_PASSWORD '" + fakeWord + "'", fakeWord, classCredential},
		{"gh secret", "gh secret set DB_PASSWORD --body " + fakeWord, fakeWord, classCredential},
		{"gh secret quoted", `gh secret set DB_PASSWORD --env prod --body="` + fakeWord + `"`, fakeWord, classCredential},
		{"gh secret options first", "gh secret set -R o/r -b '" + fakeWord + "' DEPLOY", fakeWord, classCredential},
		{"az secret", "az keyvault secret set --vault-name v --name n --value " + fakeWord, fakeWord, classCredential},
		{"aws secret", "aws secretsmanager create-secret --name n --secret-string " + fakeWord, fakeWord, classCredential},
		{"aws parameter", "aws ssm put-parameter --name /db/x --type SecureString --value " + fakeWord, fakeWord, classCredential},
		{"aws configure profile", "aws configure set --profile p aws_secret_access_key " + fakeWord, fakeWord, classCredential},
		{"aws configure profile last", "aws configure set aws_secret_access_key " + fakeWord + " --profile p", fakeWord, classCredential},
		{"npm config global", "npm config set -g //registry.test/:_authToken " + fakeWord, fakeWord, classCredential},
		{"setx machine", "setx /M GITEA_TOKEN " + fakeWord, fakeWord, classCredential},
		{"fish options", "set -x -g GITEA_TOKEN " + fakeWord, fakeWord, classCredential},
		{"redis-cli option", "redis-cli --no-auth-warning -a " + fakeWord, fakeWord, classCredential},
		{"sudo printf", `printf '%s\n' "` + fakeWord + `" | sudo -S id`, fakeWord, classCredential},
		{"yaml flow list", "a: 1\npasswords: [\"x\", \"" + fakeWord + "\"]\n", fakeWord, classCredential},
		{"yaml flow map", "secrets: {\"db\": \"" + fakeWord + "\"}\n", fakeWord, classCredential},
		{"dockerfile env", "ENV DB_PASSWORD " + fakeWord, fakeWord, classCredential},
		{"plain set", "set DB_PASSWORD " + fakeWord, fakeWord, classCredential},
		{"kubectl literal", "kubectl create secret generic x --from-literal=foo=" + fakeWord, fakeWord, classCredential},
		{"yaml tag", "password: !!str " + fakeWord, fakeWord, classCredential},
		{"yaml anchor", "password: &x " + fakeWord, fakeWord, classCredential},
		{"yaml tagged block", "password: !custom |\n  " + fakeWord, fakeWord, classCredential},
		{"triple quotes", "password = \"\"\"\n" + fakeWord + "\n\"\"\"", fakeWord, classCredential},
		{"unquoted flow list", "secrets: [x, " + fakeWord + "]", fakeWord, classCredential},
		{"unquoted flow map", "passwords: { prod: x, dev: " + fakeWord + " }", fakeWord, classCredential},
		{"cdata", "<password><![CDATA[" + fakeWord + "]]></password>", fakeWord, classCredential},
		{"xml lines", "<password>\n  " + fakeWord + "\n</password>", fakeWord, classCredential},
		{"xml value first", `<add value="` + fakeWord + `" key="DbPassword"/>`, fakeWord, classCredential},
		{"csh", "setenv DB_PASSWORD " + fakeWord, fakeWord, classCredential},
		{"powershell", `$env:DB_PASSWORD = "` + fakeWord + `"`, fakeWord, classCredential},
		{"powershell method", `[Environment]::SetEnvironmentVariable("DB_PASSWORD", "` + fakeWord + `")`, fakeWord, classCredential},
		{"aws configure", "aws configure set aws_secret_access_key " + fakeWord, fakeWord, classCredential},
		{"npm config", "npm config set //registry.test/:_authToken " + fakeWord, fakeWord, classCredential},
		{"docker login", "docker login -u bob -p " + fakeWord + " registry.test", fakeWord, classCredential},
		{"openssl", "openssl rsa -in k.pem -passin pass:" + fakeWord, fakeWord, classCredential},
		{"sudo", "echo '" + fakeWord + "' | sudo -S id", fakeWord, classCredential},
		{"mongosh", "mongosh -u bob -p " + fakeWord + " db", fakeWord, classCredential},
		{"ldapsearch", "ldapsearch -x -D cn=a -w " + fakeWord + " -b dc=x", fakeWord, classCredential},
	}
}

func tokenCases() []secretCase {
	cases := []secretCase{
		{"telegram", "12345" + "67890:" + "AA" + fakeAlnum[:33], fakeAlnum[:33], classAPIToken},
		{"discord webhook", "https://discord" + ".com/api/webhooks/123456789012345678/" + fakeAlnum, fakeAlnum, classAPIToken},
		{"slack webhook", "https://hooks.slack" + ".com/services/T0000FAKE/B0000FAKE/" + fakeAlnum, fakeAlnum, classSlack},
		{"azure sas", "https://x.blob.core.windows.net/c?sv=2024-01-01&sp=r&sig=" + fakeAlnum + "%3D", fakeAlnum, classAPIToken},
		{"azure sas first", "https://x.test/c?sig=" + fakeAlnum + "%3D&sv=1", fakeAlnum, classAPIToken},
		{"aws presigned", "https://s3.test/o?X-Amz-Signature=" + fakeHex, fakeHex, classAPIToken},
		{"azure client secret", "abc" + "8Q~" + fakeAlnum[:34], fakeAlnum[:34], classAPIToken},
		{"mailchimp", fakeHex[:32] + "-us" + "12", fakeHex[:32], classAPIToken},
		{"terraform", "abcdefghijklmn" + ".atlasv1." + fakeAlnum + fakeAlnum, fakeAlnum, classAPIToken},
		{"openshift", "sha256" + "~" + fakeAlnum + "abcdefg", fakeAlnum, classAPIToken},
	}
	for name, prefix := range map[string]string{
		"groq": "gs" + "k_", "xai": "xa" + "i-", "grafana service": "gl" + "sa_", "grafana cloud": "gl" + "c_",
		"linear": "lin" + "_api_", "shopify": "shp" + "at_", "webhook": "wh" + "sec_", "atlassian": "ATA" + "TT3",
		"notion": "nt" + "n_", "perplexity": "pp" + "lx-", "replicate": "r" + "8_", "sentry": "sntr" + "ys_",
		"figma": "fi" + "gd_", "postman": "PM" + "AK-", "supabase": "sb" + "p_", "planetscale": "pscale" + "_tkn_",
		"rubygems": "ruby" + "gems_", "sendinblue": "xkey" + "sib-", "newrelic": "NR" + "AK-", "tavily": "tv" + "ly-",
		"langsmith": "ls" + "v2_pt_", "contentful": "CF" + "PAT-", "sourcegraph": "sg" + "p_", "typeform": "tf" + "p_",
		"doppler": "dp" + ".pt.", "square": "sq0" + "csp-",
	} {
		cases = append(cases, secretCase{name, prefix + fakeAlnum, fakeAlnum, classAPIToken})
	}
	for name, prefix := range map[string]string{"databricks": "da" + "pi", "pulumi": "pulumi pu" + "l-"} {
		cases = append(cases, secretCase{name, prefix + fakeHex, fakeHex, classAPIToken})
	}
	cases = append(cases,
		secretCase{"mailgun", "mailgun ke" + "y-" + fakeHex[:32], fakeHex[:32], classAPIToken},
		secretCase{"twilio", "Twilio S" + "K" + fakeHex[:32], fakeHex[:32], classAPIToken},
		secretCase{"square", "EAAA" + fakeAlnum + fakeAlnum[:24], fakeAlnum, classAPIToken})
	return append(cases, secretCase{"nuget", "oy" + "2" + fakeLower + "abc", fakeLower, classAPIToken})
}

func TestRedactTextKeepsPluralNamesAndNewFormatsReadable(t *testing.T) {
	policy := defaultPolicy(t)
	for _, text := range []string{
		`{"tokens": 1234, "secrets": 3, "passwords": 0}`,
		`{"usage":{"tokens":{"input":1200,"output":"3400","cache":"hit"}}}`,
		`{"tokens":["the","quick","brown"]}`,
		"tokens: 1200 used of 8000",
		`{"credentials":{"username":"bob","host":"db.test","type":"basic"}}`,
		`{"credentials":{"type":"object","properties":{"note":{"type":"string","description":"The text"}},"required":["note"]}}`,
		"secrets:\n  db_password:\n    file: ./db_password.txt\n  other:\n    external: true\n",
		"secrets: inherit",
		"const secrets: string[] = [];",
		"interface A { credentials: Credentials; tokens: Token[] }",
		"import secrets\nvalue = secrets.token_hex(16)",
		`"credentials": "include"`,
		"case password:\n    return checkPassword(ctx)",
		"The options are:\n  password: the secret you chose\n",
		"certificate-authority-data: " + base64.StdEncoding.EncodeToString([]byte("-----BEGIN CERTIFICATE-----\nZmFrZQ==\n-----END CERTIFICATE-----\n")),
		"kind: ConfigMap\ndata:\n  region: eu-central-1a\n",
		"description: |\n  This text explains the password rules.\nport: 1",
		"set -x\nset -euo pipefail",
		"set -x PATH /usr/local/bin $PATH",
		"setx EDITOR vim",
		"redis-cli -h cache.test -p 6379 ping",
		"docker run -p 8080:80 nginx",
		"main.go:1234:pkg:name:other",
		`<input type="password" name="new-password" id="p1"/>`,
		`<add key="Region" value="eu-central-1" />`,
		"https://x.test/a?sig=short&v=2",
		"mask-image, task-runner-with-a-very-long-name, risk-assessment-for-the-team",
		"key-value-store-implementation-notes",
		"SELECT 'x' AS password_hint;",
		"2026-12-29T10:11:12.123456:INFO:module:message",
		"data:image/png;base64,iVBORw0KGgo/" + "EAAA" + fakeAlnum + fakeAlnum + "/" + fakeAlnum,
		"iVBORw0KGgo" + "EAAA" + fakeAlnum + fakeAlnum + "+" + fakeAlnum,
		"cache restored from ke" + "y-" + fakeHex[:32],
		"part S" + "K" + fakeHex[:32] + " is in stock",
		`const tokens = { primary: "#1a2b3c4d", gap: "0.875rem", accent: "blue-500", text2: "gray-900-dark", w: "100%" }`,
		`{"tokens":{"color":{"bg":"#11223344"},"space":{"md":"1.125rem"}}}`,
		"gh secret set DB_PASSWORD --body $DB_PASSWORD",
		"gh secret set DB_PASSWORD < secret.txt",
		"gh secret list --env prod",
		"the secret set by the admin was rotated",
		"mongosh -p --host db.test",
		"--- PASS: TestFoo1234 (0.00s)",
		"unexpected token: Bar12345678",
		"parse error near token: Identifier123",
		`class="sk-circle-fade-dot-container-large"`,
		"sk-learn-is-a-python-package-for-ml and glc_context_initialization_failed_error",
		"idempotency_key: 0b1c2d3e-1111-2222",
		"set password requirements for all users",
		"const TOKENS = [a, b, c]; let tokens = [first, second]",
		`<svg d="M10 10L20 20" x="1"/>`,
	} {
		t.Run(text, func(t *testing.T) {
			for _, form := range []string{text, escapeJSON(t, text)} {
				if redacted, counts := mustRedact(t, policy, form); redacted != form {
					t.Fatalf("over-redacted %v:\n in: %s\nout: %s", counts, form, redacted)
				}
			}
		})
	}
}

func TestBlockScalarRedactionKeepsTheStructure(t *testing.T) {
	policy := defaultPolicy(t)
	in := "db:\n  password: |\n    one\n\n    two\n  port: 1\n"
	want := "db:\n  password: |\n    [REDACTED:credential]\n  port: 1\n"
	if got, _ := mustRedact(t, policy, in); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	document := `{"yaml":` + encodeJSONString(in) + `,"n":1}`
	got, _ := mustRedact(t, policy, document)
	var decoded struct{ YAML string }
	if err := json.Unmarshal([]byte(got), &decoded); err != nil || decoded.YAML != want {
		t.Fatalf("got %q, %v", decoded.YAML, err)
	}
}
