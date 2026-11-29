import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { candidateTexts, projectsFor, tracePlot } from "../static/trace-plot-model.js";
import { trace } from "../static/overview-model.js";
import { absolute, records, timestamp, validateSnapshot } from "../static/model.js";
import { ID, START, snapshot, stamp, unconfirmedSnapshot, unsupportedSnapshot } from "./fixtures.mjs";

const NOW = START + 2000;
const context = (now = NOW, uncertain = false) => ({ now, uncertain, receivedAt: new Date(START).toISOString() });
const routeFor = (data, id = data.exposures[0].id) => records(data, "forwards").find(row => row.id === id);
const plotFor = (data, ctx = context(), id) => tracePlot(validateSnapshot(data), routeFor(data, id), ctx);
const sourceOf = (data, id) => data.sources.find(source => source.id === id);
const texts = value => typeof value === "string" ? [value] : value !== null && typeof value === "object" ? Object.values(value).flatMap(texts) : [];

// Every fixture record is observed at stamp(0); the plots below read it two seconds later.
const seen = timestamp(stamp(0), NOW);
const SERVE = `From the Serve configuration · ${seen}`;
const UNREFRESHED = `Unknown: not refreshed since ${absolute(stamp(0))}`;
const LIMITS = "Every supplied listener candidate is retained. Address compatibility does not prove reachability or project ownership.";
const EXPOSURE_TEXT = ": configured Funnel exposure. Reachability is not tested.";
const GAP_HOP = "No listener candidate supplied";
const COMPATIBLE = "Compatible by method synthetic-fixture";
const LAST_KNOWN = "Last known observation: compatible by method synthetic-fixture";
const RETAINED = "Retained candidate · method synthetic-fixture · no current match";
const ATTRIBUTED = "Attributed by the native source";
const PROJECT_HOP = "Process directory within the canonical project directory, as the collector resolved it · ownership not proven";
const NOT_ESTABLISHED = "Indeterminate: source evidence cannot establish a current match";
const FIXTURE_EXPLANATION = "Synthetic fixture evidence; no backend health was tested.";
const SAME_PORT = "A listener on the same port has a different address or family.";
const DEGRADED = "Matching requires fresh complete native and Serve observations; related rows are last observed evidence.";
const FIXTURE_ROUTE = { value: "fixture.example", meta: "https · Port 8443 · Mount / · Tailnet", exposure: "tailnet", exposureText: null };
const FIXTURE_TARGET = { value: "http://127.0.0.1:4317", meta: "Target type http-proxy · Supported for this slice" };
const FIXTURE_EVIDENCE = [`Native listeners: observed ${seen} · Fresh`, `Tailscale: observed ${seen} · Fresh`];
const CONFIRMED = { value: "worker-preview · PID 101", meta: "CWD /fixture/project" };
const UNCONFIRMED = { value: "Identity unconfirmed", meta: "No process attribution" };
const PROJECT = { hop: PROJECT_HOP, value: "sample-project", meta: "Root /fixture/project · Paused" };
const lane = (extra = {}) => ({
  role: "Observed listener", listenerHop: COMPATIBLE, listener: { value: "127.0.0.1:4317 TCP", meta: `IPv4 · Observed ${seen}` },
  processHop: ATTRIBUTED, process: CONFIRMED, projects: [], ...extra
});

// Synthetic records are copies of the fixture's own, so every snapshot stays valid.
function addListener(data, id, extra = {}) {
  data.listeners.push({ ...data.listeners[0], id, ...extra });
  data.correlations[0].listenerIds.push(id);
}
function addProcess(data, id, extra = {}) { data.processes.push({ ...data.processes[0], id, ...extra }); }
function addProject(data, id, extra = {}) { data.projects.push({ ...data.projects[0], id, ...extra }); }
// A directory association as the collector publishes it; listed adds the
// project to the route correlation's projectIds.
function associate(data, id, processId, projectId, listed = true) {
  data.correlations.push({
    id, exposureId: null, listenerIds: [], processIds: [processId], projectIds: [projectId], outcome: "matched",
    method: "canonical-cwd-ancestry", explanation: "Process directory is within the canonical project directory.", coverage: "synthetic-current-user",
    evidence: ["native", "ddev"].map(sourceId => ({ sourceId, generation: 1, observedAt: stamp(0), freshness: "fresh" }))
  });
  if (listed) data.correlations[0].projectIds.push(projectId);
}
// The fixture route with its confirmed process associated to the fixture project.
function associated() {
  const data = snapshot();
  data.projects[0].locality = "verified-local";
  associate(data, ID("a"), ID("1"), ID("3"));
  return data;
}
const live = () => validateSnapshot(JSON.parse(readFileSync(new URL("./live-shaped.json", import.meta.url), "utf8")));
const liveContext = data => ({ now: Date.parse(data.generatedAt) + 2000, uncertain: false, receivedAt: data.generatedAt });
const liveEvidence = (data, ctx) => [
  `Native listeners: observed ${timestamp(sourceOf(data, "native").observationTime, ctx.now)} · Fresh`,
  `Tailscale: observed ${timestamp(sourceOf(data, "tailscale").observationTime, ctx.now)} · Fresh · Partial`
];

