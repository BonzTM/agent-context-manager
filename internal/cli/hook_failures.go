package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

const (
	hookFailuresName     = "hook-failures.jsonl"
	maxHookFailuresBytes = 64 << 10
	hookFailuresReported = 7 * 24 * time.Hour
)

// hookFailure names the step of a hook that failed.
type hookFailure struct {
	stage string
	err   error
}

func (f hookFailure) Error() string { return f.stage + ": " + f.err.Error() }
func (f hookFailure) Unwrap() error { return f.err }

// hookFailureRecord holds no error text, because that can quote a payload.
type hookFailureRecord struct {
	At    time.Time  `json:"at"`
	Agent core.Agent `json:"agent"`
	Event string     `json:"event"`
	Stage string     `json:"stage"`
	// Panic and Location are set when the step panicked: the type of the value and
	// the place in the code.
	Panic    string `json:"panic,omitempty"`
	Location string `json:"location,omitempty"`
}

func (a *app) hookFailuresPath() string {
	return filepath.Join(filepath.Dir(a.cfg.DBPath), hookFailuresName)
}

// recordHookFailure notes a failure beside the database, which can itself be the
// thing that failed. It never creates the state directory and never fails itself.
func (a *app) recordHookFailure(agent core.Agent, event string, err error) {
	a.logger.Error("hook failed; the host continues", "agent", agent, "event", event, "error", err)
	wErr := guard(func() error {
		return appendHookFailure(a.hookFailuresPath(), newHookFailureRecord(a.clock.Now(), agent, event, err))
	})
	if wErr != nil {
		a.logger.Warn("hook failure was not recorded", "error", wErr)
	}
}

func newHookFailureRecord(at time.Time, agent core.Agent, event string, err error) hookFailureRecord {
	record := hookFailureRecord{At: at.UTC(), Agent: agent, Event: event, Stage: "unknown"}
	if failure, ok := errors.AsType[hookFailure](err); ok {
		record.Stage = failure.stage
	}
	if failure, ok := errors.AsType[panicError](err); ok {
		record.Panic, record.Location = failure.kind, failure.location
	}
	return record
}

// recordFailedRedaction notes messages that were stored without their text, so that
// acm doctor reports them.
func (a *app) recordFailedRedaction(agent core.Agent, event string, count int) {
	if count > 0 {
		a.recordHookFailure(agent, event, hookFailure{stage: "redaction", err: fmt.Errorf("%d message(s) were stored without their text", count)})
	}
}

func appendHookFailure(path string, record hookFailureRecord) error {
	line, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode hook failure: %w", err)
	}
	mode := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if info, sErr := os.Stat(path); sErr == nil && info.Size() > maxHookFailuresBytes {
		mode |= os.O_TRUNC
	}
	file, err := os.OpenFile(path, mode, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return nil // no state directory, so nothing is captured here
	}
	if err != nil {
		return fmt.Errorf("open hook failures: %w", err)
	}
	_, err = file.Write(append(line, '\n'))
	return errors.Join(err, file.Close())
}

// hookFailureWarning summarizes the recent failures for doctor, or returns "".
func (a *app) hookFailureWarning() string {
	file, err := os.Open(a.hookFailuresPath())
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		return fmt.Sprintf("cannot read the record of failed hooks: %v", err)
	}
	defer func() { _ = file.Close() }()
	var latest hookFailureRecord
	count, since := 0, a.clock.Now().Add(-hookFailuresReported)
	for lines := bufio.NewScanner(file); lines.Scan(); {
		var record hookFailureRecord
		if json.Unmarshal(lines.Bytes(), &record) != nil || record.At.Before(since) {
			continue
		}
		count, latest = count+1, record
	}
	if count == 0 {
		return ""
	}
	place := ""
	if latest.Panic != "" {
		place = fmt.Sprintf(", with a panic (%s) at %s", latest.Panic, latest.Location)
	}
	return fmt.Sprintf("%d hook(s) failed in the last 7 days without a message to the host; the latest was %s %s at %s, in step %q%s. The hook wrote the cause to stderr; Claude Code keeps it with --debug.",
		count, latest.Agent, latest.Event, latest.At.Format(time.RFC3339), latest.Stage, place)
}
