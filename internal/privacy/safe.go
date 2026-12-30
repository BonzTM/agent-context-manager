package privacy

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"github.com/bonztm/agent-context-manager/internal/core"
)

const (
	// FailedText replaces the text of a message that a detector could not process.
	FailedText = "[acm: redaction failed, so this text was not stored]"
	// failedRaw is FailedText for the payload, which its readers parse as JSON.
	failedRaw = `{"acm_redaction_failed":true}`
)

// ErrDetectorFailed reports a panic in a detector. It carries nothing else,
// because the panic value can quote the text.
var ErrDetectorFailed = errors.New("privacy: a detector failed")

// TryRedactText is RedactText for a caller that keeps the original when a detector
// fails. The returned text is then empty.
func (policy *Policy) TryRedactText(value string) (redacted string, counts Counts, err error) {
	defer func() {
		if recover() != nil {
			redacted, counts, err = "", Counts{}, ErrDetectorFailed
		}
	}()
	redacted, counts = policy.redactText(value)
	return redacted, counts, nil
}

// RedactText replaces every recognized secret in value and reports the match
// count per class. It returns value unchanged when the policy disables redaction,
// and FailedText when a detector fails.
func (policy *Policy) RedactText(value string) (string, Counts) {
	redacted, counts, err := policy.TryRedactText(value)
	if err != nil {
		return FailedText, counts
	}
	return redacted, counts
}

// RedactIdentifier replaces an identifier that contains a secret, or that no
// detector could check, with an opaque value. The digest suffix keeps distinct
// identifiers distinct, so sessions and events never collapse into one another.
func (policy *Policy) RedactIdentifier(value string) (string, Counts) {
	redacted, counts, err := policy.TryRedactText(value)
	if err == nil && redacted == value {
		return value, counts
	}
	return "redacted-" + digest(value), counts
}

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:8])
}

// applyMessage excludes or redacts one message. When a detector fails, failed is
// true and the message holds placeholders.
func (policy *Policy) applyMessage(message core.IngestMessage) (result core.IngestMessage, excluded, failed bool) {
	defer func() {
		if recover() != nil {
			result, excluded, failed = policy.failedMessage(message), false, true
		}
	}()
	if policy.excludeMessage(message) {
		return message, true, false
	}
	return policy.redactMessage(message), false, false
}

// failedMessage keeps what a message needs for its place in the conversation: role,
// times and IDs. Without an event ID, the digest keeps two such messages apart.
func (policy *Policy) failedMessage(message core.IngestMessage) core.IngestMessage {
	identity := digest(message.Raw + "\x00" + message.Content)
	message.Content = FailedText
	if message.ToolName != "" {
		message.ToolName = FailedText
	}
	if message.ExternalID == "" {
		message.ExternalID = "redaction-failed-" + identity
	}
	if message.Raw != "" {
		message.Raw = failedRaw
	}
	return policy.redactIdentifiers(message)
}
