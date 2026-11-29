import test from "node:test";
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import {
  CATALOGUE_MEMORY_ONLY, PREFERENCE_NOTICES, PREFERENCE_REASONS, WORK_PROBLEMS, coverKeys, defaultPreferences,
  pinLimit, preferencesLimit, preferencesProblem, preferencesSaveOutcome, readPreferencesCache, reorderPins, samePreferences, shownDirectory, strictPreferences, togglePin,
  unavailableNotice, validDirectory, validatePreferencesEnvelope, validateWork, workKeys, workProblem, workReceipt
} from "../static/work-model.js";
import { STAMP, directory, entry, envelope as ownerEnvelope, refusal as ownerRefusal, serverWorkProviders } from "./work-helpers.mjs";
const envelope = (...args) => ({ ...ownerEnvelope(...args), sourceContext: null });
const refusal = (...args) => ({ ...ownerRefusal(...args), sourceContext: null });

const prefs = (pins = [], extra = {}) => ({ pins, view: "compact", filters: { group: "favourites" }, collectionsVersion: 2, ...extra });

test("the envelope is accepted only in its contract shape, with a projection exactly when it is ok", () => {
  const ok = validateWork(envelope());
  assert.equal(ok.status, "ok");
  assert.equal(ok.directory.projects.length, 2);
  for (const [status, reason] of [["unconfigured", "work-unconfigured"], ["unconfigured", "work-platform-unsupported"], ["missing", "projection-missing"], ["unsafe", "projection-unsafe"], ["invalid", "projection-invalid"], ["too-large", "projection-size-limit"]]) {
    assert.deepEqual(validateWork(refusal(status, reason)), { status, reason, connection: { state: "error", message: "Synthetic server words that are never shown." }, directory: null, provider: null, sourceContext: null });
  }
  assert.throws(() => validateWork({ ...envelope(), schema: "aid.work/v2" }), { code: "schema" });
  for (const bad of [null, [], { ...envelope(), status: "fine" }, { ...envelope(), connection: { state: "up", message: "" } }, { ...envelope(), connection: { state: "connected" } },
    { ...envelope(), reason: 3 }, { ...envelope(), directory: null }, { ...refusal("missing", "projection-missing"), directory: directory() }, { ...envelope(), directory: { ...directory(), schema: "cag-directory/2" } }]) {
    assert.throws(() => validateWork(bad), error => ["schema", "invalid"].includes(error.code), JSON.stringify(bad)?.slice(0, 80));
  }
});

test("the projection rules match the catalogue contract field for field", () => {
  assert.equal(validDirectory(directory()), true);
  assert.equal(validDirectory({ ...directory(), schema: "aid-directory/1" }), true);
  assert.equal(validDirectory({ ...directory(), schema: "aid-directory/2" }), false);
  assert.equal(validDirectory(directory([])), true);
  assert.equal(validDirectory(directory([entry("a", { unknown_extension: { kept: true }, short_description: null, cover: null, tool_kind: null, owner: null })])), true, "null optionals and unknown fields pass");
  for (const schema of ["aid-directory/1", "cag-directory/1"]) {
    const capabilities = [["preview"], ["<img>", { nested: true }], [], "build", { name: "test" }];
    const projection = directory([entry("a", { capabilities })], { schema });
    assert.deepEqual(validateWork(envelope(projection)).directory, projection);
    for (const invalid of [null, 3, false]) {
      assert.equal(validDirectory(directory([entry("a", { capabilities: [invalid] })], { schema })), false);
    }
  }
  const broken = [
    { id: 1 }, { record_key: undefined }, { kind: "service" }, { collection: "other" }, { short_description: "x".repeat(241) }, { cover: { file: "../secret.png" } }, { cover: { file: "Upper.PNG" } },
    { cover: [] }, { cover: { source: 3 } }, { tool_kind: "daemon" }, { owner: { id: "a" } }, { tool_use: "sometimes" }, { applies_to: Array(33).fill({ id: "a", name: "a", record_key: "a" }) },
    { entry_instructions: [{ kind: "command", name: "x" }] }, { endpoints: [{ url: 3 }] }, { run_commands: [{}] }, { capabilities: [3] }
  ];
  for (const extra of broken) assert.equal(validDirectory(directory([entry("a", extra)])), false, JSON.stringify(extra).slice(0, 60));
  assert.equal(validDirectory({ ...directory(), metadata_at: "soon" }), false);
  assert.equal(validDirectory({ ...directory(), generated_at: undefined }), false);
  assert.equal(validDirectory(directory(Array(8193).fill(entry("a")))), false);
  assert.equal(validDirectory(directory([entry("a", { short_description: "é".repeat(240) })])), true, "the bound counts code points");
});

