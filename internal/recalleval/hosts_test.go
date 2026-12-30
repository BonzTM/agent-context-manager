package recalleval_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bonztm/agent-context-manager/internal/recalleval"
)

// workspace is the project directory in every payload. It does not exist. The
// explicit --db keeps the database in the temporary directory.
const workspace = "/work/synthetic-project"

type payload map[string]any

func newAdapter(host recalleval.Host, acm binary, r *replayer) (adapter, error) {
	switch host {
	case recalleval.HostClaude:
		return &claude{hookHost{acm: acm, agent: "claude-code"}}, nil
	case recalleval.HostCodex:
		return &codex{hookHost{acm: acm, agent: "codex"}}, nil
	case recalleval.HostAntigravity:
		return &antigravity{acm: acm, agent: "antigravity"}, nil
	case recalleval.HostOpenCode:
		return &openCode{acm: acm, replayer: r, ids: make(map[int]string), archived: make(map[string]bool)}, nil
	default:
		return nil, fmt.Errorf("unknown host %q", host)
	}
}

// hookHost runs acm hook and keeps the transcript that the Stop event reads.
type hookHost struct {
	acm   binary
	agent string
}

func (host hookHost) hook(event string, fields payload, args ...string) (string, error) {
	content, err := json.Marshal(fields)
	if err != nil {
		return "", fmt.Errorf("encode %s: %w", event, err)
	}
	arguments := []string{"hook", "--agent", host.agent, "--event", event}
	label := host.agent + " " + event
	if len(args) > 0 {
		return host.acm.run(label, "", append(arguments, string(content))...)
	}
	return host.acm.run(label, string(content), arguments...)
}

func (host hookHost) transcript(session string) string {
	return filepath.Join(host.acm.dir, "sessions", session, "transcript.jsonl")
}

func (host hookHost) appendTranscript(session string, lines ...payload) (err error) {
	path := host.transcript(session)
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	encoder := json.NewEncoder(file)
	for _, line := range lines {
		if err := encoder.Encode(line); err != nil {
			return err
		}
	}
	return nil
}

