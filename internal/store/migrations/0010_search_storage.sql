-- +goose Up

-- message_docs gives each message a stable integer id for the full-text indexes.
-- messages has a TEXT primary key, and VACUUM may renumber its implicit rowid.
-- AUTOINCREMENT keeps a deleted id from being reused. tool says which of the two
-- indexes holds the text.
CREATE TABLE message_docs (
    docid      INTEGER PRIMARY KEY AUTOINCREMENT,
    message_id TEXT NOT NULL UNIQUE REFERENCES messages(id) ON DELETE CASCADE,
    tool       INTEGER NOT NULL
) STRICT;
CREATE INDEX idx_message_docs_talk ON message_docs (docid) WHERE tool = 0;

-- Contentless: the indexes hold terms and positions, and messages.content stays
-- the only copy of the text.
CREATE VIRTUAL TABLE messages_fts_talk USING fts5(content, content='', contentless_delete=1);
CREATE VIRTUAL TABLE messages_fts_tool USING fts5(content, content='', contentless_delete=1);

-- Triggers keep the indexes equal to messages for every writer, also for an older
-- acm, for a foreign-key cascade and for rows copied from another database.
-- +goose StatementBegin
CREATE TRIGGER messages_add_doc AFTER INSERT ON messages BEGIN
    INSERT INTO message_docs (message_id, tool) VALUES (NEW.id, NEW.role = 'tool');
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER message_docs_index AFTER INSERT ON message_docs BEGIN
    INSERT INTO messages_fts_talk (rowid, content)
    SELECT NEW.docid, content FROM messages WHERE id = NEW.message_id AND NEW.tool = 0;
    INSERT INTO messages_fts_tool (rowid, content)
    SELECT NEW.docid, content FROM messages WHERE id = NEW.message_id AND NEW.tool = 1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER message_docs_unindex AFTER DELETE ON message_docs BEGIN
    DELETE FROM messages_fts_talk WHERE rowid = OLD.docid AND OLD.tool = 0;
    DELETE FROM messages_fts_tool WHERE rowid = OLD.docid AND OLD.tool = 1;
END;
-- +goose StatementEnd
-- An INSERT with an existing rowid would keep the old terms, so delete first.
-- +goose StatementBegin
CREATE TRIGGER messages_reindex AFTER UPDATE OF content ON messages WHEN OLD.content IS NOT NEW.content BEGIN
    DELETE FROM messages_fts_talk WHERE rowid = (SELECT docid FROM message_docs WHERE message_id = NEW.id AND tool = 0);
    DELETE FROM messages_fts_tool WHERE rowid = (SELECT docid FROM message_docs WHERE message_id = NEW.id AND tool = 1);
    INSERT INTO messages_fts_talk (rowid, content)
    SELECT docid, NEW.content FROM message_docs WHERE message_id = NEW.id AND tool = 0;
    INSERT INTO messages_fts_tool (rowid, content)
    SELECT docid, NEW.content FROM message_docs WHERE message_id = NEW.id AND tool = 1;
END;
-- +goose StatementEnd

-- Existing rows are indexed in small batches by 'acm storage upgrade' and by the
-- end-of-turn hook. Until then searches read messages_fts.
INSERT INTO meta (key, value) VALUES ('fts_layout', 'pending');

-- +goose Down
DROP TRIGGER messages_reindex;
DROP TRIGGER message_docs_unindex;
DROP TRIGGER message_docs_index;
DROP TRIGGER messages_add_doc;
DROP TABLE messages_fts_tool;
DROP TABLE messages_fts_talk;
DROP TABLE message_docs;
DROP TABLE IF EXISTS messages_fts_retired_content;
DROP TABLE IF EXISTS messages_fts_retired_data;
CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
    content, message_id UNINDEXED, conversation_id UNINDEXED, role UNINDEXED);
DELETE FROM messages_fts;
INSERT INTO messages_fts (content, message_id, conversation_id, role)
SELECT content, id, conversation_id, role FROM messages;
DELETE FROM meta WHERE key IN ('fts_layout', 'fts_upgrade_rowid', 'raw_upgrade_docid', 'raw_upgrade_end');
