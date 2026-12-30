package agents

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// transcriptEntry is what one transcript line contributes. Both fields are nil
// for lines that carry nothing to capture.
type transcriptEntry struct {
	message *core.IngestMessage
	hint    *core.OriginHint
}

// transcriptParser turns host transcript lines into messages. TurnID is carried
// from line to line, so it is saved with the cursor.
type transcriptParser struct {
	agent   core.Agent
	agentID string
	TurnID  string `json:"turn_id,omitempty"`
}

func newTranscriptParser(agent core.Agent, agentID, state string) *transcriptParser {
	parser := &transcriptParser{agent: agent, agentID: agentID}
	if state != "" && json.Unmarshal([]byte(state), parser) != nil {
		parser.TurnID = ""
	}
	return parser
}

func (p *transcriptParser) state() string {
	encoded, err := json.Marshal(p)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func (p *transcriptParser) parse(raw []byte) (transcriptEntry, error) {
	switch p.agent {
	case core.AgentClaude:
		return p.parseClaude(raw)
	case core.AgentCodex:
		return p.parseCodex(raw)
	case core.AgentAntigravity:
		return p.parseAntigravity(raw)
	default:
		return transcriptEntry{}, nil
	}
}

// messageContent is a host message body: plain text, or a list of typed parts.
type messageContent struct {
	text       string
	toolResult bool
}

func (c *messageContent) UnmarshalJSON(raw []byte) error {
	if len(raw) == 0 || raw[0] != '[' {
		if raw[0] != '"' {
			return nil // null or an unknown shape carries no text
		}
		return json.Unmarshal(raw, &c.text)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return err
	}
	texts := make([]string, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case "tool_result":
			c.toolResult = true
		case "text", "output_text", "input_text":
			if part.Text != "" {
				texts = append(texts, part.Text)
			}
		}
	}
	c.text = strings.Join(texts, "\n")
	return nil
}

type claudeLine struct {
	Type         string          `json:"type"`
	UUID         string          `json:"uuid"`
	Timestamp    string          `json:"timestamp"`
	PromptID     string          `json:"promptId"`
	PromptSource string          `json:"promptSource"`
	TurnOrigin   string          `json:"turnOrigin"`
	Origin       json.RawMessage `json:"origin"`
	IsSidechain  bool            `json:"isSidechain"`
	AgentID      string          `json:"agentId"`
	Message      struct {
		Role    string         `json:"role"`
		Content messageContent `json:"content"`
	} `json:"message"`
}

func (p *transcriptParser) parseClaude(raw []byte) (transcriptEntry, error) {
	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return transcriptEntry{}, err
	}
	if envelope.Type != "user" && envelope.Type != "assistant" {
		return transcriptEntry{}, nil
	}
	var line claudeLine
	if err := json.Unmarshal(raw, &line); err != nil {
		return transcriptEntry{}, err
	}
	if line.Type == "user" {
		return p.claudePrompt(line), nil
	}
	if line.Message.Role != "assistant" {
		return transcriptEntry{}, nil
	}
	message := p.assistantMessage(line.Message.Content.text, line.UUID, line.Timestamp, raw)
	if message != nil {
		message.FinalSlotID = claudeFinalID(p.TurnID)
		if line.IsSidechain {
			message.AgentID = firstNonEmpty(line.AgentID, "sidechain")
		}
	}
	return transcriptEntry{message: message}, nil
}

// claudePrompt tracks the current prompt ID and reports the prompt's origin.
func (p *transcriptParser) claudePrompt(line claudeLine) transcriptEntry {
	if line.PromptID == "" || line.IsSidechain {
		return transcriptEntry{}
	}
	p.TurnID = line.PromptID
	if line.Message.Content.toolResult || line.Message.Content.text == "" {
		return transcriptEntry{}
	}
	var origin struct {
		Kind string `json:"kind"`
	}
	if len(line.Origin) > 0 && json.Unmarshal(line.Origin, &origin) != nil {
		origin.Kind = ""
	}
	return originHint(line.PromptID, line.Message.Content.text, claudeOrigin(origin.Kind, line.TurnOrigin, line.PromptSource), parseHostTime(line.Timestamp))
}

type codexLine struct {
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Payload   struct {
		Type        string         `json:"type"`
		Role        string         `json:"role"`
		ID          string         `json:"id"`
		TurnID      string         `json:"turn_id"`
		Content     messageContent `json:"content"`
		Attribution struct {
			Trigger string `json:"turn_trigger"`
		} `json:"turn_attribution"`
		Metadata struct {
			TurnID string `json:"turn_id"`
		} `json:"internal_chat_message_metadata_passthrough"`
	} `json:"payload"`
}

