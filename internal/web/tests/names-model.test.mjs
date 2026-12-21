import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import {
  NAME_BYTES, NO_NAMES, nameWriteOutcome, openNameForm, projectNames, confirmsEdit, reassociationTargets, settleNameForm, validateName, validateNames, validateNamesEdit
} from "../static/names-model.js";
import {
  divergedText, editingPause, goneNameText, managerCountText, managerRows, nameEditing, nameOutcomeText, nameStorageText, namesNotice, targetChoices
} from "../static/names-view.js";
import { DataError, validateSnapshot } from "../static/model.js";
import { snapshot, stamp, START } from "./fixtures.mjs";

// Authored envelopes in the service's shape; no name, key or binding comes from a host.
const HEX = character => character.repeat(64);
const NAME = number => number.toString(16).padStart(32, "0");
const context = (extra = {}) => ({ now: START + 1000, receivedAt: stamp(0), uncertain: false, ...extra });
const scheduledProof = definition => ({ id: definition.id, fileName: definition.fileName, label: definition.label });
const routeProof = ({ observedAt, ...configured }) => configured;
const target = (kind, record, extra = {}) => ({ kind, recordId: record.id, nameable: true, reason: null, current: true, key: HEX("1"), binding: HEX("2"), nameId: null, record, ...extra });
const refused = (kind, recordId, reason) => ({ kind, recordId, nameable: false, reason, current: true, key: null, binding: null, nameId: null, record: null });
const saved = (number, kind, name, extra = {}) => ({ nameId: NAME(number), kind, name, note: "", hidden: false, revision: number, savedAt: stamp(0), resolution: "not-present", evidence: "current", record: null, candidateIds: [], ...extra });
const matched = (number, kind, name, record, extra = {}) => saved(number, kind, name, { resolution: "matched", record, ...extra });
const envelope = (names = [], targets = [], extra = {}) => ({
  namesSchemaVersion: "2", hostId: "synthetic-host", mode: "fixture", available: true, reason: null, persistent: false,
  revision: Math.max(0, ...names.map(row => row.revision)), resolvedAgainst: { collectorInstance: "synthetic-instance", generation: 1 },
  names, targets, targetsTruncated: false, ...extra
});
const held = (view, extra = {}) => ({ view, problem: null, pending: false, busy: false, receivedAt: stamp(0), ...extra });
// One scheduled name on the first definition and one route name on the route, both matched and listed as targets.
function named() {
  const data = snapshot();
  const [job] = data.launchdDefinitions, [route] = data.exposures;
  const view = envelope(
    [matched(1, "scheduled", "Nightly sync", scheduledProof(job)), matched(2, "route", "Blog preview", routeProof(route))],
    [target("scheduled", scheduledProof(job), { nameId: NAME(1) }), target("route", routeProof(route), { nameId: NAME(2), key: HEX("3"), binding: HEX("4") })]);
  return { data, job, route, view };
}

test("a name is taken or refused exactly as the service's shared vectors say", () => {
  const file = JSON.parse(readFileSync(new URL("../../names/testdata/name-vectors.json", import.meta.url), "utf8"));
  assert.equal(file.maxBytes, NAME_BYTES);
  assert.ok(file.vectors.length > 0);
  for (const vector of file.vectors) {
    const input = vector.input ?? vector.repeat.unit.repeat(vector.repeat.count);
    const checked = validateName(input);
    if (vector.accepted) assert.deepEqual(checked, { name: vector.name ?? input, problem: null }, vector.case);
    else assert.deepEqual(checked, { name: null, problem: vector.reason }, vector.case);
  }
  // Text that has no UTF-8 form cannot be written into a JSON vector; the service refuses its bytes as characters.
  for (const lone of [String.fromCharCode(0xd800), `a${String.fromCharCode(0xdfff)}b`, null, 1, {}]) assert.deepEqual(validateName(lone), { name: null, problem: "characters" });
});

