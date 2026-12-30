# Architecture

`acm` is a local-first context manager for AI coding agents. It keeps a complete
record of every privacy-policy-permitted conversation and presents the agent
with a compacted, fully recoverable view of retained history. The design follows the
[Lossless Context Management](https://papers.voltropy.com/LCM) model: context
management is handled by a deterministic engine rather than left to the model,
with a guarantee that every original message remains retrievable.

## Design goals

- **Lossless after policy.** Retained canonical messages are never destroyed.
  Summaries are derived; excluded data is intentionally absent and recognized
  secrets are replaced before the canonical source is created. Explicit
  backup-first retention is the documented destructive exception.
- **Local and zero-infrastructure.** One binary, an embedded SQLite database per
  project, no service, no network listener.
- **Deterministic.** Compaction is engine-owned and reproducible. Summarization
  has a deterministic default and a guaranteed-terminating fallback.
- **Universal.** A single core serves multiple host agents through thin adapters.

## Two tiers

**1. Universal core** — the engine in the `acm` binary, backed by
`<project>/.acm/acm.db`. Identical across every agent. It owns the lossless
store, the summary DAG, compaction, retrieval, and batch processing.

**2. Per-agent adapters** — thin integration layers. They capture messages from
each agent and inject recalled context. The degree of control varies by what each
agent exposes: OpenCode permits deterministic ownership of the active window;
Claude Code, Codex, and Antigravity are augmented alongside their own context handling.

## Components

### Lossless store

Every permitted message is filtered and redacted before it reaches the
`messages` table or FTS. The resulting canonical message is retained before any compaction.
Rows are ordered by `seq`, which follows host event time. A late row can shift
later rows, but never a row that a summary covers.
Each message carries an identity hash derived from its source event ID, its raw
hook payload, or finally its role and content for direct imports with neither.
This makes source-event replay a no-op without collapsing equal text from two
different hook events. A conversation is keyed by `(agent, session id)` with a
derived ID, making ingestion idempotent without read-back. Full-text search
(SQLite FTS5) indexes all message content; see [Search storage](#search-storage).

### Summary DAG

As the active context grows, older spans are compacted into **summary nodes**
forming a directed acyclic graph:

- **Leaf summaries** (depth 0) cover spans of raw messages.
- **Condensed summaries** (depth ≥ 1) cover lower summaries, so the history gains
  a multi-resolution structure.

Every node records **lossless pointers** — `summary_messages` links a leaf to its
source messages; `summary_parents` links a condensed node to its children — so any
node can be walked back to the verbatim originals.

A node's ID derives from its sources, not from its text. The text can therefore
be regenerated in place without breaking a pointer. Every node records what
produced it: `summarizer`, `model`, and `quality`, an ordered rank of 0 unknown,
1 truncated preview, 2 extractive, and 3 model. Nodes from releases before this
record are ranked 1 when their fixed header identifies the earlier deterministic
summarizer, and 0 otherwise, because they may be model summaries.

The project policy redacts every summary, and every description of an offloaded
file, after it is built and before it is stored. A summary can join a name and a
value that stand apart in a message, and so form a credential that no message shows.
This applies to the offline summarizer, to a model, and to the truncation fallback.

### Compaction loop

Compaction is governed by a two-threshold token budget over the active window:

1. Below the soft threshold, nothing happens — the store is a passive log with no
   overhead.
2. Above it, the oldest compactible span (outside the protected fresh tail) is
   folded into a leaf summary and replaced in the window by a pointer.
3. When enough same-depth summaries accumulate, they are condensed into a
   higher-depth node.

The most recent messages (the **fresh tail**) are never compacted.
OpenCode's owning adapter invokes the same bounded loop before each prompt even
below the soft threshold, folding every eligible older message so the outgoing
array can be represented by summary roots plus the protected raw tail. Claude
Code, Codex, and Antigravity retain the threshold-triggered behavior because
their hooks cannot replace the host message array.

The budget defaults to a 200,000-token window. `engine.Config.ForSession` accepts
the window a host reports for one session:

| Host | Who owns the window | Effect of a reported window |
|---|---|---|
| OpenCode | acm | It would become the budget. The plugin does not report one yet. |
| Claude Code, Codex, Antigravity | the host | A smaller window lowers the budget. A larger one changes nothing. |

On a host-owned window a larger budget would only delay the summaries that recall
and carry-over read. It could not give the host more context, because the host
never sends acm's window. A smaller budget does help: summaries then exist before
the host discards the turns.

A window pass reads metadata in one read transaction and loads message text only for the
spans it folds. A pass that changes nothing writes nothing.

A capture can store a row while a pass is summarizing. If the row falls inside a
summarized span, the summary does not cover it. When the pass stores its window, it
adds every such row in its place, in the same transaction, so the row stays visible. A
stored window that lists a message twice, or that lists one a summary covers, is
repaired by the next pass.

### Summaries

Compaction is lossy for the reader even when the store is lossless, so the
summarizer decides what an agent believes about its own past. Three findings shape
it:

- CliffCompaction ([arXiv 2609.26779](https://arxiv.org/abs/2609.26779)) truncates
  or drops content, "never rephrasing or rewriting it", and never compacts a
  compaction.
- The Compaction Cliff ([arXiv 2608.22752](https://arxiv.org/abs/2608.22752))
  shows safety rules eroding when every kind of content is compressed alike, and
  keeps rules verbatim through type-specific retention.
- CompAct-Bench ([arXiv 2611.25673](https://arxiv.org/abs/2611.25673)) finds
  failures from distorted task state, such as an unresolved hypothesis that is
  recorded as established.

**The deterministic summarizer is extractive.** It splits original messages into
statements and selects whole statements for the token target. Every line is a
verbatim piece of a message, apart from line breaks, with a label for who said it and what it is, for
example `user directive`, `assistant question`, `assistant unresolved`, or
`tool Bash error`. Doubt wins over certainty: a question or a hedged claim is
never labeled as a decision. Statements are kept in this order: user directives
and whole user messages, questions, softer user instructions, unresolved points, tool errors, decisions,
other user requests, tool calls, other assistant text. Each kind has a share of
the budget, so no kind crowds out the rest. Tool output is replaced by its size in
lines and characters, next to the command and its first error lines. The last line
counts what was left out.

**A user message that could contradict itself is not taken apart.** A prohibition
without its list says the opposite, and no word list recognizes every way to forbid,
limit, or take back something. The summarizer therefore lifts single statements out of
a user message only when it finds none of these signals:

- a negation, prohibition, exception, retraction, or judgement such as "wrong";
- text that can govern other text by its position: words before a colon, a heading, a
  quotation, or prose next to a list or code block;
- a line or sentence without a known English word, or a letter of another script.

Otherwise the message stays one block under the plain label `user`, never as a
`directive`. It is kept whole when it fits. **The other labels recognize only
English.** A rule in another language is kept as part of such a block.

When such a message does not fit, its start, its end, and excerpts are kept in source
order, with a marker such as `[cut: 812 chars missing]` at every gap. An excerpt holds a
paragraph with a rule or limit, its complete list, the heading or lead-in before it, a
prohibition it stands under, and the paragraph after it. A following paragraph of more
than 320 characters is shown only up to about 160 characters. An excerpt that does not
fit is left out as a whole. Every passage that may be a retraction is always shown; when
those do not fit, no excerpt is shown. A passage in an unknown language counts as a
possible retraction. Long messages share the budget equally, and short ones pass on what
they do not need.

What is cut is still found by `acm grep` and `acm expand`. A gap remains where prose
governs other prose without any signal, for example "Ideas that broke production.
Restart the host.".

In all other messages, also those of the assistant, dependent text is grouped by
heuristics: a list with its lead-in, wrapped lines, a sentence with the one that limits
it, a question with its answer, and code or a quotation with its introduction.

What the user said is listed in the order it was said, because a later message can take
back an earlier one. A repeated statement keeps its last place, and rules and decisions
are selected newest first. When not everything fits, a statement may use a third of the
budget; a longer one is cut with a marker before its text. An assistant's list that is
judged only by the sentence after it is never cut, but left out and counted.

A user-role message with origin `automation` (a scheduled task, a background report,
or another session) is labeled `automation` and reduced to one line. Its rules and
questions are not read as the user's, and a model sees only that line. An `unknown`
origin is treated like a person's message. A statement from a subagent names it, for
example `assistant decision (subagent a1b2)`. [Integrations](integrations.md)
lists where each host's origin and subagent id come from.

Limits: the labels come from English cue words. A rule stated as a plain fact is kept
as ordinary text and has no priority. The Compaction
Cliff paper reports the same weakness for pattern-based classifiers. Directives
that exceed the budget are left out and counted. acm has not measured downstream
task success; the papers' results are not claims about acm.

**Condensed nodes are built from original messages**, at every depth, never from
the text of their child summaries. An omission or an error in one level is
therefore not carried into the next. For a model call, sources above about 48,000
tokens are first reduced to verbatim extracts of the originals. Unlike
CliffCompaction, acm does not discard earlier nodes: LCM requires the full
hierarchy with pointers to the originals.

**A model summary** (`--summarizer claude` or `codex`) must quote rules, name the
speaker, and keep open points open. Afterwards acm checks which user directives are
missing verbatim and appends them within a small budget.

Each summary is produced under LCM's escalating size guard, so it is smaller than
what it replaces:

1. **Normal** — summarize to the target size.
2. **Aggressive** — retry at half the target.
3. **Deterministic truncation** — needs no model and always ends. For a source of
   only a few tokens the result can still be larger than the source.

When the requested summarizer fails, the deterministic one takes over. After three
failures in a row the model is not called again in that run. The command reports how
often the fallback was used and why, and the node records what really produced it.

### Upgrading summaries

A normal run never rebuilds an existing node, and the end-of-turn hook builds
deterministic nodes first. `acm compact --upgrade` regenerates existing nodes from
their original messages. The ID, coverage, and edges stay. The text, provenance,
and search entry change in one transaction. Only a strictly higher quality replaces
a node, so a deterministic summary never replaces a model summary. A node of
unknown origin is replaced only by a model. Before an offline upgrade, acm compares such
a node with its sources. If the text is an exact copy of their start, acm 1.4 or earlier
made it by truncation, and it gets rank 1. A failed call leaves the node as it was. One run tries a limited number of nodes, stops after three consecutive
failures, and can be repeated until nothing remains.

### Nested agent calls

Summaries, `expand-query --synthesize`, and `acm map` can start the host's own CLI.
Every such call shares one set of isolation flags. Without them the nested session
would fire acm's global hooks and be captured as a new conversation.

| Host | Isolation |
|---|---|
| Claude Code | `--safe-mode`, `--strict-mcp-config` with no servers, `--disable-slash-commands`, `--no-session-persistence`, and no tools (read-only tools for `claude-agent`) |
| Codex | `--sandbox read-only`, `--ephemeral`, `--ignore-user-config`, `--ignore-rules`, `--disable hooks` |

`codex exec --help` describes `--ignore-user-config` as skipping `config.toml`; acm's
Codex hooks are in `hooks.json`, hence `--disable hooks`. Hooks that an administrator
sets through managed Claude Code policy still run. Prompts go to stdin, not into the
process list. Single-response calls run in an empty temporary directory, with a time
limit and an 8 MiB output limit; more output is an error. A failure is reported with
the exit status and at most 200 characters of the last stderr line. The line is
withheld when it repeats part of the prompt, because Codex echoes the prompt there. OpenCode and Antigravity
have no nested summarizer.

### Large-file offload

Message content above a token threshold is written to disk under `.acm/files/`,
recorded in `large_files` with a compact exploration summary, and represented in
the working context by that summary rather than the full payload. Exploration
summaries are type-aware: JSON, CSV/TSV, SQL, and source code get a
deterministic schema- or structure-level description with no model call
(recorded in the row's `extractor` column and shown by `acm describe`);
unstructured content goes to the configured summarizer. A message is offloaded
once, and every later summary over it uses the recorded file.
The verbatim content remains recoverable both from the store and from the
on-disk file.

### Retrieval

The agent recovers detail through its normal shell tool:

- `acm grep` — full-text or substring search across the entire history,
  including summary content (compacted spans stay findable).
- `acm expand` — reverse compaction: a summary's direct sources, or a full walk
  down to every verbatim message.
- `acm describe` — metadata and content for any message, summary, or offloaded
  file.

The prompt hook can also add earlier statements to a new turn. Its normal result is
nothing. It runs after the capture, searches messages and summaries but no tool
output, and leaves out what the host still shows. A candidate needs two matching
words with enough weight, or one rare identifier. At most three statements and 1,500
characters are injected, and `recall_injections` keeps a context window from getting
the same one twice. A failure is recorded and costs only the recall. See
[Recall evaluation](recall-evaluation.md#rules-and-constants) for the rules and the
measured result.

`acm window` renders ACM's persisted, synthetic active view. OpenCode's message
transform applies that view to the outgoing prompt and injects automatic recall.
The Claude Code, Codex, and Antigravity adapters cannot replace the host's live message array,
so the view is diagnostic on those hosts; they receive supplemental recall.

### Off-context batch processing (`acm map`)

For bulk work over large datasets, `acm map` validates and streams a JSONL file,
processes each item independently through a bounded worker pool with validated
retries, and spools synced per-item state to disk. Successful runs assemble the
states in input order and publish the output with a same-directory rename only
after it has been flushed and synced. Interrupted runs leave their state for a
compatible restart, which skips completed and terminally failed items. The
dataset never enters the agent's context window, and in-memory work is bounded
by worker concurrency rather than item count.

Single-response processors call a headless model once per attempt. The
`claude-agent` and `codex-agent` processors instead consume each host's JSONL
event stream while a tool-using session runs under host read-only controls. ACM
counts turns and tool starts, applies an item deadline, bounds event bytes and
count, and kills the process group when a limit is crossed. Both modes use the
same persisted `pending`/`running`/`completed`/`failed` item contract.

Optional JSON Schema output validation is compiled offline before the run. The
schema hash forms part of the resume identity, and validation errors enter the
same bounded feedback/retry path as processor errors.

## Data model

| Table | Purpose |
|-------|---------|
| `conversations` | One row per agent session (keyed by agent + session id) |
| `messages` | Verbatim message store |
| `message_meta` | Origin, subagent, turn, and event time, for messages that have any |
| `message_aliases` | Second source ids of messages that a host reported twice |
| `transcript_cursors` | How far each host transcript has been read |
| `message_docs` | A stable integer ID for each message, and which index holds it |
| `messages_fts_talk` | Full-text index over user, assistant and system messages |
| `messages_fts_tool` | Full-text index over tool messages |
| `messages_fts` | The former full-text index. It exists only until the storage upgrade |
| `summaries` | Summary DAG nodes (leaf and condensed) |
| `summary_meta` | What produced each summary, its quality, and failed upgrades |
| `summary_messages` | Lossless pointers: leaf → source messages |
| `summary_parents` | DAG edges: condensed → child summaries |
| `summaries_fts` | Full-text index over summary content |
| `context_items` | The ordered active window (messages + summary pointers) |
| `large_files` | Offloaded payloads with exploration summaries |
| `conversation_pins` | Conversations that `acm prune` never deletes |
| `summary_expansions` | When each summary was last expanded, which `acm prune` counts as use |
| `host_compactions` | One row for each compaction that a host ran, with its redacted summary |
| `recall_injections` | Which stored items recall or a recovery block showed, per compaction |
| `meta` | State of the storage upgrade |

Schema is managed with embedded, ordered migrations applied automatically when the
database is opened.

The first command after an update runs them, and that is often a hook. A migration must
therefore not read the history. SQLite checks every row of a STRICT table on `ALTER TABLE
ADD COLUMN`, and a new index on `messages` reads every row. New facts about a message
go into `message_meta`, where a missing row means origin `unknown` and no other metadata.
The provenance of a summary is in `summary_meta`; without a row it is derived from the
text. A test rejects migrations that would scan `messages` or `summaries`.

## Search storage

`messages.content` is the only copy of the text of a message.

- **Contentless indexes.** `messages_fts_talk` and `messages_fts_tool` are FTS5 tables
  with `content=''` and `contentless_delete=1`
  ([FTS5, section 4.4.2](https://sqlite.org/fts5.html)). They hold terms and positions.
  Tool output is most of the text but rarely what a prompt asks for, so it has its own
  index, and a conversation-only search does not read it.
- **Document IDs.** The indexes refer to `message_docs.docid`. `messages` has a TEXT
  primary key, and [VACUUM](https://sqlite.org/lang_vacuum.html) "may change the
  ROWIDs" of such a table.
- **Triggers.** Triggers on `messages` and `message_docs` index, reindex and unindex the
  text. This covers cascades, relocated rows, a scrub, and writes of an older acm.
- **Ranking.** Each index orders by `rank` and applies the limit before a message is
  loaded. `acm grep` merges both result lists by reciprocal rank, because bm25 values of
  two indexes are not comparable. Go code builds the snippets.
- **Payloads.** `messages.raw` keeps the hook payload without the fields that `content`
  holds verbatim, and names them in `_acm_omitted`. The identity hash is computed from
  the complete redacted payload first, so a replayed event is still recognized. A field
  that differs from `content`, for example after redaction, stays. A payload that acm
  cannot parse stays unchanged.

`summaries_fts` keeps its own copy of the text. Summaries are a small part of a
database, and a change would add a second migration for little space.

### Storage upgrade

Databases from acm 1.4 and earlier hold message text three times. The migration only
creates empty tables, so it does not depend on the size of the history. A database
without messages gets the new layout at once. Otherwise the upgrade runs in steps, each
in one short transaction that also stores the progress:

| Stage | Work | Searches read |
|---|---|---|
| index | add old messages to the new indexes, and label old background-task reports as `automation` | `messages_fts` |
| switch | compare the counts, drop `messages_fts`, set its text and terms aside | the new indexes |
| retire | delete the text and terms of the old index in parts | the new indexes |
| payload | reduce the stored payloads | the new indexes |

`acm storage upgrade` runs all stages, pauses between steps so that hooks get the lock,
and continues after an interruption. The hook that ends a turn does one step of at most
100 messages and skips it when the database is busy. Claude Code, Codex and Antigravity
have such a hook. The OpenCode plugin has none, so an OpenCode-only project needs the
command. `acm doctor` reports the state. New messages go to the new indexes in every
stage, and also to `messages_fts` before the switch.

The file does not shrink by itself; acm reuses the free pages.
`acm storage upgrade --reclaim` runs VACUUM, which locks the database for its whole
duration.

**Older versions.** Before the switch, acm 1.4 can use the database, and the triggers
index its messages. After the switch its capture fails with `no such table:
messages_fts`. The transaction rolls back, so nothing is damaged, but that message is
not stored. Update every installed copy of acm before the upgrade. A database without
messages switches when the new version first opens it.
[Upgrading](upgrading.md) has the complete procedure.

**Erasing text.** Deleting an index row leaves its terms in the index until a merge, and
FTS5 does not support `secure-delete` on contentless-delete tables. `acm scrub --apply`
therefore merges every index completely, removes what is left of the old one, and runs
VACUUM.

## Storage and concurrency

The database is pure-Go SQLite (`modernc.org/sqlite`), so the binary builds
statically with no C toolchain. SQLite is single-writer; within a process the
connection pool is capped at one connection, and every transaction begins as
`BEGIN IMMEDIATE` so concurrent acm processes (agent hooks routinely fire in
parallel) queue on the busy timeout instead of failing a deferred read-to-write
upgrade. Concurrent capture is therefore lossless across processes, which is
covered by a dedicated regression test.
