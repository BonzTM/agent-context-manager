# AGENTS.md - acm

Rules for agents and reviewers in this repository. The [Go handbook](https://github.com/BonzTM/coding-handbook/blob/main/golang/AGENTS.md) governs everything that this file does not mention.

## Purpose

`acm` keeps a complete local record of coding-agent conversations and gives the agent a compact, recoverable view of it. Shape: CLI, one static binary, one SQLite database per project.

## Live Data

A database under a real `.acm/` directory holds verbatim conversations and can hold secrets.

- Never read, print, copy or commit a value from a live database, an offload file or a host transcript. Counts, schema and key names are allowed.
- Never run a development build against a live database. Use `--db <temporary directory>/acm.db`, and unset `CLAUDE_PROJECT_DIR`.
- Never run `acm init --global` against a real home directory. Set `HOME` to a temporary directory first.
- Do not call a real model CLI in a test. Put a stub on `PATH`.
- Fixtures are synthetic. A fake secret must be obviously fake.

## Invariants

- **Lossless:** a permitted message is stored before any compaction, and each summary points to its sources.
- **Private:** redaction runs before persistence. Database files are owner-only.
- **Local:** no daemon, no listener, no network call.
- **Hooks:** a hook never blocks or breaks the host. A capture error does not become a host error.
- **Migrations:** additive and forward-only. An applied migration never changes.
- **Hosts:** Claude Code, Codex, OpenCode and Antigravity are all supported. State the effect of a change on each. If a host cannot support it, document that and degrade safely.

## Package Map

The linter enforces this map, and `make boundary-check` proves it. See [ADR 0005](docs/adr/0005-enforce-import-boundaries.md).

| Package | Owns | May import from the project |
|---|---|---|
| `cmd/acm` | process start, signals, exit code | `cli` |
| `internal/cli` | commands, wiring, `doctor` | everything except `testutil` and `recalleval` |
| `internal/core` | domain types, the service and its interfaces | nothing |
| `internal/store` | SQL, migrations, backup | `core` |
| `internal/engine` | compaction and window assembly | `core`, `explore` |
| `internal/explore` | digests of large content | nothing |
| `internal/summarize` | deterministic and CLI summarizers | `core`, `tokens` |
| `internal/privacy` | policy and redaction | `core` |
| `internal/agents` | hook payloads, transcripts, recall output | `core` |
| `internal/opencode` | the context plan for OpenCode | `core`, `engine` |
| `internal/install` | host configuration files, the embedded OpenCode plugin | `agents`, `core` |
| `internal/llmmap` | resumable batch processing | nothing |
| `internal/agentmap` | read-only host agents for `acm map` | `summarize` |
| `internal/recalleval` | the recall evaluation; its tests replay hook events through a built `acm` | nothing |
| `internal/config`, `internal/tokens`, `internal/buildinfo` | settings, estimates, version | nothing |
| `internal/testutil` | test helpers; only tests import it | nothing |

Only `internal/store` imports `database/sql`, the SQLite driver and goose. No package imports `net` or `net/http`. Tests are exempt.

A new package needs a row here, a rule in `.golangci.yml` and a `boundaryprobe/probe.go`. Add it to the probe of each package that must not import it.

## Change Routing

| Change | Code | Also update |
|---|---|---|
| hook event or payload field | `internal/agents/capture.go` | `docs/integrations.md`, a test for each host |
| transcript reconciliation, backfill | `internal/agents/transcript.go`, `internal/cli/backfill.go` | `docs/session-lifecycle.md` |
| recall | `internal/agents/recall.go`, `internal/agents/automatic_recall.go` | `make recall-eval`, `docs/recall-evaluation.md`, the recall corpus |
| recovery after a host compaction | `internal/agents/recovery*.go`, `internal/cli/recovery.go`, `internal/store/recovery*.go` | `docs/integrations.md`, a test for each host and both event orders |
| OpenCode plugin | `internal/install/assets/opencode-acm.ts`, `internal/opencode/` | the replay events in `internal/install/testdata/` |
| host installation | `internal/agents/registration.go` (the list of hooks), `internal/install/`, `internal/agents/init.go` | `internal/cli/doctor_hooks.go`, `docs/integrations.md` |
| compaction, summaries | `internal/engine/`, `internal/summarize/` | `docs/architecture.md` |
| table, query, migration | `internal/store/` | a new file in `internal/store/migrations/`, `internal/store/rehome_schema.go`, `CHANGELOG.md` |
| redaction, exclusion, retention | `internal/privacy/`, `internal/cli/prune.go` | `docs/security-and-privacy.md`, negative tests |
| flag, variable, default | `internal/config/`, `internal/cli/root.go` | `docs/configuration.md`, `.env.example` |
| dependency or tool | `go.mod` or `tools/go.mod` | [ADR 0004](docs/adr/0004-separate-tools-module.md) |
| JSON decoding | the package that reads it | [ADR 0006](docs/adr/0006-tolerant-host-json.md) |
| CI, release | `.github/workflows/` | the release section of `CONTRIBUTING.md` |

## Host Facts

[docs/integrations.md](docs/integrations.md) records what each host sends and accepts. Verify a payload fact against the official documentation or the installed source of the host, and cite it there. Do not infer one from a test fixture.

## Commands

| When | Command |
|---|---|
| while you work | `go test ./internal/<package>/` |
| to format | `make fmt` |
| before each commit | `make verify` |
| for a change of behavior | `make verify-runtime`, then the [verify skill](.agents/skills/verify/SKILL.md) for the change itself |
| for code with a platform difference | `make cross-build` |

`make verify` is the gate. Report each command with its result. Never remove a check, skip a test or add a `//nolint` to pass it.

A green gate proves the code, not the program. For a change of behavior, also show the built binary doing it, and list what you did not verify.

## Handbook Pages For Every Change

- Before you plan or change behavior, read `platform/process/change-spec.md` and `platform/process/agent-verification.md` of the [coding handbook](https://github.com/BonzTM/coding-handbook) from its `main` branch. A local checkout can be on another branch, so read the published text: `git -C ~/git/coding-handbook fetch -q origin && git -C ~/git/coding-handbook show origin/main:platform/process/change-spec.md`. Without a checkout, use `https://raw.githubusercontent.com/BonzTM/coding-handbook/main/<path>`.
- Each page ends with a reading key. CI rejects a pull request without the keys, the handbook commit and a complete proof section.
- A risky change gets an independent review with the skill `.agents/skills/review-change/SKILL.md`.
