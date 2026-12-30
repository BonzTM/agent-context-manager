# Recall evaluation

The [replay evaluation](#replay-evaluation) asks whether the model receives what it
needs, and nothing else. It uses host events, the real binary and a real database.
The [rules and constants](#rules-and-constants) of recall have unit tests in
`internal/agents`. Those tests say nothing about quality.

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

The current build passes all five rules on the tune split and four of five on the
held-out split. **It fails "needed facts found" on the held-out split.** The gate is
therefore not enforced. The held-out split was graded once, after the last change of
the rules, and nothing was tuned on it.

| Rule | Gate | Tune, 1.4.0 | Tune, now | Held-out, 1.4.0 | Held-out, now |
|---|---|---|---|---|---|
| Live-context duplicates | 0 | 269 | 0 | 217 | 0 |
| Repeats in one context window | 0 | 92 | 0 | 73 | 0 |
| False injections | at most 5% | 20 of 32 (62.5%) | 0 of 32 | 10 of 25 (40.0%) | 0 of 25 |
| Useful share of injected items | better than 1.4.0 | 17 of 220 (7.7%) | 17 of 25 (68.0%) | 17 of 152 (11.2%) | 11 of 14 (78.6%) |
| Needed facts found | better than 1.4.0 | 20 of 35 (57.1%) | 25 of 35 (71.4%) | 18 of 27 (66.7%) | **14 of 27 (51.9%), fails** |

"1.4.0" is build `690d250`, the recorded baseline.

Results by category, tune / held-out:

| Category | Useful items, 1.4.0 | Useful items, now | Facts found, 1.4.0 | Facts found, now |
|---|---|---|---|---|
| after_compaction | 1 of 20 / 1 of 12 | 2 of 2 / 2 of 2 | 2 of 7 / 2 of 5 | 7 of 7 / 3 of 5 |
| automation | 0 of 30 / 0 of 25 | none | – | – |
| earlier_session | 8 of 39 / 3 of 11 | 9 of 11 / 3 of 4 | 9 of 10 / 3 of 3 | 9 of 10 / 3 of 3 |
| lexical_gap | 0 of 3 / 0 of 10 | none | expected misses: 1 of 2 / 1 of 3 | 0 of 2 / 1 of 3 |
| live_context | 0 of 13 / 0 of 7 | none | – | – |
| no_need | 0 of 35 / 0 of 6 | none | – | – |
| paraphrase | 2 of 11 / 3 of 18 | 0 of 0 / 2 of 2 | 3 of 4 / 3 of 4 | 1 of 4 / 2 of 4 |
| rare_identifier | 1 of 13 / 2 of 14 | 3 of 3 / 1 of 2 | 1 of 3 / 2 of 3 | 3 of 3 / 1 of 3 |
| repeated_topic | 3 of 11 / 4 of 20 | 1 of 1 / 1 of 1 | 3 of 3 / 4 of 4 | 3 of 3 / 2 of 4 |
| resumed_session | 0 of 10 / 0 of 6 | none | 0 of 1 / 0 of 2 | 0 of 1 / 1 of 2 |
| reversed_decision | 0 of 14 / 2 of 20 | 2 of 4 / 2 of 3 | 0 of 3 / 2 of 4 | 2 of 3 / 2 of 4 |
| tool_only | 2 of 21 / 2 of 3 | 0 of 4 / none | 2 of 4 / 2 of 2 | 0 of 4 / 0 of 2 |

The current build cut no answer. It showed no replaced decision in the tune split
and one in the held-out split; 1.4.0 showed two in each.

What the numbers show:

- **Precision is the gain.** Recall no longer repeats, no longer echoes the live
  context, and stays silent when a prompt needs nothing.
- **Coverage is the cost.** On the held-out split, recall finds fewer needed facts than
  1.4.0: 14 instead of 18 of 27. A strict floor misses facts that 1.4.0 found by
  injecting five items for almost every prompt. In exchange there is far less noise:
  11 of 14 injected items are useful, and in 1.4.0 it was 17 of 152.
- **Tool output is out of reach by design.** Recall never injects it, so 4 of the 35
  and 2 of the 27 needed facts cannot be found. They stay in the count.
- **Facts after a compaction** also come from the
  [recovery block](integrations.md#recovery-after-a-host-compaction), not from recall
  alone.

Recovery evidence directly after a compaction, tune / held-out:

| Evidence | Total | The host keeps | `acm` adds |
|---|---|---|---|
| Request | 5 / 3 | 1 / 1 | 2 / 2 |
| Constraint | 5 / 3 | 1 / 1 | 2 / 2 |
| Resolution | 3 / 4 | 0 / 0 | 2 / 2 |
| Identifier | 4 / 2 | 0 / 0 | 3 / 0 |
| Failed attempt | 3 / 4 | 0 / 0 | 3 / 2 |
| Open question | 2 / 3 | 0 / 0 | 2 / 1 |

"The host keeps" follows from the synthetic summaries, so it does not measure a host.

### Latency

Time of one `UserPromptSubmit` process on a synthetic database of 517 MB with 54,038
messages, 60 prompts for each row, warm page cache, one machine:

| Prompt | p95, upgraded storage | p95, upgrade pending |
|---|---|---|
| Recall off | 5 ms | 6 ms |
| 6 words of medium frequency | 20 ms | 54 ms |
| 12 words, 6 of them very common | 21 ms | 30 ms |
| 2 rare and 3 common words | 13 ms | 32 ms |
| 6 words, session with 900 live messages | 17 ms | 40 ms |
| 12 very common words | 30 ms | 215 ms |

The last row while the upgrade is pending is over the budget of 50 ms, and the second
row is slightly over it. The old index also holds tool output, so common words have
long lists there. `acm storage upgrade` ends that state.

### The gate

The thresholds are data in `internal/recalleval/testdata/gate.json`.

- `"enforce": false` records the result. It is the current value, because the
  held-out split fails one rule. The test then **expects the gate to fail**.
- A build that passes the gate fails the test with an instruction to set
  `"enforce": true`. That is the only switch.
- With `"enforce": true` each failed rule fails `make verify`.
- "Better" compares with `testdata/baseline.json`. Do not record a new baseline to
  pass the gate. Silence does not pass: without items there is no useful share.

Each run also grades an oracle that knows the labels. The oracle must pass, which
proves that the corpus permits a perfect result.

### The ratchet

`internal/recalleval/testdata/ratchet.json` records what the present build reached on
both splits. `make verify` fails when a build is worse on one of the five measures of
the gate, also while the gate is not enforced.

**The ratchet protects a result. It is not a pass of the gate**, and it does not say
that the result is good. The held-out record holds the 14 of 27 facts that fail the
gate.

- For the held-out split, a failure names only the measure.
- When a change improves a measure, raise the record in the same change. Never lower
  it to make a build pass.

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
5. Record the new corpus digests and results in `ratchet.json`.
6. Update the tables in this document.

### Limits

- **All data is synthetic.** Generated filler turns are more uniform than real work.
  Use the results to compare builds, not to predict the experience of a user.
- **The categories are small.** A category with three prompts shows a defect, not a
  rate.
- **The clock is real.** The replay starts the released program, which always uses the
  system clock. Every message is therefore minutes old at most, and the age part of
  the ranking is constant. To test age, `internal/cli` needs an exported entry point
  that accepts a `core.Clock`, for a program that only the test builds.
- No model reads the text. The evaluation measures what arrives, not what helps.

## Rules and constants

Recall works in this order. Any step can end with "inject nothing".

1. Skip a prompt of automation, a prompt of a subagent, and a prompt with fewer than
   two search terms and no identifier.
2. Search what people and models said. Leave out tool output and everything the
   [host still shows](integrations.md#automatic-recall).
3. Drop text that consists of questions only. It repeats the words of the prompt and
   holds no answer.
4. Take the passage of each message that matches best. The score belongs to the text
   that is shown, so a long message has no advantage.
5. Apply the relevance floor. Then rank by the matched share of the term weight.
6. Drop a statement when the user said something later that matches the same words.
   Drop repeats, copies, and a summary together with its own source.
7. Inject the rest, oldest first.

The term weight is the inverse document frequency of BM25. Words are whole tokens of
the full-text index, without case and Latin accents.

The constants were tuned on the tune split only. "Facts" and "useful" are results on
that split with one change; the build itself has 25 facts and 17 of 25 useful items.

| Constant | Value | Reason |
|---|---|---|
| `minRecallCoverage` | 0.45 | 0.40: 24 facts, 16 of 28 useful. 0.50: 22 facts, 14 of 20 |
| `minRecallTerms` | 2 | One common word proves nothing. One term gives 26 facts, but in a large history it matches almost anything |
| `absentFactor` | 0.5 | A word that the history lacks can be another name for a known subject. 1.0: 21 facts. 0.35: 24 facts |
| question focus | on | The sentences around a question describe the work. Without it: 23 facts |
| `relativeFloor` | 0.5 | 0.7: 23 facts. 0.4: no change |
| `maxRareMessages` | 3 | From the specification; the tune split does not test it |
| `MaxRecallItems` | 3 | 2: 24 facts. 5: no new fact, one more useless item |
| `maxPassageRunes` | 350 | Three passages, their commands and the wrapper fit into 1,500 characters. 250 and 600 give the same result |
| superseding | later user statement | Off: 2 replaced decisions are shown. Any role: 24 facts, because a remark of the assistant hides a decision |
| `automationFactor` | 0.5 | From the specification. An automated message needs 90% of the weight, and only counts when nobody else said anything |
| `conversationBonus`, `recencyBonus` | 0.05 | They only order similar matches. The replay cannot test age, see [Limits](#limits) |
| `identifierBonus` | 0.25 | An exact name goes before a match of ordinary words |
| `maxPostings` | 6,000 | It bounds the time of a search. In the 517 MB database it lowered 12 very common words from 76 ms to 30 ms (p95) |
| candidates | 40 messages, 10 summaries, 20 live | They bound the work after the search |

Two ideas were tested and rejected. Matching singular and plural forms found no new
fact. A search of the tool output for a pointer would read the largest index on each
prompt, and the pointer would not show the fact; `acm grep` finds it on request.
