package privacy

import (
	"regexp"
	"strings"
)

// pluralWords name collections: every value inside is a secret, whatever its key.
var pluralWords = map[string]string{
	"passwords": "password", "secrets": "secret", "credentials": "password", "creds": "password", "tokens": "token",
	"passphrases": "passphrase", "keys": "key",
}

// neutralKeys describe a secret or its place; their values are not the secret.
var neutralKeys = map[string]bool{
	"name": true, "type": true, "description": true, "title": true, "id": true, "path": true, "file": true, "filename": true,
	"url": true, "uri": true, "endpoint": true, "host": true, "hostname": true, "server": true, "port": true, "region": true,
	"user": true, "username": true, "login": true, "email": true, "account": true, "kind": true, "format": true, "note": true,
	"notes": true, "comment": true, "label": true, "status": true, "created": true, "updated": true, "expires": true,
	"scope": true, "scopes": true, "required": true, "enum": true, "default": true, "ref": true, "$ref": true, "driver": true,
	"provider": true, "source": true, "target": true, "mode": true, "external": true, "namespace": true, "version": true,
	"environment": true, "input": true, "output": true, "text": true, "message": true, "database": true, "dbname": true,
}

// inheritedKind returns how strictly the members of a collection called key are
// treated, or keyNone when key names no collection.
func (r *redactor) inheritedKind(key string) keyKind {
	if r.kubernetes && isKubernetesData(key) {
		return keyStrong
	}
	if len(key) < 4 || !strings.EqualFold(key[len(key)-1:], "s") {
		return keyNone
	}
	words := splitWords(keySuffix(key))
	if len(words) == 0 || pluralWords[words[len(words)-1]] == "" {
		return keyNone
	}
	return classifyKey(key)
}

func isKubernetesData(key string) bool { return key == "data" || key == "stringData" }

func isNeutral(key string) bool {
	if neutralKeys[strings.ToLower(key)] {
		return true
	}
	words := splitWords(keySuffix(key))
	return len(words) > 0 && neutralKeys[words[len(words)-1]]
}

// inheritedValue redacts a member of a collection. Its own name is unknown, so
// sentences, paths and numbers stay.
func (r *redactor) inheritedValue(kind keyKind, key, value string, form valueForm) (string, bool) {
	if isNeutral(key) || looksLikePath(value) || strings.Count(value, " ") > 2 || !hasLetter(key) {
		return "", false
	}
	if strings.Trim(value, "0123456789.,-") == "" || (kind == keyWeak && isDesignValue(value)) {
		return "", false
	}
	return r.keyedValue(kind, key, value, form)
}

// isPrivateKeyMember reports whether key holds private material in a JSON Web Key.
func isPrivateKeyMember(key, value string) bool {
	switch key {
	case "d", "k", "p", "q", "dp", "dq", "qi":
		return len(value) >= 20 && !strings.Contains(value, " ") && !isRedacted(value)
	default:
		return false
	}
}

// isDesignValue recognizes the members of a design-token collection: colors, sizes
// and names such as blue-500.
func isDesignValue(value string) bool {
	if color, ok := strings.CutPrefix(value, "#"); ok {
		return len(color) <= 8 && strings.Trim(color, "0123456789abcdefABCDEF") == ""
	}
	for word := range strings.FieldsFuncSeq(value, func(c rune) bool { return strings.ContainsRune("-._ /%,", c) }) {
		unit := strings.TrimLeft(word, "0123456789")
		if len(unit) != len(word) && len(unit) > 3 {
			return false
		}
		if len(unit) == len(word) && (hasDigit(strings.TrimRight(word, "0123456789")) || len(word) > 24 || strings.ToLower(word) != word) {
			return false
		}
		if len(unit) != len(word) && hasDigit(unit) {
			return false
		}
	}
	return true
}

func hasLetter(value string) bool {
	return strings.ContainsAny(value, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
}

// isKubernetesSecret recognizes a Secret manifest, whose data keys can have any name.
func isKubernetesSecret(expression *regexp.Regexp, value string) bool {
	return strings.Contains(value, "Secret") && containsAny(value, []string{"data", "stringData"}) && expression.MatchString(value)
}

// region is a part of the text whose assignments belong to a collection.
type region struct {
	end  int
	kind keyKind
}

// openRegion returns the collection that starts at offset after, behind the name
// that starts at keyStart: { ... } or the more indented lines that follow.
func (r *redactor) openRegion(value, key string, keyStart, after int) region {
	kind := r.inheritedKind(key)
	if kind == keyNone {
		return region{}
	}
	start := skipSpaces(value, after)
	if start < len(value) && value[start] == '{' {
		return region{end: braceEnd(value, start), kind: kind}
	}
	if form := newlineAt(value, start); form != "" {
		return region{end: blockEnd(value, start, form, indentBefore(value, keyStart)), kind: kind}
	}
	return region{}
}

func braceEnd(value string, start int) int {
	depth := 0
	for index := start; index < len(value); index++ {
		switch value[index] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return index
			}
		}
	}
	return len(value)
}

