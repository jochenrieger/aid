import test from "node:test";
import assert from "node:assert/strict";
import { emptyHistory, updateHistory, HISTORY_REASONS, HISTORY_SOURCE_IDS } from "../static/history-model.js";
import { snapshot, ID, START, stamp } from "./fixtures.mjs";

const ENGINE = ID("e"), OTHER_ENGINE = ID("8");
const scope = data => data.sources.find(source => source.id === "containers");
const events = history => history.entries.filter(entry => entry.domain === "container");
const gaps = history => history.entries.filter(entry => entry.sourceId === "containers" && entry.kind === "observation-gap");
const port = (extra = {}) => ({ privatePort: 8080, protocol: "tcp", publicPort: 18080, bindAddress: "127.0.0.1", ...extra });
function data() {
  const result = snapshot();
  Object.assign(scope(result), { observationScopeId: ENGINE, availability: "ok", complete: true, recordCount: 2, diagnostics: [] });
  result.containers = result.containers.slice(0, 2);
  return result;
}
function client(value, extra = {}) {
  return { active: true, snapshot: value, uncertain: false, now: Date.parse(value.generatedAt), restart: false, ...extra };
}
const baseline = value => updateHistory(emptyHistory(), client(value));
function advance(value, delta, ids = ["containers"], generation = value.generation + 1) {
  const next = structuredClone(value);
  next.generation = generation;
  next.generatedAt = stamp(delta);
  for (const source of next.sources) if (ids.includes(source.id)) {
    source.observationGeneration = generation;
    source.observationTime = stamp(delta);
  }
  if (ids.includes("containers")) next.containers.forEach(row => { row.observedAt = stamp(delta); });
  return next;
}
function empty(value = data()) {
  value.containers = [];
  scope(value).recordCount = 0;
  return value;
}
function freeze(value) {
  Object.freeze(value);
  for (const child of Object.values(value)) if (child && typeof child === "object" && !Object.isFrozen(child)) freeze(child);
  return value;
}

test("scoped populated and empty first observations establish baselines without additions", () => {
  assert.deepEqual(HISTORY_SOURCE_IDS, ["native", "tailscale", "ddev", "containers"]);
  assert.ok(Object.isFrozen(HISTORY_SOURCE_IDS));
  for (const value of [data(), empty()]) {
    const history = baseline(value);
    assert.equal(events(history).length, 0);
    assert.equal(history.sources.containers.status, "baseline");
    assert.equal(history.sources.containers.continuity.observationScopeId, ENGINE);
    assert.equal(history.entries.filter(entry => entry.kind === "baseline-established").length, 4);
  }
});

test("same-engine additions and populated-to-empty removals have distinct observation/detection times", () => {
  const first = empty();
  const populated = advance(first, 1000, ["containers"], 19);
  populated.containers = data().containers;
  let history = updateHistory(baseline(first), client(populated, { now: START + 1300 }));
  assert.deepEqual(events(history).map(entry => entry.kind), ["observed-added", "observed-added"]);
  assert.ok(events(history).every(entry => entry.previousObservedAt === stamp(0) && entry.observedAt === stamp(1000) && entry.detectedAt === stamp(1300)));
  history = updateHistory(history, client(empty(advance(populated, 2000, ["containers"], 42))));
  assert.deepEqual(events(history).slice(2).map(entry => entry.kind), ["observed-removed", "observed-removed"]);
  assert.equal(gaps(history).length, 0, "shared generation jumps are normal");
  assert.ok(events(history).every(entry => entry.sourceId === "containers" && entry.entityId.length === 64));
});

test("empty engine replacement, even at the same generation, requires a later baseline", () => {
  for (const sameGeneration of [false, true]) {
    const first = empty();
    const replaced = sameGeneration ? structuredClone(first) : advance(first, 1000);
    scope(replaced).observationScopeId = OTHER_ENGINE;
    let history = updateHistory(baseline(first), client(replaced));
    assert.equal(history.sources.containers.reason, "engine-changed");
    assert.equal(gaps(history).length, 1);
    history = updateHistory(history, client(replaced));
    assert.equal(history.sources.containers.reason, "awaiting-newer");
    const recovered = advance(replaced, 2000);
    history = updateHistory(history, client(recovered));
    assert.equal(history.sources.containers.status, "baseline");
    assert.equal(events(history).length, 0);
    assert.equal(gaps(history).length, 1);
  }
});

