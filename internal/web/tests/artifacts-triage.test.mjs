import test from 'node:test';
import assert from 'node:assert/strict';
import { DashboardClient } from '../static/client.js';
import { snapshot } from './fixtures.mjs';
import {
  buildDecisionItem, buildDecisionPayload, buildBatchDecisionPayload, bulkChoiceAvailability,
  formatBatchTriagePrompt, createBulkSelection, resolveTriageKeyAction
} from '../static/artifacts-triage.js';
import {
  artifactStatus, formatPurgeActionLabel, formatPurgeReceiptSummary, purgeErrorMessage, purgeRefusalLabel,
  classifyPurgeReceiptOutcomes
} from '../static/artifacts-model.js';
import { mountArtifacts } from '../static/artifacts-view.js';
import {
  createPreviewSession, isRasterImageMember, isTextPreviewMember, isSensitiveMemberPath, renderMemberList
} from '../static/artifacts-preview-view.js';

const flush = () => new Promise(resolve => setImmediate(resolve));

const bundle = (extra = {}) => ({
  id: 'aa-0001',
  path: '/synthetic/dev/demo/_temp/shots',
  project: '/synthetic/dev/demo',
  kind: 'directory',
  files: 3,
  bytes: 3072,
  newest_mtime: '2026-11-20T10:00:00Z',
  types: { png: 3 },
  git: { tracked: 0, ignored: 0, untracked: 3, not_repo: 0, unknown: 0 },
  protected: false,
  protection_reasons: [],
  complete: true,
  metadata_digest: 'digest-1',
  members: [],
  review_state: 'new',
  lifecycle_state: 'needs_review',
  ...extra
});

const envelope = (extra = {}) => ({
  schema: 'aid.artifacts/v1',
  status: 'ok',
  reason: null,
  canScan: true,
  scan: { state: 'idle', startedAt: null, finishedAt: null, error: null },
  inventory: {
    schema: 'agent-artifacts.inventory/v2',
    bundles: [bundle()],
    scan: { roots: [], complete: true, completed_at: '2026-11-22T10:00:00Z' },
    totals: { bundles: 1, files: 3, bytes: 3072, protected_bundles: 0 }
  },
  ...extra
});

const jsonResponse = (data, status = 200) => ({
  status,
  ok: status >= 200 && status < 300,
  headers: new Headers({ 'Content-Type': 'application/json' }),
  json: async () => data,
  text: async () => JSON.stringify(data)
});

function createClientHarness() {
  const timers = new Map();
  const requests = [];
  const states = [];
  let timerId = 0, visible = true, mono = 0, loginResults = [];
  let handler = async () => jsonResponse(envelope());
  const client = new DashboardClient({
    fetch: async (url, options) => {
      if (url.startsWith('/api/v1/artifacts')) {
        requests.push({ url, options });
        return handler(url, options);
      }
      return jsonResponse(snapshot());
    },
    wall: () => Date.now(),
    monotonic: () => mono,
    visible: () => visible,
    setTimer: (fn, ms) => { timers.set(++timerId, { fn, ms }); return timerId; },
    clearTimer: id => timers.delete(id),
    change: () => {},
    clear: () => {},
    loginComplete: ok => loginResults.push(ok)
  });
  client.watchArtifacts(s => states.push(s));
  return {
    client, timers, requests, states, loginResults,
    answer(fn) { handler = fn; },
    visible(v) { visible = v; client.visibilityChanged(); }
  };
}

test('decision payload builders enforce server parity and reject mixed ineligible batches without silent omission', () => {
  const ok = bundle({ id: 'b-ok', metadata_digest: 'dig-ok' });
  const prot = bundle({ id: 'b-prot', protected: true, metadata_digest: 'dig-prot' });
  const partial = bundle({ id: 'b-part', complete: false, metadata_digest: 'dig-part' });
  const tracked = bundle({ id: 'b-trk', git: { tracked: 1, ignored: 0, untracked: 0, not_repo: 0, unknown: 0 }, metadata_digest: 'dig-trk' });

  const singleTask = buildDecisionItem(ok, { choice: 'task', ttlDays: 14, reason: '  PR check  ' });
  assert.deepEqual(singleTask, {
    item: { id: 'b-ok', digest: 'dig-ok', choice: 'task', ttlDays: 14, reason: 'PR check' },
    error: null
  });

  // Protected, tracked and incomplete bundles allow keep and defer (matching server decisionChoiceAllowed).
  assert.equal(buildDecisionItem(prot, { choice: 'keep' }).item?.choice, 'keep');
  assert.equal(buildDecisionItem(prot, { choice: 'defer', revisitDays: 7 }).item?.choice, 'defer');
  assert.equal(buildDecisionItem(prot, { choice: 'ephemeral' }).item, null);
  assert.equal(buildDecisionItem(tracked, { choice: 'task', ttlDays: 7 }).item, null);
  assert.equal(buildDecisionItem(partial, { choice: 'preserve' }).item, null);

  const badTTL = buildDecisionItem(ok, { choice: 'task', ttlDays: 999 });
  assert.equal(badTTL.item, null);
  assert.match(badTTL.error, /1 to 365/);

  // Mixed batch with ineligible bundles MUST reject rather than silently dropping ineligible items.
  const mixedEphemeral = buildBatchDecisionPayload([ok, prot, partial, ok], { choice: 'ephemeral' });
  assert.equal(mixedEphemeral.payload, null);
  assert.equal(mixedEphemeral.ineligible.length, 2);
  assert.match(mixedEphemeral.error, /2 selected bundles are not available/);

  // Bulk availability disables ephemeral/task for mixed selection while keeping keep/defer enabled.
  const availMixed = bulkChoiceAvailability([ok, prot]);
  assert.deepEqual(availMixed.allowed, { ephemeral: false, task: false, keep: true, preserve: false, defer: true });
  assert.equal(availMixed.blockedCount, 1);
  assert.match(availMixed.explanation, /Keep and Defer remain available/);

  // Clean batch succeeds atomically.
  const cleanBatch = buildDecisionPayload([ok], { choice: 'ephemeral' });
  assert.equal(cleanBatch.error, null);
  assert.equal(cleanBatch.payload.schema, 'aid.artifacts-decide/v1');
  assert.deepEqual(cleanBatch.payload.decisions, [{ id: 'b-ok', digest: 'dig-ok', choice: 'ephemeral' }]);

  // Keep is allowed across all bundles including protected and incomplete ones.
  const keepBatch = buildDecisionPayload([ok, prot, partial, tracked], { choice: 'keep' });
  assert.equal(keepBatch.error, null);
  assert.deepEqual(keepBatch.payload.decisions.map(d => d.id), ['b-ok', 'b-prot', 'b-part', 'b-trk']);

  const prompt = formatBatchTriagePrompt([ok], { scopeLabel: 'Needs review', projectLabel: 'demo' });
  assert.match(prompt, /aa-0001|b-ok/);
  assert.match(prompt, /demo/);
});

