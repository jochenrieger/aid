import test from "node:test";
import assert from "node:assert/strict";
import { SCHEDULED_PROOF_FIELDS, SCHEDULED_TARGET_REASONS, scheduledIdentity, scheduledProofMatches } from "../static/scheduled-aliases.js";
import { TARGET_REASONS, projectNames, validateNames } from "../static/names-model.js";
import { nameEditing } from "../static/names-view.js";
import { definitionCurrent } from "../static/model.js";
import { snapshot, stamp, START } from "./fixtures.mjs";

const context = (extra = {}) => ({ now: START + 1000, receivedAt: stamp(0), uncertain: false, ...extra });
const source = data => data.sources.find(item => item.id === "launchd-definitions");
const NAME_ID = "0".repeat(31) + "1";
// The proof the service serves for a definition: its ID, its filename and its declared label.
const proofOf = definition => ({ id: definition.id, fileName: definition.fileName, label: definition.label });
// An authored names envelope in the service's shape: one saved name matched to the file the proof describes.
function saved(data, proof = proofOf(data.launchdDefinitions[0]), name = "My interval work") {
  return validateNames({
    namesSchemaVersion: "2", hostId: data.host.id, mode: data.mode, available: true, reason: null, persistent: true, revision: 1,
    resolvedAgainst: { collectorInstance: data.collectorInstance, generation: data.generation },
    names: [{ nameId: NAME_ID, kind: "scheduled", name, note: "", hidden: false, revision: 1, savedAt: stamp(0), resolution: "matched", evidence: "current", record: proof, candidateIds: [] }],
    targets: [{ kind: "scheduled", recordId: proof.id, nameable: true, reason: null, current: true, key: "1".repeat(64), binding: "2".repeat(64), nameId: NAME_ID, record: proof }],
    targetsTruncated: false
  });
}
const project = (view, data, ctx = context()) => projectNames({ view, problem: null }, data, ctx);

test("a saved name heads exactly the file it was given to, and a second file that declares the same label stays unnamed", () => {
  const data = snapshot(), [file] = data.launchdDefinitions, twin = data.launchdDefinitions[4];
  const original = structuredClone(data);
  assert.deepEqual(SCHEDULED_PROOF_FIELDS, ["id", "fileName", "label"]);
  assert.equal(twin.label, file.label, "two files declare one label");
  assert.notEqual(twin.fileName, file.fileName);
  const names = project(saved(data), data);
  assert.deepEqual(data.launchdDefinitions.map(definition => names.scheduled.get(definition.id)), ["My interval work", null, null, null, null, null]);
  assert.deepEqual(names.scheduled.entry(file.id), { nameId: NAME_ID, name: "My interval work", note: "", hidden: false, revision: 1 });
  assert.equal(scheduledProofMatches(proofOf(file), twin), false, "the label alone attaches nothing");
  // The identity stated for a name is the declared label with its file, so the two files stay apart.
  assert.deepEqual(scheduledIdentity(proofOf(file)), { title: "sample.interval", detail: `Definition file ${file.fileName}` });
  assert.notDeepEqual(scheduledIdentity(proofOf(twin)), scheduledIdentity(proofOf(file)));
  assert.deepEqual(data, original, "a name never changes the snapshot");
});

