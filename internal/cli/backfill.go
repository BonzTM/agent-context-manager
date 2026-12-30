package cli

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/store"
)

const (
	defaultBackfillConversations = 1_000
	defaultBackfillTranscripts   = 32
)

type backfillResult struct {
	Failed         int // stored without their text, because redaction failed
	ConversationID string
	Transcripts    int
	Unavailable    int
	Candidates     int
	Missing        int
	Malformed      int
	Appended       int
}

// transcriptScan aggregates the assistant candidates and diagnostics from one
// conversation's transcripts. Unavailable counts transcripts with no copy on
// disk.
type transcriptScan struct {
	candidates  []core.IngestMessage
	hints       []core.OriginHint
	malformed   int
	unavailable int
}

func newBackfillCmd(a *app) *cobra.Command {
	var apply bool
	var agentName string
	var maxConversations, maxTranscripts int
	cmd := &cobra.Command{
		Use:     "backfill [conversation-id...]",
		GroupID: groupDiagnostics,
		Short:   "Preview or reconcile missing assistant turns from host transcripts",
		Long: "Re-reads the transcripts that captured hook payloads name and stores assistant\n" +
			"text that is missing, for Claude Code, Codex, and Antigravity. OpenCode has no\n" +
			"transcript file. The default is a dry run.\n\n" +
			"Recovered rows carry the host's event time and are placed by it, except that a\n" +
			"row older than the summarized history is placed directly after that history.",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, ids []string) error {
			if maxConversations <= 0 || maxTranscripts <= 0 {
				return usagef("backfill: limits must be positive")
			}
			agent := core.Agent(agentName)
			if agent != "" && !hasTranscripts(agent) {
				return usagef("backfill: --agent %q has no transcripts to read (want claude-code|codex|antigravity)", agentName)
			}
			return runBackfill(cmd, a, backfillScope{agent: agent, ids: ids, maxConversations: maxConversations, maxTranscripts: maxTranscripts}, apply)
		},
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "persist missing assistant turns (default is dry-run)")
	cmd.Flags().StringVar(&agentName, "agent", "", "only this host: claude-code|codex|antigravity (default all)")
	cmd.Flags().IntVar(&maxConversations, "max-conversations", defaultBackfillConversations, "maximum conversations scanned")
	cmd.Flags().IntVar(&maxTranscripts, "max-transcripts", defaultBackfillTranscripts, "maximum transcript paths per conversation")
	return cmd
}

// backfillScope selects and bounds the conversations of one run.
type backfillScope struct {
	agent            core.Agent
	ids              []string
	maxConversations int
	maxTranscripts   int
}

func hasTranscripts(agent core.Agent) bool {
	return agent == core.AgentClaude || agent == core.AgentCodex || agent == core.AgentAntigravity
}

func runBackfill(cmd *cobra.Command, a *app, scope backfillScope, apply bool) error {
	ctx := cmd.Context()
	sq, db, err := a.newStore(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	conversations, err := selectBackfillConversations(ctx, sq, scope)
	if err != nil {
		return err
	}
	service := a.coreService(sq)
	for _, conversation := range conversations {
		result, bErr := backfillConversation(ctx, service, sq, conversation, apply, scope.maxTranscripts)
		if bErr != nil {
			return bErr
		}
		if _, wErr := fmt.Fprintf(cmd.OutOrStdout(), "%s: transcripts=%d unavailable=%d candidates=%d missing=%d appended=%d malformed=%d mode=%s\n",
			result.ConversationID, result.Transcripts, result.Unavailable, result.Candidates, result.Missing, result.Appended, result.Malformed,
			backfillMode(apply)); wErr != nil {
			return wErr
		}
		if result.Failed > 0 {
			a.logger.Warn("redaction failed, so these messages have no text", "conversation", result.ConversationID, "messages", result.Failed)
		}
	}
	return nil
}

func selectBackfillConversations(ctx context.Context, sq *store.SQLite, scope backfillScope) ([]core.Conversation, error) {
	all, err := sq.ListConversations(ctx, scope.agent)
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(c core.Conversation) bool { return !hasTranscripts(c.Agent) })
	if len(scope.ids) == 0 {
		if len(all) > scope.maxConversations {
			return nil, fmt.Errorf("backfill: %d conversations exceed --max-conversations %d", len(all), scope.maxConversations)
		}
		return all, nil
	}
	if len(scope.ids) > scope.maxConversations {
		return nil, fmt.Errorf("backfill: %d requested conversations exceed --max-conversations %d", len(scope.ids), scope.maxConversations)
	}
	return filterConversations(all, scope.ids)
}

