import test from "node:test";
import assert from "node:assert/strict";
import { CHOICE_DEADLINE, REQUEST_TIMEOUT, createWorkPreferences } from "../static/work-preferences.js";
import { PREFERENCE_NOTICES as WORDS, defaultPreferences, samePreferences, workKeys } from "../static/work-model.js";
import { createWorkStore } from "../static/work-store.js";
import { deferred, entry, flush, memoryLocks, memoryStorage } from "./work-helpers.mjs";

// Everything here is synthetic: a scripted client in place of the network, a storage area in memory and a clock
// the test moves. service is what a synthetic AID holds; a scripted answer replaces its own for one request.
const KEYS = workKeys(false);
const prefs = (pins = [], extra = {}) => ({ pins, view: "compact", filters: { group: "favourites" }, collectionsVersion: 2, ...extra });
const copy = value => JSON.parse(JSON.stringify(value));
function harness({ storage = {}, service = {} } = {}) {
  const area = memoryStorage(storage), store = createWorkStore({ storage: () => area, locks: () => memoryLocks() });
  const svc = { available: true, persistent: true, reason: null, revision: 0, preferences: null, ...service };
  const envelope = () => svc.available ? { available: true, persistent: svc.persistent, reason: svc.reason, revision: svc.revision, preferences: copy(svc.preferences) }
    : { available: false, persistent: svc.persistent, reason: svc.reason, revision: 0, preferences: null };
  // The service's own rule for a save.
  const take = ({ ifRevision, preferences }) => {
    if (ifRevision !== svc.revision) return { outcome: "conflict" };
    if (!samePreferences(svc.preferences, preferences)) { svc.revision += 1; svc.preferences = copy(preferences); }
    return { outcome: "saved", envelope: envelope() };
  };
  const calls = [], reads = [], saves = [];
  const client = {
    async readWorkPreferences({ timeout } = {}) { calls.push({ kind: "read", timeout }); const scripted = reads.shift(); return scripted ? scripted() : envelope(); },
    async saveWorkPreferences(request, { timeout } = {}) { calls.push({ kind: "save", ...copy(request), timeout }); const scripted = saves.shift(); return scripted ? scripted(request) : take(request); }
  };
  let time = 0, nextTimer = 0;
  const timers = new Map();
  const log = { mounts: [], updates: [], reports: 0 };
  const flags = { due: false, entries: ["a", "b", "c", "d", "e"].map(id => entry(id)) };
  const controller = createWorkPreferences({
    client, store: () => store, now: () => time,
    setTimer: (run, delay) => { const id = ++nextTimer; timers.set(id, { run, at: time + delay }); return id; }, clearTimer: id => timers.delete(id),
    entries: () => flags.entries, catalogueDue: () => flags.due,
    mount: () => log.mounts.push(copy(controller.value)), update: () => log.updates.push(controller.value.pins.join(",")), report: () => { log.reports += 1; }
  });
  // Moves the clock and runs the timers that are due, in their order.
  const advance = async ms => {
    time += ms;
    for (const [id, timer] of [...timers].sort((a, b) => a[1].at - b[1].at)) if (timer.at <= time && timers.has(id)) { timers.delete(id); timer.run(); }
    await flush();
  };
  const kinds = () => calls.map(call => call.kind);
  return { area, store, svc, envelope, take, calls, kinds, reads, saves, timers, log, flags, advance, prefs: controller, get time() { return time; } };
}
// A session whose first read has ended: the launcher is mounted.
async function mounted(options) {
  const h = harness(options);
  h.prefs.begin();
  await h.prefs.read();
  h.calls.length = 0;
  assert.deepEqual(h.log.updates, [], "the mount took what was read: nothing is handed over a second time");
  return h;
}
const outcome = promise => promise.then(() => "fulfilled", () => "rejected");
const held = () => { const gate = deferred(); return { answer: () => gate.promise, release: gate.resolve }; };
const cached = h => JSON.parse(h.area.data.get(KEYS.cache) ?? "null");

