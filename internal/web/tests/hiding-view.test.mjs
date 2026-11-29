import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import {
  HIDING_PAUSED, HIDING_PAUSED_SAVE, applyPress, clearSessionChoices, drawerSavedField, drawerSessionField, hiddenAnnouncement, hiddenCountSuffix,
  hiddenSaveRefused, hiddenSearchSuffix, hidingMode, hidingStripText, lastingControl, lastingHint, lastingRequest, rowControl,
  savedChoiceText, sentEdit, settleSavedChoice, showAnnouncement, shownAgainAnnouncement
} from "../static/hiding-view.js";
import * as hidingView from "../static/hiding-view.js";
import { overview, processVisibility } from "../static/overview-model.js";
import { NO_NAMES, projectNames, validateNames } from "../static/names-model.js";
import {
  HIDDEN_BY_DEFAULT, PROCESS_HELD, PROCESS_UNDESCRIBED, PROCESS_UNVERIFIED, REMOVE_HIDDEN, editingPause, managerRows, nameEditing, namesNotice,
  removeSettingsText, scopeCountText
} from "../static/names-view.js";
import { paletteResults } from "../static/palette-model.js";
import { ID, START, snapshot, unconfirmedSnapshot } from "./fixtures.mjs";
import { heldNames, nameIdOf, namesEnvelope, savedNames } from "./names-helpers.mjs";

const context = (now = START + 2000, uncertain = false) => ({ now, uncertain, receivedAt: new Date(START).toISOString() });
const counts = (session, saved) => ({ session, saved, total: session + saved });
const MODES = ["suspended", "searching", "revealed", "hiding"];
const PAUSED = "Hiding paused until native observations are fresh and complete.";
const SEARCH = "Search shows matching hidden processes.";
// The fixture's one process runs /fixture/tools/server from /fixture/project.
const P = ID("1");
const SCOPE = "Covers every process started from server in /fixture/project, now and later.";
// The client's result for an accepted edit: the answer named this entry as its subject, the entry the edit wrote or
// removed. ACCEPTED is the result for the first entry, which the tests below write unless they say otherwise.
const accepted = subject => ({ outcome: "saved", code: null, subject });
const ACCEPTED = accepted(nameIdOf(1));
const UNSETTLED = { nameId: null, change: null, cleared: [], said: "" };
// Every answer that is not the service's accepted one for an entry: also one that names no subject.
const NOT_ACCEPTED = [
  { outcome: "saved", code: null }, { outcome: "saved", code: null, subject: null }, { outcome: "saved", code: null, subject: 1 },
  { outcome: "refused", code: "settings-empty" }, { outcome: "refused", code: "target-not-fresh" }, { outcome: "conflict", code: "revision-conflict" },
  { outcome: "failed", code: "names-write-failed" }, { outcome: "failed", code: "names-unavailable" }, { outcome: "unknown", code: null },
  { outcome: "busy", code: null }, { outcome: "unavailable", code: null }, { outcome: "cancelled", code: null }
];
const ids = groups => groups.map(group => group.id);
// Adds a confirmed listening process to a fixture snapshot. Without extra it is another process of the fixture's program.
function addProcess(data, character, extra = {}) {
  const process = { ...data.processes[0], id: ID(character), pid: 200 + data.processes.length, ...extra };
  data.processes.push(process);
  data.listeners.push({ ...data.listeners[0], id: ID(character).slice(0, 63) + "f", processId: process.id, port: 5000 + data.processes.length });
  return process;
}
// One render of the process list as the page computes it: the names go into the overview, the visibility reads the
// saved choices from there, and the strip words the counts.
function page(data, names, { hidden = new Set(), shown = new Set(), query = "", ctx = context(), reveal = false } = {}) {
  const model = overview(data, query, ctx, null, null, names.process);
  const view = processVisibility(data, model, query, ctx, hidden, reveal, shown);
  const mode = hidingMode({ suspended: view.suspended, searching: Boolean(query.trim()), revealed: reveal });
  return { model, view, mode, strip: view.counts.total === 0 ? "" : hidingStripText(mode, view.counts) };
}
const lasting = (data, names, id, options = {}, ctx = context()) => {
  const { view } = page(data, names, { ctx, ...options });
  return lastingControl(view.states.get(id), names, id, { suspended: view.suspended, uncertain: ctx.uncertain });
};

test("hiding modes take precedence as suspended, searching, revealed, then hiding", () => {
  for (const suspended of [false, true]) for (const searching of [false, true]) for (const revealed of [false, true]) {
    const expected = suspended ? "suspended" : searching ? "searching" : revealed ? "revealed" : "hiding";
    assert.equal(hidingMode({ suspended, searching, revealed }), expected, JSON.stringify({ suspended, searching, revealed }));
  }
  assert.equal(hidingMode({ suspended: true, searching: true, revealed: true }), "suspended");
  assert.equal(hidingMode({ suspended: false, searching: true, revealed: true }), "searching");
  assert.equal(hidingMode({ suspended: false, searching: false, revealed: true }), "revealed");
  assert.equal(hidingMode({ suspended: false, searching: false, revealed: false }), "hiding");
});

test("the hiding strip renders every cell of the wording table, singular at a count of one", () => {
  for (const [mode, session, saved, expected] of [
    ["suspended", 2, 0, `${PAUSED} 2 session choices retained.`],
    ["suspended", 1, 0, `${PAUSED} 1 session choice retained.`],
    ["suspended", 0, 3, `${PAUSED} Saved choices for 3 processes retained.`],
    ["suspended", 0, 1, `${PAUSED} Saved choice for 1 process retained.`],
    ["suspended", 2, 3, `${PAUSED} 2 session choices and saved choices for 3 processes retained.`],
    ["suspended", 1, 1, `${PAUSED} 1 session choice and saved choice for 1 process retained.`],
    ["suspended", 1, 2, `${PAUSED} 1 session choice and saved choices for 2 processes retained.`],
    ["suspended", 2, 1, `${PAUSED} 2 session choices and saved choice for 1 process retained.`],
    ["hiding", 2, 0, "2 processes hidden for this session."],
    ["hiding", 1, 0, "1 process hidden for this session."],
    ["hiding", 0, 3, "3 processes hidden by saved choice."],
    ["hiding", 0, 1, "1 process hidden by saved choice."],
    ["hiding", 2, 3, "5 processes hidden: 2 for this session, 3 by saved choice."],
    ["hiding", 1, 1, "2 processes hidden: 1 for this session, 1 by saved choice."],
    ["searching", 2, 0, `2 processes marked hidden for this session. ${SEARCH}`],
    ["searching", 1, 0, `1 process marked hidden for this session. ${SEARCH}`],
    ["searching", 0, 3, `3 processes marked hidden by saved choice. ${SEARCH}`],
    ["searching", 0, 1, `1 process marked hidden by saved choice. ${SEARCH}`],
    ["searching", 2, 3, `5 processes marked hidden: 2 for this session, 3 by saved choice. ${SEARCH}`],
    ["searching", 1, 1, `2 processes marked hidden: 1 for this session, 1 by saved choice. ${SEARCH}`],
    ["revealed", 2, 0, "2 session-hidden processes shown."],
    ["revealed", 1, 0, "1 session-hidden process shown."],
    ["revealed", 0, 3, "3 saved-hidden processes shown."],
    ["revealed", 0, 1, "1 saved-hidden process shown."],
    ["revealed", 2, 3, "5 hidden processes shown: 2 for this session, 3 by saved choice."],
    ["revealed", 1, 1, "2 hidden processes shown: 1 for this session, 1 by saved choice."]
  ]) {
    assert.equal(hidingStripText(mode, counts(session, saved)), expected, `${mode} ${session} ${saved}`);
  }
  // "by saved choice" is the same at every count, and no cell names a catalogue.
  for (const mode of MODES) for (const [session, saved] of [[0, 1], [0, 2], [1, 1], [3, 7]]) {
    assert.doesNotMatch(hidingStripText(mode, counts(session, saved)), /catalogue|by saved choices|default/i, `${mode} ${session} ${saved}`);
  }
});

test("the session-only column keeps the text the page rendered before a saved choice existed", () => {
  // The expression dashboard.js used for the strip, with its own inputs.
  const before = (mode, retained, marked, suppressed) => {
    const processWord = marked === 1 ? "process" : "processes";
    return mode === "suspended"
      ? `Hiding paused until native observations are fresh and complete. ${retained} session ${retained === 1 ? "choice" : "choices"} retained.`
      : mode === "searching" ? `${marked} ${processWord} marked hidden for this session. Search shows matching hidden processes.`
        : mode === "revealed" ? `${marked} session-hidden ${processWord} shown.`
          : `${suppressed} ${processWord} hidden for this session.`;
  };
  for (const mode of MODES) for (const count of [0, 1, 2, 3, 11]) {
    assert.equal(hidingStripText(mode, counts(count, 0)), before(mode, count, count, count), `${mode} ${count}`);
  }
});

