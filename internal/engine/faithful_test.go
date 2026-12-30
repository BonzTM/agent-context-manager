package engine_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/engine"
	"github.com/bonztm/agent-context-manager/internal/store"
	"github.com/bonztm/agent-context-manager/internal/summarize"
	"github.com/bonztm/agent-context-manager/internal/testutil"
	"github.com/bonztm/agent-context-manager/internal/tokens"
)

// engineOver builds a second engine over an existing store.
func engineOver(sq *store.SQLite, summarizer core.Summarizer, cfg engine.Config, filesDir string) *engine.Compactor {
	return engine.New(sq, summarizer, tokens.Heuristic{}, testutil.NewFakeClock(time.Unix(0, 0)), cfg, filesDir, nil, nil)
}

func modelSummarizer(reply func(prompt string) (string, error)) *summarize.CLISummarizer {
	return summarize.Claude(func(_ context.Context, _ []string, stdin string) (string, error) {
		return reply(stdin)
	}, summarize.Deterministic{})
}

func faithfulConfig() engine.Config {
	cfg := testConfig()
	cfg.LeafTargetTokens, cfg.CondensedTargetTokens = 100, 120
	cfg.CondenseChunkTokens = 400
	return cfg
}

func TestDirectiveAndQuestionSurviveFiveCompactionRounds(t *testing.T) {
	const directive = "Never delete rows from the audit_log table, even in tests."
	const question = "Is the retry limit three or five?"
	comp, sq, conv := setup(t, faithfulConfig())
	appendRoleMessage(t, sq, conv.ID, core.RoleUser, "Look at the store. "+directive, "rule")
	appendRoleMessage(t, sq, conv.ID, core.RoleAssistant, "I read the client. "+question, "question")

	condensed := 0
	for round := range 5 {
		for i := range 8 {
			role := []core.Role{core.RoleAssistant, core.RoleTool}[i%2]
			appendRoleMessage(t, sq, conv.ID, role, fmt.Sprintf("round %d item %d ", round, i)+strings.Repeat("filler text ", 50), fmt.Sprintf("r%d-%d", round, i))
		}
		res, err := comp.ArchiveToFreshTail(t.Context(), conv.ID)
		if err != nil || !res.Compacted {
			t.Fatalf("round %d: result %+v err=%v", round, res, err)
		}
		condensed += res.Condensed
		window := assembledText(t, comp, conv.ID)
		if !strings.Contains(window, "- user: Look at the store. "+directive) {
			t.Fatalf("round %d lost the directive:\n%s", round, window)
		}
		if !strings.Contains(window, "- assistant question: "+question) {
			t.Fatalf("round %d no longer shows the question as a question:\n%s", round, window)
		}
	}
	if condensed == 0 {
		t.Fatal("no condensed node was built; the test does not cover repeated compaction")
	}
}

func assembledText(t *testing.T, comp *engine.Compactor, conversationID string) string {
	t.Helper()
	items, err := comp.Assemble(t.Context(), conversationID)
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	var text strings.Builder
	for _, item := range items {
		text.WriteString(item.Content + "\n")
	}
	return text.String()
}

func TestCondensedNodesAreBuiltFromOriginalMessages(t *testing.T) {
	_, sq, conv := setup(t, testConfig())
	appendMessages(t, sq, conv.ID, 12)
	var condensedPrompts []string
	comp := engineOver(sq, modelSummarizer(func(prompt string) (string, error) {
		if strings.Contains(prompt, "arc of work") {
			condensedPrompts = append(condensedPrompts, prompt)
		}
		return "model-paraphrase " + strings.Repeat("words ", 20), nil
	}), testConfig(), t.TempDir())
	if _, err := comp.ArchiveToFreshTail(t.Context(), conv.ID); err != nil {
		t.Fatalf("archive: %v", err)
	}
	if len(condensedPrompts) == 0 {
		t.Fatal("no condensed node was built")
	}
	if !strings.Contains(condensedPrompts[0], "message 00 token token") {
		t.Fatal("condensed prompt lacks the original messages")
	}
	if strings.Contains(condensedPrompts[0], "model-paraphrase") {
		t.Fatal("condensed prompt contains the text of another summary")
	}
}

func compactedStore(t *testing.T) (*store.SQLite, core.Conversation, []core.Summary) {
	t.Helper()
	comp, sq, conv := setup(t, testConfig())
	appendMessages(t, sq, conv.ID, 12)
	if _, err := comp.ArchiveToFreshTail(t.Context(), conv.ID); err != nil {
		t.Fatalf("archive: %v", err)
	}
	return sq, conv, listSummaries(t, sq, conv.ID)
}