test("one choice is active, the others wait in order, and each is computed from the held value when its turn comes", async () => {
  const h = await mounted();
  const first = held();
  h.saves.push(request => first.answer().then(() => h.take(request)));
  const results = [outcome(h.prefs.pin("a", true)), outcome(h.prefs.pin("b", true)), outcome(h.prefs.reorder(["b", "a"]))];
  h.prefs.group("projects");
  h.prefs.view("cards");
  await flush();
  assert.deepEqual(h.calls, [{ kind: "save", ifRevision: 0, preferences: prefs(["a"]), timeout: REQUEST_TIMEOUT }], "one request, sent at once");
  assert.deepEqual(h.log.updates, [], "a favourite is not shown before AID confirmed it");
  first.release();
  assert.deepEqual(await Promise.all(results), ["fulfilled", "fulfilled", "fulfilled"]);
  await flush();
  assert.deepEqual(h.calls.map(call => [call.ifRevision, call.preferences.pins.join(","), call.preferences.filters.group, call.preferences.view]),
    [[0, "a", "favourites", "compact"], [1, "a,b", "favourites", "compact"], [2, "b,a", "favourites", "compact"], [3, "b,a", "projects", "compact"], [4, "b,a", "projects", "cards"]]);
  assert.deepEqual(h.svc.preferences, prefs(["b", "a"], { view: "cards", filters: { group: "projects" } }));
  assert.deepEqual(cached(h), { revision: 5, preferences: h.svc.preferences }, "the cache follows every accepted save");
  assert.deepEqual(h.prefs.notices, []);
  assert.equal(h.log.mounts.length, 1, "no change of preferences mounts the launcher anew");
});

test("a choice that changes nothing sends nothing and counts as confirmed", async () => {
  const h = await mounted({ service: { revision: 4, preferences: prefs(["a", "b"], { view: "cards" }) } });
  assert.deepEqual(await Promise.all([outcome(h.prefs.pin("a", true)), outcome(h.prefs.pin("c", false)), outcome(h.prefs.reorder(["a", "b"]))]), ["fulfilled", "fulfilled", "fulfilled"]);
  h.prefs.view("cards");
  h.prefs.group("favourites");
  await flush();
  assert.deepEqual(h.calls, []);
});

test("a read asked for from outside while choices are active or waiting is made once, after the queue has emptied", async () => {
  const h = await mounted();
  const first = held();
  h.saves.push(request => first.answer().then(() => h.take(request)));
  const results = [outcome(h.prefs.pin("a", true)), outcome(h.prefs.pin("b", true))];
  void h.prefs.read(); void h.prefs.reload(); h.prefs.storage();
  await flush();
  assert.deepEqual(h.kinds(), ["save"], "no read is sent while a choice is active");
  first.release();
  await Promise.all(results);
  await flush();
  assert.deepEqual(h.kinds(), ["save", "save", "read"], "one read, after the last choice");
  // A read that a sent save ended is made after the queue as well.
  const slow = held();
  h.reads.push(() => slow.answer().then(() => null));
  void h.prefs.read();
  const pinned = outcome(h.prefs.pin("c", true));
  slow.release();
  await pinned;
  await flush();
  assert.deepEqual(h.kinds().slice(3), ["read", "save", "read"]);
});

test("the active choice's recovery read is made while the others wait", async () => {
  const h = await mounted();
  h.saves.push(() => ({ outcome: "failed" }));
  const results = [outcome(h.prefs.pin("a", true)), outcome(h.prefs.pin("b", true))];
  assert.deepEqual(await Promise.all(results), ["rejected", "fulfilled"]);
  assert.deepEqual(h.kinds(), ["save", "read", "save"], "the read follows the failed save, before the waiting choice");
  assert.deepEqual(h.svc.preferences.pins, ["b"]);
});

