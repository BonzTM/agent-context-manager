package agents

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// maxRolloutHeader bounds the first rollout line, which embeds instructions.
const maxRolloutHeader = 1 << 20

// RolloutOrigin is where a Codex session started, from its session_meta record.
// RepositoryURL is raw and can hold credentials, so it must not be printed.
type RolloutOrigin struct {
	Dir           string
	RepositoryURL string
}

// ReadRolloutOrigin reads only the first record of the rollout recorded at
// path. The error wraps os.ErrNotExist when no copy of the rollout exists.
func ReadRolloutOrigin(path string) (RolloutOrigin, error) {
	file, err := openTranscript(core.AgentCodex, path)
	if err != nil {
		return RolloutOrigin{}, fmt.Errorf("agents: open rollout: %w", err)
	}
	defer func() { _ = file.Close() }()
	line, err := bufio.NewReader(io.LimitReader(file, maxRolloutHeader)).ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return RolloutOrigin{}, fmt.Errorf("agents: read rollout header: %w", err)
	}
	var record struct {
		Type    string `json:"type"`
		Payload struct {
			Cwd string `json:"cwd"`
			Git struct {
				RepositoryURL string `json:"repository_url"`
			} `json:"git"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &record) != nil || record.Type != "session_meta" {
		return RolloutOrigin{}, errors.New("agents: rollout does not start with session_meta")
	}
	return RolloutOrigin{Dir: record.Payload.Cwd, RepositoryURL: record.Payload.Git.RepositoryURL}, nil
}
