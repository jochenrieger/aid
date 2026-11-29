import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import {
  NAME_KINDS, NOTE_BYTES, TARGET_REASONS, listedProcesses, nameWriteOutcome, openNameForm, projectNames, reassociationTargets, settleNameForm,
  validateName, validateNames, validateNote, validateSettings
} from "../static/names-model.js";
import {
  HIDE_BY_DEFAULT, NAME_KIND_LABELS, NOTE_PROBLEMS, PROCESS_CHANGED, PROCESS_HELD, PROCESS_TARGET_REASONS, PROCESS_UNDESCRIBED, PROCESS_UNVERIFIED, SETTINGS_EMPTY, UNNAMED_PROCESS,
  divergedText, goneNameText, managerEmptyText, managerIntroText, managerRows, nameEditing, nameOutcomeText, processNoteTitle, programName,
  resolutionText, scopeCountText, scopeLine, scopeText, settingsProblemText, targetChoices
} from "../static/names-view.js";
import { SCHEDULED_TARGET_REASONS } from "../static/scheduled-aliases.js";
import { ROUTE_TARGET_REASONS } from "../static/route-names.js";
import { overview } from "../static/overview-model.js";
import { paletteResults } from "../static/palette-model.js";
import { processVisibility } from "../static/overview-model.js";
import { DataError } from "../static/model.js";
import { ID, snapshot, stamp, START, unconfirmedSnapshot } from "./fixtures.mjs";

// Authored envelopes in the service's shape. No name, note, path, key or
// binding comes from a host: the one process of the fixture snapshot runs
// /fixture/tools/server from /fixture/project.
const HEX = character => character.repeat(64);
const NAME = number => number.toString(16).padStart(32, "0");
const SERVER = "/fixture/tools/server", PROJECT = "/fixture/project";
const context = (extra = {}) => ({ now: START + 1000, receivedAt: stamp(0), uncertain: false, ...extra });
const proofOf = process => ({ id: process.id, executablePath: process.executablePath, cwd: process.cwd });
// The descriptor of a process: every process of one program shares the key and the binding.
const keyOf = proof => (proof.executablePath === SERVER && proof.cwd === PROJECT ? [HEX("1"), HEX("2")] : [HEX("3"), HEX("4")]);
const target = (proof, extra = {}) => ({ kind: "process", recordId: proof.id, nameable: true, reason: null, current: true, key: keyOf(proof)[0], binding: keyOf(proof)[1], nameId: null, record: proof, ...extra });
const refused = (recordId, reason) => ({ kind: "process", recordId, nameable: false, reason, current: true, key: null, binding: null, nameId: null, record: null });
const settings = (number, name, note, extra = {}) => ({
  nameId: NAME(number), kind: "process", name, note, hidden: false, revision: number, savedAt: stamp(0), resolution: "not-present", evidence: "current", record: null, candidateIds: [], ...extra
});
const matched = (number, name, note, record, extra = {}) => settings(number, name, note, { resolution: "matched", record, ...extra });
const envelope = (names = [], targets = [], extra = {}) => ({
  namesSchemaVersion: "2", hostId: "synthetic-host", mode: "fixture", available: true, reason: null, persistent: false,
  revision: Math.max(0, ...names.map(row => row.revision)), resolvedAgainst: { collectorInstance: "synthetic-instance", generation: 1 },
  names, targets, targetsTruncated: false, ...extra
});
const held = (view, extra = {}) => ({ view, problem: null, pending: false, busy: false, receivedAt: stamp(0), ...extra });
const project = (view, data, ctx = context(), extra = {}) => projectNames(held(validateNames(view), extra), data, ctx);
// Adds a confirmed process with one listener to a fixture snapshot. listen false leaves it without a listener.
function addProcess(data, character, extra = {}, listen = true) {
  const process = { ...data.processes[0], id: ID(character), pid: 200 + data.processes.length, ...extra };
  data.processes.push(process);
  if (listen) data.listeners.push({ ...data.listeners[0], id: ID(character).slice(0, 63) + "f", processId: process.id, port: 5000 + data.processes.length });
  return process;
}
// The fixture snapshot with its one process named: the entry is matched and the process carries it.
function named(name = "VPN client", note = "Carries the old product name") {
  const data = snapshot();
  const [process] = data.processes;
  const view = envelope([matched(1, name, note, proofOf(process))], [target(proofOf(process), { nameId: NAME(1) })]);
  return { data, process, view };
}
const groups = (data, names, query = "") => overview(data, query, context(), null, null, names.process);
const group = (data, names, id) => groups(data, names).allGroups.find(candidate => candidate.id === id);

test("a note follows the shared vectors of a name, with its own bound and an empty note that is no refusal", () => {
  const file = JSON.parse(readFileSync(new URL("../../names/testdata/name-vectors.json", import.meta.url), "utf8"));
  assert.equal(file.noteMaxBytes, NOTE_BYTES);
  const input = vector => vector.input ?? vector.repeat.unit.repeat(vector.repeat.count);
  let characters = 0;
  for (const vector of file.vectors) {
    const checked = validateNote(input(vector));
    if (vector.accepted) assert.deepEqual(checked, { note: validateName(input(vector)).name, problem: null }, vector.case);
    else if (vector.reason === "characters") { characters++; assert.deepEqual(checked, { note: null, problem: "characters" }, vector.case); }
    else if (vector.reason === "empty") assert.deepEqual(checked, { note: "", problem: null }, vector.case);
    // One byte over the name's bound is well inside the note's.
    else assert.equal(checked.problem, null, vector.case);
  }
  assert.ok(characters >= 10);
  assert.ok(file.noteVectors.length > 0);
  for (const vector of file.noteVectors) {
    const checked = validateNote(input(vector));
    if (vector.accepted) assert.deepEqual(checked, { note: vector.name ?? input(vector), problem: null }, vector.case);
    else assert.deepEqual(checked, { note: null, problem: vector.reason }, vector.case);
  }
  // Text that has no UTF-8 form cannot be written into a JSON vector: a lone surrogate is refused in the page.
  for (const lone of [String.fromCharCode(0xd800), `a${String.fromCharCode(0xdfff)}b`, null, 7, {}]) assert.deepEqual(validateNote(lone), { note: null, problem: "characters" });
  // Markup is kept as typed, and so are quotes.
  assert.deepEqual(validateNote(" <b>bold</b> & \"quoted\" "), { note: "<b>bold</b> & \"quoted\"", problem: null });
});

test("the settings of a program are a name, a note and a hidden choice, and a form with none of them is not a save", () => {
  const refusal = (field, problem) => ({ name: null, note: null, hidden: null, field, problem });
  assert.deepEqual(validateSettings("  VPN client ", " old product name "), { name: "VPN client", note: "old product name", hidden: false, field: null, problem: null });
  assert.deepEqual(validateSettings("VPN client", ""), { name: "VPN client", note: "", hidden: false, field: null, problem: null });
  assert.deepEqual(validateSettings(" ", "only a note"), { name: "", note: "only a note", hidden: false, field: null, problem: null });
  for (const [name, note] of [["", ""], [" \t", "\u00a0 "]]) assert.deepEqual(validateSettings(name, note), refusal(null, "empty"));
  assert.deepEqual(validateSettings("a".repeat(121), "note"), refusal("name", "too-long"));
  assert.deepEqual(validateSettings("a\u202eb", "note"), refusal("name", "characters"));
  assert.deepEqual(validateSettings("name", "a".repeat(241)), refusal("note", "too-long"));
  assert.deepEqual(validateSettings("", "two\nlines"), refusal("note", "characters"));
  assert.deepEqual(validateSettings("name", "a\u200db"), refusal("note", "characters"));
  // The hidden choice alone is settings, and it stands beside a name and a note.
  assert.deepEqual(validateSettings("", " ", true), { name: "", note: "", hidden: true, field: null, problem: null });
  assert.deepEqual(validateSettings(" VPN client", "note ", true), { name: "VPN client", note: "note", hidden: true, field: null, problem: null });
  assert.deepEqual(validateSettings("", "", false), refusal(null, "empty"));
  // Only the boolean true is the choice: no text, number or object ticks it.
  for (const loose of ["true", 1, {}, null, undefined]) assert.deepEqual(validateSettings("", "", loose), refusal(null, "empty"), String(loose));
  // A refused text is refused whatever the choice.
  assert.deepEqual(validateSettings("a\u202eb", "", true), refusal("name", "characters"));
  assert.deepEqual(validateSettings("", "two\nlines", true), refusal("note", "characters"));
  // What the form says. The sentence for an empty form names a name, a note, the checkbox and Remove.
  assert.equal(SETTINGS_EMPTY, "Enter a name or a note, or tick Hide by default. Use Remove to delete saved settings.");
  assert.equal(HIDE_BY_DEFAULT, "Hide by default");
  assert.equal(settingsProblemText(validateSettings("", "")), SETTINGS_EMPTY);
  assert.equal(settingsProblemText(validateSettings("", "", true)), "");
  assert.equal(settingsProblemText(validateSettings("name", "note")), "");
  assert.match(settingsProblemText(validateSettings("a".repeat(121), "")), /shorter name \(up to 120 UTF-8 bytes\)/);
  assert.equal(settingsProblemText(validateSettings("", "a".repeat(241))), NOTE_PROBLEMS["too-long"]);
  assert.match(NOTE_PROBLEMS["too-long"], /up to 240 UTF-8 bytes/);
  assert.match(settingsProblemText(validateSettings("", "two\nlines")), /one line only in the note/);
});

