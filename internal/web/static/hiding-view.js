// Pure wording and control decisions for process hiding. There are two sources
// and no third: this page's session choices, per process, and the saved hidden
// choice of a program, which the dashboard's service keeps with the program's
// name and note. The caller supplies projection results; this module touches no
// document, transport or host.
import { safe } from "./model.js";
import { PROCESS_TARGET_REASONS, editingPause, nameEditing, programName, scopeCountText, scopeLine } from "./names-view.js";

export const showAnnouncement = "Process shown for this session. A saved choice hides it by default. Routes and evidence are unchanged.";
// What a refused Hide says, for the session and for the lasting control alike.
export const HIDING_PAUSED = "Hiding is paused until native observations are fresh and complete.";

// Applies a press of the session control to the page's two session sets: the id
// leaves both and re-enters the one that next names, if any.
export function applyPress(hidden, shown, id, next) {
  hidden.delete(id);
  shown.delete(id);
  if (next === "hidden") hidden.add(id);
  if (next === "shown") shown.add(id);
}

// Modes take precedence in this order, as the hiding strip always did.
export function hidingMode({ suspended, searching, revealed }) {
  return suspended ? "suspended" : searching ? "searching" : revealed ? "revealed" : "hiding";
}

// counts is the projection's { session, saved, total }, and every number counts
// processes, never entries. The session-only wording applies without a process
// hidden by saved choice, the saved-only wording without session choices, and
// the combined wording otherwise. "process" and "choice" are singular at a
// count of one; "by saved choice" is the same at every count.
export function hidingStripText(mode, counts) {
  const { session, saved, total } = counts;
  const processes = count => `${count} ${count === 1 ? "process" : "processes"}`;
  const processWord = total === 1 ? "process" : "processes";
  const split = `${session} for this session, ${saved} by saved choice`;
  const source = saved === 0 ? " for this session" : session === 0 ? " by saved choice" : `: ${split}`;
  if (mode === "suspended") {
    const choices = `${session} session ${session === 1 ? "choice" : "choices"}`;
    const covered = `${saved === 1 ? "choice" : "choices"} for ${processes(saved)}`;
    return `Hiding paused until native observations are fresh and complete. ${saved === 0 ? choices : session === 0 ? `Saved ${covered}` : `${choices} and saved ${covered}`} retained.`;
  }
  if (mode === "searching") return `${processes(total)} marked hidden${source}. Search shows matching hidden processes.`;
  if (mode === "revealed") {
    return saved === 0 ? `${total} session-hidden ${processWord} shown.`
      : session === 0 ? `${total} saved-hidden ${processWord} shown.`
        : `${total} hidden ${processWord} shown: ${split}.`;
  }
  return `${processes(total)} hidden${source}.`;
}

// Both suffixes carry the number of groups actually suppressed, so they exist
// only while hiding is in effect. Each carries its leading separator, so the
// caller appends it unconditionally and the line is unchanged when empty.
export function hiddenCountSuffix(mode, suppressedCount) {
  return mode === "hiding" && suppressedCount > 0 ? ` / ${suppressedCount} hidden` : "";
}
export function hiddenSearchSuffix(mode, suppressedCount) {
  return mode === "hiding" && suppressedCount > 0 ? ` (${suppressedCount} hidden)` : "";
}

// The session button for one entry of the projection's states. namePrefix opens
// the accessible name ("PREFIX NAME, PID n"); next is the session state after a
// press. Restore always ends visible, so it leaves the shown override behind
// when a saved choice would hide the process.
export function rowControl(state) {
  if (state.session === "hidden") {
    return { action: "restore", label: "Restore in process list", namePrefix: "Restore", icon: "i-eye", next: state.savedHidden ? "shown" : "none" };
  }
  if (state.effective === "saved-hidden") {
    return { action: "show", label: "Show for this session", namePrefix: "Show for this session", icon: "i-eye", next: "shown" };
  }
  return { action: "hide", label: "Hide for this session", namePrefix: "Hide for this session", icon: "i-eye-off", next: "hidden" };
}

