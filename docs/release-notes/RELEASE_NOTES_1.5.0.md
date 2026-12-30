# [1.5.0] Release Notes - 2026-12-29

WARNING: Earlier versions stored secrets from tool output in clear text when they
stood inside escaped JSON. After the upgrade, run `acm scrub` on every existing
database, and rotate each credential that an agent could have seen.

Follow [Upgrade from acm 1.4 or earlier](../upgrading.md) for an existing
installation. The order of the steps matters.

## Breaking changes

- **Storage.** After the storage upgrade of a database, acm 1.4 and earlier cannot
  use it. The hooks of Claude Code, Codex and Antigravity advance that upgrade too.
  Update every installed copy of acm first.
- **Database location.** All linked worktrees of a repository share the database of
  the main checkout, and `acm` no longer looks above a repository. Run `acm rehome` to
  move conversations that earlier versions stored elsewhere.
- **Prune.** `acm prune --apply` selects by inactivity. `--require-expanded` also
  keeps conversations with a never-expanded summary, as before.
- **Exit status.** Wrong usage exits 2. `acm hook` exits 0 when it fails, and
  `acm doctor` reports the failure.
- **Policy files.** All `.acm-policy.toml` files from the session directory up to
  `$HOME` apply together. The most restrictive combination wins.

## Highlights

- **Redaction** covers nested JSON, about 50 more token formats, YAML blocks,
  kubeconfig keys, command arguments, titles and IDs. `acm scrub` applies the same
  rules to stored data.
- **Recovery after compaction.** On Claude Code, Codex and OpenCode, the agent
  receives a short verbatim block with its latest request, its own recent statements
  and its last tool calls. Antigravity has no compaction event.
- **Automatic recall** injects at most three relevant statements, and nothing that is
  live, repeated or tool output.
- **Turn order.** Assistant text precedes the tool call that follows it, on all four
  hosts. Scheduled tasks and background reports are labelled as automation.
- **Summaries** are verbatim extracts that keep a prohibition with its list.
  `acm compact --upgrade` improves existing ones.
- **Storage** holds message text once. A synthetic 1.85 GB database became 855 MB.
- **Releases** have signed provenance and an SBOM. See
  [Verify a release](../../SECURITY.md#verify-a-release).

## Recall finds fewer facts, with far less noise

On the held-out sessions of the [recall evaluation](../recall-evaluation.md), 11 of 14
injected items were useful, against 17 of 152 in 1.4.0. It found 14 of 27 needed facts,
against 18. `acm grep` still searches everything, including tool output.

## Known limits

- Redaction does not recognize a password in ordinary prose.
- Labels in summaries recognize only English.
- No test covers a real Windows machine, or a complete storage upgrade at 7 GB.

See the [changelog](../../CHANGELOG.md#150---2026-12-29) for every change.
