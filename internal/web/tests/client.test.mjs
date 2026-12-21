import test from "node:test";
import assert from "node:assert/strict";
import { DashboardClient } from "../static/client.js";
import { effectiveFreshness } from "../static/model.js";
import { snapshot, START, stamp } from "./fixtures.mjs";
const flush = () => new Promise(resolve => setImmediate(resolve));
function response(data, status = 200) { return { status, ok: status === 200, json: async () => data }; }
function deferred() {
  let resolve, reject;
  const promise = new Promise((a, b) => { resolve = a; reject = b; });
  return { promise, resolve, reject };
}
// Synthetic retained history: restart markers stand in for every entry, since
// the client only reads the envelope and the sequences.
const LEDGER = "0".repeat(31) + "1";
const range = (first, last) => Array.from({ length: last - first + 1 }, (_, index) => first + index);
function history(sequences = range(1, 4), extra = {}) {
  const entries = sequences.map(sequence => ({
    sequence, kind: "marker", domain: "source-coverage", source: "native", entityId: null, label: "", before: null, after: null,
    reason: "collector-restarted", count: null, collectorInstance: "synthetic-instance", bootId: null, observedAt: null, previousObservedAt: null, recordedAt: stamp(0)
  }));
  return {
    historySchemaVersion: "1", hostId: "synthetic-host", mode: "fixture", available: true, reason: null, ledgerId: LEDGER,
    sequence: sequences.at(-1) ?? 0, retainedFrom: sequences[0] ?? null, dropped: 0, entryCount: sequences.length, truncated: false, entries, ...extra
  };
}
// A synthetic ledger behind the history route: without a cursor the newest
// page, with one the oldest entries newer than it. Tests change its sequences
// and envelope fields between triggers; cut makes it truncate its pages.
function ledger(sequences = range(1, 4), extra = {}) {
  const book = { sequences, extra, cut: 1000 };
  book.fetch = async url => {
    const after = new URL(url, "http://127.0.0.1").searchParams.get("after");
    const rows = book.sequences;
    const available = after === null ? rows.slice(-1000) : rows.filter(sequence => sequence > Number(after)).slice(0, 1000);
    const page = available.slice(0, book.cut);
    return response(history(page, { sequence: rows.at(-1) ?? 0, retainedFrom: rows[0] ?? null, entryCount: rows.length, truncated: page.length < available.length, ...book.extra }));
  };
  return book;
}
// Synthetic saved names in the service's envelope: by default none, for the
// host, mode and collector of the fixture snapshot. A row is a name whose
// record no observation lists, so no record proof is needed here.
function savedName(number, name) {
  return { nameId: number.toString(16).padStart(32, "0"), kind: "scheduled", name, note: "", hidden: false, revision: number, savedAt: stamp(0),
    resolution: "not-present", evidence: "partial", record: null, candidateIds: [] };
}
function names(rows = [], extra = {}) {
  return {
    namesSchemaVersion: "2", hostId: "synthetic-host", mode: "fixture", available: true, reason: null, persistent: false,
    revision: Math.max(0, ...rows.map(row => row.revision)), resolvedAgainst: { collectorInstance: "synthetic-instance", generation: 1 },
    names: rows, targets: [], targetsTruncated: false, ...extra
  };
}
const held = h => h.client.history.entries.map(entry => entry.sequence);
const cursors = h => h.historyRequests.map(request => request.url.replace("/api/v1/history", ""));
// History and names requests are kept apart from snapshot requests, so the
// snapshot fetcher and its request list see the polls alone.
function harness(fetcher = async () => response(snapshot()), sessionStorage = () => null, historyFetcher = ledger().fetch, namesFetcher = async () => response(names())) {
  let wall = START;
  let mono = 0;
  let visible = true;
  let nextID = 0;
  const timers = new Map();
  const changes = [], clears = [], completions = [], requests = [], historyRequests = [], namesRequests = [];
  // A test stands in for the page's render through hooks.change.
  const hooks = { change: null };
  const client = new DashboardClient({
    sessionStorage,
    fetch: (url, options) => {
      if (url.startsWith("/api/v1/history")) { historyRequests.push({ url, options }); return historyFetcher(url, options); }
      if (url.startsWith("/api/v1/names")) { namesRequests.push({ url, options }); return namesFetcher(url, options); }
      requests.push({ url, options });
      return fetcher(url, options);
    },
    wall: () => wall, monotonic: () => mono, visible: () => visible,
    setTimer: (fn, ms) => { const id = ++nextID; timers.set(id, { fn, due: mono + ms }); return id; },
    clearTimer: id => timers.delete(id), change: state => { changes.push(state); hooks.change?.(state); }, clear: detail => clears.push(detail),
    loginComplete: success => completions.push(success)
  });
  return {
    client, timers, changes, clears, completions, requests, historyRequests, namesRequests, hooks,
    setVisible(value) { visible = value; client.visibilityChanged(); },
    jump(wallDelta, monoDelta) { wall += wallDelta; mono += monoDelta; },
    async advance(ms) {
      const end = mono + ms;
      // Requests already answered settle before the clock moves.
      await flush();
      while (true) {
        const next = [...timers.entries()].sort((a, b) => a[1].due - b[1].due).find(([, value]) => value.due <= end);
        if (!next) break;
        const delta = Math.max(0, next[1].due - mono);
        wall += delta;
        mono += delta;
        timers.delete(next[0]);
        next[1].fn();
        await flush();
      }
      wall += end - mono;
      mono = end;
      await flush();
    }
  };
}

