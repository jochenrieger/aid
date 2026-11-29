import test from "node:test";
import assert from "node:assert/strict";
import { startDevReload } from "../dev-reload.js";

const revision = "a".repeat(32);
function harness(fetcher) {
  const timers = new Map();
  let next = 0, reloads = 0;
  const stop = startDevReload({ revision, fetch: fetcher, reload: () => reloads++,
    setTimer: (fn, ms) => { const id = ++next; timers.set(id, { fn, ms }); return id; },
    clearTimer: id => timers.delete(id),
  });
  return { stop, timers, get reloads() { return reloads; }, async poll() {
    const [id, timer] = [...timers].find(([, t]) => t.ms === 800);
    timers.delete(id); await timer.fn();
  } };
}
test("development reload waits through outages and malformed replies, reloads once for a new build", async () => {
  const replies = [new Error("offline"), { status: 503 }, { status: 200, text: async () => "invalid" },
    { status: 200, text: async () => JSON.stringify({ revision }) },
    { status: 200, text: async () => JSON.stringify({ revision: "b".repeat(32) }) }];
  const h = harness(async (url, options) => {
    assert.equal(url, "/__dev/revision.json");
    assert.equal(options.credentials, "omit"); assert.equal(options.redirect, "error");
    assert.equal(options.headers, undefined);
    const reply = replies.shift(); if (reply instanceof Error) throw reply; return reply;
  });
  for (let i = 0; i < 4; i++) { await h.poll(); assert.equal(h.reloads, 0); }
  await h.poll(); assert.equal(h.reloads, 1); assert.equal(h.timers.size, 0);
});
test("page exit cancels an in-flight poll and cannot reload later", async () => {
  let finish, signal;
  const h = harness((url, options) => { signal = options.signal; return new Promise(resolve => { finish = resolve; }); });
  const pending = h.poll(); h.stop(); assert.equal(signal.aborted, true);
  finish({ status: 200, text: async () => JSON.stringify({ revision: "b".repeat(32) }) });
  await pending; assert.equal(h.reloads, 0); assert.equal(h.timers.size, 0);
});
