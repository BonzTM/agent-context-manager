# Integrations

`acm` integrates with each agent through hooks (for capture and recall) and the
agent's own shell tool (for on-demand recovery). Run `acm init <agent>` in a
project to generate the integration assets, then follow the printed steps.

Without `--global`, `acm init` never modifies your existing agent configuration. It
writes snippets to `<project>/.acm/init/<agent>/` for you to review and merge, so nothing is
overwritten.

Two integration surfaces are common to all agents:

- **Capture + recall** — a hook calls `acm hook` on each event. It stores the
  turn and, on a user prompt, injects earlier statements when they are relevant.
- **Drill-down** — the agent recovers compacted detail by running `acm expand`,
  `acm grep`, and `acm describe` through its shell tool. `acm init` writes an
  instruction block that documents these commands for the model.

## Global install (recommended)

Instead of per-project setup, install once into the agent's user-level
configuration to cover every project:

```sh
acm init <agent> --global --dry-run  # preview the exact changes
acm init <agent> --global            # install (act by default)
```

The install is **safe and idempotent**: it parses your existing config, adds only
acm's entries (preserving everything else), and re-running makes no further
changes. It never overwrites a config it cannot parse. Use `--dry-run` to preview
without writing. Because acm resolves the database from the directory of the session, one global install captures into whichever project you are working in,
creating a `.acm/` directory on first use.

What it installs per agent:

| Agent | Config / files written | Instructions appended |
|-------|------------------------|-----------------------|
| Claude Code | `~/.claude/settings.json` — `UserPromptSubmit`, `PostToolUse`, `PostToolUseFailure`, `Stop`, `SubagentStop`, `PreCompact`, `PostCompact` and `SessionStart` (matcher `compact`) hooks + `Bash(acm:*)` permission | `~/.claude/CLAUDE.md` |
| Codex | `~/.codex/hooks.json` — `UserPromptSubmit`, `PostToolUse`, `Stop`, `SubagentStop`, `PreCompact`, `PostCompact` and `SessionStart` (matcher `^compact$`) hooks; `~/.codex/config.toml` — `notify` (assistant-turn capture) | `~/.codex/AGENTS.md` |
| OpenCode | `~/.config/opencode/plugins/acm/server.ts` — the plugin (OpenCode 2.x), auto-loaded (no `opencode.json` edit) | `~/.config/opencode/AGENTS.md` |
| Antigravity | `~/.gemini/config/hooks.json` — named `"acm"` block with `PreInvocation`+`PostToolUse`+`Stop` hooks | `~/.gemini/AGENTS.md` |

**After an upgrade, run the same command again.** If you have databases from acm 1.4
or earlier, follow [Upgrading](upgrading.md). It adds the hooks that the new
version needs and leaves every other entry in its place. `acm doctor` reports a
missing hook of Claude Code, Codex or Antigravity, and an OpenCode plugin that
differs from the installed version.

Notes:

- **Codex skips every new or changed hook until you trust it.** Start `codex`,
  enter `/hooks`, and trust the acm hooks
  ([Codex hooks](https://learn.chatgpt.com/docs/hooks)). `acm doctor` warns about
  acm hooks without a trust record. It reads `[hooks.state]` in `config.toml`,
  which is observed (codex-cli 0.180.0) and not documented. It cannot detect a
  record that belongs to an older version of a hook.
- **Codex** hooks live in `~/.codex/hooks.json` (user-level, no project trust
  required). `notify` must be a top-level key in the global config, and the
  installer parses the TOML and places it there.
- **OpenCode** loads the plugin automatically from its plugins directory; the
  plugin is embedded in the `acm` binary and written on install — no npm step.
  Ensure `acm` is on `PATH` (the plugin shells out to it). If a 1.x plugin from
  an earlier acm release is still at `~/.config/opencode/plugin/acm.ts`, the
  installer prints a note with the `rm` command; it never deletes the file.

## Turn order, origin, and completeness

Stored `seq` follows the order in which things happened in the host turn.

- **Transcript catch-up.** Claude Code, Codex, and Antigravity payloads name a
  transcript file. At every prompt, tool, and stop hook, `acm` first stores the
  assistant text added since the last hook, then the hook's own message. A
  per-transcript cursor holds the byte offset and a hash of the text before it,
  so each hook reads only the new part. If the file was truncated or replaced,
  the hash does not match and `acm` reads from the start; source ids prevent
  duplicates. There is no line limit. A line over 16 MB is skipped.
- **Late text.** A host can write its transcript after it fires a hook. Such text
  is placed by its host timestamp, before the messages that followed it. Rows
  that a summary already covers keep their `seq`, so text older than the
  summarized history is placed directly after that history.
- **Final answer.** Claude Code and Codex `Stop` payloads, and the Codex `notify`
  payload, carry the final answer. `acm` stores it at once and recognizes the
  same text when the transcript or the other channel reports it.
- **Origin.** Each user-role message has an `origin`: `human`, `automation`, or
  `unknown`. `acm` uses `automation` only on host evidence. Recall, `acm grep` and
  `acm describe` name such a message `automation`, not `user`. The Claude Code
  fields are observed in transcripts and not documented. The `promptSource` value
  `sdk` proves nothing alone, because the desktop app and `claude -p` both send it;
  such a prompt stays `unknown` unless `origin` or `turnOrigin` says more.
- **Subagents.** `agent_id` names the host subagent that produced a row. It is
  empty for the main agent.

| Host | Order comes from | `origin` comes from | `agent_id` |
|------|------------------|---------------------|------------|
| Claude Code | Transcript timestamps | Transcript `origin`, `turnOrigin` and `promptSource`; wrapper tags such as `<task-notification>` | Hook payload |
| Codex | Rollout timestamps | Rollout `turn_trigger`; `codex exec` turns stay `unknown` | Hook payload |
| OpenCode | Plugin event order and event times | Inbox item type: `user` or `synthetic` | Not used; a subagent has its own session |
| Antigravity | Transcript `created_at` | `lastUserInput` is `human`; a prompt to a subagent conversation is `automation` | Not used; a subagent has its own conversation |

- **Long transcripts.** One hook reads a transcript for at most about 3 seconds and
  stores it in batches of 512 KB, each with its cursor. The next hook continues. A
  host that kills the hook therefore loses at most one batch. Until the transcript
  is complete, `acm` does not summarize the conversation, and later text can still
  be placed before the hook's own message.

Known limits:

- A host that sends no turn ID leaves only the payload to identify a prompt. The
  same prompt sent twice in such a session is stored once, because it cannot be told
  from a replay of the first event. This affects Claude Code versions without
  `prompt_id`.
- Claude Code writes subagent text to separate files. `acm` stores a subagent's
  tool calls and, from `SubagentStop`, its final message. It does not store the
  text in between. A subagent that reports through the `SubagentHandback` tool has
  its report in that tool call.
- `SubagentStop` also fires for internal Claude Code agents, such as prompt
  suggestions. `acm` skips them by their empty `agent_type`. In a session that
  runs with `--agent`, they carry that agent's name and are stored.
- Antigravity timestamps have a resolution of one second. Text that Antigravity
  writes after the hook, in the same second as a tool call, can be stored after
  that call.
- Parallel tool calls are stored in the order in which their hooks started.

## Recovery after a host compaction

When a host compacts its context, `acm` gives the agent a short block with its own
earlier words. The block holds, in this order:

1. a statement that these are earlier statements and not verified facts;
2. the latest request that is not automation;
3. the agent's recent statements;
4. up to 15 tool calls, as name, target and outcome, without output;
5. earlier human messages;
6. up to 3 summary IDs.

All text is verbatim and comes from the redacted store. Items 2 and 5 can lose
their middle, and the block then names the message ID. Other items are complete or
absent. If the newest statement is too long, the block names it, so that an older one
does not look like the last word. When space remains, items 3 and 4 show where the
latest request came. A prompt of unknown origin is labelled as such; `acm` does not
prefer an older human one, because that can be a cancelled request. The block never presents automation as a human request. It leaves out text
that the host's summary or the kept messages already contain. The latest request
is the exception, because a summary does not say which request came last.

| | Claude Code | Codex | OpenCode | Antigravity |
|---|---|---|---|---|
| Before | `PreCompact`: prints notes for the summary | `PreCompact`: prints nothing | `compaction` hook: adds the same notes to the system prompt | No event |
| Host summary | `PostCompact` field `compact_summary` | Not sent | Event `session.compaction.ended`, field `text` | No event |
| Block | `SessionStart` with source `compact` | `SessionStart` with source `compact` | First `context` hook after the event | None |
| Budget | 8,000 characters | 1,800 tokens | 1,800 tokens | None |
| Kept messages come from | Transcript, `compactMetadata` (observed, not documented) | Not read; earlier human messages get less space | Message IDs in the request | None |

- **Once per compaction.** A repeated event injects nothing. `PostCompact` and
  `SessionStart` can arrive in either order, and a missing event does not prevent
  the block. No block follows `startup`, `resume`, `clear` or `fork`.
- **OpenCode.** OpenCode does not keep edits of a request. The plugin therefore
  repeats the same block for each request of that turn, and then stops. `acm` offers
  the block until the plugin returns its `recovery_receipt`, so a plan that times out
  or is discarded does not lose it. The notes
  replace the earlier resume note: the summarizer sees the original messages, so
  an acm summary would only add a second, weaker source. The plan still carries
  `resume_note` for an older installed plugin.
- **OpenCode's checkpoint.** OpenCode shows its summary to the model as a user message
  that starts with `<conversation-checkpoint>` (seen in version 2.6.7). `acm` does not
  store it, search with it or recall it, also when acm 1.4 stored it earlier.
- **Antigravity** documents no compaction event, and its `SessionStart` has no
  source field ([hooks](https://antigravity.google/docs/hooks)). `acm` prints `{}`.
- **Host summary.** It is stored redacted. It is not searchable and is never a
  source for acm's own summaries, because it is a paraphrase.
- **Long transcripts.** While `acm` still catches up with a transcript, its newest
  stored statements can be old. The block then leaves out items 3 and 4 and says so.
  The compaction stays open, so a later `SessionStart` with source `compact` can still
  bring the complete block. This concerns Claude Code and Codex.
- **Subagents.** A compaction inside a subagent is not recorded and gets no block.
- **Privacy modes.** `ignore_sessions` gets nothing. `stateless_sessions` gets the
  notes for the summary, but no block and no stored state.

Sources: [Claude Code hooks](https://code.claude.com/docs/en/hooks),
[Codex hooks](https://learn.chatgpt.com/docs/hooks),
[OpenCode plugin types](https://github.com/anomalyco/opencode/blob/dev/packages/plugin/src/promise/session.ts).
The OpenCode event fields were read in the installed version 2.6.7.

## Automatic recall

After a prompt is stored, `acm` can add earlier statements of the project. It never
adds what the model already has. That depends on the host:

| Host | Counts as live | Repeats |
|---|---|---|
| Claude Code | the complete session; after a compaction, what followed it and the messages that the host kept | one injection for each item until the next compaction |
| Codex | the same, and every user message of the session | the same |
| OpenCode | the messages that `acm` has not archived, the current turn, and the active summaries | allowed, because the host drops the text after each request. A recovery block of the same turn is not repeated |
| Antigravity | the complete session, because no compaction event exists | one injection for each item in a session |

- **Kept messages.** Claude Code names them in its transcript. Without that entry, the
  newest 8 messages of the main agent before the compaction count as live.
- **Subagents.** Their messages in the current session count as live: the conclusion
  reached the main agent as a tool result. Those of other sessions can be recalled. A
  prompt inside a subagent gets no recall.
- **Resumed sessions** keep their ID, and the host restores the conversation. They are
  live like any other session, and earlier injections still count.
- **Automation.** A Claude Code wrapper such as `<task-notification>`, and a prompt that
  Codex or OpenCode reports as automated, get no recall. Codex reports it in the
  transcript; when that line is late, the prompt counts as human.
- **Privacy modes.** `ignore_sessions` gets no recall. `stateless_sessions` gets it, but
  `acm` stores nothing and so cannot prevent a repeat.

Known gaps:

- No host names the parent of a forked session, so history that was copied into a fork
  can be recalled.
- OpenCode messages with provider-native replay data stay in the request although `acm`
  has archived them, so recall can repeat one.
- After a compaction by OpenCode itself, a message that `acm` has not archived still
  counts as live.

## Hook failures

`acm hook` exits 0 when it cannot read a payload, when the payload is larger than
64 MiB, or when it cannot reach the database, so a failure never stops or disturbs the host. It writes the cause to stderr and adds
the time, host, event and step to `.acm/hook-failures.jsonl`. That file holds no
error text and no payload, and stays below about 64 KB. For a panic, it also holds the
type of the panic value and the place in the code, never the value. `acm doctor` warns about
failures of the last 7 days. Wrong flags and an unreadable `.acm-policy.toml` still
exit 1; a host treats that as a non-blocking error. `acm hook` never exits 2, not
even for wrong flags. With that status, a hook blocks the prompt or keeps the agent
from stopping ([Claude Code](https://code.claude.com/docs/en/hooks),
[Codex](https://learn.chatgpt.com/docs/hooks)).

A panic in `acm hook` also exits 0. The open transaction is rolled back. When the
transcript causes the panic, its cursor stays where it was and `acm` still stores the
message of the hook itself. After a panic in `acm opencode-context`, the plugin sends
the request without a plan. `acm ingest` reports a panic with exit status 1 and
without the text.

---

The per-project setup below remains available (omit `--global`) when you prefer
committable, repo-scoped configuration.

---

## Claude Code

`acm init claude-code` generates:

- `settings.snippet.json` — hooks for `UserPromptSubmit` (capture + recall),
  `PostToolUse` and `PostToolUseFailure` (capture), `Stop` (final-answer capture +
  opportunistic compaction), `SubagentStop` (a subagent's conclusion), and
  `PreCompact`, `PostCompact` and `SessionStart`
  ([recovery](#recovery-after-a-host-compaction)), plus a permission entry allowing
  the `acm` command so drill-down does not prompt.
- `CLAUDE.acm.md` — the drill-down instruction block.

**Setup**

1. Merge `settings.snippet.json` into `.claude/settings.json`.
2. Append `CLAUDE.acm.md` to your project's `CLAUDE.md`.

Claude Code exposes capture and supplemental-context injection but not direct
ownership of the active message array, so `acm` augments Claude Code's own context
handling with a lossless side-record and recall.

Claude Code 2.1.345 and later reports `context_window.context_window_size` on
`Stop`. A window below 200,000 tokens lowers acm's own compaction budget. The other
hosts send no window size in the payloads that `acm` reads.

---

## Codex

Codex loads hooks from `hooks.json` (user-level `~/.codex/hooks.json`, or
`<repo>/.codex/hooks.json` for a trusted project). `acm init codex` generates:

- `hooks.snippet.json` — `UserPromptSubmit` (capture + recall), `PostToolUse`
  (capture), `Stop` (final answer), `SubagentStop` (a subagent's conclusion), and
  `PreCompact`, `PostCompact` and `SessionStart`
  ([recovery](#recovery-after-a-host-compaction)) hooks.
- `AGENTS.acm.md` — the drill-down instruction block.

**Setup** (or just run `acm init --global codex`, which does all of this)

1. Merge `hooks.snippet.json` into `~/.codex/hooks.json`.
2. For assistant-turn capture, add `notify` as a top-level key in the global
   `~/.codex/config.toml` (Codex ignores `notify` in project config):
   `notify = ["acm", "hook", "--agent", "codex", "--event", "agent-turn-complete"]`.
   Codex appends its notification JSON as one positional argument; `acm hook`
   accepts that form in addition to the stdin payload used by lifecycle hooks.
3. Append `AGENTS.acm.md` to your project's `AGENTS.md`.
4. Start `codex`, enter `/hooks`, and trust the acm hooks.

Codex's shell tool may be sandboxed or gated; on a trusted project the `acm`
drill-down commands run without repeated prompts.

`acm doctor` verifies the executable, top-level notify command, all acm hooks,
owner-only database modes, latest Codex capture time, and conversations with
prompts but no assistant rows. To recover assistant text missed by an older or
broken integration, preview `acm backfill`, then persist the reported missing
messages with `acm backfill --apply`. Backfill also reads Claude Code and
Antigravity transcripts; use `--agent` to select one host. Recovered rows carry
the host's event time. Repeated applies are idempotent.

Codex compresses older rollouts in place (`<rollout>.jsonl.zst`) and moves
archived threads to `~/.codex/archived_sessions/`. Backfill reads the recorded
path first, then the compressed copy beside it, then the archived copy
(plain or compressed). A rollout with no copy on disk is reported as
`unavailable=N` for its conversation and skipped; the run continues.

---

## OpenCode

OpenCode is integrated through a plugin written for the OpenCode 2.x plugin API.
OpenCode auto-loads each directory under its `plugins/` directory as a local
plugin, using `server.ts` as the server entrypoint (Bun runs TypeScript
natively), so installation is just dropping one self-contained file — no
`opencode.json` edit, no npm. OpenCode 1.x is not supported.

The simplest path is `acm init --global opencode`, which writes the embedded
plugin to `~/.config/opencode/plugins/acm/server.ts` and appends the drill-down
instructions to `~/.config/opencode/AGENTS.md`. For a single project, copy that
file to `<repo>/.opencode/plugins/acm/server.ts` instead.

Ensure the `acm` binary is on `PATH`; the plugin shells out to it. OpenCode
creates one plugin instance per project directory, and each instance runs `acm`
in that directory:

- **Capture.** The plugin reads OpenCode's session event stream. It ingests a
  user prompt when its inbox item is delivered, an assistant step's text before
  the step's next tool call or when the step ends, and each tool call when it
  succeeds or fails. Prompts that OpenCode generates are captured with origin
  `automation`. Ingestion is serialized and idempotent. The stream is not
  replayed after a disconnect, so events emitted while the plugin reconnects are
  not captured. The plugin and the binary can have different versions: `acm
  ingest` stores a message that has unknown members, and warns on stderr.
  A failure of `acm opencode-context`, such as a missing `session_id`, exits 1. The
  plugin then sends the request unchanged.
- **Active window.** Before each model request, the session `context` hook
  requests a bounded, versioned plan from `acm opencode-context`. The binary
  archives messages outside the protected count-and-token tail, assembles active
  summary roots, and selects automatic recall. The plugin replaces archived text
  and tool-result payloads with the archive placeholder, drops archived
  reasoning, and appends the summary and `<acm-recall>` context to the current
  user message. It leaves messages that carry provider-native replay data
  unchanged.
- **Guidance.** The `context` hook adds a drill-down hint to the system prompt,
  and the `compaction` hook adds notes for OpenCode's summarizer. After the
  compaction, the plan carries a
  [recovery block](#recovery-after-a-host-compaction) until the plugin confirms it.

Generated context is marked with an `acmContext` metadata field and a reserved
`[Archived by acm:`, `<acm-recall>` or `<acm-recovery>` prefix. Both the plugin and the capture
policy reject those markers before persistence, preventing transformed context
from feeding back into the lossless store. Messages intentionally beginning
with a reserved marker are therefore excluded from capture.

---

## Antigravity

Antigravity loads lifecycle hooks from `~/.gemini/config/hooks.json` (global) or
`<repo>/.agents/hooks.json` (project), where each top-level key is a named hook
block (`"acm"`). `PreInvocation` and `Stop` use flat command arrays;
`PostToolUse` uses a grouped matcher block (`"matcher": "*"`).

`acm init antigravity --global` merges the `"acm"` block into
`~/.gemini/config/hooks.json` (preserving sibling hooks such as Hindsight) and
updates `~/.gemini/AGENTS.md` (following symlinks to a canonical `AGENTS.md`).
`acm init antigravity` writes project snippets (`hooks.snippet.json` and
`AGENTS.acm.md`) under `<project>/.acm/init/antigravity/`.

Antigravity-specific details handled automatically by `acm hook --agent antigravity`:

- **Workspace DB resolution.** Antigravity runs global hooks with
  `~/.gemini/config/` as process CWD rather than the workspace directory. `acm`
  resolves the project `.acm/` store from the hook payload's `workspacePaths[0]`
  (falling back to `cwd`) unless `--db` or `ACM_DB` is set.
- **Per-turn debounce.** Antigravity has no `UserPromptSubmit` event;
  `PreInvocation` fires before every model call within a turn. `acm` gates user
  prompt capture and recall injection on `invocationNum == 0` and immediately
  returns `{}` on subsequent mid-turn invocations without opening the database.
- **Strict protojson stdout.** On `PreInvocation` recall hits, `acm` emits
  `{"injectSteps":[{"systemMessage":{"systemMessage":"<acm-recall>..."}}]}`; on
  all other hook exits it emits `{}` so Antigravity's strict protojson parser
  never logs a parse error.
- **Tool output.** Current versions send the tool's text output in the
  `PostToolUse` field `result` (documented, and present in CLI 1.6.4). `acm`
  stores it with the arguments and `error`. When a version omits it, only the
  arguments and error are stored.
- **Full transcript reconciliation.** `acm` prefers the sibling `transcript_full.jsonl` over compact
  `transcript.jsonl` (which truncates long responses around 4 KB) so assistant
  text is captured losslessly and idempotently by step index.

`acm doctor` checks `~/.gemini/config/hooks.json` whenever an `"acm"` hook block
or Antigravity conversations are present, verifying all three hooks, `acm` on
`PATH`, and assistant-capture role gaps.

---

## Optional: reuse the agent's model for summarization

By default `acm` summarizes deterministically and offline. To use higher-quality
LLM summaries that reuse the agent's own model and credentials:

```sh
acm compact --summarizer claude    # or: codex
```

This invokes the agent's headless mode. It falls back to the deterministic
summarizer if the agent CLI is unavailable. Review your agent's terms for headless
and subscription use before enabling.
