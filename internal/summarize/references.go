package summarize

import (
	"path"
	"strings"
	"unicode"
)

const (
	maxPathRunes       = 160
	maxIdentifierRunes = 60
	maxExtensionRunes  = 6
)

// referenceTokens yields the file paths and backquoted identifiers in text,
// exactly as they are written there.
func referenceTokens(text string) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for index, span := range strings.Split(text, "`") {
			if index%2 == 1 && isIdentifier(span) {
				if !yield(span) {
					return
				}
				continue
			}
			for _, token := range strings.FieldsFunc(span, isReferenceBreak) {
				token = strings.TrimRight(token, ".:!?*")
				if isPath(token) && !yield(token) {
					return
				}
			}
		}
	}
}

func isReferenceBreak(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune("\"'(),;<>{}[]=|\\", r)
}

func isIdentifier(span string) bool {
	return len(span) > 1 && len(span) <= maxIdentifierRunes && !strings.ContainsFunc(span, unicode.IsSpace)
}

// isPath accepts a path with a separator and a file name, or a rooted path. A
// bare "and/or" or a decimal number is not a path.
func isPath(token string) bool {
	if len(token) < 4 || len(token) > maxPathRunes || !strings.ContainsFunc(token, unicode.IsLetter) {
		return false
	}
	rooted := strings.HasPrefix(token, "/") || strings.HasPrefix(token, "./") || strings.HasPrefix(token, "../") || strings.HasPrefix(token, "~/")
	if rooted {
		return strings.Count(token, "/") > 1 || hasExtension(token)
	}
	return strings.Contains(token, "/") && (hasExtension(token) || strings.Count(token, "/") > 1)
}

func hasExtension(token string) bool {
	extension := path.Ext(token)
	return len(extension) > 1 && len(extension) <= maxExtensionRunes && !strings.HasSuffix(token, "/")
}
