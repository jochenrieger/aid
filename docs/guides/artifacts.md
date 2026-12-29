# Artifacts: review leftover files

After a few rounds of design changes, you might have dozens of screenshots
and only one set worth keeping. Artifacts groups related files into bundles.
Preview the results, keep the final set and review older ones for the Trash.

Nothing is scanned or moved on its own.

## What counts as a bundle

A bundle is a folder or a group of files that AID treats as one item. A scan
looks for:

- output folders such as `artifacts`, `outputs`, `screenshots`,
  `test-results`, `playwright-report`, `tmp` and `.agent-tmp`
- loose files that look like leftovers, such as screenshots, recordings,
  traces and logs

Dependency and build folders such as `node_modules`, `vendor`, `dist` and
`build` are skipped, as are credential and settings files. A label such as
"Guess: ephemeral" comes only from names and types. It decides nothing.

## Run a scan

1. Open **Artifacts**. If you see **Review scan folders**, check the suggested
   folders and choose **Save Artifacts settings**.
2. Choose **Scan folders**.

In the **By project** layout, **Rescan** updates a single project. Scanning
needs Git.

## Choose what to scan

Open **Settings** and go to **Artifacts scanning**.

**Scanned & protected folders** are the folders to look in. Each has a mode:

| Mode | Use it for |
| --- | --- |
| **Discover projects** | A folder that contains projects |
| **Folder of outputs** | A folder that contains only outputs |
| **Top level only** | The top level of a folder |
| **Protected (read-only)** | A folder whose contents must never be moved |

**Max depth** limits how many folder levels are visited. New profiles start
with your workspace folders (or common project folders such as `~/dev` if none
are registered yet), the temporary folders of your Mac, and protected entries
for the folders of common coding tools.

**Custom exclusions** skip files or folders by name, such as `fixtures` or
`*.bak`. Paths are not accepted.

**Coding tool folders** adds an overview of storage used by Claude Code, Codex,
Cursor, Gemini, T3 Code and the shared `/tmp`. These entries appear under
**Protected** as read-only summaries: size, age, largest folders and worktree
counts, with no previews. AID never moves them.

A scan stops at 100,000 files or 90 seconds by default and then reports partial
coverage. All folders share these limits, so a large one does not keep the
others from being scanned. **Partial scan** names the folders that were not
finished and the largest bundle in each. Add an exclusion for it, or use
**Rescan** for one project at a time.

## Decide what happens to a bundle

Select a bundle under **Needs review** to see its files, Git status and
previews. Then choose:

| Decision | Effect |
| --- | --- |
| **Ephemeral** | Not needed any more. Goes to **Trash queue**. |
| **Task** | Needed for 7, 14 or 30 days. Listed under **Task & deferred**. Moves to **Trash queue** when the time is up, or earlier if its linked Git branch is merged. |
| **Keep** | Stays. Listed under **Keep & archive**. |
| **Archive** | Marks the bundle as one to preserve elsewhere. AID does not copy or move it. Listed under **Keep & archive**. |
| **Defer** | Decide later, optionally after 7, 14 or 30 days. Until then the bundle is listed under **Task & deferred**. |

A decision never moves a file. After saving, **Undo** is offered for a few
seconds. If the files change later, the bundle returns to **Needs review**.

Only **Keep** and **Defer** are available for bundles that are protected,
incompletely scanned, tracked by Git or of unknown Git status.

Select several bundles to decide on them together. Inside the list, `j` and `k`
move, `e` marks ephemeral, `t` marks a 7-day task, `x` selects and `?` shows all
shortcuts.

## Previews

AID previews PNG, JPEG and GIF images, and the first 40 lines (up to 8 KiB) of
common text files. HTML is shown as plain text and never rendered. AID does
not preview WebP or SVG files, protected bundles or sensitive files. If a file
changed since the scan, rescan to preview it.

## Move bundles to the Trash

1. Open **Trash queue**.
2. Choose **Move N items to Trash**. It takes the whole queue, up to 100
   bundles at a time. To leave a bundle out, change its decision first.
3. Check the listed paths and confirm.

Just before moving, AID checks every item again. It refuses an item that:

- changed since the scan
- contains files tracked by Git
- is open in a running process
- is protected

Refused items stay where they are, with the reason shown. Items changed in the
last five minutes are held back too. If that is the only problem, you can move
them anyway in a second step.

If only some files of a bundle move, AID says so. The remaining files stay and
need your review.

AID cannot check a bundle with more than 5,000 files one by one, so it never
moves it. You can still review it and decide. It stays in the **Trash queue**,
marked **Too large to move**; move the folder in Finder instead, then scan again.
If the scan results as a whole grow too large to save, AID shortens the longest
file lists first, which can affect smaller bundles too.

Items go to the Trash on the same volume only. Disk space is freed when you
empty the Trash.

### Recover a moved item

Open the Trash in Finder and drag the item back to its folder. Finder's
**Put Back** may not be available, because AID moves the files directly. A name
that was already taken in the Trash gets a suffix.

The original and new locations are recorded in
`~/.local/share/agent-artifacts/purge-log.jsonl`. Once you empty the Trash, AID
cannot recover anything.

## Use the command line

The `agent-artifacts` command offers the same workflow without the dashboard,
and lets agents declare temporary files up front. See the
[Artifacts CLI](../../tools/agent-artifacts/README.md).
