import test from "node:test";
import assert from "node:assert/strict";
import {
  ROUTE_PROOF_FIELDS, appBundleName, derivedRouteName, directoryName, processSummary, routeCurrent, routeIdentity, routeProofMatches
} from "../static/route-names.js";
import { projectNames, validateNames } from "../static/names-model.js";
import { validateSnapshot } from "../static/model.js";
import { overview, trace } from "../static/overview-model.js";
import { tracePlot } from "../static/trace-plot-model.js";
import { ID, snapshot, stamp, START } from "./fixtures.mjs";

const context = (extra = {}) => ({ now: START + 1000, receivedAt: stamp(0), uncertain: false, ...extra });
const APP = "/Applications/Example.app/Contents/MacOS/Example";
const CONFIGURED = "fixture.example:8443/";
const NAME_ID = "0".repeat(31) + "1";
// The proof the service serves for a route: every configured field under the snapshot's names, without the observation time.
const proofOf = ({ observedAt, ...configured }) => configured;
// An authored names envelope in the service's shape: one saved name matched to the route the proof describes.
function saved(data, name = "Blog preview", proof = proofOf(data.exposures[0])) {
  return validateNames({
    namesSchemaVersion: "2", hostId: data.host.id, mode: data.mode, available: true, reason: null, persistent: true, revision: 1,
    resolvedAgainst: { collectorInstance: data.collectorInstance, generation: data.generation },
    names: [{ nameId: NAME_ID, kind: "route", name, note: "", hidden: false, revision: 1, savedAt: stamp(0), resolution: "matched", evidence: "current", record: proof, candidateIds: [] }],
    targets: [{ kind: "route", recordId: proof.id, nameable: true, reason: null, current: true, key: "1".repeat(64), binding: "2".repeat(64), nameId: NAME_ID, record: proof }],
    targetsTruncated: false
  });
}
// The names as the page projects them onto a snapshot it received.
const project = (view, data, ctx = context()) => projectNames({ view, problem: null }, data, ctx);
// The route record the page reads: the overview's, with the saved names when they are given.
const routeOf = (data, ctx = context(), names = null) => overview(data, "", ctx, null, names?.route ?? null).allRoutes[0];
const derived = (data, ctx = context()) => derivedRouteName(data.correlations[0], data, ctx);
const reasonOf = (data, ctx = context()) => derived(data, ctx).reason;

test("an app bundle in an absolute process label names the app", () => {
  for (const [label, name] of [
    [APP, "Example"],
    ["/Applications/Two Words.app/Contents/MacOS/two-words", "Two Words"],
    ["/Applications/Outer.app/Contents/Frameworks/Outer Helper.app/Contents/MacOS/Outer Helper", "Outer Helper"],
    // A label cut inside the executable keeps the complete bundle component; one cut at the bundle itself names nothing.
    ["/Applications/Example.app/Contents/MacOS/Exam", "Example"], ["/Applications/Example.app", null], ["/Applications/Example.ap", null],
    ["/usr/local/bin/node", null], ["worker-preview", null], ["Example.app/Contents/MacOS/Example", null],
    ["/Applications/.app/Contents/MacOS/x", null], ["/Applications/ .app/x", null], ["", null], [null, null]
  ]) assert.equal(appBundleName(label), name, String(label));
});

test("a working directory names a service by its last component, except the root and home directories", () => {
  for (const [cwd, name] of [
    ["/workspace/example", "example"], ["/workspace/example/", "example"], ["/Users/alice/dev/site", "site"], ["/home/alice/app", "app"],
    ["/", null], ["//", null], ["/Users/alice", null], ["/Users/alice/", null], ["/home/alice", null], ["/Users", null], ["/home", null],
    ["/root", null], ["/var/root", null], ["/private/var/root", null],
    ["workspace/example", null], ["/workspace/..", null], ["", null], [null, null]
  ]) assert.equal(directoryName(cwd), name, String(cwd));
});

test("the default name prefers the app bundle, falls back to the directory and otherwise leaves the configured address", () => {
  const data = validateSnapshot(snapshot());
  const original = structuredClone(data);
  assert.deepEqual(derived(data), { name: "project", provenance: "working-directory", reason: null });
  assert.deepEqual(data, original, "derivation reads the snapshot and changes nothing");
  data.processes[0].displayLabel = APP;
  assert.deepEqual(derived(validateSnapshot(data)), { name: "Example", provenance: "app-bundle", reason: null });
  let naming = routeOf(data).naming;
  assert.deepEqual([naming.title, naming.source, naming.label, naming.configured], ["Example", "app-bundle", `Example (${CONFIGURED})`, CONFIGURED]);
  assert.match(naming.derived.detail, /app bundle/);
  assert.equal(routeOf(data).name, CONFIGURED, "the record keeps the configured address as its name");
  data.processes[0].displayLabel = "/usr/local/bin/node";
  for (const cwd of ["/", "/Users/alice", "/home/alice", null]) {
    data.processes[0].cwd = cwd;
    assert.equal(reasonOf(validateSnapshot(data)), "no-useful-name", String(cwd));
    naming = routeOf(data).naming;
    assert.deepEqual([naming.title, naming.source, naming.label, naming.indicator], [CONFIGURED, "configured", CONFIGURED, ""], "no service is guessed from the port");
  }
  // A hostile component is shown escaped, like every other observed string.
  data.processes[0].cwd = "/fixture/<b>‮name";
  assert.equal(routeOf(data).naming.title, "<b>\\u202Ename");
});

