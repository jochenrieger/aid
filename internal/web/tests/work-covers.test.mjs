import test from "node:test";
import assert from "node:assert/strict";
import { COVER_BYTES, COVER_ENTRIES, COVER_REQUESTS, createCovers } from "../static/work-covers.js";
import { deferred, flush } from "./work-helpers.mjs";

const STAMP = "2026-10-13T08:50:00Z";
function setup(options = {}) {
  let minted = 0;
  const calls = [], revoked = [], waiting = new Map();
  const covers = createCovers({
    load: (name, signal) => {
      calls.push(name);
      const gate = deferred();
      waiting.set(name, gate);
      signal.addEventListener("abort", () => gate.reject(new Error("aborted")));
      return gate.promise;
    },
    createURL: () => `blob:http://127.0.0.1/${++minted}`, revokeURL: url => revoked.push(url), ...options
  });
  const answer = async (name, size = 10) => { waiting.get(name).resolve(size === null ? null : { size }); await flush(); };
  return { covers, calls, revoked, waiting, answer, minted: () => minted };
}

test("the bounds are four requests, 128 covers and 64 MiB", () => {
  assert.deepEqual([COVER_REQUESTS, COVER_ENTRIES, COVER_BYTES], [4, 128, 64 * 1024 * 1024]);
});

test("a cover is fetched once for every card that asks, minted as a trusted address and revoked when nothing names it", async () => {
  const h = setup();
  const one = h.covers.acquire("a.png", STAMP), two = h.covers.acquire("a.png", STAMP);
  await flush();
  assert.deepEqual(h.calls, ["a.png"], "shared requests are deduplicated");
  await h.answer("a.png");
  const [first, second] = await Promise.all([one, two]);
  assert.equal(first.url, second.url);
  assert.equal(h.covers.trusted.has(first.url), true);
  const again = await h.covers.acquire("a.png", STAMP);
  assert.deepEqual([again.url, h.calls.length, h.minted()], [first.url, 1, 1], "a held cover is reused without a request");
  first.release(); first.release(); second.release();
  h.covers.keep(new Set());
  assert.deepEqual(h.revoked, [], "a cover a card still shows is not revoked");
  assert.equal(await h.covers.acquire("a.png", STAMP), null, "a cover the projection dropped is not handed out again");
  again.release();
  assert.deepEqual(h.revoked, [first.url], "it goes when its last card releases it");
  assert.equal(h.covers.trusted.size, 0);
  assert.equal(h.covers.size, 0);
});

test("a changed capture time is another cover and the old one leaves with the projection that named it", async () => {
  const h = setup();
  const old = h.covers.acquire("a.png", STAMP);
  await flush(); await h.answer("a.png");
  const held = await old;
  held.release();
  h.covers.keep(new Set([`a.png\n2026-10-14T00:00:00Z`]));
  assert.deepEqual(h.revoked, [held.url]);
  const next = h.covers.acquire("a.png", "2026-10-14T00:00:00Z");
  await flush();
  assert.equal(h.calls.length, 2);
  await h.answer("a.png");
  assert.notEqual((await next).url, held.url);
});

test("names outside the cover pattern are never requested", async () => {
  const h = setup();
  for (const name of ["../a.png", "A.PNG", "a.svg", "", null, "a.png?x=1", "https://elsewhere.invalid/a.png"]) assert.equal(await h.covers.acquire(name, STAMP), null);
  assert.deepEqual(h.calls, []);
});

test("at most four requests run and the rest wait their turn", async () => {
  const h = setup();
  const asked = Array.from({ length: 7 }, (_, i) => h.covers.acquire(`c${i}.png`, STAMP));
  await flush();
  assert.deepEqual(h.calls, ["c0.png", "c1.png", "c2.png", "c3.png"]);
  await h.answer("c0.png");
  assert.deepEqual(h.calls.length, 5);
  for (const name of ["c1.png", "c2.png", "c3.png", "c4.png"]) await h.answer(name);
  for (const name of ["c5.png", "c6.png"]) await h.answer(name);
  assert.equal((await Promise.all(asked)).every(Boolean), true);
});

test("a failure is remembered until Reload asks again", async () => {
  const h = setup();
  const first = h.covers.acquire("a.png", STAMP);
  await flush(); await h.answer("a.png", null);
  assert.equal(await first, null);
  assert.equal(await h.covers.acquire("a.png", STAMP), null);
  assert.equal(h.calls.length, 1, "no second request before a reload");
  h.covers.retry();
  const second = h.covers.acquire("a.png", STAMP);
  await flush();
  assert.equal(h.calls.length, 2);
  await h.answer("a.png");
  assert.ok((await second).url);
  const thrown = setup({ load: async () => { throw new Error("network"); } });
  assert.equal(await thrown.covers.acquire("b.png", STAMP), null);
});