test("the strip counts processes, never entries: one saved choice that covers three listed processes counts three", () => {
  const data = snapshot();
  const second = addProcess(data, "6"), third = addProcess(data, "7");
  const other = addProcess(data, "8", { executablePath: "/fixture/tools/other" });
  // One entry for the program of three workers.
  const names = savedNames(data, [{ of: P, hidden: true }], context());
  assert.deepEqual([names.rows.length, names.covered(nameIdOf(1)), names.program(P).count], [1, [P, second.id, third.id], 3]);
  let shown = page(data, names);
  assert.deepEqual(shown.view.counts, counts(0, 3), "M is 3");
  assert.deepEqual([ids(shown.view.visibleGroups), shown.strip], [[other.id], "3 processes hidden by saved choice."]);
  // A session choice on one of them moves it under the session; a session-shown one counts under neither.
  shown = page(data, names, { hidden: new Set([second.id]), shown: new Set([third.id]) });
  assert.deepEqual([shown.view.counts, shown.strip], [counts(1, 1), "2 processes hidden: 1 for this session, 1 by saved choice."]);
  assert.deepEqual(ids(shown.view.visibleGroups).sort(), [third.id, other.id].sort());
  // Under suspension the session count is the retained set, which may name identities no longer observed.
  const vanished = new Set([other.id, ID("e"), ID("f")]);
  assert.equal(page(data, names, { hidden: vanished, ctx: context(START + 2000, true) }).strip, `${PAUSED} 3 session choices and saved choices for 3 processes retained.`);
  assert.equal(page(data, names, { hidden: vanished, shown: new Set([P]), ctx: context(START + 2000, true) }).strip, `${PAUSED} 3 session choices and saved choices for 2 processes retained.`, "a session-shown process is not a retained saved choice");
  assert.equal(page(data, names, { ctx: context(START + 2000, true) }).strip, `${PAUSED} Saved choices for 3 processes retained.`);
  assert.equal(page(data, names, { hidden: vanished }).strip, "4 processes hidden: 1 for this session, 3 by saved choice.");
  assert.equal(page(data, names, { query: "worker" }).strip, `3 processes marked hidden by saved choice. ${SEARCH}`);
  assert.equal(page(data, names, { reveal: true }).strip, "3 saved-hidden processes shown.");
  // Without the entry only the session choices count.
  const none = savedNames(data, [], context());
  assert.equal(page(data, none, { hidden: vanished, ctx: context(START + 2000, true) }).strip, `${PAUSED} 3 session choices retained.`);
  assert.equal(page(data, none, { hidden: vanished, reveal: true }).strip, "1 session-hidden process shown.");
});

test("hidden suffixes appear only while hiding suppresses at least one group", () => {
  for (const mode of MODES) for (const count of [0, 1, 2, 12]) {
    const shown = mode === "hiding" && count > 0;
    assert.equal(hiddenCountSuffix(mode, count), shown ? ` / ${count} hidden` : "", `${mode} ${count}`);
    assert.equal(hiddenSearchSuffix(mode, count), shown ? ` (${count} hidden)` : "", `${mode} ${count}`);
  }
  assert.equal(hiddenCountSuffix("hiding", 1), " / 1 hidden");
  assert.equal(hiddenSearchSuffix("hiding", 3), " (3 hidden)");
});

test("the page words no catalogue: its note, its drawer section and its status line are gone", () => {
  for (const gone of ["CATALOGUE_NOTE_PREFIX", "noteTitle", "catalogueStatusText", "catalogueStatusTone", "drawerCatalogueFields"]) {
    assert.equal(Object.hasOwn(hidingView, gone), false, gone);
  }
  // Without a session choice and a saved choice nothing is hidden, and the row carries no note.
  const data = snapshot();
  const shown = page(data, savedNames(data, [], context()));
  assert.deepEqual([ids(shown.view.visibleGroups), shown.view.counts, shown.strip, shown.model.allGroups[0].note], [[P], counts(0, 0), "", ""]);
  assert.equal(drawerSavedField(shown.view.states.get(P)), null);
  assert.doesNotMatch(showAnnouncement, /catalogue/i);
});

// The contract's effective column as literals; the projection's own formula is pinned against these below.
const EFFECTIVE = {
  "none,false": "visible", "none,true": "saved-hidden", "hidden,false": "session-hidden",
  "hidden,true": "session-hidden", "shown,false": "visible", "shown,true": "visible"
};
const hidingState = (session, savedHidden) => ({ session, savedHidden, effective: EFFECTIVE[`${session},${savedHidden}`] });
const HIDE = { action: "hide", label: "Hide for this session", namePrefix: "Hide for this session", icon: "i-eye-off", next: "hidden" };
const SHOW = { action: "show", label: "Show for this session", namePrefix: "Show for this session", icon: "i-eye", next: "shown" };
const restore = next => ({ action: "restore", label: "Restore in process list", namePrefix: "Restore", icon: "i-eye", next });

// The process of a snapshot that stands for the program of process id in data: the first one that runs the same
// executable from the same directory. When none is left the ID itself is returned, which names no process there.
function programIn(later, data, id) {
  const owner = data.processes.find(process => process.id === id);
  return later.processes.find(process => process.executablePath === owner.executablePath && process.cwd === owner.cwd)?.id ?? id;
}
// One press of the lasting button as the page handles it: what it keeps of the edit, the request it builds, the
// service's answer, and the session choices the answer clears. saved is the program's stored settings before the press,
// as a list of none or one entry, which is entry 1 at revision 1. An accepted edit leaves entry 1 at revision 2, or as a
// new entry at revision 1, and the answer names it as its subject. later is the snapshot the service and the page hold
// when the answer arrives, which is the one of the press unless the observation advanced during the write. others are
// entries the same answer lists beside the subject.
function pressLasting(data, saved, session, result = ACCEPTED, later = data, others = []) {
  const before = savedNames(data, saved, context());
  const { view } = page(data, before, session);
  const control = lastingControl(view.states.get(P), before, P, { suspended: view.suspended });
  const entry = before.process.entry(P);
  const request = lastingRequest(control, entry, P);
  // What dashboard.js keeps from the press.
  const sent = sentEdit(request.method === "removeName" ? "remove" : "save", entry, request.body.hidden === true, control.program);
  const taken = result?.outcome === "saved" && typeof result.subject === "string";
  // What the service holds after an accepted answer: the settings of the request, or no entry after a removal.
  const stored = !taken ? saved
    : request.method === "removeName" ? [] : [{ of: programIn(later, data, P), name: request.body.name, note: request.body.note, hidden: request.body.hidden }];
  const listed = taken ? [...stored.map(row => ({ ...row, id: 1, revision: entry ? 2 : 1 })), ...others] : saved;
  const after = savedNames(later, listed, context());
  const settled = settleSavedChoice(result, before, after, sent);
  clearSessionChoices(session.hidden, session.shown, settled.cleared);
  return { control, request, sent, stored, before, after, settled, change: settled.change };
}

test("every row of the precedence table: the effective state, the count and both buttons with their results", () => {
  const sets = session => ({ hidden: new Set(session === "hidden" ? [P] : []), shown: new Set(session === "shown" ? [P] : []) });
  const sessionOf = choice => choice.hidden.has(P) ? "hidden" : choice.shown.has(P) ? "shown" : "none";
  for (const [session, savedHidden, effective, counted, sessionLabel, sessionAfter, lastingLabel, afterLasting] of [
    // Session, saved hidden, effective, counted under, session button and its result, lasting button and its result [saved hidden, session, effective].
    ["none", false, "visible", counts(0, 0), "Hide for this session", "hidden", "Hide always", [true, "none", "saved-hidden"]],
    ["none", true, "saved-hidden", counts(0, 1), "Show for this session", "shown", "Show again", [false, "none", "visible"]],
    ["hidden", false, "session-hidden", counts(1, 0), "Restore in process list", "none", "Hide always", [true, "none", "saved-hidden"]],
    ["hidden", true, "session-hidden", counts(1, 0), "Restore in process list", "shown", "Show again", [false, "none", "visible"]],
    ["shown", true, "visible", counts(0, 0), "Hide for this session", "hidden", "Show again", [false, "none", "visible"]],
    ["shown", false, "visible", counts(0, 0), "Hide for this session", "hidden", "Hide always", [true, "none", "saved-hidden"]]
  ]) {
    const row = `${session}, saved hidden ${savedHidden}`;
    const data = snapshot();
    const saved = savedHidden ? [{ of: P, hidden: true }] : [];
    const names = savedNames(data, saved, context());
    // The effective state and the count.
    let choice = sets(session);
    let { view } = page(data, names, choice);
    assert.deepEqual(view.states.get(P), { session, savedHidden, effective }, row);
    assert.equal(effective, EFFECTIVE[`${session},${savedHidden}`], row);
    assert.deepEqual(view.counts, counted, row);
    assert.deepEqual(ids(view.visibleGroups), effective === "visible" ? [P] : [], row);
    // The drawer states a saved choice, and a session choice that shows the process.
    assert.deepEqual(drawerSavedField(view.states.get(P)), savedHidden ? ["Saved choice", "hidden by default, for every process started from this executable in this directory"] : null, row);
    assert.deepEqual(drawerSessionField(view.states.get(P)), session === "shown" ? ["Session choice", "shown for this session"] : null, row);
    // The session button and where its press ends. It never changes the saved choice.
    const sessionControl = rowControl(view.states.get(P));
    assert.deepEqual([sessionControl.label, sessionControl.next], [sessionLabel, sessionAfter], row);
    applyPress(choice.hidden, choice.shown, P, sessionControl.next);
    assert.deepEqual(page(data, names, choice).view.states.get(P), hidingState(sessionAfter, savedHidden), row);
    // The lasting button and where an accepted press ends: the saved choice flips and this page's session choice is cleared.
    choice = sets(session);
    const pressed = pressLasting(data, saved, choice);
    assert.deepEqual([pressed.control.label, pressed.control.offered, pressed.control.enabled], [lastingLabel, true, true], row);
    assert.equal(pressed.change, savedHidden ? "cleared" : "set", row);
    ({ view } = page(data, pressed.after, choice));
    assert.deepEqual([view.states.get(P).savedHidden, view.states.get(P).session, view.states.get(P).effective], afterLasting, row);
    assert.deepEqual([sessionOf(choice), view.states.get(P).session], ["none", "none"], row);
    assert.deepEqual(ids(view.visibleGroups), afterLasting[2] === "visible" ? [P] : [], row);
    // A press the service did not accept changes neither kind of choice.
    for (const result of NOT_ACCEPTED) {
      choice = sets(session);
      const refused = pressLasting(data, saved, choice, result);
      assert.deepEqual([refused.change, sessionOf(choice), page(data, refused.after, choice).view.states.get(P)], [null, session, { session, savedHidden, effective }], `${row} ${result.outcome}`);
    }
  }
  // There is no lasting "shown" state of its own: it is the absence of a hidden choice.
  assert.deepEqual(Object.keys(EFFECTIVE).length, 6);
});

