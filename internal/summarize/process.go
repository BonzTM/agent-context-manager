package summarize

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Runner executes a command with stdin and returns its stdout. It is a seam so
// CLISummarizer can be tested without invoking a real agent CLI.
type Runner func(ctx context.Context, argv []string, stdin string) (string, error)

const (
	// DefaultModelCallTimeout bounds every headless agent invocation. Compaction
	// and map have their own finite retry/iteration limits above this boundary.
	DefaultModelCallTimeout = 120 * time.Second
	// MaxModelOutputBytes bounds the stdout of one headless invocation. More is an
	// error, never a silent cut: a truncated answer can read like a complete one.
	MaxModelOutputBytes = 8 << 20
	maxModelStderrBytes = 64 << 10
)

// ErrModelOutputTooLarge reports a headless call that exceeded MaxModelOutputBytes.
var ErrModelOutputTooLarge = errors.New("summarize: model output exceeds the size limit")

// ExecRunner runs argv as a subprocess (no shell) in a private empty directory,
// feeding stdin and capturing a bounded stdout. The directory keeps the nested
// agent from picking up instructions or hooks of the current project.
func ExecRunner(ctx context.Context, argv []string, stdin string) (string, error) {
	dir, err := os.MkdirTemp("", "acm-model-")
	if err != nil {
		return "", fmt.Errorf("summarize: create model directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	return execRunner(ctx, argv, stdin, execLimits{dir: dir, timeout: DefaultModelCallTimeout, maxOutput: MaxModelOutputBytes})
}

type execLimits struct {
	dir       string
	timeout   time.Duration
	maxOutput int
}

func execRunner(ctx context.Context, argv []string, stdin string, limits execLimits) (string, error) {
	if len(argv) == 0 {
		return "", errors.New("summarize: empty command")
	}
	if limits.timeout <= 0 || limits.maxOutput <= 0 {
		return "", errors.New("summarize: model timeout and output limit must be positive")
	}
	callCtx, cancel := context.WithTimeout(ctx, limits.timeout)
	defer cancel()

	//nolint:gosec // G204: argv is a fixed agent-CLI template; prompts are stdin data and no shell is involved.
	cmd := exec.CommandContext(callCtx, argv[0], argv[1:]...)
	configureCommand(cmd)
	cmd.Dir = limits.dir
	cmd.WaitDelay = time.Second
	cmd.Stdin = strings.NewReader(stdin)
	stdout := &cappedBuffer{limit: limits.maxOutput, stop: cancel}
	stderr := &boundedBuffer{limit: maxModelStderrBytes}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	switch {
	case stdout.exceeded:
		return "", fmt.Errorf("%w: %s wrote more than %d bytes", ErrModelOutputTooLarge, argv[0], limits.maxOutput)
	case err != nil && callCtx.Err() != nil:
		return "", fmt.Errorf("summarize: exec %s: %w", argv[0], callCtx.Err())
	case err != nil:
		return "", fmt.Errorf("summarize: exec %s: %w: %s", argv[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.buffer.String(), nil
}

// cappedBuffer stops the process as soon as it writes more than limit bytes.
type cappedBuffer struct {
	buffer   bytes.Buffer
	limit    int
	stop     context.CancelFunc
	exceeded bool
}

func (capped *cappedBuffer) Write(content []byte) (int, error) {
	if capped.buffer.Len()+len(content) > capped.limit {
		capped.exceeded = true
		capped.stop()
		return 0, ErrModelOutputTooLarge
	}
	return capped.buffer.Write(content)
}
