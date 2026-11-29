import test from "node:test";
import assert from "node:assert/strict";
import {
  FOLDS_KEY, SECTIONS, FOLD_SOURCES, readFolds, writeFolds, effectiveFolds, allFolded, foldAllLabel, toggleFold, setAll, foldSummary, worstSource, foldSource
} from "../static/folds.js";

function fakeStorage(initial = {}) {
  const values = new Map(Object.entries(initial));
  return {
    values,
    getItem: key => values.has(key) ? values.get(key) : null,
    setItem: (key, value) => { values.set(key, String(value)); },
    removeItem: key => { values.delete(key); }
  };
}
const throwing = {
  getItem() { throw new Error("storage refused"); },
  setItem() { throw new Error("storage refused"); },
  removeItem() { throw new Error("storage refused"); }
};
const sorted = set => [...set].sort();
const candidate = (id, availability, freshness = "fresh") => ({ id, availability, complete: true, freshness });

test("the five overview sections are listed in page order", () => {
  assert.deepEqual(SECTIONS, ["projects", "routes", "processes", "containers", "scheduled"]);
});

test("stored folds are read as a set of known section ids", () => {
  const storage = fakeStorage({ [FOLDS_KEY]: JSON.stringify(["scheduled", "routes"]) });
  assert.deepEqual(sorted(readFolds(storage)), ["routes", "scheduled"]);
  assert.deepEqual(sorted(readFolds(() => storage)), ["routes", "scheduled"]);
  assert.deepEqual([...readFolds(fakeStorage())], []);
});

test("invalid JSON, a wrong shape and unknown ids never become folds", () => {
  assert.deepEqual([...readFolds(fakeStorage({ [FOLDS_KEY]: "{not json" }))], []);
  assert.deepEqual([...readFolds(fakeStorage({ [FOLDS_KEY]: "" }))], []);
  for (const shape of [{ routes: true }, "routes", 3, true, null]) {
    assert.deepEqual([...readFolds(fakeStorage({ [FOLDS_KEY]: JSON.stringify(shape) }))], []);
  }
  const mixed = fakeStorage({ [FOLDS_KEY]: JSON.stringify(["routes", "session-history", 4, null, ["projects"], "routes", "__proto__"]) });
  assert.deepEqual([...readFolds(mixed)], ["routes"]);
});

test("a storage that throws reads as no folds and reports a failed write", () => {
  assert.deepEqual([...readFolds(throwing)], []);
  assert.deepEqual([...readFolds(() => { throw new Error("storage denied"); })], []);
  assert.deepEqual([...readFolds(null)], []);
  assert.equal(writeFolds(throwing, new Set(["routes"])), false);
  assert.equal(writeFolds(throwing, new Set()), false);
  assert.equal(writeFolds(() => { throw new Error("storage denied"); }, new Set(["routes"])), false);
  assert.equal(writeFolds(null, new Set(["routes"])), false);
});

test("folds are written in page order under one key and read back", () => {
  const storage = fakeStorage();
  assert.equal(writeFolds(storage, new Set(["scheduled", "unknown-section", "projects"])), true);
  assert.deepEqual([...storage.values.keys()], [FOLDS_KEY]);
  assert.equal(storage.values.get(FOLDS_KEY), JSON.stringify(["projects", "scheduled"]));
  assert.deepEqual([...readFolds(storage)], ["projects", "scheduled"]);
  assert.equal(writeFolds(() => storage, new Set(["routes"])), true);
  assert.deepEqual([...readFolds(storage)], ["routes"]);
});

test("everything expanded leaves no stored preference", () => {
  const storage = fakeStorage({ [FOLDS_KEY]: JSON.stringify(["routes"]) });
  assert.equal(writeFolds(storage, new Set()), true);
  assert.equal(storage.values.has(FOLDS_KEY), false);
  assert.deepEqual([...readFolds(storage)], []);
});

test("folds apply to the overview only", () => {
  const folds = new Set(SECTIONS);
  const none = new Set();
  assert.deepEqual([...effectiveFolds({ folds, view: "overview", query: "", matches: none })], SECTIONS);
  for (const view of SECTIONS) {
    assert.deepEqual([...effectiveFolds({ folds, view, query: "", matches: none })], []);
    assert.deepEqual([...effectiveFolds({ folds, view, query: "node", matches: none })], []);
  }
  assert.deepEqual([...effectiveFolds({ folds: none, view: "overview", query: "", matches: none })], []);
});

