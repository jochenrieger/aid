// Pure model of the command palette: the results for a query, the read-only
// verbs of a result, the keyboard state and the rows the listbox shows. The
// caller supplies the overview model and the process visibility for the same
// query; this module performs no transport or host access and never touches a
// document.
import { containerStatus, hostPort, listenerStatus, projectStatus, safe, scheduledObservation, unknown, workingDirectory } from "./model.js";
import { trace } from "./overview-model.js";
import { SECTIONS } from "./folds.js";
import { bundleName, bundleState, filterBundles, stateLabel } from "./artifacts-model.js";

// The views in nav order. The ids are the page's data-view values; every id
// but the overview's is also the overview section that view shows alone.
export const VIEWS = [
  { id: "overview", label: "Overview" }, { id: "projects", label: "DDEV projects" }, { id: "routes", label: "Forwards" },
  { id: "processes", label: "Processes" }, { id: "containers", label: "Containers" }, { id: "scheduled", label: "Scheduled work" }
];
const LABELS = new Map(VIEWS.map(view => [view.id, view.label]));
// The areas of the rail's switch, in its order. An area is everything the
// page shows below the rail; the views above belong to the services area.
export const AREAS = [{ id: "work", label: "Work" }, { id: "services", label: "Services" }, { id: "artifacts", label: "Artifacts" }];

// Copy values are the raw observed text, since the page copies text and not
// markup. They are never displayed: labels and meta stay the escaped strings.
const nonEmpty = value => typeof value === "string" && value !== "" ? value : null;
function listenerAddress(listener) {
  if (!listener || nonEmpty(listener.address) === null) return null;
  return hostPort(listener.address, listener.port, listener.family === "IPv6");
}
// A container's address is its first published port with a known bind address.
function containerAddress(container) {
  const mapping = container.ports.find(port => port.publicPort !== null && port.bindAddress !== null);
  if (!mapping) return null;
  return hostPort(mapping.bindAddress, mapping.publicPort, mapping.bindAddress.includes(":"));
}
// The route's displayed directory is the escaped one its matched listeners
// share. The raw one is offered only when they agree on it unescaped as well.
function routeDirectory(route, listeners, processes) {
  if (route.directory === "") return null;
  const directories = route.correlation.listenerIds.map(id => processes.get(listeners.get(id)?.processId)?.cwd);
  return directories.every(directory => directory === directories[0]) ? nonEmpty(directories[0]) : null;
}

