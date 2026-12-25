import test from "node:test";
import assert from "node:assert/strict";
import { DashboardClient } from "../static/client.js";
import { COVERS_LIMIT, coverCrop, presentThumbnail, refusalWords, validateCovers, withCovers } from "../static/work-thumbnails.js";
import { coverKeys, shownDirectory } from "../static/work-model.js";
import { projectGroups } from "../static/work-projects.js";
import { snapshot } from "./fixtures.mjs";
import { STAMP, deferred, directory, entry, envelope } from "./work-helpers.mjs";

const PATH = "/api/v1/work/covers";
const FILE = `aid-cover-${"0a".repeat(16)}.webp`;
const row = (id, more = {}) => ({ id, file: null, source: null, takenAt: null, never: false, failure: null, failedAt: null, ...more });
const taken = (id, more = {}) => row(id, { file: FILE, source: "taken", takenAt: STAMP, ...more });
const covers = (projects = [], more = {}) => ({ schema: "aid.work-covers/v1", available: true, writable: true, reason: null, automatic: false, browser: true, busy: null, projects, ...more });

test("the state is accepted only in exactly its contract", () => {
  for (const good of [covers(), covers([taken("alpha"), row("beta", { never: true }), row("gamma", { failure: "page-blank", failedAt: STAMP })], { busy: "beta", automatic: true }), covers([], { available: false, writable: false, reason: "malformed" })]) assert.equal(validateCovers(good), good);
  assert.throws(() => validateCovers({ ...covers(), schema: "aid.work-covers/v2" }), { code: "schema" });
  const bad = [{ ...covers(), extra: 1 }, covers([], { reason: "synthetic words" }), covers([], { busy: "" }), covers([taken("alpha"), taken("alpha")]), covers([taken("alpha", { file: "../secret.png" })]),
    covers([taken("alpha", { source: "sent" })]), covers([taken("alpha", { takenAt: null })]), covers([taken("alpha", { never: true })]), covers([row("alpha", { failure: "synthetic words", failedAt: STAMP })]),
    covers([row("alpha", { failure: "page-blank" })]), covers([row("alpha", { source: "taken" })]), covers([{ ...row("alpha"), address: "http://127.0.0.1/" }])];
  for (const value of bad) assert.throws(() => validateCovers(value), { code: "invalid" }, JSON.stringify(value));
});

test("AID's picture lies over the catalogue's cover, and never hides it, without changing the catalogue", () => {
  const held = directory(), before = JSON.stringify(held);
  // Until it is known what is switched off, projects show their title.
  for (const view of [null, covers([], { available: false, writable: false, reason: "malformed" })]) assert.deepEqual(withCovers(held, view).projects.map(each => each.cover ?? null), [null, null]);
  for (const view of [covers(), covers([], { available: false, writable: false, reason: "disabled" })]) assert.equal(withCovers(held, view), held);
  assert.equal(withCovers(null, covers([taken("alpha")])), null);
  const dressed = withCovers(held, covers([taken("alpha"), row("beta", { never: true })]));
  assert.deepEqual(dressed.projects.map(each => each.cover), [{ file: FILE, captured_at: STAMP, source: "Taken from the local server" }, null]);
  assert.deepEqual([...coverKeys(dressed)], [`${FILE}\n${STAMP}`]);
  assert.equal(JSON.stringify(held), before);
  // A project that only failed keeps the catalogue's cover, and a tool of the same ID is not a project.
  assert.equal(withCovers(held, covers([row("beta", { failure: "page-blank", failedAt: STAMP })])).projects[1].cover.file, "beta.png");
  assert.equal(withCovers(directory([entry("alpha", { kind: "tool" })]), covers([taken("alpha")])).projects[0].cover?.file, undefined);
  const shown = shownDirectory(dressed, { pins: [] });
  assert.equal(shown.projects[0].cover.file, FILE);
});

test("a project without a chosen main folder shows the picture one of its folders has", () => {
  const members = [entry("alpha", { record_key: "project:a1", repository: "/synthetic/a1" }), entry("alpha", { record_key: "project:a2", repository: "/synthetic/a2" })];
  const [group] = projectGroups(withCovers(directory(members), covers([taken("alpha")])).projects, null);
  assert.equal(group.main, null);
  assert.equal(group.item.cover.file, FILE);
});

test("the panel says what is kept and offers only what is possible now", () => {
  const servers = [{ id: "en-1" }], now = new Date(STAMP);
  assert.equal(presentThumbnail(null, "alpha"), null);
  assert.equal(presentThumbnail(covers([], { available: false, writable: false, reason: "malformed" }), "alpha"), null);
  const none = presentThumbnail(covers(), "alpha", { servers, now });
  assert.deepEqual([none.words, none.take, none.choose, none.remove], ["None yet. The title is shown instead.", { shown: true, enabled: true, reason: "", server: "en-1", label: "Take a picture" }, true, false]);
  assert.equal(presentThumbnail(covers(), "alpha", { cover: { file: "a.png" } }).words, "From the catalogue.");
  assert.deepEqual([presentThumbnail(covers(), "alpha").take.enabled, presentThumbnail(covers(), "alpha").take.reason], [false, "Start the local server to take a picture."]);
  assert.match(presentThumbnail(covers([], { browser: false }), "alpha", { servers }).take.reason, /^Install Chrome/);
  const other = presentThumbnail(covers([], { busy: "beta" }), "alpha", { servers });
  assert.deepEqual([other.taking, other.take.enabled, other.take.reason], [false, false, "A picture is being taken."]);
  const busy = presentThumbnail(covers([], { busy: "alpha" }), "alpha", { servers });
  assert.deepEqual([busy.words, busy.take.enabled, busy.choose], ["Taking a picture of the local server…", false, false]);
  const kept = presentThumbnail(covers([taken("alpha")]), "alpha", { servers, now });
  assert.match(kept.words, /^Taken from the local server, /);
  assert.deepEqual([kept.take.label, kept.remove], ["Take again", true]);
  const never = presentThumbnail(covers([row("alpha", { never: true })]), "alpha", { servers });
  assert.deepEqual([never.never, never.take.shown, never.take.enabled, never.choose, never.writable], [true, false, false, false, true]);
  assert.match(presentThumbnail(covers([row("alpha", { failure: "page-error-status", failedAt: STAMP })]), "alpha", { servers, now }).failure, /did not work: the page answered with an error\.$/);
  const reading = presentThumbnail(covers([taken("alpha")], { writable: false, reason: "durability-uncertain" }), "alpha", { servers });
  assert.deepEqual([reading.take.enabled, reading.choose, reading.remove, reading.writable], [false, false, false, false]);
  assert.equal(refusalWords("capture-busy"), "Another thumbnail is being taken. Try again in a moment.");
  assert.equal(refusalWords("constructor"), "AID did not confirm the change.");
});

