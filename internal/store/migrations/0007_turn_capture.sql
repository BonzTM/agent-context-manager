-- +goose Up

-- origin separates typed prompts from scheduled tasks, background-agent reports,
-- and cross-session messages, which hosts deliver as user messages. agent_id is
-- the host subagent that produced the row. turn_id and event_at are the host's
-- own turn id and event time; both are '' when the host gives none.
ALTER TABLE messages ADD COLUMN origin TEXT NOT NULL DEFAULT 'unknown';
ALTER TABLE messages ADD COLUMN agent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN turn_id TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN event_at TEXT NOT NULL DEFAULT '';
CREATE INDEX idx_messages_turn ON messages (conversation_id, turn_id) WHERE turn_id <> '';

-- Claude Code background-task reports carry a host-written wrapper tag, so rows
-- stored before this migration can be classified without guessing.
UPDATE messages SET origin = 'automation'
WHERE role = 'user' AND content LIKE '<task-notification>%';

-- message_aliases: further source identities of a stored message. A host can
-- report one message twice (hook payload and transcript) under different ids.
CREATE TABLE message_aliases (
    conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    identity_hash   TEXT NOT NULL,
    message_id      TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    PRIMARY KEY (conversation_id, identity_hash)
) STRICT;
CREATE INDEX idx_message_aliases_message ON message_aliases (message_id);

-- transcript_cursors: how far each host transcript has been reconciled.
CREATE TABLE transcript_cursors (
    conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    path            TEXT NOT NULL,
    byte_offset     INTEGER NOT NULL,
    fingerprint     TEXT NOT NULL,
    state           TEXT NOT NULL DEFAULT '',
    updated_at      TEXT NOT NULL,
    PRIMARY KEY (conversation_id, path)
) STRICT;

-- +goose Down
DROP TABLE transcript_cursors;
DROP TABLE message_aliases;
DROP INDEX idx_messages_turn;
ALTER TABLE messages DROP COLUMN event_at;
ALTER TABLE messages DROP COLUMN turn_id;
ALTER TABLE messages DROP COLUMN agent_id;
ALTER TABLE messages DROP COLUMN origin;