// contextFrom reads the text that Claude Code and Codex add to the context. Both
// also accept plain text on UserPromptSubmit and SessionStart.
func contextFrom(host recalleval.Host, stdout string, plain bool) (string, error) {
	stdout = strings.TrimSpace(stdout)
	if stdout == "" {
		return "", nil
	}
	if !strings.HasPrefix(stdout, "{") {
		if !plain {
			return "", nil
		}
		return recalleval.Visible(host, stdout), nil
	}
	var output struct {
		HookSpecificOutput struct {
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(stdout), &output); err != nil {
		return "", fmt.Errorf("decode hook output: %w", err)
	}
	return recalleval.Visible(host, output.HookSpecificOutput.AdditionalContext), nil
}

// claude sends the payloads of https://code.claude.com/docs/en/hooks.md.
type claude struct{ hookHost }

func (host *claude) fields(session string, more payload) payload {
	fields := payload{"session_id": session, "transcript_path": host.transcript(session), "cwd": workspace, "permission_mode": "default"}
	maps.Copy(fields, more)
	return fields
}

func (host *claude) event(session, event string, plain bool, more payload) (string, error) {
	fields := host.fields(session, more)
	fields["hook_event_name"] = event
	stdout, err := host.hook(event, fields)
	if err != nil {
		return "", err
	}
	return contextFrom(recalleval.HostClaude, stdout, plain)
}

func (host *claude) start(session, source string) (string, error) {
	return host.event(session, "SessionStart", true, payload{"source": source})
}

func (host *claude) prompt(t turn) (recalleval.Delivery, error) {
	line := payload{"type": "user", "uuid": t.id() + "-user", "message": payload{"role": "user", "content": t.prompt}}
	if err := host.appendTranscript(t.session, line); err != nil {
		return recalleval.Delivery{}, err
	}
	text, err := host.event(t.session, "UserPromptSubmit", true, payload{"prompt_id": t.id(), "prompt": t.prompt})
	return recalleval.Delivery{Recall: text}, err
}

func (host *claude) tool(t turn, call recalleval.Tool, id string) (string, error) {
	return host.event(t.session, "PostToolUse", false, payload{
		"prompt_id": t.id(), "tool_name": call.Name, "tool_use_id": id, "tool_input": call.Input,
		"tool_response": toolResponse(recalleval.HostClaude, call),
	})
}

func (host *claude) assistant(t turn, text, id string) error {
	return host.appendTranscript(t.session, payload{
		"type": "assistant", "uuid": id,
		"message": payload{"role": "assistant", "content": []payload{{"type": "text", "text": text}}},
	})
}

func (host *claude) stop(t turn, last string) error {
	_, err := host.event(t.session, "Stop", false, payload{"prompt_id": t.id(), "stop_hook_active": false, "last_assistant_message": last})
	return err
}

// compact runs the events in the order of the scenario. Text on stdout of
// PreCompact goes to the summarizer of the host, so it is no delivery.
func (host *claude) compact(t turn, compaction recalleval.Compaction) (recalleval.Delivery, error) {
	if _, err := host.event(t.session, "PreCompact", false, payload{"trigger": compaction.Trigger, "custom_instructions": nil}); err != nil {
		return recalleval.Delivery{}, err
	}
	return compactInOrder(compaction.StartFirst,
		func() error {
			_, err := host.event(t.session, "PostCompact", false, payload{"trigger": compaction.Trigger, "compact_summary": compaction.Summary})
			return err
		},
		func() (string, error) { return host.start(t.session, "compact") },
	)
}

func compactInOrder(startFirst bool, post func() error, start func() (string, error)) (recalleval.Delivery, error) {
	if !startFirst {
		if err := post(); err != nil {
			return recalleval.Delivery{}, err
		}
	}
	text, err := start()
	if err == nil && startFirst {
		err = post()
	}
	return recalleval.Delivery{Recall: text}, err
}

// codex sends the payloads of https://learn.chatgpt.com/docs/hooks and the
// notification that acm registers as notify.
type codex struct{ hookHost }

func (host *codex) event(session, event string, plain bool, more payload) (string, error) {
	fields := payload{"session_id": session, "transcript_path": host.transcript(session), "cwd": workspace, "hook_event_name": event, "model": "synthetic-model"}
	maps.Copy(fields, more)
	stdout, err := host.hook(event, fields)
	if err != nil {
		return "", err
	}
	return contextFrom(recalleval.HostCodex, stdout, plain)
}

func (host *codex) start(session, source string) (string, error) {
	return host.event(session, "SessionStart", true, payload{"source": source})
}

func (host *codex) prompt(t turn) (recalleval.Delivery, error) {
	line := payload{"type": "event_msg", "payload": payload{"type": "task_started", "turn_id": t.id()}}
	if err := host.appendTranscript(t.session, line); err != nil {
		return recalleval.Delivery{}, err
	}
	text, err := host.event(t.session, "UserPromptSubmit", true, payload{"turn_id": t.id(), "prompt": t.prompt})
	return recalleval.Delivery{Recall: text}, err
}

func (host *codex) tool(t turn, call recalleval.Tool, id string) (string, error) {
	return host.event(t.session, "PostToolUse", false, payload{
		"turn_id": t.id(), "tool_name": call.Name, "tool_use_id": id, "tool_input": call.Input, "tool_response": toolResponse(recalleval.HostCodex, call),
	})
}

func (host *codex) assistant(t turn, text, id string) error {
	return host.appendTranscript(t.session, payload{"type": "response_item", "payload": payload{
		"type": "message", "role": "assistant", "id": id, "content": []payload{{"type": "output_text", "text": text}},
	}})
}

func (host *codex) stop(t turn, last string) error {
	line := payload{"type": "event_msg", "payload": payload{"type": "task_complete", "turn_id": t.id()}}
	if err := host.appendTranscript(t.session, line); err != nil {
		return err
	}
	if _, err := host.event(t.session, "Stop", false, payload{"turn_id": t.id(), "stop_hook_active": false, "last_assistant_message": last}); err != nil {
		return err
	}
	_, err := host.hook("agent-turn-complete", payload{
		"type": "agent-turn-complete", "thread-id": t.session, "turn-id": t.id(), "cwd": workspace,
		"input-messages": []string{t.prompt}, "last-assistant-message": last,
	}, "positional")
	return err
}

func (host *codex) compact(t turn, compaction recalleval.Compaction) (recalleval.Delivery, error) {
	fields := payload{"turn_id": t.id(), "trigger": compaction.Trigger}
	if _, err := host.event(t.session, "PreCompact", false, fields); err != nil {
		return recalleval.Delivery{}, err
	}
	return compactInOrder(compaction.StartFirst,
		func() error { _, err := host.event(t.session, "PostCompact", false, fields); return err },
		func() (string, error) { return host.start(t.session, "compact") },
	)
}

// antigravity sends PreInvocation before each model call. The host documents no
// session source and no compaction event, and its PostToolUse has no output.
type antigravity struct {
	hookHost
	steps int
}

func (host *antigravity) fields(session string, more payload) payload {
	fields := payload{"conversationId": session, "workspacePaths": []string{workspace}, "transcriptPath": host.transcript(session)}
	maps.Copy(fields, more)
	return fields
}

func (host *antigravity) start(string, string) (string, error) { return "", nil }

func (host *antigravity) invoke(t turn, number int) (string, error) {
	stdout, err := host.hook("PreInvocation", host.fields(t.session, payload{"invocationNum": number, "initialNumSteps": host.steps}))
	if err != nil {
		return "", err
	}
	var output struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal([]byte(stdout), &output); err != nil {
		return "", fmt.Errorf("decode PreInvocation output: %w", err)
	}
	texts := make([]string, 0, len(output.InjectSteps))
	for _, step := range output.InjectSteps {
		texts = append(texts, step.SystemMessage.SystemMessage)
	}
	return strings.Join(texts, "\n"), nil
}

func (host *antigravity) prompt(t turn) (recalleval.Delivery, error) {
	host.steps++
	line := payload{"step_index": host.steps, "type": "USER_INPUT", "content": "<USER_REQUEST>\n" + t.prompt + "\n</USER_REQUEST>"}
	if err := host.appendTranscript(t.session, line); err != nil {
		return recalleval.Delivery{}, err
	}
	text, err := host.invoke(t, 0)
	return recalleval.Delivery{Recall: text}, err
}

func (host *antigravity) tool(t turn, call recalleval.Tool, id string) (string, error) {
	host.steps++
	if _, err := host.hook("PostToolUse", host.fields(t.session, payload{
		"stepIdx": host.steps, "toolCall": payload{"id": id, "name": call.Name, "args": call.Input},
	})); err != nil {
		return "", err
	}
	return host.invoke(t, 1)
}

func (host *antigravity) assistant(t turn, text, _ string) error {
	host.steps++
	return host.appendTranscript(t.session, payload{"step_index": host.steps, "type": "PLANNER_RESPONSE", "content": text})
}

func (host *antigravity) stop(t turn, _ string) error {
	_, err := host.hook("Stop", host.fields(t.session, nil))
	return err
}

func (host *antigravity) compact(turn, recalleval.Compaction) (recalleval.Delivery, error) {
	return recalleval.Delivery{}, errors.New("antigravity has no compaction event")
}

// openCode does what internal/install/assets/opencode-acm.ts does: it ingests
// each message and asks for a context plan before a model request.
type openCode struct {
	acm      binary
	replayer *replayer
	ids      map[int]string // message index to external ID
	// archived says that the current window has placeholders. The plugin then
	// sends the archive summary with each request.
	archived map[string]bool
}

func (host *openCode) start(string, string) (string, error) { return "", nil }

func (host *openCode) ingest(session, role, content, id, tool string) error {
	message := payload{"role": role, "content": content, "external_id": id}
	if tool != "" {
		message["tool_name"] = tool
	}
	body, err := json.Marshal(payload{"agent": "opencode", "session_id": session, "messages": []payload{message}})
	if err != nil {
		return fmt.Errorf("encode ingest: %w", err)
	}
	_, err = host.acm.run("opencode ingest", string(body), "ingest")
	return err
}

func (host *openCode) prompt(t turn) (recalleval.Delivery, error) {
	host.remember(len(host.replayer.trace.Messages)-1, t.id())
	if err := host.ingest(t.session, "user", t.prompt, t.id(), ""); err != nil {
		return recalleval.Delivery{}, err
	}
	return host.plan(t)
}

func (host *openCode) remember(index int, id string) { host.ids[index] = id }

func (host *openCode) tool(t turn, call recalleval.Tool, id string) (string, error) {
	content, err := toolText(recalleval.HostOpenCode, call)
	if err != nil {
		return "", err
	}
	host.remember(len(host.replayer.trace.Messages), id)
	return "", host.ingest(t.session, "tool", content, id, call.Name)
}

func (host *openCode) assistant(t turn, text, id string) error {
	host.remember(len(host.replayer.trace.Messages)-1, id)
	return host.ingest(t.session, "assistant", text, id, "")
}

func (host *openCode) stop(turn, string) error { return nil }

// compact asks for the plan of the next request. The plugin gives the resume note
// to the summarizer of the host, so the model does not see it.
func (host *openCode) compact(t turn, _ recalleval.Compaction) (recalleval.Delivery, error) {
	host.archived[t.session] = false
	return host.plan(t)
}

// plan applies a context plan like applyPlan of the plugin and removes the
// archived messages from the live window.
func (host *openCode) plan(t turn) (recalleval.Delivery, error) {
	body, err := json.Marshal(payload{"session_id": t.session, "prompt": t.prompt})
	if err != nil {
		return recalleval.Delivery{}, fmt.Errorf("encode plan request: %w", err)
	}
	stdout, err := host.acm.run("opencode opencode-context", string(body), "opencode-context")
	if err != nil {
		return recalleval.Delivery{}, err
	}
	var plan struct {
		Version            int      `json:"version"`
		FreshTailMessages  int      `json:"fresh_tail_messages"`
		FreshMessageIDs    []string `json:"fresh_message_ids"`
		ArchivePlaceholder string   `json:"archive_placeholder"`
		SummaryText        string   `json:"summary_text"`
		RecallText         string   `json:"recall_text"`
	}
	if err := json.Unmarshal([]byte(stdout), &plan); err != nil {
		return recalleval.Delivery{}, fmt.Errorf("decode plan: %w", err)
	}
	if plan.Version != 1 {
		return recalleval.Delivery{}, fmt.Errorf("plan version %d: update this adapter together with the plugin", plan.Version)
	}
	delivery := recalleval.Delivery{Recall: plan.RecallText}
	window := &host.replayer.sessions[t.session].window
	messages := host.replayer.trace.Messages
	anchor := len(window.Live) - 1
	for anchor > 0 && messages[window.Live[anchor]].Role != "user" {
		anchor--
	}
	recent := min(anchor, len(window.Live)-plan.FreshTailMessages)
	kept := make([]int, 0, len(window.Live))
	for at, index := range window.Live {
		if plan.ArchivePlaceholder != "" && at < recent && !slices.Contains(plan.FreshMessageIDs, host.ids[index]) {
			continue
		}
		kept = append(kept, index)
	}
	host.archived[t.session] = host.archived[t.session] || len(kept) < len(window.Live)
	if host.archived[t.session] {
		delivery.Window = plan.SummaryText
	}
	window.Live = kept
	return delivery, nil
}
