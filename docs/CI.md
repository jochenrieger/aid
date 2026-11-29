# Continuous integration

The [CI workflow](../.github/workflows/ci.yml) runs on pull requests and pushes
to main, except for docs-only changes. The [documentation check](../.github/workflows/docs.yml)
checks whitespace, Markdown links and public path hygiene on every pull request
and push to main. Changes to the README or prerequisite registry also run the
registry table comparison. Manual dispatch runs both CI jobs for the selected ref. Use **Actions →
CI → Run workflow** or the GitHub CLI.

```sh
gh workflow run ci.yml --ref <branch>
```

## Linux checks

The documentation job checks whitespace since the PR merge base or between the
previous and new main commits for a push. The portable job runs gofmt on
tracked Go files, Linux portable tests and Go vet. Local `make verify` checks pending
whitespace changes against HEAD.

## Native macOS release checks

Public repositories run the macOS job automatically. Private repositories run
it on manual dispatch. Use a clean checkout, Go 1.27.4 on PATH, and Node 24 to
reproduce the job on macOS.

```sh
export GOTOOLCHAIN=local
make verify
go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...
npm ci
./node_modules/.bin/playwright install chromium
make test-browser
```

`make verify` runs Go unit and race tests, vet, no-cgo tests, cross-builds,
JavaScript checks and docs checks, then builds the four native binaries.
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

On manual dispatch, a separate step installs the prepared bundle into the
hosted runner's account, verifies both LaunchAgents, requests a one-time
sign-in link on port 43140 and removes the service. It verifies that both jobs and their definition files
are gone. The link is discarded.
The hosted runner discards the fixture when the job ends. On a developer Mac,
remove the generated fixture directory after inspection.

Before making these jobs required for merging, review the workflow path
filters. GitHub leaves required checks pending on pull requests skipped by a
workflow-level path filter.