test("every refusal has fixed words and the unconfigured one says how to set Work up", () => {
  for (const code of ["unconfigured", "missing", "unsafe", "invalid", "too-large", "network", "timeout", "schema", "data"]) assert.ok(WORK_PROBLEMS[code].length > 20, code);
  assert.match(workProblem("unconfigured"), /aid workspace add/);
  assert.equal(workProblem("something-new"), WORK_PROBLEMS.data);
});

test("fixture sessions use their own storage keys", () => {
  const real = workKeys(false), synthetic = workKeys(true);
  assert.equal(real.snapshot, "aid.work.snapshot.v1");
  assert.equal(real.cache, "aid.work.preferences.v2");
  assert.equal(real.generation, "aid.work.clear-generation.v1");
  for (const key of Object.keys(real)) assert.notEqual(real[key], synthetic[key], key);
});

test("the preference cache is read strictly and nothing saved is the default", () => {
  assert.deepEqual(defaultPreferences().pins, [], "no startup favourites");
  assert.equal(preferencesProblem(prefs(["x".repeat(500)])), null, "a saved identifier has no length cap of its own");
});

test("pins need one unambiguous identity, and a reorder keeps the pins the renderer cannot show behind the shown ones", () => {
  const entries = [entry("a"), entry("b"), entry("dup"), entry("dup")];
  assert.deepEqual(togglePin(prefs(["a"]), entries, "b", true).pins, ["a", "b"]);
  assert.deepEqual(togglePin(prefs(["a", "b"]), entries, "a", false).pins, ["b"]);
  assert.deepEqual(togglePin(prefs(["a"]), entries, "a", true).pins, ["a"]);
  assert.throws(() => togglePin(prefs(), entries, "dup", true), /Ambiguous/);
  assert.throws(() => togglePin(prefs(), entries, "absent", true), /Ambiguous/);
  assert.deepEqual(reorderPins(prefs(["a", "gone", "b", "c"]), ["c", "a", "b"]).pins, ["c", "a", "b", "gone"]);
  assert.throws(() => reorderPins(prefs(["a", "b"]), ["a", "a"]), /Only saved/);
  assert.throws(() => reorderPins(prefs(["a"]), ["a", "x"]), /Only saved/);
});

test("the renderer gets pins and order applied to a copy; the stored projection keeps no derived field and no cover address reaches it", () => {
  const stored = directory([entry("a", { cover: { file: "a.png", url: "https://elsewhere.invalid/a.png", captured_at: STAMP } }), entry("b"), entry("c", { cover: null })]);
  const before = JSON.stringify(stored);
  const shown = shownDirectory(stored, prefs(["b", "missing", "a"]));
  assert.equal(JSON.stringify(stored), before, "the validated projection is not changed");
  assert.deepEqual(shown.projects.map(item => [item.id, item.pinned, item.pin_order]), [["a", true, 2], ["b", true, 0], ["c", false, -1]]);
  assert.deepEqual(shown.projects[0].cover, { file: "a.png", captured_at: STAMP });
  assert.equal(shown.projects[2].cover, null);
  assert.equal(JSON.stringify(shown).includes("elsewhere.invalid"), false);
  assert.equal(shownDirectory(null, prefs()), null);
  assert.deepEqual([...coverKeys(stored)], [`a.png\n${STAMP}`]);
});

