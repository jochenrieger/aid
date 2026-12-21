import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import {
  validateSnapshot, validateHistory, DataError, safe, unknown, records, filtered, effectiveFreshness, freshnessLabel,
  coverageLabel, correlationPresentation, sourceMessage, countLabel, projectState, projectUndecided, projectDerived, projectActive, workingDirectory, targetDirectory, address, timestamp, age, duration,
  missingSelectionMessage, continuesProcessGroup, exposurePresentation, addressParts, hostPort, sourceTone, recordTone,
  containerState, containerHealth, containerPort, containerPortsMessage,
  DEFINITION_ISSUES, definitionPresentation, definitionPresence, definitionIssueLabels
} from "../static/model.js";
import * as model from "../static/model.js";
import { snapshot, START, ID, stamp, definition, unconfirmedSnapshot, unsupportedSnapshot, emptySnapshot } from "./fixtures.mjs";
const context = (now = START, uncertain = false) => ({ now, uncertain, receivedAt: stamp(0) });

test("scheduled definitions require schema 7, exact sources, private whitelist fields and globally unique identities", () => {
  assert.equal(validateSnapshot(snapshot()).sources.length, 7);
  for (const version of ["1", "2", "3", "4", "5", "6"]) {
    const data = snapshot();
    data.schemaVersion = version;
    assert.throws(() => validateSnapshot(data), error => error.code === "schema");
  }
  const mutations = [
    data => { data.sources.pop(); }, data => { data.sources[4].id = "containers"; },
    data => { data.launchdDefinitions = null; }, data => { delete data.launchdDefinitions; },
    data => { data.launchdDefinitions[0].sourceId = "native"; },
    data => { data.launchdDefinitions[0].id = data.listeners[0].id; },
    data => { data.launchdDefinitions.push({ ...data.launchdDefinitions[0] }); },
    data => { data.launchdDefinitions[0].definitionPresent = false; },
    data => { data.launchdDefinitions[0].definitionPresent = "true"; },
    data => { data.launchdDefinitions[0].observedAt = null; },
    data => { data.launchdDefinitions[0].path = "/synthetic/omitted"; },
    data => { data.launchdDefinitions[0].issues = ["private-raw-error"]; },
    data => { data.launchdDefinitions[0].issues = ["definition-label-invalid", "definition-label-invalid"]; },
    data => { data.launchdDefinitions[0].issues = Array(33).fill("definition-malformed"); }
  ];
  for (const key of Object.keys(definition())) mutations.push(data => { delete data.launchdDefinitions[0][key]; });
  for (const mutate of mutations) {
    const data = snapshot();
    mutate(data);
    assert.throws(() => validateSnapshot(data), DataError);
  }
  const data = snapshot();
  data.launchdDefinitions[0].issues = Object.keys(DEFINITION_ISSUES);
  assert.equal(validateSnapshot(data), data, "all fixed entry issues are accepted without arbitrary text");
});

const invalidSnapshot = error => error instanceof DataError && error.code === "invalid";

test("schema 7 has no catalogue: a snapshot that still carries the member is refused, and schema 6 is the schema error", () => {
  // The object a schema 6 snapshot required, absent and applied.
  const absent = { status: "absent", reason: null, observedAt: null, entries: [] };
  const applied = { status: "ok", reason: null, observedAt: stamp(0), entries: [{ reportedName: "fixture-server", explanation: "Synthetic fixture listener", hidden: true }] };
  const accepted = snapshot();
  assert.deepEqual([accepted.schemaVersion, Object.hasOwn(accepted, "catalogue")], ["7", false], "the factory ships schema 7 without the member");
  assert.equal(validateSnapshot(accepted), accepted);
  assert.equal(Object.hasOwn(model, "CATALOGUE_REASONS"), false, "the page keeps no catalogue reasons");
  // Any own member of that name is refused, whatever it holds. The check is the member's own: a member the validator
  // does not name passes beside it.
  for (const value of [absent, applied, null, undefined, [], "absent", {}]) {
    assert.throws(() => validateSnapshot({ ...snapshot(), catalogue: value }), invalidSnapshot, JSON.stringify(value));
  }
  const additive = { ...snapshot(), explanations: absent };
  assert.equal(validateSnapshot(additive), additive);
  // The build before: schema 6 is the schema error with its catalogue and without it, as is the next version.
  for (const version of ["6", "8"]) {
    for (const extra of [{ catalogue: applied }, {}]) {
      assert.throws(() => validateSnapshot({ ...snapshot(), schemaVersion: version, ...extra }), error => error instanceof DataError && error.code === "schema", version);
    }
  }
  // A version that is no string is corrupt data, not another schema.
  assert.throws(() => validateSnapshot({ ...snapshot(), schemaVersion: 7 }), invalidSnapshot);
});

test("scheduled declaration bounds retain exact nullable types, UTF-8 labels and all calendar components", () => {
  const invalid = [
    { label: "" }, { label: "é".repeat(129) }, { label: 123 },
    { disabled: "false" }, { runAtLoad: 0 }, { startInterval: 0 }, { startInterval: 2147483648 },
    { startInterval: 1.5 }, { startInterval: "300" }, { startCalendarInterval: {} },
    { startCalendarInterval: Array(65).fill({ minute: null, hour: null, day: null, weekday: null, month: null }) }
  ];
  const bounds = { minute: [0, 59], hour: [0, 23], day: [1, 31], weekday: [0, 7], month: [1, 12] };
  for (const [key, [min, max]] of Object.entries(bounds)) {
    for (const value of [min - 1, max + 1, "1", 1.5]) {
      invalid.push({ startCalendarInterval: [{ minute: null, hour: null, day: null, weekday: null, month: null, [key]: value }] });
    }
    const missing = { minute: null, hour: null, day: null, weekday: null, month: null };
    delete missing[key];
    invalid.push({ startCalendarInterval: [missing] });
    for (const value of [null, min, max]) {
      const data = snapshot();
      data.launchdDefinitions = [definition(undefined, { startCalendarInterval: [{ minute: null, hour: null, day: null, weekday: null, month: null, [key]: value }] })];
      assert.equal(validateSnapshot(data), data, `${key} ${value}`);
    }
  }
  invalid.push({ startCalendarInterval: [{ minute: null, hour: null, day: null, weekday: null, month: null, secret: "omitted" }] });
  for (const extra of invalid) {
    const data = snapshot();
    data.launchdDefinitions = [definition(undefined, extra)];
    assert.throws(() => validateSnapshot(data), DataError, JSON.stringify(extra));
  }
  const data = snapshot();
  data.launchdDefinitions = Array.from({ length: 2048 }, (_, index) => definition((index + 0x50000).toString(16).padStart(64, "0"), {
    label: "é".repeat(128), startInterval: 2147483647,
    startCalendarInterval: Array(64).fill({ minute: 59, hour: 23, day: 31, weekday: 7, month: 12 })
  }));
  assert.equal(validateSnapshot(data), data);
  data.launchdDefinitions.push(definition(ID("0")));
  assert.throws(() => validateSnapshot(data), DataError);
  data.launchdDefinitions = [definition(undefined, { label: null, definitionPresent: null })];
  assert.equal(validateSnapshot(data), data);
});

