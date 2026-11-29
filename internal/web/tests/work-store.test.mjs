import test from "node:test";
import assert from "node:assert/strict";
import { createWorkStore } from "../static/work-store.js";
import { workKeys } from "../static/work-model.js";
import { deferred, directory, entry, flush, memoryLocks, memoryStorage } from "./work-helpers.mjs";

const KEYS = workKeys(false);
// The keys of the retired one-time adoption (plan 022, unit 2): left in a browser, never read or written.
const RETIRED = ["aid.work.preferences.v1", "aid.work.adoption.v1", "aid.work.fixture.preferences.v1", "aid.work.fixture.adoption.v1"];
const prefs = pins => ({ pins, view: "compact", filters: { group: "favourites" }, collectionsVersion: 2 });
function setup(initial = {}, options = {}) {
  const storage = memoryStorage(initial), locks = options.locks === undefined ? memoryLocks() : options.locks;
  const make = () => createWorkStore({ storage: () => storage, locks: () => locks, fixture: options.fixture });
  return { storage, locks, store: make(), other: make() };
}

test("a saved projection is kept under the real keys, read back validated, and holds no derived field", async () => {
  const { storage, store } = setup();
  assert.equal(store.snapshot(), null);
  assert.equal(store.generation(), "0");
  assert.equal(await store.save(directory(), { expected: "0" }), "saved");
  assert.deepEqual(store.snapshot(), directory());
  const raw = storage.data.get(KEYS.snapshot);
  for (const word of ["pinned", "pin_order", "blob:", "Bearer", "token"]) assert.equal(raw.includes(word), false, word);
  storage.data.set(KEYS.snapshot, JSON.stringify({ ...directory(), schema: "other" }));
  assert.equal(store.snapshot(), null, "an invalid saved copy is not shown");
  storage.data.set(KEYS.snapshot, "{");
  assert.equal(store.snapshot(), null);
  storage.data.set(KEYS.snapshot, "x".repeat(4 * 1024 * 1024 + 1));
  assert.equal(store.snapshot(), null, "a copy over the limit is not parsed");
  await assert.rejects(store.save(directory([entry("a", { purpose: "x".repeat(4 * 1024 * 1024) })]), { expected: "0" }), { code: "too-large" });
});

test("a fixture session never reads or writes the real catalogue's copy and choices", async () => {
  const real = setup(), synthetic = createWorkStore({ storage: () => real.storage, locks: () => real.locks, fixture: true });
  await real.store.save(directory(), { expected: "0" });
  real.store.writeCache(2, prefs(["project:real"]));
  const before = new Map(real.storage.data);
  assert.equal(synthetic.snapshot(), null);
  assert.equal(synthetic.cache(), null);
  await synthetic.save(directory([entry("synthetic")]), { expected: "0" });
  assert.equal(synthetic.writeCache(5, prefs(["project:synthetic"])), true);
  assert.equal(synthetic.removeCache(), true);
  await synthetic.clear();
  for (const [key, value] of before) assert.equal(real.storage.data.get(key), value, `a fixture session touched ${key}`);
  assert.deepEqual(real.store.snapshot(), directory());
  assert.deepEqual(real.store.cache(), { revision: 2, preferences: prefs(["project:real"]) });
  assert.equal(real.store.generation(), "0");
});

test("clearing removes the copy, moves the generation for every tab and keeps the preference cache", async () => {
  const { store, other, storage } = setup();
  await store.save(directory(), { expected: "0" });
  store.writeCache(3, prefs(["project:alpha"]));
  const kept = storage.data.get(KEYS.cache);
  assert.deepEqual(await store.clear(), { removed: true, generation: "1" });
  assert.equal(other.snapshot(), null);
  assert.equal(other.generation(), "1");
  assert.equal(storage.data.get(KEYS.cache), kept);
  assert.deepEqual(other.cache(), { revision: 3, preferences: prefs(["project:alpha"]) });
  assert.equal(storage.data.has(KEYS.snapshot), false);
  assert.deepEqual(await other.clear(), { removed: true, generation: "2" });
});

test("a read that began before a clear in another tab never restores the cleared records", async () => {
  const { store, other } = setup();
  await store.save(directory(), { expected: "0" });
  // Tab one reads the catalogue under generation 0; tab two clears while that read is in flight.
  const expected = store.generation();
  await other.clear();
  assert.equal(await store.save(directory([entry("late")]), { expected }), "stale");
  assert.equal(store.snapshot(), null);
  assert.equal(other.snapshot(), null);
  // A write already queued behind the clear's lock is judged inside the lock, after the clear ran.
  const queued = setup();
  await queued.store.save(directory(), { expected: "0" });
  const clearing = queued.other.clear(), saving = queued.store.save(directory([entry("late")]), { expected: "0" });
  assert.deepEqual(await Promise.all([clearing, saving]), [{ removed: true, generation: "1" }, "stale"]);
  assert.equal(queued.store.snapshot(), null);
});

test("a write of a session that ended is abandoned, and the preferences adopted under the lock are the saved ones", async () => {
  const { store } = setup();
  let current = true, adopted = 0;
  assert.equal(await store.save(directory(), { expected: "0", current: () => current, withLock: () => { adopted++; } }), "saved");
  current = false;
  assert.equal(await store.save(directory([entry("after-logout")]), { expected: "0", current: () => current, withLock: () => { adopted++; } }), "stale");
  assert.equal(adopted, 1);
  assert.deepEqual(store.snapshot(), directory());
});

