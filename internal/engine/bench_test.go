package engine_test

import (
	"fmt"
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

const benchMessages = 5_000

// BenchmarkSyntheticConversation times one full compaction, one idle pass, one
// assembly, and one archive of everything left (OpenCode's path) over a synthetic 5,000-message coding session. Run it with
// -benchtime=1x; seeding is excluded from every reported metric.
func BenchmarkSyntheticConversation(b *testing.B) {
	for b.Loop() {
		comp, sq, conversationID := seedBenchConversation(b)
		reportPhase(b, "compact_ms", func() error {
			_, err := comp.Compact(b.Context(), conversationID)
			return err
		})
		reportPhase(b, "idle_ms", func() error {
			_, err := comp.Compact(b.Context(), conversationID)
			return err
		})
		reportPhase(b, "assemble_ms", func() error {
			_, err := comp.Assemble(b.Context(), conversationID)
			return err
		})
		reportPhase(b, "archive_ms", func() error {
			_, err := comp.ArchiveToFreshTail(b.Context(), conversationID)
			return err
		})
		reportSteadyState(b, comp, sq, conversationID)
		if items, err := sq.ListContextItems(b.Context(), conversationID); err != nil || len(items) == 0 {
			b.Fatalf("window items = %d err=%v", len(items), err)
		}
	}
}

func reportPhase(b *testing.B, metric string, run func() error) {
	b.Helper()
	started := time.Now()
	if err := run(); err != nil {
		b.Fatalf("%s: %v", metric, err)
	}
	b.ReportMetric(float64(time.Since(started).Microseconds())/1000, metric)
}

// reportSteadyState times the pass OpenCode runs before each prompt: a few new
// messages on top of a long archived history. The maximum shows a pass that also
// condenses the deepest level.
func reportSteadyState(b *testing.B, comp *engine.Compactor, sq *store.SQLite, conversationID string) {
	b.Helper()
	const prompts, perPrompt = 300, 4
	var total, longest time.Duration
	for prompt := range prompts {
		for i := range perPrompt {
			appendBenchMessage(b, sq, conversationID, benchMessages+prompt*perPrompt+i)
		}
		started := time.Now()
		if _, err := comp.ArchiveToFreshTail(b.Context(), conversationID); err != nil {
			b.Fatalf("steady archive: %v", err)
		}
		elapsed := time.Since(started)
		total += elapsed
		longest = max(longest, elapsed)
	}
	b.ReportMetric(float64(total.Microseconds())/1000/prompts, "steady_mean_ms")
	b.ReportMetric(float64(longest.Microseconds())/1000, "steady_max_ms")
}

func appendBenchMessage(b *testing.B, sq *store.SQLite, conversationID string, i int) {
	b.Helper()
	role, content := benchMessage(i)
	if _, _, err := sq.AppendMessage(b.Context(), core.MessageInput{
		ConversationID: conversationID, Role: role, Content: content, Raw: content,
		TokenCount: tokens.Heuristic{}.Count(content), ExternalID: fmt.Sprintf("m%d", i),
	}); err != nil {
		b.Fatalf("append %d: %v", i, err)
	}
}

func seedBenchConversation(b *testing.B) (*engine.Compactor, *store.SQLite, string) {
	b.Helper()
	db, err := store.Open(b.Context(), filepath.Join(b.TempDir(), "acm.db"))
	if err != nil {
		b.Fatalf("open: %v", err)
	}
	b.Cleanup(func() { _ = db.Close() })
	if err = db.MigrateUp(b.Context()); err != nil {
		b.Fatalf("migrate: %v", err)
	}
	clock := testutil.NewFakeClock(time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC))
	sq := store.NewSQLite(db, clock)
	conversation, err := sq.EnsureConversation(b.Context(), core.ConversationInput{Agent: core.AgentClaude, SessionID: "bench"})
	if err != nil {
		b.Fatalf("conversation: %v", err)
	}
	for i := range benchMessages {
		appendBenchMessage(b, sq, conversation.ID, i)
	}
	cfg := engine.DefaultConfig()
	cfg.MaxIterations = 10_000 // finish in one pass so runs are comparable
	comp := engine.New(sq, summarize.Deterministic{}, tokens.Heuristic{}, clock, cfg, b.TempDir(), nil, nil)
	return comp, sq, conversation.ID
}

func benchMessage(i int) (core.Role, string) {
	switch i % 4 {
	case 0:
		return core.RoleUser, fmt.Sprintf("Step %d: update internal/pkg%d/file.go. Never edit generated files. Does the test still fail?", i, i%37)
	case 1:
		return core.RoleAssistant, fmt.Sprintf("I will inspect `Handler%d` first. ", i) + strings.Repeat("The change keeps the existing contract. ", 12)
	default:
		return core.RoleTool, fmt.Sprintf("[tool Bash]\ninput: {\"command\":\"go test ./internal/pkg%d\"}\noutput: ", i%37) +
			strings.Repeat(`ok  \tpackage line of ordinary output\n`, 60) + `--- FAIL: TestThing (0.01s)\n`
	}
}
