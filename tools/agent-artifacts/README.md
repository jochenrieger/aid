# Agent artifacts

AID's native Go inventory, provenance, lifespan triage, read-only Harness &
System Temp visibility, and explicit live-gated reversible Trash purge tool. It
backs AID's Artifacts visual triage desk, an offline browser report, and a
standalone CLI that keeps working when AID is stopped.

Candidate files are **never deleted permanently (`rm -rf`) and never moved
automatically**. Every move to macOS Trash (`~/.Trash`) requires explicit human
confirmation with exact bundle digests and six live refuse gates.

## Use

For your first scan, open **Artifacts** in AID. If you see **Review scan
folders**, open it, review the suggested folders and select **Save Artifacts
settings**. Select **Scan folders** to run the scan. Your files stay in place.

The Artifacts view reads the latest saved v2
inventory, renders authenticated read-only image and UTF-8 text previews,
supports 1-click/bulk/keyboard lifespan decisions, displays read-only summaries of
coding tool folders and system temp in **Protected**, and provides a confirmation dialog in
**Trash queue** to move confirmed ephemeral or expired bundles to macOS Trash.

The native collector is included in AID's Mac bundle and source builds. It
needs Git for Git classification and local branch-expiry checks, with no Python,
Node, Go compiler, database or API credentials. The dashboard requires available
Git before enabling Scan; the standalone CLI reports missing or failed Git
classification as uncertainty.

```sh
/absolute/path/to/aid-bundle/bin/aid service install --bundle /absolute/path/to/aid-bundle --path /usr/bin:/bin --no-tailscale
agent-artifacts init-roots --migrate
agent-artifacts scan
open ~/.local/share/agent-artifacts/report.html
```

