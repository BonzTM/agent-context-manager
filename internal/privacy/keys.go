package privacy

import (
	"slices"
	"strings"
	"unicode"
)

// keyKind grades how strongly a name implies that its value is a secret.
type keyKind int

const (
	keyNone keyKind = iota
	// keyWeak names carry secrets and ordinary values alike (token, auth,
	// CACHE_REGION_KEY), so the value must also look random.
	keyWeak
	keyStrong
	keyAuthorization
	keyCookie
)

const (
	maxKeyLength     = 128
	minNumericSecret = 4
)

// secretSuffixes also match inside one lower-case word: pgpassword, authtoken.
var secretSuffixes = []string{
	"password", "passwd", "passphrase", "secret", "apikey", "authtoken", "accesstoken", "secretkey", "privatekey",
}

// classifyKey grades a member name, variable name, header name or flag name.
func classifyKey(key string) keyKind {
	key = strings.TrimRight(key, "0123456789_-.")
	if len(key) < 3 || len(key) > maxKeyLength || !plausibleSuffix(key) {
		return keyNone
	}
	words := splitWords(key)
	if len(words) == 0 {
		return keyNone
	}
	last := words[len(words)-1]
	switch last {
	case "authorization":
		return keyAuthorization
	case "cookie":
		return keyCookie
	case "key":
		return classifyKeyWord(key, words)
	case "token", "pass", "pwd":
		return multiWord(key, words)
	case "auth", "credential":
		return keyWeak
	case "base":
		if len(words) >= 3 && words[len(words)-3] == "secret" {
			return keyStrong
		}
		return keyNone
	}
	for _, suffix := range secretSuffixes {
		if strings.HasSuffix(last, suffix) {
			return keyStrong
		}
	}
	return keyNone
}

// plausibleSuffix rejects most names on their final letters, before any
// allocation; the scanner asks about every colon and equals sign in the text.
func plausibleSuffix(key string) bool {
	switch strings.ToLower(key[len(key)-3:]) {
	case "ord", "swd", "ase", "ret", "key", "ken", "ass", "pwd", "uth", "ial", "ion", "kie":
		return true
	default:
		return false
	}
}

func multiWord(key string, words []string) keyKind {
	if strings.EqualFold(key, "oldpwd") {
		return keyNone
	}
	if len(words) > 1 {
		return keyStrong
	}
	return keyWeak
}

func classifyKeyWord(key string, words []string) keyKind {
	if len(words) < 2 {
		return keyWeak
	}
	switch words[len(words)-2] {
	case "api", "access", "secret", "private", "encryption", "signing", "auth", "account", "master",
		"shared", "preshared", "service", "deploy", "license", "webhook", "admin":
		return keyStrong
	case "primary", "foreign", "public", "cache", "sort", "partition", "index", "registry", "map", "row", "object":
		return keyNone
	}
	if key == strings.ToUpper(key) {
		return keyStrong
	}
	return keyWeak
}

// splitWords lowers a snake, kebab, dotted or camel case name into its words.
func splitWords(name string) []string {
	var words []string
	runes := []rune(name)
	start := 0
	flush := func(end int) {
		if end > start {
			words = append(words, strings.ToLower(string(runes[start:end])))
		}
	}
	for index, c := range runes {
		if !unicode.IsLetter(c) && !unicode.IsDigit(c) {
			flush(index)
			start = index + 1
			continue
		}
		if index > start && camelBoundary(runes, index) {
			flush(index)
			start = index
		}
	}
	flush(len(runes))
	return words
}

func camelBoundary(runes []rune, index int) bool {
	if !unicode.IsUpper(runes[index]) {
		return false
	}
	if !unicode.IsUpper(runes[index-1]) {
		return true
	}
	return index+1 < len(runes) && unicode.IsLower(runes[index+1])
}

// isSecretFlag reports whether word is a command-line flag that takes a secret
// as its next argument.
func isSecretFlag(word string) bool {
	name := strings.TrimLeft(word, "-")
	if len(name) == len(word) || strings.ContainsAny(name, "= \t\n") {
		return false
	}
	kind := classifyKey(name)
	return kind == keyStrong || kind == keyCookie || (kind == keyWeak && slices.Contains([]string{"token", "pass", "auth"}, name))
}