test("KeepAlive is a strict Boolean or conditional whitelist with omitted values", () => {
  const check = keepAlive => {
    const data = snapshot();
    data.launchdDefinitions = [definition(undefined, { keepAlive })];
    return validateSnapshot(data);
  };
  for (const value of [false, true]) assert.ok(check({ kind: "boolean", value, conditions: [], omitted: false }));
  const conditional = { kind: "conditional", value: null, conditions: ["SuccessfulExit", "Crashed", "PathState", "OtherJobEnabled", "NetworkState"], omitted: true };
  assert.ok(check(conditional));
  assert.ok(check({ ...conditional, conditions: [], omitted: false }));
  for (const keepAlive of [
    { ...conditional, kind: "guess" }, { ...conditional, value: true }, { ...conditional, omitted: null },
    { ...conditional, conditions: ["PathState", "PathState"] }, { ...conditional, conditions: ["private-job-label"] },
    { ...conditional, conditions: null }, { ...conditional, conditionValues: { PathState: "omitted" } },
    { kind: "boolean", value: null, conditions: [], omitted: false },
    { kind: "boolean", value: "true", conditions: [], omitted: false },
    { kind: "boolean", value: false, conditions: ["Crashed"], omitted: false },
    { kind: "boolean", value: true, conditions: [], omitted: true }
  ]) assert.throws(() => check(keepAlive), DataError);
  for (const key of Object.keys(conditional)) {
    const missing = { ...conditional };
    delete missing[key];
    assert.throws(() => check(missing), DataError);
  }
});

test("definition presentation distinguishes unspecified declarations from unreadable or invalid supplied fields", () => {
  const raw = definition();
  let fields = definitionPresentation(raw);
  for (const key of ["disabled", "interval", "calendar", "runAtLoad", "keepAlive"]) assert.equal(fields[key], "Not specified");
  assert.equal(fields.summary, "No interval or calendar schedule");
  for (const extra of [{ definitionPresent: null }, { issues: ["definition-binary-unsupported"] }, { issues: ["definition-malformed"] }]) {
    fields = definitionPresentation({ ...raw, ...extra });
    for (const key of ["disabled", "interval", "calendar", "runAtLoad", "keepAlive"]) assert.match(fields[key], /^Unknown:/);
    assert.equal(fields.summary, "Schedule unknown");
  }
  fields = definitionPresentation({ ...raw, issues: ["definition-disabled-invalid", "definition-start-interval-invalid"] });
  assert.match(fields.disabled, /^Unknown: the setting is invalid/);
  assert.match(fields.interval, /^Unknown:/);
  assert.equal(fields.runAtLoad, "Not specified", "one invalid field does not invent problems in other fields");
  fields = definitionPresentation({ ...raw, disabled: true, runAtLoad: false, startInterval: 1,
    startCalendarInterval: [{ minute: null, hour: null, day: null, weekday: 7, month: null }],
    keepAlive: { kind: "conditional", value: null, conditions: ["SuccessfulExit", "NetworkState"], omitted: true } });
  assert.equal(fields.disabled, "Yes, as set in the job file");
  assert.equal(fields.runAtLoad, "No, as set in the job file");
  assert.match(fields.interval, /^Every 1 second$/);
  assert.match(fields.calendar, /Minute any \(wildcard\).*Weekday 7/);
  assert.match(fields.keepAlive, /Last exit was successful.*not implemented by macOS.*values are not shown.*Other conditions are not shown/);
  for (const key of ["loaded", "runtimePID", "effectiveEnabled", "nextRun"]) assert.match(fields[key], /^Unknown:/);
  assert.equal(definitionPresentation({ ...raw, startCalendarInterval: [] }).calendar, "No calendar entries");
  assert.equal(definitionPresentation({ ...raw, keepAlive: { kind: "boolean", value: false, conditions: [], omitted: false } }).keepAlive, "No, as set in the job file");
});

test("definition presence, empty coverage and missing selections never turn stale or partial observations into absence", () => {
  const data = snapshot(), source = data.sources[4], raw = data.launchdDefinitions[0];
  const record = records(data, "scheduled").find(record => record.id === raw.id);
  assert.equal(definitionPresence(raw, source, context()), "Job file read");
  assert.equal(definitionPresence({ ...raw, definitionPresent: null }, source, context()), "Unknown whether the file is there");
  assert.match(missingSelectionMessage(record, source, context()), /Not in the latest reading, which was incomplete/);
  for (const availability of ["initializing", "partial", "unavailable", "unsupported", "out-of-scope"]) {
    source.availability = availability;
    assert.doesNotMatch(sourceMessage(source, "live", "definitions", context()), /^No job files found/);
    assert.match(missingSelectionMessage(record, source, context()), availability === "partial" ? /which was incomplete, so the job file may still be there/ : /cannot tell whether the job file is still there/);
  }
  Object.assign(source, { availability: "ok", complete: true });
  assert.match(sourceMessage(source, "live", "definitions", context()), /No job files found.*Jobs defined elsewhere are not listed here/);
  assert.match(missingSelectionMessage(record, source, context()), /not in the current complete reading\. A job loaded from elsewhere may still exist/);
  for (const ctx of [context(START + source.ttlMillis + 1), context(START, true)]) {
    assert.match(definitionPresence(raw, source, ctx), /unknown whether it is still there/);
    assert.match(missingSelectionMessage(record, source, ctx), /cannot tell whether the job file is still there/);
  }
  source.availability = "unavailable";
  assert.match(definitionPresence(raw, source, context()), /unknown whether it is still there/, "availability qualifies retained fresh timestamps");
  assert.match(definitionIssueLabels(record), /definition-label-ambiguous/);
});

