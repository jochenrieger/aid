import test from "node:test";
import assert from "node:assert/strict";
import { overview, processVisibility } from "../static/overview-model.js";
import { safe, scheduledObservation } from "../static/model.js";
import { SECTIONS } from "../static/folds.js";
import { projectNames, validateNames } from "../static/names-model.js";
import { AREAS, VIEWS, highlightPlan, paletteCountText, paletteReduce, paletteResults, paletteRows, paletteState, paletteVerbs, searchableWork } from "../static/palette-model.js";
import { ID, START, emptySnapshot, snapshot, unconfirmedSnapshot, unsupportedSnapshot } from "./fixtures.mjs";
import { savedNames as processSettings } from "./names-helpers.mjs";

const context = () => ({ now: START + 2000, uncertain: false, receivedAt: new Date(START).toISOString() });
// The saved names as the page projects them: one authored name in the service's envelope, matched to the record the proof describes.
function savedNames(data, kind, name, proof) {
  const nameId = "0".repeat(31) + "1";
  return projectNames({ problem: null, view: validateNames({
    namesSchemaVersion: "2", hostId: data.host.id, mode: data.mode, available: true, reason: null, persistent: true, revision: 1,
    resolvedAgainst: { collectorInstance: data.collectorInstance, generation: data.generation },
    names: [{ nameId, kind, name, note: "", hidden: false, revision: 1, savedAt: new Date(START).toISOString(), resolution: "matched", evidence: "current", record: proof, candidateIds: [] }],
    targets: [{ kind, recordId: proof.id, nameable: true, reason: null, current: true, key: "1".repeat(64), binding: "2".repeat(64), nameId, record: proof }],
    targetsTruncated: false
  }) }, data, context());
}
// The caller's steps: the overview model and the process visibility for the same query. savedHidden lists processes whose
// program has a saved hidden choice: the page projects the names onto the snapshot, and the overview carries the settings.
function search(data, query, { hiddenIds = new Set(), limit, savedHidden = [] } = {}) {
  const settings = savedHidden.length ? processSettings(data, savedHidden.map(of => ({ of, hidden: true })), context()).process : null;
  const model = overview(data, query, context(), null, null, settings);
  const visibility = processVisibility(data, model, query, context(), hiddenIds);
  const results = paletteResults({ snapshot: data, model, visibility, query, context: context(), ...(limit === undefined ? {} : { limit }) });
  return { model, visibility, results };
}
const items = (results, section) => results.groups.find(group => group.section === section)?.items ?? [];
const flat = results => results.groups.flatMap(group => group.items);
const ids = list => list.map(entry => entry.id);
const sections = results => results.groups.map(group => group.section);
const counts = results => results.groups.map(group => group.items.length);
const verb = (item, id, view = "overview") => paletteVerbs(item, { view }).find(candidate => candidate.id === id);
const GROUP_LABELS = { commands: "Commands", projects: "DDEV projects", routes: "Forwards", processes: "Processes", containers: "Containers", scheduled: "Scheduled work" };
const row = (id, label, section, rowId) => ({ id, label, available: true, reason: null, target: { section, rowId } });
const copied = (id, label, value) => ({ id, label, available: true, reason: null, value });
const noAddress = { id: "copy-address", label: "Copy address", available: false, reason: "No address", value: null };
const noDirectory = { id: "copy-directory", label: "Copy working directory", available: false, reason: "No directory known", value: null };
// The rows the listbox draws: a heading, or an option with its meta, its disabled state, its badge and the states of its row.
const heading = (label, className = "palette-group") => ({ option: false, label, className });
const option = (label, meta, disabled = false, badge = "", states = []) => ({ option: true, label, meta, disabled, badge, states });
const OBSERVED = [{ label: "Listener observed", tone: "ok" }];
const PAUSED = [{ label: "Paused", tone: "off" }];

test("the views are the six page views in nav order", () => {
  assert.deepEqual(VIEWS, [
    { id: "overview", label: "Overview" }, { id: "projects", label: "DDEV projects" }, { id: "routes", label: "Forwards" },
    { id: "processes", label: "Processes" }, { id: "containers", label: "Containers" }, { id: "scheduled", label: "Scheduled work" }
  ]);
  assert.deepEqual(VIEWS.slice(1).map(view => view.id), SECTIONS, "every view but the overview shows one overview section");
});

test("the areas are the three of the rail's switch in its order, Work first", () => {
  assert.deepEqual(AREAS, [{ id: "work", label: "Work" }, { id: "services", label: "Services" }, { id: "artifacts", label: "Artifacts" }]);
});

test("an empty query lists the six view commands, then the three area commands, and no records", () => {
  for (const query of ["", " \t "]) {
    const { results } = search(snapshot(), query);
    assert.equal(results.query, query);
    assert.deepEqual(sections(results), ["commands"]);
    assert.equal(results.groups[0].label, "Commands");
    assert.deepEqual(results.groups[0].items, [
      ...VIEWS.map(view => ({ kind: "view", id: `view:${view.id}`, label: `Go to ${view.label}`, view: view.id })),
      { kind: "area", id: "area:work", label: "Go to Work", area: "work" },
      { kind: "area", id: "area:services", label: "Go to Services", area: "services" },
      { kind: "area", id: "area:artifacts", label: "Go to Artifacts", area: "artifacts" }
    ]);
    assert.equal(results.total, 9);
    assert.equal(results.truncated, false);
  }
});

test("a query lists the matching views, then the model's matches in page order by section", () => {
  const data = snapshot();
  const before = structuredClone(data);
  const { model, results } = search(data, " PRO ", { limit: 50 });
  assert.equal(results.query, " PRO ", "the query is returned as given");
  assert.deepEqual(items(results, "commands"), [
    { kind: "view", id: "view:projects", label: "Go to DDEV projects", view: "projects" },
    { kind: "view", id: "view:processes", label: "Go to Processes", view: "processes" }
  ]);
  assert.deepEqual(items(results, "projects"), [{
    kind: "project", id: ID("3"), label: "sample-project", meta: "/fixture/project", section: "projects", stopped: false, record: model.primary[0],
    states: PAUSED, copy: { address: null, directory: "/fixture/project" }
  }]);
  // The route is headed by the name its row shows, here the default from the matched process's directory.
  assert.deepEqual(items(results, "routes"), [{
    kind: "exposure", id: ID("4"), label: "project", meta: `${model.routes[0].naming.indicator} · Configured route: fixture.example:8443/ · http://127.0.0.1:4317`, section: "routes", record: model.routes[0],
    states: [{ label: "Compatible listener observed", tone: "ok" }], copy: { address: "http://127.0.0.1:4317", directory: "/fixture/project" }
  }]);
  assert.deepEqual(items(results, "processes"), [{
    kind: "process", id: ID("1"), label: "worker-preview", meta: "127.0.0.1:4317 TCP", section: "processes", hidden: false, group: model.processGroups[0],
    states: OBSERVED, copy: { address: "127.0.0.1:4317", directory: "/fixture/project" }
  }]);
  // The other sections follow whatever the overview model matched.
  assert.deepEqual(ids(items(results, "containers")), ids(model.containers));
  assert.deepEqual(ids(items(results, "scheduled")), ids(model.definitions));
  const matched = { commands: 2, projects: 1, routes: 1, processes: 1, containers: model.containers.length, scheduled: model.definitions.length };
  const expected = ["commands", ...SECTIONS].filter(section => matched[section] > 0);
  assert.deepEqual(sections(results), expected, "page order, without empty groups");
  assert.deepEqual(results.groups.map(group => group.label), expected.map(section => GROUP_LABELS[section]));
  assert.equal(results.total, Object.values(matched).reduce((sum, count) => sum + count, 0));
  assert.equal(results.truncated, false);
  assert.deepEqual(data, before, "the palette leaves the snapshot unchanged");

  const none = search(data, "nothing matches here").results;
  assert.deepEqual(none, { query: "nothing matches here", groups: [], total: 0, truncated: false });
});

