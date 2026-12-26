# AID Open-Source Roadmap

The AID source is public, with `v1.0.0-rc.1` as the current release candidate.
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

The planned work for v1.0 is complete and part of `v1.0.0-rc.1`. The
[changelog](../CHANGELOG.md) describes it and the earlier release candidates.

| v1.0 track | Status |
| --- | --- |
| Port reservation through `launchd` ([known limits of sign-in](../SECURITY.md#known-limits-of-sign-in)) | **Complete** |
| Declared `PATH` that survives [Homebrew upgrades](guides/troubleshooting.md#a-tool-is-missing-after-an-upgrade) | **Complete** |
| Broken LaunchAgents flagged in [Services](guides/services.md) | **Complete** |
| [Artifacts](guides/artifacts.md) scans of large workspaces | **Complete** |
| Stable v1.0 contracts and one-command [updates](guides/troubleshooting.md#update) | **Complete** |

Before `v1.0.0`: **Fresh-Mac acceptance** of the one-line install, by a
colleague pilot on `v1.0.0-rc.1` ([how](HANDOFF.md#source-release-acceptance)).

After v1.0:

- **v1.1.0:** Apple Developer ID signing and notarization. `v1.0.0` ships
  unsigned; see the [quick start](../README.md#quick-start).
- **Later:** a Homebrew tap.

## Upgrades for existing installations

Alongside fresh installs, exercise the following workflows on a populated
installation. Keep DDEV and external catalogues optional.

1. **Open the same workspace after an update.** Check both built-in discovery
   and an [external catalogue](EXTENSIONS.md). Compare individual checkouts,
   favourites, groups, thumbnails and server controls, including two checkouts
   of one project. An update must preserve which commands and hooks may run.
2. **Keep local data and settings.** Check saved service names, notes, history,
   source toggles, Artifacts roots, exclusions and decisions. Change a setting,
   restart and verify that it persists. Keep scans within the chosen roots.
3. **Recover from an interrupted update.** Exercise the service operator with
   a running project, a failure between job updates and a rollback after a new
   edit. Verify both jobs and the saved edit after recovery. Leave active
   projects running. Refuse an unrecognised installation before changing it.
