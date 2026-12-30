package privacy

import (
	"regexp"
	"strings"
)

const (
	// maxWeakScan bounds the search for the end of a quoted value that will
	// probably be kept, because its text is scanned again. A longer value without
	// white space is taken as a secret, so its text is not.
	maxWeakScan = 1024
)

// assignment is one name, separator and value in plain or escaped text.
type assignment struct {
	key      string
	keyQuote string // the quote around the name, with its escaping
	kind     keyKind
	form     valueForm
	keyStart int
	list     bool // the value is an element of a quoted list
	start    int  // value start, inside any quotes
	end      int
}

// assignments redacts name=value, name: value and "name": "value" in text. It
// walks the separators and looks back a bounded distance for a name, so the
// cost is linear, and it accepts quotes escaped at any depth.
func (r *redactor) assignments(value string) string {
	output := splicer{source: value}
	collections := r.enabled(classCredential) // another class never needs their ends
	var within region
	for index := 0; index < len(value); {
		offset := strings.IndexAny(value[index:], ":=")
		if offset < 0 {
			break
		}
		at := index + offset
		found, next := parseAssignment(value, at, output.last)
		index = next
		if at >= within.end {
			within = region{}
		}
		if collections && found.key != "" && within.kind == keyNone {
			within = r.openRegion(value, found.key, found.keyStart, next)
		}
		if found.kind == keyNone {
			index = max(index, r.inheritedAssignment(&output, found, within, next))
			continue
		}
		if collections && found.blockScalar(value, found.keyStart, next) {
			if r.replaceValue(&output, found) {
				index = found.end
			}
			continue
		}
		if collections {
			index = max(index, r.listItems(&output, found, found.keyStart, next))
		}
		if r.flowList(&output, found) {
			index = max(index, output.last)
			continue
		}
		for ok := true; ok; found, ok = nextListItem(value, found) {
			if r.replaceValue(&output, found) {
				index = max(found.end, next)
			}
		}
	}
	return output.result()
}

// inheritedAssignment redacts a member of a collection and returns where the scan
// resumes.
func (r *redactor) inheritedAssignment(output *splicer, found assignment, within region, after int) int {
	if within.kind == keyNone || found.key == "" || found.key == "REDACTED" { // the last one is a marker
		return after
	}
	found.kind = within.kind
	if !found.blockScalar(output.source, found.keyStart, after) {
		found.locateValue(output.source, after)
	}
	if found.end <= found.start {
		return after
	}
	redacted, ok := r.inheritedValue(found.kind, found.key, output.source[found.start:found.end], found.form)
	if !ok {
		return after
	}
	output.replace(found.start, found.end, redacted)
	return found.end
}

// flowList redacts the unquoted items of a YAML list on one line: [a, b].
func (r *redactor) flowList(output *splicer, found assignment) bool {
	value := output.source
	if found.form.quoted || found.start >= len(value) || value[found.start] != '[' || pluralWords[lastWord(found.key)] == "" {
		return false
	}
	// A nested list ends the search too, so that lists without an end stay linear.
	length := 1 + strings.IndexAny(value[found.start+1:], "[]\"'\\(){}\n")
	if length < 1 || value[found.start+length] != ']' {
		return false
	}
	for start := found.start + 1; start < found.start+length; {
		end := start + strings.IndexAny(value[start:], ",]")
		item := assignment{key: found.key, kind: found.kind, form: valueForm{env: true}, start: skipSpaces(value, start)}
		item.end = item.start + len(strings.TrimRight(value[item.start:max(item.start, end)], " "))
		if item.end > item.start && notNumeric(value[item.start:item.end]) {
			r.replaceValue(output, item)
		}
		start = end + 1
	}
	return true
}

func lastWord(name string) string {
	words := splitWords(keySuffix(name))
	if len(words) == 0 {
		return ""
	}
	return words[len(words)-1]
}

// nextListItem returns the quoted element after found in "name": ["a", "b"].
func nextListItem(value string, found assignment) (assignment, bool) {
	if !found.list {
		return found, false
	}
	run, _, quoted := openingQuote(value, found.end)
	comma := skipSpaces(value, found.end+run+1)
	if !quoted || comma >= len(value) || value[comma] != ',' {
		return found, false
	}
	if _, _, quoted = openingQuote(value, skipSpaces(value, comma+1)); !quoted {
		return found, false
	}
	found.locateValue(value, comma+1)
	return found, true
}

func (r *redactor) replaceValue(output *splicer, found assignment) bool {
	redacted, ok := r.keyedValue(found.kind, found.key, output.source[found.start:found.end], found.form)
	if !ok {
		return false
	}
	if !found.form.quoted && strings.HasSuffix(found.keyQuote, `"`) {
		// "password": 12345678 needs a string in place of the number.
		redacted = found.keyQuote + redacted + found.keyQuote
	}
	output.replace(found.start, found.end, redacted)
	return true
}

