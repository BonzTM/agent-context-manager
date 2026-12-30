# [1.5.1] Release Notes - 2026-12-30

Version 1.5.1 fixes two faults of 1.5.0. It has no schema change. Replace the binary;
you do not need to install the hooks again.

## Backfill order

`acm backfill` of 1.3 and 1.4 appended recovered answers after the whole
conversation. In such a conversation, 1.5.0 placed all newly recovered text behind
those answers, and stored some of them twice. A backfill now sorts all messages that no
summary covers by time, and matches an old answer
by its text if no transcript names its ID. Equal answers of two turns both stay.

Text that belongs to a summarized part still goes directly after that part, because
summaries record ranges.

A conversation that 1.5.0 already filled in the wrong order is sorted when you run
`acm backfill --apply` again, if no summary covers it yet.

## Redaction of summaries

A summary can join a name and a value that stand on separate lines of a message. The
result can look like a credential that no message shows. Summaries and the
descriptions of offloaded files are now redacted after they are built, for the offline
summarizer and for a model.

If you ran `acm compact --upgrade` with 1.5.0, run `acm scrub --apply` once.

## Known limit

Redaction does not recognize a value that stands alone on the line after its name, such
as `token:` followed by a line with the token.