test("a conflict on a favourite, a list form or a tab is retried once with its captured target", async () => {
  const h = await mounted({ service: { revision: 1, preferences: prefs(["a"]) } });
  // Another browser pinned c and chose another tab meanwhile.
  Object.assign(h.svc, { revision: 3, preferences: prefs(["a", "c"], { filters: { group: "all" } }) });
  assert.equal(await outcome(h.prefs.pin("b", true)), "fulfilled");
  assert.deepEqual(h.calls.map(call => [call.kind, call.ifRevision ?? null, call.preferences?.pins.join(",") ?? null]), [["save", 1, "a,b"], ["read", null, null], ["save", 3, "a,c,b"]]);
  assert.deepEqual(h.svc.preferences, prefs(["a", "c", "b"], { filters: { group: "all" } }), "the other browser's choices stand beside this one");
  assert.deepEqual(h.prefs.notices, []);
  // An unpin, a list form and a tab alike.
  for (const choose of [() => h.prefs.pin("a", false), () => { h.prefs.view("cards"); }, () => { h.prefs.group("helper"); }]) {
    h.calls.length = 0;
    h.svc.revision += 1;
    await choose();
    await flush();
    assert.deepEqual(h.kinds(), ["save", "read", "save"]);
  }
  assert.deepEqual(h.svc.preferences, prefs(["c", "b"], { view: "cards", filters: { group: "helper" } }));
});

test("a conflict whose newer value already has the choice is confirmed without a second request", async () => {
  const h = await mounted({ service: { revision: 1, preferences: prefs(["a"]) } });
  Object.assign(h.svc, { revision: 2, preferences: prefs(["a", "b"]) });
  assert.equal(await outcome(h.prefs.pin("b", true)), "fulfilled");
  assert.deepEqual(h.kinds(), ["save", "read"]);
  assert.deepEqual(h.prefs.value.pins, ["a", "b"]);
  assert.deepEqual(h.log.updates.at(-1), "a,b", "what the read brought is shown");
});

test("a second conflict makes one more read, shows that read's state with the conflict words and is not applied", async () => {
  const h = await mounted({ service: { revision: 1, preferences: prefs(["a"]) } });
  Object.assign(h.svc, { revision: 2, preferences: prefs(["a", "c"]) });
  // While the retry is on its way the other browser saves again.
  h.saves.push(request => h.take(request), request => { Object.assign(h.svc, { revision: 3, preferences: prefs(["c", "d"]) }); return h.take(request); });
  assert.equal(await outcome(h.prefs.pin("b", true)), "rejected");
  assert.deepEqual(h.kinds(), ["save", "read", "save", "read"], "two saves and two reads, and nothing is sent again");
  assert.deepEqual([h.prefs.value.pins, h.log.updates.at(-1), cached(h).revision], [["c", "d"], "c,d", 3], "the state of the further read is shown, not the one after the first conflict");
  assert.deepEqual(h.prefs.notices, [WORDS.conflict]);
  await flush();
  assert.equal(h.calls.length, 4);
});

test("a reorder is retried only on the order it was made on", async () => {
  const stands = await mounted({ service: { revision: 1, preferences: prefs(["a", "b", "c"]) } });
  // A mere tab click in the other browser: the favourites and their order are the ones the reorder was made on.
  Object.assign(stands.svc, { revision: 2, preferences: prefs(["a", "b", "c"], { filters: { group: "all" } }) });
  assert.equal(await outcome(stands.prefs.reorder(["c", "a", "b"])), "fulfilled");
  assert.deepEqual(stands.kinds(), ["save", "read", "save"]);
  assert.deepEqual(stands.svc.preferences, prefs(["c", "a", "b"], { filters: { group: "all" } }));

  const changed = await mounted({ service: { revision: 1, preferences: prefs(["a", "b", "c"]) } });
  Object.assign(changed.svc, { revision: 2, preferences: prefs(["b", "a", "c"]) });
  assert.equal(await outcome(changed.prefs.reorder(["c", "a", "b"])), "rejected");
  assert.deepEqual(changed.kinds(), ["save", "read"], "nothing is retried on a changed order");
  assert.deepEqual([changed.prefs.notices, changed.prefs.value.pins, changed.svc.preferences.pins], [[WORDS.reorder], ["b", "a", "c"], ["b", "a", "c"]]);
  // A favourite fewer is a changed order too.
  const fewer = await mounted({ service: { revision: 1, preferences: prefs(["a", "b", "c"]) } });
  Object.assign(fewer.svc, { revision: 2, preferences: prefs(["a", "b"]) });
  assert.equal(await outcome(fewer.prefs.reorder(["c", "a", "b"])), "rejected");
  assert.deepEqual([fewer.kinds(), fewer.prefs.notices], [["save", "read"], [WORDS.reorder]]);
});

