//go:build boundaryprobe

// Package boundaryprobe breaks the import rule of its parent on purpose. The
// build tag keeps it out of every build. `make boundary-check` expects one
// finding for each import.
package boundaryprobe

import (
	_ "database/sql"
	_ "database/sql/driver"
	_ "net"
	_ "net/http"
	_ "net/rpc"
	_ "net/smtp"

	_ "github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"

	_ "github.com/bonztm/agent-context-manager/internal/agentmap"
	_ "github.com/bonztm/agent-context-manager/internal/agents"
	_ "github.com/bonztm/agent-context-manager/internal/buildinfo"
	_ "github.com/bonztm/agent-context-manager/internal/config"
	_ "github.com/bonztm/agent-context-manager/internal/core"
	_ "github.com/bonztm/agent-context-manager/internal/engine"
	_ "github.com/bonztm/agent-context-manager/internal/explore"
	_ "github.com/bonztm/agent-context-manager/internal/install"
	_ "github.com/bonztm/agent-context-manager/internal/llmmap"
	_ "github.com/bonztm/agent-context-manager/internal/opencode"
	_ "github.com/bonztm/agent-context-manager/internal/privacy"
	_ "github.com/bonztm/agent-context-manager/internal/recalleval"
	_ "github.com/bonztm/agent-context-manager/internal/store"
	_ "github.com/bonztm/agent-context-manager/internal/summarize"
	_ "github.com/bonztm/agent-context-manager/internal/testutil"
	_ "github.com/bonztm/agent-context-manager/internal/tokens"
)
