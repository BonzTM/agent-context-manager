package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/engine"
	"github.com/bonztm/agent-context-manager/internal/privacy"
	"github.com/bonztm/agent-context-manager/internal/store"
)

type hookOptions struct {
	agentStr  string
	event     string
	recall    int
	noCompact bool
}

func newHookCmd(a *app) *cobra.Command {
	options := &hookOptions{}
	cmd := &cobra.Command{
		Use:     "hook [notification-json]",
		GroupID: groupCapture,
		Short:   "Handle an agent hook event: capture messages, inject recalled context",
		Long: "Reads a hook payload (JSON) on stdin, or from the single positional argument\n" +
			"used by Codex notify, for the given --agent and --event. It captures any\n" +
			"messages it carries into the lossless store, and — for prompt\n" +
			"events — prints a hookSpecificOutput JSON object injecting relevant recalled\n" +
			"context. This is the entrypoint the per-agent hook configs (written by\n" +
			"'acm init') invoke; you rarely run it by hand.\n\n" +
			"Recognized events:\n" +
			"  UserPromptSubmit       capture the prompt and inject recalled context\n" +
			"  PreInvocation          (Antigravity) capture prompt & inject recall on invocationNum == 0\n" +
			"  PostToolUse            capture a tool call/result\n" +
			"  PostToolUseFailure     (Claude Code) capture a failed tool call\n" +
			"  SubagentStop           (Claude Code, Codex) capture a subagent's conclusion\n" +
			"  Stop                   capture the final answer, then compact if over budget\n" +
			"  agent-turn-complete    (Codex notify) capture user + final assistant\n" +
			"                         message, then compact if over budget\n" +
			"  PreCompact             record that the host compacts; print notes for its\n" +
			"                         summary (Claude Code, OpenCode)\n" +
			"  PostCompact            store the host's summary\n" +
			"  SessionStart           after a compaction (source \"compact\"), inject what the\n" +
			"                         agent was doing; nothing for any other source\n\n" +
			"When the payload names a transcript, acm first stores the assistant text added\n" +
			"to it since the last hook, so text precedes the tool result that follows it.\n\n" +
			"A failure never reaches the host: the command exits 0 and 'acm doctor' reports\n" +
			"it. Only wrong flags are an error.\n\n" +
			"Recall searches messages and summaries (OR over prompt terms) before the prompt\n" +
			"is stored, excluding the current raw tail. Recall is best-effort: a search\n" +
			"failure is recorded and never blocks capture.\n\n" +
			"After capturing a turn-ending event, the conversation is opportunistically\n" +
			"compacted (deterministic summarizer, default budget) when it exceeds the soft\n" +
			"token threshold, so the summary DAG builds as you work with no manual step.\n" +
			"Disable with --no-compact; run 'acm compact' for tuned or LLM summarization.\n" +
			"A turn-ending event also advances an open storage upgrade by one small step;\n" +
			"see 'acm storage upgrade'.",
		Example: `  echo '{"session_id":"s","prompt":"hi"}' | acm hook --agent claude-code --event UserPromptSubmit
  echo '{"session_id":"s","tool_name":"Bash","tool_response":{}}' | acm hook --agent codex --event PostToolUse`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return options.run(a, cmd, args) },
	}
	options.bindFlags(cmd)
	return cmd
}

func (options *hookOptions) bindFlags(cmd *cobra.Command) {
	flags := cmd.Flags()
	flags.StringVar(&options.agentStr, "agent", "", "host agent: claude-code|codex|opencode|antigravity")
	flags.StringVar(&options.event, "event", "", "hook event name (e.g. UserPromptSubmit, PreInvocation, PostToolUse, PreCompact, SessionStart, Stop)")
	flags.IntVar(&options.recall, "recall", 5, "max recalled context items to inject on prompt events (0..10)")
	flags.BoolVar(&options.noCompact, "no-compact", false, "skip opportunistic compaction after turn-ending events")
}

func (options *hookOptions) run(a *app, cmd *cobra.Command, args []string) error {
	receivedAt := clock.Now() // before any lock wait, so parallel hooks keep their order
	agent, payload, err := options.validateAndRead(cmd.InOrStdin(), args)
	if err != nil {
		return err
	}
	output, err := options.handle(cmd.Context(), a, agent, payload, receivedAt)
	if err != nil {
		// A host shows a failing hook to the user or stops its work, so acm keeps
		// the failure for `acm doctor` and exits normally.
		a.recordHookFailure(agent, options.event, err)
	}
	if output == "" && agent == core.AgentAntigravity {
		output = "{}" // Antigravity parses the output of every hook
	}
	if output == "" {
		return nil
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), output)
	return err
}

