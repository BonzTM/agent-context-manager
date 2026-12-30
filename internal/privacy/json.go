package privacy

import (
	"bytes"
	"encoding/json"
	"strings"
)

// segmentBudget limits the bytes examined while looking for JSON embedded in
// text to a multiple of the input, so unbalanced brackets cannot make the
// search quadratic. Text past the budget still gets the plain scan.
const segmentBudget = 8

type span struct{ start, end int }

// wholeJSON reports whether value is one complete JSON object, array or string.
func wholeJSON(value string) bool {
	trimmed := strings.TrimLeft(value, " \t\r\n")
	if trimmed == "" || !strings.ContainsRune(`{["`, rune(trimmed[0])) {
		return false
	}
	return json.Valid([]byte(value))
}

// jsonSegments finds complete JSON objects and arrays inside text, plus the
// quoted tool output that acm's own tool format writes.
func jsonSegments(value string) []span {
	var segments []span
	budget := segmentBudget * len(value)
	for index := 0; index < len(value) && budget > 0; {
		offset := strings.IndexAny(value[index:], `{["`)
		if offset < 0 {
			break
		}
		start := index + offset
		index = start + 1
		if !segmentStart(value, start) {
			continue
		}
		end, examined := segmentEnd(value, start)
		budget -= examined
		if end > 0 && json.Valid([]byte(value[start:end])) {
			segments = append(segments, span{start, end})
			index = end
		}
	}
	return segments
}

func segmentStart(value string, start int) bool {
	if value[start] == '"' {
		return strings.HasSuffix(value[:start], "\noutput: ") || strings.HasSuffix(value[:start], "\ninput: ")
	}
	if start > 0 && !strings.ContainsRune(" \t\r\n'(=:`", rune(value[start-1])) {
		return false
	}
	next := strings.TrimLeft(value[start+1:], " \t\r\n")
	return next != "" && strings.ContainsRune(`"{[`, rune(next[0]))
}

// nameBefore returns the name whose value starts at start, or "".
func nameBefore(value string, start int) string {
	for start > 0 && (value[start-1] == ' ' || value[start-1] == '\t') {
		start--
	}
	if start == 0 || (value[start-1] != ':' && value[start-1] != '=') {
		return ""
	}
	key, _, _ := keyBefore(value, start-1, 0)
	return key
}

// segmentEnd returns the offset after the bracket or quote that closes start,
// or 0, and how many bytes it examined.
func segmentEnd(value string, start int) (end, examined int) {
	depth := 0
	for index := start; index < len(value); index++ {
		switch value[index] {
		case '"':
			index = stringEnd(value, index) - 1
			if index < 0 {
				return 0, len(value) - start
			}
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		}
		if depth <= 0 {
			return index + 1, index + 1 - start
		}
	}
	return 0, len(value) - start
}

// stringEnd returns the offset after the quote that closes the JSON string at
// start, or 0 when it is unterminated.
func stringEnd(value string, start int) int {
	for index := start + 1; index < len(value); index++ {
		switch value[index] {
		case '\\':
			index++
		case '"':
			return index + 1
		}
	}
	return 0
}

// jsonFrame is the walker's view of one open object or array.
type jsonFrame struct {
	array   bool
	key     string  // current member name; an array inherits its own member name
	named   string  // value of a sibling "name"/"key" member, as in Kubernetes env lists
	inherit keyKind // the object belongs to a collection such as "secrets"
	redis   bool    // the array is a redis-cli command line
	flag    bool    // the previous array element was a flag such as --password
}

// jsonWalker rewrites the strings and numbers of one valid JSON document while
// it leaves every other byte alone, so the result stays valid.
type jsonWalker struct {
	*redactor
	splicer
	depth int
	stack []jsonFrame
	frame jsonFrame
}

// json redacts a complete document. key is the name in front of it, as in
// passwords: ["a", "b"], or empty.
func (r *redactor) json(document, key string, depth int) string {
	walker := &jsonWalker{redactor: r, source: document, depth: depth, frame: jsonFrame{key: key}}
	for index := 0; index < len(document); {
		index = walker.token(index)
	}
	return walker.result()
}

