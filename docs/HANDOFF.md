# Release handoff

How to accept and publish a release. The current candidate is `v1.0.0-rc.2`;
the Fresh-Mac pilot below is the last gate before `v1.0.0`. The
[roadmap](ROADMAP.md#next) lists what comes next.

## Source release acceptance

The hosted macOS CI job already installs with the one-line installer on a
clean runner, signs in and removes AID. What remains needs a real Mac: the
published download, the default port, a reboot and Safari. The colleague pilot
(option 3) is the chosen path; the VM is the automated fallback. Any of three
environments can satisfy the check without disturbing an existing daily
installation on port `3140`:

| Option | Setup effort | Coverage and trade-offs |
| --- | --- | --- |
| **1. Disposable macOS VM** (Tart `macos-tahoe-vanilla`) | 24 GB download and a 50 GB sparse virtual disk; plan for about 35 GB free. Nothing to install in the guest, since the installer needs no Go or Xcode. Free it with `tart delete` and `tart prune`. | Strictest check: blank macOS, exact default port `3140` with the one-line installer, true reboot with automatic GUI login, and automatable over SSH/VNC. |
| **2. Disposable local macOS user account** | Minimal (~1 minute in System Settings, no VM download; needs system-wide Go such as `brew install go`). | Tests real macOS `launchd` LaunchAgents, empty home, stock zsh, Safari session and logout/login persistence. Shares host `/opt/homebrew` and tools, and must pass `--port 3145` (or another free port) to avoid colliding with a host installation on `3140`. |
| **3. Real-world pilot on a colleague's MacBook** (installing from the public GitHub repo) | Zero VM or extra account setup on the maintainer's Mac; the colleague runs the one-line installer with `--version v1.0.0-rc.2` until a stable release exists. | Tests real prerequisites, default port `3140`, real projects and unscripted first-run usability. Relies on user feedback rather than automated assertions. |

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

## Updating an installation with data

Before a release, also update an installation that already holds data:

- Projects, favourites, groups, thumbnails and server controls are the same
  afterwards, and no command or hook runs that was not allowed before
- Saved names, history, source switches and Artifacts settings and decisions
  are kept, also after a restart
- An interrupted update and a rollback leave both jobs working and saved
  edits in place, and never stop a running project
- An installation that AID does not recognise is refused before any change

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
