package engine_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/engine"
	"github.com/bonztm/agent-context-manager/internal/store"
	"github.com/bonztm/agent-context-manager/internal/summarize"
	"github.com/bonztm/agent-context-manager/internal/tokens"
)

// legacyCut is what summarizeWithGuard of acm 1.4.0 (78efdb8) stored.
func legacyCut(joined string, targetTokens int) string {
	runes := []rune(joined)
	if len(runes) <= targetTokens*4 {
		return joined
	}
	return string(runes[:targetTokens*4]) + "…"
}

func legacyLeaf(t *testing.T, sq *store.SQLite, conversationID, content string, messages ...core.Message) core.Summary {
	t.Helper()
	in := core.LeafSummaryInput{
		ConversationID: conversationID, Content: content, TokenCount: tokens.Heuristic{}.Count(content),
		EarliestSeq: messages[0].Seq, LatestSeq: messages[len(messages)-1].Seq, DescendantMessageCount: len(messages),
	}
	for _, m := range messages {
		in.SourceMessageIDs = append(in.SourceMessageIDs, m.ID)
	}
	summary, err := sq.CreateLeafSummary(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	return summary
}

func qualityOf(t *testing.T, sq *store.SQLite, id string) core.SummaryQuality {
	t.Helper()
	summary, err := sq.GetSummary(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return summary.Quality
}

func TestOnlyExactLegacyTruncationsAreRecognized(t *testing.T) {
	long := "é start " + strings.Repeat("detail of the work ", 300)
	joined := "user: " + long + "\nassistant: answer"
	tests := []struct {
		name, first, second, content string
		want                         core.SummaryQuality
	}{
		{"default cut", long, "answer", legacyCut(joined, 512), core.QualityPreview},
		{"custom cut", long, "answer", legacyCut(joined, 200), core.QualityPreview},
		// Smaller than its sources, so it can also be the answer of a model.
		{"short copy", "ok", "fine", "user: ok\nassistant: fine", core.QualityUnknown},
		{"model text", long, "answer", "The user described the work in detail and the assistant answered.", core.QualityUnknown},
		{"model text that ends with an ellipsis", long, "answer", strings.Repeat("The user described work. ", 60) + "…", core.QualityUnknown},
		{"model quotes a short start", long, "answer", legacyCut(joined, 20), core.QualityUnknown},
		{"one changed letter", long, "answer", strings.Replace(legacyCut(joined, 512), "work", "Work", 1), core.QualityUnknown},
		{"cut at another length", long, "answer", string([]rune(joined)[:2047]) + "…", core.QualityUnknown},
		{"no mark of a cut", long, "answer", string([]rune(joined)[:2048]), core.QualityUnknown},
		{"empty", long, "answer", "", core.QualityUnknown},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			comp, sq, conv := setup(t, testConfig())
			first := appendRoleMessage(t, sq, conv.ID, core.RoleUser, test.first, "m1")
			second := appendRoleMessage(t, sq, conv.ID, core.RoleAssistant, test.second, "m2")
			node := legacyLeaf(t, sq, conv.ID, test.content, first, second)
			unknown, err := comp.ClassifyLegacy(t.Context(), conv.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got := qualityOf(t, sq, node.ID); got != test.want || (unknown == 0) != (test.want == core.QualityPreview) {
				t.Fatalf("quality = %d with %d unknown, want %d", got, unknown, test.want)
			}
		})
	}
}

// acm 1.4.0 kept only an answer that was smaller than its input.
func TestLegacyCopyOfAShortSourceIsRecognized(t *testing.T) {
	comp, sq, conv := setup(t, testConfig())
	node := legacyLeaf(t, sq, conv.ID, "user: ok", appendRoleMessage(t, sq, conv.ID, core.RoleUser, "ok", "m1"))
	if unknown, err := comp.ClassifyLegacy(t.Context(), conv.ID); err != nil || unknown != 0 || qualityOf(t, sq, node.ID) != core.QualityPreview {
		t.Fatalf("unknown = %d, %v", unknown, err)
	}
}

func TestLegacyTruncationsAreUpgradedOffline(t *testing.T) {
	_, sq, conv := setup(t, testConfig())
	comp := engineOver(sq, summarize.Deterministic{}, engine.DefaultConfig(), t.TempDir())
	texts := make([]string, 2)
	leaves := make([]core.Summary, 2)
	for i := range leaves {
		content := fmt.Sprintf("part %d. ", i) + strings.Repeat("Never edit the generated files. ", 200)
		message := appendRoleMessage(t, sq, conv.ID, core.RoleUser, content, fmt.Sprintf("m%d", i))
		texts[i] = legacyCut("user: "+content, 512)
		leaves[i] = legacyLeaf(t, sq, conv.ID, texts[i], message)
	}
	parent, err := sq.CreateCondensedSummary(t.Context(), core.CondensedSummaryInput{
		ConversationID: conv.ID, Depth: 1, Content: legacyCut(strings.Join(texts, "\n"), 512), TokenCount: 513,
		ChildSummaryIDs: []string{leaves[0].ID, leaves[1].ID}, EarliestSeq: 1, LatestSeq: 2, DescendantMessageCount: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if unknown, cErr := comp.ClassifyLegacy(t.Context(), ""); cErr != nil || unknown != 0 {
		t.Fatalf("unknown = %d, %v", unknown, cErr)
	}
	result, err := comp.Upgrade(t.Context(), conv.ID, 10)
	if err != nil || result.Upgraded != 3 {
		t.Fatalf("upgrade = %+v, %v; want 3 upgraded", result, err)
	}
	for _, id := range []string{leaves[0].ID, leaves[1].ID, parent.ID} {
		if got := qualityOf(t, sq, id); got != core.QualityExtractive {
			t.Errorf("%s has quality %d", id, got)
		}
	}
}

func TestClassificationNeverChangesAKnownModelSummary(t *testing.T) {
	comp, sq, conv := setup(t, testConfig())
	content := strings.Repeat("words of the user ", 300)
	message := appendRoleMessage(t, sq, conv.ID, core.RoleUser, content, "m1")
	node := legacyLeaf(t, sq, conv.ID, legacyCut("user: "+content, 512), message)
	model := core.SummaryProvenance{Summarizer: core.SummarizerClaude, Quality: core.QualityModel}
	if err := sq.ClassifySummary(t.Context(), node.ID, model); err != nil {
		t.Fatal(err)
	}
	if _, err := comp.ClassifyLegacy(t.Context(), conv.ID); err != nil {
		t.Fatal(err)
	}
	truncation := core.SummaryProvenance{Summarizer: core.SummarizerTruncation, Quality: core.QualityPreview}
	if err := sq.ClassifySummary(t.Context(), node.ID, truncation); err != nil {
		t.Fatal(err)
	}
	if got := qualityOf(t, sq, node.ID); got != core.QualityModel {
		t.Fatalf("quality = %d, want the recorded model", got)
	}
}