test("no retry after failed, refused or unknown: one recovery read, its state shown with the outcome's words", async () => {
  for (const [result, words] of [["failed", WORDS.failed], ["refused", WORDS.refused], ["unknown", WORDS.unknown], ["unavailable", WORDS.failed], ["busy", WORDS.failed]]) {
    const h = await mounted({ service: { revision: 1, preferences: prefs(["a"]) } });
    h.saves.push(() => ({ outcome: result }));
    assert.equal(await outcome(h.prefs.pin("b", true)), "rejected", result);
    assert.deepEqual([h.kinds(), h.prefs.notices, h.prefs.value.pins], [["save", "read"], [words], ["a"]], result);
  }
  // After unknown the read shows the favourite if the write did land. The promise is still rejected.
  const landed = await mounted({ service: { revision: 1, preferences: prefs(["a"]) } });
  landed.saves.push(request => { landed.take(request); return { outcome: "unknown" }; });
  assert.equal(await outcome(landed.prefs.pin("b", true)), "rejected");
  assert.deepEqual([landed.kinds(), landed.prefs.notices, landed.prefs.value.pins, landed.log.updates.at(-1), cached(landed).revision], [["save", "read"], [WORDS.unknown], ["a", "b"], "a,b", 2]);
  // The next accepted save clears the notice, and so does Reload.
  assert.equal(await outcome(landed.prefs.pin("c", true)), "fulfilled");
  assert.deepEqual(landed.prefs.notices, []);
  landed.saves.push(() => ({ outcome: "refused" }));
  await outcome(landed.prefs.pin("d", true));
  assert.deepEqual(landed.prefs.notices, [WORDS.refused]);
  await landed.prefs.reload();
  assert.deepEqual(landed.prefs.notices, []);
});

test("a recovery read without an accepted answer ends the active and every waiting choice as not applied", async () => {
  // The read failed, was not made because the page is hidden or Work was left, or timed out.
  for (const [result, read, words] of [["failed", () => ({ problem: "network" }), WORDS.unread], ["refused", () => null, WORDS.unread], ["conflict", () => null, WORDS.unread],
    ["unavailable", () => ({ problem: "timeout" }), WORDS.unread], ["unknown", () => null, WORDS.unknownUnread], ["unknown", () => ({ problem: "data" }), WORDS.unknownUnread]]) {
    const h = await mounted({ service: { revision: 1, preferences: prefs(["a"]) } });
    h.saves.push(() => ({ outcome: result }));
    h.reads.push(read);
    const results = [outcome(h.prefs.pin("b", true)), outcome(h.prefs.pin("c", true)), outcome(h.prefs.reorder(["a"]))];
    h.prefs.view("cards");
    assert.deepEqual(await Promise.all(results), ["rejected", "rejected", "rejected"], result);
    await flush();
    assert.deepEqual(h.kinds(), ["save", "read"], "the waiting choices end without a request");
    assert.equal(h.prefs.notices.includes(`${words} ${WORDS.waiting}`), true, `${result}: ${h.prefs.notices}`);
    assert.deepEqual(h.svc.preferences.pins, ["a"]);
  }
  // Without a waiting choice the sentence stands alone.
  const alone = await mounted({ service: { revision: 1, preferences: prefs(["a"]) } });
  alone.saves.push(() => ({ outcome: "failed" }));
  alone.reads.push(() => null);
  await outcome(alone.prefs.pin("b", true));
  assert.deepEqual(alone.prefs.notices, [WORDS.unread]);
  // A second conflict whose further read brings nothing ends the same way.
  const twice = await mounted({ service: { revision: 1, preferences: prefs(["a"]) } });
  twice.svc.revision = 2;
  twice.saves.push(request => twice.take(request), () => ({ outcome: "conflict" }));
  twice.reads.push(() => twice.envelope(), () => ({ problem: "network" }));
  assert.equal(await outcome(twice.prefs.pin("b", true)), "rejected");
  assert.deepEqual([twice.kinds(), twice.prefs.notices.at(-1)], [["save", "read", "save", "read"], WORDS.unread]);
});