test("a version 2 envelope is accepted with the process kind, and versions 1 and 3 are the schema error", () => {
  const { view } = named();
  assert.deepEqual(NAME_KINDS, ["scheduled", "route", "process"]);
  assert.equal(NAME_KIND_LABELS.process, "Process");
  const accepted = validateNames(structuredClone(view));
  assert.deepEqual([accepted.namesSchemaVersion, accepted.names[0].kind, accepted.names[0].note, accepted.names[0].hidden, accepted.targets[0].kind], ["2", "process", "Carries the old product name", false, "process"]);
  for (const version of ["1", "3", "0", ""]) {
    assert.throws(() => validateNames({ ...structuredClone(view), namesSchemaVersion: version }), error => error instanceof DataError && error.code === "schema", version);
  }
  // A version that is no text is outside the shape, not another format.
  assert.throws(() => validateNames({ ...structuredClone(view), namesSchemaVersion: 2 }), error => error instanceof DataError && error.code === "invalid");
  // The two reasons a listening process alone can be given, and the unverified entry without a candidate.
  assert.deepEqual(TARGET_REASONS.slice(-2), ["executable-unknown", "directory-unknown"]);
  assert.equal(validateNames(envelope([settings(1, "VPN client", "", { resolution: "unverified" })], [refused(ID("1"), "executable-unknown"), refused(ID("9"), "directory-unknown")])).targets.length, 2);
});

test("a process entry outside its closed shape is refused whole", () => {
  const { view, process } = named();
  const broken = mutate => { const copy = structuredClone(view); mutate(copy); return copy; };
  const invalid = (reason, mutate) => assert.throws(() => validateNames(broken(mutate)), error => error instanceof DataError && error.code === "invalid", reason);
  // What a process entry may hold: a name alone, a note alone, both at their bounds, and a hidden choice alone or beside them.
  for (const [name, note, hidden] of [["VPN client", "", false], ["", "A note alone", false], ["a".repeat(120), "a".repeat(240), false], ["<b>name</b>", "<img src=x onerror=alert(1)>", false],
    ["", "", true], ["VPN client", "A note", true]]) {
    const accepted = validateNames(broken(v => { Object.assign(v.names[0], { name, note, hidden }); })).names[0];
    assert.deepEqual([accepted.note, accepted.hidden], [note, hidden]);
  }
  for (const [reason, mutate] of [
    ["name and note both empty without a hidden choice", v => { Object.assign(v.names[0], { name: "", note: "", hidden: false }); }],
    ["a name beyond its bytes", v => { v.names[0].name = "a".repeat(121); }],
    ["a note beyond its bytes", v => { v.names[0].note = "a".repeat(241); }],
    ["a note of two lines", v => { v.names[0].note = "two\nlines"; }],
    ["a note that is not trimmed", v => { v.names[0].note = " padded"; }],
    ["a note with a direction override", v => { v.names[0].note = "a\u202eb"; }],
    ["a name with a zero width joiner", v => { v.names[0].name = "a\u200db"; }],
    ["a note that is no text", v => { v.names[0].note = null; }],
    ["no note member", v => { delete v.names[0].note; }],
    ["no hidden member", v => { delete v.names[0].hidden; }],
    // The choice is a JSON boolean: nothing else is read as one, and a text that reads as true hides nothing.
    ["hidden as text", v => { v.names[0].hidden = "false"; }],
    ["hidden as the text true", v => { v.names[0].hidden = "true"; }],
    ["hidden as a number", v => { v.names[0].hidden = 1; }],
    ["hidden as null", v => { v.names[0].hidden = null; }],
    ["a process proof with a label", v => { v.names[0].record.displayLabel = "worker-preview"; }],
    ["a process proof without a directory", v => { delete v.names[0].record.cwd; }],
    ["a process proof with an empty path", v => { v.names[0].record.executablePath = ""; }],
    ["a process proof with a timestamp", v => { v.names[0].record.observedAt = stamp(0); }],
    ["a route proof on a process entry", v => { v.names[0].record = { id: process.id, fileName: "a.plist", label: "a" }; }],
    ["a nameable process target without a key", v => { v.targets[0].key = null; }],
    ["an unreadable process with a part of an identity", v => { v.targets[0] = { ...refused(process.id, "executable-unknown"), key: HEX("1") }; }],
    ["a process target that carries a name of another kind", v => { v.names[0].kind = "scheduled"; v.names[0].note = ""; v.names[0].record = { id: process.id, fileName: "a.plist", label: "a" }; }],
    ["a process target that carries a name that is not matched", v => { Object.assign(v.names[0], { resolution: "not-present", record: null }); }],
    ["a process listed twice", v => { v.targets.push(structuredClone(v.targets[0])); }]
  ]) invalid(reason, mutate);
  // An empty name is allowed for the process kind alone, and a note for no other kind.
  const data = snapshot();
  const [job] = data.launchdDefinitions, [route] = data.exposures;
  const { observedAt, ...configured } = route;
  const other = (kind, record, extra) => ({ ...settings(2, "Nightly sync", "", { kind, resolution: "matched", record }), ...extra });
  const jobProof = { id: job.id, fileName: job.fileName, label: job.label };
  assert.equal(validateNames(envelope([other("scheduled", jobProof, {}), { ...other("route", configured, {}), nameId: NAME(3), revision: 3 }])).names.length, 2);
  for (const [reason, row] of [
    ["an empty scheduled name", other("scheduled", jobProof, { name: "" })], ["an empty route name", other("route", configured, { name: "" })],
    ["a note on a scheduled entry", other("scheduled", jobProof, { note: "A note" })], ["a note on a route entry", other("route", configured, { note: "A note" })],
    ["a hidden choice on a route entry", other("route", configured, { hidden: true })],
    ["a hidden choice on a scheduled entry", other("scheduled", jobProof, { hidden: true })]
  ]) assert.throws(() => validateNames(envelope([row])), error => error instanceof DataError && error.code === "invalid", reason);
});

test("several process targets may carry one entry, each with the pair of its record; a route or a job never shares one", () => {
  const data = snapshot();
  const [first] = data.processes;
  const second = addProcess(data, "7"), third = addProcess(data, "8");
  const entry = matched(1, "VPN client", "", proofOf(first));
  const shared = [first, second, third].map(process => target(proofOf(process), { nameId: NAME(1) }));
  const view = validateNames(envelope([entry], shared));
  assert.deepEqual(view.targets.map(row => [row.nameId, row.key, row.binding]), shared.map(() => [NAME(1), HEX("1"), HEX("2")]));
  // A target whose proof differs from the entry's own record in the executable or in the directory is refused whole.
  for (const [reason, differs] of [["another executable", { executablePath: "/fixture/tools/other" }], ["another directory", { cwd: "/fixture/elsewhere" }]]) {
    const broken = envelope([entry], [shared[0], target({ ...proofOf(second), ...differs }, { nameId: NAME(1), key: HEX("1"), binding: HEX("2") })]);
    assert.throws(() => validateNames(broken), error => error instanceof DataError && error.code === "invalid", reason);
  }
  // The same for a route: two targets with one name are refused whole, as for a scheduled job.
  const [route] = data.exposures;
  const { observedAt, ...configured } = route;
  const routeTarget = (proof, extra = {}) => ({ ...target(proof, extra), kind: "route", key: HEX("5"), binding: HEX("6") });
  const routeName = { ...settings(2, "Blog preview", "", { kind: "route", resolution: "matched", record: configured }) };
  assert.equal(validateNames(envelope([routeName], [routeTarget(configured, { nameId: NAME(2) })])).targets.length, 1);
  assert.throws(() => validateNames(envelope([routeName], [routeTarget(configured, { nameId: NAME(2) }), routeTarget({ ...configured, id: ID("9") }, { nameId: NAME(2) })])),
    error => error instanceof DataError && error.code === "invalid");
});

