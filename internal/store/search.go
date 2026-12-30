package store

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/bonztm/agent-context-manager/internal/core"
)

const (
	defaultSearchLimit = 20
	// rankFusionOffset damps the first ranks when two result lists are merged. 60
	// is the value of the reciprocal rank fusion paper
	// (https://doi.org/10.1145/1571941.1572114).
	rankFusionOffset = 60
)

// SearchMessages runs an FTS MATCH (default) or a case-insensitive substring
// scan (SearchSubstr) and returns ranked hits.
func (s *SQLite) SearchMessages(ctx context.Context, q core.SearchQuery) ([]core.SearchHit, error) {
	if q.Limit <= 0 {
		q.Limit = defaultSearchLimit
	}
	if q.Mode == core.SearchSubstr {
		return s.searchSubstr(ctx, q)
	}
	expr := ftsMatchExpr(q.Text, q.Any)
	if expr == "" {
		return nil, nil
	}
	var hits []core.SearchHit
	err := s.withLayout(ctx, func(layout SearchLayout) (err error) {
		if layout == LayoutPending {
			hits, err = s.searchLegacy(ctx, q, expr)
		} else {
			hits, err = s.searchReady(ctx, q, expr)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	terms := searchTerms(q.Text)
	for i := range hits {
		hits[i].Snippet = termSnippet(hits[i].Message.Content, terms)
	}
	return hits, nil
}

// withLayout runs read for the current layout. Another process can retire the old
// index between the two queries, so a failure under a changed layout runs once more.
func (s *SQLite) withLayout(ctx context.Context, read func(SearchLayout) error) error {
	before, err := searchLayout(ctx, s.db, "main")
	if err != nil {
		return err
	}
	readErr := read(before)
	if readErr == nil {
		return nil
	}
	after, err := searchLayout(ctx, s.db, "main")
	if err != nil || after == before {
		return readErr
	}
	return read(after)
}

func (s *SQLite) searchReady(ctx context.Context, q core.SearchQuery, expr string) ([]core.SearchHit, error) {
	talk, err := s.searchIndex(ctx, talkIndex, q, expr)
	if err != nil || q.TalkOnly {
		return talk, err
	}
	tool, err := s.searchIndex(ctx, toolIndex, q, expr)
	if err != nil {
		return nil, err
	}
	return fuseRanks(q.Limit, talk, tool), nil
}

// searchIndex searches one contentless index. Without a filter, FTS5 selects the
// best documents before any message is loaded. A conversation filter must apply
// before the limit, so there the join comes first; ORDER BY rank still lets FTS5
// sort, and the join stops at the limit.
func (s *SQLite) searchIndex(ctx context.Context, index string, q core.SearchQuery, expr string) ([]core.SearchHit, error) {
	if q.ConversationID == "" {
		query := "SELECT " + messageBodyColumns() + `, f.score
FROM (SELECT rowid AS docid, rank AS score FROM ` + index + " WHERE " + index + ` MATCH ? ORDER BY rank LIMIT ?) f
JOIN message_docs d ON d.docid = f.docid
JOIN messages m ON m.id = d.message_id` + joinMeta + `
ORDER BY f.score, f.docid`
		return s.queryHits(ctx, query, expr, q.Limit)
	}
	query := "SELECT " + messageBodyColumns() + ", " + index + ".rank FROM " + index + `
CROSS JOIN message_docs d ON d.docid = ` + index + `.rowid
CROSS JOIN messages m ON m.id = d.message_id` + joinMeta + `
WHERE ` + index + " MATCH ? AND m.conversation_id = ? ORDER BY " + index + ".rank LIMIT ?"
	return s.queryHits(ctx, query, expr, q.ConversationID, q.Limit)
}

// searchLegacy searches the index that existed before migration 10.
func (s *SQLite) searchLegacy(ctx context.Context, q core.SearchQuery, expr string) ([]core.SearchHit, error) {
	query := "SELECT " + messageBodyColumns() + `, messages_fts.rank FROM messages_fts
CROSS JOIN messages m ON m.id = messages_fts.message_id` + joinMeta + ` WHERE messages_fts MATCH ?`
	filter, args := searchFilter(q)
	args = append([]any{expr}, args...)
	return s.queryHits(ctx, query+filter+" ORDER BY messages_fts.rank LIMIT ?", append(args, q.Limit)...)
}

func (s *SQLite) searchSubstr(ctx context.Context, q core.SearchQuery) ([]core.SearchHit, error) {
	if q.Text == "" {
		return nil, nil
	}
	query := "SELECT " + messageBodyColumns() + ", 0.0" + fromMessages + " WHERE instr(lower(m.content), lower(?)) > 0"
	filter, args := searchFilter(q)
	args = append([]any{q.Text}, args...)
	hits, err := s.queryHits(ctx, query+filter+" ORDER BY m.conversation_id, m.seq LIMIT ?", append(args, q.Limit)...)
	if err != nil {
		return nil, err
	}
	for i := range hits {
		hits[i].Snippet = substringSnippet(hits[i].Message.Content, q.Text)
	}
	return hits, nil
}

// searchFilter returns the conditions on the joined message row.
func searchFilter(q core.SearchQuery) (condition string, args []any) {
	if q.TalkOnly {
		condition += " AND m.role <> 'tool'"
	}
	if q.ConversationID != "" {
		condition += " AND m.conversation_id = ?"
		args = append(args, q.ConversationID)
	}
	return condition, args
}

func (s *SQLite) queryHits(ctx context.Context, query string, args ...any) ([]core.SearchHit, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: search: %w", err)
	}
	return scanHits(rows)
}

func scanHits(rows *sql.Rows) ([]core.SearchHit, error) {
	defer func() { _ = rows.Close() }()
	var out []core.SearchHit
	for rows.Next() {
		var hit core.SearchHit
		var err error
		if hit.Message, err = scanMessage(rows, &hit.Score); err != nil {
			return nil, fmt.Errorf("store: scan hit: %w", err)
		}
		out = append(out, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate hits: %w", err)
	}
	return out, nil
}

// fuseRanks merges ranked lists by position. Their bm25 values cannot be compared,
// because each index has its own term statistics. Earlier lists win ties.
func fuseRanks(limit int, lists ...[]core.SearchHit) []core.SearchHit {
	var merged []core.SearchHit
	for _, list := range lists {
		for position, hit := range list {
			hit.Score = -1 / float64(rankFusionOffset+position+1)
			merged = append(merged, hit)
		}
	}
	slices.SortStableFunc(merged, func(a, b core.SearchHit) int { return cmp.Compare(a.Score, b.Score) })
	return merged[:min(limit, len(merged))]
}

// ftsMatchExpr turns free user text into a safe FTS5 MATCH expression: each
// alphanumeric token is double-quoted (so punctuation can't inject syntax) and
// the tokens are joined with AND (space) or, when any is true, OR. Returns ""
// when there is nothing to match.
func ftsMatchExpr(text string, any bool) string {
	fields := searchFields(text)
	if len(fields) == 0 {
		return ""
	}
	quoted := make([]string, 0, len(fields))
	for _, f := range fields {
		quoted = append(quoted, `"`+f+`"`)
	}
	sep := " "
	if any {
		sep = " OR "
	}
	return strings.Join(quoted, sep)
}

func searchFields(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

// phraseExpr matches the fields next to each other.
func phraseExpr(fields []string) string {
	return `"` + strings.Join(fields, " ") + `"`
}