test("one name needs every supplied candidate on the same confirmed process, and no candidate is dropped to get there", () => {
  const data = snapshot();
  data.listeners.push({ ...data.listeners[0], id: ID("7"), port: 4318 });
  data.correlations[0].listenerIds.push(ID("7"), ID("2"));
  assert.equal(derived(validateSnapshot(data)).name, "project", "listeners of one process count once");
  assert.equal(trace(data, routeOf(data), context()).candidates.length, 3);
  // A second process with the same label and directory is still another process.
  data.processes.push({ ...data.processes[0], id: ID("6"), pid: 102 });
  data.listeners.push({ ...data.listeners[0], id: ID("8"), processId: ID("6"), port: 4319 });
  data.correlations[0].listenerIds.push(ID("8"));
  assert.equal(reasonOf(validateSnapshot(data)), "multiple-processes");
  const route = routeOf(data);
  assert.deepEqual([route.naming.title, route.naming.derived.name], [CONFIGURED, null]);
  assert.deepEqual(trace(data, route, context()).candidates.map(row => row.id), [ID("2"), ID("7"), ID("2"), ID("8")], "every candidate stays in the trace");
});

test("a missing, unconfirmed or unmatched candidate gives no name", () => {
  for (const [reason, mutate] of [
    ["candidate-missing", data => { data.correlations[0].listenerIds.push(ID("9")); }],
    ["no-candidates", data => { data.correlations[0].listenerIds = []; }],
    ["identity-unconfirmed", data => { data.processes[0].identityAuthoritative = false; }],
    ["identity-unconfirmed", data => { data.listeners[0].processId = null; }],
    ["identity-unconfirmed", data => { data.processes = []; }],
    ["not-matched", data => { data.correlations[0].outcome = "indeterminate"; }],
    ["not-matched", data => { Object.assign(data.correlations[0], { outcome: "no-compatible-listener-observed", listenerIds: [] }); }],
    ["no-correlation", data => { data.correlations = []; }]
  ]) {
    const data = snapshot(); mutate(data);
    assert.equal(reasonOf(data), reason, String(mutate));
    assert.equal(routeOf(data).naming.title, CONFIGURED, String(mutate));
  }
});

test("stale, partial, uncertain or mismatched evidence gives no name", () => {
  const data = snapshot();
  for (const ctx of [context({ uncertain: true }), context({ now: START + data.sources[0].ttlMillis + 1 })]) {
    assert.equal(reasonOf(data, ctx), "not-current");
    assert.equal(routeOf(data, ctx).naming.title, CONFIGURED);
  }
  for (const mutate of [
    data => { Object.assign(data.sources[0], { availability: "partial", complete: false }); },
    data => { data.sources[0].freshness = "stale"; },
    data => { data.sources[1].availability = "unavailable"; },
    data => { data.correlations[0].evidence[0].generation++; }
  ]) {
    const changed = snapshot(); mutate(changed);
    assert.equal(reasonOf(changed), "not-current", String(mutate));
    assert.deepEqual([routeOf(changed).naming.title, routeOf(changed).naming.source], [CONFIGURED, "configured"], String(mutate));
  }
});

