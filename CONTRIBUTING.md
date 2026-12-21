# Contributing to AID

Thanks for your interest in contributing to AID.

## Issues and pull requests

File bugs and feature requests as
[GitHub issues](https://github.com/jochenrieger/aid/issues). Report security
problems privately as described in [SECURITY.md](SECURITY.md).

The public repository receives squashed release commits from the maintainer's
development tree, so pull requests are not merged there directly. They are
reviewed in the public repository. The maintainer applies accepted changes to
the development tree, credits you with a `Co-authored-by` trailer and closes
the pull request. The change appears with the next release.

## Requirements

- macOS 15.0+ (arm64 or amd64) for native Darwin builds and tests
- Go 1.26+ on `PATH` (or set `AID_GO=/path/to/go`)
- Xcode Command Line Tools (`xcode-select --install`) for Darwin cgo builds
- Node 24+ for JavaScript unit tests and the Playwright browser suite

Linux and Windows environments can run portable Go unit tests, cross-compile
checks and Node unit tests (`make test-web`, `CGO_ENABLED=0 go test ./internal/platform/... ./internal/artifactscan/... ./internal/catalogue/...`).

## Building and testing

```sh
make build        # Compile aid, dashboard, aid-control and agent-artifacts into bin/
make test         # Run Go unit tests
make test-race    # Run Go race detector tests
make test-web     # Run vanilla ES module unit tests
make docs-check   # Validate Markdown links and hygiene
make verify       # Run the full verification suite (Go, race, vet, cross-builds, JS, docs) and build bin/
```

Before each commit, run the checks your change can break:

```sh
./scripts/verify.sh --changed
```

It selects them from the changed paths and ends with one line to paste into
the pull request. [docs/TESTING.md](docs/TESTING.md) describes the gates, the
selection and which test to write.

To run the Playwright browser suite (requires `npm ci` once):

```sh
npm ci
make test-browser
```

## Continuous integration

Linux CI checks tracked Go sources with
gofmt, runs portable tests, and runs vet. Public repositories also run the
native macOS release checks on pull requests and pushes to main. Automatic
builds skip docs-only changes. Every pull request and push to main gets whitespace and documentation checks.
Changes to the README or prerequisite registry also verify the generated table. In a private repository, use the manual CI
workflow for macOS verification.

See [docs/CI.md](docs/CI.md) for the release toolchain, vulnerability scan,
and browser gates.

## Development rules

- **Synthetic fixtures only:** Never commit real host snapshots, personal paths,
  tokens, credentials or private project data. Default tests must never touch a
  real container engine socket, DDEV registry, LaunchAgent or user directory.
- **Keep dependencies minimal:** AID ships native Go binaries with embedded
  vanilla ES modules and no frontend bundler or external runtime.
- **Preserve core safety boundaries:** Loopback-only HTTP, authenticated
  same-origin mutations, read-only observations, explicit supervisor control
  and reversible Trash-only artifact purge.
- **Conventional commits:** Use `type(scope): subject` (for example
  `feat(work): auto-discover git repos without manifest` or
  `fix(installer): allow standard macOS Downloads ACLs`).
- **Keep docs synchronized:** If you modify `internal/prerequisites`, update
  the generated table in [README.md](README.md) so
  `TestReadmePrerequisiteTableMatchesTheRegistry` stays green.
