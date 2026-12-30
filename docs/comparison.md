# How acm compares to other LCM implementations

Several projects implement the
[Lossless Context Management](https://papers.voltropy.com/LCM) model. Each one is
shaped by what its host agent permits. This page shows where acm fits and where it
is weaker.

| Project | What it is | Checked |
|---|---|---|
| **acm** | One Go binary for four host agents | this branch |
| **volt** | The reference implementation of the paper: a complete coding agent (an OpenCode fork) with an embedded PostgreSQL store | July 2026 |
| **lossless-claw** | An OpenClaw plugin (TypeScript) that replaces the compaction of OpenClaw | July 2026; changelog to 1.3 in December 2026 |
| **lossless-claude/lcm** | A Node daemon with hooks and MCP tools. It started as a fork of lossless-claw | December 2026, [`c3c78dd`](https://github.com/lossless-claude/lcm/tree/c3c78dd0bacef74911da60bb3374294dfa91def6) |
| **hermes-lcm** | A Hermes Agent plugin (Python) that owns the active window | July 2026 |
| **opencode-lcm** | An OpenCode plugin (TypeScript) that rewrites the outgoing prompt, without a model | July 2026 |

The columns with the date July 2026 were not checked again. They can be out of date.
[voltropy/volt](https://github.com/voltropy/volt) has had no push since March 11, 2026
(checked on December 29, 2026).

[The December 2026 study](research/2026-12-lcm-comparison.md) compares lcm and
acm 1.4.0 in detail. acm has changed since then; this page is current.

## Capability matrix

`?` means that we did not check it.

| Capability | acm | volt | lossless-claw | lcm | hermes-lcm | opencode-lcm |
|---|---|---|---|---|---|---|
| Host agents | Claude Code, Codex, OpenCode, Antigravity | itself | OpenClaw | Claude Code, Codex, Oh My Pi; Copilot by skill only | Hermes | OpenCode |
| Storage | SQLite for each project (`.acm/`) | embedded PostgreSQL | one global SQLite | SQLite for each project, under `~/.lossless-claude` | one SQLite for each profile | SQLite for each project (`.lcm/`) |
| Linked git worktrees share history | ✅ one database | n/a | ? | partly: only promoted memory | ? | ? |
| Background service | none | the agent itself | none, runs in the host | daemon | none, runs in the host | none, runs in the host |
| Verbatim store and summary DAG | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ (balanced tree, rebuilt) |
| Protected fresh tail | ✅ messages and tokens | ✅ | ✅ messages and tokens | ✅ messages | ✅ | ✅ |
| Summaries without a model | ✅ default, verbatim extracts | fallback only | fallback only | ? | fallback only | ✅ only mode |
| Regenerate old summaries in place | ✅ `compact --upgrade` | ? | ? | ? | ? | ? |
| Control of the active window | OpenCode only | ✅ full | ✅ full | ✗ on Claude Code and Codex; Oh My Pi: ? | ✅ full | ✅ prompt rewrite |
| Text returned after a host compaction | ✅ verbatim block; not on Antigravity | n/a, owns the window | n/a, owns the window | Codex: recent items and promoted memory. Claude Code: a saved `CLAUDE.md` | n/a, owns the window | n/a, owns the window |
| Automatic recall for each prompt | ✅ | ✗ | ✗ | ✅ from promoted memories | ✗ | ✅ widens its scope |
| Drill-down (grep, expand, describe) | shell commands | agent tools | agent tools | MCP tools and shell | agent tools | agent tools |
| Curated long-term memory | ✗ | ? | ? | ✅ promotion and `lcm store` | ? | ? |
| Large content moved out of the window | ✅ type-aware digest | ✅ type-aware digest | ✅ | ? | ✗ truncation | ✅ with previews |
| `expand-query` answered by a model | ✅ `--synthesize` | ✗ | ✅ | ✗ | ✅ | ✗ |
| Batch map outside the context | ✅ `acm map` | ✅ | ✗ | ✗ | ✗ | ✗ |
| Redaction before storage | ✅ built-in rules and policy file | ? | ? | ✅ gitleaks rules and own patterns | ? | ? |
| Redaction of data already stored | ✅ `acm scrub` | ? | ? | ✗ only a purge of the project | ? | ? |
| Diagnosis and backup | ✅ `doctor`, `backup`, `rehome`, `prune` | ? | ✅ also a TUI | ✅ `doctor`, `diagnose` | ✅ | ✅ with snapshots |

## Where acm differs on purpose

- **No service.** acm is one static binary that hooks start. It has no daemon, no
  listener and no network call of its own.
- **Several hosts, one store.** Claude Code, Codex, OpenCode and Antigravity write to
  the same project database. lcm also serves several hosts, but not OpenCode or
  Antigravity.
- **Control only where the host permits it.** On OpenCode, acm replaces old messages
  with summaries. Claude Code, Codex and Antigravity do not permit that. There, acm
  keeps a record beside the host and adds context through hooks.
- **Verbatim before paraphrase.** The default summarizer selects original
  statements. The recovery block after a compaction quotes them.
- **Complete tool output.** Tool calls stay stored and searchable.

## Known gaps

- **Recall quality.** Automatic recall is lexical and has no embeddings.
  [Recall evaluation](recall-evaluation.md) publishes how often it injects something
  useless, repeats itself or misses an answer. Read those numbers before you rely on
  it.
- **No long-term memory.** acm has no curated layer of decisions. It searches the
  history itself.
- **No window control outside OpenCode.** acm cannot reduce the context of the other
  hosts.
- **OpenCode window size.** The plugin does not report the window of the model, so
  acm uses its default of 200,000 tokens.
- **OpenCode reconnects.** Events that occur while the plugin reconnects are lost.
- **Antigravity compaction.** The host documents no compaction event, so there is no
  recovery block.
- **Claude Code subagents.** Their tool calls and final message are stored, but not
  the text in between.
- **No database encryption.** See [ADR 2](adr/0002-defer-database-encryption.md).
- **No measured effect on tasks.** We did not measure whether acm improves the result
  of an agent.