test("nonempty engine changes never join equal container identities across namespaces", () => {
  const first = data();
  const replaced = advance(first, 1000);
  scope(replaced).observationScopeId = OTHER_ENGINE;
  replaced.containers.forEach(row => { row.engineId = OTHER_ENGINE; row.state = "dead"; });
  let history = updateHistory(baseline(first), client(replaced));
  assert.equal(history.sources.containers.reason, "engine-changed");
  assert.equal(events(history).length, 0);
  history = updateHistory(history, client(advance(replaced, 2000)));
  assert.equal(history.sources.containers.status, "baseline");
  assert.equal(events(history).length, 0);
});

test("missing, malformed, oversize and mismatching engine scopes disable container comparison", () => {
  for (const mutate of [
    value => { delete scope(value).observationScopeId; },
    value => { scope(value).observationScopeId = null; },
    value => { scope(value).observationScopeId = ENGINE.toUpperCase(); },
    value => { scope(value).observationScopeId = ENGINE + "a"; },
    value => { scope(value).observationScopeId = ENGINE + "b"; },
    value => { value.containers[0].engineId = OTHER_ENGINE; },
    value => { value.containers[1].id = value.containers[0].id; }
  ]) {
    const first = data(), next = advance(first, 1000, ["containers", "ddev"]);
    next.projects[0].state = "running";
    mutate(next);
    const history = updateHistory(baseline(first), client(next));
    assert.equal(history.sources.containers.status, "gap");
    assert.equal(history.sources.containers.reason, "invalid-metadata");
    assert.equal(events(history).length, 0);
    assert.equal(history.entries.filter(entry => entry.domain === "project").length, 1);
    assert.ok(!JSON.stringify(history).includes(ENGINE + "a"));
    assert.ok(!JSON.stringify(history).includes(ENGINE + "b"));
  }
  const value = empty();
  scope(value).observationScopeId = null;
  assert.equal(baseline(value).sources.containers.reason, "invalid-metadata", "empty accepted inventories still need an engine");
});

test("retained same-scope failures pause once and recover without reporting disappearance", () => {
  for (const availability of ["unavailable", "partial", "unsupported"]) {
    const first = data(), failed = advance(first, 1000, []);
    Object.assign(scope(failed), { availability, complete: false, freshness: "stale" });
    let history = updateHistory(baseline(first), client(failed));
    assert.equal(history.sources.containers.status, "gap");
    assert.equal(gaps(history).length, 1);
    history = updateHistory(history, client(failed));
    assert.equal(gaps(history).length, 1);
    const recovered = empty(advance(failed, 2000));
    Object.assign(scope(recovered), { availability: "ok", complete: true, freshness: "fresh" });
    history = updateHistory(history, client(recovered));
    assert.equal(history.sources.containers.status, "baseline");
    assert.equal(events(history).length, 0);
  }
});

test("failed or canceled invalidations clear scope and empty interval without inventing removals", () => {
  for (const availability of ["unavailable", "out-of-scope"]) {
    const first = data(), invalidated = empty(advance(first, 1000, []));
    Object.assign(scope(invalidated), { observationScopeId: null, availability, complete: false,
      freshness: "unknown", observationTime: null, lastSuccess: null });
    let history = updateHistory(baseline(first), client(invalidated));
    assert.equal(history.sources.containers.reason, "engine-changed");
    assert.equal(events(history).length, 0);
    history = updateHistory(history, client(advance(invalidated, 1500, [])));
    assert.equal(events(history).length, 0);
    const exposing = advance(invalidated, 2000);
    Object.assign(scope(exposing), { observationScopeId: OTHER_ENGINE, availability: "ok", complete: true, freshness: "fresh" });
    history = updateHistory(history, client(exposing));
    assert.equal(history.sources.containers.status, "gap", "the first accepted new engine observation exposes a continuity change");
    history = updateHistory(history, client(advance(exposing, 3000)));
    assert.equal(history.sources.containers.status, "baseline");
    assert.equal(events(history).length, 0);
  }
});

