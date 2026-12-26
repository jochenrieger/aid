// The project list of Work settings > Groups: find projects, tick them and move
// them together. It holds no storage or network authority; the host saves.
import { assign, assignmentFor } from "./work-organization.js";

export const NEW_GROUP = "new", UNASSIGNED = "unassigned";
const counted = (count, noun) => `${count} ${noun}${count === 1 ? "" : "s"}`;
const under = (path, root) => path.startsWith(`${root.path.replace(/\/$/, "")}/`);

// One row per project, as Work lists them. members are the records a move
// changes: the main folder and other folders already added, or every folder
// while no main folder is known.
export function projectRows(groups, adapters) {
  return groups.map(({ id, item, members, folders, main }) => {
    const shown = main ? [main] : members, saved = new Set(shown.map(adapters.namespace).filter(Boolean));
    const name = main ? adapters.name(main) : item.name, paths = shown.map(m => adapters.checkout(m) || m.record_key);
    const collections = [...new Set(shown.map(m => m.collection || "Not specified"))];
    return {
      key: `aid-project:${id}`, name, declared: item.name, paths, collections, main,
      group: saved.size === 1 ? [...saved][0] : null,
      members: main ? [main, ...members.filter(m => m !== main && adapters.binding(m))] : members,
      missing: shown.every(m => folders.some(f => f.path === m.repository && f.available === false)),
      text: [name, item.name, id, ...paths].join(" ").toLocaleLowerCase()
    };
  }).sort((a, b) => a.name.localeCompare(b.name, undefined, { sensitivity: "base" }) || a.key.localeCompare(b.key));
}
export function filterRows(rows, { query = "", group = "", collection = "" }) {
  const terms = query.toLocaleLowerCase().split(/\s+/).filter(Boolean);
  return rows.filter(row => (!group || (row.group ?? UNASSIGNED) === group) && (!collection || row.collections.includes(collection)) && terms.every(term => row.text.includes(term)));
}
// What a move to one group (null is Unassigned) needs: the rows it changes and
// the records to add first, by workspace folder. A key that is listed twice is
// sent once, and the server answers why it was not added.
export function movePlan(rows, target, roots, adapters) {
  const changed = rows.filter(row => row.members.some(m => adapters.binding(m) ? adapters.namespace(m) !== target : target !== null));
  const register = new Map();
  for (const member of target === null ? [] : changed.flatMap(row => row.members)) {
    if (adapters.binding(member)) continue;
    const root = roots.filter(r => under(member.repository ?? "", r)).sort((a, b) => b.path.length - a.path.length)[0] ?? roots[0];
    register.set(root.rootId, (register.get(root.rootId) ?? new Set()).add(member.record_key));
  }
  return { changed, register: [...register].map(([rootId, keys]) => ({ rootId, recordKeys: [...keys] })) };
}
// Only the group of the moved projects changes; a personal name stays.
export function applyMove(organization, rows, target, adapters) {
  let next = organization;
  for (const member of rows.flatMap(row => row.members)) {
    const binding = adapters.binding(member);
    if (binding) next = assign(next, binding.bindingId, target, assignmentFor(next, binding.bindingId).displayName);
  }
  return next;
}
const REASONS = {
  "record-absent": "No longer in the project list", "record-ambiguous": "Listed more than once",
  "already-bound": "Its saved folder does not match now. See Saved projects that need attention"
};
export function skipWords(row, skipped, roots) {
  const reason = skipped.find(s => row.members.some(m => m.record_key === s.recordKey))?.reason;
  if (reason === "outside-root") return row.missing ? "Folder not found" : row.members.some(m => roots.some(r => under(m.repository ?? "", r))) ? "AID cannot open the folder. It may be gone or a link" : "Outside your workspace folders";
  return REASONS[reason] ?? "AID did not add the folder";
}
// The result in words: one sentence, and the names behind every reason.
export function moveResult({ selected, moved, unmoved, label, shownAsUnassigned }) {
  const reasons = new Map(), already = selected - moved.length - unmoved.length;
  for (const { row, reason } of unmoved) reasons.set(reason, [...(reasons.get(reason) ?? []), row.name]);
  if (shownAsUnassigned) {
    const names = moved.filter(row => !row.main).map(row => row.name);
    if (names.length) reasons.set("Moved, but Work shows them under Unassigned until you choose a main folder", names);
  }
  return {
    text: [`${counted(moved.length, "project")} moved to ${label}.`, already ? `${already} already there.` : "", unmoved.length ? `${unmoved.length} not moved.` : ""].filter(Boolean).join(" "),
    reasons: [...reasons].map(([reason, names]) => ({ reason, names }))
  };
}

