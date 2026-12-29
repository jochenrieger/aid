# Release handoff

How to accept and publish a release. The [roadmap](ROADMAP.md#next) lists what
comes next.

## Source release acceptance

The [macOS CI job](CI.md#native-macos-release-checks) installs, updates and removes
AID on a hosted Mac. A fresh Mac still has to show that the published download,
the default port `3140`, a restart and Safari work.

- **Chosen path:** a colleague installs the published release on their own MacBook.
  This also tests real projects and first use without help.
- **Fallback:** a disposable macOS VM (Tart `macos-tahoe-vanilla`). It needs a 24 GB
  download and about 35 GB of free space. Remove it with `tart delete` and
  `tart prune`.

Neither needs Go or Xcode, and neither touches a daily installation.

1. Follow the [quick start](../README.md#quick-start) in the stock shell, with
   Safari as the default browser. Confirm that setup opens a signed-in page in the
   Setup walkthrough, on **Where do you keep your projects?**
2. Create an empty folder such as `~/Developer` and choose it: select **Use
   this folder** if AID suggests it, otherwise enter its path. Confirm that
   **What AID found** reports no Git repositories, then select **Finish**. Add
   a Git project to the folder. Open **Settings**, select **Setup walkthrough**,
   and select **Check again** in the Projects card. Select the project's name
   there to inspect it.
3. Follow the [server example](../README.md#start-open-and-stop-a-project-server).
   Start the server, open its page, stop it and confirm its port closes.
4. Change an optional setting and restart the Mac. Before running any `aid`
   command, open `http://127.0.0.1:3140` in Safari. Confirm that you are
   still signed in, and the setting and the project are there. Then run
   `~/.local/bin/aid service status` and confirm that both jobs answer.
5. Remove the service with `~/.local/bin/aid service remove --purge`. Confirm that
   its LaunchAgents stop and the project files remain intact.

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

1. Set the version in `internal/model/model.go` and `api/openapi.yaml`, describe it
   in [`CHANGELOG.md`](../CHANGELOG.md) and merge to `main`.
2. Run the [release gate](TESTING.md#the-three-gates) on that commit.
3. Run the publish script from that checkout. `--target` is a clean checkout of the
   public repository.

```sh
./scripts/publish-release.sh --target <dir> --version vX.Y.Z --summary "<text>"          # dry run
./scripts/publish-release.sh --target <dir> --version vX.Y.Z --summary "<text>" --apply  # commit and tag locally
./scripts/publish-release.sh --target <dir> --version vX.Y.Z --push                      # push that commit and tag
```

- `--apply` replaces everything in the target except `.git`, including ignored
  files. Both checkouts must be clean, on `main` and level with their remotes.
- `--push` needs exactly the commit and tag that `--apply` made.
- The script never force-pushes.