test('bulk selection supports shift-click ranges, pruning and summary formatting', () => {
  const bulk = createBulkSelection();
  const ordered = ['b1', 'b2', 'b3', 'b4'];
  bulk.toggle('b1', { orderedIds: ordered });
  bulk.toggle('b3', { shiftKey: true, orderedIds: ordered });
  assert.deepEqual([...bulk.ids].sort(), ['b1', 'b2', 'b3']);

  const summary = bulk.summary([
    bundle({ id: 'b1', bytes: 1024 }),
    bundle({ id: 'b2', bytes: 2048 }),
    bundle({ id: 'b3', bytes: 1024 }),
    bundle({ id: 'b4', bytes: 9999 })
  ]);
  assert.equal(summary.count, 3);
  assert.equal(summary.bytes, 4096);
  assert.equal(summary.label, '3 selected (4 KiB)');

  bulk.prune(['b2', 'b4']);
  assert.deepEqual([...bulk.ids], ['b2']);
  bulk.clear();
  assert.equal(bulk.size, 0);
});

test('keyboard triage routing activates only inside list and ignores ALL inputs including checkboxes, selects and modifiers', () => {
  const rowBtn = { tagName: 'BUTTON', type: 'button', isContentEditable: false };
  const textInput = { tagName: 'INPUT', type: 'search', isContentEditable: false };
  const checkbox = { tagName: 'INPUT', type: 'checkbox', isContentEditable: false };
  const selectEl = { tagName: 'SELECT', type: '', isContentEditable: false };
  const outside = { tagName: 'BUTTON', type: 'button', isContentEditable: false };
  const listContainer = { contains: target => target === rowBtn || target === checkbox || target === selectEl };

  assert.equal(resolveTriageKeyAction({ key: 'j', target: rowBtn }, listContainer), 'move-next');
  assert.equal(resolveTriageKeyAction({ key: 'k', target: rowBtn }, listContainer), 'move-prev');
  assert.equal(resolveTriageKeyAction({ key: 'e', target: rowBtn }, listContainer), 'decide-ephemeral');
  assert.equal(resolveTriageKeyAction({ key: 't', target: rowBtn }, listContainer), 'decide-task-7d');
  assert.equal(resolveTriageKeyAction({ key: 'p', target: rowBtn }, listContainer), 'toggle-preview');
  assert.equal(resolveTriageKeyAction({ key: 'x', target: rowBtn }, listContainer), 'toggle-select');
  // Checkboxes and all other form inputs MUST be excluded so e/t never fire decisions on a focused checkbox.
  assert.equal(resolveTriageKeyAction({ key: 'e', target: checkbox }, listContainer), null);
  assert.equal(resolveTriageKeyAction({ key: 't', target: checkbox }, listContainer), null);
  assert.equal(resolveTriageKeyAction({ key: 'x', target: checkbox }, listContainer), null);
  assert.equal(resolveTriageKeyAction({ key: 'e', target: textInput }, listContainer), null);
  assert.equal(resolveTriageKeyAction({ key: 'e', target: selectEl }, listContainer), null);
  assert.equal(resolveTriageKeyAction({ key: 'e', target: outside }, listContainer), null);
  assert.equal(resolveTriageKeyAction({ key: 'e', metaKey: true, target: rowBtn }, listContainer), null);
});

test('DashboardClient.decideArtifacts and scanArtifacts handle success, conflicts, 503 and 401', async () => {
  const h = createClientHarness();
  await h.client.login('synthetic-token');
  h.client.showArtifacts(true);
  await flush();

  // Scoped project scan sends {"project": ...}
  h.answer(async () => jsonResponse(envelope({ scan: { state: 'running' } }), 202));
  await h.client.scanArtifacts('/synthetic/dev/demo');
  assert.equal(h.requests.at(-1).url, '/api/v1/artifacts/scan');
  assert.equal(h.requests.at(-1).options.body, JSON.stringify({ project: '/synthetic/dev/demo' }));

  // Reset scan to idle
  h.answer(async () => jsonResponse(envelope()));
  await h.client.refreshArtifacts();

  // Decide 200 OK updates client.artifacts
  const updatedEnv = envelope();
  updatedEnv.inventory.bundles[0].lifecycle_state = 'purge_ready';
  updatedEnv.inventory.bundles[0].decision = { choice: 'ephemeral', reason: 'Temp', date: '2026-11-22T12:00:00Z', digest: 'digest-1' };
  h.answer(async () => jsonResponse(updatedEnv, 200));
  const saved = await h.client.decideArtifacts([{ id: 'aa-0001', digest: 'digest-1', choice: 'ephemeral' }]);
  assert.equal(saved.outcome, 'saved');
  assert.equal(h.client.artifacts.inventory.bundles[0].lifecycle_state, 'purge_ready');
  assert.deepEqual(JSON.parse(h.requests.at(-1).options.body), {
    schema: 'aid.artifacts-decide/v1',
    decisions: [{ id: 'aa-0001', digest: 'digest-1', choice: 'ephemeral' }]
  });

  // 409 digest-mismatch
  h.answer(async () => jsonResponse({ error: 'digest-mismatch' }, 409));
  const mismatch = await h.client.decideArtifacts([{ id: 'aa-0001', digest: 'old', choice: 'keep' }]);
  assert.deepEqual([mismatch.outcome, mismatch.status, mismatch.errorCode], ['conflict', 409, 'digest-mismatch']);

  // 422 decision-not-allowed
  h.answer(async () => jsonResponse({ error: 'decision-not-allowed' }, 422));
  const refused = await h.client.decideArtifacts([{ id: 'aa-0001', digest: 'digest-1', choice: 'ephemeral' }]);
  assert.deepEqual([refused.outcome, refused.status, refused.errorCode], ['refused', 422, 'decision-not-allowed']);

  // 503 decisions-unavailable (fixture mode)
  h.answer(async () => jsonResponse({ error: 'decisions-unavailable' }, 503));
  const unavail = await h.client.decideArtifacts([{ id: 'aa-0001', digest: 'digest-1', choice: 'keep' }]);
  assert.deepEqual([unavail.outcome, unavail.status, unavail.errorCode], ['unavailable', 503, 'decisions-unavailable']);

  // 503 decisions-partially-published immediately withdraws inventory and stops polling.
  h.answer(async () => jsonResponse({ error: 'decisions-partially-published' }, 503));
  const partial = await h.client.decideArtifacts([{ id: 'aa-0001', digest: 'digest-1', choice: 'keep' }]);
  assert.deepEqual([partial.outcome, partial.status, partial.errorCode], ['unavailable', 503, 'decisions-partially-published']);
  assert.equal(h.client.artifacts.status, 'unavailable');
  assert.equal(h.client.artifacts.reason, 'decisions-partially-published');
  assert.equal(h.client.artifacts.inventory, null);
  assert.equal(h.states.at(-1).view.inventory, null);
  assert.equal([...h.timers.values()].some(t => t.ms === 1500), false);

  // 401 ends session via #refused()
  h.answer(async () => jsonResponse({ error: 'unauthorized' }, 401));
  const unauth = await h.client.decideArtifacts([{ id: 'aa-0001', digest: 'digest-1', choice: 'keep' }]);
  assert.equal(unauth.outcome, 'cancelled');
  assert.equal(h.client.active, false);
  assert.equal(h.loginResults.at(-1), false);
});