test("projects list the primary ones before the stopped ones the overview folds away", () => {
  const data = snapshot();
  const [base] = data.projects;
  data.projects = [
    { ...base, id: ID("a"), name: "alpha-site", root: "/fixture/alpha", state: "stopped", reportedState: "stopped" },
    { ...base, id: ID("b"), name: "beta-site", root: "/fixture/beta" }
  ];
  const { model, results } = search(data, "-site", { limit: 50 });
  assert.deepEqual(ids(model.stopped), [ID("a")]);
  assert.deepEqual(ids(items(results, "projects")), [ID("b"), ID("a")]);
  assert.deepEqual(items(results, "projects").map(item => item.meta), ["/fixture/beta", "/fixture/alpha"]);
});

test("a hidden process group is still listed and carries the mark", () => {
  // Two programs: the first has a saved hidden choice, the second runs another executable.
  const data = snapshot();
  data.processes.push({ ...data.processes[0], id: ID("6"), pid: 102, displayLabel: "worker-queue", executablePath: "/fixture/tools/worker-queue" });
  data.listeners.push({ ...data.listeners[0], id: ID("7"), processId: ID("6"), reportedName: "worker-queue", port: 4318 });
  data.listeners.push({ ...data.listeners[0], id: ID("8"), port: 4319 });
  const marks = results => items(results, "processes").map(item => [item.id, item.label, item.hidden, item.meta]);
  const bySavedChoice = search(data, "worker", { savedHidden: [ID("1")], limit: 50 });
  assert.deepEqual(ids(bySavedChoice.visibility.markedGroups), [ID("1")]);
  assert.deepEqual(bySavedChoice.visibility.counts, { session: 0, saved: 1, total: 1 });
  assert.deepEqual(marks(bySavedChoice.results), [
    [ID("1"), "worker-preview", true, "127.0.0.1:4317 TCP · 2 listeners"],
    [ID("6"), "worker-queue", false, "127.0.0.1:4318 TCP"]
  ]);
  // Without the saved choice nothing is marked: the palette knows no other default.
  assert.deepEqual(marks(search(data, "worker", { limit: 50 }).results).map(mark => mark[2]), [false, false]);
  const bySession = search(data, "worker", { hiddenIds: new Set([ID("6")]), savedHidden: [ID("1")], limit: 50 });
  assert.deepEqual(marks(bySession.results).map(mark => mark[2]), [true, true], "session hiding and a saved choice mark alike");
  assert.equal(items(bySession.results, "processes")[1].group, bySession.model.processGroups[1]);

  const unconfirmed = search(unconfirmedSnapshot(), "Unconfirmed process", { hiddenIds: new Set([ID("6")]), limit: 50 });
  assert.deepEqual(marks(unconfirmed.results), [[ID("6"), "Unconfirmed process", false, "127.0.0.1:4317 TCP"]], "an unconfirmed group is never hidden");
});

// Eight synthetic projects and two containers, with no other record.
function fleet() {
  const data = emptySnapshot();
  const [project] = snapshot().projects, [container] = snapshot().containers;
  data.projects = Array.from({ length: 8 }, (_, n) => ({ ...project, id: ID(String(n + 1)), name: `fleet-0${n + 1}`, root: `/fixture/fleet-0${n + 1}` }));
  data.containers = [1, 2].map(n => ({ ...container, id: String(n).repeat(63) + "0", containerId: ID(String(n)), names: [`/fleet-box-${n}`], ports: [] }));
  return data;
}

test("the cut keeps page order and one item of every group before any section takes more", () => {
  const data = fleet();
  const all = search(data, "fleet").results;
  assert.deepEqual([sections(all), counts(all), all.total, all.truncated], [["projects", "containers"], [8, 2], 10, false]);
  assert.equal(search(data, "fleet", { limit: 10 }).results.truncated, false, "a limit that fits cuts nothing");

  for (const [limit, expected] of [[9, [7, 2]], [5, [3, 2]], [2, [1, 1]]]) {
    const { results } = search(data, "fleet", { limit });
    assert.deepEqual([sections(results), counts(results), results.total, results.truncated], [["projects", "containers"], expected, 10, true], `limit ${limit}`);
    assert.deepEqual(ids(items(results, "projects")), ids(items(all, "projects")).slice(0, expected[0]), "a cut group keeps its first items");
    assert.deepEqual(ids(items(results, "containers")), ids(items(all, "containers")).slice(0, expected[1]));
  }
  const one = search(data, "fleet", { limit: 1 }).results;
  assert.deepEqual([sections(one), counts(one), one.total, one.truncated], [["projects"], [1], 10, true], "a limit below the group count serves the first groups");
  assert.deepEqual(search(data, "fleet", { limit: 0 }).results, { query: "fleet", groups: [], total: 10, truncated: true });

  // "f" matches one view, one area, every project and both containers.
  const short = search(data, "f", { limit: 4 }).results;
  assert.deepEqual([sections(short), counts(short), short.total, short.truncated], [["commands", "projects", "containers"], [2, 1, 1], 12, true]);
  assert.deepEqual(ids(flat(short)), ["view:routes", "area:artifacts", ID("1"), "1".repeat(63) + "0"], "a short query does not show projects only");

  // "o" matches all six views and the Work area: the commands fill up after every group has its first item.
  const commandsFirst = search(data, "o", { limit: 5 }).results;
  assert.deepEqual([sections(commandsFirst), counts(commandsFirst), commandsFirst.total], [["commands", "projects", "containers"], [3, 1, 1], 17]);
  assert.deepEqual(ids(items(commandsFirst, "commands")), ["view:overview", "view:projects", "view:routes"]);
  const byDefault = search(data, "o").results;
  assert.deepEqual([counts(byDefault), byDefault.total, byDefault.truncated], [[7, 3, 2], 17, true], "the default limit is twelve");

  const commands = search(data, "", { limit: 4 }).results;
  assert.deepEqual(ids(flat(commands)), ["view:overview", "view:projects", "view:routes", "view:processes"]);
  assert.deepEqual([commands.total, commands.truncated], [9, true]);
  for (const limit of [-1, 1.5, "3", NaN]) assert.throws(() => search(data, "fleet", { limit }), /non-negative integer/, String(limit));
});

test("labels and meta are the model's escaped display strings and copy values stay raw", () => {
  const data = snapshot();
  const name = "<img onerror='x'>\u202Ename\n", root = "/fixture/hostile\u202Eroot", cwd = "/fixture/hostile\u202Ecwd";
  Object.assign(data.projects[0], { name, root });
  Object.assign(data.processes[0], { displayLabel: "worker\u202Epreview", cwd });
  data.containers[0].names = ["/box\u202Ehostile"];
  data.containers[0].ports[0].bindAddress = "127.0.0.1\u202E";
  data.launchdDefinitions[0].label = "hostile\u202Elabel\n";
  const { model, results } = search(data, "hostile", { limit: 50 });
  const [project] = items(results, "projects"), [route] = items(results, "routes"), [process] = items(results, "processes");
  const [container] = items(results, "containers");
  const definition = items(results, "scheduled").find(item => item.id === data.launchdDefinitions[0].id);

  // safe() escapes control and format characters; markup stays literal text for the page to set as text.
  assert.equal(project.label, "<img onerror='x'>\\u202Ename\\u000A");
  assert.equal(project.label, safe(name));
  assert.equal(project.label, model.primary[0].name);
  assert.notEqual(project.label, name);
  assert.equal(project.meta, "/fixture/hostile\\u202Eroot");
  assert.equal(process.label, "worker\\u202Epreview");
  assert.equal(process.label, model.processGroups[0].name);
  assert.equal(route.label, "hostile\\u202Ecwd", "a derived route name is escaped like the directory it comes from");
  assert.equal(container.label, "box\\u202Ehostile");
  assert.equal(container.meta, "127.0.0.1\\u202E:18080");
  assert.equal(definition.label, "hostile\\u202Elabel\\u000A");
  for (const item of flat(results)) assert.doesNotMatch(`${item.label} ${item.meta}`, /[\p{Cc}\p{Cf}]/u, item.id);

  assert.equal(verb(project, "copy-directory").value, root);
  assert.equal(verb(process, "copy-directory").value, cwd);
  assert.equal(route.record.directory, safe(cwd));
  assert.equal(verb(route, "copy-directory").value, cwd);
  assert.equal(verb(container, "copy-address").value, "127.0.0.1\u202E:18080");
});

