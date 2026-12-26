import test from 'node:test';
import assert from 'node:assert/strict';
import { ARTIFACT_VIEW_KEY, readArtifactView, writeArtifactView, saveArtifactViewPatch, defaultArtifactView, decisionToastText, undoErrorMessage } from '../static/artifacts-model.js';
import {
  SCOPES, FILTER_CHIPS, FILTER_GROUPS, SORT_OPTIONS,
  effectiveLifecycle, stateLabel, scopeCounts, movableBundles, purgeQueueSummary, filterBundles,
  groupBundlesByProject, normalizeProjectPath, matchesFilterChip,
  scanStaleness, formatRelativeAge, formatExpiry, formatRevisit, staleWords, decisionReason,
  bundleTypeSummary, gitStatusBadge, decisionEligibility, decisionErrorMessage,
  summarizeArtifactsByProject, matchWorkProjectArtifacts, validateArtifacts
} from '../static/artifacts-model.js';
import { summarizeHarnessRollups } from '../static/artifacts-harness-view.js';

const NOW = new Date('2026-11-22T12:00:00Z');

const makeBundle = (extra = {}) => ({
  id: 'aa-0001',
  path: '/synthetic/dev/alpha/_temp/run-1',
  project: '/synthetic/dev/alpha',
  kind: 'directory',
  files: 4,
  bytes: 4096,
  newest_mtime: '2026-11-21T12:00:00Z',
  types: { png: 4 },
  git: { tracked: 0, ignored: 0, untracked: 4, not_repo: 0, unknown: 0 },
  protected: false,
  protection_reasons: [],
  complete: true,
  metadata_digest: 'dig-1',
  members: [],
  review_state: 'new',
  ...extra
});

test('all 6 scopes, v1 fallback, purge queue summary and soonest-expiry task sort', () => {
  const bundles = [
    makeBundle({ id: 'new-1', lifecycle_state: 'needs_review' }),
    makeBundle({
      id: 'expired-defer',
      lifecycle_state: 'needs_review',
      review_state: 'decided',
      decision: { choice: 'defer', digest: 'dig-1', date: '2026-11-01T00:00:00Z', revisit_at: '2026-11-10T00:00:00Z' }
    }),
    makeBundle({
      id: 'purge-ephemeral',
      bytes: 2 * 1024 * 1024,
      lifecycle_state: 'purge_ready',
      review_state: 'decided',
      decision: { choice: 'ephemeral', digest: 'dig-1', date: '2026-11-20T00:00:00Z' }
    }),
    // v1 fallback without lifecycle_state: expired task becomes purge_ready
    makeBundle({
      id: 'purge-expired-task',
      bytes: 1024 * 1024,
      review_state: 'decided',
      decision: { choice: 'task', digest: 'dig-1', date: '2026-11-01T00:00:00Z', expires_at: '2026-11-20T00:00:00Z' }
    }),
    makeBundle({
      id: 'task-later',
      lifecycle_state: 'active_task',
      review_state: 'decided',
      decision: { choice: 'task', digest: 'dig-1', date: '2026-11-20T00:00:00Z', expires_at: '2026-12-10T00:00:00Z' }
    }),
    makeBundle({
      id: 'task-soon',
      lifecycle_state: 'expiring_soon',
      review_state: 'decided',
      decision: { choice: 'task', digest: 'dig-1', date: '2026-11-20T00:00:00Z', expires_at: '2026-11-23T00:00:00Z' }
    }),
    makeBundle({
      id: 'kept-1',
      lifecycle_state: 'kept',
      review_state: 'decided',
      decision: { choice: 'keep', digest: 'dig-1', date: '2026-11-20T00:00:00Z' }
    }),
    makeBundle({
      id: 'archive-1',
      lifecycle_state: 'preserve',
      review_state: 'decided',
      decision: { choice: 'preserve', digest: 'dig-1', date: '2026-11-20T00:00:00Z' }
    }),
    makeBundle({
      id: 'prot-1',
      protected: true,
      lifecycle_state: 'protected',
      review_state: 'protected'
    })
  ];

  assert.deepEqual(SCOPES.map(([id]) => id), ['review', 'purge', 'task', 'keep', 'protected', 'all']);
  const counts = scopeCounts(bundles, NOW);
  assert.deepEqual(counts, { review: 2, purge: 2, task: 2, keep: 2, protected: 1, all: 9 });

  for (const [scopeId] of SCOPES) {
    assert.equal(filterBundles(bundles, '', scopeId, 'bytes', { now: NOW }).length, counts[scopeId], scopeId);
  }

  // Task / Expiring sorts soonest expires_at first by default.
  assert.deepEqual(
    filterBundles(bundles, '', 'task', 'bytes', { now: NOW }).map(b => b.id),
    ['task-soon', 'task-later']
  );

  // Purge queue summary uses honest wording: queued for Trash, never freed/reclaimed.
  const queue = purgeQueueSummary(bundles, NOW);
  assert.equal(queue.count, 2);
  assert.equal(queue.bytes, 3 * 1024 * 1024);
  assert.match(queue.label, /2 items · 3 MiB queued for Trash/);
  assert.doesNotMatch(queue.label, /freed|reclaimed/i);
  assert.equal(queue.tooLarge, 0);

  // A bundle with a shortened file list stays in the queue but is never offered for the Trash.
  const huge = { ...bundles[2], id: 'purge-huge', files: 6000, members_truncated: true };
  const mixed = purgeQueueSummary([...bundles, huge], NOW);
  assert.deepEqual([mixed.count, mixed.bytes, mixed.tooLarge], [2, 3 * 1024 * 1024, 1]);
  assert.deepEqual(movableBundles([huge, bundles[2]], NOW).map(b => b.id), ['purge-ephemeral']);
  assert.equal(scopeCounts([huge], NOW).purge, 1);
  assert.equal(stateLabel(huge, NOW), 'Too large to move');

  assert.equal(effectiveLifecycle(bundles[3], NOW), 'purge_ready');
  assert.equal(formatExpiry('2026-11-23T00:00:00Z', NOW), 'Expires in 12h');
  assert.equal(formatExpiry('2026-11-20T00:00:00Z', NOW), 'Expired');
});