test("a file whose label is unknown, unreadable or another one carries no name, and no earlier label is assumed", () => {
  const data = snapshot(), [file] = data.launchdDefinitions;
  const view = saved(data);
  for (const [reason, change] of [
    ["unreadable file", { label: null, parseStatus: "unparsed", definitionPresent: null, issues: ["definition-file-unavailable"] }],
    ["no job definition", { label: null, parseStatus: "empty-dictionary" }],
    ["another declared label", { label: "sample.other" }],
    ["another filename", { fileName: "renamed.plist" }],
    ["another record ID", { id: "9".repeat(64) }]
  ]) {
    const page = structuredClone(data);
    Object.assign(page.launchdDefinitions[0], change);
    const names = project(view, page);
    assert.deepEqual(page.launchdDefinitions.map(definition => names.scheduled.get(definition.id)), [null, null, null, null, null, null], reason);
    assert.equal(names.scheduled.get(file.id), null, reason);
    // The service's description is no target on this page: nothing is edited through it.
    if (change.id === undefined) assert.deepEqual([names.target("scheduled", file.id).verified, names.target("scheduled", file.id).binding, nameEditing(names, "scheduled", file.id).form], [false, null, false], reason);
  }
  // A file without a known label has no identity a form could be opened on, whatever was known before.
  const unread = structuredClone(data);
  Object.assign(unread.launchdDefinitions[0], { label: null, parseStatus: "unparsed" });
  assert.equal(project(view, unread).proof("scheduled", file.id), null);
  assert.equal(typeof project(view, data).proof("scheduled", file.id), "string");
  // A proof the service gave for another label never moves the name to the file this page shows.
  assert.equal(project(saved(data, { ...proofOf(file), label: "sample.other" }), data).scheduled.get(file.id), null);
});

test("a name stays on dated definition evidence, and this page's own freshness decides whether the file can be edited", () => {
  const fresh = snapshot(), id = fresh.launchdDefinitions[0].id;
  assert.equal(project(saved(fresh), fresh).target("scheduled", id).current, true, "a partial source still gives current records");
  for (const [reason, mutate, ctx] of [
    ["stale source", data => { source(data).freshness = "stale"; }, context()],
    ["unavailable source", data => { source(data).availability = "unavailable"; }, context()],
    ["carried record", data => { data.launchdDefinitions[0].observedAt = stamp(-1000); }, context()],
    ["expired TTL", () => {}, context({ now: START + 90001 })],
    ["retained snapshot", () => {}, context({ uncertain: true })]
  ]) {
    const data = snapshot();
    mutate(data);
    assert.equal(definitionCurrent(data.launchdDefinitions[0], source(data), ctx), false, reason);
    const names = project(saved(data), data, ctx);
    assert.equal(names.scheduled.get(id), "My interval work", `${reason}: the name is kept on the dated record`);
    assert.equal(names.target("scheduled", id).current, false, `${reason}: no fresh target`);
  }
  // A record omitted from a partial observation proves nothing: its name is listed and shown on no other file.
  const partial = snapshot();
  const view = saved(partial);
  Object.assign(view.names[0], { resolution: "not-present", evidence: "partial", record: null });
  view.targets = [];
  const omitted = snapshot();
  omitted.launchdDefinitions = omitted.launchdDefinitions.slice(1);
  const names = project(validateNames(view), omitted);
  assert.deepEqual(omitted.launchdDefinitions.map(definition => names.scheduled.get(definition.id)), [null, null, null, null, null]);
  assert.deepEqual(names.rows.map(row => [row.name, row.resolution, row.evidence, row.record]), [["My interval work", "not-present", "partial", null]]);
});

test("every reason the service gives for not naming a file has its sentence", () => {
  // Two reasons of the closed set belong to a listening process alone; every other one can be given for a file.
  const processOnly = ["executable-unknown", "directory-unknown"];
  assert.deepEqual(Object.keys(SCHEDULED_TARGET_REASONS).sort(), TARGET_REASONS.filter(reason => !processOnly.includes(reason)).sort());
  assert.deepEqual(processOnly.filter(reason => !TARGET_REASONS.includes(reason)), []);
  const data = snapshot(), id = data.launchdDefinitions[3].id;
  for (const reason of Object.keys(SCHEDULED_TARGET_REASONS)) {
    const view = saved(data);
    view.targets.push({ kind: "scheduled", recordId: id, nameable: false, reason, current: true, key: null, binding: null, nameId: null, record: null });
    const editing = nameEditing(project(validateNames(view), data), "scheduled", id);
    assert.equal(editing.form, false, reason);
    assert.equal(editing.note, `Unavailable: ${SCHEDULED_TARGET_REASONS[reason]}.`, reason);
  }
});
