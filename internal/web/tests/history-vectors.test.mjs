// Shared parity vectors for the browser reducer and the collector's Go port
// (internal/collect/history_vectors_test.go runs the same files).
//
// A step holds a clock in milliseconds after START, one uncertain flag and the
// observations of the sources that advanced. Records use the transport field
// names and state every field a reducer reads; the rest is completed here to
// the shape validateSnapshot accepts. IDs are short hexadecimal tokens, padded
// on the left with zeros to 64 characters. Expected times are clock values.
//
// The Go side maps a step to Store calls. This runner mirrors only what the
// Store publishes about a source (generation, observation time, retained
// records, invalidation and freshness) and starts, like the Store, with a
// publication in which every source is initializing. The container source has
// no engine scope there, so its first accepted observation exposes the engine
// and is the barrier, and the accepted observation after it is the container
// baseline. Most cases repeat the first observation there.
import test from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { emptyHistory, updateHistory, HISTORY_SOURCE_IDS } from "../static/history-model.js";
import { DataError, validateSnapshot } from "../static/model.js";
import { emptySnapshot, START, stamp } from "./fixtures.mjs";

const directory = new URL("./history-vectors/", import.meta.url);
const files = readdirSync(directory).filter(name => name.endsWith(".json")).sort();
const expand = token => token.padStart(64, "0");
const KINDS = { native: ["processes", "listeners"], tailscale: ["exposures"], ddev: ["projects"], containers: ["containers"] };
// Both runners must read these from the vector, never from a default.
const REQUIRED = {
  processes: ["id", "identityAuthoritative", "displayLabel"],
  listeners: ["id", "processId", "reportedName", "protocol", "family", "port"],
  projects: ["id", "name", "state"],
  exposures: ["id", "host", "port", "listenerMode", "funnel"],
  containers: ["id", "engineId", "names", "state", "ports"]
};
const DEFAULTS = {
  processes: { hostId: "synthetic-host", bootId: null, pid: 101, ppid: null, uid: 501, startTime: null, startTimeReason: null,
    displayLabelReason: null, displayLabelProvenance: "synthetic", displayLabelTruncated: false,
    executablePath: null, executablePathReason: null, cwd: "/fixture/vector-directory", cwdReason: null },
  listeners: { processReason: null, reportedNameProvenance: "synthetic", reportedNameReason: null, address: "127.0.0.1" },
  projects: { root: "/fixture/vector-directory", stateReason: null, reportedState: "", urls: ["https://vector-url.invalid/path"],
    locality: "synthetic", coverage: "synthetic" },
  exposures: { scope: "node", scopeId: "synthetic", mount: "/", targetType: "http-proxy", target: "http://vector-target.invalid/path",
    supported: true, reason: null },
  containers: { reportedHealth: null }
};

function record(id, kind, row, clock) {
  for (const key of REQUIRED[kind]) assert.ok(Object.hasOwn(row, key), `${kind} rows must state ${key}`);
  const full = { ...DEFAULTS[kind], ...row, id: expand(row.id), sourceId: id, observedAt: stamp(clock) };
  if (kind === "listeners" && row.processId !== null) full.processId = expand(row.processId);
  if (kind === "containers") Object.assign(full, { engineId: expand(row.engineId), containerId: full.id });
  return full;
}

// generate adds count records with the IDs 0x900000000 plus index.
function generated(id, observation) {
  const { count = 0, ports = 0 } = observation.generate ?? {};
  if (count === 0) return [];
  assert.ok(id === "ddev" || id === "containers", "generate is defined for ddev and containers");
  const generatedID = index => (0x900000000 + index).toString(16);
  return Array.from({ length: count }, (_, index) => id === "ddev"
    ? { id: generatedID(index), name: `generated-${index}`, state: "running" }
    : { id: generatedID(index), engineId: observation.scopeId, names: [], state: "running",
      ports: Array.from({ length: ports }, () => ({ privatePort: 8080, protocol: "tcp", publicPort: null, bindAddress: null })) });
}

function initialSource(config = {}) {
  const intervalMillis = config.intervalMillis ?? 30000;
  return { availability: "initializing", complete: false, coverage: config.coverage ?? "synthetic-scope", version: config.version ?? null,
    intervalMillis, ttlMillis: 3 * intervalMillis, lastAttempt: null, lastSuccess: null, observationTime: null, observationScopeId: null,
    observationGeneration: 0, invalidated: false, records: {} };
}

// The Store's own freshness: no tolerance, stale at the TTL and before the observation.
function freshness(source, clock) {
  if (source.lastSuccess === null) return "unknown";
  const age = clock - source.lastSuccess;
  const usable = source.availability === "ok" || source.availability === "partial";
  return source.invalidated || !usable || age < 0 || age >= source.ttlMillis ? "stale" : "fresh";
}

