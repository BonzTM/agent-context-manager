package install

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// jsonFile is a host configuration file. acm inserts its entries into the text
// instead of encoding the file again, because that would reorder the members,
// round large numbers and change the layout of the user's own settings.
type jsonFile struct {
	path    string
	text    []byte
	root    map[string]any // the decoded text, to look for existing entries
	changed bool
}

// openJSONFile reads a configuration file. A missing or blank file is an empty
// object. It refuses duplicate members and damaged text, which have no single
// meaning.
func openJSONFile(path string) (*jsonFile, error) {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("install: read %s: %w", path, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		data = []byte("{}\n")
	}
	file := &jsonFile{path: path}
	if err := file.setText(data); err != nil {
		return nil, fmt.Errorf("install: %s is not a valid JSON object; acm will not overwrite it. Fix or move it, then retry: %w", path, err)
	}
	return file, nil
}

func (f *jsonFile) setText(text []byte) error {
	var root map[string]any
	if err := jsonv2.Unmarshal(text, &root); err != nil {
		return err
	}
	if root == nil {
		return errors.New("the file holds null")
	}
	f.text, f.root = text, root
	return nil
}

// add appends value to the array at names, and creates the members that are
// missing on the way. It refuses a member of another type.
func (f *jsonFile) add(value any, names ...string) error {
	at, err := locate(f.text, names)
	if err != nil {
		return fmt.Errorf("install: %s: %w; acm will not overwrite it. Fix or move it, then retry", f.path, err)
	}
	text, err := at.insert(f.text, value)
	if err != nil {
		return fmt.Errorf("install: add to %s: %w", f.path, err)
	}
	if err := f.setText(text); err != nil {
		return fmt.Errorf("install: validate the update of %s: %w", f.path, err)
	}
	f.changed = true
	return nil
}

func (f *jsonFile) finish(apply bool, what string) (Change, error) {
	if !f.changed {
		return Change{Path: f.path, Summary: "already configured (" + what + ")", Skipped: true}, nil
	}
	if apply {
		if err := writeFile(f.path, f.text); err != nil {
			return Change{}, err
		}
	}
	return Change{Path: f.path, Summary: verb(apply) + " " + what, Applied: apply}, nil
}

// insertion is the place for a new last entry of an object or array.
type insertion struct {
	missing []string // members to create below that object; empty for an array
	depth   int      // nesting depth of the new entry
	offset  int      // after the last entry, or after the opening bracket
	empty   bool
	gap     string // the white space before the last entry
}

// locate follows names from the root and stops at the first missing one, or at
// the end of the array that the last name holds.
func locate(text []byte, names []string) (*insertion, error) {
	decoder := jsontext.NewDecoder(bytes.NewReader(text))
	at := &insertion{missing: names}
	for {
		want, kind := jsontext.KindBeginObject, "object"
		if len(at.missing) == 0 {
			want, kind = jsontext.KindBeginArray, "array"
		}
		if decoder.PeekKind() != want {
			return at, fmt.Errorf("%q is not an %s", strings.Join(names[:at.depth], "."), kind)
		}
		if _, err := decoder.ReadToken(); err != nil {
			return at, err
		}
		found, err := at.scan(decoder, text)
		if err != nil || !found {
			return at, err
		}
		at.missing = at.missing[1:]
	}
}

// scan passes over the entries of the container that decoder has just opened. It
// stops with found when the next value belongs to the first missing name.
func (at *insertion) scan(decoder *jsontext.Decoder, text []byte) (found bool, err error) {
	at.depth++
	at.offset, at.empty, at.gap = int(decoder.InputOffset()), true, ""
	for {
		if kind := decoder.PeekKind(); kind == jsontext.KindEndObject || kind == jsontext.KindEndArray {
			return false, nil
		}
		if len(at.missing) > 0 {
			name, err := decoder.ReadToken()
			if err != nil || name.String() == at.missing[0] {
				return err == nil, err
			}
		}
		before := text[at.offset:]
		if !at.empty {
			before = bytes.TrimPrefix(bytes.TrimLeft(before, jsonSpace), []byte(","))
		}
		if err := decoder.SkipValue(); err != nil {
			return false, err
		}
		at.offset, at.empty, at.gap = int(decoder.InputOffset()), false, leadingSpace(before)
	}
}

const (
	jsonSpace     = " \t\r\n"
	defaultIndent = "  "
)

func leadingSpace(text []byte) string {
	return string(text[:len(text)-len(bytes.TrimLeft(text, jsonSpace))])
}

// insert returns text with value as the new entry, in the layout around it.
func (at *insertion) insert(text []byte, value any) ([]byte, error) {
	style := layoutOf(text)
	multiline := strings.Contains(at.gap, "\n")
	prefix := at.gap[strings.LastIndex(at.gap, "\n")+1:]
	if at.empty {
		multiline = style.multiline
		prefix = strings.Repeat(style.indent, at.depth)
	}
	entry, err := at.render(value, multiline, strings.Trim(prefix, "\r"), style)
	if err != nil {
		return nil, err
	}

	end := at.offset
	switch {
	case !at.empty:
		entry = "," + at.gap + entry
	case multiline:
		end += len(leadingSpace(text[at.offset:]))
		entry = style.newline + prefix + entry + style.newline + strings.Repeat(style.indent, at.depth-1)
	}
	return bytes.Join([][]byte{text[:at.offset], []byte(entry), text[end:]}, nil), nil
}

// render encodes value below the missing members.
func (at *insertion) render(value any, multiline bool, prefix string, style layout) (string, error) {
	name := ""
	if len(at.missing) > 0 {
		value = []any{value}
		for i := len(at.missing) - 1; i > 0; i-- {
			value = map[string]any{at.missing[i]: value}
		}
		quoted, err := jsontext.AppendQuote(nil, at.missing[0])
		if err != nil {
			return "", err
		}
		name = string(quoted) + ":"
		if multiline {
			name += " "
		}
	}
	options := []jsonv2.Options{jsonv2.Deterministic(true)}
	if multiline {
		options = append(options, jsontext.WithIndentPrefix(prefix), jsontext.WithIndent(style.indent))
	}
	encoded, err := jsonv2.Marshal(value, options...)
	return name + strings.ReplaceAll(string(encoded), "\n", style.newline), err
}

// layout is how a file is written.
type layout struct {
	multiline bool
	indent    string
	newline   string
}

var firstIndent = regexp.MustCompile(`^\s*\{\r?\n([ \t]+)"`)

func layoutOf(text []byte) layout {
	body := bytes.TrimSpace(text)
	style := layout{indent: defaultIndent, newline: "\n"}
	style.multiline = bytes.Contains(body, []byte("\n")) || string(body) == "{}"
	if match := firstIndent.FindSubmatch(text); match != nil {
		style.indent = string(match[1])
	}
	if bytes.Contains(body, []byte("\r\n")) {
		style.newline = "\r\n"
	}
	return style
}
