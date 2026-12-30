package core

import "time"

// HostCompaction is one compaction that a host ran on its own context.
type HostCompaction struct {
	ConversationID string
	Epoch          int64 // start in Unix milliseconds; identifies and orders compactions
	Trigger        string
	BoundarySeq    int64  // highest message seq captured when it started
	Summary        string // the host's paraphrase, redacted
	CompletedAt    time.Time
	RecoveredAt    time.Time
}

// RecoveryClaim marks the pending compaction as recovered with these items.
type RecoveryClaim struct {
	ConversationID string
	Epoch          int64 // the only compaction to claim; zero means the pending one
	Event          string
	ItemIDs        []string
	// CompletedOnly refuses to recover a compaction the host has not reported as
	// finished. Set it where the recovery point does not itself prove one.
	CompletedOnly bool
}

// RecoveryItem is a stored message that a recovery block can quote. Very long
// text has lost its middle.
type RecoveryItem struct {
	ID         string
	ExternalID string
	Seq        int64
	Text       string
	Origin     Origin
}

// RecoveryTool is a stored tool call, with only the start of its input and output.
type RecoveryTool struct {
	ID         string
	ExternalID string
	Seq        int64
	Name       string
	Input      string
	Output     string
}

// RecoveryCandidates are the main agent's recent messages, newest first.
type RecoveryCandidates struct {
	// Prompts are human or of unknown origin, as each item says. Selecting only
	// the human ones would present an old request as the latest.
	Prompts    []RecoveryItem
	Statements []RecoveryItem
	Tools      []RecoveryTool
	SummaryIDs []string
}