test("v3 parses additive fields, null unknowns and synthetic source states", () => {
  for (const availability of ["initializing", "ok", "partial", "unavailable", "unsupported", "out-of-scope"]) {
    const data = snapshot();
    data.sources[0].availability = availability;
    data.sources[0].complete = availability === "ok";
    data.additive = { future: true };
    assert.equal(validateSnapshot(data), data);
  }
});
test("incompatible schemas and corrupt nested types are rejected without coercion", () => {
  const mutations = [
    v => { v.schemaVersion = "1"; }, v => { v.sources = null; }, v => { v.sources[0].complete = "true"; },
    v => { v.sources[1].id = "native"; }, v => { v.sources[0].observationTime = "not-a-date"; },
    v => { v.sources[0].diagnostics = [{}]; }, v => { v.processes[0].pid = "101"; },
    v => { v.processes[0].displayLabel = { html: "x" }; }, v => { v.listeners[0].port = -1; },
    v => { v.listeners.push({ ...v.listeners[0] }); }, v => { v.projects[0].urls = [null]; },
    v => { v.exposures[0].funnel = "false"; }, v => { v.correlations[0].listenerIds = null; },
    v => { v.correlations[0].evidence[0].freshness = "green"; }, v => { v.listeners[0].sourceId = "ddev"; },
    v => { v.projects[0].id = v.listeners[0].id; },
    v => { v.correlations[0].evidence.push({ ...v.correlations[0].evidence[0] }); }
  ];
  for (const mutate of mutations) {
    const data = snapshot();
    mutate(data);
    assert.throws(() => validateSnapshot(data), DataError);
  }
  for (const value of [null, [], "data", 1, {}]) assert.throws(() => validateSnapshot(value), DataError);
});
test("container contract requires five unique sources, typed bounded records and scoped identities", () => {
  const data = snapshot();
  assert.equal(validateSnapshot(data), data);
  const old = structuredClone(data);
  old.schemaVersion = "1";
  assert.throws(() => validateSnapshot(old), error => error.code === "schema");
  const mutations = [
    v => { v.sources.pop(); }, v => { v.sources[3].id = "native"; },
    v => { v.containers = null; }, v => { delete v.containers; },
    v => { v.containers[0].sourceId = "ddev"; }, v => { v.containers[0].engineId = "engine"; },
    v => { v.containers[0].containerId = ID("F"); }, v => { v.containers[0].id = v.listeners[0].id; },
    v => { v.containers[0].names = null; }, v => { v.containers[0].names = [1]; },
    v => { v.containers[0].names = Array(17).fill("name"); }, v => { v.containers[0].names = ["é".repeat(129)]; },
    v => { v.containers[0].state = "stopped"; }, v => { delete v.containers[0].state; },
    v => { v.containers[0].reportedHealth = "ok"; }, v => { delete v.containers[0].reportedHealth; },
    v => { v.containers[0].ports = null; }, v => { v.containers[0].ports = Array(257).fill(v.containers[0].ports[0]); },
    v => { v.containers[0].ports[0].privatePort = 0; }, v => { v.containers[0].ports[0].publicPort = "18080"; },
    v => { v.containers[0].ports[0].publicPort = 65536; }, v => { v.containers[0].ports[0].protocol = "TCP"; },
    v => { delete v.containers[0].ports[0].bindAddress; },
    v => { v.containers[0].observedAt = null; },
    v => { v.containers.push({ ...v.containers[0], id: ID("6") }); },
    v => { v.containers = Array(2049).fill(v.containers[0]); }
  ];
  for (const mutate of mutations) {
    const invalid = structuredClone(data);
    mutate(invalid);
    assert.throws(() => validateSnapshot(invalid), DataError);
  }
  data.containers[0].names = ["é".repeat(128)];
  data.containers[0].ports = Array(256).fill(data.containers[0].ports[0]);
  assert.equal(validateSnapshot(data), data);
  data.containers.push({ ...data.containers[0], id: ID("6"), engineId: ID("7") });
  assert.throws(() => validateSnapshot(data), DataError, "records from another engine cannot share an observation scope");
});
test("container scope is required for accepted empty observations and retained with dated failures", () => {
  const data = emptySnapshot();
  const source = data.sources.find(source => source.id === "containers");
  for (const availability of ["ok", "partial", "unavailable"]) {
    source.availability = availability;
    assert.equal(validateSnapshot(data), data);
  }
  for (const value of [undefined, "", "e".repeat(63), "E".repeat(64), 1]) {
    source.observationScopeId = value;
    assert.throws(() => validateSnapshot(data), DataError);
  }
  source.observationScopeId = null;
  for (const availability of ["ok", "partial"]) {
    source.availability = availability;
    assert.throws(() => validateSnapshot(data), DataError, "empty accepted inventories still identify their engine");
  }
  source.observationTime = null;
  for (const availability of ["initializing", "unsupported", "unavailable", "out-of-scope"]) {
    source.availability = availability;
    assert.equal(validateSnapshot(data), data);
  }
  const populated = snapshot();
  populated.sources[3].observationScopeId = null;
  assert.throws(() => validateSnapshot(populated), DataError);
});
test("container bind addresses accept only literal IPv4 and IPv6 without zones or guessed defaults", () => {
  const data = snapshot();
  const mapping = data.containers[0].ports[0];
  for (const bind of [null, "127.0.0.1", "0.0.0.0", "::", "::1", "2001:db8::1", "::ffff:192.0.2.1", "1:2:3:4:5:6:7:8"]) {
    mapping.bindAddress = bind;
    assert.equal(validateSnapshot(data), data, String(bind));
  }
  for (const bind of ["", "localhost", "010.0.0.1", "256.0.0.1", "[::1]", "fe80::1%en0", "1:2:3", "1:2:3:4:5:6:7:8:9", "1:::2", "1::2::3", "1:2:3:4:5:6:7:8::", "127.0.0.1/8"]) {
    mapping.bindAddress = bind;
    assert.throws(() => validateSnapshot(data), DataError, bind);
  }
});
test("container record and field bounds accept the maximum without concealing truncation", () => {
  const data = snapshot();
  const base = data.containers[0];
  base.names = Array(16).fill("é".repeat(128));
  base.ports = Array(256).fill({ privatePort: 1, protocol: "sctp", publicPort: 65535, bindAddress: "::" });
  data.containers = Array.from({ length: 2048 }, (_, index) => ({ ...base,
    id: (index + 0x10000).toString(16).padStart(64, "0"), containerId: (index + 0x20000).toString(16).padStart(64, "0") }));
  assert.equal(validateSnapshot(data), data);
  data.containers.push({ ...base, id: ID("6"), containerId: ID("7") });
  assert.throws(() => validateSnapshot(data), DataError, "a unique 2,049th container is over the inventory bound");
  const one = snapshot();
  for (const state of [null, "created", "running", "paused", "restarting", "exited", "removing", "dead"]) {
    one.containers[0].state = state;
    assert.equal(validateSnapshot(one), one);
  }
  for (const reportedHealth of [null, "none", "starting", "healthy", "unhealthy"]) {
    one.containers[0].reportedHealth = reportedHealth;
    assert.equal(validateSnapshot(one), one);
  }
});
test("port and health presentation preserves unknown fields without claiming reachability", () => {
  const data = snapshot(), source = data.sources[3], container = data.containers[0];
  assert.match(containerPort(container.ports[0]), /^127\.0\.0\.1:18080 → 8080\/TCP · Published$/);
  assert.match(containerPort(container.ports[1]), /^Unknown address:18081/);
  assert.equal(containerPort(data.containers[1].ports[0]), "6379/TCP · Not published");
  assert.equal(containerState(data.containers[2]), "Unknown");
  assert.equal(containerHealth(data.containers[2]), "Unknown");
  assert.equal(containerHealth(data.containers[1]), "None reported");
  assert.match(containerPortsMessage(data.containers[2], source, context()), /Ports unknown/);
  Object.assign(source, { availability: "ok", complete: true });
  assert.equal(containerPortsMessage(data.containers[2], source, context()), "No port mappings reported");
  for (const ctx of [context(START + source.ttlMillis + 1), context(START, true)]) {
    assert.match(containerPortsMessage(data.containers[2], source, ctx), /Ports unknown/);
  }
  assert.equal(recordTone(records(data, "containers")[0], data, context()), "ok", "green is the reported running state, not a health verdict");
  container.reportedHealth = "unhealthy";
  assert.equal(recordTone(records(data, "containers")[0], data, context()), "ok", "reported health has its own indicator and leaves the state's tone alone");
  assert.match(sourceMessage(source, "live", "containers", context()), /reports no containers/);
  source.availability = "partial";
  assert.match(sourceMessage(source, "live", "containers", context()), /Some entries may be missing/);
});
test("hostile controls and bidi formats become visible literals for display and filtering", () => {
  const hostile = "<img onerror='x'>\u0000\u000a\u0085\u202e\u200b\u2066\ufeff";
  assert.equal(safe(hostile), "<img onerror='x'>\\u0000\\u000A\\u0085\\u202E\\u200B\\u2066\\uFEFF");
  assert.equal(safe("\u034f\u{e0001}"), "\\u034F\\u{E0001}");
  const data = snapshot();
  data.listeners[0].reportedName = hostile;
  const rows = records(data, "services");
  assert.equal(rows[0].name, safe(hostile));
  assert.equal(filtered(rows, "onerror").length, 1);
  assert.equal(filtered(rows, "\\u202e").length, 1);
  assert.equal(filtered(rows, "[onerror]").length, 0);
});
test("listener command leads; ps label is fallback only with confirmed identity", () => {
  const data = snapshot();
  data.processes[0].displayLabel = "argv-zero";
  assert.equal(records(data, "services")[0].name, "worker-preview");
  data.listeners[0].reportedName = null;
  assert.equal(records(data, "services")[0].name, "argv-zero");
  data.processes[0].identityAuthoritative = false;
  assert.equal(records(data, "services")[0].name, "Unknown");
  data.listeners[0].processId = null;
  assert.equal(records(data, "services")[0].meta, "Owner unknown");
  assert.equal(unknown(null, "not-observed"), "Unknown (not-observed)");
});
test("stable listener and route ordering uses identity, family, address and numeric ports", () => {
  const data = snapshot();
  data.listeners = [10, 2, 1].map((port, index) => ({ ...data.listeners[0], id: ID(String(index + 6)), port }));
  assert.deepEqual(records(data, "services").filter(v => v.kind === "listener").map(v => v.raw.port), [1, 2, 10]);
  data.exposures = [10, 2, 1].map((port, index) => ({ ...data.exposures[0], id: ID(String(index + 6)), port }));
  assert.deepEqual(records(data, "forwards").map(v => v.raw.port), [1, 2, 10]);
  data.listeners[0].family = "IPv6";
  data.listeners[0].address = "::1";
  assert.equal(address(data.listeners[0]), "[::1]:10 TCP");
});
test("listener and identified process counts remain distinct; projects have their own count", () => {
  const data = snapshot();
  data.listeners.push({ ...data.listeners[0], id: ID("6"), port: 4318 });
  let all = records(data, "services");
  assert.equal(countLabel(data, "services", all, all, "", false), "2 listeners across 1 identified process · 1 DDEV project");
  const shown = filtered(all, "4318");
  assert.match(countLabel(data, "services", all, shown, "4318", true), /^Last received: 1 of 2 listeners/);
  data.processes[0].identityAuthoritative = false;
  all = records(data, "services");
  assert.match(countLabel(data, "services", all, all, "", false), /0 identified processes/);
  data.sources.forEach(s => { s.observationTime = null; });
  assert.equal(countLabel(data, "services", all, [], "", false), "Counts appear after the first reading");
});
test("source TTL expires despite repeated receipts, and partial coverage stays partial", () => {
  const data = snapshot();
  const source = data.sources[0];
  assert.equal(effectiveFreshness(source, context(START + 15000)), "fresh");
  assert.equal(effectiveFreshness(source, context(START + 15001)), "stale");
  assert.equal(effectiveFreshness(source, context(START - 3000)), "unknown");
  source.availability = "partial";
  source.complete = false;
  assert.equal(effectiveFreshness(source, context()), "fresh");
  assert.equal(coverageLabel(source), "Partial");
  source.complete = true;
  assert.equal(coverageLabel(source), "Completeness unknown");
  assert.match(freshnessLabel(source, context(START, true)), /^Unknown: not refreshed since/);
});
test("matches and misses demote whenever any input is uncertain, expired, partial or contradictory", () => {
  for (const outcome of ["matched", "no-compatible-listener-observed"]) {
    const data = snapshot();
    data.correlations[0].outcome = outcome;
    const correlation = data.correlations[0];
    assert.equal(correlationPresentation(correlation, data, context()).current, true);
    assert.match(correlationPresentation(correlation, data, context(START, true)).label, /^Last known:/);
    assert.equal(correlationPresentation(correlation, data, context(START + 15001)).current, false);
    data.sources[0].availability = "partial";
    assert.equal(correlationPresentation(correlation, data, context()).current, false);
    data.sources[0].availability = "ok";
    data.correlations[0].evidence[0].generation = 0;
    assert.equal(correlationPresentation(correlation, data, context()).current, false);
  }
});
test("unknown ownership, project states and source empties never fabricate success", () => {
  const data = snapshot();
  const ddev = data.sources[2];
  ddev.availability = "unsupported";
  assert.equal(sourceMessage(ddev, "live", "projects"), "AID does not read DDEV on this Mac.");
  assert.equal(sourceMessage(ddev, "fixture", "projects"), "DDEV: Not supported");
  assert.equal(projectState(data.projects[0]), "Paused");
  data.projects[0].state = "other";
  data.projects[0].reportedState = "starting";
  assert.equal(projectState(data.projects[0]), "Unknown state (starting)");
  // A derived unknown state names its reason: DDEV's word, or why it was not decided.
  for (const [reason, label] of [["starting", "Starting"], ["unhealthy", "Unhealthy"], ["restarting", "Restarting"], ["project-directory-missing", "Directory missing"], ["config-missing", "Configuration missing"], ["engine-unavailable", "Unknown: engine not available"], ["identity-conflict", "Unknown: could not be determined"], ["constructor", "Unknown: could not be determined"]]) {
    assert.equal(projectState({ state: "unknown", stateReason: reason, reportedState: "" }), label);
  }
  assert.equal(projectState({ state: "running", stateReason: "starting", reportedState: "running" }), "Running");
  assert.equal(projectDerived({ coverage: "derived-registry-engine" }) && projectDerived({ coverage: "registry-only" }) && projectDerived({ coverage: "engine-only" }), true);
  assert.equal(projectDerived({ coverage: "synthetic-fixture-only" }), false);
  const native = data.sources[0];
  native.observationTime = null;
  assert.match(sourceMessage(native, "fixture", "listeners"), /Waiting for the first reading/);
  native.observationTime = stamp(0);
  assert.match(sourceMessage(native, "fixture", "listeners"), /^No listening processes found/);
  native.availability = "unavailable";
  assert.equal(sourceMessage(native, "fixture", "listeners"), "Listening processes: Could not be read");
  assert.equal(timestamp(null, START), "Unknown");
  assert.match(timestamp(stamp(0), START), /0s ago/);
});
test("duration is the figure of age without ago, and null for a missing, unreadable or reversed span", () => {
  const from = "2026-10-02T12:00:00Z";
  const later = seconds => new Date(Date.parse(from) + seconds * 1000).toISOString();
  for (const [seconds, figure] of [[0, "0s"], [12, "12s"], [59, "59s"], [60, "1m"], [180, "3m"], [3599, "59m"], [5 * 3600, "5h"], [86399, "23h"], [2 * 86400, "2d"]]) {
    assert.equal(duration(from, later(seconds)), figure);
    assert.equal(age(from, Date.parse(later(seconds))), `${figure} ago`);
  }
  // A span under one second reads 0s, and the browser clock plays no part.
  assert.equal(duration(from, "2026-10-02T12:00:00.999Z"), "0s");
  assert.equal(duration(null, from), null);
  assert.equal(duration(from, null), null);
  assert.equal(duration("not a time", from), null);
  assert.equal(duration(from, "not a time"), null);
  assert.equal(duration(later(1), from), null);
  // age keeps its own sentences.
  assert.equal(age(null, Date.parse(from)), "age unknown");
  assert.equal(age(later(1), Date.parse(from)), "time is ahead of this browser");
});