test("one deadline per choice: 12 seconds from its first request, each request with its 4 seconds or the time left", async () => {
  const h = await mounted({ service: { revision: 1, preferences: prefs(["a"]) } });
  assert.deepEqual([CHOICE_DEADLINE, REQUEST_TIMEOUT], [12000, 4000]);
  h.svc.revision = 2;
  const save = held(), read = held(), retry = held();
  h.saves.push(request => save.answer().then(() => h.take(request)), () => retry.answer());
  h.reads.push(() => read.answer().then(() => h.envelope()));
  const results = [outcome(h.prefs.pin("b", true)), outcome(h.prefs.pin("c", true))];
  h.prefs.group("all");
  await h.advance(3500);
  save.release(); await flush();
  await h.advance(4000);
  read.release(); await flush();
  await h.advance(1500);
  // 9 seconds have passed. The retry was sent at 7.5 seconds with its full 4 seconds and does not answer.
  assert.deepEqual(h.calls.map(call => [call.kind, call.timeout]), [["save", 4000], ["read", 4000], ["save", 4000]]);
  await h.advance(2999);
  assert.equal(h.prefs.notices.length, 0, "nothing is said before the deadline");
  const before = h.log.reports;
  await h.advance(1);
  assert.deepEqual(await Promise.all(results), ["rejected", "rejected"], "the active choice ends at 12 seconds, and the waiting ones with it");
  assert.deepEqual(h.prefs.notices, [`${WORDS.deadline} ${WORDS.waiting}`]);
  assert.equal(h.log.reports > before, true, "the page is told at the deadline");
  // A late answer changes nothing, and nothing further is sent.
  retry.release({ outcome: "saved", envelope: { available: true, persistent: true, reason: null, revision: 3, preferences: prefs(["a", "b"]) } });
  await h.advance(5000);
  assert.deepEqual([h.kinds(), h.prefs.value.pins, cached(h).revision, h.prefs.notices], [["save", "read", "save"], ["a"], 2, [`${WORDS.deadline} ${WORDS.waiting}`]]);
  // The next choice has its own deadline.
  h.svc.revision = 9;
  assert.equal(await outcome(h.prefs.pin("d", true)), "fulfilled");
  assert.deepEqual(h.calls.slice(3).map(call => [call.kind, call.timeout]), [["save", 4000], ["read", 4000], ["save", 4000]]);

  // The fourth request has only the time that is left, and the deadline ends the choice while it is on its way.
  const edge = await mounted({ service: { revision: 1, preferences: prefs(["a"]) } });
  const first = held(), second = held(), third = held();
  edge.svc.revision = 2;
  edge.saves.push(() => first.answer().then(() => ({ outcome: "conflict" })), () => third.answer().then(() => ({ outcome: "conflict" })));
  edge.reads.push(() => second.answer().then(() => edge.envelope()), () => new Promise(() => {}));
  const pinned = outcome(edge.prefs.pin("b", true));
  await edge.advance(4000); first.release(); await flush();
  await edge.advance(4000); second.release(); await flush();
  await edge.advance(3999); third.release(); await flush();
  assert.deepEqual(edge.calls.map(call => [call.kind, call.timeout]), [["save", 4000], ["read", 4000], ["save", 4000], ["read", 1]]);
  await edge.advance(1);
  assert.equal(await pinned, "rejected");
  assert.deepEqual(edge.prefs.notices, [WORDS.deadline]);
  // A choice that needs no request starts no deadline.
  const quiet = await mounted({ service: { revision: 1, preferences: prefs(["a"]) } });
  await quiet.prefs.pin("a", true);
  assert.equal(quiet.timers.size, 0);
  // A confirmed choice leaves no timer behind.
  await quiet.prefs.pin("b", true);
  assert.equal(quiet.timers.size, 0);
});

