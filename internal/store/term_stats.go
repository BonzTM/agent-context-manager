package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// MaxTermStats bounds the terms of one TermStats call.
const MaxTermStats = 64

// TermStats returns how many messages hold each term, and how many messages there
// are. It covers conversation text only. While the storage upgrade is pending it
// covers tool messages too, in both numbers, because the old index has one
// vocabulary for all roles; their ratio stays meaningful.
//
// A term is matched whole, without regard to case or Latin diacritics. A term that
// the tokenizer splits, such as "tenant_id", counts messages with its parts next to
// each other. A term without letters or digits counts zero.
func (s *SQLite) TermStats(ctx context.Context, terms []string) (core.TermStats, error) {
	if len(terms) > MaxTermStats {
		return core.TermStats{}, fmt.Errorf("store: %d terms exceed the limit of %d", len(terms), MaxTermStats)
	}
	var stats core.TermStats
	err := s.withLayout(ctx, func(layout SearchLayout) (err error) {
		stats, err = s.termStats(ctx, layout, terms)
		return err
	})
	return stats, err
}

func (s *SQLite) termStats(ctx context.Context, layout SearchLayout, terms []string) (core.TermStats, error) {
	index, countAll := talkIndex, "SELECT COUNT(*) FROM message_docs WHERE tool = 0"
	if layout == LayoutPending {
		index, countAll = legacyIndex, "SELECT COUNT(*) FROM messages"
	}
	stats := core.TermStats{Frequency: make(map[string]int64, len(terms))}
	if err := s.db.QueryRowContext(ctx, countAll).Scan(&stats.Documents); err != nil {
		return stats, fmt.Errorf("store: count searchable messages: %w", err)
	}
	vocabulary := index + "_vocab"
	if _, err := s.db.ExecContext(ctx, "CREATE VIRTUAL TABLE IF NOT EXISTS temp."+vocabulary+
		" USING fts5vocab('main', '"+index+"', 'row')"); err != nil {
		return stats, fmt.Errorf("store: open index vocabulary: %w", err)
	}
	for _, term := range terms {
		if _, done := stats.Frequency[term]; done {
			continue
		}
		count, err := s.termFrequency(ctx, index, vocabulary, term)
		if err != nil {
			return stats, err
		}
		stats.Frequency[term] = count
	}
	return stats, nil
}

// termFrequency looks the term up in the vocabulary. Without an entry it asks for
// a phrase match, which covers split terms and letters that only FTS5 can fold,
// and which is fast because the parts are absent or adjacent.
func (s *SQLite) termFrequency(ctx context.Context, index, vocabulary, term string) (int64, error) {
	fields := searchFields(term)
	if len(fields) == 0 {
		return 0, nil
	}
	var count int64
	if len(fields) == 1 {
		err := s.db.QueryRowContext(ctx, "SELECT doc FROM temp."+vocabulary+" WHERE term = ?", core.FoldWord(fields[0])).Scan(&count)
		if err == nil {
			return count, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("store: read term frequency: %w", err)
		}
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+index+" WHERE "+index+" MATCH ?", phraseExpr(fields)).Scan(&count); err != nil {
		return 0, fmt.Errorf("store: count phrase matches: %w", err)
	}
	return count, nil
}