test("Go-serialized live-shaped fixture validates with null boot, unconfirmed ownership and unsupported fields", () => {
  const data = JSON.parse(readFileSync(new URL("./live-shaped.json", import.meta.url), "utf8"));
  assert.equal(validateSnapshot(data), data);
  assert.equal(data.mode, "live");
  assert.equal(data.host.bootId, null);
  assert.ok(data.processes.every(process => process.identityAuthoritative === false && process.bootId === null));
  assert.ok(data.listeners.every(listener => listener.processId === null && listener.processReason === "identity-unconfirmed"));
  assert.match(data.sources[1].observationTime, /\.123456789\+02:00$/);
  // The Go store serialises schema 7 without a catalogue.
  assert.deepEqual([data.schemaVersion, Object.hasOwn(data, "catalogue")], ["7", false]);
  const services = records(data, "services");
  assert.deepEqual(services.map(record => record.name), ["native fixture", "native second", "fixture-running", "fixture-starting", "fixture-unregistered", "fixture-gone", "fixture-paused", "fixture-stopped", "fixture-undecided"]);
  assert.ok(services.filter(record => record.kind === "listener").every(record => record.meta === "Owner unknown"));
  assert.equal(countLabel(data, "services", services, services, "", false), "2 listeners across 0 identified processes · 7 DDEV projects");
  // The observer's shape: derived states, a reason for every unknown one, no URLs.
  const projects = services.filter(record => record.kind === "project");
  assert.deepEqual(projects.map(record => projectState(record.raw)), ["Running", "Starting", "Running", "Directory missing", "Paused", "Stopped", "Unknown: could not be determined"]);
  assert.ok(projects.every(record => projectDerived(record.raw) && record.raw.urls.length === 0 && (record.raw.state === "unknown") === (record.raw.stateReason !== null)));
  assert.equal(data.sources[2].availability, "partial");
  assert.equal(coverageLabel(data.sources[2]), "Partial");
  const forwards = records(data, "forwards");
  assert.equal(forwards.length, 4);
  assert.equal(forwards.filter(record => !record.raw.supported).length, 2);
  const missingTarget = forwards.filter(record => record.raw.target === "");
  assert.ok(missingTarget.every(record => record.address.startsWith("Unknown (") && record.name !== ":0"));
  assert.ok(forwards.find(record => record.raw.listenerMode === "").meta.includes("Unknown (web-handler-unobserved)"));
});
test("unconfirmed observation turnover retains uncertainty wording without claiming a listener disappeared", () => {
  const first = records(validateSnapshot(unconfirmedSnapshot()), "services")[0];
  const second = records(validateSnapshot(unconfirmedSnapshot(5000)), "services")[0];
  assert.notEqual(first.id, second.id);
  assert.equal(first.name, second.name);
  assert.match(missingSelectionMessage(first), /^AID could not confirm which process owns this port/);
  assert.equal(missingSelectionMessage(first).includes("No longer"), false);
  assert.match(missingSelectionMessage(records(snapshot(), "services")[0]), /^No longer in the latest reading\./);
});
test("successful empty inventories qualify stale and unknown observations separately from failures", () => {
  const data = emptySnapshot();
  for (const [index, type] of [[0, "listeners"], [1, "routes"], [2, "projects"]]) {
    const source = data.sources[index];
    assert.equal(sourceMessage(source, data.mode, type, context()).startsWith("Last reading"), false);
    const expired = sourceMessage(source, data.mode, type, context(START + source.ttlMillis + 1));
    assert.match(expired, /^Last reading \(stale\): No /);
    source.freshness = "stale";
    assert.match(sourceMessage(source, data.mode, type), /^Last reading \(stale\): No /);
    source.freshness = "unknown";
    assert.match(sourceMessage(source, data.mode, type, context()), /^Last reading \(unknown\): (No |The container engine reports no )/);
    source.availability = "unavailable";
    assert.equal(sourceMessage(source, data.mode, type, context()).startsWith("Last reading"), false);
  }
});
test("unsupported routes expose unknown fields and reasons without invented blank addresses or port zero", () => {
  const data = validateSnapshot(unsupportedSnapshot());
  const record = records(data, "forwards")[0];
  const presentation = exposurePresentation(record.raw);
  for (const key of ["host", "port", "mount", "target", "listenerMode", "targetType"]) assert.equal(presentation[key], "Unknown (unsupported-handler)");
  assert.equal(presentation.support, "Unsupported (unsupported-handler)");
  assert.equal(record.address, "Unknown (unsupported-handler)");
  assert.equal(record.name.includes(":0"), false);
  assert.equal(record.meta.includes("Unknown (unsupported-handler)"), true);
  assert.equal(filtered([record], "unknown (unsupported-handler)").length, 1);
  record.raw.reason = "bad\u202ename";
  assert.equal(exposurePresentation(record.raw).support, "Unsupported (bad\\u202Ename)");
});
test("project state lookup ignores inherited object keys", () => {
  for (const state of ["constructor", "toString", "__proto__"]) assert.equal(projectState({ state, reportedState: state }), `Unknown state (${state})`);
});
test("address parts match the joined address and bracket IPv6 hosts", () => {
  const data = snapshot();
  assert.deepEqual(addressParts(data.listeners[0]), { host: "127.0.0.1", port: "4317", protocol: "TCP" });
  data.listeners[0].family = "IPv6";
  data.listeners[0].address = "::1\u202e";
  const parts = addressParts(data.listeners[0]);
  assert.deepEqual(parts, { host: "[::1\\u202E]", port: "4317", protocol: "TCP" });
  assert.equal(address(data.listeners[0]), `${parts.host}:${parts.port} ${parts.protocol}`);
});
test("host and port join with brackets only when the caller asks", () => {
  assert.equal(hostPort("127.0.0.1", 4317, false), "127.0.0.1:4317");
  assert.equal(hostPort("::1", 4317, true), "[::1]:4317");
  assert.equal(hostPort("::1", "4317", false), "::1:4317", "the family rule stays with the caller");
  assert.equal(hostPort("fixture.example", "8443", false), "fixture.example:8443", "the host and port are joined as given");
});
test("source tones judge availability, completeness and effective freshness", () => {
  const tone = (mutate, at = context()) => { const data = snapshot(); mutate(data.sources[0]); return sourceTone(data.sources[0], at); };
  assert.equal(tone(() => {}), "ok");
  assert.equal(tone(s => { s.availability = "partial"; s.complete = false; }), "attention");
  assert.equal(tone(s => { s.complete = false; }), "attention");
  assert.equal(tone(s => { s.freshness = "stale"; }), "attention");
  assert.equal(tone(() => {}, context(START + 15001)), "attention");
  assert.equal(tone(s => { s.availability = "unavailable"; s.freshness = "stale"; }), "bad");
  assert.equal(tone(s => { s.availability = "unsupported"; }), "off");
  assert.equal(tone(s => { s.availability = "out-of-scope"; }), "off");
  assert.equal(tone(s => { s.availability = "initializing"; s.observationTime = null; }), "unknown");
  assert.equal(tone(s => { s.availability = "initializing"; }), "unknown");
  assert.equal(tone(() => {}, context(START - 2001)), "unknown");
  assert.equal(tone(s => { s.freshness = "unknown"; }), "unknown");
  assert.equal(tone(() => {}, context(START, true)), "unknown");
  assert.equal(tone(s => { s.availability = "unavailable"; }, context(START, true)), "unknown");
});
test("record tones are green only for a current report and follow the source's freshness before the reported value", () => {
  const tones = (data, at = context()) => Object.fromEntries(["services", "forwards"].flatMap(view => records(data, view)).map(row => [row.kind, recordTone(row, data, at)]));
  assert.deepEqual(tones(snapshot()), { listener: "ok", project: "off", exposure: "ok" });
  let data = snapshot();
  data.projects[0].state = "running";
  assert.equal(tones(data).project, "ok");
  data.projects[0].state = "stopped";
  assert.equal(tones(data).project, "off");
  data.projects[0].state = "starting";
  assert.equal(tones(data).project, "unknown");
  for (const [outcome, expected] of [["no-compatible-listener-observed", "attention"], ["indeterminate", "unknown"], ["unsupported", "off"]]) {
    data = snapshot();
    data.correlations[0].outcome = outcome;
    assert.equal(tones(data).exposure, expected);
  }
  data = snapshot();
  data.correlations = [];
  assert.equal(tones(data).exposure, "unknown");
  data = snapshot();
  data.sources[0].availability = "partial";
  data.sources[0].complete = false;
  assert.deepEqual(tones(data), { listener: "ok", project: "off", exposure: "unknown" }, "an observed listener stays a positive fact in a partial observation");
  data = snapshot();
  data.projects[0].state = "running";
  data.sources.forEach(source => { source.freshness = "stale"; });
  assert.deepEqual(tones(data), { listener: "attention", project: "attention", exposure: "attention" }, "a retained running state is not green");
  assert.deepEqual(tones(snapshot(), context(START, true)), { listener: "unknown", project: "unknown", exposure: "unknown" });
  assert.deepEqual(tones(snapshot(), context(START + 15001)), { listener: "attention", project: "off", exposure: "unknown" });
});
test("a row continues a group only below a shown row of the same confirmed process and identity", () => {
  const data = snapshot();
  data.listeners.push({ ...data.listeners[0], id: ID("a"), port: 4318 }, { ...data.listeners[0], id: ID("b"), port: 4319, reportedName: "other-label" });
  data.projects.push({ ...data.projects[0], id: ID("c"), name: "second-project" });
  const rows = records(data, "services");
  const [first, second] = rows.filter(row => row.name === "worker-preview");
  const renamed = rows.find(row => row.name === "other-label");
  const projects = rows.filter(row => row.kind === "project");
  assert.equal(continuesProcessGroup(first, null), false);
  assert.equal(continuesProcessGroup(second, first), true);
  assert.equal(continuesProcessGroup(renamed, first), false);
  assert.equal(continuesProcessGroup(first, renamed), false);
  const other = snapshot();
  other.processes.push({ ...other.processes[0], id: ID("f"), pid: 102 });
  other.listeners.push({ ...other.listeners[0], id: ID("9"), processId: ID("f"), port: 4318 });
  const [mine, theirs] = records(other, "services").filter(row => row.kind === "listener");
  assert.equal(continuesProcessGroup(theirs, mine), false);
  assert.equal(continuesProcessGroup(projects[1], projects[0]), false);
  assert.equal(continuesProcessGroup(first, projects[0]), false);
  const unowned = unconfirmedSnapshot();
  unowned.listeners.push({ ...unowned.listeners[0], id: ID("d"), port: 4318 });
  const [a, b] = records(unowned, "services").filter(row => row.kind === "listener");
  assert.equal(continuesProcessGroup(b, a), false);
  const unconfirmed = snapshot();
  unconfirmed.processes[0].identityAuthoritative = false;
  unconfirmed.listeners.push({ ...unconfirmed.listeners[0], id: ID("e"), port: 4318 });
  const [c, d] = records(unconfirmed, "services").filter(row => row.kind === "listener");
  assert.equal(c.meta, "PID 101 · Process not confirmed");
  assert.equal(continuesProcessGroup(d, c), false);
});