// A failed read keeps the dated records unless it discards the namespace. A
// result inside an uncertain step belongs to an attempt from before the
// discontinuity, so its source stays invalidated.
function apply(source, id, observation, step, generation) {
  source.lastAttempt = step.clock;
  source.availability = observation.availability;
  source.complete = observation.complete === true && observation.availability === "ok";
  if (typeof observation.version === "string") source.version = observation.version;
  if (observation.discardPrevious === true || observation.availability === "out-of-scope") {
    Object.assign(source, { records: {}, lastSuccess: null, observationTime: null, observationScopeId: null, invalidated: false });
  }
  if (observation.availability !== "ok" && observation.availability !== "partial") return;
  source.records = Object.fromEntries(KINDS[id].map(kind => [kind,
    [...(observation[kind] ?? []), ...(kind === KINDS[id].at(-1) ? generated(id, observation) : [])].map(row => record(id, kind, row, step.clock))]));
  Object.assign(source, { lastSuccess: step.clock, observationTime: step.clock, observationGeneration: generation, invalidated: step.uncertain === true });
  if (id === "containers") source.observationScopeId = typeof observation.scopeId === "string" ? expand(observation.scopeId) : null;
}

function snapshotOf(store, clock, generation) {
  const data = emptySnapshot();
  const time = value => value === null ? null : stamp(value);
  Object.assign(data, { generation, generatedAt: stamp(clock) });
  data.sources = data.sources.map(source => {
    const state = store[source.id];
    return !state ? source : { ...source, version: state.version, availability: state.availability, freshness: freshness(state, clock),
      complete: state.complete, coverage: state.coverage, lastAttempt: time(state.lastAttempt), lastSuccess: time(state.lastSuccess),
      observationTime: time(state.observationTime), observationScopeId: state.observationScopeId,
      observationGeneration: state.observationGeneration, durationMillis: 0, intervalMillis: state.intervalMillis, ttlMillis: state.ttlMillis,
      recordCount: Object.values(state.records).reduce((count, rows) => count + rows.length, 0), diagnostics: [] };
  });
  for (const [id, kinds] of Object.entries(KINDS)) for (const kind of kinds) data[kind] = store[id].records[kind] ?? [];
  return data;
}

function run(vector) {
  const store = Object.fromEntries(HISTORY_SOURCE_IDS.map(id => [id, initialSource(vector.sources?.[id])]));
  let generation = 1, history = emptyHistory();
  const feed = (clock, uncertain, invalidTransport) => {
    const snapshot = snapshotOf(store, clock, generation);
    if (invalidTransport) assert.throws(() => validateSnapshot(snapshot), DataError, "the step is marked as invalid transport");
    else validateSnapshot(snapshot);
    history = updateHistory(history, { active: true, snapshot, uncertain, now: START + clock, receivedAt: snapshot.generatedAt, restart: false });
  };
  feed(0, false, false);
  for (const step of vector.steps) {
    const uncertain = step.uncertain === true;
    for (const id of Object.keys(step.apply ?? {})) assert.ok(HISTORY_SOURCE_IDS.includes(id), `${id} is outside history`);
    if (uncertain) for (const source of Object.values(store)) if (source.lastSuccess !== null) source.invalidated = true;
    for (const id of HISTORY_SOURCE_IDS) if (step.apply?.[id]) apply(store[id], id, step.apply[id], step, ++generation);
    feed(step.clock, uncertain, step.invalidTransport === true);
  }
  return history.entries;
}

// Source-coverage entries compare by kind, source and reason only; the
// browser's after.reason is the wire reason of a gap entry.
const offset = value => value === null ? null : Date.parse(value) - START;
const actual = entry => entry.domain === "source-coverage"
  ? { kind: entry.kind, domain: entry.domain, source: entry.sourceId, reason: entry.kind === "observation-gap" ? entry.after.reason : null }
  : { kind: entry.kind, domain: entry.domain, source: entry.sourceId, entityId: entry.entityId, label: entry.label, reason: null,
    before: entry.before, after: entry.after, previousObservedAt: offset(entry.previousObservedAt), observedAt: offset(entry.observedAt) };
const expected = entry => entry.domain === "source-coverage"
  ? { kind: entry.kind, domain: entry.domain, source: entry.source, reason: entry.reason ?? null }
  : { kind: entry.kind, domain: entry.domain, source: entry.source, entityId: expand(entry.entityId), label: entry.label, reason: entry.reason ?? null,
    before: entry.before ?? null, after: entry.after ?? null, previousObservedAt: entry.previousObservedAt ?? null, observedAt: entry.observedAt ?? null };

test("the six shared vector files are present", () => {
  assert.deepEqual(files, ["baselines.json", "containers.json", "coverage.json", "labels.json", "limits.json", "resources.json"]);
});

for (const name of files) {
  const file = JSON.parse(readFileSync(new URL(name, directory), "utf8"));
  test(`${name} describes itself and its excluded cases`, () => {
    assert.ok(typeof file.description === "string" && file.description.length > 0);
    assert.ok(Array.isArray(file.excluded) && Array.isArray(file.cases) && file.cases.length > 0);
    for (const exclusion of file.excluded) assert.ok(exclusion.case && exclusion.reason);
    assert.equal(new Set(file.cases.map(vector => vector.name)).size, file.cases.length);
  });
  for (const vector of file.cases) {
    test(`${name}: ${vector.name}`, () => {
      assert.ok(vector.description && vector.steps.length > 0 && vector.expected.length > 0);
      const entries = run(vector);
      assert.ok(entries.length < 200, "a vector must stay below the session cap so no entry is dropped");
      assert.deepEqual(entries.map(actual), vector.expected.map(expected));
      const serialized = JSON.stringify(entries);
      for (const text of ["vector-directory", "vector-url", "vector-target"]) assert.ok(!serialized.includes(text));
    });
  }
}
