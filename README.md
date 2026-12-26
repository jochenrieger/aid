# AID

**Find the tools you already built.** AID is a local macOS dashboard for
your Git projects, helper scripts and agent skills. It runs in your browser
on `127.0.0.1` and needs no cloud account.

You remember making page mockups last spring. Which repo had that script?
In this fictional workspace, [searching for `mockup`](docs/guides/work.md)
narrows **114 projects, 128 helpers and 55 skills** to three matches.
You get the script, the project it belongs to and a skill called `variants`
that you might have forgotten you had.

![Eight favourite cards in Work, including the mockup script, variants skill and running Northwind Shop preview](docs/images/work.png)

[Watch the tour](https://jochenrieger.github.io/aid/#tour) to see how to find
a tool by its description and star it alongside the projects you use most.

- **[Work](docs/guides/work.md)** finds Git projects in the folders you
  choose. [List tools in `TOOLS.yml`](docs/guides/work.md#list-your-tools)
  so you can search their descriptions and copy commands or skill names.
  Star the ones you use most. Start, open and stop
  [configured dev servers](docs/guides/server-controls.md) from the same page.
- **[Services](docs/guides/services.md)** helps you figure out what's using a
  port. Trace a local address to a process, container or DDEV project and
  check when AID last saw it.
- **[Artifacts](docs/guides/artifacts.md)** groups the screenshots, logs and
  scratch files left by agents and test runs. Preview a batch, keep the
  useful ones and move eligible leftovers to the Trash when you confirm.

## Quick start

AID needs macOS 15 or later on Apple silicon or Intel. In Terminal, run:

```sh
curl -fsSL https://raw.githubusercontent.com/jochenrieger/aid/main/scripts/install.sh | sh -s -- --version v1.0.0-rc.1
```

The commands here name the release candidate. Once `v1.0.0` is published, drop
`--version v1.0.0-rc.1` to get the latest stable release.

The [installer](scripts/install.sh) downloads the
[release](https://github.com/jochenrieger/aid/releases) for your Mac, checks it
against the release's `SHA256SUMS` and runs `aid setup`, which lists its changes
and asks before it installs. It needs no `sudo`, Go or Xcode.

Put options after `sh -s --`. To see the steps without downloading or changing
anything:

```sh
curl -fsSL https://raw.githubusercontent.com/jochenrieger/aid/main/scripts/install.sh | sh -s -- --version v1.0.0-rc.1 --dry-run
```

`--port`, `--workspace`, `--yes` and `--no-open` are passed to `aid setup`.

To update an existing installation, stop any servers you started through AID,
then run:

```sh
curl -fsSL https://raw.githubusercontent.com/jochenrieger/aid/main/scripts/install.sh | sh -s -- --version v1.0.0-rc.1 --update
```

The installer runs `aid service update` from the verified bundle without
prompting, then removes the temporary download. Add `--dry-run` to preview
the update. To keep a verified bundle for inspection or a
[manual update](docs/guides/troubleshooting.md#update), use `--download-only DIR`.

**The binaries are not yet Developer ID signed or notarized.** Apple has not
checked them, and macOS cannot show you who published them. The checksum
detects a damaged or incomplete download; it does not prove who built the
release, because it comes from the same place as the download. We expect the
command above to work without a Gatekeeper warning: files fetched with `curl`
do not carry the quarantine attribute, and the linker ad-hoc signs the Apple
silicon binaries, which macOS requires. The Intel binaries have no signature;
macOS does not require one there. This still needs confirmation on a fresh
macOS account. An archive downloaded with a browser is quarantined, and macOS
may block its binaries.

After installation, macOS shows a "Background Items Added" notice for AID's two
LaunchAgents, without a verified developer name. A managed Mac may block
unsigned binaries altogether.

### After installation

For a fresh installation, setup opens **Setup walkthrough** in **Work**. AID
suggests common project folders such as `~/Developer` and shows how many Git
repositories each one holds. Choose one, or enter the path of another folder.
The next screen shows the projects AID found, the apps listening on your Mac
and whether an Artifacts scan is ready. Services and Artifacts start with
default settings that you can change there or later in Settings. AID scans for
artifacts only when you start a scan. Reopen the walkthrough from Settings. If
you choose another source for the project list in Work settings, run
`aid setup --apply` to review and confirm that change.

AID uses port 3140 by default. For a new installation that needs another
port, pass `--port 3145` to the installer. To change an existing
installation, use `aid service restart dashboard --port 3145`.

While the v4 dashboard LaunchAgent is loaded, macOS reserves its loopback
port across crashes, restarts and same-port updates or rollbacks between
v4 releases. Check `aid service status` for the configured definition.
Upgrading to v4, rolling back to an older definition, changing the port or
removing AID unloads the job and signs out saved browsers. Close old tabs
first and use `aid open` to sign in again. Older definitions do not reserve
the port. The reservation does not cover `aid demo` or
`scripts/dev.sh`. Other loopback services can still receive cookies. See
[Known limits of sign-in](SECURITY.md#known-limits-of-sign-in).

The [first step of the walkthrough](docs/images/setup.png) shows the suggested
folders. AID saves your settings in its private state directory. All
screenshots use sample data.

The `aid` command is `~/.local/bin/aid`. If that directory is not on your PATH,
add it for future zsh sessions:

```sh
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.zshrc && source ~/.zshrc
```

You can also run `~/.local/bin/aid` directly. To register a workspace during
setup, run `aid setup --workspace ~/dev`. Add `--verbose` to list skipped
PATH entries. To open the running dashboard already signed in (exchanging a short-lived,
single-use loopback code for an `HttpOnly; SameSite=Strict` session cookie):

```sh
aid open
```

The browser then stays signed in, for up to 30 days without use. This assumes
a Mac that only you use: `aid open --revoke-all` signs out every browser, and
[Known limits of sign-in](SECURITY.md#known-limits-of-sign-in) explains why.

To inspect prerequisites on your Mac without changing anything:

```sh
aid doctor
```

To uninstall the service while keeping settings, run the following command.
To also remove eligible AID state, runtime, CLI links and Artifacts configuration,
use `aid service remove --purge`.

```sh
aid service remove
```

Older installations may have recorded "no project list" as the default. Setup
keeps it because it cannot tell the old default from your own choice. To turn
on project discovery, open **Work settings**, then **Source**, select **Find
projects with AID** and confirm the choice with `aid setup --apply`.

### Try it without installing

In a checkout, build AID and open it with synthetic sample data. This needs Go
and the Command Line Tools, but installs no LaunchAgents:

```sh
make build
./bin/aid demo
```

The demo uses a free loopback port and a temporary state directory. Press
Control-C to stop it and remove that directory.

### From source

Contributors need Go 1.26+ and the Xcode Command Line Tools (`clang` and the
macOS SDK for the Darwin cgo collector). Node 24+ is needed only for web tests
and the development reload watcher.

```sh
git clone https://github.com/jochenrieger/aid.git
cd aid
make setup
```

To build and install only the CLI, run `make install`. For a first
installation on another port, follow it with `./bin/aid setup --port 3145`.

To run the isolated development server with live reload on
`http://127.0.0.1:3141`:

```sh
./scripts/dev.sh
```

Use this live preview to try the walkthrough with your own project folder.
It keeps dashboard settings and Artifacts configuration and inventory in its
development state directory. For a sample-data tour instead, run
`./scripts/dev.sh --fixture healthy`. With sample data, AID cannot open folders on your Mac.

## Prerequisites and setup checks

The table below is generated from the requirement registry in
`internal/prerequisites`; a test fails when the two differ. Contributor rows
apply to source builds and tests; `aid doctor` does not require them for a
prebuilt installation.

Read-only Services container observation supports Docker Desktop, Colima, Lima,
Podman and OrbStack. DDEV Start and Stop require OrbStack with Engine API 1.54.

<!-- aid:prerequisites:begin -->
| Capability | Requirement | Needed for | Supported | Doctor reads |
| --- | --- | --- | --- | --- |
| core (required) | macOS | everything | macOS 15.0 or later on arm64 or amd64 | reads the macOS version from SystemVersion.plist |
| core (required) | User account | everything | an ordinary (non-root) account with a home directory in the user database | looks up the current user ID in the user database |
| core (required) | Private state directory | settings, names, token and history | absent, or a private directory of this account (owner-only permissions) | file metadata only; the token file is never read |
| core (required) | AID LaunchAgents | the page at login and project controls | both local.aid.dashboard and local.aid.control definitions | file metadata of the two definitions; launchctl is not called |
| work (optional) | Fixed project list | installations that read a project list set with --work-catalogue | a configured directory holding directory.json | the installed dashboard’s --work-catalogue argument and file metadata; projects found by AID are checked in Work |
| artifacts (optional) | Git | Artifacts classification | Git (any version that answers `git --version`) | finds git on the declared PATH and runs `git --version` |
| ddev (optional) | DDEV | DDEV project status and controls | Observation requires DDEV v1.23.0+. Live status supports verified local OrbStack, Docker Desktop, Colima, Lima and Podman sockets (Engine API 1.41+). Start/Stop requires DDEV v1.23.3+ and a verified local OrbStack socket supporting Engine API 1.54. | finds ddev on the declared PATH; never runs DDEV or Docker |
| tailscale (optional) | Tailscale | Tailscale Serve forwards in Services | the Tailscale application or command; never run by doctor | file metadata of the configured or standard Tailscale executable |
| contributor (required) | Go SDK | source builds and tests | Go 1.26 or later on PATH (or via AID_GO) | finds go via AID_GO or PATH and runs `go version` |
| contributor (required) | Command Line Tools | the Darwin cgo build of the native collector | clang and the macOS SDK from the Command Line Tools or Xcode | file metadata of the selected developer directory; nothing is run |
| contributor (required) | Node | web and browser tests and the development watcher | Node verified with 24.21.0; not needed by an installed AID | finds node on this shell's PATH and runs `node --version` |
<!-- aid:prerequisites:end -->

## Start, open and stop a project server

This example serves a project’s `public` folder on loopback. Use a Git project
listed in Work, with the AID control service installed, Python 3 on the
service’s PATH and port 8000 free. Create `public/index.html` with the text
you want to see, then save this as `.aid.yml` in the project root.

```yaml
servers:
  - id: preview
    label: Static preview
    url: http://127.0.0.1:8000/
    cwd: public
    command: ["python3", "-m", "http.server", "8000", "--bind", "127.0.0.1"]
```

In Work, open the project and choose **Start** for **Static preview**. Once
the server is ready, choose **Open** to view the page. Choose **Stop** to
end the session.

## Security model

- **Loopback only:** AID binds strictly to `127.0.0.1`, checks `Host` and
  same-origin `Origin` headers on writes, and never exposes remote ports.
- **Read-only observations:** Services observation never starts container
  engines, never modifies project state and never executes project commands.
- **Explicit process control:** Local server Start/Stop runs through an
  independent current-user supervisor (`aid-control`) and stops only owned
  sessions or explicitly verified listeners.
- **Reversible artifact purge:** Artifacts never unlinks files permanently and
  never purges automatically. Confirmed untracked, non-protected bundles move
  atomically to macOS Trash (`~/.Trash`) after six live safety gates pass.

See [SECURITY.md](SECURITY.md) for the full security model and vulnerability
reporting instructions.

## Guides

- [Work](docs/guides/work.md): projects, helper scripts, agent skills, favourites and search
- [Server controls](docs/guides/server-controls.md): `.aid.yml`, Start, Open and Stop
- [Services](docs/guides/services.md): sources, evidence, names and history
- [Artifacts](docs/guides/artifacts.md): scanning, triage and moving files to the Trash
- [Troubleshooting](docs/guides/troubleshooting.md): checks, port, updates, removal and known limits

## Contributing and roadmap

- [Supply your own project list or server declarations](docs/EXTENSIONS.md)
- [Roadmap](docs/ROADMAP.md): what the current release contains and what comes next
- [Changelog](CHANGELOG.md): what changed in each release
- [Contributing](CONTRIBUTING.md): build, test and pull-request guide
- [Artifacts CLI](tools/agent-artifacts/README.md): standalone CLI usage
- [License](LICENSE): MIT; the binaries include
  [third-party components](THIRD_PARTY_LICENSES) under their own licenses