const saved = (preferences = prefs(["a"]), extra = {}) => ({ schema: "aid.work-preferences/2", available: true, persistent: true, reason: null, revision: 3, preferences, ...extra });
const nothing = (extra = {}) => saved(null, { revision: 0, ...extra });
const unavailable = (reason = "malformed", extra = {}) => saved(null, { available: false, revision: 0, reason, ...extra });

test("the preferences envelope is accepted only in its three states", () => {
  assert.deepEqual(validatePreferencesEnvelope(saved()), { available: true, persistent: true, reason: null, revision: 3, preferences: prefs(["a"]) });
  assert.deepEqual(validatePreferencesEnvelope(nothing({ persistent: false })), { available: true, persistent: false, reason: null, revision: 0, preferences: null });
  for (const reason of PREFERENCE_REASONS) assert.deepEqual(validatePreferencesEnvelope(unavailable(reason)), { available: false, persistent: true, reason, revision: 0, preferences: null }, reason);
  // After an uncertain write the file's content is served with its reason.
  assert.equal(validatePreferencesEnvelope(saved(prefs([]), { reason: "durability-uncertain" })).reason, "durability-uncertain");
  assert.deepEqual(validatePreferencesEnvelope(saved(prefs([]))).preferences.pins, [], "a saved empty list is a document");
  assert.equal(validatePreferencesEnvelope(saved(prefs(["a"]), { revision: Number.MAX_SAFE_INTEGER })).revision, Number.MAX_SAFE_INTEGER);
  assert.throws(() => validatePreferencesEnvelope(saved(prefs(), { schema: "aid.work-preferences/1" })), { code: "schema" });
  assert.throws(() => validatePreferencesEnvelope(null), { code: "schema" });
  const { preferences: _dropped, ...short } = saved();
  for (const [name, bad] of Object.entries({
    "saved without preferences": saved(null), "revision 0 with preferences": saved(prefs(), { revision: 0 }), "nothing saved with a reason": nothing({ reason: "malformed" }),
    "unavailable with preferences": unavailable("malformed", { preferences: prefs() }), "unavailable with a revision": unavailable("malformed", { revision: 2 }), "unavailable without a reason": unavailable(null),
    "an unknown reason": unavailable("busy"), "a reason that stops reading on a saved document": saved(prefs(), { reason: "malformed" }), "a fractional revision": saved(prefs(), { revision: 1.5 }),
    "a negative revision": saved(prefs(), { revision: -1 }), "a revision beyond the safe integers": saved(prefs(), { revision: 2 ** 53 }), "a revision as text": saved(prefs(), { revision: "3" }),
    "available as text": saved(prefs(), { available: "true" }), "persistent missing its type": saved(prefs(), { persistent: 1 }), "an unknown member": saved(prefs(), { entries: [] }), "a missing member": short,
    "preferences outside the strict rule": saved({ ...prefs(), theme: "dark" }), "a list": [saved()]
  })) assert.throws(() => validatePreferencesEnvelope(bad), { code: Array.isArray(bad) ? "schema" : "invalid" }, name);
});