test("the promise of a choice settles as the table says, and none is left pending", async () => {
  // Saved: fulfilled after the answer is the held value, the cache is written and the launcher was handed it.
  const h = await mounted({ service: { revision: 1, preferences: prefs(["a"]) } });
  let seen = null;
  await h.prefs.pin("b", true).then(() => { seen = [h.prefs.value.pins, cached(h), h.log.updates.at(-1)]; });
  assert.deepEqual(seen, [["a", "b"], { revision: 2, preferences: prefs(["a", "b"]) }, "a,b"]);
  assert.equal(await outcome(h.prefs.reorder(["b", "a"])), "fulfilled");
  assert.deepEqual([h.prefs.value.pins, cached(h).revision, h.log.updates.at(-1)], [["b", "a"], 3, "b,a"]);
  // togglePin and reorderPins throw: rejected without a request.
  h.calls.length = 0;
  h.flags.entries = [entry("a"), entry("b"), entry("dup"), entry("dup")];
  assert.deepEqual(await Promise.all([outcome(h.prefs.pin("dup", true)), outcome(h.prefs.pin("absent", true)), outcome(h.prefs.reorder(["a", "x"])), outcome(h.prefs.reorder(["a", "a"]))]), ["rejected", "rejected", "rejected", "rejected"]);
  h.flags.entries = null;
  assert.equal(await outcome(h.prefs.pin("a", false)), "rejected", "no catalogue is held");
  assert.deepEqual(h.calls, []);

  // Unavailable: while no accepted answer of a store that takes edits is held, a favourite or an order is refused
  // without a request, and a list form or tab applies to the page only.
  for (const service of [{ available: false, reason: "malformed" }, { revision: 2, preferences: prefs(["a", "b"]), reason: "durability-uncertain" }]) {
    const closed = await mounted({ service });
    assert.deepEqual(await Promise.all([outcome(closed.prefs.pin("a", true)), outcome(closed.prefs.reorder(["b", "a"]))]), ["rejected", "rejected"]);
    closed.prefs.view("cards"); closed.prefs.group("all");
    await flush();
    assert.deepEqual(closed.calls, []);
  }
  const unread = harness({ service: { revision: 1, preferences: prefs(["a"]) } });
  unread.prefs.begin();
  unread.reads.push(() => ({ problem: "network" }));
  await unread.prefs.read();
  assert.equal(await outcome(unread.prefs.pin("b", true)), "rejected");
  assert.deepEqual(unread.kinds(), ["read"]);

  // The session ends: the active and every waiting choice are rejected, and a late answer changes nothing.
  const ending = await mounted({ service: { revision: 1, preferences: prefs(["a"]) } });
  const gate = held();
  ending.saves.push(request => gate.answer().then(() => ending.take(request)));
  const open = [outcome(ending.prefs.pin("b", true)), outcome(ending.prefs.pin("c", true)), outcome(ending.prefs.reorder(["a"]))];
  ending.prefs.end();
  assert.deepEqual(await Promise.all(open), ["rejected", "rejected", "rejected"]);
  assert.equal(await outcome(ending.prefs.pin("d", true)), "rejected", "no choice is taken without a session");
  gate.release();
  await flush();
  assert.deepEqual([ending.kinds(), ending.prefs.notices, ending.prefs.value, ending.log.updates, ending.timers.size], [["save"], [], defaultPreferences(), [], 0]);
  assert.equal(ending.area.data.has(KEYS.cache), true, "the cache survives the session");
});