test("the session button follows every row of the state table, and a press ends where the table says", () => {
  for (const [session, savedHidden, expected] of [
    ["none", false, HIDE], ["none", true, SHOW], ["hidden", false, restore("none")], ["hidden", true, restore("shown")], ["shown", true, HIDE], ["shown", false, HIDE]
  ]) {
    assert.deepEqual(rowControl(hidingState(session, savedHidden)), expected, `${session} ${savedHidden}`);
  }
  const data = snapshot();
  const hiddenNames = savedNames(data, [{ of: P, hidden: true }], context()), none = savedNames(data, [], context());
  const project = (names, hidden, shown) => page(data, names, { hidden, shown }).view.states.get(P);
  const press = (names, hidden, shown) => {
    applyPress(hidden, shown, P, rowControl(project(names, hidden, shown)).next);
    return project(names, hidden, shown);
  };
  const hidden = new Set(), shown = new Set();
  assert.deepEqual(rowControl(project(hiddenNames, hidden, shown)), SHOW);
  assert.deepEqual(press(hiddenNames, hidden, shown), hidingState("shown", true), "Show lifts the saved choice for this session");
  assert.deepEqual(press(hiddenNames, hidden, shown), hidingState("hidden", true), "Hide replaces the shown override");
  assert.deepEqual(rowControl(project(hiddenNames, hidden, shown)), restore("shown"));
  assert.deepEqual(press(hiddenNames, hidden, shown), hidingState("shown", true), "Restore ends visible although a saved choice hides the program");
  assert.deepEqual([[...hidden], [...shown]], [[], [P]]);
  assert.deepEqual(press(none, hidden, shown), hidingState("hidden", false));
  assert.deepEqual(press(none, hidden, shown), hidingState("none", false), "Restore leaves no override without a saved choice");
  assert.deepEqual([[...hidden], [...shown]], [[], []]);
  assert.equal(showAnnouncement, "Process shown for this session. A saved choice hides it by default. Routes and evidence are unchanged.");
});

test("a press leaves the id in at most one session set", () => {
  const hidden = new Set(["a", "x"]), shown = new Set(["x", "b"]);
  applyPress(hidden, shown, "x", "none");
  assert.deepEqual([[...hidden], [...shown]], [["a"], ["b"]]);
  applyPress(hidden, shown, "a", "shown");
  assert.deepEqual([[...hidden], [...shown]], [[], ["b", "a"]]);
  applyPress(hidden, shown, "b", "hidden");
  assert.deepEqual([[...hidden], [...shown]], [["b"], ["a"]]);
});

test("the lasting button sends one request: Hide always keeps a saved name and note, Show again keeps them or removes an entry that holds nothing else", () => {
  const data = snapshot();
  const request = (saved, session = {}) => pressLasting(data, saved, { hidden: new Set(), shown: new Set(), ...session });
  const binding = savedNames(data, [], context()).target("process", P).binding;
  // Hide always for a program without an entry creates one that holds the choice alone.
  let pressed = request([]);
  assert.deepEqual(pressed.request, { method: "saveProcessSettings", body: { recordId: P, expectedBinding: binding, name: "", note: "", hidden: true, ifRevision: 0 } });
  assert.deepEqual([pressed.after.process.entry(P).hidden, pressed.after.rows[0].name, pressed.after.rows[0].note], [true, "", ""]);
  // Hide always for a named program keeps the name and the note, through the process's own target and the entry's revision.
  pressed = request([{ of: P, name: "VPN client", note: "Carries the old product name" }]);
  assert.deepEqual(pressed.request, { method: "saveProcessSettings", body: { recordId: P, expectedBinding: binding, name: "VPN client", note: "Carries the old product name", hidden: true, ifRevision: 1 } });
  assert.deepEqual(pressed.stored, [{ of: P, name: "VPN client", note: "Carries the old product name", hidden: true }]);
  // Show again for an entry with a name or a note saves it with hidden false, by the entry's ID: it needs no fresh target.
  for (const [name, note] of [["VPN client", "A note"], ["VPN client", ""], ["", "A note"]]) {
    pressed = request([{ of: P, name, note, hidden: true }]);
    assert.deepEqual(pressed.request, { method: "replaceProcessSettings", body: { nameId: nameIdOf(1), name, note, hidden: false, ifRevision: 1 } });
    assert.deepEqual(pressed.stored, [{ of: P, name, note, hidden: false }], "the name and the note are kept");
  }
  // Show again for an entry that holds the choice alone removes it: a save never leaves an entry without a setting.
  pressed = request([{ of: P, hidden: true }]);
  assert.deepEqual(pressed.request, { method: "removeName", body: { nameId: nameIdOf(1), ifRevision: 1 } });
  assert.deepEqual([pressed.stored, pressed.after.rows.length, pressed.change], [[], 0, "cleared"]);
  // No request carries a path, a label or a PID: the service takes the record ID and the binding it gave.
  for (const saved of [[], [{ of: P, name: "VPN client" }], [{ of: P, hidden: true }], [{ of: P, name: "VPN client", hidden: true }]]) {
    assert.doesNotMatch(JSON.stringify(request(saved).request), /fixture|worker-preview|"pid"/);
  }
});

// The decision about what this page's own edit did to a saved hidden choice. It reads the entry the page held before
// at the revision it sent, and the entry the answer names as its subject. The program of the fixture has two processes
// here and another program has one; each has a session choice of its own.
const N1 = nameIdOf(1), N2 = nameIdOf(2);
const HIDDEN_ONE = "Hidden by default: every process started from server in /fixture/project, now and later, in every browser of this dashboard. 1 listed now. Routes and evidence retain their listeners.";
const HIDDEN_TWO = HIDDEN_ONE.replace("1 listed now.", "2 listed now.");
const HIDDEN_NONE = HIDDEN_ONE.replace("1 listed now.", "None is listed now.");
const SHOWN_AGAIN = "The saved hidden choice for every process started from server in /fixture/project is removed.";
function workers() {
  const data = snapshot();
  const sibling = addProcess(data, "6");
  const other = addProcess(data, "8", { executablePath: "/fixture/tools/other" });
  // The same observation one generation on, without some of its processes.
  const without = (...gone) => {
    const later = structuredClone(data);
    later.generation = data.generation + 1;
    later.processes = later.processes.filter(process => !gone.includes(process.id));
    later.listeners = later.listeners.filter(listener => !gone.includes(listener.processId));
    return later;
  };
  return { data, sibling, other, without };
}
const sets = choice => [[...choice.hidden], [...choice.shown]];

test("an accepted change of the hidden choice clears the session choice of every process the subject entry covered before or covers after, and nothing else does", () => {
  const { data, sibling, other } = workers();
  const session = () => ({ hidden: new Set([P, other.id]), shown: new Set([sibling.id]) });
  const hiddenEntry = { of: P, name: "VPN client", note: "A note", hidden: true };
  const before = savedNames(data, [hiddenEntry], context());
  const held = { nameId: N1, revision: 1 }, program = before.program(P);
  assert.deepEqual([before.covered(N1), before.rows[0].revision], [[P, sibling.id], 1]);
  // Cleared by the row button, the drawer's checkbox or Edit in Saved names: the entry is saved with hidden false.
  const shownAgain = savedNames(data, [{ ...hiddenEntry, hidden: false, revision: 2 }], context());
  let settled = settleSavedChoice(ACCEPTED, before, shownAgain, sentEdit("save", held, false, program));
  assert.deepEqual(settled, { nameId: N1, change: "cleared", cleared: [P, sibling.id], said: SHOWN_AGAIN });
  let choice = session();
  clearSessionChoices(choice.hidden, choice.shown, settled.cleared);
  assert.deepEqual(sets(choice), [[other.id], []], "the other program keeps its session choice");
  assert.deepEqual(ids(page(data, shownAgain, choice).view.visibleGroups).sort(), [P, sibling.id].sort(), "the page then shows exactly the saved choice");
  // Remove of a hidden entry: the subject is the removed entry, which the answer no longer lists.
  const removed = savedNames(data, [], context());
  settled = settleSavedChoice(ACCEPTED, before, removed, sentEdit("remove", held, false, program));
  assert.deepEqual(settled, { nameId: N1, change: "cleared", cleared: [P, sibling.id], said: SHOWN_AGAIN });
  // Set: a process that joined the program while the edit was under way is covered after it and cleared too.
  const plain = savedNames(data, [{ ...hiddenEntry, hidden: false }], context());
  const grown = structuredClone(data);
  const late = addProcess(grown, "9");
  const hiddenAfter = savedNames(grown, [{ ...hiddenEntry, revision: 2 }], context());
  settled = settleSavedChoice(ACCEPTED, plain, hiddenAfter, sentEdit("save", held, true, program));
  assert.deepEqual([settled.change, settled.cleared, settled.said], ["set", [P, sibling.id, late.id], HIDDEN_ONE.replace("1 listed now.", "3 listed now.")], "covered before or after");
  choice = { hidden: new Set([other.id]), shown: new Set([P, sibling.id, late.id]) };
  clearSessionChoices(choice.hidden, choice.shown, settled.cleared);
  assert.deepEqual([sets(choice), ids(page(grown, hiddenAfter, choice).view.visibleGroups)], [[[other.id], []], []], "a shown override does not survive the new saved choice");
  // A creation: the page held no entry, and the entry is the one the answer names.
  const none = savedNames(data, [], context()), created = savedNames(data, [{ of: P, hidden: true }], context());
  assert.deepEqual(settleSavedChoice(ACCEPTED, none, created, sentEdit("save", null, true, none.program(P))), { nameId: N1, change: "set", cleared: [P, sibling.id], said: HIDDEN_TWO });
  // Only the accepted answer for this entry: every other answer clears nothing, whatever the names then show.
  for (const result of [...NOT_ACCEPTED, null, undefined, {}]) {
    for (const [after, sent] of [[shownAgain, sentEdit("save", held, false, program)], [removed, sentEdit("remove", held, false, program)], [created, sentEdit("save", null, true, program)]]) {
      assert.deepEqual(settleSavedChoice(result, before, after, sent), UNSETTLED, JSON.stringify(result));
    }
  }
  // An accepted edit of the name or the note alone clears nothing, and a session-hidden process stays hidden.
  for (const edited of [{ ...hiddenEntry, name: "Tunnel" }, { ...hiddenEntry, note: "Another note" }, { ...hiddenEntry, name: "", note: "Only a note" }]) {
    const after = savedNames(data, [{ ...edited, revision: 2 }], context());
    assert.deepEqual(settleSavedChoice(ACCEPTED, before, after, sentEdit("save", held, true, program)), { ...UNSETTLED, nameId: N1 });
  }
  const renamed = savedNames(data, [{ of: P, name: "Tunnel", note: "A note", revision: 2 }], context());
  choice = session();
  clearSessionChoices(choice.hidden, choice.shown, settleSavedChoice(ACCEPTED, plain, renamed, sentEdit("save", held, false, program)).cleared);
  assert.deepEqual(sets(choice), [[P, other.id], [sibling.id]]);
  assert.equal(page(data, renamed, choice).view.states.get(P).effective, "session-hidden", "a session-hidden process stays hidden under a new name");
  // Choose record: the settings move to another program with their hidden choice, which did not change. Nothing is cleared.
  const moved = savedNames(data, [{ ...hiddenEntry, of: other.id, revision: 2 }], context());
  assert.deepEqual([before.rows[0].hidden, moved.rows[0].hidden, moved.covered(N1)], [true, true, [other.id]]);
  assert.deepEqual(settleSavedChoice(ACCEPTED, before, moved, sentEdit("reassociate", held, before.rows[0].hidden, program)), { ...UNSETTLED, nameId: N1 });
  // Remove of an entry that is not hidden clears nothing.
  assert.deepEqual(settleSavedChoice(ACCEPTED, plain, removed, sentEdit("remove", held, false, program)), { ...UNSETTLED, nameId: N1 });
  // A removal never sets a choice, whatever the control passes.
  assert.equal(sentEdit("remove", held, true, program).hidden, false);
});