test("public state stays empty; login uses only a same-origin bearer request with bounded options", async () => {
  const h = harness();
  assert.equal(h.client.state().snapshot, null);
  assert.equal(h.client.active, false);
  await h.client.login(" synthetic-token ");
  assert.equal(h.client.active, true);
  assert.deepEqual(h.completions, [true]);
  const request = h.requests[0];
  assert.equal(request.url, "/api/v1/snapshot");
  assert.equal(request.options.headers.Authorization, "Bearer synthetic-token");
  assert.equal(request.options.credentials, "omit");
  assert.equal(request.options.redirect, "error");
  assert.equal(request.options.cache, "no-store");
  assert.equal(JSON.stringify(h.client.state()).includes("synthetic-token"), false);
});
test("pending login prevents duplicate requests and clears an unaccepted session", async () => {
  const pending = deferred();
  const h = harness(() => pending.promise);
  const login = h.client.login("synthetic-token");
  await h.client.login("another-synthetic-token");
  assert.equal(h.requests.length, 1);
  assert.equal(h.client.busy, true);
  pending.resolve(response({ error: "unauthorized" }, 401));
  await login;
  assert.equal(h.client.active, false);
  assert.equal(h.client.busy, false);
  assert.equal(h.client.snapshot, null);
  assert.equal(h.client.error, "Token not accepted");
  assert.equal(h.timers.size, 0);
});
test("known Host/Origin failures give exact-URL guidance without rendering raw bodies", async () => {
  for (const error of ["unexpected-host", "unexpected-origin"]) {
    const h = harness(async () => response({ error, private: "body-must-not-display" }, 403));
    await h.client.login("synthetic-token");
    assert.equal(h.client.error, "Open the exact URL printed when AID started");
    assert.equal(JSON.stringify(h.changes).includes("body-must-not-display"), false);
  }
  const h = harness(async () => response({ error: "private-custom-message" }, 503));
  await h.client.login("synthetic-token");
  assert.equal(h.client.error, "AID's data could not be read");
});
test("login deadline clears the candidate session even if its response arrives late", async () => {
  const pending = deferred();
  const h = harness(() => pending.promise);
  const login = h.client.login("synthetic-token");
  await h.advance(4000);
  assert.equal(h.client.error, "AID is not reachable");
  assert.equal(h.client.busy, false);
  assert.equal(h.client.active, false);
  assert.equal(h.requests[0].options.signal.aborted, true);
  assert.equal(h.timers.size, 0);
  pending.resolve(response(snapshot()));
  await login;
  assert.equal(h.client.snapshot, null);
  assert.deepEqual(h.completions, [false]);
});
test("login network and JSON corruption are reported without private exceptions", async () => {
  const offline = harness(async () => { throw Error("private-network-message"); });
  await offline.client.login("synthetic-token");
  assert.equal(offline.client.error, "AID is not reachable");
  const corrupt = harness(async () => ({ status: 200, ok: true, json: async () => { throw new SyntaxError("private-json"); } }));
  await corrupt.client.login("synthetic-token");
  assert.equal(corrupt.client.error, "AID's data could not be read");
  assert.equal(JSON.stringify(corrupt.changes).includes("private-json"), false);
});
test("logout aborts in-flight work and ignores late results from the old epoch", async () => {
  const pending = deferred();
  const h = harness(() => pending.promise);
  const old = h.client.login("synthetic-token");
  h.client.logout();
  assert.equal(h.requests[0].options.signal.aborted, true);
  pending.resolve(response(snapshot()));
  await old;
  assert.equal(h.client.snapshot, null);
  assert.equal(h.client.active, false);
  assert.equal(h.timers.size, 0);
  assert.deepEqual(h.completions, []);
  assert.equal(h.clears[0].message, "Signed out");
});
test("late prior-session result cannot overwrite a newly authenticated instance", async () => {
  const old = deferred();
  let calls = 0;
  const newData = snapshot();
  newData.collectorInstance = "new-instance";
  const h = harness(() => ++calls === 1 ? old.promise : Promise.resolve(response(newData)));
  const oldLogin = h.client.login("old-synthetic-token");
  h.client.logout();
  await h.client.login("new-synthetic-token");
  old.resolve(response(snapshot()));
  await oldLogin;
  assert.equal(h.client.snapshot.collectorInstance, "new-instance");
});
test("pagehide clearing path removes snapshots, requests and timers without focus or announcements", async () => {
  const h = harness();
  await h.client.login("synthetic-token");
  h.client.logout({ message: "", focus: false, announce: false });
  assert.equal(h.client.active, false);
  assert.equal(h.client.snapshot, null);
  assert.equal(h.client.receipt, null);
  assert.equal(h.client.uncertain, false);
  assert.equal(h.timers.size, 0);
  assert.deepEqual(h.clears[0], { message: "", focus: false, announce: false, forget: true });
});
test("polls use 5s cadence, never overlap, and a 4s timeout demotes retained data", async () => {
  let calls = 0;
  const h = harness((_url, options) => {
    if (++calls === 1) return Promise.resolve(response(snapshot()));
    return new Promise((_resolve, reject) => options.signal.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")), { once: true }));
  });
  await h.client.login("synthetic-token");
  await h.advance(4999);
  assert.equal(h.requests.length, 1);
  await h.advance(1);
  assert.equal(h.requests.length, 2);
  assert.equal(h.client.busy, true);
  await h.advance(3999);
  assert.equal(h.client.uncertain, false);
  await h.advance(1);
  assert.equal(h.requests[1].options.signal.aborted, true);
  assert.equal(h.client.uncertain, true);
  assert.match(h.client.message, /AID is not reachable/);
  assert.equal(h.client.snapshot.generation, 1);
  await h.advance(1000);
  assert.equal(h.requests.length, 3);
  h.client.logout();
});
test("a fetch implementation that resolves after its deadline cannot restore certainty", async () => {
  const pending = deferred();
  let calls = 0;
  const h = harness(() => ++calls === 1 ? Promise.resolve(response(snapshot())) : pending.promise);
  await h.client.login("synthetic-token");
  await h.advance(9000);
  assert.equal(h.client.uncertain, true);
  pending.resolve(response(snapshot(9000)));
  await flush();
  assert.equal(h.client.uncertain, true);
  assert.equal(h.client.receipt.wall, START);
  h.client.logout();
});
test("failed poll demotes and the next valid response restores source-provided state", async () => {
  let calls = 0;
  const h = harness(async () => {
    calls++;
    if (calls === 2) throw Error("offline");
    const data = snapshot((calls - 1) * 5000);
    if (calls === 3) data.sources[0].freshness = "stale";
    return response(data);
  });
  await h.client.login("synthetic-token");
  await h.advance(5000);
  assert.equal(h.client.uncertain, true);
  await h.advance(5000);
  assert.equal(h.client.uncertain, false);
  assert.equal(h.client.snapshot.sources[0].freshness, "stale");
});
test("a mid-session 401 clears every retained snapshot instead of showing private stale content", async () => {
  let calls = 0;
  const h = harness(async () => ++calls === 1 ? response(snapshot()) : response({}, 401));
  await h.client.login("synthetic-token");
  await h.advance(5000);
  assert.equal(h.client.active, false);
  assert.equal(h.client.snapshot, null);
  assert.equal(h.client.error, "Session ended. Log in again");
  assert.equal(h.timers.size, 0);
});
test("hidden client stops only its own work; visible return demotes before its fresh response", async () => {
  const pending = deferred();
  let calls = 0;
  const h = harness(() => ++calls === 1 ? Promise.resolve(response(snapshot())) : pending.promise);
  await h.client.login("synthetic-token");
  h.setVisible(false);
  assert.equal(h.timers.size, 0);
  await h.advance(60000);
  assert.equal(h.requests.length, 1);
  h.setVisible(true);
  assert.equal(h.client.uncertain, true);
  assert.equal(h.requests.length, 2);
  pending.resolve(response(snapshot(60000)));
  await flush();
  assert.equal(h.client.uncertain, false);
  h.client.logout();
});
test("hidden in-flight poll aborts and a stale late completion cannot restore Fresh", async () => {
  const pending = deferred();
  let calls = 0;
  const h = harness(() => ++calls === 1 ? Promise.resolve(response(snapshot())) : pending.promise);
  await h.client.login("synthetic-token");
  await h.advance(5000);
  h.setVisible(false);
  assert.equal(h.requests[1].options.signal.aborted, true);
  pending.resolve(response(snapshot(5000)));
  await flush();
  assert.equal(h.client.receipt.wall, START);
  assert.equal(h.timers.size, 0);
});
test("sleep divergence, backward wall jumps and a >10s receipt gap demote immediately", async () => {
  for (const [wallDelta, monoDelta] of [[60000, 1000], [-1000, 5000], [11000, 11000]]) {
    const pending = deferred();
    let calls = 0;
    const h = harness(() => ++calls === 1 ? Promise.resolve(response(snapshot())) : pending.promise);
    await h.client.login("synthetic-token");
    h.jump(wallDelta, monoDelta);
    await h.advance(5000);
    assert.equal(h.client.uncertain, true);
    h.client.logout();
    pending.resolve(response(snapshot()));
    await flush();
  }
});
test("repeated valid API receipts do not extend a source's TTL", async () => {
  const h = harness();
  await h.client.login("synthetic-token");
  await h.advance(20000);
  const state = h.client.state();
  assert.equal(state.uncertain, false);
  assert.equal(state.receivedAt, new Date(START + 20000).toISOString());
  assert.equal(effectiveFreshness(state.snapshot.sources[0], state), "stale");
});
test("schema change and corrupt polls retain dated content under Unknown until valid data returns", async () => {
  let next = snapshot();
  const h = harness(async () => response(next));
  await h.client.login("synthetic-token");
  const accepted = h.client.snapshot;
  next = { schemaVersion: "2" };
  await h.advance(5000);
  assert.equal(h.client.snapshot, accepted);
  assert.equal(h.client.uncertain, true);
  assert.match(h.client.message, /AID was updated. Reload this page/);
  next = snapshot();
  next.listeners[0].address = {};
  await h.advance(5000);
  assert.equal(h.client.snapshot, accepted);
  assert.match(h.client.message, /AID's data could not be read/);
  // A service of the build before plan 021's last unit answers schema 6 with its catalogue: the mismatch, not corrupt data.
  const retired = { status: "absent", reason: null, observedAt: null, entries: [] };
  next = { ...snapshot(10000), schemaVersion: "6", catalogue: retired };
  await h.advance(5000);
  assert.equal(h.client.snapshot, accepted);
  assert.match(h.client.message, /AID was updated. Reload this page/);
  // Schema 7 has no catalogue, so a snapshot that carries the member is corrupt data.
  next = { ...snapshot(10000), catalogue: retired };
  await h.advance(5000);
  assert.equal(h.client.snapshot, accepted);
  assert.match(h.client.message, /AID's data could not be read/);
  next = snapshot(15000);
  await h.advance(5000);
  assert.equal(h.client.uncertain, false);
});
test("scheduled definitions use existing authenticated refresh, uncertainty, restart and private clearing paths", async () => {
  let next = snapshot();
  const h = harness(async () => response(next));
  await h.client.login("synthetic-token");
  const initial = h.client.snapshot;
  assert.equal(initial.launchdDefinitions.length, 6);
  next = snapshot(5000);
  next.launchdDefinitions[0].keepAlive = { kind: "conditional", value: true, conditions: [], omitted: false };
  await h.advance(5000);
  assert.equal(h.client.snapshot, initial);
  assert.equal(h.client.uncertain, true);
  next = snapshot(10000);
  next.launchdDefinitions[0].startInterval = 600;
  await h.advance(5000);
  assert.equal(h.client.snapshot.launchdDefinitions[0].startInterval, 600);
  assert.equal(h.client.uncertain, false);
  next = snapshot(15000);
  next.collectorInstance = "synthetic-restarted-instance";
  next.launchdDefinitions = [];
  await h.advance(5000);
  assert.equal(h.changes.some(state => state.restart && state.snapshot === next), true);
  assert.deepEqual(h.client.snapshot.launchdDefinitions, []);
  assert.ok(h.requests.every(request => request.url === "/api/v1/snapshot"));
  h.client.logout();
  assert.equal(h.client.snapshot, null);
  assert.equal(h.timers.size, 0);
  let pages = h.historyRequests.length;
  await flush();
  assert.equal(h.historyRequests.length, pages);
  await h.client.login("synthetic-token");
  h.client.pageHidden();
  assert.equal(h.client.snapshot, null);
  assert.equal(h.timers.size, 0);
  pages = h.historyRequests.length;
  await flush();
  assert.equal(h.historyRequests.length, pages);
});
test("generations are scoped to collector instance; restart permits smaller generations and clears evidence", async () => {
  const initial = snapshot();
  initial.generation = 20;
  let next = initial;
  const h = harness(async () => response(next));
  await h.client.login("synthetic-token");
  next = snapshot(5000);
  await h.advance(5000);
  assert.equal(h.client.uncertain, true);
  assert.equal(h.client.snapshot.generation, 20);
  next = snapshot(10000);
  next.collectorInstance = "restarted-instance";
  await h.advance(5000);
  assert.equal(h.client.uncertain, false);
  assert.equal(h.client.snapshot.generation, 1);
  assert.equal(h.changes.some(state => state.restart), true);
});

test("invalid pasted token characters are rejected before fetch with an authentication error", async () => {
  for (const token of ["synthetic-漢-token", "synthetic-é-token", "synthetic\u0000token", "synthetic\ntoken", "synthetic+token", "synthetic/token", ""]) {
    const h = harness();
    await h.client.login(token);
    assert.equal(h.requests.length, 0);
    assert.equal(h.client.active, false);
    assert.equal(h.client.error, "Token not accepted");
    assert.equal(h.timers.size, 0);
    assert.deepEqual(h.completions, [false]);
  }
  const valid = harness();
  await valid.client.login(" synthetic_TOKEN-123\n");
  assert.equal(valid.requests[0].options.headers.Authorization, "Bearer synthetic_TOKEN-123");
});
test("twelve consecutive failed authenticated polls clear the session and stop bearer requests", async () => {
  let calls = 0;
  const h = harness(async () => ++calls === 1 ? response(snapshot()) : response({}, 503));
  await h.client.login("synthetic-token");
  await h.advance(55000);
  assert.equal(h.client.active, true);
  assert.equal(h.requests.length, 12);
  await h.advance(5000);
  assert.equal(h.client.active, false);
  assert.equal(h.client.snapshot, null);
  assert.equal(h.client.receipt, null);
  assert.match(h.client.error, /^The connection to AID ended after repeated failed updates\. Reload this page to reconnect$/);
  assert.equal(h.timers.size, 0);
  const stopped = h.requests.length, pages = h.historyRequests.length;
  await h.advance(60000);
  assert.equal(h.requests.length, stopped);
  assert.equal(h.historyRequests.length, pages);
});
test("successful refresh resets failures; a new login starts with a fresh failure budget", async () => {
  let calls = 0;
  const h = harness(async () => {
    calls++;
    return calls === 1 || calls === 12 || calls === 25 ? response(snapshot((calls - 1) * 5000)) : response({}, 503);
  });
  await h.client.login("synthetic-token");
  await h.advance(55000);
  assert.equal(h.client.uncertain, false);
  await h.advance(55000);
  assert.equal(h.client.active, true);
  await h.advance(5000);
  assert.equal(h.client.active, false);
  await h.client.login("new-synthetic-token");
  assert.equal(h.client.active, true);
  await h.advance(55000);
  assert.equal(h.client.active, true);
  h.client.logout();
});
test("a timed-out poll counts once, and the twelfth deadline clears late response authority", async () => {
  let calls = 0;
  const h = harness((_url, options) => {
    if (++calls === 1) return Promise.resolve(response(snapshot()));
    return new Promise((_resolve, reject) => options.signal.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")), { once: true }));
  });
  await h.client.login("synthetic-token");
  await h.advance(60000);
  assert.equal(h.client.active, true);
  assert.equal(h.requests.length, 13);
  await h.advance(4000);
  assert.equal(h.client.active, false);
  assert.equal(h.timers.size, 0);
  assert.equal(h.requests[12].options.signal.aborted, true);
});
test("delayed body after the twelfth failed poll cannot restore a cleared session", async () => {
  const body = deferred();
  let calls = 0;
  const h = harness(async () => {
    if (++calls === 1) return response(snapshot());
    if (calls < 13) return response({}, 503);
    return { status: 200, ok: true, json: () => body.promise };
  });
  await h.client.login("synthetic-token");
  await h.advance(64000);
  assert.equal(h.client.active, false);
  assert.equal(h.requests[12].options.signal.aborted, true);
  const pages = h.historyRequests.length;
  body.resolve(snapshot(64000));
  await flush();
  assert.equal(h.client.snapshot, null);
  assert.equal(h.client.active, false);
  assert.equal(h.timers.size, 0);
  await h.advance(60000);
  assert.equal(h.requests.length, 13);
  assert.equal(h.historyRequests.length, pages);
});

const TOKEN_KEY = "aid.debug.tab-token";
function tabStorage() {
  const values = new Map();
  return {
    getItem: key => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, value),
    removeItem: key => values.delete(key)
  };
}
test("default login does not persist a token or restore after pagehide", async () => {
  const storage = tabStorage();
  const h = harness(undefined, () => storage);
  await h.client.login("synthetic-token");
  assert.equal(storage.getItem(TOKEN_KEY), null);
  h.client.pageHidden();
  const pages = h.historyRequests.length;
  await h.client.restore();
  await flush();
  assert.equal(h.client.active, false);
  assert.equal(h.client.snapshot, null);
  assert.equal(h.timers.size, 0);
  assert.equal(h.requests.length, 1);
  assert.equal(h.historyRequests.length, pages);
});
test("opt-in saves only after acceptance, survives reload, and logout prevents restoration", async () => {
  const storage = tabStorage();
  const pending = deferred();
  const first = harness(() => pending.promise, () => storage);
  const login = first.client.login(" synthetic-token ", { remember: true });
  assert.equal(storage.getItem(TOKEN_KEY), null);
  pending.resolve(response(snapshot()));
  await login;
  assert.equal(storage.getItem(TOKEN_KEY), "synthetic-token");
  first.client.pageHidden();
  assert.equal(first.client.snapshot, null);
  assert.equal(first.timers.size, 0);
  assert.deepEqual(first.clears.at(-1), { message: "", focus: false, announce: false, forget: false });
  const reloaded = harness(undefined, () => storage);
  await reloaded.client.restore();
  assert.equal(reloaded.client.active, true);
  assert.equal(reloaded.requests[0].options.headers.Authorization, "Bearer synthetic-token");
  assert.equal(JSON.stringify(reloaded.changes).includes("synthetic-token"), false);
  reloaded.client.logout();
  assert.equal(storage.getItem(TOKEN_KEY), null);
  await reloaded.client.restore();
  assert.equal(reloaded.client.active, false);
  assert.equal(reloaded.requests.length, 1);
});
test("page-cache restoration reauthenticates without keeping stale private observations", async () => {
  const storage = tabStorage();
  const pending = deferred();
  let calls = 0;
  const h = harness(() => ++calls === 1 ? response(snapshot()) : pending.promise, () => storage);
  await h.client.login("synthetic-token", { remember: true });
  h.client.pageHidden();
  const restored = h.client.restore();
  assert.equal(h.client.active, false);
  assert.equal(h.client.snapshot, null);
  assert.equal(storage.getItem(TOKEN_KEY), "synthetic-token");
  pending.resolve(response(snapshot(5000)));
  await restored;
  assert.equal(h.client.active, true);
  assert.equal(storage.getItem(TOKEN_KEY), "synthetic-token");
});
test("failed or malformed restored credentials are removed without a retry loop", async () => {
  for (const candidate of ["synthetic-rejected-token", "invalid token"]) {
    const storage = tabStorage();
    storage.setItem(TOKEN_KEY, candidate);
    const h = harness(async () => response({}, 401), () => storage);
    await h.client.restore();
    assert.equal(h.client.active, false);
    assert.equal(storage.getItem(TOKEN_KEY), null);
    assert.equal(h.timers.size, 0);
    const count = h.requests.length, pages = h.historyRequests.length;
    await h.client.restore();
    await flush();
    assert.equal(h.requests.length, count);
    assert.equal(h.historyRequests.length, pages);
  }
});
test("mid-session rejection and exhausted poll failures remove the saved token", async () => {
  for (const status of [401, 503]) {
    const storage = tabStorage();
    let calls = 0;
    const h = harness(async () => ++calls === 1 ? response(snapshot()) : response({}, status), () => storage);
    await h.client.login("synthetic-token", { remember: true });
    await h.advance(status === 401 ? 5000 : 60000);
    assert.equal(h.client.active, false);
    assert.equal(storage.getItem(TOKEN_KEY), null);
    assert.equal(h.timers.size, 0);
  }
});
test("logout and pagehide during login prevent late responses from saving credentials", async () => {
  for (const action of ["logout", "pageHidden"]) {
    const storage = tabStorage();
    const pending = deferred();
    const h = harness(() => pending.promise, () => storage);
    const login = h.client.login("synthetic-token", { remember: true });
    h.client[action]();
    pending.resolve(response(snapshot()));
    await login;
    assert.equal(storage.getItem(TOKEN_KEY), null);
    assert.equal(h.client.active, false);
  }
});
test("an unchecked login removes any previously remembered credential", async () => {
  const storage = tabStorage();
  storage.setItem(TOKEN_KEY, "old-synthetic-token");
  const h = harness(undefined, () => storage);
  await h.client.login("synthetic-token");
  assert.equal(h.client.active, true);
  assert.equal(storage.getItem(TOKEN_KEY), null);
});
test("blocked storage degrades to memory login and reports failures without private exceptions", async () => {
  const denied = () => { throw Error("private-storage-error"); };
  const h = harness(undefined, denied);
  await h.client.restore();
  assert.equal(h.requests.length, 0);
  assert.match(h.client.state().storageNotice, /Tab storage is unavailable/);
  await h.client.login("synthetic-token", { remember: true });
  assert.equal(h.client.active, true);
  assert.match(h.client.state().storageNotice, /could not be remembered/);
  h.client.logout();
  assert.equal(h.client.active, false);
  assert.match(h.client.state().storageNotice, /Could not clear/);
  assert.equal(JSON.stringify(h.changes).includes("private-storage-error"), false);
  const storage = tabStorage();
  storage.setItem = denied;
  const full = harness(undefined, () => storage);
  await full.client.login("synthetic-token", { remember: true });
  assert.equal(full.client.active, true);
  assert.match(full.client.state().storageNotice, /could not be remembered/);
  assert.equal(storage.getItem(TOKEN_KEY), null);
});

test("cookie session restore authenticates with same-origin credentials, survives reload, and revokes on logout", async () => {
  const requests = [];
  const storage = tabStorage();
  const sessionKey = "claimed-session-key-1234567890abcdef12345678";
  let claimed = false;
  const claimSecret = "fragment-claim-secret-1234567890abcdef123456";
  const fetcher = async (url, options) => {
    requests.push({ url, options });
    if (url === "/api/v1/auth/claim") {
      if (claimed || JSON.parse(options.body).claim !== claimSecret) return response({ error: "unauthorized" }, 401);
      claimed = true;
      return response({ sessionKey });
    }
    if (url === "/api/v1/snapshot") {
      if (options.headers?.["X-AID-Session"] !== sessionKey) return response({ error: "unauthorized" }, 401);
      return response(snapshot());
    }
    if (url === "/api/v1/history") return response(ledger().page());
    if (url === "/api/v1/names") return response(names());
    if (url === "/api/v1/auth/logout") return response({ ok: true });
    return response({}, 404);
  };
  let completed = [];
  const client = new DashboardClient({
    fetch: fetcher,
    wall: () => 1000,
    monotonic: () => 1000,
    visible: () => true,
    setTimer: () => 1,
    clearTimer: () => {},
    change: () => {},
    clear: () => {},
    loginComplete: ok => completed.push(ok),
    sessionStorage: () => storage,
    allowCookieRestore: true
  });
  await client.restore(claimSecret);
  assert.equal(client.active, true);
  assert.deepEqual(completed, [true]);
  const snapReq = requests.find(r => r.url === "/api/v1/snapshot");
  assert.equal(snapReq.options.credentials, "same-origin");
  assert.equal(snapReq.options.headers.Authorization, undefined);
  assert.equal(snapReq.options.headers["X-AID-Session"], sessionKey);

  client.pageHidden();
  assert.equal(client.active, false);
  await client.restore();
  assert.equal(client.active, true);

  await client.logout();
  const logoutReq = requests.find(r => r.url === "/api/v1/auth/logout");
  assert.ok(logoutReq, "expected logout request to revoke session cookie");
  assert.equal(logoutReq.options.method, "POST");
  assert.equal(logoutReq.options.credentials, "same-origin");
  assert.equal(logoutReq.options.headers["X-AID-Session"], sessionKey);
});

test("silent cookie restore stays on login sheet with no error when unauthenticated", async () => {
  const client = new DashboardClient({
    fetch: async () => response({ error: "unauthorized" }, 401),
    wall: () => 1000,
    monotonic: () => 1000,
    visible: () => true,
    setTimer: () => 1,
    clearTimer: () => {},
    change: () => {},
    clear: () => {},
    loginComplete: () => { throw new Error("should not call loginComplete on silent unauthenticated restore"); },
    sessionStorage: () => tabStorage(),
    allowCookieRestore: true
  });
  await client.restore();
  assert.equal(client.active, false);
  assert.equal(client.error, "");
});

const NO_HISTORY = { view: null, notice: "", failed: false, receivedAt: null, pending: false, settled: false };
const refreshed = (delta = 0) => ({ view: null, notice: "", failed: false, receivedAt: stamp(delta), pending: false, settled: true });
const span = h => [held(h).length, held(h)[0], held(h).at(-1)];
test("login reads retained history without a cursor through its own bounded request", async () => {
  const h = harness();
  assert.deepEqual(h.client.state().history, NO_HISTORY);
  await h.client.login(" synthetic-token ");
  await flush();
  assert.equal(h.historyRequests.length, 1);
  const request = h.historyRequests[0];
  assert.equal(request.url, "/api/v1/history");
  assert.equal(request.options.method, "GET");
  assert.equal(request.options.headers.Authorization, "Bearer synthetic-token");
  assert.equal(request.options.credentials, "omit");
  assert.equal(request.options.redirect, "error");
  assert.equal(request.options.cache, "no-store");
  const state = h.changes.at(-1);
  assert.equal(state.history.view, h.client.history);
  assert.deepEqual(held(h), [1, 2, 3, 4]);
  assert.deepEqual({ ...state.history.view, entries: null }, {
    hostId: "synthetic-host", mode: "fixture", available: true, reason: null, ledgerId: LEDGER,
    sequence: 4, retainedFrom: 1, dropped: 0, entryCount: 4, entries: null
  });
  assert.deepEqual({ ...state.history, view: null }, refreshed());
  assert.equal(JSON.stringify(h.changes).includes("synthetic-token"), false);
  // Only the poll is left waiting.
  assert.equal(h.timers.size, 1);
  h.client.logout();
});
test("the history cursor is the highest held sequence, then the envelope sequence, and none without a usable view", async () => {
  const book = ledger(range(1, 4));
  const h = harness(undefined, undefined, book.fetch);
  const refresh = async () => { h.client.requestHistory(); await flush(); };
  await h.client.login("synthetic-token");
  await flush();
  book.sequences = range(1, 6);
  await refresh();
  assert.deepEqual(held(h), range(1, 6));
  // The collector's view is empty: nothing is held and its sequence is the cursor.
  book.sequences = [];
  book.extra = { sequence: 9 };
  await refresh();
  assert.deepEqual(held(h), []);
  assert.equal(h.client.history.sequence, 9);
  book.sequences = [10, 11];
  book.extra = {};
  await refresh();
  assert.deepEqual(held(h), [10, 11]);
  // An unavailable history replaces the view, and the next request has no cursor.
  book.sequences = [];
  book.extra = { available: false, reason: "write-failed", ledgerId: null };
  await refresh();
  assert.deepEqual({ ...h.client.history }, {
    hostId: "synthetic-host", mode: "fixture", available: false, reason: "write-failed", ledgerId: null,
    sequence: 0, retainedFrom: null, dropped: 0, entryCount: 0, entries: []
  });
  assert.deepEqual({ ...h.client.state().history, view: null }, refreshed());
  book.sequences = [10, 11, 12];
  book.extra = {};
  await refresh();
  assert.deepEqual(held(h), [10, 11, 12]);
  assert.deepEqual(cursors(h), ["", "?after=4", "?after=6", "?after=9", "?after=11", ""]);
  h.client.logout();
});
test("every sixth successful poll refreshes history; failed polls do not count", async () => {
  let calls = 0;
  const h = harness(async () => ++calls === 4 ? response({}, 503) : response(snapshot()));
  await h.client.login("synthetic-token");
  await h.advance(30000);
  assert.equal(h.requests.length, 7);
  assert.equal(h.historyRequests.length, 1);
  await h.advance(5000);
  assert.deepEqual(cursors(h), ["", "?after=4"]);
  await h.advance(25000);
  assert.equal(h.historyRequests.length, 2);
  await h.advance(5000);
  assert.deepEqual(cursors(h), ["", "?after=4", "?after=4"]);
  assert.equal(h.client.uncertain, false);
  h.client.logout();
});
test("history is requested when the page asks, on return to visibility and on a collector restart", async () => {
  let next = snapshot();
  const h = harness(async () => response(next));
  h.client.requestHistory();
  assert.equal(h.historyRequests.length, 0);
  await h.client.login("synthetic-token");
  await flush();
  // A trigger that meets a run in flight is dropped.
  h.client.requestHistory();
  h.client.requestHistory();
  assert.equal(h.historyRequests.length, 2);
  assert.equal(h.client.state().history.pending, true);
  await flush();
  assert.equal(h.client.state().history.pending, false);
  h.setVisible(false);
  h.client.requestHistory();
  assert.equal(h.historyRequests.length, 2);
  h.setVisible(true);
  assert.equal(h.historyRequests.length, 3);
  await flush();
  next = snapshot(5000);
  next.collectorInstance = "restarted-instance";
  await h.advance(5000);
  assert.equal(h.changes.some(state => state.restart), true);
  assert.deepEqual(cursors(h), ["", "?after=4", "?after=4", "?after=4"]);
  h.client.logout();
});
test("a history run notifies once when it takes its slot, whatever triggered it", async () => {
  const book = ledger(range(1, 4));
  const h = harness(undefined, undefined, book.fetch);
  await h.client.login("synthetic-token");
  await flush();
  // A run of three rounds: one notification for the slot and one for its end.
  book.sequences = range(1, 2500);
  let count = h.changes.length;
  h.client.requestHistory();
  assert.equal(h.changes.length, count + 1);
  assert.equal(h.changes.at(-1).history.pending, true);
  // A dropped trigger takes no slot and says nothing.
  h.client.requestHistory();
  assert.equal(h.changes.length, count + 1);
  await flush();
  assert.deepEqual(cursors(h).slice(1), ["?after=4", "?after=1004", "?after=2004"]);
  assert.equal(h.changes.length, count + 2);
  assert.deepEqual({ ...h.changes.at(-1).history, view: null }, refreshed());
  h.setVisible(false);
  h.setVisible(true);
  assert.equal(h.changes.at(-1).history.pending, true);
  await flush();
  assert.equal(h.changes.at(-1).history.pending, false);
  // The read on return was the first of six successful polls.
  count = h.changes.length;
  await h.advance(20000);
  assert.equal(h.historyRequests.length, 5);
  assert.equal(h.changes.slice(count).some(state => state.history.pending), false);
  count = h.changes.length;
  await h.advance(5000);
  assert.equal(h.historyRequests.length, 6);
  assert.equal(h.changes.slice(count).some(state => state.history.pending), true);
  assert.equal(h.changes.at(-1).history.pending, false);
  h.client.logout();
});
test("a history request of the page is sent after the next successful poll, never with the poll whose render asked", async () => {
  const h = harness();
  h.client.requestHistoryAfterPoll();
  await h.client.login("synthetic-token");
  await flush();
  assert.deepEqual(cursors(h), [""]);
  // Asked between two polls: nothing is sent until the next poll succeeds.
  h.client.requestHistoryAfterPoll();
  await h.advance(4999);
  assert.equal(h.historyRequests.length, 1);
  // The render of that poll asks again, as a change seen there does. The poll
  // is still busy when it notifies its snapshot.
  let ask = true;
  h.hooks.change = state => { if (ask && state.busy) { ask = false; h.client.requestHistoryAfterPoll(); } };
  await h.advance(1);
  assert.equal(ask, false);
  assert.deepEqual(cursors(h), ["", "?after=4"]);
  await h.advance(4999);
  assert.equal(h.historyRequests.length, 2);
  await h.advance(1);
  assert.deepEqual(cursors(h), ["", "?after=4", "?after=4"]);
  // Both requests are spent: the third poll sends none.
  await h.advance(5000);
  assert.equal(h.requests.length, 4);
  assert.equal(h.historyRequests.length, 3);
  h.client.logout();
});
test("a history request from the render of a login is sent after the first follow-up poll", async () => {
  const h = harness();
  let ask = true;
  h.hooks.change = state => { if (ask && state.active) { ask = false; h.client.requestHistoryAfterPoll(); } };
  await h.client.login("synthetic-token");
  await flush();
  assert.equal(ask, false);
  assert.deepEqual(cursors(h), [""]);
  await h.advance(5000);
  assert.deepEqual(cursors(h), ["", "?after=4"]);
  await h.advance(5000);
  assert.equal(h.historyRequests.length, 2);
  h.client.logout();
});
test("a history request of the page that meets a run in flight is sent on the poll after the run ended", async () => {
  const page = deferred();
  const book = ledger(range(1, 4));
  let hold = false;
  const h = harness(undefined, undefined, url => hold ? page.promise : book.fetch(url));
  await h.client.login("synthetic-token");
  await flush();
  h.client.requestHistoryAfterPoll();
  await h.advance(2000);
  // A run takes the slot before the poll and is still unanswered when the poll succeeds.
  hold = true;
  h.client.requestHistory();
  hold = false;
  await h.advance(3000);
  assert.equal(h.requests.length, 2);
  assert.equal(h.historyRequests.length, 2);
  assert.equal(h.client.state().history.pending, true);
  // The end of the run sends nothing: the request waits for the following poll.
  page.resolve(book.fetch(h.historyRequests[1].url));
  await flush();
  assert.equal(h.client.state().history.pending, false);
  await h.advance(4999);
  assert.equal(h.historyRequests.length, 2);
  await h.advance(1);
  assert.deepEqual(cursors(h), ["", "?after=4", "?after=4"]);
  await h.advance(5000);
  assert.equal(h.requests.length, 4);
  assert.equal(h.historyRequests.length, 3);
  h.client.logout();
});
test("a request of the page made before logout or pagehide does not add a fetch to the next login", async () => {
  // The clears in #clearHistory are hygiene: a request that survived would be
  // absorbed by the login's own fetch, so this pins the observable outcome only.
  for (const action of ["logout", "pageHidden"]) {
    const h = harness();
    await h.client.login("synthetic-token");
    await flush();
    h.client.requestHistoryAfterPoll();
    h.client[action]();
    await h.client.login("synthetic-token");
    await flush();
    // The fetch of the new login is the only one; its first poll sends none.
    assert.deepEqual(cursors(h), ["", ""]);
    await h.advance(5000);
    assert.equal(h.requests.length, 3);
    assert.equal(h.historyRequests.length, 2);
    h.client.logout();
  }
});
test("a collector restart supersedes a history run in flight", async () => {
  let next = snapshot();
  const book = ledger(range(1, 4));
  const pending = deferred();
  let hold = false;
  const h = harness(async () => response(next), undefined, url => hold ? pending.promise : book.fetch(url));
  await h.client.login("synthetic-token");
  await h.advance(4000);
  hold = true;
  h.client.requestHistory();
  hold = false;
  next = snapshot(5000);
  next.collectorInstance = "restarted-instance";
  book.sequences = range(1, 8);
  await h.advance(1000);
  assert.equal(h.historyRequests[1].options.signal.aborted, true);
  assert.deepEqual(cursors(h), ["", "?after=4", "?after=4"]);
  assert.deepEqual(held(h), range(1, 8));
  pending.resolve(response(history(range(1, 4))));
  await flush();
  assert.deepEqual(held(h), range(1, 8));
  assert.deepEqual({ ...h.client.state().history, view: null }, refreshed(5000));
  h.client.logout();
  assert.equal(h.timers.size, 0);
});
test("history requests and snapshot polls do not wait for each other", async () => {
  const poll = deferred(), page = deferred();
  const book = ledger(range(1, 4));
  let calls = 0, pages = 0;
  const h = harness(() => ++calls === 1 ? Promise.resolve(response(snapshot())) : poll.promise, undefined, url => ++pages === 2 ? page.promise : book.fetch(url));
  await h.client.login("synthetic-token");
  await h.advance(4000);
  h.client.requestHistory();
  await h.advance(1000);
  assert.equal(h.requests.length, 2);
  assert.equal(h.client.busy, true);
  assert.equal(h.client.state().history.pending, true);
  // History is answered while the poll is still in flight, and may be asked again.
  book.sequences = range(1, 6);
  page.resolve(book.fetch(h.historyRequests[1].url));
  await flush();
  assert.deepEqual(held(h), range(1, 6));
  assert.equal(h.client.busy, true);
  h.client.requestHistory();
  assert.equal(h.historyRequests.length, 3);
  await flush();
  assert.equal(h.client.state().history.pending, false);
  assert.equal(h.client.busy, true);
  h.client.logout();
});
test("history failures leave the snapshot session, its certainty and its failure budget untouched", async () => {
  const book = ledger(range(1, 4));
  let failure = null;
  const h = harness(undefined, undefined, url => failure ? failure() : book.fetch(url));
  await h.client.login("synthetic-token");
  await flush();
  const accepted = h.client.snapshot, view = h.client.history;
  const failures = [
    async () => response({ error: "response-limit" }, 503),
    async () => response({ error: "unexpected-host" }, 403),
    async () => response({ error: "bad-cursor" }, 400),
    async () => { throw Error("private-network-message"); },
    () => { throw Error("private-synchronous-message"); },
    async () => ({ status: 200, ok: true, json: async () => { throw new SyntaxError("private-json"); } }),
    async () => response({}),
    async () => response(history(range(1, 4), { entryCount: 3 })),
    async () => response(snapshot())
  ];
  h.jump(1000, 1000);
  // Eighteen failures in a row pass the twelve the snapshot session allows.
  for (failure of [...failures, ...failures]) {
    h.client.requestHistory();
    await flush();
    const state = h.client.state();
    assert.deepEqual({ ...state.history, view: null }, { ...refreshed(), failed: true });
    assert.equal(state.history.view, view);
    assert.equal(state.snapshot, accepted);
    assert.equal(state.active, true);
    assert.equal(state.uncertain, false);
    assert.equal(state.message, "");
    assert.equal(state.error, "");
    assert.equal(state.receivedAt, stamp(0));
  }
  assert.equal(h.historyRequests.length, 19);
  assert.equal(JSON.stringify(h.changes).includes("private-"), false);
  failure = null;
  h.client.requestHistory();
  await flush();
  assert.deepEqual({ ...h.client.state().history, view: null }, refreshed(1000));
  h.client.logout();
});
test("a successful history refresh neither restores certainty nor resets the snapshot failure budget", async () => {
  let calls = 0;
  const h = harness(async () => ++calls === 1 ? response(snapshot()) : response({}, 503));
  await h.client.login("synthetic-token");
  await h.advance(55000);
  assert.equal(h.client.active, true);
  assert.equal(h.client.uncertain, true);
  h.client.requestHistory();
  await flush();
  assert.equal(h.historyRequests.length, 2);
  assert.deepEqual({ ...h.client.state().history, view: null }, refreshed(55000));
  assert.equal(h.client.uncertain, true);
  assert.match(h.client.message, /AID's data could not be read/);
  await h.advance(5000);
  assert.equal(h.client.active, false);
  assert.match(h.client.error, /^The connection to AID ended after repeated failed updates\. Reload this page to reconnect$/);
  assert.deepEqual(h.client.state().history, NO_HISTORY);
});
test("a 401 on the history route ends the session as a snapshot 401 does", async () => {
  const storage = tabStorage();
  const book = ledger();
  let rejected = false;
  const h = harness(undefined, () => storage, url => rejected ? Promise.resolve(response({ error: "unauthorized" }, 401)) : book.fetch(url));
  await h.client.login("synthetic-token", { remember: true });
  await flush();
  assert.equal(storage.getItem(TOKEN_KEY), "synthetic-token");
  rejected = true;
  h.client.requestHistory();
  await flush();
  assert.equal(h.client.active, false);
  assert.equal(h.client.snapshot, null);
  assert.equal(h.client.error, "Session ended. Log in again");
  assert.deepEqual(h.clears.at(-1), { message: "Session ended. Log in again", focus: true, announce: true, forget: true });
  assert.deepEqual(h.completions, [true, false]);
  assert.deepEqual(h.changes.at(-1).history, NO_HISTORY);
  assert.equal(storage.getItem(TOKEN_KEY), null);
  assert.equal(h.timers.size, 0);
});
test("a history request times out after four seconds and a late answer is not accepted", async () => {
  const late = deferred();
  const book = ledger();
  let pages = 0;
  const h = harness(undefined, undefined, (url, options) => {
    if (++pages === 1) return new Promise((_resolve, reject) => options.signal.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")), { once: true }));
    return pages === 2 ? late.promise : book.fetch(url);
  });
  await h.client.login("synthetic-token");
  await h.advance(3999);
  assert.deepEqual(h.client.state().history, { ...NO_HISTORY, pending: true });
  await h.advance(1);
  assert.equal(h.historyRequests[0].options.signal.aborted, true);
  assert.deepEqual(h.client.state().history, { ...NO_HISTORY, failed: true });
  assert.equal(h.client.uncertain, false);
  assert.equal(h.client.busy, false);
  await h.advance(1000);
  assert.equal(h.requests.length, 2);
  assert.equal(h.client.uncertain, false);
  // A fetch that ignores its abort and answers after the deadline changes nothing.
  h.client.requestHistory();
  await h.advance(4000);
  assert.equal(h.historyRequests[1].options.signal.aborted, true);
  late.resolve(response(history()));
  await flush();
  assert.deepEqual(h.client.state().history, { ...NO_HISTORY, failed: true });
  h.client.requestHistory();
  await flush();
  assert.deepEqual(held(h), [1, 2, 3, 4]);
  assert.deepEqual({ ...h.client.state().history, view: null }, refreshed(9000));
  h.client.logout();
});
test("logout and pagehide abort a history request, ignore its late answer and clear the view", async () => {
  for (const action of ["logout", "pageHidden"]) {
    const pending = deferred();
    const book = ledger();
    let hold = false;
    const h = harness(undefined, undefined, url => hold ? pending.promise : book.fetch(url));
    await h.client.login("synthetic-token");
    await flush();
    assert.deepEqual(held(h), [1, 2, 3, 4]);
    hold = true;
    h.client.requestHistory();
    h.client[action]();
    assert.equal(h.historyRequests[1].options.signal.aborted, true);
    assert.equal(h.timers.size, 0);
    assert.deepEqual(h.changes.at(-1).history, NO_HISTORY);
    pending.resolve(response(history(range(1, 9))));
    await flush();
    assert.equal(h.client.active, false);
    assert.deepEqual(h.client.state().history, NO_HISTORY);
  }
});
test("a hidden page aborts its history request and keeps the view; the return refreshes it", async () => {
  const pending = deferred();
  const book = ledger();
  let hold = false;
  const h = harness(undefined, undefined, url => hold ? pending.promise : book.fetch(url));
  await h.client.login("synthetic-token");
  await flush();
  hold = true;
  h.client.requestHistory();
  h.setVisible(false);
  hold = false;
  assert.equal(h.historyRequests[1].options.signal.aborted, true);
  assert.equal(h.timers.size, 0);
  book.sequences = range(1, 6);
  pending.resolve(book.fetch(h.historyRequests[1].url));
  await flush();
  assert.deepEqual(held(h), [1, 2, 3, 4]);
  assert.deepEqual({ ...h.client.state().history, view: null }, refreshed());
  h.setVisible(true);
  await flush();
  assert.deepEqual(cursors(h), ["", "?after=4", "?after=4"]);
  assert.deepEqual(held(h), range(1, 6));
  h.client.logout();
});
test("a late history answer of a prior session cannot reach a new session", async () => {
  const old = deferred();
  const book = ledger(range(1, 4), { ledgerId: "f".repeat(32) });
  let pages = 0;
  const h = harness(undefined, undefined, url => ++pages === 1 ? old.promise : book.fetch(url));
  await h.client.login("old-synthetic-token");
  h.client.logout();
  assert.equal(h.historyRequests[0].options.signal.aborted, true);
  await h.client.login("new-synthetic-token");
  await flush();
  old.resolve(response(history(range(1, 9))));
  await flush();
  assert.equal(h.client.history.ledgerId, "f".repeat(32));
  assert.deepEqual(held(h), [1, 2, 3, 4]);
  assert.equal(h.historyRequests[1].options.headers.Authorization, "Bearer new-synthetic-token");
  h.client.logout();
});
test("an unknown history version, a foreign host or mode and a sequence regression keep the last good view with a notice", async () => {
  const book = ledger(range(1, 4));
  const h = harness(undefined, undefined, book.fetch);
  await h.client.login("synthetic-token");
  await flush();
  const view = h.client.history;
  for (const [extra, notice] of [
    [{ historySchemaVersion: "2" }, /updated; reload this page/],
    [{ hostId: "another-host" }, /another AID installation/],
    [{ mode: "live" }, /another AID installation/],
    [{ sequence: 3 }, /older than the entries shown/]
  ]) {
    book.extra = extra;
    h.client.requestHistory();
    await flush();
    const state = h.client.state();
    assert.equal(state.history.view, view);
    assert.match(state.history.notice, notice);
    assert.deepEqual({ ...state.history, view: null, notice: "" }, { ...refreshed(), failed: true });
    assert.equal(state.uncertain, false);
    assert.equal(state.active, true);
  }
  // The next accepted page clears the notice.
  book.extra = {};
  book.sequences = range(1, 5);
  h.client.requestHistory();
  await flush();
  assert.deepEqual({ ...h.client.state().history, view: null }, refreshed());
  assert.deepEqual(held(h), range(1, 5));
  h.client.logout();
});
test("a changed ledger or a lower retainedFrom resets the view and refetches without a cursor", async () => {
  const book = ledger(range(10, 14));
  let outage = false;
  const h = harness(undefined, undefined, url => outage && url === "/api/v1/history" ? Promise.resolve(response({}, 503)) : book.fetch(url));
  const refresh = async () => { h.client.requestHistory(); await flush(); };
  await h.client.login("synthetic-token");
  await flush();
  // Entries returned to the collector's view below the ones held.
  book.sequences = range(5, 16);
  await refresh();
  assert.deepEqual(cursors(h), ["", "?after=14", ""]);
  assert.deepEqual(held(h), range(5, 16));
  assert.equal(h.client.history.retainedFrom, 5);
  // A new ledger starts its own sequences, which is a reset and no regression.
  book.sequences = [1, 2];
  book.extra = { ledgerId: "f".repeat(32) };
  await refresh();
  assert.deepEqual(cursors(h).slice(3), ["?after=16", ""]);
  assert.equal(h.client.history.ledgerId, "f".repeat(32));
  assert.deepEqual(held(h), [1, 2]);
  assert.deepEqual({ ...h.client.state().history, view: null }, refreshed());
  // The view is reset even when the refetch fails. The next trigger reads it again.
  book.extra = { ledgerId: "e".repeat(32) };
  outage = true;
  await refresh();
  assert.deepEqual(cursors(h).slice(5), ["?after=2", ""]);
  assert.deepEqual(h.client.state().history, { ...NO_HISTORY, failed: true, settled: true });
  outage = false;
  await refresh();
  assert.deepEqual(cursors(h).slice(7), [""]);
  assert.equal(h.client.history.ledgerId, "e".repeat(32));
  assert.deepEqual(held(h), [1, 2]);
  h.client.logout();
});
test("an empty held view resets when a page retains entries at or below its sequence", async () => {
  for (const first of [9, 7]) {
    const book = ledger([], { sequence: 9 });
    const h = harness(undefined, undefined, book.fetch);
    await h.client.login("synthetic-token");
    await flush();
    assert.deepEqual(held(h), []);
    assert.equal(h.client.history.sequence, 9);
    assert.equal(h.client.history.retainedFrom, null);
    // The collector's view holds entries again that the empty view never read.
    book.sequences = range(first, 11);
    book.extra = {};
    h.client.requestHistory();
    await flush();
    assert.deepEqual(cursors(h), ["", "?after=9", ""]);
    assert.deepEqual(held(h), range(first, 11));
    assert.equal(h.client.history.retainedFrom, first);
    assert.deepEqual({ ...h.client.state().history, view: null }, refreshed());
    h.client.logout();
  }
  // Entries above the sequence are ordinary growth and reset nothing.
  const book = ledger([], { sequence: 9 });
  const h = harness(undefined, undefined, book.fetch);
  await h.client.login("synthetic-token");
  await flush();
  book.sequences = [10, 11];
  book.extra = {};
  h.client.requestHistory();
  await flush();
  assert.deepEqual(cursors(h), ["", "?after=9"]);
  assert.deepEqual(held(h), [10, 11]);
  h.client.logout();
});
test("a changed ledger on the fifth round leaves no view, and the next trigger sends no cursor", async () => {
  const book = ledger(range(1, 4));
  let pages = 0;
  const h = harness(undefined, undefined, url => {
    // The ledger is replaced before the fifth request of the second trigger.
    if (++pages === 6) { book.sequences = [1, 2]; book.extra = { ledgerId: "f".repeat(32) }; }
    return book.fetch(url);
  });
  await h.client.login("synthetic-token");
  await flush();
  book.sequences = range(1, 5000);
  h.client.requestHistory();
  await flush();
  assert.deepEqual(cursors(h).slice(1), ["?after=4", "?after=1004", "?after=2004", "?after=3004", "?after=4004"]);
  assert.equal(h.client.history, null);
  assert.deepEqual(h.client.state().history, { ...NO_HISTORY, failed: true, settled: true });
  assert.deepEqual(h.changes.at(-1).history, { ...NO_HISTORY, failed: true, settled: true });
  h.client.requestHistory();
  await flush();
  assert.deepEqual(cursors(h).slice(6), [""]);
  assert.equal(h.client.history.ledgerId, "f".repeat(32));
  assert.deepEqual(held(h), [1, 2]);
  assert.deepEqual({ ...h.client.state().history, view: null }, refreshed());
  h.client.logout();
});
test("paging continues while a page is full or truncated, for at most five requests per trigger", async () => {
  const book = ledger(range(1, 2500));
  const h = harness(undefined, undefined, book.fetch);
  const refresh = async () => { h.client.requestHistory(); await flush(); };
  await h.client.login("synthetic-token");
  await flush();
  // The newest page is full, so one more request follows; its page ends the run.
  assert.deepEqual(cursors(h), ["", "?after=2500"]);
  assert.deepEqual(span(h), [1000, 1501, 2500]);
  book.sequences = range(1, 4700);
  await refresh();
  assert.deepEqual(cursors(h).slice(2), ["?after=2500", "?after=3500", "?after=4500"]);
  assert.deepEqual(span(h), [3200, 1501, 4700]);
  // Five full pages end the trigger. The next one continues where it stopped.
  book.sequences = range(4401, 9900);
  await refresh();
  assert.deepEqual(cursors(h).slice(5), ["?after=4700", "?after=5700", "?after=6700", "?after=7700", "?after=8700"]);
  assert.deepEqual(span(h), [5300, 4401, 9700]);
  assert.deepEqual({ ...h.client.state().history, view: null }, refreshed());
  await refresh();
  assert.deepEqual(cursors(h).slice(10), ["?after=9700"]);
  assert.deepEqual(span(h), [5500, 4401, 9900]);
  h.client.logout();
});
test("a truncated page continues after its last entry; one without entries ends the run", async () => {
  const book = ledger(range(1, 5));
  book.cut = 2;
  const h = harness(undefined, undefined, book.fetch);
  await h.client.login("synthetic-token");
  await flush();
  assert.deepEqual(cursors(h), ["", "?after=2", "?after=4"]);
  assert.deepEqual(held(h), range(1, 5));
  book.sequences = range(1, 8);
  book.cut = 0;
  h.client.requestHistory();
  await flush();
  assert.deepEqual(cursors(h).slice(3), ["?after=5"]);
  assert.deepEqual(held(h), range(1, 5));
  assert.equal(h.client.history.sequence, 8);
  assert.deepEqual({ ...h.client.state().history, view: null }, refreshed());
  h.client.logout();
});
test("the held view is merged by sequence, bounded to 5,500 entries and cut below retainedFrom", async () => {
  const book = ledger(range(1, 1000));
  const h = harness(undefined, undefined, book.fetch);
  const refresh = async () => { h.client.requestHistory(); await flush(); };
  await h.client.login("synthetic-token");
  await flush();
  book.sequences = range(1, 5000);
  await refresh();
  assert.deepEqual(span(h), [5000, 1, 5000]);
  // The collector still holds its oldest entries and added 1,500 behind a hole.
  book.sequences = [...range(1, 4000), ...range(6001, 7500)];
  await refresh();
  assert.deepEqual(span(h), [5500, 1001, 7500]);
  assert.ok(held(h).every((sequence, index, all) => index === 0 || sequence > all[index - 1]));
  // A compaction moved retainedFrom up.
  book.sequences = range(6501, 7600);
  await refresh();
  assert.deepEqual(span(h), [1100, 6501, 7600]);
  assert.equal(h.client.history.retainedFrom, 6501);
  assert.equal(h.client.history.entryCount, 1100);
  h.client.logout();
});
test("entries excluded by age from the middle of the collector's range leave the held view through a cursor-less refetch", async () => {
  // The collector's view leaves out every entry recorded more than seven days
  // before the entry with the highest sequence, wherever it lies in the range.
  const DAY = 24 * 60 * 60 * 1000;
  const recorded = new Map();
  const book = ledger([]);
  const record = (sequence, delta) => {
    recorded.set(sequence, delta);
    book.sequences = [...recorded.keys()].filter(key => recorded.get(key) >= delta - 7 * DAY);
  };
  const h = harness(undefined, undefined, async url => {
    const body = await (await book.fetch(url)).json();
    for (const entry of body.entries) entry.recordedAt = stamp(recorded.get(entry.sequence));
    return response(body);
  });
  // A forward clock step dates entry 1 eight days ahead. The clock is then set
  // back, and nothing lies behind the cutoff of entry 3.
  record(1, 8 * DAY);
  record(2, 0);
  record(3, 1000);
  assert.deepEqual(book.sequences, [1, 2, 3]);
  await h.client.login("synthetic-token");
  await flush();
  assert.deepEqual(held(h), [1, 2, 3]);
  // The clock steps forward again: entries 2 and 3 fall behind the cutoff of
  // entry 4 and entry 1 does not, so retainedFrom stays where it was.
  record(4, 8 * DAY + 2000);
  assert.deepEqual(book.sequences, [1, 4]);
  h.client.requestHistory();
  await flush();
  // The cursor's page made four held entries against a count of two.
  assert.deepEqual(cursors(h), ["", "?after=3", ""]);
  assert.deepEqual(held(h), [1, 4]);
  assert.deepEqual({ ...h.client.history, entries: null }, {
    hostId: "synthetic-host", mode: "fixture", available: true, reason: null, ledgerId: LEDGER,
    sequence: 4, retainedFrom: 1, dropped: 0, entryCount: 2, entries: null
  });
  assert.deepEqual({ ...h.client.state().history, view: null }, refreshed());
  // The merged view of four never reached the page.
  assert.equal(h.changes.some(state => state.history.view && state.history.view.entries.length > state.history.view.entryCount), false);
  h.client.logout();
});
test("a restart that coalesced entries away replaces a view that holds more than the collector counts", async () => {
  let next = snapshot();
  const book = ledger(range(1, 10));
  const h = harness(async () => response(next), undefined, book.fetch);
  await h.client.login("synthetic-token");
  await flush();
  // The collector restarted inside the coalescing window: the trailing run 7
  // to 10 left its ledger and the new markers took sequences never used before.
  next = snapshot(5000);
  next.collectorInstance = "restarted-instance";
  book.sequences = [...range(1, 6), ...range(11, 14)];
  await h.advance(5000);
  // Fourteen merged entries against a count of ten: the view is read again.
  assert.deepEqual(cursors(h), ["", "?after=10", ""]);
  assert.deepEqual(held(h), [...range(1, 6), ...range(11, 14)]);
  assert.equal(h.client.history.entryCount, 10);
  assert.equal(h.client.history.ledgerId, LEDGER);
  assert.deepEqual({ ...h.client.state().history, view: null }, refreshed(5000));
  h.client.logout();
});
test("a capped tab keeps coalesced entries its count does not expose until the next reset", async () => {
  let next = snapshot();
  const book = ledger(range(1, 2000));
  const h = harness(async () => response(next), undefined, book.fetch);
  await h.client.login("synthetic-token");
  await flush();
  assert.deepEqual(span(h), [1000, 1001, 2000]);
  // The trailing run 1997 to 2000 was coalesced away. The tab holds half of
  // the collector's view, so its 1,004 entries stay below the count.
  next = snapshot(5000);
  next.collectorInstance = "restarted-instance";
  book.sequences = [...range(1, 1996), ...range(2001, 2004)];
  await h.advance(5000);
  assert.deepEqual(cursors(h), ["", "?after=2000", "?after=2000"]);
  assert.deepEqual(span(h), [1004, 1001, 2004]);
  assert.equal(h.client.history.entryCount, 2000);
  book.extra = { ledgerId: "f".repeat(32) };
  h.client.requestHistory();
  await flush();
  assert.deepEqual(span(h), [1000, 1001, 2004]);
  h.client.logout();
});
test("a history request of the page waits for a successful poll: a failed poll in between sends none", async () => {
  let fail = false;
  const h = harness(async () => fail ? response({}, 503) : response(snapshot()));
  await h.client.login("synthetic-token");
  await flush();
  h.client.requestHistoryAfterPoll();
  fail = true;
  await h.advance(5000);
  assert.equal(h.requests.length, 2);
  assert.deepEqual(cursors(h), [""], "the failed poll sends no history request");
  fail = false;
  await h.advance(5000);
  assert.deepEqual(cursors(h), ["", "?after=4"], "the next successful poll does");
  h.client.logout();
});
test("a due history request that meets a run in flight on a restart poll is spent by the superseding run", async () => {
  let next = snapshot();
  const book = ledger(range(1, 4));
  const pending = deferred();
  let hold = false;
  const h = harness(async () => response(next), undefined, url => hold ? pending.promise : book.fetch(url));
  await h.client.login("synthetic-token");
  await h.advance(2000);
  h.client.requestHistoryAfterPoll();
  hold = true;
  h.client.requestHistory();
  hold = false;
  next = snapshot(5000);
  next.collectorInstance = "restarted-instance";
  book.sequences = range(1, 8);
  await h.advance(3000);
  // The restart's run supersedes the one in flight and is the only new run; the request is spent.
  assert.equal(h.historyRequests[1].options.signal.aborted, true);
  assert.deepEqual(cursors(h), ["", "?after=4", "?after=4"]);
  pending.resolve(response(history(range(1, 4))));
  await flush();
  await h.advance(5000);
  assert.equal(h.historyRequests.length, 3, "nothing further on the following poll");
  h.client.logout();
});
test("a due history request starts one run per successful poll, which pages when many entries are new", async () => {
  const book = ledger(range(1, 4));
  const h = harness(undefined, undefined, url => book.fetch(url));
  await h.client.login("synthetic-token");
  await flush();
  book.sequences = range(1, 1005);
  h.client.requestHistoryAfterPoll();
  await h.advance(5000);
  // One run: a full page after the held cursor, then the rest; nothing on the following poll.
  assert.deepEqual(cursors(h), ["", "?after=4", "?after=1004"]);
  await h.advance(5000);
  assert.equal(h.historyRequests.length, 3);
  h.client.logout();
});

// Saved names. A synthetic service stands behind the names routes: a read
// answers with the envelope it holds now, an edit with what the test decides.
function nameService(rows = [], extra = {}) {
  const service = { view: names(rows, extra) };
  service.get = async () => response(service.view);
  service.post = async () => response(service.view);
  service.fetch = (url, options) => options.method === "POST" ? service.post(url, options) : service.get(url, options);
  return service;
}
const namesHarness = (service, fetcher) => harness(fetcher, undefined, undefined, (url, options) => service.fetch(url, options));
const reads = h => h.namesRequests.filter(request => request.options.method === "GET");
const posts = h => h.namesRequests.filter(request => request.options.method === "POST");
const NO_NAMES = { view: null, problem: null, receivedAt: null, pending: false, busy: false };
const FIRST = savedName(1, "Nightly sync").nameId;
// The answer to an accepted edit is the envelope with its subject, the entry that edit wrote or removed, and the
// client's result names it. SAVED is the result for an edit of the first entry.
const edited = (view, subject = FIRST) => ({ ...view, subject });
const saved = subject => ({ outcome: "saved", code: null, subject });
const SAVED = saved(FIRST), UNKNOWN = { outcome: "unknown", code: null };
const renamed = (name, revision) => names([{ ...savedName(1, name), revision }]);

test("login reads saved names through its own bearer request, and every successful poll reads them again without overlap", async () => {
  const service = nameService([savedName(1, "Nightly sync")]);
  const h = namesHarness(service);
  assert.deepEqual(h.client.state().names, NO_NAMES);
  await h.client.login(" synthetic-token ");
  await flush();
  assert.equal(reads(h).length, 1);
  const request = reads(h)[0];
  assert.equal(request.url, "/api/v1/names");
  assert.equal(request.options.headers.Authorization, "Bearer synthetic-token");
  assert.deepEqual([request.options.credentials, request.options.redirect, request.options.cache], ["omit", "error", "no-store"]);
  assert.deepEqual({ ...h.client.state().names, view: null }, { ...NO_NAMES, receivedAt: stamp(0) });
  assert.equal(h.client.state().names.view, service.view);
  assert.equal(JSON.stringify(h.changes).includes("synthetic-token"), false);
  // Another browser's edit arrives with the next poll.
  service.view = names([savedName(1, "Nightly sync"), savedName(2, "Weekly report")]);
  await h.advance(5000);
  assert.equal(reads(h).length, 2);
  assert.deepEqual(h.client.names.names.map(row => row.name), ["Nightly sync", "Weekly report"]);
  // A read that has not answered holds the slot: neither the list opening nor anything else starts a second one.
  const slow = deferred();
  service.get = () => slow.promise;
  await h.advance(5000);
  assert.equal(reads(h).length, 3);
  assert.equal(h.client.state().names.pending, true);
  h.client.requestNames();
  h.client.requestNames();
  assert.equal(reads(h).length, 3);
  slow.resolve(response(service.view));
  await flush();
  assert.equal(h.client.state().names.pending, false);
  // The list asks for a read when it opens.
  service.get = async () => response(service.view);
  h.client.requestNames();
  assert.equal(reads(h).length, 4);
  await flush();
  h.client.logout();
});
test("names of another host, mode or collector, an older revision and a malformed envelope are not applied, and the snapshot stays certain", async () => {
  const service = nameService([savedName(1, "Old backup"), savedName(2, "Nightly sync")]);
  const h = namesHarness(service);
  await h.client.login("synthetic-token");
  await flush();
  const kept = h.client.names;
  assert.equal(kept, service.view);
  for (const [problem, view] of [
    ["identity", names([], { hostId: "another-host" })], ["identity", names([], { mode: "live" })],
    ["collector", names([savedName(1, "Other"), savedName(2, "Run"), savedName(3, "Names")], { resolvedAgainst: { collectorInstance: "another-run", generation: 1 } })],
    ["regression", names([savedName(1, "Nightly sync")])],
    ["invalid", { ...names(), token: "private-extra-member" }], ["schema", { ...names(), namesSchemaVersion: "3" }]
  ]) {
    service.view = view;
    await h.advance(5000);
    const state = h.client.state();
    assert.deepEqual([state.names.problem, state.names.view === kept], [problem, true]);
    assert.deepEqual([state.uncertain, state.active, state.message], [false, true, ""]);
  }
  // A read the service refused and one that never arrived are the same to the page: not refreshed.
  for (const get of [async () => response({ error: "response-limit" }, 503), async () => { throw Error("private-network-message"); }]) {
    service.get = get;
    await h.advance(5000);
    assert.deepEqual([h.client.state().names.problem, h.client.names === kept, h.client.uncertain], ["network", true, false]);
  }
  // A view that was not refreshed confirms nothing an edit could rest on: nothing is sent.
  assert.deepEqual(await h.client.removeName({ nameId: FIRST, ifRevision: 1 }), { outcome: "unavailable", code: null });
  assert.equal(posts(h).length, 0);
  service.get = async () => response(service.view);
  service.view = names([savedName(1, "Old backup"), savedName(2, "Nightly sync"), savedName(3, "New name")]);
  await h.advance(5000);
  assert.deepEqual([h.client.state().names.problem, h.client.names], [null, service.view]);
  for (const sentinel of ["private-extra-member", "private-network-message"]) {
    assert.equal(JSON.stringify(h.changes).includes(sentinel), false);
  }
  h.client.logout();
});
test("a names read that answers after logout or after its deadline is ignored; logout and page exit clear the names", async () => {
  const pending = deferred();
  const service = nameService([savedName(1, "Nightly sync")]);
  service.get = () => pending.promise;
  const h = namesHarness(service);
  await h.client.login("synthetic-token");
  assert.equal(reads(h).length, 1);
  h.client.logout();
  assert.equal(reads(h)[0].options.signal.aborted, true);
  assert.equal(h.timers.size, 0);
  pending.resolve(response(service.view));
  await flush();
  assert.deepEqual(h.client.state().names, NO_NAMES);
  // A new session reads again and holds the names until the page is left.
  service.get = async () => response(service.view);
  await h.client.login("synthetic-token");
  await flush();
  assert.equal(h.client.names, service.view);
  h.client.pageHidden();
  assert.deepEqual(h.client.state().names, NO_NAMES);
  assert.equal(h.timers.size, 0);
  // Four seconds without an answer end a read; what arrives later is not applied.
  await h.client.login("synthetic-token");
  await flush();
  const late = deferred();
  service.get = () => late.promise;
  await h.advance(5000);
  const read = reads(h).at(-1);
  await h.advance(3999);
  assert.equal(h.client.state().names.problem, null);
  await h.advance(1);
  assert.equal(read.options.signal.aborted, true);
  assert.deepEqual([h.client.state().names.problem, h.client.names, h.client.uncertain], ["network", service.view, false]);
  late.resolve(response(names([savedName(1, "Nightly sync"), savedName(2, "Arrived late")])));
  await flush();
  assert.deepEqual(h.client.names.names.map(row => row.name), ["Nightly sync"]);
  h.client.logout();
});
test("an edit is one bounded bearer POST; the accepted envelope is the saved state, and a read sent before it is ignored", async () => {
  const service = nameService([savedName(1, "Nightly sync")]);
  const h = namesHarness(service);
  await h.client.login("synthetic-token");
  await flush();
  // A read is in flight when the edit starts.
  const stale = deferred();
  service.get = () => stale.promise;
  await h.advance(5000);
  assert.equal(reads(h).length, 2);
  const answer = deferred();
  service.post = () => answer.promise;
  const edit = h.client.renameName({ nameId: FIRST, name: "Weekly sync", ifRevision: 1 });
  assert.equal(reads(h)[1].options.signal.aborted, true);
  assert.equal(h.client.state().names.busy, true);
  // While it is in flight no second edit is sent and no read starts.
  assert.deepEqual(await h.client.removeName({ nameId: FIRST, ifRevision: 1 }), { outcome: "busy", code: null });
  h.client.requestNames();
  assert.deepEqual([posts(h).length, reads(h).length], [1, 2]);
  const request = posts(h)[0];
  assert.equal(request.url, "/api/v1/names/save");
  assert.deepEqual(request.options.headers, { Authorization: "Bearer synthetic-token", "Content-Type": "application/json" });
  assert.deepEqual([request.options.method, request.options.credentials, request.options.redirect, request.options.cache], ["POST", "omit", "error", "no-store"]);
  assert.deepEqual(JSON.parse(request.options.body), { nameId: FIRST, name: "Weekly sync", ifRevision: 1 });
  // Until the service answers, the held names are the ones last read: no name is assumed saved.
  assert.equal(h.client.names.names[0].name, "Nightly sync");
  const accepted = renamed("Weekly sync", 2);
  answer.resolve(response(edited(accepted)));
  assert.deepEqual(await edit, SAVED);
  // The held view is the envelope of the answer, in the shape of a read: the subject is the result's, not the view's.
  assert.deepEqual([h.client.names, h.client.state().names.busy, h.client.state().names.problem], [accepted, false, null]);
  assert.equal(Object.hasOwn(h.client.names, "subject"), false);
  // The read sent before the edit answers late with the name the edit replaced.
  const heldAfterEdit = h.client.names;
  stale.resolve(response(service.view));
  await flush();
  assert.equal(h.client.names, heldAfterEdit);
  assert.equal(reads(h).length, 2, "an accepted edit needs no further read");
  // The other three edits, each with exactly its members. A create names the entry it made, a removal the entry it
  // removed, which its answer no longer lists, and a reassociation the entry it moved.
  const SECOND = savedName(3, "New name").nameId;
  const record = "a".repeat(64), binding = "b".repeat(64);
  service.post = async () => response(edited(names([...accepted.names, savedName(3, "New name")]), SECOND));
  assert.deepEqual(await h.client.saveName({ kind: "scheduled", recordId: record, expectedBinding: binding, name: "New name", ifRevision: 0, extra: "left out" }), saved(SECOND));
  service.post = async () => response(edited(names([savedName(3, "New name")], { revision: 4 })));
  assert.deepEqual(await h.client.removeName({ nameId: FIRST, ifRevision: 2 }), SAVED);
  assert.deepEqual(h.client.names.names.map(row => row.nameId), [SECOND]);
  service.post = async () => response(edited(names([{ ...savedName(3, "New name"), revision: 5 }]), SECOND));
  assert.deepEqual(await h.client.reassociateName({ nameId: SECOND, ifRevision: 3, recordId: record, expectedBinding: binding }), saved(SECOND));
  assert.deepEqual(posts(h).slice(1).map(sent => [sent.url, JSON.parse(sent.options.body)]), [
    ["/api/v1/names/save", { kind: "scheduled", recordId: record, expectedBinding: binding, name: "New name", ifRevision: 0 }],
    ["/api/v1/names/remove", { nameId: FIRST, ifRevision: 2 }],
    ["/api/v1/names/reassociate", { nameId: SECOND, ifRevision: 3, recordId: record, expectedBinding: binding }]
  ]);
  assert.equal(JSON.stringify(h.changes).includes("synthetic-token"), false);
  h.client.logout();
});
test("an edit answer confirms an edit only by its subject: the entry this page addressed, listed after a write and gone after a removal", async () => {
  const SECOND = savedName(2, "Other name").nameId, THIRD = savedName(3, "Third name").nameId;
  const both = names([savedName(1, "Nightly sync"), savedName(2, "Other name")]);
  const record = "a".repeat(64), binding = "b".repeat(64);
  const edits = {
    create: client => client.saveName({ kind: "scheduled", recordId: record, expectedBinding: binding, name: "Third name", ifRevision: 0 }),
    createSettings: client => client.saveProcessSettings({ recordId: record, expectedBinding: binding, name: "Third name", note: "", hidden: true, ifRevision: 0 }),
    rename: client => client.renameName({ nameId: FIRST, name: "Weekly sync", ifRevision: 1 }),
    replace: client => client.replaceProcessSettings({ nameId: FIRST, name: "Weekly sync", note: "", hidden: false, ifRevision: 1 }),
    reassociate: client => client.reassociateName({ nameId: FIRST, ifRevision: 1, recordId: record, expectedBinding: binding }),
    remove: client => client.removeName({ nameId: FIRST, ifRevision: 1 })
  };
  const written = names([{ ...savedName(1, "Weekly sync"), revision: 3 }, savedName(2, "Other name")]);
  const added = names([savedName(1, "Nightly sync"), savedName(2, "Other name"), savedName(3, "Third name")]);
  const removed = names([savedName(2, "Other name")], { revision: 3 });
  // An answer of the service the page was written for: the envelope without a subject. A page that knows the member
  // does not take it for confirmed, and a page that does not know the member refuses an answer that carries it.
  for (const [what, edit, answer] of [
    ["an answer without a subject", "rename", written],
    ["a subject that is no name ID", "rename", { ...written, subject: "first" }],
    ["a subject as a number", "rename", { ...written, subject: 1 }],
    ["subject as null", "rename", { ...written, subject: null }],
    ["a record ID as subject", "rename", { ...written, subject: "a".repeat(64) }],
    ["another member beside the subject", "rename", { ...edited(written), removed: false }],
    ["the subject of another entry for a rename", "rename", edited(written, SECOND)],
    ["the subject of another entry for a replacement", "replace", edited(written, SECOND)],
    ["the subject of another entry for a reassociation", "reassociate", edited(written, SECOND)],
    ["a subject that the answer does not list, for a rename", "rename", edited(removed)],
    ["a subject that the answer does not list, for a create", "create", edited(added, savedName(9, "Gone").nameId)],
    ["a subject that the answer does not list, for created settings", "createSettings", edited(both, THIRD)],
    ["the subject of another entry for a removal", "remove", edited(removed, SECOND)],
    ["a removal whose answer still lists the entry", "remove", edited(written)],
    ["a removal without a subject", "remove", removed],
    ["an edit answer of a store that takes no edit", "rename", edited({ ...written, reason: "durability-uncertain" })],
    ["an edit answer of another format", "rename", edited({ ...written, namesSchemaVersion: "3" })]
  ]) {
    const service = nameService(both.names);
    const h = namesHarness(service);
    await h.client.login("synthetic-token");
    await flush();
    const before = h.client.names;
    service.post = async () => response(answer);
    assert.deepEqual(await edits[edit](h.client), UNKNOWN, what);
    // Nothing of the answer is taken: the names are read again, and the page holds what the read shows.
    await flush();
    assert.deepEqual([reads(h).length, h.client.names, h.client.state().names.problem], [2, before, null], what);
    h.client.logout();
  }
  // The same answers with the right subject are the accepted ones.
  for (const [edit, answer, subject, listed] of [
    ["rename", edited(written), FIRST, true], ["replace", edited(written), FIRST, true], ["reassociate", edited(written), FIRST, true],
    ["create", edited(added, THIRD), THIRD, true], ["createSettings", edited(added, THIRD), THIRD, true], ["remove", edited(removed), FIRST, false]
  ]) {
    const service = nameService(both.names);
    const h = namesHarness(service);
    await h.client.login("synthetic-token");
    await flush();
    service.post = async () => response(answer);
    assert.deepEqual(await edits[edit](h.client), saved(subject), edit);
    assert.deepEqual([reads(h).length, h.client.names.names.some(row => row.nameId === subject), Object.hasOwn(h.client.names, "subject")], [1, listed, false], edit);
    h.client.logout();
  }
  // A read answer never carries a subject: one that does is outside the read's shape and is not shown.
  const service = nameService(both.names);
  const h = namesHarness(service);
  await h.client.login("synthetic-token");
  await flush();
  service.get = async () => response(edited(written));
  h.client.requestNames();
  await flush();
  assert.deepEqual([h.client.state().names.problem, h.client.names.names[0].name], ["invalid", "Nightly sync"]);
  h.client.logout();
});
test("a refused, failed or unconfirmed edit never becomes a saved name on the page: the service's names are read again", async () => {
  const service = nameService([savedName(1, "Nightly sync")]);
  const h = namesHarness(service);
  await h.client.login("synthetic-token");
  await flush();
  for (const [answer, outcome] of [
    [() => response({ error: "names-write-failed" }, 503), { outcome: "failed", code: "names-write-failed" }],
    // The store closes while the service shuts down: the envelope still looked editable.
    [() => response({ error: "names-unavailable" }, 503), { outcome: "failed", code: "names-unavailable" }],
    [() => response({ error: "name-invalid" }, 422), { outcome: "refused", code: "name-invalid" }],
    [() => response({ error: "target-named" }, 409), { outcome: "refused", code: "target-named" }],
    // A committed edit can still answer 503 when the names no longer fit a response.
    [() => response({ error: "response-limit" }, 503), UNKNOWN],
    [() => response({ error: "names-write-uncertain" }, 503), UNKNOWN],
    [() => { throw Error("private-network-message"); }, UNKNOWN],
    [() => response({ ...edited(renamed("Weekly sync", 2)), token: "private-extra-member" }), UNKNOWN],
    [() => response(edited(names([{ ...savedName(1, "Weekly sync"), revision: 2 }], { hostId: "another-host" }))), UNKNOWN],
    [() => ({ status: 200, ok: true, json: async () => { throw new SyntaxError("private-json"); } }), UNKNOWN]
  ]) {
    service.post = async () => answer();
    const before = reads(h).length;
    assert.deepEqual(await h.client.renameName({ nameId: FIRST, name: "Weekly sync", ifRevision: 1 }), outcome);
    await flush();
    assert.equal(reads(h).length, before + 1, "the names are read again");
    assert.deepEqual(h.client.names.names.map(row => row.name), ["Nightly sync"], "the earlier name is kept");
    assert.deepEqual([h.client.uncertain, h.client.active, h.client.state().names.busy], [false, true, false]);
  }
  // The edit was committed but its answer was not: the read after it, and nothing else, makes it the page's state.
  service.post = async () => {
    service.view = renamed("Weekly sync", 2);
    return response({ error: "response-limit" }, 503);
  };
  assert.deepEqual(await h.client.renameName({ nameId: FIRST, name: "Weekly sync", ifRevision: 1 }), UNKNOWN);
  await flush();
  assert.equal(h.client.names, service.view);
  for (const sentinel of ["private-extra-member", "private-network-message", "private-json"]) {
    assert.equal(JSON.stringify(h.changes).includes(sentinel), false);
  }
  h.client.logout();
});
test("a revision conflict reads the names again, and a deliberate retry on the revision then shown is accepted", async () => {
  const service = nameService([savedName(1, "Nightly sync")]);
  const h = namesHarness(service);
  await h.client.login("synthetic-token");
  await flush();
  // Another browser renamed the entry first.
  service.post = async () => {
    service.view = renamed("Renamed elsewhere", 5);
    return response({ error: "revision-conflict" }, 409);
  };
  assert.deepEqual(await h.client.renameName({ nameId: FIRST, name: "My draft", ifRevision: 1 }), { outcome: "conflict", code: "revision-conflict" });
  await flush();
  assert.deepEqual([h.client.names.names[0].name, h.client.names.names[0].revision, h.client.state().names.problem], ["Renamed elsewhere", 5, null]);
  // No retry is sent on the page's own initiative.
  assert.equal(posts(h).length, 1);
  service.post = async (_url, options) => {
    const body = JSON.parse(options.body);
    if (body.ifRevision !== 5) return response({ error: "revision-conflict" }, 409);
    service.view = renamed(body.name, 6);
    return response(edited(service.view));
  };
  assert.deepEqual(await h.client.renameName({ nameId: FIRST, name: "My draft", ifRevision: 5 }), SAVED);
  assert.deepEqual([h.client.names.names[0].name, h.client.names.revision], ["My draft", 6]);
  h.client.logout();
});
test("an edit needs a refreshed view of a store that takes edits and a snapshot still being received; otherwise nothing is sent", async () => {
  const edit = client => client.saveName({ kind: "scheduled", recordId: "a".repeat(64), expectedBinding: "b".repeat(64), name: "Name", ifRevision: 0 });
  const refusedHere = { outcome: "unavailable", code: null };
  for (const service of [
    nameService([savedName(1, "Nightly sync")], { reason: "durability-uncertain", persistent: true }),
    nameService([], { available: false, reason: "malformed", persistent: true })
  ]) {
    const h = namesHarness(service);
    await h.client.login("synthetic-token");
    await flush();
    assert.equal(h.client.names, service.view, "the names stay readable");
    assert.deepEqual(await edit(h.client), refusedHere);
    assert.equal(posts(h).length, 0);
    h.client.logout();
  }
  // Before the first read answered.
  const waiting = nameService();
  waiting.get = () => new Promise(() => {});
  const early = namesHarness(waiting);
  await early.client.login("synthetic-token");
  assert.deepEqual(await edit(early.client), refusedHere);
  early.client.logout();
  // While the page shows a retained snapshot.
  let offline = false;
  const service = nameService();
  const h = namesHarness(service, async () => { if (offline) throw Error("offline"); return response(snapshot()); });
  await h.client.login("synthetic-token");
  await flush();
  offline = true;
  await h.advance(5000);
  assert.equal(h.client.uncertain, true);
  assert.deepEqual(await edit(h.client), refusedHere);
  assert.equal(posts(h).length, 0);
  h.client.logout();
  // Without a session.
  assert.deepEqual(await edit(h.client), { outcome: "cancelled", code: null });
});
test("an edit without an answer in four seconds is unknown, and the end of a session takes a pending edit with it", async () => {
  const service = nameService([savedName(1, "Nightly sync")]);
  const h = namesHarness(service);
  await h.client.login("synthetic-token");
  await flush();
  const never = deferred();
  service.post = () => never.promise;
  const edit = h.client.removeName({ nameId: FIRST, ifRevision: 1 });
  await h.advance(3999);
  assert.equal(h.client.state().names.busy, true);
  await h.advance(1);
  assert.deepEqual(await edit, UNKNOWN);
  assert.equal(posts(h)[0].options.signal.aborted, true);
  await flush();
  assert.deepEqual([h.client.state().names.busy, h.client.names.names.length], [false, 1]);
  // Its late answer is no state of the page.
  never.resolve(response(names()));
  await flush();
  assert.equal(h.client.names.names.length, 1);
  // Logout while an edit is in flight.
  const open = deferred();
  service.post = () => open.promise;
  const second = h.client.removeName({ nameId: FIRST, ifRevision: 1 });
  h.client.logout();
  assert.deepEqual(await second, { outcome: "cancelled", code: null });
  assert.equal(posts(h)[1].options.signal.aborted, true);
  open.resolve(response(names()));
  await flush();
  assert.deepEqual(h.client.state().names, NO_NAMES);
  assert.equal(h.timers.size, 0);
  // A token the service no longer takes ends the session as it does for a poll.
  await h.client.login("synthetic-token");
  await flush();
  service.post = async () => response({ error: "unauthorized" }, 401);
  assert.deepEqual(await h.client.removeName({ nameId: FIRST, ifRevision: 1 }), { outcome: "cancelled", code: null });
  assert.deepEqual([h.client.active, h.client.snapshot, h.client.error], [false, null, "Session ended. Log in again"]);
  assert.deepEqual(h.client.state().names, NO_NAMES);
});
// The settings of a program: a synthetic process entry in the service's envelope, whose program no observation lists.
const processSettings = (number, name, note) => ({ ...savedName(number, name), kind: "process", note });
test("the two edits of a program's settings carry exactly their members with the hidden choice, and follow every rule of an edit", async () => {
  const service = nameService([processSettings(1, "VPN client", "Old product name")]);
  const h = namesHarness(service);
  await h.client.login("synthetic-token");
  await flush();
  const record = "a".repeat(64), binding = "b".repeat(64);
  const changed = (name, note, revision, hidden = false) => names([{ ...processSettings(1, name, note), revision, hidden }]);
  const byRecord = (name, note, ifRevision, hidden = true) => h.client.saveProcessSettings({ recordId: record, expectedBinding: binding, name, note, ifRevision, hidden, kind: "route", extra: "left out" });
  const byID = (name, note, ifRevision, hidden = false) => h.client.replaceProcessSettings({ nameId: FIRST, name, note, ifRevision, hidden, recordId: record });
  // Edits do not overlap: while one is in flight no second one is sent and no read starts.
  const answer = deferred();
  service.post = () => answer.promise;
  const edit = byRecord("Tunnel", "A note", 1);
  assert.equal(h.client.state().names.busy, true);
  assert.deepEqual(await byID("Second", "", 1), { outcome: "busy", code: null });
  assert.deepEqual(await h.client.removeName({ nameId: FIRST, ifRevision: 1 }), { outcome: "busy", code: null });
  h.client.requestNames();
  assert.deepEqual([posts(h).length, reads(h).length], [1, 1]);
  // Until the service answers, the held settings are the ones last read: nothing is assumed saved, and no choice is assumed hidden.
  assert.deepEqual([h.client.names.names[0].name, h.client.names.names[0].note, h.client.names.names[0].hidden], ["VPN client", "Old product name", false]);
  service.view = changed("Tunnel", "A note", 2, true);
  answer.resolve(response(edited(service.view)));
  assert.deepEqual(await edit, SAVED);
  assert.deepEqual([h.client.names, h.client.state().names.busy, h.client.state().names.problem], [service.view, false, null]);
  // The accepted envelope holds the hidden choice as the service stored it.
  assert.equal(h.client.names.names[0].hidden, true);
  service.post = async () => {
    service.view = changed("", "Only a note", 3);
    return response(edited(service.view));
  };
  assert.deepEqual(await byID("", "Only a note", 2), SAVED);
  assert.deepEqual([h.client.names.names[0].name, h.client.names.names[0].note, h.client.names.names[0].hidden, h.client.names.revision], ["", "Only a note", false, 3]);
  assert.equal(reads(h).length, 1, "an accepted edit needs no further read");
  // Each request has exactly the members of its shape, the hidden choice among them, and nothing else the caller passes.
  const sent = posts(h).map(request => [request.url, JSON.parse(request.options.body)]);
  assert.deepEqual(sent, [
    ["/api/v1/names/save", { kind: "process", recordId: record, expectedBinding: binding, name: "Tunnel", note: "A note", hidden: true, ifRevision: 1 }],
    ["/api/v1/names/save", { nameId: FIRST, name: "", note: "Only a note", hidden: false, ifRevision: 2 }]
  ]);
  assert.deepEqual(sent.map(([, body]) => Object.keys(body)), [["kind", "recordId", "expectedBinding", "name", "note", "hidden", "ifRevision"], ["nameId", "name", "note", "hidden", "ifRevision"]]);
  for (const request of posts(h)) {
    assert.equal(typeof JSON.parse(request.options.body).hidden, "boolean");
    assert.deepEqual(request.options.headers, { Authorization: "Bearer synthetic-token", "Content-Type": "application/json" });
    assert.deepEqual([request.options.method, request.options.credentials, request.options.redirect, request.options.cache], ["POST", "omit", "error", "no-store"]);
  }
  // Only the boolean true asks for the hidden choice: a missing member, a text or a number is sent as false, never as a hidden program.
  service.post = async () => response({ error: "revision-conflict" }, 409);
  for (const loose of [undefined, "true", 1, null, {}]) {
    for (const send of [
      hidden => h.client.saveProcessSettings({ recordId: record, expectedBinding: binding, name: "Loose", note: "", hidden, ifRevision: 3 }),
      hidden => h.client.replaceProcessSettings({ nameId: FIRST, name: "Loose", note: "", hidden, ifRevision: 3 })
    ]) {
      await send(loose);
      await flush();
      assert.equal(JSON.parse(posts(h).at(-1).options.body).hidden, false, String(loose));
    }
  }
  assert.equal(h.client.names.names[0].hidden, false);
  // A failed, refused or unconfirmed save claims nothing: the service's settings are read again and stay the page's.
  const kept = service.view;
  for (const [answerOf, outcome] of [
    [() => response({ error: "names-write-failed" }, 503), { outcome: "failed", code: "names-write-failed" }],
    [() => response({ error: "names-unavailable" }, 503), { outcome: "failed", code: "names-unavailable" }],
    [() => response({ error: "note-invalid" }, 422), { outcome: "refused", code: "note-invalid" }],
    [() => response({ error: "settings-empty" }, 422), { outcome: "refused", code: "settings-empty" }],
    [() => response({ error: "kind-mismatch" }, 422), { outcome: "refused", code: "kind-mismatch" }],
    [() => response({ error: "bad-request" }, 400), { outcome: "refused", code: "bad-request" }],
    [() => response({ error: "names-write-uncertain" }, 503), UNKNOWN],
    [() => response({ error: "response-limit" }, 503), UNKNOWN],
    [() => { throw Error("private-network-message"); }, UNKNOWN],
    // An envelope whose hidden choice is no boolean is outside the shape: it is not the accepted answer, and nothing is hidden by it.
    [() => response(edited(names([{ ...processSettings(1, "Claimed", "private-claimed-note"), revision: 4, hidden: "true" }]))), UNKNOWN],
    [() => response(edited(names([{ ...processSettings(1, "Claimed", "private-claimed-note"), revision: 4, hidden: 1 }]))), UNKNOWN]
  ]) {
    for (const send of [byRecord, byID]) {
      service.post = async () => answerOf();
      const before = reads(h).length;
      assert.deepEqual(await send("Claimed", "private-claimed-note", 3), outcome);
      await flush();
      assert.equal(reads(h).length, before + 1, "the names are read again");
      assert.equal(h.client.names, kept, "the earlier settings are kept");
      assert.deepEqual([h.client.uncertain, h.client.active, h.client.state().names.busy], [false, true, false]);
    }
  }
  // A conflict reads the names again and sends no retry of its own.
  service.post = async () => {
    service.view = changed("Changed elsewhere", "Its note", 7);
    return response({ error: "revision-conflict" }, 409);
  };
  const sentBefore = posts(h).length;
  assert.deepEqual(await byID("My draft", "My note", 3), { outcome: "conflict", code: "revision-conflict" });
  await flush();
  assert.deepEqual([h.client.names.names[0].name, h.client.names.names[0].note, h.client.names.names[0].revision, h.client.state().names.problem], ["Changed elsewhere", "Its note", 7, null]);
  assert.equal(posts(h).length, sentBefore + 1);
  // An answer after logout is dropped, for either request.
  for (const send of [byRecord, byID]) {
    const open = deferred();
    service.post = () => open.promise;
    const late = send("Late", "private-late-note", 7);
    h.client.logout();
    assert.deepEqual(await late, { outcome: "cancelled", code: null });
    assert.equal(posts(h).at(-1).options.signal.aborted, true);
    open.resolve(response(changed("Late", "private-late-note", 8)));
    await flush();
    assert.deepEqual(h.client.state().names, NO_NAMES);
    await h.client.login("synthetic-token");
    await flush();
  }
  h.client.logout();
  // Without a session nothing is sent.
  const total = posts(h).length;
  assert.deepEqual(await byRecord("Late", "", 7), { outcome: "cancelled", code: null });
  assert.equal(posts(h).length, total);
  for (const sentinel of ["synthetic-token", "private-network-message", "private-claimed-note", "private-late-note"]) assert.equal(JSON.stringify(h.changes).includes(sentinel), false, sentinel);
});
test("a hidden page cancels its names read and reads again on return; a collector restart drops the names of the run that ended", async () => {
  let data = snapshot();
  const service = nameService([savedName(1, "Nightly sync")]);
  const h = namesHarness(service, async () => response(data));
  await h.client.login("synthetic-token");
  await flush();
  const pending = deferred();
  service.get = () => pending.promise;
  await h.advance(5000);
  assert.equal(reads(h).length, 2);
  h.setVisible(false);
  assert.equal(reads(h)[1].options.signal.aborted, true);
  assert.equal(h.timers.size, 0);
  service.get = async () => response(service.view);
  h.setVisible(true);
  pending.resolve(response(names()));
  await flush();
  assert.equal(reads(h).length, 3, "tab return reads names once after snapshot instead of double-fetching");
  assert.deepEqual([h.client.names, h.client.state().names.problem], [service.view, null]);
  // The restarted service answers for its own run, and a memory store starts its revisions again.
  data = snapshot(5000);
  data.collectorInstance = "restarted-instance";
  service.view = names([], { resolvedAgainst: { collectorInstance: "restarted-instance", generation: 1 } });
  let atRestart;
  h.hooks.change = state => { if (state.restart) atRestart = state.names.view; };
  await h.advance(5000);
  await flush();
  assert.equal(atRestart, null, "the restart notification carries no name of the run that ended");
  assert.deepEqual([h.client.names, h.client.state().names.problem], [service.view, null]);
  h.client.logout();
});

test("chooser client checks answers against requested root, known candidates and actual staged mode", async () => {
  const iid = p => `${p}_${"A".repeat(22)}`, requests = [];
  const setup = { schema:"aid.setup/1",available:true,persistent:true,reason:null,revision:0,setup:{workspace:{title:null,root:{rootId:iid("rt"),path:"/synthetic/work",identity:"matched"}},provider:{desired:null,applied:{mode:"none",catalogueDirectory:null,workspaceRoot:null},state:"none-staged"},bindings:[],progress:{lastStep:"workspace"}} };
  const entry = { candidateId: iid("cd"), display: "incomplete", markers: [], record: { recordKey: "project:incomplete", projectId: null } };
  let reply = setup;
  const h = harness(async (url, options) => {
    if (!url.startsWith("/api/v1/setup")) return response(snapshot());
    requests.push({ url, options });
    return { status:200, text: async () => JSON.stringify(reply) };
  });
  await h.client.login("synthetic-token"); await h.client.readSetup();
  const body = { ifRevision:0,rootId:iid("rt"),candidateIds:[iid("cd")] };
  assert.equal((await h.client.setupOperation("registerCheckouts",body)).outcome,"refused");
  reply = { rootId:iid("rt"),parent:null,entries:[entry],omitted:{},truncated:false,incomplete:false,nextCursor:null };
  assert.equal((await h.client.setupOperation("listDirectory",{rootId:iid("rt"),parent:null,cursor:null})).outcome,"saved");
  reply = { ...setup,revision:1,setup:{...setup.setup,bindings:[{bindingId:iid("bd"),recordKey:entry.record.recordKey,projectId:null,path:"/synthetic/work/incomplete",state:"resolved",reason:null}]},registered:[iid("bd")],skipped:[] };
  assert.equal((await h.client.setupOperation("registerCheckouts",body)).outcome,"saved");
  reply = { ...setup,revision:2,setup:{...setup.setup,provider:{...setup.setup.provider,desired:{mode:"none",producerId:null,catalogueDirectory:null,rootId:null},state:"apply-pending"}} };
  assert.equal((await h.client.setupOperation("stageProvider",{ifRevision:1,mode:"none",catalogueDirectory:null})).outcome,"saved");
  assert.equal((await h.client.setupOperation("registerCheckouts",{...body,ifRevision:2})).outcome,"refused","provider drift invalidates candidate proofs");
  const count=requests.length;
  for(const [op,payload] of [["resolveDirectory",{rootId:iid("rt"),relativePath:"a/../b"}],["stageProvider",{ifRevision:2,mode:"bundled",catalogueDirectory:"/wrong"}],["listDirectory",{rootId:iid("rt"),parent:"folder",cursor:null}]]) assert.equal((await h.client.setupOperation(op,payload)).outcome,"refused");
  assert.equal(requests.length,count);
  reply = { rootId:iid("rt"),parent:iid("cd"),entries:[],omitted:{},truncated:false,incomplete:false,nextCursor:null };
  assert.equal((await h.client.setupOperation("listDirectory",{rootId:iid("rt"),parent:null,cursor:null})).outcome,"unknown");
  h.client.logout();
});
test("late chooser answers and runtime reads belong only to the current login and root", async () => {
  const iid=p=>`${p}_${"A".repeat(22)}`, gate=deferred();
  let answer = { schema:"aid.setup/1",available:true,persistent:true,reason:null,revision:0,setup:{workspace:{title:null,root:null},provider:{desired:null,applied:{mode:"none",catalogueDirectory:null,workspaceRoot:null},state:"none-staged"},bindings:[],progress:{lastStep:"workspace"}} };
  const h=harness(async url=>url.endsWith("/directory/list")?gate.promise:url.startsWith("/api/v1/setup")?{status:200,text:async()=>JSON.stringify(answer)}:response(snapshot()));
  await h.client.login("synthetic-token");await h.client.readSetup();
  const pending=h.client.setupOperation("listDirectory",{rootId:iid("rt"),parent:null,cursor:null});
  h.client.logout();assert.equal((await pending).outcome,"cancelled");
  gate.resolve({status:200,text:async()=>JSON.stringify({rootId:iid("rt"),parent:null,entries:[],omitted:{},truncated:false,incomplete:false,nextCursor:null})});
  await flush();await h.client.login("synthetic-token");
  assert.equal((await h.client.setupOperation("registerCheckouts",{ifRevision:0,rootId:iid("rt"),candidateIds:[iid("cd")]})).outcome,"unavailable");
  answer={schema:"aid.setup-runtime/1",mode:"none",producerId:null,registrationDigest:null,catalogueContext:"c".repeat(64),registrationConfirmed:false,workerOwned:false};
  assert.deepEqual(await h.client.readSetupRuntime(),answer);
  answer={...answer,workerOwned:true};assert.deepEqual(await h.client.readSetupRuntime(),{problem:"unread"});h.client.logout();
});

test("a delayed directory page cannot restore candidates after a root or runtime proof change", async () => {
  const iid=(p,n=0)=>{const bytes=Buffer.alloc(16);bytes.writeUInt32BE(n);return `${p}_${bytes.toString('base64url')}`;};
  const setup={schema:"aid.setup/1",available:true,persistent:true,reason:null,revision:0,setup:{workspace:{title:null,root:{rootId:iid("rt"),path:"/synthetic/work",identity:"matched"}},provider:{desired:null,applied:{mode:"none",catalogueDirectory:null,workspaceRoot:null},state:"none-staged"},bindings:[],progress:{lastStep:"workspace"}}};
  const entry={candidateId:iid("cd"),display:"folder",markers:[],record:null};
  let gate=deferred(), runtime={schema:"aid.setup-runtime/1",mode:"external",producerId:null,registrationDigest:null,catalogueContext:"c".repeat(64),registrationConfirmed:false,workerOwned:false};
  const h=harness(async url=>url.endsWith("/directory/list")?gate.promise:url.startsWith("/api/v1/setup")?{status:200,text:async()=>JSON.stringify(url.endsWith("/runtime")?runtime:setup)}:response(snapshot()));
  await h.client.login("synthetic-token");await h.client.readSetup();await h.client.readSetupRuntime();
  const page=rootId=>({rootId,parent:null,entries:[entry],omitted:{},truncated:false,incomplete:false,nextCursor:null});
  let pending=h.client.setupOperation("listDirectory",{rootId:iid("rt"),parent:null,cursor:null});
  setup.setup.workspace.root.rootId=iid("rt",1);await h.client.readSetup();
  gate.resolve({status:200,text:async()=>JSON.stringify(page(iid("rt")))});
  assert.equal((await pending).outcome,"unknown");
  assert.equal((await h.client.setupOperation("registerCheckouts",{ifRevision:0,rootId:iid("rt",1),candidateIds:[iid("cd")]})).outcome,"refused");
  gate=deferred();pending=h.client.setupOperation("listDirectory",{rootId:iid("rt",1),parent:null,cursor:null});
  runtime={...runtime,catalogueContext:null};await h.client.readSetupRuntime();
  gate.resolve({status:200,text:async()=>JSON.stringify(page(iid("rt",1)))});
  assert.equal((await pending).outcome,"unknown");h.client.logout();
});

// U6 uses its own source codec and one-use preview state, never private revisions.
test("tab hide mid-restore preserves opted-in session token, avoids misleading error and notifies loginComplete(false)", async () => {
  const storage = tabStorage();
  storage.setItem(TOKEN_KEY, "synthetic-token");
  const pending = deferred();
  const h = harness(() => pending.promise, () => storage);
  const restoring = h.client.restore();
  await flush();
  assert.equal(h.client.busy, true);
  h.setVisible(false);
  assert.equal(h.client.active, false);
  assert.equal(h.client.busy, false);
  assert.equal(h.client.error, "", "tab hide must not show AID is not reachable");
  assert.equal(storage.getItem(TOKEN_KEY), "synthetic-token", "opted-in tab token survives tab-hide mid-restore");
  assert.equal(h.completions.at(-1), false, "loginComplete(false) is notified");
  pending.resolve(response(snapshot()));
  await restoring;
  assert.equal(h.client.active, false);
});

test("pagehide mid-restore preserves opted-in session token while cancelling restore", async () => {
  const storage = tabStorage();
  storage.setItem(TOKEN_KEY, "synthetic-token");
  const pending = deferred();
  const h = harness(() => pending.promise, () => storage);
  const restoring = h.client.restore();
  await flush();
  assert.equal(h.client.busy, true);
  h.client.pageHidden();
  assert.equal(h.client.active, false);
  assert.equal(h.client.busy, false);
  assert.equal(storage.getItem(TOKEN_KEY), "synthetic-token", "pagehide mid-restore must keep accepted token");
  pending.resolve(response(snapshot()));
  await restoring;
  assert.equal(h.client.active, false);
});

test("refreshArtifacts 401 routes through #refused and notifies loginComplete(false)", async () => {
  const h = harness(async url => url === "/api/v1/artifacts" ? response({}, 401) : response(snapshot()));
  await h.client.login("synthetic-token");
  assert.equal(h.completions.at(-1), true);
  h.client.showArtifacts(true);
  await flush();
  assert.equal(h.client.active, false);
  assert.equal(h.completions.at(-1), false, "Artifacts 401 must notify loginComplete(false)");
  assert.deepEqual(h.clears.at(-1), { message: "Session ended. Log in again", focus: true, announce: true, forget: true });
});

test("steady polls notify once per snapshot without redundant schedule or finally renders", async () => {
  const h = harness();
  await h.client.login("synthetic-token");
  await flush();
  const before = h.changes.length;
  await h.advance(5000);
  await flush();
  // One notify for the snapshot and one for names (not extra pre-fetch or finally no-op notifies).
  assert.equal(h.changes.length - before, 2);
  // Repeating with identical collector instance produces the same 2 notifications per cycle.
  const before2 = h.changes.length;
  await h.advance(5000);
  await flush();
  assert.equal(h.changes.length - before2, 2);
  h.client.logout();
});

test("tab return after collector restart reads names once with no transient collector mismatch error", async () => {
  let data = snapshot();
  const service = nameService([savedName(1, "Nightly sync")]);
  const h = namesHarness(service, async () => response(data));
  await h.client.login("synthetic-token");
  await flush();
  h.setVisible(false);
  // Collector restarts while tab is hidden.
  data = snapshot(10000);
  data.collectorInstance = "restarted-while-hidden";
  service.view = names([], { resolvedAgainst: { collectorInstance: "restarted-while-hidden", generation: 1 } });
  const problems = [];
  const readsBefore = reads(h).length;
  h.hooks.change = state => { if (state.names.problem) problems.push(state.names.problem); };
  h.setVisible(true);
  await flush();
  assert.equal(reads(h).length, readsBefore + 1, "single /api/v1/names request after /api/v1/snapshot");
  assert.deepEqual(problems, [], "no transient collector mismatch error on tab return");
  assert.deepEqual(h.client.names, service.view);
  h.client.logout();
});

test("leaving Work or hiding the tab aborts in-flight work cover fetches", async () => {
  const coverSignals = [];
  const h = harness(async (url, options) => {
    if (url.startsWith("/api/v1/work/thumbnails/")) {
      coverSignals.push(options.signal);
      return new Promise((_, reject) => { options.signal.addEventListener("abort", () => reject(new Error("aborted")), { once: true }); });
    }
    return response(snapshot());
  });
  await h.client.login("synthetic-token");
  h.client.showWork(true);
  const first = h.client.workThumbnail("alpha.png");
  assert.equal(coverSignals.length, 1);
  assert.equal(coverSignals[0].aborted, false);
  h.client.showWork(false);
  assert.equal(coverSignals[0].aborted, true, "leaving Work aborts pending cover reads");
  assert.equal(await first, null);

  h.client.showWork(true);
  const second = h.client.workThumbnail("beta.png");
  assert.equal(coverSignals.length, 2);
  assert.equal(coverSignals[1].aborted, false);
  h.setVisible(false);
  assert.equal(coverSignals[1].aborted, true, "hiding the tab aborts pending cover reads");
  assert.equal(await second, null);
  h.client.logout();
});

test("cookie restore claims origin-scoped session key, retries stale key, and keeps session active if logout fails", async () => {
  const storage = tabStorage();
  const calls = [];
  let logoutStatus = 500;
  let activeKey = "claimed-session-key-1234567890abcdef12345678";
  const claimSecret = "fragment-claim-secret-abcdef1234567890abcdef";
  const client = new DashboardClient({
    allowCookieRestore: true,
    sessionStorage: () => storage,
    wall: () => 1000,
    monotonic: () => 1000,
    visible: () => true,
    change: () => {},
    clear: () => {},
    loginComplete: () => {},
    fetch: async (url, opts) => {
      calls.push({ url, method: opts.method, headers: opts.headers, credentials: opts.credentials, body: opts.body });
      if (url === "/api/v1/auth/claim") {
        if (JSON.parse(opts.body).claim !== claimSecret) return response({ error: "unauthorized" }, 401);
        return response({ sessionKey: activeKey });
      }
      if (url === "/api/v1/snapshot") {
        if (opts.headers?.["X-AID-Session"] !== activeKey) return response({ error: "unauthorized" }, 401);
        return response(snapshot());
      }
      if (url === "/api/v1/history") return response(ledger().page());
      if (url === "/api/v1/names") return response(names());
      if (url === "/api/v1/auth/logout") {
        return response(logoutStatus === 200 ? { ok: true } : { error: "unavailable" }, logoutStatus);
      }
      return response({});
    },
    setTimer: () => 1,
    clearTimer: () => {},
  });

  // Fresh fragment claim secret replaces any stale key in tab storage.
  storage.setItem("aid.session.key", "stale-key");
  await client.restore(claimSecret);
  assert.equal(client.active, true, "fresh claim secret replaced stale key via /api/v1/auth/claim");
  assert.equal(storage.getItem("aid.session.key"), activeKey);
  assert.ok(calls.some(c => c.url === "/api/v1/auth/claim" && c.credentials === "same-origin"));

  // Failed logout revocation must NOT silently clear the UI or session key.
  const firstLogout = await client.logout();
  assert.equal(firstLogout, false);
  assert.equal(client.active, true, "failed logout keeps session active for retry");
  assert.match(client.storageNotice, /Could not revoke the server session/);
  assert.equal(storage.getItem("aid.session.key"), activeKey);

  // Successful retry revokes the session and clears tab storage.
  logoutStatus = 200;
  const secondLogout = await client.logout();
  assert.equal(secondLogout, true);
  assert.equal(client.active, false);
  assert.equal(client.storageNotice, "");
  assert.equal(storage.getItem("aid.session.key"), null);
});

// A dashboard that restarts: request keys die with the process, the enrolled
// sign-in survives, and proving it takes a fresh challenge and a signature.
function restartable() {
  const server = { process: 1, enrolled: true, down: false, genuine: true, logout: 200, resume: 200, currentCookie: true, calls: [], minted: 0, valid: new Set() };
  const storage = tabStorage();
  const keys = { stored: true, kept: [], forgotten: 0, loads: 0 };
  const mint = extra => { const key = `request-key-${server.process}-${++server.minted}`; server.valid.add(key); return response({ sessionKey: key, ...extra }); };
  const unauthorized = () => response({ error: "unauthorized" }, 401);
  const restart = () => { server.process++; server.valid.clear(); };
  const fetcher = async (url, options) => {
    server.calls.push({ url, options });
    if (server.down) throw new TypeError("unreachable");
    if (url === "/api/v1/auth/claim") {
      server.enrolled = "publicKey" in JSON.parse(options.body);
      return mint(server.enrolled ? { serverKey: "server-key" } : {});
    }
    if (url === "/api/v1/auth/challenge") {
      const proof = server.genuine ? `proof:${JSON.parse(options.body).nonce}` : "forged";
      return server.enrolled ? response({ challenge: `challenge-${server.process}`, proof }) : unauthorized();
    }
    if (url === "/api/v1/auth/resume") {
      if (server.resume !== 200) return response({}, server.resume);
      const { challenge, signature } = JSON.parse(options.body);
      return server.enrolled && challenge === `challenge-${server.process}` && signature === `signed:${challenge}` ? mint() : unauthorized();
    }
    const bearer = options.headers?.Authorization === "Bearer permanent-token";
    if (!bearer && !server.valid.has(options.headers?.["X-AID-Session"])) return unauthorized();
    if (url === "/api/v1/auth/logout") {
      if (server.logoutThrows) throw new TypeError("unreachable");
      if (server.logout !== 200) return response({}, server.logout);
      if (server.currentCookie) { server.enrolled = false; server.valid.clear(); }
      return response({ ok: true, cookieRevoked: server.currentCookie });
    }
    if (url === "/api/v1/snapshot") return response(snapshot());
    if (url === "/api/v1/history") return response(history());
    if (url === "/api/v1/names") return response(names());
    return response({}, 404);
  };
  const completed = [], clears = [], timers = [];
  const tab = (sessionStorage = storage) => new DashboardClient({
    fetch: (url, options) => (server.intercept ?? fetcher)(url, options, fetcher), wall: () => START, monotonic: () => 1000, visible: () => true,
    setTimer: (run, delay) => timers.push({ run, delay }), clearTimer: () => {},
    change: () => {}, clear: value => clears.push(value), loginComplete: ok => completed.push(ok),
    sessionStorage: () => sessionStorage, allowCookieRestore: true,
    sessionKeys: {
      create: async () => {
        if (keys.createFails) throw new Error("denied");
        return { publicKey: "public-key", keep: async serverKey => { if (keys.keepFails) throw new Error("denied"); keys.kept.push(serverKey); keys.stored = true; } };
      },
      load: async () => {
        keys.loads++;
        if (keys.loadHangs) return new Promise(() => {});
        if (keys.loadFails) throw new Error("denied");
        const nonce = `nonce-${keys.loads}`;
        return keys.stored ? { nonce, answer: async (challenge, proof) => proof === `proof:${nonce}` ? `signed:${challenge}` : null } : null;
      },
      forget: async () => { keys.forgotten++; keys.stored = false; }
    }
  });
  const poll = async () => { timers.filter(timer => timer.delay === 5000).at(-1).run(); await flush(); await flush(); };
  const count = url => server.calls.filter(call => call.url === url).length;
  return { server, storage, keys, tab, restart, poll, count, completed, clears, timers };
}
const CLAIM = "fragment-claim-secret-1234567890abcdef123456";

test("signing in enrolls the browser's key, and a new tab or a reload after a restart stays signed in", async () => {
  const h = restartable();
  h.keys.stored = false;
  const first = h.tab();
  await first.restore(CLAIM);
  assert.equal(first.active, true);
  assert.deepEqual(h.keys.kept, ["server-key"]);
  assert.equal(first.storageNotice, "");
  assert.equal(JSON.parse(h.server.calls[0].options.body).publicKey, "public-key");
  assert.equal(h.count("/api/v1/auth/challenge"), 0);

  // A new tab of the same browser has no request key and proves the sign-in.
  const second = h.tab(tabStorage());
  await second.restore();
  assert.equal(second.active, true);
  assert.equal(h.count("/api/v1/auth/resume"), 1);

  // A reload after a restart finds its request key refused and proves it too.
  h.restart();
  const reloaded = h.tab();
  await reloaded.restore();
  assert.equal(reloaded.active, true);
  assert.equal(h.count("/api/v1/auth/resume"), 2);
  for (const call of h.server.calls) {
    assert.equal(call.options.credentials, "same-origin");
    assert.equal(call.options.headers.Authorization, undefined);
  }
});

test("an open page renews its request key once for all requests after a restart", async () => {
  const h = restartable();
  const client = h.tab();
  await client.restore();
  await flush();
  h.restart();
  const before = h.count("/api/v1/auth/challenge");
  await h.poll();
  assert.equal(client.active, true);
  assert.deepEqual([client.error, client.message], ["", ""]);
  assert.equal(h.count("/api/v1/auth/challenge"), before + 1, "concurrent refusals share one proof");
  assert.match(h.storage.getItem("aid.session.key"), /^request-key-2-/);
  assert.deepEqual(h.clears, []);
});

test("a server that cannot prove itself gets no signature and does not end the page", async () => {
  const h = restartable();
  const client = h.tab();
  await client.restore();
  await flush();
  const before = h.count("/api/v1/auth/resume");
  h.restart();
  h.server.genuine = false;
  await h.poll();
  assert.equal(h.count("/api/v1/auth/resume"), before, "nothing was signed");
  assert.equal(client.active, true);
  h.server.genuine = true;
  await h.poll();
  assert.deepEqual([client.active, client.message], [true, ""]);
});

test("a revoked sign-in ends the page, and an unreachable server during the proof does not", async () => {
  const h = restartable();
  const client = h.tab();
  await client.restore();
  await flush();
  h.server.down = true;
  await h.poll();
  assert.equal(client.active, true, "one failed poll only marks the data as old");
  h.server.down = false;
  h.restart();
  h.server.enrolled = false;
  await h.poll();
  assert.equal(client.active, false);
  assert.equal(client.error, "Session ended. Log in again");
});

test("a refusal on any other route clears the private page at once, also when logout is unreachable", async () => {
  for (const broken of [{ logoutThrows: true }, { logout: 503 }]) {
    const h = restartable();
    const client = h.tab();
    await client.restore();
    await flush();
    Object.assign(h.server, broken);
    h.restart();
    h.server.enrolled = false;
    await client.saveName({ kind: "process", recordId: "0".repeat(32), expectedBinding: "0".repeat(32), name: "x", ifRevision: 0 });
    assert.deepEqual([client.active, client.snapshot, client.names], [false, null, null]);
    assert.deepEqual(h.clears, [{ message: "Session ended. Log in again", focus: true, announce: true, forget: true }]);
    assert.equal(h.count("/api/v1/auth/logout"), 0);
    assert.equal(h.completed.at(-1), false);
  }
});

test("a passing refusal of the proof neither revokes the live sign-in nor forgets its key", async () => {
  const h = restartable();
  const client = h.tab();
  await client.restore();
  await flush();
  h.restart();
  h.server.resume = 401;
  await client.saveName({ kind: "process", recordId: "0".repeat(32), expectedBinding: "0".repeat(32), name: "x", ifRevision: 0 });
  await flush();
  assert.equal(client.active, false);
  assert.deepEqual([h.server.enrolled, h.count("/api/v1/auth/logout"), h.keys.forgotten], [true, 0, 0]);
  h.server.resume = 200;
  const reloaded = h.tab();
  await reloaded.restore();
  assert.equal(reloaded.active, true, "a reload resumes the sign-in");
});

test("a key that cannot be read is a refusal, and logout then never claims success", async () => {
  const h = restartable();
  const client = h.tab();
  await client.restore();
  await flush();
  h.restart();
  h.keys.loadFails = true;
  assert.equal(await client.logout(), false);
  assert.match(client.storageNotice, /Could not revoke/);
  await h.poll();
  assert.deepEqual([client.active, client.error], [false, "Session ended. Log in again"]);
});

test("a proof that outlives its session changes nothing", async () => {
  const h = restartable();
  const client = h.tab();
  await client.restore();
  await flush();
  h.restart();
  const gate = deferred();
  let signal;
  h.server.intercept = async (url, options, next) => {
    if (url === "/api/v1/auth/resume") { signal = options.signal; await gate.promise; }
    return next(url, options);
  };
  await h.poll();
  assert.equal(signal.aborted, false);
  client.pageHidden();
  assert.equal(signal.aborted, true, "the end of the session cancels the proof");
  const before = h.storage.getItem("aid.session.key");
  gate.resolve();
  await flush();
  assert.equal(h.storage.getItem("aid.session.key"), before);
  assert.equal(client.active, false);
});

test("logout after a restart revokes the saved sign-in instead of trusting the refusal", async () => {
  const h = restartable();
  const client = h.tab();
  await client.restore();
  h.restart();
  assert.equal(await client.logout(), true);
  assert.equal(h.server.enrolled, false, "the server session is revoked");
  assert.deepEqual([client.active, h.keys.forgotten, h.storage.getItem("aid.session.key")], [false, 1, null]);

  const unsaved = restartable();
  const kept = unsaved.tab();
  await kept.restore();
  unsaved.server.logout = 503;
  assert.equal(await kept.logout(), false);
  assert.deepEqual([kept.active, unsaved.keys.forgotten], [true, 0]);
  unsaved.restart();
  unsaved.server.down = true;
  assert.equal(await kept.logout(), false, "an unreachable server never counts as signed out");
  assert.equal(unsaved.keys.forgotten, 0);
});

test("logging out in an older tab leaves the key of a newer sign-in alone", async () => {
  const h = restartable();
  const client = h.tab();
  await client.restore();
  h.server.currentCookie = false;
  assert.equal(await client.logout(), true);
  assert.deepEqual([client.active, h.keys.forgotten], [false, 0]);
});

test("a browser that cannot store its key is not enrolled and says what that means", async () => {
  const h = restartable();
  h.keys.stored = false;
  h.keys.createFails = true;
  const client = h.tab();
  await client.restore(CLAIM);
  assert.equal(client.active, true);
  assert.deepEqual(Object.keys(JSON.parse(h.server.calls[0].options.body)), ["claim"], "no public key is sent");
  assert.match(client.storageNotice, /Run `aid open` again after AID restarts, or after 24 hours/);

  const late = restartable();
  late.keys.stored = false;
  late.keys.keepFails = true;
  const other = late.tab();
  await other.restore(CLAIM);
  assert.equal(other.active, true);
  assert.match(other.storageNotice, /could not save your sign-in/);
});

test("signing in with aid open forgets a token this tab had kept", async () => {
  const h = restartable();
  h.storage.setItem(TOKEN_KEY, "permanent-token");
  await h.tab().restore(CLAIM);
  assert.equal(h.storage.getItem(TOKEN_KEY), null);
  h.server.calls.length = 0;
  const reloaded = h.tab();
  await reloaded.restore();
  await flush();
  assert.equal(reloaded.active, true);
  assert.ok(h.server.calls.length > 0 && h.server.calls.every(call => call.options.headers.Authorization === undefined), "the token is not sent again");
});

// A tab signed in by token, in a browser that is also signed in by itself.
async function tokenTab(h) {
  const client = h.tab();
  await client.login("permanent-token", { remember: true });
  await flush();
  assert.equal(client.active, true);
  return client;
}

test("logging out of a token sign-in also ends this browser's sign-in before the page says so", async () => {
  const h = restartable();
  const client = h.tab();
  await client.login("not a token");
  await flush();
  assert.deepEqual([h.server.enrolled, h.keys.forgotten], [true, 0], "a refused token ends nothing");
  await client.login("permanent-token");
  const leaving = client.logout();
  assert.equal(client.active, true, "nothing is reported before the server confirmed it");
  assert.equal(await leaving, true);
  assert.deepEqual([client.active, client.storageNotice, h.server.enrolled, h.keys.forgotten], [false, "", false, 1]);
  const request = h.server.calls.find(call => call.url === "/api/v1/auth/logout").options;
  assert.deepEqual([request.headers.Authorization, request.credentials], ["Bearer permanent-token", "same-origin"]);
  const reloaded = h.tab();
  await reloaded.restore();
  assert.equal(reloaded.active, false, "a reload does not sign back in");
});

test("a token logout that could not end the browser's sign-in says so and can be retried", async () => {
  for (const broken of [{ logout: 503 }, { logoutThrows: true }]) {
    const h = restartable();
    const client = await tokenTab(h);
    Object.assign(h.server, broken);
    assert.equal(await client.logout(), false);
    assert.equal(client.active, true, "the page does not claim to be signed out");
    assert.match(client.storageNotice, /may still be signed in.*try Log out again, or run `aid open --revoke-all`/);
    assert.deepEqual([h.clears, h.keys.forgotten, h.storage.getItem(TOKEN_KEY)], [[], 0, "permanent-token"]);
    Object.assign(h.server, { logout: 200, logoutThrows: false });
    assert.equal(await client.logout(), true);
    assert.deepEqual([client.active, client.storageNotice, h.server.enrolled, h.keys.forgotten, h.storage.getItem(TOKEN_KEY)], [false, "", false, 1, null]);
  }
});

test("a token logout is bounded, and unreadable or silent key storage does not stop it", async () => {
  const unreadable = restartable();
  const client = await tokenTab(unreadable);
  unreadable.keys.loadFails = true;
  assert.equal(await client.logout(), true);
  assert.equal(unreadable.server.enrolled, false);

  const silent = restartable();
  const waiting = await tokenTab(silent);
  silent.keys.loadHangs = true;
  const leaving = waiting.logout();
  await flush();
  assert.equal(silent.count("/api/v1/auth/logout"), 0);
  silent.timers.filter(timer => timer.delay === 1000).at(-1).run();
  assert.equal(await leaving, true);
  assert.equal(silent.server.enrolled, false);

  const stalled = restartable();
  const held = await tokenTab(stalled);
  stalled.server.intercept = (url, options, next) => url !== "/api/v1/auth/logout" ? next(url, options)
    : new Promise((_, reject) => options.signal.addEventListener("abort", () => reject(new Error("aborted"))));
  const stuck = held.logout();
  await flush();
  stalled.timers.filter(timer => timer.delay === 4000).at(-1).run();
  assert.equal(await stuck, false);
  assert.match(held.storageNotice, /may still be signed in/);
});

test("a token logout with no browser sign-in needs no server, and a replaced token counts as ended", async () => {
  const plain = restartable();
  plain.keys.stored = false;
  const tokenOnly = await tokenTab(plain);
  plain.server.down = true;
  assert.equal(await tokenOnly.logout(), true);
  assert.deepEqual([tokenOnly.active, plain.count("/api/v1/auth/logout")], [false, 0]);

  const rotated = restartable();
  const client = await tokenTab(rotated);
  rotated.server.logout = 401;
  assert.equal(await client.logout(), true);
  assert.equal(client.active, false);
});