test('By-Project grouping normalizes project paths and splits Outside projects buckets', () => {
  const bundles = [
    makeBundle({ id: 'a1', project: '/synthetic/dev/alpha/', bytes: 1000, lifecycle_state: 'needs_review' }),
    makeBundle({ id: 'a2', project: '/synthetic/dev/alpha', bytes: 2000, lifecycle_state: 'purge_ready', review_state: 'decided', decision: { choice: 'ephemeral', digest: 'dig-1' } }),
    makeBundle({ id: 'b1', project: '/synthetic/dev/beta', bytes: 5000, lifecycle_state: 'kept', review_state: 'decided', decision: { choice: 'keep', digest: 'dig-1' } }),
    makeBundle({ id: 'o-runtime', project: null, path: '/synthetic/home/.agent-runtime/runs/r1', bytes: 300, git: { tracked: 0, ignored: 0, untracked: 0, not_repo: 1, unknown: 0 } }),
    makeBundle({ id: 'o-tmp', project: '', path: '/private/tmp/verify-shots', bytes: 400, git: { tracked: 0, ignored: 0, untracked: 0, not_repo: 1, unknown: 0 } }),
    makeBundle({ id: 'o-other', project: null, path: '/synthetic/home/scratch/notes', bytes: 500, git: { tracked: 0, ignored: 0, untracked: 0, not_repo: 1, unknown: 0 } })
  ];

  const groups = groupBundlesByProject(bundles, NOW);
  assert.deepEqual(groups.map(g => g.label), [
    'alpha',
    'beta',
    'Outside projects · .agent-runtime',
    'Outside projects · /private/tmp',
    'Outside projects · Other folders'
  ]);

  assert.equal(groups[0].projectPath, '/synthetic/dev/alpha');
  assert.equal(groups[0].canRescan, true);
  assert.equal(groups[0].unreviewedCount, 1);
  assert.equal(groups[0].purgeReadyCount, 1);
  assert.equal(groups[0].totalBytes, 3000);
  assert.equal(groups[2].outside, true);
  assert.equal(groups[2].canRescan, false);
  assert.equal(groups[3].outside, true);
  assert.equal(groups[4].outside, true);

  // Explicit sort options also order project groups (e.g. Largest first puts beta 5000 B ahead of alpha 3000 B).
  const byBytes = groupBundlesByProject(bundles, NOW, { sort: 'bytes' });
  assert.deepEqual(byBytes.map(g => g.label), [
    'beta',
    'alpha',
    'Outside projects · Other folders',
    'Outside projects · /private/tmp',
    'Outside projects · .agent-runtime'
  ]);
  const byName = groupBundlesByProject(bundles, NOW, { sort: 'name' });
  assert.deepEqual(byName.slice(0, 2).map(g => g.label), ['alpha', 'beta']);

  const aged = [
    makeBundle({ id: 'old-small', project: '/synthetic/dev/zeta', bytes: 100, newest_mtime: '2026-09-01T00:00:00Z', signals: { suggested_lifespan: 'review' } }),
    makeBundle({ id: 'new-big', project: '/synthetic/dev/alpha', bytes: 900, newest_mtime: '2026-11-22T00:00:00Z', signals: { suggested_lifespan: 'ephemeral' } }),
    makeBundle({ id: 'invalid-time', project: '/synthetic/dev/omega', bytes: 500, newest_mtime: 'not-a-date', signals: { suggested_lifespan: 'review' } }),
    makeBundle({ id: 'missing-time', project: '/synthetic/dev/delta', bytes: 400, newest_mtime: '', signals: { suggested_lifespan: 'review' } })
  ];
  assert.deepEqual(groupBundlesByProject(aged, NOW, { sort: 'recent' }).map(g => g.label), ['alpha', 'zeta', 'omega', 'delta']);
  assert.deepEqual(groupBundlesByProject(aged, NOW, { sort: 'oldest' }).map(g => g.label), ['zeta', 'alpha', 'omega', 'delta']);
  assert.deepEqual(groupBundlesByProject(aged, NOW, { sort: 'suggested-ephemeral' }).map(g => g.label), ['alpha', 'omega', 'delta', 'zeta']);

  const expiring = [
    makeBundle({ id: 'exp-later', project: '/synthetic/dev/later', bytes: 2000, decision: { choice: 'task', digest: 'dig-1', expires_at: '2026-12-10T00:00:00Z' } }),
    makeBundle({ id: 'exp-soon', project: '/synthetic/dev/soon', bytes: 500, decision: { choice: 'task', digest: 'dig-1', expires_at: '2026-11-23T00:00:00Z' } }),
    makeBundle({ id: 'exp-none', project: '/synthetic/dev/none', bytes: 4000, decision: { choice: 'task', digest: 'dig-1' } }),
    makeBundle({ id: 'exp-bad', project: '/synthetic/dev/bad', bytes: 1000, decision: { choice: 'task', digest: 'dig-1', expires_at: 'invalid' } })
  ];
  assert.deepEqual(groupBundlesByProject(expiring, NOW, { sort: 'expires' }).map(g => g.label), ['soon', 'later', 'none', 'bad']);
});

test('all 7 filter chips match accurately and combine with AND intersection', () => {
  assert.deepEqual(FILTER_CHIPS.map(([id]) => id), [
    'screenshots', 'scripts', 'playwright', 'untracked', 'older-7d', 'older-30d', 'likely-ephemeral'
  ]);
  assert.deepEqual(FILTER_GROUPS.map(g => g.id), ['type', 'age', 'signals']);
  assert.deepEqual(
    FILTER_GROUPS.flatMap(g => g.chips.map(([id]) => id)).sort(),
    FILTER_CHIPS.map(([id]) => id).sort()
  );

  const shotOld = makeBundle({
    id: 'shot-old',
    newest_mtime: '2026-10-10T12:00:00Z',
    types: { png: 5 },
    git: { tracked: 0, ignored: 0, untracked: 5, not_repo: 0, unknown: 0 },
    signals: { category: 'screenshots', git_summary: 'all-untracked', age_days: 43, suggested_lifespan: 'ephemeral', suggestion_reasons: [] }
  });
  const scriptMid = makeBundle({
    id: 'script-mid',
    newest_mtime: '2026-11-10T12:00:00Z',
    types: { mjs: 2, sql: 1 },
    git: { tracked: 0, ignored: 3, untracked: 0, not_repo: 0, unknown: 0 },
    signals: { category: 'scripts', git_summary: 'all-ignored', age_days: 12, suggested_lifespan: 'review', suggestion_reasons: [] }
  });
  const pwNew = makeBundle({
    id: 'pw-new',
    path: '/synthetic/dev/alpha/.playwright-cli/traces',
    newest_mtime: '2026-11-22T08:00:00Z',
    types: { zip: 1 },
    git: { tracked: 0, ignored: 0, untracked: 1, not_repo: 0, unknown: 0 },
    signals: { category: 'playwright', git_summary: 'all-untracked', age_days: 0, suggested_lifespan: 'ephemeral', suggestion_reasons: [] }
  });

  const all = [shotOld, scriptMid, pwNew];
  assert.deepEqual(filterBundles(all, '', 'all', 'name', { filters: ['screenshots'], now: NOW }).map(b => b.id), ['shot-old']);
  assert.deepEqual(filterBundles(all, '', 'all', 'name', { filters: ['scripts'], now: NOW }).map(b => b.id), ['script-mid']);
  assert.deepEqual(filterBundles(all, '', 'all', 'name', { filters: ['playwright'], now: NOW }).map(b => b.id), ['pw-new']);
  assert.deepEqual(filterBundles(all, '', 'all', 'name', { filters: ['untracked'], now: NOW }).map(b => b.id).sort(), ['pw-new', 'shot-old']);
  assert.deepEqual(filterBundles(all, '', 'all', 'name', { filters: ['older-7d'], now: NOW }).map(b => b.id).sort(), ['script-mid', 'shot-old']);
  assert.deepEqual(filterBundles(all, '', 'all', 'name', { filters: ['older-30d'], now: NOW }).map(b => b.id), ['shot-old']);
  assert.deepEqual(filterBundles(all, '', 'all', 'name', { filters: ['likely-ephemeral'], now: NOW }).map(b => b.id).sort(), ['pw-new', 'shot-old']);
  assert.deepEqual(filterBundles(all, '', 'all', 'name', { filters: ['likely-ephemeral', 'older-7d'], now: NOW }).map(b => b.id), ['shot-old']);
  // Multi-select within Type uses OR union while combining with other groups via AND.
  assert.deepEqual(filterBundles(all, '', 'all', 'name', { filters: ['screenshots', 'scripts'], now: NOW }).map(b => b.id).sort(), ['script-mid', 'shot-old']);
  assert.deepEqual(filterBundles(all, '', 'all', 'name', { filters: ['screenshots', 'scripts', 'older-7d'], now: NOW }).map(b => b.id).sort(), ['script-mid', 'shot-old']);
  assert.deepEqual(filterBundles(all, '', 'all', 'name', { filters: ['screenshots', 'scripts', 'older-30d'], now: NOW }).map(b => b.id), ['shot-old']);
  assert.deepEqual(filterBundles(all, '', 'all', 'name', { filters: ['untracked', 'likely-ephemeral'], now: NOW }).map(b => b.id).sort(), ['pw-new', 'shot-old']);
  assert.equal(matchesFilterChip(shotOld, 'screenshots', NOW), true);
});