test("partial observations and uncertain clients require a newer eligible recovery baseline", () => {
  for (const makeGap of [
    value => { Object.assign(scope(value), { availability: "partial", complete: false }); },
    value => { scope(value).complete = false; }
  ]) {
    const first = data(), exposing = empty(advance(first, 1000));
    makeGap(exposing);
    let history = updateHistory(baseline(first), client(exposing));
    Object.assign(scope(exposing), { availability: "ok", complete: true });
    history = updateHistory(history, client(exposing));
    assert.equal(history.sources.containers.status, "gap");
    assert.equal(history.sources.containers.reason, "awaiting-newer");
    history = updateHistory(history, client(advance(exposing, 2000)));
    assert.equal(history.sources.containers.status, "baseline");
    assert.equal(events(history).length, 0);
  }
  const first = data();
  let history = updateHistory(baseline(first), client(first, { uncertain: true }));
  history = updateHistory(history, client(first));
  assert.equal(history.sources.containers.reason, "awaiting-newer");
  history = updateHistory(history, client(empty(advance(first, 1000))));
  assert.equal(history.sources.containers.status, "baseline");
  assert.equal(events(history).length, 0);
});

test("TTL equality and skipped TTL-sized observation intervals pause container comparison", () => {
  const first = data();
  assert.equal(updateHistory(baseline(first), client(first, { now: START + scope(first).ttlMillis })).sources.containers.reason, "not-fresh");
  const next = empty(advance(first, scope(first).ttlMillis));
  let history = updateHistory(baseline(first), client(next));
  assert.equal(history.sources.containers.reason, "observation-gap");
  history = updateHistory(history, client(advance(next, scope(first).ttlMillis + 1000)));
  assert.equal(history.sources.containers.status, "baseline");
  assert.equal(events(history).length, 0);
});

test("same-generation data/time changes and reversed observation order never yield container events", () => {
  for (const mutate of [
    value => { value.containers[0].state = "dead"; },
    value => { value.containers[0].ports[0].publicPort++; },
    value => { scope(value).observationTime = stamp(1000); },
    value => { scope(value).observationGeneration = 0; },
    value => { scope(value).observationGeneration = 2; scope(value).observationTime = stamp(-1000); }
  ]) {
    const first = data(), changed = structuredClone(first);
    mutate(changed);
    const history = updateHistory(baseline(first), client(changed));
    assert.equal(history.sources.containers.reason, "observation-order");
    assert.equal(events(history).length, 0);
  }
});

test("known differing states report a change while null breaks state knowledge", () => {
  const first = data();
  let next = advance(first, 1000);
  next.containers[0].state = "exited";
  let history = updateHistory(baseline(first), client(next));
  assert.equal(events(history).length, 1);
  assert.equal(events(history)[0].kind, "reported-state-changed");
  assert.equal(events(history)[0].before.state, "running");
  assert.equal(events(history)[0].after.state, "exited");
  next = advance(next, 2000);
  next.containers[0].state = null;
  history = updateHistory(history, client(next));
  assert.equal(history.sources.containers.records[0].value.state, null);
  next = advance(next, 3000);
  next.containers[0].state = "running";
  history = updateHistory(history, client(next));
  assert.equal(events(history).length, 1);
  next = advance(next, 4000);
  next.containers[0].state = "dead";
  history = updateHistory(history, client(next));
  assert.equal(events(history).length, 2);
});

test("name and reported health changes alone are ignored; repeated render notifications deduplicate", () => {
  const first = data(), next = advance(first, 1000, ["containers"], 30);
  next.containers[0].names = ["renamed observed container"];
  next.containers[0].reportedHealth = "unhealthy";
  let history = updateHistory(baseline(first), client(next));
  assert.equal(events(history).length, 0);
  assert.equal(history.sources.containers.records[0].label, "renamed observed container");
  const count = history.entries.length;
  for (const extra of [{ busy: true }, { busy: false }, { query: "hidden filter", hidden: [next.containers[0].id] }]) {
    history = updateHistory(history, client(next, extra));
    assert.equal(history.entries.length, count);
  }
});

