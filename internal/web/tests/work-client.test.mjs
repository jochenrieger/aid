import test from "node:test";
import assert from "node:assert/strict";
import { DashboardClient } from "../static/client.js";
import { snapshot } from "./fixtures.mjs";
import { namesEnvelope } from "./names-helpers.mjs";
import { deferred, envelope as ownerEnvelope, flush, refusal as ownerRefusal, serverWorkProviders } from "./work-helpers.mjs";
const envelope = (...args) => ({ ...ownerEnvelope(...args), sourceContext: null });
const refusal = (...args) => ({ ...ownerRefusal(...args), sourceContext: null });

const json = (data, status = 200) => ({ status, ok: status === 200, json: async () => data, text: async () => JSON.stringify(data) });
const PNG = Uint8Array.from([0x89, 0x50, 0x4e, 0x47, 1, 2, 3, 4]);
const image = (type = "image/png", bytes = PNG, status = 200, extra = {}) => ({
  status, ok: status === 200, headers: { get: name => ({ "content-type": type, "content-length": String(bytes.byteLength), ...extra })[name.toLowerCase()] ?? null },
  arrayBuffer: async () => bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength)
});
function harness() {
  let visible = true, nextID = 0, mono = 0;
  const timers = new Map(), requests = [], clears = [], completions = [];
  const routes = { work: async () => json(envelope()), refresh: async () => json({ schema: "aid.work-refresh/v1", accepted: true }, 202), cover: async () => image() };
  const client = new DashboardClient({
    fetch: (url, options) => {
      if (url === "/api/v1/work" || url.startsWith("/api/v1/work/")) { requests.push({ url, options }); return (url === "/api/v1/work" ? routes.work : url === "/api/v1/work/refresh" ? routes.refresh : routes.cover)(url, options); }
      if (url.startsWith("/api/v1/history")) return new Promise(() => {});
      if (url.startsWith("/api/v1/names")) return new Promise(() => {});
      return Promise.resolve({ status: 200, ok: true, json: async () => snapshot() });
    },
    wall: () => Date.parse("2026-10-13T09:00:00Z") + mono, monotonic: () => mono, visible: () => visible,
    setTimer: (fn, ms) => { const id = ++nextID; timers.set(id, { fn, ms }); return id; }, clearTimer: id => timers.delete(id),
    change: () => {}, clear: detail => clears.push(detail), loginComplete: success => completions.push(success)
  });
  const fire = ms => { for (const [id, timer] of [...timers]) if (timer.ms === ms) { timers.delete(id); timer.fn(); } };
  return { client, routes, requests, clears, completions, timers, fire, setVisible(value) { visible = value; client.visibilityChanged(); } };
}
async function signedIn() {
  const h = harness();
  await h.client.login("synthetic-token");
  h.client.showWork(true);
  return h;
}

test("no catalogue read is made before a session, while the area is hidden or on a timer", async () => {
  const h = harness();
  h.client.showWork(true);
  assert.equal(await h.client.readWork(), null, "no read without authentication");
  await h.client.login("synthetic-token");
  assert.equal(await h.client.readWork(), null, "login reset the area: nothing is read until the page shows Work");
  assert.equal(h.requests.length, 0);
  h.client.showWork(true);
  await flush();
  assert.equal(h.requests.length, 0, "showing the area starts nothing by itself: the page asks once");
  // Every poll timer may fire; none of them reads the catalogue.
  for (let round = 0; round < 3; round++) { h.fire(5000); await flush(); }
  assert.equal(h.requests.length, 0);
});

test("the read is one authenticated same-origin GET and answers with the projection or the refusal's status", async () => {
  const h = await signedIn();
  const result = await h.client.readWork();
  assert.deepEqual(result, { directory: envelope().directory, connection: { state: "connected", message: "" }, sourceContext: null });
  assert.equal(h.requests.length, 1);
  const { url, options } = h.requests[0];
  assert.equal(url, "/api/v1/work");
  assert.deepEqual({ method: options.method, credentials: options.credentials, redirect: options.redirect, cache: options.cache }, { method: "GET", credentials: "omit", redirect: "error", cache: "no-store" });
  assert.equal(options.headers.Authorization, "Bearer synthetic-token");
  assert.equal(url.includes("synthetic-token"), false);
  for (const [status, reason] of [["unconfigured", "work-unconfigured"], ["missing", "projection-missing"], ["unsafe", "projection-unsafe"], ["invalid", "projection-invalid"], ["too-large", "projection-size-limit"]]) {
    h.routes.work = async () => json(refusal(status, reason));
    assert.deepEqual(await h.client.readWork(), { problem: status, sourceContext: null }, status);
  }
  assert.equal(h.timers.size > 0, true, "only the snapshot poll is scheduled");
});

test("answers that are not the contract are problems, never a projection", async () => {
  const h = await signedIn();
  const cases = [
    [async () => json({}, 500), "network"], [async () => { throw new TypeError("failed to fetch"); }, "network"],
    [async () => ({ status: 200, ok: true, text: async () => "<html>" }), "data"], [async () => json({ ...envelope(), schema: "aid.work/v2" }), "schema"],
    [async () => json({ ...envelope(), directory: { projects: [] } }), "data"], [async () => json({ ...refusal("missing", "projection-missing"), directory: envelope().directory }), "data"],
    [async () => ({ status: 200, ok: true, text: async () => " ".repeat(4 * 1024 * 1024 + 512 * 1024 + 4097) }), "too-large"]
  ];
  for (const [route, problem] of cases) {
    h.routes.work = route;
    assert.deepEqual(await h.client.readWork(), { problem }, problem);
  }
  assert.equal(h.client.active, true, "none of these ends the session");
});

