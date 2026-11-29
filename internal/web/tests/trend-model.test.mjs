import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { absolute, validateHistory } from "../static/model.js";
import { HISTORY_SOURCE_IDS, emptyHistory } from "../static/history-model.js";
import { TREND_WORDING, trendIndex, sessionIndex, sessionAdded, trendShown, trendHint, missingSelectionDetail, groupHint } from "../static/trend-model.js";

// Synthetic wire entries. Times are seconds after a fixed start; the browser
// clock of these tests stands ten minutes after it.
const LEDGER = "0123456789abcdef0123456789abcdef";
const at = seconds => new Date(Date.UTC(2026, 9, 2, 12, 0, seconds)).toISOString();
const NOW = Date.parse(at(600));
const [A, B, C, P, R, K] = ["a", "b", "c", "d", "e", "f"].map(letter => letter.repeat(64));
const blank = { entityId: null, label: "", before: null, after: null, reason: null, count: null, collectorInstance: null, bootId: null, observedAt: null, previousObservedAt: null };
// One helper builds every entry: its place, what it is, whom it is about and its observation time.
// The recording time differs from the observation time, so a sentence that quoted the wrong field would fail.
const entry = (sequence, kind, domain, source, entityId, seconds, extra = {}) => ({
  ...blank, sequence, kind, domain, source, entityId, observedAt: seconds === null ? null : at(seconds), recordedAt: at((seconds ?? 0) + 7), ...extra
});
const baseline = (sequence, source, seconds) => entry(sequence, "baseline-established", "source-coverage", source, null, seconds, { label: source });
const gap = (sequence, source, reason, seconds) => entry(sequence, "observation-gap", "source-coverage", source, null, seconds, { label: source, reason });
const marker = (sequence, source, reason, seconds, extra = {}) => entry(sequence, "marker", "source-coverage", source, null, null, {
  reason, collectorInstance: "synthetic-instance", bootId: reason.startsWith("boot-") ? "synthetic-boot" : null, recordedAt: at(seconds), ...extra
});
const markers = (first, reason, seconds) => HISTORY_SOURCE_IDS.map((source, index) => marker(first + index, source, reason, seconds));
const LISTENER = { port: 8080, family: "IPv4", protocol: "tcp" };
const MAPPING = { privatePort: 8080, protocol: "tcp", publicPort: null, bindAddress: null };
const container = (state, ports = []) => ({ state, ports, portCount: ports.length, portsTruncated: false });
const route = funnel => ({ port: 8443, mode: "https", funnel });
const added = (sequence, entityId, seconds, extra = {}) => entry(sequence, "observed-added", "listener", "native", entityId, seconds, { label: "sample (port 8080)", after: LISTENER, ...extra });
const removed = (sequence, entityId, seconds) => entry(sequence, "observed-removed", "listener", "native", entityId, seconds, { label: "sample (port 8080)", before: LISTENER });
const listenerChange = (sequence, seconds) => entry(sequence, "state-changed", "listener", "native", A, seconds, { label: "sample (port 8080)", before: LISTENER, after: { ...LISTENER, family: "IPv6" } });
const projectState = (sequence, seconds, before, after) => entry(sequence, "state-changed", "project", "ddev", P, seconds, { label: "sample-project", before: { state: before }, after: { state: after } });
const routeChange = (sequence, seconds) => entry(sequence, "state-changed", "configured-route", "tailscale", R, seconds, { label: "fixture.example (port 8443)", before: route(false), after: route(true) });
const containerState = (sequence, seconds, before, after) => entry(sequence, "reported-state-changed", "container", "containers", K, seconds, { label: "sample-api", before, after });
const containerPorts = (sequence, seconds, before, after) => entry(sequence, "port-mappings-changed", "container", "containers", K, seconds, { label: "sample-api", before, after });
function view(entries, extra = {}) {
  return {
    hostId: "synthetic-host", mode: "live", available: true, reason: null, ledgerId: LEDGER, sequence: entries.at(-1)?.sequence ?? 0,
    retainedFrom: entries[0]?.sequence ?? null, dropped: 0, entryCount: entries.length, entries, ...extra
  };
}

// Session history as the reducer holds it: entries in the order they were
// appended, a status per source and the next entry id.
const seen = (id, kind, sourceId, entityId, seconds) => ({ id, kind, sourceId, entityId, domain: entityId === null ? "source-coverage" : "listener", detectedAt: at(seconds) });
function sessionState(entries = [], statuses = {}, nextId = entries.length + 1) {
  const sources = Object.fromEntries(HISTORY_SOURCE_IDS.map(id => [id, { status: statuses[id] ?? "tracking" }]));
  return { identity: null, entries, sources, nextId, restartKey: null };
}
const session = (...parts) => sessionIndex(sessionState(...parts));
// Every source is tracking and the session saw nothing: nothing is withheld.
const QUIET = session();

const PROJECT = { source: "ddev", entityId: P, noun: "project" };
const ROUTE = { source: "tailscale", entityId: R, noun: "route" };
const CONTAINER = { source: "containers", entityId: K, noun: "container" };
// The hint of one entity over a view of these entries. A listener of the native source unless a test says otherwise.
const hint = (entries, overrides = {}) => trendHint(trendIndex(view(entries)), {
  source: "native", entityId: A, noun: "listener", sourceObservationTime: at(600), now: NOW, session: QUIET, receivedAt: at(600), ...overrides
});
const missing = (entries, overrides = {}) => missingSelectionDetail(trendIndex(view(entries)), { source: "native", entityId: A, noun: "listener", ...overrides });
const none = detail => ({ text: null, detail, anchor: null });