test('delayed GET racing with decideArtifacts never overwrites confirmed decision and fetchArtifactPreview refuses when Artifacts is hidden', async () => {
  const h = createClientHarness();
  await h.client.login('synthetic-token');

  // fetchArtifactPreview refuses immediately without issuing fetch when !artifactsVisible.
  const countBefore = h.requests.length;
  const hiddenRes = await h.client.fetchArtifactPreview('aa-0001', 0, 'thumb');
  assert.equal(hiddenRes.ok, false);
  assert.equal(hiddenRes.errorCode, 'cancelled');
  assert.equal(h.requests.length, countBefore, 'zero network fetches when Artifacts is hidden');

  // Open Artifacts and hold the initial GET so it races with decideArtifacts (even if mock ignores abort).
  let resolveStaleGet;
  const staleEnv = envelope();
  const decidedEnv = envelope();
  decidedEnv.inventory.bundles[0].lifecycle_state = 'purge_ready';
  decidedEnv.inventory.bundles[0].review_state = 'decided';
  decidedEnv.inventory.bundles[0].decision = { choice: 'ephemeral', reason: 'Confirmed', date: '2026-11-22T12:00:00Z', digest: 'digest-1' };

  h.answer(async (url, opts) => {
    if (url === '/api/v1/artifacts' && opts.method === 'GET') {
      return new Promise(resolve => { resolveStaleGet = resolve; });
    }
    if (url === '/api/v1/artifacts/decide') {
      return jsonResponse(decidedEnv, 200);
    }
    return jsonResponse(staleEnv, 200);
  });

  h.client.showArtifacts(true);
  await flush();
  // Confirm decision while the earlier GET is still pending.
  const decided = await h.client.decideArtifacts([{ id: 'aa-0001', digest: 'digest-1', choice: 'ephemeral' }]);
  assert.equal(decided.outcome, 'saved');
  assert.equal(h.client.artifacts.inventory.bundles[0].lifecycle_state, 'purge_ready');

  // Now the delayed pre-decision GET resolves with stale data: it MUST NOT overwrite the confirmed decision.
  resolveStaleGet(jsonResponse(staleEnv, 200));
  await flush();
  assert.equal(h.client.artifacts.inventory.bundles[0].lifecycle_state, 'purge_ready');
  assert.equal(h.client.artifacts.inventory.bundles[0].decision.choice, 'ephemeral');

  // Leaving Artifacts immediately blocks further preview fetches.
  h.client.showArtifacts(false);
  const reqCountAfterLeave = h.requests.length;
  const afterLeave = await h.client.fetchArtifactPreview('aa-0001', 0, 'thumb');
  assert.equal(afterLeave.ok, false);
  assert.equal(afterLeave.errorCode, 'cancelled');
  assert.equal(h.requests.length, reqCountAfterLeave);

  h.client.logout();
});

test('unchanged inventory recomputes 24-hour scan staleness cue when clock crosses 24h', () => {
  // Minimal DOM environment to mount artifacts-view.js directly in Node and test staleness recomputation.
  function makeNode(tag) {
    const attrs = new Map();
    const classes = new Set();
    const children = [];
    const node = {
      tagName: tag.toUpperCase(),
      namespaceURI: '',
      children,
      dataset: {},
      hidden: false,
      disabled: false,
      tabIndex: 0,
      value: '',
      checked: false,
      open: false,
      textContent: '',
      get className() { return [...classes].join(' '); },
      set className(v) { classes.clear(); for (const c of String(v || '').split(/\s+/).filter(Boolean)) classes.add(c); },
      classList: {
        add(...cs) { for (const c of cs) classes.add(c); },
        remove(...cs) { for (const c of cs) classes.delete(c); },
        toggle(c, force) { const on = force === undefined ? !classes.has(c) : Boolean(force); if (on) classes.add(c); else classes.delete(c); },
        contains(c) { return classes.has(c); }
      },
      setAttribute(k, v) { attrs.set(k, String(v)); if (k === 'class') this.className = v; },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      removeAttribute(k) { attrs.delete(k); },
      addEventListener() {},
      removeEventListener() {},
      append(...nodes) { children.push(...nodes); },
      replaceChildren(...nodes) { children.length = 0; children.push(...nodes); },
      remove() {},
      contains() { return false; },
      querySelector() { return null; },
      querySelectorAll() { return []; },
      focus() {},
      scrollIntoView() {},
      close() { this.open = false; },
      showModal() { this.open = true; }
    };
    return node;
  }
  const origDoc = globalThis.document;
  const origWin = globalThis.window;
  globalThis.document = {
    hidden: false,
    activeElement: null,
    createElement: tag => makeNode(tag),
    createElementNS: (_ns, tag) => makeNode(tag)
  };
  globalThis.window = { matchMedia: () => ({ matches: false }) };

  try {
    let clock = new Date('2026-11-22T20:00:00Z'); // 10h after scan (not stale)
    let listener = null;
    const fakeClient = {
      watchArtifacts(fn) { listener = fn; },
      refreshArtifacts() {},
      scanArtifacts() {},
      decideArtifacts: async () => ({ outcome: 'cancelled' }),
      fetchArtifactPreview: async () => ({ ok: false, errorCode: 'cancelled' })
    };
    const root = makeNode('section');
    const desk = mountArtifacts(root, fakeClient, { now: () => clock });
    const env = envelope(); // scan.completed_at = 2026-11-22T10:00:00Z

    listener({ view: env, error: '', pending: false });
    const toolbar = root.children.find(c => c.classList?.contains('artifact-toolbar'));
    const scanWrap = toolbar.children.find(c => c.classList?.contains('artifact-scan-wrap'));
    const scanBtn = scanWrap.children[0];
    const staleBadge = scanWrap.children[1];
    assert.equal(staleBadge.hidden, true);
    assert.equal(scanBtn.classList.contains('is-stale'), false);

    // Advance clock past 24 hours and deliver the EXACT SAME unchanged inventory.
    clock = new Date('2026-11-24T12:00:00Z'); // 50h after scan (stale!)
    listener({ view: env, error: '', pending: false });
    assert.equal(staleBadge.hidden, false);
    assert.match(staleBadge.textContent, /Scanned 2 days ago/);
    assert.equal(scanBtn.classList.contains('is-stale'), true);

    // Also verify enter() recomputes staleness on unchanged inventory.
    clock = new Date('2026-12-10T12:00:00Z');
    desk.enter();
    assert.match(staleBadge.textContent, /Scanned 2 weeks ago/);
  } finally {
    globalThis.document = origDoc;
    globalThis.window = origWin;
  }
});