test("storage and lock failures are reported, never a false saved or cleared", async () => {
  const quota = setup();
  quota.storage.fail = "write";
  await assert.rejects(quota.store.save(directory(), { expected: "0" }), /quota/);
  // AID holds the preferences, so a refused cache write is reported and never thrown.
  assert.deepEqual([quota.store.writeCache(1, prefs(["a"])), quota.store.cache()], [false, null]);
  assert.equal(quota.store.snapshot(), null);

  const noLocks = setup({ [KEYS.snapshot]: JSON.stringify(directory()) }, { locks: null });
  await assert.rejects(noLocks.store.save(directory(), { expected: "0" }), { code: "locks-unavailable" });
  // Without Web Locks nothing can be written safely, but an older copy is still removed and the other tabs are told.
  assert.deepEqual(await noLocks.store.clear(), { removed: true, generation: "1" });
  assert.equal(noLocks.storage.data.has(KEYS.snapshot), false);

  const refused = setup({ [KEYS.snapshot]: JSON.stringify(directory()) });
  refused.storage.fail = "all";
  assert.deepEqual(await refused.store.clear(), { removed: false, generation: null });
  assert.throws(() => refused.store.generation());
  assert.deepEqual([refused.store.cache(), refused.store.writeCache(1, prefs([])), refused.store.removeCache()], [null, false, false]);

  const stuck = setup({ [KEYS.snapshot]: JSON.stringify(directory()) });
  stuck.storage.removeItem = () => {};
  assert.equal((await stuck.store.clear()).removed, false, "a copy that is still there is not reported as removed");

  const absent = createWorkStore({ storage: () => null, locks: () => memoryLocks() });
  assert.throws(() => absent.snapshot(), { code: "storage-unavailable" });
  const throwing = createWorkStore({ storage: () => { throw new Error("SecurityError"); }, locks: () => { throw new Error("SecurityError"); } });
  await assert.rejects(throwing.save(directory(), { expected: "0" }), { code: "locks-unavailable" });
  assert.deepEqual(await throwing.clear(), { removed: false, generation: null });
});

test("locks serialise writers in request order", async () => {
  const { store } = setup();
  const gate = deferred(), order = [];
  const first = store.locked(async () => { await gate.promise; order.push("first"); });
  const second = store.locked(() => { order.push("second"); });
  await flush();
  assert.deepEqual(order, []);
  gate.resolve();
  await Promise.all([first, second]);
  assert.deepEqual(order, ["first", "second"]);
});

test("the cache is written and read under its key", () => {
  const { store, storage } = setup();
  assert.equal(KEYS.cache, "aid.work.preferences.v2");
  assert.equal(store.cache(), null);
  assert.equal(store.writeCache(7, prefs(["project:alpha", "project:beta"])), true);
  assert.equal(storage.data.get(KEYS.cache), '{"revision":7,"preferences":{"pins":["project:alpha","project:beta"],"view":"compact","filters":{"group":"favourites"},"collectionsVersion":2}}');
  assert.deepEqual(store.cache(), { revision: 7, preferences: prefs(["project:alpha", "project:beta"]) });
  // A cache that fails the strict rule counts as absent and is left as it is.
  for (const bad of ["{", JSON.stringify(prefs(["a"])), JSON.stringify({ revision: 7, preferences: prefs(["a".repeat(201)]) }), JSON.stringify({ revision: 0, preferences: prefs() })]) {
    storage.data.set(KEYS.cache, bad);
    assert.equal(store.cache(), null, bad.slice(0, 40));
    assert.equal(storage.data.get(KEYS.cache), bad);
  }
  assert.equal(store.removeCache(), true);
  assert.equal(storage.data.has(KEYS.cache), false);
  assert.deepEqual(Object.keys(store).sort(), ["cache", "clear", "generation", "keys", "locked", "removeCache", "save", "snapshot", "writeCache"]);
});

test("the keys of the retired adoption are never read, written or removed", async () => {
  const left = Object.fromEntries(RETIRED.map(key => [key, `left at ${key}`]));
  const { store, other, storage } = setup(left);
  const fixture = createWorkStore({ storage: () => storage, locks: () => memoryLocks(), fixture: true });
  const touched = [];
  for (const name of ["getItem", "setItem", "removeItem"]) {
    const original = storage[name].bind(storage);
    storage[name] = (key, ...rest) => { if (RETIRED.includes(key)) touched.push(`${name} ${key}`); return original(key, ...rest); };
  }
  for (const each of [store, fixture]) {
    await each.save(directory(), { expected: each.generation() });
    each.snapshot(); each.cache(); each.writeCache(1, prefs(["a"])); each.removeCache();
    await each.locked(() => {}); await each.clear();
  }
  await other.clear();
  assert.deepEqual(touched, []);
  for (const key of RETIRED) assert.equal(storage.data.get(key), left[key]);
  assert.equal(Object.values(workKeys(false)).some(key => RETIRED.includes(key)) || Object.values(workKeys(true)).some(key => RETIRED.includes(key)), false);
});


test("a live HTTP proof stays outside the saved owner projection and is absent on restored copies", async () => {
  const { validateWork } = await import("../static/work-model.js");
  const storage = memoryStorage(), locks = memoryLocks();
  const store = createWorkStore({ storage: () => storage, locks: () => locks });
  const projection = directory();
  const live = validateWork({ schema: "aid.work/v1", status: "ok", reason: null, connection: { state: "connected", message: "" },
    directory: projection, sourceContext: "e".repeat(64) });
  assert.equal(await store.save(live.directory, { expected: "0" }), "saved");
  assert.equal(storage.getItem(store.keys.snapshot), JSON.stringify(projection));
  assert.deepEqual(store.snapshot(), projection);
  assert.equal(Object.hasOwn(store.snapshot(), "sourceContext"), false);
  assert.equal([...storage.data.values()].some(value => value.includes("sourceContext") || value.includes(live.sourceContext)), false);
});