// The sentences of plan 014, written out here so that a change of wording fails a test.
const GAP_LINE = "Not compared since an observation gap";
const addedDetail = (noun, time) => `The collector recorded this ${noun} as newly observed in its observation at ${absolute(time)}.`;
const changedDetail = (time, values) => `The collector recorded a change in its observation at ${absolute(time)}: ${values}.`;
const ruleTwoDetail = (noun, name, time) => `No change was recorded for this ${noun} since the baseline of ${name} at ${absolute(time)}, so it was in every accepted observation the view covers since then. Comparison starts at the baseline; it may have been present earlier.`;
const ruleThreeDetail = (noun, name) => `${name} is behind an observation gap and no baseline has followed it in the retained view. Nothing is claimed about this ${noun} until a baseline is recorded. Retained changes lists the gap entries.`;
const ruleFourDetail = noun => `No retained entry for this ${noun} in the current view.`;
const removalDetail = noun => `The newest retained entry for this ${noun} is a removal, which the current snapshot does not match. The view and the snapshot are out of step.`;
const withheldSource = name => `This page is not comparing ${name} right now, so it cannot tell whether the retained view is current. Changes this session says why.`;
const WITHHELD_RECENT = "The retained view was received before, or less than three seconds after, a change this page saw. It is read again after the next refresh.";
const missingDetail = noun => `This ${noun} is not in the current snapshot; retained history is not read for it.`;

test("the synthetic entries of these tests are valid wire entries", () => {
  const before = container("running"), after = container("exited", [MAPPING]);
  const entries = [
    ...markers(1, "collector-restarted", 0), ...markers(5, "boot-changed", 5), baseline(9, "native", 10), added(10, A, 20, { previousObservedAt: at(10) }),
    removed(11, A, 30), listenerChange(12, 40), projectState(13, 40, "paused", "unknown"), routeChange(14, 40), containerState(15, 40, before, container(null)),
    containerPorts(16, 40, before, after), gap(17, "ddev", "change-limit", 50),
    marker(18, "containers", "coverage-churn", 50, { count: 3, previousObservedAt: at(40) }), added(19, B, null)
  ];
  assert.doesNotThrow(() => validateHistory({ historySchemaVersion: "1", truncated: false, ...view(entries) }));
});
test("the wording is frozen, free of the em dash and carries the sentences the page quotes", () => {
  assert.ok(Object.isFrozen(TREND_WORDING));
  for (const wording of Object.values(TREND_WORDING)) {
    assert.equal(typeof wording, "string");
    assert.ok(wording.length > 0 && !wording.includes(String.fromCharCode(0x2014)));
  }
  assert.equal(TREND_WORDING.preconditions,
    "Retained history is not read right now: the retained view is unavailable, waiting for the collector, not refreshed, still loading or older than the snapshot. Retained changes shows its state.");
  assert.equal(TREND_WORDING.prefix, "Retained history: ");
  assert.equal(TREND_WORDING.groupPrefix, "Retained history of this process's listeners: ");
});

test("the index holds the newest resource entry per entity and the barrier, baseline and tracking start per source", () => {
  const entries = [
    baseline(1, "native", 0), added(2, A, 10), gap(3, "native", "not-fresh", 20), baseline(4, "native", 30), removed(5, A, 40), added(6, B, 40),
    marker(7, "ddev", "collector-restarted", 50), baseline(8, "tailscale", 60), marker(9, "tailscale", "ledger-backpressure", 70),
    marker(10, "containers", "boot-recorded", 80)
  ];
  const index = trendIndex(view(entries));
  assert.deepEqual([...index.entities.keys()], [`native|${A}`, `native|${B}`]);
  // The maps hold the entry objects themselves.
  assert.equal(index.entities.get(`native|${A}`), entries[4]);
  assert.equal(index.entities.get(`native|${B}`), entries[5]);
  assert.deepEqual([...index.sources.keys()], ["native", "ddev", "tailscale", "containers"]);
  const native = index.sources.get("native");
  assert.deepEqual([native.barrier, native.baseline, native.start], [entries[2], entries[3], entries[3]]);
  assert.equal(native.start, entries[3]);
  // A barrier without a later baseline leaves no tracking start, whether or not an older baseline is held.
  assert.deepEqual(index.sources.get("ddev"), { barrier: entries[6], baseline: null, start: null });
  assert.deepEqual(index.sources.get("tailscale"), { barrier: entries[8], baseline: entries[7], start: null });
  // A source the view names only through a boot marker is present and holds nothing.
  assert.deepEqual(index.sources.get("containers"), { barrier: null, baseline: null, start: null });
  assert.equal(index.states.size, 0);
});
test("no view, or a view without entries, gives empty maps", () => {
  const empty = { entities: new Map(), sources: new Map(), states: new Map() };
  assert.deepEqual(trendIndex(null), empty);
  assert.deepEqual(trendIndex(undefined), empty);
  assert.deepEqual(trendIndex({ available: false }), empty);
  assert.deepEqual(trendIndex(view([])), empty);
});
test("an observation gap and the five barrier markers are barriers; the boot markers are not", () => {
  for (const reason of ["collector-restarted", "rules-changed", "ledger-repaired", "ledger-backpressure", "coverage-churn"]) {
    assert.deepEqual(hint([marker(1, "native", reason, 0)]),
      { text: GAP_LINE, detail: ruleThreeDetail("listener", "Native listeners"), anchor: { sequence: 1, kind: "marker" } }, reason);
  }
  for (const reason of ["not-fresh", "uncertain", "change-limit"]) {
    assert.deepEqual(hint([gap(1, "native", reason, 0)]),
      { text: GAP_LINE, detail: ruleThreeDetail("listener", "Native listeners"), anchor: { sequence: 1, kind: "observation-gap" } }, reason);
  }
  for (const reason of ["boot-changed", "boot-recorded"]) {
    assert.deepEqual(hint([marker(1, "native", reason, 0)]), none(ruleFourDetail("listener")), reason);
  }
});

