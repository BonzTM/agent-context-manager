# 5. Enforce import boundaries with depguard

- Status: Accepted
- Date: 2026-12-29

## Context

The design depends on the direction of the imports: the core knows no storage
and no host, only the store knows SQLite, and nothing opens a network
connection. Only a reviewer checked that. Handbook
[ADR 0002](https://github.com/BonzTM/coding-handbook/blob/main/golang/decisions/0002-enforce-import-boundaries.md)
enforces such a map with `depguard`. Its map describes an HTTP service. `acm`
has other packages.

## Decision

We enforce the package map of `AGENTS.md` with one `depguard` rule for each
package. The map records the imports that existed on the date of this record.
Three more rules apply to all packages: `testutil` is for tests, the database
belongs to `internal/store`, and no package imports `net` or `net/http`.

A `depguard` rule with a typing error matches nothing and reports nothing. So
each package has a `boundaryprobe` package that contains every import that the
map forbids. A build tag keeps it out of every build. `make boundary-check`
fails when:

- a package has no row in the map, or no probe;
- a probe does not plant exactly the imports that the map forbids;
- the linter ends with a status other than "issues found";
- the rejected lines are not exactly the planted lines.

`scripts/check-probes.sh` reads the map from `AGENTS.md`. Without it, a new
package with an empty probe and no rule passed.

The handbook template compares only the number of lines. An equal number can hide
one missing and one wrong finding.

## Consequences

- A forbidden import fails the gate with a message that names the reason.
- A new package needs a row in the map, a rule, a probe, and a line in the
  probes of the packages that must not import it.
- The linter analyzes the Linux build. A forbidden import in a file for another
  platform is found only by review.
- `internal/cli` is the composition root and may import almost everything.

## Alternatives considered

- **Review only:** it misses the import that arrives in a large change.
- **A test that parses imports:** more code for the same result.
