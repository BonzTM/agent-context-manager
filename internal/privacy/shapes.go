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
	near       []string
}

type detectorSet struct {
	shapes     []shapeSpec
	commands   []shapeSpec
	markup     *regexp.Regexp
	named      *regexp.Regexp
	attributes *regexp.Regexp
	valueFirst *regexp.Regexp
	netrc      *regexp.Regexp
	kubernetes *regexp.Regexp
	setter     *regexp.Regexp
	personal   *regexp.Regexp
}

// boundary stands in for \b. A token directly after an escaped newline
// (\nghp_...) has a letter before it, which \b would treat as the same word.
const boundary = `(?:^|[^A-Za-z0-9]|\\[nrt])`

func compileDetectors() (*detectorSet, error) {
	set := &detectorSet{}
	for _, shape := range tokenShapes() {
		body := shape.body
		if !strings.Contains(strings.ReplaceAll(strings.ReplaceAll(body, `\(`, ""), "(?", ""), "(") {
			body = "(" + body + ")"
		}
		compiled, err := compileExpression(shape.class, shape.boundary()+body)
		if err != nil {
			return nil, err
		}
		set.shapes = append(set.shapes, shapeSpec{class: shape.class, gates: shape.gates, expression: compiled, accept: shape.accept, near: shape.near})
	}
	for _, command := range commandShapes() {
		compiled, err := compileExpression(command.gates[0], boundary+command.body)
		if err != nil {
			return nil, err
		}
		set.commands = append(set.commands, shapeSpec{class: classCredential, gates: command.gates, expression: compiled, accept: notNumeric})
	}
	return set, set.compileContexts()
}

func notNumeric(value string) bool { return strings.Trim(value, "0123456789") != "" }

// compileContexts compiles the expressions that only locate a name and a value.
func (set *detectorSet) compileContexts() error {
	const (
		quote = `\\*["']?`
		gap   = `(?:\s|\\+[nrt])+`
	)
	for _, context := range []struct {
		name, expression string
		target           **regexp.Regexp
	}{
		{"markup", `<([A-Za-z0-9_.:-]+)>(?:\s|\\+[nrt])*(?:<!\[CDATA\[)?([^<>]+?)(?:\s|\\+[nrt])*(?:\]\]>)?</`, &set.markup},
		{"name/value", `(?i)\bname` + quote + `:[ \t]*` + quote + `([A-Za-z0-9_.-]+)` + quote +
			`[ \t]*(?:,|\r?\n|\\+n)(?:\s|\\+[nrt])*` + quote + `value` + quote + `:[ \t]*`, &set.named},
		{"attribute pair", `(?i)\b(?:name|key)[ \t]*=[ \t]*\\*["']([A-Za-z0-9_.:-]+)\\*["']` + gap + `value[ \t]*=[ \t]*`, &set.attributes},
		{"value first", `(?i)\bvalue[ \t]*=[ \t]*\\*["']([^"'<>\\\n]+)\\*["']` + gap + `(?:name|key)[ \t]*=[ \t]*\\*["']([A-Za-z0-9_.:-]+)\\*["']`, &set.valueFirst},
		{"netrc", boundary + `(?:machine` + gap + `[^\s\\]+|default)` + gap + `((?:(?:login|account)` + gap + `[^\s\\]+` + gap + `)*)password` + gap, &set.netrc},
		{"setter", setterExpression, &set.setter},
		{"kubernetes secret", boundary + `kind` + quote + `:[ \t]*` + quote + `Secret\b`, &set.kubernetes},
		{classPersonal, `(?i)\b[0-9]{3}-[0-9]{2}-[0-9]{4}\b|\b[A-Z0-9._%+-]+@[A-Z0-9.-]+\.[A-Z]{2,}\b`, &set.personal},
	} {
		compiled, err := compileExpression(context.name, context.expression)
		if err != nil {
			return err
		}
		*context.target = compiled
	}
	return nil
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
	if !r.enabled(spec.class) || !containsAny(value, spec.gates) || (len(spec.near) > 0 && !containsAny(value, spec.near)) {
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
	authority := value[start:]
	if next := strings.Index(authority, "://"); next >= 0 {
		authority = authority[:next] // each URL is searched only up to the next one
	}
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