test("rule 1: an add is newly observed, with the previous observation when the entry carries one", () => {
  const found = hint([baseline(1, "native", 0), added(2, A, 480, { previousObservedAt: at(450) })]);
  assert.deepEqual(found, {
    text: "Newly observed 2m ago",
    detail: `${addedDetail("listener", at(480))} It was not in the previous observation of Native listeners at ${absolute(at(450))}.`,
    anchor: { sequence: 2, kind: "observed-added" }
  });
  // Without an earlier observation time the second sentence is left out.
  assert.equal(hint([baseline(1, "native", 0), added(2, A, 480)]).detail, addedDetail("listener", at(480)));
});
test("rule 1: the age follows the page's granularity and moves with the browser clock", () => {
  for (const [seconds, figure] of [[600, "0s"], [588, "12s"], [480, "2m"], [600 - 5 * 3600, "5h"], [600 - 2 * 86400, "2d"]]) {
    assert.equal(hint([added(1, A, seconds)]).text, `Newly observed ${figure} ago`);
  }
  assert.equal(hint([added(1, A, 480)], { now: NOW + 60000 }).text, "Newly observed 3m ago");
});
test("rule 1: a project state change names the new state, and none when it is unknown", () => {
  assert.deepEqual(hint([baseline(1, "ddev", 0), projectState(2, 480, "paused", "running")], PROJECT), {
    text: "State changed to running 2m ago", detail: changedDetail(at(480), "State: paused → State: running"), anchor: { sequence: 2, kind: "state-changed" }
  });
  assert.deepEqual(hint([baseline(1, "ddev", 0), projectState(2, 480, "running", "unknown")], PROJECT), {
    text: "State changed 2m ago", detail: changedDetail(at(480), "State: running → State: unknown"), anchor: { sequence: 2, kind: "state-changed" }
  });
});
test("rule 1: a container's reported state change names the state, and none when it is null", () => {
  assert.deepEqual(hint([baseline(1, "containers", 0), containerState(2, 480, container("running"), container("exited"))], CONTAINER), {
    text: "Reported state changed to exited 2m ago",
    detail: changedDetail(at(480), "Reported state: running · 0 port mappings → Reported state: exited · 0 port mappings"),
    anchor: { sequence: 2, kind: "reported-state-changed" }
  });
  assert.deepEqual(hint([baseline(1, "containers", 0), containerState(2, 480, container("running"), container(null))], CONTAINER), {
    text: "Reported state changed 2m ago",
    detail: changedDetail(at(480), "Reported state: running · 0 port mappings → Reported state: unknown · 0 port mappings"),
    anchor: { sequence: 2, kind: "reported-state-changed" }
  });
});
test("rule 1: a configured route's change is a change of its settings", () => {
  assert.deepEqual(hint([baseline(1, "tailscale", 0), routeChange(2, 480)], ROUTE), {
    text: "Route settings changed 2m ago", detail: changedDetail(at(480), "https · port 8443 · Tailnet → https · port 8443 · Public (Funnel)"),
    anchor: { sequence: 2, kind: "state-changed" }
  });
});
test("rule 1: a container's port mappings change", () => {
  assert.deepEqual(hint([baseline(1, "containers", 0), containerPorts(2, 480, container("running"), container("running", [MAPPING]))], CONTAINER), {
    text: "Port mappings changed 2m ago",
    detail: changedDetail(at(480), "Reported state: running · 0 port mappings → Reported state: running · 1 port mapping: 8080/TCP · Container port only"),
    anchor: { sequence: 2, kind: "port-mappings-changed" }
  });
});
test("rule 1: any other kind or domain is a change, and the caller's noun never chooses the line", () => {
  assert.deepEqual(hint([baseline(1, "native", 0), listenerChange(2, 480)]), {
    text: "Changed 2m ago", detail: changedDetail(at(480), "TCP · IPv4 · port 8080 → TCP · IPv6 · port 8080"), anchor: { sequence: 2, kind: "state-changed" }
  });
  // A state entry outside the project and route domains, and a reported state outside the container domain.
  const odd = { ...projectState(2, 480, "paused", "running"), kind: "reported-state-changed" };
  assert.equal(hint([odd], PROJECT).text, "Changed 2m ago");
  assert.equal(hint([projectState(2, 480, "paused", "running")], { ...PROJECT, noun: "container" }).text, "State changed to running 2m ago");
});
test("rule 1: a removal as the newest entry gives no hint and says the view and the snapshot are out of step", () => {
  assert.deepEqual(hint([baseline(1, "native", 0), added(2, A, 100), removed(3, A, 480)]), none(removalDetail("listener")));
  assert.deepEqual(hint([baseline(1, "containers", 0), { ...containerState(2, 480, container("running"), null), kind: "observed-removed" }], CONTAINER),
    none("The newest retained entry for this container is a removal, which the current snapshot does not match. The view and the snapshot are out of step."));
});
test("rule 1: a removal and a later add of one id is newly observed", () => {
  const found = hint([baseline(1, "native", 0), removed(2, A, 300), added(3, A, 480)]);
  assert.equal(found.text, "Newly observed 2m ago");
  assert.deepEqual(found.anchor, { sequence: 3, kind: "observed-added" });
});
test("rule 1: the state entry gives the line when a container's state and port entries come from one observation", () => {
  const before = container("running"), after = container("exited", [MAPPING]);
  const values = "Reported state: running · 0 port mappings → Reported state: exited · 1 port mapping: 8080/TCP · Container port only";
  // The newest entry stays the anchor, and the detail shows state and ports on both sides.
  assert.deepEqual(hint([baseline(1, "containers", 0), containerState(2, 480, before, after), containerPorts(3, 480, before, after)], CONTAINER), {
    text: "Reported state changed to exited 2m ago", detail: changedDetail(at(480), values), anchor: { sequence: 3, kind: "port-mappings-changed" }
  });
  assert.deepEqual(hint([baseline(1, "containers", 0), containerPorts(2, 480, before, after), containerState(3, 480, before, after)], CONTAINER), {
    text: "Reported state changed to exited 2m ago", detail: changedDetail(at(480), values), anchor: { sequence: 3, kind: "reported-state-changed" }
  });
  // Entries of two observations are not a pair: the newest gives the line.
  assert.equal(hint([containerState(2, 400, before, container("exited")), containerPorts(3, 480, container("exited"), after)], CONTAINER).text, "Port mappings changed 2m ago");
  // A later entry ends the pair.
  const pair = [containerState(2, 420, before, after), containerPorts(3, 420, before, after)];
  assert.equal(hint([...pair, containerPorts(4, 540, after, container("exited"))], CONTAINER).text, "Port mappings changed 1m ago");
  assert.equal(hint([...pair, containerState(4, 540, after, container("running", [MAPPING]))], CONTAINER).text, "Reported state changed to running 1m ago");
});
test("rule 1: a null entry time or one ahead of the browser's clock gives no hint", () => {
  assert.deepEqual(hint([baseline(1, "native", 0), added(2, A, null)]), none("The entry's observation time is unavailable."));
  assert.deepEqual(hint([baseline(1, "native", 0), added(2, A, 601)]), none("The entry's observation time is ahead of this browser's clock."));
  assert.equal(hint([baseline(1, "native", 0), added(2, A, 600)]).text, "Newly observed 0s ago");
});

