import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { SOURCE_NAMES, absolute, validateHistory } from "../static/model.js";
import { HISTORY_SOURCE_IDS } from "../static/history-model.js";
import {
  HISTORY_SEEN_KEY, HISTORY_SEEN_STORED, RETAINED_REASONS, RETAINED_UNAVAILABLE, HISTORY_BASELINE,
  retainedRows, retainedRowText, episodes, historyWindow, historyWindowText, historyToggleLabel, retainedWindowText,
  parseSeen, formatSeen, stripCounts, stripShown, stripText, settleSeen, retainedCount, retainedStatements
} from "../static/history-view.js";

// Synthetic wire entries. Times are seconds after a fixed start.
const LEDGER = "0123456789abcdef0123456789abcdef";
const OTHER = "f".repeat(32);
const at = seconds => new Date(Date.UTC(2026, 9, 2, 12, 0, seconds)).toISOString();
const blank = { entityId: null, label: "", before: null, after: null, reason: null, count: null, collectorInstance: null, bootId: null, observedAt: null, previousObservedAt: null };
const coverageTuple = freshness => ({ availability: "ok", freshness, complete: true, scope: "current-user", version: null });
const marker = (sequence, source, reason, seconds, extra = {}) => ({
  ...blank, sequence, kind: "marker", domain: "source-coverage", source, reason, collectorInstance: "synthetic-instance",
  bootId: reason.startsWith("boot-") ? "synthetic-boot" : null, recordedAt: at(seconds), ...extra
});
const gap = (sequence, source, reason, seconds) => ({
  ...blank, sequence, kind: "observation-gap", domain: "source-coverage", source, label: source, reason, observedAt: at(seconds), recordedAt: at(seconds)
});
const coverage = (sequence, source, seconds) => ({
  ...blank, sequence, kind: "coverage-changed", domain: "source-coverage", source, label: source,
  before: coverageTuple("fresh"), after: coverageTuple("stale"), observedAt: at(seconds), recordedAt: at(seconds)
});
const baseline = (sequence, source, seconds) => ({
  ...blank, sequence, kind: "baseline-established", domain: "source-coverage", source, label: source, observedAt: at(seconds), recordedAt: at(seconds)
});
const change = (sequence, seconds) => ({
  ...blank, sequence, kind: "observed-added", domain: "listener", source: "native", entityId: "a".repeat(64), label: "sample (port 8080)",
  after: { port: 8080, family: "IPv4", protocol: "tcp" }, observedAt: at(seconds), recordedAt: at(seconds)
});
const restart = (first, seconds, reason = "collector-restarted") => HISTORY_SOURCE_IDS.map((source, index) => marker(first + index, source, reason, seconds));
const boot = (first, seconds, reason) => HISTORY_SOURCE_IDS.map((source, index) => marker(first + index, source, reason, seconds));
function view(entries, extra = {}) {
  return {
    hostId: "synthetic-host", mode: "live", available: true, reason: null, ledgerId: LEDGER, sequence: entries.at(-1)?.sequence ?? 0,
    retainedFrom: entries[0]?.sequence ?? null, dropped: 0, entryCount: entries.length, entries, ...extra
  };
}
const unavailable = reason => view([], { available: false, reason, ledgerId: null });
const keys = rows => rows.map(row => row.key);
// A synthetic browser store that records its reads and writes.
function store(saved, overrides = {}) {
  const values = new Map(saved === undefined ? [] : [[HISTORY_SEEN_KEY, saved]]);
  const calls = [];
  const storage = {
    getItem(key) { calls.push(["get", key]); return values.get(key) ?? null; },
    setItem(key, value) { calls.push(["set", key, value]); values.set(key, value); },
    ...overrides
  };
  return { values, calls, storage: () => storage, writes: () => calls.filter(call => call[0] === "set") };
}
const blocked = () => { throw new Error("blocked"); };