test("process targets without a process entry change nothing for scheduled jobs and routes", () => {
  const data = snapshot();
  const [job] = data.launchdDefinitions, [route] = data.exposures, [process] = data.processes;
  const { observedAt, ...configured } = route;
  const jobProof = { id: job.id, fileName: job.fileName, label: job.label };
  const rows = [
    { ...settings(1, "Nightly sync", "", { kind: "scheduled", resolution: "matched", record: jobProof }) },
    { ...settings(2, "Blog preview", "", { kind: "route", resolution: "matched", record: configured }) }
  ];
  const others = [
    { ...target(jobProof, { nameId: NAME(1) }), kind: "scheduled", key: HEX("a"), binding: HEX("b") },
    { ...target(configured, { nameId: NAME(2) }), kind: "route", key: HEX("c"), binding: HEX("d") }
  ];
  const before = project(envelope(rows, others), data);
  const names = project(envelope(rows, [...others, target(proofOf(process)), refused(ID("9"), "directory-unknown")]), data);
  assert.deepEqual([names.status, names.editable, names.scheduled.get(job.id), names.route.get(route.id)], ["ready", true, "Nightly sync", "Blog preview"]);
  assert.deepEqual(names.scheduled.entry(job.id), before.scheduled.entry(job.id));
  assert.deepEqual(names.route.entry(route.id), before.route.entry(route.id));
  assert.deepEqual(names.rows, before.rows);
  assert.deepEqual(names.targets.filter(row => row.kind !== "process"), before.targets);
  for (const kind of ["scheduled", "route"]) assert.deepEqual(names.target(kind, kind === "route" ? route.id : job.id), before.target(kind, kind === "route" ? route.id : job.id));
  // The process is described and unnamed: no entry, a program of its own, and a form may open.
  assert.deepEqual([names.process.get(process.id), names.process.entry(process.id)], [null, null]);
  assert.deepEqual(names.program(process.id), { executablePath: SERVER, cwd: PROJECT, count: 1, nameId: null });
  assert.deepEqual([nameEditing(names, "process", process.id).form, names.proof("process", process.id)], [true, JSON.stringify([process.id, SERVER, PROJECT])]);
  assert.deepEqual(groups(data, names).allGroups.map(row => [row.name, row.named, row.note]), [["worker-preview", false, ""]]);
});

test("settings attach to a process through that process's own proven descriptor and never otherwise", () => {
  const { data, process, view } = named();
  const names = project(view, data);
  assert.deepEqual(names.process.entry(process.id), { nameId: NAME(1), name: "VPN client", note: "Carries the old product name", hidden: false, revision: 1 });
  assert.deepEqual([names.process.get(process.id), names.program(process.id).nameId, names.program(process.id).count], ["VPN client", NAME(1), 1]);
  // An equal ID with another directory or another executable: the page's own process is not the one the proof describes.
  for (const differs of [{ cwd: "/fixture/elsewhere" }, { executablePath: "/fixture/tools/other" }]) {
    const proof = { ...proofOf(process), ...differs };
    const other = project(envelope([matched(1, "VPN client", "A note", proof)], [target(proof, { nameId: NAME(1) })]), data);
    assert.deepEqual([other.process.entry(process.id), other.program(process.id), other.target("process", process.id).verified, other.target("process", process.id).binding], [null, null, false, null]);
    // A description the page could not confirm hands out no part of an identity: no key, no binding and no entry.
    const unproven = other.target("process", process.id);
    assert.deepEqual([unproven.nameable, unproven.key, unproven.binding, unproven.nameId, unproven.record, unproven.current], [true, null, null, null, null, false]);
    assert.deepEqual([group(data, other, process.id).name, group(data, other, process.id).named], ["worker-preview", false]);
    assert.equal(nameEditing(other, "process", process.id).note, PROCESS_UNDESCRIBED);
    // The list states no path it could not confirm.
    assert.deepEqual([other.rows[0].record, other.rows[0].covered, managerRows(other)[0].identity], [null, 0, ""]);
  }
  // A process without a path or a directory in this page's snapshot never matches a proof.
  const unread = snapshot();
  unread.processes[0].cwd = null;
  unread.processes[0].cwdReason = "cwd-denied";
  assert.deepEqual([project(view, unread).process.entry(process.id), project(view, unread).proof("process", process.id)], [null, null]);
  // A descriptor that was cut: that process gets nothing, while its sibling with a proven descriptor keeps the settings.
  const two = snapshot();
  const sibling = addProcess(two, "7");
  const cut = project(envelope([matched(1, "VPN client", "", proofOf(process))], [target(proofOf(process), { nameId: NAME(1) })], { targetsTruncated: true }), two);
  assert.deepEqual([cut.process.get(process.id), cut.process.get(sibling.id), cut.program(sibling.id), cut.target("process", sibling.id)], ["VPN client", null, null, null]);
  assert.deepEqual(groups(two, cut).allGroups.map(row => [row.id, row.name]).sort(), [[process.id, "VPN client"], [sibling.id, "worker-preview"]].sort());
  assert.equal(nameEditing(cut, "process", sibling.id).note, PROCESS_UNDESCRIBED);
  // A descriptor without the entry's ID: the service did not match that process, so nothing is shown on it.
  const unmatched = project(envelope([matched(1, "VPN client", "", proofOf(process))], [target(proofOf(process), { nameId: NAME(1) }), target(proofOf(sibling))]), two);
  assert.deepEqual([unmatched.process.get(process.id), unmatched.process.get(sibling.id)], ["VPN client", null]);
  // A record ID two descriptors share is ambiguous for the page, whatever each says.
  const twice = held({ ...view, targets: [view.targets[0], { ...view.targets[0] }] });
  assert.deepEqual([projectNames(twice, data, context()).process.get(process.id), projectNames(twice, data, context()).target("process", process.id).reason], [null, "ambiguous"]);
  // Another host, mode or collector: nothing is shown and nothing can be edited.
  for (const mutate of [v => { v.hostId = "another-host"; }, v => { v.mode = "live"; }, v => { v.resolvedAgainst.collectorInstance = "another-run"; }]) {
    const foreign = structuredClone(view);
    mutate(foreign);
    const other = project(foreign, data);
    assert.deepEqual([other.status, other.process.entry(process.id), other.program(process.id), other.target("process", process.id), other.rows.length], ["failed", null, null, null, 0]);
    assert.deepEqual(group(data, other, process.id).name, "worker-preview");
  }
  // A process without a listener is not listed and takes nothing, even with a proven descriptor of its own.
  const silent = snapshot();
  const quiet = addProcess(silent, "7", {}, false);
  const both = project(envelope([matched(1, "VPN client", "", proofOf(process))], [target(proofOf(process), { nameId: NAME(1) }), target(proofOf(quiet), { nameId: NAME(1) })]), silent);
  assert.deepEqual([listedProcesses(silent).map(row => row.id), both.process.get(quiet.id), both.program(quiet.id), both.program(process.id).count], [[process.id], null, null, 1]);
});