// Every record item carries states: the words and tones of the pills its row
// leads with on the page, from the same helpers, so a result reads as its row.
function recordItems(section, { snapshot, model, visibility, context, search, aliases }) {
  // A stopped project sits in the closed stopped group; the item says so.
  if (section === "projects") {
    const project = (record, stopped) => ({
      kind: "project", id: record.id, label: record.name, meta: record.address, section, stopped, record,
      states: [projectStatus(record, snapshot, context)],
      copy: { address: null, directory: nonEmpty(record.raw.root) }
    });
    return [...model.primary.map(record => project(record, false)), ...model.stopped.map(record => project(record, true))];
  }
  if (section === "routes") {
    const listeners = new Map(snapshot.listeners.map(listener => [listener.id, listener]));
    const processes = new Map(snapshot.processes.map(process => [process.id, process]));
    // The page heads a named route with its saved name or derived name
    // and keeps the configured address visible under it; the palette carries
    // the same strings and says where the name comes from.
    return model.routes.map(record => {
      const named = record.naming.source !== "configured";
      const verdict = trace(snapshot, record, context);
      return {
        kind: "exposure", id: record.id, label: named ? record.naming.title : record.name,
        meta: named ? `${record.naming.indicator} · Configured route: ${record.name} · ${record.address}` : record.address, section, record,
        states: [{ label: verdict.label, tone: verdict.tone }],
        copy: { address: nonEmpty(record.raw.target), directory: routeDirectory(record, listeners, processes) }
      };
    });
  }
  if (section === "processes") {
    // The palette lists every matching group. A hidden one is marked, not dropped.
    const marked = new Set(visibility.markedGroups.map(group => group.id));
    // The group matched when any listener did, or by its saved name or note,
    // so the listener shown and copied is the first one the query matched,
    // else the group's first. The page heads a named process with its saved
    // name and keeps the reported short label under it; the palette carries
    // the same two strings.
    return model.processGroups.map(group => {
      const row = group.rows.find(candidate => candidate.search.includes(safe(search))) ?? group.rows[0];
      return {
        kind: "process", id: group.id, label: group.name,
        meta: `${group.named ? `Reported as ${group.reported} · ` : ""}${row.address}${group.rows.length > 1 ? ` · ${group.rows.length} listeners` : ""}`,
        section, hidden: marked.has(group.id), group,
        // The state is that of the listener the item shows.
        states: [listenerStatus(row, snapshot, context)],
        copy: { address: listenerAddress(row.raw), directory: workingDirectory(group.process) === "" ? null : group.process.cwd }
      };
    });
  }
  if (section === "containers") return model.containers.map(record => {
    const address = containerAddress(record.raw);
    // Health is a second state only when the engine reports one.
    const status = containerStatus(record, snapshot, context);
    const reported = record.raw.reportedHealth !== null && record.raw.reportedHealth !== "none";
    return { kind: "container", id: record.id, label: record.name, meta: address === null ? "" : safe(address), section, record,
      states: reported ? [status.state, status.health] : [status.state],
      copy: { address, directory: null } };
  });
  // The page heads a definition with its saved name when one exists, keeps
  // the declared label visible under it and marks a duplicate declared label;
  // the palette carries the same three strings.
  return model.definitions.map(record => {
    const alias = aliases?.get(record.id) ?? null;
    const declared = alias === null ? "" : `Declared label: ${unknown(record.raw.label)} · `;
    const observed = scheduledObservation(record.raw, snapshot, context);
    return {
      kind: "definition", id: record.id, label: alias === null ? record.name : safe(alias),
      meta: `${declared}${safe(observed.caption)}${record.ambiguous ? " · Duplicate label" : ""}`, section, record,
      states: observed.gui ? [observed.status, observed.gui] : [observed.status],
      copy: { address: null, directory: null }
    };
  });
}

