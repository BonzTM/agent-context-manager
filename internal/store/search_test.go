package store

import (
	"database/sql"
	"errors"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
)

func TestFTSMatchExpr(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"hello world", `"hello" "world"`},
		{"hello, world!", `"hello" "world"`},
		{"  spaced   out  ", `"spaced" "out"`},
		{"tenant_id", `"tenant" "id"`}, // underscore splits into two tokens
		{"   ", ""},
		{"!!!", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := ftsMatchExpr(tc.in, false); got != tc.want {
			t.Errorf("ftsMatchExpr(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	if got := ftsMatchExpr("hello world", true); got != `"hello" OR "world"` {
		t.Errorf("ftsMatchExpr any = %q, want OR-joined", got)
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("short", 200); got != "short" {
		t.Errorf("truncate short = %q", got)
	}
	long := truncate("abcdef", 3)
	if long != "abc…" {
		t.Errorf("truncate(abcdef,3) = %q, want abc…", long)
	}
}

func TestTermSnippet(t *testing.T) {
	filler := strings.Repeat("word ", 40)
	for _, test := range []struct{ name, content, query, want string }{
		{"short text", "fix the retry loop", "retry", "fix the [retry] loop"},
		{"punctuation stays", "a retry_policy(x)", "retry policy", "a [retry]_[policy](x)"},
		{"case and diacritics", "le CAFÉ noir", "cafe", "le [CAFÉ] noir"},
		{"combining mark", "le cafe\u0301 noir", "café", "le [cafe\u0301] noir"},
		{"late match", filler + "needle tail", "needle", "…" + strings.Repeat("word ", 10) + "[needle] tail"},
		{"best window wins", "alpha " + filler + "alpha beta end", "alpha beta", "…" + strings.Repeat("word ", 9) + "[alpha] [beta] end"},
		{"cut at both ends", filler + "needle " + filler, "needle", "…" + strings.Repeat("word ", 5) + "[needle]" + strings.Repeat(" word", 6) + "…"},
		{"no match", "plain text", "absent", "plain text"},
		{"empty", "", "x", ""},
	} {
		if got := termSnippet(test.content, searchTerms(test.query)); got != test.want {
			t.Errorf("%s: %q, want %q", test.name, got, test.want)
		}
	}
}

// Contentless tables cannot run snippet(), so results must not depend on which
// function made the snippet.
func TestTermSnippetEqualsFTS5(t *testing.T) {
	_, db := openStore(t, filepath.Join(t.TempDir(), "acm.db"))
	if _, err := db.sql.ExecContext(t.Context(), "CREATE VIRTUAL TABLE temp.reference USING fts5(content)"); err != nil {
		t.Fatal(err)
	}
	words := []string{"alpha", "Beta", "gamma.", "Émile", "x_y", "beta:", "delta", "one", "two", "(three)", "four\n", "five.  ", "—", "alpha,beta", "1.5", "日本"}
	random := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: reproducible test data.
	for range 400 {
		var text strings.Builder
		for range random.IntN(60) {
			text.WriteString(words[random.IntN(len(words))] + " ")
		}
		for _, query := range []string{"alpha", "alpha beta", "emile gamma x 5", "beta alpha delta 日本"} {
			compareSnippet(t, db, text.String(), query)
		}
	}
}

func compareSnippet(t *testing.T, db *DB, content, query string) {
	t.Helper()
	if _, err := db.sql.ExecContext(t.Context(), "INSERT OR REPLACE INTO temp.reference (rowid, content) VALUES (1, ?)", content); err != nil {
		t.Fatal(err)
	}
	var want string
	err := db.sql.QueryRowContext(t.Context(), "SELECT snippet(reference, 0, '[', ']', '…', 12) FROM temp.reference WHERE reference MATCH ?",
		ftsMatchExpr(query, true)).Scan(&want)
	if errors.Is(err, sql.ErrNoRows) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if got := termSnippet(content, searchTerms(query)); got != want {
		t.Fatalf("query %q\ntext %q\n got %q\nwant %q", query, content, got, want)
	}
}

func TestSubstringSnippetShowsTheMatch(t *testing.T) {
	far := strings.Repeat("é", 500) + "TODO(x) rest"
	if got := substringSnippet(far, "todo("); !strings.Contains(got, "TODO(x) rest") || !strings.HasPrefix(got, "…é") {
		t.Errorf("far match = %q", got)
	}
	if got := substringSnippet("near TODO", "todo"); got != "near TODO" {
		t.Errorf("near match = %q", got)
	}
}

func TestSearchRanksBothIndexesAndHonorsTheLimit(t *testing.T) {
	sq, _ := openStore(t, newLegacyDatabase(t))
	finishUpgrade(t, sq)
	hits, err := sq.SearchMessages(t.Context(), core.SearchQuery{Text: "common", Limit: 4})
	if err != nil || len(hits) != 4 {
		t.Fatalf("%d hits, %v", len(hits), err)
	}
	roles := make([]core.Role, 0, len(hits))
	for _, hit := range hits {
		roles = append(roles, hit.Message.Role)
		if !strings.Contains(hit.Snippet, "[common]") || hit.Message.Raw != "" || hit.Score >= 0 {
			t.Errorf("hit = %+v", hit)
		}
	}
	if want := []core.Role{core.RoleUser, core.RoleTool, core.RoleUser, core.RoleTool}; !slices.Equal(roles, want) {
		t.Errorf("roles = %v, want %v", roles, want)
	}
}

// A sorter outside FTS5 would load every match before the limit applies.
func TestFilteredSearchDoesNotSortOutsideTheIndex(t *testing.T) {
	_, db := openStore(t, newLegacyDatabase(t))
	rows, err := db.sql.QueryContext(t.Context(), `EXPLAIN QUERY PLAN SELECT m.id FROM messages_fts_talk
CROSS JOIN message_docs d ON d.docid = messages_fts_talk.rowid
CROSS JOIN messages m ON m.id = d.message_id
WHERE messages_fts_talk MATCH 'x' AND m.conversation_id = 'c' ORDER BY messages_fts_talk.rank LIMIT 5`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(detail, "TEMP B-TREE") {
			t.Errorf("plan sorts: %s", detail)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestTermStats(t *testing.T) {
	sq, _ := openStore(t, newLegacyDatabase(t))
	if _, _, err := sq.AppendMessage(t.Context(), core.MessageInput{ConversationID: legacyConversation, Role: core.RoleAssistant, Content: "Café tenant_id other tenant"}); err != nil {
		t.Fatal(err)
	}
	terms := []string{"common", "COMMON", "payload3", "payload4", "cafe", "CAFÉ", "tenant_id", "id_tenant", "tenant.tenant", "absent", "--"}
	check := func(state string, documents int64, want ...int64) {
		t.Helper()
		stats, err := sq.TermStats(t.Context(), terms)
		if err != nil || stats.Documents != documents {
			t.Fatalf("%s: documents = %d, %v", state, stats.Documents, err)
		}
		for index, term := range terms {
			if stats.Frequency[term] != want[index] {
				t.Errorf("%s: %q = %d, want %d", state, term, stats.Frequency[term], want[index])
			}
		}
	}
	// The old index cannot tell tool rows apart, so both numbers include them.
	check("pending", 13, 12, 12, 1, 1, 1, 1, 1, 0, 0, 0, 0)
	finishUpgrade(t, sq) // on the connection that opened the old vocabulary
	check("ready", 9, 8, 8, 0, 1, 1, 1, 1, 0, 0, 0, 0)

	if _, err := sq.TermStats(t.Context(), make([]string, MaxTermStats+1)); err == nil {
		t.Fatal("too many terms were accepted")
	}
}
