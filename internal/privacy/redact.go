package privacy

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const (
	markerPrefix = "[REDACTED:"
	markerSuffix = "]"
	// maxJSONDepth bounds recursion into JSON documents nested inside JSON
	// strings. Escaping doubles per level, so real payloads stay far below it;
	// deeper text still gets the escape-aware plain scan.
	maxJSONDepth = 12
	// maxRedactionPasses bounds the search for a fixed point. Replacing one
	// secret can expose another (a credential next to a token), and a stable
	// result is what makes scrub and re-ingestion idempotent.
	maxRedactionPasses = 4
)

// Counts reports how many values each class matched. It never holds a value.
type Counts map[string]int

// redactor holds the state of one redaction run.
type redactor struct {
	detectors *detectorSet
	allowed   []string
	only      string // restricts the run to one class; empty selects all
	counts    Counts
}

// RedactText replaces every recognized secret in value and reports the match
// count per class. It returns value unchanged when the policy disables
// redaction.
func (policy *Policy) RedactText(value string) (string, Counts) {
	counts := Counts{}
	if !policy.redact || value == "" {
		return value, counts
	}
	run := &redactor{detectors: policy.detectors, allowed: policy.allowedValues, counts: counts}
	return run.stable(value), counts
}

// RedactIdentifier replaces an identifier that contains a secret with an opaque
// value. The digest suffix keeps distinct identifiers distinct, so sessions and
// events never collapse into one another.
func (policy *Policy) RedactIdentifier(value string) (string, Counts) {
	redacted, counts := policy.RedactText(value)
	if redacted == value {
		return value, counts
	}
	digest := sha256.Sum256([]byte(value))
	return "redacted-" + hex.EncodeToString(digest[:8]), counts
}

// RedactionEnabled reports whether the policy redacts at all.
func (policy *Policy) RedactionEnabled() bool { return policy.redact }

// containsClass reports whether value holds a secret of class. Allow values do
// not apply: an exclusion class drops the message even for a reviewed value.
func (policy *Policy) containsClass(class, value string) bool {
	run := &redactor{detectors: policy.detectors, only: class, counts: Counts{}}
	if class == classSecrets {
		run.only = ""
	}
	run.text(value, 0)
	return len(run.counts) > 0
}

func (r *redactor) stable(value string) string {
	for range maxRedactionPasses {
		next := r.text(value, 0)
		if next == value {
			break
		}
		value = next
	}
	return value
}

// text redacts one decoded string: complete JSON documents structurally, and
// everything around them with the plain scanners.
func (r *redactor) text(value string, depth int) string {
	if len(value) < minSecretText {
		return value
	}
	if depth >= maxJSONDepth {
		return r.plain(value)
	}
	if wholeJSON(value) {
		return r.json(value, depth)
	}
	var output strings.Builder
	last := 0
	for _, segment := range jsonSegments(value) {
		output.WriteString(r.plain(value[last:segment.start]))
		output.WriteString(r.json(value[segment.start:segment.end], depth))
		last = segment.end
	}
	if last == 0 {
		return r.plain(value)
	}
	output.WriteString(r.plain(value[last:]))
	return output.String()
}

// minSecretText is the shortest text worth scanning: a one-letter key, a
// separator and a value.
const minSecretText = 4

func (r *redactor) plain(value string) string {
	value = r.privateKeys(value)
	value = r.shapes(value)
	value = r.urlCredentials(value)
	value = r.commandCredentials(value)
	value = r.flagValues(value)
	value = r.netrcPasswords(value)
	value = r.markupValues(value)
	value = r.namedValues(value)
	return r.assignments(value)
}

func (r *redactor) enabled(class string) bool { return r.only == "" || r.only == class }

// marker counts one match and returns its replacement. ok is false when the
// class is off or context contains a reviewed allow value.
func (r *redactor) marker(class, context string) (marker string, ok bool) {
	if !r.enabled(class) {
		return "", false
	}
	for _, allowed := range r.allowed {
		if allowed != "" && strings.Contains(context, allowed) {
			return "", false
		}
	}
	r.counts[class]++
	return markerPrefix + class + markerSuffix, true
}

// isRedacted reports whether value already is a marker, with or without the
// closing bracket that value trimming may have removed.
func isRedacted(value string) bool {
	rest, ok := strings.CutPrefix(value, markerPrefix)
	if !ok {
		return false
	}
	class := strings.TrimRight(rest, "])}>;,.")
	return class != "" && strings.IndexFunc(class, func(c rune) bool {
		return c != '-' && (c < 'a' || c > 'z')
	}) < 0
}

// splicer builds a copy of source with replaced ranges, in ascending order.
type splicer struct {
	source string
	output strings.Builder
	last   int
}

func (s *splicer) replace(start, end int, replacement string) {
	s.output.WriteString(s.source[s.last:start])
	s.output.WriteString(replacement)
	s.last = end
}

func (s *splicer) result() string {
	if s.last == 0 && s.output.Len() == 0 {
		return s.source
	}
	s.output.WriteString(s.source[s.last:])
	return s.output.String()
}

// detectorRevision changes when detection finds more than it did before, so an
// interrupted scrub starts over instead of trusting work by older rules.
const detectorRevision = "2"

// Fingerprint identifies the rules that decide what is redacted.
func (policy *Policy) Fingerprint() string {
	sum := sha256.Sum256([]byte(detectorRevision + "\x00" + strings.Join(policy.allowedValues, "\x00")))
	return hex.EncodeToString(sum[:8])
}