// parseAssignment reads the assignment around the separator at offset at. It
// returns the offset where scanning resumes.
func parseAssignment(value string, at, floor int) (found assignment, next int) {
	after, declared, ok := separator(value, at)
	if !ok {
		return found, after
	}
	found.key, found.keyQuote, found.keyStart = keyBefore(value, at, floor)
	found.kind = classifyKey(found.key)
	if found.kind == keyNone || isReportWord(value, found, at) {
		found.kind = keyNone
		return found, after
	}
	tight := at > 0 && value[at-1] != ' ' && after < len(value) && value[after] != ' '
	upper := found.key == strings.ToUpper(found.key)
	found.form.env = upper && tight && value[at] == '='
	found.form.code = declared && !upper
	found.locateValue(value, after)
	return found, after
}

// isReportWord recognizes tool output that only looks like an assignment: PASS:
// TestName of go test, and unexpected token: name of a parser.
func isReportWord(value string, found assignment, at int) bool {
	if value[at] != ':' {
		return false
	}
	before := strings.TrimRight(value[max(0, found.keyStart-16):found.keyStart], " ")
	return found.key == "PASS" || (found.key == "token" && (strings.HasSuffix(before, "unexpected") || strings.HasSuffix(before, "near") || strings.HasSuffix(before, "invalid")))
}

// separator classifies the operator at offset at. Comparisons, scopes and
// arrows are not assignments, except => before a quoted value.
func separator(value string, at int) (after int, declared, ok bool) {
	after = at + 1
	next := byte(0)
	if after < len(value) {
		next = value[after]
	}
	if value[at] == ':' {
		switch next {
		case ':':
			return after + 1, false, false
		case '=':
			return after + 1, true, true
		}
		return after, false, true
	}
	if next == '=' || next == '~' {
		return after + 1, false, false
	}
	if at > 0 && strings.IndexByte("!<>", value[at-1]) >= 0 {
		return after, false, false
	}
	if next == '>' {
		_, _, quoted := openingQuote(value, skipSpaces(value, after+1))
		return after + 1, false, quoted
	}
	return after, false, true
}

// skipTags skips YAML tags and anchors in front of a value: !!str, !vault, &name.
func skipTags(value string, index int) int {
	for index < len(value) && (value[index] == '!' || value[index] == '&') {
		end := index + 1
		for end < len(value) && (isKeyByte(value[end]) || value[end] == '!' || value[end] == '/') {
			end++
		}
		if end == index+1 || end >= len(value) || value[end] != ' ' {
			return index
		}
		index = skipSpaces(value, end)
	}
	return index
}

func skipSpaces(value string, index int) int {
	for index < len(value) && (value[index] == ' ' || value[index] == '\t') {
		index++
	}
	return index
}

func isKeyByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.'
}

// keyBefore returns the name that ends before offset at, without crossing
// floor, and the quote around it.
func keyBefore(value string, at, floor int) (key, quote string, start int) {
	end := at
	for end > floor && (value[end-1] == ' ' || value[end-1] == '\t') {
		end--
	}
	if end > floor && value[end-1] == ']' { // environ["DB_PASSWORD"] = ...
		end--
	}
	if end > floor && strings.IndexByte("\"'`", value[end-1]) >= 0 {
		quoteEnd := end
		end--
		for end > floor && value[end-1] == '\\' {
			end--
		}
		quote = value[end:quoteEnd]
	}
	start = end
	for start > floor && isKeyByte(value[start-1]) {
		start--
	}
	key = trimEscapeLetter(value, start, end)
	start = end - len(key)
	if quote != "" && start > floor && value[start-1] == quote[len(quote)-1] {
		start -= len(quote)
	}
	return key, quote, max(start, floor)
}

// trimEscapeLetter drops the letter of an escaped line break or tab in front of
// a name, unless the name only makes sense with that letter: \token.
func trimEscapeLetter(value string, start, end int) string {
	key := value[start:end]
	if start == 0 || key == "" || value[start-1] != '\\' || strings.IndexByte("nrt", key[0]) < 0 {
		return key
	}
	if rest := key[1:]; classifyKey(rest) == keyNone && !isNeutral(rest) && !isKubernetesData(rest) {
		return key
	}
	return key[1:]
}

