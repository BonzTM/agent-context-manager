package privacy

import (
	"fmt"
	"regexp"
	"strings"
)

// Redaction classes. The first seven names and personal-data predate the
// others and are part of the exclude_content_classes contract.
const (
	classPrivateKey = "private-key"
	classAWS        = "aws-key"
	classGitHub     = "github-token"
	classAPIToken   = "api-token"
	classJWT        = "jwt"
	classBearer     = "bearer-token"
	classCredential = "credential"
	classGitLab     = "gitlab-token"
	classNPM        = "npm-token"
	classGoogle     = "google-api-key"
	classSlack      = "slack-token"
	classVault      = "vault-token"
	classCeph       = "ceph-key"
	classURL        = "url-credential"
	classAuthHeader = "auth-header"
	classCookie     = "cookie"
	classPersonal   = "personal-data"
	classSecrets    = "secrets"
)

func secretClasses() []string {
	return []string{
		classPrivateKey, classAWS, classGitHub, classAPIToken, classJWT, classBearer, classCredential, classGitLab,
		classNPM, classGoogle, classSlack, classVault, classCeph, classURL, classAuthHeader, classCookie,
	}
}

// shapeSpec recognizes a secret by its own format. gates are literals of which
// at least one must occur before the expression runs; most text has none.
type shapeSpec struct {
	class      string
	gates      []string
	expression *regexp.Regexp
	accept     func(string) bool
}

type detectorSet struct {
	shapes   []shapeSpec
	commands []shapeSpec
	markup   *regexp.Regexp
	named    *regexp.Regexp
	netrc    *regexp.Regexp
	personal *regexp.Regexp
}

// boundary stands in for \b. A token directly after an escaped newline
// (\nghp_...) has a letter before it, which \b would treat as the same word.
const boundary = `(?:^|[^A-Za-z0-9]|\\[nrt])`

func shapeExpressions() []struct {
	class, body string
	gates       []string
	accept      func(string) bool
} {
	return []struct {
		class, body string
		gates       []string
		accept      func(string) bool
	}{
		{classAWS, `(?:AKIA|ASIA)[A-Z0-9]{16}\b`, []string{"AKIA", "ASIA"}, nil},
		{classGitHub, `(?:gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,})`, []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}, nil},
		{classGitLab, `(?:gl(?:pat|dt|rt|rtr|ptt|cbt|soat|ft|imt|agent|oas|ffct)-[A-Za-z0-9_.=-]{16,}|GR1348941[A-Za-z0-9_-]{16,})`, []string{"gl", "GR1348941"}, nil},
		{classNPM, `npm_[A-Za-z0-9]{20,}`, []string{"npm_"}, nil},
		{classGoogle, `(?:AIza[A-Za-z0-9_-]{30,}|GOCSPX-[A-Za-z0-9_-]{20,}|ya29\.[A-Za-z0-9_-]{20,})`, []string{"AIza", "GOCSPX-", "ya29."}, nil},
		{classSlack, `(?:xox[a-z]-[A-Za-z0-9-]{10,}|xapp-[A-Za-z0-9-]{10,}|hooks\.slack\.com/(?:services|workflows)/[A-Za-z0-9/_-]{16,})`, []string{"xox", "xapp-", "hooks.slack.com/"}, nil},
		{classVault, `hv[sbr]\.[A-Za-z0-9_-]{16,}`, []string{"hvs.", "hvb.", "hvr."}, nil},
		{classCeph, `AQ[A-Za-z0-9+/]{10,}={1,2}`, []string{"AQ"}, nil},
		{classJWT, `eyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`, []string{"eyJ"}, nil},
		{classAPIToken, `(?:sk-[A-Za-z0-9_-]{20,}|[rs]k_(?:live|test)_[A-Za-z0-9]{16,}|SG\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}|do[opr]_v1_[a-f0-9]{32,}|hf_[A-Za-z0-9]{24,}|pypi-[A-Za-z0-9_-]{32,}|dckr_(?:pat|oat)_[A-Za-z0-9_-]{16,}|tskey-[A-Za-z0-9-]{16,}|AGE-SECRET-KEY-1[A-Z0-9]{32,})`, []string{"sk-", "k_live_", "k_test_", "SG.", "_v1_", "hf_", "pypi-", "dckr_", "tskey-", "AGE-SECRET-KEY-1"}, nil},
		{classBearer, `(?i:Bearer)[ \t]+([A-Za-z0-9._~+/=-]{12,})`, []string{"earer", "EARER"}, func(token string) bool {
			return !isRedacted(token) && (hasDigit(token) || len(token) >= 16)
		}},
	}
}

