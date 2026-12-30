// Package cli wires acm's command-line surface. main does nothing but hand the
// signal-aware root context to Execute; every fallible action lives in a RunE so
// it returns an error that main logs exactly once at the process boundary.
//
// acm is a subcommand tree (hook, capture, init, grep, describe, expand, ...),
// which is the case the handbook reserves cobra for; simple single-purpose
// tools would use stdlib flag instead.
package cli

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/bonztm/agent-context-manager/internal/config"
	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/engine"
	"github.com/bonztm/agent-context-manager/internal/privacy"
	"github.com/bonztm/agent-context-manager/internal/store"
	"github.com/bonztm/agent-context-manager/internal/summarize"
	"github.com/bonztm/agent-context-manager/internal/tokens"
)

// Command group IDs, used to organize the root help output.
const (
	groupSetup       = "setup"
	groupCapture     = "capture"
	groupRetrieval   = "retrieval"
	groupCompaction  = "compaction"
	groupBatch       = "batch"
	groupDiagnostics = "diagnostics"
)

// app is the shared dependency holder for the command tree. It is populated in
// the root PersistentPreRunE (config + logger) and exposes openStore for the
// commands that need the database.
type app struct {
	clock  core.Clock // shared by the store, the service and the engine
	opts   config.Options
	cfg    config.Config
	logger *slog.Logger
	policy *privacy.Policy
}

// Execute builds the root command, runs it against ctx (the signal-cancelled
// root context from main), and logs any failure exactly once through the
// configured logger — so --log-json and --log-level apply to the boundary log
// too. It returns the process exit code.
func Execute(ctx context.Context) int {
	a := newApp()
	if err := newRootCmdWith(a).ExecuteContext(ctx); err != nil {
		logger := a.logger
		if logger == nil {
			// Config load failed before the logger existed; fall back to defaults.
			logger = newLogger(config.Config{LogLevel: slog.LevelInfo})
		}
		logger.Error("acm failed", "error", fmt.Errorf("acm: %w", err))
		return 1
	}
	return 0
}

func newApp() *app { return &app{clock: clock} }

// newRootCmd builds the command tree with a fresh app holder (test entrypoint).
func newRootCmd() *cobra.Command {
	return newRootCmdWith(newApp())
}

// rootLong is the help text of acm itself.
const rootLong = `acm (agent-context-manager) is a local, lossless long-context manager for AI
coding agents — Claude Code, Codex, OpenCode, and Antigravity.

It records every privacy-policy-permitted conversation in a per-project SQLite
database under .acm/, compacts older context into a recoverable hierarchy of
summaries under a token budget, and lets the agent recover any retained original on demand. There is no
service to run and no network connection — just this binary, your agent's hooks,
and a .acm/ directory in each project.

Getting started:
  acm init claude-code        Generate hook + drill-down integration for an agent.

Concepts:
  conversation   One agent session.            (id prefix: conv_)
  message        A retained user/assistant/tool turn.  (id prefix: msg_)
  summary        A compacted span in the summary DAG.  (id prefix: sum_)
  window         The active context: recent raw messages plus summary pointers.

The database is resolved from --db, then $ACM_DB, then the project of the session
directory. In a git repository that is the main checkout, so linked worktrees
share it; elsewhere it is the nearest ancestor .acm/ directory below $HOME.
Run 'acm <command> --help' for full details on any command.`

const rootExample = `  acm init claude-code           # wire up an agent
  acm grep "auth refactor"       # search the full history
  acm compact                    # compact under the token budget
  acm expand sum_1a2b3c          # recover a summary's verbatim sources`

// newRootCmdWith builds the command tree around an existing app holder so the
// caller (Execute) can reach the configured logger after a failed run.
func newRootCmdWith(a *app) *cobra.Command {
	root := &cobra.Command{
		Use:     "acm",
		Short:   "Lossless long-context management for AI coding agents",
		Long:    rootLong,
		Example: rootExample,
		// Errors are logged once in main; cobra should neither print them nor
		// dump usage on a runtime (non-usage) failure.
		SilenceErrors: true,
		SilenceUsage:  true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			cfg, policy, err := loadScope(a.opts)
			// Set the logger on failure too: Execute reports the error through it.
			a.cfg, a.policy, a.logger = cfg, policy, newLogger(cfg)
			return err
		},
	}

	pf := root.PersistentFlags()
	pf.StringVar(&a.opts.DBPath, "db", "", "path to the acm SQLite database (default: resolve <project>/.acm/acm.db)")
	pf.StringVar(&a.opts.LogLevel, "log-level", "", "log level: debug|info|warn|error (default info)")
	pf.BoolVar(&a.opts.LogJSON, "log-json", false, "emit JSON logs instead of text")

	addCommandGroups(root)
	addCommands(root, a)
	return root
}