test("a second request meets the one in flight, a timeout is reported and leaving the area ends the read", async () => {
  const h = await signedIn();
  const gate = deferred();
  h.routes.work = (_url, options) => { options.signal.addEventListener("abort", () => gate.reject(new Error("aborted"))); return gate.promise; };
  const first = h.client.readWork();
  assert.equal(await h.client.readWork(), null, "one read at a time");
  assert.equal(h.requests.length, 1);
  h.fire(10000);
  assert.deepEqual(await first, { problem: "timeout" });

  const slow = deferred();
  h.routes.work = (_url, options) => { options.signal.addEventListener("abort", () => slow.reject(new Error("aborted"))); return slow.promise; };
  const left = h.client.readWork();
  h.client.showWork(false);
  assert.equal(await left, null, "an abandoned read has no answer");
  h.client.showWork(true);
  h.routes.work = async () => json(envelope());
  assert.ok((await h.client.readWork()).directory, "the slot is free again");

  const hiddenGate = deferred();
  h.routes.work = () => hiddenGate.promise;
  const hidden = h.client.readWork();
  h.setVisible(false);
  hiddenGate.resolve(json(envelope()));
  assert.equal(await hidden, null, "an answer that arrives on a hidden page is not used");
  assert.equal(await h.client.readWork(), null, "and nothing is read while hidden");
});

test("a refused credential ends the session and asks the page to forget the saved copy; an answer after logout is dropped", async () => {
  const h = await signedIn();
  h.routes.work = async () => json({ error: "unauthorized" }, 401);
  assert.equal(await h.client.readWork(), null);
  assert.equal(h.client.active, false);
  assert.deepEqual(h.clears.at(-1), { message: "Session ended. Log in again", focus: true, announce: true, forget: true });
  assert.equal(h.completions.at(-1), false);

  const late = await signedIn();
  const gate = deferred();
  late.routes.work = () => gate.promise;
  const read = late.client.readWork();
  late.client.logout();
  assert.equal(late.clears.at(-1).forget, true, "an explicit logout forgets");
  gate.resolve(json(envelope()));
  assert.equal(await read, null, "no projection reaches a signed-out page");
  await late.client.login("synthetic-token");
  late.client.pageHidden();
  assert.equal(late.clears.at(-1).forget, false, "a hidden page keeps the saved copy for the next login");
});

test("a login the dashboard cannot answer keeps the saved copy; a refused token does not", async () => {
  const unreachable = new DashboardClient({
    fetch: async () => { throw new TypeError("failed to fetch"); }, wall: () => 0, monotonic: () => 0, visible: () => true, setTimer: () => 1, clearTimer: () => {},
    change: () => {}, clear: detail => unreachable.cleared = detail, loginComplete: () => {}
  });
  await unreachable.login("synthetic-token");
  assert.equal(unreachable.cleared.forget, false);
  const refused = new DashboardClient({
    fetch: async () => ({ status: 401, ok: false, json: async () => ({}) }), wall: () => 0, monotonic: () => 0, visible: () => true, setTimer: () => 1, clearTimer: () => {},
    change: () => {}, clear: detail => refused.cleared = detail, loginComplete: () => {}
  });
  await refused.login("synthetic-token");
  assert.equal(refused.cleared.forget, true);
});

test("a cover is fetched with the header credential, never a URL token, and only for names of the cover pattern", async () => {
  const h = await signedIn();
  const blob = await h.client.workThumbnail("synthetic-cover.png");
  assert.equal(blob.type, "image/png");
  assert.equal(blob.size, PNG.byteLength);
  const { url, options } = h.requests[0];
  assert.equal(url, "/api/v1/work/thumbnails/synthetic-cover.png");
  assert.equal(options.headers.Authorization, "Bearer synthetic-token");
  assert.deepEqual({ credentials: options.credentials, redirect: options.redirect, cache: options.cache, method: options.method }, { credentials: "omit", redirect: "error", cache: "no-store", method: "GET" });
  assert.equal(/token|synthetic-token|\?/.test(url), false);
  for (const name of ["../directory.json", "Cover.PNG", "a.svg", "a.png?token=x", "a/b.png", "", null, 3]) assert.equal(await h.client.workThumbnail(name), null, String(name));
  assert.equal(h.requests.length, 1, "refused names are never requested");
});

test("a cover answer is used only as one of three image types within the size limit", async () => {
  const h = await signedIn();
  const big = new Uint8Array(512 * 1024 + 1);
  const cases = [
    [async () => image("image/jpeg"), "image/jpeg"], [async () => image("image/webp; charset=binary"), "image/webp"], [async () => image("image/svg+xml"), null], [async () => image("text/html"), null],
    [async () => image("image/png", PNG, 404), null], [async () => image("image/png", new Uint8Array(0)), null], [async () => image("image/png", big), null],
    [async () => image("image/png", big, 200, { "content-length": "10" }), null], [async () => image("image/png", PNG, 200, { "content-length": "999999999" }), null],
    [async () => { throw new TypeError("failed"); }, null]
  ];
  for (const [route, type] of cases) {
    h.routes.cover = route;
    const blob = await h.client.workThumbnail("a.png");
    assert.equal(blob?.type ?? null, type);
  }
  assert.equal(h.client.active, true);
});

test("covers end with the session: logout aborts them, a late answer is dropped and a 401 logs out", async () => {
  const h = await signedIn();
  const gate = deferred(); let aborted = false;
  h.routes.cover = (_url, options) => { options.signal.addEventListener("abort", () => { aborted = true; }); return gate.promise; };
  const flying = h.client.workThumbnail("a.png");
  h.client.logout();
  assert.equal(aborted, true);
  gate.resolve(image());
  assert.equal(await flying, null, "a cover asked in one session is never returned to another");
  assert.equal(await h.client.workThumbnail("a.png"), null, "no cover without a session");

  const next = await signedIn();
  const external = new AbortController(); let ended = false;
  const waiting = deferred();
  next.routes.cover = (_url, options) => { options.signal.addEventListener("abort", () => { ended = true; waiting.reject(new Error("aborted")); }); return waiting.promise; };
  const asked = next.client.workThumbnail("a.png", external.signal);
  external.abort();
  assert.equal(await asked, null);
  assert.equal(ended, true, "the cover cache's own abort reaches the request");
  next.routes.cover = async () => image("image/png", PNG, 401);
  assert.equal(await next.client.workThumbnail("a.png"), null);
  assert.equal(next.client.active, false);
  assert.equal(next.clears.at(-1).forget, true);
});

