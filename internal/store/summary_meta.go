package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// summaryMeta is the side table of summaries.
const summaryMeta = "summary_meta"

// Summaries of releases before migration 8 have no metadata row. Those of the
// earlier deterministic summarizer identify themselves by a fixed header. All
// others stay unknown, because they may be model summaries.
const (
	isOldPreview = "s.content LIKE '[' || s.kind || ' summary depth=' || s.depth || ' sources=%]%'"

	metaSummarizer = "COALESCE(sx.summarizer, CASE WHEN " + isOldPreview + " THEN 'deterministic' ELSE '' END)"
	metaModel      = "COALESCE(sx.model, '')"
	metaQuality    = "COALESCE(sx.quality, CASE WHEN " + isOldPreview + " THEN 1 ELSE 0 END)"
	metaAttempts   = "COALESCE(sx.upgrade_attempts, 0)"

	joinSummaryMeta = " LEFT JOIN summary_meta sx ON sx.summary_id = s.id"
	// fromSummaries is the source of every query that reads summaryColumns directly.
	fromSummaries   = " FROM summaries s" + joinSummaryMeta
	selectSummaries = "SELECT " + summaryColumns + fromSummaries
)

func saveProvenance(ctx context.Context, tx *sql.Tx, summaryID string, provenance core.SummaryProvenance) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO summary_meta (summary_id, summarizer, model, quality) VALUES (?, ?, ?, ?)
ON CONFLICT (summary_id) DO UPDATE SET summarizer = excluded.summarizer, model = excluded.model, quality = excluded.quality`,
		summaryID, provenance.Summarizer, provenance.Model, int(provenance.Quality)); err != nil {
		return fmt.Errorf("store: save summary provenance: %w", err)
	}
	return nil
}

// fixTargetProvenance writes the derived metadata of the summaries that a
// relocation target already holds. The target keeps its own text of such a summary,
// so it must not receive the metadata of the source's text.
func fixTargetProvenance(ctx context.Context, tx *sql.Tx, conversationID string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO target.summary_meta (summary_id, summarizer, model, quality)
SELECT s.id, `+metaSummarizer+", "+metaModel+", "+metaQuality+`
FROM target.summaries s LEFT JOIN target.summary_meta sx ON sx.summary_id = s.id
WHERE s.conversation_id = ? AND sx.summary_id IS NULL`, conversationID); err != nil {
		return fmt.Errorf("store: keep target provenance: %w", err)
	}
	return nil
}