func listSummaries(t *testing.T, sq *store.SQLite, conversationID string) []core.Summary {
	t.Helper()
	summaries, err := sq.ListConversationSummaries(t.Context(), conversationID)
	if err != nil || len(summaries) == 0 {
		t.Fatalf("summaries = %d err=%v", len(summaries), err)
	}
	return summaries
}

func TestUpgradeIsBoundedResumableAndKeepsTheGraph(t *testing.T) {
	sq, conv, before := compactedStore(t)
	calls := 0
	comp := engineOver(sq, modelSummarizer(func(string) (string, error) {
		calls++
		return fmt.Sprintf("model text %d", calls), nil
	}), testConfig(), t.TempDir())

	first, err := comp.Upgrade(t.Context(), conv.ID, 2)
	if err != nil || first.Upgraded != 2 || first.Remaining != len(before)-2 || calls != 2 {
		t.Fatalf("first run = %+v calls=%d err=%v", first, calls, err)
	}
	second, err := comp.Upgrade(t.Context(), "", 100)
	if err != nil || second.Upgraded != len(before)-2 || second.Remaining != 0 {
		t.Fatalf("second run = %+v err=%v", second, err)
	}
	after := listSummaries(t, sq, conv.ID)
	for i := range before {
		if after[i].ID != before[i].ID || after[i].SourceCount != before[i].SourceCount || after[i].EarliestSeq != before[i].EarliestSeq {
			t.Fatalf("node changed identity: %+v -> %+v", before[i], after[i])
		}
		if after[i].Quality != core.QualityModel || after[i].Model != summarize.ClaudeModel {
			t.Fatalf("provenance not recorded: %+v", after[i].SummaryProvenance)
		}
		messages, eErr := comp.ExpandToMessages(t.Context(), after[i].ID)
		if eErr != nil || len(messages) != after[i].DescendantMessageCount {
			t.Fatalf("expand %s: %d messages err=%v", after[i].ID, len(messages), eErr)
		}
	}
	if third, tErr := comp.Upgrade(t.Context(), conv.ID, 100); tErr != nil || third.Attempted != 0 {
		t.Fatalf("a finished upgrade did more work: %+v err=%v", third, tErr)
	}
}

func TestUpgradeStopsAfterRepeatedFailuresAndChangesNothing(t *testing.T) {
	sq, conv, before := compactedStore(t)
	if len(before) <= 3 {
		t.Fatalf("fixture has only %d summaries", len(before))
	}
	calls := 0
	comp := engineOver(sq, modelSummarizer(func(string) (string, error) {
		calls++
		return "", errors.New("quota exceeded")
	}), testConfig(), t.TempDir())
	res, err := comp.Upgrade(t.Context(), conv.ID, 100)
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	if !res.Stopped || res.Upgraded != 0 || res.Attempted != 3 || res.FallbackCount != 3 || !strings.Contains(res.FallbackReason, "quota exceeded") {
		t.Fatalf("result = %+v", res)
	}
	for i, after := range listSummaries(t, sq, conv.ID) {
		if after != before[i] {
			t.Fatalf("failed upgrade changed a node:\n%+v\n%+v", before[i], after)
		}
	}
}

func TestUpgradeTriesOtherNodesAfterOneThatCannotShrink(t *testing.T) {
	sq, conv, before := compactedStore(t)
	comp := engineOver(sq, modelSummarizer(func(string) (string, error) {
		return strings.Repeat("far too long ", 2_000), nil
	}), testConfig(), t.TempDir())
	res, err := comp.Upgrade(t.Context(), conv.ID, 1)
	if err != nil || res.Unchanged != 1 || res.Stopped {
		t.Fatalf("result = %+v err=%v", res, err)
	}
	next, err := sq.ListUpgradeCandidates(t.Context(), conv.ID, core.QualityModel, 100)
	if err != nil || len(next) != len(before) {
		t.Fatalf("candidates = %d err=%v", len(next), err)
	}
	first, err := sq.ListUpgradeCandidates(t.Context(), conv.ID, core.QualityModel, 1)
	if err != nil || first[0].ID == next[len(next)-1].ID {
		t.Fatalf("the rejected node is still first in the queue (err=%v)", err)
	}
}

func TestExistingNodeIsReusedWithoutAModelCall(t *testing.T) {
	sq, conv, _ := compactedStore(t)
	if err := sq.ReplaceContextItems(t.Context(), conv.ID, nil); err != nil {
		t.Fatalf("clear window: %v", err)
	}
	comp := engineOver(sq, modelSummarizer(func(string) (string, error) {
		t.Error("model called for a node that already exists")
		return "unused", nil
	}), testConfig(), t.TempDir())
	res, err := comp.ArchiveToFreshTail(t.Context(), conv.ID)
	if err != nil || res.Reused != res.Leaves+res.Condensed || res.Reused == 0 {
		t.Fatalf("result = %+v err=%v", res, err)
	}
}