test("workThumbnail guards visibility and Work area state and reports cancellation separately from asset failures", async () => {
  const h = await signedIn();
  let cancelled = 0;
  // Hidden tab blocks new cover fetches upfront and reports cancellation.
  h.setVisible(false);
  assert.equal(await h.client.workThumbnail("a.png", undefined, { onCancel: () => { cancelled++; } }), null);
  assert.equal(cancelled, 1);
  assert.equal(h.requests.length, 0, "hidden tab sends no cover request");

  // Visible tab outside Work blocks cover fetches upfront and reports cancellation.
  h.setVisible(true);
  h.client.showWork(false);
  assert.equal(await h.client.workThumbnail("a.png", undefined, { onCancel: () => { cancelled++; } }), null);
  assert.equal(cancelled, 2);
  assert.equal(h.requests.length, 0, "leaving Work sends no cover request");

  // In-flight cover aborted by tab hide reports cancellation, not failure.
  h.client.showWork(true);
  const gate = deferred();
  h.routes.cover = (_url, options) => {
    options.signal.addEventListener("abort", () => gate.reject(new Error("aborted")), { once: true });
    return gate.promise;
  };
  const flying = h.client.workThumbnail("a.png", undefined, { onCancel: () => { cancelled++; } });
  h.setVisible(false);
  assert.equal(await flying, null);
  assert.equal(cancelled, 3, "tab hide reports cancellation for in-flight cover");

  // Real 404 while visible and in Work does NOT report cancellation.
  h.setVisible(true);
  h.routes.cover = async () => image("image/png", PNG, 404);
  assert.equal(await h.client.workThumbnail("missing.png", undefined, { onCancel: () => { cancelled++; } }), null);
  assert.equal(cancelled, 3, "404 is treated as failure, not cancellation");
});

// Work's preferences as the service keeps them: one read route and one save route. Every answer here is authored.
const READ = "/api/v1/work/preferences", SAVE = "/api/v1/work/preferences/save";
const prefs = (pins = [], extra = {}) => ({ pins, view: "compact", filters: { group: "favourites" }, collectionsVersion: 2, ...extra });
const kept = (preferences = prefs(["a"]), revision = 3, extra = {}) => ({ schema: "aid.work-preferences/2", available: true, persistent: true, reason: null, revision, preferences, ...extra });
const none = () => kept(null, 0);
const down = reason => kept(null, 0, { available: false, reason });
// A client whose preference routes are scripted; aborted requests reject, as fetch does.
function preferenceHarness() {
  let visible = true, nextID = 0;
  const timers = new Map(), sent = [], aborted = [], clears = [], completions = [];
  const routes = { read: async () => json(none()), save: async () => json(kept()) };
  const abortable = (url, run, options) => new Promise((resolve, reject) => {
    options.signal.addEventListener("abort", () => { aborted.push(url); reject(new Error("aborted")); });
    Promise.resolve().then(() => run(options)).then(resolve, reject);
  });
  const client = new DashboardClient({
    fetch: (url, options) => {
      if (url === READ || url === SAVE) { sent.push({ url, options }); return abortable(url, url === READ ? routes.read : routes.save, options); }
      if (url.startsWith("/api/v1/history") || url.startsWith("/api/v1/names") || url.startsWith("/api/v1/work")) return new Promise(() => {});
      return Promise.resolve({ status: 200, ok: true, json: async () => snapshot() });
    },
    wall: () => Date.parse("2026-10-13T09:00:00Z"), monotonic: () => 0, visible: () => visible,
    setTimer: (fn, ms) => { const id = ++nextID; timers.set(id, { fn, ms }); return id; }, clearTimer: id => timers.delete(id),
    change: () => {}, clear: detail => clears.push(detail), loginComplete: success => completions.push(success)
  });
  const fire = ms => { for (const [id, timer] of [...timers]) if (timer.ms === ms) { timers.delete(id); timer.fn(); } };
  const of = url => sent.filter(request => request.url === url);
  return { client, routes, sent, aborted, of, clears, completions, timers, fire, setVisible(value) { visible = value; client.visibilityChanged(); } };
}
async function inWork({ read = true } = {}) {
  const h = preferenceHarness();
  await h.client.login("synthetic-token");
  h.client.showWork(true);
  if (read) assert.deepEqual(await h.client.readWorkPreferences(), { available: true, persistent: true, reason: null, revision: 0, preferences: null });
  return h;
}