// newlineAt returns the line break at index as it is written: raw, or escaped at
// any depth.
func newlineAt(value string, index int) string {
	rest := value[index:]
	if strings.HasPrefix(rest, "\n") {
		return "\n"
	}
	if strings.HasPrefix(rest, "\r\n") {
		return "\r\n"
	}
	run := 0
	for run < len(rest) && rest[run] == '\\' {
		run++
	}
	if run == 0 || run == len(rest) {
		return ""
	}
	escape := rest[:run]
	if rest[run] == 'n' {
		return escape + "n"
	}
	if strings.HasPrefix(rest[run:], "r"+escape+"n") {
		return escape + "r" + escape + "n"
	}
	return ""
}

// indentBefore is the column of a YAML key. A list dash counts as indentation. The
// column must be exact: blocks then nest only as deep as the text is indented, which
// keeps repeated searches for their ends cheap.
func indentBefore(value string, start int) int {
	index := start
	for index > 0 && (value[index-1] == ' ' || value[index-1] == '-') {
		index--
	}
	return start - index
}

// blockEnd returns the end of the lines that are indented deeper than indent and
// follow the line break form at start. It excludes the last line break.
func blockEnd(value string, start int, form string, indent int) int {
	escapes := strings.IndexFunc(form, func(c rune) bool { return c != '\\' })
	end := start
	for index := start; strings.HasPrefix(value[index:], form); {
		line := index + len(form)
		length := strings.Index(value[line:], form)
		if length < 0 {
			length = len(value) - line
		}
		text := value[line : line+length]
		if trimmed := strings.TrimLeft(text, " "); trimmed != "" {
			if len(text)-len(trimmed) <= indent {
				return end
			}
			end = line + length
			if stop := outerQuote(text, escapes); stop >= 0 {
				return line + stop
			}
		}
		index = line + length
	}
	return end
}

// outerQuote finds a double quote with fewer backslashes than the line breaks
// have: it closes the string that contains the block.
func outerQuote(text string, run int) int {
	if run <= 0 {
		return -1
	}
	backslashes := 0
	for index := range len(text) {
		switch text[index] {
		case '\\':
			backslashes++
			continue
		case '"':
			if backslashes < run {
				return index - backslashes
			}
		}
		backslashes = 0
	}
	return -1
}

// blockScalar locates the text of password: | or of a value on the next line. Only
// a strong name takes a text of several lines.
func (found *assignment) blockScalar(value string, keyStart, after int) bool {
	start := skipTags(value, skipSpaces(value, after))
	header := start
	if header < len(value) && (value[header] == '|' || value[header] == '>') {
		header++
		for header < len(value) && header < start+3 && strings.IndexByte("+-123456789", value[header]) >= 0 {
			header++
		}
	}
	literal := header > start
	header = skipSpaces(value, header)
	form := newlineAt(value, header)
	if form == "" {
		return false
	}
	first := header
	for strings.HasPrefix(value[first:], form) {
		first = skipIndent(value, first+len(form))
	}
	indent := indentBefore(value, keyStart)
	end := lineEnd(value, first, form)
	if first == end || first-lineStart(value, first) <= indent {
		return false
	}
	if literal && found.kind != keyWeak {
		end = blockEnd(value, header, form, indent)
	} else if !singleLine(value, first, end, form, indent) {
		return false
	}
	found.start, found.end, found.form.quoted = first, end, literal
	found.form.block = strings.Contains(value[first:max(first, end)], form)
	return end > first
}

// lineStart returns the start of the indentation in front of index.
func lineStart(value string, index int) int {
	for index > 0 && value[index-1] == ' ' {
		index--
	}
	return index
}

func lineEnd(value string, start int, form string) int {
	length := strings.Index(value[start:], form)
	if length < 0 {
		return len(value)
	}
	return start + length
}

// singleLine reports whether the line from first to end is one word and the only
// line of its block.
func singleLine(value string, first, end int, form string, indent int) bool {
	text := value[first:end]
	if strings.ContainsAny(text, " :{[\"'") || strings.HasPrefix(text, "-") {
		return false
	}
	next := end
	for strings.HasPrefix(value[next:], form) {
		next = skipIndent(value, next+len(form))
	}
	return next == len(value) || next-lineStart(value, next) <= indent
}

func skipIndent(value string, index int) int {
	for index < len(value) && value[index] == ' ' {
		index++
	}
	return index
}

// listItems redacts the items of a YAML list below a secret-like name.
func (r *redactor) listItems(output *splicer, found assignment, keyStart, after int) int {
	value := output.source
	start := skipSpaces(value, after)
	if start >= len(value) {
		return after
	}
	form := newlineAt(value, start)
	if form == "" {
		return after
	}
	indent := indentBefore(value, keyStart)
	for index := start; strings.HasPrefix(value[index:], form); {
		dash := skipIndent(value, index+len(form))
		if dash-index-len(form) < indent || !strings.HasPrefix(value[dash:], "- ") {
			break
		}
		item := assignment{key: found.key, kind: found.kind}
		item.locateValue(value, dash+2)
		if !strings.HasSuffix(strings.TrimRight(value[item.start:item.end], " "), ":") && r.replaceValue(output, item) {
			after = item.end
		}
		next := strings.Index(value[item.end:], form)
		if next < 0 {
			break
		}
		index = item.end + next
	}
	return after
}