test("the synthetic entries of these tests are valid wire entries", () => {
  const entries = [
    ...restart(1, 0), ...boot(5, 5, "boot-changed"), ...boot(9, 5, "boot-recorded"), coverage(13, "native", 10), baseline(14, "native", 10),
    change(15, 20), gap(16, "ddev", "not-fresh", 30), marker(17, "containers", "coverage-churn", 30, { count: 3, previousObservedAt: at(20) })
  ];
  assert.doesNotThrow(() => validateHistory({ historySchemaVersion: "1", truncated: false, ...view(entries) }));
});
test("every reason on the wire has wording, and the browser-only reasons have none", () => {
  const entryReasons = ["invalid-metadata", "engine-changed", "observation-order", "uncertain", "source-changed", "source-not-ready", "not-fresh",
    "record-limit", "port-limit", "unconfirmed-listeners", "observation-gap", "change-limit", "collector-restarted", "boot-changed", "boot-recorded",
    "rules-changed", "ledger-repaired", "ledger-backpressure", "coverage-churn"];
  assert.deepEqual(Object.keys(RETAINED_REASONS).sort(), [...entryReasons].sort());
  const unavailableReasons = ["disabled", "foreign-host", "newer-format", "older-format", "unsafe-file", "oversize", "unreadable", "write-failed"];
  assert.deepEqual(Object.keys(RETAINED_UNAVAILABLE).sort(), [...unavailableReasons].sort());
  for (const wording of [...Object.values(RETAINED_REASONS), ...Object.values(RETAINED_UNAVAILABLE)]) {
    assert.equal(typeof wording, "string");
    assert.ok(wording.length > 0 && !wording.includes(String.fromCharCode(0x2014)));
  }
  assert.ok(Object.isFrozen(RETAINED_REASONS) && Object.isFrozen(RETAINED_UNAVAILABLE));
});

test("a restart's markers share one recordedAt and count as one episode", () => {
  const entries = restart(1, 0);
  const found = episodes(entries);
  assert.equal(found.length, 1);
  assert.deepEqual(found[0].entries.map(entry => entry.source), HISTORY_SOURCE_IDS);
  assert.deepEqual({ key: found[0].key, type: found[0].type, recordedAt: found[0].recordedAt }, { key: 1, type: "gap", recordedAt: at(0) });
});
test("source-coverage entries between gap entries do not split an episode", () => {
  const entries = [
    gap(1, "native", "uncertain", 0), coverage(2, "native", 0), gap(3, "tailscale", "uncertain", 0), coverage(4, "tailscale", 0),
    baseline(5, "native", 5), gap(6, "ddev", "uncertain", 0), marker(7, "containers", "ledger-backpressure", 0)
  ];
  const found = episodes(entries);
  assert.equal(found.length, 1);
  assert.deepEqual(found[0].entries.map(entry => entry.sequence), [1, 3, 6, 7]);
  // The coverage changes and the baseline stay rows of their own, in order.
  assert.deepEqual(keys(retainedRows(entries)), [1, 2, 4, 5]);
});
test("a resource entry between gap entries, or another recordedAt, starts a new episode", () => {
  assert.equal(episodes([gap(1, "native", "not-fresh", 0), change(2, 0), gap(3, "ddev", "not-fresh", 0)]).length, 2);
  const times = episodes([gap(1, "native", "not-fresh", 0), gap(2, "ddev", "not-fresh", 5), gap(3, "tailscale", "not-fresh", 0)]);
  assert.deepEqual(times.map(episode => episode.entries.map(entry => entry.sequence)), [[1, 3], [2]]);
  // recordedAt is compared as the wire string, so a sub-millisecond difference separates two episodes.
  const fine = [gap(1, "native", "not-fresh", 0), gap(2, "ddev", "not-fresh", 0)];
  fine[0].recordedAt = "2026-10-02T12:00:00.123456789Z";
  fine[1].recordedAt = "2026-10-02T12:00:00.123456790Z";
  assert.equal(episodes(fine).length, 2);
});
test("boot-changed markers are their own episode even when recordedAt coincides with the restart", () => {
  const entries = [...restart(1, 0), ...boot(5, 0, "boot-changed")];
  const found = episodes(entries);
  assert.deepEqual(found.map(episode => [episode.type, episode.entries.length]), [["gap", 4], ["boot-changed", 4]]);
});
test("boot-recorded markers are a row but never a gap episode", () => {
  const entries = [...restart(1, 0, "rules-changed"), ...boot(5, 0, "boot-recorded"), baseline(9, "native", 5)];
  assert.deepEqual(episodes(entries).map(episode => episode.type), ["gap"]);
  assert.deepEqual(retainedRows(entries).map(row => [row.key, row.type, row.entries.length]), [[1, "gap", 4], [5, "boot-recorded", 4], [9, null, 1]]);
  assert.deepEqual(episodes(boot(1, 0, "boot-recorded")), []);
});
test("the contract sample groups into its rows and episodes", () => {
  const sample = validateHistory(JSON.parse(readFileSync(new URL("./history-shaped.json", import.meta.url), "utf8")));
  assert.deepEqual(keys(retainedRows(sample.entries)), [3, 5, 6, 7, 8, 9, 10, 12, 13, 14, 15]);
  assert.deepEqual(episodes(sample.entries).map(episode => episode.entries.map(entry => entry.reason)), [["collector-restarted", "collector-restarted"], ["not-fresh", "coverage-churn"]]);
  // The sample's envelope sequence lies beyond its last entry, so a count over it is a lower bound.
  assert.deepEqual(stripCounts(sample, { ledgerId: sample.ledgerId, sequence: 7 }), { changes: 6, gaps: 1, atLeast: true });
});