test("rule 2: an entity without an entry since the baseline has no recorded change for at least the span", () => {
  assert.deepEqual(hint([baseline(1, "native", 0)], { sourceObservationTime: at(300) }), {
    text: "No recorded change for at least 5m", detail: ruleTwoDetail("listener", "Native listeners", at(0)), anchor: { sequence: 1, kind: "baseline-established" }
  });
  assert.deepEqual(hint([baseline(1, "ddev", 0)], { ...PROJECT, sourceObservationTime: at(300) }), {
    text: "No recorded change for at least 5m", detail: ruleTwoDetail("project", "DDEV", at(0)), anchor: { sequence: 1, kind: "baseline-established" }
  });
  for (const [seconds, figure] of [[12, "12s"], [300, "5m"], [3 * 3600, "3h"], [2 * 86400, "2d"]]) {
    assert.equal(hint([baseline(1, "native", 0)], { sourceObservationTime: at(seconds) }).text, `No recorded change for at least ${figure}`);
  }
  // The browser clock plays no part.
  assert.equal(hint([baseline(1, "native", 0)], { sourceObservationTime: at(300), now: 0 }).text, "No recorded change for at least 5m");
});
test("rule 2: a null time, a span under one second and a negative span", () => {
  const entries = [baseline(1, "native", 100)];
  assert.deepEqual(hint(entries, { sourceObservationTime: null }), none("The observation time of Native listeners is unavailable."));
  assert.deepEqual(hint([baseline(1, "native", null)]), none("The observation time of Native listeners is unavailable."));
  const latest = { text: "Compared since the latest observation only", detail: ruleTwoDetail("listener", "Native listeners", at(100)), anchor: { sequence: 1, kind: "baseline-established" } };
  assert.deepEqual(hint(entries, { sourceObservationTime: at(100) }), latest);
  assert.deepEqual(hint(entries, { sourceObservationTime: "2026-10-02T12:01:40.999Z" }), latest);
  assert.equal(hint(entries, { sourceObservationTime: at(101) }).text, "No recorded change for at least 1s");
  assert.deepEqual(hint(entries, { sourceObservationTime: at(99) }),
    none("The snapshot's observation of Native listeners is older than the baseline in the retained view. The view and the snapshot are out of step."));
});
test("rule 3: every row of a source behind a barrier without a baseline is not compared", () => {
  const entries = [baseline(1, "native", 0), added(2, A, 100), gap(3, "native", "not-fresh", 200)];
  const line = { text: GAP_LINE, detail: ruleThreeDetail("listener", "Native listeners"), anchor: { sequence: 3, kind: "observation-gap" } };
  assert.deepEqual(hint(entries), line);
  assert.deepEqual(hint(entries, { entityId: B }), line);
  // Needs no time.
  assert.deepEqual(hint(entries, { sourceObservationTime: null, now: 0 }), line);
  // A barrier of one source says nothing about another.
  assert.deepEqual(hint(entries, PROJECT), none(ruleFourDetail("project")));
});
test("rule 4: a view that holds nothing for the entity or its source gives no hint", () => {
  assert.deepEqual(hint([]), none("No retained entry for this listener in the current view."));
  assert.deepEqual(hint([baseline(1, "ddev", 0), projectState(2, 480, "paused", "running")]), none(ruleFourDetail("listener")));
  assert.deepEqual(hint([baseline(1, "native", 0)], ROUTE), none("No retained entry for this route in the current view."));
  assert.deepEqual(hint([baseline(1, "native", 0)], CONTAINER), none("No retained entry for this container in the current view."));
});