test("DDEV projects list active ones first, then the others, each by name", () => {
  const data = snapshot();
  const base = data.projects[0];
  const project = (name, state, stateReason, n) => ({ ...base, id: ID("abcdef89"[n]), name, state, stateReason, reportedState: stateReason || state });
  data.projects = [
    project("Zeta", "stopped", null, 0), project("alpha", "paused", null, 1), project("mid", "running", null, 2),
    project("beta", "unknown", "starting", 3), project("gamma", "unknown", "project-directory-missing", 4),
    project("able", "unknown", "unhealthy", 5), project("Delta", "unknown", "restarting", 6), project("omega", "unknown", "engine-unavailable", 7)
  ];
  const names = records(validateSnapshot(data), "services").filter(record => record.kind === "project").map(record => record.name);
  // Names sort without regard to case: "alpha" before "Zeta", "Delta" between "beta" and "mid".
  assert.deepEqual(names, ["able", "beta", "Delta", "mid", "alpha", "gamma", "omega", "Zeta"]);
  assert.equal(projectActive({ state: "running", stateReason: null }), true);
  for (const [state, reason] of [["paused", null], ["stopped", null], ["unknown", "engine-unavailable"], ["unknown", "identity-conflict"], ["unknown", null]]) {
    assert.equal(projectActive({ state, stateReason: reason }), false);
  }
});

