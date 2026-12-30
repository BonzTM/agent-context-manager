# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [1.5.1] - 2026-12-30

See [docs/release-notes/RELEASE_NOTES_1.5.1.md](docs/release-notes/RELEASE_NOTES_1.5.1.md) for the release notes.

### Fixed

- `acm backfill` puts recovered text in its place in conversations that an earlier
  backfill had extended. That version appended answers after the whole conversation,
  and 1.5.0 then placed all recovered text behind them.
- `acm backfill` recognizes an answer that an earlier backfill stored under an ID that
  the transcripts do not contain, and does not store it a second time.

### Security

- Summaries and descriptions of offloaded files are redacted after they are built. A
  summary can join a name and a value that stand apart in a message. Run
  `acm scrub --apply` after `acm compact --upgrade` if you ran that with 1.5.0.

## [1.5.0] - 2026-12-29

Secret redaction inside escaped JSON, one database per repository, recovery after a
host compaction, quieter automatic recall, and single-copy storage.

See [docs/release-notes/RELEASE_NOTES_1.5.0.md](docs/release-notes/RELEASE_NOTES_1.5.0.md) for the release notes.

Existing installations: follow [Upgrade from acm 1.4 or earlier](docs/upgrading.md).

### Breaking

- **Storage.** After `acm storage upgrade` has switched a database, acm 1.4 and
  earlier cannot capture into it or search it. The end-of-turn hooks of Claude Code,
  Codex and Antigravity advance this upgrade too, so a small database can switch
  without the command. Update every installed copy of acm first.
- **Prune.** `acm prune --apply` deletes unpinned conversations that were inactive
  for `--older-than`, also when a summary was never expanded. Recent use, such as
  `acm expand`, keeps a conversation. `--require-expanded` keeps also every
  conversation with a never-expanded summary, as in 1.4.
- **Database location.** All linked worktrees of a git repository use the database
  of the main checkout. `acm` no longer looks above a repository, and outside git it
  does not use `~/.acm/` for a directory below `$HOME`. A hook uses the directory in
  its payload before `CLAUDE_PROJECT_DIR`. Run `acm rehome` to move conversations
  that earlier versions stored elsewhere.
- **Hook exit status.** `acm hook` exits 0 when it cannot read a payload or reach the
  database. A script that relied on a failure status must read `acm doctor`.
- **Policy files.** `.acm-policy.toml` files of the session directory and of every
  parent up to `$HOME` now apply together. The most restrictive combination wins.

### Added

- `acm scrub` finds and removes secrets that are already stored. It is a dry run
  without `--apply` and prints counts, never values. It covers messages, summaries,
  titles, search indexes and offloaded files, and erases the old bytes from the
  database and its write-ahead log. You can repeat an interrupted run. It refuses to
  run after a recent capture unless you pass `--allow-active`, and fails when other
  processes keep storing messages. It never changes a file that acm did not write.
- `acm rehome` moves conversations into the database of their own project. It repairs
  databases that pooled several projects or were stranded in worktrees, infers the
  project of a deleted directory, and accepts `--map` for the rest. It is a dry run
  without `--apply`, and verifies each copy before it removes the source. It warns
  that the source file holds the moved text until a scrub or a VACUUM.
- `acm storage upgrade` stores message text once instead of three times. It works in
  short steps, continues after an interruption, and returns the space to the disk
  with `--reclaim`.
- `acm compact --upgrade` regenerates existing summaries from their original
  messages. Summary IDs and links stay valid. `--max-upgrades` limits one run.
  Without a model, it replaces only old summaries that acm provably made itself, and
  reports how many it skips.
- Recovery after a host compaction for Claude Code, Codex and OpenCode. The agent
  receives one short block with its latest request, its own recent statements and
  its last tool calls, all verbatim. Claude Code and OpenCode also receive notes for
  their own summary. Antigravity has no compaction event.
- New hooks: `PostToolUseFailure` (Claude Code), and `SubagentStop`, `PreCompact`,
  `PostCompact` and `SessionStart` (Claude Code, Codex). Run
  `acm init <agent> --global` again to add them, and trust them in Codex with
  `/hooks`.