test("the fixture helper's one route plots one current lane that ends at the confirmed process", () => {
  const data = validateSnapshot(snapshot());
  const original = structuredClone(data);
  const route = routeFor(data);
  const expected = {
    route: FIXTURE_ROUTE, targetHop: `${SERVE} · Fresh`, target: FIXTURE_TARGET, lanes: [lane()], gap: null,
    outcome: { label: "Compatible listener observed", evidenceState: "Fresh and complete", explanation: FIXTURE_EXPLANATION },
    evidence: FIXTURE_EVIDENCE, limits: LIMITS, connected: true, tone: "ok"
  };
  assert.deepEqual(tracePlot(data, route, context()), expected);
  assert.deepEqual(tracePlot(data, route, context(), trace(data, route, context())), expected, "the row's own trace result gives the same plot");
  assert.deepEqual(data, original, "the plot never mutates the snapshot");
});

test("the unsupported routes of the live shape end in a gap and are not correlated", () => {
  const data = live(), ctx = liveContext(data), original = structuredClone(data);
  for (const [port, route, target] of [
    [9000, { value: "Unknown (unsupported-tcp-handler)", meta: "tcp · Port 9000 · Mount Unknown (unsupported-tcp-handler) · Exposure unknown", exposure: "unknown", exposureText: null },
      { value: "Unknown (unsupported-tcp-handler)", meta: "Target type tcp · Unsupported (unsupported-tcp-handler)" }],
    [9443, { value: "empty.ts.net", meta: "Unknown (web-handler-unobserved) · Port 9443 · Mount Unknown (web-handler-unobserved) · Tailnet", exposure: "tailnet", exposureText: null },
      { value: "Unknown (web-handler-unobserved)", meta: "Target type Unknown (web-handler-unobserved) · Unsupported (web-handler-unobserved)" }]
  ]) {
    const exposure = data.exposures.find(item => item.port === port);
    const plot = tracePlot(data, routeFor(data, exposure.id), ctx);
    assert.deepEqual(plot, {
      route, targetHop: `From the Serve configuration · ${timestamp(exposure.observedAt, ctx.now)} · Fresh · not correlated`, target, lanes: [],
      gap: { hop: GAP_HOP, label: "Unsupported", detail: "Configured handler is unsupported in this slice.", explanation: null },
      outcome: { label: "Unsupported", evidenceState: "Not correlated: unsupported target", explanation: null },
      evidence: liveEvidence(data, ctx), limits: LIMITS, connected: false, tone: "unknown"
    }, String(port));
    assert.ok(plot.evidence.every(item => !item.startsWith("DDEV")), "no ddev evidence is invented");
  }
  assert.deepEqual(data, original);
});

test("the indeterminate routes of the live shape keep their candidates as retained, last observed lanes", () => {
  const data = live(), ctx = liveContext(data), original = structuredClone(data);
  for (const [port, route, target, address, family] of [
    [80, { value: "fixture.ts.net", meta: "http · Port 80 · Mount / · Tailnet", exposure: "tailnet", exposureText: null }, "http://127.0.0.1:8080", "0.0.0.0:8080 TCP", "IPv4"],
    [443, { value: "service.ts.net", meta: "https · Port 443 · Mount / · Exposure unknown", exposure: "unknown", exposureText: null }, "http://[::1]:8081", "[::1]:8081 TCP", "IPv6"]
  ]) {
    const exposure = data.exposures.find(item => item.port === port);
    const listener = data.listeners.find(item => item.family === family);
    assert.deepEqual(tracePlot(data, routeFor(data, exposure.id), ctx), {
      route, targetHop: `From the Serve configuration · ${timestamp(exposure.observedAt, ctx.now)} · Fresh`,
      target: { value: target, meta: "Target type http-proxy · Supported for this slice" },
      lanes: [{
        role: "Observed listener", listenerHop: "Retained candidate · method literal-address-family-port · no current match",
        listener: { value: address, meta: `${family} · Last observed ${timestamp(listener.observedAt, ctx.now)}` },
        processHop: "No process attribution (identity-unconfirmed)", process: UNCONFIRMED, projects: []
      }],
      gap: null, outcome: { label: "Indeterminate", evidenceState: NOT_ESTABLISHED, explanation: DEGRADED },
      evidence: liveEvidence(data, ctx), limits: LIMITS, connected: false, tone: "unknown"
    }, String(port));
  }
  assert.deepEqual(data, original);
});

test("an indeterminate correlation with two candidates under fresh complete sources keeps the row's label and observed times", () => {
  const data = snapshot();
  data.correlations[0].outcome = "indeterminate";
  addListener(data, ID("a"), { port: 4318 });
  const plot = plotFor(data);
  assert.deepEqual(plot.lanes, [
    lane({ role: "Observed listener, candidate 1 of 2", listenerHop: RETAINED }),
    lane({ role: "Observed listener, candidate 2 of 2", listenerHop: RETAINED, listener: { value: "127.0.0.1:4318 TCP", meta: `IPv4 · Observed ${seen}` } })
  ]);
  assert.deepEqual(plot.outcome, { label: "Multiple compatible listeners observed", evidenceState: NOT_ESTABLISHED, explanation: FIXTURE_EXPLANATION });
  assert.equal(plot.outcome.label, trace(data, routeFor(data), context()).label, "the label is the row's");
  assert.equal(plot.gap, null);
  assert.equal(plot.connected, false);
  assert.equal(plot.tone, "unknown");
});