test("room is made from covers no card shows; when every held cover is shown a further one is deferred, not failed", async () => {
  const h = setup({ entries: 2 });
  const load = async name => { const asked = h.covers.acquire(name, STAMP); await flush(); if (h.waiting.has(name) && h.calls.at(-1) === name) await h.answer(name); return asked; };
  const a = await load("a.png"), b = await load("b.png");
  assert.equal(await h.covers.acquire("c.png", STAMP), null, "both covers are shown: the third is not loaded");
  assert.deepEqual([h.calls.length, h.revoked.length], [2, 0], "and no shown cover was revoked for it");
  a.release();
  const c = await load("c.png");
  assert.ok(c.url, "once a card let go, the unshown cover made room");
  assert.deepEqual(h.revoked, [a.url]);
  assert.equal(h.covers.trusted.has(a.url), false);
  assert.equal(h.covers.size, 2);
  b.release(); c.release();

  const bytes = setup({ bytes: 100 });
  const big = bytes.covers.acquire("big.png", STAMP);
  await flush(); await bytes.answer("big.png", 80);
  const shown = await big;
  const more = bytes.covers.acquire("more.png", STAMP);
  await flush(); await bytes.answer("more.png", 30);
  assert.equal(await more, null, "the byte bound holds while the big cover is shown");
  assert.equal(bytes.minted(), 1, "the blob that did not fit was never minted");
  shown.release();
  const retry = bytes.covers.acquire("more.png", STAMP);
  await flush(); await bytes.answer("more.png", 30);
  assert.ok((await retry).url, "a deferred cover is asked again by the next list");
  assert.deepEqual(bytes.revoked, [shown.url]);
  assert.equal(bytes.covers.bytes, 30);
});

test("a reset revokes every address, shown or not, ends every request and lets no late answer mint or stay", async () => {
  const h = setup();
  const shownAsk = h.covers.acquire("shown.png", STAMP);
  await flush(); await h.answer("shown.png");
  const shown = await shownAsk;
  const flying = h.covers.acquire("flying.png", STAMP);
  const queued = Array.from({ length: 5 }, (_, i) => h.covers.acquire(`q${i}.png`, STAMP));
  await flush();
  const aborted = [];
  for (const [name, gate] of h.waiting) gate.promise.catch(() => aborted.push(name));
  h.covers.reset();
  await flush();
  assert.deepEqual(h.revoked, [shown.url], "the shown cover is revoked on logout, privacy reset and page hide");
  assert.equal(h.covers.trusted.size, 0);
  assert.ok(aborted.includes("flying.png"));
  assert.equal(await flying, null);
  assert.deepEqual(await Promise.all(queued), [null, null, null, null, null], "waiting requests end instead of hanging");
  assert.equal(h.minted(), 1, "nothing was minted after the reset");
  shown.release();
  assert.deepEqual(h.revoked, [shown.url], "a late release revokes nothing twice");

  // A load that ignores the abort and answers late still leaves nothing behind.
  const late = deferred(); let minted = 0;
  const stubborn = createCovers({ load: () => late.promise, createURL: () => `blob:late/${++minted}`, revokeURL: () => {} });
  const ask = stubborn.acquire("slow.png", STAMP);
  await flush();
  stubborn.reset();
  late.resolve({ size: 5 });
  assert.equal(await ask, null);
  assert.deepEqual([minted, stubborn.trusted.size, stubborn.size], [0, 0, 0]);
  // After a reset the cover can be asked for again by the next session.
  const fresh = setup();
  fresh.covers.reset();
  const next = fresh.covers.acquire("a.png", STAMP);
  await flush(); await fresh.answer("a.png");
  assert.ok((await next).url);
});

test("a cover the projection drops while it is asked for is never minted, even by a loader that ignores the abort", async () => {
  // The loader here resolves whatever its signal says.
  const gates = new Map(); let minted = 0; const revoked = [], aborted = [];
  const covers = createCovers({
    load: (name, signal) => { const gate = deferred(); gates.set(name, gate); signal.addEventListener("abort", () => aborted.push(name)); return gate.promise; },
    createURL: () => `blob:stale/${++minted}`, revokeURL: url => revoked.push(url)
  });
  covers.keep(new Set([`removed.png\n${STAMP}`, `kept.png\n${STAMP}`]));
  const removed = covers.acquire("removed.png", STAMP), second = covers.acquire("removed.png", STAMP), kept = covers.acquire("kept.png", STAMP);
  await flush();
  covers.keep(new Set([`kept.png\n${STAMP}`]));
  assert.deepEqual(aborted, ["removed.png"], "the dropped request is cancelled, the named one is not");
  assert.equal(covers.loading, 1);
  gates.get("removed.png").resolve({ size: 10 });
  gates.get("kept.png").resolve({ size: 10 });
  await flush();
  assert.deepEqual([await removed, await second], [null, null], "no card gets the dropped cover");
  const shown = await kept;
  assert.deepEqual([minted, covers.size, covers.trusted.size, covers.bytes], [1, 1, 1, 10], "only the named cover was minted and is held");
  assert.equal(covers.trusted.has(shown.url), true);
  assert.equal(await covers.acquire("removed.png", STAMP), null, "a cover outside the projection is not asked for");
  assert.equal(gates.size, 2);
  // Dropping is not a failure: a projection that names the cover again gets it with a new request.
  covers.keep(new Set([`removed.png\n${STAMP}`, `kept.png\n${STAMP}`]));
  const again = covers.acquire("removed.png", STAMP);
  await flush();
  gates.get("removed.png").resolve({ size: 10 });
  assert.ok((await again).url);
  assert.deepEqual(revoked, [], "the cover a card shows was never revoked meanwhile");
});