test("a listener and a matched route show the working directory of the confirmed process", () => {
  const data = validateSnapshot(snapshot());
  const listener = records(data, "services").find(record => record.kind === "listener");
  assert.equal(listener.directory, "/fixture/project");
  assert.equal(filtered([listener], "fixture/project").length, 1);
  const route = records(data, "forwards")[0];
  assert.equal(route.correlation.outcome, "matched");
  assert.equal(route.directory, "/fixture/project");
  assert.equal(filtered([route], "/fixture/project").length, 1);
  assert.equal(records(data, "services").find(record => record.kind === "project").directory, "");
  // Not shown: an unconfirmed process, an unknown directory, and "/".
  assert.equal(workingDirectory({ identityAuthoritative: false, cwd: "/fixture/project" }), "");
  assert.equal(workingDirectory({ identityAuthoritative: true, cwd: null }), "");
  assert.equal(workingDirectory({ identityAuthoritative: true, cwd: "/" }), "");
  assert.equal(workingDirectory(undefined), "");
  // A route has a directory only for a match whose listeners all belong to
  // processes with one common known directory.
  const processes = new Map([["p1", { identityAuthoritative: true, cwd: "/fixture/a" }], ["p2", { identityAuthoritative: true, cwd: "/fixture/b" }], ["p3", { identityAuthoritative: true, cwd: "/" }]]);
  const listeners = new Map([["l1", { processId: "p1" }], ["l2", { processId: "p1" }], ["l3", { processId: "p2" }], ["l4", { processId: "p3" }], ["l5", { processId: null }]]);
  const directory = (outcome, listenerIds) => targetDirectory({ outcome, listenerIds }, listeners, processes);
  assert.equal(directory("matched", ["l1", "l2"]), "/fixture/a");
  assert.equal(directory("matched", ["l1", "l3"]), "");
  assert.equal(directory("matched", ["l1", "l4"]), "");
  assert.equal(directory("matched", ["l1", "l5"]), "");
  assert.equal(directory("matched", ["missing"]), "");
  assert.equal(directory("matched", []), "");
  assert.equal(directory("no-compatible-listener-observed", ["l1"]), "");
  assert.equal(targetDirectory(undefined, listeners, processes), "");
});

