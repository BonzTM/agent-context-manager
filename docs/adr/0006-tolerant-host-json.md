# 6. Decode host JSON tolerantly and acm-owned JSON strictly

- Status: Accepted
- Date: 2026-12-29

## Context

Handbook
[ADR 0004](https://github.com/BonzTM/coding-handbook/blob/main/golang/decisions/0004-strict-json-v2.md)
uses `encoding/json/v2` for every body that a service reads or writes, and its
server rejects unknown members. The reason is an ambiguous request: a gateway
and the service can read different values from it.

`acm` is not a server. Most of its JSON comes from host agents that change their
payloads without notice. A rejected hook payload is a message that is lost, and
losing no message is the main promise of `acm`.

The two packages differ on these inputs (observed with Go 1.27.5):

| Input | `encoding/json` | `encoding/json/v2` defaults |
|---|---|---|
| duplicate member | keeps the last value | error |
| invalid UTF-8 or a lone surrogate | replaces it with U+FFFD | error |
| member name in another case | matches | does not match |
| unknown member | ignores it | ignores it |

Tool output can contain bytes that are not valid UTF-8, or text that was cut in
the middle of a surrogate pair. With the v2 defaults, one such character rejects
the complete payload.

## Decision

We choose the decoder by the owner of the format.

**Tolerant: formats that a host owns.** Keep `encoding/json`. This covers hook
payloads and transcripts (`internal/agents`), host event streams
(`internal/agentmap`), payloads read again from storage (`internal/cli`,
`internal/privacy`), and content digests (`internal/explore`). Unknown members,
duplicates and damaged text must not stop capture. After decoding, validate the
fields that `acm` uses.

**Strict about duplicates: host configuration that acm rewrites.**
A file with a duplicate member has no single meaning, and a map keeps only one
of the two. `internal/install` decodes with `encoding/json/v2`, refuses such a
file and leaves it unchanged. It then inserts acm's entries into the text and
never encodes the file again. Encoding would reorder the members, round large
numbers and change the layout. Unknown members belong to the host and stay.

**Strict: the state of `acm map`.** The manifest and the item state use
`encoding/json/v2` with `RejectUnknownMembers(true)`. A file that this version
does not understand must not resume. The output inside an item state is a value
of the model, so its own duplicates and damaged text stay allowed.

**Strict about duplicates, with a warning for unknown members: `acm ingest`.**
Its main client is the installed OpenCode plugin, which can be older or newer
than the binary. The plugin ignores the exit code and stderr, so an error for an
unknown member would lose every message without a sign. `acm` stores the message
and writes a warning that names the member, such as a misspelled `external_id`.
Invalid UTF-8 is replaced with U+FFFD, because OpenCode tool output can hold it.
A duplicate member is an error. `JSON.stringify` in the plugin never writes one.

**`acm opencode-context` stays tolerant.** The plugin is ours, but an installed
plugin can be older or newer than the binary, and its content comes from
OpenCode.

## Consequences

- A host can add or repeat a field without a loss of capture.
- An ambiguous host payload is read with the last value. That is acceptable,
  because no authorization decision depends on it.
- `acm ingest` now rejects duplicate members, and member names are
  case-sensitive.
- `acm init --global` refuses a file whose `hooks`, `permissions` or `acm` member
  has an unexpected type. Before, it replaced the member.
- Review this decision when a host publishes a versioned schema.

## Alternatives considered

- **v2 everywhere, as in the handbook:** it turns a damaged character into a
  lost message.
- **v2 with `AllowDuplicateNames`, `AllowInvalidUTF8` and
  `MatchCaseInsensitiveNames`:** it restores the tolerant behavior with more
  code and no gain.
- **`RejectUnknownMembers(true)` for `acm ingest`:** a newer plugin with one new
  member would lose all capture.
- **`encoding/json` everywhere:** it keeps the silent loss in host configuration
  and in `acm ingest`.
