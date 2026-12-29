# Work: find projects, helpers and agent skills

When you remember what a tool does but not where it lives, search for it in
Work. Choose **All**, press `/` and type a word from its description. In the
picture, `mockup` finds a project, its script and the `variants` skill.

Choose **Copy** to copy a command or skill name. Copying never runs anything.

![Searching for mockup across 114 projects, 128 helpers and 55 skills](../images/search.png)

## Tabs, search and layout

| Tab | What it shows |
| --- | --- |
| **Favourites** | Everything you starred, always as cards |
| **Helper** | Scripts, command-line tools, workflows and apps from [`TOOLS.yml`](#list-your-tools) |
| **Projects** | Your projects. The filter next to the search narrows them to a group or to **Unassigned**. |
| **AI Skills** | Agent skills from `TOOLS.yml` |
| **All** | Everything |

The search covers the current tab: names, descriptions, groups, commands and
addresses. If there are matches elsewhere, choose **Search all**. The button
beside the tabs switches between a compact list and cards.

| Key | Action |
| --- | --- |
| `/` | Go to the search field |
| `Up`, `Down` | Move between results |
| `Enter` | Launch the selected result |
| `Shift+Enter` | Open its details |
| `Option+1` to `Option+9` | Launch one of the first nine favourites |
| `Cmd+K` | Open the command palette |

Launch opens the address or copies the command. It never starts or stops a
server. If [server controls](server-controls.md) match that address or command,
launch opens the server when it is ready, and the details otherwise.

## Favourites

Select the star on a project, helper or skill. To change the order, drag a card
or focus it and press `Option` with an arrow key.

AID saves favourites, their order, the layout and the opening tab. Every
browser that signs in to the same AID sees them.

## Add a workspace folder

A workspace folder is the parent folder that holds your projects, for example
`~/dev`. You choose the first one during setup. To add another:

1. In **Work**, choose **Work settings**, then **Workspace**.
2. Enter the folder path and choose **Check folder**.
3. Confirm the path, then choose **Add another folder**.

**Confirm folder and continue** replaces the main workspace folder instead:

- Folders you included by hand from the old one disappear from Work.
- If AID finds your projects, your names, groups and main-folder choices no
  longer apply. Switching back does not restore them.

Rules for workspace folders:

- Up to 16 folders that do not overlap
- A real path, not a symbolic link
- Owned by you and writable only by your account
- On a local APFS or Mac OS Extended volume
- Not your home folder itself, `~/Library` or a system folder

In a terminal, `aid workspace add ~/dev` adds a folder and `aid workspace list`
shows them all. `aid workspace remove ~/dev` removes a folder from AID only.
Your files stay.

## How projects are found

- A folder that contains `.git` is a project. AID does not look for further
  projects inside it.
- AID skips symbolic links and common dependency and output folders such as
  `node_modules`, `vendor`, `dist`, `build` and `tmp`.
- Linked Git worktrees belong to one project. The list shows its main folder,
  and the project details list the others under **Project folders**. If AID
  cannot tell which folder is the main one, choose it there.
- A folder without Git must be included by hand. Open **Work settings**, then
  **Projects**, use **Search folders** and choose **Include folder**.

AID updates the list about every five minutes. Choose **Refresh** to look again
now.

Work can also read a [list that another program produces](../EXTENSIONS.md).
Folders cannot be included by hand there, and **Reload** reads the saved list
again.

| Shown in Work | Where it comes from |
| --- | --- |
| Name | `name` in an optional `PROJECT.yml`, else the first heading of `README.md`, else the folder name |
| Description | The summary in `PROJECT.yml`, else `package.json` or the README |
| Commands | `dev`, `start` and `serve` scripts in `package.json`; `dev`, `run`, `serve` and `start` targets in a `Makefile`; `ddev start` |

Work offers detected commands with **Copy** only. To get a **Start** button, see
[Server controls](server-controls.md).

## List your tools

To make a script, CLI or agent skill searchable, list it in `TOOLS.yml` at the
project root. Write the summary with words you would search for months later.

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

| Field | Meaning |
| --- | --- |
| `id`, `summary` | Required. The name and the text the search covers. |
| `kind` | Required. `cli`, `script`, `skill`, `workflow` or `app`. |
| `path`, `entry` | Required. Relative paths that exist inside the project. `entry` must be a file. |
| `interfaces` | Optional. Work offers `command` (except for `app`) and `skill` entries with **Copy** and shows `workflow` entries in the details. |

Errors appear in the project details. While `TOOLS.yml` or `PROJECT.yml` is
invalid, AID keeps the last valid tools if it has them.

The [tools schema](../../internal/catalogue/internal/schema/tools.schema.json)
lists all fields and limits.

## Groups and personal names

Groups are your own labels for sorting projects. Create, rename, reorder and
delete them in **Work settings** under **Groups**, or choose **Manage groups**
in the filter of the **Projects** tab.

To move several projects at once:

1. In **Work settings**, open **Groups**. Under **Projects**, narrow the list
   by name, group or collection.
2. Tick the projects or choose **Select all shown**. Your selection stays while
   you change the filters.
3. Under **Move to**, choose a group, **Unassigned** or **New group…**, then
   choose **Move**.

AID lists each project it could not move, with the reason.

To change one project, choose **Edit** in its row, or **Edit group / name** in
its details. Leave the name blank to use the original name.

- Moving projects needs a workspace folder and a confirmed source of the
  project list. You can create groups before that.
- A project without a main folder is listed under **Unassigned**. Select
  **Choose main folder** in its row, pick the folder and choose **Use as main
  folder**.
- When you delete a group, you choose where its projects go.
- Groups and names stay in AID. They never rename folders or change project
  files.

## Project details

Select a project's name to see its folders and branches, addresses, commands,
local servers and where the information came from. After an Artifacts scan, the
details also link to the project's leftover files in [Artifacts](artifacts.md).

## Project thumbnails

Cards show a picture of the project, or its title when there is none. Change it
in the project's details under **Thumbnail**:

| Choice | What it does |
| --- | --- |
| **Take a picture** | Opens the project's running local server in a hidden browser and saves a picture of it |
| **Choose an image…** | Uses a PNG, JPEG or WebP file, cropped to fit the card |
| **Remove** | Deletes the picture |
| **Never show a thumbnail** | Keeps the title and never takes a picture. Set it again if the project's ID changes. |

**Take a picture** needs an installed Chrome, Edge, Brave or Chromium. The
server must be ready, and AID must have started it or recognised it as the
project's own.

To let AID do this for you, switch on **Take missing project thumbnails from
running local servers** below the project list:

- A picture can show private content. Set such projects to **Never show a
  thumbnail** first.
- AID takes one picture at a time and never replaces an existing one.
- After a failure, AID waits a day, or until the server's address changes or AID
  restarts.

What the hidden browser can see:

- It reaches only this Mac and has none of your logins.
- Fonts and images from the internet are missing in the picture. Embedded local
  pages are included.
- AID hides cookie dialogs without choosing anything in them.
- AID refuses error, sign-in and blank pages. The details say why.

Pictures stay in AID's private state directory.

## When the project list cannot be read

The browser keeps a copy of the last project list. If a read fails after you
sign in, Work shows that copy with its original dates.

**Clear saved browser copy** removes it and keeps your favourites and layout.
Logging out removes it too.