test("the scope line names the program and the directory as escaped text, and no path for an entry confirmed on no process", () => {
  assert.equal(scopeText({ executablePath: SERVER, cwd: PROJECT }), "Covers every process started from server in /fixture/project, now and later.");
  assert.equal(scopeText(null), "Covers every process started from the executable and directory it was saved for. Neither is stored; both are shown while such a process is listed.");
  // PROGRAM is the last component of the executable path, DIRECTORY the full working directory.
  assert.deepEqual([programName("/Applications/Synthetic.app/Contents/MacOS/Synthetic Helper"), programName("server"), programName("/")], ["Synthetic Helper", "server", "/"]);
  // Control and direction characters of a path are shown as escapes, and markup stays text.
  const hostile = { executablePath: "/fixture/tools/ser\u202ever<b>", cwd: "/fixture/pro\u200bject\n<img src=x>" };
  assert.equal(scopeText(hostile), "Covers every process started from ser\\u202Ever<b> in /fixture/pro\\u200Bject\\u000A<img src=x>, now and later.");
  assert.equal(scopeLine({ executablePath: SERVER, cwd: PROJECT }, { count: 2 }, { stale: false, held: false, truncated: false, behind: false }),
    "Covers every process started from server in /fixture/project, now and later. 2 listed now.");
  // Through the projection: a matched entry states the pair this page confirmed, an absent one states none.
  const { data, process, view } = named();
  view.names.push(settings(2, "Elsewhere", ""));
  view.revision = 2;
  const rows = managerRows(project(view, data));
  assert.deepEqual(rows.map(row => [row.name, row.identity, row.scope]), [
    ["VPN client", `Given to: ${SERVER} · Directory ${PROJECT}`, "Covers every process started from server in /fixture/project, now and later. 1 listed now."],
    ["Elsewhere", "", "Covers every process started from the executable and directory it was saved for. Neither is stored; both are shown while such a process is listed. None is listed now."]
  ]);
  assert.equal(process.executablePath, SERVER);
});

test("the count sentence takes the first row of its table that applies, with both zero forms", () => {
  const clear = { stale: false, held: false, truncated: false, behind: false };
  const all = { stale: true, held: true, truncated: true, behind: true };
  // Each row alone, at a count and at zero.
  for (const [counted, coverage, sentence] of [
    [{ resolution: "unverified", count: 0 }, clear, "How many are listed now is unknown."],
    [{ resolution: "ambiguous", count: 0 }, clear, "How many are listed now is unknown."],
    [{ resolution: "matched", count: 2 }, { ...clear, stale: true }, "2 listed in the last observation, which is not fresh or not complete now."],
    [{ resolution: "not-present", count: 0 }, { ...clear, stale: true }, "0 listed in the last observation, which is not fresh or not complete now."],
    [{ resolution: "matched", count: 2 }, { ...clear, held: true }, "2 listed, by the names last read."],
    [{ resolution: "not-present", count: 0 }, { ...clear, held: true }, "0 listed, by the names last read."],
    [{ resolution: "matched", count: 2 }, { ...clear, truncated: true }, "At least 2 listed now; the dashboard describes fewer processes than it observes."],
    [{ resolution: "not-present", count: 0 }, { ...clear, truncated: true }, "None confirmed; the dashboard describes fewer processes than it observes."],
    [{ resolution: "matched", count: 2 }, { ...clear, behind: true }, "At least 2 listed now; the list of saved names is being read again."],
    [{ resolution: "not-present", count: 0 }, { ...clear, behind: true }, "None confirmed yet; the list of saved names is being read again."],
    [{ resolution: "not-present", count: 0 }, clear, "None is listed now."],
    [{ resolution: "matched", count: 1 }, clear, "1 listed now."],
    [{ count: 3 }, clear, "3 listed now."]
  ]) assert.equal(scopeCountText(counted, coverage), sentence);
  // The first matching row wins: the entry's own doubt, then the observation, the held names, the cut list, the lagging names.
  assert.equal(scopeCountText({ resolution: "unverified", count: 2 }, all), "How many are listed now is unknown.");
  assert.equal(scopeCountText({ resolution: "matched", count: 2 }, all), "2 listed in the last observation, which is not fresh or not complete now.");
  assert.equal(scopeCountText({ resolution: "matched", count: 2 }, { ...all, stale: false }), "2 listed, by the names last read.");
  assert.equal(scopeCountText({ resolution: "matched", count: 2 }, { ...all, stale: false, held: false }), "At least 2 listed now; the dashboard describes fewer processes than it observes.");
  assert.equal(scopeCountText({ resolution: "matched", count: 0 }, { ...all, stale: false, held: false }), "None confirmed; the dashboard describes fewer processes than it observes.");
  // No sentence says "running": a process without a listener is not observed.
  for (const coverage of [clear, all, { ...clear, behind: true }]) for (const count of [0, 1]) assert.doesNotMatch(scopeCountText({ resolution: "matched", count }, coverage), /running/);
});

test("the projection counts only listed processes with a proven descriptor and says what qualifies the number", () => {
  const count = names => managerRows(names)[0].scope.replace(/^.*now and later\. |^.*such a process is listed\. /, "");
  // Two listed processes of the program with proven descriptors, a third without a listener and a fourth of another program.
  const data = snapshot();
  const [first] = data.processes;
  const second = addProcess(data, "7");
  addProcess(data, "8", {}, false);
  const other = addProcess(data, "9", { executablePath: "/fixture/tools/other" });
  const entry = matched(1, "VPN client", "", proofOf(first));
  const described = [target(proofOf(first), { nameId: NAME(1) }), target(proofOf(second), { nameId: NAME(1) }), target(proofOf(other))];
  const full = envelope([entry], described);
  const names = project(full, data);
  assert.deepEqual([names.coverage, names.rows[0].covered], [{ stale: false, held: false, truncated: false, behind: false }, 2]);
  assert.equal(count(names), "2 listed now.");
  // The program of each process counts its own key: two, and one for the other program.
  assert.deepEqual([names.program(first.id).count, names.program(second.id).count, names.program(other.id)], [2, 2, { executablePath: "/fixture/tools/other", cwd: PROJECT, count: 1, nameId: null }]);
  // The native source is not fresh, is partial, or the page shows a retained snapshot.
  const stale = structuredClone(data);
  stale.sources[0].freshness = "stale";
  const partial = structuredClone(data);
  Object.assign(partial.sources[0], { availability: "partial", complete: false });
  for (const [snap, ctx] of [[stale, context()], [partial, context()], [data, context({ uncertain: true })], [data, context({ now: START + 60000 })]]) {
    assert.equal(count(project(full, snap, ctx)), "2 listed in the last observation, which is not fresh or not complete now.");
  }
  // The names are the last ones read after a failed refresh.
  assert.equal(count(project(full, data, context(), { problem: "network" })), "2 listed, by the names last read.");
  // Descriptors were cut: one of the two is described, and with none the sentence says none is confirmed.
  assert.equal(count(project(envelope([entry], [described[0], described[2]], { targetsTruncated: true }), data)), "At least 1 listed now; the dashboard describes fewer processes than it observes.");
  assert.equal(count(project(envelope([settings(1, "VPN client", "")], [described[2]], { targetsTruncated: true }), data)), "None confirmed; the dashboard describes fewer processes than it observes.");
  // A listed listener owner has no descriptor, without a cut: the names are behind.
  assert.equal(count(project(envelope([entry], [described[0], described[2]]), data)), "At least 1 listed now; the list of saved names is being read again.");
  // The entry is unverified or ambiguous: nothing is counted.
  for (const resolution of ["unverified", "ambiguous"]) {
    const doubt = project(envelope([settings(1, "VPN client", "", { resolution, candidateIds: resolution === "ambiguous" ? [first.id, first.id] : [] })], described.map(row => ({ ...row, nameId: null }))), data);
    assert.equal(count(doubt), "How many are listed now is unknown.");
  }
  // The program does not run: a plain zero, which only the Saved names list can show.
  const absent = snapshot();
  absent.processes[0].executablePath = "/fixture/tools/other";
  assert.equal(count(project(envelope([settings(1, "VPN client", "")], [target(proofOf(absent.processes[0]))]), absent)), "None is listed now.");
});