test("a loopback target with a wildcard candidate names the method only", () => {
  const data = snapshot();
  data.listeners[0].address = "0.0.0.0";
  data.correlations[0].method = "literal-address-family-port";
  const plot = plotFor(data);
  assert.equal(plot.target.value, "http://127.0.0.1:4317");
  assert.deepEqual(plot.lanes, [lane({ listenerHop: "Compatible by method literal-address-family-port", listener: { value: "0.0.0.0:4317 TCP", meta: `IPv4 · Observed ${seen}` } })]);
});

test("a method other than the literal one is repeated as supplied", () => {
  const data = snapshot();
  data.correlations[0].method = "future-method-v2";
  assert.equal(plotFor(data).lanes[0].listenerHop, "Compatible by method future-method-v2");
  sourceOf(data, "native").complete = false;
  assert.equal(plotFor(data).lanes[0].listenerHop, "Last known observation: compatible by method future-method-v2");
  data.correlations[0].outcome = "indeterminate";
  assert.equal(plotFor(data).lanes[0].listenerHop, "Retained candidate · method future-method-v2 · no current match");
});

test("a matched current route shows the project of its confirmed process, and none without an association", () => {
  const data = associated(), original = structuredClone(data);
  const plot = plotFor(data);
  assert.deepEqual(plot.lanes, [lane({ projects: [PROJECT] })]);
  assert.equal(plot.connected, true);
  assert.deepEqual(data, original);
  const bare = snapshot();
  bare.projects[0].locality = "verified-local";
  bare.correlations[0].projectIds = [ID("3")];
  assert.deepEqual(plotFor(bare).lanes, [lane()], "the lane ends at the process");
});

test("two associations for one process give two project nodes in the collector's order", () => {
  const data = associated();
  addProject(data, ID("b"), { name: "second-project", root: "/fixture", state: "running", reportedState: "running" });
  associate(data, ID("c"), ID("1"), ID("b"));
  data.correlations[0].projectIds.reverse();
  assert.deepEqual(plotFor(data).lanes[0].projects, [PROJECT, { hop: PROJECT_HOP, value: "second-project", meta: "Root /fixture · Running" }]);
});

test("two candidates of one process repeat the project node per lane", () => {
  const data = associated();
  addListener(data, ID("b"), { family: "IPv6", address: "::1" });
  assert.deepEqual(plotFor(data).lanes, [
    lane({ role: "Observed listener, candidate 1 of 2", projects: [PROJECT] }),
    lane({ role: "Observed listener, candidate 2 of 2", listener: { value: "[::1]:4317 TCP", meta: `IPv6 · Observed ${seen}` }, projects: [PROJECT] })
  ]);
});

test("an association outside the route's projectIds or naming an absent project gives no node", () => {
  const unlisted = snapshot();
  associate(unlisted, ID("a"), ID("1"), ID("3"), false);
  assert.deepEqual(plotFor(unlisted).lanes, [lane()]);
  const absent = snapshot();
  associate(absent, ID("a"), ID("1"), ID("9"));
  assert.deepEqual(absent.correlations[0].projectIds, [ID("9")]);
  assert.deepEqual(plotFor(absent).lanes, [lane()]);
});

test("an association naming an unconfirmed or absent process gives no node", () => {
  const data = associated();
  addProcess(data, ID("b"), { pid: 102, identityAuthoritative: false });
  addListener(data, ID("c"), { processId: ID("b"), port: 4318 });
  associate(data, ID("d"), ID("b"), ID("3"), false);
  addListener(data, ID("f"), { processId: ID("9"), port: 4319 });
  associate(data, ID("0"), ID("9"), ID("3"), false);
  assert.deepEqual(plotFor(data).lanes, [
    lane({ role: "Observed listener, candidate 1 of 3", projects: [PROJECT] }),
    lane({ role: "Observed listener, candidate 2 of 3", listener: { value: "127.0.0.1:4318 TCP", meta: `IPv4 · Observed ${seen}` }, processHop: "Process identity unconfirmed", process: UNCONFIRMED }),
    lane({ role: "Observed listener, candidate 3 of 3", listener: { value: "127.0.0.1:4319 TCP", meta: `IPv4 · Observed ${seen}` }, processHop: "Process identity unconfirmed", process: UNCONFIRMED })
  ]);
});