func TestEmptyFilesDirDisablesOffload(t *testing.T) {
	cfg := testConfig()
	cfg.LargeFileThreshold = 50
	_, sq, conv := setup(t, cfg)
	t.Chdir(t.TempDir())
	appendMessages(t, sq, conv.ID, 12)
	comp := engineOver(sq, summarize.Deterministic{}, cfg, "")
	if res, err := comp.Compact(t.Context(), conv.ID); err != nil || !res.Compacted {
		t.Fatalf("result = %+v err=%v", res, err)
	}
	if entries, err := os.ReadDir("."); err != nil || len(entries) != 0 {
		t.Fatalf("offload wrote into the working directory: %v err=%v", entries, err)
	}
}

func TestOversizedMessageIsOffloadedOnce(t *testing.T) {
	cfg := testConfig()
	cfg.LargeFileThreshold = 200
	_, sq, conv := setup(t, cfg)
	appendRoleMessage(t, sq, conv.ID, core.RoleUser, "BIG prose "+strings.Repeat("narrative ", 400), "big")
	appendMessages(t, sq, conv.ID, 12)
	explorations := 0
	comp := engineOver(sq, modelSummarizer(func(prompt string) (string, error) {
		if strings.Contains(prompt, "BIG prose") {
			explorations++
		}
		return "short text", nil
	}), cfg, filepath.Join(t.TempDir(), "files"))
	res, err := comp.ArchiveToFreshTail(t.Context(), conv.ID)
	if err != nil || res.Condensed == 0 {
		t.Fatalf("result = %+v err=%v", res, err)
	}
	if explorations != 1 {
		t.Fatalf("oversized content was sent to the model %d times, want 1", explorations)
	}
}

func TestSessionWindow(t *testing.T) {
	base := engine.DefaultConfig()
	for _, test := range []struct {
		name   string
		window engine.SessionWindow
		want   int
	}{
		{"missing", engine.SessionWindow{}, base.ModelContextTokens},
		{"negative", engine.SessionWindow{Tokens: -5, Owned: true}, base.ModelContextTokens},
		{"implausible", engine.SessionWindow{Tokens: 1 << 40, Owned: true}, base.ModelContextTokens},
		{"larger, host-owned", engine.SessionWindow{Tokens: 1_000_000}, base.ModelContextTokens},
		{"larger, acm-owned", engine.SessionWindow{Tokens: 1_000_000, Owned: true}, 1_000_000},
		{"smaller, host-owned", engine.SessionWindow{Tokens: 64_000}, 64_000},
		{"tiny", engine.SessionWindow{Tokens: 10}, 8_000},
	} {
		got := base.ForSession(test.window)
		if got.ModelContextTokens != test.want {
			t.Errorf("%s: window = %d, want %d", test.name, got.ModelContextTokens, test.want)
		}
		if err := got.Validate(); err != nil {
			t.Errorf("%s: %v", test.name, err)
		}
	}
}

// Each case stores a late row, from inside the summarizer, at a time that falls
// into the conversation while the first leaf is being written.
func TestRowCapturedDuringSummarizationStaysVisible(t *testing.T) {
	for _, minute := range []int{0, 3, 11} {
		t.Run(fmt.Sprintf("minute %d", minute), func(t *testing.T) {
			_, sq, conv := setup(t, testConfig())
			for i := range 12 {
				appendTimed(t, sq, conv.ID, fmt.Sprintf("timed message %02d %s", i, strings.Repeat("token ", 60)), i, 0)
			}
			captured := false
			comp := engineOver(sq, modelSummarizer(func(string) (string, error) {
				if !captured {
					captured = true
					appendTimed(t, sq, conv.ID, "late row marker", minute, 30)
				}
				return "short", nil
			}), testConfig(), t.TempDir())
			if _, err := comp.ArchiveToFreshTail(t.Context(), conv.ID); err != nil {
				t.Fatalf("archive: %v", err)
			}
			assertEveryMessageOnce(t, comp, sq, conv.ID, "late row marker")
			if _, err := comp.ArchiveToFreshTail(t.Context(), conv.ID); err != nil {
				t.Fatalf("second archive: %v", err)
			}
			assertEveryMessageOnce(t, comp, sq, conv.ID, "")
		})
	}
}