test("the strict rule refuses every breach, and the cache is absent when it fails it", () => {
  const wide = "\u00e9".repeat(100);
  assert.deepEqual(strictPreferences(prefs(["a", wide, "\u{1f600}".repeat(50)], { view: "cards", filters: { group: "all" } })), prefs(["a", wide, "\u{1f600}".repeat(50)], { view: "cards", filters: { group: "all" } }));
  assert.equal(strictPreferences(prefs(Array.from({ length: 256 }, (_, index) => `p${index}`))).pins.length, 256);
  for (const [name, bad] of Object.entries({
    "an unknown member": { ...prefs(), theme: "dark" }, "a missing member": { pins: [], view: "compact", filters: { group: "all" } }, "an unknown filter": prefs([], { filters: { group: "all", q: "x" } }),
    "filters without a group": prefs([], { filters: {} }), "257 pins": prefs(Array.from({ length: 257 }, (_, index) => `p${index}`)), "an empty pin": prefs([""]), "a pin that is no string": prefs([7]),
    "201 bytes": prefs(["a".repeat(201)]), "201 bytes of two-byte text": prefs([`${wide}a`]), "a control character": prefs(["a\u0007b"]), "a line feed": prefs(["a\nb"]), "a C1 control": prefs(["a\u0085b"]),
    "the replacement character": prefs(["a\ufffdb"]), "a lone surrogate": prefs(["a\ud800b"]), "a pin twice": prefs(["a", "a"]), "another view": prefs([], { view: "table" }),
    "another group": prefs([], { filters: { group: "personal" } }), "collectionsVersion 1": prefs([], { collectionsVersion: 1 }), "collectionsVersion 3": prefs([], { collectionsVersion: 3 }),
    "collectionsVersion as text": prefs([], { collectionsVersion: "2" }), "no object": [prefs()], "nothing": null
  })) assert.equal(strictPreferences(bad), null, name);
  assert.deepEqual([pinLimit("a".repeat(200)), pinLimit("a".repeat(201)), pinLimit("a\u0000"), pinLimit("a\ufffd"), pinLimit("\ud83d")], [null, "A favourite's identifier is longer than 200 bytes.",
    "A favourite's identifier holds a control character.", "A favourite's identifier holds the replacement character.", "A favourite's identifier holds the replacement character."]);
  assert.equal(preferencesLimit(prefs(["a", "b\u0001"])), "A favourite's identifier holds a control character.");
  assert.equal(preferencesLimit(prefs(["a", "b"])), null);

  assert.deepEqual(readPreferencesCache(JSON.stringify({ revision: 4, preferences: prefs(["a", "b"]) })), { revision: 4, preferences: prefs(["a", "b"]) });
  for (const bad of [null, undefined, "", "{", "null", JSON.stringify(prefs(["a"])), JSON.stringify({ revision: 0, preferences: prefs() }), JSON.stringify({ revision: "4", preferences: prefs() }),
    JSON.stringify({ revision: 4, preferences: prefs(["a".repeat(201)]) }), JSON.stringify({ revision: 4, preferences: null }), JSON.stringify({ revision: 4, preferences: prefs(), saved: true }),
    JSON.stringify({ revision: 4, preferences: { ...prefs(), theme: "dark" } })]) assert.equal(readPreferencesCache(bad), null, String(bad).slice(0, 50));
  assert.equal(samePreferences(prefs(["a", "b"]), prefs(["a", "b"])), true);
  for (const other of [prefs(["b", "a"]), prefs(["a"]), prefs(["a", "b"], { view: "cards" }), prefs(["a", "b"], { filters: { group: "all" } }), null]) assert.equal(samePreferences(prefs(["a", "b"]), other), false);
});

test("the value rule names each problem and bounds no identifier by itself", () => {
  assert.equal(preferencesProblem(prefs(["x".repeat(500)])), null);
  assert.deepEqual([
    7, { ...prefs(), pins: "a" }, prefs(Array.from({ length: 257 }, (_, index) => `p${index}`)), prefs([""]), prefs(["a", "a"]),
    prefs([], { view: "table" }), prefs([], { filters: { group: "personal" } }), prefs([], { collectionsVersion: 1 })
  ].map(value => preferencesProblem(value)), ["The preferences are not an object.", "The favourites are not a list.", "More than 256 favourites.",
    "A favourite is not a catalogue identifier.", "A favourite is listed twice.", "The list form is neither compact nor cards.", "The tab is not one of the six launcher tabs.", "The preferences are not in the current format."]);
});