test("port tuples sort/deduplicate and equivalent IPv6 spellings preserve family without events", () => {
  const first = data();
  first.containers[0].ports = [port({ bindAddress: "2001:0DB8:0000:0000:0000:0000:0000:0001" }),
    port({ privatePort: 80, publicPort: null, bindAddress: null }),
    port({ privatePort: 81, bindAddress: "::FFFF:127.0.0.1" })];
  const next = advance(first, 1000);
  next.containers[0].ports = [port({ privatePort: 81, bindAddress: "0:0:0:0:0:ffff:7f00:1" }),
    port({ privatePort: 80, publicPort: null, bindAddress: null }), port({ bindAddress: "2001:db8::1" }), port({ bindAddress: "2001:db8::1" })];
  let history = updateHistory(baseline(first), client(next));
  assert.equal(events(history).length, 0);
  const tuples = history.sources.containers.records[0].value.ports;
  assert.deepEqual(tuples.map(tuple => tuple.privatePort), [80, 81, 8080]);
  assert.equal(tuples[1].bindAddress, "::ffff:127.0.0.1");
  assert.equal(tuples[2].bindAddress, "2001:db8::1");
  const sameGeneration = structuredClone(next);
  sameGeneration.generation = first.generation;
  scope(sameGeneration).observationGeneration = scope(first).observationGeneration;
  scope(sameGeneration).observationTime = scope(first).observationTime;
  const repeated = updateHistory(baseline(first), client(sameGeneration));
  assert.equal(repeated.sources.containers.reason, null, "equivalent tuple order/spelling is unchanged data even at one generation");
  assert.equal(events(repeated).length, 0);
  const differentFamily = advance(next, 2000);
  differentFamily.containers[0].ports[0].bindAddress = "127.0.0.1";
  history = updateHistory(history, client(differentFamily));
  assert.equal(events(history)[0].kind, "port-mappings-changed");
});

test("public-port and bind null distinctions, protocol and private ports produce reported mapping changes", () => {
  for (const patch of [{ publicPort: null }, { bindAddress: null }, { bindAddress: "0.0.0.0" },
    { protocol: "udp" }, { protocol: "sctp" }, { privatePort: 8081 }]) {
    const first = data();
    first.containers[0].ports = [port()];
    const next = advance(first, 1000);
    next.containers[0].ports = [port(patch)];
    const history = updateHistory(baseline(first), client(next));
    assert.deepEqual(events(history).map(entry => entry.kind), ["port-mappings-changed"]);
    assert.equal(events(history)[0].after.portCount, 1);
    assert.deepEqual(events(history)[0].after.ports[0], port(patch));
  }
});

test("simultaneous state and mapping changes emit two bounded detached entries", () => {
  const first = data();
  first.containers[0].ports = Array.from({ length: 10 }, (_, i) => port({ privatePort: 80 + i }));
  const next = advance(first, 1000);
  next.containers[0].state = "dead";
  next.containers[0].ports[9].publicPort++;
  const history = updateHistory(freeze(baseline(first)), client(freeze(next)));
  const changes = events(history);
  assert.deepEqual(changes.map(entry => entry.kind), ["reported-state-changed", "port-mappings-changed"]);
  for (const entry of changes) for (const side of [entry.before, entry.after]) {
    assert.deepEqual(Object.keys(side).sort(), ["portCount", "ports", "portsTruncated", "state"]);
    assert.equal(side.ports.length, 8);
    assert.equal(side.portCount, 10);
    assert.equal(side.portsTruncated, true);
  }
  assert.equal(history.sources.containers.records[0].value.ports.length, 10);
  assert.notStrictEqual(changes[0].after.ports, changes[1].after.ports);
  assert.notStrictEqual(changes[0].after.ports[0], history.sources.containers.records[0].value.ports[0]);
  changes[0].after.ports[0].privatePort = 65535;
  assert.equal(changes[1].after.ports[0].privatePort, 80);
  assert.equal(history.sources.containers.records[0].value.ports[0].privatePort, 80);
});

