import test from "node:test";
import assert from "node:assert/strict";
import { emptyHistory, updateHistory, HISTORY_REASONS, HISTORY_SOURCE_IDS } from "../static/history-model.js";
import { sessionAdded } from "../static/trend-model.js";
import { snapshot as partialSnapshot, emptySnapshot as partialEmptySnapshot, ID, START, stamp } from "./fixtures.mjs";

function completeContainers(data) {
  Object.assign(data.sources.find(source => source.id === "containers"), { availability: "ok", complete: true, diagnostics: [] });
  return data;
}
const snapshot = () => completeContainers(partialSnapshot());
const emptySnapshot = () => completeContainers(partialEmptySnapshot());

function client(data = snapshot(), extra = {}) {
  return { active: true, snapshot: data, uncertain: false, now: Date.parse(data.generatedAt),
    receivedAt: data.generatedAt, restart: false, ...extra };
}
function advance(data, delta, sourceIDs = HISTORY_SOURCE_IDS, generation = data.generation + 1) {
  const next = structuredClone(data);
  next.generation = generation;
  next.generatedAt = stamp(delta);
  for (const source of next.sources) if (sourceIDs.includes(source.id)) {
    source.observationGeneration = generation;
    source.observationTime = stamp(delta);
  }
  return next;
}
const resources = history => history.entries.filter(entry => entry.domain !== "source-coverage");
const gaps = history => history.entries.filter(entry => entry.kind === "observation-gap");
const baseline = (data = snapshot()) => updateHistory(emptyHistory(), client(data));
test("container names and health reports do not create history events", () => {
  assert.deepEqual(HISTORY_SOURCE_IDS, ["native", "tailscale", "ddev", "containers"]);
  assert.ok(Object.isFrozen(HISTORY_SOURCE_IDS));
  const data = snapshot();
  const history = baseline(data);
  const next = advance(data, 5000, ["containers"]);
  next.containers[0].names = ["/renamed"];
  next.containers[0].reportedHealth = "unhealthy";
  const updated = updateHistory(history, client(next));
  assert.deepEqual(updated.entries, history.entries);
  assert.deepEqual(Object.keys(updated.sources), HISTORY_SOURCE_IDS);
});
test("history excludes scheduled declarations, label changes, issues and source failures", () => {
  const data = snapshot();
  const history = baseline(data);
  const next = advance(data, 5000, ["launchd-definitions"]);
  next.launchdDefinitions[0].label = "sample.changed-declaration";
  next.launchdDefinitions[0].startInterval = 600;
  next.launchdDefinitions[0].issues = ["definition-start-interval-invalid"];
  next.launchdDefinitions.splice(1);
  Object.assign(next.sources[4], { availability: "unavailable", freshness: "stale", complete: false });
  assert.deepEqual(updateHistory(history, client(next)), history);
  assert.deepEqual(Object.keys(history.sources), HISTORY_SOURCE_IDS);
  assert.deepEqual(HISTORY_SOURCE_IDS, ["native", "tailscale", "ddev", "containers"]);
});
function freeze(value) {
  Object.freeze(value);
  for (const child of Object.values(value)) if (child && typeof child === "object" && !Object.isFrozen(child)) freeze(child);
  return value;
}

test("populated and empty first observations establish baselines without additions", () => {
  for (const data of [snapshot(), emptySnapshot()]) {
    const history = baseline(data);
    assert.equal(resources(history).length, 0);
    assert.equal(history.entries.length, 4);
    assert.ok(history.entries.every(entry => entry.kind === "baseline-established"));
    assert.ok(Object.values(history.sources).every(source => source.status === "baseline"));
  }
  const zero = snapshot();
  zero.sources.forEach(source => { source.observationGeneration = 0; });
  assert.ok(Object.values(baseline(zero).sources).every(source => source.status === "baseline"));
});