// The held authenticated Work entries a query matches. A Work entry is a
// declared launcher record, never a running observation; commands are copy-only
// and nothing in the palette starts or stops a local server.
const WORK_TOOL_KINDS = new Set(["app", "cli", "script", "workflow", "skill"]);
function workKindLabel(item, organization) {
  if (item.kind === "tool") return WORK_TOOL_KINDS.has(item.tool_kind) ? item.tool_kind : "tool";
  return !organization && item.collection === "helpers" ? "app" : "project";
}
function workCommandOf(item, blocked) {
  if (blocked) return { value: null, label: "Copy declared command" };
  for (const entry of Array.isArray(item.run_commands) ? item.run_commands : []) {
    if (typeof entry?.command === "string" && entry.command.trim() !== "") {
      return { value: entry.command, label: "Copy declared command" };
    }
  }
  for (const entry of Array.isArray(item.entry_instructions) ? item.entry_instructions : []) {
    if (entry?.kind === "skill" && typeof entry.name === "string" && entry.name.trim() !== "") {
      return { value: entry.name, label: "Copy skill call" };
    }
  }
  return { value: null, label: "Copy declared command" };
}
function workHaystack(item) {
  const list = value => Array.isArray(value) ? value : [];
  return [
    item.name, item.purpose, item.short_description, item.customer, item.owner?.name, item.tool_kind,
    ...list(item.aliases), ...list(item.work_areas),
    ...list(item.capabilities).map(entry => typeof entry === "string" ? entry : (Array.isArray(entry) ? entry : [entry?.name, entry?.summary, entry?.id]).filter(value => typeof value === "string").join(" ")),
    ...list(item.run_commands).map(entry => entry?.command),
    ...list(item.entry_instructions).map(entry => entry?.name),
    ...list(item.endpoints).map(entry => entry?.url)
  ].filter(value => typeof value === "string" && value !== "").join(" ");
}
export function searchableWork(directory, organization = null) {
  if (!directory || !Array.isArray(directory.projects) || directory.projects.length === 0) return null;
  const groups = typeof organization?.projectGroups === "function"
    ? organization.projectGroups(directory.projects)
    : directory.projects.map(item => ({ item, members: [item], main: item }));
  const namespaces = Array.isArray(organization?.namespaces?.()) ? organization.namespaces() : [];
  const nsLabel = value => value ? namespaces.find(n => n.id === value)?.label || "" : "";
  return groups.map(group => {
    const item = group.item;
    const neutral = group.main === null;
    const displayName = neutral ? item.name : (organization?.name?.(item) || item.name);
    const key = group.id && group.members.length > 1 ? `aid-project:${group.id}` : (item.record_key || item.id);
    const kind = workKindLabel(item, organization);
    const description = item.short_description || item.purpose || "";
    const command = workCommandOf(item, neutral);
    const memberText = group.members.map(member => {
      const memberName = organization?.name?.(member) || member.name;
      const memberNs = organization && member.kind !== "tool" ? nsLabel(organization.namespace?.(member)) : "";
      return [workHaystack(member), memberName, memberNs].filter(Boolean).join(" ");
    }).join(" ");
    const itemNs = !neutral && organization && item.kind !== "tool" ? nsLabel(organization.namespace?.(item)) : "";
    const metaParts = [
      displayName !== item.name ? safe(item.name) : "",
      safe(kind),
      itemNs ? safe(itemNs) : "",
      description ? safe(description) : ""
    ].filter(Boolean);
    return {
      id: key,
      label: safe(displayName),
      meta: metaParts.join(" · "),
      nameLower: String(displayName ?? "").toLocaleLowerCase(),
      descriptionLower: String(description).toLocaleLowerCase(),
      searchText: [memberText, displayName, itemNs].filter(Boolean).join(" ").toLocaleLowerCase(),
      pinned: Boolean(item.pinned),
      copy: { command: command.value, commandLabel: command.label }
    };
  });
}
function workItems(work, query) {
  const entries = Array.isArray(work) ? work : work?.directory ? searchableWork(work.directory, work.organization) : null;
  if (!entries || entries.length === 0) return [];
  const terms = query.trim().toLocaleLowerCase().split(/\s+/).filter(Boolean);
  if (!terms.length) return [];
  return entries.map(entry => {
    let score = entry.pinned ? 4 : 0;
    for (const term of terms) {
      if (!entry.searchText.includes(term)) return null;
      score += entry.nameLower.startsWith(term) ? 100 : entry.nameLower.includes(term) ? 60 : entry.descriptionLower.includes(term) ? 20 : 5;
    }
    return { score, entry };
  }).filter(Boolean)
    .sort((a, b) => b.score - a.score || a.entry.label.localeCompare(b.entry.label, undefined, { sensitivity: "base" }) || a.entry.id.localeCompare(b.entry.id))
    .map(({ entry }) => ({
      kind: "work", id: entry.id, label: entry.label, meta: entry.meta, section: "work",
      states: [],
      copy: { command: entry.copy.command, commandLabel: entry.copy.commandLabel }
    }));
}

// The bundles of the saved inventory a query matches, in every scope and largest first. A bundle is a candidate
// with a review state, not an observation: its state carries the desk's words, green only for a current decision.
const BUNDLE_TONES = { new: "attention", changed: "attention", decided: "ok", protected: "off" };
function bundleItems(bundles, query) {
  return filterBundles(bundles, query, "all").map(bundle => ({
    kind: "bundle", id: bundle.id, label: safe(bundleName(bundle)), meta: safe(bundle.path), section: "artifacts",
    states: [{ label: stateLabel(bundle), tone: BUNDLE_TONES[bundleState(bundle)] }],
    copy: { id: bundle.id, path: bundle.path }
  }));
}
// Why a query lists no bundles when the page holds no inventory to search.
const BUNDLE_NOTES = {
  pending: "Reading the artifact inventory…",
  unread: "Artifact bundles are not searched: the inventory was not read.",
  none: "Artifact bundles are not searched: no inventory is available."
};

