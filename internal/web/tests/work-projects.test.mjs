import test from 'node:test';
import assert from 'node:assert/strict';
import { projectGroups } from '../static/work-projects.js';
import { workPresentation, shownDirectory, togglePin } from '../static/work-model.js';
import { organizationAdapters } from '../static/work-organization.js';
const entry = (key, path, extra = {}) => ({ id: 'site', record_key: key, repository: path, kind: 'project', name: key, ...extra });
const one = entry('site@one', '/synthetic/main'), two = entry('site@two', '/synthetic/copy');
const rows = [one, two];
const folder = path => ({ path, available: true, branch: 'main' });
const evidence = (item, mainPath, paths = [item.repository]) => ({ id: item.id, recordKey: item.record_key, path: item.repository, mainPath, folders: paths.map(folder) });
const metadata = projects => ({ sourceContext: 'a'.repeat(64), generation: 'generation', projects });
const selection = (item, extra = {}) => ({ bindingId: 'chosen', main: true, projectId: item.id, recordKey: item.record_key, path: item.repository, state: 'resolved', ...extra });
test('same-ID clones remain one neutral group until explicit main choice, independent of order, names or branch', () => {
  for (const members of [rows, [...rows].reverse()]) {
    const groups = projectGroups(members, metadata(members.map(m => evidence(m, m.repository))));
    assert.equal(groups.length, 1); assert.equal(groups[0].main, null);
    assert.equal(groups[0].item.name, 'site'); assert.equal(groups[0].item.repository, undefined);
    assert.equal(groups[0].item.run_commands, undefined); assert.equal(groups[0].folders.length, 2);
  }
  const b = selection(two), groups = projectGroups(rows, null, [b], m => m === two ? b : null);
  assert.equal(groups[0].main, two); assert.equal(groups[0].item, two);
  assert.equal(rows[0], one); assert.equal(groups[0].members[1], two);
});
test('only consistent Git root evidence chooses a member and different declared IDs never collapse', () => {
  const meta = metadata(rows.map(m => evidence(m, one.repository, rows.map(r => r.repository))));
  assert.equal(projectGroups([two, one], meta)[0].main, one);
  const other = { ...two, id: 'another' };
  const groups = projectGroups([one, other], metadata([evidence(one, one.repository), evidence(other, one.repository)]));
  assert.equal(groups.length, 2); assert.equal(groups[1].main, null);
  assert.equal(groups[1].item.repository, undefined);
});
test('a collapsed reporting worktree never stands in for the original and unresolved private choice never promotes', () => {
  const meta = metadata([evidence(two, one.repository, [two.repository])]);
  const missing = projectGroups([two], meta)[0];
  assert.equal(missing.main, null); assert.ok(missing.folders.some(f => f.path === one.repository && f.available === false));
  assert.match(missing.reason, /AID did not choose another one/);
  for (const state of ['unresolved', 'retired']) {
    const selected = selection(one, { state });
    assert.equal(projectGroups([two], null, [selected])[0].main, null);
    assert.ok(projectGroups([two], null, [selected])[0].folders.some(f => f.path === one.repository));
  }
  const selected = selection(two);
  assert.equal(projectGroups(rows, null, [selected], () => null)[0].main, null, 'key alone cannot resolve selected binding');
});
test('grouping preserves raw duplicate-ID favourite refusal and ordinary pins and tools', () => {
  const prefs = { pins: ['site'], view: 'compact', filters: { group: 'projects' }, collectionsVersion: 2 };
  const directory = shownDirectory({ projects: rows }, prefs);
  assert.equal(directory.projects.length, 2); assert.throws(() => togglePin(prefs, directory.projects, 'site', true), /another entry has the same ID/);
  const ordinary = projectGroups([one], metadata([evidence(one, one.repository)]))[0]; assert.equal(ordinary.main, one);
  assert.equal(projectGroups([one], null)[0].main, one, 'missing optional evidence preserves a unique catalogue entry');
  const tool = { ...two, kind: 'tool' }; assert.equal(projectGroups([one, tool], null).length, 2);
  assert.equal(projectGroups([tool], null)[0].item, tool);
  assert.equal(projectGroups(rows, null, [], () => null, false)[0].main, null);
});
test('main aliases and namespaces never inherit another checkout choices, and private reset removes selection', () => {
  const b1 = selection(one, { bindingId: 'b1', main: false }), b2 = selection(two, { bindingId: 'b2' });
  let setup = { available: true, setup: { bindings: [b1, b2] } };
  let org = { available: true, bindings: [b1, b2], organization: { namespaces: [{ id: 'ns-one', label: 'Work' }], assignments: [{ bindingId: 'b1', displayName: 'Alias one', namespaceId: 'ns-one' }] } };
  const adapters = organizationAdapters(() => setup, () => org);
  const group = adapters.projectGroups(rows)[0];
  assert.equal(group.main, two); assert.equal(adapters.name(group.item), two.name); assert.equal(adapters.namespace(group.item), null);
  setup = org = null; adapters.refresh();
  assert.equal(adapters.projectGroups(rows)[0].main, null); assert.deepEqual(adapters.namespaces(), []);
});
test('optional presentation requires exact HTTP source, generation and record identities, and bounded fields', () => {
  const directory = { generation: 'generation', projects: rows };
  const value = metadata(rows.map(m => evidence(m, one.repository)));
  assert.equal(workPresentation(value, directory, value.sourceContext), value);
  for (const bad of [null, [], { ...value, sourceContext: 'b'.repeat(64) }, { ...value, generation: 'old' }, { ...value, projects: [evidence({ ...one, id: 'changed' }, one.repository)] },
    { ...value, projects: [evidence(one, one.repository), evidence(one, one.repository)] }, { ...value, projects: [{ ...evidence(one, one.repository), folders: Array(4097).fill(folder('/synthetic/folder')) }] },
    { ...value, projects: [{ ...evidence(one, one.repository), mainPath: 'relative' }] }]) assert.equal(workPresentation(bad, directory, value.sourceContext), null);
  assert.equal(workPresentation(value, directory, null), null);
  assert.equal(workPresentation(value, { ...directory, projects: [{ ...one, repository: two.repository }] }, value.sourceContext), null);
});
test('unique records survive unavailable optional evidence, but saved intent never promotes a replacement', () => {
  const meta = metadata([evidence(one, one.repository)]), b = selection(one);
  assert.equal(projectGroups([one], meta, [], () => null, false)[0].main, one);
  assert.equal(projectGroups([one], meta, [b], () => b, false)[0].main, null);
  assert.equal(projectGroups([one], null, [], () => null, true)[0].main, one);
  const retained = selection(two, { state: 'unresolved' });
  assert.equal(projectGroups([one], meta, [retained], () => null, false)[0].main, null);
});
test('a source-context mismatch withholds checkout aliases and main selection together', () => {
  const b = selection(one), s = { available: true, setup: { bindings: [b] } };
  const o = { available: true, bindings: [b], organization: { namespaces: [], assignments: [{ bindingId: b.bindingId, displayName: 'Private old source', namespaceId: null }] } };
  let ready = true;
  const adapters = organizationAdapters(() => s, () => o, () => metadata([evidence(one, one.repository)]), () => ({ ready, bindings: [b] }));
  assert.equal(adapters.name(one), 'Private old source'); assert.equal(adapters.projectGroups([one])[0].main, one);
  ready = false;
  assert.equal(adapters.name(one), one.name); assert.equal(adapters.projectGroups([one])[0].main, null);
});

test('unique records keep their declarations without evidence and ambiguous groups have meaningful titles', () => {
  const raw = { ...one, purpose: 'Work on site', run_commands: [{ command: 'start-site' }], cover: { file: 'site.png' } };
  for (const ready of [true, false]) assert.equal(projectGroups([raw], null, [], () => null, ready)[0].item, raw);
  const named = rows.map(r => ({ ...r, name: 'Shared project name' }));
  assert.equal(projectGroups(named, null)[0].item.name, 'Shared project name');
  const different = rows.map(r => ({ ...r, id: 'second' }));
  assert.deepEqual(projectGroups([...rows, ...different], null).map(g => g.item.name), ['site', 'second']);
});