test("the preferences read is one authenticated same-origin GET, not before a session and not while Work is hidden", async () => {
  const h = preferenceHarness();
  h.client.showWork(true);
  assert.equal(await h.client.readWorkPreferences(), null, "no read without a session");
  await h.client.login("synthetic-token");
  assert.equal(await h.client.readWorkPreferences(), null, "login reset the area: nothing is read until the page shows Work");
  h.client.showWork(true);
  await flush();
  for (let round = 0; round < 3; round++) { h.fire(5000); await flush(); }
  assert.equal(h.sent.length, 0, "showing the area and the poll timers read nothing by themselves");
  h.routes.read = async () => json(kept(prefs(["a", "b"], { view: "cards" }), 7, { persistent: false }));
  assert.deepEqual(await h.client.readWorkPreferences(), { available: true, persistent: false, reason: null, revision: 7, preferences: prefs(["a", "b"], { view: "cards" }) });
  assert.equal(h.sent.length, 1);
  const { url, options } = h.sent[0];
  assert.equal(url, READ);
  assert.deepEqual({ method: options.method, credentials: options.credentials, redirect: options.redirect, cache: options.cache, body: options.body },
    { method: "GET", credentials: "omit", redirect: "error", cache: "no-store", body: undefined });
  assert.deepEqual(options.headers, { Authorization: "Bearer synthetic-token" });
  assert.equal(url.includes("synthetic-token") || url.includes("?"), false);
  h.routes.read = async () => json(down("foreign-host"));
  assert.deepEqual(await h.client.readWorkPreferences(), { available: false, persistent: true, reason: "foreign-host", revision: 0, preferences: null });
  h.client.showWork(false);
  assert.equal(await h.client.readWorkPreferences(), null, "nothing is read while another area is shown");
  h.client.showWork(true);
  h.setVisible(false);
  assert.equal(await h.client.readWorkPreferences(), null, "nor on a hidden page");
  assert.equal(h.of(READ).length, 2);
});

test("a preferences answer outside the contract is a problem, a timeout is reported, and leaving Work ends the read", async () => {
  const h = await inWork({ read: false });
  for (const [route, problem] of [
    [async () => json({}, 500), "network"], [async () => { throw new TypeError("failed to fetch"); }, "network"], [async () => ({ status: 200, ok: true, text: async () => "<html>" }), "data"],
    [async () => json({ ...kept(), schema: "aid.work-preferences/1" }), "schema"], [async () => json(kept(null, 3)), "data"], [async () => json({ ...kept(), preferences: prefs(["a".repeat(201)]) }), "data"],
    [async () => ({ status: 200, ok: true, text: async () => " ".repeat(512 * 1024 + 1) }), "data"]
  ]) {
    h.routes.read = route;
    assert.deepEqual(await h.client.readWorkPreferences(), { problem }, problem);
  }
  assert.equal(h.client.active, true, "none of these ends the session");
  h.routes.read = () => new Promise(() => {});
  const slow = h.client.readWorkPreferences();
  assert.equal(await h.client.readWorkPreferences(), null, "one read at a time");
  h.fire(4000);
  assert.deepEqual(await slow, { problem: "timeout" }, "a read waits 4 seconds");
  const shorter = h.client.readWorkPreferences({ timeout: 1500 });
  assert.equal([...h.timers.values()].some(timer => timer.ms === 1500), true, "or the time its caller has left");
  h.fire(1500);
  assert.deepEqual(await shorter, { problem: "timeout" });
  const capped = h.client.readWorkPreferences({ timeout: 60000 });
  h.fire(4000);
  assert.deepEqual(await capped, { problem: "timeout" }, "never longer than its 4 seconds");
  const left = h.client.readWorkPreferences();
  h.client.showWork(false);
  assert.equal(await left, null, "an abandoned read has no answer");
  h.client.showWork(true);
  const hidden = h.client.readWorkPreferences();
  h.setVisible(false);
  assert.equal(await hidden, null, "a hidden page gives its read up");
});

test("the save is one POST with the header credential, a JSON content type and exactly the two members", async () => {
  const h = await inWork();
  const sending = prefs(["tool:a", "project:b"], { view: "cards", filters: { group: "projects" } });
  h.routes.save = async () => json(kept(sending, 1, { persistent: false }));
  assert.deepEqual(await h.client.saveWorkPreferences({ ifRevision: 0, preferences: sending }), { outcome: "saved", envelope: { available: true, persistent: false, reason: null, revision: 1, preferences: sending } });
  assert.equal(h.of(SAVE).length, 1);
  const { url, options } = h.of(SAVE)[0];
  assert.deepEqual({ method: options.method, credentials: options.credentials, redirect: options.redirect, cache: options.cache }, { method: "POST", credentials: "omit", redirect: "error", cache: "no-store" });
  assert.deepEqual(options.headers, { Authorization: "Bearer synthetic-token", "Content-Type": "application/json" });
  assert.equal(options.body, '{"ifRevision":0,"preferences":{"pins":["tool:a","project:b"],"view":"cards","filters":{"group":"projects"},"collectionsVersion":2}}');
  assert.deepEqual(Object.keys(JSON.parse(options.body)), ["ifRevision", "preferences"]);
  assert.equal(url.includes("?") || url.includes("synthetic-token") || options.body.includes("synthetic-token"), false);
});

