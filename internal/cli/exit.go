package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"

	"github.com/spf13/cobra"

	"github.com/bonztm/agent-context-manager/internal/config"
	"github.com/bonztm/agent-context-manager/internal/core"
)

// Exit codes of acm.
const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2 // never for acm hook, see exitCode
)

const hookName = "hook"

// usageError marks a wrong argument or flag value. Cobra's own checks need no
// mark, see app.accepted.
type usageError struct{ err error }

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

func usagef(format string, args ...any) error {
	return usageError{fmt.Errorf(format, args...)}
}

// Execute runs acm with args and returns the process exit code. It logs a failure
// exactly once, through the configured logger, so --log-json and --log-level
// apply to it too.
func Execute(ctx context.Context, args []string) int {
	a := newApp(core.SystemClock{})
	return a.execute(ctx, newRootCmdWith(a), args)
}

func (a *app) execute(ctx context.Context, root *cobra.Command, args []string) (code int) {
	// Go ends a process that panics with status 2. That would mean wrong usage
	// here, and a hook would block its host.
	defer func() {
		if cause := recover(); cause != nil {
			a.errorLogger(root).Error("acm failed", "error", fmt.Sprintf("acm: panic: %v", cause), "stack", string(debug.Stack()))
			code = exitFailure
		}
	}()
	root.SetArgs(args)
	cmd, err := root.ExecuteContextC(ctx)
	if err == nil {
		return exitOK
	}
	a.errorLogger(root).Error("acm failed", "error", fmt.Errorf("acm: %w", err))
	return a.exitCode(err, isHook(cmd, args))
}

// exitCode maps a failure to the exit status. With status 2, a hook
// blocks the prompt or keeps the agent from stopping in Claude Code and Codex, so
// acm hook uses 1 also for wrong usage.
func (a *app) exitCode(err error, hook bool) int {
	if _, marked := errors.AsType[usageError](err); hook || (a.accepted && !marked) {
		return exitFailure
	}
	return exitUsage
}

// isHook reports whether the caller wanted acm hook. When a wrong global flag
// precedes the name, cobra stops at the root command.
func isHook(cmd *cobra.Command, args []string) bool {
	if cmd.HasParent() {
		return cmd.Name() == hookName
	}
	return slices.Contains(args, hookName)
}

// errorLogger returns the configured logger, or a default one when the failure
// came before the configuration.
func (a *app) errorLogger(root *cobra.Command) *slog.Logger {
	if a.logger != nil {
		return a.logger
	}
	return newLogger(root.ErrOrStderr(), config.Config{LogLevel: slog.LevelInfo})
}
