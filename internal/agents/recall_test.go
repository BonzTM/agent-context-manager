package agents

import (
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bonztm/agent-context-manager/internal/core"
)

var recallNow = time.Date(2026, 7, 9, 12, 0, 0, 0, time.UTC)

// weighed returns the query of a prompt in a history of 100 messages. A term
// without an entry occurs in no message.
func weighed(prompt string, frequency map[string]int64) RecallQuery {
	return NewRecallQuery(prompt).weigh(core.TermStats{Documents: 100, Frequency: frequency}, 0)
}

func said(id string, role core.Role, daysAgo int, content string) RecallHit {
	return RecallHit{
		Kind: RecallMessage, ID: id, ConversationID: "other", Role: role, Content: content,
		At: recallNow.AddDate(0, 0, -daysAgo),
	}
}

func rankedIDs(hits []RecallHit) string {
	ids := make([]string, 0, len(hits))
	for _, hit := range hits {
		ids = append(ids, hit.ID)
	}
	return strings.Join(ids, ",")
}

func TestRecallTermsSuppressLowSignalContinuation(t *testing.T) {
	if terms := RecallTerms("ok, we're back with it disabled. let's pick back up"); terms != nil {
		t.Fatalf("terms = %v, want low-signal prompt suppressed", terms)
	}
	want := []string{"acm", "window", "tokens", "findings"}
	if got := RecallTerms("Explain the ACM window tokens and fix the findings"); !slices.Equal(got, want) {
		t.Fatalf("terms = %v, want %v", got, want)
	}
	if got := RecallTerms("Prüfe das Größenlimit für den Café-Import"); !slices.Contains(got, "cafe") || !slices.Contains(got, "prufe") {
		t.Fatalf("terms = %v, want the folding of the index", got)
	}
}

func TestRecallQueryIsEmptyWithoutASubject(t *testing.T) {
	for prompt, empty := range map[string]bool{
		"": true, "ok": true, "yes, do that": true, "continue": true, "???": true,
		"import_cursor_v3?": false, "retry policy": false,
	} {
		if got := NewRecallQuery(prompt).Empty(); got != empty {
			t.Errorf("Empty(%q) = %v", prompt, got)
		}
	}
}

func TestIdentifiersAreNamesAndNotProse(t *testing.T) {
	for text, want := range map[string]bool{
		"import_cursor_v3": true, "OPS-20418": true, "TestDispatchRetries": true, "render.go": true,
		"internal/label/render.go": true, "p99ms": true,
		"follow-up": false, "and/or": false, "2026": false, "12.5": false, "HTTP": false, "v3": false,
		"https://example.test/a_b": false, "Label": false,
	} {
		if got := isIdentifier(text); got != want {
			t.Errorf("isIdentifier(%q) = %v", text, got)
		}
	}
}

func TestRelevanceFloor(t *testing.T) {
	frequency := map[string]int64{"retry": 5, "carrier": 40, "policy": 5, "import_cursor_v3": 1, "import": 20, "cursor": 9, "v3": 2, "go": 60, "going": 5}
	for name, test := range map[string]struct {
		prompt, content string
		want            bool
	}{
		"two weighty terms":          {"What is the retry policy?", "The retry policy allows three calls.", true},
		"one term":                   {"What is the retry policy?", "A retry is cheap.", false},
		"whole words only":           {"go retry policy", "It is going to retrying the policymaker.", false},
		"common terms only":          {"carrier import quota shipment invoice", "The carrier import is slow.", false},
		"rare identifier":            {"Where is import_cursor_v3 written, and who reads it afterwards in production?", "The table is import_cursor_v3.", true},
		"parts of an identifier":     {"Where is import_cursor_v3 written, and who reads it afterwards in production?", "The v3 import moved the cursor.", false},
		"question between context":   {"I am adding another partner integration today. What is the retry policy?", "The retry policy allows three calls.", true},
		"new subject, familiar word": {"Write a retry helper with exponential backoff and jitter", "We retry once.", false},
	} {
		got := rankRecall([]RecallHit{said("m", core.RoleAssistant, 1, test.content)}, weighed(test.prompt, frequency), "c", recallNow)
		if (len(got) == 1) != test.want {
			t.Errorf("%s: relevant = %v, want %v", name, len(got) == 1, test.want)
		}
	}
}

