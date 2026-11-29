# Security Policy

## Design boundaries

AID is designed as a single-user local tool with conservative defaults:

- **Loopback-only binding:** The HTTP dashboard listens exclusively on
  `127.0.0.1` and enforces exact `Host` and same-origin `Origin` checks on
  mutations.
- **No root privileges:** AID runs as an ordinary user account and never
  requests `sudo` or system-wide daemon permissions.
- **Read-only observation:** Services collectors inspect kernel/process state
  and local configuration metadata without mutating projects, starting engines
  or running arbitrary commands.
- **Confined file access:** File reads, artifact previews and Trash moves use
  descriptor-confined openat/no-follow paths and fail closed on symlinks,
  sensitive files (`.env*`, `.ssh`, `.aws`, `.gnupg`, `.keychain`,
  credentials) and cross-volume moves.
- **Reversible artifact purge:** Artifacts moves candidates only to Trash.
  Explicitly confirmed, Git-untracked, non-protected bundles move to macOS
  Trash (`~/.Trash`) via atomic no-replace rename after six live refuse gates
  pass.
- **Service removal:** `aid service remove` removes the LaunchAgents and keeps
  private data. Adding `--purge` permanently removes validated AID state and
  runtime directories, owned CLI links and the installed Artifacts profile
  when its ownership receipt still matches the file.
- **Zero telemetry and zero product inference:** AID makes no external network
  calls and runs no AI models.

## Reporting a vulnerability

If you discover a security issue (such as a confinement bypass, auth/CSRF
weakness, command injection in the supervisor or unintended filesystem
mutation), please report it privately through GitHub Security Advisories on
this repository rather than opening a public issue.

Include a clear reproduction, affected package/file paths and any proposed
mitigation. We will acknowledge reports promptly and coordinate a fix before
public disclosure.