test('all 5 sort orders work deterministically without mutating input', () => {
  assert.deepEqual(SORT_OPTIONS.map(([id]) => id), ['recent', 'oldest', 'bytes', 'suggested-ephemeral', 'name']);
  const items = [
    makeBundle({ id: 'b-mid', path: '/synthetic/dev/alpha/charlie', bytes: 200, newest_mtime: '2026-11-15T00:00:00Z', signals: { suggested_lifespan: 'review' } }),
    makeBundle({ id: 'b-big', path: '/synthetic/dev/alpha/alpha', bytes: 900, newest_mtime: '2026-11-01T00:00:00Z', signals: { suggested_lifespan: 'task' } }),
    makeBundle({ id: 'b-new', path: '/synthetic/dev/alpha/bravo', bytes: 100, newest_mtime: '2026-11-22T00:00:00Z', signals: { suggested_lifespan: 'ephemeral' } })
  ];

  assert.deepEqual(filterBundles(items, '', 'all', 'recent', { now: NOW }).map(b => b.id), ['b-new', 'b-mid', 'b-big']);
  assert.deepEqual(filterBundles(items, '', 'all', 'oldest', { now: NOW }).map(b => b.id), ['b-big', 'b-mid', 'b-new']);
  assert.deepEqual(filterBundles(items, '', 'all', 'bytes', { now: NOW }).map(b => b.id), ['b-big', 'b-mid', 'b-new']);
  assert.deepEqual(filterBundles(items, '', 'all', 'suggested-ephemeral', { now: NOW }).map(b => b.id), ['b-new', 'b-big', 'b-mid']);
  assert.deepEqual(filterBundles(items, '', 'all', 'name', { now: NOW }).map(b => b.id), ['b-big', 'b-new', 'b-mid']);
  assert.equal(items[0].id, 'b-mid');
});