test("a view item only switches, and not to the view the page already shows", () => {
  const { results } = search(snapshot(), "");
  for (const item of flat(results).filter(item => item.kind === "view")) for (const view of VIEWS) {
    const here = item.view === view.id;
    assert.deepEqual(paletteVerbs(item, { view: view.id }),
      [{ id: "switch", label: item.label, available: !here, reason: here ? "Already here" : null, view: item.view }]);
    assert.deepEqual(paletteVerbs(item, { view: view.id, area: "services" }), paletteVerbs(item, { view: view.id }), "the services area is the default");
    // The artifacts area shows no view, so every view is a place to go.
    assert.deepEqual(paletteVerbs(item, { view: view.id, area: "artifacts" }),
      [{ id: "switch", label: item.label, available: true, reason: null, view: item.view }]);
  }
  const [, projects] = flat(results);
  assert.deepEqual(paletteVerbs(projects, { view: "overview" }), [{ id: "switch", label: "Go to DDEV projects", available: true, reason: null, view: "projects" }]);
  assert.deepEqual(paletteVerbs(projects, { view: "projects" }), [{ id: "switch", label: "Go to DDEV projects", available: false, reason: "Already here", view: "projects" }]);
});

test("an area item only switches the area, and not to the one the page already shows", () => {
  const { results } = search(snapshot(), "");
  const areas = flat(results).filter(item => item.kind === "area");
  assert.deepEqual(areas.map(item => item.area), ["work", "services", "artifacts"]);
  for (const item of areas) for (const area of AREAS) {
    const here = item.area === area.id;
    assert.deepEqual(paletteVerbs(item, { view: "overview", area: area.id }),
      [{ id: "area", label: item.label, available: !here, reason: here ? "Already here" : null, area: item.area }]);
  }
  assert.equal(paletteVerbs(areas[1])[0].available, false, "without an area the model assumes services, the home of every view");
  assert.deepEqual(items(search(snapshot(), "ARTI").results, "commands"), [areas[2]], "an area is found by its label");

  // The listbox marks the shown area and, in the artifacts area, no view.
  const state = paletteState();
  const inServices = paletteRows(state, results, { view: "overview", area: "services" }).filter(row => row.option);
  assert.deepEqual(inServices.filter(row => row.disabled).map(row => [row.label, row.meta]), [["Go to Overview", "Already here"], ["Go to Services", "Already here"]]);
  const inArtifacts = paletteRows(state, results, { view: "overview", area: "artifacts" }).filter(row => row.option);
  assert.deepEqual(inArtifacts.filter(row => row.disabled).map(row => [row.label, row.meta]), [["Go to Artifacts", "Already here"]]);
  assert.deepEqual(paletteRows(state, results, { view: "overview" }), paletteRows(state, results, { view: "overview", area: "services" }));

  // The reducer: a select carries the area; choosing the shown area is no event.
  const last = flat(results).length - 1;
  const onArtifacts = { ...state, index: last }, onServices = { ...state, index: last - 1 };
  assert.deepEqual(paletteReduce(onArtifacts, { type: "select", view: "overview", area: "services" }, results), { ...onArtifacts, action: { verb: "area", area: "artifacts" } });
  assert.deepEqual(paletteReduce(onArtifacts, { type: "select", view: "overview", area: "artifacts" }, results), onArtifacts);
  assert.deepEqual(paletteReduce(onServices, { type: "select", view: "overview" }, results), onServices, "without an area the page shows services");
  assert.deepEqual(paletteReduce(onServices, { type: "select", view: "overview", area: "artifacts" }, results), { ...onServices, action: { verb: "area", area: "services" } });
  // From the artifacts area the view the services area last showed is a place to go.
  assert.deepEqual(paletteReduce(state, { type: "select", view: "overview", area: "artifacts" }, results), { ...state, action: { verb: "switch", view: "overview" } });
  assert.deepEqual(paletteReduce(state, { type: "select", view: "overview", area: "services" }, results), state);
  assert.deepEqual(highlightPlan(areas[1], { view: "projects" }), { view: "projects", unfold: null, rowId: null, reveal: null }, "an area item has no row");
});

test("record verbs are read-only, ordered, and say why a copy is unavailable", () => {
  const data = snapshot();
  const find = (query, section, source = data) => items(search(source, query, { limit: 50 }).results, section);

  const [project] = find("sample-project", "projects");
  assert.deepEqual(paletteVerbs(project, { view: "overview" }), [
    row("jump", "Jump to row", "projects", ID("3")), row("evidence", "Open evidence", "projects", ID("3")), row("expand", "Expand row", "projects", ID("3")),
    noAddress, copied("copy-directory", "Copy working directory", "/fixture/project")
  ]);
  assert.deepEqual(paletteVerbs(project), paletteVerbs(project, { view: "projects" }), "record verbs do not depend on the view");
  const rootless = snapshot();
  rootless.projects[0].root = "";
  assert.deepEqual(verb(find("sample-project", "projects", rootless)[0], "copy-directory"), noDirectory);

  const [route] = find("fixture.example", "routes");
  assert.deepEqual(paletteVerbs(route, { view: "overview" }), [
    row("jump", "Jump to row", "routes", ID("4")), row("evidence", "Open evidence", "routes", ID("4")), row("expand", "Expand row", "routes", ID("4")),
    copied("copy-address", "Copy address", "http://127.0.0.1:4317"), copied("copy-directory", "Copy working directory", "/fixture/project")
  ], "a route expands into its plot");
  const [unsupported] = find("unsupported-handler", "routes", unsupportedSnapshot());
  assert.equal(unsupported.meta, "Unknown (unsupported-handler)");
  assert.deepEqual(paletteVerbs(unsupported, { view: "overview" }).slice(3), [noAddress, noDirectory]);
  const ambiguous = snapshot();
  ambiguous.processes.push({ ...ambiguous.processes[0], id: ID("6"), pid: 102, cwd: "/fixture/second-candidate" });
  ambiguous.listeners.push({ ...ambiguous.listeners[0], id: ID("7"), processId: ID("6"), address: "0.0.0.0" });
  ambiguous.correlations[0].listenerIds.push(ID("7"));
  assert.deepEqual(verb(find("fixture.example", "routes", ambiguous)[0], "copy-directory"), noDirectory, "candidates without one common directory");

  const [process] = find("worker-preview", "processes");
  assert.deepEqual(paletteVerbs(process, { view: "overview" }), [
    row("jump", "Jump to row", "processes", ID("1")), row("evidence", "Open evidence", "processes", ID("1")), row("expand", "Expand row", "processes", ID("1")),
    copied("copy-address", "Copy address", "127.0.0.1:4317"), copied("copy-directory", "Copy working directory", "/fixture/project")
  ]);
  const [unconfirmed] = find("Unconfirmed process", "processes", unconfirmedSnapshot());
  assert.deepEqual(verb(unconfirmed, "jump").target, { section: "processes", rowId: ID("6") }, "an unconfirmed group is addressed by its listener");
  assert.deepEqual(verb(unconfirmed, "copy-address"), copied("copy-address", "Copy address", "127.0.0.1:4317"));
  assert.deepEqual(verb(unconfirmed, "copy-directory"), noDirectory);
  const variant = snapshot();
  Object.assign(variant.listeners[0], { family: "IPv6", address: "::1" });
  variant.processes[0].cwd = "/";
  const [bracketed] = find("worker-preview", "processes", variant);
  assert.equal(bracketed.meta, "[::1]:4317 TCP");
  assert.equal(verb(bracketed, "copy-address").value, "[::1]:4317");
  assert.deepEqual(verb(bracketed, "copy-directory"), noDirectory, "the root directory is not a known working directory");

  const [published, unpublished] = find("sample-", "containers");
  assert.deepEqual([published.kind, published.label, published.meta, unpublished.label, unpublished.meta], ["container", "sample-api", "127.0.0.1:18080", "sample-cache", ""]);
  assert.deepEqual(paletteVerbs(published, { view: "overview" }), [
    row("jump", "Jump to row", "containers", published.id), row("evidence", "Open evidence", "containers", published.id), row("expand", "Expand row", "containers", published.id),
    copied("copy-address", "Copy address", "127.0.0.1:18080"), noDirectory
  ]);
  assert.equal(published.id, data.containers[0].id);
  assert.deepEqual(paletteVerbs(unpublished, { view: "overview" }).slice(3), [noAddress, noDirectory], "a container port without a published side is no address");

  const [raw] = data.launchdDefinitions;
  const definition = find(raw.id, "scheduled").find(item => item.id === raw.id);
  assert.deepEqual([definition.kind, definition.label, definition.section], ["definition", "sample.interval", "scheduled"]);
  assert.equal(definition.meta, "PID 707 reported in caller context · No explicit override reported in GUI domain (UID 501) · Definition issues · Duplicate label");
  assert.equal(definition.meta, `${safe(scheduledObservation(raw, data, context()).caption)} · Duplicate label`, "the page's duplicate mark");
  assert.deepEqual(paletteVerbs(definition, { view: "overview" }), [
    row("jump", "Jump to row", "scheduled", raw.id), row("evidence", "Open evidence", "scheduled", raw.id), row("expand", "Expand row", "scheduled", raw.id),
    noAddress, noDirectory
  ]);

  const offered = new Set(["jump", "evidence", "expand", "copy-address", "copy-directory"]);
  for (const item of [project, route, process, published, definition]) {
    for (const candidate of paletteVerbs(item, { view: "overview" })) assert.ok(offered.has(candidate.id), candidate.id);
  }
});

