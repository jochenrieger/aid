# AID Open-Source Roadmap

The AID source is public, with `v0.9.0-rc.4` as the current release candidate.
The slices below are in that release. [Fresh-Mac acceptance](HANDOFF.md#source-release-acceptance)
is still pending.

| Slice | Scope | Status |
| --- | --- | --- |
| **Slice 0** | Clean repository bootstrap, public Go module (`github.com/jochenrieger/aid`), MIT license, standard Go 1.26+ build/Makefile, open-source docs check and GitHub Actions CI | **Complete** |
| **Slice 1** | Zero-friction macOS installation: relax overly strict ACL/mode/symlink/`$PATH`/`DOCKER_HOST` checks, add `--port`/`--yes`/`remove --purge`, and streamline local auth via `aid open` | **Complete** |
| **Slice 2** | Zero-config Work: AID-owned Git/worktree project discovery with no mandatory manifest file, direct workspace activation (no browser -> terminal -> reload loop), custom groups and clean UI copy | **Complete** |
| **Slice 3** | Portable Services observation: multi-engine container support (Docker Desktop, OrbStack, Colima, Lima, Podman), flexible DDEV and standalone Tailscale support, plus a top-level Settings drawer with source toggles | **Complete** |
| **Slice 4** | Configurable Artifacts triage desk: workspace-derived scan roots, configurable agent harness presets, and in-UI root/exclusion management | **Complete** |
| **Slice 5** | Open-source local server controls: minimal optional `.aid.yml` / `aid.yml` (preferring `.aid.yml`) project manifest, generalized DDEV/command runners and `0.0.0.0` local attribution | **Complete** |
| **Slice 6** | [External catalogues and project surfaces](EXTENSIONS.md): neutral directory JSON, Go catalogue producers and build-time supervisor manifest decoders | **Complete** |
| **Slice 7** | Guided onboarding, configuration guides and sample screenshots | **Complete** |

## Next

Done in `v0.9.0-rc.2`: a one-line install from prebuilt release bundles, a
browser that stays signed in across restarts, a two-screen walkthrough, a demo
mode (`aid demo`), user guides and plain wording across the interface.

New in `v0.9.0-rc.4`: [project thumbnails](guides/work.md#project-thumbnails), taken
of a project's own running local server or chosen by you.

In order, up to v0.9.0:

1. **Fresh-Mac acceptance** of the one-line install, by a colleague pilot on
   `v0.9.0-rc.4` ([how](HANDOFF.md#source-release-acceptance)).
2. **v0.9.0.**

Before v1.0:

- **Keep AID's port reserved across restarts.** Today another account on the
  same Mac can take the port while AID is not listening and then take over a
  signed-in browser. With launchd socket activation, macOS holds the port
  while AID restarts. See
  [Known limits of sign-in](../SECURITY.md#known-limits-of-sign-in).
- **Survive Homebrew upgrades.** `aid service` stores each `--path` entry in
  resolved form, so `/opt/homebrew/opt/FORMULA/bin` becomes a versioned
  `Cellar` directory. `brew upgrade` deletes it, and tools such as DDEV vanish
  from the jobs' PATH until the next `restart --path`. Store the declared entry,
  check its target at install and at each job start, and have
  `aid service status` name entries that no longer exist.
- **Flag broken background jobs.** Services should mark a LaunchAgent whose
  program or PATH entries are missing, or that last exited with code 78
  (`EX_CONFIG`), instead of showing it as merely idle.

Later: Apple Developer ID signing, notarization and a Homebrew tap.