test("an answer without a subject, or with a subject that is not the entry this page addressed or is not in the answer's names, concludes nothing", () => {
  const { data, sibling, other } = workers();
  const hiddenEntry = { of: P, name: "VPN client", hidden: true };
  const before = savedNames(data, [hiddenEntry, { of: other.id, name: "Other program" }], context());
  const held = { nameId: N1, revision: 1 }, program = before.program(P);
  const cleared = savedNames(data, [{ ...hiddenEntry, hidden: false, revision: 3 }, { of: other.id, name: "Other program" }], context());
  const removed = savedNames(data, [{ of: other.id, name: "Other program", id: 2, revision: 2 }], context());
  const save = sentEdit("save", held, false, program), remove = sentEdit("remove", held, false, program);
  // The control case: the answer names the entry and lists it as written.
  assert.equal(settleSavedChoice(ACCEPTED, before, cleared, save).change, "cleared");
  assert.equal(settleSavedChoice(ACCEPTED, before, removed, remove).change, "cleared");
  for (const [what, result, after, sent] of [
    ["no subject", { outcome: "saved", code: null }, cleared, save],
    ["subject as null", accepted(null), cleared, save],
    ["a subject that is no text", accepted(1), cleared, save],
    ["the subject of another entry, for a save", accepted(N2), cleared, save],
    ["the subject of another entry, for a removal", accepted(N2), removed, remove],
    ["a subject the answer does not list, for a save", ACCEPTED, removed, save],
    ["a subject the answer still lists, for a removal", ACCEPTED, cleared, remove],
    ["a subject this page never held, for a save of an existing entry", accepted(nameIdOf(9)), cleared, save],
    ["a subject the names before already held, for a creation", ACCEPTED, cleared, sentEdit("save", null, false, program)],
    ["a reassociation without an entry", ACCEPTED, cleared, sentEdit("reassociate", null, true, program)],
    ["a removal without an entry", ACCEPTED, removed, sentEdit("remove", null, false, program)],
    ["an entry held at another revision than the one sent", ACCEPTED, cleared, sentEdit("save", { nameId: N1, revision: 7 }, false, program)],
    ["an entry this page did not hold before", ACCEPTED, cleared, sentEdit("save", { nameId: nameIdOf(9), revision: 1 }, false, program)],
    ["a subject whose choice is not the one sent", ACCEPTED, before, save],
    ["an edit that kept nothing of what it sent", ACCEPTED, cleared, undefined],
    ["an edit that kept nothing of what it sent", ACCEPTED, cleared, null]
  ]) {
    const session = { hidden: new Set([P]), shown: new Set([sibling.id, other.id]) };
    const settled = settleSavedChoice(result, before, after, sent);
    assert.deepEqual(settled, UNSETTLED, what);
    clearSessionChoices(session.hidden, session.shown, settled.cleared);
    assert.deepEqual(sets(session), [[P], [sibling.id, other.id]], what);
  }
});

test("sequence A: another browser's new hidden entry in the answer is never taken for the entry this page created", () => {
  // This page creates hidden settings for the program P; P's processes exit. Another browser saves hidden settings for
  // an unrelated program Q. The answer this test builds by hand lists Q's new entry beside the subject, which the
  // service no longer does: the page must be right even then.
  const { data, sibling, other, without } = workers();
  const later = without(P, sibling.id);
  const before = savedNames(data, [], context());
  const sent = sentEdit("save", null, true, before.program(P));
  const after = savedNames(later, [{ of: P, hidden: true }, { of: other.id, name: "Unrelated program", hidden: true }], context());
  assert.deepEqual(after.rows.map(row => [row.nameId, row.hidden, row.covered]), [[N1, true, 0], [N2, true, 1]]);
  // The unrelated program is shown for this session on this page.
  const session = { hidden: new Set(), shown: new Set([other.id]) };
  const settled = settleSavedChoice(ACCEPTED, before, after, sent);
  // The entry is the subject: no process is left for it, so nothing is cleared, and the sentence names P's program.
  assert.deepEqual(settled, { nameId: N1, change: "set", cleared: [], said: HIDDEN_NONE });
  assert.doesNotMatch(settled.said, /other|Unrelated/);
  clearSessionChoices(session.hidden, session.shown, settled.cleared);
  assert.deepEqual(sets(session), [[], [other.id]], "the unrelated program keeps its session override");
  assert.deepEqual(page(later, after, session).view.states.get(other.id), hidingState("shown", true));
  // The sequence as the reviewer gave it: the other browser also deleted this page's entry before the answer was built.
  // The answer then lists Q's entry alone. It is the sole new process entry, and it is not this page's.
  const stolen = savedNames(later, [{ of: other.id, name: "Unrelated program", hidden: true, id: 2, revision: 3 }], context());
  assert.deepEqual(stolen.rows.map(row => row.nameId), [N2]);
  for (const result of [ACCEPTED, { outcome: "saved", code: null }]) {
    const untouched = { hidden: new Set(), shown: new Set([other.id]) };
    const nothing = settleSavedChoice(result, before, stolen, sent);
    assert.deepEqual(nothing, UNSETTLED, JSON.stringify(result));
    clearSessionChoices(untouched.hidden, untouched.shown, nothing.cleared);
    assert.deepEqual([sets(untouched), page(later, stolen, untouched).view.states.get(other.id)], [[[], [other.id]], hidingState("shown", true)]);
  }
  // Were the answer to name Q's entry as the subject of this page's creation, the choice written would still be the
  // page's own and Q's entry the one listed: the page clears what that entry covers, as the service said it wrote it.
  // That is the service's statement, not a guess of the page, and the service never names another caller's entry.
  assert.deepEqual(settleSavedChoice(accepted(N2), before, stolen, sent).cleared, [other.id]);
});

test("sequence B: a save of a name alone clears nothing, whatever hidden choice the answer shows", () => {
  const { data, sibling, other } = workers();
  const plainEntry = { of: P, name: "VPN client", note: "A note" };
  const before = savedNames(data, [plainEntry], context());
  const held = { nameId: N1, revision: 1 }, program = before.program(P);
  const session = () => ({ hidden: new Set([other.id]), shown: new Set([P, sibling.id]) });
  // The page sends a new name with the unchanged choice, hidden false. Another browser sets hidden true. The answer
  // built by hand shows that choice on the subject, which the service no longer does for an edit it did not make.
  const sent = sentEdit("save", held, false, program);
  for (const [what, after] of [
    ["the other browser's choice on the renamed entry", savedNames(data, [{ ...plainEntry, name: "Tunnel", hidden: true, revision: 3 }], context())],
    ["the other browser's choice and none of this page's edit", savedNames(data, [{ ...plainEntry, hidden: true, revision: 2 }], context())]
  ]) {
    const choice = session();
    const settled = settleSavedChoice(ACCEPTED, before, after, sent);
    assert.deepEqual(settled, UNSETTLED, what);
    clearSessionChoices(choice.hidden, choice.shown, settled.cleared);
    assert.deepEqual(sets(choice), [[other.id], [P, sibling.id]], what);
    // The names show the other browser's choice, and the page applies it as every saved choice: the session override stands.
    assert.deepEqual(page(data, after, choice).view.states.get(P), hidingState("shown", true), what);
  }
  // The answer the service does give for that save: the entry as this edit committed it, with hidden false.
  const committed = savedNames(data, [{ ...plainEntry, name: "Tunnel", revision: 2 }], context());
  assert.deepEqual(settleSavedChoice(ACCEPTED, before, committed, sent), { ...UNSETTLED, nameId: N1 });
  // The same for an entry that is hidden: a new note beside the choice clears nothing, and neither does an answer that shows it gone.
  const hiddenBefore = savedNames(data, [{ ...plainEntry, hidden: true }], context());
  const keeps = sentEdit("save", held, true, program);
  assert.deepEqual(settleSavedChoice(ACCEPTED, hiddenBefore, savedNames(data, [{ ...plainEntry, note: "Another note", hidden: true, revision: 2 }], context()), keeps), { ...UNSETTLED, nameId: N1 });
  assert.deepEqual(settleSavedChoice(ACCEPTED, hiddenBefore, savedNames(data, [{ ...plainEntry, note: "Another note", revision: 3 }], context()), keeps), UNSETTLED);
  // A stale view of this page. The other browser's choice was committed before this page's save: the service refuses
  // the save at the old revision, and a refusal concludes nothing.
  const overtaken = savedNames(data, [{ ...plainEntry, hidden: true, revision: 2 }], context());
  for (const result of [{ outcome: "conflict", code: "revision-conflict" }, { outcome: "unknown", code: null }]) {
    assert.deepEqual(settleSavedChoice(result, before, overtaken, sent), UNSETTLED, result.outcome);
  }
  // The page's own names already show a later revision than the form sent: the entry held is not the one the edit
  // rested on, so nothing is read from it, even for an answer that would look like a cleared choice.
  const stale = sentEdit("save", held, false, program);
  assert.deepEqual(settleSavedChoice(ACCEPTED, overtaken, savedNames(data, [{ ...plainEntry, revision: 3 }], context()), stale), UNSETTLED);
});

