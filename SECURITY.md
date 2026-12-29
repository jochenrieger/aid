# Security Policy

## Design boundaries

AID is designed as a single-user local tool with conservative defaults:

- **Loopback-only binding:** The HTTP dashboard listens exclusively on
  `127.0.0.1` and enforces exact `Host` and same-origin `Origin` checks on
  mutations.
- **Sign-in:** `aid open` proves that it can read the private `auth.token`
  without sending it, then signs your default browser in with a one-time code.
  Requests from that page need both an `HttpOnly; SameSite=Strict` cookie named
  after the port and an `X-AID-Session` key that only pages of this exact
  address can read.
- **Staying signed in:** A browser stays signed in for 30 days after its last
  use and for 90 days at most, including across restarts.
  - The browser keeps a signing key that page code can use but not read out.
    After a restart it checks that the server knows AID's token and then signs a
    one-time challenge.
  - AID stores only a SHA-256 digest of the cookie, the browser's public key and
    two timestamps for at most 64 sessions, in `browser-sessions.json` (`0600`)
    in its private state directory. If the file is missing or damaged, you sign
    in again.
  - A browser that cannot store the key gets a session that ends after 24 hours
    or when AID restarts. Safari may remove the key after 7 days without
    interaction.
- **Signing out:** Log out ends that browser's session, also on disk, before
  the page reports it. `aid open --revoke-all` signs out every browser and then
  signs you in again. Deleting `auth.token` and restarting AID creates a new
  token and also ends every saved session, and so does changing the port.
- **No root privileges:** AID runs as an ordinary user account and never
  requests `sudo` or system-wide daemon permissions.
- **Read-only observation:** Services collectors inspect kernel/process state
  and local configuration metadata without mutating projects, starting engines
  or running arbitrary commands.
- **Confined file access:** File reads, artifact previews and Trash moves use
  descriptor-confined openat/no-follow paths and fail closed on symlinks,
  sensitive files (`.env*`, `.ssh`, `.aws`, `.gnupg`, `.keychain`,
  credentials) and cross-volume moves.
- **Verified tool search path:** The background jobs search only the `PATH`
  you declared. AID checks owner and write permissions of each folder, of every
  symlink leading to it and of the directories above those symlinks, when
  declared and again when a job starts. A starting job drops unsafe entries,
  and the dashboard also checks the Tailscale CLI itself. A change made while a
  job runs is not detected.
- **Reversible cleanup:** Artifacts moves files only to the macOS Trash
  (`~/.Trash`), and only after you confirm. It checks each target again and
  refuses files tracked by Git and protected files. The move cannot overwrite
  another item. A group of loose files can move partly, and AID records which
  files moved.
- **Service removal:** `aid service remove` ends saved browser sessions
  and keeps the remaining private data. Adding
  `--purge` permanently removes validated AID state and runtime directories,
  owned CLI links and the installed Artifacts profile when its ownership
  receipt still matches the file.
- **No telemetry, no AI:** AID sends no telemetry and runs no AI models. The
  installer downloads releases from GitHub. Commands and hooks you start through
  Work run under your account, without a sandbox, and can use the network.

## Known limits of sign-in

Run `aid open --revoke-all` if you suspect any of the following. It ends every
session at once.

- **Other accounts on the same Mac:** Every account can reach the HTTP port.
  When the address is free, another account can serve code there that runs in
  AID's browser origin.
  - **When the port is reserved:** While the installed v4 dashboard LaunchAgent
    is loaded, macOS holds its IPv4 loopback socket across crashes, clean exits
    and same-port restarts, updates and rollbacks between v4 releases.
    `aid service status` reports the configured definition.
  - **When it is not:** After logout, reboot or manual unload, with older
    definitions, and for `aid demo` and `scripts/dev.sh`. Sign out and close
    tabs before leaving an unreserved address on a shared Mac.
  - **What ends saved sessions:** Upgrading to v4, rolling back to an older
    definition, changing the port, removing AID and repairing an unloaded v4
    job. AID may also end them when an older job is silent or a new job fails to
    start. Close old tabs first and sign in again with `aid open`.
- **Copied browser profiles:** Someone who copies your browser profile can use
  AID from this Mac with it for up to 30 days without use and 90 days in total,
  until you run `aid open --revoke-all`, replace the token or change the port.
- **Other local services:** Browsers send cookies to every port of
  `127.0.0.1`. A service on another port that you open in the same browser
  receives AID's cookie, which lasts for up to 90 days. With the cookie
  alone it can ask AID for challenges and so delay or block that browser's own
  return after a restart, until it stops or you run `aid open`. It cannot
  complete a sign-in or read anything. It can also overwrite the cookie, which
  signs you out.
- **Your own programs:** Programs running under your account can read AID's
  private files and your browser profile. AID does not defend against them.

## Reporting a vulnerability

If you discover a security issue (such as a confinement bypass, auth/CSRF
weakness, command injection in the supervisor or unintended filesystem
mutation), please report it privately through GitHub Security Advisories on
this repository rather than opening a public issue.

Include a clear reproduction, affected package/file paths and any proposed
mitigation. We will acknowledge reports promptly and coordinate a fix before
public disclosure.