test('preview session enforces member type rules and revokes every blob URL on switch, lightbox close and logout', async () => {
  assert.equal(isRasterImageMember({ relative_path: 'shot.png', type: 'png' }), true);
  assert.equal(isRasterImageMember({ relative_path: 'shot.webp', type: 'webp' }), false);
  assert.equal(isRasterImageMember({ relative_path: '.env.png', type: 'png' }), false);
  assert.equal(isTextPreviewMember({ relative_path: 'query.sql', type: 'sql' }), true);
  assert.equal(isTextPreviewMember({ relative_path: 'secrets.json', type: 'json' }), false);
  assert.equal(isSensitiveMemberPath({ relative_path: 'auth.json' }), true);

  const minted = [];
  const revoked = [];
  let seq = 0;
  let pendingResolve = null;

  const h = createClientHarness();
  await h.client.login('synthetic-token');
  h.client.showArtifacts(true);
  await flush();

  const pngBytes = new Uint8Array([137, 80, 78, 71, 13, 10, 26, 10]);
  h.answer(async url => {
    if (url.includes('mode=text')) {
      return jsonResponse({
        schema: 'aid.artifact-preview-text/v1',
        lines: ['SELECT 1;'],
        truncated: false,
        totalBytes: 10,
        lineCount: 1
      }, 200);
    }
    if (url.includes('/99?mode=thumb')) {
      return new Promise(resolve => { pendingResolve = resolve; });
    }
    return {
      status: 200,
      ok: true,
      headers: new Headers({ 'Content-Type': 'image/png', 'Content-Length': String(pngBytes.byteLength) }),
      arrayBuffer: async () => pngBytes.buffer
    };
  });

  const session = createPreviewSession({
    client: h.client,
    createURL: () => { const u = `blob:synthetic/${++seq}`; minted.push(u); return u; },
    revokeURL: u => { revoked.push(u); }
  });

  // Load 2 thumbnails and 1 full lightbox image
  const t1 = await session.loadThumb('aa-0001', 0);
  const t2 = await session.loadThumb('aa-0001', 1);
  const img1 = await session.loadImage('aa-0001', 0);
  assert.equal(t1.ok, true);
  assert.equal(t2.ok, true);
  assert.equal(img1.ok, true);
  assert.equal(session.activeCount, 3);
  assert.equal(h.requests.at(-1).options.headers.Authorization, 'Bearer synthetic-token');
  assert.equal(h.requests.at(-1).options.cache, 'no-store');
  assert.equal(h.requests.at(-1).options.redirect, 'error');

  // Closing lightbox revokes only the full image URL immediately
  session.closeLightbox();
  assert.equal(session.activeCount, 2);
  assert.deepEqual(revoked, [img1.url]);

  // Text snippet preview works without creating a blob URL
  const txt = await session.loadText('aa-0001', 2);
  assert.equal(txt.ok, true);
  assert.deepEqual(txt.text.lines, ['SELECT 1;']);
  assert.equal(session.activeCount, 2);

  // Start an in-flight thumb fetch, then revokeAll (bundle switch / area leave / logout)
  const lateFetch = session.loadThumb('aa-0001', 99);
  session.revokeAll();
  assert.equal(session.activeCount, 0);
  assert.deepEqual(new Set(revoked), new Set(minted));

  // Late response after revokeAll must NOT mint a new blob URL
  pendingResolve({
    status: 200,
    ok: true,
    headers: new Headers({ 'Content-Type': 'image/png', 'Content-Length': String(pngBytes.byteLength) }),
    arrayBuffer: async () => pngBytes.buffer
  });
  const lateResult = await lateFetch;
  assert.equal(lateResult.ok, false);
  assert.equal(session.activeCount, 0);
  assert.equal(minted.length, 3);

  // Logout aborts active preview requests in DashboardClient
  h.client.logout();
  const afterLogout = await h.client.fetchArtifactPreview('aa-0001', 0, 'thumb');
  assert.equal(afterLogout.ok, false);
  assert.equal(afterLogout.errorCode, 'cancelled');
});

