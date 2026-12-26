import test from "node:test";
import assert from "node:assert/strict";
import { DataError, definitionCurrent, definitionPresence, recordTone, records, scheduledObservation, validateSnapshot } from "../static/model.js";
import { overview } from "../static/overview-model.js";
import { definition, ID, snapshot, stamp, START } from "./fixtures.mjs";

const context = (extra = {}) => ({ now: START + 1000, receivedAt: stamp(0), uncertain: false, ...extra });
const observe = (data, index = 0, ctx = context()) => scheduledObservation(data.launchdDefinitions[index], data, ctx);
// The two badges of a row: the runtime label and tone, then the On/off state in macOS label and tone, null when there is no second badge.
const badges = (data, index = 0, ctx = context()) => {
  const { status, gui } = observe(data, index, ctx);
  return [status.label, status.tone, gui?.label ?? null, gui?.tone ?? null];
};
const UNKNOWN = ["Status unknown", "unknown", null, null];

test("runtime transport enforces both source scopes, exact fields, identities and tuple invariants", () => {
  const mutations = [
    data => { delete data.launchdRuntime; }, data => { data.launchdDisabled = null; },
    data => { data.launchdRuntime[0].sourceId = "launchd-disabled"; },
    data => { data.launchdDisabled[0].context = "caller"; },
    data => { data.launchdRuntime[0].context = "gui"; },
    data => { data.launchdRuntime[0].listed = false; },
    data => { data.launchdRuntime[0].lastExit = null; },
    data => { data.launchdRuntime[0].pid = 0; },
    data => { data.launchdRuntime[0].lastExit = 2147483648; },
    data => { data.launchdRuntime[0].scopeId = ID("0"); },
    data => { data.launchdRuntime[0].selectionScopeId = "private-directory"; },
    data => { data.launchdRuntime[0].selectionGeneration = 0; },
    data => { data.launchdRuntime[0].uid = 0; },
    data => { data.launchdRuntime[0].label = ""; },
    data => { data.launchdRuntime[1].label = data.launchdRuntime[0].label; },
    data => { data.launchdDisabled[1].label = data.launchdDisabled[0].label; },
    data => { data.launchdDisabled[0].id = data.launchdRuntime[0].id; },
    data => { data.launchdDisabled[0].overrideState = "false"; },
    data => { data.launchdRuntime[0].rawOutput = "private"; },
    data => { data.launchdDisabled[0].path = "private"; },
    data => { data.launchdRuntime = []; data.sources[5].observationScopeId = null; },
    data => { data.launchdDisabled = []; data.sources[6].observationScopeId = null; },
    data => { data.launchdDefinitions = []; data.sources[4].observationScopeId = null; },
    data => { data.sources[0].observationScopeId = ID("0"); }
  ];
  for (const key of Object.keys(snapshot().launchdRuntime[0])) mutations.push(data => { delete data.launchdRuntime[0][key]; });
  for (const key of Object.keys(snapshot().launchdDisabled[0])) mutations.push(data => { delete data.launchdDisabled[0][key]; });
  for (const mutate of mutations) {
    const data = snapshot(); mutate(data);
    assert.throws(() => validateSnapshot(data), DataError, String(mutate));
  }
  const data = snapshot();
  data.launchdRuntime[0] = { ...data.launchdRuntime[0], listed: null, pid: null, lastExit: null };
  data.launchdDisabled[0].overrideState = "unknown";
  assert.equal(validateSnapshot(data), data);
});