test("each answer of the save maps to its outcome, and only the service's own document with the sent preferences is saved", async () => {
  const h = await inWork();
  const sending = prefs(["a"]);
  const error = (status, code) => async () => json({ error: code }, status);
  for (const [route, outcome] of [
    [error(409, "revision-conflict"), "conflict"], [error(409, "revision-limit"), "refused"], [error(400, "bad-request"), "refused"], [error(403, "origin-required"), "refused"], [error(413, "body-limit"), "refused"],
    [error(415, "unsupported-media-type"), "refused"], [error(422, "preferences-invalid"), "refused"], [error(405, "method-not-allowed"), "refused"],
    [error(503, "work-preferences-unavailable"), "failed"], [error(503, "work-preferences-write-failed"), "failed"],
    // Neither success nor an unchanged store may be claimed.
    [error(503, "work-preferences-write-uncertain"), "unknown"],
    // A code that does not match its status, no code and an unreadable answer say nothing.
    [error(409, "preferences-invalid"), "unknown"], [error(422, "revision-conflict"), "unknown"], [error(500, "work-preferences-write-failed"), "unknown"], [error(503, "response-limit"), "unknown"],
    [async () => json({}, 409), "unknown"], [async () => ({ status: 409, ok: false, json: async () => { throw new SyntaxError("no JSON"); } }), "unknown"],
    [async () => ({ status: 200, ok: true, json: async () => { throw new SyntaxError("no JSON"); } }), "unknown"],
    // A lost answer.
    [async () => { throw new TypeError("failed to fetch"); }, "unknown"],
    // A 200 that is not this save's accepted document.
    [async () => json(kept(prefs(["a", "b"]), 4)), "unknown"], [async () => json(kept(prefs(["a"], { view: "cards" }), 4)), "unknown"], [async () => json(none()), "unknown"], [async () => json(down("malformed")), "unknown"],
    [async () => json(kept(sending, 4, { reason: "durability-uncertain" })), "unknown"], [async () => json({ ...kept(sending, 4), schema: "aid.work-preferences/1" }), "unknown"], [async () => json({ ok: true }), "unknown"]
  ]) {
    h.routes.save = route;
    const result = await h.client.saveWorkPreferences({ ifRevision: 3, preferences: sending });
    assert.equal(result.outcome, outcome, outcome);
    assert.equal(result.envelope, undefined, "only a saved outcome carries a document");
  }
  h.routes.save = () => new Promise(() => {});
  const slow = h.client.saveWorkPreferences({ ifRevision: 3, preferences: sending });
  h.fire(4000);
  assert.deepEqual(await slow, { outcome: "unknown" }, "a save that does not answer within 4 seconds is unknown");
  const shorter = h.client.saveWorkPreferences({ ifRevision: 3, preferences: sending }, { timeout: 900 });
  h.fire(900);
  assert.deepEqual(await shorter, { outcome: "unknown" }, "or within the time its caller has left");
  assert.equal(h.client.active, true);
});

test("a sent save cancels a read in flight, no read starts while a save is in flight, and one save is sent at a time", async () => {
  const h = await inWork();
  h.routes.read = () => new Promise(() => {});
  const read = h.client.readWorkPreferences();
  const before = h.aborted.length;
  const saving = deferred();
  h.routes.save = () => saving.promise;
  const save = h.client.saveWorkPreferences({ ifRevision: 0, preferences: prefs(["a"]) });
  assert.deepEqual(h.aborted.slice(before), [READ], "the read would answer with the state the save replaces");
  assert.equal(await read, null);
  assert.equal(await h.client.readWorkPreferences(), null, "no read starts while a save is in flight");
  assert.deepEqual(await h.client.saveWorkPreferences({ ifRevision: 0, preferences: prefs(["b"]) }), { outcome: "busy" });
  assert.deepEqual([h.of(READ).length, h.of(SAVE).length], [2, 1]);
  // Leaving the area and a hidden page do not cancel a save that was sent.
  h.client.showWork(false);
  h.setVisible(false);
  saving.resolve(json(kept(prefs(["a"]), 1)));
  assert.equal((await save).outcome, "saved");
  assert.equal(h.aborted.includes(SAVE), false, "the save itself was never aborted");
  h.setVisible(true);
  h.client.showWork(true);
  h.routes.read = async () => json(kept(prefs(["a"]), 1));
  assert.equal((await h.client.readWorkPreferences()).revision, 1, "the slot is free again");
});

test("a save rests on an accepted read of a store that takes edits", async () => {
  const h = await inWork({ read: false });
  const sending = { ifRevision: 0, preferences: prefs(["a"]) };
  assert.deepEqual(await h.client.saveWorkPreferences(sending), { outcome: "unavailable" }, "nothing was read yet");
  for (const [route, name] of [[async () => json(down("unsafe-file")), "an unavailable store"], [async () => json(kept(prefs(["a"]), 2, { reason: "durability-uncertain" })), "a store after an uncertain write"],
    [async () => json({}, 500), "a failed read"]]) {
    h.routes.read = async () => json(none());
    await h.client.readWorkPreferences();
    h.routes.read = route;
    await h.client.readWorkPreferences();
    assert.deepEqual(await h.client.saveWorkPreferences(sending), { outcome: "unavailable" }, name);
  }
  assert.equal(h.of(SAVE).length, 0, "and nothing was sent");
  h.routes.read = async () => json(none());
  await h.client.readWorkPreferences();
  assert.equal((await h.client.saveWorkPreferences(sending)).outcome, "saved", "an accepted read of an empty store allows the save");
  assert.equal(h.of(SAVE).length, 1);
});

test("a 401 on either preferences request logs out, a session end resolves cancelled and a late answer changes nothing", async () => {
  const read = await inWork();
  read.routes.read = async () => json({ error: "unauthorized" }, 401);
  assert.equal(await read.client.readWorkPreferences(), null);
  assert.equal(read.client.active, false);
  assert.deepEqual(read.clears.at(-1), { message: "Session ended. Log in again", focus: true, announce: true, forget: true });
  assert.equal(read.completions.at(-1), false);

  const save = await inWork();
  save.routes.save = async () => json({ error: "unauthorized" }, 401);
  assert.deepEqual(await save.client.saveWorkPreferences({ ifRevision: 0, preferences: prefs(["a"]) }), { outcome: "cancelled" });
  assert.equal(save.client.active, false);
  assert.equal(save.clears.at(-1).forget, true);
  assert.deepEqual(await save.client.saveWorkPreferences({ ifRevision: 0, preferences: prefs(["a"]) }), { outcome: "cancelled" }, "no save without a session");

  const late = await inWork();
  const gate = deferred();
  late.routes.save = () => gate.promise;
  const flying = late.client.saveWorkPreferences({ ifRevision: 0, preferences: prefs(["a"]) });
  late.client.logout();
  assert.deepEqual(await flying, { outcome: "cancelled" }, "the session's end tells the caller cancelled");
  await late.client.login("synthetic-token");
  late.client.showWork(true);
  gate.resolve(json(kept(prefs(["a"]), 1)));
  await flush();
  assert.deepEqual(await late.client.saveWorkPreferences({ ifRevision: 0, preferences: prefs(["a"]) }), { outcome: "unavailable" }, "the late answer of the ended session gave the new one nothing to rest on");
  const hidden = await inWork();
  const held = deferred();
  hidden.routes.save = () => held.promise;
  const pending = hidden.client.saveWorkPreferences({ ifRevision: 0, preferences: prefs(["a"]) });
  hidden.client.pageHidden();
  assert.deepEqual(await pending, { outcome: "cancelled" }, "pagehide ends the session and its save");
});

