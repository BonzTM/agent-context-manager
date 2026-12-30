package privacy

import (
	"strings"
	"unicode"
)

// valueForm describes how a value was written, which decides how much it must
// look like a secret before it is replaced.
type valueForm struct {
	quoted bool // inside quotes, or a JSON string
	env    bool // NAME=value with an upper-case name and no spaces
	block  bool // a YAML block of several lines
	code   bool // the right side of a := declaration
}

const (
	minEnvSecret      = 3
	minUnquotedSecret = 8
	minMixedSecret    = 4 // unquoted, with a digit
	minWeakSecret     = 8
)

// inertWords are type names, literals and keywords that follow a secret-like
// name in ordinary code and configuration.
var inertWords = map[string]bool{
	"true": true, "false": true, "null": true, "nil": true, "none": true, "undefined": true, "string": true,
	"str": true, "number": true, "boolean": true, "bool": true, "int": true, "bytes": true, "any": true,
	"object": true, "unknown": true, "required": true, "optional": true, "text": true, "varchar": true,
	"await": true, "new": true, "return": true, "function": true, "func": true, "async": true, "lambda": true,
	"not": true, "self": true, "this": true, "inherit": true, "include": true, "omit": true, "same-origin": true,
}

func likelySecret(kind keyKind, value string, form valueForm) bool {
	if strings.TrimSpace(value) == "" || isRedacted(value) || (isReference(value) && !form.block) || inertWords[strings.ToLower(value)] {
		return false
	}
	if kind == keyWeak {
		return looksRandom(value) && (form.quoted || form.env || !isCode(value, form))
	}
	switch {
	case form.quoted:
		return true
	case form.env:
		return len(value) >= minEnvSecret
	case isCode(value, form):
		return false
	default:
		return len(value) >= minUnquotedSecret || (len(value) >= minMixedSecret && hasDigit(value))
	}
}

// isReference recognizes a pointer to a secret, a template, or a mask.
func isReference(value string) bool {
	if strings.Contains(value, "${") || strings.HasPrefix(value, "$(") || strings.Contains(value, "{{") {
		return true
	}
	if name, ok := strings.CutPrefix(value, "$"); ok {
		return isIdentifier(name) && (name == strings.ToUpper(name) || namesSecret(name))
	}
	if len(value) > 2 && value[0] == '%' && value[len(value)-1] == '%' {
		return isIdentifier(value[1 : len(value)-1])
	}
	if len(value) > 2 && value[0] == '<' && value[len(value)-1] == '>' {
		return !hasDigit(value) && value == strings.ToLower(value)
	}
	return strings.Trim(value, "*") == "" || strings.Trim(value, ".") == "" || strings.Trim(value, "xX") == "" ||
		strings.Trim(value, "•") == ""
}

// isCode recognizes an expression on the right side of an assignment.
func isCode(value string, form valueForm) bool {
	if form.code {
		return true
	}
	if strings.IndexByte("{[(|><", value[0]) >= 0 {
		return true
	}
	if strings.IndexByte("&*!%", value[0]) >= 0 && !hasDigit(value) {
		return true
	}
	name := strings.TrimRight(value, "!?;,)")
	if open := strings.IndexAny(name, "([<"); open > 0 && isDotted(name[:open]) {
		return true
	}
	if strings.Contains(name, ".") {
		return isDotted(name) && !hasDigit(name)
	}
	return isIdentifier(name) && namesSecret(name)
}

func isDotted(value string) bool {
	for part := range strings.SplitSeq(value, ".") {
		if !isIdentifier(strings.TrimSuffix(part, "?")) {
			return false
		}
	}
	return true
}

func isIdentifier(value string) bool {
	for index, c := range value {
		letter := c == '_' || c == '$' || unicode.IsLetter(c)
		if !letter && (index == 0 || !unicode.IsDigit(c)) {
			return false
		}
	}
	return value != ""
}