func filterConversations(all []core.Conversation, ids []string) ([]core.Conversation, error) {
	byID := make(map[string]core.Conversation, len(all))
	for _, conversation := range all {
		byID[conversation.ID] = conversation
	}
	selected := make([]core.Conversation, 0, len(ids))
	for _, id := range ids {
		conversation, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("backfill: conversation %s not found among hosts with transcripts", id)
		}
		selected = append(selected, conversation)
	}
	return selected, nil
}

func backfillConversation(ctx context.Context, service *core.Service, sq *store.SQLite, conversation core.Conversation, apply bool, maxTranscripts int) (backfillResult, error) {
	messages, err := sq.ListMessages(ctx, conversation.ID, 0, 0)
	if err != nil {
		return backfillResult{}, err
	}
	sources, err := transcriptSources(conversation.Agent, messages, maxTranscripts)
	if err != nil {
		return backfillResult{}, err
	}
	scan, err := scanTranscripts(conversation.Agent, sources)
	if err != nil {
		return backfillResult{}, err
	}
	result := backfillResult{
		ConversationID: conversation.ID, Transcripts: len(sources), Unavailable: scan.unavailable,
		Candidates: len(scan.candidates), Malformed: scan.malformed,
	}
	if len(scan.candidates) == 0 && len(scan.hints) == 0 {
		return result, nil
	}
	ingested, err := service.Ingest(ctx, core.IngestRequest{
		Agent: conversation.Agent, SessionID: conversation.SessionID,
		Messages: scan.candidates, OriginHints: scan.hints, DryRun: !apply, Reorder: true, MatchImported: scan.unavailable == 0,
	})
	result.Missing = ingested.Appended
	result.Failed = ingested.Failed
	if apply {
		result.Appended = ingested.Appended
	}
	return result, err
}

// transcriptSources lists the distinct transcripts named by stored hook payloads.
func transcriptSources(agent core.Agent, messages []core.Message, limit int) ([]agents.TranscriptSource, error) {
	seen := make(map[string]bool)
	var sources []agents.TranscriptSource
	for _, message := range messages {
		if message.Raw == "" {
			continue
		}
		source := agents.PayloadTranscript(agent, []byte(message.Raw))
		if source.Path == "" || seen[source.Path] {
			continue
		}
		if len(sources) == limit {
			return nil, fmt.Errorf("backfill: conversation %s exceeds --max-transcripts %d", message.ConversationID, limit)
		}
		seen[source.Path] = true
		sources = append(sources, source)
	}
	return sources, nil
}

// scanTranscripts reads each transcript once. One with no copy on disk (deleted,
// or pruned by the host) is counted as unavailable and skipped, so one lost file
// never aborts the whole backfill; any other read error does.
func scanTranscripts(agent core.Agent, sources []agents.TranscriptSource) (transcriptScan, error) {
	var scan transcriptScan
	for _, source := range sources {
		batch, err := agents.ReadTranscript(agent, source, core.TranscriptCursor{}, math.MaxInt64)
		if errors.Is(err, os.ErrNotExist) {
			scan.unavailable++
			continue
		}
		if err != nil {
			return transcriptScan{}, err
		}
		scan.malformed += batch.Report.Malformed
		scan.candidates = append(scan.candidates, batch.Messages...)
		scan.hints = append(scan.hints, batch.Hints...)
	}
	return scan, nil
}

func backfillMode(apply bool) string {
	if apply {
		return "apply"
	}
	return "dry-run"
}
