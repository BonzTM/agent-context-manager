package cli

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// maxStdinBytes bounds one payload of acm ingest and acm hook. It is far above a
// real turn, and keeps a runaway producer from exhausting the memory.
const maxStdinBytes = 64 << 20

// ingestPayload is the JSON acm ingest reads from stdin. It is the generic
// ingestion entrypoint the agent hook adapters pipe captured messages into.
type ingestPayload struct {
	Agent     string                 `json:"agent"`
	SessionID string                 `json:"session_id"`
	Title     string                 `json:"title"`
	Messages  []ingestMessagePayload `json:"messages"`
	Unknown   unknownMembers         `json:",embed"`
}

type ingestMessagePayload struct {
	Role       string         `json:"role"`
	Content    string         `json:"content"`
	ToolName   string         `json:"tool_name"`
	ExternalID string         `json:"external_id"`
	Raw        string         `json:"raw"`
	Origin     string         `json:"origin"`
	AgentID    string         `json:"agent_id"`
	TurnID     string         `json:"turn_id"`
	EventAt    string         `json:"event_at"`
	Unknown    unknownMembers `json:",embed"`
}

// unknownMembers collects the members that no field of a payload takes.
type unknownMembers map[string]jsontext.Value

// decodeIngestPayload rejects duplicate members, because they make a payload
// ambiguous. It accepts damaged text: a tool can cut its output inside a
// character, and that must not cost the message. Unknown members stay in the
// payload for the caller to report.
func decodeIngestPayload(raw []byte) (ingestPayload, error) {
	var p ingestPayload
	if err := jsonv2.Unmarshal(raw, &p, jsontext.AllowInvalidUTF8(true)); err != nil {
		return ingestPayload{}, fmt.Errorf("parse ingest payload: %w", err)
	}
	return p, nil
}

// unknownNames lists the distinct unknown members in a stable order.
func (p ingestPayload) unknownNames() []string {
	names := make(map[string]bool)
	for name := range p.Unknown {
		names[truncateLine(name, maxReportedName)] = true
	}
	for _, m := range p.Messages {
		for name := range m.Unknown {
			names["messages[]."+truncateLine(name, maxReportedName)] = true
		}
	}
	sorted := slices.Sorted(maps.Keys(names))
	return sorted[:min(len(sorted), maxReportedNames)]
}

const (
	maxReportedNames = 10
	maxReportedName  = 40
)

func readBounded(in io.Reader, limit int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(in, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read stdin: %w", err)
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("read stdin: the input exceeds %d bytes", limit)
	}
	return raw, nil
}

// request converts the payload to an ingestion request.
func (p ingestPayload) request() (core.IngestRequest, error) {
	req := core.IngestRequest{
		Agent:     core.Agent(p.Agent),
		SessionID: p.SessionID,
		Title:     p.Title,
		Messages:  make([]core.IngestMessage, 0, len(p.Messages)),
	}
	for i, m := range p.Messages {
		var eventAt time.Time
		if m.EventAt != "" {
			var err error
			if eventAt, err = time.Parse(time.RFC3339Nano, m.EventAt); err != nil {
				return core.IngestRequest{}, fmt.Errorf("parse ingest payload: message %d event_at: %w", i, err)
			}
		}
		req.Messages = append(req.Messages, core.IngestMessage{
			Role:       core.Role(m.Role),
			Content:    m.Content,
			ToolName:   m.ToolName,
			ExternalID: m.ExternalID,
			Raw:        m.Raw,
			Origin:     core.Origin(m.Origin),
			AgentID:    m.AgentID,
			TurnID:     m.TurnID,
			EventAt:    eventAt,
		})
	}
	return req, nil
}

func newIngestCmd(a *app) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:     "ingest",
		GroupID: groupCapture,
		Short:   "Ingest captured messages (JSON on stdin) into the lossless store",
		Long: "Reads a JSON ingestion payload from stdin, applies the project privacy\n" +
			"policy, and stores retained messages while computing token counts and skipping\n" +
			"duplicates. This is the generic capture\n" +
			"entrypoint the per-agent hook adapters and the OpenCode plugin pipe turns into.\n\n" +
			"Payload shape:\n" +
			"  {\n" +
			"    \"agent\": \"claude-code|codex|opencode|antigravity\",\n" +
			"    \"session_id\": \"<session>\",\n" +
			"    \"title\": \"<optional>\",\n" +
			"    \"messages\": [\n" +
			"      {\"role\": \"user|assistant|tool\", \"content\": \"...\",\n" +
			"       \"tool_name\": \"<optional>\", \"external_id\": \"<optional>\",\n" +
			"       \"origin\": \"human|automation|unknown\", \"agent_id\": \"<optional>\",\n" +
			"       \"turn_id\": \"<optional>\", \"event_at\": \"<optional RFC 3339 time>\"}\n" +
			"    ]\n" +
			"  }\n\n" +
			"event_at orders a message among the stored ones; without it the message is\n" +
			"stored last.\n\n" +
			"A duplicate member is an error. An unknown member is ignored with a warning on\n" +
			"stderr, because an OpenCode plugin can be newer or older than this binary.\n" +
			"The payload can have at most 64 MiB.",
		Example: `  echo '{"agent":"codex","session_id":"s1","messages":[{"role":"user","content":"hi"}]}' | acm ingest
  acm ingest --json < payload.json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runIngest(cmd, a, asJSON) },
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the result as JSON")
	return cmd
}

func runIngest(cmd *cobra.Command, a *app, asJSON bool) error {
	raw, err := readBounded(cmd.InOrStdin(), maxStdinBytes)
	if err != nil {
		return err
	}
	payload, err := decodeIngestPayload(raw)
	if err != nil {
		return err
	}
	if names := payload.unknownNames(); len(names) > 0 {
		a.logger.Warn("ingest: ignored members that this version of acm does not know", "members", names)
	}
	req, err := payload.request()
	if err != nil {
		return err
	}

	ctx := cmd.Context()
	svc, db, err := a.newService(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	res, err := svc.Ingest(ctx, req)
	if err != nil {
		return err
	}

	a.recordFailedRedaction(req.Agent, "ingest", res.Failed)
	out := cmd.OutOrStdout()
	if asJSON {
		return json.NewEncoder(out).Encode(res)
	}
	fmt.Fprintf(out, "conversation %s: appended %d, deduped %d, excluded %d, redacted %d, tokens %d\n",
		res.ConversationID, res.Appended, res.Deduped, res.Excluded, res.Redacted, res.Tokens)
	return nil
}
