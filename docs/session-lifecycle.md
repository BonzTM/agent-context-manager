# Session lifecycle

## Capture modes

`.acm-policy.toml` supports two no-storage session modes:

```toml
ignore_sessions = ["healthcheck-*", "throwaway-*"]
stateless_sessions = ["review-only-*"]
```

Ignored sessions receive neither automatic recall nor writes. Stateless sessions
receive automatic recall and drill-down but create no conversation/message rows.
If patterns overlap, ignore wins. The older `exclude_sessions` key remains a
compatibility alias for `stateless_sessions`.

## Backfill

`acm backfill` adds assistant text that is in a host transcript and not in the
database. It is a dry run without `--apply`. You can repeat it.

- **Order.** With `--apply`, it sorts all messages that no summary covers by time: the
  time of the host, else the capture time. Recovered text that is older than the
  summarized part goes directly after that part, because a summary records a range.
  A conversation in the wrong order is therefore repaired only while no summary covers
  it. Run a backfill before `acm compact`.
- **Answers of earlier versions.** The backfill of 1.3 and 1.4 could store an answer
  under an ID that no transcript contains, and without its time. A backfill matches such
  an answer by its text, and then stores the time. It does so only if all transcripts of
  the conversation are available, no transcript names the ID, and the row has no known
  turn. Otherwise both messages stay, because two turns can end with the same words.

## Pins

`acm pin <conversation-id>` permanently exempts a conversation from retention
pruning. Carry-over pins its source automatically because the target seed
contains resolvable `sum_` pointers into that source.

## Retention pruning

WARNING: `acm prune --apply` permanently removes the verbatim messages, summaries,
search entries, and offloaded files of every eligible conversation. `acm grep`,
`expand`, `describe`, and recall cannot find them afterwards. Only the backup keeps
the messages and summaries. The backup does not contain the offloaded files, but it
contains the full text they were written from.

`acm prune` and `acm rehome` delete an offloaded file only when it is a regular file
at exactly `files/<conversation-id>/<message-id>.txt` beside the database. They
leave any other recorded file alone and count it as `kept_files` in the output.

`acm prune` is dry-run by default and selects conversations inactive for 30 days:

```sh
acm prune
acm prune --older-than 2160h
acm prune --older-than 720h --apply
```

A conversation is active when it received a message, or when one of its summaries
was expanded, within `--older-than`. The plan prints one status per conversation and
then the number of messages and summaries that would be lost:

| Status | Meaning |
|---|---|
| `eligible` | Inactive and not pinned. `--apply` deletes it. |
| `pinned` | Kept. No flag overrides a pin. |
| `in-use` | Kept, because a summary was expanded within `--older-than`. |
| `unexpanded` | Kept. Only with `--require-expanded`, and only when it is not `in-use`. |

`--require-expanded` adds a condition: a conversation with any summary that was never
expanded is kept as well. `--force` ignores expansion state in both modes.
[ADR 10](adr/0010-inactivity-based-retention.md) records why the default changed.

A conversation that receives a message or a pin, or whose summary is expanded, while the
backup is written is kept. With `--force` an expansion does not count.

Apply mode creates an owner-only `pre-prune-*.db` snapshot through SQLite
`VACUUM INTO`, reopens it, and requires integrity/FTS parity before beginning the
bounded delete transaction. It removes summary FTS rows explicitly,
then relies on foreign-key cascades for the conversation DAG and on triggers for the
message indexes. Offloaded files are
removed after commit; a cleanup error names the verified backup needed for
rollback.

To roll back, stop commands/hooks using the project, preserve the failed
`.acm/acm.db`, replace it with the reported `pre-prune-*.db`, enforce mode
`0600`, and run `acm doctor` before resuming capture. ACM has no daemon, but host
agent hooks can otherwise race a manual restore.

## Upgrading summaries

The end-of-turn hook builds deterministic summaries. To regenerate them with a model,
run:

```sh
acm compact --upgrade --summarizer claude                    # at most 50 summaries
acm compact --upgrade --summarizer codex --max-upgrades 200
acm compact --upgrade                                        # offline, replaces old previews
```

Each upgraded summary costs one or two model calls. The newest summaries go first.
The output reports `attempted`, `upgraded`, `unchanged`, and `remaining`, and a warning
counts the calls that failed. Repeat the command to continue. Summary ids stay valid.
The command exits with an error when three calls in a row fail.

acm 1.4 and earlier did not record what wrote a summary. The offline upgrade
replaces such a summary only when its text proves that acm made it: the fixed header
of the old previews, or an exact copy of the start of its sources. It reports the
others as `skipped`, because a model may have written them. Only `--summarizer
claude` or `codex` replaces those.

WARNING: With `--summarizer`, the command sends stored text to the provider of that
model. Run [`acm scrub`](security-and-privacy.md#remove-stored-secrets) first if the
database was made by acm 1.4 or earlier.

## Carry-over

Seed a new session from the deepest available summary layer:

```sh
acm carry-over <source-conversation> <target-session>
acm carry-over <source-conversation> <target-session> --agent codex --depth 1
```

The selected layer is chronological and bounded to 16 summaries by default
(maximum 64) and 60,000 rendered characters. The target receives one system
message containing summary pointers and content. Its external identity includes
the source and depth, so rerunning the command deduplicates exactly.