test("new observations yield deterministic net presence/state changes and distinct times", () => {
  const data = snapshot();
  const next = advance(data, 5000);
  next.projects[0].state = "running";
  next.listeners = [];
  next.exposures.push({ ...next.exposures[0], id: ID("6") });
  const history = updateHistory(baseline(data), client(next, { now: START + 5300 }));
  assert.deepEqual(resources(history).map(entry => [entry.domain, entry.kind]), [
    ["listener", "observed-removed"], ["configured-route", "observed-added"], ["project", "state-changed"]
  ]);
  assert.ok(resources(history).every(entry => entry.previousObservedAt === stamp(0) && entry.observedAt === stamp(5000) && entry.detectedAt === stamp(5300)));
  assert.deepEqual(resources(history).at(-1).before, { state: "paused" });
  assert.deepEqual(resources(history).at(-1).after, { state: "running" });
});

test("same-ID route changes describe configuration and labels alone do not produce resource events", () => {
  const data = snapshot();
  let next = advance(data, 1000);
  next.exposures[0].funnel = true;
  next.exposures[0].listenerMode = "http";
  next.projects[0].name = "renamed-display-only";
  let history = updateHistory(baseline(data), client(next));
  assert.equal(resources(history).length, 1);
  assert.equal(resources(history)[0].kind, "state-changed");
  assert.deepEqual(resources(history)[0].after, { port: 8443, mode: "http", funnel: true });
  next = advance(next, 2000);
  next.exposures[0].id = ID("7");
  history = updateHistory(history, client(next));
  assert.deepEqual(resources(history).slice(-2).map(entry => entry.kind), ["observed-removed", "observed-added"]);
});

test("global and source generation jumps are normal; unchanged source notifications are deduplicated", () => {
  const data = snapshot();
  let history = baseline(data);
  let next = advance(data, 1000, ["native"], 17);
  next.listeners = [];
  history = updateHistory(history, client(next));
  assert.equal(resources(history).length, 1);
  assert.equal(gaps(history).length, 0);
  next = advance(next, 2000, ["ddev"], 30);
  next.projects[0].state = "running";
  history = updateHistory(history, client(next));
  assert.equal(resources(history).length, 2);
  const count = history.entries.length;
  for (const extra of [{ busy: true }, { busy: false }, { now: START + 3000 }, { query: "filter", hidden: [ID("1")] }]) {
    history = updateHistory(history, client(next, extra));
  }
  assert.equal(history.entries.length, count);
});

test("uncertainty opens one gap; retained generation cannot recover or claim removal", () => {
  const data = snapshot();
  let history = updateHistory(baseline(data), client(data, { uncertain: true, now: START + 1000 }));
  assert.equal(gaps(history).length, 4);
  history = updateHistory(history, client(data, { uncertain: true, now: START + 2000 }));
  assert.equal(gaps(history).length, 4);
  history = updateHistory(history, client(data));
  assert.ok(Object.values(history.sources).every(source => source.status === "gap" && source.reason === "awaiting-newer"));
  const next = advance(data, 3000);
  next.listeners = [];
  next.projects = [];
  history = updateHistory(history, client(next));
  assert.equal(resources(history).length, 0);
  assert.ok(Object.values(history.sources).every(source => source.status === "baseline"));
});

test("partial, incomplete, unavailable and unsupported coverage break only their source", () => {
  for (const patch of [{ availability: "partial" }, { complete: false }, { availability: "unavailable" }, { availability: "unsupported" }]) {
    const data = snapshot();
    const failed = advance(data, 1000, ["ddev"]);
    Object.assign(failed.sources[2], patch);
    failed.projects = [];
    let history = updateHistory(baseline(data), client(failed));
    assert.equal(history.sources.ddev.status, "gap");
    assert.equal(history.sources.native.status, "baseline");
    assert.equal(resources(history).length, 0);
    const recovered = advance(failed, 2000, ["ddev"]);
    Object.assign(recovered.sources[2], { availability: "ok", complete: true });
    history = updateHistory(history, client(recovered));
    assert.equal(history.sources.ddev.status, "baseline");
    assert.equal(resources(history).length, 0);
  }
});