test("the reducer walks results and verbs with clamped moves and one-shot fields", () => {
  const { results } = search(snapshot(), "pro", { limit: 50 });
  const list = flat(results), last = list.length - 1;
  assert.deepEqual(list.slice(0, 3).map(item => item.kind), ["view", "view", "project"]);
  const step = (state, ...events) => events.reduce((current, event) => paletteReduce(current, event, results), state);
  const move = delta => ({ type: "move", delta });
  const times = (count, event) => Array.from({ length: count }, () => event);

  assert.deepEqual(paletteState(), { query: "", stage: "results", index: 0, item: null });
  assert.notEqual(paletteState(), paletteState());
  const typed = Object.freeze(step(paletteState(), { type: "query", value: "pro" }));
  assert.deepEqual(typed, { query: "pro", stage: "results", index: 0, item: null });

  // Stage results: the flat list is every group's items in order.
  assert.deepEqual(step(typed, move(-1)), typed, "no wrap above the first item");
  assert.deepEqual(step(typed, move(1)), { ...typed, index: 1 });
  assert.deepEqual(step(typed, move(1), move(1), move(-1)), { ...typed, index: 1 });
  assert.deepEqual(step(typed, ...times(last + 3, move(1))), { ...typed, index: last }, "no wrap below the last item");
  assert.deepEqual(step(typed, { type: "end" }), { ...typed, index: last });
  assert.deepEqual(step(typed, { type: "end" }, { type: "home" }), typed);
  assert.deepEqual(step(typed, { type: "end" }, { type: "query", value: "work" }), { query: "work", stage: "results", index: 0, item: null });
  assert.deepEqual(step(typed, { type: "unknown" }), typed);

  const none = { query: "pro", groups: [], total: 0, truncated: false };
  for (const event of [move(1), move(-1), { type: "home" }, { type: "end" }, { type: "select" }]) {
    assert.deepEqual(paletteReduce(typed, event, none), typed, `${event.type} on an empty list`);
  }

  const switched = step(typed, { type: "select" });
  assert.deepEqual(switched, { ...typed, action: { verb: "switch", view: "projects" } }, "a view item stays in the results");
  assert.deepEqual(step(switched, move(1)), { ...typed, index: 1 }, "the action is cleared by the next event");

  const opened = Object.freeze(step(typed, move(1), move(1), { type: "select" }));
  assert.deepEqual(opened, { query: "pro", stage: "verbs", index: 0, item: list[2] });
  assert.equal(opened.item, list[2]);

  // Stage verbs: the flat list is the item's five verbs, the fourth unavailable.
  assert.deepEqual(paletteVerbs(opened.item).map(candidate => candidate.available), [true, true, true, false, true]);
  assert.deepEqual(step(opened, move(-1)), opened);
  assert.deepEqual(step(opened, ...times(9, move(1))), { ...opened, index: 4 });
  assert.deepEqual(step(opened, { type: "end" }), { ...opened, index: 4 });
  assert.deepEqual(step(opened, { type: "end" }, { type: "home" }), opened);
  const jumped = step(opened, { type: "select" });
  assert.deepEqual(jumped, { ...opened, action: { verb: "jump", item: list[2] } });
  assert.deepEqual(step(jumped, move(1)), { ...opened, index: 1 }, "the action is cleared by the next event");
  assert.deepEqual(step(opened, ...times(3, move(1)), { type: "select" }), { ...opened, index: 3 }, "an unavailable verb does nothing");
  assert.deepEqual(step(opened, { type: "end" }, { type: "select" }), { ...opened, index: 4, action: { verb: "copy-directory", item: list[2] } });
  assert.deepEqual(step(opened, { type: "end" }, { type: "query", value: "work" }), { query: "work", stage: "results", index: 0, item: null });

  // Back: verbs to the item's place in the results, then the query, then closed.
  const returned = step(opened, { type: "end" }, { type: "back" });
  assert.deepEqual(returned, { ...typed, index: 2 });
  assert.deepEqual(paletteReduce(opened, { type: "back" }, none), typed, "an item that left the results returns to the top");
  const cleared = step(returned, { type: "back" });
  assert.deepEqual(cleared, paletteState(), "back clears a query before it closes");
  const closed = step(cleared, { type: "back" });
  assert.deepEqual(closed, { ...paletteState(), closed: true });
  assert.deepEqual(step(closed, { type: "home" }), paletteState(), "closed is cleared by the next event");

  assert.deepEqual(step(typed, { type: "close" }), { ...typed, closed: true });
  assert.deepEqual(step(opened, { type: "close" }), { ...opened, closed: true });
  assert.deepEqual(step({ ...opened, closed: true }, move(1)), { ...opened, index: 1 });
  assert.deepEqual(step({ ...typed, stage: "verbs" }, { type: "end" }), { ...typed, index: last }, "verbs without an item fall back to the results");
});

test("a jump stays on a view that shows the section and unfolds a folded overview section", () => {
  const kinds = { projects: "project", routes: "exposure", processes: "process", containers: "container", scheduled: "definition" };
  const rowId = ID("3");
  for (const section of SECTIONS) {
    const item = { kind: kinds[section], id: rowId, section };
    const others = SECTIONS.filter(id => id !== section);
    const plan = (view, folded) => highlightPlan(item, { view, folds: new Set(folded) });
    for (const folded of [[], others]) assert.deepEqual(plan("overview", folded), { view: "overview", unfold: null, rowId, reveal: null }, section);
    for (const folded of [[section], SECTIONS]) assert.deepEqual(plan("overview", folded), { view: "overview", unfold: section, rowId, reveal: null }, section);
    for (const folded of [[], [section], others, SECTIONS]) {
      assert.deepEqual(plan(section, folded), { view: section, unfold: null, rowId, reveal: null }, "a tab view shows its section open");
      for (const other of others) assert.deepEqual(plan(other, folded), { view: section, unfold: null, rowId, reveal: null }, "another tab switches to the section's own view");
    }
  }
  const folds = new Set(["routes"]);
  const [route] = items(search(snapshot(), "fixture.example", { limit: 50 }).results, "routes");
  assert.deepEqual(highlightPlan(route, { view: "overview", folds }), { view: "overview", unfold: "routes", rowId: ID("4"), reveal: null });
  assert.deepEqual(highlightPlan(route, { view: "containers", folds }), { view: "routes", unfold: null, rowId: ID("4"), reveal: null });
  assert.deepEqual([...folds], ["routes"], "the plan names the fold and leaves the set alone");
  assert.deepEqual(highlightPlan(route, { view: "overview" }), { view: "overview", unfold: null, rowId: ID("4"), reveal: null });
  const [command] = flat(search(snapshot(), "").results);
  assert.deepEqual(highlightPlan(command, { view: "projects", folds }), { view: "overview", unfold: null, rowId: null, reveal: null }, "a view item has no row");
});