test("the Go-serialized answer to an edit validates with its subject, and a page that knows only the read shape does not take it for an envelope", () => {
  const read = JSON.parse(readFileSync(new URL("./names-shaped.json", import.meta.url), "utf8"));
  const answer = JSON.parse(readFileSync(new URL("./names-edit-shaped.json", import.meta.url), "utf8"));
  // The answer has the members of a read and one more.
  assert.deepEqual(Object.keys(answer).filter(key => !Object.hasOwn(read, key)), ["subject"]);
  assert.deepEqual(Object.keys(read).filter(key => !Object.hasOwn(answer, key)), []);
  const edit = validateNamesEdit(structuredClone(answer));
  assert.deepEqual([edit.subject, Object.hasOwn(edit.envelope, "subject"), edit.envelope.namesSchemaVersion], [NAME(4), false, "2"]);
  // The subject is the entry the edit wrote: listed, under the revision of the edit, with the choice it set.
  const written = edit.envelope.names.find(row => row.nameId === edit.subject);
  assert.deepEqual([written.kind, written.hidden, written.revision, edit.envelope.revision], ["process", true, 5, 5]);
  assert.deepEqual(validateNames(structuredClone(edit.envelope)), edit.envelope, "without its subject the answer is a read envelope");
  assert.equal(confirmsEdit(edit, { removes: false, nameId: NAME(4) }), true);
  for (const [what, request] of [["another entry", { removes: false, nameId: NAME(3) }], ["a removal of the listed entry", { removes: true, nameId: NAME(4) }]]) {
    assert.equal(confirmsEdit(edit, request), false, what);
  }
  assert.equal(confirmsEdit(edit, { removes: false, nameId: null }), true, "a creation is confirmed by a listed subject");
  assert.equal(confirmsEdit({ ...edit, subject: NAME(9) }, { removes: false, nameId: null }), false, "a subject the answer does not list writes nothing");
  assert.equal(confirmsEdit({ ...edit, subject: NAME(9) }, { removes: true, nameId: NAME(9) }), true, "a removed entry is not listed");
  // The read validator refuses the answer whole: the page before this member read an edit answer with it, so an older
  // open page reports the outcome as unknown and reads the names again. Nothing is half applied.
  assert.throws(() => validateNames(structuredClone(answer)), error => error instanceof DataError && error.code === "invalid");
  // The edit validator refuses a read, a subject outside its form, and a store that takes no edit.
  const invalid = (what, value) => assert.throws(() => validateNamesEdit(value), error => error instanceof DataError && error.code === "invalid", what);
  invalid("a read answer", structuredClone(read));
  for (const subject of ["", "first", "A".repeat(32), HEX("a"), 4, null, [NAME(4)], { nameId: NAME(4) }]) invalid(`subject ${JSON.stringify(subject)}`, { ...structuredClone(answer), subject });
  invalid("an inherited subject", Object.create({ subject: NAME(4) }, Object.getOwnPropertyDescriptors(structuredClone(read))));
  invalid("an unknown member beside the subject", { ...structuredClone(answer), removed: false });
  invalid("an unavailable store", { ...structuredClone(answer), available: false });
  invalid("a store that takes no edit", { ...structuredClone(answer), reason: "durability-uncertain" });
  invalid("a missing member of the envelope", (({ targets, ...rest }) => rest)(structuredClone(answer)));
  for (const value of [null, undefined, [], "names", 5]) invalid(String(value), value);
  // Another format is the schema error, as for a read.
  assert.throws(() => validateNamesEdit({ ...structuredClone(answer), namesSchemaVersion: "3" }), error => error instanceof DataError && error.code === "schema");
});