test("an add older than a barrier gives the gap line, and rule 2 once a baseline follows", () => {
  const entries = [baseline(1, "native", 0), added(2, A, 100), gap(3, "native", "not-fresh", 200)];
  assert.deepEqual(hint(entries), { text: GAP_LINE, detail: ruleThreeDetail("listener", "Native listeners"), anchor: { sequence: 3, kind: "observation-gap" } });
  assert.deepEqual(hint([...entries, baseline(4, "native", 300)]), {
    text: "No recorded change for at least 5m", detail: ruleTwoDetail("listener", "Native listeners", at(300)), anchor: { sequence: 4, kind: "baseline-established" }
  });
});
test("an entry followed by a baseline with no barrier between them in the view gives rule 2 from that baseline", () => {
  assert.deepEqual(hint([added(2, A, 100), baseline(4, "native", 300)]), {
    text: "No recorded change for at least 5m", detail: ruleTwoDetail("listener", "Native listeners", at(300)), anchor: { sequence: 4, kind: "baseline-established" }
  });
});
test("a restart marker, a baseline and then boot-changed markers keep rule 2 and add no gap line", () => {
  const entries = [...markers(1, "collector-restarted", 0), baseline(5, "native", 60), ...markers(6, "boot-changed", 60)];
  assert.deepEqual(hint(entries), {
    text: "No recorded change for at least 9m", detail: ruleTwoDetail("listener", "Native listeners", at(60)), anchor: { sequence: 5, kind: "baseline-established" }
  });
  // A source without a baseline rests on its restart marker, not on the boot marker after it.
  assert.deepEqual(hint(entries, PROJECT), { text: GAP_LINE, detail: ruleThreeDetail("project", "DDEV"), anchor: { sequence: 3, kind: "marker" } });
});
test("a churn marker pair is a barrier until a baseline follows", () => {
  const pair = [marker(1, "containers", "coverage-churn", 0, { previousObservedAt: at(0) }), marker(2, "containers", "coverage-churn", 100, { count: 3 })];
  assert.deepEqual(hint(pair, CONTAINER), { text: GAP_LINE, detail: ruleThreeDetail("container", "Containers"), anchor: { sequence: 2, kind: "marker" } });
  assert.deepEqual(hint([...pair, baseline(3, "containers", 300)], CONTAINER), {
    text: "No recorded change for at least 5m", detail: ruleTwoDetail("container", "Containers", at(300)), anchor: { sequence: 3, kind: "baseline-established" }
  });
});
test("a change-limit gap ends what an older entry can say", () => {
  const entries = [baseline(1, "native", 0), added(2, A, 100), gap(3, "native", "change-limit", 200)];
  assert.deepEqual(hint(entries), { text: GAP_LINE, detail: ruleThreeDetail("listener", "Native listeners"), anchor: { sequence: 3, kind: "observation-gap" } });
  assert.equal(hint([...entries, baseline(4, "native", 300)]).text, "No recorded change for at least 5m");
});
test("coalesced entries a tab still holds before a new restart marker claim nothing across it", () => {
  // The collector coalesced sequences 2 and 5 away; this tab merged them in earlier and keeps them.
  const entries = [baseline(1, "native", 0), added(2, A, 100), added(5, B, 200), ...markers(10, "collector-restarted", 300)];
  const line = { text: GAP_LINE, detail: ruleThreeDetail("listener", "Native listeners"), anchor: { sequence: 10, kind: "marker" } };
  assert.deepEqual(hint(entries), line);
  assert.deepEqual(hint(entries, { entityId: B }), line);
  assert.deepEqual(hint([...entries, baseline(14, "native", 360)]), {
    text: "No recorded change for at least 4m", detail: ruleTwoDetail("listener", "Native listeners", at(360)), anchor: { sequence: 14, kind: "baseline-established" }
  });
});
test("a view cut between a barrier and its baseline, and a view cut above the baseline", () => {
  // The barrier left the view; its baseline is the first held entry.
  const fromBaseline = [baseline(7, "native", 0), added(8, B, 480)];
  assert.deepEqual(hint(fromBaseline), {
    text: "No recorded change for at least 10m", detail: ruleTwoDetail("listener", "Native listeners", at(0)), anchor: { sequence: 7, kind: "baseline-established" }
  });
  assert.equal(hint(fromBaseline, { entityId: B }).text, "Newly observed 2m ago");
  // The baseline left the view too: an entry still gives its line, and a row without one has nothing to rest on.
  const aboveBaseline = [added(8, B, 480)];
  assert.deepEqual(hint(aboveBaseline, { entityId: B }), { text: "Newly observed 2m ago", detail: addedDetail("listener", at(480)), anchor: { sequence: 8, kind: "observed-added" } });
  assert.deepEqual(hint(aboveBaseline), none(ruleFourDetail("listener")));
});
test("order is sequence order, never time order", () => {
  // A wall-clock step put the add's time before the baseline's; the add is still the newer entry.
  assert.equal(hint([baseline(1, "native", 500), added(2, A, 100)]).text, "Newly observed 8m ago");
  // A gap with an earlier time than the entry it follows is still the barrier.
  assert.equal(hint([added(1, A, 500), gap(2, "native", "not-fresh", 100)]).text, GAP_LINE);
  // Of two entries of one entity the higher sequence gives the line.
  const found = hint([projectState(2, 500, "paused", "running"), projectState(3, 100, "running", "paused")], PROJECT);
  assert.equal(found.text, "State changed to paused 8m ago");
  assert.deepEqual(found.anchor, { sequence: 3, kind: "state-changed" });
});

test("each precondition decides whether any row shows a hint", () => {
  const held = view([baseline(1, "native", 0), added(2, A, 10)]);
  const good = { view: held, failed: false, receivedAt: at(600), snapshotReceivedAt: at(600) };
  assert.equal(trendShown(good), true);
  // The page shows an available retained view.
  assert.equal(trendShown({ ...good, view: null }), false);
  assert.equal(trendShown({ ...good, view: view([], { available: false, reason: "disabled", ledgerId: null }) }), false);
  assert.equal(trendShown({ ...good, view: { ...held, available: false } }), false);
  // The last refresh did not fail.
  assert.equal(trendShown({ ...good, failed: true }), false);
  // The held view reaches the envelope sequence, or holds no entries.
  assert.equal(trendShown({ ...good, view: { ...held, sequence: 3 } }), false);
  assert.equal(trendShown({ ...good, view: view([], { sequence: 60 }) }), true);
  assert.equal(trendShown({ ...good, view: view([]) }), true);
  // The history receipt is at most 45 seconds older than the snapshot's; a newer receipt is normal.
  assert.equal(trendShown({ ...good, receivedAt: at(555) }), true);
  assert.equal(trendShown({ ...good, receivedAt: at(555), snapshotReceivedAt: new Date(NOW + 1).toISOString() }), false);
  assert.equal(trendShown({ ...good, receivedAt: at(500) }), false);
  assert.equal(trendShown({ ...good, receivedAt: at(630) }), true);
  assert.equal(trendShown({ ...good, receivedAt: null }), false);
  assert.equal(trendShown({ ...good, snapshotReceivedAt: null }), false);
});

test("the session index of an empty state holds nothing", () => {
  assert.deepEqual(sessionIndex(emptyHistory()), { status: new Map(), baselineAt: new Map(), entityAt: new Map(), evicted: false, oldestAt: null });
});
test("the session index holds each source's status, its newest baseline and each entity's newest resource entry", () => {
  const entries = [
    seen(1, "baseline-established", "native", null, 0), seen(2, "observed-added", "native", A, 10), seen(3, "observation-gap", "native", null, 20),
    seen(4, "baseline-established", "native", null, 30), seen(5, "observed-removed", "native", A, 40), seen(6, "baseline-established", "ddev", null, 50),
    seen(7, "coverage-changed", "ddev", null, 60), seen(8, "state-changed", "ddev", P, 70)
  ];
  assert.deepEqual(sessionIndex(sessionState(entries, { native: "baseline", tailscale: "waiting", containers: "gap" })), {
    status: new Map([["native", "baseline"], ["tailscale", "waiting"], ["ddev", "tracking"], ["containers", "gap"]]),
    baselineAt: new Map([["native", at(30)], ["ddev", at(50)]]), entityAt: new Map([[A, at(40)], [P, at(70)]]), evicted: false, oldestAt: at(0)
  });
});
test("the session index of a state past 200 entries reports the eviction and the oldest held entry", () => {
  const all = Array.from({ length: 250 }, (_, index) => seen(index + 1, "observed-added", "native", A, index));
  const past = sessionIndex(sessionState(all.slice(-200), {}, 251));
  assert.equal(past.evicted, true);
  assert.equal(past.oldestAt, at(50));
  assert.equal(past.entityAt.get(A), at(249));
  // Exactly the limit: nothing was evicted yet.
  const full = sessionIndex(sessionState(all.slice(0, 200), {}, 201));
  assert.equal(full.evicted, false);
  assert.equal(full.oldestAt, at(0));
});