test("a snapshot ahead of the names keeps a new process under its reported title until the names have caught up", () => {
  // The envelope was resolved at generation 7 and describes the one process of the named program.
  const earlier = snapshot();
  earlier.generation = 7;
  const [first] = earlier.processes;
  const entry = matched(1, "VPN client", "A note", proofOf(first));
  const behind = envelope([entry], [target(proofOf(first), { nameId: NAME(1) })], { resolvedAgainst: { collectorInstance: "synthetic-instance", generation: 7 } });
  assert.equal(managerRows(project(behind, earlier))[0].scope, "Covers every process started from server in /fixture/project, now and later. 1 listed now.");
  // Generation 8 brings a second process of the same program. The page renders it before it asks for the names again.
  const later = snapshot();
  later.generation = 8;
  const added = addProcess(later, "7");
  const lagging = project(behind, later);
  assert.equal(lagging.coverage.behind, true);
  assert.deepEqual(groups(later, lagging).allGroups.map(row => [row.id, row.name, row.named, row.note]).sort(),
    [[first.id, "VPN client", true, "A note"], [added.id, "worker-preview", false, ""]].sort());
  assert.deepEqual([lagging.process.entry(added.id), lagging.program(added.id), nameEditing(lagging, "process", added.id).note], [null, null, PROCESS_UNDESCRIBED]);
  assert.equal(managerRows(lagging)[0].scope, "Covers every process started from server in /fixture/project, now and later. At least 1 listed now; the list of saved names is being read again.");
  // With no proven process the sentence is the qualified zero, never the plain one: the only listed process is new.
  const replaced = snapshot();
  replaced.generation = 8;
  replaced.processes[0].id = ID("7");
  replaced.listeners[0].processId = ID("7");
  const none = project(behind, replaced);
  assert.equal(group(replaced, none, ID("7")).name, "worker-preview");
  assert.equal(managerRows(none)[0].scope, "Covers every process started from the executable and directory it was saved for. Neither is stored; both are shown while such a process is listed. None confirmed yet; the list of saved names is being read again.");
  assert.doesNotMatch(managerRows(none)[0].scope, /None is listed now/);
  // The same snapshot once the envelope is resolved at generation 8: the new process takes the name, and the count is unqualified.
  const caught = envelope([entry], [target(proofOf(first), { nameId: NAME(1) }), target(proofOf(added), { nameId: NAME(1) })], { resolvedAgainst: { collectorInstance: "synthetic-instance", generation: 8 } });
  const current = project(caught, later);
  assert.equal(current.coverage.behind, false);
  assert.deepEqual(groups(later, current).allGroups.map(row => [row.name, row.named]), [["VPN client", true], ["VPN client", true]]);
  assert.equal(managerRows(current)[0].scope, "Covers every process started from server in /fixture/project, now and later. 2 listed now.");
  // An envelope resolved against a later snapshot than the page's is not behind.
  assert.equal(project({ ...caught, resolvedAgainst: { collectorInstance: "synthetic-instance", generation: 9 } }, later).coverage.behind, false);
});

test("note-invalid and settings-empty are refusals, and an unknown code is unknown", () => {
  assert.deepEqual(nameWriteOutcome(422, "note-invalid"), { outcome: "refused", code: "note-invalid" });
  assert.deepEqual(nameWriteOutcome(422, "settings-empty"), { outcome: "refused", code: "settings-empty" });
  assert.deepEqual(nameWriteOutcome(422, "kind-mismatch"), { outcome: "refused", code: "kind-mismatch" });
  for (const [status, code] of [[409, "note-invalid"], [400, "settings-empty"], [422, "hidden-invalid"], [422, "settings-hidden"], [422, undefined]]) {
    assert.deepEqual(nameWriteOutcome(status, code), { outcome: "unknown", code: null }, `${status} ${code}`);
  }
  const { data, view } = named();
  const fixture = project(view, data), disk = project({ ...view, persistent: true }, data);
  // What an edit of a program's settings came to: only the accepted answer is worded as done.
  assert.match(nameOutcomeText({ outcome: "saved", code: null }, "save", disk, "process"), /^Saved\. Every browser that logs in to this dashboard shows these settings\./);
  assert.match(nameOutcomeText({ outcome: "saved", code: null }, "save", fixture, "process"), /memory.*not saved to disk/);
  assert.match(nameOutcomeText({ outcome: "saved", code: null }, "remove", disk, "process"), /^Saved settings removed\. Every process of that scope shows its reported title\./);
  assert.match(nameOutcomeText({ outcome: "saved", code: null }, "reassociate", disk, "process"), /cover every process of the selected program/);
  assert.equal(nameOutcomeText(nameWriteOutcome(422, "settings-empty"), "save", disk, "process"), `Not saved: ${SETTINGS_EMPTY}`);
  assert.match(nameOutcomeText(nameWriteOutcome(422, "note-invalid"), "save", disk, "process"), /^Not saved: Use visible text on one line only in the note/);
  assert.match(nameOutcomeText(nameWriteOutcome(409, "revision-conflict"), "save", disk, "process"), /these settings changed or are no longer saved.*Your text is kept/);
  for (const result of [nameWriteOutcome(503, "names-write-failed"), nameWriteOutcome(409, "revision-conflict"), nameWriteOutcome(422, "note-invalid"), nameWriteOutcome(503, "response-limit"), { outcome: "busy", code: null }]) {
    for (const action of ["save", "remove", "reassociate"]) assert.doesNotMatch(nameOutcomeText(result, action, disk, "process"), /^(Saved|Kept|The settings now)/);
  }
  // The other kinds keep their wording.
  assert.match(nameOutcomeText({ outcome: "saved", code: null }, "save", disk), /shows this name\.$/);
  assert.match(goneNameText("VPN client", "rename", "process"), /^The settings of “VPN client” are no longer saved\. The open edit was closed\.$/);
});

test("a draft in the name, in the note or in the hidden choice keeps the revision it was opened on, and a clean form follows the service", () => {
  const first = { nameId: NAME(1), name: "VPN client", note: "Old product name", hidden: false, revision: 3 };
  const form = openNameForm(first);
  assert.deepEqual(form, { nameId: NAME(1), revision: 3, base: { name: "VPN client", note: "Old product name", hidden: false } });
  const shown = { name: " VPN client ", note: "Old product name ", hidden: false };
  // A poll that changes nothing leaves the form and its fields alone.
  assert.deepEqual(settleNameForm(form, first, { name: "VPN cli", note: "Old", hidden: true }), { form, value: null, diverged: false });
  // Another browser changed the note alone, the name alone or the hidden choice alone: a form that still shows the saved settings takes them.
  const noted = { ...first, note: "Another note", revision: 7 }, renamed = { ...first, name: "Tunnel", revision: 8 }, hiddenNow = { ...first, hidden: true, revision: 9 };
  assert.deepEqual(settleNameForm(form, noted, shown), { form: openNameForm(noted), value: { name: "VPN client", note: "Another note", hidden: false }, diverged: false });
  assert.deepEqual(settleNameForm(form, renamed, shown), { form: openNameForm(renamed), value: { name: "Tunnel", note: "Old product name", hidden: false }, diverged: false });
  assert.deepEqual(settleNameForm(form, hiddenNow, shown), { form: openNameForm(hiddenNow), value: { name: "VPN client", note: "Old product name", hidden: true }, diverged: false });
  assert.deepEqual(openNameForm(hiddenNow).base, { name: "VPN client", note: "Old product name", hidden: true });
  // A draft in any field is never replaced, and its revision is not moved under it. A ticked box is a draft like a typed text.
  for (const draft of [{ name: "My draft", note: "Old product name", hidden: false }, { name: "VPN client", note: "My draft", hidden: false }, { name: "", note: "Old product name", hidden: false },
    { name: "VPN client", note: "", hidden: false }, { name: "VPN client", note: "Old product name", hidden: true }]) {
    for (const entry of [noted, renamed, null, { nameId: NAME(2), name: "Other", note: "", hidden: false, revision: 9 }]) {
      assert.deepEqual(settleNameForm(form, entry, draft), { form, value: null, diverged: true });
    }
  }
  // A box ticked here while another browser ticked it too: the fields hold the saved settings, so the form follows.
  assert.deepEqual(settleNameForm(form, hiddenNow, { ...shown, hidden: true }), { form: openNameForm(hiddenNow), value: null, diverged: false });
  // A box unticked over a hidden entry that another browser renamed is a draft and is kept.
  const hiddenForm = openNameForm(hiddenNow);
  assert.deepEqual(settleNameForm(hiddenForm, { ...hiddenNow, name: "Tunnel", revision: 10 }, { ...shown, hidden: false }), { form: hiddenForm, value: null, diverged: true });
  // A draft that changes only the field the other browser did not touch still diverges: every setting is compared.
  assert.equal(settleNameForm(form, noted, { name: "My draft", note: "Old product name", hidden: false }).diverged, true);
  // Removed elsewhere while the form shows the saved settings: the form follows, empties both fields and unticks the box.
  assert.deepEqual(settleNameForm(form, null, shown), { form: openNameForm(null), value: { name: "", note: "", hidden: false }, diverged: false });
  assert.deepEqual(settleNameForm(hiddenForm, null, { ...shown, hidden: true }), { form: openNameForm(null), value: { name: "", note: "", hidden: false }, diverged: false });
  // The form's own accepted save: the fields hold the saved settings, so the form rests on the new revision.
  assert.deepEqual(settleNameForm(form, noted, { name: "VPN client", note: " Another note" }), { form: openNameForm(noted), value: null, diverged: false });
  // A panel without fields states any change under it.
  assert.equal(settleNameForm(form, noted, null).diverged, true);
  // What the form says about settings that changed under a draft names no single text.
  assert.match(divergedText(noted, "process"), /^These settings were changed in another browser\. Your text is kept/);
  assert.match(divergedText(null, "process"), /^These settings were removed in another browser\. Your text is kept/);
});