// The lasting button beside the session button, for one confirmed process:
// "Hide always", or "Show again" when the program's saved choice hides it. names
// is the names projection and id the process's. offered false means the button
// is absent: without usable names no saved choice is known and none can be
// made. enabled false keeps the button in place and pause says why.
//
// Hide always creates or changes the entry through the process's own target,
// so it needs what a save in the drawer needs: a descriptor this page
// confirmed, a readable executable path and directory, names that take edits
// and a fresh observation. It is refused while hiding is paused. Show again
// changes the entry by its ID and needs no fresh target: it works while names
// can be edited. program is the scope the button acts on, for the line under it.
export function lastingControl(state, names, id, { suspended = false, busy = false, uncertain = false } = {}) {
  const program = names.program(id);
  if (state.savedHidden) {
    return {
      action: "show-again", label: "Show again", namePrefix: "Show again", icon: "i-eye", offered: true,
      enabled: names.editable && !busy, pause: names.editable ? "" : editingPause(names, uncertain), program, target: null
    };
  }
  const control = { action: "hide-always", label: "Hide always", namePrefix: "Hide always", icon: "i-eye-off", offered: true, enabled: false, pause: "", program, target: null };
  if (names.status !== "ready" && names.status !== "read-only") return { ...control, offered: false };
  const editing = nameEditing(names, "process", id);
  if (!editing.form) {
    // A process without a readable executable path or directory has no program a choice could cover.
    const unreadable = editing.target !== null && !editing.target.nameable;
    return { ...control, pause: unreadable ? `Hide always is unavailable: ${PROCESS_TARGET_REASONS[editing.target.reason] ?? "this process cannot be identified"}.` : editing.note };
  }
  const pause = suspended ? HIDING_PAUSED
    : !names.editable ? editingPause(names, uncertain)
      : editing.target.current ? "" : "Hide always needs a fresh observation of this process.";
  return { ...control, enabled: pause === "" && !busy, pause, target: editing.target };
}
// The checkbox "Hide by default" is the same choice in a form. While hiding is
// paused a form does not set it either: a save that would turn the choice on
// is not sent, and the form says so. Clearing it, and saving a name or a note
// beside a choice that is already set, are sent as usual. saved is the hidden
// choice the service holds now, and settings what the form would save.
export const HIDING_PAUSED_SAVE = "Not saved: hiding is paused until native observations are fresh and complete, so no hidden choice is taken now. Untick Hide by default to save the name and the note alone.";
export function hiddenSaveRefused(suspended, saved, settings) {
  return suspended === true && settings?.hidden === true && saved !== true;
}
// The line under the lasting button, which is also its description: why it
// rests, when it does, and the scope line with the number of listed processes
// the choice covers now. It stands there before the button is pressed.
export function lastingHint(control, names) {
  const scope = control.program ? scopeLine(control.program, { count: control.program.count }, names.coverage) : "";
  return [control.pause, scope].filter(Boolean).join(" ");
}
// The one request a press of the lasting button sends, as the name of the
// client's method and its argument. entry is the program's saved settings on
// this process, or null. Hide always keeps a saved name and note; Show again
// keeps them too, and removes the entry when it holds nothing else, because a
// save never leaves an entry without any setting.
export function lastingRequest(control, entry, recordId) {
  if (control.action === "hide-always") {
    return { method: "saveProcessSettings", body: { recordId, expectedBinding: control.target.binding, name: entry?.name ?? "", note: entry?.note ?? "", hidden: true, ifRevision: entry?.revision ?? 0 } };
  }
  if (entry.name === "" && entry.note === "") return { method: "removeName", body: { nameId: entry.nameId, ifRevision: entry.revision } };
  return { method: "replaceProcessSettings", body: { nameId: entry.nameId, name: entry.name, note: entry.note, hidden: false, ifRevision: entry.revision } };
}

export function clearSessionChoices(hidden, shown, ids) {
  for (const id of ids) {
    hidden.delete(id);
    shown.delete(id);
  }
}

// The scope of a saved choice in an announcement. program is the pair this
// page confirmed on a process, or null: no path is stored.
const scopeOf = program => program
  ? `every process started from ${programName(program.executablePath)} in ${safe(program.cwd)}`
  : "every process started from the executable and directory these settings were saved for";