test("withhold (b): a view received less than three seconds after a session entry is not read", () => {
  const entries = [baseline(1, "native", 0)];
  const shown = "No recorded change for at least 10m";
  const since = seconds => session([seen(1, "baseline-established", "native", null, seconds)]);
  assert.deepEqual(hint(entries, { session: since(598) }), none(WITHHELD_RECENT));
  // A receipt before the session entry is inside the margin too.
  assert.deepEqual(hint(entries, { session: since(605) }), none(WITHHELD_RECENT));
  // Three seconds or more is old enough.
  assert.equal(hint(entries, { session: since(597) }).text, shown);
  assert.equal(hint(entries, { session: since(590) }).text, shown);
  // The entity's newest resource entry counts for that entity only.
  const change = session([seen(1, "baseline-established", "native", null, 0), seen(2, "observed-added", "native", A, 599)]);
  assert.deepEqual(hint(entries, { session: change }), none(WITHHELD_RECENT));
  assert.equal(hint(entries, { session: change, entityId: B }).text, shown);
  // A rule 1 line is withheld like a rule 2 line.
  assert.deepEqual(hint([...entries, added(2, A, 480)], { session: change }), none(WITHHELD_RECENT));
  // Another source's baseline does not withhold this one.
  assert.equal(hint(entries, { session: session([seen(1, "baseline-established", "ddev", null, 599)]) }).text, shown);
});
test("withhold (b): evicted session entries count as old enough unless the oldest held entry is inside the margin", () => {
  const entries = [baseline(1, "native", 0), added(2, B, 480)];
  const evicted = seconds => session([seen(300, "coverage-changed", "ddev", null, seconds)], {}, 301);
  // Inside: every rule 1 and rule 2 result is withheld, whatever the entity.
  assert.equal(evicted(598).evicted, true);
  assert.deepEqual(hint(entries, { session: evicted(598) }), none(WITHHELD_RECENT));
  assert.deepEqual(hint(entries, { session: evicted(598), entityId: B }), none(WITHHELD_RECENT));
  // Outside: an evicted entry is at most as new as the oldest held one, so it is old enough.
  assert.equal(hint(entries, { session: evicted(590) }).text, "No recorded change for at least 10m");
  assert.equal(hint(entries, { session: evicted(590), entityId: B }).text, "Newly observed 2m ago");
  // Without an eviction the same entry withholds nothing: it is neither a baseline nor a resource entry.
  assert.equal(hint(entries, { session: session([seen(1, "coverage-changed", "ddev", null, 598)]) }).text, "No recorded change for at least 10m");
});
test("withhold (a): a session source that is not comparing withholds rule 1 and rule 2, never rule 3 or rule 4", () => {
  const tracking = [baseline(1, "native", 0)];
  const sentence = "This page is not comparing Native listeners right now, so it cannot tell whether the retained view is current. Changes this session says why.";
  // A session source in a gap with a view in tracking.
  assert.deepEqual(hint(tracking, { session: session([], { native: "gap" }) }), none(sentence));
  assert.deepEqual(hint(tracking, { session: session([], { native: "waiting" }) }), none(sentence));
  // A source the session history does not hold counts as waiting.
  assert.deepEqual(hint(tracking, { session: sessionIndex(emptyHistory()) }), none(sentence));
  assert.equal(hint(tracking, { session: session([], { native: "baseline" }) }).text, "No recorded change for at least 10m");
  // The same session with a view behind a barrier without a baseline: the rule 3 line, not withheld.
  assert.deepEqual(hint([...tracking, gap(2, "native", "not-fresh", 100)], { session: session([], { native: "gap" }) }),
    { text: GAP_LINE, detail: ruleThreeDetail("listener", "Native listeners"), anchor: { sequence: 2, kind: "observation-gap" } });
  assert.deepEqual(hint([], { session: session([], { native: "gap" }) }), none(ruleFourDetail("listener")));
  // (a) comes before (b), and before the removal and time sentences.
  const both = session([seen(1, "observed-added", "native", A, 599)], { native: "gap" });
  assert.deepEqual(hint(tracking, { session: both }), none(sentence));
  assert.deepEqual(hint([...tracking, added(2, A, null)], { session: both }), none(sentence));
  assert.deepEqual(hint([...tracking, removed(2, A, 480)], { session: both }), none(sentence));
  // Each source is judged by its own session state.
  assert.deepEqual(hint([baseline(1, "ddev", 0)], { ...PROJECT, session: session([], { ddev: "gap" }) }), none(withheldSource("DDEV")));
  assert.equal(hint([baseline(1, "ddev", 0)], { ...PROJECT, session: session([], { native: "gap" }) }).text, "No recorded change for at least 10m");
});
test("withhold (b) covers a removal and the time sentences", () => {
  // The view's newest entry is a removal while the session holds an add inside the margin.
  const entries = [baseline(1, "native", 0), added(2, A, 100), removed(3, A, 480)];
  const recent = session([seen(1, "baseline-established", "native", null, 0), seen(2, "observed-added", "native", A, 599)]);
  assert.deepEqual(hint(entries, { session: recent }), none(WITHHELD_RECENT));
  const old = session([seen(1, "baseline-established", "native", null, 0), seen(2, "observed-added", "native", A, 500)]);
  assert.deepEqual(hint(entries, { session: old }), none(removalDetail("listener")));
  assert.deepEqual(hint([baseline(1, "native", 0), added(2, A, 601)], { session: recent }), none(WITHHELD_RECENT));
  assert.deepEqual(hint([baseline(1, "native", 0)], { session: recent, sourceObservationTime: null }), none(WITHHELD_RECENT));
  // A receipt or a detection time that cannot be read counts as inside the margin; the preconditions stop a null receipt first.
  assert.deepEqual(hint(entries, { session: old, receivedAt: null }), none(WITHHELD_RECENT));
  const unreadable = session([seen(1, "baseline-established", "native", null, 0), { ...seen(2, "observed-added", "native", A, 500), detectedAt: null }]);
  assert.deepEqual(hint(entries, { session: unreadable }), none(WITHHELD_RECENT));
});

