# Testing

Verification cost follows what a change can break. A docs or stylesheet edit
is checked in seconds.

## The three gates

| Gate | Command | Who and when |
| --- | --- | --- |
| Changed | `./scripts/verify.sh --changed` | The author, before each commit |
| Merge | `./scripts/verify.sh --merge` | The merge owner, once, on the pull request's final commit |
| Release | The [CI workflow](CI.md) dispatched on the release commit | The release owner, before tagging |

- **The author runs the changed gate and hands over.** The merge owner runs
  the merge gate. Nobody runs everything per commit.
- **A docs-only pull request skips the merge gate.** If the pull request
  changes only `docs/**`, `*.md` or `LICENSE`, its changed gate and the green
  Documentation check on GitHub are its gate.
- **Report the gate line.** Every run ends with one line naming the gate, the
  commit, the checks it ran and the result. Put it in the pull request.
- **Investigate a red gate** before you run it again.
- **Looking is a separate step.** For a visible change, open the affected
  page in a disposable fixture and look at it. No gate replaces that.

  ```sh
  make build
  bin/dashboard serve --fixture healthy --port 0 --state-dir "$(mktemp -d)"
  ```

`./scripts/verify.sh` without `--changed` or `--merge` runs every check
unconditionally, with `--docs` and `--browser` adding those two. `make verify`
runs it with `--docs` and then builds the binaries.

## What the changed gate selects

It compares the working tree with `HEAD`, including staged and untracked
files. `./scripts/verify.sh --changed --dry-run` prints what it would run.

- **Docs** (`docs/**`, `*.md` that no package embeds, `LICENSE`): the docs
  check and whitespace, and for `README.md` the prerequisite table test.
- **Any code change** also runs the web unit tests, which take a second.
- **Go**: `go test -race` and `go vet` for the changed package and every
  package that depends on it, including through tests. A `_test.go` file or
  test data selects only its own package. Build-constrained files and
  commands add the Linux and Windows cross-builds.
- **The web client** (`internal/web/static/`): a stylesheet or image runs the
  Go tests of `internal/web`; scripts and markup also run its dependents.
  Every such change runs the layout area of the browser suite, which takes
  seconds. Add `--browser` to run the whole suite. An edited area test runs its
  own area, and shared browser test code runs the whole suite.
- **Scripts** run their own `scripts/NAME.test.mjs`. A script without one runs
  every check.
- **Anything it does not recognise, and the gate's own files, run every
  check** (the browser suite only with `--browser`). Workflows under
  `.github/` run only in CI.

One dependency is declared by hand: a test in `cmd/aid` builds and runs
`cmd/dashboard`, which neither the import graph nor Go's test cache can see.
`HIDDEN_DEPENDENCIES` in [`scripts/select-checks.mjs`](../scripts/select-checks.mjs)
lists it; add to it when a test starts building another command.

## One heavy run at a time

Several checkouts on one machine share its cores. A heavy run takes a
per-user lock and a second one waits, printing who holds it. The operating
system releases the lock when the holder exits, however it exits.

- **Heavy:** everything, a selection of more than six Go packages, or any
  browser area other than layout.
- **Light:** the rest. It starts at once, also during a heavy run, and limits
  Go to four packages in parallel.

## What each gate contains

| Check | Changed | Merge | Release |
| --- | --- | --- | --- |
| Docs check, whitespace | Selected | Yes | Yes |
| Web unit tests, script tests, JavaScript syntax | Selected | Yes | Yes |
| Go tests with the race detector, vet | Selected | Yes | Yes |
| Portable no-cgo tests, macOS no-cgo tests | Selected | Yes | Yes |
| Linux and Windows cross-builds of every command | Selected | Yes | Yes |
| Browser suite, layout area | On client changes | Yes | Yes |
| Browser suite, other areas | With `--browser`, or when their test changed | Yes | Yes |
| Native binaries built | No | Yes | Yes |
| Vulnerability scan, bundled onboarding, native Artifacts browser test, install on a hosted Mac | No | No | Yes |

Go tests run with the race detector. Tests that build other commands run again
without the cache. The merge gate refuses uncommitted changes and fails if the
checkout changes while it runs, so its line describes one commit.

## Browser areas

`npm run test:browser` runs the whole suite. Name areas to run only those,
for example `npm run test:browser -- layout` or `-- work shell`.

| Area | What it covers |
| --- | --- |
| `renderer` | The launcher renderer, without a server |
| `layout` | Sign-in and every workspace view at desktop, laptop, tablet and phone width: no horizontal overflow, no console or page error, no failed request, no error response |
| `work` | The Work shell: launcher, catalogue, local servers, preferences, setup |
| `thumbnails` | Project thumbnails: taking, choosing, removing, never, automatic; with a synthetic picture and no second browser |
| `shell` | Sign-in, Services, the command palette, settings, dialogs |
| `session` | Staying signed in across reloads and a dashboard restart |
| `triage` | The Artifacts triage desk |