test("the launcher is mounted once, after the first read of the preferences has ended", async () => {
  // An accepted answer: the service's values, and the defaults when nothing is saved.
  const saved = prefs(["b", "a"], { view: "cards", filters: { group: "projects" } });
  const service = harness({ service: { revision: 5, preferences: saved }, storage: { [KEYS.cache]: JSON.stringify({ revision: 2, preferences: prefs(["stale"]) }) } });
  service.prefs.begin();
  assert.deepEqual([service.log.mounts, service.calls, service.prefs.awaited, service.prefs.value.pins], [[], [], true, ["stale"]], "begin reads the cache and mounts nothing");
  const reading = held();
  service.reads.push(() => reading.answer().then(() => service.envelope()));
  const read = service.prefs.read();
  await flush();
  assert.equal(service.log.mounts.length, 0, "nothing is mounted while the read is on its way");
  reading.release();
  await read;
  assert.deepEqual([service.log.mounts, service.prefs.awaited, cached(service)], [[saved], false, { revision: 5, preferences: saved }]);
  const nothing = harness({ storage: { [KEYS.cache]: JSON.stringify({ revision: 2, preferences: prefs(["stale"]) }) } });
  nothing.prefs.begin();
  await nothing.prefs.read();
  assert.deepEqual([nothing.log.mounts, nothing.area.data.has(KEYS.cache), nothing.prefs.notices], [[defaultPreferences()], false, []], "an available store that holds nothing replaces the cache");

  // A failed or timed-out read, or an unavailable store: the cache, or the defaults without one.
  const kept = { [KEYS.cache]: JSON.stringify({ revision: 2, preferences: saved }) };
  for (const [answer, withCache, without] of [
    [() => ({ problem: "network" }), WORDS.readFailedCache, WORDS.readFailed], [() => ({ problem: "timeout" }), WORDS.readFailedCache, WORDS.readFailed], [() => ({ problem: "schema" }), WORDS.readFailedCache, WORDS.readFailed],
    [() => ({ available: false, persistent: true, reason: "malformed", revision: 0, preferences: null }), "AID cannot keep favourites and layout now: its preferences file does not match the expected format. Its file was not changed. They are shown as this browser last saw them.",
      "AID cannot keep favourites and layout now: its preferences file does not match the expected format. Its file was not changed."]
  ]) {
    const cachedOne = harness({ storage: kept });
    cachedOne.prefs.begin(); cachedOne.reads.push(answer);
    await cachedOne.prefs.read();
    assert.deepEqual([cachedOne.log.mounts, cachedOne.prefs.notices, cachedOne.area.data.get(KEYS.cache)], [[saved], [withCache], kept[KEYS.cache]]);
    const bare = harness({ storage: { [KEYS.cache]: "{" } });
    bare.prefs.begin(); bare.reads.push(answer);
    await bare.prefs.read();
    assert.deepEqual([bare.log.mounts, bare.prefs.notices, bare.area.data.get(KEYS.cache)], [[defaultPreferences()], [without], "{"], "a cache that fails the strict rule counts as absent and is left");
  }
  // A memory store and a store after an uncertain write say so.
  const memory = await mounted({ service: { persistent: false, revision: 1, preferences: prefs(["a"]) } });
  assert.deepEqual([memory.log.mounts, memory.prefs.notices], [[prefs(["a"])], [WORDS.memory]]);
  const uncertain = await mounted({ service: { revision: 1, preferences: prefs(["a"]), reason: "durability-uncertain" } });
  assert.deepEqual([uncertain.log.mounts, uncertain.prefs.notices], [[prefs(["a"])], [WORDS.uncertain]]);

  // A read that was not made mounts nothing; the next one that ends does.
  const left = harness({ service: { revision: 1, preferences: prefs(["a"]) } });
  left.prefs.begin(); left.reads.push(() => null);
  await left.prefs.read();
  assert.deepEqual([left.log.mounts, left.prefs.awaited], [[], true]);
  await left.prefs.read();
  assert.equal(left.log.mounts.length, 1);
});

