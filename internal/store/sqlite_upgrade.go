package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/bonztm/agent-context-manager/internal/core"
)

const maxUpgradeBatch = 10_000

// upgradeFloor is the lowest quality a target may replace. Only a model may
// replace a node of unknown origin, because that node may be a model summary.
func upgradeFloor(target core.SummaryQuality) core.SummaryQuality {
	if target >= core.QualityModel {
		return core.QualityUnknown
	}
	return core.QualityPreview
}

const upgradeFilter = "(? = '' OR s.conversation_id = ?) AND " + metaQuality + " >= ? AND " + metaQuality + " < ?"

func upgradeArgs(conversationID string, target core.SummaryQuality) []any {
	return []any{conversationID, conversationID, int(upgradeFloor(target)), int(target)}
}

// ListUpgradeCandidates returns nodes that target may replace, least-attempted
// first and then newest first. An empty conversationID covers every conversation.
func (s *SQLite) ListUpgradeCandidates(ctx context.Context, conversationID string, target core.SummaryQuality, limit int) ([]core.Summary, error) {
	if limit <= 0 || limit > maxUpgradeBatch {
		return nil, fmt.Errorf("store: upgrade limit must be between 1 and %d", maxUpgradeBatch)
	}
	const query = selectSummaries + " WHERE " + upgradeFilter +
		" ORDER BY " + metaAttempts + ", s.created_at DESC, s.id LIMIT ?"
	rows, err := s.db.QueryContext(ctx, query, append(upgradeArgs(conversationID, target), limit)...)
	if err != nil {
		return nil, fmt.Errorf("store: list upgrade candidates: %w", err)
	}
	return scanSummaries(rows)
}

// CountUpgradeCandidates reports how many nodes target may still replace.
func (s *SQLite) CountUpgradeCandidates(ctx context.Context, conversationID string, target core.SummaryQuality) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*)"+fromSummaries+" WHERE "+upgradeFilter,
		upgradeArgs(conversationID, target)...).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("store: count upgrade candidates: %w", err)
	}
	return count, nil
}

// ListUnknownSummaries returns the IDs of the summaries whose origin is unknown. An
// empty conversationID covers every conversation.
func (s *SQLite) ListUnknownSummaries(ctx context.Context, conversationID string) (ids []string, err error) {
	rows, err := s.db.QueryContext(ctx, "SELECT s.id"+fromSummaries+" WHERE (? = '' OR s.conversation_id = ?) AND "+metaQuality+" = 0 ORDER BY s.id",
		conversationID, conversationID)
	if err != nil {
		return nil, fmt.Errorf("store: list unknown summaries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: scan unknown summary: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate unknown summaries: %w", err)
	}
	return ids, nil
}

// ClassifySummary records what produced a summary of unknown origin. It never
// changes a known origin.
func (s *SQLite) ClassifySummary(ctx context.Context, summaryID string, provenance core.SummaryProvenance) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO summary_meta (summary_id, summarizer, model, quality)
SELECT s.id, ?, ?, ?`+fromSummaries+" WHERE s.id = ? AND "+metaQuality+` = 0
ON CONFLICT (summary_id) DO UPDATE SET summarizer = excluded.summarizer, model = excluded.model, quality = excluded.quality`,
		provenance.Summarizer, provenance.Model, int(provenance.Quality), summaryID)
	if err != nil {
		return fmt.Errorf("store: classify summary: %w", err)
	}
	return nil
}

// RecordUpgradeAttempt moves a node that could not be upgraded behind the nodes
// that have been tried less often. It changes nothing a reader sees.
func (s *SQLite) RecordUpgradeAttempt(ctx context.Context, summaryID string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO summary_meta (summary_id, summarizer, model, quality, upgrade_attempts)
SELECT s.id, `+metaSummarizer+", "+metaModel+", "+metaQuality+", 1"+fromSummaries+` WHERE s.id = ?
ON CONFLICT (summary_id) DO UPDATE SET upgrade_attempts = upgrade_attempts + 1`, summaryID)
	if err != nil {
		return fmt.Errorf("store: record upgrade attempt: %w", err)
	}
	return nil
}

// UpgradeSummary replaces a node's text, provenance, and FTS row in one
// transaction. The ID, coverage, and edges stay as they are. It reports false,
// and changes nothing, when the stored node may not be replaced at this quality.
func (s *SQLite) UpgradeSummary(ctx context.Context, in core.SummaryUpgrade) (replaced bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("store: begin tx: %w", err)
	}
	defer rollbackOnErr(tx, &err)

	result, err := tx.ExecContext(ctx, `
UPDATE summaries SET content = ?, token_count = ? WHERE id = (
    SELECT s.id`+fromSummaries+" WHERE s.id = ? AND "+metaQuality+" >= ? AND "+metaQuality+" < ?)",
		in.Content, in.TokenCount, in.ID, int(upgradeFloor(in.Quality)), int(in.Quality))
	if err != nil {
		return false, fmt.Errorf("store: upgrade summary: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: count upgraded summary: %w", err)
	}
	if count == 0 {
		return false, nil
	}
	if err = saveProvenance(ctx, tx, in.ID, core.SummaryProvenance{Summarizer: in.Summarizer, Model: in.Model, Quality: in.Quality}); err != nil {
		return false, err
	}
	if err = reindexSummary(ctx, tx, in.ID, in.Content); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("store: commit: %w", err)
	}
	return true, nil
}

func reindexSummary(ctx context.Context, tx *sql.Tx, summaryID, content string) error {
	rowID, err := summaryFTSRow(ctx, tx, summaryID)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE summaries_fts SET content = ? WHERE rowid = ?", content, rowID); err != nil {
		return fmt.Errorf("store: reindex summary: %w", err)
	}
	return nil
}

// summaryFTSRow finds a node's FTS row. The two tables are written together, so
// the rowids normally match; summary_id is unindexed, and the full scan is only
// for databases where VACUUM or deletes have made them diverge.
func summaryFTSRow(ctx context.Context, tx *sql.Tx, summaryID string) (int64, error) {
	var rowID int64
	err := tx.QueryRowContext(ctx, `
SELECT rowid FROM summaries_fts
WHERE rowid = (SELECT rowid FROM summaries WHERE id = ?) AND summary_id = ?`, summaryID, summaryID).Scan(&rowID)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, "SELECT rowid FROM summaries_fts WHERE summary_id = ?", summaryID).Scan(&rowID)
	}
	if err != nil {
		return 0, fmt.Errorf("store: locate summary index row %s: %w", summaryID, err)
	}
	return rowID, nil
}