test("the keys: the copy, the cache, the generation and the lock, each with its fixture twin, and no key of the retired adoption", () => {
  assert.deepEqual(workKeys(false), { snapshot: "aid.work.snapshot.v1", cache: "aid.work.preferences.v2", generation: "aid.work.clear-generation.v1", lock: "aid.work.private-storage.v1" });
  assert.deepEqual(workKeys(true), { snapshot: "aid.work.fixture.snapshot.v1", cache: "aid.work.fixture.preferences.v2", generation: "aid.work.fixture.clear-generation.v1", lock: "aid.work.fixture.private-storage.v1" });
  assert.deepEqual(workKeys(), workKeys(false));
});

test("each status and code of a refused save maps to its outcome, and a code that does not match its status is unknown", () => {
  assert.deepEqual([[409, "revision-conflict"], [409, "revision-limit"], [400, "bad-request"], [403, "origin-required"], [403, "unexpected-host"], [403, "unexpected-origin"], [405, "method-not-allowed"], [413, "body-limit"],
    [415, "unsupported-media-type"], [422, "preferences-invalid"], [503, "work-preferences-unavailable"], [503, "work-preferences-write-failed"], [503, "work-preferences-write-uncertain"]]
    .map(([status, code]) => preferencesSaveOutcome(status, code)), ["conflict", "refused", "refused", "refused", "refused", "refused", "refused", "refused", "refused", "refused", "failed", "failed", "unknown"]);
  for (const [status, code] of [[409, "preferences-invalid"], [422, "revision-conflict"], [500, "work-preferences-write-failed"], [503, "response-limit"], [503, undefined], [409, null], [400, 7], [404, "route-not-found"],
    [503, "names-unavailable"], [409, "toString"]]) assert.equal(preferencesSaveOutcome(status, code), "unknown", `${status} ${code}`);
});

test("every notice about the preferences is worded as the contract words it", () => {
  assert.deepEqual(PREFERENCE_NOTICES, {
    conflict: "Favourites or layout were changed in another tab or browser. That state is shown, and your last change was not applied.",
    deadline: "AID did not answer your last change to favourites and layout within 12 seconds. The change may or may not be saved. Reload reads again.",
    reorder: "The favourites were changed in another tab or browser. Their current order is shown. Reorder again if you still want to.",
    failed: "AID could not save your last change to favourites and layout. Nothing was changed.",
    refused: "AID refused your last change to favourites and layout. Nothing was changed.",
    unknown: "AID did not confirm your last change to favourites and layout. What AID holds now is shown.",
    unknownUnread: "AID did not confirm your last change to favourites and layout, and its state could not be read again. The change may or may not be saved. Reload reads again.",
    unread: "Your last change to favourites and layout was not saved, and AID's state could not be read again. Reload reads again.",
    waiting: "A change to favourites and layout made meanwhile was not sent.",
    readFailedCache: "AID's saved favourites and layout could not be read. They are shown as this browser last saw them and cannot be changed until Reload reads them.",
    readFailed: "AID's saved favourites and layout could not be read. Reload reads them again.",
    uncertain: "AID could not confirm that its last write is durable. Favourites and layout are shown and cannot be changed until AID is restarted.",
    memory: "This AID instance keeps favourites and layout in memory only. They go when it stops."
  });
  assert.deepEqual(["disabled", "unsafe-file", "unreadable", "oversize", "malformed", "foreign-host", "newer-version"].map(reason => unavailableNotice(reason, false)), [
    "AID cannot keep favourites and layout now: this instance has no preferences store. Its file was not changed.",
    "AID cannot keep favourites and layout now: its preferences file or state directory is not private to this user. Its file was not changed.",
    "AID cannot keep favourites and layout now: its preferences file could not be read. Its file was not changed.",
    "AID cannot keep favourites and layout now: its preferences file exceeds the size AID reads. Its file was not changed.",
    "AID cannot keep favourites and layout now: its preferences file does not match the expected format. Its file was not changed.",
    "AID cannot keep favourites and layout now: its preferences file belongs to another installation. Its file was not changed.",
    "AID cannot keep favourites and layout now: its preferences file was written by a newer AID. Its file was not changed."
  ]);
  assert.equal(unavailableNotice("malformed", true), "AID cannot keep favourites and layout now: its preferences file does not match the expected format. Its file was not changed. They are shown as this browser last saw them.");
  assert.equal(CATALOGUE_MEMORY_ONLY, "This browser could not save the catalogue copy. It stays in this page's memory until it is closed.");
});