test("a creation whose process leaves the snapshot during the write: the entry is the subject, by the row and by the settings form", () => {
  const { data, sibling, other, without } = workers();
  const HIDDEN = { name: "", note: "" }, FORM = { name: "VPN client", note: "A note" };
  // The pressed process is gone and a sibling of its program remains, shown for this session.
  const later = without(P);
  let session = { hidden: new Set([other.id]), shown: new Set([sibling.id]) };
  const pressed = pressLasting(data, [], session, ACCEPTED, later);
  assert.deepEqual(pressed.request.body, { recordId: P, expectedBinding: pressed.before.target("process", P).binding, ...HIDDEN, hidden: true, ifRevision: 0 });
  assert.deepEqual(pressed.sent, { action: "save", nameId: null, revision: 0, hidden: true, program: pressed.before.program(P) });
  // Nothing is found through the pressed process; the entry is the subject, which the sibling carries.
  assert.deepEqual([pressed.after.process.entry(P), pressed.after.program(P), pressed.after.process.entry(sibling.id).nameId], [null, null, N1]);
  assert.deepEqual(pressed.settled, { nameId: N1, change: "set", cleared: [sibling.id], said: HIDDEN_ONE });
  let shown = page(later, pressed.after, session);
  assert.deepEqual([shown.view.states.get(sibling.id), sets(session), ids(shown.view.visibleGroups)], [hidingState("none", true), [[other.id], []], []]);
  // The settings form: the same decision from what the form keeps.
  const before = savedNames(data, [], context());
  const form = sentEdit("save", null, true, before.program(P));
  const after = savedNames(later, [{ of: sibling.id, ...FORM, hidden: true }], context());
  session = { hidden: new Set([sibling.id]), shown: new Set([other.id]) };
  const settled = settleSavedChoice(ACCEPTED, before, after, form);
  assert.deepEqual(settled, { nameId: N1, change: "set", cleared: [sibling.id], said: HIDDEN_ONE });
  clearSessionChoices(session.hidden, session.shown, settled.cleared);
  shown = page(later, after, session);
  assert.deepEqual([shown.view.states.get(sibling.id), sets(session), shown.model.allGroups.find(group => group.id === sibling.id).name], [hidingState("none", true), [[], [other.id]], "VPN client"]);
  // A form that saved a name alone made an entry and no hidden choice: nothing is cleared and nothing is said about hiding.
  assert.deepEqual(settleSavedChoice(ACCEPTED, before, savedNames(later, [{ of: sibling.id, name: "VPN client" }], context()), sentEdit("save", null, false, before.program(P))), { ...UNSETTLED, nameId: N1 });
  // A page whose own snapshot has not advanced yet, while the answer already has: the sibling is settled the same way.
  assert.deepEqual(settleSavedChoice(ACCEPTED, before, savedNames(later, [{ of: sibling.id, hidden: true }], context(), { shown: data }), form).cleared, [sibling.id]);
});

test("a creation with no process of the program left when the answer arrives: the choice is saved, and the page names the right program with none listed", () => {
  const { data, sibling, other, without } = workers();
  const later = without(P, sibling.id);
  for (const [what, stored] of [["the row's Hide always", { hidden: true }], ["the settings form", { name: "VPN client", note: "A note", hidden: true }]]) {
    const before = savedNames(data, [], context());
    const sent = sentEdit("save", null, true, before.program(P));
    // The service stored the entry and lists no process of its program: it is not present on current evidence.
    const after = savedNames(later, [{ of: P, ...stored }], context());
    assert.deepEqual([after.rows[0].resolution, after.rows[0].hidden, after.rows[0].record, after.rows[0].covered, after.covered(N1)], ["not-present", true, null, 0, []], what);
    const settled = settleSavedChoice(ACCEPTED, before, after, sent);
    // The scope is the one the control stood on, since the answer proves no path, and the count is the entry's.
    assert.deepEqual(settled, { nameId: N1, change: "set", cleared: [], said: HIDDEN_NONE }, what);
    // Session choices of the processes that ended go with them, as for every process that leaves a fresh complete observation.
    const session = { hidden: new Set([P]), shown: new Set([sibling.id]) };
    const shown = page(later, after, session);
    assert.deepEqual([[...shown.view.retainedIds], [...shown.view.retainedShownIds], ids(shown.view.visibleGroups), shown.view.counts, shown.strip], [[], [], [other.id], counts(0, 0), ""], what);
    // Saved names lists the entry with its choice, and a process of the program that starts later is hidden by it.
    assert.deepEqual([managerRows(after)[0].hidden, managerRows(after)[0].scope],
      [true, "Covers every process started from the executable and directory it was saved for. Neither is stored; both are shown while such a process is listed. None is listed now."], what);
    assert.deepEqual(ids(page(data, savedNames(data, [{ of: P, ...stored }], context())).view.visibleGroups), [other.id], what);
  }
  // Through the row's press, with another entry in the same answer: the subject decides, not the number of new entries.
  const pressed = pressLasting(data, [], { hidden: new Set(), shown: new Set([other.id]) }, ACCEPTED, later, [{ of: other.id, name: "Other program", hidden: true, id: 2, revision: 2 }]);
  assert.deepEqual(pressed.settled, { nameId: N1, change: "set", cleared: [], said: HIDDEN_NONE });
});