test('decideArtifacts never aborts an in-flight scan POST and external 409 scan-running triggers refresh', async () => {
  const h = createClientHarness();
  await h.client.login('synthetic-token');
  h.client.showArtifacts(true);
  await flush();
  assert.equal(h.client.artifacts.scan.state, 'idle');

  // 1. Start a scan POST whose response is delayed.
  let resolveScan;
  let scanAborted = false;
  h.answer((url, options) => {
    if (url === '/api/v1/artifacts/scan') {
      options.signal.addEventListener('abort', () => { scanAborted = true; });
      return new Promise(resolve => { resolveScan = resolve; });
    }
    return jsonResponse(envelope({ scan: { state: 'running', startedAt: '2026-11-22T12:00:00Z', finishedAt: null, error: null } }), 200);
  });
  const scanPromise = h.client.scanArtifacts();
  await flush();

  // Calling decideArtifacts while scan POST is in flight MUST return 409 scan-running
  // WITHOUT aborting the scan POST!
  const decideDuringScan = await h.client.decideArtifacts([{ id: 'aa-0001', digest: 'dig-1', choice: 'ephemeral' }]);
  assert.equal(decideDuringScan.outcome, 'conflict');
  assert.equal(decideDuringScan.errorCode, 'scan-running');
  assert.equal(scanAborted, false, 'decideArtifacts must not abort an in-flight scan POST');

  const fireArtifactsPoll = async harness => {
    const entry = [...harness.timers.entries()].find(([, t]) => t.ms === 1500);
    assert.ok(entry, 'expected 1500ms artifacts scan poll timer');
    const [id, timer] = entry;
    harness.timers.delete(id);
    const before = harness.requests.length;
    harness.answer(() => jsonResponse(harness.client.artifacts.scan));
    timer.fn();
    await flush();
    assert.deepEqual(harness.requests.slice(before).map(r => [r.options.method, r.url]), [['GET', '/api/v1/artifacts/scan-status']]);
    assert.equal(harness.client.artifactsError, '');
  };

  // When the scan POST finishes with running state, client records running and schedules polling.
  resolveScan(jsonResponse(envelope({ scan: { state: 'running', startedAt: '2026-11-22T12:00:00Z', finishedAt: null, error: null } }), 202));
  await scanPromise;
  await flush();
  assert.equal(h.client.artifacts.scan.state, 'running');
  await fireArtifactsPoll(h);

  // 2. External scan-running 409 (when client thought scan was idle) triggers background refresh & polling.
  const h2 = createClientHarness();
  await h2.client.login('synthetic-token');
  h2.client.showArtifacts(true);
  await flush();
  let getCount = 0;
  h2.answer(url => {
    if (url === '/api/v1/artifacts/decide') {
      return jsonResponse({ error: 'scan-running' }, 409);
    }
    if (url === '/api/v1/artifacts') {
      getCount++;
      return jsonResponse(envelope({ scan: { state: 'running', startedAt: '2026-11-22T12:00:00Z', finishedAt: null, error: null } }), 200);
    }
    return jsonResponse({}, 404);
  });
  const extConflict = await h2.client.decideArtifacts([{ id: 'aa-0001', digest: 'dig-1', choice: 'ephemeral' }]);
  assert.equal(extConflict.outcome, 'conflict');
  assert.equal(extConflict.errorCode, 'scan-running');
  await flush();
  assert.equal(getCount, 1, 'external 409 scan-running triggered background refresh');
  assert.equal(h2.client.artifacts.scan.state, 'running');
  await fireArtifactsPoll(h2);

  // 3. External 409 scan-running while a pre-conflict GET (returning stale 'idle') is already pending
  //    MUST cancel that stale GET and start a fresh post-conflict GET so polling starts.
  const h3 = createClientHarness();
  await h3.client.login('synthetic-token');
  h3.client.showArtifacts(true);
  await flush();
  let resolveDecide3;
  let resolveStaleGet3;
  let staleGetAborted = false;
  let freshGetCount = 0;
  h3.answer((url, options) => {
    if (url === '/api/v1/artifacts/decide') {
      return new Promise(resolve => { resolveDecide3 = resolve; });
    }
    if (url === '/api/v1/artifacts') {
      if (!resolveStaleGet3) {
        options.signal.addEventListener('abort', () => { staleGetAborted = true; });
        return new Promise(resolve => { resolveStaleGet3 = resolve; });
      }
      freshGetCount++;
      return jsonResponse(envelope({ scan: { state: 'running', startedAt: '2026-11-22T12:00:00Z', finishedAt: null, error: null } }), 200);
    }
    return jsonResponse({}, 404);
  });
  const pendingDecide3 = h3.client.decideArtifacts([{ id: 'aa-0001', digest: 'dig-1', choice: 'ephemeral' }]);
  await flush();
  // Start a GET while decide is in flight (captures stale 'idle' before scan starts)
  const staleGetPromise = h3.client.refreshArtifacts();
  await flush();
  resolveDecide3(jsonResponse({ error: 'scan-running' }, 409));
  const res3 = await pendingDecide3;
  assert.equal(res3.outcome, 'conflict');
  assert.equal(res3.errorCode, 'scan-running');
  assert.equal(staleGetAborted, true, '409 scan-running cancelled stale pre-conflict GET');
  // Even if the stale GET tries to settle with idle, the fresh GET wins and starts polling
  resolveStaleGet3(jsonResponse(envelope({ scan: { state: 'idle', startedAt: null, finishedAt: null, error: null } }), 200));
  await staleGetPromise;
  await flush();
  assert.equal(freshGetCount, 1, '409 scan-running triggered a fresh post-conflict GET');
  assert.equal(h3.client.artifacts.scan.state, 'running');
  await fireArtifactsPoll(h3);
});