const rowText = entries => {
  const rows = retainedRows(entries);
  assert.equal(rows.length, 1);
  return retainedRowText(rows[0]);
};
const names = HISTORY_SOURCE_IDS.map(id => SOURCE_NAMES[id]);
test("a single entry is a row with its values, its observation times and the recorded time", () => {
  assert.deepEqual(rowText([change(6, 10)]), {
    gap: false, title: "Now observed · Listener", label: "sample (port 8080)", detail: "TCP · IPv4 · port 8080",
    time: `Native listeners · Source observation: ${absolute(at(10))}. Recorded by the collector: ${absolute(at(10))}.`
  });
  const changed = rowText([{ ...coverage(7, "ddev", 20), previousObservedAt: at(15), recordedAt: at(21) }]);
  assert.equal(changed.title, "Source coverage changed · Source coverage");
  assert.equal(changed.detail, "OK · fresh · complete · scope current-user · version unknown → OK · stale · complete · scope current-user · version unknown");
  assert.equal(changed.time, `DDEV · Source observations: ${absolute(at(15))} → ${absolute(at(20))}. Recorded by the collector: ${absolute(at(21))}.`);
  assert.equal(rowText([baseline(8, "native", 25)]).detail, HISTORY_BASELINE);
  // A label is escaped before it is shown.
  assert.equal(rowText([{ ...change(9, 30), label: "sample\u202E" }]).label, "sample\\u202E");
});
test("a gap row has a line per source: where its gap begins, the suppressed count and the recorded time", () => {
  const content = rowText([
    gap(1, "ddev", "not-fresh", 30), marker(2, "containers", "coverage-churn", 30, { count: 3, previousObservedAt: at(20) }),
    marker(3, "native", "ledger-backpressure", 30, { previousObservedAt: at(10) })
  ]);
  assert.equal(content.gap, true);
  assert.equal(content.title, "Observation gap · Source coverage");
  assert.equal(content.label, "DDEV, Containers, Native listeners");
  assert.equal(content.detail, [RETAINED_REASONS["not-fresh"], RETAINED_REASONS["coverage-churn"], RETAINED_REASONS["ledger-backpressure"]].join(" "));
  // A gap entry keeps its observation; a marker says where its gap begins, with the suppressed count only when it carries one.
  assert.deepEqual(content.time.split("\n"), [
    `DDEV · Source observation: ${absolute(at(30))}.`,
    `Containers · Gap begins: ${absolute(at(20))}. Suppressed entries: 3.`,
    `Native listeners · Gap begins: ${absolute(at(10))}.`,
    `Recorded by the collector: ${absolute(at(30))}.`
  ]);
});
test("a row names each source and each reason once", () => {
  const started = rowText(restart(1, 0));
  assert.equal(started.label, names.join(", "));
  assert.equal(started.detail, RETAINED_REASONS["collector-restarted"]);
  // A restart marker carries no earlier observation, so each source's gap begins at an unknown time.
  assert.deepEqual(started.time.split("\n"), [...names.map(name => `${name} · Gap begins: Unknown.`), `Recorded by the collector: ${absolute(at(0))}.`]);
  const mixed = rowText([
    gap(1, "ddev", "not-fresh", 0), marker(2, "ddev", "coverage-churn", 0, { count: 2, previousObservedAt: at(0) }), gap(3, "native", "not-fresh", 0)
  ]);
  assert.equal(mixed.label, "DDEV, Native listeners");
  assert.equal(mixed.detail, `${RETAINED_REASONS["not-fresh"]} ${RETAINED_REASONS["coverage-churn"]}`);
  assert.equal(mixed.time.split("\n").length, 4);
});
test("boot rows carry only the recorded time", () => {
  const changed = rowText(boot(1, 5, "boot-changed"));
  assert.deepEqual(changed, {
    gap: true, title: "Observation gap · Source coverage", label: names.join(", "), detail: RETAINED_REASONS["boot-changed"],
    time: `Recorded by the collector: ${absolute(at(5))}.`
  });
  const recorded = rowText(boot(1, 5, "boot-recorded"));
  assert.deepEqual(recorded, {
    gap: false, title: "Collector marker · Source coverage", label: names.join(", "), detail: RETAINED_REASONS["boot-recorded"],
    time: `Recorded by the collector: ${absolute(at(5))}.`
  });
  for (const content of [changed, recorded]) assert.doesNotMatch(content.time, /Gap begins|Source observation/);
});