Use the [installation guide](../../README.md#prerequisites-and-setup-checks) for
complete bundle setup, or `scripts/production.sh update dashboard --source` from
a clean reviewed checkout. No scan runs during installation or update.

After dashboard readiness, the operator installs the retained standalone binary
at `~/Library/Application Support/ai-dashboard-runtime/entries/agent-artifacts`
and links `~/.local/bin/agent-artifacts` to it. When an update replaces the
binary, it saves the previous executable beside it as `agent-artifacts.previous`.
Existing configuration and
review state remain intact; only an absent roots profile receives defaults. The
operator never edits shell profiles or the global PATH.

## Commands

Global options `--config PATH` and `--state-dir PATH` come **before** the
subcommand.

```sh
agent-artifacts scan [--project PATH]
agent-artifacts list [--all] [--json] [--scope needs-review|purge-ready|task|keep|protected|all] \
  [--project SUBSTR] [--older-than Nd] [--category CAT]
agent-artifacts show BUNDLE_ID [--json]
agent-artifacts report
agent-artifacts register PATH --lifespan ephemeral|task|keep --purpose TEXT [--ttl DURATION] [--branch NAME]
agent-artifacts assess (BUNDLE_ID (--file PATH | --purpose TEXT --value TEXT --recreation TEXT \
  --basis TEXT --evidence-kind TEXT --source TEXT) | --batch PATH | --stdin)
agent-artifacts decide (BUNDLE_ID --choice ephemeral|task|keep|preserve|defer --reason TEXT \
  [--ttl DURATION] [--revisit DURATION] [--branch] | --batch PATH | --stdin)
agent-artifacts purge (--dry-run | --confirm-digest SHA256) (--ids ID1,ID2 | --all-purge-ready) [--override-cooldown]
agent-artifacts init-roots (--print | --migrate)
agent-artifacts version
```

### Key command notes

- **`scan [--project PATH]`:** Runs a full bounded scan or rescans one verified
  Git repository root under a configured `discover` root while preserving all
  other roots, nested repositories and `harness_rollups`.
- **`init-roots --print`** prints the default profile without writing files.
- **`init-roots --migrate`** creates a missing profile or updates the selected
  profile in place. Before changing an existing profile, it saves the previous
  contents beside it. Migration removes legacy depth-zero shallow roots for
  `~`, `~/Desktop`, `~/Downloads` and `~/Documents`, adds missing defaults
  and preserves custom roots and limits.
- **`decide` choices:** `ephemeral`, `task` (optional `--ttl` and `--branch`),
  `keep`, `preserve` and `defer` (optional `--revisit`). Protected or incomplete
  bundles allow only `keep` and `defer`. Existing v1 `cleanup-candidate` records
  migrate cleanly and never bypass protection or live purge gates.
- **`register PATH`:** Validates confinement inside a non-protected configured
  scan root (respecting shallow roots, `max_depth`, nested-repo boundaries, and
  Git-tracked refusal across all lifespans including `keep`) and atomically
  records `tool-event` provenance and declared lifespan.
- **`purge`:** `--dry-run` is strictly zero-write (never creates `.lock`), lists
  exact target and member paths, and emits an option-bound `confirm_digest`.
  `--confirm-digest SHA256` re-verifies all six live gates (decision eligibility,
  digest match, anchored `O_NOFOLLOW` filesystem identity and subdirectory/file
  rechecks, live Git tracking + APFS aliases + lockfiles, 5-minute cooldown, and
  fail-closed `lsof` open-file/cwd check with 2-second freshness bound), moves
  verified items atomically into `~/.Trash` via `renameatx_np(..., RENAME_EXCL)`
  (never `rm -rf`, never cross-volume copy-delete), logs `planned`,
  `planned-move` and `completed` records in `purge-log.jsonl`, marks decisions
  `purged`, updates `inventory.json`, and reports **"Moved N items (X MiB) to
  Trash"**.

## Locations

| Purpose | Default location |
|---|---|
| Configured scan roots, harness roots and budgets | `~/.config/aid/artifacts.json` |
| Previous profile saved by `init-roots --migrate` | Beside the changed file: `artifacts.previous.json` for the default profile, `roots.previous.json` for legacy roots |
| Current v2 inventory, signals, provenance and harness rollups | `~/.local/share/agent-artifacts/inventory.json` |
| Assessments and v2 lifespan decisions | `~/.local/share/agent-artifacts/decisions.json` |
| Previous decisions for manual recovery | `~/.local/share/agent-artifacts/decisions.previous.json` |
| Durable append-only purge audit log (mode `0600`) | `~/.local/share/agent-artifacts/purge-log.jsonl` |
| Offline report | `~/.local/share/agent-artifacts/report.html` |
| Writer coordination lock | `~/.local/share/agent-artifacts/.lock` |
| Native implementation | `cmd/agent-artifacts/` and `internal/artifactscan/` in this repository |
| Embedded report template | `internal/artifactscan/report.html` |

When only the legacy `~/.config/agent-artifacts/roots.json` exists, AID reads
that profile. Saving settings in Artifacts writes the primary
`~/.config/aid/artifacts.json` and leaves the legacy file in place.

State is durable and private, outside disposable caches, scan roots and harness
roots. A single writer is allowed under flock; lock contention fails rather than
losing choices. Malformed state is reported rather than silently discarded.

## Scan coverage, provenance and harness rollups

The v2 default profile scans configured Work workspace roots for project artifacts.
With no workspace configured, it uses existing `~/dev`, `~/Projects`, `~/code`
and `~/src` folders. It scans `/private/tmp` and an existing
`~/.agent-runtime/runs/` for task bundles, shallow candidate files in the
resolved macOS temporary directory (`TMPDIR`), and read-only `harness_roots`
metadata rollups for agent harness artifact sub-buckets (T3 Code, Antigravity
`brain/`, Codex, Claude, Gemini, Cursor and `/private/tmp`). Personal folders
(`~`, `~/Desktop`, `~/Downloads`, `~/Documents`) stay out of defaults.

Inside Git repositories, discovery queries bounded untracked candidates directly
from Git while traversing ignored artifact directories (`artifacts/`, `_temp/`,
`.playwright-cli/`, `.playwright-mcp/`, `.agent-tmp/`, `.agent-scratch/`,
`.agent-runtime/`), suppressing framework `var/` runtime caches, standalone
`reference`/`references` folders, and framework `reports` noise. Sibling loose
files group into deterministic `file-group` bundles with factual read-only
`signals` (unverified hints, never purge proof).

Upstream provenance is read natively from gitignored
`.agent-tmp/{ephemeral,task/<branch>,scratch}` directories and optional bounded
`.artifact.json` sidecars (`<= 4 KiB`, regular file, current UID, no symlink,
never opened on protected bundles). Local-only Git branch inspection (with
`GIT_NO_LAZY_FETCH=1`, `GIT_TERMINAL_PROMPT=0`, `GIT_ALLOW_PROTOCOL=`, zero
network fetches, and fail-closed dangling/broken-ref checks) transitions linked
`task` bundles to `purge_ready` only when merged into the unambiguous default
ref.

The overview of coding tool folders and system temp (`harness_roots` / `category: "harness"`) is
strictly read-only and `protected`: it excludes credentials, settings,
transcripts and SQLite DB/WAL/SHM files, reports age/size rollups and
zero-subprocess Git worktree orphan status (`registered`, `orphaned`,
`unknown`), and never grants write or purge authority.

## Record an assessment

Assessments carry an evidence source and recreation basis. Batch mode
(`agent-artifacts assess --batch assessments.json` or `--stdin`) supports
structured multi-bundle triage prepared by a coding agent session.

```sh
agent-artifacts assess BUNDLE_ID \
  --purpose 'Browser output from the identified test run' \
  --value 'Retain while the related failure is unresolved' \
  --recreation programmatically-repeatable \
  --basis 'A retained producer exists; a rerun would not recover the old failure' \
  --evidence-kind project-source \
  --source '/absolute/project/path/to/the/verified/producer'
```

Recreation labels: `verified-deterministic`, `programmatically-repeatable`,
`recoverable-copy`, `unique-or-unknown`. Evidence kinds: `project-source`,
`tool-event`, `assistant-report`, `user-judgment`, `filename-inference`,
`no-evidence`. No LLM inference happens inside the tool; never execute
recovered scripts merely to test recreation.

## Verification

From the repository root:

```sh
scripts/go.sh test -race ./internal/artifactscan ./internal/artifacts ./internal/api ./cmd/agent-artifacts ./internal/web
CGO_ENABLED=0 scripts/go.sh test ./internal/artifactscan ./internal/artifacts ./internal/api ./cmd/agent-artifacts ./internal/web
```

Default native tests use disposable synthetic fixtures and need no Python.
See [README.md](../../README.md) and [Roadmap](../../docs/ROADMAP.md) for the
overall architecture and roadmap.