test('member snippet finishes updating after member filter redraw and cleanup removes snippet DOM', async () => {
  const origDoc = globalThis.document;
  const makeNode = tag => {
    const listeners = new Map();
    const attrs = new Map();
    const classes = new Set();
    const node = {
      tagName: tag.toUpperCase(),
      children: [],
      parentNode: null,
      textContent: '',
      value: '',
      hidden: false,
      type: '',
      placeholder: '',
      dataset: {},
      get isConnected() {
        let cur = this;
        while (cur.parentNode) cur = cur.parentNode;
        return cur === root;
      },
      classList: {
        add: (...names) => names.forEach(n => classes.add(n)),
        remove: (...names) => names.forEach(n => classes.delete(n)),
        contains: n => classes.has(n),
        toggle: (n, force) => { if (force === undefined ? !classes.has(n) : force) classes.add(n); else classes.delete(n); }
      },
      set className(v) { classes.clear(); String(v || '').split(/\s+/).filter(Boolean).forEach(n => classes.add(n)); },
      get className() { return [...classes].join(' '); },
      setAttribute: (k, v) => attrs.set(k, String(v)),
      getAttribute: k => attrs.get(k) ?? null,
      addEventListener: (ev, fn) => { if (!listeners.has(ev)) listeners.set(ev, []); listeners.get(ev).push(fn); },
      dispatch: ev => { for (const fn of listeners.get(ev) || []) fn({ target: node }); },
      click() { this.dispatch('click'); },
      append(...items) {
        for (const it of items) {
          if (it && typeof it === 'object') { it.parentNode = this; this.children.push(it); }
        }
      },
      replaceChildren(...items) {
        for (const ch of this.children) ch.parentNode = null;
        this.children = [];
        this.append(...items);
      },
      remove() {
        if (!this.parentNode) return;
        const idx = this.parentNode.children.indexOf(this);
        if (idx >= 0) this.parentNode.children.splice(idx, 1);
        this.parentNode = null;
      },
      querySelector(sel) {
        const cls = sel.replace(/^:scope\s*>\s*/, '').replace(/^\./, '');
        if (sel.startsWith(':scope >')) {
          return this.children.find(c => c.classList?.contains(cls)) || null;
        }
        const stack = [...this.children];
        while (stack.length) {
          const cur = stack.shift();
          if (cur.classList?.contains(cls)) return cur;
          if (cur.children) stack.push(...cur.children);
        }
        return null;
      }
    };
    return node;
  };
  const root = makeNode('div');
  globalThis.document = { createElement: tag => makeNode(tag) };

  try {
    let resolveText;
    const session = {
      loadText: () => new Promise(resolve => { resolveText = resolve; })
    };
    const members = Array.from({ length: 12 }, (_, i) => ({
      relative_path: i === 0 ? 'query-alpha.sql' : `other-${i}.sql`,
      type: 'sql',
      size: 128
    }));
    const bundle = { id: 'aa-sql', protected: false, members, members_total: members.length, types: { sql: members.length } };
    const memberView = renderMemberList(root, bundle, { session });

    // Click preview on query-alpha.sql (starts loading)
    const firstToggle = root.querySelector('.artifact-snippet-toggle');
    firstToggle.click();
    const loadingBox = root.querySelector('.artifact-snippet-box');
    assert.equal(loadingBox.children[0].textContent, 'Loading preview…');

    // Filter member list while snippet fetch is STILL in flight (replaces DOM row!)
    const filterInput = root.querySelector('.artifact-member-filter');
    filterInput.value = 'alpha';
    filterInput.dispatch('input');
    assert.equal(root.querySelector('.artifact-snippet-box').children[0].textContent, 'Loading preview…');

    // Now resolve snippet fetch -> replacement row MUST update with the loaded code (not stay stuck on Loading preview…)
    resolveText({
      ok: true,
      text: { schema: 'aid.artifact-preview-text/v1', lines: ['SELECT 42;'], truncated: false, totalBytes: 10, lineCount: 1 }
    });
    await flush();
    const updatedBox = root.querySelector('.artifact-snippet-box');
    assert.ok(updatedBox, 'replacement snippet box present');
    const codeText = updatedBox.querySelector('.artifact-snippet')?.children?.[0]?.textContent;
    assert.equal(codeText, 'SELECT 42;', 'replacement row received completed snippet instead of staying stuck loading');

    // Calling cleanup() (triggered by disposePreviews on area leave / tab hide) removes the snippet DOM completely.
    memberView.cleanup();
    assert.equal(root.querySelector('.artifact-snippet-box'), null, 'cleanup removed mounted snippet DOM');
    assert.equal(root.children.length, 0, 'cleanup removed mounted member section');
  } finally {
    globalThis.document = origDoc;
  }
});