test("the Go-serialized names envelope validates, and its proofs are confirmed only on the snapshot they describe", () => {
  const live = validateSnapshot(JSON.parse(readFileSync(new URL("./live-shaped.json", import.meta.url), "utf8")));
  const view = validateNames(JSON.parse(readFileSync(new URL("./names-shaped.json", import.meta.url), "utf8")));
  assert.deepEqual([view.hostId, view.mode, view.resolvedAgainst.collectorInstance], [live.host.id, live.mode, live.collectorInstance]);
  const at = Date.parse(live.generatedAt);
  const names = projectNames(held(view), live, { now: at + 1000, receivedAt: live.generatedAt, uncertain: false });
  assert.equal(names.status, "ready");
  // The scheduled name was given to the one parsed definition and is shown on it alone.
  const parsed = live.launchdDefinitions.filter(definition => definition.label !== null);
  assert.equal(parsed.length, 1);
  assert.deepEqual(live.launchdDefinitions.map(definition => names.scheduled.get(definition.id)), live.launchdDefinitions.map(definition => definition === parsed[0] ? "Synthetic nightly job" : null));
  assert.deepEqual(names.target("scheduled", parsed[0].id).current, true);
  // The envelope was resolved after one route was reconfigured and one removed. This page still holds the earlier
  // snapshot: neither route name is shown, the reconfigured route is no confirmed target, and every other one is.
  assert.deepEqual(view.names.map(row => [row.kind, row.resolution]), [["scheduled", "matched"], ["route", "changed"], ["route", "not-present"], ["process", "matched"]]);
  assert.deepEqual(live.exposures.map(route => names.route.get(route.id)), live.exposures.map(() => null));
  const [changedId] = view.names[1].candidateIds;
  for (const route of live.exposures) {
    const described = names.target("route", route.id);
    if (described === null || !described.nameable) continue;
    assert.equal(described.verified, route.id !== changedId, route.id);
  }
  assert.equal(names.target("route", changedId).binding, null, "an unconfirmed description hands out no binding to edit with");
  assert.equal(live.exposures.filter(route => names.target("route", route.id) === null).length, 1, "the removed route has no description");
  // The envelope was also resolved after both processes were confirmed as listener owners. This page still holds the
  // snapshot in which neither has an executable path, a directory or a confirmed listener: the settings are shown on
  // no process, and the list states no path for them.
  const [program] = view.names.filter(row => row.kind === "process");
  assert.deepEqual([program.name, program.note, program.hidden, program.record.executablePath, program.record.cwd],
    ["Synthetic program", "Synthetic note of a program", false, "/fixture/tools/server", "/fixture/project"]);
  const described = view.targets.filter(target => target.kind === "process");
  assert.deepEqual(described.map(target => [target.nameable, target.nameId]), [[true, program.nameId], [true, null]]);
  assert.deepEqual(live.processes.map(process => [process.executablePath, process.cwd, names.process.entry(process.id), names.program(process.id)]),
    live.processes.map(() => [null, null, null, null]));
  for (const target of described) assert.deepEqual([names.target("process", target.recordId).verified, names.target("process", target.recordId).binding], [false, null]);
  const listed = managerRows(names).find(row => row.kind === "process");
  assert.deepEqual([listed.name, listed.note, listed.identity, listed.row.record, listed.row.covered], ["Synthetic program", "Synthetic note of a program", "", null, 0]);
  assert.equal(listed.scope, "Covers every process started from the program and folder it was saved for. AID does not store either; both are shown while such a process is listed. None is listed now.");
});