// token consumes one token at index and returns the offset of the next.
func (w *jsonWalker) token(index int) int {
	switch c := w.source[index]; {
	case c == '{':
		w.push(jsonFrame{inherit: w.collection()})
	case c == '[':
		w.push(jsonFrame{array: true, key: w.memberKey(), inherit: w.frame.inherit})
	case c == '}' || c == ']':
		w.pop()
	case c == ',':
		if !w.frame.array {
			w.frame.key = ""
		}
	case c == '"':
		return w.stringToken(index)
	case c == '-' || (c >= '0' && c <= '9'):
		return w.numberToken(index)
	}
	return index + 1
}

func (w *jsonWalker) push(frame jsonFrame) {
	w.stack = append(w.stack, w.frame)
	w.frame = frame
}

func (w *jsonWalker) pop() {
	w.frame = w.stack[len(w.stack)-1]
	w.stack = w.stack[:len(w.stack)-1]
}

// memberKey is the name that describes the current value. In a name/value pair
// the sibling name describes it better than "value" does.
func (w *jsonWalker) memberKey() string {
	if w.frame.named != "" && strings.EqualFold(w.frame.key, "value") {
		return w.frame.named
	}
	return w.frame.key
}

// collection is the treatment of the object that opens as the current value.
func (w *jsonWalker) collection() keyKind {
	key := w.memberKey()
	if kind := w.inheritedKind(key); kind != keyNone {
		return kind
	}
	if key != "" && isNeutral(key) {
		return keyNone
	}
	return w.frame.inherit
}

func (w *jsonWalker) stringToken(start int) int {
	end := stringEnd(w.source, start)
	token := w.source[start:end]
	decoded := decodeJSONString(token)
	if isMemberName(w.source, end) {
		w.frame.key = decoded
		w.rewrite(start, end, decoded, w.text(decoded, w.depth+1))
		return end
	}
	w.rewrite(start, end, decoded, w.stringValue(decoded))
	if !w.frame.array && (strings.EqualFold(w.frame.key, "name") || strings.EqualFold(w.frame.key, "key")) {
		w.frame.named = decoded
	}
	w.frame.redis = w.frame.redis || (w.frame.array && strings.HasSuffix(decoded, "redis-cli"))
	w.frame.flag = w.frame.array && (isSecretFlag(decoded) || (w.frame.redis && decoded == "-a"))
	return end
}

func (w *jsonWalker) stringValue(decoded string) string {
	key := w.memberKey()
	if w.frame.flag {
		key = "password"
	}
	kind := classifyKey(key)
	if w.webKey && isPrivateKeyMember(key, decoded) {
		if marker, ok := w.marker(classPrivateKey, key+":"+decoded); ok {
			return marker
		}
	}
	if kind == keyNone {
		if redacted, ok := w.inheritedValue(w.frame.inherit, key, decoded, valueForm{quoted: true}); ok {
			return redacted
		}
		return w.text(decoded, w.depth+1)
	}
	if redacted, ok := w.keyedValue(kind, key, decoded, valueForm{quoted: true}); ok {
		return redacted
	}
	return w.text(decoded, w.depth+1)
}

func (w *jsonWalker) rewrite(start, end int, before, after string) {
	if after != before {
		w.replace(start, end, encodeJSONString(after))
	}
}

func (w *jsonWalker) numberToken(start int) int {
	end := start + 1
	for end < len(w.source) && strings.IndexByte("0123456789+-.eE", w.source[end]) >= 0 {
		end++
	}
	key := w.memberKey()
	if classifyKey(key) == keyStrong && end-start >= minNumericSecret {
		if marker, ok := w.marker(classCredential, key+":"+w.source[start:end]); ok {
			w.replace(start, end, `"`+marker+`"`)
		}
	}
	return end
}

func isMemberName(document string, end int) bool {
	rest := strings.TrimLeft(document[end:], " \t\r\n")
	return strings.HasPrefix(rest, ":")
}

func decodeJSONString(token string) string {
	if !strings.Contains(token, `\`) {
		return token[1 : len(token)-1]
	}
	var decoded string
	if json.Unmarshal([]byte(token), &decoded) != nil {
		return token[1 : len(token)-1]
	}
	return decoded
}

func encodeJSONString(value string) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(value) != nil {
		// Encoding a Go string cannot fail; an empty string is still safe.
		return `""`
	}
	return strings.TrimSuffix(buffer.String(), "\n")
}