test('DashboardClient.purgeArtifacts enforces confirm, scan-running hygiene, 503 partial publication, 401 logout, and honest Trash wording', async () => {
  assert.equal(formatPurgeActionLabel(2, 2 * 1024 * 1024), 'Move 2 items to Trash (2 MiB)');
  assert.equal(formatPurgeReceiptSummary(1, 1024 * 1024), 'Moved 1 item (1 MiB) to Trash');
  assert.doesNotMatch(formatPurgeReceiptSummary(3, 5 * 1024 * 1024), /\bfreed\b|\breclaimed\b/i);
  assert.match(purgeRefusalLabel('recently-modified'), /5 minutes/);
  assert.match(purgeRefusalLabel('bundle-too-large'), /more files than AID can check.*Finder/);
  assert.match(purgeRefusalLabel('target-in-use'), /running process is using it/);
  assert.match(purgeRefusalLabel('process-check-unavailable'), /could not check whether a process is using it/);
  assert.match(purgeErrorMessage({ errorCode: 'scan-running' }), /scan is currently running/i);

  const h = createClientHarness();
  await h.client.login('synthetic-token');
  h.client.showArtifacts(true);
  await flush();

  // Reject unconfirmed purge and cold cooldown override without hitting network.
  const reqsBefore = h.requests.length;
  const unconfirmed = await h.client.purgeArtifacts({ targets: [{ id: 'aa-0001', digest: 'digest-1' }], confirm: false });
  assert.equal(unconfirmed.outcome, 'invalid');
  const coldOverride = await h.client.purgeArtifacts({ targets: [{ id: 'aa-0001', digest: 'digest-1' }], confirm: true, overrideCooldown: true });
  assert.deepEqual([coldOverride.outcome, coldOverride.errorCode], ['invalid', 'cooldown-override-requires-prior-refusal']);
  assert.equal(h.requests.length, reqsBefore);

  // Successful 200 OK updates client.artifacts from returned envelope and sends cooldownChallenge when overriding.
  const emptyEnv = envelope();
  emptyEnv.inventory.bundles = [];
  emptyEnv.inventory.totals = { bundles: 0, files: 0, bytes: 0, protected_bundles: 0 };
  h.answer(async () => jsonResponse({
    schema: 'aid.artifacts-purge-result/v1',
    batchId: 'prg-1',
    timestamp: '2026-11-22T16:00:00Z',
    sink: 'trash',
    movedCount: 1,
    movedBytes: 3072,
    refusedCount: 0,
    summary: 'Moved 1 item (3 KiB) to Trash',
    results: [{ id: 'aa-0001', path: '/synthetic/dev/demo/_temp/shots', digest: 'digest-1', files: 3, bytes: 3072, outcome: 'moved', destinations: ['shots'] }],
    envelope: emptyEnv
  }, 200));
  const okRes = await h.client.purgeArtifacts({
    targets: [{ id: 'aa-0001', digest: 'digest-1' }],
    confirm: true,
    overrideCooldown: true,
    cooldownChallenge: 'server-challenge-1'
  });
  assert.equal(okRes.outcome, 'purged');
  assert.equal(okRes.purge.summary, 'Moved 1 item (3 KiB) to Trash');
  assert.equal(h.client.artifacts.inventory.bundles.length, 0);
  assert.deepEqual(JSON.parse(h.requests.at(-1).options.body), {
    schema: 'aid.artifacts-purge/v1',
    targets: [{ id: 'aa-0001', digest: 'digest-1' }],
    confirm: true,
    overrideCooldown: true,
    cooldownChallenge: 'server-challenge-1'
  });

  // 503 decisions-partially-published immediately withdraws inventory and preserves partial moved outcomes.
  h.answer(async () => jsonResponse({
    error: 'decisions-partially-published',
    batchId: 'prg-partial-503',
    summary: 'Moved 1 item (3 KiB) to Trash',
    movedCount: 1,
    partialCount: 0,
    movedFiles: 3,
    movedBytes: 3072,
    results: [{ id: 'aa-0001', path: '/synthetic/dev/demo/_temp/shots', digest: 'digest-1', files: 3, bytes: 3072, outcome: 'moved', destinations: ['shots'] }]
  }, 503));
  const partial = await h.client.purgeArtifacts({ targets: [{ id: 'aa-0001', digest: 'digest-1' }], confirm: true });
  assert.deepEqual([partial.outcome, partial.status, partial.errorCode], ['unavailable', 503, 'decisions-partially-published']);
  assert.equal(partial.purge?.batchId, 'prg-partial-503');
  assert.equal(h.client.artifacts.status, 'unavailable');
  assert.equal(h.client.artifacts.reason, 'decisions-partially-published');
  assert.equal(h.client.artifacts.inventory, null);

  // 503 purge-receipt-exceeded-response-limit (hasAnomalies: true) withdraws stale
  // inventory and surfaces a structured anomaly recovery receipt carrying batchId
  // + Trash/audit guidance (NEVER "moving to Trash is unavailable in this server mode").
  h.answer(async () => ({
    status: 503,
    ok: false,
    headers: new Headers({ 'Content-Type': 'application/json', 'X-AID-Purge-Batch-ID': 'prg-limit-42' }),
    json: async () => ({
      error: 'purge-receipt-exceeded-response-limit',
      batchId: 'prg-limit-42',
      hasAnomalies: true,
      message: 'Some moved items could not be verified, and the result was too long to show. Check the Trash and purge-log.jsonl.'
    }),
    text: async () => JSON.stringify({
      error: 'purge-receipt-exceeded-response-limit',
      batchId: 'prg-limit-42',
      hasAnomalies: true,
      message: 'Some moved items could not be verified, and the result was too long to show. Check the Trash and purge-log.jsonl.'
    })
  }));
  const limitRes = await h.client.purgeArtifacts({ targets: [{ id: 'aa-0001', digest: 'digest-1' }], confirm: true });
  assert.deepEqual([limitRes.outcome, limitRes.status, limitRes.errorCode], ['unavailable', 503, 'purge-receipt-exceeded-response-limit']);
  assert.equal(limitRes.purge?.batchId, 'prg-limit-42');
  assert.equal(limitRes.purge?.hasAnomalies, true);
  assert.match(limitRes.purge?.summary || '', /prg-limit-42/);
  assert.match(limitRes.purge?.summary || '', /purge-log\.jsonl/);
  assert.equal(limitRes.purge?.results?.[0]?.errorCode, 'post-move-identity-mismatch');
  assert.equal(h.client.artifacts.status, 'unavailable');
  assert.equal(h.client.artifacts.reason, 'purge-receipt-exceeded-response-limit');
  assert.equal(h.client.artifacts.inventory, null);
  assert.match(artifactStatus(h.client.artifacts), /too long to show/i);
  assert.match(artifactStatus(h.client.artifacts), /purge-log\.jsonl/);
  assert.doesNotMatch(artifactStatus(h.client.artifacts), /scan results could not be updated/i);
  assert.match(purgeErrorMessage(limitRes), /purge-log\.jsonl/);
  assert.doesNotMatch(purgeErrorMessage(limitRes), /cannot be moved to the Trash here/i);

  // 503 purge-receipt-exceeded-response-limit (hasAnomalies: false) MUST NOT
  // invent a fake post-move-identity-mismatch anomaly row.
  h.answer(async () => ({
    status: 503,
    ok: false,
    headers: new Headers({ 'Content-Type': 'application/json', 'X-AID-Purge-Batch-ID': 'prg-limit-clean-7' }),
    json: async () => ({
      error: 'purge-receipt-exceeded-response-limit',
      batchId: 'prg-limit-clean-7',
      hasAnomalies: false,
      message: 'The move to the Trash finished, but its result was too long to show. See purge-log.jsonl, then refresh.'
    }),
    text: async () => JSON.stringify({
      error: 'purge-receipt-exceeded-response-limit',
      batchId: 'prg-limit-clean-7',
      hasAnomalies: false,
      message: 'The move to the Trash finished, but its result was too long to show. See purge-log.jsonl, then refresh.'
    })
  }));
  const limitCleanRes = await h.client.purgeArtifacts({ targets: [{ id: 'aa-0001', digest: 'digest-1' }], confirm: true });
  assert.deepEqual([limitCleanRes.outcome, limitCleanRes.status, limitCleanRes.errorCode], ['unavailable', 503, 'purge-receipt-exceeded-response-limit']);
  assert.equal(limitCleanRes.purge?.batchId, 'prg-limit-clean-7');
  assert.equal(limitCleanRes.purge?.hasAnomalies, false);
  assert.deepEqual(limitCleanRes.purge?.results, []);
  assert.match(limitCleanRes.purge?.summary || '', /prg-limit-clean-7/);
  assert.match(limitCleanRes.purge?.summary || '', /purge-log\.jsonl/);
  assert.equal(h.client.artifacts.status, 'unavailable');
  assert.equal(h.client.artifacts.reason, 'purge-receipt-exceeded-response-limit');
  assert.match(artifactStatus(h.client.artifacts), /too long to show/i);
  assert.match(artifactStatus(h.client.artifacts), /purge-log\.jsonl/);
  assert.doesNotMatch(artifactStatus(h.client.artifacts), /scan results could not be updated/i);
  const maskedByFailedScan = artifactStatus({
    ...h.client.artifacts,
    scan: { state: 'failed', finishedAt: '2026-11-22T15:00:00Z', error: 'scan-failed' }
  });
  assert.match(maskedByFailedScan, /too long to show/i);
  assert.match(maskedByFailedScan, /purge-log\.jsonl/);
  assert.doesNotMatch(maskedByFailedScan, /The last scan failed/i);
  assert.match(purgeErrorMessage(limitCleanRes), /purge-log\.jsonl/);
  assert.doesNotMatch(purgeErrorMessage(limitCleanRes), /could not be verified/i);

  // 409 scan-running triggers background refresh.
  let getsAfterConflict = 0;
  h.answer(async url => {
    if (url === '/api/v1/artifacts/purge') return jsonResponse({ error: 'scan-running' }, 409);
    getsAfterConflict++;
    return jsonResponse(envelope({ scan: { state: 'running', startedAt: '2026-11-22T16:00:00Z', finishedAt: null, error: null } }), 200);
  });
  const conflict = await h.client.purgeArtifacts({ targets: [{ id: 'aa-0001', digest: 'digest-1' }], confirm: true });
  assert.deepEqual([conflict.outcome, conflict.status, conflict.errorCode], ['conflict', 409, 'scan-running']);
  await flush();
  assert.equal(getsAfterConflict, 1);

  // Reset scan state to idle before verifying 401 logout handling.
  h.answer(async () => jsonResponse(envelope(), 200));
  await h.client.refreshArtifacts();

  // 401 ends session via #refused().
  h.answer(async () => jsonResponse({ error: 'unauthorized' }, 401));
  const unauth = await h.client.purgeArtifacts({ targets: [{ id: 'aa-0001', digest: 'digest-1' }], confirm: true });
  assert.equal(unauth.outcome, 'cancelled');
  assert.equal(h.client.active, false);
});