test("a project association that is not current keeps its node and says last known observation", () => {
  const suffixed = `${PROJECT_HOP} · last known observation`;
  const lastKnown = { hop: suffixed, value: "sample-project", meta: "Root /fixture/project · Last known: Paused" };
  const unprefixed = { hop: suffixed, value: "sample-project", meta: "Root /fixture/project · Paused" };

  const ddevStale = associated();
  sourceOf(ddevStale, "ddev").ttlMillis = 1000;
  const first = plotFor(ddevStale);
  assert.deepEqual(first.lanes, [lane({ projects: [lastKnown] })], "DDEV stale on the browser clock");
  assert.equal(first.connected, true, "the route correlation stays current");

  const tailscaleStale = associated();
  sourceOf(tailscaleStale, "tailscale").ttlMillis = 1000;
  const second = plotFor(tailscaleStale);
  assert.deepEqual(second.lanes, [lane({ listenerHop: LAST_KNOWN, listener: { value: "127.0.0.1:4317 TCP", meta: `IPv4 · Last observed ${seen}` }, projects: [unprefixed] })], "Tailscale stale, DDEV fresh");
  assert.equal(second.outcome.label, "Last known observation: Compatible listener observed");
  assert.equal(second.targetHop, `${SERVE} · Stale`);
  assert.equal(second.tone, "attention");
  // The entry is compared with the source's recorded freshness, not the effective one.
  assert.deepEqual(second.evidence, [`Native listeners: observed ${seen} · Fresh`, `Tailscale: observed ${seen} · Stale`]);

  const third = plotFor(associated(), context(NOW, true));
  assert.deepEqual(third.lanes, [lane({ listenerHop: LAST_KNOWN, listener: { value: "127.0.0.1:4317 TCP", meta: `IPv4 · Last observed ${seen}` }, projects: [lastKnown] })], "uncertain clock");

  // The association's own evidence and sources decide with the route's currency.
  for (const [name, change] of [
    ["a generation that is not the source's", data => { data.correlations[1].evidence[0].generation = 2; }],
    ["an observation time that is not the source's", data => { data.correlations[1].evidence[1].observedAt = stamp(-1000); }],
    ["a recorded stale entry", data => { data.correlations[1].evidence[1].freshness = "stale"; }],
    ["no ddev entry", data => { data.correlations[1].evidence.pop(); }],
    ["a partial ddev source", data => { Object.assign(sourceOf(data, "ddev"), { availability: "partial", complete: false }); }],
    ["an incomplete ddev source", data => { sourceOf(data, "ddev").complete = false; }]
  ]) {
    const data = associated();
    change(data);
    assert.deepEqual(plotFor(data).lanes, [lane({ projects: [unprefixed] })], name);
  }
});

test("four candidates keep their numbers and state how each process is attributed", () => {
  const data = snapshot();
  data.processes[0].identityAuthoritative = false;
  addListener(data, ID("a"), { processId: ID("9"), port: 4318 });
  addListener(data, ID("b"), { processId: null, processReason: "identity-unconfirmed", port: 4319 });
  addListener(data, ID("c"), { processId: null, processReason: null, port: 4320 });
  // An empty reason says nothing and is omitted like null.
  addListener(data, ID("d"), { processId: null, processReason: "", port: 4321 });
  const hops = ["Process identity unconfirmed", "Process identity unconfirmed", "No process attribution (identity-unconfirmed)", "No process attribution", "No process attribution"];
  assert.deepEqual(plotFor(data).lanes, hops.map((processHop, index) => lane({
    role: `Observed listener, candidate ${index + 1} of 5`, listener: { value: `127.0.0.1:${4317 + index} TCP`, meta: `IPv4 · Observed ${seen}` },
    processHop, process: UNCONFIRMED
  })));
});

test("a listener id without a record keeps its lane and its number", () => {
  const data = snapshot();
  data.correlations[0].listenerIds.push(ID("a"));
  addListener(data, ID("b"), { port: 4318 });
  const plot = plotFor(data);
  assert.deepEqual(plot.lanes, [
    lane({ role: "Observed listener, candidate 1 of 3" }),
    { role: "Observed listener, candidate 2 of 3", listenerHop: COMPATIBLE, listener: { value: "Listener record not in this snapshot", meta: "" }, processHop: null, process: null, projects: [] },
    lane({ role: "Observed listener, candidate 3 of 3", listener: { value: "127.0.0.1:4318 TCP", meta: `IPv4 · Observed ${seen}` } })
  ]);
  assert.equal(plot.gap, null);
  // The row numbers the resolved records only: its "Candidate 2" is the plot's candidate 3 of 3.
  assert.deepEqual(trace(data, routeFor(data), context()).candidates.map(row => row.id), [ID("2"), ID("b")]);

  const only = snapshot();
  only.correlations[0].listenerIds = [ID("a")];
  const single = plotFor(only);
  assert.deepEqual(single.lanes, [{ role: "Observed listener", listenerHop: COMPATIBLE, listener: { value: "Listener record not in this snapshot", meta: "" }, processHop: null, process: null, projects: [] }]);
  assert.equal(single.gap, null, "the plot keeps the lane where the row shows its gap stage");
  assert.equal(trace(only, routeFor(only), context()).candidates.length, 0);
  assert.equal(single.outcome.explanation, FIXTURE_EXPLANATION);
});

test("matched without listener ids ends in the gap lane with the row's label", () => {
  const data = snapshot();
  data.correlations[0].listenerIds = [];
  assert.deepEqual(plotFor(data), {
    route: FIXTURE_ROUTE, targetHop: `${SERVE} · Fresh`, target: FIXTURE_TARGET, lanes: [],
    gap: { hop: GAP_HOP, label: "Compatible listener observed", detail: FIXTURE_EXPLANATION, explanation: null },
    outcome: { label: "Compatible listener observed", evidenceState: "Fresh and complete", explanation: null },
    evidence: FIXTURE_EVIDENCE, limits: LIMITS, connected: true, tone: "ok"
  });
  const row = trace(data, routeFor(data), context());
  assert.equal(row.label, "Compatible listener observed");
  assert.equal(row.gapDetail, FIXTURE_EXPLANATION);
});

