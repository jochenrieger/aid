// The semantic state colours across the page: what is green, grey, amber and
// red, and that freshness is decided before any reported value.
import test from "node:test";
import assert from "node:assert/strict";
import {
  absolute, containerStatus, listenerGroupTone, listenerStatus, projectStatus, records, scheduledObservation, sourceTone, sourceTones, validateSnapshot
} from "../static/model.js";
import { overview, trace } from "../static/overview-model.js";
import { evidencePresentation, evidenceTones, tracePlot } from "../static/trace-plot-model.js";
import { RETAINED_UNAVAILABLE, historySourceState, retainedStatusTone } from "../static/history-view.js";
import { emptyHistory, updateHistory } from "../static/history-model.js";
import { START, snapshot, stamp, unsupportedSnapshot } from "./fixtures.mjs";

const context = (now = START + 1000, uncertain = false) => ({ now, uncertain, receivedAt: stamp(0) });
// Past the longest freshness limit of the fixture's sources, and a page that was not refreshed.
const STALE = context(START + 90001);
const UNCERTAIN = context(START + 1000, true);

test("a project is green only while reported running, grey when paused or stopped, amber in transition and red when DDEV says unhealthy", () => {
  const status = (data, ctx = context()) => projectStatus(records(data, "services").find(row => row.kind === "project"), data, ctx);
  const cases = [
    [{ state: "running" }, "Running", "ok"], [{ state: "paused" }, "Paused", "off"], [{ state: "stopped" }, "Stopped", "off"],
    [{ state: "unknown", stateReason: "starting" }, "Starting", "attention"],
    [{ state: "unknown", stateReason: "restarting" }, "Restarting", "attention"],
    [{ state: "unknown", stateReason: "unhealthy" }, "Unhealthy", "bad"],
    [{ state: "unknown", stateReason: "project-directory-missing" }, "Directory missing", "attention"],
    [{ state: "unknown", stateReason: "config-missing" }, "Configuration missing", "attention"],
    [{ state: "unknown", stateReason: "engine-unavailable" }, "Unknown: engine not available", "unknown"],
    [{ state: "unknown", stateReason: "synthetic-undecided" }, "Unknown: could not be determined", "unknown"],
    // A state word is looked up by name, so a name every object inherits must not find a tone.
    [{ state: "constructor" }, "Unknown state (paused)", "unknown"]
  ];
  for (const [extra, label, tone] of cases) {
    const data = snapshot();
    Object.assign(data.projects[0], extra);
    assert.deepEqual(status(validateSnapshot(data)), { label, tone }, label);
    // Retained: the word stays and is dated, and neither green nor red survives.
    assert.deepEqual(status(data, STALE), { label: `Last known: ${label}`, tone: "attention" }, label);
    assert.deepEqual(status(data, UNCERTAIN), { label: `Last known: ${label}`, tone: "unknown" }, label);
  }
  // A fresh partial observation keeps a state it does report.
  const data = snapshot();
  data.projects[0].state = "running";
  Object.assign(data.sources[2], { availability: "partial", complete: false });
  assert.deepEqual(status(data), { label: "Running", tone: "ok" });
  // A failed read retains the project: the collector marks the source unavailable and stale.
  Object.assign(data.sources[2], { availability: "unavailable", freshness: "stale" });
  assert.deepEqual(status(data), { label: "Last known: Running", tone: "attention" });
});

test("a container's reported state and reported health are two indicators and neither colours the other", () => {
  const data = validateSnapshot(snapshot());
  const [api, cache, bare] = data.containers.map(row => row.id);
  const badges = (id, ctx = context()) => {
    const status = containerStatus(records(data, "containers").find(row => row.id === id), data, ctx);
    return [status.state.label, status.state.tone, status.health.label, status.health.tone];
  };
  // The fixture's container source is partial: each reported value still stands for itself.
  assert.deepEqual(badges(api), ["Running", "ok", "Reported health: Healthy", "ok"]);
  assert.deepEqual(badges(cache), ["Exited", "off", "Reported health: None reported", "off"]);
  assert.deepEqual(badges(bare), ["Unknown", "unknown", "Reported health: Unknown", "unknown"]);
  const states = { created: "off", running: "ok", paused: "off", restarting: "attention", exited: "off", removing: "attention", dead: "bad" };
  const healths = { none: "off", starting: "attention", healthy: "ok", unhealthy: "bad" };
  for (const [state, stateTone] of Object.entries(states)) for (const [reportedHealth, healthTone] of Object.entries(healths)) {
    Object.assign(data.containers[0], { state, reportedHealth });
    const [, tone, , health] = badges(validateSnapshot(data).containers[0].id);
    assert.deepEqual([tone, health], [stateTone, healthTone], `${state} with ${reportedHealth}`);
  }
  // Running and unhealthy: green for the state, red for the health, on one row.
  Object.assign(data.containers[0], { state: "running", reportedHealth: "unhealthy" });
  assert.deepEqual(badges(api), ["Running", "ok", "Reported health: Unhealthy", "bad"]);
  assert.deepEqual(badges(api, STALE), ["Last reported: Running", "attention", "Last reported health: Unhealthy", "attention"]);
  assert.deepEqual(badges(api, UNCERTAIN), ["Last reported: Running", "unknown", "Last reported health: Unhealthy", "unknown"]);
  Object.assign(data.sources[3], { availability: "unavailable", freshness: "stale" });
  assert.deepEqual(badges(api), ["Last reported: Running", "attention", "Last reported health: Unhealthy", "attention"], "a failed read retains the report as dated");
});

test("an observed listener is green while its source is fresh, and a process's listener count only in a complete observation", () => {
  const data = validateSnapshot(snapshot());
  const seen = (ctx = context()) => [listenerStatus(records(data, "services")[0], data, ctx), listenerGroupTone(data, ctx)];
  assert.deepEqual(seen(), [{ label: "Listening", tone: "ok" }, "ok"]);
  // The listener was observed either way; the count may miss listeners the observation did not cover.
  Object.assign(data.sources[0], { availability: "partial", complete: false });
  assert.deepEqual(seen(), [{ label: "Listening", tone: "ok" }, "attention"]);
  Object.assign(data.sources[0], { availability: "ok", complete: false });
  assert.deepEqual(seen(), [{ label: "Listening", tone: "ok" }, "attention"]);
  data.sources[0].complete = true;
  assert.deepEqual(seen(context(START + 15001)), [{ label: "Last seen", tone: "attention" }, "attention"], "past the native freshness limit");
  assert.deepEqual(seen(UNCERTAIN), [{ label: "Last seen", tone: "unknown" }, "unknown"]);
  Object.assign(data.sources[0], { availability: "unavailable", freshness: "stale" });
  assert.deepEqual(seen(), [{ label: "Last seen", tone: "attention" }, "attention"]);
});

test("the availability, freshness and coverage words each carry their own tone, and the card is green exactly when all three are", () => {
  const cases = [
    [() => {}, context(), { availability: "ok", freshness: "ok", coverage: "ok" }],
    [s => { s.availability = "partial"; s.complete = false; }, context(), { availability: "attention", freshness: "ok", coverage: "attention" }],
    [s => { s.complete = false; }, context(), { availability: "ok", freshness: "ok", coverage: "unknown" }],
    [() => {}, context(START + 15001), { availability: "attention", freshness: "attention", coverage: "attention" }],
    [s => { s.availability = "unavailable"; s.freshness = "stale"; s.complete = false; }, context(), { availability: "bad", freshness: "attention", coverage: "unknown" }],
    [s => { s.availability = "initializing"; s.observationTime = null; s.complete = false; }, context(), { availability: "unknown", freshness: "unknown", coverage: "unknown" }],
    [s => { s.availability = "unsupported"; s.complete = false; }, context(), { availability: "off", freshness: "off", coverage: "off" }],
    [s => { s.availability = "out-of-scope"; s.complete = false; }, context(), { availability: "off", freshness: "off", coverage: "off" }],
    // An unrefreshed page vouches for nothing, a reported failure included.
    [() => {}, UNCERTAIN, { availability: "unknown", freshness: "unknown", coverage: "unknown" }],
    [s => { s.availability = "unavailable"; s.freshness = "stale"; s.complete = false; }, UNCERTAIN, { availability: "unknown", freshness: "unknown", coverage: "unknown" }]
  ];
  for (const [mutate, ctx, expected] of cases) {
    const [source] = snapshot().sources;
    mutate(source);
    const tones = sourceTones(source, ctx);
    assert.deepEqual(tones, expected, String(mutate));
    assert.equal(sourceTone(source, ctx) === "ok", Object.values(tones).every(tone => tone === "ok"), String(mutate));
  }
});

test("each evidence line of a route's plot takes the tone of its own source, and evidence that is not current is never green", () => {
  const marks = (data, ctx = context()) => {
    const [route] = overview(data, "", context()).allRoutes;
    const tones = evidenceTones(data, route, ctx);
    assert.equal(tones.length, tracePlot(data, route, ctx).evidence.length, "one mark per evidence line");
    return tones;
  };
  assert.deepEqual(marks(snapshot()), ["ok", "ok"]);
  let data = snapshot();
  Object.assign(data.sources[0], { availability: "partial", complete: false });
  assert.deepEqual(marks(data), ["attention", "ok"]);
  assert.deepEqual(marks(snapshot(), context(START + 15001)), ["attention", "ok"], "past the native freshness limit");
  // The native source moved on: the route's evidence is of an earlier observation.
  data = snapshot();
  data.sources[0].observationGeneration++;
  assert.deepEqual(marks(data), ["attention", "ok"]);
  assert.deepEqual(marks(data, UNCERTAIN), ["unknown", "unknown"]);
  data = snapshot();
  data.correlations[0].evidence[1].observedAt = null;
  assert.deepEqual(marks(validateSnapshot(data)), ["ok", "unknown"]);
  data = snapshot();
  data.correlations = [];
  assert.deepEqual(marks(data), ["unknown"]);
});

test("the drawer's freshness of a match evidence entry is the entry's own, and evidence of an earlier observation is dated however fresh its source is now", () => {
  const DATED = "Older: not the latest reading";
  // The native entry: its freshness word and tone in the drawer, then the mark of its line in the plot.
  const shown = (data, ctx = context()) => {
    const [route] = overview(data, "", context()).allRoutes;
    const { freshness, freshnessTone } = evidencePresentation(data.correlations[0].evidence[0], data, ctx);
    return [freshness, freshnessTone, evidenceTones(data, route, ctx)[0]];
  };
  assert.deepEqual(shown(snapshot()), ["Current", "ok", "ok"]);
  assert.deepEqual(shown(snapshot(), context(START + 15001)), ["Stale", "attention", "attention"], "past the native freshness limit");
  assert.deepEqual(shown(snapshot(), UNCERTAIN), [`Unknown: not refreshed since ${absolute(stamp(0))}`, "unknown", "unknown"]);
  // The native source moved on and is fresh: the entry never takes the source's green.
  let data = validateSnapshot(snapshot());
  data.sources[0].observationGeneration++;
  assert.equal(sourceTones(validateSnapshot(data).sources[0], context()).freshness, "ok");
  assert.deepEqual(shown(data), [DATED, "attention", "attention"]);
  assert.deepEqual(shown(data, UNCERTAIN), [DATED, "unknown", "unknown"]);
  data = snapshot();
  data.correlations[0].evidence[0].observedAt = null;
  assert.deepEqual(shown(validateSnapshot(data)), ["Unknown: not read yet", "unknown", "unknown"]);
});

test("an unsupported target is grey only while its route's own source is current, and is dated in words and tone once it is not", () => {
  const evidence = (data, ctx = context()) => {
    const traced = trace(data, overview(data, "", context()).allRoutes[0], ctx);
    return [traced.evidenceState, traced.evidenceTone];
  };
  const data = validateSnapshot(unsupportedSnapshot());
  assert.deepEqual(evidence(data), ["Not matched: this type of target is not supported", "off"]);
  assert.deepEqual(evidence(data, context(START + 15001)), ["Not matched: this type of target is not supported", "off"], "the native source dates no unsupported target");
  assert.deepEqual(evidence(data, STALE), ["Last known: not matched, this type of target is not supported", "attention"]);
  // A page that was not refreshed, which is also how a selection that left the snapshot is read.
  assert.deepEqual(evidence(data, UNCERTAIN), ["Last received: not matched, this type of target is not supported", "unknown"]);
  // An unsupported target has no listener evidence to be current: fresh, it stays grey and is not unknown.
  data.correlations[0].evidence = data.correlations[0].evidence.filter(entry => entry.sourceId === "tailscale");
  assert.deepEqual(evidence(validateSnapshot(data)), ["Not matched: this type of target is not supported", "off"]);
});