test('DashboardClient.fetchArtifactBundleMembers supports pagination, timeout alignment, and anomaly classification', async () => {
  const h = createClientHarness();
  await h.client.login('synthetic-token');
  await flush();

  // Verify purgeArtifacts uses a 75000 ms timeout (> 65s server write deadline > 55s total exec+post-move ceiling).
  let releasePurge;
  h.answer(() => new Promise(resolve => { releasePurge = resolve; }));
  const pendingPurge = h.client.purgeArtifacts({ targets: [{ id: 'aa-0001', digest: 'digest-1' }], confirm: true });
  await flush();
  const purgeTimers = [...h.timers.values()].map(t => t.ms);
  assert.ok(purgeTimers.includes(75000), `expected 75000 ms purge fetch timeout, got timers=${JSON.stringify(purgeTimers)}`);
  releasePurge(jsonResponse({
    schema: 'aid.artifacts-purge-result/v1',
    batchId: 'prg-t',
    timestamp: '2026-11-22T16:00:00Z',
    sink: 'trash',
    movedCount: 0,
    movedBytes: 0,
    refusedCount: 1,
    summary: 'Moved 0 items (0 B) to Trash; 1 refused',
    results: [{ id: 'aa-0001', path: '/synthetic/dev/demo/_temp/shots', digest: 'digest-1', files: 3, bytes: 3072, outcome: 'refused', errorCode: 'request-timeout' }],
    envelope: envelope()
  }, 200));
  const purgeOut = await pendingPurge;
  assert.equal(purgeOut.outcome, 'purged');

  // Verify classifyPurgeReceiptOutcomes separates post-move-identity-mismatch from untouched refusals.
  const classified = classifyPurgeReceiptOutcomes([
    { id: 'aa-anom', path: '/synthetic/a', outcome: 'refused', errorCode: 'post-move-identity-mismatch', anomalyDestinations: ['/Users/synthetic/.Trash/a'] },
    { id: 'aa-part', path: '/synthetic/b', outcome: 'partial', errorCode: 'target-in-use' },
    { id: 'aa-ref', path: '/synthetic/c', outcome: 'refused', errorCode: 'recently-modified' },
    { id: 'aa-ok', path: '/synthetic/d', outcome: 'moved' }
  ]);
  assert.deepEqual(classified.anomalies.map(r => r.id), ['aa-anom']);
  assert.deepEqual(classified.refused.map(r => r.id), ['aa-ref']);
  assert.deepEqual(classified.partial.map(r => r.id), ['aa-part']);
  assert.deepEqual(classified.moved.map(r => r.id), ['aa-ok']);
  assert.match(purgeRefusalLabel('request-timeout'), /Time ran out/);
  assert.match(purgeRefusalLabel('batch-halted-after-anomaly'), /stopped after an earlier item could not be verified/);

  // Verify paginated fetchArtifactBundleMembers sends offset/limit query params and validates pagination fields.
  const seenUrls = [];
  h.answer(async url => {
    seenUrls.push(url);
    if (url === '/api/v1/artifacts/bundles/aa-0025/members') {
      return jsonResponse({
        schema: 'aid.artifact-bundle-members/v1',
        bundle_id: 'aa-0025',
        path: '/synthetic/projects/demo',
        kind: 'file-group',
        metadata_digest: 'd25',
        members_total: 25,
        offset: 0,
        limit: 1000,
        has_more: true,
        next_offset: 15,
        members: Array.from({ length: 15 }, (_, i) => ({
          path: `/synthetic/projects/demo/shot-${String(i).padStart(2, '0')}.png`,
          relative_path: `shot-${String(i).padStart(2, '0')}.png`,
          type: 'png',
          size: 1024
        }))
      }, 200);
    }
    return jsonResponse({
      schema: 'aid.artifact-bundle-members/v1',
      bundle_id: 'aa-0025',
      path: '/synthetic/projects/demo',
      kind: 'file-group',
      metadata_digest: 'd25',
      members_total: 25,
      offset: 15,
      limit: 1000,
      has_more: false,
      next_offset: null,
      members: Array.from({ length: 10 }, (_, i) => ({
        path: `/synthetic/projects/demo/shot-${String(i + 15).padStart(2, '0')}.png`,
        relative_path: `shot-${String(i + 15).padStart(2, '0')}.png`,
        type: 'png',
        size: 1024
      }))
    }, 200);
  });
  const p1 = await h.client.fetchArtifactBundleMembers('aa-0025');
  assert.equal(p1.ok, true);
  assert.equal(p1.data.has_more, true);
  assert.equal(p1.data.next_offset, 15);
  const p2 = await h.client.fetchArtifactBundleMembers('aa-0025', { offset: 15, limit: 1000 });
  assert.equal(p2.ok, true);
  assert.equal(p2.data.has_more, false);
  assert.equal(p2.data.members.length, 10);
  assert.deepEqual(seenUrls, [
    '/api/v1/artifacts/bundles/aa-0025/members',
    '/api/v1/artifacts/bundles/aa-0025/members?offset=15'
  ]);

  h.answer(async () => jsonResponse({ error: 'bundle-not-found' }, 404));
  const missing = await h.client.fetchArtifactBundleMembers('aa-missing');
  assert.deepEqual([missing.ok, missing.status, missing.errorCode], [false, 404, 'bundle-not-found']);

  h.answer(async () => jsonResponse({ error: 'unauthorized' }, 401));
  const unauth = await h.client.fetchArtifactBundleMembers('aa-0025');
  assert.equal(unauth.ok, false);
  assert.equal(h.client.active, false);
});