// handle processes one event and returns what the host must read. The output is
// valid also when a later step failed.
func (options *hookOptions) handle(ctx context.Context, a *app, agent core.Agent, payload []byte, receivedAt time.Time) (string, error) {
	if err := a.applyHookWorkDir(payload); err != nil {
		return "", hookFailure{stage: "scope", err: err}
	}
	capture, err := agents.Capture(agent, options.event, payload)
	if err != nil {
		return "", hookFailure{stage: "payload", err: err}
	}
	switch options.event {
	case agents.EventPreCompact, agents.EventPostCompact, agents.EventSessionStart:
		return a.handleCompaction(ctx, options.event, capture, receivedAt)
	}
	if agent == core.AgentAntigravity && options.event == agents.EventPreInvocation && len(capture.Messages) == 0 {
		return "", nil
	}
	sq, db, err := a.newStore(ctx)
	if err != nil {
		return "", hookFailure{stage: "store", err: err}
	}
	defer func() { _ = db.Close() }()
	output, err := options.handleRecall(ctx, a, sq, agent, capture.IngestRequest)
	if err != nil {
		a.recordHookFailure(agent, options.event, hookFailure{stage: "recall", err: err})
	}
	if pErr := options.persistCapture(ctx, a, sq, capture, receivedAt); pErr != nil {
		return output, hookFailure{stage: "capture", err: pErr}
	}
	return output, nil
}

func (options *hookOptions) validateAndRead(stdin io.Reader, args []string) (core.Agent, []byte, error) {
	agent := core.Agent(options.agentStr)
	if !agent.Valid() {
		return agent, nil, fmt.Errorf("hook: invalid --agent %q", options.agentStr)
	}
	if options.event == "" {
		return agent, nil, errors.New("hook: --event is required")
	}
	if options.recall < 0 || options.recall > agents.MaxRecallItems {
		return agent, nil, fmt.Errorf("hook: --recall must be between 0 and %d", agents.MaxRecallItems)
	}
	payload, err := hookPayload(stdin, args)
	if err != nil {
		return agent, nil, fmt.Errorf("hook: read payload: %w", err)
	}
	return agent, payload, nil
}

func (options *hookOptions) handleRecall(ctx context.Context, a *app, sq *store.SQLite, agent core.Agent, request core.IngestRequest) (string, error) {
	if !isRecallEvent(options.event) || len(request.Messages) == 0 || options.recall == 0 || a.policy.Mode(request.SessionID) == privacy.SessionIgnore {
		return "", nil
	}
	hits, err := automaticRecall(ctx, sq, agent, request.SessionID, request.Messages[0].Content, options.recall)
	if err != nil {
		return "", err
	}
	block := agents.RecallBlock(hits)
	if block == "" {
		return "", nil
	}
	output, err := agents.AdditionalContextJSONForAgent(agent, options.event, block)
	return string(output), err
}

func isRecallEvent(event string) bool {
	return event == agents.EventUserPromptSubmit || event == agents.EventPreInvocation
}

func (options *hookOptions) persistCapture(ctx context.Context, a *app, sq *store.SQLite, capture agents.HookCapture, receivedAt time.Time) error {
	if capture.SessionID == "" || a.policy.Mode(capture.SessionID) != privacy.SessionCapture {
		return nil
	}
	conversationID, err := a.ingestHook(ctx, sq, capture, receivedAt)
	if err != nil {
		return err
	}
	turnEnded := options.event == agents.EventStop || options.event == agents.EventTurnComplete
	if turnEnded {
		a.advanceStorageUpgrade(ctx, sq)
	}
	if options.noCompact || !turnEnded || conversationID == "" {
		return nil
	}
	config := engine.DefaultConfig().ForSession(engine.SessionWindow{Tokens: capture.WindowTokens})
	compactor := a.newCompactor(sq, config, nil)
	if _, err := compactor.Compact(ctx, conversationID); err != nil {
		a.logger.Warn("opportunistic compaction failed", "conversation", conversationID, "error", err)
	}
	return nil
}

func automaticRecall(ctx context.Context, sq *store.SQLite, agent core.Agent, sessionID, prompt string, limit int) ([]agents.RecallHit, error) {
	cfg := engine.DefaultConfig()
	return agents.AutomaticRecall(ctx, sq, agents.AutomaticRecallRequest{
		Agent: agent, SessionID: sessionID, Prompt: prompt, Limit: limit,
		FreshTailMessages: cfg.FreshTailMessages, FreshTailTokens: cfg.FreshTailTokens,
		Now: clock.Now(),
	})
}

func hookPayload(stdin io.Reader, args []string) ([]byte, error) {
	if len(args) == 1 {
		return []byte(args[0]), nil
	}
	payload, err := io.ReadAll(stdin)
	if err != nil {
		return nil, fmt.Errorf("hook: read payload: %w", err)
	}
	return payload, nil
}
