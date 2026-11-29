import test from "node:test";
import assert from "node:assert/strict";
import { bindBuildInfo, formatBuildInfo, readBuildInfo } from "../static/build-info.js";

const health = (extra = {}) => ({ status: "ok", version: "0.1.0", revision: "0123456789ab", modified: false, ...extra });
const response = (value = health(), status = 200) => ({ status, text: async () => JSON.stringify(value) });
const flush = () => new Promise(resolve => setImmediate(resolve));
function deferred() {
  let resolve;
  const promise = new Promise(done => { resolve = done; });
  return { promise, resolve };
}
function harness(fetcher = async () => response()) {
  const updates = [], requests = [], timers = new Map();
  let next = 0;
  const request = readBuildInfo({
    fetch: (url, options) => { requests.push({ url, options }); return fetcher(url, options); },
    change: value => updates.push(value),
    setTimer: (callback, delay) => { const id = ++next; timers.set(id, { callback, delay }); return id; },
    clearTimer: id => timers.delete(id)
  });
  return { request, requests, updates, timers, expire() {
    const pending = [...timers.values()];
    timers.clear();
    pending.forEach(timer => timer.callback());
  } };
}

test("build labels distinguish modified and unavailable provenance without claiming latest", () => {
  const clean = formatBuildInfo(health());
  assert.equal(clean.label, "0.1.0 · 0123456789ab");
  assert.match(clean.title, /modification status: unmodified/);
  assert.equal(formatBuildInfo(health({ modified: true })).label, "0.1.0 · 0123456789ab (modified)");
  assert.equal(formatBuildInfo(health({ modified: null })).label, "0.1.0 · 0123456789ab (modification unknown)");
  assert.equal(formatBuildInfo(health({ revision: null, modified: null })).label, "0.1.0 (revision unavailable; modification unknown)");
  assert.doesNotMatch(clean.label + clean.title, /latest|branch|repository/i);
});

test("build presentation rejects malformed, coercible and extra public metadata", () => {
  for (const value of [null, [], {},
    { status: "ok", version: "0.1.0" }, health({ status: "error" }),
    health({ version: "/private/fixture" }), health({ version: "0.1.0\nprivate" }), health({ version: "1".repeat(65) }),
    health({ revision: "/private/fixture" }), health({ revision: "ABCDEF012345" }), health({ revision: "a".repeat(40) }),
    health({ revision: null }), health({ modified: "false" }), health({ modified: 0 }), health({ branch: "private" })
  ]) assert.throws(() => formatBuildInfo(value), /invalid-build-info/);
});

test("one bounded public request carries no token, cookies or redirect permission", async () => {
  const h = harness();
  assert.equal(h.requests.length, 1);
  const { url, options } = h.requests[0];
  assert.equal(url, "/healthz");
  assert.deepEqual(Object.keys(options).sort(), ["cache", "credentials", "method", "mode", "redirect", "signal"]);
  assert.equal(options.method, "GET");
  assert.equal(options.credentials, "omit");
  assert.equal(options.mode, "same-origin");
  assert.equal(options.redirect, "error");
  assert.equal(options.cache, "no-store");
  assert.equal([...h.timers.values()][0].delay, 4000);
  await flush();
  assert.equal(h.updates.length, 1);
  assert.equal(h.updates[0].label, "0.1.0 · 0123456789ab");
  assert.equal(h.timers.size, 0);
  h.expire();
  assert.equal(h.requests.length, 1, "there is no polling loop");
});

test("deadline aborts and late headers or bodies cannot restore server identity", async () => {
  for (const phase of ["headers", "body"]) {
    const delayed = deferred();
    const h = harness(phase === "headers" ? () => delayed.promise : async () => ({ status: 200, text: () => delayed.promise }));
    await flush();
    h.expire();
    assert.equal(h.requests[0].options.signal.aborted, true);
    assert.equal(h.updates.length, 1);
    assert.equal(h.updates[0].label, "Unavailable");
    delayed.resolve(phase === "headers" ? response() : JSON.stringify(health()));
    await flush();
    assert.equal(h.updates.length, 1);
    assert.equal(h.requests.length, 1);
  }
});

test("pagehide cancellation clears earlier identification and ignores late work", async () => {
  const delayed = deferred();
  const h = harness(() => delayed.promise);
  h.request.cancel();
  h.request.cancel();
  assert.equal(h.requests[0].options.signal.aborted, true);
  assert.equal(h.timers.size, 0);
  assert.equal(h.updates.length, 1);
  assert.equal(h.updates[0].label, "Unavailable");
  delayed.resolve(response());
  await flush();
  assert.equal(h.updates.length, 1);
  const loaded = harness();
  await flush();
  loaded.request.cancel();
  assert.equal(loaded.updates.at(-1).label, "Unavailable", "a page-cache return must not identify an earlier server as current");
  assert.equal(loaded.requests.length, 1);
});

test("unavailable, oversized or malformed health answers never render raw failures", async () => {
  for (const fetcher of [
    async () => response(health(), 500), async () => { throw new Error("private exception"); },
    async () => ({ status: 200, text: async () => "private-invalid-json" }),
    async () => ({ status: 200, text: async () => " ".repeat(513) + JSON.stringify(health()) }),
    async () => response(health({ branch: "private branch" })),
    async () => ({ status: 200, text: async () => { throw new Error("private body failure"); } })
  ]) {
    const h = harness(fetcher);
    await flush();
    assert.equal(h.updates.length, 1);
    assert.equal(h.updates[0].label, "Unavailable");
    assert.doesNotMatch(h.updates[0].label + h.updates[0].title, /private/);
    assert.equal(h.requests.length, 1);
    assert.equal(h.timers.size, 0);
  }
});

test("BFCache pageshow re-reads server build and subsequent pagehide cancels again", async () => {
  const listeners = new Map();
  const target = { textContent: "", title: "" };
  let calls = 0;
  const revisions = ["0123456789ab", "fedcba987654"];
  bindBuildInfo({
    target,
    fetch: async () => response(health({ revision: revisions[Math.min(calls++, revisions.length - 1)] })),
    addEventListener: (type, fn) => listeners.set(type, fn)
  });
  await flush();
  assert.equal(target.textContent, "0.1.0 · 0123456789ab");
  listeners.get("pagehide")();
  assert.equal(target.textContent, "Unavailable");
  listeners.get("pageshow")({ persisted: false });
  await flush();
  assert.equal(calls, 1, "non-persisted pageshow does not refetch");
  listeners.get("pageshow")({ persisted: true });
  await flush();
  assert.equal(calls, 2);
  assert.equal(target.textContent, "0.1.0 · fedcba987654");
  listeners.get("pagehide")();
  assert.equal(target.textContent, "Unavailable", "pagehide handler remains active after BFCache restore");
});
