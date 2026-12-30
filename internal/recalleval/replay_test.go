package recalleval_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bonztm/agent-context-manager/internal/recalleval"
)

const commandTimeout = 30 * time.Second

// binary runs one acm build on one temporary database.
type binary struct {
	path string
	dir  string
	mu   *sync.Mutex
	// latency holds the wall time of each process, by host and event.
	latency map[string][]time.Duration
}

// run executes acm like a host does: a new process for each event. A non-zero
// exit and a warning are both errors, because each can hide a lost result.
func (acm binary) run(label, stdin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, acm.path, append([]string{"--db", filepath.Join(acm.dir, "acm.db")}, args...)...)
	cmd.Dir = acm.dir
	// A clean environment keeps a real project and its database out of reach.
	cmd.Env = []string{"HOME=" + acm.dir, "PATH=" + filepath.Join(acm.dir, "no-tools"), "ACM_LOG_LEVEL=warn", "SYSTEMROOT=" + os.Getenv("SYSTEMROOT")}
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	started := time.Now()
	err := cmd.Run()
	elapsed := time.Since(started)
	if err != nil || stderr.Len() > 0 {
		return "", fmt.Errorf("acm %s: %w: %s", label, errors.Join(err, errStderr(stderr.Len())), stderr.String())
	}
	acm.mu.Lock()
	defer acm.mu.Unlock()
	acm.latency[label] = append(acm.latency[label], elapsed)
	return stdout.String(), nil
}

func errStderr(length int) error {
	if length == 0 {
		return nil
	}
	return errors.New("unexpected output on stderr")
}

// adapter translates the steps of a scenario into the events of one host.
type adapter interface {
	// start opens or resumes a session.
	start(session, source string) (string, error)
	// prompt returns the text that acm injects for a user prompt.
	prompt(turn turn) (recalleval.Delivery, error)
	tool(turn turn, call recalleval.Tool, id string) (string, error)
	assistant(turn turn, text, id string) error
	// stop ends the turn. last is its final assistant message.
	stop(turn turn, last string) error
	// compact fires the compaction events and returns what the model receives
	// before its next request.
	compact(turn turn, compaction recalleval.Compaction) (recalleval.Delivery, error)
}

type turn struct {
	session string
	number  int
	prompt  string
}

func (t turn) id() string { return fmt.Sprintf("%s-turn-%03d", t.session, t.number) }

// sessionState is one host session. A resume continues it.
type sessionState struct {
	window recalleval.Window
	epoch  int
	turn   turn
	last   string // final assistant text of the open turn
	open   bool
}

type replayer struct {
	host     adapter
	trace    recalleval.Trace
	sessions map[string]*sessionState
	epochs   int
}

func replay(scenario recalleval.Scenario, acm binary) (recalleval.Trace, error) {
	r := &replayer{trace: recalleval.Trace{Scenario: scenario}, sessions: make(map[string]*sessionState)}
	host, err := newAdapter(scenario.Host, acm, r)
	if err != nil {
		return recalleval.Trace{}, err
	}
	r.host = host
	for _, session := range scenario.Sessions {
		if err := r.session(session); err != nil {
			return recalleval.Trace{}, fmt.Errorf("session %s: %w", session.ID, err)
		}
	}
	return r.trace, nil
}

func (r *replayer) session(session recalleval.Session) error {
	state := r.sessions[session.ID]
	if (state != nil) != (session.Start == "resume") {
		return fmt.Errorf("start %q does not fit the history of the session", session.Start)
	}
	if state == nil {
		state = &sessionState{window: recalleval.Window{Host: r.trace.Scenario.Host}, turn: turn{session: session.ID}}
		r.newEpoch(state)
		r.sessions[session.ID] = state
	}
	text, err := r.host.start(session.ID, session.Start)
	if err != nil {
		return err
	}
	r.other(state, text)
	for i, step := range session.Steps {
		if err := r.step(state, step); err != nil {
			return fmt.Errorf("step %d: %w", i, err)
		}
	}
	return r.endTurn(state)
}