const GONE = "The group you chose no longer exists. Choose another one. Your selection is kept.";
const el = (tag, text, cls) => { const n = document.createElement(tag); if (text != null) n.textContent = text; if (cls) n.className = cls; return n; };
const button = (text, run) => { const b = el("button", text); b.type = "button"; b.addEventListener("click", run); return b; };
const labelled = (text, control) => { const l = el("label", null, "setup-field"); control.setAttribute("aria-label", text); l.append(el("span", text), control); return l; };
function choices(select, entries, value) {
  const wanted = JSON.stringify(entries);
  if (select.dataset.entries !== wanted) { select.dataset.entries = wanted; select.replaceChildren(...entries.map(([id, label]) => new Option(label, id))); }
  select.value = value;
}

// The element is kept while the settings page around it is redrawn, so ticks,
// filters, focus and the scroll position survive every read and save.
export function createProjectList({ ticked, move, edit, chooseMain }) {
  let rows = [], namespaces = [], busy = false, editable = () => false, nodes = new Map(), result = null;
  const state = { query: "", group: "", collection: "", tickedOnly: false, target: "", label: "" };
  const element = el("section", null, "setup-projects");
  const heading = el("h3", "Projects"); heading.tabIndex = -1;
  const query = el("input"), group = el("select"), collection = el("select"), target = el("select"), label = el("input");
  query.type = "search"; query.autocomplete = "off"; label.autocomplete = "off";
  const collectionField = labelled("Collection", collection), labelField = labelled("New group name", label);
  const filters = el("div", null, "setup-filters"); filters.append(labelled("Find a project", query), labelled("In group", group), collectionField);
  const shownCount = el("span", null, "setup-muted"); shownCount.setAttribute("role", "status");
  const all = button("Select all shown", () => { for (const row of visible()) ticked().add(row.key); drawTicks(); });
  const none = button("Clear", () => { ticked().clear(); filter(); all.focus(); });
  const only = button("Show selected", () => { state.tickedOnly = !state.tickedOnly; filter(); });
  const selection = el("strong"), run = button("Move", () => { void submit(); });
  run.classList.add("setup-primary");
  const status = el("p", null, "setup-move-status"); status.setAttribute("role", "status");
  const pick = el("div", null, "setup-pick"), to = el("div", null, "setup-pick");
  pick.append(selection, all, only, none); to.append(labelled("Move to", target), labelField, run);
  const bar = el("div", null, "setup-move"); bar.append(pick, to, status);
  const reasons = el("div", null, "setup-notice"), columns = el("div", null, "setup-project setup-columns"); columns.setAttribute("aria-hidden", "true");
  const list = el("ul", null, "setup-list"), empty = el("p", "No project matches. Change the search or a filter.", "setup-muted");
  element.append(heading, filters, shownCount, bar, reasons, columns, list, empty);

  const visible = () => filterRows(rows, state).filter(row => !state.tickedOnly || ticked().has(row.key));
  const chosen = () => rows.filter(row => ticked().has(row.key));
  query.addEventListener("input", () => { state.query = query.value; filter(); });
  group.addEventListener("change", () => { state.group = group.value; filter(); });
  collection.addEventListener("change", () => { state.collection = collection.value; filter(); });
  target.addEventListener("change", () => { state.target = target.value; result = null; drawMove(); if (state.target === NEW_GROUP) label.focus(); });
  label.addEventListener("input", () => { state.label = label.value; });
  label.addEventListener("keydown", event => { if (event.key === "Enter" && !event.isComposing) { event.preventDefault(); void submit(); } });

  async function submit() {
    const moving = chosen();
    if (busy) return;
    if (!moving.length || !state.target) { result = { text: moving.length ? "Choose where to move the selected projects." : "Select at least one project.", reasons: [] }; drawMove(); return; }
    result = null;
    const answer = await move(moving, state.target, state.label);
    if (!answer) return;
    result = state.target ? answer : { ...answer, text: `${answer.text} ${GONE}` };
    drawMove();
  }
  function drawMove() {
    choices(target, [["", "Choose a group"], ...namespaces.map(n => [n.id, n.label]), [UNASSIGNED, "Unassigned"], [NEW_GROUP, "New group…"]], state.target);
    labelField.hidden = state.target !== NEW_GROUP;
    if (label.value !== state.label) label.value = state.label;
    target.disabled = label.disabled = busy;
    const count = chosen().length;
    run.textContent = busy ? "Moving…" : count ? `Move ${counted(count, "project")}` : "Move";
    // aria-disabled keeps the keyboard focus on the button while it works.
    run.setAttribute("aria-disabled", String(busy || !count || !state.target));
    status.textContent = busy ? "Moving the selected projects…" : result?.text ?? "";
    reasons.hidden = busy || !result?.reasons.length;
    reasons.replaceChildren(...(result?.reasons ?? []).flatMap(({ reason, names }) => [el("strong", `${reason}:`), el("p", names.join(", "))]));
  }
  function drawTicks() {
    const shown = new Set(visible().map(row => row.key)), count = chosen().length, hidden = chosen().filter(row => !shown.has(row.key)).length;
    for (const [key, { box }] of nodes) { box.checked = ticked().has(key); box.disabled = busy; }
    selection.textContent = `${count} selected${hidden ? `, ${hidden} not shown` : ""}`;
    all.disabled = busy || ![...shown].some(key => !ticked().has(key)); none.disabled = busy || !count; only.disabled = !count;
    only.setAttribute("aria-pressed", String(state.tickedOnly));
    drawMove();
  }
  function filter() {
    if (state.tickedOnly && !chosen().length) state.tickedOnly = false;
    const shown = new Set(visible().map(row => row.key));
    for (const [key, { node }] of nodes) node.hidden = !shown.has(key);
    if (query.value !== state.query) query.value = state.query;
    const collections = [...new Set(rows.flatMap(row => row.collections))].sort();
    if (state.collection && !collections.includes(state.collection)) { state.collection = ""; return filter(); }
    choices(group, [["", "All groups"], ...namespaces.map(n => [n.id, n.label]), [UNASSIGNED, "Unassigned"]], state.group);
    choices(collection, [["", "All collections"], ...collections.map(c => [c, c])], state.collection);
    collectionField.hidden = collections.length < 2; element.classList.toggle("setup-one-collection", collections.length < 2);
    shownCount.textContent = shown.size === rows.length ? counted(rows.length, "project") : `${shown.size} of ${counted(rows.length, "project")}`;
    empty.hidden = Boolean(shown.size); list.hidden = columns.hidden = !shown.size;
    drawTicks();
  }
  function draw(row) {
    const node = el("li", null, "setup-project"), box = el("input"), name = el("label", null, "setup-check"), words = el("span");
    box.type = "checkbox"; box.setAttribute("aria-label", `Select ${row.name} (${row.paths.join(", ")})`);
    box.addEventListener("change", () => { if (box.checked) ticked().add(row.key); else ticked().delete(row.key); result = null; if (state.tickedOnly) filter(); else drawTicks(); });
    words.append(el("strong", row.name), ...(row.name === row.declared ? [] : [el("small", `Original name: ${row.declared}`)]), ...row.paths.map(path => el("small", path)));
    if (!row.main) words.append(el("small", "No main folder yet, so Work shows it under Unassigned.", "setup-project-note"));
    else if (row.missing) words.append(el("small", "Folder not found.", "setup-project-note"));
    name.append(box, words);
    const fact = (title, value) => { const f = el("span", null, "setup-fact"); f.append(el("span", `${title}: `), value); return f; };
    const act = button(row.main ? "Edit" : "Choose main folder", event => { const now = rows.find(r => r.key === row.key) ?? row; if (now.main) edit(now, event.currentTarget); else chooseMain(now); });
    // The name also lets the host find the button again after a redraw.
    act.dataset.control = row.main ? `Edit group and name of ${row.name}` : `Choose main folder of ${row.name}`; act.setAttribute("aria-label", act.dataset.control);
    node.append(name, fact("Group", namespaces.find(n => n.id === row.group)?.label ?? "Unassigned"), fact("Collection", row.collections.join(", ")), act);
    return { node, box, act };
  }
  columns.append(el("span", "Project"), el("span", "Group"), el("span", "Collection"), el("span"));
  return {
    element,
    update(next) {
      const changed = next.rows !== rows || JSON.stringify(next.namespaces) !== JSON.stringify(namespaces);
      ({ busy, editable } = next);
      // While a move runs its steps change nothing the list should show yet.
      if (changed && !busy) {
        ({ rows, namespaces } = next);
        const known = id => !id || id === UNASSIGNED || namespaces.some(n => n.id === id);
        if (!known(state.group)) state.group = "";
        if (state.target !== NEW_GROUP && !known(state.target)) { state.target = ""; result = { text: GONE, reasons: [] }; }
        const drawn = new Map();
        for (const row of rows) {
          const signature = JSON.stringify([row.name, row.declared, row.paths, row.collections, Boolean(row.main), row.missing, row.group, namespaces.find(n => n.id === row.group)?.label]);
          const old = nodes.get(row.key), entry = old?.signature === signature ? old : { ...draw(row), signature };
          drawn.set(row.key, entry);
        }
        nodes = drawn;
        if ([...nodes.values()].some(({ node }, i) => list.children[i] !== node) || list.children.length !== nodes.size) list.replaceChildren(...[...nodes.values()].map(({ node }) => node));
      }
      for (const row of rows) if (row.main) nodes.get(row.key).act.disabled = busy || !editable(row);
      filter();
    },
    // One group's projects, without other filters.
    show(id) { Object.assign(state, { query: "", group: id, collection: "", tickedOnly: false }); filter(); heading.scrollIntoView({ block: "start" }); heading.focus({ preventScroll: true }); },
    // The new group exists now, so a second try moves into it.
    created(id) { state.target = id; state.label = ""; },
    reset() { rows = []; namespaces = []; nodes = new Map(); result = null; list.replaceChildren(); Object.assign(state, { query: "", group: "", collection: "", tickedOnly: false, target: "", label: "" }); filter(); }
  };
}