test('scan staleness cue flags scans older than 24 hours with human relative age', () => {
  const fresh = scanStaleness({ completed_at: '2026-11-22T06:00:00Z' }, NOW);
  assert.equal(fresh.stale, false);
  assert.equal(fresh.label, 'Scanned 6h ago');

  const weeksOld = scanStaleness({ completed_at: '2026-10-15T12:00:00Z' }, NOW);
  assert.equal(weeksOld.stale, true);
  assert.equal(weeksOld.label, 'Scanned 5 weeks ago');
  assert.equal(formatRelativeAge('2026-11-20T12:00:00Z', NOW), '2 days ago');
});

test('decision eligibility, type summary, git badge and Work project cross-link matching', () => {
  const clean = makeBundle();
  assert.equal(decisionEligibility(clean).canCleanupOrTask, true);
  assert.equal(decisionEligibility(clean).allowedChoices.has('ephemeral'), true);

  // Matches internal/artifactscan/state.go decisionChoiceAllowed:
  // protected, incomplete, tracked, and git-unknown bundles allow keep & defer, disallow ephemeral/task/preserve.
  const partial = makeBundle({ complete: false });
  const partialElig = decisionEligibility(partial);
  assert.equal(partialElig.canDecide, true);
  assert.equal(partialElig.canCleanupOrTask, false);
  assert.deepEqual([...partialElig.allowedChoices].sort(), ['defer', 'keep']);

  const tracked = makeBundle({ git: { tracked: 1, ignored: 0, untracked: 3, not_repo: 0, unknown: 0 } });
  const trackedElig = decisionEligibility(tracked);
  assert.equal(trackedElig.canCleanupOrTask, false);
  assert.deepEqual([...trackedElig.allowedChoices].sort(), ['defer', 'keep']);
  assert.equal(gitStatusBadge(tracked).label, 'tracked');

  const unknownGit = makeBundle({ git: { tracked: 0, ignored: 0, untracked: 2, not_repo: 0, unknown: 1 } });
  assert.deepEqual([...decisionEligibility(unknownGit).allowedChoices].sort(), ['defer', 'keep']);

  const prot = makeBundle({ protected: true });
  const protElig = decisionEligibility(prot);
  assert.equal(protElig.canDecide, true);
  assert.equal(protElig.canCleanupOrTask, false);
  assert.deepEqual([...protElig.allowedChoices].sort(), ['defer', 'keep']);

  assert.equal(bundleTypeSummary(makeBundle({ types: { png: 12, sql: 1 } })), '12 PNGs · 1 SQL');
  assert.match(decisionErrorMessage({ errorCode: 'digest-mismatch' }), /changed since the last scan/);
  assert.match(decisionErrorMessage({ errorCode: 'decisions-unavailable' }), /cannot be saved here/);

  // Work-to-Artifacts canonical project path matching (trailing slash normalization & multi-checkout parity)
  assert.equal(normalizeProjectPath('/synthetic/dev/alpha///'), '/synthetic/dev/alpha');
  const inv = {
    bundles: [
      makeBundle({ id: 'p1', project: '/synthetic/dev/alpha/', lifecycle_state: 'purge_ready', review_state: 'decided', decision: { choice: 'ephemeral', digest: 'dig-1' } }),
      makeBundle({ id: 'p2', project: '/synthetic/dev/alpha', lifecycle_state: 'purge_ready', review_state: 'decided', decision: { choice: 'ephemeral', digest: 'dig-1' } }),
      makeBundle({ id: 'p2-wt', project: '/synthetic/dev/alpha-wt', lifecycle_state: 'needs_review' }),
      makeBundle({ id: 'p3', project: '/synthetic/dev/beta', lifecycle_state: 'needs_review' }),
      makeBundle({ id: 'p4', project: '/synthetic/dev/gamma', lifecycle_state: 'kept', review_state: 'decided', decision: { choice: 'keep', digest: 'dig-1' } }),
      makeBundle({ id: 'p4-wt', project: '/synthetic/dev/gamma-wt', lifecycle_state: 'needs_review' })
    ]
  };
  const map = summarizeArtifactsByProject(inv, NOW);
  const alphaMatch = matchWorkProjectArtifacts(map, ['/synthetic/dev/alpha']);
  assert.equal(alphaMatch.label, '2 for the Trash');
  assert.equal(alphaMatch.scope, 'purge');
  assert.equal(alphaMatch.badgeCount, 2);
  assert.equal(alphaMatch.total, 2);
  assert.equal(alphaMatch.purgeReady, 2);
  assert.deepEqual(alphaMatch.projectPaths, ['/synthetic/dev/alpha']);
  assert.equal(filterBundles(inv.bundles, '', alphaMatch.scope, 'name', { projects: alphaMatch.projectPaths, now: NOW }).length, alphaMatch.badgeCount);

  // Multi-checkout Work project with purgeReady > 0 shows '2 for the Trash' and opens 'purge' (2 rows).
  const multiMatch = matchWorkProjectArtifacts(map, ['/synthetic/dev/alpha/', '/synthetic/dev/alpha-wt']);
  assert.equal(multiMatch.total, 3);
  assert.equal(multiMatch.needsReview, 1);
  assert.equal(multiMatch.purgeReady, 2);
  assert.equal(multiMatch.label, '2 for the Trash');
  assert.equal(multiMatch.scope, 'purge');
  assert.equal(multiMatch.badgeCount, 2);
  assert.deepEqual(multiMatch.projectPaths, ['/synthetic/dev/alpha', '/synthetic/dev/alpha-wt']);
  assert.equal(filterBundles(inv.bundles, '', multiMatch.scope, 'name', { projects: multiMatch.projectPaths, now: NOW }).length, multiMatch.badgeCount);

  // Multi-checkout Work project with 1 kept + 1 unreviewed shows '2 artifacts' and MUST open 'all' (2 rows, never 1).
  const mixedGamma = matchWorkProjectArtifacts(map, ['/synthetic/dev/gamma', '/synthetic/dev/gamma-wt']);
  assert.equal(mixedGamma.label, '2 artifacts');
  assert.equal(mixedGamma.scope, 'all');
  assert.equal(mixedGamma.badgeCount, 2);
  const filteredGamma = filterBundles(inv.bundles, '', mixedGamma.scope, 'name', { projects: mixedGamma.projectPaths, now: NOW });
  assert.equal(filteredGamma.length, 2);
  assert.deepEqual(filteredGamma.map(b => b.id).sort(), ['p4', 'p4-wt']);

  // Single project where every artifact needs review shows '1 artifact' and opens 'review' (1 row).
  const betaMatch = matchWorkProjectArtifacts(map, ['/synthetic/dev/beta/']);
  assert.equal(betaMatch.label, '1 artifact');
  assert.equal(betaMatch.scope, 'review');
  assert.equal(betaMatch.badgeCount, 1);
  assert.equal(betaMatch.needsReview, 1);
  assert.equal(filterBundles(inv.bundles, '', betaMatch.scope, 'name', { projects: betaMatch.projectPaths, now: NOW }).length, betaMatch.badgeCount);

  assert.equal(matchWorkProjectArtifacts(map, ['/synthetic/dev/unmatched']), null);
  assert.equal(summarizeArtifactsByProject(null), null);
});