test("an envelope outside its closed shape is refused whole", () => {
  const { view } = named();
  assert.equal(validateNames(structuredClone(view)).names.length, 2);
  const broken = mutate => { const copy = structuredClone(view); mutate(copy); return copy; };
  assert.throws(() => validateNames(broken(v => { v.namesSchemaVersion = "3"; })), error => error instanceof DataError && error.code === "schema");
  for (const [reason, mutate] of [
    ["unknown member", v => { v.token = "x"; }], ["missing member", v => { delete v.targetsTruncated; }],
    ["unknown mode", v => { v.mode = "remote"; }], ["unknown reason", v => { v.reason = "sleeping"; }],
    ["unsafe revision", v => { v.revision = 2 ** 53; }], ["entry revision beyond the global one", v => { v.names[0].revision = 9; }],
    ["repeated name ID", v => { v.names[1].nameId = v.names[0].nameId; }], ["unknown kind", v => { v.names[0].kind = "process"; }],
    ["unknown resolution", v => { v.names[0].resolution = "stopped"; }], ["unknown evidence", v => { v.names[0].evidence = "fresh"; }],
    ["a name the service would refuse", v => { v.names[0].name = " padded "; }], ["a name with a format character", v => { v.names[0].name = `a${String.fromCodePoint(0x200d)}b`; }],
    ["matched without a proof", v => { v.names[0].record = null; }], ["a proof on a name that is not matched", v => { v.names[0].resolution = "changed"; }],
    ["proof with a timestamp", v => { v.names[1].record.observedAt = stamp(0); }], ["proof missing a configured field", v => { delete v.names[1].record.funnel; }],
    ["scheduled proof without a label", v => { v.names[0].record.label = null; }], ["candidate that is no record ID", v => { v.names[0].candidateIds = ["x"]; }],
    ["nameable target without a binding", v => { v.targets[0].binding = null; }], ["target proof of another record", v => { v.targets[0].recordId = HEX("9"); }],
    ["refused target with a key", v => { Object.assign(v.targets[0], { nameable: false, reason: "not-parsed", binding: null, record: null, nameId: null }); }],
    ["unknown target reason", v => { v.targets[0] = { ...refused("scheduled", HEX("9"), "asleep") }; }],
    ["a target naming an unknown name", v => { v.targets[0].nameId = NAME(9); }], ["two targets with one name", v => { v.targets.push({ ...v.targets[0], recordId: HEX("9"), record: { ...v.targets[0].record, id: HEX("9") } }); }],
    ["a nameable record listed twice", v => { v.targets.push({ ...v.targets[1], nameId: null }); }],
    ["names in an unavailable store", v => { v.available = false; v.reason = "malformed"; }],
    ["an unavailable store without a reason", v => { Object.assign(v, { available: false, revision: 0, names: [], targets: [] }); }]
  ]) assert.throws(() => validateNames(broken(mutate)), error => error instanceof DataError && error.code === "invalid", reason);
  // The two shapes of a store that is not fully usable are accepted as they are.
  assert.equal(validateNames(envelope([], [], { available: false, reason: "unsafe-file", persistent: true })).available, false);
  assert.equal(validateNames(broken(v => { v.reason = "durability-uncertain"; })).reason, "durability-uncertain");
});

test("names are shown only for the host, mode and collector the snapshot is from", () => {
  const { data, job, route, view } = named();
  const names = projectNames(held(view), data, context());
  assert.deepEqual([names.status, names.editable, names.scheduled.get(job.id), names.route.get(route.id)], ["ready", true, "Nightly sync", "Blog preview"]);
  assert.deepEqual(names.scheduled.entry(job.id), { nameId: NAME(1), name: "Nightly sync", note: "", hidden: false, revision: 1 });
  for (const [problem, mutate] of [
    ["identity", v => { v.hostId = "another-host"; }], ["identity", v => { v.mode = "live"; }],
    ["collector", v => { v.resolvedAgainst.collectorInstance = "another-run"; }]
  ]) {
    const other = structuredClone(view);
    mutate(other);
    const refusedNames = projectNames(held(other), data, context());
    assert.deepEqual([refusedNames.status, refusedNames.problem, refusedNames.editable, refusedNames.scheduled.get(job.id), refusedNames.route.get(route.id), refusedNames.rows.length, refusedNames.target("route", route.id)],
      ["failed", problem, false, null, null, 0, null]);
  }
  // An equal generation attaches nothing by itself, and another generation withholds nothing.
  const later = structuredClone(view);
  later.resolvedAgainst.generation = 99;
  assert.equal(projectNames(held(later), data, context()).scheduled.get(job.id), "Nightly sync");
  // Before the first read and after a failed one there is nothing to show and nothing to edit.
  assert.deepEqual([NO_NAMES.status, NO_NAMES.editable, NO_NAMES.scheduled.get(job.id)], ["loading", false, null]);
  assert.deepEqual([projectNames(held(null), data, context()).status, projectNames(held(null, { problem: "network" }), data, context()).status], ["loading", "failed"]);
});