const privateID = prefix => `${prefix}_${"A".repeat(22)}`;
const privateSetup = () => ({ schema: "aid.setup/1", available: true, persistent: true, reason: null, revision: 0, setup: { workspace: { title: null, root: null }, provider: { desired: null, applied: { mode: "external", catalogueDirectory: "/synthetic/catalogue", workspaceRoot: null }, state: "none-staged" }, bindings: [], progress: { lastStep: "workspace" } } });
const privateOrg = () => ({ schema: "aid.work-organization/1", available: true, persistent: true, reason: null, revision: 0, organization: { namespaces: [], assignments: [], legacyMigration: "available" }, bindings: [] });
async function privateHarness() {
  const h = await signedIn(), original = h.client.fetcher, sent = [];
  const routes = { setup: () => json(privateSetup()), organization: () => json(privateOrg()), write: (_url, options) => {
    const body = JSON.parse(options.body); return json({ ...privateOrg(), revision: body.ifRevision + 1, organization: body.organization });
  } };
  h.client.fetcher = (url, options) => {
    if (url.startsWith("/api/v1/setup") || url.startsWith("/api/v1/work/organization")) {
      sent.push({ url, options });
      return options.method === "POST" ? routes.write(url, options) : (url === "/api/v1/setup" ? routes.setup : routes.organization)();
    }
    return original(url, options);
  };
  await h.client.readSetup(); await h.client.readWorkOrganization();
  return { ...h, privateRoutes: routes, privateSent: sent };
}
test("setup uses exact typed payloads, header auth, no-store and no topology changes", async () => {
  const h = await privateHarness();
  assert.equal(h.privateSent.length, 2);
  assert.deepEqual(h.privateSent[0].options.headers, { Authorization: "Bearer synthetic-token" });
  const body = { ifRevision: 0, organization: privateOrg().organization };
  assert.equal((await h.client.setupOperation("saveOrganization", body)).outcome, "saved");
  const sent = h.privateSent.at(-1); assert.equal(sent.url, "/api/v1/work/organization/save");
  assert.deepEqual(JSON.parse(sent.options.body), body); assert.equal(sent.options.cache, "no-store"); assert.equal(sent.options.credentials, "omit"); assert.equal(sent.options.redirect, "error");
  assert.deepEqual(sent.options.headers, { Authorization: "Bearer synthetic-token", "Content-Type": "application/json" });
  for (const [operation, values] of [["saveOrganization", { ...body, extra: true }], ["invented", {}], ["stageExternal", { ifRevision: 0, mode: "bundled", catalogueDirectory: null }], ["stageExternal", { ifRevision: 0, mode: "external", catalogueDirectory: "/another/catalogue" }]]) assert.equal((await h.client.setupOperation(operation, values)).outcome, "refused");
  assert.equal(h.privateSent.length, 3, "no unsupported payload was sent");
});
test("setup conflict and unknown outcomes never replay deletion; only a fresh read restores writes", async () => {
  const h = await privateHarness(), body = { ifRevision: 0, organization: privateOrg().organization };
  for (const [status, code, outcome] of [[409,"revision-conflict","conflict"],[503,"work-organization-write-uncertain","unknown"],[503,"work-organization-write-failed","failed"],[422,"label-duplicate","refused"],[422,"revision-conflict","unknown"]]) {
    await h.client.readWorkOrganization();
    h.privateRoutes.write = () => json({error:code},status);
    const before=h.privateSent.length; assert.equal((await h.client.setupOperation("saveOrganization",body)).outcome,outcome);
    assert.equal(h.privateSent.length,before+1,"one attempt, no replay or auto-read");
    assert.equal((await h.client.setupOperation("saveOrganization",body)).outcome,"unavailable");
  }
  h.privateRoutes.organization=()=>json({...privateOrg(),revision:1,reason:"durability-uncertain"});
  await h.client.readWorkOrganization(); assert.equal((await h.client.setupOperation("saveOrganization",body)).outcome,"unavailable");
  h.privateRoutes.organization=()=>json(privateOrg()); await h.client.readWorkOrganization();
  h.privateRoutes.write=()=>json({...privateOrg(),revision:1,organization:{...privateOrg().organization,legacyMigration:"dismissed"}});
  assert.equal((await h.client.setupOperation("saveOrganization",body)).outcome,"unknown","a different valid document does not confirm the sent write");
});
test("setup saves are serialized; timeout, logout and late answers cannot restore records or write eligibility", async () => {
  const h=await privateHarness(), gate=deferred(), body={ifRevision:0,organization:privateOrg().organization};
  h.privateRoutes.write=()=>gate.promise;
  const write=h.client.setupOperation("saveOrganization",body);
  assert.equal((await h.client.setupOperation("saveOrganization",body)).outcome,"busy");
  h.client.logout(); assert.equal((await write).outcome,"cancelled");
  await h.client.login("synthetic-token");h.client.showWork(true);
  gate.resolve(json({...privateOrg(),revision:1}));await flush();
  assert.equal((await h.client.setupOperation("saveOrganization",body)).outcome,"unavailable");
  await h.client.readWorkOrganization();h.privateRoutes.write=()=>new Promise(()=>{});
  const timed=h.client.setupOperation("saveOrganization",body);h.fire(10000);
  assert.equal((await timed).outcome,"unknown");
  assert.equal((await h.client.setupOperation("saveOrganization",body)).outcome,"unavailable");
  h.client.logout();
});
test("setup schema failures and 401s are bounded and session-owned", async () => {
  const h=await privateHarness();h.privateRoutes.setup=()=>json({...privateSetup(),setup:{}});
  assert.deepEqual(await h.client.readSetup(),{problem:"unread"});
  h.privateRoutes.organization=()=>json({error:"unauthorized"},401);
  assert.equal(await h.client.readWorkOrganization(),null);assert.equal(h.client.active,false);
  const late=await privateHarness(), gate=deferred();late.privateRoutes.setup=()=>gate.promise;
  const read=late.client.readSetup();late.client.logout();assert.equal(await read,null);
  gate.resolve(json(privateSetup()));await flush();assert.equal(late.client.active,false);
});

