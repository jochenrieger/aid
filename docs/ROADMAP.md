# AID Open-Source Roadmap

AID is being prepared for public v1.0 release through a sequence of end-to-end
vertical slices. Each slice delivers a working, tested increment across CLI,
backend, UI and documentation.

| Slice | Scope | Status |
| --- | --- | --- |
| **Slice 0** | Clean repository bootstrap, public Go module (`github.com/jochenrieger/aid`), MIT license, standard Go 1.26+ build/Makefile, open-source docs check and GitHub Actions CI | **Complete** |
| **Slice 1** | Zero-friction macOS installation: relax overly strict ACL/mode/symlink/`$PATH`/`DOCKER_HOST` checks, add `--port`/`--yes`/`remove --purge`, and streamline local auth via `aid open` | **Complete** |
| **Slice 2** | Zero-config Work: AID-owned Git/worktree project discovery with no mandatory manifest file, direct workspace activation (no browser -> terminal -> reload loop), custom groups and clean UI copy | **Complete** |
| **Slice 3** | Portable Services observation: multi-engine container support (Docker Desktop, OrbStack, Colima, Lima, Podman), flexible DDEV and standalone Tailscale support, plus a top-level Settings drawer with source toggles | **Complete** |
| **Slice 4** | Configurable Artifacts triage desk: workspace-derived scan roots, configurable agent harness presets, and in-UI root/exclusion management | **Complete** |
| **Slice 5** | Open-source local server controls: minimal optional `.aid.yml` / `aid.yml` (preferring `.aid.yml`) project manifest, generalized DDEV/command runners and `0.0.0.0` local attribution | **Complete** |
| **Slice 6** | [External catalogues and project surfaces](EXTENSIONS.md): neutral directory JSON, Go catalogue producers and build-time supervisor manifest decoders | **Complete** |
| **Slice 7** | Guided onboarding, configuration guides, sample screenshots and [fresh-Mac release acceptance](HANDOFF.md#source-release-acceptance) | Guides and screenshots available. Fresh-Mac acceptance and publication decision pending. |
| **Slice 8** | Post-v1.0 distribution: universal (`arm64` + `amd64`) binaries, Apple Developer ID codesigning and notarization, signed GitHub Releases and Homebrew tap | Post-v1.0 |
