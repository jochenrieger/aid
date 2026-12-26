# Work: find projects, helpers and agent skills

Work is the first page you see after signing in. It brings the Git projects
in your workspace folders and the tools they declare into one search.

**Remember the task but forgot the repo?** Choose **All**, press `/` and type
a word like `mockup`. In the [sample workspace](../../README.md), that finds
Brand Kit, its mockup script and the `variants` skill. The skill matches
because its description mentions a mockup. Choose **Copy** to get the command
or skill name. Select the star to keep it in **Favourites**.

![Searching for mockup across 114 projects, 128 helpers and 55 skills](../images/search.png)

## Add a workspace folder

A workspace folder is the parent folder that holds your projects, for example
`~/dev`. You choose the first one during setup, described in the
[README](../../README.md). To add another:

1. In **Work**, choose **Work settings**, then **Workspace**.
2. Enter the folder path and choose **Check folder**.
3. Confirm the path, then choose **Add another folder**.

**Confirm folder and continue** does something else: if a folder is already
registered, it replaces the primary one.

You can do the same in a terminal:

```sh
aid workspace add ~/dev
aid workspace list
aid workspace remove ~/dev
```

Removing a workspace folder only removes it from AID. Your files stay.

AID accepts up to 16 workspace folders. They must not overlap, and each must
be a folder you own on a local APFS or Mac OS Extended volume, writable only
by your account. Your home folder itself, `~/Library` and system folders are
refused.
Enter the real path, not a symbolic link.

## How projects are found

- A folder that contains `.git` is a project. AID does not look for further
  projects inside it.
- Symbolic links are not followed. Common dependency and output folders such
  as `node_modules`, `vendor`, `dist`, `build` and `tmp` are skipped.
- Linked Git worktrees belong to one project. The list shows its main folder;
  the project details list the others under **Project folders**. If AID
  cannot tell which folder is the main one, choose it there.
- A folder without Git is not found automatically. Open **Work settings**,
  then **Projects**, use **Search folders** and choose **Include folder** for
  that folder. This is not offered for a project list from another program.

AID collects the list about every five minutes. Choose **Refresh** to ask for
a new collection now.

The project name comes from the first heading of `README.md`, or else the
folder name. The description comes from `package.json` or the README. A
`name` or summary in an optional `PROJECT.yml` takes precedence.

AID also detects common commands: the `dev`, `start` and `serve` scripts in
`package.json`, the `dev`, `run`, `serve` and `start` targets in a `Makefile`,
and `ddev start`. Work offers these with **Copy**. Copying never runs them. To get
a **Start** button, see [Server controls](server-controls.md).

## List your tools

AID discovers Git projects automatically. To make a script, CLI or agent
skill searchable, list it in `TOOLS.yml` at the project root. Write the
summary using words you would search for months later. Here is the pair
from the mockup example.

```yaml
schema: aid-tools/1
tools:
  - id: mockup
    summary: Render a page mockup from a short brief.
    kind: script
    path: scripts
    entry: scripts/mockup.py
    interfaces:
      - {kind: command, name: python3 scripts/mockup.py --brief brief.md}
  - id: variants
    summary: Turn a page mockup into three design alternatives.
    kind: skill
    path: skills/variants
    entry: skills/variants/SKILL.md
    interfaces:
      - {kind: skill, name: variants}
```

- `schema` is optional and defaults to `aid-tools/1` (existing `cag-tools/1`
  files continue to work).
- Each tool needs `id`, `summary`, `kind` (`cli`, `script`, `skill`,
  `workflow` or `app`), `path` and `entry`. Both paths are relative and must
  exist inside the project; `entry` must be a file.
- Skills are listed under **AI Skills**, other kinds under **Helper**.
- `interfaces` are optional: Work offers `command` (except for `app`) and
  `skill` entries with **Copy**, and shows `workflow` entries in details.
  Copying never runs them.
- Errors appear in the project details. An invalid file (or an invalid
  `PROJECT.yml`) keeps the last valid tools, or lists none.

Other fields and limits: [tools schema](../../internal/catalogue/internal/schema/tools.schema.json).

## Groups and personal names