test("a selection that left the snapshot quotes a removal newer than the barrier and the baseline and nothing else", () => {
  assert.equal(missing([baseline(1, "native", 0), removed(2, A, 480)]),
    `The collector recorded this listener as no longer observed in its observation at ${absolute(at(480))}.`);
  assert.equal(missing([gap(1, "native", "not-fresh", 0), baseline(2, "native", 10), removed(3, A, 480)]),
    `The collector recorded this listener as no longer observed in its observation at ${absolute(at(480))}.`);
  const unread = "This listener is not in the current snapshot; retained history is not read for it.";
  // A barrier or a baseline newer than the removal, a removal without a time, another newest entry and no entry at all.
  assert.equal(missing([baseline(1, "native", 0), removed(2, A, 480), gap(3, "native", "not-fresh", 500)]), unread);
  assert.equal(missing([removed(2, A, 480), baseline(3, "native", 500)]), unread, "a baseline newer than the removal means the source left tracking in between");
  assert.equal(missing([baseline(1, "native", 0), removed(2, A, null)]), unread);
  assert.equal(missing([baseline(1, "native", 0), removed(2, A, 300), added(3, A, 480)]), unread);
  assert.equal(missing([baseline(1, "native", 0)]), unread);
  assert.equal(missing([]), unread);
  assert.equal(missing([], CONTAINER), missingDetail("container"));
  assert.equal(missing([], PROJECT), missingDetail("project"));
  assert.equal(missing([], ROUTE), missingDetail("route"));
});

// The listeners of one process group in the row's order: id, port and family.
const group = (entries, rows, overrides = {}) => groupHint(rows.map(([entityId, port, family]) => ({ port, family, hint: hint(entries, { entityId, ...overrides }) })));
test("a group whose listeners all have the same text shows that text", () => {
  const entries = [baseline(1, "native", 0), added(2, A, 480), added(3, B, 480)];
  assert.deepEqual(group(entries, [[A, 8080, "IPv4"], [B, 9090, "IPv4"]]), { text: "Newly observed 2m ago", detail: addedDetail("listener", at(480)), port: null });
  // A group of one listener shows its hint as it is.
  assert.deepEqual(group(entries, [[A, 8080, "IPv4"]]), { text: "Newly observed 2m ago", detail: addedDetail("listener", at(480)), port: null });
  // Equal texts with differing details: the detail of the listener with the highest anchor sequence, and still no port.
  const near = [baseline(1, "native", 0), added(2, A, 470), added(3, B, 480)];
  assert.deepEqual(group(near, [[A, 8080, "IPv4"], [B, 9090, "IPv4"]]), { text: "Newly observed 2m ago", detail: addedDetail("listener", at(480)), port: null });
  // Every listener of a source behind a barrier carries the gap line.
  assert.deepEqual(group([gap(1, "native", "not-fresh", 0)], [[A, 8080, "IPv4"], [B, 9090, "IPv4"]]),
    { text: GAP_LINE, detail: ruleThreeDetail("listener", "Native listeners"), port: null });
});
test("an all rule 2 tie shows the shared line without a port", () => {
  assert.deepEqual(group([baseline(1, "native", 0)], [[A, 7070, "IPv4"], [B, 8080, "IPv4"], [C, 9090, "IPv6"]]),
    { text: "No recorded change for at least 10m", detail: ruleTwoDetail("listener", "Native listeners", at(0)), port: null });
});
test("a group with differing texts shows the hint with the highest anchor sequence behind its port", () => {
  const entries = [baseline(1, "native", 0), added(2, A, 480)];
  assert.deepEqual(group(entries, [[B, 9090, "IPv4"], [A, 8080, "IPv4"]]), { text: "Port 8080: Newly observed 2m ago", detail: addedDetail("listener", at(480)), port: 8080 });
  assert.deepEqual(group(entries, [[A, 8080, "IPv4"], [B, 9090, "IPv4"]]), { text: "Port 8080: Newly observed 2m ago", detail: addedDetail("listener", at(480)), port: 8080 });
});
test("a group with one listener without a hint shows another listener's hint behind its port", () => {
  const entries = [baseline(1, "native", 0), removed(2, B, 480)];
  assert.deepEqual(group(entries, [[A, 8080, "IPv4"], [B, 9090, "IPv4"]]),
    { text: "Port 8080: No recorded change for at least 10m", detail: ruleTwoDetail("listener", "Native listeners", at(0)), port: 8080 });
});
test("two listeners on one port carry the family in the prefix", () => {
  const entries = [baseline(1, "native", 0), added(2, B, 480)];
  assert.deepEqual(group(entries, [[A, 8080, "IPv4"], [B, 8080, "IPv6"]]),
    { text: "Port 8080 (IPv6): Newly observed 2m ago", detail: addedDetail("listener", at(480)), port: 8080 });
  // The listener that shares the port needs no hint of its own.
  assert.equal(group([baseline(1, "native", 0), removed(2, B, 480)], [[A, 8080, "IPv4"], [B, 8080, "IPv6"]]).text, "Port 8080 (IPv4): No recorded change for at least 10m");
  // A port only one listener has stays without the family.
  assert.equal(group([baseline(1, "native", 0), added(2, C, 480)], [[A, 8080, "IPv4"], [B, 8080, "IPv6"], [C, 9090, "IPv4"]]).text, "Port 9090: Newly observed 2m ago");
});
test("three listeners with one withheld and two sharing a baseline: the tie goes to the first in the row's order", () => {
  const recent = session([seen(1, "baseline-established", "native", null, 0), seen(2, "observed-added", "native", A, 599)]);
  const rows = [[A, 7070, "IPv4"], [B, 8080, "IPv4"], [C, 9090, "IPv4"]];
  assert.deepEqual(group([baseline(1, "native", 0)], rows, { session: recent }),
    { text: "Port 8080: No recorded change for at least 10m", detail: ruleTwoDetail("listener", "Native listeners", at(0)), port: 8080 });
});
test("a group whose listeners have no hint shows none", () => {
  assert.equal(group([baseline(1, "native", 0), removed(2, A, 480), removed(3, B, 480)], [[A, 8080, "IPv4"], [B, 9090, "IPv4"]]), null);
  assert.equal(group([], [[A, 8080, "IPv4"]]), null);
  assert.equal(groupHint([{ port: 8080, family: "IPv4", hint: null }]), null);
  assert.equal(groupHint([]), null);
});