// What the page says once the service accepted a hidden choice. countSentence
// is scopeCountText for the program after the edit.
export function hiddenAnnouncement(program, countSentence) {
  return `Hidden by default: ${scopeOf(program)}, now and later, in every browser of this dashboard. ${countSentence} Routes and evidence retain their listeners.`;
}
// What the page says once the service accepted that the choice is gone. It does
// not say "shown": a session choice in another browser may still hide a process there.
export function shownAgainAnnouncement(program) {
  return `The saved hidden choice for ${scopeOf(program)} is removed.`;
}
// The sentence for a change of the saved choice, or "" for none. counted is
// what scopeCountText takes for the program after the edit.
export function savedChoiceText(change, program, counted, coverage) {
  return change === "set" ? hiddenAnnouncement(program, scopeCountText(counted, coverage)) : change === "cleared" ? shownAgainAnnouncement(program) : "";
}

// What a control keeps of the edit it sends, for the one decision below. action
// is "save", "remove" or "reassociate". entry is the entry the edit addresses
// as the control holds it, { nameId, revision }, or null for a creation; the
// revision is the one sent as ifRevision. hidden is the hidden choice the edit
// writes: the one sent with a save, the entry's own for a reassociation, and
// none after a removal. program is the pair the control stood on, for an entry
// the answer confirms on no process.
export function sentEdit(action, entry, hidden, program = null) {
  return { action, nameId: entry?.nameId ?? null, revision: entry?.revision ?? 0, hidden: action !== "remove" && hidden === true, program };
}
const UNSETTLED = Object.freeze({ nameId: null, change: null, cleared: Object.freeze([]), said: "" });
// What this page's own edit did to a saved hidden choice. The row button, the
// settings form and the Saved names panel all decide it here, and from two
// things only:
//
// - the entry the page held before, at the revision it sent. The service
//   takes an edit only at that revision, so at the commit the store held
//   exactly that entry;
// - the entry the answer names as its subject, in the answer's own names. The
//   service builds the answer from the document this edit committed.
//
// No list is compared and nothing is guessed. Another browser's entry in the
// answer is never the subject, and a difference this edit did not write is
// not attributed to it: the choice written is the one sent, and the answer
// must show it on the subject. Where any part is missing or does not agree
// (no accepted answer, no subject, a subject that is not the addressed entry
// or is not listed, a held entry of another revision, a subject whose choice
// is not the one sent) nothing is concluded: no session choice is cleared and
// no sentence about hiding is said.
//
// change is "set", "cleared" or null. cleared lists the processes whose session
// choice goes: the ones the subject entry covers after the edit and, for an
// existing entry, the ones it covered before. said is the sentence for the
// change. It counts by the entry: when no process of the program is listed,
// the choice is saved all the same and the sentence says that none is listed.
export function settleSavedChoice(result, before, after, sent) {
  if (result?.outcome !== "saved" || typeof result.subject !== "string" || !sent) return UNSETTLED;
  const subject = result.subject;
  const creates = sent.nameId === null;
  let was = false;
  if (creates) {
    // Only a save creates, and the entry it made is new to this page.
    if (sent.action !== "save" || before.rows.some(row => row.nameId === subject)) return UNSETTLED;
  } else {
    if (subject !== sent.nameId) return UNSETTLED;
    const held = before.rows.find(row => row.nameId === sent.nameId);
    if (!held || held.kind !== "process" || held.revision !== sent.revision) return UNSETTLED;
    was = held.hidden === true;
  }
  const is = sent.action !== "remove" && sent.hidden === true;
  const row = after.rows.find(candidate => candidate.nameId === subject);
  if (sent.action === "remove" ? row !== undefined : !row || row.kind !== "process" || row.hidden !== is) return UNSETTLED;
  const settled = { ...UNSETTLED, nameId: subject, cleared: [] };
  if (was === is) return settled;
  const change = is ? "set" : "cleared";
  return {
    ...settled, change, cleared: [...new Set([...(creates ? [] : before.covered(sent.nameId)), ...after.covered(subject)])],
    said: savedChoiceText(change, row?.record ?? sent.program ?? null, { resolution: row?.resolution ?? null, count: row?.covered ?? 0 }, after.coverage)
  };
}

// Drawer fields as [label, value] pairs, or null.
export function drawerSavedField(state) {
  return state?.savedHidden === true ? ["Saved choice", "hidden by default, for every process started from this executable in this directory"] : null;
}
export function drawerSessionField(state) {
  return state?.session === "shown" ? ["Session choice", "shown for this session"] : null;
}
