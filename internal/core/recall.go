package core

// RecallState is what automatic recall must know about a session.
type RecallState struct {
	// Compaction is the newest one that the host finished. Its Epoch is zero when
	// the host never compacted the session.
	Compaction HostCompaction
	// Prompt is the newest prompt of the main agent. Its ID is empty when the
	// session has none.
	Prompt Message
	// Injected holds the items that the host received since that compaction.
	Injected []string
}

// LiveScope names the messages of a session that its host still shows the model.
type LiveScope struct {
	ConversationID string
	// AfterSeq makes every later message live. Zero makes the whole session live.
	AfterSeq int64
	// Role makes all messages of one role live.
	Role Role
	// IDs are further live messages.
	IDs []string
}

// RecallClaim records items for one context window of a session.
type RecallClaim struct {
	ConversationID string
	Epoch          int64
	Event          string
	ItemIDs        []string
}
