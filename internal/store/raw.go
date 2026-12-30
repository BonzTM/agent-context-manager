package store

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

const (
	// omittedKey lists the payload fields that content already holds.
	omittedKey = "_acm_omitted"
	// minOmittedBytes keeps short values. They save nothing, and a value such as
	// {} occurs in any text by accident.
	minOmittedBytes = 64
)

// textFields hold message text, and embeddedFields hold JSON or text that the
// host adapters copy into the content of a tool message. nestedField is the
// Antigravity object that carries tool arguments.
var (
	textFields     = []string{"prompt", "lastUserInput", "last_assistant_message"}
	embeddedFields = []string{"tool_input", "tool_response", "tool_output", "result", "error"}
	nestedField    = "toolCall"
	nestedEmbedded = []string{"args"}
)

var errNotObject = errors.New("store: not a plain JSON object")

// rawMember is one member of a JSON object. key and value are source bytes.
type rawMember struct {
	name  string
	key   string
	value string
}

// reduceRaw drops the fields of a hook payload whose value content holds
// verbatim, and names them under omittedKey. Everything else stays as the host
// sent it. A payload that is not a plain object, or that already has the marker,
// is returned unchanged, so reducing twice changes nothing.
func reduceRaw(raw, content string) string {
	if len(raw) < minOmittedBytes || content == "" {
		return raw
	}
	members, err := splitObject(raw)
	if err != nil || slices.ContainsFunc(members, func(m rawMember) bool { return m.name == omittedKey }) {
		return raw
	}
	kept := make([]rawMember, 0, len(members)+1)
	var omitted []string
	for _, member := range members {
		if isRepeated(member, content) {
			omitted = append(omitted, member.name)
			continue
		}
		if member.name == nestedField {
			var nested []string
			member.value, nested = reduceNested(member.value, content)
			omitted = append(omitted, nested...)
		}
		kept = append(kept, member)
	}
	if len(omitted) == 0 {
		return raw
	}
	names, err := json.Marshal(omitted)
	if err != nil {
		return raw
	}
	return joinObject(append(kept, rawMember{key: `"` + omittedKey + `"`, value: string(names)}))
}

func reduceNested(value, content string) (reduced string, omitted []string) {
	members, err := splitObject(value)
	if err != nil {
		return value, nil
	}
	kept := members[:0]
	for _, member := range members {
		if slices.Contains(nestedEmbedded, member.name) && isEmbedded(member.value, content) {
			omitted = append(omitted, nestedField+"."+member.name)
			continue
		}
		kept = append(kept, member)
	}
	if len(omitted) == 0 {
		return value, nil
	}
	return joinObject(kept), omitted
}

func isRepeated(member rawMember, content string) bool {
	switch {
	case slices.Contains(textFields, member.name):
		text, ok := decodeString(member.value)
		return ok && len(member.value) >= minOmittedBytes && text == content
	case slices.Contains(embeddedFields, member.name):
		return isEmbedded(member.value, content)
	default:
		return false
	}
}

// isEmbedded reports whether content holds the value as the host sent it, or as
// Go encodes the same string.
func isEmbedded(value, content string) bool {
	if len(value) < minOmittedBytes {
		return false
	}
	if strings.Contains(content, value) {
		return true
	}
	text, ok := decodeString(value)
	if !ok {
		return false
	}
	encoded, err := json.Marshal(text)
	return err == nil && strings.Contains(content, string(encoded))
}

func decodeString(value string) (string, bool) {
	if !strings.HasPrefix(value, `"`) {
		return "", false
	}
	var text string
	err := json.Unmarshal([]byte(value), &text)
	// Invalid UTF-8 decodes to replacement characters, which would lose bytes.
	return text, err == nil && !strings.ContainsRune(text, '\uFFFD')
}

// splitObject returns the members of a JSON object as source text. It refuses
// duplicate names, because dropping one of them could change what the rest means.
func splitObject(source string) ([]rawMember, error) {
	if !json.Valid([]byte(source)) {
		return nil, errNotObject
	}
	decoder := json.NewDecoder(strings.NewReader(source))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return nil, errNotObject
	}
	var members []rawMember
	seen := make(map[string]bool)
	for decoder.More() {
		from := decoder.InputOffset()
		token, err := decoder.Token()
		name, isName := token.(string)
		if err != nil || !isName || seen[name] {
			return nil, errNotObject
		}
		seen[name] = true
		key := strings.TrimLeft(source[from:decoder.InputOffset()], ", \t\r\n")
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, errNotObject
		}
		members = append(members, rawMember{name: name, key: key, value: string(value)})
	}
	return members, nil
}

func joinObject(members []rawMember) string {
	var out strings.Builder
	out.WriteByte('{')
	for index, member := range members {
		if index > 0 {
			out.WriteByte(',')
		}
		out.WriteString(member.key + ":" + member.value)
	}
	out.WriteByte('}')
	return out.String()
}