test("the strip counts resource changes and gap episodes beyond the saved value", () => {
  const entries = [
    ...restart(1, 0), baseline(5, "native", 5), change(6, 10), change(7, 15), ...restart(8, 100), ...boot(12, 105, "boot-recorded"),
    baseline(16, "native", 110), change(17, 120), gap(18, "ddev", "not-fresh", 130), coverage(19, "ddev", 130)
  ];
  assert.deepEqual(stripCounts(view(entries), { ledgerId: LEDGER, sequence: 6 }), { changes: 2, gaps: 2, atLeast: false });
  assert.deepEqual(stripCounts(view(entries), { ledgerId: LEDGER, sequence: 19 }), { changes: 0, gaps: 0, atLeast: false });
  assert.equal(stripText({ changes: 3, gaps: 2, atLeast: false }), "Since you last opened AID in this browser: 3 changes, 2 observation gaps; changes during gaps are unknown.");
  assert.equal(stripText({ changes: 1, gaps: 1, atLeast: false }), "Since you last opened AID in this browser: 1 change, 1 observation gap; changes during gaps are unknown.");
  assert.equal(stripText({ changes: 4, gaps: 0, atLeast: false }), "Since you last opened AID in this browser: 4 changes, 0 observation gaps.");
});
test("the strip stays quiet when there is nothing to report", () => {
  assert.equal(stripShown(null), false);
  assert.equal(stripShown({ changes: 0, gaps: 0, atLeast: false }), false);
  // Zero counts that are only a lower bound are still reported.
  assert.equal(stripShown({ changes: 0, gaps: 0, atLeast: true }), true);
  assert.equal(stripShown({ changes: 1, gaps: 0, atLeast: false }), true);
  assert.equal(stripShown({ changes: 0, gaps: 1, atLeast: false }), true);
  // The counts of a view are judged the same way.
  assert.equal(stripShown(stripCounts(view([change(1, 0)]), { ledgerId: LEDGER, sequence: 1 })), false);
  assert.equal(stripShown(stripCounts(view([], { sequence: 60 }), { ledgerId: LEDGER, sequence: 41 })), true);
  assert.equal(stripShown(stripCounts(view([change(1, 0)]), null)), false);
});
test("the strip shows nothing without a saved value, for another ledger or for an unavailable history", () => {
  const held = view([change(1, 0), change(2, 5)]);
  assert.equal(stripCounts(held, null), null);
  assert.equal(stripCounts(held, { ledgerId: OTHER, sequence: 1 }), null);
  assert.equal(stripCounts(held, { ledgerId: LEDGER, sequence: 3 }), null);
  assert.equal(stripCounts(unavailable("disabled"), { ledgerId: LEDGER, sequence: 1 }), null);
  assert.equal(stripCounts(null, { ledgerId: LEDGER, sequence: 1 }), null);
});
test("the counts are a lower bound when newer entries were pruned or the capped tail does not reach the saved value", () => {
  const entries = [change(40, 0), change(41, 5), gap(42, "ddev", "not-fresh", 10)];
  // Pruned: the view starts beyond the entry that followed the saved value.
  assert.deepEqual(stripCounts(view(entries), { ledgerId: LEDGER, sequence: 20 }), { changes: 2, gaps: 1, atLeast: true });
  assert.deepEqual(stripCounts(view(entries), { ledgerId: LEDGER, sequence: 39 }), { changes: 2, gaps: 1, atLeast: false });
  // Capped: the collector holds more than this page, and the held tail starts beyond the saved value.
  const capped = view(entries, { retainedFrom: 10, entryCount: 30 });
  assert.deepEqual(stripCounts(capped, { ledgerId: LEDGER, sequence: 20 }), { changes: 2, gaps: 1, atLeast: true });
  // A capped tail that reaches back to the saved value counts exactly.
  assert.deepEqual(stripCounts(capped, { ledgerId: LEDGER, sequence: 40 }), { changes: 1, gaps: 1, atLeast: false });
  // Paging ended before the envelope sequence, or every entry was pruned.
  assert.equal(stripCounts(view(entries, { sequence: 60 }), { ledgerId: LEDGER, sequence: 41 }).atLeast, true);
  assert.deepEqual(stripCounts(view([], { sequence: 60 }), { ledgerId: LEDGER, sequence: 41 }), { changes: 0, gaps: 0, atLeast: true });
  assert.deepEqual(stripCounts(view([], { sequence: 60 }), { ledgerId: LEDGER, sequence: 60 }), { changes: 0, gaps: 0, atLeast: false });
  assert.equal(stripText({ changes: 2, gaps: 1, atLeast: true }),
    "Since you last opened AID in this browser: at least 2 changes, at least 1 observation gap; changes during gaps are unknown; entries no longer held were not counted.");
  assert.equal(stripText({ changes: 0, gaps: 0, atLeast: true }),
    "Since you last opened AID in this browser: at least 0 changes, at least 0 observation gaps; entries no longer held were not counted.");
});
test("a sequence missing anywhere beyond the saved value makes the counts a lower bound", () => {
  // Age exclusion took 2 and 3 out of the middle: retainedFrom is unchanged and the held tail reaches the envelope sequence.
  const interior = view([change(1, 0), change(4, 5)]);
  assert.deepEqual([interior.retainedFrom, interior.sequence, interior.entryCount], [1, 4, 2]);
  assert.deepEqual(stripCounts(interior, { ledgerId: LEDGER, sequence: 1 }), { changes: 1, gaps: 0, atLeast: true });
  assert.equal(stripText(stripCounts(interior, { ledgerId: LEDGER, sequence: 1 })),
    "Since you last opened AID in this browser: at least 1 change, at least 0 observation gaps; entries no longer held were not counted.");
  // A hole at or below the saved value takes nothing from the counts.
  assert.deepEqual(stripCounts(interior, { ledgerId: LEDGER, sequence: 3 }), { changes: 1, gaps: 0, atLeast: false });
  assert.deepEqual(stripCounts(view([change(1, 0), change(4, 5), change(5, 10)]), { ledgerId: LEDGER, sequence: 4 }), { changes: 1, gaps: 0, atLeast: false });
  // A hole further on, between held entries newer than the saved value, counts as well.
  const later = view([change(1, 0), change(2, 5), change(3, 10), change(6, 15), change(7, 20)]);
  assert.deepEqual(stripCounts(later, { ledgerId: LEDGER, sequence: 2 }), { changes: 3, gaps: 0, atLeast: true });
  // The saved value still advances to the highest held sequence.
  const s = store(`${LEDGER}:1`);
  assert.deepEqual(settleSeen({ view: interior, storage: s.storage }), { counts: { changes: 1, gaps: 0, atLeast: true }, notice: "" });
  assert.equal(s.values.get(HISTORY_SEEN_KEY), `${LEDGER}:4`);
});

