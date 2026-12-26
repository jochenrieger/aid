import test from "node:test";
import assert from "node:assert/strict";
import { UNASSIGNED, applyMove, filterRows, movePlan, moveResult, projectRows, skipWords } from "../static/setup-groups.js";
import { organizationAdapters } from "../static/work-organization.js";

const roots = [{ rootId: "rt-one", path: "/synthetic/work" }, { rootId: "rt-two", path: "/synthetic/work/more" }];
const record = (id, folder, collection, more = {}) => ({ kind: "project", id, record_key: `project:${id}@${folder}`, name: `Project ${id}`, repository: `/synthetic/work/${folder}`, collection, ...more });
const binding = (item, bindingId) => ({ bindingId, recordKey: item.record_key, projectId: item.id, path: item.repository, state: "resolved", reason: null });
// a is added and in a group, b is new, c has two folders and no main folder, d has a personal name.
function fixture() {
  const a = record("a", "a", "clients"), b = record("b", "more/b", "clients"), c1 = record("c", "c", "internal"), c2 = record("c", "c-next", "unclassified"), d = record("d", "d", "internal");
  const bindings = [binding(a, "bd-a"), binding(d, "bd-d")], records = [a, b, c1, c2, d];
  const organization = { namespaces: [{ id: "ns-one", label: "Studio clients" }], assignments: [{ bindingId: "bd-a", namespaceId: "ns-one", displayName: null }, { bindingId: "bd-d", namespaceId: null, displayName: "Atlas" }], legacyMigration: "available" };
  const setup = { available: true, setup: { bindings } }, saved = { available: true, organization, bindings };
  const adapters = organizationAdapters(() => setup, () => saved);
  return { records, bindings, organization, adapters, rows: () => projectRows(adapters.projectGroups(records), adapters) };
}
const names = rows => rows.map(row => row.name);

test("there is one row for each project, with its own name, folders, group and collections", () => {
  const { rows } = fixture(), [atlas, a, b, c] = rows();
  assert.deepEqual(names(rows()), ["Atlas", "Project a", "Project b", "Project c"]);
  assert.deepEqual([atlas.declared, a.group, b.group, a.paths], ["Project d", "ns-one", null, ["/synthetic/work/a"]]);
  assert.deepEqual([c.main, c.paths.length, c.collections, c.members.length], [null, 2, ["internal", "unclassified"], 2]);
});
test("search, group and collection narrow the list together", () => {
  const rows = fixture().rows();
  assert.deepEqual(names(filterRows(rows, { query: "PROJECT d" })), ["Atlas"], "the original name is found too");
  assert.deepEqual(names(filterRows(rows, { query: "c-next" })), ["Project c"]);
  assert.deepEqual(names(filterRows(rows, { group: "ns-one" })), ["Project a"]);
  assert.deepEqual(names(filterRows(rows, { group: UNASSIGNED, collection: "clients" })), ["Project b"]);
  assert.deepEqual(names(filterRows(rows, { collection: "unclassified" })), ["Project c"]);
  assert.equal(filterRows(rows, {}).length, 4);
});
test("a move adds only unknown folders, each to its closest workspace folder", () => {
  const { rows, adapters } = fixture(), plan = movePlan(rows(), "ns-one", roots, adapters);
  assert.deepEqual(names(plan.changed), ["Atlas", "Project b", "Project c"], "a project already in the group is not changed");
  assert.deepEqual(plan.register, [{ rootId: "rt-two", recordKeys: ["project:b@more/b"] }, { rootId: "rt-one", recordKeys: ["project:c@c", "project:c@c-next"] }]);
  const back = movePlan(rows(), null, roots, adapters);
  assert.deepEqual([names(back.changed), back.register], [["Project a"], []], "Unassigned needs no new folder");
});
test("a record that is listed twice is sent once and named in the result", () => {
  const { records, adapters, rows } = fixture();
  records.push({ ...records[1], id: "b-copy", name: "Project b copy" });
  const twice = rows().filter(row => row.name.startsWith("Project b")), plan = movePlan(twice, "ns-one", roots, adapters);
  assert.deepEqual([twice.length, plan.register], [2, [{ rootId: "rt-two", recordKeys: ["project:b@more/b"] }]]);
  assert.deepEqual(twice.map(row => skipWords(row, [{ recordKey: "project:b@more/b", reason: "record-ambiguous" }], roots)), Array(2).fill("Listed more than once"));
});
test("one save holds the whole move and keeps names, other groups and the stored migration state", () => {
  const { rows, adapters, organization } = fixture(), before = structuredClone(organization);
  const next = applyMove(organization, rows(), "ns-one", adapters);
  assert.deepEqual(next.assignments, [{ bindingId: "bd-d", namespaceId: "ns-one", displayName: "Atlas" }, { bindingId: "bd-a", namespaceId: "ns-one", displayName: null }]);
  assert.deepEqual([next.namespaces, next.legacyMigration, organization], [before.namespaces, "available", before]);
  assert.deepEqual(applyMove(organization, rows(), null, adapters).assignments, [{ bindingId: "bd-d", namespaceId: null, displayName: "Atlas" }]);
});
test("other known folders of a project follow its main folder", () => {
  const { records, bindings, adapters, rows } = fixture();
  bindings.push({ ...binding(records[2], "bd-c1"), main: true }, binding(records[3], "bd-c2")); adapters.refresh();
  const row = rows().find(r => r.name === "Project c");
  assert.deepEqual([row.main, row.paths.length, row.members], [records[2], 1, [records[2], records[3]]]);
});
test("the result counts and names every project that did not move", () => {
  const [atlas, a, b, c] = fixture().rows(), skipped = reason => [{ recordKey: "project:b@more/b", reason }];
  const result = moveResult({ selected: 4, moved: [atlas, c], unmoved: [{ row: b, reason: "Folder not found" }], label: "Studio clients", shownAsUnassigned: true });
  assert.equal(result.text, "2 projects moved to Studio clients. 1 already there. 1 not moved.");
  assert.deepEqual(result.reasons.map(r => r.names), [["Project b"], ["Project c"]]);
  assert.match(result.reasons[1].reason, /under Unassigned until you choose a main folder/);
  assert.equal(moveResult({ selected: 1, moved: [a], unmoved: [], label: "Unassigned", shownAsUnassigned: false }).text, "1 project moved to Unassigned.");
  assert.equal(skipWords({ ...b, missing: true }, skipped("outside-root"), roots), "Folder not found");
  assert.match(skipWords(b, skipped("outside-root"), roots), /cannot open/);
  assert.equal(skipWords({ ...b, members: [{ ...b.main, repository: "/elsewhere/b" }] }, skipped("outside-root"), roots), "Outside your workspace folders");
  assert.match(skipWords(b, skipped("already-bound"), roots), /need attention/);
  assert.equal(skipWords(b, [], roots), "AID did not add the folder");
});