test("no compatible listener keeps the collector's explanation as the gap node's second line", () => {
  const data = snapshot();
  Object.assign(data.correlations[0], { outcome: "no-compatible-listener-observed", listenerIds: [], explanation: SAME_PORT });
  const plot = plotFor(data);
  assert.deepEqual(plot.lanes, []);
  assert.deepEqual(plot.gap, { hop: GAP_HOP, label: "No compatible listener observed", detail: "Within current-user observations. No process attributed.", explanation: SAME_PORT });
  assert.deepEqual(plot.outcome, { label: "No compatible listener observed", evidenceState: "Fresh and complete", explanation: null }, "the outcome line does not repeat it");
  assert.equal(plot.connected, false);
  assert.equal(plot.tone, "attention");

  Object.assign(sourceOf(data, "native"), { availability: "partial", complete: false });
  const stale = plotFor(data);
  assert.deepEqual(stale.gap, { hop: GAP_HOP, label: "Last known observation: No compatible listener observed", detail: "Current correlation indeterminate", explanation: SAME_PORT });
  assert.deepEqual(stale.outcome, { label: "Last known observation: No compatible listener observed", evidenceState: NOT_ESTABLISHED, explanation: null });
});

test("an empty explanation gives no recorded explanation line anywhere", () => {
  const lanes = snapshot();
  lanes.correlations[0].explanation = "";
  const withLanes = plotFor(lanes);
  assert.equal(withLanes.gap, null);
  assert.equal(withLanes.outcome.explanation, null);

  const missing = snapshot();
  Object.assign(missing.correlations[0], { outcome: "no-compatible-listener-observed", listenerIds: [], explanation: "" });
  const current = plotFor(missing);
  assert.deepEqual(current.gap, { hop: GAP_HOP, label: "No compatible listener observed", detail: "Within current-user observations. No process attributed.", explanation: null });
  assert.equal(current.outcome.explanation, null);
  const uncertain = plotFor(missing, context(NOW, true));
  assert.deepEqual(uncertain.gap, { hop: GAP_HOP, label: "Last known observation: No compatible listener observed", detail: "Current correlation indeterminate", explanation: null });
  assert.equal(uncertain.outcome.explanation, null);

  const matched = snapshot();
  Object.assign(matched.correlations[0], { listenerIds: [], explanation: "" });
  const empty = plotFor(matched);
  assert.deepEqual(empty.gap, { hop: GAP_HOP, label: "Compatible listener observed", detail: "", explanation: null });
  assert.equal(empty.outcome.explanation, null);
});

test("a matched route that is not complete or has an uncertain clock is a last known observation", () => {
  const partial = snapshot();
  Object.assign(sourceOf(partial, "native"), { availability: "partial", complete: false });
  const lastObserved = lane({ listenerHop: LAST_KNOWN, listener: { value: "127.0.0.1:4317 TCP", meta: `IPv4 · Last observed ${seen}` } });
  assert.deepEqual(plotFor(partial), {
    route: FIXTURE_ROUTE, targetHop: `${SERVE} · Fresh`, target: FIXTURE_TARGET, lanes: [lastObserved], gap: null,
    outcome: { label: "Last known observation: Compatible listener observed", evidenceState: NOT_ESTABLISHED, explanation: FIXTURE_EXPLANATION },
    evidence: [`Native listeners: observed ${seen} · Fresh · Partial`, `Tailscale: observed ${seen} · Fresh`], limits: LIMITS, connected: false, tone: "unknown"
  });
  assert.deepEqual(plotFor(snapshot(), context(NOW, true)), {
    route: FIXTURE_ROUTE, targetHop: `${SERVE} · ${UNREFRESHED}`, target: FIXTURE_TARGET, lanes: [lastObserved], gap: null,
    outcome: { label: "Last known observation: Compatible listener observed", evidenceState: NOT_ESTABLISHED, explanation: FIXTURE_EXPLANATION },
    evidence: [`Native listeners: observed ${seen} · ${UNREFRESHED}`, `Tailscale: observed ${seen} · ${UNREFRESHED}`], limits: LIMITS, connected: false, tone: "unknown"
  });
});

test("indeterminate and unsupported without candidates under an uncertain clock read last received", () => {
  for (const [outcome, label, evidenceState, suffix] of [
    ["indeterminate", "Last received: Indeterminate", NOT_ESTABLISHED, ""],
    ["unsupported", "Last received: Unsupported", "Last received: not correlated, unsupported target", " · not correlated"]
  ]) {
    const data = snapshot();
    Object.assign(data.correlations[0], { outcome, listenerIds: [] });
    const plot = plotFor(data, context(NOW, true));
    assert.deepEqual(plot.lanes, [], outcome);
    assert.deepEqual(plot.gap, { hop: GAP_HOP, label, detail: "Current correlation indeterminate", explanation: FIXTURE_EXPLANATION }, outcome);
    assert.deepEqual(plot.outcome, { label, evidenceState, explanation: null }, outcome);
    assert.equal(plot.targetHop, `${SERVE} · ${UNREFRESHED}${suffix}`, outcome);
    assert.equal(plot.connected, false);
    assert.equal(plot.tone, "unknown");
  }
});

