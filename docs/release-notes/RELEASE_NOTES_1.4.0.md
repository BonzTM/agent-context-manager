# [1.4.0] Release Notes - 2026-12-20

Version 1.4.0 adds first-class Google Antigravity support across hook capture,
automatic recall, lossless transcript reconciliation, global/project
installation, and `acm doctor` health checks.

This release has no database migration and introduces no new dependencies.

## Antigravity integration

Antigravity runs lifecycle hooks from `~/.gemini/config/hooks.json` (global) or
`<repo>/.agents/hooks.json` (project), where each top-level key is a named hook
block. `acm init antigravity --global` merges an `"acm"` block into
`~/.gemini/config/hooks.json` (preserving sibling hooks such as Hindsight) and
appends the marker-guarded drill-down instructions to `~/.gemini/AGENTS.md`
(following symlinks to a canonical `AGENTS.md`). `acm init antigravity` writes
per-project snippets (`hooks.snippet.json` and `AGENTS.acm.md`) under
`<project>/.acm/init/antigravity/`.

`acm hook --agent antigravity` handles Antigravity's hook contract natively:

- **Workspace DB resolution.** Antigravity executes global hooks with
  `~/.gemini/config/` as process CWD. `acm` resolves the project `.acm/` store
  and `.acm-policy.toml` from `workspacePaths[0]` (falling back to `cwd`) when
  `--db`, `ACM_DB`, and `CLAUDE_PROJECT_DIR` are unset.
- **Per-turn debounce.** `PreInvocation` fires before every model call in a
  turn. `acm` gates user prompt capture and recall on `invocationNum == 0` and
  short-circuits mid-turn invocations with `{}` before opening SQLite. If
  `lastUserInput` is omitted, `acm` falls back to the latest `USER_INPUT` entry
  in `transcriptPath` (stripping `<USER_REQUEST>` wrapper tags).
- **Strict protojson stdout.** On recall hits, `PreInvocation` emits
  `{"injectSteps":[{"systemMessage":{"systemMessage":"<acm-recall>..."}}]}`;
  all non-injecting hook exits emit `{}` so Antigravity's strict protojson
  parser never logs errors.
- **Tool capture & lossless transcript reconciliation.** `PostToolUse` captures
  nested `toolCall` arguments and optional `error`. `Stop` prefers the sibling
  `transcript_full.jsonl` over compact `transcript.jsonl` (which truncates long
  responses around 4 KB) so assistant turns are reconciled losslessly and
  idempotently by step index.

## Diagnostics

`acm doctor` inspects both `<projectRoot>/.agents/hooks.json` and
`~/.gemini/config/hooks.json` whenever an Antigravity `"acm"` block or
Antigravity conversations exist, reporting missing/disabled hooks, `PATH`
resolution for `acm`, and assistant-capture role gaps. It also ensures
non-Codex findings are printed even when Codex is not detected.

## Upgrade

```sh
go install github.com/bonztm/agent-context-manager/cmd/acm@v1.4.0

# Wire Antigravity globally (preserves sibling hooks and symlinked AGENTS.md):
acm init antigravity --global --dry-run
acm init antigravity --global
```

Existing Claude Code, Codex, and OpenCode installs require no changes.

## Verification

Every PR in this release passes the repository's `make verify` gate: module
hygiene, formatting, lint, `go vet`, unit tests, race tests, `govulncheck`, and
a static pure-Go build, plus cross-compilation across `linux`, `darwin`, and
`windows` (`amd64` and `arm64`).