test("Choose record offers each unnamed program once and counts the named ones", () => {
  const data = snapshot();
  const [first] = data.processes;
  // Two workers of an unnamed program, one process of a second unnamed program, and two of a program another entry names.
  const worker = addProcess(data, "7", { executablePath: "/fixture/tools/worker" }), twin = addProcess(data, "8", { executablePath: "/fixture/tools/worker" });
  const single = addProcess(data, "9", { cwd: "/fixture/other" });
  const sibling = addProcess(data, "a");
  const WORKER = [HEX("5"), HEX("6")], SINGLE = [HEX("7"), HEX("8")];
  const keyed = (process, [key, binding], extra = {}) => target(proofOf(process), { key, binding, ...extra });
  const view = envelope([settings(1, "Moved program", "Its note"), matched(2, "VPN client", "", proofOf(first))], [
    target(proofOf(first), { nameId: NAME(2) }), target(proofOf(sibling), { nameId: NAME(2) }),
    keyed(worker, WORKER), keyed(twin, WORKER), keyed(single, SINGLE)
  ]);
  const names = project(view, data);
  const [moved, owner] = names.rows;
  const offered = reassociationTargets(names, moved);
  assert.deepEqual(offered.targets.map(row => row.recordId), [worker.id, single.id]);
  assert.deepEqual([offered.owned, offered.held], [1, 0]);
  const choices = targetChoices(names, moved);
  assert.deepEqual(choices.choices.map(choice => [choice.title, choice.detail, choice.binding, choice.scope]), [
    ["/fixture/tools/worker", `Directory ${PROJECT}`, WORKER[1], "Covers every process started from worker in /fixture/project, now and later. 2 listed now."],
    [SERVER, "Directory /fixture/other", SINGLE[1], "Covers every process started from server in /fixture/other, now and later. 1 listed now."]
  ]);
  assert.equal(choices.total, 2);
  assert.match(choices.note, /^1 program already has saved settings and is not offered: settings never replace others\.$/);
  assert.deepEqual(targetChoices(names, moved, "OTHER").choices.map(choice => choice.recordId), [single.id]);
  // The entry that names a program is offered the unnamed programs and never its own processes.
  assert.deepEqual([reassociationTargets(names, owner).targets.map(row => row.recordId), reassociationTargets(names, owner).owned], [[worker.id, single.id], 0]);
  // A dated native source leaves no program to choose.
  const stale = structuredClone(data);
  stale.sources[0].freshness = "stale";
  const dated = project(view, stale);
  assert.deepEqual(reassociationTargets(dated, dated.rows[0]).targets, []);
  assert.match(targetChoices(dated, dated.rows[0]).note, /^No program without saved settings is in a fresh observation now, so none can be selected\./);
  // A scheduled name is never offered a process.
  assert.deepEqual(reassociationTargets(names, { nameId: NAME(9), kind: "scheduled", candidates: [] }).targets, []);
});

test("a saved name is the title of its process group, and the short label stays as the reported value", () => {
  const data = snapshot();
  data.processes[0].displayLabel = "/fixture/tools/bin/worker-preview";
  data.processes[0].displayLabelProvenance = "process-argv0";
  const [process] = data.processes;
  const view = envelope([matched(1, "VPN client", "Carries the old product name", proofOf(process))], [target(proofOf(process), { nameId: NAME(1) })]);
  const plain = overview(data, "", context()).allGroups[0];
  assert.deepEqual([plain.name, plain.reported, plain.named, plain.label, plain.note, plain.settings], ["worker-preview", "worker-preview", false, "worker-preview", "", null]);
  const names = project(view, data);
  const titled = group(data, names, process.id);
  assert.deepEqual([titled.name, titled.reported, titled.named, titled.label, titled.note], ["VPN client", "worker-preview", true, "VPN client (worker-preview)", "Carries the old product name"]);
  assert.deepEqual(titled.settings, { nameId: NAME(1), name: "VPN client", note: "Carries the old product name", hidden: false, revision: 1 });
  // No observed field changes, and the order of the groups stays by what is reported.
  assert.deepEqual([titled.process, titled.rows.map(row => row.raw)], [plain.process, plain.rows.map(row => row.raw)]);
  const more = snapshot();
  const zebra = addProcess(more, "7", { displayLabel: "aaa-first", executablePath: "/fixture/tools/aaa" });
  more.listeners.at(-1).reportedName = "aaa-first";
  const renamed = project(envelope([matched(1, "Zebra", "", proofOf(zebra))], [target(proofOf(zebra), { nameId: NAME(1), key: HEX("5"), binding: HEX("6") })]), more);
  assert.deepEqual(groups(more, renamed).allGroups.map(row => row.reported), overview(more, "", context()).allGroups.map(row => row.reported));
  assert.deepEqual(groups(more, renamed).allGroups.map(row => row.name), ["Zebra", "worker-preview"]);
  // A note alone leaves the reported title and shows the note.
  const noted = group(data, project(envelope([matched(1, "", "Only a note", proofOf(process))], [target(proofOf(process), { nameId: NAME(1) })]), data), process.id);
  assert.deepEqual([noted.name, noted.named, noted.label, noted.note], ["worker-preview", false, "worker-preview", "Only a note"]);
  assert.equal(processNoteTitle(noted.note), "Your note: Only a note");
  // The palette's process item carries the group's name and marks nothing hidden.
  const model = groups(data, names, "vpn");
  const visibility = processVisibility(data, model, "vpn", context(), new Set());
  const items = paletteResults({ query: "vpn", snapshot: data, model, visibility, context: context() }).groups.flatMap(found => found.items).filter(item => item.kind === "process");
  assert.deepEqual(items.map(item => [item.label, item.hidden, item.id, item.meta]), [["VPN client", false, process.id, "Reported as worker-preview · 127.0.0.1:4317 TCP"]]);
  // Without a saved name the item is as it was.
  const bare = overview(data, "worker", context());
  assert.deepEqual(paletteResults({ query: "worker", snapshot: data, model: bare, visibility: processVisibility(data, bare, "worker", context(), new Set()), context: context() })
    .groups.flatMap(found => found.items).filter(item => item.kind === "process").map(item => [item.label, item.meta]), [["worker-preview", "127.0.0.1:4317 TCP"]]);
});

