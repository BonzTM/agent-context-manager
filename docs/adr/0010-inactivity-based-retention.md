# 10. Retention selects by inactivity, and expansion counts as use

- Status: Accepted
- Date: 2026-12-29
- Supersedes: decision 4 of [ADR 3](0003-backup-first-retention.md)

## Context

ADR 3 skips every conversation that has a summary nobody has expanded. The rule
assumed that users expand summaries to review them before deletion. They do not. In
the databases measured for this decision, one of about 25,700 summaries had been
expanded.
Without `--force`, `acm prune` therefore never selects a conversation that has
summaries. Those are the large conversations, for which retention exists. The only
way to a useful result was `--force`, which removes the safeguard altogether.

A missing expansion carries no information: it does not show that the history is
still wanted. A recent expansion does show that.

## Decision

1. A conversation is eligible when it received no message and none of its summaries
   was expanded within `--older-than` (30 days by default).
2. Pins always win. Carry-over still pins its source.
3. The remaining safeguards of ADR 3 stay: dry run by default, a bounded set, a
   verified backup before deletion, and one transaction.
4. Both modes state what is lost: conversations, messages, and summaries.
5. Eligibility is checked again inside the delete transaction, so a conversation that
   resumed, was used, or was pinned while the backup was written is kept.
6. `--require-expanded` keeps conversations with a never-expanded summary as well.
   `--force` ignores expansion state.

## Alternatives

- **Keep the rule and recommend `--force`.** Rejected: users would learn to turn a
  safeguard off by routine.
- **Require a model summary before deletion.** Rejected: a prune deletes the summary
  as well, so its quality protects nothing.
- **Delete messages and keep summaries.** Rejected: a summary without its originals
  breaks LCM's guarantee that every pointer resolves.

## Consequences

- `acm prune --apply` now deletes conversations that it skipped before. Scripts that
  depend on the earlier behavior must add `--require-expanded`.
- Expanding a summary extends the life of its conversation by one retention period.
  Use a pin to keep a conversation permanently.
- Every apply leaves a full backup. Backups are not pruned and need their own
  retention.
