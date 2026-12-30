# Security and privacy

ACM stores retained conversation content locally. Capture input is untrusted and
may contain credentials, personal data, proprietary source, or hostile payloads.
The project policy is applied before any conversation or message row is created.

## Threat model

Owner-only (`0600`) modes protect the database, WAL/SHM sidecars, backups, and
offloaded files from ordinary access by other non-privileged local accounts.
They do not protect against:

- the same user account, malware running as that user, or a host administrator;
- raw-disk or snapshot access where the filesystem is not encrypted;
- secrets already captured by an older ACM version or before a policy change, until
  you run `acm scrub`;
- copies exported outside ACM; or
- a lost, compromised, or unencrypted host backup.

Use operating-system full-disk encryption and encrypted backup storage when
those actors are in scope. Database encryption is deferred by
[ADR 0002](adr/0002-defer-database-encryption.md); ACM does not currently manage
encryption keys or promise encrypted database pages.

## Project policy

Place `.acm-policy.toml` at the project root. A missing file uses secure default
secret redaction with no exclusions. Omitting `redact` also leaves redaction on;
only the explicit `redact = false` setting disables it.

```toml
# Secure default: true. Set false only when the storage boundary is acceptable.
redact = true

ignore_sessions = ["scratch-*"]
stateless_sessions = ["vendor-audit-*"]
exclude_tools = ["SecretRead", "PasswordManager*"]
exclude_paths = ["/private/*", "*/.env"]
exclude_content_classes = ["private-key", "personal-data"]

# Exact matched values/substrings that are known false positives.
allow_values = ["not-a-real-secret"]
```

Session, tool, and path rules use Go filepath globs. Path rules inspect bounded
structured hook fields whose names contain `path` or `file`, plus `cwd`.
Supported exclusion classes are `secrets` (any secret class), each class in the
table below, and `personal-data` (email addresses and US SSN-shaped values).
Exclusion ignores `allow_values`.

| Class | Recognizes |
|---|---|
| `private-key` | PEM and PGP private-key blocks, also truncated ones or in base64 as in a kubeconfig; private members of a JSON Web Key |
| `credential` | Values of secret-like names: `password`, `api_key`, `clientSecret`, `*_TOKEN`, `*_SECRET`, `*_PASSWORD`, `*_KEY`, also as a YAML block, XML attribute or name/value pair; every member of `passwords`, `secrets`, `credentials` and of a Kubernetes Secret; flags such as `--password X`; password arguments of common programs, such as `curl -u`, `redis-cli -a`, `docker login -p` and `setx NAME X`; SQL `IDENTIFIED BY`; `.netrc` and `.pgpass` entries; password hashes |
| `url-credential` | The password in `scheme://user:password@host`, or a token in `https://TOKEN@host` |
| `auth-header`, `bearer-token` | `Authorization` values (the scheme word stays), and bearer tokens elsewhere |
| `cookie` | `Cookie` and `Set-Cookie` values |
| `aws-key`, `github-token`, `gitlab-token`, `npm-token`, `google-api-key`, `slack-token`, `vault-token`, `ceph-key`, `jwt` | Tokens with the format of that product |
| `api-token` | Tokens of about 50 other products with a fixed prefix or form, among them Anthropic, OpenAI, Stripe, Groq, xAI, Grafana, Linear, Shopify, Atlassian, Notion, Sentry, Telegram, Discord webhooks, Azure SAS signatures and age keys. The list is in `internal/privacy/tokens.go` |

Markers such as `[REDACTED:api-token]` replace matches in message content, raw
hook JSON, tool names and conversation titles. A session or event ID that
contains a secret becomes `redacted-<digest>`, so distinct IDs stay distinct.
JSON is decoded at every nesting level, so escaped quotes and line breaks do not
hide a secret, and redacted JSON stays valid JSON. Allow values bypass a match
that contains them and should therefore contain only reviewed false positives.

Detection is a heuristic. It prefers to hide a harmless value rather than store
a likely credential, but it keeps references such as `${DB_PASSWORD}` and code
such as `password := getPassword()`. It cannot recognize a secret without a
known format or a telling name, for example a password in a prose sentence. Use
`exclude_tools` and `exclude_paths` for sources that hold secrets.

Policy files are bounded to 1 MiB and 128 rules per category. Redaction work
grows linearly with message size.
A long list, map or line is redacted to its end.