// locateValue finds the value that starts at or after offset after.
func (found *assignment) locateValue(value string, after int) {
	found.start = skipTags(value, skipSpaces(value, after))
	if found.start < len(value) && value[found.start] == '[' {
		inside := skipSpaces(value, found.start+1)
		if _, _, found.list = openingQuote(value, inside); found.list {
			found.start = inside
		}
	}
	run, quote, quoted := openingQuote(value, found.start)
	if quoted {
		found.form.quoted = true
		if fence := strings.Repeat(value[found.start:found.start+run+1], 3); strings.HasPrefix(value[found.start:], fence) {
			found.start += len(fence)
			found.end = fenceEnd(value, found.start, fence)
			return
		}
		found.start += run + 1
		if found.kind == keyWeak {
			found.end = weakQuotedEnd(value, found.start, quote, run)
		} else {
			found.end = quotedEnd(value, found.start, quote, run)
		}
		return
	}
	switch {
	case found.kind == keyAuthorization || found.kind == keyCookie:
		found.end = headerEnd(value, found.start)
	case found.form.env:
		found.end = wordEnd(value, found.start)
	default:
		found.end = trimWord(value, found.start, wordEnd(value, found.start))
	}
}

// fenceEnd returns the offset of the closing fence. Without one, the value ends with
// the first line that has text, so that the rest of the message stays readable.
func fenceEnd(value string, start int, fence string) int {
	if length := strings.Index(value[start:], fence); length >= 0 {
		return start + length
	}
	hasText := false
	for index := start; index < len(value); index++ {
		switch c := value[index]; {
		case c == '\n' || (c == '\\' && isEscapedBreak(value[index:])):
			if hasText {
				return index
			}
			index += len(value[index:]) - len(strings.TrimLeft(value[index:], "\\")) // the n or r of an escaped break
		case c != ' ' && c != '\t' && c != '\r':
			hasText = true
		}
	}
	return len(value)
}

// isEscapedBreak reports whether value starts with a line break escaped at any depth.
func isEscapedBreak(value string) bool {
	rest := strings.TrimLeft(value, "\\")
	return rest != "" && (rest[0] == 'n' || rest[0] == 'r')
}

// openingQuote reports the quote at index and the backslashes in front of it.
func openingQuote(value string, index int) (run int, quote byte, ok bool) {
	for index+run < len(value) && value[index+run] == '\\' {
		run++
	}
	if index+run < len(value) && strings.IndexByte("\"'`", value[index+run]) >= 0 {
		return run, value[index+run], true
	}
	return 0, 0, false
}

// quotedEnd returns the offset of the closing quote, before its backslashes. A
// quote opened after run backslashes closes at a quote after run backslashes,
// where each backslash of the value itself adds run+1 pairs. Fewer backslashes
// close an outer string. Without a closing quote the value ends with its line.
func quotedEnd(value string, start int, quote byte, run int) int {
	backslashes := 0
	for index := start; index < len(value); index++ {
		switch c := value[index]; {
		case c == '\\':
			backslashes++
			continue
		case c == '\n':
			return index
		case c == quote && (backslashes < run || backslashes%(2*(run+1)) == run):
			return index - min(backslashes, run)
		}
		backslashes = 0
	}
	return len(value) - min(backslashes, len(value)-start)
}

// weakQuotedEnd is quotedEnd for a value that must look random. It stops at a
// character that such a value cannot have, unless that is close enough to read the
// whole value and reject it.
func weakQuotedEnd(value string, start int, quote byte, run int) int {
	window := value[start:min(len(value), start+maxWeakScan)]
	end := start + quotedEnd(window, 0, quote, run)
	if _, closing, closed := openingQuote(value, end); closed && closing == quote {
		return end
	}
	if len(window) == maxWeakScan && !strings.ContainsAny(window, notRandom) {
		rest := value[start:]
		if stop := strings.IndexAny(rest, notRandom); stop >= 0 {
			rest = rest[:stop]
		}
		return start + quotedEnd(rest, 0, quote, run)
	}
	return end
}

// wordEnd returns the end of an unquoted value: white space, a quote, or an
// escaped line break or quote.
func wordEnd(value string, start int) int {
	index := start
	for index < len(value) {
		switch value[index] {
		case ' ', '\t', '\r', '\n', '"', '\'', '`':
			return index
		case '\\':
			after := index
			for after < len(value) && value[after] == '\\' {
				after++
			}
			if after == len(value) || strings.IndexByte("nrt\"'`", value[after]) >= 0 {
				return index
			}
			index = after
			continue
		}
		index++
	}
	return index
}

// trimWord removes list, query and closing punctuation around an unquoted value.
func trimWord(value string, start, end int) int {
	for index := start; index < end; index++ {
		switch value[index] {
		case ';':
			return index
		case '&', ',':
			if name := value[index+1 : end]; name == "" || startsAssignment(name) {
				return index
			}
		}
	}
	if isRedacted(value[start:end]) {
		return end
	}
	return start + len(strings.TrimRight(value[start:end], ",)]}"))
}

func startsAssignment(text string) bool {
	for index := 0; index < len(text) && index < maxKeyLength; index++ {
		if text[index] == '=' || text[index] == ':' {
			return index > 0
		}
		if !isKeyByte(text[index]) {
			return false
		}
	}
	return false
}