test("indeterminate with candidates under an uncertain clock keeps the retained hop", () => {
  const data = snapshot();
  data.correlations[0].outcome = "indeterminate";
  const plot = plotFor(data, context(NOW, true));
  assert.deepEqual(plot.lanes, [lane({ listenerHop: RETAINED, listener: { value: "127.0.0.1:4317 TCP", meta: `IPv4 · Last observed ${seen}` } })]);
  assert.deepEqual(plot.outcome, { label: "Last received: Indeterminate", evidenceState: NOT_ESTABLISHED, explanation: FIXTURE_EXPLANATION });
  assert.equal(plot.gap, null);
});

test("indeterminate without candidates from degraded sources shows the explanation once, as the detail", () => {
  const data = snapshot();
  Object.assign(sourceOf(data, "native"), { availability: "partial", complete: false });
  Object.assign(data.correlations[0], { outcome: "indeterminate", listenerIds: [], explanation: DEGRADED });
  const plot = plotFor(data);
  assert.deepEqual(plot.lanes, []);
  assert.deepEqual(plot.gap, { hop: GAP_HOP, label: "Indeterminate", detail: DEGRADED, explanation: null });
  assert.deepEqual(plot.outcome, { label: "Indeterminate", evidenceState: NOT_ESTABLISHED, explanation: null });
  assert.deepEqual(plot.evidence, [`Native listeners: observed ${seen} · Fresh · Partial`, `Tailscale: observed ${seen} · Fresh`]);
});

test("a route without a correlation states that no evidence was supplied", () => {
  const data = snapshot();
  data.correlations = [];
  validateSnapshot(data);
  const route = routeFor(data);
  const expected = {
    route: FIXTURE_ROUTE, targetHop: `${SERVE} · Fresh`, target: FIXTURE_TARGET, lanes: [],
    gap: { hop: GAP_HOP, label: "Indeterminate", detail: "No correlation evidence supplied", explanation: null },
    outcome: { label: "Indeterminate", evidenceState: NOT_ESTABLISHED, explanation: null },
    evidence: ["No source evidence supplied"], limits: LIMITS, connected: false, tone: "unknown"
  };
  assert.deepEqual(tracePlot(data, route, context()), expected);
  assert.deepEqual(tracePlot(data, { ...route, correlation: null }, context()), expected);
});

test("a correlation without evidence gives the one evidence item", () => {
  const data = snapshot();
  data.correlations[0].evidence = [];
  const plot = plotFor(data);
  assert.deepEqual(plot.evidence, ["No source evidence supplied"]);
  assert.equal(plot.outcome.label, "Last known observation: Compatible listener observed");
  assert.equal(plot.lanes.length, 1);
});

test("evidence items take the first form that applies", () => {
  const data = snapshot();
  sourceOf(data, "launchd-disabled").complete = false;
  Object.assign(sourceOf(data, "launchd-runtime"), { availability: "unavailable", complete: false });
  data.correlations[0].evidence = [
    { sourceId: "native", generation: 2, observedAt: stamp(0), freshness: "fresh" },
    { sourceId: "tailscale", generation: 1, observedAt: stamp(0), freshness: "stale" },
    { sourceId: "ddev", generation: 9, observedAt: null, freshness: "unknown" },
    { sourceId: "containers", generation: 1, observedAt: stamp(0), freshness: "fresh" },
    { sourceId: "launchd-definitions", generation: 1, observedAt: stamp(-5000), freshness: "fresh" },
    { sourceId: "launchd-disabled", generation: 1, observedAt: stamp(0), freshness: "fresh" },
    { sourceId: "launchd-runtime", generation: 1, observedAt: stamp(0), freshness: "fresh" }
  ];
  assert.deepEqual(plotFor(data).evidence, [
    `Native listeners: evidence of ${seen} · not the source's current observation`,
    `Tailscale: evidence of ${seen} · not the source's current observation`,
    "DDEV: no observation recorded",
    `Containers: observed ${seen} · Fresh · Partial`,
    `Scheduled definitions: evidence of ${timestamp(stamp(-5000), NOW)} · not the source's current observation`,
    `GUI overrides: observed ${seen} · Fresh · Coverage unknown`,
    `Caller runtime: observed ${seen} · Fresh · Unavailable`
  ]);

  // A stale entry of a source that is itself stale is that source's current observation.
  const stale = snapshot();
  sourceOf(stale, "tailscale").freshness = "stale";
  stale.correlations[0].evidence[1].freshness = "stale";
  assert.deepEqual(plotFor(stale).evidence, [`Native listeners: observed ${seen} · Fresh`, `Tailscale: observed ${seen} · Stale`]);

  // A fresh entry under a source recorded stale is not that source's current observation either.
  const reversed = snapshot();
  sourceOf(reversed, "tailscale").freshness = "stale";
  assert.deepEqual(plotFor(reversed).evidence, [`Native listeners: observed ${seen} · Fresh`, `Tailscale: evidence of ${seen} · not the source's current observation`]);
});

