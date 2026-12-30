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
	// embedded marks a form that random base64 can contain, so nothing of that
	// alphabet may stand before it. near lists words of which one must occur in the
	// text, for a form that other identifiers share.
	embedded bool
	near     []string
}

func (shape tokenShape) boundary() string {
	if shape.embedded {
		return `(?:^|[^A-Za-z0-9+/_-]|\\[nrt])`
	}
	return boundary
}

// base64PEM is the encoded form of "-----BEGIN ".
const base64PEM = "LS0tLS1CRUdJTi"

func tokenShapes() []tokenShape {
	return []tokenShape{
		{classPrivateKey, `(` + base64PEM + `[A-Za-z0-9+/=]{20,}(?:(?:\s|\\+[nrt])+[A-Za-z0-9+/=]{20,})*)`, []string{base64PEM}, encodesPrivateKey, false, nil},
		{classPrivateKey, `\\*"(?:d|k|p|q|dp|dq|qi)\\*"\s*:\s*\\*"([A-Za-z0-9_-]{20,})`, []string{`"kty"`, `\"kty\`}, nil, false, nil},
		{classAWS, `(?:AKIA|ASIA)[A-Z0-9]{16}\b`, []string{"AKIA", "ASIA"}, nil, false, nil},
		{classGitHub, `(?:gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,})`, []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}, nil, false, nil},
		{classGitLab, `(?:gl(?:pat|dt|rt|rtr|ptt|cbt|soat|ft|imt|agent|oas|ffct)-[A-Za-z0-9_.=-]{16,}|GR1348941[A-Za-z0-9_-]{16,})`, []string{"gl", "GR1348941"}, nil, false, nil},
		{classNPM, `npm_[A-Za-z0-9]{20,}`, []string{"npm_"}, nil, false, nil},
		{classGoogle, `(?:AIza[A-Za-z0-9_-]{30,}|GOCSPX-[A-Za-z0-9_-]{20,}|ya29\.[A-Za-z0-9_-]{20,})`, []string{"AIza", "GOCSPX-", "ya29."}, nil, false, nil},
		{classSlack, `(?:xox[a-z]-[A-Za-z0-9-]{10,}|xapp-[A-Za-z0-9-]{10,}|hooks\.slack\.com\\*/(?:services|workflows|triggers)\\*/[A-Za-z0-9/\\_-]{16,})`, []string{"xox", "xapp-", "hooks.slack.com"}, nil, false, nil},
		{classVault, `hv[sbr]\.[A-Za-z0-9_-]{16,}`, []string{"hvs.", "hvb.", "hvr."}, nil, false, nil},
		{classCeph, `AQ[A-Za-z0-9+/]{10,}={1,2}`, []string{"AQ"}, nil, true, nil},
		{classJWT, `eyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`, []string{"eyJ"}, nil, false, nil},
		prefixedTokens(),
		{classAPIToken, `(EAAA[A-Za-z0-9_-]{60})(?:[^A-Za-z0-9+/=_-]|$)`, []string{"EAAA"}, hasDigit, true, nil},
		{classAPIToken, `ABSK[A-Za-z0-9+/=]{40,}`, []string{"ABSK"}, nil, true, nil},
		{classAPIToken, `(key-[0-9a-f]{32})(?:[^A-Za-z0-9+/=_-]|$)`, []string{"key-"}, nil, true, []string{"mailgun", "Mailgun", "MAILGUN"}},
		{classAPIToken, `(SK[0-9a-f]{32})(?:[^A-Za-z0-9+/=_-]|$)`, []string{"SK"}, nil, true, []string{"twilio", "Twilio", "TWILIO"}},
		{classAPIToken, `(pul-[0-9a-f]{32,})`, []string{"pul-"}, nil, true, []string{"pulumi", "Pulumi", "PULUMI"}},
		{classAPIToken, `[0-9]{8,10}:(AA[A-Za-z0-9_-]{30,})`, []string{":AA"}, nil, false, nil},
		{classAPIToken, `(?:discord|discordapp)\.com\\*/api\\*/(?:v[0-9]+\\*/)?webhooks\\*/[0-9]+\\*/([A-Za-z0-9_-]{20,})`, []string{"webhooks"}, nil, false, nil},
		{classAPIToken, `webhook\.office\.com\\*/([A-Za-z0-9/\\@_-]{32,})`, []string{"webhook.office.com"}, nil, false, nil},
		{classAPIToken, `sig=([A-Za-z0-9%+/_-]{24,}=*)`, []string{"sig="}, hasDigit, false, nil},
		{classAPIToken, `X-(?:Amz|Goog)-Signature=([0-9a-f]{20,})`, []string{"-Signature="}, nil, false, nil},
		{classAPIToken, `[A-Za-z0-9_~.]{3}8Q~[A-Za-z0-9_~.-]{31,}`, []string{"8Q~"}, nil, false, nil},
		{classAPIToken, `[0-9a-f]{32}-us[0-9]{1,2}\b`, []string{"-us"}, nil, false, nil},
		{classAPIToken, `[A-Za-z0-9]{14}\.atlasv1\.[A-Za-z0-9_=-]{40,}`, []string{".atlasv1."}, nil, false, nil},
		{classCredential, `\$(?:2[abxy]|[156y]|apr1|argon2(?:id|i|d))\$[A-Za-z0-9./$=,+-]{20,}`, []string{"$2", "$1$", "$5$", "$6$", "$y$", "$apr1$", "$argon2"}, nil, false, nil},
		{classBearer, `(?i:Bearer)[ \t]+([A-Za-z0-9._~+/=-]{12,})`, []string{"earer", "EARER"}, func(token string) bool {
			return hasDigit(token) || len(token) >= 16
		}, false, nil},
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
	shape := tokenShape{class: classAPIToken, accept: notWords, gates: make([]string, 0, len(products))}
	bodies := make([]string, 0, len(products))
	for _, product := range products {
		shape.gates = append(shape.gates, product.literal)
		bodies = append(bodies, strings.ReplaceAll(product.literal, ".", `\.`)+product.tail)
	}
	shape.body = "(?:" + strings.Join(bodies, "|") + ")"
	return shape
}

// notWords rejects names such as sk-circle-fade-dot: a token has digits, capitals
// or one unbroken part.
func notWords(token string) bool {
	if hasDigit(token) || token != strings.ToLower(token) {
		return true
	}
	tail := token[strings.IndexAny(token, "-_.")+1:]
	return !strings.ContainsAny(tail, "-_")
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
}

func commandShapes() []commandShape {
	const (
		word  = `\\*["']?([^\s"'\\-][^\s"'\\]*)`
		same  = `[^\n|;]*?`
		next  = `(?:[ \t]+|\\*["'],[ \t]*)`
		quote = `\\*["']?`
	)
	return []commandShape{
		{[]string{"curl"}, `curl\b` + same + `[ \t](?:-u|--user|--proxy-user)[ =]*` + quote + `[^\s:"'\\]+:([^\s"'\\]+)`},
		{[]string{"sshpass"}, `sshpass[ \t]+-p[ \t]*` + word},
		{[]string{"mysql", "mariadb"}, `(?:mysql|mariadb)(?:-?(?:dump|admin))?[ \t]` + same + `-p([^\s"'\\]+)`},
		{[]string{"redis-cli", "valkey-cli"}, `(?:redis|valkey)-cli\b` + same + next + `\\*["']?-a` + next + word},
		{[]string{" login"}, `(?:docker|podman|nerdctl|helm|oras|az|buildah|skopeo|crane)\b` + same + `[ \t]login\b` + same + `[ \t]-p[ \t=]*` + word},
		{[]string{"mongo"}, `mongo[a-z]*[ \t]` + same + `[ \t]?-p[ \t]+` + word},
		{[]string{"ldap"}, `ldap[a-z]+[ \t]` + same + `[ \t]?-w[ \t]*` + word},
		{[]string{"sudo"}, `(?:echo|printf)[ \t]+(?:-[neE]+[ \t]+|\\*'%s[^']*'[ \t]+|\\*"%s[^"]*"[ \t]+)?` + quote + `([^\s"'\\|]+)` + quote + `[ \t]*\|[ \t]*sudo[ \t]` + same + `(?:-S|--stdin)\b`},
		{[]string{"pass:"}, `-pass(?:in|out)?` + quote + `,?[ \t]+` + quote + `pass:([^\s"'\\]+)`},
		{[]string{"--from-literal"}, `create[ \t]+secret\b` + same + `--from-literal[= ]` + quote + `[^\s=]+=\\*["']?([^\s"'\\]+)`},
		{[]string{"requirepass", "masterauth"}, `(?:requirepass|masterauth)[ \t]+` + word},
		{[]string{"wd="}, `(?i:pwd)=([^\s;"'\\]+)[;"'\\]`},
		{[]string{".pgpass"}, `[^\s:]+:(?:\*|[0-9]{2,5}):[^\s:]+:[^\s:]+:([^\s"'\\]+)`},
		{[]string{"dentified", "DENTIFIED"}, `(?i:identified[ \t]+(?:with[ \t]+\S+[ \t]+)?by)[ \t]+\\*'([^'\\\n]+)`},
		{[]string{"assword '", "ASSWORD '", `assword \'`, `ASSWORD \'`}, `(?i:password)[ \t]+\\*'([^'\\\n]+)\\*'`},
	}
}