const bundledProvider = { mode: "bundled", refreshAvailable: true, reason: null };
const bundledWork = () => ({ ...envelope(), provider: { ...bundledProvider } });
async function refreshable() {
  const h = await signedIn();
  h.routes.work = async () => json(bundledWork());
  await h.client.readWork();
  return h;
}
test("Work refresh requires a current strictly validated bundled envelope, independently of last-good status", async () => {
  const h = await signedIn();
  assert.equal((await h.client.refreshWork()).outcome, "unavailable");
  for (const provider of [undefined, null, {}, { ...bundledProvider, mode: "external" }, { ...bundledProvider, mode: "fixture" }, { ...bundledProvider, mode: "none" },
    { ...bundledProvider, mode: "future" }, { ...bundledProvider, refreshAvailable: "true" }, { ...bundledProvider, reason: "identity-changed" },
    { ...bundledProvider, refreshAvailable: false }, { ...bundledProvider, extra: true }]) {
    h.routes.work = async () => json({ ...envelope(), provider });
    await h.client.readWork();
    assert.equal((await h.client.refreshWork()).outcome, "unavailable", JSON.stringify(provider));
  }
  assert.equal(h.requests.some(r => r.options.method === "POST"), false);
  h.routes.work = async () => json({ ...refusal("missing", "projection-missing"), provider: bundledProvider });
  assert.deepEqual(await h.client.readWork(), { problem: "missing", sourceContext: null, provider: bundledProvider, reason: "projection-missing" });
  assert.equal((await h.client.refreshWork()).outcome, "accepted", "a missing last-good does not disable a valid provider");
  assert.equal((await h.client.refreshWork()).outcome, "unavailable", "acceptance alone never restores authority");
  h.client.logout();
});
test("Work refresh is one authenticated same-origin JSON POST with exactly {}, and only strict 202 accepts", async () => {
  const h = await refreshable();
  assert.deepEqual(await h.client.refreshWork(), { outcome: "accepted" });
  const { url, options } = h.requests.at(-1);
  assert.equal(url, "/api/v1/work/refresh");
  assert.deepEqual({ method: options.method, body: options.body, credentials: options.credentials, redirect: options.redirect, cache: options.cache },
    { method: "POST", body: "{}", credentials: "omit", redirect: "error", cache: "no-store" });
  assert.deepEqual(options.headers, { Authorization: "Bearer synthetic-token", "Content-Type": "application/json" });
  for (const [status, answer, outcome] of [[200, { schema: "aid.work-refresh/v1", accepted: true }, "unknown"], [202, { schema: "aid.work-refresh/v2", accepted: true }, "unknown"],
    [202, { schema: "aid.work-refresh/v1", accepted: false }, "unknown"], [202, { schema: "aid.work-refresh/v1", accepted: true, completed: true }, "unknown"],
    [503, { error: "refresh-unavailable" }, "unavailable"], [503, { error: "other" }, "unknown"], [403, { error: "origin-required" }, "refused"]]) {
    await h.client.readWork(); h.routes.refresh = async () => json(answer, status);
    assert.equal((await h.client.refreshWork()).outcome, outcome);
  }
  for (const route of [async () => { throw new TypeError("network"); }, async () => ({status:202,text:async()=>"{"}), async () => ({status:202,text:async()=>"x".repeat(4097)})]) {
    await h.client.readWork(); h.routes.refresh = route;
    assert.equal((await h.client.refreshWork()).outcome, "unknown");
  }
  h.client.logout();
});
test("Work refresh coalesces pending clicks, settles timeouts even if fetch ignores abort and never retries", async () => {
  const h = await refreshable();
  h.routes.refresh = () => new Promise(() => {});
  const pending = h.client.refreshWork();
  assert.deepEqual(await h.client.refreshWork(), { outcome: "busy" });
  h.fire(4000);
  assert.deepEqual(await pending, { outcome: "unknown" });
  assert.equal(h.requests.filter(r => r.options.method === "POST").length, 1);
  for (let n = 0; n < 10; n++) { h.fire(5000); await flush(); }
  assert.equal(h.requests.filter(r => r.options.method === "POST").length, 1);
  assert.equal((await h.client.refreshWork()).outcome, "unavailable");
  await h.client.readWork();
  h.routes.work = () => new Promise(() => {});
  const reading = h.client.readWork({ timeout: 1234 });
  h.fire(1234); assert.deepEqual(await reading, { problem: "timeout" });
  assert.equal((await h.client.refreshWork()).outcome, "unavailable", "a failed read drops prior authority");
  h.client.logout();
});
test("Work refresh aborts on hide, navigation, explicit cancellation and logout; late answers do not cross sessions", async () => {
  for (const leave of [h => h.client.showWork(false), h => h.setVisible(false), h => h.client.logout(), h => h.client.pageHidden()]) {
    const h = await refreshable(), gate = deferred();
    h.routes.refresh = () => gate.promise;
    const sending = h.client.refreshWork(), request = h.requests.at(-1);
    leave(h);
    assert.deepEqual(await sending, { outcome: "cancelled" }); assert.equal(request.options.signal.aborted, true);
    await h.client.login("new-synthetic-token"); h.client.showWork(true); h.setVisible(true);
    gate.resolve(json({ schema: "aid.work-refresh/v1", accepted: true }, 202)); await flush();
    assert.equal((await h.client.refreshWork()).outcome, "unavailable");
    h.client.logout();
  }
  const h = await refreshable(), controller = new AbortController();
  h.routes.refresh = () => new Promise(() => {});
  const sending = h.client.refreshWork({ signal: controller.signal }); controller.abort();
  assert.deepEqual(await sending, { outcome: "cancelled" });
  h.client.logout();
});
test("Work refresh 401 clears the private session; malformed or failed reads never restore POST eligibility", async () => {
  const h = await refreshable();
  h.routes.refresh = async () => json({ error: "unauthorized" }, 401);
  assert.deepEqual(await h.client.refreshWork(), { outcome: "cancelled" });
  assert.equal(h.client.active, false); assert.equal(h.clears.at(-1).forget, true);
  for (const route of [async () => json({ ...bundledWork(), directory: null }), async () => json({}, 500)]) {
    const fresh = await refreshable(); fresh.routes.work = route; await fresh.client.readWork();
    assert.equal((await fresh.client.refreshWork()).outcome, "unavailable"); fresh.client.logout();
  }
});