test("a repeated listener id gets a lane per occurrence", () => {
  const data = snapshot();
  data.correlations[0].listenerIds = [ID("2"), ID("2")];
  const plot = plotFor(data);
  assert.deepEqual(plot.lanes, [lane({ role: "Observed listener, candidate 1 of 2" }), lane({ role: "Observed listener, candidate 2 of 2" })]);
});

test("control and bidi characters reach the plot only in escaped form", () => {
  const data = associated();
  data.correlations[0].method = "literal\u202Emethod\u0007";
  data.correlations[0].explanation = "Reason\u202E given\n";
  Object.assign(data.projects[0], { name: "pro\u202Eject\u0007", root: "/fixture/\u202Eroot\n" });
  addListener(data, ID("b"), { processId: null, processReason: "why\u202E\u0007", port: 4318 });
  const original = structuredClone(data);
  const plot = plotFor(data);
  assert.deepEqual(plot.lanes, [
    lane({ role: "Observed listener, candidate 1 of 2", listenerHop: "Compatible by method literal\\u202Emethod\\u0007",
      projects: [{ hop: PROJECT_HOP, value: "pro\\u202Eject\\u0007", meta: "Root /fixture/\\u202Eroot\\u000A · Paused" }] }),
    lane({ role: "Observed listener, candidate 2 of 2", listenerHop: "Compatible by method literal\\u202Emethod\\u0007",
      listener: { value: "127.0.0.1:4318 TCP", meta: `IPv4 · Observed ${seen}` }, processHop: "No process attribution (why\\u202E\\u0007)", process: UNCONFIRMED })
  ]);
  assert.equal(plot.outcome.explanation, "Reason\\u202E given\\u000A");
  assert.deepEqual(data, original);

  data.correlations[0].outcome = "indeterminate";
  const retained = plotFor(data);
  assert.equal(retained.lanes[0].listenerHop, "Retained candidate · method literal\\u202Emethod\\u0007 · no current match");

  Object.assign(data.correlations[0], { outcome: "no-compatible-listener-observed", listenerIds: [] });
  const secondLine = plotFor(data);
  assert.equal(secondLine.gap.explanation, "Reason\\u202E given\\u000A");
  assert.equal(secondLine.outcome.explanation, null);

  data.correlations[0].outcome = "indeterminate";
  const detail = plotFor(data);
  assert.equal(detail.gap.detail, "Reason\\u202E given\\u000A");
  assert.equal(detail.gap.explanation, null, "the escaped explanation is the detail, so it is not repeated");
  assert.equal(detail.outcome.explanation, null);

  // The formatted time is the runtime's own text and may carry locale marks.
  for (const shown of [plot, retained, secondLine, detail]) {
    for (const text of texts(shown)) assert.doesNotMatch(text.replaceAll(seen, ""), /[\p{Cc}\p{Cf}\u034F\u2028\u2029]/u);
  }
});

test("funnel true, false and null give the exposure word and the pill's sentence", () => {
  for (const [funnel, exposure, word, exposureText] of [
    [true, "public", "Public (Funnel)", EXPOSURE_TEXT], [false, "tailnet", "Tailnet", null], [null, "unknown", "Exposure unknown", null]
  ]) {
    const data = snapshot();
    data.exposures[0].funnel = funnel;
    const plot = plotFor(data);
    assert.deepEqual(plot.route, { value: "fixture.example", meta: `https · Port 8443 · Mount / · ${word}`, exposure, exposureText });
    assert.deepEqual(plot.lanes, [lane()], "the marker changes no lane");
  }
});

test("a Funnel-only unsupported route keeps the public marker above a gap lane", () => {
  const data = snapshot();
  Object.assign(data.exposures[0], { port: 443, mount: "", listenerMode: "", targetType: "unknown", target: "", funnel: true, supported: false, reason: "funnel-route-unobserved" });
  Object.assign(data.correlations[0], { outcome: "unsupported", listenerIds: [], explanation: "Configured handler is unsupported in this slice." });
  assert.deepEqual(plotFor(data), {
    route: {
      value: "fixture.example", meta: "Unknown (funnel-route-unobserved) · Port 443 · Mount Unknown (funnel-route-unobserved) · Public (Funnel)",
      exposure: "public", exposureText: EXPOSURE_TEXT
    },
    targetHop: `${SERVE} · Fresh · not correlated`,
    target: { value: "Unknown (funnel-route-unobserved)", meta: "Target type Unknown (funnel-route-unobserved) · Unsupported (funnel-route-unobserved)" },
    lanes: [], gap: { hop: GAP_HOP, label: "Unsupported", detail: "Configured handler is unsupported in this slice.", explanation: null },
    outcome: { label: "Unsupported", evidenceState: "Not correlated: unsupported target", explanation: null },
    evidence: FIXTURE_EVIDENCE, limits: LIMITS, connected: false, tone: "off"
  });
});