test("input-port budget counts duplicates and overflow pauses only containers until a later baseline", () => {
  function volume(count) {
    const value = data();
    value.containers = Array.from({ length: Math.ceil(count / 250) }, (_, i) => ({ ...value.containers[0],
      id: i.toString(16).padStart(64, "0"), ports: Array.from({ length: Math.min(250, count - i * 250) }, () => port()) }));
    return value;
  }
  const first = volume(10000);
  assert.equal(baseline(first).sources.containers.status, "baseline");
  assert.equal(baseline(first).sources.containers.records.reduce((n, row) => n + row.value.ports.length, 0), 40);
  const overflow = advance(volume(10001), 1000, ["containers", "ddev"]);
  overflow.projects[0].state = "running";
  let history = updateHistory(baseline(first), client(overflow));
  assert.equal(history.sources.containers.reason, "port-limit");
  assert.equal(events(history).length, 0);
  assert.equal(history.entries.filter(entry => entry.domain === "project").length, 1);
  const bounded = empty(advance(overflow, 2000));
  history = updateHistory(history, client(bounded));
  assert.equal(history.sources.containers.status, "baseline");
  assert.equal(events(history).length, 0);
});

test("record overflow, invalid ports and nonliteral addresses disable comparison without retaining bad inputs", () => {
  const first = data();
  const overflow = advance(first, 1000);
  overflow.containers = Array.from({ length: 10001 }, (_, i) => ({ ...first.containers[0], id: i.toString(16).padStart(64, "0"), ports: [] }));
  assert.equal(updateHistory(baseline(first), client(overflow)).sources.containers.reason, "record-limit");
  const excessPorts = advance(first, 1000);
  excessPorts.containers[0].ports = Array.from({ length: 257 }, () => port());
  assert.equal(updateHistory(baseline(first), client(excessPorts)).sources.containers.reason, "invalid-metadata");
  for (const patch of [{ privatePort: 0 }, { publicPort: 65536 }, { protocol: "unknown" },
    { bindAddress: "https://private.invalid/path" }, { bindAddress: "private-hostname" },
    { bindAddress: "fe80::1%private-zone" }, { bindAddress: "01.2.3.4" }, { bindAddress: "::ffff:01.2.3.4" }]) {
    const bad = advance(first, 1000);
    bad.containers[0].ports = [port(patch)];
    const history = updateHistory(baseline(first), client(bad));
    assert.equal(history.sources.containers.reason, "invalid-metadata");
    assert.equal(events(history).length, 0);
    assert.ok(!JSON.stringify(history).includes("private-"));
    assert.ok(!JSON.stringify(history).includes("private.invalid"));
  }
});

test("a 10,000-tuple baseline keeps full comparison detail while entries remain eight-tuple previews", () => {
  const first = data();
  first.containers = Array.from({ length: 40 }, (_, i) => ({ ...first.containers[0],
    id: i.toString(16).padStart(64, "0"), ports: Array.from({ length: 250 }, (_, j) => port({ privatePort: j + 1 })) }));
  const initial = baseline(first);
  assert.equal(initial.sources.containers.records.reduce((n, row) => n + row.value.ports.length, 0), 10000);
  const next = advance(first, 1000);
  next.containers[0].ports[249].publicPort++;
  const history = updateHistory(initial, client(next));
  assert.equal(events(history).length, 1, "a mapping beyond preview detail remains part of comparison");
  assert.equal(events(history)[0].after.ports.length, 8);
  assert.equal(events(history)[0].after.portCount, 250);
  assert.equal(events(history)[0].after.portsTruncated, true);
  assert.equal(history.sources.containers.records[0].value.ports[249].publicPort, 18081);
});