test("basenames and empty dictionaries are identifiable without fabricated labels or jobs", () => {
  const data = snapshot();
  const empty = definition(ID("9"), { label: null, fileName: "sample.empty.plist", parseStatus: "empty-dictionary" });
  data.launchdDefinitions = [empty];
  assert.equal(validateSnapshot(data), data);
  assert.equal(records(data, "scheduled")[0].name, "sample.empty.plist");
  assert.match(observe(data).classification, /Empty file; no job/);
  assert.equal(observe(data).runtime.row, null);
  assert.equal(observe(data).disabled.row, null);
  const invalidName = structuredClone(data);
  Object.assign(invalidName.launchdDefinitions[0], { fileName: null, issues: ["definition-filename-invalid"] });
  assert.equal(validateSnapshot(invalidName), invalidName, "filename failure does not turn an empty dictionary into a job");
  for (const fileName of ["../x.plist", "/private/x.plist", "a\\x.plist", "a\0.plist", "x.txt", "é".repeat(125) + ".plist"]) {
    const invalid = structuredClone(data); invalid.launchdDefinitions[0].fileName = fileName;
    assert.throws(() => validateSnapshot(invalid), DataError);
  }
  for (const extra of [{ label: "invented" }, { startInterval: 2 }, { definitionPresent: null }, { issues: ["definition-malformed"] }]) {
    const invalid = structuredClone(data); Object.assign(invalid.launchdDefinitions[0], extra);
    assert.throws(() => validateSnapshot(invalid), DataError);
  }
  data.launchdDefinitions[0] = definition(ID("9"), { label: null, fileName: "<img onerror=x>\u202e.plist", parseStatus: "unparsed", issues: ["definition-malformed"] });
  assert.equal(records(validateSnapshot(data), "scheduled")[0].name, "<img onerror=x>\\u202E.plist");
});

test("current names associate separately with caller runtime and GUI overrides despite unrelated partial definitions", () => {
  const data = snapshot();
  const original = structuredClone(data);
  assert.equal(observe(data).runtime.current, true);
  assert.match(observe(data).loaded, /PID 707 reported by launchctl/);
  assert.match(observe(data).override, /No on\/off setting in macOS/);
  assert.match(observe(data, 1).loaded, /Not listed by launchctl/);
  assert.match(observe(data, 1).override, /Disabled in macOS/);
  assert.match(observe(data, 2).loaded, /Listed by launchctl, no process ID/);
  assert.match(observe(data, 2).lastExit, /Signal 15 \(-15\).*the time is not known/);
  assert.equal(observe(data, 4).runtime.row.id, observe(data).runtime.row.id, "duplicate definitions share only the label fact");
  assert.equal(overview(data, "707", context()).definitions.length, 2);
  assert.equal(overview(data, "disabled in macos", context()).definitions.length, 1);
  assert.deepEqual(data, original);
});

test("partial command results keep positive facts but cannot establish absent rows or missing overrides", () => {
  const data = snapshot();
  for (const index of [5, 6]) Object.assign(data.sources[index], { availability: "partial", complete: false });
  assert.equal(observe(data).runtime.current, true);
  assert.equal(observe(data).disabled.current, false, "missing override is not a positive row");
  assert.equal(observe(data, 1).runtime.current, false, "missing runtime row is not absence in a partial list");
  assert.equal(observe(data, 1).disabled.current, true);
  data.launchdRuntime[0].observedAt = stamp(-1000);
  assert.equal(observe(data).runtime.current, false, "carried positive tuple is dated");
  assert.match(observe(data).runtimeEvidence, /^Last seen: PID 707/);
});

test("generation, scope, TTL and client uncertainty demote each current association without rewriting dated evidence", () => {
  for (const mutate of [
    data => { data.sources[4].observationGeneration++; },
    data => { data.sources[4].availability = "unavailable"; },
    data => { data.sources[5].availability = "unavailable"; },
    data => { data.launchdRuntime[0].observedAt = stamp(-1000); },
    data => { data.launchdDefinitions[0].observedAt = stamp(-1000); }
  ]) {
    const data = snapshot(); mutate(data);
    const result = observe(data);
    assert.equal(result.runtime.current, false);
    assert.match(result.loaded, /^Unknown/);
    assert.match(result.runtimeEvidence, /^Last seen/);
  }
  const data = snapshot();
  for (const ctx of [context({ uncertain: true }), context({ now: START + 90001 })]) {
    assert.equal(observe(data, 0, ctx).runtime.current, false);
    assert.equal(observe(data, 0, ctx).disabled.current, false);
  }
  data.sources[4].observationScopeId = ID("0");
  assert.equal(observe(data).runtime.row, null, "same text cannot bridge a different definition scope");
  assert.equal(observe(data).disabled.row, null);
});