A fixture cannot prove a runtime, so it answers `GET /api/v1/setup/runtime`
with 503 by design. The layout area allows exactly that response.

## Native browser tests

Two browser tests are Go tests behind an environment variable, because they
need a native macOS build and Node with the pinned Playwright. The macOS CI
job runs both.

| Test in `./internal/api` | Driver | Gate |
| --- | --- | --- |
| `TestSetupBundledOnboardingBrowser` | `setup-onboarding-native.mjs` | `AID_TEST_SETUP_ONBOARDING=1` and a prepared bundle; see [CI](CI.md) |
| `TestArtifactsNativeBrowser` | `artifacts-native.mjs` | `AID_TEST_ARTIFACT_BROWSER=1` and `AID_TEST_ARTIFACT_BINARY`, the absolute path of a native `agent-artifacts` build in a directory only you can write to |

The thumbnail engine has its own gate. It starts an installed Chrome, Edge,
Brave or Chromium against local synthetic pages; a path instead of `1`
selects the browser. CI does not run it. Run it when `internal/covers`
changes:

```sh
AID_TEST_COVERS_BROWSER=1 ./scripts/go.sh test ./internal/covers -run Browser -count=1 -v
```

To see where a large Artifacts scan spends its time and bytes, profile a
synthetic workspace of ten folders. It takes about a minute:

```sh
AID_TEST_ARTIFACT_SCALE=1 ./scripts/go.sh test ./internal/artifactscan -run LargeWorkspaceScanProfile -count=1 -v
```

## Live tests on your own Mac

No gate and no CI job runs these. They need macOS and a cgo build, and print
counts, timings and result codes, never names or paths. Keep `-v`: without its
variable a test is skipped and the package still reports `ok`.

After a change to Start, Stop or process identity, or on a new macOS version,
run the tests that start and signal only their own child processes:

```sh
AID_LIVE_CONTROL_SESSION=1 AID_LIVE_EXTERNAL_STOP=1 AID_LIVE_NESTED_STOP=1 \
  AID_LIVE_EXTERNAL_TREE_STOP=1 AID_LIVE_EXECUTABLE=1 \
  ./scripts/go.sh test -p 1 ./internal/control ./internal/platform -run '^TestLive' -count=1 -v
```

The others read the real host and change nothing. Run the one whose source
you changed, or whose tool was updated:

```sh
AID_LIVE_DDEV=1 ./scripts/go.sh test ./internal/adapters -run '^TestLive' -count=1 -v
```

| Variable | Package | What it checks |
| --- | --- | --- |
| `AID_LIVE_COMPARE=5` | `./internal/verify` | Processes and listeners match `ps` and `lsof`, in 5 rounds |
| `AID_LIVE_COST=5` | `./internal/platform` | Time and CPU of 5 native scans |
| `AID_LIVE_DDEV=1` | `./internal/adapters` | The DDEV registry and engine can be read |
| `AID_LIVE_CONTAINERS=1` | `./internal/adapters` | Containers match a second read; one that changes in between fails it |
| `AID_LIVE_TAILSCALE=1` | `./internal/adapters` | Tailscale's local API and the `tailscale` command agree |
| `AID_LIVE_LAUNCHD=1` | `./internal/adapters` | Your LaunchAgent files match a second parser |
| `AID_LIVE_LAUNCHD_RUNTIME=1` | `./internal/adapters` | `launchctl` output still parses |

After a change to collection or scheduling, `verify-live` checks the whole
dashboard. It starts its own instance with temporary state and compares it
with `ps`, `lsof`, the `tailscale` command and a second DDEV reading:

```sh
./scripts/go.sh build -o bin/verify-live ./cmd/verify-live
dir=$(cd "$(mktemp -d)" && pwd -P)
bin/verify-live --live --state-dir "$dir/state" --summary "$dir/summary.json"
```

Read `verdict` in the summary. `native-tailscale-verified-ddev-consistent-unattended`
with exit 2 is the best result without a DDEV file. Exit 0 also needs a fresh
file from `ddev list --json-output`, passed as `--ddev-reference`. `--trial`
adds about 12 minutes of load measurement.

## Choosing a test to write

Pick the cheapest check that reliably detects the failure. A new test must
protect something an existing one does not.

| What could fail | Check |
| --- | --- |
| A calculation, parser or rule in the client | A web unit test in `internal/web/tests` |
| A Go function, store or adapter | A Go test in its package, with synthetic fixtures |
| The contract between the API and the client | The shaped JSON fixtures both sides read |
| Navigation, focus, dialogs, client and server together | The browser suite, for journeys that matter |
| Layout and appearance | Look at the page; add a browser assertion once the check has proven stable |