test("the module exports no import or adoption function or constant, and no sentence names a transfer or the earlier keys", async () => {
  const model = await import("../static/work-model.js");
  assert.deepEqual(Object.keys(model).filter(name => /import|adopt|earlier|marker/i.test(name)), []);
  const source = await readFile(new URL("../static/work-model.js", import.meta.url), "utf8");
  for (const word of ["work-import", "aid.work-preferences/1", "Tower", "transfer", "base64"]) assert.equal(source.includes(word), false, word);
  for (const file of ["work-view.js", "work-store.js", "work-preferences.js"]) {
    const text = await readFile(new URL(`../static/${file}`, import.meta.url), "utf8");
    for (const word of ["work-import", "aid.work-preferences/1", "Tower", "takeImport", "preferences.v1", "adoption.v1", "work-transfer", "writeMarker", "earlier()"]) assert.equal(text.includes(word), false, `${file}: ${word}`);
  }
});

test("the chip dates the catalogue's own metadata and is never green", () => {
  const now = Date.parse("2026-10-13T12:00:00Z");
  const connected = { state: "connected", message: "" };
  const expectedTime = value => new Date(value).toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
  const expectedDateTime = value => `${new Date(value).toLocaleDateString(undefined, { day: "numeric", month: "short" })} ${expectedTime(value)}`;
  const fresh = workReceipt({ directory: directory(), connection: connected, read: "ok" }, now);
  assert.equal(fresh.tone, "present");
  assert.equal(fresh.text, `Catalogue read ${expectedTime(STAMP)}`);
  const earlier = "2026-10-12T15:01:00Z";
  assert.equal(workReceipt({ directory: directory(undefined, { metadata_at: earlier }), connection: connected, read: "ok" }, now).text, `Catalogue read ${expectedDateTime(earlier)}`);
  const failed = workReceipt({ directory: directory(undefined, { last_attempt: { success: false, attempted_at: STAMP } }), connection: connected, read: "ok" }, now);
  assert.deepEqual([failed.tone, failed.text], ["attention", `Catalogue refresh failed ${expectedTime(STAMP)}, showing last good`]);
  assert.deepEqual(workReceipt({ directory: directory(), connection: { state: "offline", message: "" }, read: "ok" }, now), { tone: "attention", text: "Saved catalogue, service unavailable" });
  assert.deepEqual(workReceipt({ directory: directory(), connection: connected, read: "network" }, now), { tone: "attention", text: "Saved catalogue, read failed" });
  assert.deepEqual(workReceipt({ directory: directory(), connection: connected, read: "unsafe" }, now), { tone: "attention", text: "Saved catalogue, read failed" }, "an unsafe read is never a current one");
  assert.deepEqual(workReceipt({ directory: directory(), read: null, pending: true }, now), { tone: "attention", text: "Saved catalogue, reading…" });
  assert.deepEqual(workReceipt({ directory: directory(), read: null }, now), { tone: "attention", text: "Saved catalogue, not read now" });
  assert.deepEqual(workReceipt({ pending: true }, now), { tone: "unknown", text: "Reading catalogue…" });
  assert.deepEqual(workReceipt({ cleared: true }, now), { tone: "attention", text: "Saved catalogue cleared" });
  assert.deepEqual(workReceipt({ read: "unconfigured" }, now), { tone: "bad", text: "Work is not set up" });
  assert.deepEqual(workReceipt({ read: "missing" }, now), { tone: "bad", text: "No catalogue available" });
  for (const state of [{ directory: directory(), connection: connected, read: "ok" }, { pending: true }, { read: "missing" }, { cleared: true }]) assert.notEqual(workReceipt(state, now).tone, "ok");
});


