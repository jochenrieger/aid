# Server controls: Start, Open and Stop

When you return to a project after a few months, Work can save you a hunt
for the startup command and local URL. Declare them once in `.aid.yml` at
the project root. Work then offers **Start**, **Open** and **Stop**.
For [DDEV projects](#ddev), try the automatic controls first.

Declared commands run with your user account and are not sandboxed. Read a
project's `.aid.yml` before you choose **Start**, as you would any script.

## Declare a server

### Node development server

```yaml
servers:
  - id: web
    label: Web app
    url: http://localhost:3000/
    command: [npm, run, dev]
    env:
      PORT: "3000"
```

Dependencies must already be installed. AID does not install them.

### Static files

```yaml
servers:
  - id: docs
    label: Docs preview
    url: http://127.0.0.1:8000/
    cwd: public
    command: ["python3", "-m", "http.server", "8000", "--bind", "127.0.0.1"]
```

### DDEV

For a registered project with `.ddev/config.yaml` at its root, try Work
without creating an AID file. **Start** and **Stop** need OrbStack.
[Services](services.md) can also show projects on other container engines.
See the [version requirements](../../README.md#prerequisites-and-setup-checks).

If Work reads an [external catalogue](../EXTENSIONS.md), declare DDEV in
`.aid.yml` first. AID offers no automatic controls there:

```yaml
servers:
  - type: ddev
```

#### Try the default first

1. Follow the project's setup instructions once. Install dependencies, prepare
   local data and create any required links. AID skips DDEV hooks by default,
   so a setup script in a post-start hook will not run.
2. With the project stopped, choose **Start** in Work. AID checks the project's
   HTTPS address, for example `https://example-shop.ddev.site/`.
3. Choose **Open** and check a page that uses the database and assets. Then
   choose **Stop** and repeat. If that works, you are done.

If a fresh checkout fails but an older one works, check what the first
terminal start created. Put one-time tasks in the project's setup instructions.
Keep tasks that must run on every start in a hook you trust.

#### Choose when hooks run

If your project needs hooks on every start, review its [DDEV hooks](https://docs.ddev.com/en/stable/users/configuration/hooks/)
and your global hooks first. An `exec-host` task runs on your Mac with your
account's permissions. To enable hooks, add this entry to `.aid.yml` at the
project root or edit the existing DDEV entry.

```yaml
servers:
  - type: ddev
    skip_hooks: false
```

This enables hooks for Start, the optional web command and Stop. Omit
`skip_hooks` or set it to `true` to skip hooks. AID also skips hooks on Stop
if the hook configuration changed since Start or the project started outside AID.

#### Customize readiness or start a web command

If the home page redirects to sign-in, choose a local path that answers
when the application is ready. This example starts a development server
from the executable file `.ddev/commands/web/frontend` inside the web
container. It checks a path served by that command.

```yaml
servers:
  - type: ddev
    label: Shop
    url: https://example-shop.ddev.site/
    web_command: frontend
    health: /frontend/health
```

Use your registered project name and a health path your app actually serves.
Give `web_command` the file name alone and keep the process in the foreground.
With one health address, AID waits for the web container to be healthy, starts
the command, then checks that address. For a site without a separate process,
omit `web_command`. The health check then applies to the site itself.

#### If Start is missing or disabled

- Select the state in Work to see the reason. Check that the registered
  project name and folder match this checkout and that the URL uses the
  configured router port.
- AID reads `.aid.yml` or `aid.yml` before `PROJECT.yml` and automatic DDEV
  detection. Keep the `type: ddev` entry alongside any other servers you
  want the file to provide.
- Global override files such as `~/.ddev/global_config.local.yaml` block
  controls even with hooks skipped. Review their settings before changing
  them, since they can affect several projects.
- If the terminal finds DDEV but Work cannot, check the
  [service PATH](#if-the-controls-do-not-appear-or-start-is-disabled).

## `.aid.yml` reference

The file may also be named `aid.yml`. If both exist, `.aid.yml` is used. The
top level accepts `servers`, `disabled` and an optional `schema: aid/v1`.
`disabled: true` turns off all controls for the project, including automatic
DDEV controls.

| Field | Meaning |
| --- | --- |
| `id` | Required for commands. Lower-case letters, digits and single hyphens. Defaults to `ddev` for DDEV. |
| `label` | Name shown in Work. Defaults to the `id` for commands and to `DDEV` for DDEV. |
| `type` | `command` (default) or `ddev`. |
| `url` | Address that **Open** uses. Required for commands and must be `localhost` or a loopback address. DDEV uses the project's `ddev.site` address by default. |
| `health` | One address or path, or a list of up to four. AID requests each one to decide whether the server is ready. Defaults to `url`. |
| `disabled` | `true` hides this server. |
| `start_seconds` | How long a start may take, 1 to 1800. The default is 600. |
| `stop_seconds` | How long a stop may take, 1 to 600. The default is 30 for commands and 180 for DDEV. |

For commands only:

| Field | Meaning |
| --- | --- |
| `command` | Required. A list runs one program directly. A string runs through `/bin/sh`. |
| `cwd` | Folder inside the project to run in. It must exist. Defaults to the project root. |
| `env` | Up to 16 extra variables. Quote numbers, as in `"3000"`. `PATH`, `HOME` and names starting with `DOCKER_`, `DDEV_`, `DYLD_` or `LD_` are among those refused. |

For DDEV only:

| Field | Meaning |
| --- | --- |
| `web_command` | Name of a custom DDEV web command to run after the project is up. |
| `skip_hooks` | `true` by default, so DDEV hooks do not run. Set `false` to run them. |

The whole file is ignored if it contains an unknown field or an invalid value.
The project then has no server controls, and its details say why the file could
not be used. A server whose `cwd` is missing or whose address is not local is
left out with the same message; the others stay. The message names the kind of
problem, not the content of the file. AID rereads the file about every 30
seconds and again when you choose **Start**.

## What the buttons do

**Start** runs the declared command. AID first checks that the project's
declared local addresses are free. It then waits until every health address
answers with a success or redirect status from a process that belongs to this
start. Only one server per project can run through AID at a time.

Command output is not kept. If a start fails without a clear reason, run the
same command in a terminal to see its output.

**Open** appears when the server is ready.

**Stop** ends the server that AID started, including its child processes. It
first asks them to quit and later forces them if needed. You can also stop a
command server while it is still starting. For DDEV, AID stops that project
only, and skips its hooks unless you set `skip_hooks: false`.

The servers run under a separate background job. Reloading the page or
restarting the dashboard does not stop them.

## What the states mean

| State | Meaning |
| --- | --- |
| Stopped | Nothing was found on the declared addresses. |
| Starting | The start is in progress. |
| Running | The health addresses answer. |
| Running · checking | The server runs and readiness is still being checked. |
| Running · not ready | Something is running, but a health address does not answer as expected. |
| Running · not checked | The server runs, but AID has no readiness result it can attribute to it. |
| Stopping | The stop is in progress. |
| Failed | The start or stop did not finish. The reason is next to the state. |
| Unknown | AID cannot tell, or its control service does not answer. |

Select the state to open the details with the address, the last change and the
reason an action is unavailable.

## What AID refuses to stop

A server you started in a terminal is shown as running. AID offers **Stop**
only if it can prove that the process belongs to the declared server:

- It runs under your account and alone holds the declared address.
- Its working directory is inside this project, and not inside another project
  nested in it.
- The process is still the same one when the stop is carried out.

Otherwise Work says "Started outside AID; Stop unavailable." A port number
alone does not identify a process, and stopping the wrong one could lose work.
End such a server where you started it. When AID does stop a server that was
started elsewhere, it leaves the terminal or wrapper around it alone.

For DDEV, the project name, folder and containers must match the registered
project.

## If the controls do not appear or Start is disabled

- Open the project details. They say if `.aid.yml` could not be used, and why.
- Check the file against the reference above. `cwd` must exist, and `url` must
  be a local address.
- Make sure the file is a regular file that you own and that others cannot
  write to.
- Programs are looked up on the `PATH` recorded when AID was installed, not
  the one in your current shell. To replace it, run
  `aid service restart control --path "$PATH"`. Stop running servers first.
- A command such as `docker` or `podman` cannot be used as a server program.
- Automatic installs through Corepack and pnpm are switched off for commands.
  Install the tools and dependencies first.
- DDEV Start and Stop need OrbStack. See the
  [requirements](../../README.md#prerequisites-and-setup-checks).

Work never offers Start for a command it merely detected. To use another
declaration format, see [custom surface manifests](../EXTENSIONS.md#register-a-custom-surface-manifest).