test("the plan names a row the page hides for another reason, and the rendered folds decide the unfold", () => {
  const data = snapshot();
  data.projects.push({ ...data.projects[0], id: ID("8"), name: "fixture-stopped", root: "/fixture/stopped", state: "stopped", stateReason: null });
  const [, stopped] = items(search(data, "fixture", { limit: 50 }).results, "projects");
  assert.deepEqual([stopped.label, stopped.stopped], ["fixture-stopped", true]);
  assert.deepEqual(highlightPlan(stopped, { view: "overview" }), { view: "overview", unfold: null, rowId: ID("8"), reveal: "stopped-project" });
  const [group] = items(search(snapshot(), "worker", { savedHidden: [ID("1")], limit: 50 }).results, "processes");
  assert.equal(group.hidden, true);
  assert.deepEqual(highlightPlan(group, { view: "overview", folds: new Set(["processes"]) }), { view: "overview", unfold: "processes", rowId: ID("1"), reveal: "hidden-process" });
  assert.deepEqual(highlightPlan(group, { view: "overview", folds: new Set() }), { view: "overview", unfold: null, rowId: ID("1"), reveal: "hidden-process" }, "a section the page's search holds open is not unfolded");
});

test("the listener shown and copied for a group is the first one the query matched", () => {
  const data = snapshot();
  data.listeners.push({ ...data.listeners[0], id: ID("6"), port: 4319 });
  const [first] = items(search(data, "worker-preview", { limit: 50 }).results, "processes");
  assert.deepEqual([first.meta, verb(first, "copy-address").value], ["127.0.0.1:4317 TCP · 2 listeners", "127.0.0.1:4317"]);
  const [second] = items(search(data, "4319", { limit: 50 }).results, "processes");
  assert.deepEqual([second.meta, verb(second, "copy-address").value], ["127.0.0.1:4319 TCP · 2 listeners", "127.0.0.1:4319"]);
});

test("a definition is labelled with its saved name like the page's row and keeps its declared label", () => {
  const data = snapshot();
  const [raw] = data.launchdDefinitions;
  const aliases = savedNames(data, "scheduled", "<b>Nightly</b> & sync", { id: raw.id, fileName: raw.fileName, label: raw.label }).scheduled;
  const model = overview(data, "nightly", context(), aliases);
  const visibility = processVisibility(data, model, "nightly", context(), new Set());
  const results = paletteResults({ snapshot: data, model, visibility, query: "nightly", context: context(), aliases, limit: 50 });
  const item = items(results, "scheduled").find(candidate => candidate.id === raw.id);
  assert.equal(item.label, "<b>Nightly</b> & sync", "markup in a name is text");
  assert.equal(item.meta, "Declared label: sample.interval · PID 707 reported in caller context · No explicit override reported in GUI domain (UID 501) · Definition issues · Duplicate label");
  assert.equal(paletteResults({ snapshot: data, model, visibility, query: "nightly", context: context(), limit: Infinity }).truncated, false, "Infinity means no limit");
  // The second file that declares the same label is another record: it is neither named nor found by the name.
  const twin = data.launchdDefinitions[4];
  assert.equal(twin.label, raw.label);
  assert.deepEqual(ids(items(results, "scheduled")), [raw.id]);
  assert.equal(aliases.get(twin.id), null);
});

test("a route is labelled as its row is headed and keeps its configured address, its target and its row", () => {
  const data = snapshot();
  const { observedAt, ...proof } = data.exposures[0];
  const find = (query, routeAliases = null) => {
    const model = overview(data, query, context(), null, routeAliases);
    const visibility = processVisibility(data, model, query, context(), new Set());
    return items(paletteResults({ snapshot: data, model, visibility, query, context: context(), limit: 50 }), "routes");
  };
  const configured = "Configured route: fixture.example:8443/ · http://127.0.0.1:4317";
  const [byDefault] = find("fixture.example");
  assert.equal(byDefault.label, "project");
  assert.equal(byDefault.meta, `${byDefault.record.naming.indicator} · ${configured}`);
  assert.match(byDefault.meta, /^Name from .*working directory · /);

  const routeAliases = savedNames(data, "route", "Blog preview", proof).route;
  assert.deepEqual(find("project", routeAliases).map(item => item.label), ["Blog preview"], "the route is still found by what it was called before");
  const [named] = find("blog", routeAliases);
  assert.equal(named.label, "Blog preview");
  assert.equal(named.meta, `${named.record.naming.indicator} · ${configured}`);
  assert.match(named.meta, /^Named by you/);
  assert.equal(named.record.name, "fixture.example:8443/", "the record keeps the configured address");
  // The name changes no verb: the row is the route's, the address its configured target.
  assert.deepEqual(paletteVerbs(named, { view: "overview" }), paletteVerbs(byDefault, { view: "overview" }));
  assert.deepEqual(verb(named, "jump").target, { section: "routes", rowId: ID("4") });
  assert.equal(verb(named, "copy-address").value, "http://127.0.0.1:4317");
  assert.deepEqual(paletteRows(paletteState(), { query: "blog", groups: [{ section: "routes", label: "Forwards", items: [named] }], total: 1, truncated: false }, { view: "overview" }),
    [heading("Forwards"), option("Blog preview", named.meta, false, "", [{ label: "Compatible listener observed", tone: "ok" }])]);

  // Without a name and without one process behind every candidate the label is the configured address alone.
  data.correlations[0].outcome = "indeterminate";
  assert.deepEqual(find("blog"), []);
  const [plain] = find("fixture.example");
  assert.deepEqual([plain.label, plain.meta], ["fixture.example:8443/", "http://127.0.0.1:4317"]);
});

test("a route offers its directory only when the matched processes agree on the raw text", () => {
  const data = snapshot();
  // One directory holds the real override character, the other its six-character escape text.
  data.processes.push({ ...data.processes[0], id: ID("6"), pid: 102, cwd: "/fixture/a\\u202Eb" });
  data.processes[0].cwd = "/fixture/a\u202Eb";
  data.listeners.push({ ...data.listeners[0], id: ID("7"), processId: ID("6"), address: "0.0.0.0" });
  data.correlations[0].listenerIds.push(ID("7"));
  const [route] = items(search(data, "fixture.example", { limit: 50 }).results, "routes");
  assert.equal(route.record.directory, "/fixture/a\\u202Eb", "the escaped directory agrees");
  assert.deepEqual(verb(route, "copy-directory"), noDirectory, "the raw text does not");
});

test("the reducer takes the current view on select and re-settles after the results changed", () => {
  const data = snapshot();
  const typed = { query: "pro", stage: "results", index: 0, item: null };
  const results = search(data, "pro", { limit: 50 }).results;
  const list = flat(results);
  assert.equal(list[0].kind, "view");
  assert.deepEqual(paletteReduce(typed, { type: "select", view: list[0].view }, results), typed, "no switch to the current view");
  assert.deepEqual(paletteReduce(typed, { type: "select", view: "containers" }, results), { ...typed, action: { verb: "switch", view: list[0].view } });
  const opened = paletteReduce({ ...typed, index: 2 }, { type: "select" }, results);
  assert.equal(opened.stage, "verbs");
  const fewer = { ...results, groups: results.groups.map(group => ({ ...group, items: group.items.filter(item => item !== opened.item) })) };
  assert.deepEqual(paletteReduce(opened, { type: "results" }, fewer), { ...typed, index: 0 }, "the chosen item left: back to the results");
  const again = search(data, "pro", { limit: 50 }).results;
  const settled = paletteReduce({ ...opened, index: 4 }, { type: "results", previous: results }, again);
  assert.deepEqual(settled, { query: "pro", stage: "verbs", index: 4, item: flat(again)[2] }, "the whole settled state");
  assert.equal(settled.item, flat(again)[2], "the chosen item is re-resolved to the fresh object");
  assert.notEqual(settled.item, opened.item, "and no longer the one the previous results held");
  assert.deepEqual(paletteReduce({ ...typed, index: 40 }, { type: "results" }, results), { ...typed, index: list.length - 1 }, "the index is clamped");
  // In the results stage the highlight follows its item when a refresh moves it.
  const shifted = { ...results, groups: [{ section: "commands", label: "Commands", items: [{ kind: "view", id: "view:overview", label: "Go to Overview", view: "overview" }, ...list.slice(0, 3)] }] };
  assert.deepEqual(paletteReduce({ ...typed, index: 1 }, { type: "results", previous: results }, shifted), { ...typed, index: 2 }, "the item moved down one place");
  assert.deepEqual(paletteReduce({ ...typed, index: 2 }, { type: "results", previous: results }, fewer), { ...typed, index: Math.min(2, flat(fewer).length - 1) }, "an item that left falls back to the clamp");
  assert.deepEqual(paletteReduce({ ...typed, query: "   " }, { type: "back" }, results), { ...typed, query: "   ", closed: true }, "a blank query closes");
});

