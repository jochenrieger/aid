# Troubleshooting and maintenance

## Check your Mac

```sh
aid doctor
aid service status
```

`aid doctor` checks requirements and changes nothing. Items under **Core** are
required; the others are optional. It does not test whether the jobs run or
whether DDEV and Tailscale work. Add `--json` for machine-readable output.

`aid service status` shows the two background jobs, their installed version
(a Git revision) and whether the dashboard answers. It also names entries of
each job's `PATH` that are missing or unsafe; `--json` lists them as `pathIssues`.

If the shell cannot find `aid`, run `~/.local/bin/aid` or follow the PATH hint in
the [README](../../README.md).

## Sign in

```sh
aid open
```

This opens the dashboard in your browser, already signed in. That browser stays
signed in for 30 days after its last use and for 90 days at most, also when AID
or your Mac restarts. Run `aid open` again when you see the sign-in page.

You may see it sooner:

- Safari may remove the saved sign-in after 7 days without a visit.
- A browser that cannot store the sign-in, for example in a private window,
  keeps it for 24 hours or until AID restarts.
- Changing AID's port or replacing `auth.token` signs every browser out.

To sign out every browser, run `aid open --revoke-all`. It then signs you in
again. Use it if someone may have copied your browser profile, or if another
account on this Mac may have used AID's port while AID was stopped. See
[Known limits of sign-in](../../SECURITY.md#known-limits-of-sign-in).

If the browser does not open, `aid open --no-open` prints a one-time address.
Treat it like a password. You can also paste the token from the `auth.token`
file in the [state folder](#where-aid-keeps-its-files) into the sign-in page.

## No projects in Work

- Run `aid workspace list` to check that your folder is registered.
- Choose **Refresh** in Work. A new collection can take a moment.
- If discovery is off, open **Work settings**, then **Source**. Select
  **Find projects with AID**, choose **Save this choice** and run
  `aid setup --apply` in a terminal to confirm it.

[How projects are found](work.md#how-projects-are-found) explains what is
skipped. For missing Start buttons, see
[Server controls](server-controls.md#if-the-controls-do-not-appear-or-start-is-disabled).

## A tool is missing after an upgrade

The two jobs search the `PATH` recorded when AID was installed. If
`aid service status` prints `PATH warnings`, record your current one:

```sh
aid service restart dashboard --path "$PATH"
aid service restart control --path "$PATH"
```

Stop servers you started through AID before restarting `control`.

AID stores entries as you declare them, so `/opt/homebrew/bin` and
`/opt/homebrew/opt/FORMULA/bin` keep working after `brew upgrade`. Avoid
versioned `Cellar` folders, which Homebrew deletes. AID versions before v1.0
stored those even if you declared the stable folder; run the commands above
once to replace them.

When a job starts, it writes missing and unsafe entries to its log and does not
search the unsafe ones. An entry is unsafe if another account could change the
folder or a symlink leading to it.

## Change the port

```sh
aid service restart dashboard --port 3145
aid open
```

Changing the port signs out all saved browsers. Close old tabs first.
AID keeps the new port for later restarts and updates. If the port is in
use, AID changes nothing.

## Update

Stop any servers you started through AID first. The update refuses to replace
the control job while they run. Your settings are kept.

For a prebuilt installation, run:

```sh
curl -fsSL https://raw.githubusercontent.com/jochenrieger/aid/main/scripts/install.sh | sh -s -- --update
```

The installer verifies the release, runs the new bundle's `aid service update`
without prompting and removes the download even if the update fails. Without
`--version`, it uses the latest stable release; if you run a prerelease, pass
`--version vX.Y.Z` to choose a specific build, or `--dry-run` to preview the steps.

To inspect the bundle first or update offline later, download it into a new
directory. When ready, run the second command using the new bundle's `aid`.
An older installed `aid` may not accept a newer bundle.

```sh
curl -fsSL https://raw.githubusercontent.com/jochenrieger/aid/main/scripts/install.sh | sh -s -- --download-only ~/aid-update
~/aid-update/bin/aid service update --bundle ~/aid-update
```

You can delete `~/aid-update` afterwards.

For an installation built from source, run these commands inside a checkout
with no uncommitted changes:

```sh
git pull
aid service update --source
```

To return one job to its previous version, run
`aid service rollback dashboard` or `aid service rollback control`.
The first upgrade to dashboard definition v4 and a rollback to an older
definition both sign out saved browsers. Run `aid open` to sign in again.
Older definitions do not reserve the port while the dashboard is down.

## Uninstall

Stop servers that AID started, then run:

```sh
aid service remove
```

This signs out all saved browsers, removes the background jobs and keeps
your settings. To delete AID's settings, history and installed files as well:

```sh
aid service remove --purge
```

This is permanent. It removes the Artifacts configuration only if you never
changed it, and it leaves the Artifacts inventory and decisions in
`~/.local/share/agent-artifacts`. Your projects are not touched.

## Where AID keeps its files

| Location | Contents |
| --- | --- |
| `~/Library/Application Support/ai-dashboard` | State folder: settings, names, favourites, history and the sign-in token |
| `~/Library/Application Support/ai-dashboard-runtime` | Installed versions and `logs` |
| `~/Library/LaunchAgents` | `local.aid.dashboard.plist` and `local.aid.control.plist` |
| `~/.config/aid/artifacts.json` | Artifacts scan settings |
| `~/.local/share/agent-artifacts` | Artifacts inventory, decisions and purge log |

`ai-dashboard` and `ai-dashboard-runtime` are AID's permanent folder names,
kept from its earlier name so existing installations stay intact.

The state folder is private to your account. Do not share `auth.token`.

To delete only the saved change history that Services shows, delete
`history.jsonl` in the state folder and restart the dashboard right away. From
then until the restart, AID records no history that lasts.

```sh
rm ~/Library/Application\ Support/ai-dashboard/history.jsonl
aid service restart dashboard
```

AID deletes entries older than seven days by itself.

## Known limits

- AID runs on macOS 15 or later and is reachable only from the same Mac.
- Work finds Git repositories. Other folders must be included by hand.
- Start needs an `.aid.yml` or a DDEV project. Detected commands can only be
  copied. Docker Compose projects have no Start button.
- DDEV Start and Stop work with OrbStack only. Services can show DDEV projects
  and containers from other engines. See [DDEV setup and hooks](server-controls.md#ddev)
  if a project behaves differently in Work and in a terminal.
- AID does not keep the output of servers it starts.
- Services shows processes of your own account. Scheduled work covers
  `~/Library/LaunchAgents`, not system jobs or cron. Binary property lists
  there are not read.
- Tailscale routes show configuration. AID does not test whether they are
  reachable.
- Artifacts cannot move files to the Trash across volumes.

For the security model and how to report a vulnerability, see
[SECURITY.md](../../SECURITY.md).
