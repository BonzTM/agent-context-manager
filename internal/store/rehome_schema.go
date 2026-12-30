package store

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// rehomeTable says how the rows of one table belong to a conversation.
type rehomeTable struct {
	where string   // selects source rows; one placeholder for the conversation ID
	keys  []string // primary key
	// exempt lists columns that legitimately differ after relocation.
	exempt []string
}

const ownedBySummary = " IN (SELECT id FROM main.summaries WHERE conversation_id = ?)"

// rehomeTables covers every table that holds conversation data. A migration
// that adds such a table must add it here, or acm rehome refuses to run.
var rehomeTables = map[string]rehomeTable{
	"conversations":      {where: "id = ?", keys: []string{"id"}},
	"messages":           {where: "conversation_id = ?", keys: []string{"id"}},
	"summaries":          {where: "conversation_id = ?", keys: []string{"id"}},
	"summary_messages":   {where: "summary_id" + ownedBySummary, keys: []string{"summary_id", "message_id"}},
	"summary_parents":    {where: "parent_id" + ownedBySummary, keys: []string{"parent_id", "child_id"}},
	"conversation_pins":  {where: "conversation_id = ?", keys: []string{"conversation_id"}},
	"summary_expansions": {where: "summary_id" + ownedBySummary, keys: []string{"summary_id"}},
	"large_files":        {where: "conversation_id = ?", keys: []string{"id"}, exempt: []string{"storage_uri"}},
	"context_items":      {where: "conversation_id = ?", keys: []string{"conversation_id", "ordinal"}},
	summaryMeta:          {where: "summary_id" + ownedBySummary, keys: []string{"summary_id"}, exempt: []string{"summarizer", "model", "quality", "upgrade_attempts"}},
	messageMeta:          {where: "conversation_id = ?", keys: []string{"message_id"}, exempt: []string{"origin", "agent_id", "turn_id", "event_at"}},
	"message_aliases":    {where: "conversation_id = ?", keys: []string{"conversation_id", "identity_hash"}},
	// A target cursor wins over a moved one. Reading a part of a transcript
	// twice is harmless, because its messages deduplicate.
	"transcript_cursors": {
		where: "conversation_id = ?", keys: []string{"conversation_id", "path"},
		exempt: []string{"byte_offset", "fingerprint", "state", "updated_at"},
	},
	"host_compactions":  {where: "conversation_id = ?", keys: []string{"conversation_id", "epoch"}, exempt: []string{"boundary_seq"}},
	"recall_injections": {where: "conversation_id = ?", keys: []string{"conversation_id", "item_id", "epoch"}},
}

// inBatch replaces " = ?" in a rule to select a JSON array of conversations.
const inBatch = " IN (SELECT value FROM json_each(?))"

// rehomeDeleteOrder names every table, with dependent rows before their owners.
// Deleting from message_docs also clears the message indexes by trigger. The old
// index messages_fts is handled apart, because it exists only before the upgrade.
var rehomeDeleteOrder = []string{
	"summaries_fts", "message_docs", summaryMeta, "summary_messages", "summary_parents", "summary_expansions",
	"large_files", "context_items", "conversation_pins", messageMeta, "message_aliases", "transcript_cursors",
	"host_compactions", "recall_injections",
	"messages", "summaries", "conversations",
}

// rehomeSearchTables are rebuilt from their base table, so their columns are
// fixed here and a changed layout is refused.
var rehomeSearchTables = map[string]string{
	"messages_fts_talk": "content",
	"messages_fts_tool": "content",
	"summaries_fts":     "content,summary_id,conversation_id,depth",
}

// legacyIndexColumns are the columns of the old message index. It exists only until
// the storage upgrade has removed it, so each database can have it or not.
const legacyIndexColumns = "content,message_id,conversation_id,role"

// messageDocs numbers the messages of one database for its indexes. Triggers fill
// it in the target, so its rows are never copied.
const messageDocs = "message_docs"

const messageDocsOf = "message_id IN (SELECT id FROM main.messages WHERE conversation_id = ?)"

// rehomeLocalTables describe a database rather than its conversations.
var rehomeLocalTables = []string{"meta", "goose_db_version"}

