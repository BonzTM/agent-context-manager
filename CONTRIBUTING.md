# Contributing

Thanks for your interest in improving `acm`.

This project follows the
[Go handbook](https://github.com/BonzTM/coding-handbook/blob/main/golang/README.md).
[AGENTS.md](AGENTS.md) has the rules of this repository, the package map and the
place of each kind of change. It applies to people too.

## Set up

```sh
git clone https://github.com/bonztm/agent-context-manager.git
cd agent-context-manager
make verify
```

You need:

- the Go version of `go.mod`. An older Go downloads it on first use.
- GNU Make and Bash.
- a C compiler for the race detector (`make race`). `acm` itself builds with
  `CGO_ENABLED=0`.
- optionally [Bun](https://bun.sh). Without it, the replay tests of the OpenCode
  plugin are skipped. With `CI` set, they fail instead.

Do not install the linter. `tools/go.mod` pins the development tools, and the
Makefile runs them.

## Change

1. Create a branch from `main`: `feature/<topic>`, `fix/<topic>`, `chore/<topic>`
   or `bug/<topic>`.
2. Make one change. Put a refactor in its own pull request.
3. Add a test that fails without the change.
4. Add a line to the `Unreleased` section of `CHANGELOG.md` if a user can see
   the change.
5. Run `make verify`. For a change of behavior, also run `make verify-runtime`,
   which drives the built binary with real hook payloads.
6. Open a pull request. Its title is a
   [Conventional Commit](https://www.conventionalcommits.org/en/v1.0.0/) subject.

`make verify` runs, in order: module tidiness, format, lint, the import
boundary probes, the workflow check, `go vet`, tests, tests with the race
detector, the vulnerability scan and the build. CI runs the same command.
`make help` lists every target.

CI also runs `make cross-build`, all tests on macOS, and the portable tests on
Windows. The Windows job names its packages, because the other tests use POSIX
shell stubs or file modes.

## Dependencies

- Prefer the standard library. A new dependency needs a reason in the pull
  request.
- `go.mod` holds only what `acm` needs. A development tool goes into
  `tools/go.mod`:

  ```sh
  go -C tools get -tool <package>@<version>
  make tidy
  ```

- Read the changelog between the two versions, and the diff of `go.mod`.
- Update the `go` line of `go.mod` and `tools/go.mod` together.

## Conventions

The codebase follows a stdlib-first Go style:

- Thin `main`; all fallible work returns errors up to a single boundary.
- Constructor wiring with no global state; `context.Context` is the first
  argument and is never stored in a struct.
- Errors are wrapped with `%w` and matched with `errors.Is` / `errors.As`, never
  by string. Sentinel errors are defined in the consumer package.
- Interfaces are defined by their consumers and kept small.
- Enumerations are string types, not `iota`.
- Time is injected through a `Clock` seam so tests are deterministic.

`make lint` enforces the lint rules and the import boundaries of
`.golangci.yml`. `make fmt` formats the code.

## Tests

- Unit and integration tests use the standard library `testing` package against a
  real SQLite database.
- Never use a live `.acm` database, a real home directory or a real model CLI in
  a test. See [Live Data](AGENTS.md#live-data).
- Keep tests deterministic — use the injected clock rather than wall time, and
  fixed inputs rather than randomness.

## Architecture decisions

Significant design decisions are recorded as ADRs under [`docs/adr/`](docs/adr/).
Add a new numbered ADR when making a decision with lasting architectural impact.

## Release

A maintainer releases a commit of `main` with a green CI run. That run includes
`make verify-runtime`. The `proof` check runs only on pull requests, so it is no
part of the release gate.

1. Move the `Unreleased` section of `CHANGELOG.md` under the new version.
2. Publish a GitHub release with the tag `X.Y.Z`.
3. Wait for the `release` workflow. It runs `make verify` for the tagged commit.
   Then it creates the `vX.Y.Z` tag, builds the archives, attests them and
   uploads them.

The workflow writes no tag and no asset when the gate fails, when the commit is
not on `main`, or when the two tags name different commits. The release then
stays visible without archives. Delete it, or fix the cause and start the
workflow again with the tag as its input.

A published asset never changes. The archives and the SBOM depend only on the
commit and the tool versions, so a second run gives the same bytes. It skips the
assets that are identical and adds the missing ones. If one differs, it uploads
nothing and fails. Then publish a new version.