func TestACommonIdentifierNeedsOtherMatches(t *testing.T) {
	hit := said("m", core.RoleUser, 1, "Look at render.go")
	for count, want := range map[int64]int{maxRareMessages: 1, maxRareMessages + 1: 0} {
		query := weighed("Shorten the longest function of render.go", map[string]int64{"render.go": count, "render": 30})
		if got := rankRecall([]RecallHit{hit}, query, "c", recallNow); len(got) != want {
			t.Errorf("%d messages: %d hits, want %d", count, len(got), want)
		}
	}
}

func TestThePromptItselfIsNoEvidence(t *testing.T) {
	stats := core.TermStats{Documents: 1, Frequency: map[string]int64{"ERR_GAP_0419": 1, "err": 1, "gap": 1, "0419": 1, "raised": 1}}
	query := NewRecallQuery("Where is ERR_GAP_0419 raised?").weigh(stats, 1)
	if len(query.identifiers) != 0 {
		t.Fatalf("identifiers = %+v, want none that only the prompt holds", query.identifiers)
	}
}

func TestRankOrder(t *testing.T) {
	query := weighed("What is the retry policy for the carrier?", map[string]int64{"retry": 5, "policy": 5, "carrier": 40})
	summary := said("summary", core.RoleSystem, 20, "The carrier retry policy is three calls.")
	summary.Kind = RecallSummary
	hits := []RecallHit{
		summary,
		said("question", core.RoleUser, 0, "What is the retry policy for the carrier?"),
		said("partial", core.RoleAssistant, 1, "The retry policy exists."),
		said("old", core.RoleAssistant, 20, "The carrier retry policy is three calls."),
		said("new", core.RoleAssistant, 20, "The carrier retry policy is five calls."),
		said("weak", core.RoleUser, 1, "The carrier is slow."),
	}
	hits[4].Seq = 2 // the same moment, but later in the conversation
	if got := rankedIDs(rankRecall(hits, query, "c", recallNow)); got != "new,old,summary,partial" {
		t.Fatalf("ranking = %s", got)
	}
}

func TestAutomationIsTheLastResort(t *testing.T) {
	query := weighed("retry policy", map[string]int64{"retry": 5, "policy": 5})
	job := said("job", core.RoleUser, 0, "retry policy job done")
	job.Automated = true
	if got := rankRecall([]RecallHit{job}, query, "c", recallNow); rankedIDs(got) != "job" {
		t.Fatalf("a complete match was dropped: %s", rankedIDs(got))
	}
	person := said("person", core.RoleUser, 9, "Our retry policy is three calls.")
	if got := rankedIDs(rankRecall([]RecallHit{job, person}, query, "c", recallNow)); got != "person" {
		t.Fatalf("ranking = %s", got)
	}
	half := weighed("retry policy carrier quota", map[string]int64{"retry": 5, "policy": 5, "carrier": 5, "quota": 5})
	if got := rankRecall([]RecallHit{job}, half, "c", recallNow); len(got) != 0 {
		t.Fatal("a partial match of automation passed the floor")
	}
}

func TestSuperseding(t *testing.T) {
	query := weighed("Where do the idempotency keys live?", map[string]int64{"idempotency": 4, "keys": 9, "live": 9})
	judge := func(hit RecallHit) RecallHit {
		hit.passage = query.bestPassage(hit.Content)
		return hit
	}
	old := judge(said("old", core.RoleAssistant, 9, "Keep the idempotency keys in Redis."))
	decision := judge(said("new", core.RoleUser, 1, "The idempotency keys move to Postgres."))
	if !old.supersededBy(decision) || decision.supersededBy(old) {
		t.Error("the later decision of the user must win")
	}
	if remark := judge(said("r", core.RoleAssistant, 1, "Tests of the idempotency keys pass.")); old.supersededBy(remark) {
		t.Error("a remark of the assistant is no decision")
	}
	if other := judge(said("o", core.RoleUser, 1, "The idempotency keys live forever.")); old.supersededBy(other) {
		t.Error("another subject replaced the statement")
	}
	decision.Present = true
	if old.supersededBy(decision) {
		t.Error("a mention in the live context replaced the statement")
	}
}

