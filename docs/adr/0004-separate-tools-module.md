# 4. Keep development tools in their own module

- Status: Accepted
- Date: 2026-12-29

## Context

`golangci-lint` and `govulncheck` were `tool` directives in the application
`go.mod`. Go then selected one version of each shared dependency for the tools
and for `acm` together. The file listed 218 indirect dependencies, while the
binary links 19 modules. A linter update could change a module that ships, and
a dependency diff did not show which changes ship.

The golangci-lint project
[recommends a separate module](https://golangci-lint.run/docs/welcome/install/local/),
and handbook
[ADR 0001](https://github.com/BonzTM/coding-handbook/blob/main/golang/decisions/0001-separate-tools-module.md)
decides the same.

## Decision

We use `tools/go.mod` for `golangci-lint`, `govulncheck` and `actionlint`. The
Makefile runs them with `go tool -modfile=tools/go.mod`. The application
`go.mod` lists only what ships or what its tests import.

`actionlint` is new. A release workflow runs only after a release exists, so its
mistakes are expensive. The gate finds them first.

## Consequences

- The application lists 16 indirect dependencies. A diff of `go.mod` shows only
  changes to the product.
- The `go` line is in two files. Change both together. Dependabot updates the
  modules of both files, but not the `go` line.
- `-modfile` does not work in a Go workspace, so the Makefile sets `GOWORK=off`.
- `make tidy-check` checks both modules.
- `modernc.org/sqlite` asks its users to pin the `modernc.org/libc` version of
  its own `go.mod`. goose can require a newer one, and Go then selects that.
  Compare the versions in each update of either module.

## Alternatives considered

- **Tools in the application module:** the previous state, with the problems
  above.
- **Installed binaries:** the version differs between machines.
