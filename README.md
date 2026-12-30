# agent-context-manager (`acm`)

**Lossless long-context management for AI coding agents.** A single local binary
that gives Claude Code, Codex, OpenCode, and Antigravity durable, recoverable
context that survives compaction.

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
![Go 1.27.5+](https://img.shields.io/badge/Go-1.27.5%2B-00ADD8.svg)

> [!NOTE]
> Not to be confused with the unrelated project once named *agent-context-manager*
> that was renamed [agent-workflow-manager](https://github.com/bonztm/agent-workflow-manager).
> This is a different tool with a different purpose.

---

## Overview

As an agent conversation grows, the model's context window fills and older turns
are summarized away or dropped. Detail is lost, and the agent compensates by
re-reading files and repeating work.

`acm` solves this by maintaining a **lossless record** of every retained
conversation in a small per-project SQLite database. As context grows, older
spans are compacted into a hierarchy of summaries, but retained originals are
never destroyed and remain recoverable on demand. The approach follows the
[Lossless Context Management](https://papers.voltropy.com/LCM) model: deterministic,
engine-owned context management with a guarantee of lossless retrievability.

It is **zero-infrastructure**: no service to run, no database to provision, no
network server. Just a binary, your agent's hooks, and a `.acm/` directory in
each project.

## Key capabilities

- **Lossless capture after redaction.** Every permitted message is stored: prompts,
  tool calls and assistant text, in the order in which they happened. Secrets are
  redacted first. Repeated and parallel events do not create duplicates.
- **One database for each project.** All linked worktrees of a git repository share
  the database of the main checkout.
- **Summary DAG.** Older context is folded into summaries under a token budget. The
  newest messages stay raw. The hooks do this while you work.
- **Faithful summaries.** The default summarizer is offline. It selects verbatim
  statements and keeps user rules and open questions first. `acm compact` can use the
  model of Claude Code or Codex instead, and can upgrade existing summaries.
- **Recovery after a host compaction.** Claude Code, Codex and OpenCode receive one
  short verbatim block about the work in progress. Antigravity has no such event.
- **On-demand recovery.** `acm expand`, `acm grep` and `acm describe` return the
  original text through the shell tool of the agent.
- **Automatic recall.** A prompt can receive at most 3 earlier statements that the
  agent does not have. Often it receives none. [Recall evaluation](docs/recall-evaluation.md) has the measured results.
- **Large-file offload.** Oversized content moves to disk. A typed digest (JSON, CSV,
  SQL, code) takes its place in the context.
- **Batch processing outside the context.** `acm map` processes a large JSONL file
  with bounded, resumable workers.
- **Maintenance.** `acm scrub` removes stored secrets, `acm rehome` moves
  conversations to their own project, `acm storage upgrade` reduces the file, and
  `acm prune` deletes old history after a backup.

## How it works

```mermaid
flowchart TB
    agent(["<b>You use your agent</b>"])
    capture["<b>1. Capture</b><br/>Redact secrets,<br/>store messages"]

    subgraph db["One local database per project"]
        direction LR
        messages[("<b>Messages</b><br/>full original text")]
        summaries[("<b>Summaries</b><br/>short overview")]
        messages -->|"2. Compact"| summaries
        summaries -.->|"link back"| messages
    end

    auto["<b>3. Recall</b><br/>Automatic,<br/>through hooks"]
    demand["<b>4. Recover</b><br/>On demand:<br/>acm expand"]
    result(["<b>Your agent gets<br/>details back</b>"])

    agent --> capture --> db
    db --> auto --> result
    db --> demand --> result

    classDef host fill:#dbeafe,stroke:#2563eb,color:#172554
    classDef step fill:#ede9fe,stroke:#7c3aed,color:#2e1065
    classDef store fill:#dcfce7,stroke:#16a34a,color:#052e16
    class agent,result host
    class capture,auto,demand step
    class messages,summaries store
    style db fill:transparent,stroke:#16a34a,stroke-dasharray:5 5
```

1. **Capture:** Hooks send each message to `acm`. It redacts secrets, then stores the
   original text.
2. **Compact:** `acm` folds older messages into short summaries. Each summary links back
   to its originals, which stay in the database.
3. **Recall:** Hooks add relevant earlier statements to a prompt when the agent does not
   have them.
4. **Recover:** The agent runs `acm grep`, `acm describe` or `acm expand` in its shell to
   read the original text.

The binary is the single source of truth. Agents integrate through hooks
(capture and recall injection) and recover detail through their existing shell
tool. See [docs/architecture.md](docs/architecture.md) for the full design.

## Installation

Requires Go 1.27.5 or newer. An older Go downloads it on first use. Prebuilt archives
for Linux, macOS and Windows are on the
[releases page](https://github.com/bonztm/agent-context-manager/releases); see
[Verify a release](SECURITY.md#verify-a-release).

```sh
go install github.com/bonztm/agent-context-manager/cmd/acm@latest
```

Or build from source (produces a static, dependency-free binary):

```sh
git clone https://github.com/bonztm/agent-context-manager
cd agent-context-manager
CGO_ENABLED=0 go build -o acm ./cmd/acm
```

## Upgrade

WARNING: Do not install a new version over existing databases without a plan. acm 1.4
and earlier cannot use a database after its storage upgrade. Follow
[Upgrade from acm 1.4 or earlier](docs/upgrading.md).

## Quick start

Install acm once into an agent's global configuration and it covers every
project. A hook selects the database from the directory of the session, and creates a
`.acm/` directory on first use:

```sh
acm init claude-code --global --dry-run  # preview the exact changes
acm init claude-code --global            # install for every project
```

The install is safe and idempotent: it merges acm's hooks and drill-down
instructions into your existing config without overwriting other settings, and
re-running changes nothing. Repeat for `codex`, `opencode`, and `antigravity` as
needed. Restart the agent afterwards. For Codex it writes `~/.codex/hooks.json` and
`notify`. Codex skips the hooks until you trust them: start `codex` and enter
`/hooks`. For OpenCode it writes a self-contained plugin into the auto-load directory,
without an npm step. For Antigravity it adds an `"acm"` block to
`~/.gemini/config/hooks.json` and updates `~/.gemini/AGENTS.md`.

Prefer per-project, committable setup instead? Omit `--global` to generate
snippets under `.acm/init/<agent>/` for you to merge:

```sh
cd your-project
acm init claude-code      # writes snippets + instructions, never edits your config
```

Either way, `acm` then runs automatically as you work. You can also drive it
directly:

```sh
acm stats                 # what's stored
acm grep "auth refactor"  # search the full history
acm compact               # compact conversations under the token budget
acm window <conversation> # inspect the assembled active context
acm expand <summary-id>   # recover a summary's verbatim sources
```

## Integrations

| Agent | Capture | Automatic recall | Recovery after compaction | Drill-down | Active window |
|-------|---------|:----------------:|:-------------------------:|:----------:|---------------|
| Claude Code | hooks and transcript | ✅ | ✅ | shell tool | the host controls it |
| Codex | hooks, `notify` and rollout | ✅ | ✅ | shell tool | the host controls it |
| OpenCode 2.x | plugin | ✅ | ✅ | shell tool | acm replaces old messages |
| Antigravity | hooks and transcript | ✅ | ✗ no host event | shell tool | the host controls it |

Setup for each agent is in [docs/integrations.md](docs/integrations.md). How acm's
surface compares to the other LCM implementations (volt, lossless-claw, lcm,
hermes-lcm, opencode-lcm) is in [docs/comparison.md](docs/comparison.md).

## Commands

| Command | Purpose |
|---------|---------|
| `acm init <agent>` | Generate integration assets for an agent |
| `acm hook` | Handle an agent hook event (capture + recall injection) |
| `acm ingest` | Ingest captured messages (JSON on stdin) |
| `acm opencode-context` | Build the context plan for the OpenCode plugin |
| `acm backfill` | Preview or store missing assistant text from Claude Code, Codex and Antigravity transcripts |
| `acm grep <query>` | Search the lossless message history and summary DAG |
| `acm describe <id>` | Show a message, summary, or offloaded file |
| `acm compact` | Compact conversations into the summary DAG; `--upgrade` regenerates existing summaries |
| `acm prune` | Preview/apply backup-first retention pruning |
| `acm pin` | Exempt a conversation from retention |
| `acm carry-over` | Seed a session from prior deepest summaries |
| `acm expand <id>` | Expand a summary to its verbatim sources |
| `acm expand-query <id> <query>` | Expand a summary, filtered to matching messages; `--synthesize` answers with the agent model |
| `acm window <id>` | Show a conversation's assembled active context |
| `acm map` | Stream JSONL through bounded single-response or read-only agentic workers |
| `acm stats` | Report aggregate store counts |
| `acm scrub` | Find and remove secrets that are already stored |
| `acm rehome` | Move conversations into the database of their own project |
| `acm storage upgrade` | Store message text once; `--reclaim` returns the space to the disk |
| `acm doctor` | Check the database, permissions, integrations, failed hooks and capture gaps |
| `acm backup` | Write a consistent snapshot copy of the database |
| `acm version` | Print version information |

## Configuration

`acm` stores per-project state under `<project>/.acm/` (created with a
self-excluding `.gitignore`). It selects the database in this order:

1. `--db`
2. `$ACM_DB`
3. `.acm/acm.db` of the project that contains the start directory. The start
   directory is the one in the hook payload, else `$CLAUDE_PROJECT_DIR`, else the
   working directory.

In a git repository, the project is the main checkout, also from a linked worktree.
Outside git, it is the nearest parent below `$HOME` that has a `.acm/`, else the start
directory. See [docs/configuration.md](docs/configuration.md#database-path-resolution).

The prompt hook, the compaction budget and the summarizer have flags.

## Data and privacy

All state is local to each project's `.acm/` directory. `acm` opens no network
connections and runs no daemon. Optional LLM summarization invokes your already
authenticated agent CLI; the deterministic default makes no external calls at all.
The database, backups, and offloaded payloads are created with owner-only
permissions (`0600`); opening an older database repairs a more permissive mode.
Secret redaction is enabled by default before persistence. Project exclusions
and reviewed false-positive exceptions live in `.acm-policy.toml`. Secrets that an
earlier version stored stay until you run `acm scrub`. See the
[security and privacy contract](docs/security-and-privacy.md) for supported
rules, residual risks, and the database-encryption decision.

## Development

```sh
make verify    # the full gate; CI runs the same command
make help      # list all targets
```

See [CONTRIBUTING.md](CONTRIBUTING.md) for conventions and project layout.

## License

[MIT](LICENSE)