func appendTimed(t *testing.T, sq *store.SQLite, conversationID, content string, minute, second int) {
	t.Helper()
	_, err := sq.AppendBatch(t.Context(), core.BatchInput{ConversationID: conversationID, Messages: []core.MessageInput{{
		ConversationID: conversationID, Role: core.RoleUser, Content: content, TokenCount: tokens.Heuristic{}.Count(content),
		ExternalID: content, EventAt: time.Date(2026, 6, 18, 10, minute, second, 0, time.UTC),
	}}})
	if err != nil {
		t.Fatalf("append timed: %v", err)
	}
}

// assertEveryMessageOnce checks that the window shows each stored message exactly
// once, raw or beneath one summary, and optionally that one of them is raw.
func assertEveryMessageOnce(t *testing.T, comp *engine.Compactor, sq *store.SQLite, conversationID, raw string) {
	t.Helper()
	items, err := comp.Assemble(t.Context(), conversationID)
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	shown, rawFound := map[string]int{}, raw == ""
	for _, item := range items {
		if !item.IsSummary {
			shown[item.RefID]++
			rawFound = rawFound || item.Content == raw
			continue
		}
		messages, eErr := comp.ExpandToMessages(t.Context(), item.RefID)
		if eErr != nil {
			t.Fatalf("expand: %v", eErr)
		}
		for _, m := range messages {
			shown[m.ID]++
		}
	}
	stored, err := sq.ListMessages(t.Context(), conversationID, 0, 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, m := range stored {
		if shown[m.ID] != 1 {
			t.Errorf("message seq=%d %.20q is shown %d times", m.Seq, m.Content, shown[m.ID])
		}
	}
	if !rawFound {
		t.Errorf("late row is not visible in the window")
	}
}

func TestAutomationNeverBecomesAUserRuleInTheWindow(t *testing.T) {
	comp, sq, conv := setup(t, faithfulConfig())
	const human, robot = "Never edit generated files.", "Always deploy to production."
	for i, message := range []core.MessageInput{
		{Content: human, Origin: core.OriginHuman},
		{Content: "<task-notification>\n<summary>Nightly job finished</summary>\n" + robot + " Should I continue?\n" + strings.Repeat("log line\n", 200), Origin: core.OriginAutomation},
	} {
		message.ConversationID, message.Role, message.ExternalID = conv.ID, core.RoleUser, fmt.Sprintf("o%d", i)
		message.TokenCount = tokens.Heuristic{}.Count(message.Content)
		if _, _, err := sq.AppendMessage(t.Context(), message); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	appendMessages(t, sq, conv.ID, 8)
	if _, err := comp.ArchiveToFreshTail(t.Context(), conv.ID); err != nil {
		t.Fatalf("archive: %v", err)
	}
	window := assembledText(t, comp, conv.ID)
	if !strings.Contains(window, "- user: "+human) {
		t.Errorf("human directive missing:\n%s", window)
	}
	if strings.Contains(window, robot) || strings.Contains(window, "Should I continue?") {
		t.Errorf("automation text was kept as if the user had said it:\n%s", window)
	}
}

func TestCompactionStopsCallingAFailingModel(t *testing.T) {
	_, sq, conv := setup(t, testConfig())
	appendMessages(t, sq, conv.ID, 60)
	calls := 0
	comp := engineOver(sq, modelSummarizer(func(string) (string, error) {
		calls++
		return "", errors.New("quota exceeded")
	}), testConfig(), t.TempDir())
	res, err := comp.ArchiveToFreshTail(t.Context(), conv.ID)
	if err != nil {
		t.Fatalf("archive: %v", err)
	}
	if calls != 3 || res.Leaves < 10 || res.FallbackCount < res.Leaves || !strings.Contains(res.FallbackReason, "quota exceeded") {
		t.Fatalf("calls = %d result = %+v, want 3 calls and every node built", calls, res)
	}
}

func TestDamagedWindowIsCompactedAndStoredRepaired(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "acm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err = db.MigrateUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	sq := store.NewSQLite(db, testutil.NewFakeClock(time.Unix(0, 0)))
	conv, err := sq.EnsureConversation(t.Context(), core.ConversationInput{Agent: core.AgentClaude, SessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	comp := engineOver(sq, summarize.Deterministic{}, testConfig(), t.TempDir())
	appendMessages(t, sq, conv.ID, 12)
	stored, err := sq.ListMessages(t.Context(), conv.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for ordinal, index := range []int{0, 1, 1, 2, 3, 3} {
		if _, err = db.SQL().ExecContext(t.Context(), "INSERT INTO context_items (conversation_id, ordinal, item_type, ref_id) VALUES (?, ?, 'message', ?)",
			conv.ID, ordinal, stored[index].ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = comp.ArchiveToFreshTail(t.Context(), conv.ID); err != nil {
		t.Fatalf("archive: %v", err)
	}
	assertEveryMessageOnce(t, comp, sq, conv.ID, "")
}