test("never a second mount: later answers reach the mounted launcher, and a list form or tab from elsewhere is held", async () => {
  const h = await mounted({ service: { revision: 1, preferences: prefs(["a"]) } });
  Object.assign(h.svc, { revision: 4, preferences: prefs(["b", "a"], { view: "cards", filters: { group: "all" } }) });
  await h.prefs.read();
  assert.deepEqual([h.log.mounts, h.log.updates.at(-1), h.prefs.value], [[prefs(["a"])], "b,a", prefs(["b", "a"], { view: "cards", filters: { group: "all" } })]);
  // A list form or a tab alone rebuilds nothing in the mounted launcher: it is held for the next mount.
  const handed = h.log.updates.length;
  Object.assign(h.svc, { revision: 5, preferences: prefs(["b", "a"], { view: "compact", filters: { group: "helper" } }) });
  await h.prefs.read();
  h.prefs.view("cards");
  await flush();
  assert.deepEqual([h.log.updates.length, h.prefs.value, h.svc.preferences.view], [handed, prefs(["b", "a"], { view: "cards", filters: { group: "helper" } }), "cards"]);
  // No revision comparison protects an older value: a memory store starts again at 0.
  Object.assign(h.svc, { revision: 0, preferences: null });
  await h.prefs.read();
  assert.deepEqual([h.prefs.value, h.area.data.has(KEYS.cache), h.log.updates.at(-1)], [defaultPreferences(), false, ""]);
  // After a failed read the page keeps what it shows and takes no choice until a read is accepted.
  Object.assign(h.svc, { revision: 1, preferences: prefs(["c"]) });
  await h.prefs.read();
  h.reads.push(() => ({ problem: "network" }));
  await h.prefs.read();
  assert.deepEqual([h.prefs.value.pins, h.prefs.notices, await outcome(h.prefs.pin("d", true))], [["c"], [WORDS.readFailedCache], "rejected"]);
  await h.prefs.read();
  assert.deepEqual([h.prefs.notices, await outcome(h.prefs.pin("d", true))], [[], "fulfilled"]);
  h.calls.length = 0; h.prefs.storage(); await flush(); assert.deepEqual(h.kinds(), ["read"], "a storage event for the cache reads the service again");
  assert.equal(h.log.mounts.length, 1);
});

test("with an entry named in the address and no catalogue held, the mount waits for the catalogue read", async () => {
  const h = harness({ service: { revision: 1, preferences: prefs(["a"], { filters: { group: "all" } }) } });
  h.prefs.begin();
  h.flags.due = true;
  await h.prefs.read();
  assert.deepEqual([h.log.mounts, h.prefs.awaited], [[], true], "the preferences are read and the launcher still waits");
  h.prefs.settle();
  assert.equal(h.log.mounts.length, 0, "while the catalogue read is on its way");
  // The catalogue read ended, with a catalogue or without one.
  h.flags.due = false;
  const told = h.log.reports;
  h.prefs.settle();
  assert.deepEqual([h.log.mounts, h.prefs.awaited], [[prefs(["a"], { filters: { group: "all" } })], false]);
  assert.equal(h.log.reports, told + 1, "the page is told when a mount that waited for the catalogue has happened, so its chip no longer states a pending read");
  h.prefs.settle();
  assert.deepEqual([h.log.mounts.length, h.log.reports], [1, told + 1]);
  // The catalogue answer that arrives first is held: the mount follows the preferences read.
  const first = harness();
  first.prefs.begin();
  first.prefs.settle();
  assert.equal(first.log.mounts.length, 0);
  await first.prefs.read();
  assert.equal(first.log.mounts.length, 1);
});