// headerEnd returns the end of a header value: its line or an enclosing quote.
func headerEnd(value string, start int) int {
	index := start
	for index < len(value) {
		end := wordEnd(value, index)
		if end >= len(value) || (value[end] != ' ' && value[end] != '\t') {
			return end
		}
		index = end + 1
	}
	return index
}

// flagValues redacts the argument after a flag such as --password, in a shell
// line or in a quoted argument list.
func (r *redactor) flagValues(value string) string {
	output := splicer{source: value}
	for index := 0; index < len(value); {
		offset := strings.Index(value[index:], "--")
		if offset < 0 {
			break
		}
		start := index + offset
		end := start + 2
		for end < len(value) && isKeyByte(value[end]) {
			end++
		}
		index = end
		if !isSecretFlag(value[start:end]) {
			continue
		}
		found, ok := flagArgument(value, start, end)
		if ok && r.replaceValue(&output, found) {
			index = found.end
		}
	}
	return output.result()
}

func flagArgument(value string, start, end int) (assignment, bool) {
	found := assignment{key: value[start+2 : end], kind: keyStrong, form: valueForm{env: true}}
	if classifyKey(found.key) == keyCookie {
		found.kind = keyCookie
	}
	after := end
	if run, _, quoted := openingQuote(value, after); quoted {
		after = skipSpaces(value, after+run+1)
		if after >= len(value) || value[after] != ',' {
			return found, false
		}
		after++
	}
	found.start = skipSpaces(value, after)
	if found.start == end || found.start >= len(value) || value[found.start] == '-' {
		return found, false
	}
	found.locateValue(value, after)
	return found, found.end > found.start
}

// markupValues redacts <password>value</password>.
func (r *redactor) markupValues(value string) string {
	if !strings.Contains(value, "</") {
		return value
	}
	output := splicer{source: value}
	for _, match := range r.detectors.markup.FindAllStringSubmatchIndex(value, -1) {
		key := value[match[2]:match[3]]
		found := assignment{key: key, kind: classifyKey(key), form: valueForm{quoted: true}, start: match[4], end: match[5]}
		if found.kind != keyNone {
			r.replaceValue(&output, found)
		}
	}
	return output.result()
}

// namedValues redacts the two-line YAML form of an environment list:
// name: DB_PASSWORD, then value: ... on the next line.
func (r *redactor) namedValues(value string) string {
	if !containsAny(value, []string{"value", "VALUE", "Value"}) {
		return value
	}
	return r.valueFirst(r.namedPairs(r.namedPairs(value, r.detectors.named), r.detectors.attributes))
}

func (r *redactor) namedPairs(value string, expression *regexp.Regexp) string {
	output := splicer{source: value}
	for _, match := range expression.FindAllStringSubmatchIndex(value, -1) {
		key := value[match[2]:match[3]]
		found := assignment{key: key, kind: classifyKey(key), form: valueForm{env: true}}
		if found.kind == keyNone || match[1] < output.last {
			continue
		}
		found.locateValue(value, match[1])
		if found.end > found.start {
			r.replaceValue(&output, found)
		}
	}
	return output.result()
}

// valueFirst redacts <add value="..." key="DbPassword"/>.
func (r *redactor) valueFirst(value string) string {
	output := splicer{source: value}
	for _, match := range r.detectors.valueFirst.FindAllStringSubmatchIndex(value, -1) {
		key := value[match[4]:match[5]]
		if kind := classifyKey(key); kind != keyNone {
			r.replaceValue(&output, assignment{key: key, kind: kind, form: valueForm{quoted: true}, start: match[2], end: match[3]})
		}
	}
	return output.result()
}

// netrcPasswords redacts the password of a .netrc entry. The syntax has no
// separator, so it needs both a machine (or default) and a login around it.
func (r *redactor) netrcPasswords(value string) string {
	if !strings.Contains(value, "password") || !containsAny(value, []string{"machine", "default"}) {
		return value
	}
	output := splicer{source: value}
	for _, match := range r.detectors.netrc.FindAllStringSubmatchIndex(value, -1) {
		found := assignment{key: "password", kind: keyStrong, form: valueForm{env: true}}
		found.locateValue(value, match[1])
		found.form.quoted = true // the syntax is explicit, so any length counts
		if match[1] < output.last || (!strings.Contains(value[match[2]:match[3]], "login") && !loginFollows(value[found.end:])) {
			continue
		}
		r.replaceValue(&output, found)
	}
	return output.result()
}

func loginFollows(rest string) bool {
	for _, gap := range []string{" ", "\t", "\r", "\n", `\`} {
		if strings.HasPrefix(rest, gap) {
			rest = strings.TrimLeft(rest, " \t\r\n\\")
			return strings.HasPrefix(rest, "login ") || strings.HasPrefix(rest, "nlogin ")
		}
	}
	return false
}
