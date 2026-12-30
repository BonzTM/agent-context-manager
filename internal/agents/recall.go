package agents

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// RecallKind identifies the drill-down contract for one automatic recall hit.
type RecallKind string

const (
	// RecallMessage points to one verbatim message.
	RecallMessage RecallKind = "message"
	// RecallSummary points to one expandable summary DAG node.
	RecallSummary RecallKind = "summary"
)

// RecallHit is a message or a summary that automatic recall considers.
type RecallHit struct {
	Kind           RecallKind
	ID             string
	ConversationID string
	Role           core.Role
	Content        string
	Automated      bool // a prompt that no person wrote
	Seq            int64
	LatestSeq      int64 // newest message that a summary covers
	At             time.Time
	// Present marks an item that the model already has. It takes part in the
	// ranking, because a good match in the context makes recall unnecessary.
	Present bool

	passage passage
	score   float64
}

const (
	// MaxRecallItems is the hard bound of injected results.
	MaxRecallItems = 3
	// MaxRecallFlag is the largest accepted --recall value. Hooks installed by
	// acm 1.4 and before may pass more than MaxRecallItems.
	MaxRecallFlag = 10
	// maxRecallRunes bounds the complete block, wrapper included.
	maxRecallRunes = 1_500

	recallOpen  = "<acm-recall>"
	recallClose = "</acm-recall>"
	recallIntro = "Earlier statements from this project's history, oldest first. They may be outdated; a later one replaces an earlier one.\n" +
		"Run the command in brackets for the full text."
)

// FitRecall returns the hits, given in ranking order, that fit into one block.
func FitRecall(hits []RecallHit) []RecallHit {
	free := maxRecallRunes - utf8.RuneCountInString(recallOpen+"\n"+recallIntro+"\n"+recallClose)
	for i, hit := range hits {
		free -= utf8.RuneCountInString(recallLine(hit)) + 1
		if free < 0 || i == MaxRecallItems {
			return hits[:i]
		}
	}
	return hits
}

// RecallBlock formats the hits that fit for injection, oldest first.
func RecallBlock(hits []RecallHit) string {
	hits = slices.Clone(FitRecall(hits))
	if len(hits) == 0 {
		return ""
	}
	slices.SortStableFunc(hits, RecallHit.compareAge)
	lines := []string{recallOpen, recallIntro}
	for _, hit := range hits {
		lines = append(lines, recallLine(hit))
	}
	return strings.Join(append(lines, recallClose), "\n")
}

func recallLine(hit RecallHit) string {
	command, speaker := "acm describe ", string(hit.Role)
	if hit.Automated {
		speaker = string(core.OriginAutomation)
	}
	if hit.Kind == RecallSummary {
		command, speaker = "acm expand ", "summary"
	}
	text := strings.ReplaceAll(hit.passage.text, recallClose, "</ acm-recall>")
	return fmt.Sprintf("- [%s%s; %s, %s] %s", command, hit.ID, speaker, hit.At.Format(time.DateOnly), text)
}

// compareAge orders by time, and by position within one conversation.
func (hit RecallHit) compareAge(other RecallHit) int {
	if hit.ConversationID == other.ConversationID && hit.Seq != other.Seq {
		return int(max(min(hit.Seq-other.Seq, 1), -1))
	}
	return hit.At.Compare(other.At)
}

func messageRecallHits(hits []core.SearchHit) []RecallHit {
	out := make([]RecallHit, 0, len(hits))
	for _, hit := range hits {
		if hit.Message.Role == core.RoleUser && isCheckpoint(hit.Message.Content) {
			continue // acm 1.4 stored OpenCode's own summary as a prompt
		}
		out = append(out, RecallHit{
			Kind: RecallMessage, ID: hit.Message.ID, ConversationID: hit.Message.ConversationID,
			Role: hit.Message.Role, Content: hit.Message.Content, Seq: hit.Message.Seq, At: hit.Message.OccurredAt(),
			Automated: hit.Message.Role == core.RoleUser && isAutomation(hit.Message.Origin, hit.Message.Content),
		})
	}
	return out
}

func summaryRecallHits(hits []core.SummaryHit) []RecallHit {
	out := make([]RecallHit, 0, len(hits))
	for _, hit := range hits {
		out = append(out, RecallHit{
			Kind: RecallSummary, ID: hit.Summary.ID, ConversationID: hit.Summary.ConversationID,
			Content: hit.Summary.Content, Seq: hit.Summary.LatestSeq, LatestSeq: hit.Summary.LatestSeq, At: hit.Summary.CreatedAt,
		})
	}
	return out
}

// hookOutput mirrors the JSON shape Claude Code and Codex accept for injecting
// supplemental context from a hook (rendered as a system reminder / developer
// message respectively).
type hookOutput struct {
	HookSpecificOutput hookSpecificOutput `json:"hookSpecificOutput"`
}

type hookSpecificOutput struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext"`
}

type antigravityPreInvocationOutput struct {
	InjectSteps []antigravityInjectStep `json:"injectSteps"`
}

type antigravityInjectStep struct {
	SystemMessage antigravitySystemMessage `json:"systemMessage"`
}

type antigravitySystemMessage struct {
	SystemMessage string `json:"systemMessage"`
}

// AdditionalContextJSON renders the hook output that injects context for the
// given event. It is valid for both Claude Code and Codex.
func AdditionalContextJSON(event, context string) ([]byte, error) {
	out, err := json.Marshal(hookOutput{
		HookSpecificOutput: hookSpecificOutput{HookEventName: event, AdditionalContext: context},
	})
	if err != nil {
		return nil, fmt.Errorf("agents: marshal hook output: %w", err)
	}
	return out, nil
}

// AdditionalContextJSONForAgent renders the host-specific JSON payload that
// injects recalled context from a hook. Antigravity parses hook stdout strictly
// with protojson and expects injectSteps[].systemMessage.systemMessage.
func AdditionalContextJSONForAgent(agent core.Agent, event, context string) ([]byte, error) {
	if agent != core.AgentAntigravity {
		return AdditionalContextJSON(event, context)
	}
	out, err := json.Marshal(antigravityPreInvocationOutput{
		InjectSteps: []antigravityInjectStep{{
			SystemMessage: antigravitySystemMessage{SystemMessage: context},
		}},
	})
	if err != nil {
		return nil, fmt.Errorf("agents: marshal antigravity hook output: %w", err)
	}
	return out, nil
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit]) + "..."
}