Groups are your own labels for sorting projects. Create, rename, reorder and
delete them in **Work settings** under **Groups**, or choose **Manage groups**
in the filter next to the search in **Projects**. Projects without a group are
listed under **Unassigned**.

To put projects into groups:

1. Under **Projects** on the same page, narrow the list with the search, the
   current group or, if your project list has more than one, the collection.
2. Tick the projects, or choose **Select all shown**. Your selection stays
   while you change the filters.
3. Under **Move to**, choose a group, **Unassigned** or **New group**, then
   choose **Move**.

AID saves the whole move at once and names each project it could not move, with
the reason. The number next to a group shows its projects in the same list.

This needs a workspace folder and a confirmed source of the project list. The
page tells you which one is missing. You can create groups before that.

A project with several folders and no main folder can be in a group, but Work
lists it under **Unassigned** until you choose its main folder. **Choose main
folder** in its row opens the details where you do that.

To change the group or the name of one project, choose **Edit** in its row, or
open its details in Work and choose **Edit group / name**. Leave the name blank
to use the original name.

When you delete a group, you choose where its projects go. Groups and names
are private to AID. They never rename folders or change project files.

## Favourites

Select the star on a project, helper or skill to add it to **Favourites**.
To change the order, drag a card or focus it and press Option+Arrow.
Option+1 to Option+9 launch the first nine favourites.

Favourites, their order, the layout and the opening tab are saved by AID, so
every browser that signs in to the same AID sees them.

## Tabs, search and layout

- **Favourites**, **Projects** and **All** are the tabs you need for projects.
  **Helper** and **AI Skills** list tools; see [List your tools](#list-your-tools).
- The search field covers the current tab. It matches names, descriptions,
  groups, commands and addresses. If there are matches elsewhere, choose
  **Search all**.
- In **Projects**, the filter next to the search narrows the list to a group.
- The button beside the tabs switches between a compact list and cards.
  Favourites are always cards.

| Key | Action |
| --- | --- |
| `/` | Go to the search field |
| Up, Down | Move between projects |
| Enter | Launch the selected project |
| Shift+Enter | Open its details |
| Cmd+K | Open the command palette |

Launch opens the project's address or copies its command. If the project has
server controls for that address or command, launch opens the server when it
is ready, and the details otherwise. It never starts or stops a server.

## Project details

Select a project's name to open its details: folders and branches, addresses,
commands with **Copy**, local servers, and where the information came from.

After an artifact inventory has been loaded, projects with leftover files also
show a link to them in [Artifacts](artifacts.md).

## Project thumbnails

Cards show a picture of the project, or its title when there is none. Change
it in the project's details under **Thumbnail**:

- **Take a picture** opens the project's own running local server in a hidden
  browser and keeps what it shows. The server must be ready, and AID must have
  started it or recognised it as the project's own; see
  [Server controls](server-controls.md). It needs macOS and an installed
  Chrome, Edge, Brave or Chromium.
- **Choose an image** keeps a PNG, JPEG or WebP you pick, cut to the card's
  shape.
- **Remove** forgets the picture.
- **Never show a thumbnail** keeps the title and takes no picture of this
  project. If the project's ID changes later, set it again.

**Take missing project thumbnails from running local servers**, below the
project list, takes pictures by itself for projects that have none. It is off
until you switch it on, takes one picture at a time and never replaces one.
After a failure it waits a day, or until the server's address changes or AID
restarts. A picture can show private content, so set such projects to never
before you switch it on.

The hidden browser reaches only this Mac and has none of your logins. A page
that loads fonts or images from the internet is pictured without them. A page
that embeds another local page is pictured with it. AID hides cookie dialogs
but never presses anything. Error pages, sign-in pages and blank pages are
refused, and the details say why. Pictures stay in AID's private state
directory.

## When the project list cannot be read

The browser keeps a copy of the last project list. If a read fails after you
sign in, Work shows that copy with its original dates. **Clear saved browser
copy** removes it and keeps your favourites and layout. Logging out removes
the copy too.

Work can also read a project list that another program produces. See
[External project lists](../EXTENSIONS.md).