// tableSQL fills {table}, {columns} and {where}. The values are the constants
// above and quoted column names from the schema, never captured data.
func tableSQL(template, table, columns, where string) string {
	return strings.NewReplacer("{table}", table, "{columns}", columns, "{where}", where).Replace(template)
}

type rowQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// loadRehomeColumns reads the column list of every relocated table from the
// schema. It fails when either database has a table without a relocation rule,
// or when the two disagree on columns, because a silent skip would lose data.
func loadRehomeColumns(ctx context.Context, db rowQuerier) (map[string]string, error) {
	for _, schema := range []string{rehomeSource, rehomeTarget} {
		if err := checkRehomeTables(ctx, db, schema); err != nil {
			return nil, err
		}
	}
	columns := make(map[string]string, len(rehomeTables))
	for table := range rehomeTables {
		list, err := matchingColumns(ctx, db, table)
		if err != nil {
			return nil, err
		}
		columns[table] = `"` + strings.Join(list, `","`) + `"`
	}
	for table, want := range rehomeSearchTables {
		list, err := matchingColumns(ctx, db, table)
		if err != nil {
			return nil, err
		}
		if got := strings.Join(list, ","); got != want {
			return nil, fmt.Errorf("store: relocation does not know the columns of %s: %s", table, got)
		}
	}
	return columns, checkLegacyIndex(ctx, db)
}

func checkLegacyIndex(ctx context.Context, db rowQuerier) error {
	for _, schema := range []string{rehomeSource, rehomeTarget} {
		list, err := storedColumns(ctx, db, schema, legacyIndex)
		if err != nil {
			return err
		}
		if got := strings.Join(list, ","); got != "" && got != legacyIndexColumns {
			return fmt.Errorf("store: relocation does not know the columns of %s: %s", legacyIndex, got)
		}
	}
	return nil
}

func matchingColumns(ctx context.Context, db rowQuerier, table string) ([]string, error) {
	source, err := storedColumns(ctx, db, rehomeSource, table)
	if err != nil {
		return nil, err
	}
	target, err := storedColumns(ctx, db, rehomeTarget, table)
	if err != nil {
		return nil, err
	}
	left, right := slices.Sorted(slices.Values(source)), slices.Sorted(slices.Values(target))
	if len(source) == 0 || !slices.Equal(left, right) {
		return nil, fmt.Errorf("store: %s has different columns in the two databases (%v, %v)", table, left, right)
	}
	return source, nil
}

// storedColumns lists the columns that an INSERT can set. Hidden and generated
// columns are derived by SQLite.
func storedColumns(ctx context.Context, db rowQuerier, schema, table string) ([]string, error) {
	return queryStrings(ctx, db, "SELECT name FROM pragma_table_xinfo(?, ?) WHERE hidden = 0 ORDER BY cid", table, schema)
}

func checkRehomeTables(ctx context.Context, db rowQuerier, schema string) error {
	tables, err := queryStrings(ctx, db, "SELECT name FROM "+schema+".sqlite_schema WHERE type = 'table' AND name NOT LIKE 'sqlite\\_%' ESCAPE '\\'")
	if err != nil {
		return err
	}
	for _, table := range tables {
		_, owned := rehomeTables[table]
		if !owned && table != messageDocs && !isSearchTable(table) && !slices.Contains(rehomeLocalTables, table) {
			return fmt.Errorf("store: relocation has no rule for table %s; update acm", table)
		}
	}
	return nil
}

// isSearchTable matches the FTS5 tables, their shadow tables, and what is left of a
// retired index.
func isSearchTable(table string) bool {
	if table == retiredText || table == retiredTerms {
		return true
	}
	for _, name := range append(slices.Collect(maps.Keys(rehomeSearchTables)), legacyIndex) {
		if table == name {
			return true
		}
		if suffix, ok := strings.CutPrefix(table, name+"_"); ok && slices.Contains([]string{"data", "idx", "content", "docsize", "config"}, suffix) {
			return true
		}
	}
	return false
}

func queryStrings(ctx context.Context, db rowQuerier, query string, args ...any) ([]string, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read relocation list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, fmt.Errorf("store: scan relocation list: %w", err)
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate relocation list: %w", err)
	}
	return values, nil
}