test("the compact process column shortens the label and the directory and keeps the PID; the plot keeps both in full", () => {
  const candidateOf = data => trace(data, routeOf(data), context()).candidates[0];
  const data = snapshot();
  assert.deepEqual(processSummary(candidateOf(data), true), { value: "worker-preview · PID 101", meta: "Directory project" });
  assert.equal(processSummary(candidateOf(data), false).meta, "Last observed · Directory project", "retained evidence says so");
  Object.assign(data.processes[0], { displayLabel: APP, cwd: "/Users/alice/dev/site" });
  assert.deepEqual(processSummary(candidateOf(data), true), { value: "Example · PID 101", meta: "Directory site" });
  const [lane] = tracePlot(data, routeOf(data), context()).lanes;
  assert.ok(lane.process.value.includes(APP) && lane.process.meta.includes("/Users/alice/dev/site"), "the plot shows the full label and path");
  for (const [change, value, meta] of [
    [{ displayLabel: "/usr/local/bin/node", cwd: "/" }, "node · PID 101", "Directory /"],
    [{ displayLabel: "/usr/local/bin/no", displayLabelTruncated: true }, "no… · PID 101", "Directory site"],
    [{ displayLabel: "bin/relative worker" }, "bin/relative worker · PID 101", "Directory site"],
    [{ displayLabel: null, displayLabelReason: "label-unavailable", cwd: null, cwdReason: "cwd-unavailable" }, "Unknown (label-unavailable) · PID 101", "Directory Unknown (cwd-unavailable)"],
    [{ displayLabel: "/opt/tool‮/run‮me", cwd: "/srv/site‮" }, "run\\u202Eme · PID 101", "Directory site\\u202E"]
  ]) {
    Object.assign(data.processes[0], { displayLabelTruncated: false, displayLabelReason: null, cwd: "/Users/alice/dev/site", cwdReason: null, ...change });
    assert.deepEqual(processSummary(candidateOf(data), true), { value, meta }, JSON.stringify(change));
  }
  data.processes[0].identityAuthoritative = false;
  assert.deepEqual(processSummary(candidateOf(data), true), { value: "Identity unconfirmed", meta: "No process attribution" });
});

test("a saved name wins over the derived one, says who gave it and keeps the configured address", () => {
  const data = snapshot(), id = data.exposures[0].id;
  const original = structuredClone(data);
  const names = project(saved(data), data);
  assert.equal(names.route.get(id), "Blog preview");
  const route = routeOf(data, context(), names), naming = route.naming;
  assert.deepEqual([naming.title, naming.source, naming.dated, naming.configured, naming.label], ["Blog preview", "saved", false, CONFIGURED, `Blog preview (${CONFIGURED})`]);
  assert.match(naming.indicator, /^Named by you/);
  assert.match(naming.provenance, /not an observation/);
  assert.deepEqual([naming.derived.name, naming.derived.provenance], ["project", "working-directory"], "the default is still stated beside the name");
  assert.deepEqual([route.name, route.address, route.raw], [CONFIGURED, "http://127.0.0.1:4317", data.exposures[0]], "host, port, mount and target stay as configured");
  assert.equal(routeOf(data).naming.title, "project", "without saved names the default heads the route");
  assert.deepEqual(data, original, "a name never changes the snapshot");
  // The identity the list states for the route is its reported configuration.
  assert.deepEqual(routeIdentity(proofOf(data.exposures[0])), { title: CONFIGURED, detail: "Target http://127.0.0.1:4317 · Configured tailnet exposure · node scope · HTTPS" });
});

test("a name is shown only on the exact configured route and never by a port, a host or an ID alone", () => {
  const data = snapshot(), [exposure] = data.exposures;
  const view = saved(data);
  assert.equal(routeProofMatches(proofOf(exposure), exposure), true);
  assert.deepEqual(ROUTE_PROOF_FIELDS, Object.keys(proofOf(exposure)), "the proof is every field of the route but its observation time");
  // Each configured field alone decides: a page record that differs in one of them is another route.
  const differing = value => typeof value === "string" ? `${value}x` : typeof value === "number" ? value + 1 : typeof value === "boolean" ? !value : "unsupported-handler";
  for (const field of ROUTE_PROOF_FIELDS) {
    const page = structuredClone(data);
    page.exposures[0][field] = differing(exposure[field]);
    assert.equal(routeProofMatches(proofOf(exposure), page.exposures[0]), false, field);
    const names = project(view, page);
    assert.equal(names.route.get(page.exposures[0].id), null, field);
    assert.equal(names.route.get(exposure.id), null, field);
    // The service's description is no target on this page either: no binding to edit with.
    if (field !== "id") assert.deepEqual([names.target("route", exposure.id).verified, names.target("route", exposure.id).binding], [false, null], field);
  }
  // The row of a reconfigured route is headed without the name.
  const retargeted = structuredClone(data);
  retargeted.exposures[0].target = "http://127.0.0.1:9999";
  assert.equal(routeOf(retargeted, context(), project(view, retargeted)).naming.source, "working-directory", "the row falls back to the default");
  // An unknown Funnel flag is a value of its own, not a false one.
  const unknownFunnel = structuredClone(data);
  unknownFunnel.exposures[0].funnel = null;
  assert.equal(project(view, unknownFunnel).route.get(exposure.id), null);
  // A second route that shares the port and the target is not the named one.
  const twin = structuredClone(data);
  twin.exposures.push({ ...exposure, id: "9".repeat(64), mount: "/admin" });
  const names = project(view, twin);
  assert.deepEqual([names.route.get(exposure.id), names.route.get("9".repeat(64))], ["Blog preview", null]);
  assert.equal(names.target("route", "9".repeat(64)), null, "a record the service did not describe is no target");
  // A proof the service gave for another configuration never moves the name to this page's route.
  assert.equal(project(saved(data, "Blog preview", { ...proofOf(exposure), target: "http://127.0.0.1:9999" }), data).route.get(exposure.id), null);
});