test("independent source failure does not hide the other observation or invent effective enablement", () => {
  const data = snapshot();
  data.sources[5].availability = "unavailable";
  assert.equal(observe(data, 1).runtime.current, false);
  assert.equal(observe(data, 1).disabled.current, true);
  data.sources[5].availability = "ok";
  data.sources[6].availability = "unavailable";
  assert.equal(observe(data, 1).runtime.current, true);
  assert.equal(observe(data, 1).disabled.current, false);
});

test("carried definitions and empty files stay dated in a fresh partial source", () => {
  const data = snapshot(30000), ctx = context({ now: START + 31000, receivedAt: stamp(30000) });
  const source = data.sources[4];
  data.launchdDefinitions[0].observedAt = stamp(0);
  assert.equal(definitionCurrent(data.launchdDefinitions[0], source, ctx), false);
  assert.match(definitionPresence(data.launchdDefinitions[0], source, ctx), /unknown whether it is still there/);
  assert.match(observe(data, 0, ctx).classification, /^Last read:/);
  assert.equal(recordTone(records(data, "scheduled").find(row => row.id === data.launchdDefinitions[0].id), data, ctx), "unknown");
  data.launchdDefinitions = [definition(ID("9"), { label: null, parseStatus: "empty-dictionary", observedAt: stamp(0) })];
  assert.match(observe(data, 0, ctx).caption, /^Last read: Empty file/);
  assert.match(definitionPresence(data.launchdDefinitions[0], source, ctx), /unknown whether it is still there/);
});

test("search retains explicitly dated PID and override evidence after a definitions refresh", () => {
  const data = snapshot();
  data.sources[4].observationGeneration++;
  assert.equal(observe(data).runtime.current, false);
  assert.equal(observe(data, 1).disabled.current, false);
  assert.equal(overview(data, "707", context()).definitions.length, 2);
  assert.equal(overview(data, "disabled in macos", context()).definitions.length, 1);
  assert.match(observe(data, 1).overrideEvidence, /^Last seen:/);
});

test("the runtime badge states the current caller-context report and the GUI badge only a current explicit override", () => {
  const data = validateSnapshot(snapshot());
  const original = structuredClone(data);
  assert.deepEqual(badges(data), ["Running (launchctl)", "ok", null, null], "no explicit override reported: no second badge");
  assert.deepEqual(badges(data, 1), ["Not listed (launchctl)", "off", "macOS: disabled", "off"]);
  assert.deepEqual(badges(data, 2), ["Listed, no process ID", "present", "macOS: enabled", "ok"], "an enabled override is green beside an idle job, and the job's own badge stays grey");
  assert.deepEqual(badges(data, 4), ["Running (launchctl)", "ok", null, null], "a duplicate definition shares the label's report");
  for (const index of [3, 5]) assert.deepEqual(badges(data, index), UNKNOWN, "no label, nothing to associate");
  assert.deepEqual(data, original);
  // The captions and the drawer keep their wording beside the badges.
  assert.equal(observe(data, 1).caption, "Not listed by launchctl · Disabled in macOS (user ID 501)");
  assert.equal(observe(data, 3).caption, "Status unknown · Problems in the job file");
});

test("a disabled On/off state in macOS beside an observed PID stays two badges, and neither a last exit nor a loading default changes them", () => {
  const data = snapshot();
  data.launchdDisabled[0].overrideState = "disabled";
  const both = ["Running (launchctl)", "ok", "macOS: disabled", "off"];
  assert.deepEqual(badges(validateSnapshot(data)), both);
  // The definition's own loading default and a failing last exit decide neither badge.
  data.launchdDefinitions[0].disabled = true;
  data.launchdRuntime[0].lastExit = 78;
  assert.deepEqual(badges(validateSnapshot(data)), both);
  // Listed without a PID is neither running nor disabled, whatever the last exit says.
  data.launchdDisabled[2].overrideState = "not-reported";
  for (const lastExit of [0, -15, 1]) {
    data.launchdRuntime[2].lastExit = lastExit;
    assert.deepEqual(badges(validateSnapshot(data), 2), ["Listed, no process ID", "present", null, null], String(lastExit));
  }
  // The runtime badge never speaks of enablement, scheduling or success.
  for (const index of data.launchdDefinitions.keys()) assert.doesNotMatch(observe(data, index).status.label, /abled|active|schedul|succe|health/i);
});

