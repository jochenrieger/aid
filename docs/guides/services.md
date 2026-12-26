# Services: see what runs on your Mac

If a dev server says its port is busy, search for the port in Services.
Check which process is listening and when AID last saw it. You can also
look up DDEV projects, containers, Tailscale routes and scheduled jobs.
Nothing on this page starts, stops or tests a service.

**A listening port does not show whether an app works.** A process can hold a port and
still return errors. A green mark means "this was observed just now", not
"this works".

## Views

| View | What it shows |
| --- | --- |
| **Overview** | All sections below on one page |
| **DDEV projects** | Registered projects with their folder and state. Stopped projects are folded. |
| **Forwards** | Tailscale Serve routes, their target and the local listener that fits. A **Public** label means the route is configured for Funnel. |
| **Processes** | Your processes that listen on a port, with address and working directory |
| **Containers** | Containers with the state, health and ports their engine reports |
| **Scheduled work** | Job definitions in `~/Library/LaunchAgents` with their declared schedule, target checks and reported state |

In **Scheduled work**, AID also checks (read-only, without running any job) whether each job's declared program file exists and is executable, whether declared `PATH` folders exist, and whether `launchctl` last reported exit code `78` (`EX_CONFIG`, configuration or missing program) without a running process. Missing or non-executable programs and exit `78` failures appear with a red mark; missing `PATH` folders appear with an amber warning.

The search field covers all sections: names, ports, folders and IDs. Cmd+K
opens the command palette, which can jump to a row or copy its address or
folder from any page.

With focus on a row, `j` and `k` move, Enter expands, Escape collapses and `e`
opens the evidence.

## Where the information comes from

The strip above the list names each source and how current it is:
**Current**, **Stale** or **Unknown**, and whether the reading was complete.
Scheduled work has three sources: the job files, the status that `launchctl`
reports and whether macOS has a job turned on or off. **Source details and
problems** shows the details.

AID reads processes about every 5 seconds and the other sources about every
30 seconds. If a source fails or becomes old, its last values stay visible with
a notice. A missing row is therefore not proof that something stopped.

| Mark | Meaning |
| --- | --- |
| Green | A current observation that says running, listening or healthy |
| Grey | Idle, stopped, disabled or not supported |
| Amber | Changing, out of date, incomplete or unknown |
| Red | A reported failure |

## Evidence

Choose **Evidence** on a row to see what AID knows about it: source, times,
identifiers and limits. **Copy as text** copies it.

## Names, notes and hidden programs

Give a process, route or scheduled job a name you recognize:

1. Open its **Evidence**.
2. Enter a name and save it. Processes can also have a note.

The reported name stays visible next to yours. All names are listed under
**Saved names** in the header, where you can rename, move or remove them.

A name or hidden choice for a process applies to its program: the same
executable started from the same folder. It covers future processes too. If
the program moves, for example to a new version folder, use **Assign again**
in **Saved names**.

To hide a process, expand its row:

- **Hide for this session** hides it until you log out, close or reload the
  browser tab, or the dashboard restarts.
- **Hide always** hides the program in every browser. **Show again** undoes it.

Hiding only changes the process list. The process keeps running, and
**Show hidden** and search still find it. AID pauses hiding while it cannot
read processes completely.

## History

- **Changes this session** lists what changed while this page was open. It is
  cleared when you log out, or close or reload the browser tab.
- **Saved changes** is stored on your Mac and survives reloads. It keeps up
  to about 5,000 entries, 4 MiB and seven days. To delete it sooner, see
  [Where AID keeps its files](troubleshooting.md#where-aid-keeps-its-files).

Both compare observations. They are not complete event logs, and a gap means
AID was not observing. Scheduled work has no history.

If something changed since you last opened AID in this browser, a line above
the list says so.

## Choose sources and the container engine

Open **Settings** in the header. Under **Services sources**, turn
**Containers**, **DDEV projects**, **Tailscale Serve** or **Scheduled work** on
or off. A source that is off is no longer read. Listening processes are always
shown.

**Container engine** is **Auto-detect** by default. It follows your Docker
settings and then checks for OrbStack, Docker Desktop, Colima, Lima and Podman.
Choose one if several are installed. AID reads from one engine at a time, does
not start it and does not contact remote engines.

Choose **Save changes** to apply the settings.

This setting affects what Services shows. DDEV Start and Stop in Work have
their own [requirements](../../README.md#prerequisites-and-setup-checks).
