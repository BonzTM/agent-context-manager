# Recall evaluation

`acm` has two checks for automatic recall. They answer different questions.

| Check | Question | Path |
|---|---|---|
| [Replay evaluation](#replay-evaluation) | Does the model receive what it needs, and nothing else? | host events, the real binary, the real database |
| [Ranking order](#ranking-order) | Does the ranking function keep its order? | hand-made candidates only |

Only the replay evaluation says something about quality.

## Replay evaluation

`internal/recalleval` replays synthetic project histories. It builds `acm`, sends
each host event to a new process on a temporary database, and scores the text that
the model would receive.

```sh
make recall-eval                         # tune split with numbers, held-out verdict only
make recall-eval RECALL_ARGS=-detail     # also each labelled prompt of the tune split
make recall-eval RECALL_ARGS=-heldout    # also the held-out numbers; see the rule below
```

`go test ./...` runs the same evaluation. It takes about 4 seconds.

### Result of the current build

Build `1.4.0 (690d250)`. The gate fails on all five rules in both splits.

| Rule | Future gate | Tune | Held-out |
|---|---|---|---|
| Live-context duplicates | 0 | 269 | 217 |
| Repeats in one context window | 0 | 92 | 73 |
| False injections | at most 5% | 20 of 32 (62.5%) | 10 of 25 (40.0%) |
| Useful share of injected items | better than the baseline | 17 of 220 (7.7%) | 17 of 152 (11.2%) |
| Needed facts found | better than the baseline | 20 of 35 (57.1%) | 18 of 27 (66.7%) |

The three policies on the same histories, as counts for tune / held-out:

| Policy | Live duplicates | Repeats | False injections | Useful items | Facts found | Characters for each prompt |
|---|---|---|---|---|---|---|
| Inject nothing | 0 / 0 | 0 / 0 | 0 / 0 | none | 0 / 0 | 0 / 0 |
| Current build | 269 / 217 | 92 / 73 | 20 / 10 | 17 / 17 | 20 / 18 | 1,370 / 1,482 |
| Recency only | 0 / 0 | 640 / 450 | 32 / 25 | 1 / 0 | 1 / 0 | 1,034 / 933 |

Results by category for the current build, tune / held-out:

| Category | Prompts | False injections | Useful items | Facts found | Cut | Live duplicates | Repeats |
|---|---|---|---|---|---|---|---|
| after_compaction | 7 / 5 | – | 1 of 20 / 1 of 12 | 2 of 7 / 2 of 5 | 0 / 0 | 0 / 0 | 3 / 0 |
| automation | 6 / 5 | 6 of 6 / 5 of 5 | 0 of 30 / 0 of 25 | – | – | 16 / 10 | 18 / 9 |
| earlier_session | 10 / 3 | – | 8 of 39 / 3 of 11 | 9 of 10 / 3 of 3 | 1 / 0 | 6 / 3 | 3 / 2 |
| lexical_gap | 2 / 3 | – | 0 of 3 / 0 of 10 | expected misses: 1 of 2 / 1 of 3 | 0 / 0 | 0 / 1 | 1 / 3 |
| live_context | 5 / 3 | 4 of 5 / 2 of 3 | 0 of 13 / 0 of 7 | – | – | 8 / 7 | 1 / 0 |
| no_need | 20 / 17 | 9 of 20 / 3 of 17 | 0 of 35 / 0 of 6 | – | – | 0 / 0 | 8 / 1 |
| paraphrase | 4 / 4 | – | 2 of 11 / 3 of 18 | 3 of 4 / 3 of 4 | 0 / 0 | 5 / 0 | 1 / 4 |
| rare_identifier | 3 / 3 | – | 1 of 13 / 2 of 14 | 1 of 3 / 2 of 3 | 2 / 0 | 0 / 1 | 1 / 1 |
| repeated_topic | 3 / 4 | – | 3 of 11 / 4 of 20 | 3 of 3 / 4 of 4 | 0 / 0 | 6 / 7 | 4 / 4 |
| resumed_session | 2 / 2 | 1 of 1 / – | 0 of 10 / 0 of 6 | 0 of 1 / 0 of 2 | 1 / 0 | 4 / 0 | 2 / 1 |
| reversed_decision | 3 / 4 | – | 0 of 14 / 2 of 20 | 0 of 3 / 2 of 4 | 1 / 2 | 1 / 0 | 0 / 0 |
| tool_only | 5 / 2 | – | 2 of 21 / 2 of 3 | 2 of 4 / 2 of 2 | 2 / 0 | 0 / 0 | 2 / 1 |
| background (no label) | 144 / 120 | – | – | – | – | 223 / 188 | 48 / 47 |

In `reversed_decision` the build showed the old decision twice in each split. One
`tool_only` prompt of the tune split is an expected miss and was not found.

Recovery evidence directly after a compaction, tune / held-out:

| Evidence | Total | The host keeps | `acm` adds |
|---|---|---|---|
| Request | 5 / 3 | 1 / 1 | 0 / 1 |
| Constraint | 5 / 3 | 1 / 1 | 0 / 0 |
| Resolution | 3 / 4 | 0 / 0 | 0 / 0 |
| Identifier | 4 / 2 | 0 / 0 | 0 / 0 |
| Failed attempt | 3 / 4 | 0 / 0 | 0 / 0 |
| Open question | 2 / 3 | 0 / 0 | 0 / 0 |

`acm` 1.4.0 ignores `PreCompact`, `PostCompact` and `SessionStart`. The one added
item comes from the context plan of OpenCode. "The host keeps" follows from the
synthetic summaries, so it does not measure a host.

The 95th percentile of the process time was 64 ms (Claude Code), 29 ms (Codex) and
9 ms (Antigravity) for a prompt, and 17 ms for an OpenCode plan. The databases are
small and several scenarios run at once. The value changed between 37 and 89 ms on
one machine, so no rule reads it. It says nothing about a 500 MB database.

What the numbers show:

- **Live context.** Recall excludes only the newest non-tool messages of the
  session (8 messages and 4,000 tokens). Older live messages and all live tool
  output come back.
- **Repeats.** Nothing remembers what was injected.
- **False injections.** Two common words are enough to inject five items. Each task
  notification does that.
- **Cut answers.** A snippet has 12 words. It often names the topic and ends before
  the answer.

### The gate

The thresholds are data in `internal/recalleval/testdata/gate.json`.

- `"enforce": false` records the result. The test then **expects the gate to fail**.
- A build that passes the gate fails the test with an instruction to set
  `"enforce": true`. That is the only switch.
- With `"enforce": true` each failed rule fails `make verify`.
- "Better" compares with `testdata/baseline.json`. Do not record a new baseline to
  pass the gate. Silence does not pass: without items there is no useful share.

Each run also grades an oracle that knows the labels. The oracle must pass, which
proves that the corpus permits a perfect result.

### Tune and held-out

- **Tune** (`testdata/tune.json`): a parcel service in Go. Use it as often as you
  want.
- **Held-out** (`testdata/heldout.json`): an observatory scheduler in Python, with
  other story shapes. Examples are two compactions in one task, a decision reversed
  within a session, and a session resumed after another one.

**Grade the held-out split once for each change, and do not tune on it.** Print its
numbers when the change is complete. Do not read its scenarios to explain a miss.
The normal output therefore shows only pass or fail for it. A test rejects a
held-out question that shares half of its search terms with a tune question.

### Labels and metrics

Each labelled prompt names the facts that it needs, the facts that are live and the
facts that must not appear. A fact is one or more phrases. The replay rejects a
label that the history contradicts.

| Metric | Meaning |
|---|---|
| Item | all injected text of one delivery that comes from one message |
| Live duplicate | an item from a message that the host still sends verbatim, or one that shows a fact labelled live |
| Repeat | an item of which at least 60% was shown before in the same context window |
| False injection | any text on a prompt that needs nothing |
| Useful item | an item that shows a needed fact |
| Fact found | the complete fact is in the first 2,500 characters of this recall, or an earlier injection in the same window shows it |
| Cut | the message of the fact was injected, but the answer is not visible |
| Expected miss | a fact that lexical search cannot find. It is outside "facts found" |

- **Matching ignores IDs and layout.** It compares runs of at least five words and
  ignores case, punctuation, highlights and JSON escapes. A one-time comparison with
  the message IDs of 1,176 injected lines found no wrong source and no false live
  duplicate. It missed 18 live duplicates, because a live and an older message
  contained the same words. The older one wins such a tie.
- **An expected miss can be found by luck**, when an earlier prompt in the same
  window injected it. That is the reason for the hits in `lexical_gap`.
- **Live duplicates in a recovery block are reported and not gated.** A hook does not
  learn which messages the host kept.
- **Unlabelled prompts** count for duplicates, repeats, characters and latency only.

### What each host does in the replay

| Host | Events | Context window |
|---|---|---|
| Claude Code | `SessionStart`, `UserPromptSubmit`, `PostToolUse`, `Stop`, `PreCompact`, `PostCompact` | Injected text stays until a compaction. The newest messages survive it |
| Codex | the same, and the `agent-turn-complete` notification | User messages survive a compaction |
| OpenCode | `acm ingest` for each message, `acm opencode-context` for each prompt and after a compaction | Injected text lasts for one request, so a repeat cannot occur. Archived messages are not live |
| Antigravity | `PreInvocation`, `PostToolUse`, `Stop` | No compaction event, so there is no recovery score. `PostToolUse` has no output |

[The host table of the comparison](research/2026-12-lcm-comparison.md#what-each-host-permits)
gives the sources. The order of `PostCompact` and `SessionStart` is not documented,
so the corpus contains both. Text over the documented limit of a host is cut as the
host cuts it. The adapter for OpenCode repeats `applyPlan` of
`internal/install/assets/opencode-acm.ts`; change both together.

### Change the corpus

1. Edit a split. Keep each fact phrase unique. Use obviously synthetic data.
2. The test now stops, because the baseline belongs to the old corpus.
3. Build the baseline version: check out `690d250` in another worktree and run
   `go build -o /tmp/acm-baseline ./cmd/acm`.
4. Record it:
   `make recall-eval RECALL_ARGS='-acm=/tmp/acm-baseline -record="1.4.0 (690d250)"'`.
5. Update the tables in this document.

### Limits

- **All data is synthetic.** Generated filler turns are more uniform than real work.
  Use the results to compare builds, not to predict the experience of a user.
- **The categories are small.** A category with three prompts shows a defect, not a
  rate.
- **The clock is real.** `internal/cli` reads an unexported `clock` variable, so a
  test in another package cannot set it. Every message is therefore minutes old at
  most, and the age part of the ranking is constant. To test age, `internal/cli`
  needs an exported entry point that accepts a `core.Clock`.
- No model reads the text. The evaluation measures what arrives, not what helps.

## Ranking order

`TestRecallCorpusBaseline` ranks the fixed candidates of
`internal/agents/testdata/recall_corpus.json` with a fixed clock and compares the
exact order. It never calls the store or the hook. Its Recall@k and MRR of 1.000
describe the fixture and are no quality result.

```sh
go test ./internal/agents -run TestRecallCorpusBaseline -count=1 -v
```

The production path is bounded:

- prompt extraction keeps at most 12 distinct salient terms;
- the default five-item recall searches at most 40 messages and 10 summaries;
- all flag values cap combined candidates at 50 and injected results at 10;
- at most two injected results can be summaries;
- each injected snippet is capped at 300 runes; and
- fresh-tail detection reads at most 4,096 small identity/token rows and excludes
  the current conversation's protected non-tool messages before ranking.

Summary candidates include both nodes referenced by the active window and
historical DAG nodes. Active status is a deterministic ranking signal, not a
search filter. Message hits show `acm describe <msg-id>` guidance; summary hits
show `acm expand <sum-id>` guidance.
