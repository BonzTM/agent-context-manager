-- +goose Up

-- host_compactions: one row per compaction that a host ran on its own context.
-- epoch is the start in Unix milliseconds, raised by one when two would be
-- equal. It orders the compactions of a conversation and, unlike a counter,
-- cannot collide when acm rehome merges two databases. A row counts as a
-- compaction once completed_at or recovered_at is set; until then the host may
-- still abandon it. summary is the host's own paraphrase, redacted. It is not
-- indexed and is never a source of the summary DAG.
CREATE TABLE host_compactions (
    conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    epoch           INTEGER NOT NULL,
    trigger         TEXT NOT NULL DEFAULT '',  -- manual | auto | ''
    boundary_seq    INTEGER NOT NULL,          -- highest seq captured at the start
    summary         TEXT NOT NULL DEFAULT '',
    completed_at    TEXT NOT NULL DEFAULT '',
    recovered_at    TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (conversation_id, epoch)
) STRICT;

-- recall_injections: what acm put into the host context, per compaction epoch
-- (0 before the first). An item may be injected again in a later epoch, because
-- the host has summarized the earlier text away.
CREATE TABLE recall_injections (
    conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    item_id         TEXT NOT NULL,
    epoch           INTEGER NOT NULL,
    event           TEXT NOT NULL,
    injected_at     TEXT NOT NULL,
    PRIMARY KEY (conversation_id, item_id, epoch)
) STRICT;

-- Prompts are few among thousands of tool rows, and the latest one can be old.
CREATE INDEX idx_messages_prompts ON messages (conversation_id, seq) WHERE role = 'user';

-- +goose Down
DROP INDEX idx_messages_prompts;
DROP TABLE recall_injections;
DROP TABLE host_compactions;
