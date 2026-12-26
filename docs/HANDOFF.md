# Cold-Start Handoff (Open-Source Refactor)

The AID source is public at [github.com/jochenrieger/aid](https://github.com/jochenrieger/aid)
with `v1.0.0-rc.1` as the release candidate. It is ready for the Fresh-Mac
acceptance pilot, the last gate before `v1.0.0`; see
[Source release acceptance](#source-release-acceptance). The
[roadmap](ROADMAP.md#next) lists what comes next.

## Completed: Slice 0

- Separate Git history under MIT license (`LICENSE`), repo-local commit
  email set to `jochenrieger@users.noreply.github.com`.
- Go module renamed to `github.com/jochenrieger/aid` (`go 1.26`), `vendor/`
  removed, external catalogue module replace and import tool removed, and the
  catalogue engine internalized into `internal/catalogue/`.
- Standard Go build (`Makefile`, `scripts/go.sh`), clean `scripts/verify.sh`,
  open-source Markdown link and hygiene check (`scripts/check-docs.mjs`), and
  GitHub Actions CI (`.github/workflows/ci.yml`, verified green on `verify-macos`
  and `verify-linux-portable`).

## Completed: Slice 1

- **Install, upgrade, repair and purge lifecycle (`internal/production`, `internal/prerequisites`, `internal/setupguide`, `internal/state`, `Makefile`):**
  - Relaxed overly strict ACL, mode, symlink, `$PATH`, `DOCKER_HOST` and
    `MinimumMacOS` checks while preserving write/replace safety: user and input
    directories allow benign macOS DENY-only ACLs (`everyone deny delete`) and
    benign ancestor symlinks, while AID-owned private staging directories,
    LaunchAgents plists and installed executables clear inherited ACLs and
    reject any `ACL_EXTENDED_ALLOW` grant.
  - Accepted benign bundle files (`.DS_Store`, `README.md`, `LICENSE`), safe
    bundle modes (`0640`/`0750`), clean non-`main` source builds with a
    controlled compiler `PATH` and validated `AID_GO`, missing `$PATH` entry
    skipping with warnings, and standard `/opt/homebrew` and `/usr/local`
    prefixes.
  - Aligned private state directory validation across `internal/state`,
    `internal/prerequisites` and `internal/production` (resolve benign parent
    symlinks, reject leaf symlinks, require owner-only `0700` without special
    mode bits).
  - Added `--port` (default `3140`, preserved across setup, restart and
    same-revision `service update --port`), `--yes` non-interactive `aid setup`,
    safe partial-install repair (preflight before removal and automatic plist
    restoration on failure), symlink-based `make install` with atomic checkout
    link migration, and guarded `aid service remove --purge` (verifies
    non-symlink ownership, AID markers, inode identity, stopped supervisor and
    unmodified default Artifacts profile before deletion).
- **Streamlined local authentication (`internal/api`, `internal/web/static/`, `cmd/aid`):**
  - Added `aid open`: authenticates mutually with the local dashboard via
    HMAC-SHA256 (`nonce` + `timestamp` + verified reply proof, never sending
    `auth.token` over TCP), opens a single-use short-lived `/auth/bootstrap?code=...`
    URL that sets a port-named `HttpOnly; SameSite=Strict` cookie and redirects
    to `/#aid-claim=<secret>` (URL fragment immediately scrubbed by the UI).
  - Bound cookie API requests to an origin-scoped `X-AID-Session` key claimed
    once with both the cookie and fragment secret (`POST /api/v1/auth/claim`),
    blocking RFC 6265 section 8.5 cross-port cookie replay, with awaited
    revocation on logout (`POST /api/v1/auth/logout`) and mutual HMAC-SHA256
    authentication (`X-AID-Auth` / `X-AID-Auth-Proof`) on v3 readiness probes.
  - Updated login copy to remove `"Development / debugging only"` framing while
    keeping token-file fallback for headless/curl access.
- **Verification:** Full `./scripts/verify.sh --docs --browser` green (27 Go
  packages unit + `-race`, `go vet`, portable no-cgo, Linux/Windows cross-builds,
  705 Node unit tests, 32 Playwright browser tests, docs check), plus isolated
  loopback `aid open` smoke test and three independent Codex cross-family
  security review rounds with all findings resolved.

## Completed: Slice 2

- **Zero-config AID catalogue engine (`internal/catalogue`):**
  - Replaced legacy agency schemas and parity fixtures with neutral optional
    schemas (`project.schema.json`, `fleet.schema.json`, `tools.schema.json`)
    and stripped `cag-project/2` 9-field requirements, private domain gating
    and fixed agency collections.
  - Ordinary Git repositories without `PROJECT.yml` report `validation: "valid"`
    with zero warnings; linked worktrees collapse by Git `common_dir`; display
    names derive from `PROJECT.yml` name, `README.md` H1 or folder basename;
    summaries derive from `PROJECT.yml`, `package.json` or `README.md`; and
    standard `run_commands` are detected automatically from `package.json`
    (with pnpm/npm/yarn/bun detection), `Makefile` and `.ddev/config.yaml`.
  - Added multi-root discovery (`ExtraRoots`) with disjoint extra-root record
    keys (`@/<digest8>/<rel>`), explicit non-Git folder inclusion
    (`ExplicitPaths`) with clean removal drop from cache, and snapshot-scoped
    previous-state validation.
- **Direct workspace activation, multi-root setup and CLI (`internal/catalogueworker`, `internal/setupstore`, `internal/api`, `internal/production`, `cmd/aid`):**
  - Extended `setup.json` (backward-compatible v3) with multiple workspace
    roots (`roots`), explicit non-Git folders (`explicitFolders` with recorded
    device/inode/birth consent evidence), bounded cancellable recursive folder
    search (`Store.Search` with descriptor-relative native child inspection),
    and `RegisterAllDiscovered` with deduplicated skip reporting.
  - Added in-process bundled workspace activation (`ActivateWorkspace`) and
    automatic restart resumption for zero-config instances, atomic primary-root
    confirmation (`ConfirmBundledPrimary`), worker attempt-sequence tracking
    for background auto-registration, descriptor-relative consent enforcement
    in `confinedFS` (including ancestor symlink refusal), and cryptographic
    readiness verification in `internal/production/readiness.go`.
  - Added `aid workspace add|list|remove` (`cmd/aid/workspace.go`) using a
    single-dial keep-alive connection pinned to the mutual HMAC-SHA256
    bootstrap session (with canonical 32-byte claim validation, unique
    port-scoped cookie check, and state-locked offline fallback).
  - Updated `api/openapi.yaml` and browser Work UI (`internal/web/static/`):
    removed agency group labels, Tower references and the `cag-project/2`
    authoring form; added multi-root management, recursive folder search,
    one-click explicit non-Git folder inclusion, one-click project
    registration, direct "Edit group / name" access from project details, and
    an "Add workspace folder" CTA when Work is unconfigured.
- **Verification:** Full `./scripts/verify.sh --docs --browser` green across
  all Go unit + `-race` packages, `go vet`, portable no-cgo tests,
  Linux/Windows cross-builds, 705 Node unit tests, 32 Playwright browser tests
  and docs hygiene, plus isolated loopback smoke testing on port `3149` and
  three independent Codex cross-family review rounds with all findings
  resolved.

## Completed: Slice 3

- **Portable container runtime observation (`internal/adapters/ddev_engine.go`, `container_source.go`, `ddev_control.go`):**
  - Expanded read-only container observation to auto-detect OrbStack, Docker
    Desktop, Colima, Lima and Podman (including Podman's per-user temporary
    directory socket under `$TMPDIR/podman/`) while honoring `DOCKER_HOST`,
    `DOCKER_CONTEXT` and explicit Services settings runtime selection.
  - Replaced the exact Docker API `1.54` requirement in observation with a
    negotiated minimum floor (`1.41`+), while keeping strict pre-Slice-3
    endpoint selection, OrbStack-only bundle verification and exact API `1.54`
    bounds in `ControlObserver` (`StrictControl: true`) and excluding generic
    `ssh` forwarders from VM peer checks.
  - Bound explicit runtime selection strictly to the chosen product so symlinks
    cannot silently cross runtimes, and validated implicit default/candidate
    sockets so stray files or dangling symlinks do not mask valid runtimes.
- **Flexible DDEV and portable Tailscale observation (`internal/adapters/ddev_registry.go`, `ddev_source.go`, `serve_local.go`, `serve.go`, `adapters.go`, `internal/collect/`, `internal/verify/`):**
  - Replaced exact DDEV `v1.25.4`/`v1.25.5` observation checks with a strict
    SemVer 2.0.0 floor (`v1.23.0`) matching in both production and reference
    verifiers, emitting a non-fatal `ddev-version-untested` warning on newer
    versions and `global-overrides-present` instead of blanket-refusing
    observation when `~/.ddev/global_config.*.y*ml` exists (while keeping strict
    override refusal in the DDEV control path).
  - Added Homebrew/system `tailscaled` Unix socket discovery (including the
    macOS daemon default `/var/run/tailscaled.socket`) with non-symlink,
    ownership, inode-continuity and double-verified peer UID/PID/executable
    checks, plus bundle-verified standalone macOS CLI fallback
    (`/Applications/Tailscale.app/Contents/MacOS/Tailscale`).
  - Added read-only display for Tailscale Serve `Path`, `Text`, `Redirect` and
    `TCPForward` handlers (preserving `TerminateTLS`, `ProxyProtocol`, TCP
    Funnel attribution, `tls-terminated-tcp` history/OpenAPI support and
    byte-for-byte stable `http-proxy` exposure IDs).
- **Persistent Services settings and global Settings UI (`internal/servicesettings/`, `internal/state/`, `internal/collect/scheduler.go`, `internal/api/`, `api/openapi.yaml`, `internal/web/static/`):**
  - Added persistent private `services-settings.json` (`0600` via
    `privatestore`) and strict authenticated routes
    `GET /api/v1/services/settings` and `POST /api/v1/services/settings/save`
    (`aid.services-settings/1`) with serialized save/reconciliation transitions
    (including recovery after `ErrWriteUncertain`).
  - Wired live source enable/disable toggles (Containers, DDEV, Tailscale,
    LaunchAgents) and container runtime preference into `collect.Scheduler`,
    synchronously cancelling in-flight polls and clearing previous engine
    inventory on disable or runtime switch so disabled optional tools stay
    quiet (`out-of-scope` with `source-disabled-in-settings` and neutral grey
    display).
  - Promoted a top-level Settings drawer to the header rail across Work,
    Services and Artifacts with source toggles, container runtime selector,
    Work settings and Saved names shortcuts, and race-safe reopen/save
    request sequencing.
- **Verification:** Full `./scripts/verify.sh --docs --browser` green across
  all Go unit + `-race` packages, `go vet`, portable no-cgo tests,
  Linux/Windows cross-builds, 710 Node unit tests, 33 Playwright browser tests
  and docs hygiene, plus isolated loopback smoke testing on port `3149` and
  three independent Codex cross-family review rounds with all findings
  resolved.

## Completed: Slice 4

- **Workspace-derived defaults, exclusions, and harness presets (`internal/artifactscan`, `internal/production`):**
  - Replaced hardcoded `~/dev` and `~/.agent-runtime/runs` defaults with
    `DefaultRootsForWorkspaces`, seeding initial scan roots from configured
    Work workspaces or auto-detected existing `~/dev`, `~/Projects`, `~/code`,
    and `~/src` folders (and including `~/.agent-runtime/runs` only when it
    already exists).
  - Adopted `~/.config/aid/artifacts.json` as the primary Artifacts config path
    with transparent read and first-save migration fallback from legacy
    `~/.config/agent-artifacts/roots.json`, plus receipt-verified
    `(path, sha256, dev, ino)` ownership checks on `aid service remove --purge`.
  - Backward-compatibly extended `agent-artifacts.roots/v1` with optional
    `exclude` (up to 100 validated basename/glob patterns enforced during
    scanning, project scan admission, preview policy checks, and live purge
    Gate 3) and optional `harnesses` (closed set `claude`, `codex`, `cursor`,
    `gemini`, `t3`, `system-temp`, preserving legacy custom `harness_roots` and
    inline `category: "harness"` entries and fractional/large scan limits).
- **Authenticated Artifacts Config API and descriptor-relative store (`internal/artifacts`, `internal/api`, `api/openapi.yaml`):**
  - Derived preview root, protection, and exclusion policy directly from
    `artifactscan.ParsePreviewPolicy` so previews match scanner and purge
    protection (including `harness_roots`, inline harness entries, and
    `.claude/worktrees`).
  - Added `GET /api/v1/artifacts/config` and `POST /api/v1/artifacts/config/save`
    (`aid.artifacts-config/1`, separate `ArtifactsConfigWrite` schema, strict
    lone-surrogate rejection) backed by descriptor-relative `os.Root` reads,
    non-blocking FIFO-safe opens, cancellable `.roots.lock` flock (dual-locked
    primary-then-legacy on migration), pre-rename validation and 1 MiB cap,
    optimistic revision checks, durability-uncertainty reporting, and full
    serialization against scans, decisions, purges, and shutdown.
- **Global Settings Artifacts UI (`internal/web/static/`, `internal/web/tests/`):**
  - Added an **Artifacts scanning** section in `#global-settings` (and a direct
    **Artifacts settings** shortcut in the Artifacts toolbar) for adding and
    removing scan/protected roots, syncing from Workspaces, managing custom
    exclusions, and toggling built-in agent harness presets, with draft
    preservation on revision conflict and full private DOM cleanup on sign-out.
- **Verification:** Full `./scripts/verify.sh --docs --browser` green across
  all Go unit + `-race` packages, `go vet`, portable no-cgo tests,
  Linux/Windows cross-builds, 713 Node unit tests, 34 Playwright browser tests,
  and docs hygiene, plus an isolated live loopback acceptance run on port
  `3149` (config save, scan, exclusions, harness filtering, previews, decide,
  and reversible Trash purge) and independent cross-family Codex reviews with
  all findings resolved.

## Completed: Slice 5

- **Optional `.aid.yml` / `aid.yml` manifest and internal `SurfaceProvider` seam (`internal/control/aid_manifest.go`, `source.go`, `contract.go`, `internal/api/controls.go`, `api/openapi.yaml`):**
  - Added strict single-document YAML parsing for `.aid.yml` and `aid.yml`
    (preferring `.aid.yml` over `aid.yml`, claiming the root when present so
    broken manifests never fall through), opened through held no-follow root
    directory handles (`platform.DirectoryReader` / `CatalogueDirectory`) with
    ownership, non-world-writable mode, and 256 KiB size checks.
  - Supported minimal command server declarations (`id`, `label`, `url`,
    `command` as shell string or direct `argv` array, optional contained
    relative `cwd`, optional `env` with strict allowlist/denylist preserving
    explicit empty values and reserving Corepack/pnpm dispatch guards,
    optional `health` defaulting to `[url]`, and optional `start_seconds` /
    `stop_seconds`), enforcing the 32 KiB anchor payload bound at resolution.
  - Added zero-config `.ddev/config.yaml` auto-detection for discovered Work
    projects without requiring `.aid.yml`, defaulting to `skip_hooks: true`
    and `https://<name>.ddev.site/`, with `.aid.yml` support for customization
    (`web_command`, `skip_hooks`, `url`, `health`, `label`) or opt-out
    (`disabled: true`).
  - Introduced the internal `SurfaceProvider` pipeline in `internal/control/`
    decoupling surface discovery from `PROJECT.yml` while keeping legacy
    `cag-project/2` manifests working until Slice 6.
- **Generalized command, anchor, and DDEV runners (`internal/control/anchor.go`, `command.go`, `ddev.go`, `source_ddev.go`, `enrollment.go`, `external_command.go`, `external_command_tree.go`, `internal/adapters/`):**
  - Extended `anchorSpec` and `AnchorMain` to support both shell commands and
    direct `argv` execution (no shell, blocking `managerBinaries`), binding the
    working directory via held `resolveCwdIdentity` (`Device`, `Inode`) and
    `fchdir` in `AnchorMain`, and walking relative `argv[0]` executables via
    held no-follow `openat` handles with non-world-writable checks.
  - Added same-family wildcard local listener attribution (`0.0.0.0` for IPv4
    and `::` for IPv6) for both owned sessions and verified external command
    Stop (including `cwd` subdirectories), requiring complete port census
    evidence, a cross-UID exact-loopback vacancy proof (`SO_REUSEADDR` bind
    without `SO_REUSEPORT` or `listen`), refusal of cross-family overlap
    ambiguity, and pre-signal competitor rechecks immediately before `TERM` in
    both leaf and tree Stop paths.
  - Relaxed DDEV control admission from exact `v1.25.5` to the SemVer floor
    `MinDDEVControlVersion = v1.23.3` (where `--skip-hooks` was introduced,
    keeping read-only observation at `v1.23.0`), added `PhaseApp` (`"app"` in
    `controls.go` and `api/openapi.yaml`) for generic `.aid.yml`
    `web_command` scripts verified through anchored executable reads and
    Compose overlay mount checks (`volumes`, `volumes_from`, `tmpfs`) and
    dispatched strictly via `ddev [--skip-hooks] exec --service=web --raw -- /var/www/html/.ddev/commands/web/<name>`,
    gated single-URL `PhaseApp` environments on healthy `web` container
    evidence, and downgraded `skip_hooks: false` owned Stop to
    `--skip-hooks stop` if hook inputs or manifest policy drift after Start.
- **Verification:** Full `./scripts/verify.sh --docs --browser` green across
  all Go unit + `-race` packages, `go vet`, portable no-cgo tests,
  Linux/Windows cross-builds, 713 Node unit tests, 34 Playwright browser tests,
  and docs hygiene, plus `AID_LIVE_CONTROL_SESSION=1` (`TestLiveAnchoredSession`),
  isolated live loopback acceptance runs on port `3149` (6-line `.aid.yml`
  shell and direct/relative `argv` servers in `cwd: sub` binding `0.0.0.0`:
  Start, readiness, Open URL, owned Stop, external start detection, and
  verified external Stop), and three independent Codex cross-family review
  rounds.

## Completed: Slice 6

Work accepts an external directory feed. Go catalogue producers can publish
projects, and downstream builds can register supervisor manifest decoders.
The [extension guide](EXTENSIONS.md) documents these interfaces. Integration
tests cover manifest discovery and controls across confirmed workspace changes.

## Completed: Slice 7

The Work walkthrough guides folder selection, Git discovery and optional
settings. Check again discovers newly added repositories. Folder errors appear
at the input, and the walkthrough keeps keyboard focus during refresh.
Artifacts guides the first scan and refreshes readiness before leaving settings.
The README includes sample screenshots and a source quick start. The disposable
macOS login and reboot acceptance run below remains pending.

## Source release acceptance

The [extension guide](EXTENSIONS.md) covers the directory feed and supervisor
decoder. The [CI guide](CI.md) reproduces the native bundle and browser checks.

The hosted macOS CI job already installs with the one-line installer on a
clean runner, signs in and removes AID; it passed on the `v0.9.0-rc.2` release
commit. What remains needs a real Mac: the published download, the default
port, a reboot and Safari. The colleague pilot (option 3) is the chosen path;
the VM is the automated fallback. Any of three environments can satisfy the
check without disturbing an existing daily installation on port `3140`:

| Option | Setup effort | Coverage and trade-offs |
| --- | --- | --- |
| **1. Disposable macOS VM** (Tart `macos-tahoe-vanilla`) | 24 GB download and a 50 GB sparse virtual disk; plan for about 35 GB free. Nothing to install in the guest, since the installer needs no Go or Xcode. Free it with `tart delete` and `tart prune`. | Strictest check: blank macOS, exact default port `3140` with the one-line installer, true reboot with automatic GUI login, and automatable over SSH/VNC. |
| **2. Disposable local macOS user account** | Minimal (~1 minute in System Settings, no VM download; needs system-wide Go such as `brew install go`). | Tests real macOS `launchd` LaunchAgents, empty home, stock zsh, Safari session and logout/login persistence. Shares host `/opt/homebrew` and tools, and must pass `--port 3145` (or another free port) to avoid colliding with a host installation on `3140`. |
| **3. Real-world pilot on a colleague's MacBook** (installing from the public GitHub repo) | Zero VM or extra account setup on the maintainer's Mac; the colleague runs the one-line installer with `--version v1.0.0-rc.1` until a stable release exists. | Tests real prerequisites, default port `3140`, real projects and unscripted first-run usability. Relies on user feedback rather than automated assertions. |

Run this five-step checklist in the chosen environment:

1. Follow the [quick start](../README.md#quick-start) in the stock
   shell (passing `--port <free-port>` if sharing a host with an active `3140`
   service). Confirm that setup opens a signed-in browser page directly in the
   Setup walkthrough, on **Where do you keep your projects?**
2. Create an empty folder such as `~/Developer` and choose it: select **Use
   this folder** if AID suggests it, otherwise enter its path. Confirm that
   **What AID found** reports no Git repositories, then select **Finish**. Add
   a Git project to the folder. Open **Settings**, select **Setup walkthrough**,
   and select **Check again** in the Projects card. Select the project's name
   there to inspect it.
3. Follow the [server example](../README.md#start-open-and-stop-a-project-server).
   Start the server, open its page, stop it and confirm its port closes.
4. Change an optional setting, log out of macOS and log back in (or reboot the
   VM). Verify both LaunchAgents started on login before running any `aid`
   command, then run `~/.local/bin/aid open` and confirm the setting and
   project persist.
5. Remove the service (`aid service remove --purge`) from the test login.
   Confirm that its LaunchAgents stop and the project files remain intact.

## Publishing a release

The public repository receives one squashed commit and one tag per release.
Set the version in `internal/model/model.go` and `api/openapi.yaml`, describe it
in [`CHANGELOG.md`](../CHANGELOG.md), merge to `main`, then run the publish
script from that checkout. `--target` is a clean checkout of the public
repository.

```sh
./scripts/publish-release.sh --target <dir> --version vX.Y.Z --summary "<text>"          # dry run
./scripts/publish-release.sh --target <dir> --version vX.Y.Z --summary "<text>" --apply  # commit and tag locally
./scripts/publish-release.sh --target <dir> --version vX.Y.Z --push                      # push that commit and tag
```

`--apply` replaces everything in the target except `.git`, including ignored
files. The script refuses to run when either checkout is dirty, off `main` or
out of step with its remote, and it never force-pushes.