// Cuts the non-empty groups to the limit in page order. Every group keeps its
// first item while the limit allows, then the commands fill up, then the
// record sections take turns, so one long section cannot crowd out the others.
function cut(groups, limit) {
  const quota = groups.map(() => 0);
  let left = limit;
  for (let index = 0; index < groups.length && left > 0; index++, left--) quota[index] = 1;
  if (groups[0]?.section === "commands") {
    const more = Math.min(left, groups[0].items.length - quota[0]);
    quota[0] += more;
    left -= more;
  }
  for (let progressed = true; left > 0 && progressed;) {
    progressed = false;
    for (let index = 0; index < groups.length && left > 0; index++) {
      if (groups[index].section === "commands" || quota[index] >= groups[index].items.length) continue;
      quota[index]++;
      left--;
      progressed = true;
    }
  }
  return groups.map((group, index) => ({ ...group, items: group.items.slice(0, quota[index]) })).filter(group => group.items.length);
}

// model is overview(snapshot, query, context, aliases, routeAliases,
// processAliases) and visibility is processVisibility(...) for the same query;
// aliases is the same projection of saved scheduled names the overview
// received. A route's name and a process group's name come with the model's records.
// total counts every match before the cut. The limit is a
// caller constant: a bad one is a programming error, like a missing context.
// artifacts is searchableInventory(...) of the page's inventory state, or null
// when the caller searches no bundles. A query then lists the matching bundles
// as a last group named with their scan, or the results carry a note saying
// why none are searched. work is the held authenticated Work catalogue
// ({ directory, organization } or searchableWork(...)), or null; matching Work
// entries are listed first among record groups (Work, then Services, then
// Artifacts).
export function paletteResults({ snapshot, model, visibility, query, context, aliases = null, artifacts = null, work = null, limit = 12 }) {
  if (!(Number.isInteger(limit) && limit >= 0) && limit !== Infinity) throw new TypeError("Palette limit must be a non-negative integer");
  const search = query.trim().toLowerCase();
  const groups = [{
    section: "commands", label: "Commands",
    items: [
      ...VIEWS.filter(view => view.label.toLowerCase().includes(search))
        .map(view => ({ kind: "view", id: `view:${view.id}`, label: `Go to ${view.label}`, view: view.id })),
      ...AREAS.filter(area => area.label.toLowerCase().includes(search))
        .map(area => ({ kind: "area", id: `area:${area.id}`, label: `Go to ${area.label}`, area: area.id }))
    ]
  }];
  // Without a query the records would be the whole page, so only the commands list.
  if (search && work) groups.push({ section: "work", label: "Work", items: workItems(work, query) });
  if (search) for (const section of SECTIONS) groups.push({ section, label: LABELS.get(section), items: recordItems(section, { snapshot, model, visibility, context, search, aliases }) });
  if (search && artifacts?.state === "ready") groups.push({ section: "artifacts", label: `Artifact bundles · ${artifacts.scan}`, items: bundleItems(artifacts.bundles, query) });
  const matching = groups.filter(group => group.items.length);
  const total = matching.reduce((sum, group) => sum + group.items.length, 0);
  const note = search && artifacts && artifacts.state !== "ready" ? BUNDLE_NOTES[artifacts.state] : null;
  return { query, groups: cut(matching, limit), total, truncated: total > limit, ...(note ? { note } : {}) };
}