func compileDetectors() (*detectorSet, error) {
	set := &detectorSet{}
	for _, spec := range shapeExpressions() {
		body := spec.body
		if spec.class != classBearer {
			body = "(" + body + ")"
		}
		compiled, err := compileExpression(spec.class, boundary+body)
		if err != nil {
			return nil, err
		}
		set.shapes = append(set.shapes, shapeSpec{spec.class, spec.gates, compiled, spec.accept})
	}
	notNumeric := func(value string) bool { return strings.Trim(value, "0123456789") != "" }
	for _, command := range []struct {
		gate, body string
	}{
		{"curl", boundary + `curl\b[^\n|;]*?[ \t](?:-u|--user|--proxy-user)[ =]*\\*["']?[^\s:"'\\]+:([^\s"'\\]+)`},
		{"sshpass", boundary + `sshpass[ \t]+-p[ \t]*\\*["']?([^\s"'\\]+)`},
		{"mysql", boundary + `mysql(?:dump|admin)?[ \t][^\n|;]*?-p([^\s"'\\]+)`},
	} {
		compiled, err := compileExpression(command.gate, command.body)
		if err != nil {
			return nil, err
		}
		set.commands = append(set.commands, shapeSpec{classCredential, []string{command.gate}, compiled, notNumeric})
	}
	var err error
	if set.markup, err = compileExpression("markup", `<([A-Za-z0-9_.:-]+)>([^<>\n]+)</`); err != nil {
		return nil, err
	}
	const quote = `\\*["']?`
	named := `(?i)\bname` + quote + `:[ \t]*` + quote + `([A-Za-z0-9_.-]+)` + quote +
		`[ \t]*(?:,|\r?\n|\\+n)(?:\s|\\+[nrt])*` + quote + `value` + quote + `:[ \t]*`
	if set.named, err = compileExpression("name/value", named); err != nil {
		return nil, err
	}
	const gap = `(?:\s|\\+[nrt])+`
	netrc := boundary + `(?:machine` + gap + `[^\s\\]+|default)` + gap + `((?:(?:login|account)` + gap + `[^\s\\]+` + gap + `)*)password` + gap
	if set.netrc, err = compileExpression("netrc", netrc); err != nil {
		return nil, err
	}
	personal := `(?i)\b[0-9]{3}-[0-9]{2}-[0-9]{4}\b|\b[A-Z0-9._%+-]+@[A-Z0-9.-]+\.[A-Z]{2,}\b`
	set.personal, err = compileExpression(classPersonal, personal)
	return set, err
}

func compileExpression(name, expression string) (*regexp.Regexp, error) {
	compiled, err := regexp.Compile(expression)
	if err != nil {
		return nil, fmt.Errorf("privacy: compile %s detector: %w", name, err)
	}
	return compiled, nil
}

func (r *redactor) shapes(value string) string {
	for _, spec := range r.detectors.shapes {
		value = r.shape(value, spec)
	}
	return value
}

func (r *redactor) commandCredentials(value string) string {
	for _, spec := range r.detectors.commands {
		value = r.shape(value, spec)
	}
	return value
}

func (r *redactor) shape(value string, spec shapeSpec) string {
	if !r.enabled(spec.class) || !containsAny(value, spec.gates) {
		return value
	}
	output := splicer{source: value}
	for _, match := range spec.expression.FindAllStringSubmatchIndex(value, -1) {
		secret := value[match[2]:match[3]]
		if isRedacted(secret) || isReference(secret) || (spec.accept != nil && !spec.accept(secret)) {
			continue
		}
		if marker, ok := r.marker(spec.class, secret); ok {
			output.replace(match[2], match[3], marker)
		}
	}
	return output.result()
}

func containsAny(value string, literals []string) bool {
	for _, literal := range literals {
		if strings.Contains(value, literal) {
			return true
		}
	}
	return false
}

const (
	pemBegin = "-----BEGIN "
	pemEnd   = "-----END "
	pemDash  = "-----"
	// minPEMBody separates a truncated key from a mention of the header.
	minPEMBody = 16
	maxPEMType = 64
)

