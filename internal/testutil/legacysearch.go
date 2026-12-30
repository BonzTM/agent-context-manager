package testutil

// LegacySearchLayout returns the statements that turn an upgraded database back
// into one whose storage upgrade has not started: the old full-text index holds
// every message and the new ones hold none.
func LegacySearchLayout() []string {
	return []string{
		`CREATE VIRTUAL TABLE messages_fts USING fts5 (content, message_id UNINDEXED, conversation_id UNINDEXED, role UNINDEXED)`,
		`INSERT INTO messages_fts (content, message_id, conversation_id, role) SELECT content, id, conversation_id, role FROM messages`,
		`DELETE FROM message_docs`,
		`UPDATE meta SET value = 'pending' WHERE key = 'fts_layout'`,
	}
}
