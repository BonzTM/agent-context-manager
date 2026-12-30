# Configuration

`acm` is configured through command-line flags and environment variables. Flags
take precedence over environment variables, which take precedence over built-in
defaults.

## Global flags

These are available on every command:

| Flag | Env | Default | Description |
|------|-----|---------|-------------|
| `--db` | `ACM_DB` | resolved (see below) | Path to the SQLite database |
| `--log-level` | `ACM_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error` |
| `--log-json` | `ACM_LOG_JSON` | `false` | Emit JSON logs instead of text |

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | Success |
| `1` | Failure |
| `2` | Wrong usage: an unknown command or flag, or a wrong flag value or argument |

`acm hook` never exits 2. See [Hook failures](integrations.md#hook-failures).

## Database path resolution

Every session of a project uses one database. `acm` selects it in this order:

1. `--db`
2. `$ACM_DB`
3. `<project root>/.acm/acm.db`, where the project root comes from a start
   directory

The start directory is the first of these that is available:

1. The directory in the hook payload: `workspacePaths[0]`, else `cwd`. It must
   be an absolute path of an existing directory.
2. `$CLAUDE_PROJECT_DIR`. Claude Code keeps it at the directory where the
   session started, even after the session enters a worktree.
3. The working directory of the process.

### Project root

| Start directory | Project root |
|------|---------|
| Inside a git repository | The main checkout. `acm` never looks above it |
| Inside a linked worktree | The main checkout. A `.acm/` in the worktree is ignored |
| Inside a submodule | The submodule. In a linked worktree of the superproject, the same submodule of the main checkout, if it is initialized there |
| Inside a repository nested in another one | The nested repository |
| In a worktree of a bare repository | The directory whose `.git` file points at the bare repository, else the bare repository itself |
| Below a `.git` file that is damaged or points nowhere | The directory that contains the `.git` file |
| Outside git | The nearest ancestor that has a `.acm/`, else the start directory |

Outside git, the walk stops below `$HOME`. A `~/.acm/` is used only by sessions
that run in `$HOME` itself. `acm` reads git's files directly and does not run
`git`. Symbolic links are resolved first.

A repository made with `git init --separate-git-dir` does not record its main
checkout. Its linked worktrees share a database in the git directory, and the
main checkout keeps its own.

### Behavior on each host

| Host | Start directory |
|------|---------|
| Claude Code | `cwd` in the hook payload |
| Codex | `cwd` in the hook or notify payload |
| Antigravity | `workspacePaths[0]` in the hook payload, else `cwd` |
| OpenCode | The location's directory. The plugin runs `acm` there and removes an inherited `CLAUDE_PROJECT_DIR` |

A session that changes directory keeps its database while it stays in the same
repository, including its worktrees. When it moves to another repository, later
events go to that repository's database under the same session ID. Commands that
an agent runs in a shell resolve from `$CLAUDE_PROJECT_DIR` or the shell's
working directory, so use `--db` to read the other database.

## Repairing mixed or stranded databases

Releases up to 1.4.0 gave each linked worktree its own database. They could also
pool unrelated projects in the `.acm/` of a parent directory, and they opened
the wrong file when a path contained `#`, `?` or `%`. `acm doctor` warns about
databases that need a repair. The warning does not change its exit code.

WARNING: `--apply` removes conversations from the source database after it
verifies the copies. Run the preview first. Use `--keep-source` to keep them.

1. Go to the project, or name a database with `--db`.
2. Run `acm rehome`. It prints counts, sizes and paths, and changes nothing.
3. Run `acm rehome --apply`.

```sh
acm rehome                                      # this project and its worktrees
acm --db ~/git/.acm/acm.db rehome --apply       # split a pooled database
acm --db sub/.acm/acm.db rehome --apply         # import a subdirectory's database
```

- **Assignment.** A conversation goes to the project in which most of its
  messages were recorded, according to the directory in the stored host events.
  A directory without a known project counts as a vote to stay. OpenCode events
  carry no directory, so those conversations stay in a pooled database.
- **Deleted directories.** `acm` infers the project of a directory that is gone,
  such as a deleted worktree. It does so only when all evidence names one
  existing repository. Two candidates, or a rollout remote that differs from the
  candidate's `origin`, leave the directory unresolved.

  | `why` in the output | Evidence |
  |------|---------|
  | `recorded` | The directory still exists |
  | `map` | A `--map` rule |
  | `below-repository` | The path is below a repository that still exists |
  | `worktree-layout` | The path names the repository: `.t3/worktrees/<repo>/<id>`, `.codex/worktrees/<id>/<repo>`, `<repo>/.claude/worktrees/<id>` or `<repo>/.worktrees/<branch>` |
  | `codex-remote` | The Codex rollout still exists, and its remote matches one repository |
  | `worktree-database` | The database is in a linked worktree of this project |

- **Maps.** The preview prints an `unresolved` line for each directory that keeps
  conversations in place. Assign them with
  `--map <old-path-prefix>=<project-root>`. You can repeat the flag. The longest
  prefix wins, a map takes precedence over inference, and a directory that still
  belongs to a project ignores it.
- **Worktrees.** A conversation without a directory in a linked worktree's
  database belongs to the project of that worktree.
- **Verification.** `acm` commits the copy to disk, compares every row and the
  SHA-256 hash of every offloaded file, and then deletes the source rows. You
  can interrupt the command and run it again.
- **Sessions in both databases.** Messages are merged by the time at which
  they occurred, and equal messages collapse. Neither database's own order changes. The active window keeps the widest summaries and
  every message that they do not cover. If one message has different content in
  the two databases, the conversation stays in both, and the command fails.
- **Paths in summaries.** Offloaded files move, and `acm describe <file-id>`
  shows the new path. Summary text is not rewritten, so it can name the old one.
- **Privacy.** Moved text is not filtered again by the target's policy.
- **Other files.** `acm` deletes a source file only if it is its own offloaded file.
  `kept_files` counts the recorded files that it leaves in place.

The command leaves empty source databases in place. Their free pages still hold the
old text, and moved offloaded files are deleted without being overwritten. Run
`acm scrub --apply` on the source and the target afterwards; see
[Upgrading](upgrading.md). `acm rehome` refuses to run when a
database has tables or columns that this version of `acm` does not know.

## Project layout

All state lives under `<project>/.acm/`:

```
.acm/
  .gitignore      Written on creation (`*`) so the directory self-excludes
  acm.db          SQLite database (created automatically)
  backups/        Snapshots written by `acm backup` and `acm prune --apply`
  files/          Offloaded large-file payloads
  hook-failures.jsonl  Failed hooks of recent days: time, host, event and step
  init/<agent>/   Integration assets written by `acm init`
```

The `.acm/` directory is excluded from version control automatically: acm writes
a `*` `.gitignore` into it on first use.

On Unix, `acm` sets the database, its `-wal` and `-shm` files, and offloaded
files to mode `0600`. Windows has no such mode. There, the files inherit the
access control list of the project directory. A directory below your user profile
is normally private to you, SYSTEM and administrators. A directory such as
`C:\src` can be readable by other accounts, so restrict its access control list
before you use `acm` there.

## Compaction tuning

`acm compact` exposes the token budget and chunking knobs. Defaults target a
~200,000-token model window.

| Flag | Default | Description |
|------|---------|-------------|
| `--model-context-tokens` | `200000` | The host model's context window |
| `--soft-fraction` | `0.6` | Compact when the window exceeds this fraction of the model window |
| `--fresh-tail` | `8` | Most recent messages always kept raw |
| `--fresh-tail-tokens` | `4000` | Minimum recent conversational tokens kept raw |
| `--leaf-chunk-tokens` | `4000` | Maximum source tokens folded into one leaf summary |
| `--leaf-target-tokens` | `600` | Target size of a leaf summary |
| `--condensed-target-tokens` | `1000` | Target size of a condensed summary |
| `--condense-fanout` | `4` | Same-depth summaries folded into one condensed node |
| `--condense-chunk-tokens` | `8000` | Maximum summary tokens replaced by one condensed node |
| `--max-depth` | `3` | Maximum condensed-summary depth |
| `--truncate-tokens` | `512` | Deterministic fallback summary size |
| `--large-file-threshold` | `25000` | Offload compacted messages above this size; `0` disables |
| `--max-iterations` | `200` | Maximum compaction operations per conversation |
| `--hard-fraction` | `0.8` | Warn when a finished pass is still above this fraction |
| `--summarizer` | `deterministic` | `deterministic`, `claude`, or `codex` |
| `--upgrade` | `false` | Regenerate existing lower-quality summaries in place instead of compacting |
| `--max-upgrades` | `50` with a model, `5000` without | Summaries tried by one `--upgrade` run (maximum 10000) |

Compaction also runs opportunistically from the capture hooks on turn-ending
events (`Stop`, `agent-turn-complete`) with the deterministic summarizer and
default budget; pass `--no-compact` to `acm hook` to disable it. Invalid flag
combinations fail before the summary DAG or active window is modified. Summary
targets must fit below the soft budget and their corresponding chunk limits;
the error names the flags to lower or the model window to raise.

For meaningful compression, the leaf chunk size should comfortably exceed the
summary target, so that many tokens of input fold into a smaller summary.
The fresh tail protects recent system, user, and assistant messages by both
count and tokens. Tool results remain eligible for early compaction and
large-file offload so a tool-heavy turn cannot consume the entire raw window.

## Window diagnostics

`acm window <conversation>` renders ACM's persisted synthetic view and counts
the exact text shown, including summary wrappers. Stored summary estimates are
retained alongside rendered costs so wrapper overhead remains visible.

Use `--breakdown` for raw/summary and role/depth token subtotals, represented
message counts, sequence gaps or overlaps, offload-reference counts, and the
token estimator name. Combine it with `--json` for a structured report;
`--json` without `--breakdown` retains the existing item-array shape with
additive per-item diagnostic fields.

## Privacy policy

ACM loads `.acm-policy.toml` from the project root before opening the store.
It also loads the file from the session's directory, from a linked worktree, and
from every directory above them up to `$HOME`. The most restrictive combination
applies: redaction is on if any file leaves it on, all exclusions apply, and a
value is allowed only if every file allows it. A directory without the file has
no effect. With `--db` or `ACM_DB`, only the policy beside that database applies.
This is also true for `acm --db <path> scrub`.
Secret redaction defaults on even when the file is absent; the explicit
`redact = false` setting is required to disable it. Session, tool, structured
path, and content-class exclusions prevent matching messages from creating
rows. See [Security and privacy](security-and-privacy.md) for the full schema,
detectors, bounds, threat model, and false-positive handling.

Use `ignore_sessions` for sessions that receive neither recall nor writes, and
`stateless_sessions` for recall-enabled sessions that create no rows. See
[Session lifecycle](session-lifecycle.md) for retention and carry-over.

## Automatic recall

A prompt hook injects at most 3 earlier statements and 1,500 characters, and often
nothing. `acm hook --recall=0` turns recall off, and 1 or 2 lowers the limit. Values up
to 10 are accepted for hooks from earlier versions and count as 3. No other setting
exists.

A message shows an `acm describe` command and a summary an `acm expand` command. See
[Recall evaluation](recall-evaluation.md) for the rules, the constants and the measured
result, and [Integrations](integrations.md#automatic-recall) for each host.

## Summarizers

- **`deterministic`** (default) — an extractive, no-LLM summarizer. Fully offline
  and reproducible. It selects verbatim statements, labels who said them, and keeps
  explicit user rules and open questions first. See
  [Summaries](architecture.md#summaries).
- **`claude`** — reuses Claude Code's model via `claude -p` in headless mode.
- **`codex`** — reuses Codex's model via `codex exec` in headless mode.

The LLM summarizers reuse the host agent's existing authentication; `acm` stores
no credentials of its own. Any failure (binary missing, authentication, rate
limit) falls back to the deterministic summarizer, so compaction always succeeds.
After three failures in a row, the model is not called again in that run.
The command reports the number of fallbacks and the first reason. Existing
summaries change only with `--upgrade`.
Every headless model call has a 120-second deadline. On Unix the entire process
group is terminated at the deadline; inherited output pipes have a final
one-second drain bound on every platform.

> The exact headless invocation flags depend on the installed agent CLI version.
> The deterministic fallback guarantees correct behavior if they differ.

## `acm map` options

| Flag | Default | Description |
|------|---------|-------------|
| `--input` | _(required)_ | Input JSONL file, one item per line |
| `--output` | _(required)_ | Output JSONL file |
| `--processor` | `passthrough` | `passthrough`, `claude`, `codex`, `claude-agent`, or `codex-agent` |
| `--prompt` | _(empty)_ | Instruction prepended to each item |
| `--require` | _(none)_ | Comma-separated JSON fields each output must contain |
| `--schema` | _(none)_ | Local JSON Schema file for full output validation |
| `--concurrency` | `8` | Maximum concurrent item workers |
| `--max-retries` | `2` | Retries per item on error or failed validation |
| `--max-input-bytes` | `1073741824` | Maximum total input bytes |
| `--max-item-bytes` | `1048576` | Maximum bytes in one input item |
| `--max-output-bytes` | `1048576` | Maximum bytes in one processor output |
| `--max-items` | `100000` | Maximum input item count |
| `--max-calls` | `0` | Maximum worst-case processor calls; `0` disables the budget |
| `--run-timeout` | `0s` | Maximum duration for the complete run; `0` disables the deadline |
| `--state-dir` | `<output>.acm-map-state` | Durable per-item resume state |
| `--max-tools` | `16` | Maximum observed tool calls per agentic attempt |
| `--max-turns` | `8` | Maximum observed agent turns per agentic attempt |
| `--item-timeout` | `2m` | Maximum wall time per agentic attempt |

The hard caps are 64 concurrent workers, 8 GiB of input, 8 MiB per input or
output item, 1,000,000 items, 2,000,000 lines, 10,000,000 total calls, 10
attempts per item, and 24 hours per run. ACM validates the complete input and
worst-case call count before invoking a processor. It then streams at most
`2 * concurrency + 1` items through memory and persists each attempt under
`--state-dir`. The directory
also holds an owner-only validated input snapshot so later processing cannot
observe a different file than the one that passed preflight.

Cancellation or a process failure leaves resume state in place and does not
publish a partial output. Re-run the identical command to process only
unfinished items and assemble one ordered result per input. Changing the input,
processor contract, attempts, or byte limits requires removing the old state or
choosing another `--state-dir`. A state file with an unknown or duplicate member,
for example from a newer version, also stops the run. A successful run removes its
state directory.

The `claude-agent` and `codex-agent` processors run a full host-agent loop for
each attempt. Claude receives only `Read`, `Glob`, and `Grep`, plan permissions,
an empty strict MCP configuration, and no persistent session. Codex receives
its `read-only` sandbox, ephemeral state, and no user configuration or execution
rules. ACM also observes each host's JSON event stream and cancels the process
group when its tool, turn, event, line-size, or item-time limit is exceeded.
Agentic modes replace `--max-calls=0` with a finite 100-call default and
`--run-timeout=0` with a one-hour default. Their hard caps are 100 tools, 50
turns, and 30 minutes per item.

Schemas are limited to 1 MiB, compiled before processor work, and included by
content hash in the resume contract. Remote and external `$ref` loading is
disabled. Schema failures are preserved as validation feedback for the next
attempt and become an ordered terminal failure after retries are exhausted.