test("a search opens the sections with matches and leaves the stored folds alone", () => {
  const folds = new Set(["routes", "processes", "scheduled"]);
  const matches = new Set(["projects", "processes"]);
  assert.deepEqual([...effectiveFolds({ folds, view: "overview", query: "node", matches })], ["routes", "scheduled"]);
  assert.deepEqual(sorted(folds), ["processes", "routes", "scheduled"]);
  // Without a query the match set is every section with rows; the folds hold.
  assert.deepEqual([...effectiveFolds({ folds, view: "overview", query: "", matches })], ["routes", "processes", "scheduled"]);
  assert.deepEqual([...effectiveFolds({ folds, view: "overview", query: "   ", matches })], ["routes", "processes", "scheduled"]);
  assert.deepEqual([...effectiveFolds({ folds, view: "overview", query: "node", matches: new Set() })], ["routes", "processes", "scheduled"]);
  assert.deepEqual([...effectiveFolds({ folds, view: "overview", query: "node", matches: new Set(SECTIONS) })], []);
});

test("the toolbar control collapses until all five sections are folded", () => {
  assert.equal(allFolded(new Set()), false);
  assert.equal(allFolded(new Set(SECTIONS)), true);
  assert.equal(foldAllLabel(new Set()), "Collapse all");
  assert.equal(foldAllLabel(new Set(["projects", "routes", "processes", "containers"])), "Collapse all");
  assert.equal(foldAllLabel(new Set(SECTIONS)), "Expand all");
  assert.equal(foldAllLabel(new Set([...SECTIONS, "unknown-section"])), "Expand all");
});

test("toggling and setting all return new sets", () => {
  const folds = new Set(["routes"]);
  const added = toggleFold(folds, "scheduled");
  assert.notEqual(added, folds);
  assert.deepEqual(sorted(added), ["routes", "scheduled"]);
  const removed = toggleFold(folds, "routes");
  assert.notEqual(removed, folds);
  assert.deepEqual([...removed], []);
  const unknown = toggleFold(folds, "unknown-section");
  assert.notEqual(unknown, folds);
  assert.deepEqual([...unknown], ["routes"]);
  const all = setAll(true);
  assert.notEqual(all, folds);
  assert.deepEqual([...all], SECTIONS);
  const none = setAll(false);
  assert.notEqual(none, all);
  assert.deepEqual([...none], []);
  assert.deepEqual([...all], SECTIONS);
  assert.deepEqual([...folds], ["routes"]);
});

test("the folded summary joins the source state and the non-empty counts", () => {
  assert.equal(foldSummary({ availability: "Complete", freshness: "Fresh", extras: ["3 stopped"] }), "Complete · Fresh · 3 stopped");
  assert.equal(foldSummary({ availability: "Unsupported", freshness: "Unknown", extras: [] }), "Unsupported · Unknown");
  assert.equal(foldSummary({ availability: "Partial", freshness: "Stale" }), "Partial · Stale");
  assert.equal(foldSummary({ availability: "Complete", freshness: "Fresh", extras: ["", "3 stopped", null] }), "Complete · Fresh · 3 stopped");
});

test("every section names its sources, its own first, and Scheduled work its three", () => {
  assert.deepEqual(Object.keys(FOLD_SOURCES), SECTIONS);
  assert.deepEqual(FOLD_SOURCES, {
    projects: ["ddev"], routes: ["tailscale"], processes: ["native"], containers: ["containers"],
    scheduled: ["launchd-definitions", "launchd-runtime", "launchd-disabled"]
  });
});

test("the worst source has the worst availability, from unavailable down to ok", () => {
  const order = ["unavailable", "unsupported", "out-of-scope", "initializing", "partial", "ok"];
  for (let worse = 0; worse < order.length; worse++) {
    for (let better = worse + 1; better < order.length; better++) {
      // The better one has the worse freshness, so availability decides first.
      const first = candidate("first", order[better], "unknown"), second = candidate("second", order[worse], "fresh");
      assert.equal(worstSource([first, second]), second, `${order[worse]} is worse than ${order[better]}`);
      assert.equal(worstSource([second, first]), second, `${order[worse]} is worse than ${order[better]} in either order`);
    }
  }
  const three = [candidate("launchd-definitions", "partial"), candidate("launchd-runtime", "unavailable"), candidate("launchd-disabled", "ok")];
  assert.equal(worstSource(three), three[1], "the candidate itself is returned");
  assert.equal(worstSource([three[0]]), three[0]);
  assert.equal(worstSource([]), null);
});

