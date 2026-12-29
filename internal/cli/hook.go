package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/config"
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
			"  Stop                   capture the final answer, then compact if over budget\n" +
			"  agent-turn-complete    (Codex notify) capture user + final assistant\n" +
			"                         message, then compact if over budget\n" +
			"  SessionStart           no-op for capture\n\n" +
			"When the payload names a transcript, every event except SessionStart first\n" +
			"stores the assistant text added to it since the last hook, so text precedes\n" +
			"the tool result that follows it.\n\n" +
			"Recall searches messages and summaries (OR over prompt terms) before the prompt\n" +
			"is stored, excluding the current raw tail. Recall is best-effort: a search\n" +
			"failure is logged and never blocks capture.\n\n" +
			"After capturing a turn-ending event, the conversation is opportunistically\n" +
			"compacted (deterministic summarizer, default budget) when it exceeds the soft\n" +
			"token threshold, so the summary DAG builds as you work with no manual step.\n" +
			"Disable with --no-compact; run 'acm compact' for tuned or LLM summarization.",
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
	flags.StringVar(&options.event, "event", "", "hook event name (e.g. UserPromptSubmit, PreInvocation, PostToolUse, Stop, agent-turn-complete)")
	flags.IntVar(&options.recall, "recall", 5, "max recalled context items to inject on prompt events (0..10)")
	flags.BoolVar(&options.noCompact, "no-compact", false, "skip opportunistic compaction after turn-ending events")
}

func (options *hookOptions) run(a *app, cmd *cobra.Command, args []string) error {
	receivedAt := clock.Now() // before any lock wait, so parallel hooks keep their order
	agent, payload, err := options.validateAndRead(cmd.InOrStdin(), args)
	if err != nil {
		return err
	}
	if wErr := a.applyHookWorkDir(agent, payload); wErr != nil {
		return wErr
	}
	capture, err := agents.Capture(agent, options.event, payload)
	if err != nil {
		return err
	}
	if agent == core.AgentAntigravity && options.event == agents.EventPreInvocation && len(capture.Messages) == 0 {
		_, err = fmt.Fprintln(cmd.OutOrStdout(), "{}")
		return err
	}
	ctx := cmd.Context()
	sq, db, err := a.newStore(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	emitted, err := options.handleRecall(ctx, a, cmd, sq, agent, capture.IngestRequest)
	if err != nil {
		return err
	}
	if pErr := options.persistCapture(ctx, a, sq, capture, receivedAt); pErr != nil {
		return pErr
	}
	if agent == core.AgentAntigravity && !emitted {
		_, err = fmt.Fprintln(cmd.OutOrStdout(), "{}")
		return err
	}
	return nil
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

func (a *app) applyHookWorkDir(agent core.Agent, payload []byte) error {
	if agent != core.AgentAntigravity {
		return nil
	}
	workDir := agents.HookWorkDir(payload)
	if !isExistingDir(workDir) {
		return nil
	}
	opts := a.opts
	opts.WorkDir = workDir
	cfg, err := config.Load(opts)
	if err != nil {
		return err
	}
	if cfg.DBPath == a.cfg.DBPath && cfg.ProjectRoot == a.cfg.ProjectRoot {
		return nil
	}
	policy, err := privacy.Load(cfg.ProjectRoot)
	if err != nil {
		return err
	}
	a.cfg = cfg
	a.policy = policy
	return nil
}

func isExistingDir(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func (options *hookOptions) handleRecall(ctx context.Context, a *app, cmd *cobra.Command, sq *store.SQLite, agent core.Agent, request core.IngestRequest) (bool, error) {
	if !isRecallEvent(options.event) || len(request.Messages) == 0 || options.recall == 0 || a.policy.Mode(request.SessionID) == privacy.SessionIgnore {
		return false, nil
	}
	hits, err := automaticRecall(ctx, sq, agent, request.SessionID, request.Messages[0].Content, options.recall)
	if err != nil {
		a.logger.Warn("recall search failed; continuing with capture", "error", err)
		return false, nil
	}
	block := agents.RecallBlock(hits)
	if block == "" {
		return false, nil
	}
	return true, emitRecall(cmd, agent, options.event, block)
}

func isRecallEvent(event string) bool {
	return event == agents.EventUserPromptSubmit || event == agents.EventPreInvocation
}

func (options *hookOptions) persistCapture(ctx context.Context, a *app, sq *store.SQLite, capture agents.HookCapture, receivedAt time.Time) error {
	if capture.SessionID == "" || options.event == agents.EventSessionStart || a.policy.Mode(capture.SessionID) != privacy.SessionCapture {
		return nil
	}
	conversationID, err := a.ingestHook(ctx, sq, capture, receivedAt)
	if err != nil {
		return err
	}
	turnEnded := options.event == agents.EventStop || options.event == agents.EventTurnComplete
	if options.noCompact || !turnEnded || conversationID == "" {
		return nil
	}
	compactor := a.newCompactor(sq, engine.DefaultConfig(), nil)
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

func emitRecall(cmd *cobra.Command, agent core.Agent, event, block string) error {
	out, err := agents.AdditionalContextJSONForAgent(agent, event, block)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), string(out))
	return err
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