test("partial runtime and override sources keep their positive badges and leave the rest unknown", () => {
  const data = snapshot();
  for (const index of [5, 6]) Object.assign(data.sources[index], { availability: "partial", complete: false });
  assert.deepEqual(badges(data), ["Running (launchctl)", "ok", null, null], "a listed PID is a positive fact; a missing override is not");
  assert.deepEqual(badges(data, 1), ["Status unknown", "unknown", "macOS: disabled", "off"], "a label missing from a partial list is not Not listed");
  assert.deepEqual(badges(data, 2), ["Listed, no process ID", "present", "macOS: enabled", "ok"]);
});

test("the override detail is green only for a current explicit enabled override and amber once the observation cannot say", () => {
  const data = snapshot();
  const overrides = (ctx = context()) => data.launchdDefinitions.map((_, index) => observe(data, index, ctx).overrideTone);
  // In order: none reported, disabled, enabled, no label to associate, the duplicate of the first, no label.
  assert.deepEqual(overrides(), ["off", "off", "ok", "unknown", "off", "unknown"]);
  // A green override never turns the runtime badge green: effective enablement is not inferred.
  assert.deepEqual([observe(data, 2).status.tone, observe(data, 2).overrideTone], ["present", "ok"]);
  for (const ctx of [context({ uncertain: true }), context({ now: START + 90001 })]) assert.deepEqual(overrides(ctx), Array(6).fill("unknown"));
  // A partial override list keeps an explicit report and cannot establish that none exists.
  Object.assign(data.sources[6], { availability: "partial", complete: false });
  assert.deepEqual(overrides().slice(0, 3), ["unknown", "off", "ok"]);
  data.sources[6].availability = "unavailable";
  assert.deepEqual(overrides().slice(0, 3), ["unknown", "unknown", "unknown"]);
  // An empty file has no job to override: its tone is that of the read, grey now and amber once dated.
  data.launchdDefinitions = [definition(ID("9"), { label: null, parseStatus: "empty-dictionary" })];
  assert.equal(observe(data).overrideTone, "off");
  assert.equal(observe(data, 0, context({ uncertain: true })).overrideTone, "unknown");
});

test("stale, uncertain, mismatched and unavailable evidence shows Status unknown and drops the GUI badge of that source", () => {
  // Every case leaves the definition of sample.calendar without a current association to either source.
  for (const mutate of [
    data => { data.sources[4].observationGeneration++; },
    data => { data.sources[4].availability = "unavailable"; },
    data => { data.sources[4].observationScopeId = ID("0"); },
    data => { data.launchdDefinitions[1].observedAt = stamp(-1000); }
  ]) {
    const data = snapshot(); mutate(data);
    assert.deepEqual(badges(data, 1), UNKNOWN, String(mutate));
  }
  const data = snapshot();
  for (const ctx of [context({ uncertain: true }), context({ now: START + 90001 })]) {
    for (const index of [0, 1, 2]) assert.deepEqual(badges(data, index, ctx), UNKNOWN);
  }
  // One source failing takes its own badge only.
  data.sources[5].availability = "unavailable";
  assert.deepEqual(badges(data, 1), ["Status unknown", "unknown", "macOS: disabled", "off"]);
  data.sources[5].availability = "ok";
  data.sources[6].availability = "unavailable";
  assert.deepEqual(badges(data, 1), ["Not listed (launchctl)", "off", null, null]);
  data.sources[6].availability = "ok";
  // A carried runtime tuple is dated, an undecided one says nothing, and an unknown override is no override badge.
  data.launchdRuntime[0].observedAt = stamp(-1000);
  assert.deepEqual(badges(data), UNKNOWN);
  data.launchdRuntime[2] = { ...data.launchdRuntime[2], listed: null, pid: null, lastExit: null };
  data.launchdDisabled[2].overrideState = "unknown";
  assert.deepEqual(badges(data, 2), UNKNOWN);
});