test("the saved value is validated with a bounded pattern", () => {
  assert.equal(HISTORY_SEEN_KEY, "aid.history.seen.v1");
  assert.deepEqual(parseSeen(`${LEDGER}:42`), { ledgerId: LEDGER, sequence: 42 });
  assert.deepEqual(parseSeen(`${LEDGER}:0`), { ledgerId: LEDGER, sequence: 0 });
  assert.deepEqual(parseSeen(`${LEDGER}:9007199254740991`), { ledgerId: LEDGER, sequence: Number.MAX_SAFE_INTEGER });
  assert.equal(formatSeen(LEDGER, 42), `${LEDGER}:42`);
  for (const invalid of [
    null, undefined, 42, "", LEDGER, `${LEDGER}:`, `${LEDGER}:-1`, `${LEDGER}:01`, `${LEDGER}:1.5`, `${LEDGER}:1e3`, `${LEDGER}:9007199254740992`,
    `${LEDGER}:12345678901234567`, `${LEDGER}:42\n`, ` ${LEDGER}:42`, `${LEDGER.toUpperCase()}:42`, `${LEDGER.slice(1)}:42`, `${LEDGER}0:42`,
    `${LEDGER}:42:1`, "<img src=x onerror=alert(1)>", `${LEDGER}:${"9".repeat(4000)}`
  ]) assert.equal(parseSeen(invalid), null, String(invalid).slice(0, 60));
});
test("a first visit saves the position and shows nothing", () => {
  const s = store();
  const entries = [...restart(1, 0), change(5, 10)];
  assert.deepEqual(settleSeen({ view: view(entries), storage: s.storage }), { counts: null, notice: "" });
  assert.deepEqual(s.writes(), [["set", HISTORY_SEEN_KEY, `${LEDGER}:5`]]);
});
test("a later visit counts against the saved value, then advances it to the highest held sequence", () => {
  const s = store(`${LEDGER}:5`);
  const entries = [...restart(1, 0), change(5, 10), change(6, 20), ...restart(7, 100)];
  assert.deepEqual(settleSeen({ view: view(entries), storage: s.storage }), { counts: { changes: 1, gaps: 1, atLeast: false }, notice: "" });
  assert.equal(s.values.get(HISTORY_SEEN_KEY), `${LEDGER}:10`);
  // The next login counts since this one.
  assert.deepEqual(settleSeen({ view: view(entries), storage: s.storage }).counts, { changes: 0, gaps: 0, atLeast: false });
  // An unchanged position is not written again.
  assert.equal(s.writes().length, 1);
});
test("the envelope sequence is saved when no entry is held", () => {
  const s = store();
  settleSeen({ view: view([], { sequence: 77 }), storage: s.storage });
  assert.equal(s.values.get(HISTORY_SEEN_KEY), `${LEDGER}:77`);
  const fresh = store();
  settleSeen({ view: view([]), storage: fresh.storage });
  assert.equal(fresh.values.get(HISTORY_SEEN_KEY), `${LEDGER}:0`);
});
test("another ledger, an invalid value or a position beyond the ledger shows nothing and is replaced", () => {
  const entries = [change(1, 0), change(2, 5)];
  for (const saved of [`${OTHER}:1`, "not-a-position", `${LEDGER}:900`]) {
    const s = store(saved);
    assert.deepEqual(settleSeen({ view: view(entries), storage: s.storage }), { counts: null, notice: "" }, saved);
    assert.equal(s.values.get(HISTORY_SEEN_KEY), `${LEDGER}:2`);
  }
});
test("an unavailable history and the storage flag reach no storage", () => {
  const untouched = () => { throw new Error("storage must not be reached"); };
  assert.deepEqual(settleSeen({ view: unavailable("disabled"), storage: untouched }), { counts: null, notice: "" });
  assert.deepEqual(settleSeen({ view: null, storage: untouched }), { counts: null, notice: "" });
  assert.deepEqual(settleSeen({ view: view([change(1, 0)]), storage: untouched, stored: false }), { counts: null, notice: "" });
  assert.equal(HISTORY_SEEN_STORED, true);
});
test("fixture mode never saves the position", () => {
  const fixture = view([change(1, 0), change(2, 5)], { mode: "fixture" });
  // A first visit shows nothing and leaves storage empty.
  const first = store();
  assert.deepEqual(settleSeen({ view: fixture, storage: first.storage }), { counts: null, notice: "" });
  assert.equal(first.values.has(HISTORY_SEEN_KEY), false);
  // A position saved for a real ledger stays as it is while a fixture is shown.
  const live = store(`${OTHER}:9`);
  assert.equal(settleSeen({ view: fixture, storage: live.storage }).counts, null);
  assert.equal(live.values.get(HISTORY_SEEN_KEY), `${OTHER}:9`);
  // A position for the synthetic ledger itself is counted, never advanced.
  const seeded = store(`${LEDGER}:1`);
  assert.deepEqual(settleSeen({ view: fixture, storage: seeded.storage }).counts, { changes: 1, gaps: 0, atLeast: false });
  assert.deepEqual([first.writes(), live.writes(), seeded.writes()], [[], [], []]);
  // Blocked writes go unnoticed in fixture mode, because none is attempted.
  const readOnly = store(`${LEDGER}:1`, { setItem: blocked });
  assert.equal(settleSeen({ view: fixture, storage: readOnly.storage }).notice, "");
});
test("blocked storage leaves the page usable and says what could not be done", () => {
  const entries = [change(1, 0), change(2, 5)];
  const all = store(`${LEDGER}:1`, { getItem: blocked, setItem: blocked });
  const none = settleSeen({ view: view(entries), storage: all.storage });
  assert.equal(none.counts, null);
  assert.match(none.notice, /could not be read/);
  assert.match(none.notice, /could not be saved/);
  const write = store(`${LEDGER}:1`, { setItem: blocked });
  const counted = settleSeen({ view: view(entries), storage: write.storage });
  assert.deepEqual(counted.counts, { changes: 1, gaps: 0, atLeast: false });
  assert.match(counted.notice, /^The last seen history position could not be saved/);
  assert.equal(write.values.get(HISTORY_SEEN_KEY), `${LEDGER}:1`);
  const denied = settleSeen({ view: view(entries), storage: blocked });
  assert.equal(denied.counts, null);
  assert.match(denied.notice, /could not be read.*could not be saved/);
});