test("a chosen image is cut to 16:10 and never enlarged", () => {
  assert.deepEqual(coverCrop(2560, 1600), { x: 0, y: 0, w: 2560, h: 1600, width: 1280, height: 800 });
  assert.deepEqual(coverCrop(4000, 1000), { x: 1200, y: 0, w: 1600, h: 1000, width: 1280, height: 800 });
  assert.deepEqual(coverCrop(800, 4000), { x: 0, y: 0, w: 800, h: 500, width: 800, height: 500 });
  assert.deepEqual(coverCrop(1, 1), { x: 0, y: 0, w: 1, h: 0.625, width: 1, height: 1 });
});

const json = (data, status = 200) => ({ status, ok: status === 200, text: async () => typeof data === "string" ? data : JSON.stringify(data) });
async function signedIn() {
  let visible = true, nextID = 0;
  const timers = new Map(), requests = [], completions = [], routes = { read: async () => json(covers()), change: async () => json(covers([taken("alpha")])) };
  const client = new DashboardClient({
    fetch: (url, options) => {
      if (url === PATH) { requests.push(options); return (options.method === "POST" ? routes.change : routes.read)(options); }
      if (url === "/api/v1/work") return Promise.resolve(json(envelope()));
      if (url.startsWith("/api/v1/history") || url.startsWith("/api/v1/names")) return new Promise(() => {});
      return Promise.resolve({ status: 200, ok: true, json: async () => snapshot() });
    },
    wall: () => Date.parse(STAMP), monotonic: () => 0, visible: () => visible,
    setTimer: (fn, ms) => { const id = ++nextID; timers.set(id, { fn, ms }); return id; }, clearTimer: id => timers.delete(id),
    change: () => {}, clear: () => {}, loginComplete: success => completions.push(success)
  });
  const fire = ms => { for (const [id, timer] of [...timers]) if (timer.ms === ms) { timers.delete(id); timer.fn(); } };
  await client.login("synthetic-token");
  client.showWork(true);
  return { client, routes, requests, completions, fire, setVisible(value) { visible = value; client.visibilityChanged(); } };
}

test("the client reads and changes thumbnails only for a shown Work area, with the credential and one request at a time", async () => {
  const h = await signedIn();
  assert.deepEqual(await h.client.readCovers(), covers());
  const { signal: _signal, ...sent } = h.requests[0];
  assert.deepEqual(sent, { method: "GET", headers: { Authorization: "Bearer synthetic-token" }, credentials: "omit", redirect: "error", cache: "no-store" });
  assert.deepEqual(await h.client.changeCovers({ action: "capture", server: "en-1" }), { outcome: "accepted", code: "", view: covers([taken("alpha")]) });
  assert.equal(h.requests[1].body, '{"action":"capture","server":"en-1"}');
  h.routes.change = async () => json({ error: "capture-busy" }, 409);
  assert.deepEqual(await h.client.changeCovers({ action: "remove", project: "alpha" }), { outcome: "refused", code: "capture-busy", view: null });
  h.routes.change = async () => json("<html>");
  assert.equal((await h.client.changeCovers({ action: "remove", project: "alpha" })).outcome, "unknown");
  const waiting = deferred();
  h.routes.change = () => waiting.promise;
  const first = h.client.changeCovers({ action: "remove", project: "alpha" });
  assert.equal((await h.client.changeCovers({ action: "remove", project: "beta" })).outcome, "busy");
  waiting.reject(new TypeError("failed to fetch"));
  assert.equal((await first).outcome, "unknown");
  for (const [route, problem] of [[async () => json({}, 500), "network"], [async () => json("<html>"), "data"], [async () => json({ ...covers(), schema: "other" }), "schema"], [async () => json(" ".repeat(COVERS_LIMIT) + "{}"), "data"]]) {
    h.routes.read = route;
    assert.deepEqual(await h.client.readCovers(), { problem });
  }
  const late = deferred();
  h.routes.read = () => late.promise;
  const read = h.client.readCovers();
  h.client.showWork(false);
  late.resolve(json(covers()));
  assert.equal(await read, null, "the answer of an area that was left counts for nothing");
  const count = h.requests.length;
  assert.equal(await h.client.readCovers(), null);
  assert.equal((await h.client.changeCovers({ action: "automatic", on: true })).outcome, "cancelled");
  h.client.showWork(true); h.setVisible(false);
  assert.equal(await h.client.readCovers(), null);
  assert.equal(h.requests.length, count);
  h.setVisible(true); h.client.showWork(true);
  h.routes.read = async () => json({}, 401);
  assert.equal(await h.client.readCovers(), null);
  assert.equal(h.completions.at(-1), false, "a refused credential ends the session");
});
