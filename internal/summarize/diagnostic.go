package summarize

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	// stderrTailBytes is how much of a nested agent's stderr is kept at all.
	stderrTailBytes = 4 << 10
	// maxDiagnosticRunes bounds the part that an error message may carry.
	maxDiagnosticRunes = 200
	// minEchoRunes is the shortest line that identifies an echo of the prompt.
	minEchoRunes = 12
)

// tailBuffer keeps the last bytes written to it. A failing program prints its
// reason last.
type tailBuffer struct{ content []byte }

func (tail *tailBuffer) Write(content []byte) (int, error) {
	tail.content = append(tail.content, content[max(0, len(content)-stderrTailBytes):]...)
	if extra := len(tail.content) - stderrTailBytes; extra > 0 {
		tail.content = append(tail.content[:0], tail.content[extra:]...)
	}
	return len(content), nil
}

// exitError describes a failed nested agent by its exit status and the last line
// of its stderr. Codex repeats the prompt on stderr, and errors are logged, so a
// line that shares text with the prompt is withheld: a conversation must not
// reach a log.
func exitError(binary string, cause error, stderr *tailBuffer, prompt string) error {
	line, _ := cutRunes(lastLine(string(stderr.content)), maxDiagnosticRunes)
	switch {
	case line == "":
		return fmt.Errorf("summarize: exec %s: %w", binary, cause)
	case echoes(line, prompt):
		return fmt.Errorf("summarize: exec %s: %w: [stderr withheld: it repeats the prompt]", binary, cause)
	default:
		return fmt.Errorf("summarize: exec %s: %w: %s", binary, cause, line)
	}
}

func lastLine(text string) string {
	text = strings.TrimSpace(strings.ToValidUTF8(text, ""))
	return strings.TrimSpace(text[strings.LastIndexByte(text, '\n')+1:])
}

// echoes reports whether line and prompt share a run of words. It compares every
// window of minEchoRunes, so a prefix or a cut at either end hides nothing.
func echoes(line, prompt string) bool {
	line, prompt = foldSpace(line), foldSpace(prompt)
	if utf8.RuneCountInString(line) < minEchoRunes {
		return line != "" && strings.Contains(prompt, line)
	}
	runes := []rune(line)
	for start := 0; start+minEchoRunes <= len(runes); start++ {
		if strings.Contains(prompt, string(runes[start:start+minEchoRunes])) {
			return true
		}
	}
	return false
}