test('branch-merged task expiry, provenance search, and read-only harness rollup validation', () => {
  const mergedTask = makeBundle({
    id: 'task-merged',
    review_state: 'decided',
    branch_status: 'merged-or-gone',
    branch_status_reason: 'Linked branch feat/done merged or deleted',
    provenance: { source: 'manifest', declared_lifespan: 'task', purpose: 'PR verification shots', branch: 'feat/done', ttl_hours: 168 },
    decision: { choice: 'task', reason: 'PR', date: '2026-11-20T00:00:00Z', digest: 'dig-1', branch: { repo: '/synthetic/dev/alpha', branch_name: 'feat/done', head_oid: 'abc' } }
  });
  assert.equal(effectiveLifecycle(mergedTask, NOW), 'purge_ready');
  assert.equal(stateLabel(mergedTask, NOW), 'Branch merged');
  assert.deepEqual(filterBundles([mergedTask], 'PR verification', 'all', 'name', { now: NOW }).map(b => b.id), ['task-merged']);

  const env = {
    schema: 'aid.artifacts/v1',
    status: 'ok',
    reason: null,
    canScan: true,
    scan: { state: 'idle', startedAt: null, finishedAt: null, error: null },
    inventory: {
      schema: 'agent-artifacts.inventory/v2',
      scan: { roots: [], complete: true },
      bundles: [mergedTask],
      harness_rollups: [
        {
          id: 'hr-1',
          harness: 't3',
          bucket: 'worktrees',
          path: '/synthetic/home/.t3/worktrees',
          protected: true,
          files: 30,
          bytes: 1024 * 1024,
          age_buckets: { under_7d: { files: 10, bytes: 256 * 1024 }, days_7_30: { files: 20, bytes: 768 * 1024 }, over_30d: { files: 0, bytes: 0 } },
          top_dirs: [{ name: 'demo/wt-1', path: '/synthetic/home/.t3/worktrees/demo/wt-1', files: 20, bytes: 768 * 1024, worktree_status: 'orphaned' }],
          worktrees: { registered: 1, orphaned: 1, unknown: 0, orphaned_bytes: 768 * 1024 },
          complete: true,
          warnings: []
        }
      ]
    }
  };
  assert.equal(validateArtifacts(env).status, 'ok');
  const summary = summarizeHarnessRollups(env.inventory.harness_rollups);
  assert.equal(summary.buckets, 1);
  assert.equal(summary.orphanedWorktrees, 1);
  assert.equal(summary.orphanedBytes, 768 * 1024);

  // Non-protected harness rollup must be rejected
  const badEnv = structuredClone(env);
  badEnv.inventory.harness_rollups[0].protected = false;
  assert.throws(() => validateArtifacts(badEnv));

  // Unknown branch status must be rejected
  const badBranch = structuredClone(env);
  badBranch.inventory.bundles[0].branch_status = 'rebased';
  assert.throws(() => validateArtifacts(badBranch));
});


function memoryStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return { getItem: k => (map.has(k) ? map.get(k) : null), setItem: (k, v) => { map.set(k, String(v)); }, map };
}

test('saved Artifacts view round-trips layout and drops unknown or malformed values', () => {
  const storage = memoryStorage();
  assert.deepEqual(readArtifactView(storage), defaultArtifactView());
  assert.equal(writeArtifactView(storage, { scope: 'keep', groupMode: 'project', sortValue: 'bytes', explicitSort: true, filters: ['screenshots'], collapsed: ['/p/one', '/p/two'] }), true);
  assert.deepEqual(readArtifactView(storage), { scope: 'keep', groupMode: 'project', sortValue: 'bytes', explicitSort: true, filters: ['screenshots'], collapsed: ['/p/one', '/p/two'] });

  storage.setItem(ARTIFACT_VIEW_KEY, JSON.stringify({ scope: 'nope', groupMode: 'grid', sortValue: 'random', explicitSort: 'yes', filters: ['screenshots', 'bogus', 'screenshots', 3], collapsed: ['', 7, '/p/a', '/p/a'] }));
  assert.deepEqual(readArtifactView(storage), { ...defaultArtifactView(), filters: ['screenshots'], collapsed: ['/p/a'] });

  storage.setItem(ARTIFACT_VIEW_KEY, '{not json');
  assert.deepEqual(readArtifactView(storage), defaultArtifactView());
  storage.setItem(ARTIFACT_VIEW_KEY, '[1,2]');
  assert.deepEqual(readArtifactView(storage), defaultArtifactView());
});

test('saved Artifacts view survives missing or failing storage', () => {
  assert.deepEqual(readArtifactView(null), defaultArtifactView());
  const throwing = { getItem() { throw new Error('denied'); }, setItem() { throw new Error('quota'); } };
  assert.deepEqual(readArtifactView(throwing), defaultArtifactView());
  assert.equal(writeArtifactView(throwing, defaultArtifactView()), false);
  const many = memoryStorage();
  writeArtifactView(many, { ...defaultArtifactView(), collapsed: Array.from({ length: 700 }, (_, i) => `/p/${i}`) });
  assert.equal(readArtifactView(many).collapsed.length, 500);
});

