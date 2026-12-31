## Summary

<!-- What changed and why, in two or three sentences. Link the issue/ticket. -->

-

## Change Type

<!-- Check all that apply. -->

- [ ] Feature
- [ ] Bug fix
- [ ] Refactor (no behavior change)
- [ ] Performance
- [ ] Docs / tooling only
- [ ] Dependency bump
- [ ] Breaking change (export, wire, schema, config, or event contract)

## Gates

- [ ] `make verify` is green locally (`make help` lists its stages).
- [ ] Tests added or updated that prove the actual behavior change.
- [ ] Docs and `.env.example` updated for any new or changed config key.
- [ ] `CHANGELOG.md` entry added for every operator-visible change (behavior, config, migration, contract).
- [ ] ADR added under `docs/adr/` if this change is architectural or shifts a contract.
- [ ] Compatibility / migration impact noted below if exports, wire, schema, or event payloads changed.

## Compatibility / Migration

<!-- Required if "Breaking change" is checked or any contract moved. State the rollback story
     and any migration step operators must run. "None" is a valid answer for non-breaking changes. -->

None.

## ADR

<!-- Link the ADR for architectural changes, or "N/A". -->

N/A

## Proof

<!-- CI checks this section. platform/process/agent-verification.md of the coding handbook explains it. -->

| Claim | Check | Base | Change | Evidence |
|---|---|---|---|---|
| | | | | |

- Handbook commit:
- Reading keys: agent-verification=, change-spec=
- Spec:
- Tests removed, skipped or loosened:
- Stand-ins on the proven path:
- Not verified:
- Undo:
