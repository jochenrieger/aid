import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { overview, trace, processVisibility, sectionMatches, matchingSections, sectionMessage, sectionMessageTone, SECTION_EXPLANATIONS } from "../static/overview-model.js";
import * as overviewModel from "../static/overview-model.js";
import { NO_NAMES } from "../static/names-model.js";
import { safe, validateSnapshot } from "../static/model.js";
import { ID, START, snapshot, unconfirmedSnapshot, unsupportedSnapshot } from "./fixtures.mjs";
import { savedNames } from "./names-helpers.mjs";

const context = (now = START + 2000, uncertain = false) => ({ now, uncertain, receivedAt: new Date(START).toISOString() });
const routeFor = data => overview(data, "", context()).allRoutes[0];

test("scheduled search retains independent definitions, literal labels, declarations and issue placeholders", () => {
  const data = validateSnapshot(snapshot());
  const original = structuredClone(data);
  assert.equal(overview(data, "", context()).allDefinitions.length, 6);
  for (const [query, count] of [["sample.interval", 2], ["Every 300", 1], ["Weekday 1", 1], ["PathState", 1],
    ["definition-binary-unsupported", 1], ["definition-file-unavailable", 1], ["nothing matches here", 0]]) {
    const model = overview(data, query, context());
    assert.equal(model.definitions.length, count, query);
    assert.equal(model.allDefinitions.length, 6);
  }
  const id = data.launchdDefinitions[0].id;
  assert.equal(overview(data, id, context()).definitions[0].id, id);
  assert.deepEqual(data, original, "presentation never mutates the declaration evidence");
  const duplicate = data.launchdDefinitions.filter(row => row.label === "sample.interval");
  duplicate.forEach(row => { row.issues = []; });
  assert.ok(overview(data, id, context()).definitions[0].ambiguous, "ambiguity uses the full inventory, even when search matches one ID");
  assert.equal(new Set(overview(data, "sample.interval", context()).definitions.map(row => row.id)).size, 2);
  data.launchdDefinitions[0].label = "<img onerror='x'>\u202Elabel\n";
  const match = overview(data, "onerror", context()).definitions[0];
  assert.equal(match.name, "<img onerror='x'>\\u202Elabel\\u000A");
  assert.equal(overview(data, "\\u202e", context()).definitions[0].id, id);
});

test("scheduled source uncertainty retains observations without changing native hiding or route candidates", () => {
  const data = snapshot(), source = data.sources[4];
  const expected = trace(data, routeFor(data), context()).candidates.map(row => row.id);
  for (const availability of ["initializing", "ok", "partial", "unavailable", "unsupported", "out-of-scope"]) {
    Object.assign(source, { availability, complete: availability === "ok" });
    for (const ctx of [context(), context(START + source.ttlMillis + 1), context(START + 2000, true)]) {
      const model = overview(data, "", ctx);
      assert.equal(model.definitions.length, 6);
      assert.deepEqual(trace(data, model.allRoutes[0], ctx).candidates.map(row => row.id), expected);
      const hidden = processVisibility(data, model, "", ctx, new Set([data.processes[0].id]));
      assert.equal(model.allDefinitions.length, 6);
      assert.equal(hidden.suspended, ctx.uncertain || ctx.now > START + data.sources[0].ttlMillis);
    }
  }
  assert.equal(overview(data, "Every 300", context()).definitions.length, 1);
  assert.equal(overview(data, "", context()).definitions.length, 6, "clearing search restores every issue placeholder too");
});

test("container search retains full inventory and discovers names, complete IDs, states and both port sides", () => {
  const data = validateSnapshot(snapshot());
  const original = structuredClone(data);
  let model = overview(data, "", context());
  assert.equal(model.allContainers.length, 3);
  assert.equal(model.allContainers[0].raw.state, "running");
  assert.ok(model.allContainers.some(row => row.raw.state === "exited"));
  assert.ok(model.allContainers.some(row => row.raw.state === null));
  assert.equal(model.allContainers[0].name, "sample-api");
  for (const query of ["SAMPLE-ALIAS", data.containers[0].containerId, "running", "8080", "18081"]) {
    model = overview(data, query, context());
    assert.equal(model.containers.length, 1, query);
    assert.equal(model.containers[0].id, data.containers[0].id);
    assert.equal(model.allContainers.length, 3);
  }
  assert.equal(overview(data, "exited", context()).containers[0].id, data.containers[1].id);
  assert.ok(overview(data, "unknown", context()).containers.some(row => row.id === data.containers[2].id));
  assert.equal(overview(data, "no such container", context()).containers.length, 0);
  assert.deepEqual(data, original, "search and sorting leave input evidence unchanged");
  data.containers[0].names = ["//literal\u202Ename", "<img onerror='x'>"];
  assert.equal(overview(data, "\\u202e", context()).containers[0].name, "/literal\\u202Ename");
  assert.equal(overview(data, "onerror", context()).containers.length, 1);
});

test("container coverage does not hide stopped inventory or join configured routes to port mappings", () => {
  const data = snapshot();
  data.containers[0].ports[0] = { privatePort: 4317, protocol: "tcp", publicPort: 4317, bindAddress: "127.0.0.1" };
  const expected = trace(data, routeFor(data), context()).candidates.map(row => row.id);
  for (const availability of ["partial", "unavailable", "ok"]) {
    Object.assign(data.sources[3], { availability, complete: availability === "ok", freshness: availability === "unavailable" ? "stale" : "fresh" });
    for (const ctx of [context(), context(START + data.sources[3].ttlMillis + 1), context(START + 2000, true)]) {
      const model = overview(data, "", ctx);
      assert.equal(model.containers.length, 3);
      assert.deepEqual(trace(data, model.allRoutes[0], ctx).candidates.map(row => row.id), expected);
      const visibility = processVisibility(data, model, "", ctx, new Set([data.processes[0].id]));
      assert.equal(model.allContainers.length, 3, "process hiding leaves container inventory complete");
      assert.deepEqual(trace(data, model.allRoutes[0], ctx).candidates.map(row => row.id), expected);
      assert.ok(visibility.retainedIds instanceof Set);
    }
  }
});

test("overview uses the Go-serialized live shape without inferring ownership or filling unsupported fields", () => {
  const data = validateSnapshot(JSON.parse(readFileSync(new URL("./live-shaped.json", import.meta.url), "utf8")));
  const liveContext = { now: Date.parse(data.generatedAt) + 2000, uncertain: false, receivedAt: data.generatedAt };
  const result = overview(data, "", liveContext);
  assert.equal(data.mode, "live");
  assert.equal(result.projects.length, 7);
  assert.equal(result.stopped.length, 0, "partial DDEV observations must all remain visible");
  assert.equal(result.allGroups.length, 2);
  assert.ok(result.allGroups.every(group => !group.confirmed && group.process === null));
  assert.equal(result.allRoutes.length, 4);
  assert.ok(result.allRoutes.filter(route => route.raw.target === "").every(route => route.address.startsWith("Unknown (")));
  for (const route of result.allRoutes) assert.equal(trace(data, route, liveContext).connected, false);
});

test("only fresh complete positively stopped projects collapse, using the supplied clock and receipt uncertainty", () => {
  const data = snapshot();
  const project = data.projects[0];
  Object.assign(project, { state: "stopped", reportedState: "stopped" });
  const ddev = data.sources.find(source => source.id === "ddev");
  assert.equal(overview(data, "", context()).stopped.length, 1);
  for (const state of ["paused", "unknown"]) {
    project.state = state;
    assert.equal(overview(data, "", context()).stopped.length, 0, state);
  }
  project.state = "stopped";
  assert.equal(overview(data, "", context(START + ddev.ttlMillis)).stopped.length, 1);
  assert.equal(overview(data, "", context(START + ddev.ttlMillis + 1)).stopped.length, 0);
  data.generatedAt = new Date(START + ddev.ttlMillis + 1).toISOString();
  data.generation++;
  assert.equal(overview(data, "", context(START + ddev.ttlMillis + 1)).stopped.length, 0, "a new receipt cannot renew source observations");
  assert.equal(overview(data, "", context(START + 2000, true)).stopped.length, 0);
  for (const availability of ["partial", "unavailable", "initializing", "unsupported", "out-of-scope"]) {
    ddev.availability = availability;
    assert.equal(overview(data, "", context()).stopped.length, 0, availability);
  }
  ddev.availability = "ok";
  ddev.complete = false;
  assert.equal(overview(data, "", context()).stopped.length, 0);
});

test("process groups use confirmed IDs rather than repeated labels, PIDs or working directories", () => {
  const data = snapshot();
  const first = data.processes[0];
  data.processes.push({ ...first, id: ID("6") });
  data.listeners.push({ ...data.listeners[0], id: ID("7"), processId: ID("6"), port: 4318 });
  data.listeners.push({ ...data.listeners[0], id: ID("8"), port: 4319 });
  let result = overview(validateSnapshot(data), "", context());
  assert.equal(result.allGroups.length, 2);
  assert.deepEqual(result.allGroups.map(group => group.rows.length), [2, 1]);
  first.identityAuthoritative = false;
  result = overview(data, "", context());
  assert.equal(result.allGroups.length, 3);
  assert.deepEqual(result.allGroups.filter(group => !group.confirmed).map(group => group.id), [ID("2"), ID("8")]);
  assert.ok(result.allGroups.filter(group => !group.confirmed).every(group => group.process === null));
});

test("nullable and hostile process labels become explicit safe display values", () => {
  const data = snapshot();
  const process = data.processes[0];
  process.displayLabel = null;
  process.displayLabelReason = "label-unavailable";
  assert.equal(overview(validateSnapshot(data), "", context()).allGroups[0].name, "Unknown (label-unavailable)");
  process.displayLabel = "worker\u202Epreview";
  assert.equal(overview(data, "", context()).allGroups[0].name, "worker\\u202Epreview");
});

test("search reveals stopped projects and keeps every listener in a matching process group", () => {
  const data = snapshot();
  Object.assign(data.projects[0], { state: "stopped", reportedState: "stopped" });
  data.listeners.push({ ...data.listeners[0], id: ID("6"), port: 4318 });
  assert.equal(overview(data, "SAMPLE-PROJECT", context()).stopped.length, 1);
  const result = overview(data, "4318", context());
  assert.equal(result.processGroups.length, 1);
  assert.equal(result.processGroups[0].rows.length, 2);
  assert.equal(overview(data, "/fixture/project", context()).routes.length, 1);
  assert.deepEqual(overview(data, " \t ", context()), overview(data, "", context()));
  data.listeners[0].reportedName = "hostile\u202Elabel";
  assert.equal(overview(data, "hostile\u202Elabel", context()).processGroups.length, 1);
  assert.equal(overview(data, "no such observation", context()).processGroups.length, 0);
});

test("the section matches are the model's own lists and name the sections a query matched", () => {
  const data = snapshot();
  const model = overview(data, "sample-alias", context());
  const matches = sectionMatches(model);
  assert.deepEqual(Object.keys(matches), ["projects", "routes", "processes", "containers", "scheduled"]);
  assert.deepEqual(matches.projects, [...model.primary, ...model.stopped]);
  for (const [section, list] of [["routes", model.routes], ["processes", model.processGroups], ["containers", model.containers], ["scheduled", model.definitions]]) {
    assert.equal(matches[section], list, `${section} is the model's array, not a copy`);
  }
  assert.deepEqual(matches.containers.map(row => row.id), [data.containers[0].id]);
  assert.deepEqual([...matchingSections(matches)], ["containers"], "only the containers matched");
  assert.deepEqual([...matchingSections(sectionMatches(overview(data, "", context())))], ["projects", "routes", "processes", "containers", "scheduled"], "without a query every section with rows");
  assert.deepEqual([...matchingSections(sectionMatches(overview(data, "nothing matches here", context())))], []);
  // A stopped project is a match of its section, so a search for it opens a folded Projects section and a jump finds it.
  Object.assign(data.projects[0], { state: "stopped", reportedState: "stopped" });
  const stopped = overview(data, "sample-project", context());
  assert.equal(stopped.primary.length, 0);
  assert.deepEqual(sectionMatches(stopped).projects.map(row => row.id), [data.projects[0].id]);
  assert.ok(matchingSections(sectionMatches(stopped)).has("projects"));
});

test("trace retains all candidates when evidence is ambiguous, partial, uncertain, expired or mismatched", () => {
  const data = snapshot();
  data.processes.push({ ...data.processes[0], id: ID("6"), pid: 102 });
  data.listeners.push({ ...data.listeners[0], id: ID("7"), processId: ID("6"), address: "0.0.0.0" });
  data.correlations[0].listenerIds.push(ID("7"));
  const route = routeFor(validateSnapshot(data));
  let result = trace(data, route, context());
  assert.equal(result.connected, true);
  assert.equal(result.multiple, true);
  assert.equal(result.label, "Multiple compatible listeners observed");
  assert.deepEqual(result.candidates.map(candidate => candidate.id), [ID("2"), ID("7")]);
  const native = data.sources.find(source => source.id === "native");
  for (const changedContext of [context(START + 2000, true), context(START + native.ttlMillis + 1)]) {
    result = trace(data, route, changedContext);
    assert.equal(result.connected, false);
    assert.equal(result.candidates.length, 2);
    assert.match(result.evidenceState, /^Indeterminate:/);
    assert.notEqual(result.label, "Multiple compatible listeners observed");
  }
  native.availability = "partial";
  native.complete = false;
  assert.equal(trace(data, route, context()).connected, false);
  assert.equal(trace(data, route, context()).candidates.length, 2);
  native.availability = "ok";
  native.complete = true;
  data.correlations[0].evidence[0].generation++;
  assert.equal(trace(data, route, context()).connected, false);
  assert.equal(trace(data, route, context()).candidates.length, 2);
});

test("search matches visible process labels and root directories when listener labels differ", () => {
  const data = snapshot();
  data.listeners[0].reportedName = "kernel-helper";
  data.processes[0].displayLabel = "visible-process-heading";
  data.processes[0].cwd = "/";
  assert.equal(overview(data, "VISIBLE-PROCESS-HEADING", context()).processGroups.length, 1);
  assert.equal(overview(data, "/", context()).processGroups.length, 1);
  assert.equal(overview(data, "kernel-helper", context()).processGroups.length, 1);
  Object.assign(data.sources[0], { availability: "partial", complete: false });
  data.correlations[0].outcome = "indeterminate";
  const result = overview(data, "visible-process-heading", context());
  assert.equal(result.routes.length, 1);
  assert.equal(trace(data, result.routes[0], context()).connected, false);
  data.processes[0].identityAuthoritative = false;
  assert.equal(overview(data, "Unconfirmed process", context()).processGroups.length, 1);
  assert.equal(overview(data, "visible-process-heading", context()).processGroups.length, 0);
});

test("a confirmed process group is titled with the short label and found by any part of the full one", () => {
  const titled = fields => {
    const data = snapshot();
    Object.assign(data.processes[0], { displayLabelTruncated: false, ...fields });
    return { data, name: overview(data, "", context()).processGroups[0].name };
  };
  for (const [fields, name] of [
    [{ displayLabel: "/fixture/Support Files/Vendor Old/Setup.app/Contents/MacOS/SetupClient" }, "Setup"],
    [{ displayLabel: "/fixture/Outer.app/Contents/Frameworks/Inner Helper.app/Contents/MacOS/Inner Helper" }, "Inner Helper"],
    [{ displayLabel: "/fixture/tools/bin/server" }, "server"],
    [{ displayLabel: "/fixture/tools/bin/serv", displayLabelTruncated: true }, "serv…"],
    [{ displayLabel: "/fixture/Outer.app/Contents/MacOS/Out", displayLabelTruncated: true }, "Outer"],
    [{ displayLabel: "worker: listening on /fixture/soc", displayLabelTruncated: true }, "worker: listening on /fixture/soc"],
    [{ displayLabel: "worker: listening on /fixture/socket" }, "worker: listening on /fixture/socket"],
    [{ displayLabel: "(kernel-name)", displayLabelProvenance: "kernel-command-name" }, "(kernel-name)"],
    [{ displayLabel: "<defunct>", displayLabelProvenance: "kernel-process-state" }, "<defunct>"],
    [{ displayLabel: "/fixture/tools\u202E/run\u202Eme" }, "run\\u202Eme"],
    [{ displayLabel: null, displayLabelReason: "not-reported" }, "Unknown (not-reported)"]
  ]) assert.equal(titled(fields).name, name, JSON.stringify(fields));
  const { data } = titled({ displayLabel: "/fixture/Support Files/Vendor Old/Setup.app/Contents/MacOS/SetupClient" });
  const original = structuredClone(data);
  for (const query of ["vendor old", "SetupClient", "/fixture/Support Files", "Setup"])
    assert.equal(overview(data, query, context()).processGroups.length, 1, query);
  assert.equal(overview(data, "no such component", context()).processGroups.length, 0);
  assert.deepEqual(data, original, "the title changes no observed field");
  data.processes[0].identityAuthoritative = false;
  assert.equal(overview(data, "", context()).processGroups[0].name, "Unconfirmed process");
});

test("search retains route context for ambiguous and last-observed candidate directories", () => {
  const data = snapshot();
  data.processes.push({ ...data.processes[0], id: ID("6"), pid: 102, cwd: "/fixture/second-candidate" });
  data.listeners.push({ ...data.listeners[0], id: ID("7"), processId: ID("6"), address: "0.0.0.0" });
  data.correlations[0].listenerIds.push(ID("7"));
  assert.equal(overview(data, "second-candidate", context()).routes.length, 1);
  data.correlations[0].outcome = "indeterminate";
  Object.assign(data.sources[0], { availability: "partial", complete: false });
  const result = overview(data, "second-candidate", context());
  assert.equal(result.routes.length, 1);
  assert.equal(trace(data, result.routes[0], context()).connected, false);
  assert.equal(trace(data, result.routes[0], context()).candidates.length, 2);
  data.correlations[0].listenerIds = [];
  assert.equal(overview(data, "second-candidate", context()).routes.length, 0);
});

test("missing correlation stays indeterminate, while an evidenced missing listener never claims health", () => {
  const data = snapshot();
  data.correlations = [];
  let result = trace(data, routeFor(data), context());
  assert.equal(result.connected, false);
  assert.equal(result.current, false);
  assert.equal(result.label, "Indeterminate");
  assert.equal(result.detail, "No correlation evidence supplied");
  assert.deepEqual(result.candidates, []);
  assert.deepEqual([result.tone, result.evidenceTone], ["unknown", "unknown"]);
  const missing = snapshot();
  Object.assign(missing.correlations[0], { listenerIds: [], outcome: "no-compatible-listener-observed" });
  result = trace(missing, routeFor(missing), context());
  assert.equal(result.current, true);
  assert.equal(result.connected, false);
  assert.equal(result.label, "No compatible listener observed");
  assert.equal(result.tone, "attention");
  // The evidence is fresh and complete, which is green for the evidence alone: the outcome keeps its amber.
  assert.deepEqual([result.evidenceState, result.evidenceTone], ["Fresh and complete", "ok"]);
  // The same evidence no longer refreshed supports neither tone.
  result = trace(missing, routeFor(missing), context(START + 2000, true));
  assert.deepEqual([result.tone, result.evidenceTone], ["unknown", "unknown"]);
});

test("unsupported routes preserve unknown fields and nullable Funnel without inventing a target or tailnet exposure", () => {
  const data = validateSnapshot(unsupportedSnapshot());
  const route = overview(data, "", context()).routes[0];
  assert.match(route.name, /^Host Unknown \(unsupported-handler\) · Port Unknown/);
  assert.equal(route.address, "Unknown (unsupported-handler)");
  assert.match(route.meta, /^Configured unknown exposure/);
  assert.equal(route.raw.funnel, null);
  const result = trace(data, route, context());
  assert.equal(result.connected, false);
  assert.equal(result.label, "Unsupported");
  assert.equal(result.evidenceState, "Not correlated: unsupported target");
  assert.equal(result.tone, "off");
  // The schema represents unknown strings as blanks, not nullable strings.
  data.exposures[0].target = null;
  assert.throws(() => validateSnapshot(data), error => error.code === "invalid");
});

test("shared entry points require an explicit observation context", () => {
  const data = snapshot();
  assert.throws(() => overview(data, ""), /explicit observation context/);
  assert.throws(() => trace(data, routeFor(data)), /explicit observation context/);
  assert.throws(() => overview(data, "", { now: NaN, uncertain: false, receivedAt: null }), /explicit observation context/);
  assert.throws(() => processVisibility(data, overview(data, "", context()), "", undefined, new Set()), /explicit observation context/);
});

const processView = (data, hiddenIds, query = "", observationContext = context(), reveal = false) =>
  processVisibility(data, overview(data, query, observationContext), query, observationContext, hiddenIds, reveal);

test("session process hiding uses confirmed identity IDs and keeps all listeners in the evidence model", () => {
  const data = snapshot();
  const first = data.processes[0];
  data.processes.push({ ...first, id: ID("6") });
  data.listeners.push({ ...data.listeners[0], id: ID("7"), processId: ID("6") });
  data.listeners.push({ ...data.listeners[0], id: ID("8"), port: 4318 });
  data.correlations[0].listenerIds.push(ID("7"));
  const hidden = new Set([first.id]);
  const model = overview(validateSnapshot(data), "", context());
  const before = structuredClone(data);
  const result = processVisibility(data, model, "", context(), hidden);
  assert.deepEqual(result.visibleGroups.map(group => group.id), [ID("6")]);
  assert.equal(result.suppressedGroups[0].rows.length, 2);
  assert.equal(model.allGroups.length, 2);
  assert.equal(model.listenerCount, 3);
  assert.equal(model.routes.length, 1);
  assert.deepEqual(trace(data, model.routes[0], context()).candidates.map(row => row.id), [ID("2"), ID("7")]);
  assert.deepEqual(data, before, "the projection cannot remove evidence from the snapshot");
  assert.deepEqual([...hidden], [first.id], "the projection does not mutate session preferences");
  assert.deepEqual([...result.retainedIds], [first.id]);
  assert.deepEqual(result.markedGroups.map(group => group.id), [first.id]);
  assert.deepEqual(result.counts, { session: 1, saved: 0, total: 1 });
  assert.deepEqual(result.savedHiddenGroups, [], "without saved settings no saved choice hides anything");
  assert.equal(Object.hasOwn(result, "matches"), false, "the projection holds no catalogue match");
  assert.deepEqual(Object.fromEntries(result.states), {
    [first.id]: { session: "hidden", savedHidden: false, effective: "session-hidden" },
    [ID("6")]: { session: "none", savedHidden: false, effective: "visible" }
  });
  assert.equal(result.retainedShownIds.size, 0, "the shown set defaults to empty");
  first.identityAuthoritative = false;
  const unconfirmed = processView(data, new Set([first.id, ID("2"), ID("8")]));
  assert.ok(unconfirmed.visibleGroups.filter(group => !group.confirmed).length === 2);
  assert.equal(unconfirmed.suppressedGroups.length, 0, "a listener ID never hides an unconfirmed group");
  assert.deepEqual([...unconfirmed.states.keys()], [ID("6")], "only confirmed groups carry a hiding state");
  assert.deepEqual(unconfirmed.counts, { session: 0, saved: 0, total: 0 });
});

test("matching search and the reveal control temporarily show hidden groups without changing choices", () => {
  const data = snapshot();
  data.listeners.push({ ...data.listeners[0], id: ID("6"), port: 4318 });
  const hidden = new Set([data.processes[0].id]);
  assert.equal(processView(data, hidden).visibleGroups.length, 0);
  const matching = processView(data, hidden, "4318");
  assert.equal(matching.visibleGroups.length, 1);
  assert.equal(matching.visibleGroups[0].rows.length, 2, "search keeps the entire matching process group");
  assert.equal(matching.suppressedGroups.length, 0);
  assert.deepEqual([...matching.retainedIds], [...hidden]);
  assert.equal(processView(data, hidden, "no such process").visibleGroups.length, 0, "search remains a search while revealing hidden matches");
  assert.equal(processView(data, hidden, " \t ").visibleGroups.length, 0);
  assert.equal(processView(data, hidden, "", context(), true).visibleGroups.length, 1);
  assert.equal(processView(data, hidden).visibleGroups.length, 0, "clearing search or switching reveal off restores hiding");
  assert.equal(processView(data, new Set()).visibleGroups.length, 1, "restoring the identity removes the choice");
});

test("uncertain, partial, stale and unavailable native observations suspend hiding and retain choices", () => {
  const data = snapshot();
  const hidden = new Set([data.processes[0].id, ID("f")]);
  const native = data.sources[0];
  for (const changedContext of [context(START + 2000, true), context(START + native.ttlMillis + 1), context(START - 3000)]) {
    const result = processView(data, hidden, "", changedContext);
    assert.equal(result.suspended, true);
    assert.equal(result.visibleGroups.length, 1);
    assert.equal(result.suppressedGroups.length, 0);
    assert.deepEqual([...result.retainedIds], [...hidden], "gaps cannot prune disappeared identities");
    assert.deepEqual(result.counts, { session: 2, saved: 0, total: 2 }, "the suspended count is the retained set");
    assert.equal(result.markedGroups.length, 1);
  }
  for (const change of [
    { availability: "partial", complete: false }, { availability: "unavailable", complete: false },
    { availability: "initializing" }, { availability: "unsupported" }, { availability: "out-of-scope" },
    { availability: "ok", complete: false }, { freshness: "unknown" }, { freshness: "stale" }, { observationTime: null }
  ]) {
    Object.assign(native, snapshot().sources[0], change);
    const result = processView(data, hidden);
    assert.equal(result.suspended, true, JSON.stringify(change));
    assert.equal(result.visibleGroups.length, 1);
    assert.deepEqual([...result.retainedIds], [...hidden]);
  }
  Object.assign(native, snapshot().sources[0]);
  const restored = processView(data, hidden);
  assert.equal(restored.suspended, false);
  assert.equal(restored.visibleGroups.length, 0);
  assert.deepEqual([...restored.retainedIds], [data.processes[0].id], "a fresh complete native observation prunes missing identities");
  assert.deepEqual(restored.counts, { session: 1, saved: 0, total: 1 }, "outside suspension the count is the marked groups");
});

test("partial disappearance retains a choice until recovery, while PID reuse cannot transfer hiding", () => {
  const data = snapshot();
  const hidden = new Set([data.processes[0].id]);
  Object.assign(data.sources[0], { availability: "partial", complete: false });
  data.processes = [];
  data.listeners = [];
  assert.deepEqual([...processView(data, hidden).retainedIds], [...hidden]);
  const recovered = snapshot(5000);
  recovered.processes[0].id = ID("6");
  recovered.listeners[0].processId = ID("6");
  const result = processView(recovered, hidden, "", context(START + 7000));
  assert.equal(result.visibleGroups.length, 1);
  assert.equal(result.visibleGroups[0].process.pid, snapshot().processes[0].pid);
  assert.equal(result.retainedIds.size, 0);
  const withoutListeners = snapshot();
  withoutListeners.listeners = [];
  const silent = processView(withoutListeners, hidden);
  assert.deepEqual([...silent.retainedIds], [...hidden], "an observed process identity is not vanished merely because it has no listening group");
  assert.deepEqual(silent.counts, { session: 0, saved: 0, total: 0 }, "a retained choice without a listening group no longer counts as hidden");
  assert.equal(silent.markedGroups.length, 0);
});

test("process-list choices do not affect partial, ambiguous or searched route candidates", () => {
  const data = snapshot();
  data.processes.push({ ...data.processes[0], id: ID("6"), pid: 102, cwd: "/fixture/other" });
  data.listeners.push({ ...data.listeners[0], id: ID("7"), processId: ID("6") });
  data.correlations[0].listenerIds.push(ID("7"));
  const hidden = new Set(data.processes.map(process => process.id));
  assert.equal(processView(data, hidden).visibleGroups.length, 0);
  for (const changedContext of [context(), context(START + 2000, true), context(START + data.sources[0].ttlMillis + 1)]) {
    const model = overview(data, "other", changedContext);
    processVisibility(data, model, "other", changedContext, hidden);
    assert.equal(model.routes.length, 1);
    assert.equal(trace(data, model.routes[0], changedContext).candidates.length, 2);
  }
  Object.assign(data.sources[0], { availability: "partial", complete: false });
  data.correlations[0].outcome = "indeterminate";
  const model = overview(data, "other", context());
  const result = processVisibility(data, model, "other", context(), hidden);
  assert.equal(result.visibleGroups.length, 1);
  assert.equal(trace(data, model.routes[0], context()).candidates.length, 2);
});

const A = ID("1"), B = ID("6"), C = ID("8");
// Three confirmed synthetic processes of three programs on ports 4317 to 4319.
// A saved choice hides the first and the third; the second has a saved name
// only. Groups sort by reported name, so their order is C, A, B.
function savedData(delta = 0) {
  const data = snapshot(delta);
  for (const [process, listener, name] of [[B, ID("7"), "worker-queue"], [C, ID("9"), "worker-cache"]]) {
    data.processes.push({ ...data.processes[0], id: process, pid: 101 + data.processes.length, executablePath: `/fixture/tools/${name}` });
    data.listeners.push({ ...data.listeners[0], id: listener, processId: process, reportedName: name, port: 4317 + data.listeners.length });
  }
  return data;
}
const SAVED = [{ of: A, hidden: true }, { of: B, name: "Queue" }, { of: C, hidden: true, note: "Synthetic cache worker." }];
// The projection the page computes: the names of the snapshot's own envelope go into the overview, and the visibility reads them from there.
const combinedView = (data, hiddenIds = new Set(), shownIds = new Set(), query = "", observationContext = context(), reveal = false, names = savedNames(data, SAVED, observationContext)) =>
  processVisibility(data, overview(data, query, observationContext, null, null, names.process), query, observationContext, hiddenIds, reveal, shownIds);
const ids = groups => groups.map(group => group.id);
const hidingState = (session, savedHidden, effective) => ({ session, savedHidden, effective });

test("hiding and notes have two sources, session choices and saved choices: without either nothing is hidden or noted", () => {
  const data = validateSnapshot(snapshot());
  assert.equal(Object.hasOwn(overviewModel, "catalogueMatches"), false, "the page has no catalogue matching");
  const model = overview(data, "", context());
  const view = processVisibility(data, model, "", context(), new Set());
  assert.deepEqual(ids(view.visibleGroups), [A]);
  assert.deepEqual(view.counts, { session: 0, saved: 0, total: 0 });
  assert.deepEqual(view.states.get(A), hidingState("none", false, "visible"));
  assert.deepEqual([model.allGroups[0].note, model.allGroups[0].settings, Object.hasOwn(view, "matches")], ["", null, false]);
  // Without names nothing is hidden by a saved choice either.
  assert.deepEqual(combinedView(data, new Set(), new Set(), "", context(), false, NO_NAMES).counts, { session: 0, saved: 0, total: 0 });
});

test("saved choices and session choices combine per confirmed process, counting each hidden process once", () => {
  const data = savedData();
  const before = structuredClone(data);
  let view = combinedView(data);
  assert.deepEqual(Object.fromEntries(view.states), {
    [A]: hidingState("none", true, "saved-hidden"), [B]: hidingState("none", false, "visible"), [C]: hidingState("none", true, "saved-hidden")
  });
  assert.deepEqual(ids(view.savedHiddenGroups), [C, A]);
  assert.deepEqual(ids(view.markedGroups), [C, A]);
  assert.deepEqual(ids(view.suppressedGroups), [C, A]);
  assert.deepEqual(ids(view.visibleGroups), [B]);
  assert.deepEqual(view.counts, { session: 0, saved: 2, total: 2 });

  view = combinedView(data, new Set([A]));
  assert.deepEqual(view.states.get(A), hidingState("hidden", true, "session-hidden"), "session hidden wins over the saved choice");
  assert.deepEqual(ids(view.markedGroups), [C, A], "a process in both sets is marked once");
  assert.deepEqual(ids(view.suppressedGroups), [C, A]);
  assert.deepEqual(ids(view.savedHiddenGroups), [C]);
  assert.deepEqual(view.counts, { session: 1, saved: 1, total: 2 }, "a process in both sets counts once, under the session");

  const hidden = new Set([A, B]), shown = new Set([C]);
  view = combinedView(data, hidden, shown);
  assert.deepEqual(Object.fromEntries(view.states), {
    [A]: hidingState("hidden", true, "session-hidden"), [B]: hidingState("hidden", false, "session-hidden"), [C]: hidingState("shown", true, "visible")
  });
  assert.deepEqual(ids(view.markedGroups), [A, B]);
  assert.deepEqual(ids(view.savedHiddenGroups), []);
  assert.deepEqual(ids(view.visibleGroups), [C], "session shown overrides the saved choice");
  assert.deepEqual(view.counts, { session: 2, saved: 0, total: 2 }, "a session-shown process is not counted");
  assert.deepEqual([[...hidden], [...shown]], [[A, B], [C]], "the projection does not mutate session preferences");
  assert.deepEqual([[...view.retainedIds], [...view.retainedShownIds]], [[A, B], [C]]);

  view = combinedView(data, new Set(), new Set([A]));
  assert.deepEqual(view.states.get(A), hidingState("shown", true, "visible"));
  assert.deepEqual(ids(view.visibleGroups), [A, B]);
  assert.deepEqual(view.counts, { session: 0, saved: 1, total: 1 });

  view = combinedView(data, new Set(), new Set([B]));
  assert.deepEqual(view.states.get(B), hidingState("shown", false, "visible"), "the override stands without a saved choice");
  assert.deepEqual(view.counts, { session: 0, saved: 2, total: 2 });

  view = combinedView(data, new Set([A]), new Set([A]));
  assert.deepEqual(view.states.get(A), hidingState("hidden", true, "session-hidden"), "an identity in both session sets is hidden");
  assert.deepEqual(view.counts, { session: 1, saved: 1, total: 2 });
  assert.deepEqual(data, before, "the projection cannot remove evidence from the snapshot");

  // A hidden group stays in every list of the overview: the model the routes, the evidence and the palette read is whole.
  const model = overview(data, "", context(), null, null, savedNames(data, SAVED, context()).process);
  assert.deepEqual([ids(model.allGroups), ids(model.processGroups), model.listenerCount], [[C, A, B], [C, A, B], 3]);
  assert.deepEqual(model.allGroups.map(group => [group.name, group.note, group.settings?.hidden ?? null]), [["worker-preview", "Synthetic cache worker.", true], ["worker-preview", "", true], ["Queue", "", false]]);

  data.processes[2].identityAuthoritative = false;
  view = combinedView(data, new Set([C, ID("9")]), new Set([C, ID("9")]));
  assert.deepEqual([...view.states.keys()], [A, B], "an unconfirmed group has no hiding state");
  assert.deepEqual(ids(view.visibleGroups), [ID("9"), B], "neither source hides an unconfirmed group");
  assert.deepEqual(view.counts, { session: 0, saved: 1, total: 1 });
});

test("search, reveal and suspension lift both kinds of hiding and keep both kinds of marks", () => {
  const data = savedData();
  const hidden = new Set([B]);
  const expected = { session: 1, saved: 2, total: 3 };
  let view = combinedView(data, hidden);
  assert.deepEqual(ids(view.visibleGroups), []);
  assert.deepEqual(ids(view.suppressedGroups), [C, A, B]);
  assert.deepEqual(view.counts, expected);

  view = combinedView(data, hidden, new Set(), "4319");
  assert.deepEqual(ids(view.visibleGroups), [C], "search shows a matching process hidden by saved choice");
  assert.deepEqual(ids(view.suppressedGroups), []);
  assert.deepEqual(ids(view.markedGroups), [C, A, B], "marks cover the full inventory while searching");
  assert.deepEqual(ids(view.savedHiddenGroups), [C, A]);
  assert.deepEqual(view.counts, expected);
  assert.deepEqual(ids(combinedView(data, hidden, new Set(), "4318").visibleGroups), [B], "search shows a matching session-hidden process");
  assert.deepEqual(ids(combinedView(data, hidden, new Set(), "cache worker").visibleGroups), [C], "search finds a hidden process by its note");
  assert.deepEqual(ids(combinedView(data, hidden, new Set(), "queue").visibleGroups), [B], "search finds a hidden process by its saved name");
  assert.equal(combinedView(data, hidden, new Set(), "no such process").visibleGroups.length, 0);
  assert.equal(combinedView(data, hidden, new Set(), " \t ").visibleGroups.length, 0);

  view = combinedView(data, hidden, new Set(), "", context(), true);
  assert.deepEqual(ids(view.visibleGroups), [C, A, B], "reveal shows both kinds");
  assert.deepEqual(ids(view.suppressedGroups), []);
  assert.deepEqual(view.counts, expected);
  assert.equal(view.states.get(A).effective, "saved-hidden", "reveal changes the list, not the state");

  const vanished = new Set([B, ID("f")]);
  for (const changedContext of [context(START + 2000, true), context(START + data.sources[0].ttlMillis + 1)]) {
    view = combinedView(data, vanished, new Set(), "", changedContext);
    assert.equal(view.suspended, true);
    assert.deepEqual(ids(view.visibleGroups), [C, A, B], "suspension suspends both kinds");
    assert.deepEqual(ids(view.suppressedGroups), []);
    assert.deepEqual(ids(view.markedGroups), [C, A, B]);
    assert.deepEqual(view.counts, { session: 2, saved: 2, total: 4 }, "the suspended session count is the retained set");
    assert.equal(view.states.get(A).effective, "saved-hidden", "the saved choice stays known while it is suspended");
    assert.deepEqual([...view.retainedIds], [B, ID("f")]);
  }
  view = combinedView(data, vanished);
  assert.equal(view.suspended, false);
  assert.deepEqual([...view.retainedIds], [B]);
  assert.deepEqual(view.counts, expected);
});

test("the shown override lasts as long as a hidden choice, whatever the saved choices say meanwhile", () => {
  const data = savedData();
  const shown = new Set([A, ID("f")]);
  let view = combinedView(data, new Set(), shown);
  assert.deepEqual([...view.retainedShownIds], [A], "a fresh complete native observation prunes missing identities");
  assert.deepEqual([...shown], [A, ID("f")], "the caller prunes its own set");
  assert.equal(processVisibility(data, overview(data, "", context()), "", context(), new Set()).retainedShownIds.size, 0);

  for (const changedContext of [context(START + 2000, true), context(START + data.sources[0].ttlMillis + 1)]) {
    assert.deepEqual([...combinedView(data, new Set(), shown, "", changedContext).retainedShownIds], [A, ID("f")], "gaps cannot prune disappeared identities");
  }
  const gap = savedData();
  Object.assign(gap.sources[0], { availability: "partial", complete: false });
  gap.processes = [];
  gap.listeners = [];
  assert.deepEqual([...combinedView(gap, new Set(), shown).retainedShownIds], [A, ID("f")]);

  // No saved choice for the process's program: no names yet, names that could not be used, an entry that is not hidden,
  // and a hidden entry of another program. The override stands and nothing counts for the process.
  const override = new Set([A]);
  for (const [state, names] of [
    ["no names read yet", NO_NAMES],
    ["names of another host", savedNames(data, SAVED, context(), { envelope: { hostId: "another-host" } })],
    ["a store that serves no names", savedNames(data, [], context(), { envelope: { available: false, reason: "malformed", targets: [] } })],
    ["no entry", savedNames(data, [], context())],
    ["a name without a hidden choice", savedNames(data, [{ of: A, name: "Preview" }], context())],
    ["a hidden entry of another program", savedNames(data, [{ of: B, hidden: true }], context())]
  ]) {
    view = combinedView(data, new Set(), override, "", context(), false, names);
    assert.deepEqual([...view.retainedShownIds], [A], state);
    assert.deepEqual(view.states.get(A), hidingState("shown", false, "visible"), state);
    assert.deepEqual([view.counts.session, ids(view.savedHiddenGroups).includes(A)], [0, false], state);
  }
  view = combinedView(data, new Set(), override);
  assert.deepEqual(view.states.get(A), hidingState("shown", true, "visible"), "the kept override still lifts a saved choice that returns");
  assert.deepEqual(ids(view.visibleGroups), [A, B]);

  const silent = savedData();
  silent.listeners = [];
  assert.deepEqual([...combinedView(silent, new Set(), override).retainedShownIds], [A], "an observed identity without a listening group is not vanished");

  // The program restarts under another record ID: the session override was for the process that ended, and the saved
  // choice covers the new one, because it runs the same executable from the same directory.
  const recovered = savedData(5000);
  recovered.processes[0].id = ID("b");
  recovered.listeners[0].processId = ID("b");
  view = combinedView(recovered, new Set(), override, "", context(START + 7000), false, savedNames(recovered, [{ of: ID("b"), hidden: true }], context(START + 7000)));
  assert.equal(view.suspended, false);
  assert.equal(view.retainedShownIds.size, 0);
  assert.deepEqual(view.states.get(ID("b")), hidingState("none", true, "saved-hidden"), "a session choice does not move to the restarted process, and the saved choice covers it");
});

test("an empty section says why it is empty and what it lists", () => {
  const data = validateSnapshot(snapshot());
  const source = id => data.sources.find(source => source.id === id);
  const ctx = context();
  const base = { mode: "fixture", context: ctx, count: 0, shown: 0, searching: false };
  // The five sentences, pinned as literals: observations only, nothing promised.
  assert.deepEqual(SECTION_EXPLANATIONS, {
    projects: "This section lists each DDEV project the registry or the local engine reports, with its directory and the state derived from both by DDEV's rules.",
    routes: "This section lists each Tailscale Serve route with its configured target and the compatible listener candidates the collector supplies.",
    listeners: "This section groups the listeners observed for the current user's processes by confirmed process, with each listener's address and port and the process's working directory; an unconfirmed listener keeps its own row.",
    containers: "This section lists the containers a verified local engine reports, with their reported state, reported health and port configuration.",
    definitions: "This section lists the definition files in the current user's LaunchAgents scope with their declared intervals, calendar entries, RunAtLoad and KeepAlive settings, the caller-context runtime observations and the GUI overrides."
  });
  const ok = id => ({ ...source(id), availability: "ok", complete: true });
  // Each empty section on an ok, complete source: the source's sentence with a stop, then the explanation.
  assert.equal(sectionMessage({ ...base, type: "projects", source: source("ddev") }), `No projects registered. ${SECTION_EXPLANATIONS.projects}`);
  assert.equal(sectionMessage({ ...base, type: "routes", source: source("tailscale") }), `No Serve routes configured. ${SECTION_EXPLANATIONS.routes}`);
  assert.equal(sectionMessage({ ...base, type: "listeners", source: source("native") }), `No listeners observed in synthetic-current-user scope. ${SECTION_EXPLANATIONS.listeners}`);
  assert.equal(sectionMessage({ ...base, type: "containers", source: ok("containers") }), `No containers reported by the verified local engine. ${SECTION_EXPLANATIONS.containers}`);
  assert.equal(sectionMessage({ ...base, type: "definitions", source: ok("launchd-definitions") }),
    `No candidate files observed in the current user's LaunchAgents scope. This does not establish loaded jobs elsewhere. ${SECTION_EXPLANATIONS.definitions}`);
  // A partial source with no rows keeps its own sentence before the explanation.
  assert.equal(sectionMessage({ ...base, type: "containers", source: source("containers") }), `Containers: Some observations may be missing. ${SECTION_EXPLANATIONS.containers}`);
  assert.equal(sectionMessage({ ...base, type: "definitions", source: source("launchd-definitions") }), `Scheduled definitions: Some observations may be missing. ${SECTION_EXPLANATIONS.definitions}`);
  // An ok source without complete coverage, a stale source and an unavailable source with no rows.
  assert.equal(sectionMessage({ ...base, type: "projects", source: { ...source("ddev"), complete: false } }), `DDEV: Coverage unknown; observations may be missing. ${SECTION_EXPLANATIONS.projects}`);
  assert.equal(sectionMessage({ ...base, type: "projects", source: { ...source("ddev"), ttlMillis: 1000 } }), `Last observation (stale): No projects registered. ${SECTION_EXPLANATIONS.projects}`);
  assert.equal(sectionMessage({ ...base, type: "projects", source: { ...source("ddev"), availability: "unavailable" } }), `DDEV is unavailable. ${SECTION_EXPLANATIONS.projects}`);
  // Rows present and the source ok and complete: nothing to say.
  assert.equal(sectionMessage({ ...base, type: "projects", source: source("ddev"), count: 2, shown: 2 }), "");
  // Rows present but the source partial or unavailable: the source sentence alone, no explanation.
  assert.equal(sectionMessage({ ...base, type: "containers", source: source("containers"), count: 2, shown: 2 }), "Containers: Some observations may be missing.");
  assert.equal(sectionMessage({ ...base, type: "projects", source: { ...source("ddev"), availability: "unavailable" }, count: 2, shown: 2 }), "DDEV is unavailable.");
  // A search with no match names the search, never the explanation.
  assert.equal(sectionMessage({ ...base, type: "routes", source: source("tailscale"), count: 1, shown: 0, searching: true }), "No matching routes. Try a different name, port, or directory.");
  assert.equal(sectionMessage({ ...base, type: "listeners", source: source("native"), count: 1, shown: 0, searching: true }), "No matching processes or listeners. Try a different name, port, or directory.");
  assert.equal(sectionMessage({ ...base, type: "definitions", source: source("launchd-definitions"), count: 6, shown: 0, searching: true }),
    "No matching definitions. Try a different label, filename, state, ID, or declaration. Scheduled definitions: Some observations may be missing.");
  assert.equal(sectionMessage({ ...base, type: "containers", source: source("containers"), count: 3, shown: 0, searching: true }),
    "No matching containers. Try a different name, ID, state, or port. Containers: Some observations may be missing.");
  assert.equal(sectionMessage({ ...base, type: "projects", source: source("ddev"), count: 0, shown: 0, searching: true }), "No matching projects. Try a different name, port, or directory. No projects registered.");
  // An unsupported or out-of-scope source still says what the section is for.
  const unsupported = { ...source("ddev"), availability: "unsupported" };
  assert.equal(sectionMessage({ ...base, type: "projects", source: unsupported }), `DDEV: Unsupported. ${SECTION_EXPLANATIONS.projects}`);
  assert.equal(sectionMessage({ ...base, type: "projects", source: unsupported, mode: "live" }), `DDEV is not observed on this system. ${SECTION_EXPLANATIONS.projects}`);
  assert.equal(sectionMessage({ ...base, type: "routes", source: { ...source("tailscale"), availability: "out-of-scope" } }), `Tailscale: Out of scope. ${SECTION_EXPLANATIONS.routes}`);
  assert.equal(sectionMessage({ ...base, type: "routes", source: { ...source("tailscale"), availability: "initializing", observationTime: null } }), `Tailscale: Waiting for the first observation. ${SECTION_EXPLANATIONS.routes}`);
  // An uncertain clock prefixes a known observation, not a missing one.
  assert.equal(sectionMessage({ ...base, type: "projects", source: source("ddev"), context: context(START + 2000, true) }), `Last received: No projects registered. ${SECTION_EXPLANATIONS.projects}`);
  assert.equal(sectionMessage({ ...base, type: "routes", source: { ...source("tailscale"), availability: "initializing", observationTime: null }, context: context(START + 2000, true) }), `Tailscale: Waiting for the first observation. ${SECTION_EXPLANATIONS.routes}`);
});

test("a section message is tinted only when it carries a degraded source's own sentence", () => {
  const data = validateSnapshot(snapshot());
  const source = id => data.sources.find(source => source.id === id);
  const tone = (value, count = 0, ctx = context()) => sectionMessageTone({ source: value, context: ctx, count });
  // Empty on a fresh complete source is nothing wrong: absence is neutral, never green.
  assert.equal(tone(source("ddev")), null);
  assert.equal(tone(source("ddev"), 2), null);
  // Partial, coverage unknown and stale are amber; unavailable is red; a first observation still awaited is amber.
  assert.equal(tone(source("containers"), 2), "attention");
  assert.equal(tone({ ...source("ddev"), complete: false }, 2), "attention");
  assert.equal(tone({ ...source("ddev"), ttlMillis: 1000 }), "attention");
  assert.equal(tone({ ...source("ddev"), availability: "unavailable" }, 2), "bad");
  assert.equal(tone({ ...source("tailscale"), availability: "initializing", observationTime: null }), "unknown");
  // A source that is not observed here is not a problem of this page.
  assert.equal(tone({ ...source("ddev"), availability: "unsupported" }), null);
  assert.equal(tone({ ...source("tailscale"), availability: "out-of-scope" }), null);
  // An unrefreshed page cannot vouch for anything it says about a source, an unavailable one included.
  assert.equal(tone(source("ddev"), 0, context(START + 2000, true)), "unknown");
  assert.equal(tone({ ...source("ddev"), availability: "unavailable" }, 2, context(START + 2000, true)), "unknown");
  // Rows on a complete source whose observation went stale show no message, so there is nothing to tint.
  const stale = { ...source("ddev"), ttlMillis: 1000 };
  assert.equal(sectionMessage({ type: "projects", source: stale, mode: "fixture", context: context(), count: 2, shown: 2, searching: false }), "");
  assert.equal(tone(stale, 2), null);
});

test("trace with prebuilt listenersByID map matches default listener lookup", () => {
  const data = snapshot();
  data.processes.push({ ...data.processes[0], id: ID("6"), pid: 102 });
  data.listeners.push({ ...data.listeners[0], id: ID("7"), processId: ID("6"), address: "0.0.0.0" });
  data.correlations[0].listenerIds.push(ID("7"));
  const validated = validateSnapshot(data);
  const model = overview(validated, "", context());
  const route = model.allRoutes[0];
  const byID = new Map();
  for (const group of model.allGroups) for (const row of group.rows) byID.set(row.id, row);
  assert.deepEqual(trace(validated, route, context(), byID), trace(validated, route, context()));
  assert.deepEqual(trace(validated, route, context(START + 2000, true), byID), trace(validated, route, context(START + 2000, true)));
});
