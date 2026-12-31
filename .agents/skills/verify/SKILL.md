---
name: verify
description: Prove a change to acm by driving the built binary as a host agent does, with real hook payloads, a temporary home and a temporary database. Use before a commit that changes behavior, when asked to verify acm, or to reproduce a bug from a user's side. Tests alone are not this proof.
---

# Verify acm

`make verify` proves the code. This skill proves the program: the binary that a host starts, its exit code, its output and the files that it leaves.

## Safety rules

- Never use a real `.acm/` directory, a real home directory or a real model CLI. The Live Data section of `AGENTS.md` applies to every command here.
- Never put a real secret into a payload. Use a value that is obviously fake.

## 1. Run the driver

```bash
EVIDENCE_DIR="$(mktemp -d)" make verify-runtime
```

It builds acm, creates its own `HOME` and database, sends the payloads, and deletes the database at the end. The evidence stays. Each line is `PASS` or `FAIL`, the check, and its evidence file. Exit 1 means that a check failed. Exit 2 means that nothing was proven.

## 2. Drive the change itself

The driver covers the invariants of `AGENTS.md`. It does not know your change. Find the row of your change and drive it too:

| Feature | How a user reaches it | How to drive it | What proves it |
|---|---|---|---|
| capture and recall | a prompt in the host | `acm hook --agent <host> --event UserPromptSubmit` | a second session gets the statement in `additionalContext` |
| recovery | the host compacts | the events `PreCompact`, `PostCompact`, `SessionStart` with source `compact`, in both orders | the block holds the latest human request word for word |
| compaction | a long session | `acm ingest`, then `acm compact --model-context-tokens 20000` | the text leaves `window --json`, and `expand --messages --json` returns all of it |
| redaction | a secret in any payload field | a hook payload with a fake secret | no file under the temporary folder holds it |
| installation | `acm init <host> --global` | with `HOME` set to a temporary folder, twice | the second run changes nothing, and foreign entries are still there |
| OpenCode plugin | the plugin calls acm | the replay tests, which need `bun` | the tests ran and were not skipped |

- State the effect on each of the four hosts. Drive each host whose payload differs.
- The text output of `window` and `expand` is shortened. Only `--json` proves that text is present or absent.
- Drive one wrong input too: a broken payload, an unknown field, or a database that cannot be opened.

## 3. Compare with the base

For a bug fix, show the failure first. Build the base commit in a second worktree and run the same driver or command with `ACM_BIN=<that binary>`. A check that passes on both sides proves nothing about the fix.

When you add a check to the driver, break the code in a scratch copy and confirm that the check fails.

## Report

Give a table with the claim, the command, the result on the base, the result on the change and the evidence file. Then list what you did not verify and why. Never leave that list out. Write "none" if it is empty.
