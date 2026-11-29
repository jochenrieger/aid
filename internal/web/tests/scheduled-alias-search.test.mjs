import test from "node:test";
import assert from "node:assert/strict";
import { projectNames, validateNames } from "../static/names-model.js";
import { overview } from "../static/overview-model.js";
import { snapshot, START, stamp } from "./fixtures.mjs";

const context = { now: START + 1000, receivedAt: stamp(0), uncertain: false };
// The saved scheduled names as the page projects them: one authored name in the service's envelope, matched to one file.
function savedNames(data, file, name) {
  const nameId = "0".repeat(31) + "1";
  const proof = { id: file.id, fileName: file.fileName, label: file.label };
  return projectNames({ problem: null, view: validateNames({
    namesSchemaVersion: "2", hostId: data.host.id, mode: data.mode, available: true, reason: null, persistent: true, revision: 1,
    resolvedAgainst: { collectorInstance: data.collectorInstance, generation: data.generation },
    names: [{ nameId, kind: "scheduled", name, note: "", hidden: false, revision: 1, savedAt: stamp(0), resolution: "matched", evidence: "current", record: proof, candidateIds: [] }],
    targets: [{ kind: "scheduled", recordId: file.id, nameable: true, reason: null, current: true, key: "1".repeat(64), binding: "2".repeat(64), nameId, record: proof }],
    targetsTruncated: false
  }) }, data, context).scheduled;
}

test("friendly-name search preserves exact labels, filenames and separate duplicate files", () => {
  const data = snapshot();
  const file = data.launchdDefinitions[0];
  const aliases = savedNames(data, file, "My daily notes");
  assert.deepEqual(overview(data, "daily notes", context, aliases).definitions.map(row => row.id), [file.id]);
  assert.equal(overview(data, "sample.interval", context, aliases).definitions.length, 2);
  assert.equal(overview(data, file.fileName, context, aliases).definitions.length, 1);
  assert.equal(overview(data, "daily notes", context).definitions.length, 0);
  assert.equal(file.label, "sample.interval");
});

test("a name the page cannot confirm on the file is not searchable, and the file stays found by what it reports", () => {
  const data = snapshot();
  const file = data.launchdDefinitions[1];
  // The envelope was resolved while the file read as a job; this page's snapshot shows it unreadable.
  const view = structuredClone(data);
  const aliases = savedNames(view, view.launchdDefinitions[1], "Calendar notes");
  assert.deepEqual(overview(view, "calendar notes", context, aliases).definitions.map(row => row.id), [file.id]);
  Object.assign(file, { label: null, parseStatus: "unparsed", definitionPresent: null });
  const later = projectNames({ problem: null, view: validateNames({
    namesSchemaVersion: "2", hostId: data.host.id, mode: data.mode, available: true, reason: null, persistent: true, revision: 1,
    resolvedAgainst: { collectorInstance: data.collectorInstance, generation: data.generation },
    names: [{ nameId: "0".repeat(31) + "1", kind: "scheduled", name: "Calendar notes", note: "", hidden: false, revision: 1, savedAt: stamp(0), resolution: "matched", evidence: "current",
      record: { id: file.id, fileName: file.fileName, label: "sample.calendar" }, candidateIds: [] }],
    targets: [], targetsTruncated: false
  }) }, data, context).scheduled;
  assert.equal(overview(data, "calendar notes", context, later).definitions.length, 0, "no name is shown on a file whose label is unknown");
  assert.equal(overview(data, "sample.calendar", context, later).definitions.length, 0, "an earlier label is not remembered for it");
  assert.deepEqual(overview(data, file.fileName, context, later).definitions.map(row => row.id), [file.id]);
});
