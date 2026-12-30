package privacy

import (
	"encoding/base64"
	"strings"
)

// tokenShape is the declarative form of a shapeSpec. body has at most one group;
// without one, the whole body is the secret.
type tokenShape struct {
	class, body string
	gates       []string
	accept      func(string) bool
}

// base64PEM is the encoded form of "-----BEGIN ".
const base64PEM = "LS0tLS1CRUdJTi"

func tokenShapes() []tokenShape {
	return []tokenShape{
		{classPrivateKey, `(` + base64PEM + `[A-Za-z0-9+/=]{20,}(?:(?:\s|\\+[nrt])+[A-Za-z0-9+/=]{20,})*)`, []string{base64PEM}, encodesPrivateKey},
		{classPrivateKey, `\\*"(?:d|k|p|q|dp|dq|qi)\\*"\s*:\s*\\*"([A-Za-z0-9_-]{20,})`, []string{`"kty"`, `\"kty\`}, nil},
		{classAWS, `(?:AKIA|ASIA)[A-Z0-9]{16}\b`, []string{"AKIA", "ASIA"}, nil},
		{classGitHub, `(?:gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,})`, []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}, nil},
		{classGitLab, `(?:gl(?:pat|dt|rt|rtr|ptt|cbt|soat|ft|imt|agent|oas|ffct)-[A-Za-z0-9_.=-]{16,}|GR1348941[A-Za-z0-9_-]{16,})`, []string{"gl", "GR1348941"}, nil},
		{classNPM, `npm_[A-Za-z0-9]{20,}`, []string{"npm_"}, nil},
		{classGoogle, `(?:AIza[A-Za-z0-9_-]{30,}|GOCSPX-[A-Za-z0-9_-]{20,}|ya29\.[A-Za-z0-9_-]{20,})`, []string{"AIza", "GOCSPX-", "ya29."}, nil},
		{classSlack, `(?:xox[a-z]-[A-Za-z0-9-]{10,}|xapp-[A-Za-z0-9-]{10,}|hooks\.slack\.com\\*/(?:services|workflows|triggers)\\*/[A-Za-z0-9/\\_-]{16,})`, []string{"xox", "xapp-", "hooks.slack.com"}, nil},
		{classVault, `hv[sbr]\.[A-Za-z0-9_-]{16,}`, []string{"hvs.", "hvb.", "hvr."}, nil},
		{classCeph, `AQ[A-Za-z0-9+/]{10,}={1,2}`, []string{"AQ"}, nil},
		{classJWT, `eyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`, []string{"eyJ"}, nil},
		prefixedTokens(),
		{classAPIToken, `[0-9]{8,10}:(AA[A-Za-z0-9_-]{30,})`, []string{":AA"}, nil},
		{classAPIToken, `(?:discord|discordapp)\.com\\*/api\\*/(?:v[0-9]+\\*/)?webhooks\\*/[0-9]+\\*/([A-Za-z0-9_-]{20,})`, []string{"webhooks"}, nil},
		{classAPIToken, `webhook\.office\.com\\*/([A-Za-z0-9/\\@_-]{32,})`, []string{"webhook.office.com"}, nil},
		{classAPIToken, `sig=([A-Za-z0-9%+/_-]{24,}=*)`, []string{"sig="}, hasDigit},
		{classAPIToken, `X-(?:Amz|Goog)-Signature=([0-9a-f]{20,})`, []string{"-Signature="}, nil},
		{classAPIToken, `[A-Za-z0-9_~.]{3}8Q~[A-Za-z0-9_~.-]{31,}`, []string{"8Q~"}, nil},
		{classAPIToken, `[0-9a-f]{32}-us[0-9]{1,2}\b`, []string{"-us"}, nil},
		{classAPIToken, `[A-Za-z0-9]{14}\.atlasv1\.[A-Za-z0-9_=-]{40,}`, []string{".atlasv1."}, nil},
		{classCredential, `\$(?:2[abxy]|[156y]|apr1|argon2(?:id|i|d))\$[A-Za-z0-9./$=,+-]{20,}`, []string{"$2", "$1$", "$5$", "$6$", "$y$", "$apr1$", "$argon2"}, nil},
		{classBearer, `(?i:Bearer)[ \t]+([A-Za-z0-9._~+/=-]{12,})`, []string{"earer", "EARER"}, func(token string) bool {
			return hasDigit(token) || len(token) >= 16
		}},
	}
}

// prefixedTokens covers products whose tokens start with a fixed prefix. It is
// one expression, so that ordinary text pays only for the literal search.
func prefixedTokens() tokenShape {
	const word, hex = `[A-Za-z0-9_-]`, `[0-9a-f]`
	products := []struct{ literal, tail string }{
		{"sk-", word + `{20,}`}, // OpenAI, Anthropic, OpenRouter and others
		{"sk_live_", word + `{16,}`},
		{"sk_test_", word + `{16,}`},
		{"rk_live_", word + `{16,}`},
		{"rk_test_", word + `{16,}`},
		{"whsec_", `[A-Za-z0-9+/=_-]{20,}`},
		{"SG.", word + `{16,}\.` + word + `{16,}`},
		{"dop_v1_", hex + `{32,}`},
		{"doo_v1_", hex + `{32,}`},
		{"dor_v1_", hex + `{32,}`},
		{"hf_", `[A-Za-z0-9]{24,}`},
		{"pypi-", word + `{32,}`},
		{"dckr_pat_", word + `{16,}`},
		{"dckr_oat_", word + `{16,}`},
		{"tskey-", word + `{16,}`},
		{"AGE-SECRET-KEY-1", `[A-Z0-9]{32,}`},
		{"gsk_", `[A-Za-z0-9]{20,}`},
		{"xai-", word + `{20,}`},
		{"pplx-", `[A-Za-z0-9]{20,}`},
		{"tvly-", word + `{20,}`},
		{"r8_", `[A-Za-z0-9]{20,}`},
		{"csk-", `[A-Za-z0-9]{20,}`},
		{"lsv2_pt_", `[A-Za-z0-9_]{20,}`},
		{"lsv2_sk_", `[A-Za-z0-9_]{20,}`},
		{"ABSK", `[A-Za-z0-9+/=]{40,}`},
		{"crsr_", `[A-Za-z0-9]{20,}`},
		{"glsa_", word + `{20,}`},
		{"glc_", `[A-Za-z0-9+/=_-]{20,}`},
		{"lin_api_", `[A-Za-z0-9]{20,}`},
		{"lin_oauth_", `[A-Za-z0-9]{20,}`},
		{"shpat_", word + `{20,}`},
		{"shpca_", word + `{20,}`},
		{"shppa_", word + `{20,}`},
		{"shpss_", word + `{20,}`},
		{"ATATT3", `[A-Za-z0-9_=-]{20,}`},
		{"ATCTT3", `[A-Za-z0-9_=-]{20,}`},
		{"ATBB", `[A-Za-z0-9]{28,}`},
		{"ntn_", `[A-Za-z0-9]{20,}`},
		{"figd_", word + `{20,}`},
		{"PMAK-", word + `{20,}`},
		{"dapi", hex + `{32,}`},
		{"sbp_", `[A-Za-z0-9_]{20,}`},
		{"sb_secret_", word + `{20,}`},
		{"pscale_tkn_", `[A-Za-z0-9_.=-]{20,}`},
		{"pscale_pw_", `[A-Za-z0-9_.=-]{20,}`},
		{"pscale_oauth_", `[A-Za-z0-9_.=-]{20,}`},
		{"rubygems_", `[A-Za-z0-9]{20,}`},
		{"xkeysib-", word + `{20,}`},
		{"xsmtpsib-", word + `{20,}`},
		{"NRAK-", `[A-Za-z0-9]{20,}`},
		{"NRII-", word + `{20,}`},
		{"NRJS-", `[A-Za-z0-9]{16,}`},
		{"CFPAT-", word + `{20,}`},
		{"sgp_", `[A-Za-z0-9_]{20,}`},
		{"tfp_", `[A-Za-z0-9_.=-]{20,}`},
		{"sntrys_", `[A-Za-z0-9+/=_-]{20,}`},
		{"sntryu_", `[A-Za-z0-9]{20,}`},
		{"dp.pt.", `[A-Za-z0-9]{20,}`},
		{"dp.st.", `[A-Za-z0-9_.-]{20,}`},
		{"dp.ct.", `[A-Za-z0-9]{20,}`},
		{"dp.sa.", `[A-Za-z0-9]{20,}`},
		{"dt0c01.", `[A-Z0-9]{20,}\.[A-Z0-9]{40,}`},
		{"sq0csp-", word + `{20,}`},
		{"sq0atp-", word + `{20,}`},
		{"EAAA", word + `{50,}`},
		{"pul-", hex + `{32,}`},
		{"key-", hex + `{32}`},
		{"SK", hex + `{32}`},
		{"oy2", `[a-z0-9]{40,}`},
		{"sha256~", word + `{40,}`},
		{"PMAT-", `[A-Z0-9]{20,}`},
		{"FLWSECK", `[_A-Za-z0-9-]{20,}`},
		{"HRKU-", word + `{20,}`},
		{"rdme_", `[a-z0-9]{40,}`},
		{"fm1_", `[A-Za-z0-9+/=_-]{40,}`},
		{"fm2_", `[A-Za-z0-9+/=_-]{40,}`},
		{"fo1_", word + `{30,}`},
		{"ops_eyJ", `[A-Za-z0-9+/=_-]{40,}`},
		{"pat-na1-", `[0-9a-f-]{32,}`},
		{"pat-eu1-", `[0-9a-f-]{32,}`},
		{"AKCp", `[A-Za-z0-9]{60,}`},
		{"pnu_", `[a-z0-9]{30,}`},
	}
	shape := tokenShape{class: classAPIToken, gates: make([]string, 0, len(products))}
	bodies := make([]string, 0, len(products))
	for _, product := range products {
		shape.gates = append(shape.gates, product.literal)
		bodies = append(bodies, strings.ReplaceAll(product.literal, ".", `\.`)+product.tail)
	}
	shape.body = "(?:" + strings.Join(bodies, "|") + ")"
	return shape
}

// encodesPrivateKey separates an encoded key from an encoded certificate.
func encodesPrivateKey(encoded string) bool {
	const header = 64 // characters that hold the BEGIN line
	head := encoded[:min(len(encoded), header)]
	decoded, err := base64.StdEncoding.DecodeString(head[:len(head)/4*4])
	return err != nil || strings.Contains(string(decoded), "PRIVATE KEY")
}

// commandShape recognizes a secret argument of one program. body has one group.
type commandShape struct {
	gates []string
	body  string
	named bool // the first of two groups is a name that must read as a secret
}

func commandShapes() []commandShape {
	const (
		word  = `\\*["']?([^\s"'\\]+)`
		same  = `[^\n|;]*?`
		next  = `(?:[ \t]+|\\*["'],[ \t]*)`
		quote = `\\*["']?`
		name  = quote + `[^\s"'=,\\]*?([A-Za-z0-9_.-]+)` + quote
	)
	return []commandShape{
		{[]string{"curl"}, `curl\b` + same + `[ \t](?:-u|--user|--proxy-user)[ =]*` + quote + `[^\s:"'\\]+:([^\s"'\\]+)`, false},
		{[]string{"sshpass"}, `sshpass[ \t]+-p[ \t]*` + word, false},
		{[]string{"mysql", "mariadb"}, `(?:mysql|mariadb)(?:-?(?:dump|admin))?[ \t]` + same + `-p([^\s"'\\]+)`, false},
		{[]string{"redis-cli", "valkey-cli"}, `(?:redis|valkey)-cli\b` + same + next + `\\*["']?-a` + next + word, false},
		{[]string{" login"}, `(?:docker|podman|nerdctl|helm|oras|az|buildah|skopeo|crane)\b` + same + `[ \t]login\b` + same + `[ \t]-p[ \t=]*` + word, false},
		{[]string{"mongo"}, `mongo[a-z]*[ \t]` + same + `[ \t]?-p[ \t]+` + word, false},
		{[]string{"ldap"}, `ldap[a-z]+[ \t]` + same + `[ \t]?-w[ \t]*` + word, false},
		{[]string{"sudo"}, `(?:echo|printf)[ \t]+` + quote + `([^\s"'\\|]+)` + quote + `[ \t]*\|[ \t]*sudo[ \t]` + same + `(?:-S|--stdin)\b`, false},
		{[]string{"pass:"}, `-pass(?:in|out)?` + quote + `,?[ \t]+` + quote + `pass:([^\s"'\\]+)`, false},
		{[]string{"requirepass", "masterauth"}, `(?:requirepass|masterauth)[ \t]+` + word, false},
		{[]string{"wd="}, `(?i:pwd)=([^\s;"'\\]+)[;"'\\]`, false},
		{[]string{".pgpass"}, `[^\s:]+:(?:\*|[0-9]{2,5}):[^\s:]+:[^\s:]+:([^\s"'\\]+)`, false},
		{[]string{"dentified", "DENTIFIED"}, `(?i:identified[ \t]+(?:with[ \t]+\S+[ \t]+)?by)[ \t]+\\*'([^'\\\n]+)`, false},
		{[]string{"assword '", "ASSWORD '", `assword \'`, `ASSWORD \'`}, `(?i:password)[ \t]+\\*'([^'\\\n]+)\\*'`, false},
		{[]string{"setx", "setenv", "set ", "EnvironmentVariable"}, `(?:setx|setenv|set[ \t]+-[a-zA-Z-]+|(?:config(?:ure)?|secret|env)[ \t]+set|SetEnvironmentVariable\()[ \t]+?` + name + `(?:[ \t]+|,[ \t]*)` + word, true},
		{[]string{"setx", "setenv", "EnvironmentVariable"}, `(?:setx|setenv|SetEnvironmentVariable\()` + name + `(?:[ \t]+|,[ \t]*)` + word, true},
	}
}