test("an empty file is no job definition, current or dated, and gains no runtime or GUI badge", () => {
  const data = snapshot();
  data.launchdDefinitions = [definition(ID("9"), { label: null, fileName: "sample.empty.plist", parseStatus: "empty-dictionary" })];
  assert.deepEqual(badges(validateSnapshot(data)), ["No job", "off", null, null]);
  for (const ctx of [context({ uncertain: true }), context({ now: START + 90001 })]) {
    assert.deepEqual(badges(data, 0, ctx), ["Last read: No job", "unknown", null, null]);
  }
  // Carried into a newer partial observation, the read is dated although the source is fresh.
  const later = snapshot(30000);
  later.launchdDefinitions = [definition(ID("9"), { label: null, parseStatus: "empty-dictionary", observedAt: stamp(0) })];
  assert.deepEqual(badges(later, 0, context({ now: START + 31000, receivedAt: stamp(30000) })), ["Last read: No job", "unknown", null, null]);
});

test("search finds a definition by the words its badges show now, in page order", () => {
  const data = snapshot();
  // The overview's own search projection: every caller, the page and the palette alike, reads these matches.
  const found = (query, ctx = context()) => overview(data, query, ctx).definitions.map(row => row.raw.label ?? row.raw.fileName);
  assert.deepEqual(found("running"), ["sample.interval", "sample.interval"]);
  assert.deepEqual(found("  RUNNING (launchc"), ["sample.interval", "sample.interval"]);
  assert.deepEqual(found("macos: disabled"), ["sample.calendar"]);
  assert.deepEqual(found("macos: enabled"), ["sample.conditions"]);
  assert.deepEqual(found("listed, no process id"), ["sample.conditions"]);
  assert.deepEqual(found("not listed (launchctl)"), ["sample.calendar"]);
  assert.deepEqual(found("status unknown"), ["sample.binary.plist", "sample.unreadable.plist"]);
  // Matches of the caption and of a badge are one list without repeats; no query keeps every definition.
  assert.deepEqual(found("launchctl"), ["sample.calendar", "sample.conditions", "sample.interval", "sample.interval"]);
  assert.equal(found("").length, 6);
  assert.deepEqual(found("nothing matches here"), []);
  // The words follow the badge: once the runtime source is stale no row is found as running, while the dated PID stays searchable.
  const stale = context({ now: START + 90001 });
  assert.deepEqual(found("running", stale), []);
  assert.equal(found("status unknown", stale).length, 6);
  assert.equal(found("707", stale).length, 2);
  // A disabled override beside a running PID is found by either badge.
  data.launchdDisabled[0].overrideState = "disabled";
  assert.deepEqual(found("macos: disabled"), ["sample.calendar", "sample.interval", "sample.interval"]);
  assert.deepEqual(found("running"), ["sample.interval", "sample.interval"]);
});