// privateKeys redacts PEM and PGP private-key blocks. Line breaks may be real
// or escaped at any depth, and a truncated block loses its remaining body.
func (r *redactor) privateKeys(value string) string {
	if !r.enabled(classPrivateKey) || !strings.Contains(value, pemBegin) {
		return value
	}
	output := splicer{source: value}
	for index := 0; ; {
		offset := strings.Index(value[index:], pemBegin)
		if offset < 0 {
			return output.result()
		}
		start := index + offset
		body, ok := privateKeyHeader(value, start, pemBegin)
		if !ok {
			index = start + len(pemBegin)
			continue
		}
		end := privateKeyEnd(value, body)
		index = end
		if end == body {
			continue
		}
		if marker, ok := r.marker(classPrivateKey, value[start:end]); ok {
			output.replace(start, end, marker)
		}
	}
}

func privateKeyHeader(value string, start int, label string) (after int, ok bool) {
	from := start + len(label)
	line := value[from:min(len(value), from+maxPEMType)]
	kind, _, found := strings.Cut(line, pemDash)
	if !found || !strings.Contains(kind, "PRIVATE KEY") {
		return 0, false
	}
	return from + len(kind) + len(pemDash), true
}

// privateKeyEnd returns the end of the block whose body starts at body. It
// looks only as far as the next BEGIN line, so the search stays linear.
func privateKeyEnd(value string, body int) int {
	block := value[body:]
	if next := strings.Index(block, pemBegin); next >= 0 {
		block = block[:next]
	}
	if end := strings.Index(block, pemEnd); end >= 0 {
		if after, ok := privateKeyHeader(value, body+end, pemEnd); ok {
			return after
		}
	}
	length := strings.IndexFunc(block, func(c rune) bool { return !isPEMBody(c) })
	if length < 0 {
		length = len(block)
	}
	length = len(strings.TrimRight(block[:length], "\\ \t\r\n"))
	if length < minPEMBody {
		return body
	}
	return body + length
}

func isPEMBody(c rune) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.ContainsRune("+/=\\-:, \t\r\n", c)
}

const (
	maxURLAuthority = 1024
	// minURLToken is the shortest lone user part that reads as an access token,
	// as in https://TOKEN@host.
	minURLToken = 20
)

// urlCredentials redacts the password of scheme://user:password@host.
func (r *redactor) urlCredentials(value string) string {
	if !r.enabled(classURL) {
		return value
	}
	output := splicer{source: value}
	for index := 0; ; {
		offset := strings.Index(value[index:], "://")
		if offset < 0 {
			return output.result()
		}
		start := index + offset + len("://")
		index = start
		secretStart, secretEnd := urlSecret(value, start)
		if secretEnd <= secretStart {
			continue
		}
		index = secretEnd
		if marker, ok := r.marker(classURL, value[start:secretEnd]); ok {
			output.replace(secretStart, secretEnd, marker)
		}
	}
}

// urlSecret locates the secret in the user information that starts at start.
func urlSecret(value string, start int) (from, to int) {
	authority := value[start:min(len(value), start+maxURLAuthority)]
	if end := strings.IndexAny(authority, " \t\r\n\"'`<>\\|"); end >= 0 {
		authority = authority[:end]
	}
	// A password may contain an unencoded slash, but a numeric port may not
	// precede one: http://host:8080/@scope is not a credential.
	host := authority
	if end := strings.IndexAny(authority, "/?#"); end >= 0 {
		host = authority[:end]
	}
	at := strings.LastIndex(host, "@")
	if at < 0 {
		_, port, found := strings.Cut(host, ":")
		if !found || strings.Trim(port, "0123456789") == "" {
			return 0, 0
		}
		at = strings.Index(authority, "@")
	}
	if at <= 0 || strings.HasPrefix(authority[at+1:], "sha256:") {
		return 0, 0
	}
	user, password, found := strings.Cut(authority[:at], ":")
	if !found {
		if len(user) >= minURLToken && hasDigit(user) && !isRedacted(user) && !isReference(user) {
			return start, start + at
		}
		return 0, 0
	}
	if password == "" || isRedacted(password) || isReference(password) {
		return 0, 0
	}
	return start + len(user) + 1, start + at
}