test("names are escaped/bounded or use basename/opaque fallback, with no sensitive field retention", () => {
  const first = data();
  first.containers[0].names = ["<literal>\u202e" + "x".repeat(200)];
  first.containers[0].reportedHealth = "private-health";
  first.containers[0].containerId = "private-source-id";
  first.containers[0].raw = { path: "/private-directory", argv: ["private-argument"], url: "https://private.invalid/path" };
  scope(first).diagnostics = [{ code: "private-code", message: "private-diagnostic" }];
  const history = baseline(first);
  assert.match(history.sources.containers.records[0].label, /^<literal>\\u202E/);
  assert.ok(history.sources.containers.records[0].label.length <= 120);
  assert.ok(!JSON.stringify(history).includes("private-"));
  first.containers[0].names[0] = "changed after projection";
  first.containers[0].ports[0].publicPort = 99;
  assert.ok(!JSON.stringify(history).includes("changed after projection"));
  assert.equal(history.sources.containers.records[0].value.ports[0].publicPort, 18080);
  for (const [name, expected] of [["/private/customer/container", "container"],
    ["https://private.invalid/path", `Container ${first.containers[0].id.slice(0, 12)}`],
    [undefined, `Container ${first.containers[0].id.slice(0, 12)}`]]) {
    const value = data();
    value.containers[0].names = name === undefined ? [] : [name];
    assert.equal(baseline(value).sources.containers.records[0].label, expected);
  }
});

test("container coverage changes remain separate from state and health and do not affect other sources", () => {
  const first = data(), next = advance(first, 1000, ["containers", "ddev"]);
  scope(next).version = "new reported version";
  next.projects[0].state = "running";
  let history = updateHistory(baseline(first), client(next));
  assert.equal(history.sources.containers.reason, "source-changed");
  assert.equal(history.entries.filter(entry => entry.sourceId === "containers" && entry.kind === "coverage-changed").length, 1);
  assert.equal(events(history).length, 0);
  assert.equal(history.entries.filter(entry => entry.domain === "project").length, 1);
  history = updateHistory(history, client(advance(next, 2000)));
  assert.equal(history.sources.containers.status, "baseline");
});

test("container history clears on logout/pagehide, restart and collector/host/boot changes", () => {
  const first = data(), next = advance(first, 1000);
  next.containers[0].state = "dead";
  const history = updateHistory(baseline(first), client(next));
  for (const extra of [{ active: false }, { snapshot: null }]) assert.deepEqual(updateHistory(history, client(next, extra)), emptyHistory());
  for (const mutate of [value => { value.collectorInstance = "replacement"; }, value => { value.host.id = "replacement"; },
    value => { value.host.bootId = "replacement"; }]) {
    const replaced = advance(next, 2000);
    mutate(replaced);
    assert.equal(events(updateHistory(history, client(replaced))).length, 0);
  }
  let restarted = updateHistory(history, client(next, { restart: true }));
  assert.equal(events(restarted).length, 0);
  restarted = updateHistory(restarted, client(next, { restart: true }));
  const newer = advance(next, 2000);
  newer.containers[0].state = "running";
  assert.equal(events(updateHistory(restarted, client(newer))).length, 1);
});

test("the shared 200-entry cap retains only bounded container details and authored reason meanings", () => {
  let value = data(), history = baseline(value);
  for (let i = 1; i <= 240; i++) {
    value = advance(value, i * 1000, HISTORY_SOURCE_IDS);
    value.containers[0].state = i % 2 ? "dead" : "running";
    history = updateHistory(history, client(value));
  }
  assert.equal(history.entries.length, 200);
  assert.ok(history.entries.every(entry => entry.domain === "container"));
  assert.ok(history.entries.every(entry => entry.before.ports.length <= 8 && entry.after.ports.length <= 8));
  assert.ok(history.entries.every((entry, i, entries) => i === 0 || entry.id > entries[i - 1].id));
  assert.equal(typeof HISTORY_REASONS["engine-changed"], "string");
  assert.equal(typeof HISTORY_REASONS["port-limit"], "string");
  assert.ok(Object.isFrozen(HISTORY_REASONS));
});
