# AID

AID is a macOS dashboard for the projects, services and development files on
your machine. Open it in your browser on `127.0.0.1`.

- **Work:** project launcher with groups, personal aliases, favourites,
  worktree grouping and explicit Start/Open/Stop controls for declared local
  servers through a separate supervisor.
- **Services:** read-only observation of native listeners, Tailscale Serve
  routes, DDEV projects, containers and user LaunchAgents, with evidence,
  history and persistent friendly names. A listening port is never treated as
  application health.
- **Artifacts:** bounded read-only scanning of leftover AI agent and tool
  outputs, visual triage with raster/text previews, lifespan rules and
  explicit, live-gated reversible purge to macOS Trash.

![Work showing example projects with Start, Stop and Open controls](docs/images/work.png)

## Quick start (from source)

Prerequisites: macOS 15.0+, Go 1.26+, Xcode Command Line Tools (`clang` and
macOS SDK for the Darwin cgo collector). Node 24+ is needed only for web tests
and the development reload watcher.

```sh
git clone https://github.com/jochenrieger/aid.git
cd aid
make setup
```

For a fresh installation, setup opens **Setup walkthrough** in **Work**. Enter
the folder that contains your projects. AID discovers Git repositories and
worktrees there. Review or skip Services and Artifacts, then inspect a project
or finish with an empty workspace. Starting a local server is optional. Reopen
the walkthrough from Work to continue. If you deliberately stage
a different catalogue provider in Work settings, run `aid setup --apply`
to review and confirm that change.

AID uses port 3140 by default. For a new installation that needs another
port, run `make install` and then `./bin/aid setup --port 3145`. To change an existing
installation, use `aid service restart dashboard --port 3145`.

The [first step of the walkthrough](docs/images/setup.png) shows where to enter
your project folder. AID saves your settings in its private state directory.
The Work screenshot above uses sample projects.

To build and install the CLI separately, run `make install`. To use `aid` in
future zsh sessions, follow the PATH hint printed by the installer:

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

To run the isolated development server with live reload on
`http://127.0.0.1:3141`:

```sh
./scripts/dev.sh
```

Use this live preview to try the walkthrough with your own project folder.
It keeps dashboard settings and Artifacts configuration and inventory in its
development state directory. For a sample-data tour instead, run
`./scripts/dev.sh --fixture healthy`. Sample mode cannot validate folders on your Mac.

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

Older installations may have recorded `none` as the default catalogue choice.
Setup preserves it because the record cannot distinguish the old default from
an explicit choice. To enable project discovery, select the bundled catalogue
in Work setup and apply the choice.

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
| work (optional) | Fixed Work catalogue | installations that pin a catalogue with --work-catalogue | a configured directory holding directory.json | the installed dashboard’s --work-catalogue argument and file metadata; bundled workspace discovery is checked in Work |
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

## Contributing and roadmap

- [Publish an external catalogue or register a custom surface manifest](docs/EXTENSIONS.md)
- [Roadmap](docs/ROADMAP.md): vertical-slice plan toward v1.0 public release
- [Contributing](CONTRIBUTING.md): build, test and pull-request guide
- [Artifacts CLI](tools/agent-artifacts/README.md): standalone CLI usage
- [License](LICENSE): MIT