test("TTL equality and an observation-time gap break continuity even without a stale notification", () => {
  const data = snapshot();
  const expired = updateHistory(baseline(data), client(data, { now: START + 15000 }));
  assert.equal(expired.sources.native.status, "gap");
  assert.equal(expired.sources.native.reason, "not-fresh");
  const next = advance(data, 15000, ["native"]);
  next.listeners = [];
  let history = updateHistory(baseline(data), client(next));
  assert.equal(history.sources.native.reason, "observation-gap");
  assert.equal(gaps(history)[0].previousObservedAt, stamp(0));
  assert.equal(gaps(history)[0].observedAt, stamp(15000));
  assert.equal(resources(history).length, 0);
  history = updateHistory(history, client(next));
  assert.equal(history.sources.native.reason, "awaiting-newer");
  history = updateHistory(history, client(advance(next, 16000, ["native"])));
  assert.equal(history.sources.native.status, "baseline");
  assert.equal(resources(history).length, 0);
});

test("escaped display truncation does not truncate exact source continuity keys", () => {
  const data = snapshot();
  data.sources[2].coverage = "\u0000".repeat(20) + "first";
  const next = advance(data, 1000, ["ddev"]);
  next.sources[2].coverage = "\u0000".repeat(20) + "second";
  const history = updateHistory(baseline(data), client(next));
  assert.equal(history.sources.ddev.reason, "source-changed");
  assert.equal(resources(history).length, 0);
});

test("source scope and version changes require a later observation, without prefix-key collisions", () => {
  for (const field of ["coverage", "version"]) {
    const data = snapshot();
    const next = advance(data, 1000, ["ddev"]);
    next.sources[2][field] = "changed";
    next.projects = [];
    let history = updateHistory(baseline(data), client(next));
    assert.equal(history.sources.ddev.reason, "source-changed");
    history = updateHistory(history, client(advance(next, 2000, ["ddev"])));
    assert.equal(history.sources.ddev.status, "baseline");
    assert.equal(resources(history).length, 0);
    const oversized = advance(next, 3000, ["ddev"]);
    oversized.sources[2][field] = "x".repeat(120) + "first";
    history = updateHistory(history, client(oversized));
    assert.equal(history.sources.ddev.reason, "invalid-metadata");
    const another = advance(oversized, 4000, ["ddev"]);
    another.sources[2][field] = "x".repeat(120) + "second";
    history = updateHistory(history, client(another));
    assert.equal(history.sources.ddev.status, "gap");
    assert.equal(history.sources.ddev.reason, "invalid-metadata");
  }
});

test("same-generation changed data/time and reversed order invalidate comparison", () => {
  for (const mutate of [
    next => { next.projects[0].state = "running"; },
    next => { next.sources[2].observationTime = stamp(1000); },
    next => { next.sources[2].observationTime = "2026-10-01T12:00:00.000000001Z"; },
    next => { next.sources[2].observationGeneration = 0; },
    next => { next.sources[2].observationGeneration = 2; next.sources[2].observationTime = stamp(-1000); }
  ]) {
    const data = snapshot();
    const next = structuredClone(data);
    mutate(next);
    const history = updateHistory(baseline(data), client(next));
    assert.equal(history.sources.ddev.reason, "observation-order");
    assert.equal(resources(history).length, 0);
  }
});

test("confirmed-to-unconfirmed listeners never produce a removal; other sources still track", () => {
  const data = snapshot();
  let next = advance(data, 1000);
  next.listeners[0].processId = null;
  next.listeners[0].id = ID("6");
  next.projects[0].state = "running";
  next.exposures[0].funnel = true;
  let history = updateHistory(baseline(data), client(next));
  assert.equal(history.sources.native.reason, "unconfirmed-listeners");
  assert.equal(history.sources.native.omittedListeners, 1);
  assert.deepEqual(resources(history).map(entry => entry.domain), ["configured-route", "project"]);
  next = advance(next, 2000);
  next.listeners[0].id = ID("7");
  history = updateHistory(history, client(next));
  assert.equal(gaps(history).filter(entry => entry.sourceId === "native").length, 1);
  assert.equal(resources(history).filter(entry => entry.domain === "listener").length, 0);
  next = advance(next, 3000);
  next.listeners[0].processId = ID("1");
  history = updateHistory(history, client(next));
  assert.equal(history.sources.native.status, "baseline");
  assert.equal(resources(history).filter(entry => entry.domain === "listener").length, 0);
});