test("a view that is not refreshed, a retained snapshot and a store that takes no edit keep names readable and offer no edit", () => {
  const { data, job, view } = named();
  for (const [heldView, ctx, status] of [
    [held(view, { problem: "network" }), context(), "ready"],
    [held(view), context({ uncertain: true }), "ready"],
    [held({ ...view, reason: "durability-uncertain" }), context(), "read-only"]
  ]) {
    const names = projectNames(heldView, data, ctx);
    assert.deepEqual([names.status, names.editable, names.scheduled.get(job.id)], [status, false, "Nightly sync"]);
    assert.notEqual(editingPause(names, ctx.uncertain), "");
  }
  const gone = projectNames(held(envelope([], [], { available: false, reason: "malformed", persistent: true })), data, context());
  assert.deepEqual([gone.status, gone.reason, gone.editable, gone.rows.length], ["unavailable", "malformed", false, 0]);
  assert.match(namesNotice(gone), /unavailable.*not changed.*The rest of the page is not affected/);
  assert.match(namesNotice(projectNames(held({ ...view, reason: "durability-uncertain" }), data, context())), /saved to disk.*not edit them until AID restarts/);
  assert.match(namesNotice(projectNames(held({ ...view, targetsTruncated: true }), data, context())), /cannot be named or selected/);
  assert.equal(namesNotice(projectNames(held(view), data, context())), "");
});

test("an edit's answer is saved only when the service accepted it; a refusal names what stayed, and anything else is unknown", () => {
  assert.deepEqual(nameWriteOutcome(409, "revision-conflict"), { outcome: "conflict", code: "revision-conflict" });
  for (const [status, code] of [[409, "needs-reassociation"], [409, "target-named"], [409, "target-missing"], [409, "target-not-fresh"], [409, "target-changed"],
    [409, "entry-limit"], [409, "revision-limit"], [422, "name-invalid"], [422, "target-unnameable"], [422, "target-ambiguous"], [422, "kind-mismatch"],
    [400, "bad-request"], [403, "origin-required"], [403, "unexpected-origin"], [413, "body-limit"], [415, "unsupported-media-type"]]) {
    assert.deepEqual(nameWriteOutcome(status, code), { outcome: "refused", code }, code);
  }
  // The store took no write: nothing changed.
  for (const code of ["names-write-failed", "names-unavailable"]) assert.deepEqual(nameWriteOutcome(503, code), { outcome: "failed", code });
  // The edit may have been committed: a response that did not fit follows the write, and so does a failed directory sync.
  for (const [status, code] of [[503, "response-limit"], [503, "names-write-uncertain"], [503, undefined], [500, "names-write-failed"], [409, "something-new"], [200, "revision-conflict"], [502, null]]) {
    assert.deepEqual(nameWriteOutcome(status, code), { outcome: "unknown", code: null }, `${status} ${code}`);
  }
  const { data, view } = named();
  const fixture = projectNames(held(view), data, context()), disk = projectNames(held({ ...view, persistent: true }), data, context());
  // Only the accepted answer is worded as done, and a fixture never says saved to disk.
  assert.match(nameOutcomeText({ outcome: "saved", code: null }, "save", disk), /^Saved\./);
  assert.match(nameOutcomeText({ outcome: "saved", code: null }, "save", fixture), /memory.*not saved to disk/);
  assert.match(nameStorageText(fixture), /memory only.*not saved to disk/);
  assert.match(nameStorageText(disk), /Nothing is saved in the browser/);
  for (const result of [nameWriteOutcome(503, "names-write-failed"), nameWriteOutcome(503, "names-unavailable"), nameWriteOutcome(409, "revision-conflict"),
    nameWriteOutcome(422, "name-invalid"), nameWriteOutcome(503, "response-limit"), { outcome: "busy", code: null }, { outcome: "unavailable", code: null }]) {
    for (const action of ["save", "remove", "reassociate"]) assert.doesNotMatch(nameOutcomeText(result, action, disk), /^(Saved|Name removed|The name now belongs)/);
  }
  assert.match(nameOutcomeText(nameWriteOutcome(503, "response-limit"), "save", disk), /^AID did not confirm the change.*may or may not have been saved/);
  assert.match(nameOutcomeText(nameWriteOutcome(503, "names-write-failed"), "save", disk), /Nothing changed/);
  assert.match(nameOutcomeText(nameWriteOutcome(422, "name-invalid"), "save", disk), /joiner inside some combined emoji/);
  assert.match(nameOutcomeText(nameWriteOutcome(409, "revision-conflict"), "save", disk), /Your text is kept/);
  assert.doesNotMatch(nameOutcomeText(nameWriteOutcome(409, "revision-conflict"), "remove", disk), /another browser|text is kept/);
  // A name that left the list under an open panel is stated as that alone: no browser is blamed and no edit is said to have been made or not.
  for (const mode of ["rename", "remove", "target"]) {
    assert.match(goneNameText("Nightly sync", mode), /^The name “Nightly sync” is no longer saved\./);
    assert.doesNotMatch(goneNameText("Nightly sync", mode), /browser|not made|Not /);
  }
});

