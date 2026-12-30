-- +goose Up

-- summary_meta records what produced each summary, so a node can be upgraded in
-- place and a fallback is visible afterwards. quality is an ordered rank
-- (core.SummaryQuality): 0 unknown, 1 truncated preview, 2 extractive, 3 model.
-- upgrade_attempts orders the upgrade queue so that a node whose upgrade keeps
-- failing cannot block the nodes behind it.
--
-- Summaries of earlier releases have no row here. Reads then derive the values from
-- the text (store.joinSummaryMeta). As in migration 7, new columns on summaries
-- would check every row while a hook waits.
CREATE TABLE summary_meta (
    summary_id       TEXT PRIMARY KEY REFERENCES summaries(id) ON DELETE CASCADE,
    summarizer       TEXT NOT NULL,
    model            TEXT NOT NULL,
    quality          INTEGER NOT NULL,
    upgrade_attempts INTEGER NOT NULL DEFAULT 0
) STRICT;

-- +goose Down
DROP TABLE summary_meta;
