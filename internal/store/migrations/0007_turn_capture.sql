-- +goose Up

-- message_meta: what a host says about a message besides its text. origin
-- separates typed prompts from scheduled tasks, background-agent reports, and
-- cross-session messages, which hosts deliver as user messages. agent_id is the
-- host subagent that produced the row. turn_id and event_at are the host's own
-- turn id and event time; both are '' when the host gives none.
--
-- A message without a row here has origin 'unknown' and no other metadata. That is
-- true for all history of earlier releases. These are not columns of messages,
-- because ALTER TABLE ADD COLUMN checks every row of a STRICT table, and this
-- migration runs in a hook that must not wait for gigabytes of history.
CREATE TABLE message_meta (
    message_id      TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
    conversation_id TEXT NOT NULL,
    origin          TEXT NOT NULL DEFAULT 'unknown',
    agent_id        TEXT NOT NULL DEFAULT '',
    turn_id         TEXT NOT NULL DEFAULT '',
    event_at        TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX idx_message_meta_turn ON message_meta (conversation_id, turn_id) WHERE turn_id <> '';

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
DROP TABLE message_meta;