test("search finds a process by its saved name, its note, its short label, its full label and its directory", () => {
  const data = snapshot();
  data.processes[0].displayLabel = "/fixture/tools/bin/worker-preview";
  const [process] = data.processes;
  const names = project(envelope([matched(1, "VPN client", "Carries the old product name", proofOf(process))], [target(proofOf(process), { nameId: NAME(1) })]), data);
  const found = query => groups(data, names, query).processGroups.map(row => row.id);
  for (const query of ["vpn client", "VPN", "old product", "worker-preview", "tools/bin/worker", "/fixture/project", "4317"]) assert.deepEqual(found(query), [process.id], query);
  assert.deepEqual(found("no such text"), []);
  // Without the names the saved text finds nothing, and what is reported still does.
  const bare = query => overview(data, query, context()).processGroups.map(row => row.id);
  assert.deepEqual([bare("vpn client"), bare("old product"), bare("worker-preview")], [[], [], [process.id]]);
  // A route is found by its candidate's reported label as before and never by the process's saved name.
  assert.deepEqual([groups(data, names, "vpn client").routes.length, groups(data, names, "worker-preview").routes.length], [0, overview(data, "worker-preview", context()).routes.length]);
  // An unconfirmed group is never named, whatever the envelope says about a record of its listener's ID.
  const loose = unconfirmedSnapshot();
  const listener = loose.listeners[0];
  const claimed = { id: listener.id, executablePath: SERVER, cwd: PROJECT };
  const claims = projectNames(held(envelope([matched(1, "VPN client", "A note", claimed)], [target(claimed, { nameId: NAME(1) })])), loose, context());
  const [unconfirmed] = groups(loose, claims).allGroups;
  assert.deepEqual([unconfirmed.confirmed, unconfirmed.name, unconfirmed.named, unconfirmed.note, unconfirmed.settings], [false, "Unconfirmed process", false, "", null]);
  assert.deepEqual(groups(loose, claims, "vpn client").processGroups, []);
  assert.deepEqual(listedProcesses(loose), []);
});

test("a hostile name and note stay text, and a reported label with direction characters is escaped beside a saved name", () => {
  const data = snapshot();
  data.processes[0].displayLabel = "/fixture/tools/gnp.\u202egpj<b>";
  const [process] = data.processes;
  const markup = "<img src=x onerror=alert(1)> & \"quoted\"", note = "<script>alert('note')</script> " + "w".repeat(60);
  assert.deepEqual([validateName(markup).name, validateNote(note).note], [markup, note]);
  const names = project(envelope([matched(1, markup, note, proofOf(process))], [target(proofOf(process), { nameId: NAME(1) })]), data);
  const titled = group(data, names, process.id);
  // The name and the note are the user's own characters, unchanged: the page writes them as text, never as markup.
  assert.deepEqual([titled.name, titled.note], [markup, note]);
  // The reported label keeps its direction character as a visible escape, also in the spoken label.
  assert.equal(titled.reported, "gnp.\\u202Egpj<b>");
  assert.equal(titled.label, `${markup} (gnp.\\u202Egpj<b>)`);
  assert.doesNotMatch(`${titled.name}${titled.reported}${titled.label}${titled.note}`, /[\u202a-\u202e\u2066-\u2069\u200b-\u200f\u2028\u2029]/u);
  const [row] = managerRows(names);
  assert.deepEqual([row.name, row.note], [markup, note]);
  assert.deepEqual(managerRows(names, "ONERROR").length, 1);
  assert.deepEqual(managerRows(names, "script>alert").length, 1, "the filter matches the note");
  // An entry without a name is listed as an unnamed process, and its note is still found.
  const unnamed = project(envelope([matched(1, "", "Only a note", proofOf(process))], [target(proofOf(process), { nameId: NAME(1) })]), data);
  assert.deepEqual([managerRows(unnamed)[0].name, managerRows(unnamed)[0].kindLabel, managerRows(unnamed, "only a note").length, managerRows(unnamed, "no such").length], [UNNAMED_PROCESS, "Process", 1, 0]);
  assert.equal(UNNAMED_PROCESS, "Unnamed process");
  // The list's own texts name processes beside scheduled jobs and routes.
  assert.match(managerIntroText(names), /^Your names for scheduled jobs and routes, and your names, notes and hidden choices for processes\. /);
  assert.match(managerEmptyText(project(envelope(), data), false), /a scheduled job, a route or a process/);
});