test("a missing source counts as unavailable", () => {
  const missing = { id: "launchd-runtime", availability: undefined, freshness: "unknown" };
  assert.equal(worstSource([candidate("launchd-definitions", "unsupported", "unknown"), missing]), missing);
  const unavailable = candidate("launchd-definitions", "unavailable", "unknown");
  assert.equal(worstSource([unavailable, missing]), unavailable, "it ties with an unavailable one");
  assert.equal(worstSource([missing, unavailable]), missing);
  const bare = { id: "launchd-disabled" };
  assert.equal(worstSource([candidate("launchd-definitions", "unavailable", "stale"), bare]), bare, "no freshness is unknown");
});

test("equal availability is decided by the worse freshness, then by order", () => {
  for (const [worse, better] of [["unknown", "stale"], ["unknown", "fresh"], ["stale", "fresh"]]) {
    const first = candidate("first", "partial", better), second = candidate("second", "partial", worse);
    assert.equal(worstSource([first, second]), second, `${worse} is worse than ${better}`);
    assert.equal(worstSource([second, first]), second, `${worse} is worse than ${better} in either order`);
  }
  const equal = FOLD_SOURCES.scheduled.map(id => candidate(id, "ok"));
  assert.equal(worstSource(equal), equal[0], "a tie goes to the section's own source");
  const later = [candidate("launchd-definitions", "ok"), candidate("launchd-runtime", "ok", "stale"), candidate("launchd-disabled", "ok", "stale")];
  assert.equal(worstSource(later), later[1], "and among later ones to the earlier");
});

test("an ok source without complete coverage ranks below a complete one and above a partial one", () => {
  const complete = candidate("launchd-definitions", "ok"), incomplete = { ...candidate("launchd-runtime", "ok"), complete: false };
  assert.equal(worstSource([complete, incomplete]), incomplete);
  assert.equal(worstSource([incomplete, complete]), incomplete, "in either order");
  assert.equal(worstSource([{ ...complete, freshness: "unknown" }, incomplete]), incomplete, "also when the complete one has the worse freshness");
  const partial = candidate("launchd-disabled", "partial");
  assert.equal(worstSource([incomplete, partial]), partial, "partial is worse than ok without complete coverage");
  const unset = { id: "launchd-disabled", availability: "ok", freshness: "fresh" };
  assert.equal(worstSource([complete, unset]), unset, "a missing complete flag is not complete");
  const twice = [incomplete, { ...candidate("launchd-disabled", "ok", "stale"), complete: false }];
  assert.equal(worstSource(twice), twice[1], "two incomplete ones fall to freshness");
  assert.equal(worstSource([twice[1], twice[0]]), twice[1]);
  const tie = [incomplete, { ...incomplete, id: "launchd-disabled" }];
  assert.equal(worstSource(tie), tie[0], "then to order");
});

test("a folded heading names the worst source only when it is not the section's own", () => {
  const three = [candidate("launchd-definitions", "partial"), candidate("launchd-runtime", "unavailable"), candidate("launchd-disabled", "ok")];
  assert.deepEqual(foldSource(three), { worst: three[1], named: true });
  const tie = FOLD_SOURCES.scheduled.map(id => candidate(id, "ok"));
  assert.deepEqual(foldSource(tie), { worst: tie[0], named: false });
  const own = [candidate("launchd-definitions", "unavailable", "unknown"), candidate("launchd-runtime", "unavailable"), candidate("launchd-disabled", "ok")];
  assert.deepEqual(foldSource(own), { worst: own[0], named: false }, "the section's own source wins a tie and is not named");
  const single = [candidate("ddev", "partial", "stale")];
  assert.deepEqual(foldSource(single), { worst: single[0], named: false });
  assert.deepEqual(foldSource([]), { worst: null, named: false });
});

test("the folded summary starts with the source name when one is given", () => {
  assert.equal(foldSummary({ source: "Caller runtime", availability: "Unavailable", freshness: "Stale" }), "Caller runtime: Unavailable · Stale");
  assert.equal(foldSummary({ source: "GUI overrides", availability: "Partial", freshness: "Fresh", extras: ["3 stopped"] }), "GUI overrides: Partial · Fresh · 3 stopped");
  for (const source of [undefined, null, ""]) assert.equal(foldSummary({ source, availability: "Partial", freshness: "Stale" }), "Partial · Stale");
});