test("PID reuse uses distinct confirmed identities", () => {
  const data = snapshot();
  const next = advance(data, 1000, ["native"]);
  next.processes[0].id = ID("7");
  next.processes[0].startTime = stamp(1000);
  next.listeners[0].id = ID("8");
  next.listeners[0].processId = ID("7");
  const history = updateHistory(baseline(data), client(next));
  assert.deepEqual(resources(history).map(entry => entry.kind), ["observed-removed", "observed-added"]);
});

test("inactive/logout/pagehide and collector/host/boot identities clear private history", () => {
  const data = snapshot();
  const next = advance(data, 1000);
  next.projects[0].state = "running";
  const history = updateHistory(baseline(data), client(next));
  for (const extra of [{ active: false }, { active: false, snapshot: null }, { snapshot: null }]) {
    assert.deepEqual(updateHistory(history, client(next, extra)), emptyHistory());
  }
  for (const mutate of [v => { v.collectorInstance = "new-instance"; }, v => { v.host.id = "new-host"; }, v => { v.host.bootId = "new-boot"; }]) {
    const replacement = advance(next, 2000);
    mutate(replacement);
    const cleared = updateHistory(history, client(replacement));
    assert.equal(resources(cleared).length, 0);
    assert.equal(cleared.entries.length, 4);
  }
});

test("a retained restart flag clears once and does not prevent future tracking", () => {
  const data = snapshot();
  const restarted = client(data, { restart: true });
  let history = updateHistory(baseline(data), restarted);
  const entries = history.entries;
  history = updateHistory(history, restarted);
  assert.deepEqual(history.entries, entries);
  const next = advance(data, 1000);
  next.projects[0].state = "running";
  history = updateHistory(history, client(next));
  assert.equal(resources(history).length, 1);
});

test("projections are detached, bounded and omit known sensitive fields", () => {
  const data = snapshot();
  data.projects[0].name = "<literal>\u202e" + "x".repeat(300);
  data.projects[0].root = "/secret-directory";
  data.projects[0].urls = ["https://secret-url.example/full"];
  data.projects[0].stateReason = "secret-reason";
  data.exposures[0].target = "http://secret-target.example/full";
  data.sources[0].diagnostics = [{ code: "secret-code", message: "secret-diagnostic" }];
  data.processes[0].cwd = "/secret-working-directory";
  let history = baseline(data);
  assert.match(history.sources.ddev.records[0].label, /^<literal>\\u202E/);
  assert.ok(history.sources.ddev.records[0].label.length <= 120);
  const serialized = JSON.stringify(history);
  for (const text of ["secret-directory", "secret-url", "secret-reason", "secret-target", "secret-code", "secret-diagnostic", "secret-working-directory"]) {
    assert.ok(!serialized.includes(text));
  }
  data.projects[0].name = "changed after projection";
  assert.ok(!JSON.stringify(history).includes("changed after projection"));
  freeze(history);
  const next = advance(data, 1000);
  next.projects[0].state = "running";
  history = updateHistory(history, client(next));
  assert.equal(resources(history).length, 1);
  next.projects[0].state = "stopped";
  assert.equal(resources(history)[0].after.state, "running");
});