func (p *transcriptParser) parseCodex(raw []byte) (transcriptEntry, error) {
	var envelope struct {
		Type    string `json:"type"`
		Payload struct {
			Type string `json:"type"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return transcriptEntry{}, err
	}
	started := envelope.Type == "event_msg" && envelope.Payload.Type == "task_started"
	if !started && (envelope.Type != "response_item" || envelope.Payload.Type != "message") {
		return transcriptEntry{}, nil
	}
	var line codexLine
	if err := json.Unmarshal(raw, &line); err != nil {
		return transcriptEntry{}, err
	}
	if started {
		p.TurnID = line.Payload.TurnID
		return originHint(p.TurnID, "", codexOrigin(line.Payload.Attribution.Trigger), time.Time{}), nil
	}
	if line.Payload.Role != "assistant" {
		return transcriptEntry{}, nil
	}
	p.TurnID = firstNonEmpty(line.Payload.Metadata.TurnID, p.TurnID)
	message := p.assistantMessage(line.Payload.Content.text, line.Payload.ID, line.Timestamp, raw)
	if message != nil {
		message.FinalSlotID = p.TurnID
	}
	return transcriptEntry{message: message}, nil
}

type antigravityLine struct {
	StepIndex *int   `json:"step_index"`
	Type      string `json:"type"`
	Source    string `json:"source"`
	Status    string `json:"status"`
	CreatedAt string `json:"created_at"`
	Content   string `json:"content"`
}

func (p *transcriptParser) parseAntigravity(raw []byte) (transcriptEntry, error) {
	var line antigravityLine
	if err := json.Unmarshal(raw, &line); err != nil {
		return transcriptEntry{}, err
	}
	// A step that is still running is written again when it is done.
	if line.Type != "PLANNER_RESPONSE" || line.Status == "RUNNING" {
		return transcriptEntry{}, nil
	}
	externalID := ""
	if line.StepIndex != nil {
		externalID = fmt.Sprintf("antigravity:step:%d", *line.StepIndex)
	}
	message := p.assistantMessage(strings.TrimSpace(line.Content), externalID, line.CreatedAt, raw)
	if message != nil && !message.EventAt.IsZero() && message.EventAt.Nanosecond() == 0 {
		// Antigravity truncates step times to the second. The end of that second
		// keeps text after the prompt that caused it.
		message.EventAt = message.EventAt.Add(time.Second - time.Millisecond)
	}
	return transcriptEntry{message: message}, nil
}

// assistantMessage builds an assistant message, or nil when there is no text.
func (p *transcriptParser) assistantMessage(text, externalID, timestamp string, raw []byte) *core.IngestMessage {
	if text == "" {
		return nil
	}
	if externalID == "" {
		externalID = fmt.Sprintf("transcript-%x", sha256.Sum256(raw))
	}
	return &core.IngestMessage{
		Role: core.RoleAssistant, Content: text, ExternalID: externalID,
		TurnID: p.TurnID, AgentID: p.agentID, EventAt: parseHostTime(timestamp),
	}
}

func originHint(turnID, content string, origin core.Origin, at time.Time) transcriptEntry {
	if turnID == "" || origin == core.OriginUnknown {
		return transcriptEntry{}
	}
	return transcriptEntry{hint: &core.OriginHint{TurnID: turnID, Content: content, Origin: origin, EventAt: at}}
}

// parseHostTime returns the zero time for an absent or unreadable timestamp, so
// the message falls back to its capture time.
func parseHostTime(value string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return at.UTC()
}

// antigravityPrompt is the text and origin of a USER_INPUT step.
type antigravityPrompt struct {
	text   string
	origin core.Origin
}

// latestAntigravityPrompt returns the last USER_INPUT step of an Antigravity
// transcript with host wrapper tags stripped.
func latestAntigravityPrompt(path string) (antigravityPrompt, error) {
	var latest antigravityPrompt
	f, err := openTranscript(core.AgentAntigravity, path)
	if err != nil {
		return latest, fmt.Errorf("agents: open transcript: %w", err)
	}
	defer func() { _ = f.Close() }()

	lines := bufio.NewReaderSize(f, 64*1024)
	for {
		raw, rErr := readTranscriptLine(lines)
		if rErr != nil {
			return latest, fmt.Errorf("agents: read transcript: %w", rErr)
		}
		if raw.size == 0 {
			return latest, nil
		}
		var line antigravityLine
		if json.Unmarshal(raw.text, &line) != nil || line.Type != "USER_INPUT" {
			continue
		}
		if text := unwrapAntigravityUserRequest(line.Content); text != "" {
			latest = antigravityPrompt{text: text, origin: antigravityOrigin(line.Source)}
		}
	}
}

func unwrapAntigravityUserRequest(raw string) string {
	const (
		openTag  = "<USER_REQUEST>"
		closeTag = "</USER_REQUEST>"
	)
	if _, rest, found := strings.Cut(raw, openTag); found {
		if body, _, closed := strings.Cut(rest, closeTag); closed {
			return strings.TrimSpace(body)
		}
	}
	cleaned := stripXMLTagBlock(raw, "<ADDITIONAL_METADATA>", "</ADDITIONAL_METADATA>")
	cleaned = stripXMLTagBlock(cleaned, "<USER_SETTINGS_CHANGE>", "</USER_SETTINGS_CHANGE>")
	return strings.TrimSpace(cleaned)
}

func stripXMLTagBlock(text, openTag, closeTag string) string {
	const maxBlocks = 16
	for range maxBlocks {
		before, rest, found := strings.Cut(text, openTag)
		if !found {
			break
		}
		_, after, closed := strings.Cut(rest, closeTag)
		if !closed {
			break
		}
		text = before + after
	}
	return text
}