test("a draft keeps the revision it was opened on, and a form without one follows the service", () => {
  // A form of a scheduled job or a route has one field: its draft is the name, the note it rests on is empty and it has no hidden choice.
  const typed = name => ({ name });
  const first = { nameId: NAME(1), name: "Nightly sync", revision: 3 };
  const form = openNameForm(first);
  assert.deepEqual(form, { nameId: NAME(1), revision: 3, base: { name: "Nightly sync", note: "", hidden: false } });
  assert.deepEqual(openNameForm(null), { nameId: null, revision: 0, base: { name: "", note: "", hidden: false } });
  // A poll that changes nothing leaves the form and the field alone.
  assert.deepEqual(settleNameForm(form, first, typed("Nightly sy")), { form, value: null, diverged: false });
  // Another browser renamed it: a field that still shows the saved text takes the new one.
  const renamed = { nameId: NAME(1), name: "Weekly sync", revision: 7 };
  assert.deepEqual(settleNameForm(form, renamed, typed(" Nightly sync ")), { form: openNameForm(renamed), value: { name: "Weekly sync", note: "", hidden: false }, diverged: false });
  // A draft is never replaced, and its revision is not moved under it: the next edit conflicts unless the user chooses.
  assert.deepEqual(settleNameForm(form, renamed, typed("My draft")), { form, value: null, diverged: true });
  assert.match(divergedText(renamed), /changed in another browser and is now “Weekly sync”.*Your text is kept/);
  // Removed elsewhere, or removed and created again: the old revision is never reused for the new entry.
  assert.deepEqual(settleNameForm(form, null, typed("My draft")), { form, value: null, diverged: true });
  assert.match(divergedText(null), /removed in another browser.*Your text is kept/);
  assert.deepEqual(settleNameForm(form, { nameId: NAME(2), name: "Other", revision: 9 }, typed("My draft")).diverged, true);
  assert.deepEqual(settleNameForm(form, null, typed("Nightly sync")), { form: openNameForm(null), value: { name: "", note: "", hidden: false }, diverged: false });
  // The form's own accepted save: the field holds the saved text, so the form rests on the new revision.
  assert.deepEqual(settleNameForm(form, renamed, typed("  Weekly sync ")), { form: openNameForm(renamed), value: null, diverged: false });
  // A pending removal or record choice has no text of its own: any change under it is stated.
  assert.equal(settleNameForm(form, renamed, null).diverged, true);
});