test("exit 78 without a PID, missing or non-executable programs, and missing PATH entries surface clear red and amber states", () => {
  // 1. PID == null && LastExit == 78 -> Failed (exit 78) (red), plain-English caption and Evidence.
  const exitData = snapshot();
  exitData.launchdRuntime[2].lastExit = 78;
  exitData.launchdDisabled[2].overrideState = "not-reported";
  assert.deepEqual(badges(validateSnapshot(exitData), 2), ["Failed (exit 78)", "bad", null, null]);
  const exitObs = observe(exitData, 2);
  assert.match(exitObs.caption, /Exited with code 78 \(configuration or missing program\)/);
  assert.match(exitObs.statusDetail, /Exited with code 78 \(configuration or missing program\)/);
  assert.match(exitObs.lastExit, /78 \(EX_CONFIG: configuration error, missing program or bad permissions\)/);
  assert.equal(exitObs.lastExitTone, "bad");
  assert.equal(overview(exitData, "exit 78", context()).definitions.length, 1);

  // 2. definition-program-missing -> Broken: missing program (red), even when unloaded or idle.
  const missingProg = snapshot();
  missingProg.launchdDefinitions[1].issues = ["definition-program-missing"];
  assert.deepEqual(badges(validateSnapshot(missingProg), 1), ["Broken: missing program", "bad", "macOS: disabled", "off"]);
  const missingProgObs = observe(missingProg, 1);
  assert.match(missingProgObs.caption, /Declared program file does not exist/);
  assert.equal(missingProgObs.classification, "Read; target problem found");
  assert.equal(missingProgObs.issuesTone, "bad");
  // When a non-target plist issue is also present, classification keeps the file-problem wording.
  missingProg.launchdDefinitions[1].issues = ["definition-program-missing", "definition-keep-alive-omitted"];
  assert.equal(observe(missingProg, 1).classification, "Read, with problems in the file");
  // Also red when listed idle without a PID.
  missingProg.launchdDefinitions[2].issues = ["definition-program-missing"];
  assert.deepEqual(badges(validateSnapshot(missingProg), 2), ["Broken: missing program", "bad", "macOS: enabled", "ok"]);

  // 3. definition-program-not-executable -> Broken: program not executable (red).
  const nonExec = snapshot();
  nonExec.launchdDefinitions[1].issues = ["definition-program-not-executable"];
  assert.deepEqual(badges(validateSnapshot(nonExec), 1), ["Broken: program not executable", "bad", "macOS: disabled", "off"]);
  const nonExecObs = observe(nonExec, 1);
  assert.match(nonExecObs.caption, /Declared program is not executable/);
  assert.equal(nonExecObs.issuesTone, "bad");

  // 4. definition-path-missing (when program exists and not failed) -> Warning: missing PATH (amber).
  const missingPath = snapshot();
  missingPath.launchdDefinitions[1].issues = ["definition-path-missing"];
  assert.deepEqual(badges(validateSnapshot(missingPath), 1), ["Warning: missing PATH", "attention", "macOS: disabled", "off"]);
  const missingPathObs = observe(missingPath, 1);
  assert.match(missingPathObs.caption, /Declared PATH has missing folder\(s\)/);
  assert.equal(missingPathObs.issuesTone, "attention");
  // When both program missing and PATH missing occur, red Broken takes precedence while caption retains both.
  missingPath.launchdDefinitions[1].issues = ["definition-program-missing", "definition-path-missing"];
  assert.deepEqual(badges(validateSnapshot(missingPath), 1), ["Broken: missing program", "bad", "macOS: disabled", "off"]);
  assert.match(observe(missingPath, 1).caption, /Declared program file does not exist.*Declared PATH has missing folder\(s\)/);

  // 5. Disabled job in the job file stays clearly distinguished when healthy (not flagged broken).
  const disabledFile = snapshot();
  disabledFile.launchdDefinitions[1].disabled = true;
  disabledFile.launchdDisabled[1].overrideState = "not-reported";
  assert.deepEqual(badges(validateSnapshot(disabledFile), 1), ["Not listed (launchctl)", "off", null, null]);
  assert.match(observe(disabledFile, 1).caption, /Disabled in job file/);

  // 6. Stale or uncertain observations never retain red or amber target/exit-78 verdicts.
  for (const ctx of [context({ uncertain: true }), context({ now: START + 90001 })]) {
    assert.deepEqual(badges(exitData, 2, ctx), UNKNOWN);
    assert.equal(observe(exitData, 2, ctx).lastExitTone, null);
    assert.deepEqual(badges(missingProg, 1, ctx), UNKNOWN);
    assert.equal(observe(missingProg, 1, ctx).issuesTone, "attention");
    assert.deepEqual(badges(missingPath, 1, ctx), UNKNOWN);
  }
});
