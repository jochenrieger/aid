# Continuous integration

CI is one part of verification. [Testing](TESTING.md) describes the local
gates, what each one runs and who runs which.

- The [CI workflow](../.github/workflows/ci.yml) runs on pull requests and pushes
  to `main`, except for docs-only changes.
- The [documentation check](../.github/workflows/docs.yml) checks whitespace,
  Markdown links and public path hygiene on every pull request and push to
  `main`. Changes to the README or the prerequisite registry also run the
  registry table comparison.

To run both CI jobs for any ref, use **Actions → CI → Run workflow** or the GitHub
CLI:

```sh
gh workflow run ci.yml --ref <branch>
```

## Linux checks

- **Documentation job:** checks whitespace since the merge base of a pull request,
  or between the previous and new `main` commits of a push. Local `make verify`
  checks pending changes against `HEAD`.
- **Portable job:** runs `gofmt` on tracked Go files, the Linux portable tests,
  `go vet` and the tests of the verification gate itself (`scripts/verify.sh`,
  the check selector and the docs checker).

## Native macOS release checks

Public repositories run the macOS job automatically. Private repositories run
it on manual dispatch. Use a clean checkout, Go 1.27.5 on PATH, and Node 24 to
reproduce the job on macOS.

```sh
export GOTOOLCHAIN=local
make verify
go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...
npm ci
./node_modules/.bin/playwright install chromium
make test-browser
```

`make verify` runs the Go tests with the race detector, vet, no-cgo tests,
cross-builds, JavaScript checks and docs checks, then builds the four native
binaries.
The separate vulnerability scan checks reachable Go code with the release
compiler and the current Go vulnerability database.

The onboarding step prepares a release bundle outside the checkout, then exercises
first-run onboarding in Chromium with synthetic account and service fixtures.
Use a fresh private directory under your home directory so the release and
test paths meet the native ownership checks.

```sh
fixture=$(mktemp -d "$HOME/aid-ci.XXXXXXXX")
export AID_GO="$(go env GOROOT)/bin/go"
bin/aid release prepare --output "$fixture/bundle"
AID_U7_FIXTURE_PARENT="$fixture" AID_U7_PREPARED_BUNDLE="$fixture/bundle" \
  AID_TEST_SETUP_ONBOARDING=1 ./scripts/go.sh test -count=1 -v \
  -run '^TestSetupBundledOnboardingBrowser$' ./internal/api
```

The native Artifacts browser test builds `agent-artifacts` into the same kind
of private directory and runs the real collector against authored folders
only.

```sh
./scripts/go.sh build -o "$fixture/agent-artifacts" ./cmd/agent-artifacts
AID_TEST_ARTIFACT_BROWSER=1 AID_TEST_ARTIFACT_BINARY="$fixture/agent-artifacts" \
  ./scripts/go.sh test -count=1 -run '^TestArtifactsNativeBrowser$' ./internal/api
```

`node --test scripts/install.test.mjs` runs `scripts/install.sh` with temporary
homes and synthetic bundles. The loopback `--update` test runs a shell stub.
It is safe on a developer Mac.

On manual dispatch, a separate step installs the prepared bundle into the hosted
runner's account with `scripts/install.sh`. **Do not run this step on a Mac where
you use AID.**

1. The first round pipes the installer into `sh` in a pseudo-terminal and answers
   the confirmation.
2. The second round installs with `--yes`, checks that the dashboard keeps its
   port through a crash and an update, rolls both jobs back and installs a second
   revision with `--update`.

Each round checks both LaunchAgents, requests a one-time sign-in link on port
43140 and discards it, removes the service and checks that both jobs and their
definition files are gone.

The hosted runner discards the fixture when the job ends. On a developer Mac,
remove the generated fixture directory after inspection.

Before making these jobs required for merging, review the workflow path
filters. GitHub leaves required checks pending on pull requests skipped by a
workflow-level path filter.

## Releases

The [release workflow](../.github/workflows/release.yml) runs when a `v*` tag is
pushed. It builds the bundles, packs them as
`aid-<version>-darwin-<arch>.tar.gz`, generates `SHA256SUMS` and attaches all
three files to a GitHub Release. A version with a suffix, such as
`v1.2.3-rc.1`, becomes a prerelease. The [installer](../scripts/install.sh)
skips prereleases unless a version is given.

`scripts/release-notes.mjs` takes the release text from the tag's section in the
[changelog](../CHANGELOG.md). A prerelease without its own section uses the final
version's. Release pages show line breaks and do not resolve relative links, so
keep each changelog entry on one line and use absolute links.

- **Architectures:** `aid release prepare` runs the binaries it verifies and
  accepts only the architecture of its host. The arm64 bundle is built on
  `macos-15` and the amd64 bundle on `macos-15-intel`, without cross-compiling
  or Rosetta. If GitHub retires the Intel runner, amd64 needs another native
  Mac or a change to `aid release prepare`.
- **Licenses:** `aid release prepare` adds `LICENSE` and `THIRD_PARTY_LICENSES`
  to the bundle. A test fails when the latter does not match the modules in
  `go.mod`.
- **Version:** the tag must be `v` plus the version reported by `aid version`,
  optionally with a suffix. `scripts/pack-release.sh` refuses other tags.
- **Permissions:** only the job that creates the release can write repository
  contents.
- **Signing:** the binaries are not Developer ID signed or notarized. The arm64
  binaries have only the linker's ad-hoc signature, and the amd64 binaries have
  none. The workflow log shows the result for each. See the
  [README](../README.md#quick-start) for what that means for users.

The workflow runs for any pushed `v*` tag and does not repeat the CI checks. Run
the [release gate](TESTING.md#the-three-gates) first. The
[publish script](HANDOFF.md#publishing-a-release) then pushes the release commit
and its tag together.

A manual run is a dry run: it uploads the same files as workflow artifacts, shows
the release notes in the run summary and creates no release.

```sh
gh workflow run release.yml --ref <branch>
```