test("the contract sample gives its lines over the real wire shape", () => {
  const sample = validateHistory(JSON.parse(readFileSync(new URL("./history-shaped.json", import.meta.url), "utf8")));
  const observed = "2026-10-02T12:35:35.123456789Z", earlier = "2026-10-02T12:35:05.123456789Z";
  const receipt = "2026-10-02T12:40:35.000Z";
  const ids = Object.fromEntries(["2", "3", "4", "a", "b", "c"].map(digit => [digit, digit.repeat(64)]));
  const ask = (index, source, entityId, noun) => trendHint(index, {
    source, entityId, noun, sourceObservationTime: "2026-10-02T12:40:05.123456789Z", now: Date.parse("2026-10-02T12:40:35.123Z"), session: QUIET, receivedAt: receipt
  });
  // The sample's envelope sequence lies beyond its last entry, so its paging has not ended and no row shows a hint.
  assert.equal(trendShown({ view: sample, failed: false, receivedAt: receipt, snapshotReceivedAt: receipt }), false);
  const whole = trendIndex(sample);
  assert.deepEqual(ask(whole, "native", ids["2"], "listener"), {
    text: "Newly observed 5m ago",
    detail: `The collector recorded this listener as newly observed in its observation at ${absolute(observed)}. It was not in the previous observation of Native listeners at ${absolute(earlier)}.`,
    anchor: { sequence: 8, kind: "observed-added" }
  });
  assert.deepEqual(ask(whole, "native", A, "listener"), {
    text: "No recorded change for at least 5m", detail: ruleTwoDetail("listener", "Native listeners", earlier), anchor: { sequence: 7, kind: "baseline-established" }
  });
  // The project's entry lies behind the DDEV gap, and every container behind the churn marker.
  assert.deepEqual(ask(whole, "ddev", ids["3"], "project"), { text: GAP_LINE, detail: ruleThreeDetail("project", "DDEV"), anchor: { sequence: 15, kind: "observation-gap" } });
  assert.deepEqual(ask(whole, "containers", ids.a, "container"), { text: GAP_LINE, detail: ruleThreeDetail("container", "Containers"), anchor: { sequence: 16, kind: "marker" } });
  // The sample is a shape fixture, not a ledger the collector could write: its route change follows a
  // restart marker with no Tailscale baseline between them, and the line follows from rule 1's conditions alone.
  assert.deepEqual(ask(whole, "tailscale", ids["4"], "route"), {
    text: "Route settings changed 5m ago", detail: changedDetail(observed, "https · port 8443 · Tailnet → https · port 8443 · Public (Funnel)"),
    anchor: { sequence: 10, kind: "state-changed" }
  });
  assert.equal(missingSelectionDetail(whole, { source: "containers", entityId: ids.c, noun: "container" }), missingDetail("container"));
  // The same entries before the gap and the churn marker, held up to the envelope sequence.
  const cut = { ...sample, sequence: 14, entries: sample.entries.filter(item => item.sequence <= 14) };
  assert.equal(trendShown({ view: cut, failed: false, receivedAt: receipt, snapshotReceivedAt: receipt }), true);
  const before = trendIndex(cut);
  assert.equal(ask(before, "ddev", ids["3"], "project").text, "State changed to running 5m ago");
  const ports = ask(before, "containers", ids.a, "container");
  assert.equal(ports.text, "Port mappings changed 5m ago");
  assert.deepEqual(ports.anchor, { sequence: 12, kind: "port-mappings-changed" });
  assert.deepEqual(ask(before, "containers", ids.b, "container"), {
    text: "Reported state changed to exited 5m ago",
    detail: changedDetail(observed, "Reported state: running · 0 port mappings → Reported state: exited · 0 port mappings"),
    anchor: { sequence: 13, kind: "reported-state-changed" }
  });
  assert.deepEqual(ask(before, "containers", ids.c, "container"), none(removalDetail("container")));
  assert.equal(missingSelectionDetail(before, { source: "containers", entityId: ids.c, noun: "container" }),
    `The collector recorded this container as no longer observed in its observation at ${absolute(observed)}.`);
});

test("the state-and-port pairing applies to containers only", () => {
  // The wire validator admits these kinds on containers alone; the model does not lean on it.
  const state = entry(2, "reported-state-changed", "listener", "native", A, 480, { label: "sample (port 8080)", before: LISTENER, after: { ...LISTENER, family: "IPv6" } });
  const ports = entry(3, "port-mappings-changed", "listener", "native", A, 480, { label: "sample (port 8080)", before: LISTENER, after: LISTENER });
  assert.equal(hint([baseline(1, "native", 0), state, ports]).text, "Port mappings changed 2m ago");
  assert.equal(hint([baseline(1, "native", 0), containerState(2, 480, container("running", [MAPPING]), container("exited", [MAPPING])), containerPorts(3, 480, container("exited", [MAPPING]), container("exited"))], CONTAINER).text,
    "Reported state changed to exited 2m ago");
});

test("a session update added an entry a hint rests on when the next state holds a baseline or resource entry the previous one did not", () => {
  const first = sessionState([seen(1, "baseline-established", "native", null, 0)]);
  const same = { ...first, entries: [...first.entries] };
  assert.equal(sessionAdded(first, same), false, "the same entry objects again");
  const grown = { ...first, entries: [...first.entries, seen(2, "observed-added", "native", A, 5)] };
  assert.equal(sessionAdded(first, grown), true, "a resource entry");
  assert.equal(sessionAdded(sessionState(), first), true, "a baseline");
  const coverage = { ...first, entries: [...first.entries, seen(2, "coverage-changed", "native", null, 5), seen(3, "observation-gap", "native", null, 6)] };
  assert.equal(sessionAdded(first, coverage), false, "coverage and gap entries alone");
  const reset = sessionState([seen(1, "baseline-established", "native", null, 9)]);
  assert.equal(sessionAdded(first, reset), true, "new objects after an identity reset");
  assert.equal(sessionAdded(emptyHistory(), emptyHistory()), false);
  assert.equal(sessionAdded(null, grown), true);
  // Logout empties the state; nothing was added.
  assert.equal(sessionAdded(first, emptyHistory()), false);
  assert.equal(sessionAdded(first, null), false);
});