test("a saved name is moved only to a fresh, confirmed, unnamed record of its own kind", () => {
  const data = snapshot();
  const [first, second, third] = data.launchdDefinitions, [route] = data.exposures;
  const orphan = saved(3, "scheduled", "Old backup", { resolution: "changed", candidateIds: [third.id] });
  const view = envelope([matched(1, "scheduled", "Nightly sync", scheduledProof(first)), orphan], [
    target("scheduled", scheduledProof(first), { nameId: NAME(1) }),
    target("scheduled", scheduledProof(second), { key: HEX("5"), binding: HEX("6") }),
    target("scheduled", scheduledProof(third), { key: HEX("7"), binding: HEX("8") }),
    target("scheduled", { id: data.launchdDefinitions[4].id, fileName: data.launchdDefinitions[4].fileName, label: "sample.interval" }, { key: HEX("9"), binding: HEX("a"), current: false }),
    refused("scheduled", data.launchdDefinitions[3].id, "not-parsed"),
    target("route", routeProof(route), { key: HEX("b"), binding: HEX("c") })
  ]);
  const names = projectNames(held(validateNames(view)), data, context());
  const row = names.rows.find(candidate => candidate.nameId === NAME(3));
  const offered = reassociationTargets(names, row);
  // The record at the name's own place leads; the named one, the dated one, the unreadable one and the route are left out.
  assert.deepEqual(offered.targets.map(candidate => candidate.recordId), [third.id, second.id]);
  assert.equal(offered.owned, 1);
  const choices = targetChoices(names, row);
  assert.deepEqual(choices.choices.map(choice => [choice.title, choice.detail, choice.binding]), [
    ["sample.conditions", `Job file ${third.fileName}`, HEX("8")], ["sample.calendar", `Job file ${second.fileName}`, HEX("6")]]);
  assert.match(choices.note, /1 entry already has a saved name and is not listed here/);
  assert.deepEqual(targetChoices(names, row, "CALENDAR").choices.map(choice => choice.recordId), [second.id]);
  // A stale definitions source leaves no record current on this page, whatever the service said when it answered.
  data.sources.find(source => source.id === "launchd-definitions").freshness = "stale";
  const stale = projectNames(held(view), data, context());
  assert.deepEqual(reassociationTargets(stale, stale.rows[1]).targets, []);
  assert.match(targetChoices(stale, stale.rows[1]).note, /There is no current reading of a job file without a name/);
  assert.equal(stale.scheduled.get(first.id), "Nightly sync", "the name stays on the dated record");
});

test("a record at the place of a name that is not matched takes no new name and is offered to that name alone", () => {
  const data = snapshot();
  const [, second, third] = data.launchdDefinitions;
  // The third file declares another label than "Old backup" was given for: the name keeps the place and the record carries none.
  const view = envelope([saved(3, "scheduled", "Old backup", { resolution: "changed", candidateIds: [third.id] }), saved(4, "scheduled", "Elsewhere")], [
    target("scheduled", scheduledProof(third), { key: HEX("7"), binding: HEX("8") }),
    target("scheduled", scheduledProof(second), { key: HEX("5"), binding: HEX("6") })
  ]);
  const names = projectNames(held(validateNames(view)), data, context());
  // The service refuses a new name there for as long as the earlier one is kept, so Evidence offers no form and names the way out.
  const editing = nameEditing(names, "scheduled", third.id);
  assert.equal(editing.form, false);
  assert.match(editing.note, /“Old backup”.*Saved names.*Assign again/);
  assert.equal(nameEditing(names, "scheduled", second.id).form, true);
  // Its own name is offered the record, first; another name is not, and is told why.
  const [orphan, other] = names.rows;
  assert.deepEqual(reassociationTargets(names, orphan).targets.map(candidate => candidate.recordId), [third.id, second.id]);
  assert.deepEqual(targetChoices(names, other).choices.map(choice => choice.recordId), [second.id]);
  assert.match(targetChoices(names, other).note, /1 entry is in the place of another saved name and is not listed here/);
});

