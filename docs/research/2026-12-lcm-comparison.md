# lossless-claude/lcm compared with acm (December 2026)

This document records what acm can learn from `lossless-claude/lcm`, what the
research says about injecting context, what each host permits, and what storage
layouts cost. It covers acm 1.4.0 (`78efdb8`).

Sources read: [lcm `c3c78dd`](https://github.com/lossless-claude/lcm/tree/c3c78dd0bacef74911da60bb3374294dfa91def6),
[lossless-claw `ecd0964`](https://github.com/Martian-Engineering/lossless-claw) (changelog 1.0 to 1.3),
and [codex-lcm `f0a3a92`](https://github.com/Team-Volt/codex-lcm). The lcm source was
read by area, not line by line. No third-party code was run.

**Licence.** All three are MIT, which permits reuse with the copyright notice.
This document recommends ideas only; lcm is TypeScript around a daemon, so there
is little code to port.

## Decisions in brief

1. Add a post-compaction recovery block. It is the largest functional gap.
2. Make "inject nothing" the normal result of automatic recall.
3. Do not inject on signs of struggle. Record the signal only.
4. Move to contentless-delete FTS5 tables with a stable document ID, split into
   conversation and tool indexes. Reduce the raw envelope.
5. Keep acm without a daemon, without embeddings and without keyword promotion.

## Capability comparison

| Area | lcm | acm 1.4.0 | Direction |
|---|---|---|---|
| Runtime | Node daemon plus hooks | One binary, no service | Keep acm |
| After compaction, Claude Code | Replays a saved `CLAUDE.md` copy and nothing else (`src/daemon/restore/index.ts`) | Nothing | Build a better block |
| After compaction, Codex | Recent context items plus promoted memory, 2,048 bytes | Nothing | Build |
| PreCompact, Claude Code | Prints its statistics and up to 2,000 characters of its latest summary (`src/hooks/compact.ts`) | Not registered | Print guidance, not a summary |
| PostCompact | Not registered as a command hook | Not registered | Capture the host summary |
| Prompt recall pool | Short promoted memories; history only on request | All messages, tool output and summaries | Narrow acm's pool |
| Relevance floor | Minimum score 2 | None | Add |
| Injection size | 3 items, 200 characters each, 2,048 bytes shared | 5 items, 300 characters each | Reduce |
| Repeat control | Surfacing log, 2-hour cooldown, penalty when unused | None | Add per session |
| Worktrees | One database per directory; promoted memory joined by git remote | One database per directory | One database per repository (already decided) |
| Redaction | gitleaks rules plus its own | Project policy and built-in rules | Separate task |
| FTS storage | Stores a second copy of the text | Stores a second copy of the text | Remove the copy |
| Hook failure | Exits 0; one notice per session; outcomes shown by `doctor` | Returns errors; `doctor` checks installation | Record outcomes |
| Recall evaluation | Fixture gate through the real search path, plus a local real-corpus benchmark | Ranks hand-made candidates; never calls the store or hook | Replace |
| Hosts | Claude Code, Codex, Oh My Pi, Copilot (skill only) | Claude Code, Codex, OpenCode, Antigravity | Keep acm |

## What lcm does better

- **It measures its own claims.** Its synthetic gate reported recall@5 of 0.93; a
  reviewed real corpus gave 0.54, below plain grep at 0.62
  ([#358](https://github.com/lossless-claude/lcm/issues/358), 13 questions). Its gate also
  once bypassed the real search path and missed a ranking bug
  ([#356](https://github.com/lossless-claude/lcm/issues/356)). acm's
  `TestRecallCorpusBaseline` has that same flaw: it calls `RankRecall` directly.
- **It bounds and deduplicates injected text** by bytes and by a shared prefix.
- **It fixed the ranking query.** Ordering by anything other than `rank` joins and
  snippets every match before the limit applies (`docs/search.md`). acm orders by
  `bm25()` and has this problem today.
- **It records hook outcomes**, so a silent failure is visible later.
- **It keeps every human message** in its planned compaction header and uses no
  classifier to choose them (`docs/design/compaction-header.md`).

## What acm does better

- No daemon. Many lcm issues concern the daemon itself: port conflicts, stalls,
  authentication and restarts, for example
  [#822](https://github.com/lossless-claude/lcm/issues/822) and
  [#596](https://github.com/lossless-claude/lcm/issues/596).
- Deterministic, offline summaries by default.
- Ownership of the active window on OpenCode.
- Tool calls are captured in full and stay searchable.
- Antigravity support, and off-context `acm map`.

## What to reject

| Idea | Reason |
|---|---|
| Daemon, model-backed summary queues | Conflicts with acm's design and adds failure modes |
| Replaying `CLAUDE.md` after compaction | Claude Code already reloads it [from disk](https://code.claude.com/docs/en/context-window.md#what-survives-compaction) |
| Keyword detection of decisions | lcm measured precision 0 and recall 0 of 11, then removed the event (`docs/design/decision-detection-eval.md`) |
| Automatic promotion with BM25 deduplication | It archived explicit records and moved their tags ([#836](https://github.com/lossless-claude/lcm/issues/836), open) |
| Printing an acm summary from PreCompact | The host model still sees the full conversation; a paraphrase adds a second, weaker source |
| Blocking Stop until recovery runs, as codex-lcm does | It forces an extra turn whether or not context is missing |
| Dropping tool output from full-text search, as codex-lcm does | It would break the promise that `acm grep` searches everything |
| Replacing compaction through Claude Code mods | lcm's own installation design is still future work |

Ideas from the other projects: codex-lcm moved to contentless-delete FTS keyed by
row ID in v0.2.10 and checks hook output against a per-host table in v0.2.11.
lossless-claw 1.3 caps its protected tail by tokens as well as by message count.

## What the papers say

**[REM, 2610.27377](https://arxiv.org/abs/2610.27377)** (reuse of past runs).

- *Form:* a 270-token structured document was used more completely than a prose
  summary (69% of its identifiers against 46%).
- *When:* a second, larger record helped only when it was gated on a failed check
  and removed after one exposure. Results: 27.6% resolved for gated and removed,
  26.9% for never injected, 24.9% for gated and kept, 24.9% for no memory. None of
  these differences is significant (p from 0.08 to 0.82).
- *Risk:* memory lowered resolution for the two strongest models by 2.0 to 9.1
  points, in single runs.

**[Task continuity, 2611.38421](https://arxiv.org/abs/2611.38421)** (one natural case, run many times).

- The agent kept its direction in 24 of 35 runs with a verbatim, ordered record,
  13 of 35 with a model summary, and 15 of 15 without compaction.
- The useful part was the agent's own prose and its tool-call trail in order. All
  user messages were also kept.
- Removing the explanatory guidance did not significantly lower the result (20 of
  35), but without it no run asked for its earlier design.
- Summaries often recorded an open question as a settled "cannot be done", and
  agents then treated that as their own finding.

**[Evidence retention, 2612.22551](https://arxiv.org/abs/2612.22551)** (17 cases).

- At equal savings, retained evidence ranged from none to all. Token savings did
  not predict retention.
- Claude Code's own compaction kept 78% of the evidence phrases. The model's
  statement of what it lost was right in 35 of 85 runs.
- Model summaries of agent traces added identifiers that the trace never contained.

**Consequences for acm.** Inject once, directly after compaction. Keep it short,
verbatim and in order. Label it as earlier statements. Score evidence retention
by category, not by one average.

## What each host permits

| Host and event | Input used | Output | Limit |
|---|---|---|---|
| Claude Code `PreCompact` | `trigger`, `custom_instructions` | Plain stdout, exit 0, becomes summary instructions | 10,000 characters |
| Claude Code `PostCompact` | `trigger`, `compact_summary` | No decision control | none |
| Claude Code `SessionStart` | `source`: `startup`, `resume`, `clear`, `compact`, `fork` | `hookSpecificOutput.additionalContext` | 10,000 characters; longer text becomes a file and a 2,000-character preview |
| Claude Code `PostToolUse` | `tool_response` | `additionalContext`, `updatedToolOutput` (must match the tool's shape) | as above |
| Claude Code `PostToolUseFailure` | `error`, `is_interrupt` | `additionalContext` | as above |
| Codex `PreCompact`, `PostCompact` | `turn_id`, `trigger`; no summary field | Plain stdout ignored; common JSON fields only | none |
| Codex `SessionStart` | same five sources | `hookSpecificOutput.additionalContext`; for `compact`, delivered before the next model request, also mid-turn | About 2,500 tokens; `additionalContextLimit` changes it |
| OpenCode `session.hook("compaction")` | `sessionID`, `system`, `messages` | Edits apply to the summary request only; `result` replaces the model call | none documented |
| OpenCode `session.hook("context")` | `system`, `messages` | Edits apply to that model request | none documented |
| Antigravity `SessionStart` | common fields only, no source | `injectSteps[].systemMessage.systemMessage` | none documented |
| Antigravity `PreInvocation` | `invocationNum`, `initialNumSteps` | same; injected steps stay in history | none documented |

Sources: [Claude Code hooks](https://code.claude.com/docs/en/hooks.md),
[Codex hooks](https://learn.chatgpt.com/docs/hooks),
[OpenCode server plugins](https://opencode.ai/docs/build/plugins/server/),
[OpenCode compaction](https://opencode.ai/docs/compaction/),
[OpenCode plugin types](https://github.com/anomalyco/opencode/blob/dev/packages/plugin/src/promise/session.ts),
[Antigravity hooks](https://antigravity.google/docs/hooks).

Points that affect the design:

- **Codex skips new or changed hooks until the user trusts them** in `/hooks`. An
  upgrade that adds events must say so, and `doctor` should report it.
- **OpenCode keeps about 15,000 recent tokens** beside its summary, and it can
  write the summary in the background before compaction is due. acm's current
  `resume_note` therefore reaches the summariser, not the resumed session.
- **Antigravity documents no compaction event.** Its documentation now lists a
  `result` field on `PostToolUse`, which `docs/integrations.md` says is absent.
- **Claude Code asks for factual statements** in `additionalContext`. Text framed as
  system commands can trigger its prompt-injection defences.

Observed in local transcripts (structure and counts only): 20 Claude Code
compactions had summaries of 8,332 to 19,799 characters. In 18 of the 20, five to
nine messages were kept verbatim. Four Codex compactions had an empty summary
message and kept user messages in `replacement_history`.

**Not verified:**

- The order of `PostCompact` and `SessionStart` with source `compact`.
- How Claude Code joins PreCompact stdout to a user's `/compact` text.
- Whether Codex or OpenCode reports a parent session on a fork.
- OpenCode's documentation and `dev` types against installed version 2.6.7. The
  installed binary does contain the `compaction` hook and the
  `session.compaction.ended` event with a `text` field.
- Antigravity's newer fields against an installed version.

## Storage measurements

The test used synthetic data, acm's table layout and its driver
(`modernc.org/sqlite` 1.60.1, SQLite 3.53.4). In the 457 MB file, the FTS copy was
131 MB (29%), close to the share seen in one real acm database. Times are
from a warm page cache; a cold disk will be slower.

| Measurement | 457 MB, 42,000 rows | 1,955 MB, 180,000 rows |
|---|---|---|
| Current recall query, 6 terms | 81 ms | 377 ms |
| Same query with `ORDER BY rank` | 33 ms | 145 ms |
| Conversation-only index, 6 terms | 5 ms | 21 ms |
| Conversation-only index, 12 terms | 15 ms | 64 ms |
| Build new index or indexes | 5.0 s | 29.4 s |
| Longest 500-row index batch | 104 ms | 147 ms |
| Drop the old FTS table | 32 ms | 147 ms |
| Reduce the raw envelope | 0.7 s | 7.6 s |
| `VACUUM` | 0.4 s | 5.0 s |
| File size after all steps | 225 MB | 961 MB |

The smaller file used one combined index for the size and build rows; the larger
file used the split. Its conversation-only index was built separately.

Further checks:

- `snippet()` returns NULL on a contentless table, so acm must build snippets in Go.
- `fts5vocab` works on these tables. Twelve document-frequency lookups took 0.4 ms.
- `detail=column` saved only another 10 MB of 62 MB and removes phrase queries.
- Deleting a row removed its hits, but its text stayed in the file until
  `optimize` **and** `VACUUM` had both run. Secret removal needs all three steps.
- `VACUUM INTO` did not renumber rows in a small test. SQLite's documentation still
  says `VACUUM` [may change them](https://sqlite.org/lang_vacuum.html) without an
  explicit `INTEGER PRIMARY KEY`, so acm must not depend on implicit row IDs.

### Options considered

| Option | Result |
|---|---|
| External content on `messages` | Rejected: depends on the implicit row ID, and a changed row without its exact old text corrupts the index |
| External content through a view with a document ID | Works, but keeps the same update hazard; secret removal changes rows |
| Rebuild `messages` with an integer key | Rejected: rewrites the whole table |
| **Contentless-delete with a document-ID table** | **Recommended:** deletes by ID, never needs the old text |

## Known limits

- Storage timings are synthetic and warm. Nothing was measured at 7 GB.
- The papers test other harnesses. The continuity result comes from one case.
- No live database was opened, and no host was run to confirm hook behaviour.