test("a name on dated route evidence says so, offers no edit there, and outlives the listener while a default does not", () => {
  const data = snapshot(), id = data.exposures[0].id;
  const view = saved(data);
  const original = structuredClone(data);
  assert.equal(routeCurrent(data.exposures[0], data, context()), true);
  assert.equal(project(view, data).target("route", id).current, true);
  for (const ctx of [context({ uncertain: true }), context({ now: START + data.sources[1].ttlMillis + 1 })]) {
    assert.equal(routeCurrent(data.exposures[0], data, ctx), false);
    const names = project(view, data, ctx);
    const naming = routeOf(data, ctx, names).naming;
    assert.deepEqual([naming.title, naming.source, naming.dated, naming.derived.name], ["Blog preview", "saved", true, null]);
    assert.match(naming.indicator, /last observed/);
    assert.match(naming.provenance, /last observed/);
    // The service's answer was current when it was given; this page's own evidence is not, so the record is no target.
    assert.equal(names.target("route", id).current, false);
  }
  // A carried record of an earlier observation is dated too, whatever its source says now.
  const carried = structuredClone(data);
  carried.exposures[0].observedAt = stamp(-30000);
  const dated = project(view, carried);
  assert.deepEqual([dated.route.get(id), dated.target("route", id).current, routeOf(carried, context(), dated).naming.dated], ["Blog preview", false, true]);
  data.sources[1].availability = "unavailable";
  assert.equal(routeOf(data, context(), project(view, data)).naming.dated, true);
  // The process and its listener go under fresh complete sources: the default goes with them, the saved name stays.
  const later = structuredClone(original);
  later.processes = [];
  later.listeners = [];
  Object.assign(later.correlations[0], { listenerIds: [], outcome: "no-compatible-listener-observed" });
  let naming = routeOf(later, context(), project(view, later)).naming;
  assert.deepEqual([naming.title, naming.source, naming.dated, naming.derived.name], ["Blog preview", "saved", false, null]);
  naming = routeOf(later).naming;
  assert.deepEqual([naming.title, naming.source], [CONFIGURED, "configured"], "no default is remembered from the earlier snapshot");
});

test("search finds a route by its saved name and its derived name as well as by its configured address", () => {
  const data = snapshot(), id = data.exposures[0].id;
  Object.assign(data.processes[0], { displayLabel: "/Applications/Harbor.app/Contents/MacOS/harbor-bin", cwd: "/Users/alice" });
  const names = project(saved(data), data);
  const original = structuredClone(data);
  const found = (query, store = names.route) => overview(data, query, context(), null, store).routes.map(row => row.id);
  for (const query of ["blog preview", " BLOG ", "harbor", "fixture.example", "8443", "127.0.0.1:4317"]) assert.deepEqual(found(query), [id], query);
  assert.deepEqual(found("nothing matches here"), []);
  assert.deepEqual(found("blog preview", null), [], "the name is no observation: without saved names it is not found");
  // The name is presentation only: the record's observed fields and the trace are those of the unnamed route.
  const plain = routeOf(data), route = routeOf(data, context(), names);
  assert.deepEqual([route.name, route.address, route.meta, route.directory, route.raw, route.correlation], [plain.name, plain.address, plain.meta, plain.directory, plain.raw, plain.correlation]);
  assert.deepEqual(trace(data, route, context()), trace(data, plain, context()));
  assert.deepEqual(data, original);
  // A name the page could not confirm on its own record is not searchable either.
  const reconfigured = structuredClone(data);
  reconfigured.exposures[0].target = "http://127.0.0.1:9999";
  const withheld = project(saved(data), reconfigured);
  assert.deepEqual(overview(reconfigured, "blog preview", context(), null, withheld.route).routes, []);
  assert.deepEqual(overview(reconfigured, "harbor", context(), null, withheld.route).routes.map(row => row.id), [id]);
});

test("projecting saved names reaches no browser storage and sends no request", () => {
  const data = snapshot(), view = saved(data);
  const original = structuredClone(data);
  const descriptors = new Map(["localStorage", "sessionStorage", "fetch"].map(key => [key, Object.getOwnPropertyDescriptor(globalThis, key)]));
  for (const key of descriptors.keys()) Object.defineProperty(globalThis, key, { configurable: true, get() { throw new Error("storage or request access"); } });
  try {
    const names = project(view, data);
    assert.equal(routeOf(data, context(), names).naming.title, "Blog preview");
  } finally {
    for (const [key, descriptor] of descriptors) {
      if (descriptor) Object.defineProperty(globalThis, key, descriptor);
      else delete globalThis[key];
    }
  }
  assert.deepEqual(data, original);
});