test("a hostile alias is labelled with its escaped text and never with the raw alias", () => {
  const data = snapshot();
  const [raw] = data.launchdDefinitions;
  const alias = "Night\u{202E}ly\njob";
  // A stub store, so the alias reaches the palette exactly as written here.
  const aliases = { get: id => id === raw.id ? alias : null };
  const model = overview(data, "night", context(), aliases);
  const visibility = processVisibility(data, model, "night", context(), new Set());
  const results = paletteResults({ snapshot: data, model, visibility, query: "night", context: context(), aliases, limit: 50 });
  const item = items(results, "scheduled").find(candidate => candidate.id === raw.id);
  assert.equal(item.label, "Night\\u202Ely\\u000Ajob");
  assert.equal(item.label, safe(alias));
  assert.notEqual(item.label, alias);
  assert.ok(item.meta.startsWith("Declared label: sample.interval · "), "the declared label stays visible under the alias");
  assert.doesNotMatch(`${item.label} ${item.meta}`, /[\p{Cc}\p{Cf}]/u);
  // The drawn rows carry the same escaped label, in the results and as the verbs heading.
  assert.ok(paletteRows(paletteState(), results, { view: "overview" }).some(row => row.option && row.label === safe(alias)));
  assert.deepEqual(paletteRows({ query: "night", stage: "verbs", index: 0, item }, results, { view: "overview" })[0], heading(safe(alias)));
});

test("an empty list is counted as no results and drawn as one heading", () => {
  const none = search(snapshot(), "nothing matches here").results;
  assert.equal(paletteCountText(none), "No results");
  assert.deepEqual(paletteRows(paletteState(), none, { view: "overview" }), [heading("No results", "palette-empty")]);
  assert.deepEqual(paletteRows(paletteState(), none), [heading("No results", "palette-empty")], "the view matters to view items only");
});

test("the results stage heads every group, marks a hidden process and says when the list is cut", () => {
  const data = snapshot();
  data.processes.push({ ...data.processes[0], id: ID("6"), pid: 102, displayLabel: "worker-queue", executablePath: "/fixture/tools/worker-queue" });
  data.listeners.push({ ...data.listeners[0], id: ID("7"), processId: ID("6"), reportedName: "worker-queue", port: 4318 });
  data.listeners.push({ ...data.listeners[0], id: ID("8"), port: 4319 });
  const found = search(data, "worker", { savedHidden: [ID("1")], limit: 50 }).results;
  const rows = paletteRows(paletteState(), found, { view: "overview" });
  assert.deepEqual(rows.filter(row => !row.option), found.groups.map(group => heading(group.label)), "one heading per group, in page order");
  assert.deepEqual(rows.filter(row => row.option).map(row => row.label), flat(found).map(item => item.label), "the options are the items in order");
  const at = rows.findIndex(row => !row.option && row.label === "Processes");
  assert.deepEqual(rows.slice(at, at + 3), [
    heading("Processes"), option("worker-preview", "127.0.0.1:4317 TCP · 2 listeners", false, "hidden", OBSERVED), option("worker-queue", "127.0.0.1:4318 TCP", false, "", OBSERVED)
  ]);
  assert.deepEqual(rows.filter(row => row.option && row.badge).map(row => row.label), ["worker-preview"], "only the hidden group carries the badge");
  assert.equal(paletteCountText(found), `${found.total} results`);
  assert.equal(paletteCountText({ ...found, total: 1 }), "1 result");

  const cutList = search(fleet(), "fleet", { limit: 5 }).results;
  const cutRows = paletteRows(paletteState(), cutList, { view: "overview" });
  assert.deepEqual(cutRows, [
    heading("DDEV projects"), ...items(cutList, "projects").map(item => option(item.label, item.meta, false, "", item.states)),
    heading("Containers"), ...items(cutList, "containers").map(item => option(item.label, item.meta, false, "", item.states)),
    heading("Showing the first 5 of 10. Type more to narrow the list.", "palette-more")
  ]);
  assert.deepEqual(cutRows.map(row => row.option), [false, true, true, true, false, true, true, false]);
  assert.deepEqual(cutRows[1], option("fleet-01", "/fixture/fleet-01", false, "", PAUSED));
  assert.equal(paletteCountText(cutList), "10 results, first 5 shown");
  assert.equal(paletteCountText(search(fleet(), "fleet").results), "10 results", "a list that fits says its count alone");
});

test("the verbs stage heads the verbs with the item's label and says why one is unavailable or failed", () => {
  const { results } = search(snapshot(), "sample-project", { limit: 50 });
  const [project] = items(results, "projects");
  const opened = { query: "sample-project", stage: "verbs", index: 0, item: project };
  const first = [heading("sample-project"), option("Jump to row", ""), option("Open evidence", ""), option("Expand row", ""), option("Copy address", "No address", true)];
  assert.deepEqual(paletteRows(opened, results, { view: "overview" }), [...first, option("Copy working directory", "")]);
  assert.deepEqual(paletteRows(opened, results, { view: "overview", failed: "copy-directory" }),
    [...first, option("Copy working directory", "", false, "", [{ label: "Could not copy", tone: "bad" }])], "a failed copy stays available and says so as a failure");
  assert.deepEqual(paletteRows(opened, results, { view: "overview", failed: null }), paletteRows(opened, results, { view: "overview" }));
  assert.deepEqual(paletteRows({ ...opened, item: null }, results, { view: "overview" }), paletteRows(paletteState(), results, { view: "overview" }), "verbs without an item draw the results");
});

test("the view the page already shows is listed disabled with its reason", () => {
  const { results } = search(snapshot(), "");
  assert.equal(paletteCountText(results), "9 results");
  assert.deepEqual(paletteRows(paletteState(), results, { view: "projects" }), [
    heading("Commands"), option("Go to Overview", ""), option("Go to DDEV projects", "Already here", true), option("Go to Forwards", ""),
    option("Go to Processes", ""), option("Go to Containers", ""), option("Go to Scheduled work", ""),
    option("Go to Work", ""), option("Go to Services", "Already here", true), option("Go to Artifacts", "")
  ]);
  for (const view of VIEWS) {
    const disabled = paletteRows(paletteState(), results, { view: view.id }).filter(row => row.option && row.disabled);
    assert.deepEqual(disabled, [option(`Go to ${view.label}`, "Already here", true), option("Go to Services", "Already here", true)], view.id);
  }
});

test("a result shows the states of its row: separate container reports, both scheduled badges, and amber once dated", () => {
  const data = snapshot();
  data.containers[0].reportedHealth = "unhealthy";
  const found = (query, section, at = context()) => {
    const model = overview(data, query, at);
    const visibility = processVisibility(data, model, query, at, new Set());
    return items(paletteResults({ snapshot: data, model, visibility, query, context: at, limit: 50 }), section).map(item => [item.label, item.states]);
  };
  // Running stays green beside a red health report; a container without a health report shows its state alone.
  assert.deepEqual(found("sample-", "containers"), [
    ["sample-api", [{ label: "Running", tone: "ok" }, { label: "Reported health: Unhealthy", tone: "bad" }]],
    ["sample-cache", [{ label: "Exited", tone: "off" }]]
  ]);
  assert.deepEqual(found("sample.c", "scheduled"), [
    ["sample.calendar", [{ label: "Not listed (caller context)", tone: "off" }, { label: "GUI: disabled", tone: "off" }]],
    ["sample.conditions", [{ label: "Listed, no PID", tone: "present" }, { label: "GUI: enabled", tone: "ok" }]]
  ]);
  // Past every freshness limit no result keeps green or red, and every label says it is dated.
  const stale = { ...context(), now: START + 90001 };
  assert.deepEqual(found("sample-api", "containers", stale), [["sample-api", [{ label: "Last reported: Running", tone: "attention" }, { label: "Last reported health: Unhealthy", tone: "attention" }]]]);
  assert.deepEqual(found("sample-project", "projects", stale), [["sample-project", [{ label: "Last known: Paused", tone: "attention" }]]]);
  assert.deepEqual(found("worker-preview", "processes", stale), [["worker-preview", [{ label: "Last observed", tone: "attention" }]]]);
  assert.deepEqual(found("sample.c", "scheduled", stale).map(([, states]) => states), Array(2).fill([{ label: "Runtime unknown", tone: "unknown" }]));
  assert.deepEqual(found("fixture.example", "routes", { ...context(), uncertain: true })[0][1], [{ label: "Last known observation: Compatible listener observed", tone: "unknown" }]);
});

