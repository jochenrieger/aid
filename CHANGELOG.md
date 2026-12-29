# Changelog

What changed for users in each AID release. A release candidate without its own section is described by the section of the version it leads to.

## [v1.0.0]

Changes since `v0.9.0-rc.4`.

**After updating**

- The first update to v1.0 signs out saved browsers. Close old tabs and run `aid open` to sign in again.
- Versions before v1.0 stored versioned Homebrew folders in the jobs' `PATH`. Run `aid service restart dashboard --path "$PATH"` and `aid service restart control --path "$PATH"` once to replace them.
- DDEV projects listed by an external catalogue now need a `type: ddev` server in `.aid.yml` for Start and Stop. Folders chosen in Work setup keep their automatic controls.

**Installation and service**

- macOS reserves the dashboard's port while its LaunchAgent is loaded, so no other program can take it during a crash, a restart or a same-port update. This uses `launchd` socket activation and LaunchAgent definition v4.
- Homebrew upgrades no longer remove tools such as DDEV from AID's `PATH`. AID keeps the folders as you declared them, checks every symlink on the way, checks again when a job starts and skips unsafe entries. `aid service status` lists missing and unsafe entries, with `--json` under `pathIssues`.
- `scripts/install.sh --update` updates a prebuilt installation with one command.
- An update refuses an installation it does not recognise before it changes anything.

**Work**

- Work settings has one place to create, rename and delete groups and to move several projects at once.
- Setup actions appear only where they work and say what is missing.
- A DDEV site started from AID on OrbStack no longer loses its Start and Stop controls a few minutes after it is ready.

**Services**

- LaunchAgents are marked when their program is missing or not executable, when a `PATH` folder is missing, or when they last exited with code 78 (`EX_CONFIG`).
- DDEV 1.25.6 no longer shows an "untested" notice.

**Artifacts**

- Large workspaces scan about five times faster: 5 instead of 24 seconds for a sample workspace with 48,500 files.
- Scan folders share the time and file limits in turns, so one large folder no longer keeps the others from being scanned.
- Saved results are smaller and stay below 64 MiB. Protected bundles and bundles with more than 5,000 files keep 25 example files and exact totals, marked `members_truncated`.
- Bundles with more than 5,000 files are marked **Too large to move**. All other moves to the Trash still pass the same live safety checks.
- A failed scan shows the reason, and a scan that reaches a limit names the unfinished folders and what to do.

**Stable contracts**

- The file formats `aid-directory/1`, `aid/v1` (`.aid.yml`), `aid-tools/1` (`TOOLS.yml`) and `agent-artifacts.roots/v1` are stable. Existing `cag-tools/1` files keep working.
- The local HTTP API under `/api/v1/` serves AID's own interface and command line. It only gains additions within v1.
- `ai-dashboard` and `ai-dashboard-runtime` are AID's permanent folder names, kept from its earlier name so existing installations stay intact.

## [v0.9.0-rc.4]

- Project thumbnails in Work, taken of a project's own running local server or chosen by you.

## [v0.9.0-rc.3]

- Header controls stay on one row at laptop widths.
- Updated walkthrough screenshots, and a guide to finding scripts and skills across a large workspace.

## [v0.9.0-rc.2]

- One-line installer with prebuilt, checksummed bundles for Apple silicon and Intel.
- Browsers stay signed in across restarts, for up to 30 days without use. `aid open --revoke-all` signs out every browser.
- Two-screen setup walkthrough with suggested project folders.
- `aid demo` shows sample data without installing anything.
- User guides, including `TOOLS.yml`, and plain wording across the interface.

## [v0.9.0-rc.1]

- First public source release, with Work, Services, Artifacts and local server controls.