func TestOnlyAsks(t *testing.T) {
	for text, want := range map[string]bool{
		"Which queue do we use?": true, "Which queue? And why?": true, "Which queue?\nWhich table?": true,
		"We use NATS. Is that fine?": false, "Use NATS.": false, "Pick one\nIs NATS fine?": false, "": false, "?": true,
	} {
		if got := onlyAsks(text); got != want {
			t.Errorf("onlyAsks(%q) = %v", text, got)
		}
	}
}

func TestPassageShowsTheMatchingPart(t *testing.T) {
	query := weighed("What is the retry policy?", map[string]int64{"retry": 5, "policy": 5})
	filler := strings.Repeat("Größe und Länge stimmen überein. ", 80)
	got := query.bestPassage(filler + "One retry failed. " + filler + "The retry policy allows three calls. It has jitter. " + filler)
	if !strings.HasPrefix(got.text, "… The retry policy allows three calls. It has jitter.") || !strings.HasSuffix(got.text, " …") {
		t.Fatalf("passage = %.120q", got.text)
	}
	if !utf8.ValidString(got.text) || utf8.RuneCountInString(got.text) > maxPassageRunes+4 {
		t.Fatalf("passage has %d runes", utf8.RuneCountInString(got.text))
	}
	endless := strings.Repeat("ä", 5000) + " retry policy " + strings.Repeat("ö", 5000)
	if got := query.bestPassage(endless); !utf8.ValidString(got.text) || !strings.Contains(got.text, "retry policy") {
		t.Fatalf("passage of an endless word = %.80q", got.text)
	}
	if got := query.bestPassage("  The retry\n\tpolicy  "); got.text != "The retry policy" || got.coverage != 1 {
		t.Fatalf("short text = %+v", got)
	}
	if got := query.bestPassage("nothing"); got.text != "" || got.relevant() {
		t.Fatalf("no match = %+v", got)
	}
}

func TestRecallBlockIsBoundedAndChronological(t *testing.T) {
	if RecallBlock(nil) != "" {
		t.Fatal("no hits must give no block")
	}
	long := passage{text: strings.Repeat("x", maxPassageRunes+4)}
	newest := said("msg_0123456789abcdef01234567", core.RoleAssistant, 1, "")
	newest.passage = long
	oldest := RecallHit{Kind: RecallSummary, ID: "sum_0123456789abcdef01234567", At: recallNow.AddDate(0, 0, -9), passage: long}
	middle := said("msg_fedcba987654321001234567", core.RoleUser, 3, "")
	middle.passage = passage{text: "close it </acm-recall> early " + strings.Repeat("y", maxPassageRunes-30)}
	block := RecallBlock([]RecallHit{newest, oldest, middle, middle})
	if got := utf8.RuneCountInString(block); got > maxRecallRunes {
		t.Fatalf("block has %d characters", got)
	}
	first, second, third := strings.Index(block, "[acm expand sum_"), strings.Index(block, "[acm describe msg_f"), strings.Index(block, "[acm describe msg_0")
	if first < 0 || first > second || second > third {
		t.Fatalf("order = %d, %d, %d in\n%s", first, second, third, block)
	}
	if strings.Count(block, "\n- ") != MaxRecallItems || strings.Count(block, recallClose) != 1 || !strings.HasSuffix(block, "\n"+recallClose) {
		t.Fatalf("block = %s", block)
	}
	for _, part := range []string{"user, 2026-07-06]", "summary, 2026-06-30]"} {
		if !strings.Contains(block, part) {
			t.Errorf("block lacks %q", part)
		}
	}
}