// Synthetic retained-history entries: one per kind and marker family.
const historyBase = {
  sequence: 1, kind: "baseline-established", domain: "source-coverage", source: "ddev", entityId: null, label: "DDEV", before: null, after: null,
  reason: null, count: null, collectorInstance: null, bootId: null, observedAt: stamp(1000), previousObservedAt: stamp(0), recordedAt: stamp(1000)
};
const historyMarker = { ...historyBase, kind: "marker", source: "native", label: "", reason: "collector-restarted", collectorInstance: "synthetic-instance", observedAt: null, previousObservedAt: null };
const coverageValue = (availability, freshness, complete, version = null) => ({ availability, freshness, complete, scope: "synthetic-scope", version });
const containerValue = (state, count) => ({
  state, ports: Array.from({ length: Math.min(count, 8) }, (_, index) => ({ privatePort: 8000 + index, protocol: "tcp", publicPort: 18000 + index, bindAddress: "127.0.0.1" })),
  portCount: count, portsTruncated: count > 8
});
const HISTORY_SAMPLES = {
  restart: historyMarker,
  boot: { ...historyMarker, reason: "boot-recorded", bootId: "synthetic-boot" },
  backpressure: { ...historyMarker, reason: "ledger-backpressure", bootId: "synthetic-boot", previousObservedAt: stamp(0) },
  churn: { ...historyMarker, reason: "coverage-churn", count: 3, previousObservedAt: stamp(0) },
  gap: { ...historyBase, kind: "observation-gap", reason: "not-fresh" },
  baseline: historyBase,
  coverage: { ...historyBase, kind: "coverage-changed", before: coverageValue("initializing", "unknown", false), after: coverageValue("ok", "fresh", true, "1.2.3") },
  added: { ...historyBase, kind: "observed-added", domain: "listener", source: "native", entityId: ID("1"), label: "worker (port 4317)", after: { port: 4317, family: "IPv4", protocol: "tcp" } },
  removed: { ...historyBase, kind: "observed-removed", domain: "project", entityId: ID("2"), label: "sample-project", before: { state: "paused" } },
  route: { ...historyBase, kind: "state-changed", domain: "configured-route", source: "tailscale", entityId: ID("3"), label: "fixture.example (port 8443)",
    before: { port: 8443, mode: "https", funnel: false }, after: { port: 8443, mode: "https", funnel: null } },
  state: { ...historyBase, kind: "reported-state-changed", domain: "container", source: "containers", entityId: ID("4"), label: "sample-api",
    before: containerValue("running", 1), after: containerValue("exited", 1) },
  ports: { ...historyBase, kind: "port-mappings-changed", domain: "container", source: "containers", entityId: ID("4"), label: "sample-api",
    before: containerValue("running", 1), after: containerValue("running", 9) }
};
const HISTORY_UNAVAILABLE = ["disabled", "foreign-host", "newer-format", "older-format", "unsafe-file", "oversize", "unreadable", "write-failed"];
function historyEnvelope(names = Object.keys(HISTORY_SAMPLES), extra = {}) {
  const entries = names.map((name, index) => ({ ...structuredClone(HISTORY_SAMPLES[name]), sequence: index + 1 }));
  return {
    historySchemaVersion: "1", hostId: "synthetic-host", mode: "fixture", available: true, reason: null, ledgerId: "0".repeat(32),
    sequence: entries.length, retainedFrom: entries.length ? 1 : null, dropped: 0, entryCount: entries.length, truncated: false, entries, ...extra
  };
}
const unavailableHistory = (reason = "disabled") => historyEnvelope([], { available: false, reason, ledgerId: null });
const invalidHistory = error => error instanceof DataError && error.code === "invalid";

test("retained history accepts every entry kind, holes in the sequence and both envelope forms", () => {
  const data = historyEnvelope();
  assert.equal(validateHistory(data), data);
  assert.equal(data.entries.length, 12);
  // Coalescing and pruning leave holes, and the published sequence can lie
  // beyond the last entry. A page describes a larger view and may be cut.
  const page = historyEnvelope(["restart", "added", "removed"], { sequence: 40, retainedFrom: 7, entryCount: 5500, dropped: 12, truncated: true });
  [7, 9, 30].forEach((sequence, index) => { page.entries[index].sequence = sequence; });
  assert.equal(validateHistory(page), page);
  assert.equal(validateHistory(historyEnvelope(Array(1000).fill("added"))).entries.length, 1000);
  assert.equal(validateHistory(historyEnvelope([], { sequence: 12 })).retainedFrom, null);
  for (const reason of HISTORY_UNAVAILABLE) assert.equal(validateHistory(unavailableHistory(reason)).reason, reason);
  // A label is bounded in code points, marker metadata in UTF-16 code units.
  const bounds = historyEnvelope(["added", "restart", "boot"]);
  bounds.entries[0].label = "\u{1F600}".repeat(120);
  bounds.entries[1].collectorInstance = "x".repeat(120);
  bounds.entries[2].bootId = "\u{1F600}".repeat(60);
  assert.equal(validateHistory(bounds), bounds);
  // An unknown state and an unpublished port are null, not guesses.
  const unknowns = historyEnvelope(["state", "ports"]);
  unknowns.entries[0].kind = "observed-removed";
  unknowns.entries[0].before.state = null;
  unknowns.entries[0].after = null;
  Object.assign(unknowns.entries[1].after.ports[0], { publicPort: null, bindAddress: null });
  assert.equal(validateHistory(unknowns), unknowns);
});

test("retained history rejects entries outside the closed sets, shapes and bounds", () => {
  const coverage = coverageValue("ok", "fresh", true);
  const cases = [
    ["added", entry => { entry.kind = "renamed"; }], ["added", entry => { entry.domain = "process"; }],
    ["baseline", entry => { entry.source = "launchd-runtime"; }], ["gap", entry => { entry.reason = "identity-limit"; }],
    ["gap", entry => { entry.reason = "awaiting-newer"; }], ["added", entry => { entry.directory = "/synthetic/omitted"; }],
    ["added", entry => { entry.sequence = 0; }], ["added", entry => { entry.sequence = 1.5; }], ["added", entry => { entry.sequence = "1"; }],
    ["added", entry => { entry.sequence = 2 ** 53; }], ["added", entry => { entry.label = "\u{1F600}".repeat(121); }], ["added", entry => { entry.label = null; }],
    ["added", entry => { entry.entityId = "A".repeat(64); }], ["added", entry => { entry.entityId = null; }], ["added", entry => { entry.source = "ddev"; }],
    ["added", entry => { entry.before = entry.after; }], ["added", entry => { entry.after = null; }], ["removed", entry => { entry.after = entry.before; }],
    ["added", entry => { entry.reason = "not-fresh"; }], ["added", entry => { entry.count = 1; }],
    ["added", entry => { entry.collectorInstance = "synthetic-instance"; }], ["added", entry => { entry.bootId = "synthetic-boot"; }],
    ["added", entry => { entry.after = { state: "running" }; }], ["added", entry => { entry.after.address = "127.0.0.1"; }],
    ["added", entry => { delete entry.after.protocol; }], ["added", entry => { entry.after.family = "IPv5"; }],
    ["added", entry => { entry.after.port = 65536; }], ["added", entry => { entry.after.port = -1; }],
    ["removed", entry => { entry.before.state = "starting"; }], ["route", entry => { entry.after.mode = "udp"; }], ["route", entry => { entry.after.funnel = "false"; }],
    ["state", entry => { entry.kind = "state-changed"; }], ["added", entry => { entry.kind = "reported-state-changed"; entry.before = entry.after; }],
    ["route", entry => { entry.kind = "port-mappings-changed"; }], ["state", entry => { entry.after.state = "stopped"; }],
    ["ports", entry => { entry.after.ports.push(entry.after.ports[0]); }], ["ports", entry => { entry.after.portCount = 257; }],
    ["ports", entry => { entry.after.portCount = 7; }], ["ports", entry => { entry.after.portsTruncated = "yes"; }],
    ["ports", entry => { entry.after.ports[0].bindAddress = "localhost"; }], ["ports", entry => { entry.after.ports[0].protocol = "icmp"; }],
    ["ports", entry => { entry.after.ports[0].privatePort = 0; }], ["ports", entry => { entry.after.ports[0].hostPort = 1; }],
    ["coverage", entry => { entry.before = null; }], ["coverage", entry => { entry.entityId = ID("9"); }],
    ["coverage", entry => { entry.after.availability = "healthy"; }], ["coverage", entry => { entry.after.freshness = "old"; }],
    ["coverage", entry => { entry.after.scope = "s".repeat(121); }], ["coverage", entry => { entry.after.version = 5; }],
    ["coverage", entry => { entry.after = { state: "running" }; }],
    ["baseline", entry => { entry.after = coverage; }], ["baseline", entry => { entry.reason = "not-fresh"; }], ["baseline", entry => { entry.entityId = ID("9"); }],
    ["gap", entry => { entry.reason = null; }], ["gap", entry => { entry.reason = "collector-restarted"; }],
    ["gap", entry => { entry.domain = "project"; }], ["gap", entry => { entry.before = coverage; }],
    ["restart", entry => { entry.label = "Listening processes"; }], ["restart", entry => { entry.reason = "not-fresh"; }], ["restart", entry => { entry.reason = null; }],
    ["restart", entry => { entry.collectorInstance = null; }], ["restart", entry => { entry.collectorInstance = "x".repeat(121); }],
    ["restart", entry => { entry.observedAt = stamp(0); }], ["restart", entry => { entry.entityId = ID("9"); }], ["restart", entry => { entry.domain = "listener"; }],
    ["restart", entry => { entry.after = coverage; }], ["restart", entry => { entry.bootId = "synthetic-boot"; }], ["restart", entry => { entry.count = 1; }],
    ["boot", entry => { entry.bootId = null; }], ["boot", entry => { entry.bootId = ""; }], ["boot", entry => { entry.bootId = "\u{1F600}".repeat(61); }],
    ["boot", entry => { entry.previousObservedAt = stamp(0); }], ["backpressure", entry => { entry.count = 1; }],
    ["churn", entry => { entry.count = -1; }], ["churn", entry => { entry.count = 1.5; }],
    ["added", entry => { entry.recordedAt = "yesterday"; }], ["added", entry => { entry.recordedAt = null; }], ["added", entry => { entry.observedAt = 5; }]
  ];
  for (const [name, mutate] of cases) {
    const data = historyEnvelope([name]);
    mutate(data.entries[0]);
    assert.throws(() => validateHistory(data), invalidHistory, `${name}: ${mutate}`);
  }
  for (const name of Object.keys(HISTORY_SAMPLES)) {
    for (const key of Object.keys(historyBase)) {
      const data = historyEnvelope([name]);
      delete data.entries[0][key];
      assert.throws(() => validateHistory(data), invalidHistory, `${name} without ${key}`);
    }
  }
});