test("a container copy address brackets an IPv6 bind address as a listener's is bracketed", () => {
  const data = snapshot();
  data.containers[0].ports[0].bindAddress = "::1";
  const { results } = search(data, "sample-api");
  const container = flat(results).find(item => item.kind === "container");
  assert.equal(container.meta, "[::1]:18080");
  assert.equal(verb(container, "copy-address").value, "[::1]:18080");
});

// The saved artifact inventory as the page hands it to the palette: searchableInventory(...) of its client state.
const artifactBundle = (extra = {}) => ({ id: "aa-1", path: "/synthetic/demo/artifacts/trace-round", complete: true, metadata_digest: "digest", bytes: 10, files: 1, members: [], ...extra });
function searchBundles(query, artifacts, { limit } = {}) {
  const data = snapshot(), model = overview(data, query, context());
  const visibility = processVisibility(data, model, query, context(), new Set());
  return paletteResults({ snapshot: data, model, visibility, query, context: context(), artifacts, ...(limit === undefined ? {} : { limit }) });
}

test("a query lists the matching bundles of a held inventory as the last group, named with its scan", () => {
  const bundles = [
    artifactBundle(),
    artifactBundle({ id: "aa-2", path: "/synthetic/demo/artifacts/trace-big", bytes: 90, protected: true }),
    artifactBundle({ id: "aa-3", path: "/synthetic/other/sql", bytes: 50, assessment: { purpose: "Trace notes", digest: "digest" }, decision: { digest: "digest", choice: "keep" } }),
    artifactBundle({ id: "aa-4", path: "/synthetic/other/unrelated", review_state: "changed" })
  ];
  const ready = { state: "ready", bundles, scan: "scanned Oct 2, 10:00 AM · partial" };
  const results = searchBundles("TRACE", ready, { limit: 50 });
  assert.equal(sections(results).at(-1), "artifacts");
  assert.equal(results.groups.at(-1).label, "Artifact bundles · scanned Oct 2, 10:00 AM · partial");
  // Every scope is searched, by path, ID, project, purpose and value; the largest comes first.
  assert.deepEqual(items(results, "artifacts"), [
    { kind: "bundle", id: "aa-2", label: "trace-big", meta: "/synthetic/demo/artifacts/trace-big", section: "artifacts", states: [{ label: "Protected", tone: "off" }], copy: { id: "aa-2", path: "/synthetic/demo/artifacts/trace-big" } },
    { kind: "bundle", id: "aa-3", label: "sql", meta: "/synthetic/other/sql", section: "artifacts", states: [{ label: "Keep", tone: "ok" }], copy: { id: "aa-3", path: "/synthetic/other/sql" } },
    { kind: "bundle", id: "aa-1", label: "trace-round", meta: "/synthetic/demo/artifacts/trace-round", section: "artifacts", states: [{ label: "Needs review", tone: "attention" }], copy: { id: "aa-1", path: "/synthetic/demo/artifacts/trace-round" } }
  ]);
  assert.equal("note" in results, false);
  assert.deepEqual(items(searchBundles("unrelated", ready), "artifacts").map(item => item.states), [[{ label: "Review again", tone: "attention" }]]);
  // Without a query the records would be the whole page, and so would the bundles.
  assert.deepEqual(sections(searchBundles("", ready)), ["commands"]);
  assert.deepEqual(sections(searchBundles("zzz-no-match", ready)), []);
  // A caller that searches no bundles gets the results it got before.
  assert.deepEqual(searchBundles("trace", null), search(snapshot(), "trace").results);

  // Bundles take turns with the record sections under the cut and count in the total.
  const many = { state: "ready", scan: "scanned Oct 2, 10:00 AM", bundles: Array.from({ length: 40 }, (_, index) => artifactBundle({ id: `aa-${index}`, path: `/synthetic/fixture-${index}`, bytes: 100 - index })) };
  const cut = searchBundles("fixture", many, { limit: 6 });
  const without = search(snapshot(), "fixture", { limit: 6 }).results;
  assert.equal(cut.total, without.total + 40);
  assert.equal(cut.truncated, true);
  assert.ok(sections(cut).length > 1 && sections(cut).at(-1) === "artifacts", "the record sections keep their places");
  assert.deepEqual(ids(items(cut, "artifacts")), ids(many.bundles).slice(0, items(cut, "artifacts").length), "a cut group keeps its first items");
  assert.ok(items(cut, "artifacts").length <= 3, "the bundles do not crowd out the records");
});

test("a bundle's name and path are escaped for display and copied raw", () => {
  const path = "/synthetic/demo/evil\u202Ename";
  const [item] = items(searchBundles("evil", { state: "ready", scan: "scanned Oct 2, 10:00 AM", bundles: [artifactBundle({ path })] }), "artifacts");
  assert.equal(item.label, safe("evil\u202Ename"));
  assert.equal(item.meta, safe(path));
  assert.doesNotMatch(item.label + item.meta, /\u202E/);
  assert.equal(item.copy.path, path);
});

test("a query that cannot search the bundles says why in one note; an empty query says nothing", () => {
  for (const [state, note] of [
    ["pending", "Reading the artifact inventory…"],
    ["unread", "Artifact bundles are not searched: the inventory was not read."],
    ["none", "Artifact bundles are not searched: no inventory is available."]
  ]) {
    const results = searchBundles("pro", { state });
    assert.equal(results.note, note);
    assert.equal(sections(results).includes("artifacts"), false);
    assert.deepEqual(paletteRows(paletteState(), results, { view: "overview" }).at(-1), heading(note, "palette-more"));
    assert.equal("note" in searchBundles(" ", { state }), false, state);
    // A cut list states its cut first; the note stays the closing line.
    const cut = paletteRows(paletteState(), searchBundles("o", { state }, { limit: 3 }), { view: "overview" });
    assert.match(cut.at(-2).label, /^Showing the first 3 of /);
    assert.deepEqual(cut.at(-1), heading(note, "palette-more"));
    // The note follows "No results" when nothing else matched.
    assert.deepEqual(paletteRows(paletteState(), searchBundles("zzz-no-match", { state }), { view: "overview" }), [heading("No results", "palette-empty"), heading(note, "palette-more")]);
  }
});

test("a bundle offers to open in the artifacts area and two copies, and the reducer carries them", () => {
  const ready = { state: "ready", scan: "scanned Oct 2, 10:00 AM", bundles: [artifactBundle()] };
  const results = searchBundles("trace-round", ready);
  const [item] = items(results, "artifacts");
  assert.deepEqual(paletteVerbs(item, { view: "overview", area: "services" }), [
    { id: "open-bundle", label: "Open in Artifacts", available: true, reason: null, bundle: "aa-1" },
    copied("copy-bundle-id", "Copy bundle ID", "aa-1"), copied("copy-path", "Copy path", "/synthetic/demo/artifacts/trace-round")
  ]);
  assert.deepEqual(paletteVerbs(item, { view: "overview", area: "artifacts" }), paletteVerbs(item), "the verbs depend on neither view nor area");
  const index = flat(results).indexOf(item);
  const typed = { query: "trace-round", stage: "results", index, item: null };
  const opened = paletteReduce(typed, { type: "select", view: "overview", area: "services" }, results);
  assert.deepEqual(opened, { query: "trace-round", stage: "verbs", index: 0, item });
  assert.deepEqual(paletteReduce(opened, { type: "select" }, results), { ...opened, action: { verb: "open-bundle", item } });
  assert.deepEqual(paletteReduce({ ...opened, index: 2 }, { type: "select" }, results), { ...opened, index: 2, action: { verb: "copy-path", item } });
  assert.deepEqual(paletteRows(opened, results, { view: "overview" }), [heading("trace-round"), option("Open in Artifacts", ""), option("Copy bundle ID", ""), option("Copy path", "")]);
  assert.deepEqual(paletteRows(typed, results, { view: "overview" }).slice(-2),
    [heading("Artifact bundles · scanned Oct 2, 10:00 AM"), option("trace-round", "/synthetic/demo/artifacts/trace-round", false, "", [{ label: "Needs review", tone: "attention" }])]);
  // A refresh that no longer lists the bundle drops the verbs stage back to the results.
  const gone = searchBundles("trace-round", { state: "ready", scan: ready.scan, bundles: [] });
  assert.deepEqual(paletteReduce(opened, { type: "results", previous: results }, gone), { query: "trace-round", stage: "results", index: 0, item: null });
});