If a detector fails on a message, `acm` stores the message without its text: a
fixed placeholder replaces the content, the payload and the tool name. The role,
the order and the IDs stay. The original text is not stored and not logged. The
hook records a failure, and `acm doctor` and `acm scrub` count such messages. A
later version does not restore the text.

## Data flow guarantee

Privacy filtering runs in `core.Service.Ingest` before `EnsureConversation` and
`AppendMessage`. Consequently excluded or original secret values do not enter:

- conversation titles, tool names, or session and event IDs;
- message rows or raw payloads;
- FTS indexes;
- summary sources or generated summaries;
- offloaded large-content files; or
- database backups created after filtering.

Excluded sessions create no conversation or message rows. Operational logs and
CLI results report counts and redaction classes, never the matched values.

The summary that a host writes when it compacts can repeat anything from the
conversation. It passes the same policy before it is stored. A recovery block and a
recall block contain only stored, filtered text.

The filter runs in the shared ingest path. It is therefore the same for Claude
Code, Codex and Antigravity (`acm hook`) and for OpenCode (`acm ingest`).

Changing policy is prospective. Use `acm scrub` for secrets that are already
stored. Use dry-run-first `acm prune` when older retained data must be removed;
see [Session lifecycle](session-lifecycle.md) for pins, eligibility, verified
backups, and rollback.

## Remove stored secrets

WARNING: `acm scrub --apply` cannot be undone.

WARNING: Stop your agents before you use `--apply`. The final `VACUUM` locks the
database. A hook waits 5 seconds for the lock and then loses its message.

`--apply` refuses to start, or to begin `VACUUM`, when a message was captured in
the last 5 minutes. `--allow-active` skips this check. An idle agent cannot be
detected. All steps before `VACUUM` take short locks, so captures continue. The
output states how long the final lock lasted.

1. Run `acm scrub`. It changes no captured data and prints counts per table and
   class, never a value.
2. Add false positives to `allow_values`, and run `acm scrub` again.
   After an upgrade from acm 1.4 or earlier, run `acm rehome` first. It copies text
   and leaves the old bytes in the source. See [Upgrading](upgrading.md).
3. Make sure that the disk has free space of about twice the database size.
   SQLite needs it to rewrite the file. ACM checks this on Linux and macOS.
4. Run `acm scrub --apply`. If it stops early, run it again. It checks every
   row again, and rows that are already clean are not rewritten.
5. Delete old backups in `.acm/backups` when you no longer need them. A scrub
   does not change them, and they can still hold the secrets.
6. Rotate every credential that was stored. A scrub does not make it safe again.

Messages that another process stores during the run are checked too, before and
after `VACUUM`. If messages arrive too fast for that, the command fails and does
not report success.

If a detector fails on a stored text, a scrub leaves that text unchanged, finishes
the rest, and exits with an error. The text can then still hold secrets.

If the directory of the database has moved, a scrub looks for the offloaded files
at the new place. It warns about each recorded file that it cannot find, because
the old place can still hold the text.

ACM rewrites a file only if it is its own offloaded file: a regular file named
`files/<conversation-id>/<message-id>.txt`, next to the database or in a `.acm/`
directory, without a symbolic link below that directory. The output counts other
files that it found or that the database names, and leaves them alone. A rewritten
file keeps its mode.

A scrub covers messages, summaries, stored host summaries, titles, search indexes, large-file
descriptions, and offloaded files. It keeps message IDs and identity hashes, so
a source event with its own ID is still recognized when it is ingested again. An
event without an ID is identified by a hash of its redacted payload, so a replay
of one that was scrubbed is stored again, redacted. Stored token counts are not
recalculated. Exclusion rules do not delete older messages.

`--apply` makes no backup, because a backup would keep the secrets. To make one
anyway, pass `--backup <path>`, and delete that file after you check the result.
Offloaded files are not part of it.

`--apply` turns on SQLite `secure_delete`, merges both search indexes,
truncates the write-ahead log, and runs `VACUUM`. It overwrites replaced
offloaded files before it removes them. The old bytes are then gone from the
files that ACM owns. Filesystem snapshots, copy-on-write or journaling
filesystems, SSD wear leveling, and external backups can still hold older
copies. ACM cannot erase those.