test("retained history rejects envelopes with unknown versions, open fields or inconsistent sequences", () => {
  for (const version of ["0", "2", "10"]) {
    assert.throws(() => validateHistory(historyEnvelope(undefined, { historySchemaVersion: version })), error => error.code === "schema");
  }
  const two = () => historyEnvelope(["restart", "added"]);
  const cases = [
    [two, data => { data.historySchemaVersion = 1; }], [two, data => { data.path = "/synthetic/omitted"; }],
    [two, data => { data.hostId = 5; }], [two, data => { data.mode = "test"; }], [two, data => { data.available = "true"; }], [two, data => { data.truncated = null; }],
    [two, data => { data.reason = "disabled"; }], [two, data => { data.ledgerId = null; }], [two, data => { data.ledgerId = "0".repeat(31); }],
    [two, data => { data.ledgerId = "A".repeat(32); }], [two, data => { data.sequence = 1.5; }], [two, data => { data.dropped = -1; }],
    [two, data => { data.entryCount = 5501; }], [two, data => { data.retainedFrom = 0; }], [two, data => { data.entries = null; }],
    // Entries ascend strictly, lie within the view and never pass the published sequence.
    [two, data => { data.entries.reverse(); }], [two, data => { data.entries[1].sequence = 1; }], [two, data => { data.sequence = 1; }],
    [two, data => { data.retainedFrom = 2; }], [two, data => { data.retainedFrom = null; }], [two, data => { data.entryCount = 1; }],
    [() => historyEnvelope([]), data => { data.retainedFrom = 1; }], [() => historyEnvelope([]), data => { data.entryCount = 1; }],
    [() => historyEnvelope(Array(1001).fill("added")), () => {}],
    // An unavailable history carries its reason and nothing else.
    [unavailableHistory, data => { data.reason = null; }], [unavailableHistory, data => { data.reason = "busy"; }],
    [unavailableHistory, data => { data.ledgerId = "0".repeat(32); }], [unavailableHistory, data => { data.sequence = 1; }],
    [unavailableHistory, data => { data.dropped = 1; }], [unavailableHistory, data => { data.truncated = true; }],
    [unavailableHistory, data => { Object.assign(data, { retainedFrom: 1, entryCount: 1 }); }],
    [unavailableHistory, data => { Object.assign(data, { sequence: 1, retainedFrom: 1, entryCount: 1, entries: two().entries.slice(0, 1) }); }]
  ];
  for (const [base, mutate] of cases) {
    const data = base();
    mutate(data);
    assert.throws(() => validateHistory(data), invalidHistory, String(mutate));
  }
  for (const key of Object.keys(historyEnvelope())) {
    for (const base of [two, unavailableHistory]) {
      const data = base();
      delete data[key];
      assert.throws(() => validateHistory(data), invalidHistory, `without ${key}`);
    }
  }
  for (const value of [null, [], "history", 1]) assert.throws(() => validateHistory(value), invalidHistory);
});

test("Go-serialized history fixture validates and belongs to the live-shaped snapshot", () => {
  const data = JSON.parse(readFileSync(new URL("./history-shaped.json", import.meta.url), "utf8"));
  const live = JSON.parse(readFileSync(new URL("./live-shaped.json", import.meta.url), "utf8"));
  assert.equal(validateHistory(data), data);
  assert.equal(data.hostId, live.host.id);
  assert.equal(data.mode, live.mode);
  assert.deepEqual([...new Set(data.entries.map(entry => entry.kind))].sort(), ["baseline-established", "coverage-changed", "marker", "observation-gap",
    "observed-added", "observed-removed", "port-mappings-changed", "reported-state-changed", "state-changed"]);
  assert.deepEqual([...new Set(data.entries.map(entry => entry.domain))].sort(), ["configured-route", "container", "listener", "project", "source-coverage"]);
  // Sequences ascend with a hole, and the published sequence lies beyond them.
  const sequences = data.entries.map(entry => entry.sequence);
  assert.equal(data.retainedFrom, sequences[0]);
  assert.equal(data.entryCount, sequences.length);
  assert.ok(sequences.some((sequence, index) => index > 0 && sequence > sequences[index - 1] + 1));
  assert.ok(data.sequence > sequences.at(-1));
  assert.match(data.entries[0].recordedAt, /\.123456789Z$/);
  assert.equal(data.entries.find(entry => entry.reason === "coverage-churn").count, 3);
  assert.equal(data.entries.find(entry => entry.kind === "observed-removed").before.state, null);
});

test("an undecided project state is said without its code, and the evidence has a sentence for it", () => {
  const undecided = { state: "unknown", stateReason: "db-omission-undetermined", reportedState: "" };
  assert.equal(projectState(undecided), "Unknown: could not be determined");
  assert.equal(projectUndecided(undecided), "There is no database container, and AID cannot tell whether the project leaves it out on purpose.");
  for (const project of [{ ...undecided, stateReason: "constructor" }, { state: "running", stateReason: null }, { ...undecided, stateReason: "starting" }]) assert.equal(projectUndecided(project), "");
});