test("provider parsing is strict and fails closed while preserving readable legacy metadata", () => {
  const available = { mode: "bundled", refreshAvailable: true, reason: null };
  assert.deepEqual(validateWork({ ...envelope(), provider: available }).provider, available);
  for (const provider of [undefined, null, [], {}, { ...available, mode: "other" }, { ...available, mode: "external" }, { ...available, mode: "fixture" },
    { ...available, mode: "none" }, { ...available, refreshAvailable: 1 }, { mode: "bundled", refreshAvailable: true }, { ...available, extra: false },
    { ...available, reason: false }, { ...available, reason: "identity-failed" }, { ...available, refreshAvailable: false, reason: "x".repeat(257) }]) {
    const parsed = validateWork({ ...envelope(), provider });
    assert.equal(parsed.provider, null, JSON.stringify(provider));
    assert.equal(parsed.directory.projects.length, 2, "saved metadata remains readable without provider authority");
  }
});


test("provider states cover the server reason contract, including retryable and terminal worker outcomes", async () => {
  const api = JSON.parse(await readFile(new URL("../../../api/openapi.yaml", import.meta.url), "utf8"));
  const reasonSchema = api.components.schemas.WorkProvider.properties.reason;
  const serverReasons = reasonSchema.anyOf.find(choice => choice.enum).enum;
  assert.deepEqual(serverWorkProviders.map(provider => provider.reason).filter(Boolean).sort(), [...serverReasons].sort(), "every known server reason has a tested state");
  for (const provider of serverWorkProviders) {
    assert.deepEqual(validateWork({ ...envelope(), provider }).provider, provider);
    assert.deepEqual(validateWork({ ...refusal("missing", "projection-missing"), provider }).provider, provider, "provider status is independent of saved projection availability");
  }
  const available = { mode: "bundled", refreshAvailable: true, reason: null };
  for (const reason of [...serverReasons.filter(reason => reason !== "catalogue-refresh-failed"), "future-reason", "", "catalogue-refresh-failed "]) {
    assert.equal(validateWork({ ...envelope(), provider: { ...available, reason } }).provider, null, `contradictory/unknown grant: ${reason}`);
  }
  for (const mode of ["none", "external", "fixture"]) for (const reason of [null, ...serverReasons]) {
    assert.equal(validateWork({ ...envelope(), provider: { mode, refreshAvailable: true, reason } }).provider, null, `${mode} never authorizes collection`);
  }
  for (const reason of [null, "catalogue-refresh-failed", "unknown"]) {
    assert.equal(validateWork({ ...envelope(), provider: { mode: "bundled", refreshAvailable: false, reason } }).provider, null, "unknown or contradictory unavailable state stays read-only");
  }
});


test("HTTP source context is required, nullable and exactly lower-case SHA-256, outside the owner projection", () => {
  for (const sourceContext of [null, "a".repeat(64), "0123456789abcdef".repeat(4)]) {
    const raw = { ...envelope(), sourceContext };
    const parsed = validateWork(raw);
    assert.equal(parsed.sourceContext, sourceContext);
    assert.equal(parsed.directory, raw.directory);
    assert.equal(Object.hasOwn(parsed.directory, "sourceContext"), false);
    assert.equal(validateWork({ ...refusal("unsafe", "projection-unsafe"), sourceContext }).sourceContext, sourceContext);
  }
  for (const sourceContext of [undefined, "", "a".repeat(63), "a".repeat(65), "A".repeat(64), "g".repeat(64), 1, {}, [], false]) {
    assert.throws(() => validateWork({ ...envelope(), sourceContext }), { code: "invalid" });
  }
  const missing = envelope(); delete missing.sourceContext;
  assert.throws(() => validateWork(missing), { code: "invalid" });
});