func addCommandGroups(root *cobra.Command) {
	root.AddGroup(
		&cobra.Group{ID: groupSetup, Title: "Setup & Integration:"},
		&cobra.Group{ID: groupCapture, Title: "Capture & Recall:"},
		&cobra.Group{ID: groupRetrieval, Title: "Retrieval & Drill-down:"},
		&cobra.Group{ID: groupCompaction, Title: "Compaction:"},
		&cobra.Group{ID: groupBatch, Title: "Batch Processing:"},
		&cobra.Group{ID: groupDiagnostics, Title: "Diagnostics:"},
	)
	root.SetHelpCommandGroupID(groupDiagnostics)
	root.SetCompletionCommandGroupID(groupDiagnostics)
}

func addCommands(root *cobra.Command, a *app) {
	root.AddCommand(
		newVersionCmd(),
		newDoctorCmd(a),
		newBackfillCmd(a),
		newBackupCmd(a),
		newIngestCmd(a),
		newGrepCmd(a),
		newDescribeCmd(a),
		newStatsCmd(a),
		newCompactCmd(a),
		newPruneCmd(a),
		newScrubCmd(a),
		newStorageCmd(a),
		newRehomeCmd(a),
		newPinCmd(a),
		newCarryOverCmd(a),
		newExpandCmd(a),
		newExpandQueryCmd(a),
		newWindowCmd(a),
		newHookCmd(a),
		newOpenCodeContextCmd(a),
		newInitCmd(a),
		newMapCmd(a),
	)
}

// clock is the time source of a new command tree. Commands use app.clock. Two
// files still read this variable directly: hook.go and opencode_context.go.
var clock core.Clock = core.SystemClock{}

// newStore opens (and migrates) the database, returning the SQLite store and
// the owning handle. The caller must Close the *store.DB.
func (a *app) newStore(ctx context.Context) (*store.SQLite, *store.DB, error) {
	db, err := a.openStore(ctx)
	if err != nil {
		return nil, nil, err
	}
	return store.NewSQLite(db, a.clock), db, nil
}

// newService wires the core service over the store.
func (a *app) newService(ctx context.Context) (*core.Service, *store.DB, error) {
	sq, db, err := a.newStore(ctx)
	if err != nil {
		return nil, nil, err
	}
	return a.coreService(sq), db, nil
}

func (a *app) coreService(sq *store.SQLite) *core.Service {
	return core.NewService(sq, a.clock, tokens.Heuristic{}, a.logger, a.policy)
}

// newEngine wires the compaction engine over the store with the given config.
// It also returns the SQLite store for commands that read summaries/files
// directly. Pass engine.DefaultConfig() when compaction tuning is irrelevant.
func (a *app) newEngine(ctx context.Context, cfg engine.Config, summarizer core.Summarizer) (*engine.Compactor, *store.SQLite, *store.DB, error) {
	sq, db, err := a.newStore(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	return a.newCompactor(sq, cfg, summarizer), sq, db, nil
}

// newCompactor wires a compaction engine over an already-open store. A nil
// summarizer selects the deterministic default.
func (a *app) newCompactor(sq *store.SQLite, cfg engine.Config, summarizer core.Summarizer) *engine.Compactor {
	if summarizer == nil {
		summarizer = summarize.Deterministic{}
	}
	filesDir := filepath.Join(filepath.Dir(a.cfg.DBPath), "files")
	return engine.New(sq, summarizer, tokens.Heuristic{}, a.clock, cfg, filesDir, a.logger)
}

// summarizerByName builds the configured summarizer. "claude"/"codex" reuse the
// host agent's own model via headless CLI, falling back to deterministic.
func summarizerByName(name string) (core.Summarizer, error) {
	det := summarize.Deterministic{}
	switch name {
	case "", "deterministic":
		return det, nil
	case "claude":
		return summarize.Claude(summarize.ExecRunner, det), nil
	case "codex":
		return summarize.Codex(summarize.ExecRunner, det), nil
	default:
		return nil, fmt.Errorf("unknown summarizer %q (want deterministic|claude|codex)", name)
	}
}

// openStore opens the resolved database and brings the schema up to date. acm
// self-migrates on open because it is a local single-user tool; there is no
// separate migration deploy step to gate.
func (a *app) openStore(ctx context.Context) (*store.DB, error) {
	db, err := store.Open(ctx, a.cfg.DBPath)
	if err != nil {
		return nil, err
	}
	if err := db.MigrateUp(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// newLogger builds the single structured logger for the process, writing to
// stderr so command stdout stays reserved for machine-readable command output.
func newLogger(cfg config.Config) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	var h slog.Handler
	if cfg.LogJSON {
		h = slog.NewJSONHandler(os.Stderr, opts)
	} else {
		h = slog.NewTextHandler(os.Stderr, opts)
	}
	return slog.New(h)
}