const changes = count => Array.from({ length: count }, (_, index) => change(index + 1, index));
test("a list opens with its newest five rows and one Show more draws the rest up to 200", () => {
  const held = view(changes(450));
  const rows = retainedRows(held.entries);
  const opened = historyWindow(rows, false);
  assert.deepEqual([keys(opened.shown), opened.total, opened.more, opened.beyond, opened.toggle], [[450, 449, 448, 447, 446], 450, 195, 250, "more"]);
  const expanded = historyWindow(rows, true);
  assert.deepEqual([expanded.shown.length, expanded.shown[0].key, expanded.shown.at(-1).key], [200, 450, 251]);
  assert.deepEqual([expanded.total, expanded.more, expanded.beyond, expanded.toggle], [450, 0, 250, "less"]);
  // The edges: five rows need no control, a sixth brings it, the 201st row is the first past the cap.
  for (const [count, drawn, more, beyond, toggle] of [[0, 0, 0, 0, null], [5, 5, 0, 0, null], [6, 5, 1, 0, "more"], [200, 5, 195, 0, "more"], [201, 5, 195, 1, "more"]]) {
    const edge = historyWindow(retainedRows(changes(count)), false);
    assert.deepEqual([edge.shown.length, edge.more, edge.beyond, edge.toggle], [drawn, more, beyond, toggle], String(count));
  }
  assert.deepEqual([historyWindow(retainedRows(changes(200)), true).shown.length, historyWindow(retainedRows(changes(201)), true).shown.length], [200, 200]);
  // A choice made while the list was longer shows whatever is left; nothing is kept back.
  const short = historyWindow(retainedRows(changes(3)), true);
  assert.deepEqual([keys(short.shown), short.toggle], [[3, 2, 1], null]);
  // The window bounds what is drawn, not what is held: the rows and the entries the strip and the hints read are untouched.
  assert.deepEqual([rows.length, rows[0].key, held.entries.length], [450, 1, 450]);
  assert.deepEqual(stripCounts(held, { ledgerId: LEDGER, sequence: 0 }), { changes: 450, gaps: 0, atLeast: false });
});
test("five rows can stand for more than five entries, and the count line says so", () => {
  const entries = [
    change(1, 0), change(2, 5), ...restart(3, 10), change(7, 20), ...boot(8, 30, "boot-changed"), change(12, 40),
    gap(13, "ddev", "not-fresh", 50), marker(14, "containers", "coverage-churn", 50, { count: 3, previousObservedAt: at(40) }), change(15, 60)
  ];
  const held = view(entries);
  assert.doesNotThrow(() => validateHistory({ historySchemaVersion: "1", truncated: false, ...held }));
  const opened = historyWindow(retainedRows(entries), false);
  assert.deepEqual(keys(opened.shown), [15, 13, 12, 8, 7]);
  assert.deepEqual(opened.shown.map(row => row.entries.length), [1, 2, 1, 4, 1]);
  assert.deepEqual([opened.total, opened.more, opened.toggle], [8, 3, "more"]);
  assert.equal(retainedWindowText(held, opened), "Rows shown: newest 5 of 8. Entries on this page: 15; the entries of one gap or boot record share a row.");
  assert.equal(historyToggleLabel(opened), "Show more (3 more rows)");
  const expanded = historyWindow(retainedRows(entries), true);
  // The restart's four markers are still one row at the far end of the list.
  assert.deepEqual([keys(expanded.shown), expanded.shown.at(-3).entries.length], [[15, 13, 12, 8, 7, 3, 2, 1], 4]);
  assert.equal(retainedWindowText(held, expanded), "Rows shown: 8 of 8. Entries on this page: 15; the entries of one gap or boot record share a row.");
  assert.equal(historyToggleLabel(expanded), "Show less");
});
test("the count line tells drawn rows from held entries, names the rows past the cap and stays truthful while paging", () => {
  const few = view(changes(2));
  assert.equal(retainedWindowText(few, historyWindow(retainedRows(few.entries), false)), "Rows shown: 2 of 2. Entries on this page: 2.");
  assert.equal(historyToggleLabel(historyWindow(retainedRows(changes(6)), false)), "Show more (1 more row)");
  // The rows past the cap are named before and after Show more: no control draws them.
  const many = view(changes(450));
  const rows = retainedRows(many.entries);
  const beyond = " 250 older rows are beyond this list's limit of 200 rows and not drawn; their entries stay on this page.";
  assert.equal(retainedWindowText(many, historyWindow(rows, false)), `Rows shown: newest 5 of 450. Entries on this page: 450.${beyond}`);
  assert.equal(retainedWindowText(many, historyWindow(rows, true)), `Rows shown: newest 200 of 450. Entries on this page: 450.${beyond}`);
  assert.equal(historyToggleLabel(historyWindow(rows, false)), "Show more (195 more rows)");
  const one = view(changes(201));
  assert.match(retainedWindowText(one, historyWindow(retainedRows(one.entries), true)), / 1 older row is beyond this list's limit of 200 rows and not drawn; their entries stay on this page\.$/);
  // A capped tail that reaches the envelope sequence is the newest part of the collector's view.
  const tail = view(changes(1000).slice(-300), { retainedFrom: 1, entryCount: 1000 });
  assert.equal(retainedWindowText(tail, historyWindow(retainedRows(tail.entries), false)),
    "Rows shown: newest 5 of 300. Entries on this page: 300. 100 older rows are beyond this list's limit of 200 rows and not drawn; their entries stay on this page.");
  // Paging has not reached the envelope sequence: the drawn rows are the latest loaded, not the newest.
  const paging = view(changes(300), { sequence: 900, entryCount: 500 });
  assert.equal(retainedCount(paging), "300 of 500 loaded, newer entries pending");
  assert.match(retainedWindowText(paging, historyWindow(retainedRows(paging.entries), false)), /^Rows shown: latest 5 of 300 loaded so far; newer entries are pending\. Entries on this page: 300\./);
  assert.doesNotMatch(retainedWindowText(paging, historyWindow(retainedRows(paging.entries), true)), /newest/);
  // No rows, no line: an empty, unavailable or absent view counts nothing.
  for (const none of [view([]), unavailable("unreadable"), null]) assert.equal(retainedWindowText(none, historyWindow([], false)), "");
  // The session list has one row per entry and says only what it holds.
  const session = Array.from({ length: 37 }, (_, index) => ({ id: index + 1 }));
  const shown = historyWindow(session, false);
  assert.deepEqual(shown.shown.map(entry => entry.id), [37, 36, 35, 34, 33]);
  assert.equal(historyWindowText(shown, { entries: session.length }), "Rows shown: newest 5 of 37. Entries on this page: 37.");
});
const fmt = value => value.toLocaleString();
test("the disclosure states what this page holds, where it is stored and the dropped count", () => {
  const entries = Array.from({ length: 1000 }, (_, index) => change(3813 + index, index));
  const capped = view(entries, { retainedFrom: 1, entryCount: 4812, dropped: 37 });
  assert.equal(retainedCount(capped), `newest ${fmt(1000)} of ${fmt(4812)}`);
  const statements = retainedStatements(capped);
  assert.match(statements, /^Stored on this Mac in the private state directory: up to about 5,000 entries, 4 MiB and seven days\./);
  assert.ok(statements.includes(`This page holds the newest ${fmt(1000)} of ${fmt(4812)} retained entries.`));
  assert.match(statements, / At least 37 entries were removed by the entry and size limits or discarded at the change limit or under load since this ledger began; entries removed by age are not counted\.$/);
  assert.match(statements, /Entries more than seven days older than the newest entry are hidden at once and deleted within about two hours of the collector running\./);
  const whole = view([change(1, 0)], { dropped: 1 });
  assert.equal(retainedCount(whole), "1 entry");
  assert.doesNotMatch(retainedStatements(whole), /This page holds/);
  assert.match(retainedStatements(whole), /At least 1 entry was removed/);
  // dropped: 0 claims no count of zero, only that none is recorded.
  const zero = retainedStatements(view([change(1, 0)], { dropped: 0 }));
  assert.match(zero, / No removed or discarded entries are recorded for this ledger; the count is a lower bound, because an unclean collector exit loses the running count, and entries removed by age are not counted\.$/);
  assert.doesNotMatch(zero, /At least/);
  assert.equal(retainedCount(view([])), "0 entries");
  assert.equal(retainedCount(unavailable("unreadable")), "unavailable");
  assert.equal(retainedCount(null), "");
  const fixture = retainedStatements(view([], { mode: "fixture" }));
  assert.match(fixture, /^Synthetic fixture data/);
  assert.doesNotMatch(fixture, /Stored on this Mac|hidden at once/);
});
test("a view whose paging has not reached the envelope sequence is loaded so far, not the newest", () => {
  // Five full pages ended a trigger: the page holds 4401 to 9700 of a view that ends at 9900.
  const entries = Array.from({ length: 5300 }, (_, index) => change(4401 + index, index));
  const paging = view(entries, { sequence: 9900, entryCount: 5500 });
  assert.deepEqual([paging.retainedFrom, paging.entries.at(-1).sequence], [4401, 9700]);
  assert.equal(retainedCount(paging), `${fmt(5300)} of ${fmt(5500)} loaded, newer entries pending`);
  const statements = retainedStatements(paging);
  assert.ok(statements.includes(` This page has loaded ${fmt(5300)} of ${fmt(5500)} retained entries; newer entries are pending. `));
  assert.ok(!statements.includes(`newest ${fmt(5300)}`));
  // The next trigger reads the last 200 entries, and the page holds the whole view.
  const whole = view([...entries, ...Array.from({ length: 200 }, (_, index) => change(9701 + index, index))], { entryCount: 5500 });
  assert.equal(retainedCount(whole), `${fmt(5500)} entries`);
  assert.doesNotMatch(retainedStatements(whole), /This page/);
  // A capped tail that ends at the envelope sequence is the newest part of the view.
  const tail = view(entries.slice(-1000), { retainedFrom: 4401, entryCount: 5300 });
  assert.equal(retainedCount(tail), `newest ${fmt(1000)} of ${fmt(5300)}`);
  assert.ok(retainedStatements(tail).includes(` This page holds the newest ${fmt(1000)} of ${fmt(5300)} retained entries. `));
});