test("the row button, the settings form and Saved names decide through the one function and from what each of them keeps", () => {
  const { data, sibling, other } = workers();
  const hiddenEntry = { of: P, name: "VPN client", note: "A note", hidden: true };
  const before = savedNames(data, [hiddenEntry], context()), plain = savedNames(data, [{ ...hiddenEntry, hidden: false }], context());
  const entry = before.process.entry(P), row = before.rows[0];
  const shownAgain = savedNames(data, [{ ...hiddenEntry, hidden: false, revision: 2 }], context());
  const hiddenAgain = savedNames(data, [{ ...hiddenEntry, revision: 2 }], context());
  // Clearing the choice. Row: lastingRequest and the entry of the pressed process. Form: the revision the form holds and
  // the unticked box. Saved names: Edit with the unticked box, for the row's confirmed record.
  const { view } = page(data, before);
  const request = lastingRequest(lastingControl(view.states.get(P), before, P, { suspended: false }), entry, P);
  const byRow = sentEdit(request.method === "removeName" ? "remove" : "save", entry, request.body.hidden === true, before.program(P));
  const byForm = sentEdit("save", { nameId: entry.nameId, revision: entry.revision }, false, before.program(P));
  const byPanel = sentEdit("save", { nameId: row.nameId, revision: row.revision }, false, row.record);
  for (const [control, sent] of [["row", byRow], ["form", byForm], ["panel", byPanel]]) {
    assert.deepEqual(settleSavedChoice(ACCEPTED, before, shownAgain, sent), { nameId: N1, change: "cleared", cleared: [P, sibling.id], said: SHOWN_AGAIN }, control);
  }
  // Setting it, by each control, and removing a hidden entry by the form and by the panel.
  for (const [control, sent] of [["row", sentEdit("save", plain.process.entry(P), true, plain.program(P))], ["form", sentEdit("save", { nameId: N1, revision: 1 }, true, plain.program(P))], ["panel", sentEdit("save", { nameId: N1, revision: 1 }, true, plain.rows[0].record)]]) {
    assert.deepEqual(settleSavedChoice(ACCEPTED, plain, hiddenAgain, sent), { nameId: N1, change: "set", cleared: [P, sibling.id], said: HIDDEN_TWO }, control);
  }
  const removed = savedNames(data, [], context());
  for (const [control, sent] of [["form", sentEdit("remove", { nameId: N1, revision: 1 }, true, before.program(P))], ["panel", sentEdit("remove", { nameId: N1, revision: 1 }, false, row.record)]]) {
    assert.deepEqual(settleSavedChoice(ACCEPTED, before, removed, sent), { nameId: N1, change: "cleared", cleared: [P, sibling.id], said: SHOWN_AGAIN }, control);
  }
  // Choose record in Saved names keeps the choice the entry has.
  const moved = savedNames(data, [{ ...hiddenEntry, of: other.id, revision: 2 }], context());
  assert.deepEqual(settleSavedChoice(ACCEPTED, before, moved, sentEdit("reassociate", { nameId: N1, revision: 1 }, row.hidden === true, row.record)), { ...UNSETTLED, nameId: N1 });
  // The page has no second way to decide: the module exports the one function, and the dashboard modules call it in one place,
  // which its three controls reach with what sentEdit keeps.
  for (const gone of ["savedChoiceChange", "clearedSessionChoices", "editedEntryId"]) assert.equal(Object.hasOwn(hidingView, gone), false, gone);
  const source = ["dashboard.js", "services-view.js", "evidence-view.js", "names-manager-view.js"]
    .map(file => readFileSync(new URL(`../static/${file}`, import.meta.url), "utf8"))
    .join("\n");
  const count = pattern => source.match(pattern)?.length ?? 0;
  assert.deepEqual([count(/settleSavedChoice\(/g), count(/= (?:services\.)?settleChoice\(result, before, /g), count(/sentEdit\(/g)], [1, 3, 3]);
  assert.doesNotMatch(source, /process\.entry\([^)]*\)\?\.nameId/, "no entry is looked up through a process after an edit");
});

test("a native source that is not ok, complete and fresh pauses both kinds of hiding and refuses Hide always, while Show again still works", () => {
  const data = snapshot();
  const quiet = addProcess(data, "6", { executablePath: "/fixture/tools/quiet" });
  const names = saved => savedNames(data, saved, context());
  const hiddenNames = names([{ of: P, hidden: true }]);
  // Fresh, complete and ok: the saved choice hides the process.
  assert.deepEqual([ids(page(data, hiddenNames).view.visibleGroups), page(data, hiddenNames).strip], [[quiet.id], "1 process hidden by saved choice."]);
  for (const change of [
    { availability: "partial", complete: false }, { availability: "unavailable", complete: false }, { availability: "initializing" },
    { availability: "ok", complete: false }, { freshness: "stale" }, { freshness: "unknown" }, { observationTime: null }
  ]) {
    const state = JSON.stringify(change);
    const paused = structuredClone(data);
    Object.assign(paused.sources[0], change);
    const held = savedNames(paused, [{ of: P, hidden: true }], context());
    const shown = page(paused, held, { hidden: new Set([quiet.id]) });
    // Nothing is hidden, by either kind, and the strip says what is retained.
    assert.deepEqual([shown.view.suspended, ids(shown.view.visibleGroups).sort(), ids(shown.view.suppressedGroups)], [true, [P, quiet.id].sort(), []], state);
    assert.equal(shown.strip, `${PAUSED} 1 session choice and saved choice for 1 process retained.`, state);
    assert.equal(shown.view.states.get(P).effective, "saved-hidden", "the choice stays known while it is paused");
    // Hide always is refused with the paused hint, for the session control and the lasting control alike.
    const hide = lasting(paused, held, quiet.id);
    assert.deepEqual([hide.action, hide.offered, hide.enabled, hide.pause], ["hide-always", true, false, HIDING_PAUSED], state);
    assert.match(lastingHint(hide, held), /^Hiding is paused until native observations are fresh and complete\. Covers every process started from quiet in \/fixture\/project, now and later\. 1 listed in the last observation, which is not fresh or not complete now\.$/, state);
    // Show again changes the entry by its ID and needs no fresh target: it works while names can be edited.
    const show = lasting(paused, held, P);
    assert.deepEqual([show.action, show.offered, show.enabled, show.pause], ["show-again", true, true, ""], state);
    assert.deepEqual(lastingRequest(show, held.process.entry(P), P), { method: "removeName", body: { nameId: nameIdOf(1), ifRevision: 1 } }, state);
  }
  assert.equal(HIDING_PAUSED, "Hiding is paused until native observations are fresh and complete.");
  // The checkbox of a form is the same choice: while hiding is paused a save that would turn it on is not sent. Clearing
  // it, and saving a name or a note beside a choice that is already set, are sent; outside a pause every save is.
  for (const [suspended, saved, hidden, refused] of [
    [true, false, true, true], [true, true, true, false], [true, true, false, false], [true, false, false, false],
    [false, false, true, false], [false, true, true, false], [false, true, false, false], [false, false, false, false],
    [undefined, false, true, false], [null, false, true, false]
  ]) {
    assert.equal(hiddenSaveRefused(suspended, saved, { name: "VPN client", note: "", hidden }), refused, `${suspended} ${saved} ${hidden}`);
  }
  assert.equal(HIDING_PAUSED_SAVE, "Not saved: hiding is paused until native observations are fresh and complete, so no hidden choice is taken now. Untick Hide by default to save the name and the note alone.");
  // A page that shows a retained snapshot is paused as well, and takes no edit of either button.
  const retained = context(START + 2000, true);
  const stale = savedNames(data, [{ of: P, hidden: true }], retained);
  assert.deepEqual([page(data, stale, { ctx: retained }).strip, ids(page(data, stale, { ctx: retained }).view.visibleGroups).sort()], [`${PAUSED} Saved choice for 1 process retained.`, [P, quiet.id].sort()]);
  const pausedShow = lasting(data, stale, P, {}, retained), pausedHide = lasting(data, stale, quiet.id, {}, retained);
  assert.deepEqual([pausedShow.enabled, pausedShow.pause], [false, "Editing is paused while this page shows a retained snapshot."]);
  assert.deepEqual([pausedHide.enabled, pausedHide.pause], [false, HIDING_PAUSED]);
  // Past the freshness limit of the source the same holds.
  const late = context(START + data.sources[0].ttlMillis + 1);
  assert.equal(page(data, savedNames(data, [{ of: P, hidden: true }], late), { ctx: late }).view.visibleGroups.length, 2);
});

test("without a usable names envelope no saved choice is applied, M is 0, Hide always is not offered and session hiding is unchanged", () => {
  const data = snapshot();
  const quiet = addProcess(data, "6", { executablePath: "/fixture/tools/quiet" });
  const hidden = [{ of: P, hidden: true }];
  const envelope = validateNames(namesEnvelope(data, hidden));
  for (const [state, names, notice] of [
    ["none accepted yet", NO_NAMES, ""],
    ["none accepted yet, with the snapshot", projectNames({ view: null, problem: null }, data, context()), ""],
    ["a failed read without one", projectNames({ view: null, problem: "network" }, data, context()), /^Saved names could not be read from the dashboard\. Friendly names are not shown, saved hidden choices are not applied, and neither can be edited until they are read again\. Observations are unaffected\.$/],
    ["an envelope in another form", projectNames({ view: null, problem: "invalid" }, data, context()), /saved hidden choices are not applied/],
    ["a store that serves none", savedNames(data, [], context(), { envelope: { available: false, reason: "malformed", targets: [] } }), /^Saved names are unavailable: its names file is not in a form this build reads and was left untouched\. Friendly names are not shown, and saved hidden choices are not applied\. Observations are unaffected\.$/],
    ["an envelope of another host", projectNames(heldNames({ ...envelope, hostId: "another-host" }), data, context()), /from another host or mode and are not shown\. Friendly names are not shown, saved hidden choices are not applied/],
    ["an envelope of another mode", projectNames(heldNames({ ...envelope, mode: "live" }), data, context()), /saved hidden choices are not applied/],
    ["an envelope of another collector", projectNames(heldNames({ ...envelope, resolvedAgainst: { collectorInstance: "another-run", generation: 1 } }), data, context()), /from another collector run and are not shown\. Friendly names are not shown, saved hidden choices are not applied/]
  ]) {
    // The choice the service holds hides nothing here: the process is shown.
    const shown = page(data, names);
    assert.deepEqual([ids(shown.view.visibleGroups).sort(), shown.view.counts, shown.strip, shown.view.states.get(P)], [[P, quiet.id].sort(), counts(0, 0), "", hidingState("none", false)], state);
    // Session hiding is unchanged: a session-hidden process stays hidden, and Hide for this session is offered.
    const session = page(data, names, { hidden: new Set([quiet.id]) });
    assert.deepEqual([ids(session.view.visibleGroups), session.view.counts, session.strip], [[P], counts(1, 0), "1 process hidden for this session."], state);
    assert.deepEqual(rowControl(session.view.states.get(P)), HIDE, state);
    // No lasting control is offered, and none is known to undo.
    for (const id of [P, quiet.id]) assert.deepEqual([lasting(data, names, id).offered, lasting(data, names, id).enabled, lasting(data, names, id).action], [false, false, "hide-always"], state);
    assert.deepEqual([names.covered(nameIdOf(1)), names.program(P), names.editable], [[], null, false], state);
    if (notice === "") assert.equal(namesNotice(names), "", state);
    else assert.match(namesNotice(names), notice, state);
  }
  // The same envelope on its own host, mode and collector applies the choice.
  assert.deepEqual(ids(page(data, projectNames(heldNames(envelope), data, context())).view.visibleGroups), [quiet.id]);
});

test("a held envelope after a failed refresh and a store that takes no edit keep the saved choices applied and offer no edit", () => {
  const data = snapshot();
  const quiet = addProcess(data, "6", { executablePath: "/fixture/tools/quiet" });
  const hidden = [{ of: P, name: "VPN client", hidden: true }];
  for (const [state, names, pause, notice] of [
    ["a failed refresh with a held envelope", savedNames(data, hidden, context(), { held: { problem: "network" } }),
      "Editing is paused until saved names are read again.", /The names shown are the last ones read; editing is paused until they are read again\.$/],
    ["a store that takes no edit after an uncertain write", savedNames(data, hidden, context(), { envelope: { reason: "durability-uncertain" } }),
      "Editing is off until the dashboard is restarted: its last name change may not be durable.", /^The dashboard could not confirm that its last name change is durable\. Saved names stay readable; editing is off until the dashboard is restarted\.$/]
  ]) {
    // The held choice is still proven against this page's snapshot and stays applied, so a missed poll shows nothing hidden.
    const shown = page(data, names);
    assert.deepEqual([names.editable, ids(shown.view.visibleGroups), shown.view.counts, shown.strip], [false, [quiet.id], counts(0, 1), "1 process hidden by saved choice."], state);
    assert.deepEqual(shown.view.states.get(P), hidingState("none", true), state);
    assert.match(namesNotice(names), notice, state);
    assert.doesNotMatch(namesNotice(names), /hidden choices are not applied/, state);
    // Hide always and Show again are paused with every other edit; the session buttons work as before.
    const show = lasting(data, names, P), hide = lasting(data, names, quiet.id);
    assert.deepEqual([show.action, show.offered, show.enabled, show.pause], ["show-again", true, false, pause], state);
    assert.deepEqual([hide.action, hide.offered, hide.enabled, hide.pause], ["hide-always", true, false, pause], state);
    assert.equal(pause, editingPause(names), state);
    assert.deepEqual(rowControl(shown.view.states.get(P)), SHOW, state);
    assert.deepEqual(page(data, names, { shown: new Set([P]) }).view.states.get(P), hidingState("shown", true), state);
  }
  // A held choice is applied only where its proof still matches this page's snapshot: after a restart of the process
  // under another record ID the held envelope proves nothing about the new one, and it is shown.
  const restarted = structuredClone(data);
  restarted.processes[0].id = ID("b");
  restarted.listeners[0].processId = ID("b");
  restarted.generation = 2;
  const stale = savedNames(data, hidden, context(), { held: { problem: "network" }, shown: restarted });
  assert.deepEqual([ids(page(restarted, stale).view.visibleGroups).sort(), page(restarted, stale).view.counts], [[ID("b"), quiet.id].sort(), counts(0, 0)]);
  // While another edit is in flight the buttons rest and say nothing further.
  const ready = savedNames(data, hidden, context());
  const { view } = page(data, ready);
  for (const id of [P, quiet.id]) {
    const busy = lastingControl(view.states.get(id), ready, id, { suspended: false, busy: true });
    assert.deepEqual([busy.offered, busy.enabled, busy.pause], [true, false, ""]);
  }
});

test("an entry that is unverified, ambiguous or changed hides and names no process, and session hiding still works", () => {
  const data = snapshot();
  const worker = addProcess(data, "6");
  // The service resolved the hidden entry against a snapshot it could not compare: no target carries its ID.
  const doubt = (resolution, candidateIds) => envelope => {
    Object.assign(envelope.names[0], { resolution, record: null, candidateIds });
    for (const target of envelope.targets) target.nameId = null;
  };
  for (const [resolution, candidateIds, sentence] of [
    ["unverified", [], PROCESS_UNVERIFIED],
    ["ambiguous", [P, worker.id], /^More than one record is reported for a process of this program\. None is chosen, and these settings are applied to no process\./],
    ["changed", [P], /^The binding saved with these settings does not match the program listed at their place/]
  ]) {
    const names = savedNames(data, [{ of: P, name: "VPN client", hidden: true }], context(), { envelope: doubt(resolution, candidateIds) });
    const shown = page(data, names);
    assert.deepEqual([ids(shown.view.visibleGroups).sort(), shown.view.counts, shown.strip], [[P, worker.id].sort(), counts(0, 0), ""], resolution);
    assert.deepEqual([shown.view.states.get(P), shown.model.allGroups.map(group => group.named)], [hidingState("none", false), [false, false]], resolution);
    assert.deepEqual([names.covered(nameIdOf(1)), names.process.entry(P), names.process.entry(worker.id)], [[], null, null], resolution);
    // Each process can still be hidden for the session.
    const session = page(data, names, { hidden: new Set([P]) });
    assert.deepEqual([ids(session.view.visibleGroups), session.strip], [[worker.id], "1 process hidden for this session."], resolution);
    // Saved names states the resolution, the choice the entry holds and that nothing can be counted.
    const [row] = managerRows(names);
    if (typeof sentence === "string") assert.equal(row.resolution, sentence, resolution);
    else assert.match(row.resolution, sentence, resolution);
    assert.equal(row.hidden, true, "the saved choice is stated, though it hides nothing now");
    assert.match(row.scope, /How many are listed now is unknown\.$/, resolution);
  }
  // A process at the place of an entry whose binding does not match gets no second entry: the lasting button rests and points to Saved names.
  const changed = savedNames(data, [{ of: P, name: "VPN client", hidden: true }], context(), { envelope: doubt("changed", [P, worker.id]) });
  const held = lasting(data, changed, P);
  assert.deepEqual([held.action, held.offered, held.enabled, held.pause], ["hide-always", true, false, PROCESS_HELD]);
});

test("a process whose own descriptor this page cannot confirm is shown, while a sibling with a proven descriptor stays hidden", () => {
  const hidden = [{ of: P, hidden: true }];
  const AT_LEAST_ONE = `${SCOPE} At least 1 listed now; the list of saved names is being read again.`;
  // Cut: the service describes fewer processes than it observes.
  {
    const data = snapshot();
    const sibling = addProcess(data, "6");
    const names = savedNames(data, hidden, context(), { envelope: envelope => { envelope.targets = envelope.targets.filter(target => target.recordId !== sibling.id); envelope.targetsTruncated = true; } });
    const shown = page(data, names);
    assert.deepEqual([ids(shown.view.visibleGroups), shown.view.counts, shown.strip], [[sibling.id], counts(0, 1), "1 process hidden by saved choice."]);
    assert.deepEqual([shown.view.states.get(sibling.id), shown.view.states.get(P)], [hidingState("none", false), hidingState("none", true)]);
    // The count says "At least": the page counts only the proven processes.
    assert.equal(managerRows(names)[0].scope, `${SCOPE} At least 1 listed now; the dashboard describes fewer processes than it observes.`);
    assert.equal(lastingHint(lasting(data, names, P), names), `${SCOPE} At least 1 listed now; the dashboard describes fewer processes than it observes.`);
    // The cut process has no lasting control to press and its drawer says why.
    const cut = lasting(data, names, sibling.id);
    assert.deepEqual([cut.offered, cut.enabled, cut.pause, lastingHint(cut, names)], [true, false, PROCESS_UNDESCRIBED, PROCESS_UNDESCRIBED]);
    assert.equal(nameEditing(names, "process", sibling.id).note, "Saved settings are not applied to this process until the dashboard describes it again.");
  }
  // The proof differs: the page's snapshot holds another directory for the process than the envelope proves.
  {
    const earlier = snapshot();
    const sibling = addProcess(earlier, "6");
    const moved = structuredClone(earlier);
    moved.processes[1].cwd = "/fixture/elsewhere";
    const names = savedNames(earlier, hidden, context(), { shown: moved });
    const shown = page(moved, names);
    assert.deepEqual([ids(shown.view.visibleGroups), shown.view.counts, shown.view.states.get(sibling.id)], [[sibling.id], counts(0, 1), hidingState("none", false)]);
    assert.deepEqual([names.target("process", sibling.id).verified, names.process.entry(sibling.id)], [false, null]);
    assert.equal(managerRows(names)[0].scope, AT_LEAST_ONE);
    assert.equal(lasting(moved, names, sibling.id).pause, PROCESS_UNDESCRIBED);
  }
  // The same for an executable path that differs.
  {
    const earlier = snapshot();
    const replaced = structuredClone(earlier);
    replaced.processes[0].executablePath = "/fixture/tools/another";
    const names = savedNames(earlier, hidden, context(), { shown: replaced });
    assert.deepEqual([ids(page(replaced, names).view.visibleGroups), page(replaced, names).view.counts], [[P], counts(0, 0)]);
  }
});

test("the catch-up rule: a process that starts while the names are behind the snapshot is shown until they have caught up", () => {
  const hidden = [{ of: P, name: "VPN client", hidden: true }];
  // The envelope was resolved at generation 7 and describes the one process of the hidden program.
  const earlier = snapshot();
  earlier.generation = 7;
  const behind = savedNames(earlier, hidden, context());
  assert.deepEqual([ids(page(earlier, behind).view.visibleGroups), page(earlier, behind).strip], [[], "1 process hidden by saved choice."]);
  // Generation 8 brings a second process of the same program. The page renders it before it asks for the names again.
  const later = structuredClone(earlier);
  later.generation = 8;
  const started = addProcess(later, "6");
  const lagging = savedNames(earlier, hidden, context(), { shown: later });
  let shown = page(later, lagging);
  assert.equal(lagging.coverage.behind, true);
  assert.deepEqual([ids(shown.view.visibleGroups), shown.view.counts, shown.strip], [[started.id], counts(0, 1), "1 process hidden by saved choice."], "the new process is shown and not counted in M; the first stays hidden");
  assert.deepEqual([shown.view.states.get(started.id), shown.view.states.get(P)], [hidingState("none", false), hidingState("none", true)]);
  assert.deepEqual(shown.model.allGroups.map(group => [group.id, group.name]).sort(), [[P, "VPN client"], [started.id, "worker-preview"]].sort(), "the new process keeps its reported title");
  // The count sentence is the qualified one, on the hidden row's button and in Saved names.
  const QUALIFIED = `${SCOPE} At least 1 listed now; the list of saved names is being read again.`;
  assert.equal(managerRows(lagging)[0].scope, QUALIFIED);
  assert.equal(lastingHint(lasting(later, lagging, P), lagging), QUALIFIED);
  assert.equal(lasting(later, lagging, started.id).pause, PROCESS_UNDESCRIBED);
  // Login is the same case with no envelope at all: everything is shown.
  assert.deepEqual([ids(page(later, NO_NAMES).view.visibleGroups).sort(), page(later, NO_NAMES).view.counts], [[P, started.id].sort(), counts(0, 0)]);
  // Once the envelope is resolved at generation 8 the second process is hidden and the strip count rises by one.
  const caught = savedNames(later, hidden, context());
  shown = page(later, caught);
  assert.equal(caught.coverage.behind, false);
  assert.deepEqual([ids(shown.view.visibleGroups), shown.view.counts, shown.strip], [[], counts(0, 2), "2 processes hidden by saved choice."]);
  assert.equal(managerRows(caught)[0].scope, `${SCOPE} 2 listed now.`);
  // Search and Show hidden reveal it, and the palette marks both.
  const searched = page(later, caught, { query: "vpn" });
  assert.deepEqual([ids(searched.view.visibleGroups).sort(), searched.strip], [[P, started.id].sort(), `2 processes marked hidden by saved choice. ${SEARCH}`]);
  assert.deepEqual(ids(page(later, caught, { query: "/fixture/project" }).view.visibleGroups).sort(), [P, started.id].sort(), "search finds a hidden process by its directory");
  const revealed = page(later, caught, { reveal: true });
  assert.deepEqual([ids(revealed.view.visibleGroups).sort(), revealed.strip], [[P, started.id].sort(), "2 saved-hidden processes shown."]);
  const found = paletteResults({ snapshot: later, model: searched.model, visibility: searched.view, query: "vpn", context: context() });
  assert.deepEqual(found.groups.flatMap(group => group.items).filter(item => item.kind === "process").map(item => [item.label, item.hidden]), [["VPN client", true], ["VPN client", true]]);
  // The routes and the evidence keep every listener, whatever is hidden.
  assert.deepEqual([page(later, caught).model.listenerCount, page(later, caught).model.allGroups.length], [2, 2]);
});

test("a process without a readable executable path or directory has no settings and a lasting button that says why", () => {
  for (const [field, reasonField, code, reason] of [
    ["executablePath", "executablePathReason", "executable-unknown", "its executable path could not be read"],
    ["cwd", "cwdReason", "directory-unknown", "its working directory could not be read"]
  ]) {
    const data = snapshot();
    const unread = addProcess(data, "6", { [field]: null, [reasonField]: "synthetic-denied" });
    // The service lists such a process with its reason and no part of an identity.
    const names = savedNames(data, [{ of: P, hidden: true }], context(), { envelope: envelope => {
      envelope.targets.push({ kind: "process", recordId: unread.id, nameable: false, reason: code, current: true, key: null, binding: null, nameId: null, record: null });
    } });
    const shown = page(data, names);
    assert.deepEqual([ids(shown.view.visibleGroups), shown.view.states.get(unread.id), names.process.entry(unread.id), names.program(unread.id)], [[unread.id], hidingState("none", false), null, null], code);
    const control = lasting(data, names, unread.id);
    assert.deepEqual([control.action, control.offered, control.enabled, control.pause], ["hide-always", true, false, `Hide always is unavailable: ${reason}.`], code);
    assert.equal(lastingHint(control, names), `Hide always is unavailable: ${reason}.`, "no scope line stands where no program is known");
    // It can still be hidden for the session.
    assert.deepEqual(ids(page(data, names, { hidden: new Set([unread.id]) }).view.visibleGroups), []);
  }
  // A path beyond the naming bounds and a repeated record ID read the same way.
  for (const [code, reason] of [["unrepresentable", "its executable path or working directory is outside the naming bounds"], ["ambiguous", "more than one record is reported for this process"]]) {
    const data = snapshot();
    const names = savedNames(data, [], context(), { envelope: envelope => { envelope.targets = [{ kind: "process", recordId: P, nameable: false, reason: code, current: true, key: null, binding: null, nameId: null, record: null }]; } });
    assert.equal(lasting(data, names, P).pause, `Hide always is unavailable: ${reason}.`, code);
  }
  // An unconfirmed listener has no process: its group carries no hiding state, and neither button belongs to it.
  const loose = unconfirmedSnapshot();
  const claims = savedNames(loose, [], context());
  const shown = page(loose, claims, { hidden: new Set([loose.listeners[0].id]) });
  assert.deepEqual([shown.view.states.size, shown.view.visibleGroups.length, shown.view.counts, shown.model.allGroups[0].confirmed], [0, 1, counts(0, 0), false]);
});

test("the scope line stands under the lasting button before it is pressed, with the count the page confirms", () => {
  const data = snapshot();
  const worker = addProcess(data, "6");
  const other = addProcess(data, "8", { executablePath: "/fixture/tools/other", cwd: "/fixture/elsewhere" });
  const none = savedNames(data, [], context());
  // Before any choice: the button reads Hide always and its line says what the choice would cover.
  const hide = lasting(data, none, P);
  assert.deepEqual([hide.label, hide.namePrefix, hide.icon, hide.enabled], ["Hide always", "Hide always", "i-eye-off", true]);
  assert.equal(lastingHint(hide, none), `${SCOPE} 2 listed now.`);
  assert.equal(lastingHint(lasting(data, none, other.id), none), "Covers every process started from other in /fixture/elsewhere, now and later. 1 listed now.");
  // After it: the button reads Show again on every process of the program, with the same scope.
  const hidden = savedNames(data, [{ of: P, hidden: true }], context());
  for (const id of [P, worker.id]) {
    const show = lasting(data, hidden, id);
    assert.deepEqual([show.label, show.namePrefix, show.icon, show.enabled, lastingHint(show, hidden)], ["Show again", "Show again", "i-eye", true, `${SCOPE} 2 listed now.`]);
  }
  assert.equal(lasting(data, hidden, other.id).label, "Hide always");
  // Hostile path characters are escaped in the line and in the announcements; markup stays text.
  const hostile = snapshot();
  Object.assign(hostile.processes[0], { executablePath: "/fixture/tools/ser\u202ever<b>", cwd: "/fixture/pro\u200bject\n<img src=x>" });
  const odd = savedNames(hostile, [], context());
  const line = lastingHint(lasting(hostile, odd, P), odd);
  assert.equal(line, "Covers every process started from ser\\u202Ever<b> in /fixture/pro\\u200Bject\\u000A<img src=x>, now and later. 1 listed now.");
  const said = [hiddenAnnouncement(odd.program(P), "1 listed now."), shownAgainAnnouncement(odd.program(P))].join(" ");
  assert.match(said, /started from ser\\u202Ever<b> in \/fixture\/pro\\u200Bject\\u000A<img src=x>, now and later, in every browser/);
  // No direction, zero-width, separator or control character reaches the page's text.
  assert.doesNotMatch(`${line} ${said}`, /[\p{Cf}\p{Cc}\p{Zl}\p{Zp}]/u);
});

test("the announcements name the scope, say nothing before the accepted answer and never say that a process is shown", () => {
  const program = { executablePath: "/fixture/tools/server", cwd: "/fixture/project" };
  assert.equal(hiddenAnnouncement(program, "2 listed now."),
    "Hidden by default: every process started from server in /fixture/project, now and later, in every browser of this dashboard. 2 listed now. Routes and evidence retain their listeners.");
  assert.equal(shownAgainAnnouncement(program), "The saved hidden choice for every process started from server in /fixture/project is removed.");
  assert.doesNotMatch(shownAgainAnnouncement(program), /shown|visible/, "a session choice in another browser may still hide a process there");
  // An entry this page confirmed on no process has no path to name: none is stored.
  assert.equal(shownAgainAnnouncement(null), "The saved hidden choice for every process started from the executable and directory these settings were saved for is removed.");
  assert.match(hiddenAnnouncement(null, "None is listed now."), /^Hidden by default: every process started from the executable and directory these settings were saved for, now and later, in every browser of this dashboard\. None is listed now\. Routes and evidence retain their listeners\.$/);
  // The sentence for a change, with the count sentence of the count table; no change says nothing.
  const clear = { stale: false, held: false, truncated: false, behind: false };
  assert.equal(savedChoiceText("set", program, { count: 3 }, clear), hiddenAnnouncement(program, "3 listed now."));
  assert.equal(savedChoiceText("set", program, { count: 1 }, { ...clear, behind: true }), hiddenAnnouncement(program, "At least 1 listed now; the list of saved names is being read again."));
  assert.equal(savedChoiceText("set", null, { resolution: "not-present", count: 0 }, clear), hiddenAnnouncement(null, scopeCountText({ resolution: "not-present", count: 0 }, clear)));
  assert.equal(savedChoiceText("cleared", program, { count: 3 }, clear), shownAgainAnnouncement(program));
  for (const none of [null, undefined, "", "saved"]) assert.equal(savedChoiceText(none, program, { count: 3 }, clear), "");
  // Through a press: an answer that is not the accepted one yields no change, so nothing is announced as done.
  const data = snapshot();
  for (const result of NOT_ACCEPTED) {
    const pressed = pressLasting(data, [], { hidden: new Set(), shown: new Set() }, result);
    assert.equal(savedChoiceText(pressed.change, pressed.after.program(P), { count: 1 }, pressed.after.coverage), "", result.outcome);
  }
  const pressed = pressLasting(data, [], { hidden: new Set(), shown: new Set() });
  assert.equal(savedChoiceText(pressed.change, pressed.after.program(P), { count: pressed.after.program(P).count }, pressed.after.coverage), hiddenAnnouncement(program, "1 listed now."));
});

test("Saved names states the hidden choice of an entry, and Remove says what it means for this page and for other browsers", () => {
  const data = snapshot();
  const other = addProcess(data, "8", { executablePath: "/fixture/tools/other" });
  const names = savedNames(data, [{ of: P, hidden: true }, { of: other.id, name: "Queue", note: "A note" }], context());
  const [hiddenRow, plainRow] = managerRows(names);
  assert.equal(HIDDEN_BY_DEFAULT, "Hidden by default");
  assert.deepEqual([hiddenRow.name, hiddenRow.hidden, hiddenRow.note, plainRow.name, plainRow.hidden], ["Unnamed process", true, "", "Queue", false]);
  assert.equal(hiddenRow.scope, `${SCOPE} 1 listed now.`);
  // The filter finds an entry by the line of its choice, and an entry without the choice not.
  assert.deepEqual(managerRows(names, "hidden by default").map(row => row.nameId), [nameIdOf(1)]);
  assert.deepEqual(managerRows(names, "queue").map(row => row.nameId), [nameIdOf(2)]);
  // A scheduled or route entry never states a choice.
  assert.equal(managerRows({ ...names, rows: [{ ...names.rows[1], kind: "route", hidden: true, record: null, covered: null }] })[0].hidden, false);
  // The confirmation of Remove. The settings go together; only for a hidden entry the panel adds the three sentences.
  assert.equal(REMOVE_HIDDEN, "No saved choice hides them any more. This page's session choices for these processes are cleared, so they are shown here. Other browsers keep their own session choices.");
  assert.equal(removeSettingsText(true),
    `Removing deletes the saved name, note and hidden choice of this program together. Every process of that scope then shows its reported title. ${REMOVE_HIDDEN} Nothing about the observed processes changes.`);
  assert.equal(removeSettingsText(false), "Removing deletes the saved name, note and hidden choice of this program together. Every process of that scope then shows its reported title. Nothing about the observed processes changes.");
  assert.doesNotMatch(removeSettingsText(false), /session|browsers/);
  // What the panel promises holds: removing the hidden entry clears this page's session choices for its processes.
  // The answer to the removal names the removed entry as its subject and no longer lists it.
  const removed = savedNames(data, [{ of: other.id, name: "Queue", note: "A note", id: 2, revision: 3 }], context());
  const session = { hidden: new Set([P, other.id]), shown: new Set() };
  const settled = settleSavedChoice(ACCEPTED, names, removed, sentEdit("remove", { nameId: nameIdOf(1), revision: 1 }, false, names.rows[0].record));
  assert.deepEqual([settled.nameId, settled.change, settled.cleared, settled.said], [nameIdOf(1), "cleared", [P], "The saved hidden choice for every process started from server in /fixture/project is removed."]);
  clearSessionChoices(session.hidden, session.shown, settled.cleared);
  assert.deepEqual([[...session.hidden], ids(page(data, removed, session).view.visibleGroups)], [[other.id], [P]], "shown here, and the other program keeps its session choice");
  // Removing the entry that is not hidden clears nothing and says nothing about hiding, as the panel adds nothing for it.
  const plainRemoved = savedNames(data, [{ of: P, hidden: true }], context());
  assert.deepEqual(settleSavedChoice(accepted(nameIdOf(2)), names, plainRemoved, sentEdit("remove", { nameId: nameIdOf(2), revision: 2 }, false, names.rows[1].record)), { ...UNSETTLED, nameId: nameIdOf(2) });
});