test("the unsupported and unconfirmed fixture helpers keep their candidate lanes", () => {
  assert.deepEqual(plotFor(unsupportedSnapshot()), {
    route: {
      value: "Unknown (unsupported-handler)", meta: "Unknown (unsupported-handler) · Port Unknown (unsupported-handler) · Mount Unknown (unsupported-handler) · Exposure unknown",
      exposure: "unknown", exposureText: null
    },
    targetHop: `${SERVE} · Fresh · not correlated`,
    target: { value: "Unknown (unsupported-handler)", meta: "Target type Unknown (unsupported-handler) · Unsupported (unsupported-handler)" },
    lanes: [lane({ listenerHop: RETAINED })], gap: null,
    outcome: { label: "Unsupported", evidenceState: "Not correlated: unsupported target", explanation: FIXTURE_EXPLANATION },
    evidence: FIXTURE_EVIDENCE, limits: LIMITS, connected: false, tone: "off"
  });
  const unconfirmed = plotFor(unconfirmedSnapshot());
  assert.deepEqual(unconfirmed.lanes, [lane({ processHop: "No process attribution (identity-unconfirmed)", process: UNCONFIRMED })]);
  assert.equal(unconfirmed.connected, true);
});

test("candidateTexts returns the row's candidate strings", () => {
  const candidateOf = data => trace(validateSnapshot(data), routeFor(data), context()).candidates[0];
  const plain = candidateOf(snapshot());
  assert.deepEqual(candidateTexts(plain, true, context()), { listener: { value: "127.0.0.1:4317 TCP", meta: `IPv4 · Observed ${seen}` }, process: CONFIRMED });
  assert.deepEqual(candidateTexts(plain, false, context()), { listener: { value: "127.0.0.1:4317 TCP", meta: `IPv4 · Last observed ${seen}` }, process: CONFIRMED });

  const altered = snapshot();
  Object.assign(altered.listeners[0], { family: "IPv6", address: "::1" });
  Object.assign(altered.processes[0], { displayLabel: null, displayLabelReason: "label-unavailable", cwd: null, cwdReason: "cwd-unavailable" });
  assert.deepEqual(candidateTexts(candidateOf(altered), true, context()), {
    listener: { value: "[::1]:4317 TCP", meta: `IPv6 · Observed ${seen}` },
    process: { value: "Unknown (label-unavailable) · PID 101", meta: "CWD Unknown (cwd-unavailable)" }
  });

  const hostile = snapshot();
  hostile.listeners[0].family = "IPv4\u0007";
  Object.assign(hostile.processes[0], { displayLabel: "<img onerror='x'>\u202E", cwd: "/fixture/\u202Ecwd" });
  assert.deepEqual(candidateTexts(candidateOf(hostile), true, context()), {
    listener: { value: "127.0.0.1:4317 TCP", meta: `IPv4\\u0007 · Observed ${seen}` },
    process: { value: "<img onerror='x'>\\u202E · PID 101", meta: "CWD /fixture/\\u202Ecwd" }
  });

  assert.deepEqual(candidateTexts(candidateOf(unconfirmedSnapshot()), true, context()).process, UNCONFIRMED);
  const unauthoritative = snapshot();
  unauthoritative.processes[0].identityAuthoritative = false;
  assert.deepEqual(candidateTexts(candidateOf(unauthoritative), true, context()).process, UNCONFIRMED);
});

test("projectsFor reads only directory associations of a confirmed process", () => {
  const data = validateSnapshot(associated());
  const original = structuredClone(data);
  const [route, association] = data.correlations;
  assert.deepEqual(projectsFor(data, route, ID("1"), context()), [PROJECT]);
  assert.deepEqual(projectsFor(data, route, null, context()), []);
  assert.deepEqual(projectsFor(data, route, ID("9"), context()), []);
  assert.deepEqual(projectsFor(data, null, ID("1"), context()), []);
  assert.deepEqual(projectsFor(data, undefined, ID("1"), context()), []);
  assert.deepEqual(data, original);

  Object.assign(data.projects[0], { state: "unknown", stateReason: "starting", reportedState: "starting" });
  assert.deepEqual(projectsFor(data, route, ID("1"), context()), [{ hop: PROJECT_HOP, value: "sample-project", meta: "Root /fixture/project · Starting" }]);
  assert.deepEqual(projectsFor(data, route, ID("1"), context(NOW, true)),
    [{ hop: `${PROJECT_HOP} · last known observation`, value: "sample-project", meta: "Root /fixture/project · Last known: Starting" }]);

  // A record with an exposure id is a route correlation, whatever its method.
  association.exposureId = ID("4");
  assert.deepEqual(projectsFor(validateSnapshot(data), route, ID("1"), context()), []);
  association.exposureId = null;
  // Another method or outcome on a record without an exposure is not a directory association.
  association.method = "another-method";
  assert.deepEqual(projectsFor(validateSnapshot(data), route, ID("1"), context()), []);
  Object.assign(association, { method: "canonical-cwd-ancestry", outcome: "indeterminate" });
  assert.deepEqual(projectsFor(validateSnapshot(data), route, ID("1"), context()), []);
});

test("no plot mutates the snapshot or the route record", () => {
  for (const build of [snapshot, unsupportedSnapshot, unconfirmedSnapshot, associated]) {
    for (const ctx of [context(), context(NOW, true), context(START + 10 * 60 * 1000)]) {
      const data = validateSnapshot(build());
      const original = structuredClone(data);
      const route = routeFor(data);
      const record = structuredClone(route);
      tracePlot(data, route, ctx);
      assert.deepEqual(data, original);
      assert.deepEqual(route, record);
    }
  }
});