test("oversized identity strings reset explicitly instead of comparing truncated prefixes", () => {
  for (const field of ["collectorInstance", "hostId", "bootId"]) {
    const data = snapshot();
    const next = advance(data, 1000);
    const set = value => field === "collectorInstance" ? next.collectorInstance = value : next.host[field === "hostId" ? "id" : "bootId"] = value;
    set("x".repeat(120) + "first");
    let history = updateHistory(baseline(data), client(next));
    assert.equal(history.identity, null);
    assert.equal(history.entries.length, 0);
    assert.ok(Object.values(history.sources).every(source => source.reason === "identity-limit"));
    set("x".repeat(120) + "second");
    history = updateHistory(history, client(next));
    assert.equal(history.identity, null);
    assert.equal(history.entries.length, 0);
  }
});

test("known full paths and URLs do not survive label fallback projection", () => {
  const data = snapshot();
  data.listeners[0].reportedName = null;
  data.processes[0].displayLabel = "/private/customer/tools/server";
  data.exposures[0].host = "https://customer.example/private/route";
  data.projects[0].name = "/private/customer/project-name";
  const history = baseline(data);
  assert.equal(history.sources.native.records[0].label, "server (port 4317)");
  assert.equal(history.sources.tailscale.records[0].label, "Configured route (port 8443)");
  assert.equal(history.sources.ddev.records[0].label, "project-name");
  assert.ok(!JSON.stringify(history).includes("/private/customer"));
  assert.ok(!JSON.stringify(history).includes("https://customer.example"));
});

test("record overflow is explicit and later bounded observations rebaseline", () => {
  const data = snapshot();
  const next = advance(data, 1000, ["ddev"]);
  next.projects = Array.from({ length: 10001 }, (_, i) => ({ ...data.projects[0], id: i.toString(16).padStart(64, "0") }));
  let history = updateHistory(baseline(data), client(next));
  assert.equal(history.sources.ddev.reason, "record-limit");
  assert.ok(history.sources.ddev.records.length <= 10000);
  assert.equal(resources(history).length, 0);
  next.projects = [];
  history = updateHistory(history, client(advance(next, 2000, ["ddev"])));
  assert.equal(history.sources.ddev.status, "baseline");
  assert.equal(resources(history).length, 0);
});

test("only the newest 200 transitions survive with increasing event IDs", () => {
  let data = snapshot();
  let history = baseline(data);
  for (let i = 1; i <= 250; i++) {
    data = advance(data, i * 1000);
    data.projects[0].state = i % 2 ? "running" : "paused";
    history = updateHistory(history, client(data));
  }
  assert.equal(history.entries.length, 200);
  assert.equal(history.entries[0].id, 55);
  assert.equal(history.entries.at(-1).id, 254);
  assert.ok(history.entries.every(entry => entry.kind === "state-changed"));
});

test("initial unavailable sources expose waiting coverage and constant reason meanings", () => {
  const data = snapshot();
  Object.assign(data.sources[2], { observationTime: null, availability: "initializing", complete: false, freshness: "unknown", observationGeneration: 0 });
  const history = baseline(data);
  assert.equal(history.sources.ddev.status, "waiting");
  assert.equal(history.sources.ddev.reason, "source-not-ready");
  assert.equal(history.sources.ddev.coverage.availability, "initializing");
  assert.equal(resources(history).length, 0);
  assert.ok(Object.values(history.sources).every(source => source.reason === null || typeof HISTORY_REASONS[source.reason] === "string"));
});

test("the reducer keeps its entry objects across updates, which the trend hints' refetch rule relies on", () => {
  const data = snapshot();
  const first = baseline(data);
  assert.equal(sessionAdded(emptyHistory(), first), true, "the baselines are new");
  const second = advance(data, 5000);
  const same = updateHistory(first, client(second));
  assert.equal(sessionAdded(first, same), false, "an update without a change holds the same objects");
  const next = advance(second, 10000, ["native"]);
  next.listeners.push({ ...next.listeners[0], id: ID("6"), port: 4318 });
  const grown = updateHistory(same, client(next));
  assert.equal(resources(grown).length, 1);
  assert.equal(sessionAdded(same, grown), true, "an added listener");
});
