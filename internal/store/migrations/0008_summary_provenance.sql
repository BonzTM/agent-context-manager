-- +goose Up

-- Record what produced each summary, so a node can be upgraded in place and a
-- fallback is visible afterwards. quality is an ordered rank (core.SummaryQuality):
-- 0 unknown, 1 truncated preview, 2 extractive, 3 model. upgrade_attempts orders
-- the upgrade queue so that a node whose upgrade keeps failing cannot block the
-- nodes behind it.
ALTER TABLE summaries ADD COLUMN summarizer TEXT NOT NULL DEFAULT '';
ALTER TABLE summaries ADD COLUMN model TEXT NOT NULL DEFAULT '';
ALTER TABLE summaries ADD COLUMN quality INTEGER NOT NULL DEFAULT 0;
ALTER TABLE summaries ADD COLUMN upgrade_attempts INTEGER NOT NULL DEFAULT 0;

-- Nodes from the earlier deterministic summarizer identify themselves by a fixed
-- header. Everything else stays unknown, because it may be a model summary.
UPDATE summaries SET summarizer = 'deterministic', quality = 1
WHERE content LIKE '[' || kind || ' summary depth=' || depth || ' sources=%]%';

-- +goose Down
ALTER TABLE summaries DROP COLUMN upgrade_attempts;
ALTER TABLE summaries DROP COLUMN quality;
ALTER TABLE summaries DROP COLUMN model;
ALTER TABLE summaries DROP COLUMN summarizer;