// Every verb is read-only: it moves the page, opens what the page already
// holds or copies text. None starts, stops or probes anything. area is the
// area the page shows; a view is shown only while that is the services area.
export function paletteVerbs(item, { view, area = "services" } = {}) {
  if (item.kind === "view") {
    const here = area === "services" && item.view === view;
    return [{ id: "switch", label: item.label, available: !here, reason: here ? "Already here" : null, view: item.view }];
  }
  if (item.kind === "area") {
    const here = item.area === area;
    return [{ id: "area", label: item.label, available: !here, reason: here ? "Already here" : null, area: item.area }];
  }
  const copy = (id, label, value, reason) => ({ id, label, available: value !== null, reason: value === null ? reason : null, value });
  // A Work entry opens its details sheet or copies its declared command. Nothing starts or stops any local server.
  if (item.kind === "work") return [
    { id: "open-work", label: "Open in Work", available: true, reason: null, entry: item.id },
    copy("copy-work-command", item.copy.commandLabel || "Copy declared command", item.copy.command, "No command declared")
  ];
  // A bundle is shown by the artifacts desk; nothing about it is opened, moved or removed.
  if (item.kind === "bundle") return [
    { id: "open-bundle", label: "Open in Artifacts", available: true, reason: null, bundle: item.id },
    copy("copy-bundle-id", "Copy bundle ID", item.copy.id, "No ID"), copy("copy-path", "Copy path", item.copy.path, "No path")
  ];
  // The row id is the one the page uses: the group id for a process, else the record id.
  const row = (id, label) => ({ id, label, available: true, reason: null, target: { section: item.section, rowId: item.id } });
  return [
    row("jump", "Jump to row"), row("evidence", "Open evidence"), row("expand", "Expand row"),
    copy("copy-address", "Copy address", item.copy.address, "No address"),
    copy("copy-directory", "Copy working directory", item.copy.directory, "No directory known")
  ];
}

export function paletteState() {
  return { query: "", stage: "results", index: 0, item: null };
}

const flat = results => (results?.groups ?? []).flatMap(group => group.items);

// results is paletteResults(...) for state.query. A select event carries the
// page's current view and area (the services area when it names none), so a
// switch to what the page already shows is no event. The page sends a
// results event after a refresh changed the list, with the previous results
// as `previous`: in the results stage the highlight follows the item it was
// on, by kind and id, else the index is clamped; in the verbs stage the
// chosen item is re-resolved the same way, or the state drops back to the
// results when the item has left.
export function paletteReduce(state, event, results) {
  // action and closed are one-shot: every event starts without them.
  const stage = state.stage === "verbs" && state.item ? "verbs" : "results";
  const base = { query: state.query, stage, index: state.index, item: stage === "verbs" ? state.item : null };
  const list = stage === "verbs" ? paletteVerbs(base.item) : flat(results);
  const last = Math.max(list.length - 1, 0);
  if (event.type === "query") return { query: String(event.value ?? ""), stage: "results", index: 0, item: null };
  // Moves stop at both ends and never wrap.
  if (event.type === "move") return { ...base, index: Math.min(Math.max(base.index + (Number.isInteger(event.delta) ? event.delta : 0), 0), last) };
  if (event.type === "home") return { ...base, index: 0 };
  if (event.type === "end") return { ...base, index: last };
  if (event.type === "results") {
    if (stage !== "verbs") {
      const was = flat(event.previous)[base.index];
      const now = was ? list.findIndex(candidate => candidate.kind === was.kind && candidate.id === was.id) : -1;
      return { ...base, index: now >= 0 ? now : Math.min(base.index, last) };
    }
    const fresh = flat(results).find(candidate => candidate.kind === base.item.kind && candidate.id === base.item.id);
    return fresh ? { ...base, item: fresh, index: Math.min(base.index, Math.max(paletteVerbs(fresh).length - 1, 0)) } : { ...base, stage: "results", index: 0, item: null };
  }
  if (event.type === "select") {
    const chosen = list[base.index];
    if (!chosen) return base;
    if (stage === "verbs") return chosen.available ? { ...base, action: { verb: chosen.id, item: base.item } } : base;
    const area = event.area ?? "services";
    if (chosen.kind === "view") return area === "services" && chosen.view === event.view ? base : { ...base, action: { verb: "switch", view: chosen.view } };
    if (chosen.kind === "area") return chosen.area === area ? base : { ...base, action: { verb: "area", area: chosen.area } };
    return { ...base, stage: "verbs", index: 0, item: chosen };
  }
  if (event.type === "back") {
    // Back from the verbs returns to the item where it now sits in the results.
    if (stage === "verbs") return { ...base, stage: "results", item: null,
      index: Math.max(flat(results).findIndex(candidate => candidate.kind === base.item.kind && candidate.id === base.item.id), 0) };
    // Back clears a query first and closes only from an empty one.
    return base.query.trim() === "" ? { ...base, closed: true } : { ...base, query: "", index: 0 };
  }
  if (event.type === "close") return { ...base, closed: true };
  return base;
}