test('decision toast names the bundle or the count, and undo errors explain the refusal', () => {
  assert.equal(decisionToastText('keep', [{ id: 'a', path: '/x/rekpad/artifacts/l1b-demo' }]), 'Marked Keep: l1b-demo');
  assert.equal(decisionToastText('ephemeral', [{ id: 'a' }, { id: 'b' }]), 'Marked 2 bundles Ephemeral');
  assert.match(undoErrorMessage({ errorCode: 'undo-unavailable' }), /changed since/);
  assert.match(undoErrorMessage({ errorCode: 'scan-running' }), /scan is running/);
  assert.match(undoErrorMessage({ errorCode: 'state-locked' }), /still running/);
});

test('a layout patch keeps the other saved fields', () => {
  const storage = memoryStorage();
  writeArtifactView(storage, { scope: 'keep', groupMode: 'project', sortValue: 'recent', explicitSort: false, filters: ['screenshots'], collapsed: ['/p/one'] });
  saveArtifactViewPatch(storage, { sortValue: 'bytes', explicitSort: true });
  assert.deepEqual(readArtifactView(storage), { scope: 'keep', groupMode: 'project', sortValue: 'bytes', explicitSort: true, filters: ['screenshots'], collapsed: ['/p/one'] });
  assert.match(undoErrorMessage({ errorCode: 'decision-not-allowed' }), /no longer allowed/);
});

test('the layout writer never produces more than the reader accepts', () => {
  const storage = memoryStorage();
  const long = Array.from({ length: 350 }, (_, i) => `/p/${String(i).padStart(4, '0')}/${'x'.repeat(400)}`);
  assert.equal(writeArtifactView(storage, { ...defaultArtifactView(), scope: 'keep', collapsed: long }), true);
  assert.ok(storage.getItem(ARTIFACT_VIEW_KEY).length <= 65536);
  const read = readArtifactView(storage);
  assert.equal(read.scope, 'keep', 'an oversized fold list must not reset the layout');
  assert.ok(read.collapsed.length > 0 && read.collapsed.length < 350);
  assert.equal(read.collapsed.at(-1), long.at(-1), 'the newest folds are kept');
});

test('the archive decision has one name, and a deferred bundle says when it is due', () => {
  const now = new Date('2026-10-13T12:00:00Z');
  const decided = (id, choice, extra = {}) => ({ id, path: `/synthetic/${id}`, complete: true, protected: false, metadata_digest: 'digest', git: {}, decision: { choice, digest: 'digest', ...extra } });
  assert.equal(stateLabel(decided('a', 'preserve'), now), 'Archive');
  assert.equal(decisionToastText('preserve', [decided('a', 'preserve')]), 'Marked Archive: a');
  assert.equal(stateLabel(decided('b', 'defer'), now), 'Deferred');
  assert.deepEqual([formatRevisit('2026-10-20T12:00:00Z', now), formatRevisit('2026-10-13T11:00:00Z', now), formatRevisit(undefined, now)], ['Decide again in 7d', 'Time to decide', 'No date set']);
  const order = filterBundles([decided('none', 'defer'), decided('later', 'defer', { revisit_at: '2099-01-02T00:00:00Z' }), decided('task', 'task', { expires_at: '2099-01-01T00:00:00Z' })], '', 'task');
  assert.deepEqual(order.map(b => b.id), ['task', 'later', 'none'], 'sorted by the date each is due');
});

test('a stale record says what the last scan saw, and an earlier default reason is shown in the new words', () => {
  const b = { metadata_digest: 'now', complete: true };
  assert.equal(staleWords({ digest: 'then' }, b), 'names, sizes or dates had changed at the last scan');
  assert.equal(staleWords({ digest: 'then', stale: true, stale_reason: 'scan-incomplete' }, b), 'the last scan of this bundle was incomplete');
  assert.equal(staleWords({ digest: 'now' }, { ...b, complete: false }), 'the last scan of this bundle was incomplete');
  assert.equal(staleWords({ digest: 'now', stale: true, stale_reason: 'constructor' }, b), 'it did not match the last scan');
  assert.equal(decisionReason('Marked preserve elsewhere in Artifacts desk'), 'Marked Archive in Artifacts');
  assert.equal(decisionReason('My own note'), 'My own note');
  assert.equal(decisionReason(undefined), undefined);
});