test("all current server provider states preserve their identity and only active bundled states authorize an explicit retry", async () => {
  const h = await signedIn();
  for (const provider of serverWorkProviders) {
    h.routes.work = async () => json({ ...envelope(), provider });
    assert.deepEqual((await h.client.readWork()).provider, provider);
    const before = h.requests.filter(request => request.options.method === "POST").length;
    assert.equal((await h.client.refreshWork()).outcome, provider.refreshAvailable ? "accepted" : "unavailable", String(provider.reason));
    assert.equal(h.requests.filter(request => request.options.method === "POST").length, before + Number(provider.refreshAvailable));
  }
  const retryable = serverWorkProviders.find(provider => provider.reason === "catalogue-refresh-failed");
  h.routes.work = async () => json({ ...refusal("missing", "projection-missing"), provider: retryable });
  assert.deepEqual(await h.client.readWork(), { problem: "missing", sourceContext: null, reason: "projection-missing", provider: retryable });
  assert.equal((await h.client.refreshWork()).outcome, "accepted", "a failed first collection can be explicitly retried");
  h.client.logout();
});


test("Work reads retain the HTTP proof but never insert it in the directory, and refuse malformed proof", async () => {
  const h = await signedIn();
  for (const sourceContext of [null, "b".repeat(64)]) {
    h.routes.work = async () => json({ ...bundledWork(), sourceContext });
    const result = await h.client.readWork();
    assert.equal(result.sourceContext, sourceContext);
    assert.equal(Object.hasOwn(result.directory, "sourceContext"), false);
    h.routes.work = async () => json({ ...refusal("missing", "projection-missing"), provider: bundledProvider, sourceContext });
    assert.equal((await h.client.readWork()).sourceContext, sourceContext);
  }
  for (const sourceContext of [undefined, "B".repeat(64), "b".repeat(63), {}, 1]) {
    h.routes.work = async () => json({ ...bundledWork(), sourceContext });
    assert.deepEqual(await h.client.readWork(), { problem: "data" });
    assert.equal((await h.client.refreshWork()).outcome, "unavailable");
  }
  h.client.logout();
});

test("stalled 401 response bodies still end the session immediately on setup, preference saves and name edits", async () => {
  const stalled401 = () => ({ status: 401, ok: false, json: () => new Promise(() => {}), text: () => new Promise(() => {}) });

  const setupH = await privateHarness();
  setupH.privateRoutes.setup = async () => stalled401();
  assert.equal(await setupH.client.readSetup(), null);
  assert.equal(setupH.client.active, false);

  const prefH = await inWork();
  prefH.routes.save = async () => stalled401();
  assert.deepEqual(await prefH.client.saveWorkPreferences({ ifRevision: 0, preferences: prefs(["a"]) }), { outcome: "cancelled" });
  assert.equal(prefH.client.active, false);

  const snap = snapshot();
  const namesBody = namesEnvelope(snap);
  const nameClient = new DashboardClient({
    fetch: (url) => {
      if (url === "/api/v1/names") return Promise.resolve(json(namesBody));
      if (url === "/api/v1/names/remove") return Promise.resolve(stalled401());
      if (url.startsWith("/api/v1/history")) return new Promise(() => {});
      return Promise.resolve(json(snap));
    },
    wall: () => Date.parse("2026-10-13T09:00:00Z"), monotonic: () => 0, visible: () => true,
    setTimer: () => 1, clearTimer: () => {}, change: () => {}, clear: () => {}, loginComplete: () => {}
  });
  await nameClient.login("synthetic-token");
  await flush();
  assert.deepEqual(await nameClient.removeName({ nameId: "0".repeat(32), ifRevision: 0 }), { outcome: "cancelled", code: null });
  assert.equal(nameClient.active, false);
});

test("Work preferences enforce size limits in UTF-8 bytes rather than UTF-16 code units", async () => {
  const h = await inWork();
  // Each CJK character is 1 UTF-16 code unit but 3 UTF-8 bytes. 25,000 chars -> ~25 KB UTF-16, >75 KB UTF-8 (>64 KiB limit).
  const multibyte = JSON.stringify({ ...none(), padding: "漢".repeat(25000) });
  assert.ok(multibyte.length < 65536, "payload fits under 64 KiB in UTF-16 code units");
  assert.ok(Buffer.byteLength(multibyte, "utf8") > 65536, "payload exceeds 64 KiB in UTF-8 bytes");
  h.routes.read = async () => ({ status: 200, ok: true, text: async () => multibyte, json: async () => JSON.parse(multibyte) });
  assert.deepEqual(await h.client.readWorkPreferences(), { problem: "data" });
  h.client.logout();
});