test("a changed capture time drops the request for the old capture and its late answer leaves nothing", async () => {
  const answers = []; let minted = 0;
  const covers = createCovers({ load: () => { const gate = deferred(); answers.push(gate); return gate.promise; }, createURL: () => `blob:capture/${++minted}`, revokeURL: () => {} });
  covers.keep(new Set([`a.png\nt1`]));
  const old = covers.acquire("a.png", "t1");
  await flush();
  covers.keep(new Set([`a.png\nt2`]));
  const next = covers.acquire("a.png", "t2");
  await flush();
  assert.equal(answers.length, 2, "the new capture is its own request");
  answers[1].resolve({ size: 4 });
  const shown = await next;
  answers[0].resolve({ size: 4 });
  await flush();
  assert.equal(await old, null);
  assert.deepEqual([minted, covers.size, covers.bytes, [...covers.trusted]], [1, 1, 4, [shown.url]], "only the current capture is minted, trusted and held");
  // The same when the old capture answers first.
  const late = createCovers({ load: () => { const gate = deferred(); answers.push(gate); return gate.promise; }, createURL: () => `blob:capture/${++minted}`, revokeURL: () => {} });
  late.keep(new Set([`a.png\nt1`]));
  const first = late.acquire("a.png", "t1");
  await flush();
  late.keep(new Set([`a.png\nt2`]));
  answers.at(-1).resolve({ size: 4 });
  await flush();
  assert.deepEqual([await first, late.size, late.trusted.size, minted], [null, 0, 0, 1]);
});

test("a request still waiting for a slot when its cover is dropped never starts", async () => {
  const h = setup();
  h.covers.keep(new Set(Array.from({ length: 6 }, (_, i) => `c${i}.png\n${STAMP}`)));
  const asked = Array.from({ length: 6 }, (_, i) => h.covers.acquire(`c${i}.png`, STAMP));
  await flush();
  h.covers.keep(new Set([`c0.png\n${STAMP}`]));
  await flush();
  await h.answer("c0.png");
  for (const name of ["c1.png", "c2.png", "c3.png"]) h.waiting.get(name).resolve({ size: 10 });
  const results = await Promise.all(asked);
  assert.deepEqual(results.map(Boolean), [true, false, false, false, false, false]);
  assert.deepEqual(h.calls, ["c0.png", "c1.png", "c2.png", "c3.png"], "the two that waited were never requested");
  assert.deepEqual([h.minted(), h.covers.size, h.covers.loading], [1, 1, 0]);
});

test("pausing or hiding cancels in-flight covers without marking them failed, holds queued ones, and resumes them cleanly", async () => {
  let visible = true;
  let minted = 0;
  const calls = [], revoked = [], waiting = new Map();
  const covers = createCovers({
    canLoad: () => visible,
    load: (name, signal, hooks) => {
      calls.push(name);
      const gate = deferred();
      waiting.set(name, { gate, hooks, signal });
      signal.addEventListener("abort", () => {
        hooks?.cancel?.();
        gate.resolve(null);
      }, { once: true });
      return gate.promise;
    },
    createURL: () => `blob:http://127.0.0.1/${++minted}`,
    revokeURL: url => revoked.push(url)
  });

  // Start 6 requests: 4 active, 2 queued.
  const asks = Array.from({ length: 6 }, (_, i) => covers.acquire(`c${i}.png`, STAMP));
  await flush();
  assert.deepEqual(calls, ["c0.png", "c1.png", "c2.png", "c3.png"]);

  // Simulate tab hide: client cancels in-flight covers first, then host calls pause().
  visible = false;
  waiting.get("c0.png").hooks.cancel();
  waiting.get("c0.png").gate.resolve(null);
  covers.pause();
  await flush();

  // Queued c4 and c5 must not have started while hidden/paused.
  assert.deepEqual(calls, ["c0.png", "c1.png", "c2.png", "c3.png"], "queued covers never start while hidden");
  assert.equal(covers.loading, 6, "cancelled and queued covers stay pending rather than failing");

  // Resume: all 6 covers fetch and resolve without any false failure.
  visible = true;
  covers.resume();
  await flush();
  assert.equal(calls.length, 8, "first 4 covers restarted on resume");
  for (let i = 0; i < 6; i++) {
    while (!waiting.has(`c${i}.png`) || waiting.get(`c${i}.png`).signal.aborted) await flush();
    waiting.get(`c${i}.png`).gate.resolve({ size: 12 });
    await flush();
  }
  const results = await Promise.all(asks);
  assert.equal(results.every(r => r && typeof r.url === "string"), true, "all paused and cancelled covers resolve after resume");
  assert.equal(covers.size, 6);
  for (const r of results) r.release();
});