// namesSecret reports whether an identifier itself reads as the name of a
// secret, as in password = userPassword.
func namesSecret(name string) bool {
	words := splitWords(name)
	if len(words) == 0 || hasDigit(name) {
		return false
	}
	switch words[len(words)-1] {
	case "password", "passwd", "secret", "token", "key", "credential", "credentials", "pass", "passphrase", "passwords", "secrets", "tokens", "keys", "schema", "input", "field", "value":
		return true
	default:
		return false
	}
}

// notRandom are characters that no token contains.
const notRandom = " \t\r\n(){}<>"

// looksRandom is the extra evidence a weak name needs.
func looksRandom(value string) bool {
	if len(value) < minWeakSecret || strings.ContainsAny(value, notRandom) {
		return false
	}
	if len(value) >= maxWeakScan-1 {
		return true
	}
	if looksLikePath(value) {
		return false
	}
	letters := strings.IndexFunc(value, unicode.IsLetter) >= 0
	if hasDigit(value) && letters {
		return true
	}
	return len(value) >= 16 && letters && value != strings.ToLower(value) && value != strings.ToUpper(value) && !isDotted(value)
}

func looksLikePath(value string) bool {
	for _, prefix := range []string{"/", "./", "../", "~", "http://", "https://"} {
		if strings.HasPrefix(value, prefix) {
			return true
		}
	}
	return false
}

func hasDigit(value string) bool { return strings.ContainsAny(value, "0123456789") }

// keyedValue redacts the value of a secret-like name. ok is false when the
// value is not a secret, so the caller scans its text instead.
func (r *redactor) keyedValue(kind keyKind, key, value string, form valueForm) (redacted string, ok bool) {
	switch kind {
	case keyAuthorization:
		return r.authorizationValue(key, value)
	case keyCookie:
		return r.cookieValue(key, value)
	case keyNone:
		return "", false
	case keyWeak, keyStrong:
	}
	if !likelySecret(kind, value, form) || (form.quoted && isCollectionPath(key, value)) {
		return "", false
	}
	return r.marker(classCredential, key+"="+value)
}

// isCollectionPath recognizes "credentials": "~/.aws/credentials".
func isCollectionPath(key, value string) bool {
	return strings.HasSuffix(strings.ToLower(key), "s") && looksLikePath(value)
}

func (r *redactor) cookieValue(key, value string) (string, bool) {
	if !strings.Contains(value, "=") || isRedacted(value) || isReference(value) {
		return "", false
	}
	return r.marker(classCookie, key+": "+value)
}

// authorizationValue keeps the scheme word, which is not secret, and redacts
// what follows it.
func (r *redactor) authorizationValue(key, value string) (string, bool) {
	trimmed := strings.TrimLeft(value, " \t")
	scheme, credential, found := strings.Cut(trimmed, " ")
	class := classAuthHeader
	prefix := ""
	if found && isAuthScheme(scheme) {
		if strings.EqualFold(scheme, "bearer") {
			class = classBearer
		}
		body := strings.TrimLeft(credential, " \t")
		prefix = trimmed[:len(trimmed)-len(body)]
		trimmed = body
	} else {
		trimmed = strings.TrimSpace(trimmed)
	}
	if !isAuthCredential(scheme, trimmed) {
		return "", false
	}
	marker, ok := r.marker(class, key+": "+value)
	return prefix + marker, ok
}

func isAuthScheme(word string) bool {
	switch strings.ToLower(word) {
	case "basic", "bearer", "token", "digest", "negotiate", "ntlm", "apikey", "bot", "hawk", "aws4-hmac-sha256", "key", "sso-key":
		return true
	default:
		return false
	}
}

func isAuthCredential(scheme, value string) bool {
	if isRedacted(value) || isReference(value) {
		return false
	}
	switch strings.ToLower(scheme) {
	case "digest", "aws4-hmac-sha256", "hawk":
		return strings.Contains(value, "=")
	}
	word, _, more := strings.Cut(value, " ")
	if len(word) < minMixedSecret || isRedacted(word) || isReference(word) {
		return false
	}
	return hasDigit(word) || strings.HasSuffix(word, "=") || (!more && len(word) >= 16) || (len(word) >= minUnquotedSecret && len(word)%4 == 0 && !more)
}