// The status line for a results list. A cut list says how many items it kept.
export function paletteCountText(results) {
  if (results.total === 0) return "No results";
  const count = `${results.total} ${results.total === 1 ? "result" : "results"}`;
  return results.truncated ? `${count}, first ${flat(results).length} shown` : count;
}

// What the listbox shows: headings and options in order. Only labels, meta,
// states and reasons are drawn, never copy values or records. states are the
// words and tones of a record's pills; a failed copy is one too, in red. view
// and area are what the page shows now and failed the id of a copy verb the
// page could not carry out.
export function paletteRows(state, results, { view, area = "services", failed = null } = {}) {
  const heading = (label, className = "palette-group") => ({ option: false, label, className });
  const option = (label, meta, disabled = false, badge = "", states = []) => ({ option: true, label, meta, disabled, badge, states });
  if (state.stage === "verbs" && state.item) {
    return [heading(state.item.label), ...paletteVerbs(state.item, { view, area }).map(verb => verb.id === failed
      ? option(verb.label, "", !verb.available, "", [{ label: "Could not copy", tone: "bad" }])
      : option(verb.label, verb.reason ?? "", !verb.available))];
  }
  const rows = [];
  for (const group of results.groups) {
    rows.push(heading(group.label));
    for (const item of group.items) {
      // The view or area the page already shows is listed with its reason, like an unavailable verb.
      const [here] = item.kind === "view" || item.kind === "area" ? paletteVerbs(item, { view, area }) : [];
      rows.push(here ? option(item.label, here.reason ?? "", !here.available) : option(item.label, item.meta, false, item.hidden === true ? "hidden" : "", item.states ?? []));
    }
  }
  if (!rows.length) rows.push(heading("No results", "palette-empty"));
  if (results.truncated) rows.push(heading(`Showing the first ${rows.filter(row => row.option).length} of ${results.total}. Type more to narrow the list.`, "palette-more"));
  // A query that could not search the bundles says so in the closing line.
  if (results.note) rows.push(heading(results.note, "palette-more"));
  return rows;
}

// What the page must do to show the row. A tab view shows its section open
// whatever the folds say, so switching views respects the folds and leaves
// them alone (plan 011). The jump stays on the current view when that view
// already shows the section, else it goes to the section's own view. folds is
// the set the page renders folded now (its effective folds after it settled
// its own search, which it clears first when the row is not among its
// matches): jumping into a section rendered folded unfolds it, and the page
// saves that, since the user asked to see the row. reveal names a row the
// page may hide for another reason: a marked process group (the page reveals
// hidden groups as its Show hidden control does, without changing a session
// choice, when the row is not shown) or a stopped project (the page opens
// the stopped group when it is closed). Both are idempotent for the page.
export function highlightPlan(item, { view, folds = new Set() } = {}) {
  if (item.kind === "view") return { view: item.view, unfold: null, rowId: null, reveal: null };
  // An area, Work or bundle item has no Services row and no view of its own.
  if (item.kind === "area" || item.kind === "work" || item.kind === "bundle") return { view, unfold: null, rowId: null, reveal: null };
  const target = view === "overview" || view === item.section ? view : item.section;
  const reveal = item.kind === "process" && item.hidden === true ? "hidden-process" : item.kind === "project" && item.stopped === true ? "stopped-project" : null;
  return { view: target, unfold: target === "overview" && folds.has(item.section) ? item.section : null, rowId: item.id, reveal };
}