test("the saved names list qualifies every resolution and states no identity it could not confirm", () => {
  const data = snapshot();
  const [first, second] = data.launchdDefinitions;
  const view = envelope([
    matched(1, "scheduled", "Nightly sync", scheduledProof(first)),
    matched(2, "scheduled", "Dated job", scheduledProof(second), { evidence: "dated" }),
    saved(3, "scheduled", "Absent fresh"), saved(4, "scheduled", "Absent partial", { evidence: "partial" }),
    saved(5, "route", "Absent dated", { evidence: "dated" }), saved(6, "route", "Never observed", { evidence: "unknown" }),
    saved(7, "scheduled", "Unreadable", { resolution: "unverified", candidateIds: [data.launchdDefinitions[3].id] }),
    saved(8, "scheduled", "Twice", { resolution: "ambiguous", candidateIds: [HEX("7"), HEX("8")] })
  ], [target("scheduled", scheduledProof(first), { nameId: NAME(1) }), target("scheduled", scheduledProof(second), { nameId: NAME(2), key: HEX("5"), binding: HEX("6") }),
    refused("scheduled", data.launchdDefinitions[3].id, "not-parsed")]);
  const names = projectNames(held(validateNames(view)), data, context());
  const rows = managerRows(names);
  assert.deepEqual(rows.map(row => [row.name, row.kindLabel, row.tone]), [
    ["Nightly sync", "Scheduled job", "ok"], ["Dated job", "Scheduled job", "attention"], ["Absent fresh", "Scheduled job", "off"],
    ["Absent partial", "Scheduled job", "unknown"], ["Absent dated", "Route", "unknown"], ["Never observed", "Route", "unknown"],
    ["Unreadable", "Scheduled job", "unknown"], ["Twice", "Scheduled job", "attention"]]);
  assert.equal(rows[0].identity, `Given to: sample.interval · Job file ${first.fileName}`);
  // No stored label or path exists for a name without a record: its row is the name and its kind.
  for (const row of rows.slice(2)) assert.equal(row.identity, "", row.name);
  // Absence is never worded as a job that stopped or was removed.
  assert.match(rows[2].resolution, /latest complete reading\. That does not mean it was removed/);
  for (const row of rows.slice(3, 6)) assert.match(row.resolution, /that reading was incomplete|that reading is stale|has not read this source yet/);
  assert.match(rows[1].resolution, /as last seen\. The reading is stale/);
  // The filter matches the name, the kind and the confirmed identity.
  assert.deepEqual(managerRows(names, "route").map(row => row.name), ["Absent dated", "Never observed"]);
  assert.deepEqual(managerRows(names, "SAMPLE.INTERVAL").map(row => row.name), ["Nightly sync"]);
  assert.deepEqual([managerCountText(8, 8, 8, false), managerCountText(120, 120, 50, false), managerCountText(8, 2, 2, true), managerCountText(0, 0, 0, false)],
    ["8 saved names", "Showing 50 of 120 saved names", "2 of 8 saved names match", ""]);
  // A file that cannot be read as a job offers no form and says why.
  assert.deepEqual([nameEditing(names, "scheduled", data.launchdDefinitions[3].id).form, nameEditing(names, "scheduled", first.id).form], [false, true]);
  assert.match(nameEditing(names, "scheduled", data.launchdDefinitions[3].id).note, /not a readable job file/);
  assert.match(nameEditing(names, "scheduled", data.launchdDefinitions[2].id).note, /has not prepared this job file/);
});