function workEntry(overrides = {}) {
  return {
    id: "work-sample",
    record_key: "work-sample",
    kind: "project",
    name: "Sample Studio",
    purpose: "Synthetic fixture project for Work palette tests",
    run_commands: [{ label: "Start", command: "npm run dev" }],
    entry_instructions: [],
    aliases: ["studio"],
    work_areas: ["Fixture"],
    ...overrides
  };
}
function searchWork(query, work, { data = snapshot(), artifacts = null, limit } = {}) {
  const model = overview(data, query, context());
  const visibility = processVisibility(data, model, query, context(), new Set());
  return paletteResults({ snapshot: data, model, visibility, query, context: context(), artifacts, work, ...(limit === undefined ? {} : { limit }) });
}

test("searchableWork returns null when absent or empty, and lists Work first among record groups (Work, then Services, then Artifacts)", () => {
  assert.equal(searchableWork(null), null);
  assert.equal(searchableWork({ projects: [] }), null);

  const directory = { projects: [workEntry()] };
  const ready = { state: "ready", scan: "scanned Oct 2, 10:00 AM", bundles: [artifactBundle({ id: "aa-sample", path: "/synthetic/demo/sample-bundle" })] };
  const results = searchWork("sample", { directory, organization: null }, { artifacts: ready });
  assert.equal(sections(results)[0], "work", "Work entries come before Services and Artifacts");
  assert.ok(sections(results).includes("projects") || sections(results).includes("routes") || sections(results).includes("processes"), "Services records still match");
  assert.equal(sections(results).at(-1), "artifacts", "Artifacts stay last");
  assert.equal(results.groups[0].label, "Work");
  assert.deepEqual(ids(items(results, "work")), ["work-sample"]);

  // An empty query lists only commands and never reveals Work entries.
  const empty = searchWork("   ", { directory, organization: null });
  assert.deepEqual(sections(empty), ["commands"]);

  // Without held authenticated Work data (pre-auth / after logout), no Work group appears.
  const signedOut = searchWork("sample", null, { artifacts: ready });
  assert.equal(sections(signedOut).includes("work"), false);
});

test("Work search finds text labels in array capabilities", () => {
  const directory = { projects: [workEntry({ capabilities: [["hot-reload", { toString: null }]] })] };
  const results = searchWork("hot-reload", { directory, organization: null });
  assert.deepEqual(ids(items(results, "work")), ["work-sample"]);
});

test("Work entries offer only read-only open and copy verbs, never start or stop actions, and respect skill or absent commands", () => {
  const directory = {
    projects: [
      workEntry({ id: "w-cmd", record_key: "w-cmd", name: "Command Tool", kind: "tool", tool_kind: "cli", run_commands: [{ command: "aid status" }] }),
      workEntry({ id: "w-skill", record_key: "w-skill", name: "Skill Helper", kind: "tool", tool_kind: "skill", run_commands: [], entry_instructions: [{ kind: "skill", name: "/check-notes" }] }),
      workEntry({ id: "w-none", record_key: "w-none", name: "Plain Notes", run_commands: [], entry_instructions: [] })
    ]
  };
  const cmdItem = items(searchWork("command tool", { directory }), "work")[0];
  assert.deepEqual(paletteVerbs(cmdItem, { view: "overview", area: "services" }), [
    { id: "open-work", label: "Open in Work", available: true, reason: null, entry: "w-cmd" },
    copied("copy-work-command", "Copy declared command", "aid status")
  ]);

  const skillItem = items(searchWork("skill helper", { directory }), "work")[0];
  assert.deepEqual(paletteVerbs(skillItem, { view: "overview", area: "work" }), [
    { id: "open-work", label: "Open in Work", available: true, reason: null, entry: "w-skill" },
    copied("copy-work-command", "Copy skill call", "/check-notes")
  ]);

  const noneItem = items(searchWork("plain notes", { directory }), "work")[0];
  assert.deepEqual(paletteVerbs(noneItem, { view: "overview", area: "work" }), [
    { id: "open-work", label: "Open in Work", available: true, reason: null, entry: "w-none" },
    { id: "copy-work-command", label: "Copy declared command", available: false, reason: "No command declared", value: null }
  ]);

  // Reducer carries open-work and copy-work-command cleanly and drops verbs if the entry disappears.
  const results = searchWork("command tool", { directory });
  const listed = items(results, "work")[0];
  const index = flat(results).indexOf(listed);
  const typed = { query: "command tool", stage: "results", index, item: null };
  const opened = paletteReduce(typed, { type: "select", view: "overview", area: "services" }, results);
  assert.deepEqual(opened, { query: "command tool", stage: "verbs", index: 0, item: listed });
  assert.deepEqual(paletteReduce(opened, { type: "select" }, results), { ...opened, action: { verb: "open-work", item: listed } });
  assert.deepEqual(paletteReduce({ ...opened, index: 1 }, { type: "select" }, results), { ...opened, index: 1, action: { verb: "copy-work-command", item: listed } });
  const gone = searchWork("command tool", null);
  assert.deepEqual(paletteReduce(opened, { type: "results", previous: results }, gone), { query: "command tool", stage: "results", index: 0, item: null });
});

test("Work entries escape hostile characters for display, preserve raw copy commands, and respect personal names, namespaces, and neutral multi-folder groups", () => {
  const rawCommand = "echo \u202Eunsafe";
  const a = workEntry({ id: "dup-id", record_key: "dup-a", name: "Evil\u202EName", purpose: "Check \u202Eescaping", run_commands: [{ command: rawCommand }] });
  const b = workEntry({ id: "dup-id", record_key: "dup-b", name: "Evil\u202EName", purpose: "Second checkout", run_commands: [{ command: "other" }] });
  const personal = workEntry({ id: "single", record_key: "single", name: "Declared Name", purpose: "Personal alias check", run_commands: [{ command: "make test" }] });

  const organization = {
    namespaces: () => [{ id: "ns-client", label: "Client Desk" }],
    name: item => item.id === "single" ? "My Alias" : item.name,
    namespace: item => item.id === "single" ? "ns-client" : "",
    projectGroups: () => [
      { id: "dup-id", item: a, members: [a, b], main: null },
      { id: "single", item: personal, members: [personal], main: personal }
    ]
  };
  const directory = { projects: [a, b, personal] };

  // Personal alias & namespace are searchable and shown in label/meta; declared name stays in meta.
  const singleRes = searchWork("client desk", { directory, organization });
  const [singleItem] = items(singleRes, "work");
  assert.equal(singleItem.label, "My Alias");
  assert.match(singleItem.meta, /Declared Name/);
  assert.match(singleItem.meta, /Client Desk/);
  assert.equal(singleItem.copy.command, "make test");

  // Neutral multi-folder group uses aid-project:<id>, escapes hostile chars, and withholds direct command copy.
  const neutralRes = searchWork("evil", { directory, organization });
  const [neutralItem] = items(neutralRes, "work");
  assert.equal(neutralItem.id, "aid-project:dup-id");
  assert.doesNotMatch(neutralItem.label + neutralItem.meta, /\u202E/);
  assert.equal(neutralItem.copy.command, null);

  // Without a neutral group block, raw command stays untouched for clipboard copy while label/meta are escaped.
  const rawRes = searchWork("evil", { directory: { projects: [a] } });
  const [rawItem] = items(rawRes, "work");
  assert.doesNotMatch(rawItem.label + rawItem.meta, /\u202E/);
  assert.equal(rawItem.copy.command, rawCommand);
});

test("highlightPlan leaves Services view unchanged for Work items", () => {
  const directory = { projects: [workEntry()] };
  const [item] = items(searchWork("sample", { directory }), "work");
  assert.deepEqual(highlightPlan(item, { view: "overview", folds: new Set(["projects"]) }), {
    view: "overview",
    unfold: null,
    rowId: null,
    reveal: null
  });
});
