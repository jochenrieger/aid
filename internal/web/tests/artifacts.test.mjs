import test from 'node:test';
import assert from 'node:assert/strict';
import vm from 'node:vm';
import { readFileSync } from 'node:fs';
import { DashboardClient } from '../static/client.js';
import { snapshot } from './fixtures.mjs';
import { SCOPES, scanTime, searchableInventory, bundleMatches, artifactStatus, bundleCount, bundleState, currentRecord, filterBundles, inventoryReceipt, issueSummary, scopeCounts, validateArtifacts, ageDays, formatAge, formatSignalHint } from '../static/artifacts-model.js';
const bundle = (extra = {}) => ({ id: 'one', path: '/synthetic/one', complete: true, metadata_digest: 'digest', bytes: 10, files: 1, members: [], ...extra });
const envelope = (extra = {}) => ({ schema: 'aid.artifacts/v1', status: 'ok', reason: null, canScan: true, scan: { state: 'idle', startedAt: null, finishedAt: null, error: null }, inventory: { schema: 'agent-artifacts.inventory/v1', bundles: [bundle()], scan: { roots: [], complete: true } }, ...extra });
const flush = () => new Promise(resolve => setImmediate(resolve));
const response = (data, status = 200) => ({ status, ok: status >= 200 && status < 300, json: async () => data, text: async () => JSON.stringify(data) });
function harness() {
  const timers = new Map(), requests = [], states = []; let id = 0, visible = true, mono = 0, answer = async () => response(envelope());
  const client = new DashboardClient({ fetch: async (url, options) => { if (url.startsWith('/api/v1/artifacts')) { requests.push({ url, options }); return answer(url, options); } return response(snapshot()); }, wall: () => Date.now(), monotonic: () => mono, visible: () => visible, setTimer: (fn, ms) => { timers.set(++id, { fn, ms }); return id; }, clearTimer: key => timers.delete(key), change: () => {}, clear: () => {}, loginComplete: () => {} });
  client.watchArtifacts(state => states.push(state));
  return { client, timers, requests, states, answer(fn) { answer = fn; }, visible(value) { visible = value; client.visibilityChanged(); }, advance(ms) { mono += ms; } };
}
test('metadata changes and incomplete bundles never apply an old purge-eligible decision', () => {
  const b = bundle({ decision: { digest: 'digest', choice: 'ephemeral' } }); assert.equal(bundleState(b), 'decided');
  assert.equal(currentRecord(b.decision, { ...b, complete: false }), false);
  assert.equal(bundleState({ ...b, complete: false }), 'changed');
  assert.equal(bundleState({ ...b, metadata_digest: 'changed' }), 'changed');
  assert.equal(bundleState({ ...b, assessment: { stale: true } }), 'changed');
  assert.equal(bundleState({ ...b, protected: true }), 'protected');
});
test('incomplete bundles with matching non-stale keep or defer stay decided and not stale', () => {
  const incompleteKeep = bundle({
    id: 'inc-keep',
    complete: false,
    review_state: 'decided',
    lifecycle_state: 'kept',
    decision: { digest: 'digest', choice: 'keep', reason: 'Keep partial', date: '2026-11-22T10:00:00Z' }
  });
  const incompleteDefer = bundle({
    id: 'inc-defer',
    complete: false,
    review_state: 'decided',
    lifecycle_state: 'deferred',
    decision: { digest: 'digest', choice: 'defer', reason: 'Defer partial', date: '2026-11-22T10:00:00Z', revisit_at: '2099-01-01T00:00:00Z' }
  });
  assert.equal(currentRecord(incompleteKeep.decision, incompleteKeep), true);
  assert.equal(bundleState(incompleteKeep), 'decided');
  assert.equal(currentRecord(incompleteDefer.decision, incompleteDefer), true);
  assert.equal(bundleState(incompleteDefer), 'decided');
  assert.deepEqual(filterBundles([incompleteKeep, incompleteDefer], '', 'review').map(b => b.id), []);
  assert.deepEqual(filterBundles([incompleteKeep, incompleteDefer], '', 'decided').map(b => b.id).sort(), ['inc-defer', 'inc-keep']);
  assert.deepEqual(filterBundles([incompleteKeep, incompleteDefer], '', 'keep').map(b => b.id), ['inc-keep']);
  assert.deepEqual(filterBundles([incompleteKeep, incompleteDefer], '', 'task').map(b => b.id), ['inc-defer'], 'a deferred bundle is found beside the tasks');
  assert.deepEqual(scopeCounts([incompleteKeep, incompleteDefer]), { review: 0, purge: 0, task: 1, keep: 1, protected: 0, all: 2 });

  // Digest mismatch or stale flag on incomplete keep/defer still marks it changed / Needs review.
  assert.equal(currentRecord(incompleteKeep.decision, { ...incompleteKeep, metadata_digest: 'other' }), false);
  assert.equal(bundleState({ ...incompleteKeep, metadata_digest: 'other' }), 'changed');
  assert.equal(currentRecord({ ...incompleteKeep.decision, stale: true }, incompleteKeep), false);

  // Purge-eligible choices and assessments on incomplete bundles still require complete === true.
  for (const choice of ['ephemeral', 'cleanup-candidate', 'task', 'preserve']) {
    const b = bundle({ complete: false, decision: { digest: 'digest', choice } });
    assert.equal(currentRecord(b.decision, b), false, choice);
    assert.equal(bundleState(b), 'changed', choice);
  }
  const incAssessed = bundle({ complete: false, assessment: { digest: 'digest', purpose: 'note' } });
  assert.equal(currentRecord(incAssessed.assessment, incAssessed), false);
  assert.equal(bundleState(incAssessed), 'changed');
});
test('assessment scope includes stale assessments; search covers value; sorts do not mutate input', () => {
  const data = [bundle(), bundle({ id: 'two', path: '/synthetic/two', bytes: 30, assessment: { value: 'reference', stale: true } })];
  assert.deepEqual(filterBundles(data, 'reference', 'assessed').map(b => b.id), ['two']);
  assert.deepEqual(filterBundles(data, '', 'all').map(b => b.id), ['two', 'one']); assert.equal(data[0].id, 'one');
  assert.equal(issueSummary(['Depth limit at /synthetic', 'Permission error']), '1 subfolder below the depth limit, 1 error');
});
test('envelope rejects incompatible schema and duplicate identities', () => {
  assert.equal(validateArtifacts(envelope()).status, 'ok');
  const v2 = envelope();
  v2.inventory.schema = 'agent-artifacts.inventory/v2';
  v2.inventory.bundles[0].kind = 'file-group';
  v2.inventory.bundles[0].signals = { category: 'screenshots', git_summary: 'all-untracked', age_days: 2, suggested_lifespan: 'ephemeral', suggestion_reasons: ['2 untracked PNG files'] };
  assert.equal(validateArtifacts(v2).status, 'ok');
  const v3 = envelope(); v3.inventory.schema = 'agent-artifacts.inventory/v3';
  assert.throws(() => validateArtifacts(v3));
  assert.throws(() => validateArtifacts(envelope({ schema: 'other' })));
  const invalid = envelope(); invalid.inventory.bundles.push(bundle()); assert.throws(() => validateArtifacts(invalid));
  const shortened = envelope(); shortened.inventory.bundles[0].members_truncated = true;
  assert.equal(validateArtifacts(shortened).status, 'ok');
  shortened.inventory.bundles[0].members_truncated = 'true';
  assert.throws(() => validateArtifacts(shortened));
  assert.throws(() => validateArtifacts(envelope({ scan: { state: 'failed', detail: {} } })));
});
test('inventory is lazy, authenticated and cleared on logout; late answers cannot restore it', async () => {
  const h = harness(); h.client.showArtifacts(true); assert.equal(h.requests.length, 0);
  await h.client.login('synthetic-token'); assert.equal(h.requests.length, 0);
  let resolve; h.answer(() => new Promise(done => { resolve = done; })); h.client.showArtifacts(true);
  assert.equal(h.requests[0].options.headers.Authorization, 'Bearer synthetic-token');
  h.client.logout(); resolve(response(envelope())); await flush(); assert.equal(h.client.artifacts, null); assert.equal(h.requests[0].options.signal.aborted, true);
});
test('only visible running scans poll and scan requests send exact empty JSON', async () => {
  const h = harness(); await h.client.login('synthetic-token'); h.client.showArtifacts(true); await flush();
  assert.equal([...h.timers.values()].some(t => t.ms === 1500), false);
  h.answer(async () => response(envelope({ scan: { state: 'running' } }), 202)); await h.client.refreshArtifacts(true);
  assert.equal(h.requests.at(-1).url, '/api/v1/artifacts/scan'); assert.equal(h.requests.at(-1).options.body, '{}');
  assert.equal([...h.timers.values()].some(t => t.ms === 1500), true);
  h.client.showArtifacts(false); assert.equal([...h.timers.values()].some(t => t.ms === 1500), false);
  h.client.logout();
});
test('tab hiding cancels artifact reads and unauthorized reads end the session', async () => {
  const h = harness(); await h.client.login('synthetic-token');
  let resolve; h.answer(() => new Promise(done => { resolve = done; })); h.client.showArtifacts(true); h.visible(false);
  assert.equal(h.requests[0].options.signal.aborted, true); resolve(response(envelope())); await flush(); assert.equal(h.client.artifacts, null);
  h.answer(async () => response({}, 401)); h.visible(true); await flush(); assert.equal(h.client.active, false); assert.equal(h.client.artifacts, null);
});
test('status explains bounded failures and distinguishes a later saved inventory', () => {
  const view = envelope({ scan: { state: 'failed', error: 'scan-timeout', finishedAt: '2026-10-01T10:00:00Z' } });
  view.inventory.scan.completed_at = '2026-10-02T10:00:00Z';
  const message = artifactStatus(view);
  assert.match(message, /The last scan failed at/);
  assert.match(message, /reached its time limit.*exclusions.*one project at a time/);
  assert.match(message, /Newer results from/);
  assert.doesNotMatch(message, /scan-timeout/);
  const explained = artifactStatus(envelope({ scan: { state: 'failed', error: 'scan-failed', detail: 'JSON size limit exceeded. Add exclusions' } }));
  assert.match(explained, /^The last scan failed\. The scanner reported: JSON size limit exceeded\. Add exclusions\./);
  assert.doesNotMatch(explained, /did not finish/);
  const missing = { status: 'missing', inventory: null, canScan: false };
  assert.match(artifactStatus(envelope({ ...missing, scanBlocker: 'config-missing' })), /Review the suggested folders/);
  assert.match(artifactStatus(envelope({ ...missing, scanBlocker: 'git-unavailable' })), /scanner needs Git/);
  assert.match(artifactStatus(envelope(missing)), /Check Artifacts settings/);
  assert.match(artifactStatus(envelope({ status: 'unavailable', reason: 'inventory-unsafe' })), /did not pass the safety check/);
  assert.doesNotMatch(artifactStatus(envelope({ status: 'unavailable', reason: 'unexpected-private-value' })), /unexpected-private-value/);
  assert.equal(bundleCount(1), '1 bundle');
  assert.equal(bundleCount(2048), `${(2048).toLocaleString()} bundles`);
});
test('background scan polling never publishes foreground pending and still serializes requests', async () => {
  const h = harness(); await h.client.login('synthetic-token');
  h.answer(async () => response(envelope({ scan: { state: 'running' } })));
  h.client.showArtifacts(true); await flush();
  const poll = [...h.timers.values()].find(timer => timer.ms === 1500);
  let resolve;
  h.answer(() => new Promise(done => { resolve = done; }));
  h.states.length = 0;
  poll.fn();
  const sent = h.requests.length;
  await h.client.refreshArtifacts();
  assert.equal(h.requests.length, sent);
  assert.equal(h.states.some(state => state.pending), false);
  assert.equal(h.requests.at(-1).url, '/api/v1/artifacts/scan-status');
  resolve(response({ state: 'running' })); await flush();
  assert.equal(h.requests.length, sent, 'an unchanged scan never fetches inventory');
  assert.equal(h.states.length, 0, 'an unchanged scan never redraws inventory');

  const pollAgain = () => [...h.timers.values()].filter(timer => timer.ms === 1500).at(-1).fn();
  pollAgain();
  const stale = resolve;
  [...h.timers.values()].find(timer => timer.ms === 10000).fn();
  assert.match(h.client.artifactsError, /Checking again/);
  stale(response({ state: 'idle' })); await flush();
  assert.equal(h.client.artifacts.scan.state, 'running');

  const beforeRetry = h.requests.length;
  h.answer(async url => response(url.endsWith('/scan-status') ? { state: 'idle' } : envelope()));
  pollAgain(); await flush();
  assert.deepEqual(h.requests.slice(beforeRetry).map(r => r.url), ['/api/v1/artifacts/scan-status', '/api/v1/artifacts']);
  assert.equal(h.client.artifacts.scan.state, 'idle');
  assert.equal(h.states.some(state => state.pending), false);
  h.client.logout();
});
test('returning to Artifacts retries a running scan after an inventory timeout', async () => {
  const h = harness(); await h.client.login('synthetic-token');
  h.answer(async () => response(envelope({ scan: { state: 'running' } })));
  h.client.showArtifacts(true); await flush();
  h.visible(false);
  h.answer(() => new Promise(() => {}));
  h.visible(true);
  [...h.timers.values()].find(timer => timer.ms === 10000).fn();
  assert.match(h.client.artifactsError, /Checking the scan status/);
  h.answer(async () => response({ state: 'running' }));
  [...h.timers.values()].find(timer => timer.ms === 1500).fn(); await flush();
  assert.equal(h.requests.at(-1).url, '/api/v1/artifacts/scan-status');
  assert.equal(h.states.at(-1).error, '');
  h.client.logout();
});
test('503 definitively refuses a scan instead of suggesting an unknown outcome', async () => {
  const h = harness(); await h.client.login('synthetic-token'); h.client.showArtifacts(true); await flush();
  h.answer(async () => response({ error: 'scan-unavailable' }, 503));
  await h.client.refreshArtifacts(true);
  assert.match(h.client.artifactsError, /AID refused the scan/);
  assert.doesNotMatch(h.client.artifactsError, /could not be confirmed|scan-unavailable/);
  assert.equal(h.states.some(state => state.pending), true);
  h.client.logout();
});
test('scope counts agree with the scope filter for every scope', () => {
  const data = [
    bundle(), bundle({ id: 'two', path: '/synthetic/two', protected: true, assessment: { value: 'reference' } }),
    bundle({ id: 'three', path: '/synthetic/three', decision: { digest: 'digest', choice: 'keep' } }),
    bundle({ id: 'four', path: '/synthetic/four', review_state: 'changed', assessment: { stale: true } }),
    bundle({ id: 'five', path: '/synthetic/five', decision: { digest: 'digest', choice: 'ephemeral' } }),
    bundle({ id: 'six', path: '/synthetic/six', decision: { digest: 'digest', choice: 'task', expires_at: '2099-01-01T00:00:00Z' } })
  ];
  const counts = scopeCounts(data);
  assert.deepEqual(counts, { review: 2, purge: 1, task: 1, keep: 1, protected: 1, all: 6 });
  assert.deepEqual(SCOPES.map(([id]) => id), ['review', 'purge', 'task', 'keep', 'protected', 'all']);
  for (const [id] of SCOPES) assert.equal(counts[id], filterBundles(data, '', id).length, id);
  assert.deepEqual(scopeCounts(), { review: 0, purge: 0, task: 0, keep: 0, protected: 0, all: 0 });
});
test('the rail chip states the saved inventory and is never green', () => {
  const complete = envelope(); complete.inventory.scan = { ...complete.inventory.scan, complete: true, completed_at: '2026-10-02T10:00:00Z' };
  const partial = envelope(); partial.inventory.scan = { ...partial.inventory.scan, complete: false, completed_at: '2026-10-02T10:00:00Z' };
  const scanned = `Scanned ${scanTime('2026-10-02T10:00:00Z')}`;
  const options = { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' };
  assert.equal(scanTime('2026-10-02T10:00:00Z', new Date('2026-10-07T10:00:00Z')), new Date('2026-10-02T10:00:00Z').toLocaleString(undefined, options));
  assert.equal(scanTime('2025-03-02T10:00:00Z', new Date('2026-10-07T10:00:00Z')), new Date('2025-03-02T10:00:00Z').toLocaleString(undefined, { year: 'numeric', ...options }), 'another year is named');
  assert.equal(scanTime(null), 'at an unknown time'); assert.equal(scanTime('not a time'), 'at an unknown time');
  assert.deepEqual(inventoryReceipt(complete), { text: scanned, tone: 'present' });
  assert.deepEqual(inventoryReceipt(partial), { text: `${scanned} · partial`, tone: 'attention' });
  assert.deepEqual(inventoryReceipt(complete, 'Loading the scan results timed out. Refresh to try again.'), { text: scanned, tone: 'attention' }, 'a failed refresh confirms nothing');
  assert.deepEqual(inventoryReceipt({ ...complete, scan: { state: 'failed', error: 'scan-timeout' } }), { text: scanned, tone: 'attention' });
  assert.deepEqual(inventoryReceipt({ ...complete, scan: { state: 'running' } }), { text: 'Scanning folders…', tone: 'attention' });
  assert.deepEqual(inventoryReceipt(envelope({ status: 'missing', inventory: null })), { text: 'Not scanned yet', tone: 'attention' });
  assert.deepEqual(inventoryReceipt(envelope({ status: 'unavailable', inventory: null, reason: 'unexpected-private-value' })), { text: 'Scan results unavailable', tone: 'attention' });
  assert.deepEqual(inventoryReceipt(null, '', true), { text: 'Loading scan results…', tone: 'attention' });
  assert.deepEqual(inventoryReceipt(null), { text: 'Scan results not loaded', tone: 'attention' });
  assert.deepEqual(inventoryReceipt(null, 'Loading the scan results timed out. Refresh to try again.'), { text: 'Scan results not loaded', tone: 'attention' });
  for (const view of [complete, partial, null, envelope({ status: 'missing', inventory: null })]) assert.notEqual(inventoryReceipt(view).tone, 'ok');
});
test('a search outside the artifacts area knows what it can use of the inventory state', () => {
  const view = envelope(); view.inventory.scan = { ...view.inventory.scan, complete: false, completed_at: '2026-10-02T10:00:00Z' };
  assert.deepEqual(searchableInventory({ view, error: '', pending: false }), { state: 'ready', bundles: view.inventory.bundles, scan: `scanned ${scanTime('2026-10-02T10:00:00Z')} · partial` });
  assert.equal(searchableInventory({ view, error: 'Loading the scan results timed out. Refresh to try again.', pending: false }).state, 'ready', 'a held inventory stays searchable and names its scan');
  assert.deepEqual(searchableInventory({ view: envelope({ status: 'missing', inventory: null }), error: '', pending: false }), { state: 'none' });
  assert.deepEqual(searchableInventory({ view: envelope({ status: 'unavailable', inventory: null }), error: '', pending: false }), { state: 'none' });
  assert.deepEqual(searchableInventory({ view: null, error: '', pending: true }), { state: 'pending' });
  assert.deepEqual(searchableInventory({ view: null, error: 'Inventory could not be read.', pending: false }), { state: 'unread' });
  assert.deepEqual(searchableInventory({ view: null, error: '', pending: false }), { state: 'unread' });
  assert.deepEqual(searchableInventory(), { state: 'unread' });
});
test('the services search counts the bundles of every scope its query matches', () => {
  const ready = { state: 'ready', scan: 'scanned Oct 2, 10:00 AM', bundles: [bundle(), bundle({ id: 'two', path: '/synthetic/two', protected: true }), bundle({ id: 'three', path: '/other/three' })] };
  assert.deepEqual(bundleMatches(ready, 'synthetic'), { count: 2, text: '2 artifact bundles match this search. The folders were scanned Oct 2, 10:00 AM.' });
  assert.deepEqual(bundleMatches(ready, ' THREE '), { count: 1, text: '1 artifact bundle matches this search. The folders were scanned Oct 2, 10:00 AM.' });
  assert.equal(bundleMatches(ready, 'no-match'), null);
  assert.equal(bundleMatches(ready, '  '), null);
  for (const state of ['pending', 'unread', 'none']) assert.equal(bundleMatches({ state }, 'synthetic'), null, state);
  assert.equal(bundleMatches(null, 'synthetic'), null);
});
test('a search read happens once outside the artifacts area, never scans and never polls', async () => {
  const h = harness();
  h.client.searchArtifacts(); assert.equal(h.requests.length, 0, 'nothing is read before login');
  await h.client.login('synthetic-token'); assert.equal(h.requests.length, 0);
  h.answer(async () => response(envelope({ scan: { state: 'running' } })));
  h.client.searchArtifacts();
  assert.equal(h.requests.length, 1);
  assert.deepEqual([h.requests[0].url, h.requests[0].options.method], ['/api/v1/artifacts', 'GET']);
  assert.equal(h.states.at(-1).pending, true, 'the read is stated while it runs');
  h.client.searchArtifacts(); assert.equal(h.requests.length, 1, 'a request in flight is not doubled');
  await flush();
  assert.equal(h.client.artifacts.scan.state, 'running');
  assert.equal([...h.timers.values()].some(t => t.ms === 1500), false, 'a running scan is not followed outside the artifacts area');
  h.client.searchArtifacts(); assert.equal(h.requests.length, 1, 'a held answer is not read again');
  // The artifacts area reads again on its own rule and keeps the answer when it is left.
  h.client.showArtifacts(true); await flush(); assert.equal(h.requests.length, 2);
  h.client.showArtifacts(false); h.client.searchArtifacts(); assert.equal(h.requests.length, 2);
  assert.equal(h.requests.some(request => request.url.endsWith('/scan')), false);
  h.client.logout(); assert.equal(h.client.artifacts, null);
});
test('a failed search read cools down before retrying on later searches and a hidden page reads nothing', async () => {
  const h = harness(); await h.client.login('synthetic-token');
  h.answer(async () => response({}, 500));
  h.client.searchArtifacts(); await flush();
  assert.equal(h.client.artifacts, null); assert.notEqual(h.client.artifactsError, '');
  h.answer(async () => response(envelope({ status: 'missing', inventory: null })));
  // Rapid typing within the 5 s failure cooldown does not fire redundant requests.
  h.client.searchArtifacts(); h.advance(4999); h.client.searchArtifacts();
  assert.equal(h.requests.length, 1);
  // Once cooldown elapses, the next search retries and succeeds.
  h.advance(1);
  h.client.searchArtifacts(); await flush();
  assert.equal(h.requests.length, 2); assert.equal(h.client.artifacts.status, 'missing');
  h.client.searchArtifacts(); assert.equal(h.requests.length, 2, 'an answer without an inventory is an answer');
  h.client.logout();
  const hidden = harness(); await hidden.client.login('synthetic-token'); hidden.visible(false);
  hidden.client.searchArtifacts(); assert.equal(hidden.requests.length, 0);
  hidden.client.logout();
});
test('a cancelled read is reported as settled, so no listener keeps a pending state', async () => {
  const h = harness(); await h.client.login('synthetic-token');
  h.answer(() => new Promise(() => {}));
  h.client.searchArtifacts(); assert.equal(h.states.at(-1).pending, true);
  h.visible(false);
  assert.equal(h.states.at(-1).pending, false, 'hiding the page ends the read');
  assert.equal(h.requests[0].options.signal.aborted, true);
  h.visible(true); assert.equal(h.requests.length, 1, 'a search read is not repeated on return');
  h.client.searchArtifacts(); assert.equal(h.requests.length, 2); assert.equal(h.states.at(-1).pending, true);
  // Leaving the artifacts area ends its read the same way.
  h.client.showArtifacts(true); h.client.showArtifacts(false);
  assert.equal(h.states.at(-1).pending, false);
  const told = h.states.length; h.client.showArtifacts(false); assert.equal(h.states.length, told, 'nothing is said when nothing was waiting');
  h.client.logout();
});
test('signal hints are labeled unverified and age is computed at read time', () => {
  const now = new Date('2026-11-22T12:00:00Z');
  assert.equal(ageDays('2026-11-10T10:00:00Z', now), 12);
  assert.equal(ageDays('2026-11-22T14:00:00Z', now), 0);
  assert.equal(ageDays(null, now), null);
  assert.equal(formatAge('2026-11-10T10:00:00Z', now), '12d ago');
  assert.equal(formatAge('2026-11-22T11:00:00Z', now), '< 1d ago');
  assert.equal(formatAge(null, now), 'Unknown');
  assert.equal(formatSignalHint({ suggested_lifespan: 'ephemeral', category: 'screenshots' }), 'Ephemeral · screenshots (guess)');
  assert.equal(formatSignalHint({ suggested_lifespan: 'review', category: 'mixed' }), 'Needs review · mixed (guess)');
  assert.equal(formatSignalHint(null), null);
});
test('validateArtifacts validates v2 lifecycle_state, stale_reason, ttl, revisit, branch and v1 compatibility', () => {
  const valid = envelope();
  valid.inventory.schema = 'agent-artifacts.inventory/v2';
  valid.inventory.bundles[0] = bundle({
    lifecycle_state: 'active_task',
    decision: {
      choice: 'task',
      reason: 'PR verification',
      date: '2026-11-22T10:00:00Z',
      digest: 'digest',
      expires_at: '2026-11-29T10:00:00Z',
      branch: { repo: '/synthetic/repo', branch_name: 'feat/demo', head_oid: 'abc123' }
    }
  });
  assert.equal(validateArtifacts(valid).status, 'ok');

  const expiredDefer = bundle({
    lifecycle_state: 'needs_review',
    review_state: 'decided',
    decision: { choice: 'defer', reason: 'Revisit later', date: '2026-11-20T10:00:00Z', digest: 'digest', revisit_at: '2026-11-21T10:00:00Z' }
  });
  assert.equal(bundleState(expiredDefer), 'changed');
  assert.deepEqual(filterBundles([expiredDefer], '', 'review').map(b => b.id), ['one']);
  assert.deepEqual(filterBundles([expiredDefer], '', 'decided').map(b => b.id), []);

  const legacy = envelope();
  legacy.inventory.bundles[0] = bundle({
    lifecycle_state: 'purge_ready',
    decision: { choice: 'cleanup-candidate', reason: 'Legacy', date: '2026-10-01T00:00:00Z', digest: 'digest' }
  });
  assert.equal(validateArtifacts(legacy).status, 'ok');

  const stale = envelope();
  stale.inventory.bundles[0] = bundle({
    lifecycle_state: 'needs_review',
    stale_reason: 'members-added',
    decision: { choice: 'defer', reason: 'Later', date: '2026-11-22T10:00:00Z', digest: 'digest', revisit_at: '2026-11-25T10:00:00Z', stale: true, stale_reason: 'members-added' }
  });
  assert.equal(validateArtifacts(stale).status, 'ok');

  const badLifecycle = envelope();
  badLifecycle.inventory.bundles[0] = bundle({ lifecycle_state: 'bogus' });
  assert.throws(() => validateArtifacts(badLifecycle));

  const badStaleReason = envelope();
  badStaleReason.inventory.bundles[0] = bundle({ stale_reason: 'arbitrary-prose' });
  assert.throws(() => validateArtifacts(badStaleReason));

  const badChoice = envelope();
  badChoice.inventory.bundles[0] = bundle({ decision: { choice: 'delete', reason: 'no', date: '2026-11-22T10:00:00Z', digest: 'digest' } });
  assert.throws(() => validateArtifacts(badChoice));

  const badBranch = envelope();
  badBranch.inventory.bundles[0] = bundle({ decision: { choice: 'task', reason: 'x', date: '2026-11-22T10:00:00Z', digest: 'digest', branch: { repo: '', branch_name: 'main', head_oid: '' } } });
  assert.throws(() => validateArtifacts(badBranch));
});

test('offline report.html shows expired defer bundles under Needs review instead of hiding under Decided', () => {
  const html = readFileSync(new URL('../../artifactscan/report.html', import.meta.url), 'utf8');
  const scriptMatch = html.match(/<script>\s*([\s\S]*?)<\/script>/);
  assert.ok(scriptMatch, 'report.html script block missing');
  const makeEl = (tag = 'div', id = '') => {
    const el = {
      tagName: tag.toUpperCase(),
      id,
      textContent: '',
      className: '',
      value: '',
      hidden: false,
      disabled: false,
      type: '',
      dataset: {},
      children: [],
      attrs: {},
      listeners: {},
      append(...nodes) { this.children.push(...nodes); },
      replaceChildren(...nodes) { this.children = [...nodes]; },
      setAttribute(k, v) { this.attrs[k] = String(v); },
      addEventListener(ev, fn) { this.listeners[ev] = fn; },
      querySelector() { return null; },
      focus() {},
      scrollIntoView() {}
    };
    return el;
  };
  const inventoryData = {
    schema: 'agent-artifacts.inventory/v2',
    scan: { completed_at: '2026-11-22T10:00:00Z', duration_seconds: 1, complete: true, roots: [], warnings: [] },
    totals: { bundles: 2, bytes: 200, files: 2, protected_bundles: 0 },
    bundles: [
      {
        id: 'aa-expired-defer',
        path: '/synthetic/repo/_temp/expired-defer',
        project: '/synthetic/repo',
        kind: 'directory',
        files: 1,
        bytes: 100,
        newest_mtime: '2026-11-20T10:00:00Z',
        types: { png: 1 },
        git: { tracked: 0, ignored: 0, untracked: 1, not_repo: 0, unknown: 0 },
        protected: false,
        protection_reasons: [],
        complete: true,
        metadata_digest: 'dig-1',
        members: [],
        review_state: 'decided',
        lifecycle_state: 'needs_review',
        decision: { choice: 'defer', reason: 'Revisit soon', date: '2026-11-10T10:00:00Z', digest: 'dig-1', revisit_at: '2026-11-15T10:00:00Z' }
      },
      {
        id: 'aa-kept',
        path: '/synthetic/repo/_temp/kept',
        project: '/synthetic/repo',
        kind: 'directory',
        files: 1,
        bytes: 100,
        newest_mtime: '2026-11-20T10:00:00Z',
        types: { png: 1 },
        git: { tracked: 0, ignored: 0, untracked: 1, not_repo: 0, unknown: 0 },
        protected: false,
        protection_reasons: [],
        complete: true,
        metadata_digest: 'dig-2',
        members: [],
        review_state: 'decided',
        lifecycle_state: 'kept',
        decision: { choice: 'keep', reason: 'Keep it', date: '2026-11-10T10:00:00Z', digest: 'dig-2' }
      }
    ]
  };
  const elements = new Map();
  for (const id of ['workspace', 'fatal', 'totals', 'scan-warning', 'coverage-summary', 'coverage-content', 'footer', 'search', 'scope', 'sort', 'bundle-list', 'result-count', 'page-label', 'previous', 'next', 'detail', 'inventory-data']) {
    elements.set(id, makeEl('div', id));
  }
  elements.get('scope').value = 'review';
  elements.get('sort').value = 'bytes';
  elements.get('inventory-data').textContent = JSON.stringify(inventoryData);
  const ctx = {
    document: {
      getElementById: id => elements.get(id),
      createElement: tag => makeEl(tag)
    },
    matchMedia: () => ({ matches: false }),
    navigator: {},
    setTimeout,
    clearTimeout,
    Date,
    JSON,
    Number,
    String,
    Array,
    Object,
    Boolean,
    Error,
    Math
  };
  vm.runInNewContext(scriptMatch[1], ctx);
  // Default scope = 'review' (Needs review) must show the expired defer bundle, not hide it.
  const reviewIDs = elements.get('bundle-list').children.map(li => li.children[0]?.dataset?.bundleId).filter(Boolean);
  assert.deepEqual(reviewIDs, ['aa-expired-defer']);
  // Switch scope to 'decided': only aa-kept should appear, NOT aa-expired-defer.
  elements.get('scope').value = 'decided';
  elements.get('scope').listeners.change();
  const decidedIDs = elements.get('bundle-list').children.map(li => li.children[0]?.dataset?.bundleId).filter(Boolean);
  assert.deepEqual(decidedIDs, ['aa-kept']);
});