- User messages carry an origin: `human`, `automation` or `unknown`. Scheduled tasks
  and background reports are named `automation` in summaries, recall, `acm grep` and
  `acm describe`.
- Messages of a subagent carry its ID on Claude Code and Codex.
- `acm backfill` reads Claude Code and Antigravity transcripts in addition to Codex.
  `--agent` selects one host.
- `acm doctor` reports missing hooks of Claude Code, an outdated OpenCode plugin,
  Codex hooks without a trust record, hooks that failed in the last 7 days,
  misplaced databases, and the state of the storage upgrade.
- Release archives have a signed build provenance and an SBOM. See
  [Verify a release](SECURITY.md#verify-a-release).

### Changed

- Automatic recall injects at most 3 relevant statements (1,500 characters), never
  live or repeated ones, and no tool output.
- `--recall` defaults to 3; higher values count as 3.
- Wrong usage exits 2. `acm hook` never does, because hosts treat that status as a
  block.
- `acm ingest` rejects duplicate members, warns about unknown ones, matches member
  names by exact case and reads at most 64 MiB.
- `acm hook` reads at most 64 MiB. A larger payload is a recorded hook failure.
- `acm map` does not resume a state file with unknown or duplicate members.
- Turns are stored in the order in which they happened. Claude Code, Codex and
  Antigravity transcripts are read incrementally at every prompt, tool and stop
  hook, so assistant text precedes the tool call that follows it. One hook reads for
  at most about 3 seconds, and the next hooks continue a long transcript.
- The offline summarizer selects verbatim statements, labels who said them, and
  keeps user rules and open questions first. A prohibition keeps its list, and an
  answer keeps its question. Condensed summaries are built from the
  original messages and not from other summaries.
- A summary records what produced it. `acm compact` reports how often a model
  summary fell back to the offline summarizer, and why. After three failures in a row
  it stops calling the model and finishes offline.
- Nested `claude` and `codex` calls run without your hooks, your configuration or a
  saved session. Prompts go to standard input and not into the process list.
- A Claude Code session with a window below 200,000 tokens is compacted earlier.
- `acm grep` ranks conversation and tool output in separate indexes and merges the
  results.
- Schema migrations 7 to 10. They do not read the history, so the first start after
  the update stays short on a large database.
- Building from source requires Go 1.27.5. Dependencies: `github.com/pressly/goose/v3`
  3.30.2, `modernc.org/sqlite` 1.62.0 and `github.com/klauspost/compress` 1.21.0.

### Fixed

- `acm init --global` keeps the order, numbers and layout of your settings, and
  refuses ambiguous files.
- A project path that contains `#`, `?` or `%` opened a different file. `acm rehome`
  in that project moves the conversations back.
- `acm` opens existing databases on Windows, and `acm doctor` no longer reports file
  modes there.
- Parallel hooks that open a new or not yet migrated database no longer fail.
- OpenCode sessions without a summary receive their context plan. In 1.4.0 the plugin
  rejected the plan, so such a session got no automatic recall.
- The summary that OpenCode shows to its model as a user message is no longer stored as
  a prompt. Copies that 1.4.0 stored are not recalled.
- A damaged context window, which lists a message twice or lists one that a summary
  covers, repairs itself in the next compaction pass.
- `acm prune` deletes only offloaded files that acm wrote. It reports other recorded
  files as `kept_files`.
- A message that arrives while its span is summarized stays visible in the window.
- A failing hook no longer shows an error in the host.

### Security

- Redaction works inside escaped and nested JSON. Earlier versions stored a secret in
  a tool call such as `{\"password\": \"...\"}` unredacted. **Run `acm scrub` on
  existing databases, and rotate every credential that was stored.**
- Redaction covers the token formats of about 50 more products, passwords in URLs,
  `Authorization` and cookie headers, credentials in command arguments, YAML blocks,
  kubeconfig keys, Kubernetes Secrets, and `.netrc` and `.pgpass` entries. See
  [Security and privacy](docs/security-and-privacy.md#project-policy).
- Conversation titles, tool names, and session and event IDs are redacted.
- A message with many secrets is redacted and stored. Earlier versions rejected the
  complete capture.
- The release workflow publishes archives only after the full gate passes for the
  tagged commit. All CI actions are pinned by commit.
- Release archives are reproducible from the commit, and a published asset is never
  replaced.
- CI replays OpenCode events through the plugin with Bun, and fails without it.

## [1.4.0] - 2026-12-20

Antigravity release: adds first-class Google Antigravity support across hook
capture, automatic recall, lossless transcript reconciliation, project/global
installation, and `acm doctor` diagnostics.

### Added

- Antigravity support (`acm init antigravity [--global]`, `acm hook --agent antigravity` for `PreInvocation`, `PostToolUse`, and `Stop`, workspace DB resolution from hook payloads, lossless `transcript_full.jsonl` reconciliation, strict protojson recall output, and `acm doctor` integration checks).

See [docs/release-notes/RELEASE_NOTES_1.4.0.md](docs/release-notes/RELEASE_NOTES_1.4.0.md) for the full release notes.

## [1.3.0] - 2026-10-31

OpenCode 2.x release: the embedded OpenCode plugin is ported to the OpenCode 2.x
plugin API, Codex backfill reads compressed and archived rollouts, and the build
moves to Go 1.26.6 for a standard-library security fix.

### Removed

- OpenCode 1.x support. The embedded plugin uses the OpenCode 2.x plugin API
  only; stay on acm 1.2.0 for OpenCode 1.x.

### Security

- Build with Go 1.26.6 (`go.mod`) to pick up the standard-library fix for
  GO-2026-6218 (quadratic complexity in `net/url` path resolution, reachable
  through JSON Schema compilation in `acm map`).

### Fixed

- The embedded OpenCode plugin targets the OpenCode 2.x plugin API. OpenCode 2.x
  rejected the 1.x plugin ("Plugin must export a default definition with an id
  and an effect or setup function"), so capture, the active window, and
  automatic recall silently stopped. The plugin now exports `{ id, setup }`,
  captures from the 2.x session event stream, shapes context in the session
  `context` hook, and adds the resume note in the `compaction` hook.
- `acm init --global opencode` installs the plugin at
  `~/.config/opencode/plugins/acm/server.ts`, OpenCode 2.x's local plugin
  layout. It reports, but does not remove, a leftover 1.x plugin at
  `~/.config/opencode/plugin/acm.ts`.
- `acm backfill` no longer aborts the whole run when a recorded Codex rollout
  is missing. It reads rollouts Codex compressed in place (`.jsonl.zst`) or
  moved to `archived_sessions/`, skips rollouts with no copy on disk, and
  reports them per conversation as `unavailable=N`. The Codex Stop hook uses
  the same lookup. Adds `github.com/klauspost/compress` (zstd decoding).

### Changed

- Dependencies: `github.com/pressly/goose/v3` 3.29.0 and `modernc.org/sqlite`
  1.60.1 (from 3.27.3 and 1.54.0).

See [docs/release-notes/RELEASE_NOTES_1.3.0.md](docs/release-notes/RELEASE_NOTES_1.3.0.md) for the full release notes.

## [1.2.0] - 2026-07-10

Context-ownership and governance release: OpenCode gains a summary-backed active
window and automatic recall; Codex gains capture diagnostics and backfill;
privacy, session lifecycle, window accounting, compaction policy, recall, and
large map runs gain explicit bounded controls.

### Added

- `acm window --breakdown` reports exact rendered versus stored token estimates,
  raw/summary and role/depth subtotals, represented-message counts, sequence
  gaps/overlaps, offload references, and the active token estimator. Existing
  `--json` item output remains compatible and gains additive per-item rendered
  cost and coverage fields.
- Compaction configuration now fails fast on unreachable budgets, invalid
  fractions, unsafe loop/fanout/depth limits, and summary targets that cannot
  fit their chunks. New flags expose token-based fresh-tail protection,
  condensation input caps, and the engine's existing finite safety bounds.
- `acm backfill` previews and optionally reconciles missing Codex assistant
  turns from bounded rollout scans. `acm doctor` now verifies Codex notify/hook
  installation, executable resolution, file modes, capture freshness, and
  prompt-bearing conversations with no assistant rows.
- Project-root `.acm-policy.toml` files can exclude session/tool/path/content
  classes and declare reviewed allow-values. Missing policy files retain secure
  default redaction.
- `acm prune` provides dry-run-first, backup-verified retention with pins and
  expansion gates; `acm pin` exempts conversations; and `acm carry-over` seeds
  a new session from the deepest bounded summary layer while pinning its source.
- `acm map` now exposes total-input and item/output byte limits, item and
  worst-case call budgets, a run timeout, and an optional resume-state
  directory.
- `acm map --processor claude-agent|codex-agent` runs bounded tool-using
  sessions per item with host read-only controls, observed tool/turn limits,
  per-item deadlines, and the existing durable item-state contract.
- `acm map --schema` compiles a bounded local JSON Schema before processor work,
  hashes it into resume identity, and feeds validation failures into retries.
- An anonymized fixed-clock recall corpus records exact top-k expectations for
  every message role and summary hits, with Recall@k/MRR regression gates.
- OpenCode's self-contained plugin now owns its outgoing active window through
  message/system/compaction transforms. The new bounded `acm opencode-context`
  protocol archives older messages, preserves the count-and-token fresh tail,
  injects automatic recall, and supplies summary roots with drill-down guidance.

### Changed

- The protected fresh tail now covers recent conversational messages by both
  count and tokens while leaving tool results eligible for early compaction and
  offload. Condensed nodes consume exactly the configured fanout and never more
  than the configured token cap.
- Codex global installation now adds a `Stop` hook as a redundant transcript
  reconciliation path. Rollout capture keeps the final assistant message per
  task boundary and keys it by turn ID, matching notify deduplication.
- Session policy now distinguishes ignored sessions (no recall or writes) from
  stateless sessions (recall without writes). Successful summary traversal is
  recorded as a conservative retention acknowledgement.
- Map runs preflight the complete input before model work, stream through a
  `2 * concurrency + 1` in-memory bound, persist synced per-item attempt state
  and a validated input snapshot, resume only unfinished items, and publish
  ordered output only after success.
- Automatic recall now searches active and historical summaries under separate
  candidate/result quotas, excludes the current protected raw tail, and emits
  kind-correct `acm describe` or `acm expand` drill-down guidance.
- Automatic recall selection is shared by hook-based hosts and OpenCode's
  transform protocol, keeping candidate limits and ranking identical.

### Security

- Deterministic redaction now runs before conversation/message persistence and
  transforms both canonical content and raw hook JSON. Common private keys,
  access/API tokens, JWTs, bearer tokens, and credential assignments therefore
  cannot reach FTS, summaries, offloads, logs, or subsequent backups.
- The local-data threat model and ADR 0002 document the limits of owner-only
  modes and defer database encryption until driver, licensing, key management,
  migration, recovery, and rollback requirements are resolved.
- Agentic map isolates Claude to read-only built-ins with no MCP servers and
  runs Codex under its read-only sandbox without user rules or configuration.
  Both stream bounded events and terminate the child process group on limits.
- OpenCode-generated archive, summary, recall, and resume content carries
  synthetic metadata and reserved protocol prefixes that are rejected before
  capture, preventing transformed context from being indexed recursively.

See [docs/release-notes/RELEASE_NOTES_1.2.0.md](docs/release-notes/RELEASE_NOTES_1.2.0.md) for the full release notes.

## [1.1.1] - 2026-07-09

Codex assistant-turn capture patch. The `notify` command installed by 1.1.0
was correctly placed at the top level, but `acm hook` read only stdin while
Codex supplies notification JSON as one positional argument.

### Fixed

- `acm hook` now accepts Codex's single positional notification payload while
  retaining stdin payloads for lifecycle hooks. `agent-turn-complete` events
  therefore persist both the input messages and final assistant response.

See [docs/release-notes/RELEASE_NOTES_1.1.1.md](docs/release-notes/RELEASE_NOTES_1.1.1.md) for the full release notes.

## [1.1.0] - 2026-07-09

Capture-correctness and operational-hardening release: Codex assistant turns
are wired reliably, repeated source events remain lossless, automatic recall is
quieter and better ranked, local state is owner-only, and every headless model
call has a hard deadline. The database schema and command names are unchanged.

### Fixed

- Codex global installation now parses `config.toml`, places `notify` at the
  top level, and relocates the legacy ACM block when an earlier release
  accidentally appended it inside the final TOML table.
- Capture now uses hook `turn_id` and `tool_use_id` identities, with the raw
  event payload as an idempotency fallback, so equal prompts or tool results
  from distinct events are no longer collapsed.
- Recall blocks direct `msg_` IDs to `acm describe` instead of the summary-only
  `acm expand` command.
- Automatic recall filters low-signal prompt terms and deterministically reranks
  BM25 candidates by coverage, current conversation, role, recency, and payload
  size instead of injecting the raw top-five OR matches.

### Changed

- Headless Claude/Codex calls now have a 120-second deadline. Unix process
  groups are terminated together, and inherited output pipes have a final
  one-second drain bound.
- `acm window` now describes its output as ACM's synthetic persisted view, not
  the live prompt on augmentation-only hosts.

### Security

- Databases and backups are enforced to owner-only mode (`0600`) on creation
  and open; existing permissive database files are repaired automatically.

See [docs/release-notes/RELEASE_NOTES_1.1.0.md](docs/release-notes/RELEASE_NOTES_1.1.0.md) for the full release notes.

## [1.0.1] - 2026-07-09

Fast-follow patch for 1.0.0: symlink-safe global installs, duplicate-proof
instruction blocks, a stricter verification gate, sibling-consistent release
packaging, and a security toolchain bump. No schema, command, or contract
changes — a drop-in upgrade.

### Added

- Contributor Covenant code of conduct, matching the sibling
  agent-workflow-manager repo's community meta set.

### Fixed

- Global installs no longer orphan symlinked configs: the atomic write now
  follows the symlink chain and replaces the final target file, so a
  CLAUDE.md/AGENTS.md or settings.json linked into a dotfiles repo keeps its
  link (a dangling link gets its target created), and the target's file mode
  is preserved. Previously the temp-file rename converted the symlink itself
  into a regular file.
- `acm init` recognizes a hand-pasted drill-down block (without acm's
  markers) by its heading and skips it with a notice instead of appending a
  duplicate managed copy.

### Changed

- Release pipeline aligned with the sibling repos: publishing a GitHub
  release triggers a per-architecture matrix (linux/darwin/windows on
  amd64/arm64) that uploads `acm-<version>-<os>-<arch>.tar.gz` archives
  (`.zip` on Windows) with per-archive `.sha256` checksums, replacing the
  previous raw per-platform binaries; the workflow mirrors whichever tag
  form is missing (bare `X.Y.Z` or `vX.Y.Z`) onto the release commit so
  house-style bare tags and canonical Go module resolution coexist; and CI
  gains a cross-compile check for every released platform.
- Displayed versions are v-less everywhere: `acm version` strips the module
  version's `v` prefix, and release titles and stamped binaries use bare
  `X.Y.Z`; the `v` exists only on git tags, where the Go toolchain requires
  it.
- `make verify` uses a read-only `tidy-check` (`go mod tidy -diff`) instead
  of the in-place `tidy`, so CI fails on committed go.mod/go.sum drift
  rather than silently auto-correcting it in the workspace; `make tidy`
  remains the local fixer. (Found by agent-workflow-manager's cross-LLM
  review gate.)

### Security

- Raised the `go` directive to 1.26.5, whose standard library fixes
  GO-2026-5856 (`crypto/tls`) and GO-2026-4970 (`os`) — flagged by the CI
  vulnerability gate on 1.26.4 toolchains.

See [docs/release-notes/RELEASE_NOTES_1.0.1.md](docs/release-notes/RELEASE_NOTES_1.0.1.md) for the full release notes.

## [1.0.0] - 2026-07-09

Initial release: a single local binary that gives Claude Code, Codex, and
OpenCode durable, recoverable context — every conversation captured verbatim
into a per-project SQLite database, compacted into a summary DAG under a token
budget, and recoverable on demand through the agent's own shell tool.

### Added

- Lossless message store with idempotent ingestion, safe concurrent capture
  (every SQLite transaction begins `BEGIN IMMEDIATE`, so parallel agent hooks
  queue on the busy timeout and never lose a message), and full-text search
  over messages and summaries.
- Summary DAG compaction with a two-threshold token budget, a protected fresh
  tail, escalating size-guarded summarization, and a deterministic fallback.
  Compaction runs opportunistically from the capture hooks on turn-ending
  events (`Stop`, `agent-turn-complete`), so the DAG builds as you work;
  disable per-invocation with `acm hook --no-compact`. `acm compact` exposes
  the full budget: `--model-context-tokens`, `--soft-fraction`,
  `--hard-fraction`, `--fresh-tail`, `--leaf-chunk-tokens`,
  `--leaf-target-tokens`, and `--condensed-target-tokens`.
- Large-file offload to disk with type-aware exploration summaries: JSON,
  CSV/TSV, SQL, and source code get deterministic schema- or structure-level
  descriptions with no model call; unstructured content falls to the
  configured summarizer, then truncation. The extractor used is recorded and
  shown by `acm describe`.
- On-demand retrieval: `acm grep` (messages and the summary DAG, FTS5 ranked
  or literal substring), `acm expand`, `acm expand-query`, `acm describe`, and
  `acm window`. `acm expand-query --synthesize` answers the query directly
  with the host agent's model over the expanded messages, citing the `msg_`
  ids it drew on, and degrades to plain filtered output when the model is
  unavailable.
- Deterministic (offline) summarizer as the default, plus optional agent-model
  summarizers that reuse the host agent's headless CLI with depth-aware
  prompts (leaves keep concrete detail; higher DAG levels keep arcs and
  durable narrative).
- Agent integration: `acm hook` (capture and best-effort recall injection) for
  Claude Code and Codex, a self-contained OpenCode plugin, and `acm init` to
  generate per-project integration assets. Claude Code assistant turns are
  reconciled from the session transcript on `Stop`, keyed on the transcript
  line uuid so re-reads dedupe.
- `acm init --global` — safe, idempotent, atomic installation into an agent's
  user-level configuration, covering every project from one install
  (`--dry-run` to preview). Claude Code: `~/.claude/settings.json` hooks
  (UserPromptSubmit + PostToolUse + Stop) and the `Bash(acm:*)` permission.
  Codex: `~/.codex/hooks.json` plus `notify`. OpenCode: the embedded plugin
  dropped into the auto-load directory (no npm).
- `acm map` — off-context batch processing of JSONL datasets through a fixed
  worker pool with validated retries that feed the previous failure back to
  the processor.
- Operational commands: `acm doctor` (migrations, `PRAGMA integrity_check`,
  FTS row-parity), `acm backup` (consistent `VACUUM INTO` snapshot),
  `acm stats`, and `acm version` (reports module version and VCS metadata on
  `go install`-built binaries).
- Per-project state under `<project>/.acm/`, created with a self-excluding
  `.gitignore`; the database path resolves from `--db`, `$ACM_DB`,
  `$CLAUDE_PROJECT_DIR`, then the nearest ancestor `.acm/` directory.
- CI running `make verify` on every push and pull request, weekly Dependabot
  updates, and a tag-triggered release workflow publishing stamped static
  binaries for linux/darwin on amd64/arm64.

See [docs/release-notes/RELEASE_NOTES_1.0.0.md](docs/release-notes/RELEASE_NOTES_1.0.0.md) for the full release notes.

[Unreleased]: https://github.com/BonzTM/agent-context-manager/compare/v1.5.1...HEAD
[1.5.1]: https://github.com/BonzTM/agent-context-manager/releases/tag/v1.5.1
[1.5.0]: https://github.com/BonzTM/agent-context-manager/releases/tag/v1.5.0
[1.4.0]: https://github.com/BonzTM/agent-context-manager/releases/tag/v1.4.0
[1.3.0]: https://github.com/BonzTM/agent-context-manager/releases/tag/v1.3.0
[1.2.0]: https://github.com/BonzTM/agent-context-manager/releases/tag/v1.2.0
[1.1.1]: https://github.com/BonzTM/agent-context-manager/releases/tag/v1.1.1
[1.1.0]: https://github.com/BonzTM/agent-context-manager/releases/tag/v1.1.0
[1.0.1]: https://github.com/BonzTM/agent-context-manager/releases/tag/v1.0.1
[1.0.0]: https://github.com/BonzTM/agent-context-manager/releases/tag/v1.0.0
