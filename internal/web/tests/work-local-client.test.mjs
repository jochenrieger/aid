import test from "node:test";
import assert from "node:assert/strict";
import { DashboardClient } from "../static/client.js";
import { CONTROLS_LIMIT } from "../static/work-local.js";
import { snapshot } from "./fixtures.mjs";
import { deferred, envelope, flush } from "./work-helpers.mjs";
import { localEntry, localEnvelope as rawLocalEnvelope, localUnavailable as rawLocalUnavailable } from "./work-local-helpers.mjs";
const localEnvelope = (...args) => ({ sourceContext: null, ...rawLocalEnvelope(...args) });
const localUnavailable = (...args) => ({ sourceContext: null, ...rawLocalUnavailable(...args) });

const PATH = "/api/v1/work/local";
const json = (data, status = 200) => ({ status, ok: status === 200, json: async () => data, text: async () => typeof data === "string" ? data : JSON.stringify(data) });
const ACTION = { id: "en-1", action: "start", epoch: "e-1", revision: 7, run_id: "" };
function harness() {
  let visible = true, nextID = 0;
  const timers = new Map(), requests = [], clears = [], completions = [];
  const routes = { read: async () => json(localEnvelope()), act: async () => json(localEnvelope([localEntry({ state: "starting", revision: 8, run_id: "r-1", can_start: false })])) };
  const client = new DashboardClient({
    fetch: (url, options) => {
      if (url === PATH) { requests.push({ url, options }); return (options.method === "POST" ? routes.act : routes.read)(url, options); }
      if (url === "/api/v1/work") return Promise.resolve(json(envelope()));
      if (url.startsWith("/api/v1/history") || url.startsWith("/api/v1/names")) return new Promise(() => {});
      return Promise.resolve({ status: 200, ok: true, json: async () => snapshot() });
    },
    wall: () => Date.parse("2026-10-13T12:00:00Z"), monotonic: () => 0, visible: () => visible,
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

test("no local server request is made without a session, a visible page or a shown Work area", async () => {
  const h = harness();
  h.client.showWork(true);
  assert.equal(await h.client.readLocal(), null);
  assert.deepEqual(await h.client.actLocal(ACTION), { outcome: "cancelled", controls: null });
  await h.client.login("synthetic-token");
  assert.equal(await h.client.readLocal(), null, "login reset the area");
  h.client.showWork(true);
  h.setVisible(false);
  assert.equal(await h.client.readLocal(), null, "a hidden page reads nothing");
  assert.deepEqual(await h.client.actLocal(ACTION), { outcome: "cancelled", controls: null });
  h.setVisible(true);
  h.client.showWork(false);
  assert.equal(await h.client.readLocal(), null, "another area reads nothing");
  assert.deepEqual(await h.client.actLocal(ACTION), { outcome: "cancelled", controls: null });
  assert.equal(h.requests.length, 0);
  // The client itself never polls the status: no timer of its own asks for it.
  h.client.showWork(true);
  for (const ms of [5000, 2000, 15000]) { h.fire(ms); await flush(); }
  assert.equal(h.requests.length, 0);
});

test("the read is one authenticated same-origin GET and answers with the validated envelope", async () => {
  const h = await signedIn();
  const view = await h.client.readLocal();
  assert.deepEqual([view.availability, view.epoch, view.enrollments.map(entry => entry.id)], ["ok", "e-1", ["en-1"]]);
  const { url, options } = h.requests[0];
  assert.deepEqual({ url, method: options.method, credentials: options.credentials, redirect: options.redirect, cache: options.cache, body: options.body },
    { url: PATH, method: "GET", credentials: "omit", redirect: "error", cache: "no-store", body: undefined });
  assert.equal(options.headers.Authorization, "Bearer synthetic-token");
  h.routes.read = async () => json(localUnavailable());
  assert.deepEqual([(await h.client.readLocal()).availability, (await h.client.readLocal()).reason], ["unavailable", "supervisor_absent"]);
  h.routes.read = async () => json(" ".repeat(64 * 1024) + JSON.stringify(localEnvelope()));
  assert.equal((await h.client.readLocal()).availability, "ok", "a valid answer can exceed the former 64 KiB bound");
  const cases = [
    [async () => json({}, 500), "network"], [async () => json({}, 404), "network"], [async () => { throw new TypeError("failed to fetch"); }, "network"],
    [async () => json("<html>"), "data"], [async () => json({ ...localEnvelope(), schema: "aid.controls/v2" }), "schema"],
    [async () => json(localEnvelope([localEntry({ state: "paused" })])), "data"], [async () => json(" ".repeat(CONTROLS_LIMIT) + JSON.stringify(localEnvelope())), "data"]
  ];
  for (const [route, problem] of cases) { h.routes.read = route; assert.deepEqual(await h.client.readLocal(), { problem }, problem); }
  const pending = deferred();
  h.routes.read = () => pending.promise;
  const slow = h.client.readLocal();
  h.fire(5000);
  pending.reject(new DOMException("aborted", "AbortError"));
  assert.deepEqual(await slow, { problem: "timeout" });
});

test("a late answer counts for nothing after a newer read, a hidden page, another area or a logout", async () => {
  const h = await signedIn();
  const answers = [];
  h.routes.read = () => { const next = deferred(); answers.push(next); return next.promise; };
  const first = h.client.readLocal(), second = h.client.readLocal();
  assert.equal(h.requests[0].options.signal.aborted, true, "a newer read ends the one in flight");
  answers[0].resolve(json(localEnvelope()));
  answers[1].resolve(json(localEnvelope()));
  assert.equal(await first, null);
  assert.equal((await second).availability, "ok");
  for (const leave of [() => h.setVisible(false), () => h.client.showWork(false), () => h.client.logout()]) {
    h.setVisible(true); if (!h.client.active) await h.client.login("synthetic-token"); h.client.showWork(true);
    const read = h.client.readLocal();
    leave();
    assert.equal(h.requests.at(-1).options.signal.aborted, true);
    answers.at(-1).resolve(json(localEnvelope()));
    assert.equal(await read, null);
  }
});

test("an action is one POST of exactly the five members, with the credential in the header only", async () => {
  const h = await signedIn();
  const result = await h.client.actLocal({ ...ACTION, command: "never", path: "/never", url: "http://never", manager: "ddev", env: { A: "b" } });
  assert.deepEqual([result.outcome, result.controls.enrollments[0].state, result.controls.enrollments[0].revision], ["accepted", "starting", 8]);
  assert.equal(h.requests.length, 1);
  const { url, options } = h.requests[0];
  assert.deepEqual({ url, method: options.method, credentials: options.credentials, redirect: options.redirect, cache: options.cache }, { url: PATH, method: "POST", credentials: "omit", redirect: "error", cache: "no-store" });
  assert.deepEqual(options.headers, { Authorization: "Bearer synthetic-token", "Content-Type": "application/json" });
  assert.equal(options.body, '{"id":"en-1","action":"start","epoch":"e-1","revision":7,"run_id":""}');
  assert.equal(options.body.includes("synthetic-token") || url.includes("?"), false);
  // A malformed request is refused here and never sent.
  for (const bad of [{ ...ACTION, action: "restart" }, { ...ACTION, id: "../x" }, { ...ACTION, epoch: "" }, { ...ACTION, revision: "7" }, { id: "en-1", action: "start" }, undefined])
    assert.deepEqual(await h.client.actLocal(bad), { outcome: "refused", controls: null });
  assert.equal(h.requests.length, 1);
});

test("the service's answer decides the outcome; an unreadable one confirms nothing", async () => {
  const h = await signedIn();
  const outcome = async route => { h.routes.act = route; const result = await h.client.actLocal(ACTION); return [result.outcome, result.controls?.availability ?? null]; };
  assert.deepEqual(await outcome(async () => json(localEnvelope(), 409)), ["conflict", "ok"], "a conflict carries the current state");
  assert.deepEqual(await outcome(async () => json({ error: "conflict" }, 409)), ["conflict", null]);
  assert.deepEqual(await outcome(async () => json(localUnavailable(), 503)), ["unavailable", "unavailable"]);
  assert.deepEqual(await outcome(async () => json("down", 503)), ["unavailable", null]);
  assert.deepEqual(await outcome(async () => json({ error: "invalid" }, 400)), ["refused", null]);
  assert.deepEqual(await outcome(async () => json({ error: "not_found" }, 404)), ["refused", null]);
  assert.deepEqual(await outcome(async () => json({}, 500)), ["unknown", null]);
  assert.deepEqual(await outcome(async () => json({ ok: true })), ["unknown", null], "a 200 that is not the envelope is not an acceptance");
  assert.deepEqual(await outcome(async () => { throw new TypeError("failed to fetch"); }), ["unknown", null]);
});

test("a local action outlasts the supervisor exchange and aborts at 15 seconds", async () => {
  const h = await signedIn();
  h.routes.act = (_, { signal }) => new Promise((_, reject) => signal.addEventListener("abort", () => reject(signal.reason)));
  const pending = h.client.actLocal(ACTION);
  h.fire(10000);
  assert.equal(h.requests.at(-1).options.signal.aborted, false);
  h.fire(15000);
  assert.equal(h.requests.at(-1).options.signal.aborted, true);
  assert.equal((await pending).outcome, "unknown");
});

test("one action at a time, and an answer after logout restores nothing", async () => {
  const h = await signedIn();
  const answer = deferred();
  h.routes.act = () => answer.promise;
  const read = deferred();
  h.routes.read = () => read.promise;
  const reading = h.client.readLocal();
  const first = h.client.actLocal(ACTION);
  assert.equal(h.requests[0].options.signal.aborted, true, "a read sent before the action is ended");
  assert.deepEqual(await h.client.actLocal({ ...ACTION, id: "en-2" }), { outcome: "busy", controls: null });
  assert.equal(h.requests.filter(request => request.options.method === "POST").length, 1, "a second press sends nothing");
  h.client.logout();
  answer.resolve(json(localEnvelope()));
  read.resolve(json(localEnvelope()));
  assert.deepEqual(await first, { outcome: "cancelled", controls: null });
  assert.equal(await reading, null);
  assert.equal(h.requests.at(-1).options.signal.aborted, true);
  // The next session starts clean.
  await h.client.login("synthetic-token");
  h.client.showWork(true);
  h.routes.act = async () => json(localEnvelope());
  assert.equal((await h.client.actLocal(ACTION)).outcome, "accepted");
});

test("a refused credential on either request ends the session and forgets", async () => {
  for (const kind of ["read", "act"]) {
    const h = await signedIn();
    h.routes[kind] = async () => json({ error: "unauthorized" }, 401);
    const result = kind === "read" ? await h.client.readLocal() : await h.client.actLocal(ACTION);
    assert.deepEqual(result, kind === "read" ? null : { outcome: "cancelled", controls: null });
    assert.equal(h.client.active, false);
    assert.deepEqual([h.clears.at(-1).forget, h.completions.at(-1)], [true, false]);
    assert.equal(await h.client.readLocal(), null);
  }
});


test("local reads and action results preserve source proof without adding an action member", async () => {
  const h = await signedIn();
  for (const sourceContext of [null, "c".repeat(64)]) {
    h.routes.read = async () => json(localEnvelope([], { sourceContext }));
    h.routes.act = async () => json(localEnvelope([], { sourceContext }));
    assert.equal((await h.client.readLocal()).sourceContext, sourceContext);
    assert.equal((await h.client.actLocal(ACTION)).controls.sourceContext, sourceContext);
    assert.deepEqual(Object.keys(JSON.parse(h.requests.at(-1).options.body)), ["id", "action", "epoch", "revision", "run_id"]);
  }
  for (const sourceContext of [undefined, "C".repeat(64), "c".repeat(63), {}, 1]) {
    h.routes.read = async () => json(localEnvelope([], { sourceContext }));
    h.routes.act = h.routes.read;
    assert.deepEqual(await h.client.readLocal(), { problem: "data" });
    assert.deepEqual(await h.client.actLocal(ACTION), { outcome: "unknown", controls: null });
  }
  h.client.logout();
});