test("the session comparison state is green while a source is compared, amber while it waits or pauses and grey for a source not observed here", () => {
  const client = (data, now, uncertain = false) => ({ active: true, snapshot: data, now, uncertain, restart: false });
  const states = history => Object.fromEntries(Object.entries(history.sources).map(([id, source]) => [id, historySourceState(source)]));
  assert.deepEqual(historySourceState(undefined), { label: "Not comparing yet", tone: "unknown" }, "before the first snapshot");
  const first = snapshot();
  Object.assign(first.sources[2], { availability: "unsupported", complete: false });
  let history = updateHistory(emptyHistory(), client(first, START + 1000));
  assert.deepEqual(states(history), {
    native: { label: "Ready to compare", tone: "ok" }, tailscale: { label: "Ready to compare", tone: "ok" },
    ddev: { label: "Not comparing yet", tone: "off" }, containers: { label: "Not comparing yet", tone: "unknown" }
  });
  const later = snapshot(5000);
  later.generation = 2;
  later.sources.forEach(source => { source.observationGeneration = 2; });
  history = updateHistory(history, client(later, START + 6000));
  assert.deepEqual(states(history).native, { label: "Comparing readings", tone: "ok" });
  // A page that was not refreshed pauses the comparison: nothing green remains.
  history = updateHistory(history, client(later, START + 6000, true));
  assert.deepEqual(states(history).native, { label: "Comparison paused", tone: "attention" });
  assert.ok(Object.values(states(history)).every(state => state.tone !== "ok"));
});

test("retained-history notices are red for a failure, amber for a wait and grey when history is switched off", () => {
  const quiet = { waiting: false, notice: "", failed: false };
  const held = { available: true, reason: null };
  assert.equal(retainedStatusTone({ ...quiet, view: null }), null);
  assert.equal(retainedStatusTone({ ...quiet, view: held }), null);
  // Every reason the collector gives for serving no history has a tone.
  for (const reason of Object.keys(RETAINED_UNAVAILABLE)) {
    assert.equal(retainedStatusTone({ ...quiet, view: { available: false, reason } }), reason === "disabled" ? "off" : "bad", reason);
  }
  assert.equal(retainedStatusTone({ ...quiet, view: held, failed: true }), "attention", "held entries that were not refreshed");
  assert.equal(retainedStatusTone({ ...quiet, view: held, notice: "Synthetic notice" }), "attention");
  assert.equal(retainedStatusTone({ ...quiet, view: null, waiting: true }), "attention", "after a collector restart");
  assert.equal(retainedStatusTone({ ...quiet, view: { available: false, reason: "write-failed" }, failed: true }), "bad", "a failure outranks a missed refresh");
  assert.equal(retainedStatusTone({ ...quiet, view: { available: false, reason: "disabled" }, failed: true }), "attention");
});

test("nothing read past its freshness limit or from an unrefreshed page keeps green or red on any surface", () => {
  const data = snapshot();
  data.projects[0].state = "running";
  data.containers[0].reportedHealth = "unhealthy";
  data.launchdDisabled[0].overrideState = "enabled";
  data.launchdRuntime[2].lastExit = 78;
  data.launchdDefinitions[1].issues = ["definition-program-missing"];
  validateSnapshot(data);
  const [route] = overview(data, "", context()).allRoutes;
  const tones = ctx => {
    const model = overview(data, "", ctx);
    const container = containerStatus(model.allContainers[0], data, ctx);
    const traced = trace(data, route, ctx);
    return [
      projectStatus(model.projects[0], data, ctx).tone, container.state.tone, container.health.tone,
      listenerStatus(model.allGroups[0].rows[0], data, ctx).tone, listenerGroupTone(data, ctx),
      ...data.sources.flatMap(source => [sourceTone(source, ctx), ...Object.values(sourceTones(source, ctx))]),
      ...data.launchdDefinitions.flatMap(definition => {
        const observed = scheduledObservation(definition, data, ctx);
        return [observed.status.tone, observed.overrideTone, ...(observed.gui ? [observed.gui.tone] : []), ...(observed.lastExitTone ? [observed.lastExitTone] : []), observed.issuesTone];
      }),
      traced.tone, traced.evidenceTone, ...evidenceTones(data, route, ctx)
    ];
  };
  // Fresh, the same snapshot shows both colours, so the check below is not vacuous.
  assert.ok(tones(context()).includes("ok") && tones(context()).includes("bad"));
  for (const ctx of [STALE, UNCERTAIN]) assert.deepEqual(tones(ctx).filter(tone => tone === "ok" || tone === "bad"), []);
});