func (r *replayer) step(state *sessionState, step recalleval.Step) error {
	id := fmt.Sprintf("call-%s-%04d", state.turn.session, len(r.trace.Messages))
	switch {
	case step.User != "":
		return r.prompt(state, step)
	case step.Tool != nil:
		text, err := r.host.tool(state.turn, *step.Tool, id)
		if err != nil {
			return err
		}
		content, err := toolText(r.trace.Scenario.Host, *step.Tool)
		if err != nil {
			return err
		}
		r.message(state, "tool", content)
		r.other(state, text)
		return nil
	case step.Assistant != "":
		state.last = step.Assistant
		r.message(state, "assistant", step.Assistant)
		return r.host.assistant(state.turn, step.Assistant, id)
	default:
		return r.compact(state, *step.Compact)
	}
}

func (r *replayer) prompt(state *sessionState, step recalleval.Step) error {
	if err := r.endTurn(state); err != nil {
		return err
	}
	state.turn.number++
	state.turn.prompt, state.open = step.User, true
	r.message(state, "user", step.User)
	delivery, err := r.host.prompt(state.turn)
	if err != nil {
		return err
	}
	moment := r.moment(state, recalleval.MomentPrompt, delivery)
	moment.Probe = step.Probe
	r.trace.Moments = append(r.trace.Moments, moment)
	return nil
}

func (r *replayer) compact(state *sessionState, compaction recalleval.Compaction) error {
	state.window.Compact(r.trace.Messages, compaction.Keep)
	r.newEpoch(state)
	delivery, err := r.host.compact(state.turn, compaction)
	if err != nil {
		return err
	}
	moment := r.moment(state, recalleval.MomentRecovery, delivery)
	moment.HostSummary, moment.Evidence = compaction.Summary, compaction.Evidence
	r.trace.Moments = append(r.trace.Moments, moment)
	return nil
}

func (r *replayer) endTurn(state *sessionState) error {
	if !state.open {
		return nil
	}
	err := r.host.stop(state.turn, state.last)
	state.open, state.last = false, ""
	return err
}

func (r *replayer) message(state *sessionState, role, text string) {
	state.window.Live = append(state.window.Live, len(r.trace.Messages))
	r.trace.Messages = append(r.trace.Messages, recalleval.Message{Session: state.turn.session, Role: role, Text: text})
}

func (r *replayer) moment(state *sessionState, kind recalleval.MomentKind, delivery recalleval.Delivery) recalleval.Moment {
	if r.trace.Scenario.Host == recalleval.HostOpenCode {
		r.newEpoch(state)
	}
	return recalleval.Moment{
		Kind: kind, Known: len(r.trace.Messages), Live: slices.Clone(state.window.Live), Epoch: state.epoch, Delivery: delivery,
	}
}

// other records text from an event that is neither a prompt nor a compaction.
func (r *replayer) other(state *sessionState, text string) {
	if text != "" {
		r.trace.Moments = append(r.trace.Moments, r.moment(state, recalleval.MomentOther, recalleval.Delivery{Recall: text}))
	}
}

func (r *replayer) newEpoch(state *sessionState) {
	r.epochs++
	state.epoch = r.epochs
}

// toolResponse is the value that a host reports for the result of a tool call.
func toolResponse(host recalleval.Host, call recalleval.Tool) any {
	if host == recalleval.HostClaude {
		return payload{"stdout": call.Output, "stderr": "", "interrupted": false, "isImage": false}
	}
	return call.Output
}

// toolText is the form in which acm stores a tool call (internal/agents and the
// OpenCode plugin). On Antigravity acm receives no output, but the model does.
func toolText(host recalleval.Host, call recalleval.Tool) (string, error) {
	input, err := json.Marshal(call.Input)
	if err != nil {
		return "", fmt.Errorf("encode tool input: %w", err)
	}
	output := []byte(call.Output)
	if host == recalleval.HostClaude || host == recalleval.HostCodex {
		if output, err = json.Marshal(toolResponse(host, call)); err != nil {
			return "", fmt.Errorf("encode tool output: %w", err)
		}
	}
	return fmt.Sprintf("[tool %s]\ninput: %s\noutput: %s", call.Name, input, output), nil
}