test("an unverified process entry reads the same, whatever its cause, and every resolution has its sentence", () => {
  const data = snapshot();
  const [process] = data.processes;
  assert.equal(PROCESS_UNVERIFIED, "These settings cannot be checked against the current observation, because at least one listening process could not be identified well enough to compare. They are applied to no process.");
  // An unreadable path or directory, an unconfirmed listener and a repeated record ID: the envelope does not tell them apart.
  for (const [cause, extra, targets] of [
    ["an unreadable process", { candidateIds: [] }, [refused(process.id, "executable-unknown")]],
    ["an unconfirmed listener", { candidateIds: [] }, []],
    ["a repeated record ID with another pair", { candidateIds: [process.id] }, [refused(process.id, "ambiguous")]]
  ]) {
    const names = project(envelope([settings(1, "VPN client", "", { resolution: "unverified", ...extra })], targets), data);
    const [row] = managerRows(names);
    assert.deepEqual([row.resolution, row.tone, row.identity], [PROCESS_UNVERIFIED, "unknown", ""], cause);
    assert.match(row.scope, /How many are listed now is unknown\.$/, cause);
    assert.equal(group(data, names, process.id).named, false, cause);
  }
  assert.doesNotMatch(PROCESS_UNVERIFIED, /path|directory|listener|record ID|repeated/);
  const text = (resolution, evidence) => resolutionText({ kind: "process", resolution, evidence });
  assert.deepEqual(text("matched", "current"), { text: "Matches a process in the current observation.", tone: "ok" });
  assert.deepEqual(text("matched", "dated"), { text: "Matches a process as last observed. The source is not fresh now.", tone: "attention" });
  assert.match(text("ambiguous", "current").text, /^More than one record is reported for a process of this program\. None is chosen/);
  assert.match(text("not-present", "current").text, /does not show that the program stopped or was removed for good; the settings are kept/);
  for (const evidence of ["partial", "dated"]) assert.match(text("not-present", evidence).text, /Nothing follows from its absence/);
  assert.match(text("not-present", "unknown").text, /nothing is known about this program's processes/);
  assert.match(text("unverified", "dated").text, /applied to no process\. This rests on an observation that is not fresh now\.$/);
  // No sentence says that a program runs, stopped or was removed.
  for (const resolution of ["matched", "unverified", "ambiguous", "not-present"]) for (const evidence of ["current", "partial", "dated", "unknown"]) {
    assert.doesNotMatch(text(resolution, evidence).text.replace("does not show that the program stopped or was removed for good", ""), /stopped|removed|is running|has exited/);
  }
  // Every reason the service gives for a process has its sentence, and every reason of the closed set has one for some kind.
  for (const reason of ["unrepresentable", "executable-unknown", "directory-unknown", "ambiguous"]) {
    const names = project(envelope([], [refused(process.id, reason)]), data);
    assert.deepEqual([nameEditing(names, "process", process.id).form, nameEditing(names, "process", process.id).note], [false, `Unavailable: ${PROCESS_TARGET_REASONS[reason]}.`], reason);
  }
  for (const reason of TARGET_REASONS) assert.ok([SCHEDULED_TARGET_REASONS, ROUTE_TARGET_REASONS, PROCESS_TARGET_REASONS].some(table => Object.hasOwn(table, reason)), reason);
});

test("a descriptor whose proof this page cannot confirm qualifies the count, whatever the envelope's generation", () => {
  const QUALIFIED_ZERO = "None confirmed yet; the list of saved names is being read again.";
  const tail = names => managerRows(names)[0].scope.replace(/^.*now and later\. |^.*such a process is listed\. /, "");
  for (const [what, differs] of [["another executable", { executablePath: "/fixture/tools/other" }], ["another directory", { cwd: "/fixture/elsewhere" }]]) {
    // The page's snapshot is generation 8. An envelope resolved at 8, and one resolved at 9, describe the listed process
    // with a pair this page does not hold for it: the envelope is not behind, and the proof still confirms nothing.
    for (const generation of [8, 9]) {
      const resolvedAgainst = { collectorInstance: "synthetic-instance", generation };
      const data = snapshot();
      data.generation = 8;
      const [process] = data.processes;
      const proof = { ...proofOf(process), ...differs };
      const entry = matched(1, "VPN client", "A note", proof);
      // The zero case: the only listed process has the unconfirmed descriptor.
      const alone = project(envelope([entry], [target(proof, { nameId: NAME(1), key: HEX("1"), binding: HEX("2") })], { resolvedAgainst }), data);
      assert.deepEqual([alone.coverage.behind, alone.coverage.truncated, alone.coverage.stale, alone.coverage.held], [true, false, false, false], `${what} at ${generation}`);
      assert.deepEqual([alone.target("process", process.id).verified, alone.process.entry(process.id), alone.program(process.id), alone.rows[0].covered, alone.rows[0].record], [false, null, null, 0, null]);
      assert.equal(tail(alone), QUALIFIED_ZERO, `${what} at ${generation}`);
      assert.doesNotMatch(managerRows(alone)[0].scope, /None is listed now|^Covers every process started from (server|other) in/);
      // The settings stay withheld: the reported title, no note, and the drawer says why.
      assert.deepEqual([group(data, alone, process.id).name, group(data, alone, process.id).named, group(data, alone, process.id).note], ["worker-preview", false, ""]);
      assert.equal(nameEditing(alone, "process", process.id).note, PROCESS_UNDESCRIBED);
      // A program without an entry is counted the same way: no exact number beside an unconfirmed descriptor.
      const unnamed = project(envelope([settings(1, "Elsewhere", "")], [target(proof, { key: HEX("1"), binding: HEX("2") })], { resolvedAgainst }), data);
      assert.equal(tail(unnamed), QUALIFIED_ZERO);
      // A proven sibling of the same program keeps the settings and counts once, as a lower bound.
      const two = snapshot();
      two.generation = 8;
      const sibling = addProcess(two, "7");
      const siblingEntry = matched(1, "VPN client", "A note", proofOf(sibling));
      const mixed = project(envelope([siblingEntry], [
        target(proofOf(sibling), { nameId: NAME(1) }),
        // The service calls this process another program; this page holds the first program's pair for it.
        target({ ...proofOf(two.processes[0]), ...differs }, { key: HEX("5"), binding: HEX("6") })
      ], { resolvedAgainst }), two);
      assert.equal(mixed.coverage.behind, true);
      assert.deepEqual([mixed.process.get(sibling.id), mixed.process.get(two.processes[0].id), mixed.program(sibling.id).count, mixed.program(two.processes[0].id), mixed.rows[0].covered], ["VPN client", null, 1, null, 1]);
      assert.equal(managerRows(mixed)[0].scope, "Covers every process started from server in /fixture/project, now and later. At least 1 listed now; the list of saved names is being read again.");
      assert.deepEqual(groups(two, mixed).allGroups.map(row => [row.id, row.name]).sort(), [[two.processes[0].id, "worker-preview"], [sibling.id, "VPN client"]].sort());
      // Once the same envelope proves the pair this page holds, the count is exact again.
      const agreed = project(envelope([siblingEntry], [target(proofOf(sibling), { nameId: NAME(1) }), target(proofOf(two.processes[0]), { nameId: NAME(1) })], { resolvedAgainst }), two);
      assert.deepEqual([agreed.coverage.behind, managerRows(agreed)[0].scope], [false, "Covers every process started from server in /fixture/project, now and later. 2 listed now."]);
    }
  }
  // Two descriptors for one record, one nameable and one not, in either order: the page keeps one of them and cannot
  // tell which holds, so the count is a lower bound. The service does not send such a pair; a count must not rest on it.
  {
    const QUALIFIED_ZERO = "None confirmed yet; the list of saved names is being read again.";
    const tail = names => managerRows(names)[0].scope.replace(/^.*now and later\. |^.*such a process is listed\. /, "");
    const twice = snapshot();
    const [first] = twice.processes;
    const other = { ...proofOf(first), cwd: "/fixture/elsewhere" };
    const nameable = target(other, { key: HEX("1"), binding: HEX("2") }), unnameable = refused(first.id, "unrepresentable");
    for (const pair of [[nameable, unnameable], [unnameable, nameable]]) {
      const mixed = project(envelope([settings(1, "Elsewhere", "")], pair), twice);
      assert.deepEqual([mixed.target("process", first.id).reason, mixed.coverage.behind, tail(mixed)], ["ambiguous", true, QUALIFIED_ZERO]);
    }
  }
  // A process the service cannot name has a descriptor with its reason and no proof to confirm: it qualifies nothing.
  const data = snapshot();
  const refusedOnly = project(envelope([settings(1, "VPN client", "")], [refused(data.processes[0].id, "unrepresentable")]), data);
  assert.deepEqual([refusedOnly.coverage.behind, tail(refusedOnly)], [false, "None is listed now."]);
});

test("a process entry whose stored binding does not match says that, and no cause the page cannot see", () => {
  assert.equal(PROCESS_CHANGED, "The binding saved with these settings does not match the program listed at their place, which this page cannot explain. The settings are applied to no process until you choose a record or remove them.");
  // A names file edited by hand: the key is the program's, the binding is another valid digest. Every listening process
  // is fully identified, so the service reports the entry as changed with the processes at its place and matches none.
  const data = snapshot();
  const [process] = data.processes;
  const worker = addProcess(data, "7");
  const entry = settings(1, "VPN client", "A note", { resolution: "changed", candidateIds: [process.id, worker.id] });
  const names = project(envelope([entry], [target(proofOf(process)), target(proofOf(worker))]), data);
  const [row] = managerRows(names);
  assert.deepEqual([row.resolution, row.tone], [PROCESS_CHANGED, "attention"]);
  // It is not the sentence of an entry that could not be compared: nothing here was unreadable.
  assert.notEqual(row.resolution, PROCESS_UNVERIFIED);
  assert.doesNotMatch(row.resolution, /could not be identified|cannot be checked|unreadable|listener|edited by hand/);
  assert.deepEqual(resolutionText({ kind: "process", resolution: "changed", evidence: "dated" }), { text: `${PROCESS_CHANGED} This rests on an observation that is not fresh now.`, tone: "attention" });
  assert.deepEqual(resolutionText({ kind: "process", resolution: "unverified", evidence: "current" }), { text: PROCESS_UNVERIFIED, tone: "unknown" });
  // The settings are withheld from every process at the place, and the list states the program that is there now.
  assert.deepEqual(groups(data, names).allGroups.map(found => [found.name, found.named, found.note]), [["worker-preview", false, ""], ["worker-preview", false, ""]]);
  assert.deepEqual([names.process.entry(process.id), names.process.entry(worker.id), names.rows[0].covered, names.rows[0].record], [null, null, 0, null]);
  assert.equal(row.identity, `Now reported there: ${SERVER} · Directory ${PROJECT}`);
  assert.match(row.scope, /^Covers every process started from the executable and directory it was saved for\. .* How many are listed now is unknown\.$/);
  // Choose record offers the program at the entry's place once and first, and an unrelated program after it.
  const other = addProcess(data, "9", { executablePath: "/fixture/tools/other" });
  const wider = project(envelope([entry], [target(proofOf(process)), target(proofOf(worker)), target(proofOf(other))]), data);
  const choices = targetChoices(wider, wider.rows[0]);
  assert.deepEqual(choices.choices.map(choice => [choice.recordId, choice.title, choice.binding]), [[process.id, SERVER, HEX("2")], [other.id, "/fixture/tools/other", HEX("4")]]);
  assert.deepEqual(reassociationTargets(wider, wider.rows[0]).held, 0);
  // The drawer of a process at that place offers no second entry and points to Saved names.
  for (const id of [process.id, worker.id]) assert.deepEqual([nameEditing(names, "process", id).form, nameEditing(names, "process", id).note], [false, PROCESS_HELD]);
  assert.match(PROCESS_HELD, /In Saved names, use Choose record to give those settings to this program, or remove them\.$/);
  // Another entry is not offered a program at the place of this one.
  const second = project(envelope([entry, settings(2, "Elsewhere", "")], [target(proofOf(process)), target(proofOf(worker)), target(proofOf(other))]), data);
  assert.deepEqual([targetChoices(second, second.rows[1]).choices.map(choice => choice.recordId), reassociationTargets(second, second.rows[1]).held], [[other.id], 1]);
  // An entry without a name reads the same and is listed as an unnamed process.
  const unnamed = project(envelope([settings(1, "", "Only a note", { resolution: "changed", candidateIds: [process.id] })], [target(proofOf(process)), target(proofOf(worker))]), data);
  assert.deepEqual([managerRows(unnamed)[0].name, managerRows(unnamed)[0].resolution, nameEditing(unnamed, "process", process.id).note], [UNNAMED_PROCESS, PROCESS_CHANGED, PROCESS_HELD]);
});
