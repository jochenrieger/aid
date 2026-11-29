// Wording and row presentation of saved names: what a form and the Saved
// names list say about where names live, what an edit came to, what a saved
// name resolves to and which record a name may be given to. Pure text over
// names-model.js projections; no DOM, transport or host access.
import { safe } from "./model.js";
import { SCHEDULED_TARGET_REASONS, scheduledIdentity } from "./scheduled-aliases.js";
import { ROUTE_TARGET_REASONS, routeIdentity } from "./route-names.js";
import { reassociationTargets } from "./names-model.js";

export const NAME_KIND_LABELS = Object.freeze({ scheduled: "Scheduled job", route: "Route", process: "Process" });
const NOUNS = { scheduled: "definition file", route: "route", process: "process" };

// The reported identity of a program settings are given to: the full
// executable path with the working directory, both escaped for display. The
// page states it only from a proof it confirmed on its own snapshot.
export function processIdentity(proof) {
  return { title: safe(proof.executablePath), detail: `Directory ${safe(proof.cwd)}` };
}
// Why the service offers no settings for a process, by its reason.
export const PROCESS_TARGET_REASONS = Object.freeze({
  unrepresentable: "its executable path or working directory is outside the naming bounds",
  "executable-unknown": "its executable path could not be read",
  "directory-unknown": "its working directory could not be read",
  ambiguous: "more than one record is reported for this process"
});
const IDENTITIES = { scheduled: scheduledIdentity, route: routeIdentity, process: processIdentity };
const TARGET_REASONS = { scheduled: SCHEDULED_TARGET_REASONS, route: ROUTE_TARGET_REASONS, process: PROCESS_TARGET_REASONS };

// What the title and the lines of a named process say beside the name: the
// saved name is the user's, and the reported short label stays visible.
export const PROCESS_NAMED = "Named by you";
export const PROCESS_REPORTED = "Reported as";
export const UNNAMED_PROCESS = "Unnamed process";
// The spoken prefix of a process's note, and the title that repeats it with
// the full text for pointer users. The caller passes the escaped note.
export const PROCESS_NOTE_PREFIX = "Your note: ";
export function processNoteTitle(note) {
  return `${PROCESS_NOTE_PREFIX}${note}`;
}
// What the drawer of a listed process says when this page cannot confirm the
// process's own descriptor: it is missing, was cut or differs from this
// page's snapshot. Saved settings are then not shown on it.
export const PROCESS_UNDESCRIBED = "Saved settings are not applied to this process until the dashboard describes it again.";

// The last component of an executable path, escaped: the program a scope line names.
export function programName(path) {
  const parts = path.split("/").filter(part => part !== "");
  return safe(parts.length ? parts.at(-1) : path);
}
// The scope of a program's settings in one sentence. program is the pair this
// page confirmed on a process of its own snapshot, or null: no path is
// stored, so an entry confirmed on no process has none to show.
export function scopeText(program) {
  return program
    ? `Covers every process started from ${programName(program.executablePath)} in ${safe(program.cwd)}, now and later.`
    : "Covers every process started from the executable and directory it was saved for. Neither is stored; both are shown while such a process is listed.";
}
// How many listed processes a program's settings cover now, qualified by what
// the page can know. count is the number of listed processes whose own
// descriptor this page confirmed; resolution is the entry's, or null for a
// program without one. The first condition that applies gives the wording, so
// the unqualified sentences are said only for an envelope that was resolved
// against this page's snapshot or a later one and describes every listed
// process with a proof this page confirmed. A process without a listener is
// not observed, so the count says "listed" and never "running". An entry whose
// stored binding does not match is applied to no process, and the page cannot
// say which program it was saved for, so its number is unknown as well.
export function scopeCountText({ resolution = null, count }, coverage) {
  if (resolution === "unverified" || resolution === "ambiguous" || resolution === "changed") return "How many are listed now is unknown.";
  if (coverage.stale) return `${count} listed in the last observation, which is not fresh or not complete now.`;
  if (coverage.held) return `${count} listed, by the names last read.`;
  if (coverage.truncated) return count === 0 ? "None confirmed; the dashboard describes fewer processes than it observes."
    : `At least ${count} listed now; the dashboard describes fewer processes than it observes.`;
  if (coverage.behind) return count === 0 ? "None confirmed yet; the list of saved names is being read again."
    : `At least ${count} listed now; the list of saved names is being read again.`;
  return count === 0 ? "None is listed now." : `${count} listed now.`;
}
// The scope line every place shows that saves, changes or removes settings.
export function scopeLine(program, counted, coverage) {
  return `${scopeText(program)} ${scopeCountText(counted, coverage)}`;
}

// Why a name is not taken as typed, by validateName's problem.
export const NAME_PROBLEMS = Object.freeze({
  empty: "Enter a name first.",
  "too-long": "Use a shorter name (up to 120 UTF-8 bytes).",
  characters: "Use visible text only. Control, formatting and direction characters are not accepted, and neither is the invisible joiner inside some combined emoji."
});

// Why a note is not taken as typed, by validateNote's problem.
export const NOTE_PROBLEMS = Object.freeze({
  "too-long": "Use a shorter note (up to 240 UTF-8 bytes).",
  characters: "Use visible text on one line only in the note. Control, formatting and direction characters are not accepted, and neither is the invisible joiner inside some combined emoji."
});
// The checkbox of a program's settings form, and the line of a Saved names row
// whose entry holds the choice.
export const HIDE_BY_DEFAULT = "Hide by default";
export const HIDDEN_BY_DEFAULT = "Hidden by default";
// What a form of a program's settings says when both fields are empty and the
// checkbox is not ticked. Such a form is not sent: a save never removes an entry.
export const SETTINGS_EMPTY = "Enter a name or a note, or tick Hide by default. Use Remove to delete saved settings.";
// What the removal panel of a process entry says before it is confirmed. The
// settings go together. For an entry that hides its program the panel adds what
// that means for this page and for other browsers; for any other entry nothing
// is added, and no session choice changes.
export const REMOVE_HIDDEN = "No saved choice hides them any more. This page's session choices for these processes are cleared, so they are shown here. Other browsers keep their own session choices.";
export function removeSettingsText(hidden) {
  return ["Removing deletes the saved name, note and hidden choice of this program together. Every process of that scope then shows its reported title.",
    hidden ? REMOVE_HIDDEN : "", "Nothing about the observed processes changes."].filter(Boolean).join(" ");
}
// Why the settings of a program are not taken as typed, by validateSettings's answer, or "" when they are.
export function settingsProblemText(checked) {
  if (checked.problem === null) return "";
  if (checked.field === "name") return NAME_PROBLEMS[checked.problem];
  return checked.field === "note" ? NOTE_PROBLEMS[checked.problem] : SETTINGS_EMPTY;
}

// Where saved names live. Only a persistent store is called saved to disk: a
// fixture and an unsupported platform keep names in the service's memory.
export function nameStorageText(names) {
  return names.persistent
    ? "Saved by this dashboard's service on this Mac and shown in every browser that logs in to it. Nothing is saved in the browser."
    : "Kept in this dashboard's memory only: shared by the browsers logged in to it, not saved to disk, and gone when it stops.";
}

const UNAVAILABLE = {
  disabled: "this dashboard serves no saved names",
  "unsafe-file": "its names file or state directory is not private to this user and was left untouched",
  unreadable: "its names file could not be read",
  oversize: "its names file is over its size limit and was left untouched",
  malformed: "its names file is not in a form this build reads and was left untouched",
  "foreign-host": "its names file belongs to another installation and was left untouched",
  "newer-version": "its names file was written by a newer build and was left untouched"
};
const PROBLEMS = {
  network: "Saved names could not be read from the dashboard.",
  invalid: "The dashboard's saved names were not in the expected form.",
  schema: "The saved names format changed; reload this page.",
  identity: "The saved names received are from another host or mode and are not shown.",
  collector: "The saved names received are from another collector run and are not shown.",
  regression: "The saved names received were older than the ones shown and were not applied."
};
// The standing notice about saved names, or "" when there is nothing to say.
// It never concerns the observations: a names failure leaves the snapshot as
// it is. Without usable names no saved hidden choice is known, so none is
// applied and the notice says so: a process such a choice would hide is shown.
export function namesNotice(names) {
  if (names.status === "loading") return "";
  if (names.status === "failed") return `${PROBLEMS[names.problem] ?? PROBLEMS.network} Friendly names are not shown, saved hidden choices are not applied, and neither can be edited until they are read again. Observations are unaffected.`;
  if (names.status === "unavailable") return `Saved names are unavailable: ${UNAVAILABLE[names.reason] ?? UNAVAILABLE.unreadable}. Friendly names are not shown, and saved hidden choices are not applied. Observations are unaffected.`;
  const notices = [];
  if (names.status === "read-only") notices.push("The dashboard could not confirm that its last name change is durable. Saved names stay readable; editing is off until the dashboard is restarted.");
  if (names.problem !== null) notices.push(`${PROBLEMS[names.problem] ?? PROBLEMS.network} The names shown are the last ones read; editing is paused until they are read again.`);
  if (names.truncated) notices.push("The dashboard describes fewer records for naming than it observes. A record it leaves out cannot be named or selected until the list fits.");
  return notices.join(" ");
}

// Why no edit is offered now, or "" when one is.
export function editingPause(names, uncertain = false) {
  if (names.editable) return "";
  if (names.status === "loading") return "Reading saved names…";
  if (names.status === "failed") return "Saved names could not be read, so editing is paused.";
  if (names.status === "unavailable") return "Saved names are unavailable, so no name can be saved.";
  if (names.status === "read-only") return "Editing is off until the dashboard is restarted: its last name change may not be durable.";
  if (uncertain) return "Editing is paused while this page shows a retained snapshot.";
  return "Editing is paused until saved names are read again.";
}

// What a record's Evidence drawer offers for naming. form says a name form
// belongs there; note is the reason there is none. A record reported at the
// place of a saved name that is not matched gets no form: a new name there
// would be refused for as long as that name is kept, so the note names it and
// points to Saved names, where it is given to this record or removed.
export function nameEditing(names, kind, id) {
  const target = names.target(kind, id);
  if (names.status !== "ready" && names.status !== "read-only") return { form: false, target: null, note: editingPause(names) };
  // A process the page cannot confirm through its own descriptor shows no saved settings and takes none.
  if (kind === "process" && (target === null || (target.nameable && !target.verified))) return { form: false, target, note: PROCESS_UNDESCRIBED };
  if (target === null) {
    return { form: false, target: null, note: names.truncated
      ? `Unavailable: the dashboard describes fewer records for naming than it observes, and this ${NOUNS[kind]} is not among them.`
      : `Unavailable: the dashboard has not described this ${NOUNS[kind]} for naming yet.` };
  }
  if (!target.nameable) return { form: false, target, note: `Unavailable: ${TARGET_REASONS[kind][target.reason] ?? "this record cannot be named"}.` };
  if (!target.verified) return { form: false, target, note: `Unavailable: the dashboard describes this ${NOUNS[kind]} differently from this page's snapshot. They are compared again with the next refresh.` };
  const holder = target.nameId === null && target.heldBy !== null ? names.rows.find(row => row.nameId === target.heldBy) : undefined;
  if (holder) {
    // A process entry at this place whose stored binding does not match: it has a note only when it has no name.
    if (kind === "process") return { form: false, target, note: PROCESS_HELD };
    return { form: false, target, note: `Unavailable: the earlier saved name “${safe(holder.name)}” belongs to this place with another identity, and a place holds one name. In Saved names, use Choose record to give that name to this ${NOUNS[kind]}, or remove it.` };
  }
  return { form: true, target, note: "" };
}

const REFUSALS = {
  "name-invalid": NAME_PROBLEMS.characters,
  "note-invalid": NOTE_PROBLEMS.characters,
  "settings-empty": SETTINGS_EMPTY,
  "needs-reassociation": "An earlier saved name belongs to this place with another identity. Open Saved names to choose its target or remove it.",
  "target-named": "That record already has a saved name. A name never replaces another.",
  "target-missing": "The dashboard no longer lists this record.",
  "target-not-fresh": "Naming needs a fresh observation of this record.",
  "target-changed": "This record changed since the form was opened.",
  "target-unnameable": "This record cannot be named now.",
  "target-ambiguous": "More than one record is reported here, so none can be named.",
  "kind-mismatch": "The selected record is of another kind.",
  "entry-limit": "The limit of 2,048 names of this kind, or the size limit of the names file, is reached. Remove a name first.",
  "revision-limit": "The names file reached its revision limit.",
  "unexpected-host": "Open the exact URL printed when AID started.",
  "unexpected-origin": "Open the exact URL printed when AID started."
};
const CONFIRMED = {
  save: names => names.persistent ? "Saved. Every browser that logs in to this dashboard shows this name."
    : "Kept in this dashboard's memory for now. It is not saved to disk and goes when the dashboard stops.",
  remove: () => "Friendly name removed.",
  reassociate: () => "The name now belongs to the selected record."
};
// The same for the settings of a program: a name, a note and a hidden choice.
const CONFIRMED_SETTINGS = {
  save: names => names.persistent ? "Saved. Every browser that logs in to this dashboard shows these settings."
    : "Kept in this dashboard's memory for now. They are not saved to disk and go when the dashboard stops.",
  remove: () => "Saved settings removed. Every process of that scope shows its reported title.",
  reassociate: () => "The settings now cover every process of the selected program."
};
const NOT_DONE = { save: "Not saved", remove: "Not removed", reassociate: "Not changed" };
// What an edit came to, for the line under its form. Only the service's
// accepted answer is worded as done. action is save, remove or reassociate;
// kind is the entry's, and only "process" changes the wording.
export function nameOutcomeText(result, action, names, kind = null) {
  const settings = kind === "process";
  if (result.outcome === "saved") return (settings ? CONFIRMED_SETTINGS : CONFIRMED)[action](names);
  if (result.outcome === "cancelled") return "";
  const prefix = NOT_DONE[action];
  if (result.outcome === "conflict" && settings) return `${prefix}: these settings changed or are no longer saved. Saved names are being read again.${action === "save" ? " Your text is kept." : " Check the current settings before trying again."}`;
  if (result.outcome === "conflict") return `${prefix}: this name changed or is no longer saved. Saved names are being read again.${action === "save" ? " Your text is kept." : " Check the current name before trying again."}`;
  if (result.outcome === "refused") return `${prefix}: ${REFUSALS[result.code] ?? "the dashboard refused the request."}`;
  if (result.outcome === "failed") return result.code === "names-write-failed"
    ? `${prefix}: the dashboard could not write its names file. Nothing changed.`
    : `${prefix}: the dashboard is not taking name changes now. Nothing changed.`;
  if (result.outcome === "busy") return `${prefix}: another name change is still in progress.`;
  if (result.outcome === "unavailable") return `${prefix}: saved names cannot be edited now.`;
  return "Outcome unknown: the dashboard did not confirm the change, which may or may not have been made. Saved names are being read again; check what is shown before trying again.";
}

// The status line for an open row panel of Saved names whose name left the
// list. It states what the list shows and nothing else: not who removed the
// name, and nothing about an edit this page sent, whose outcome
// nameOutcomeText words. name is the row's shown name; mode is the panel's:
// rename, remove or target.
export function goneNameText(name, mode, kind = null) {
  if (kind === "process") {
    const closed = mode === "rename" ? " The open edit was closed." : mode === "target" ? " The open record choice was closed." : "";
    return `The settings of “${name}” are no longer saved.${closed}`;
  }
  const closed = mode === "rename" ? " Its open rename was closed." : mode === "target" ? " Its open record choice was closed." : "";
  return `The name “${name}” is no longer saved.${closed}`;
}
// What the row and the rename panel of such a name say while the panel keeps
// an unsaved text: the text is held read-only until the user dismisses it.
export const GONE_RESOLUTION = "No longer saved.";
export const GONE_DRAFT = "This name is no longer saved, so this text cannot be saved to it. It stays here until you dismiss it; to keep it, save it as a new name in the record's Evidence.";
export const GONE_SETTINGS_DRAFT = "These settings are no longer saved, so this text cannot be saved to them. It stays here until you dismiss it; to keep it, save it again in the process's Evidence.";

// The line a form shows when the saved name changed under an unsaved draft.
// The settings of a program are worded as a whole: a name, a note, a hidden
// choice or several of them changed.
export function divergedText(entry, kind = null) {
  if (kind === "process") {
    return entry === null
      ? "These settings were removed in another browser. Your text is kept; saving it creates them again."
      : "These settings were changed in another browser. Your text is kept; saving it replaces them.";
  }
  return entry === null
    ? "This name was removed in another browser. Your text is kept; saving it creates the name again."
    : `This name was changed in another browser and is now “${safe(entry.name)}”. Your text is kept; saving it replaces that name.`;
}

// What a saved name resolves to, qualified by the observation it rests on.
// No sentence says that a job runs, stopped or was removed: absence from an
// observation is not evidence of either.
const DATED = " This rests on an observation that is not fresh now.";
// An unverified process entry has three causes the envelope does not tell
// apart: an unreadable path or directory, an unconfirmed listener and a
// repeated record ID. Its sentence names none.
export const PROCESS_UNVERIFIED = "These settings cannot be checked against the current observation, because at least one listening process could not be identified well enough to compare. They are applied to no process.";
// A process entry resolves as changed only when its stored binding is not the
// one of the program at its place. Both are derived from the same two fields,
// so this does not happen in normal operation: a names file edited by hand can
// cause it. The page states the mismatch and claims no cause it cannot see.
export const PROCESS_CHANGED = "The binding saved with these settings does not match the program listed at their place, which this page cannot explain. The settings are applied to no process until you choose a record or remove them.";
// What the drawer of a process at the place of such an entry says instead of a form.
export const PROCESS_HELD = "Unavailable: saved settings belong to this program's place with a binding that does not match it, and a place holds one entry. In Saved names, use Choose record to give those settings to this program, or remove them.";
function processResolutionText(row) {
  const dated = row.evidence === "dated" ? DATED : "";
  if (row.resolution === "matched") {
    return row.evidence === "current" ? { text: "Matches a process in the current observation.", tone: "ok" }
      : { text: "Matches a process as last observed. The source is not fresh now.", tone: "attention" };
  }
  if (row.resolution === "unverified") return { text: `${PROCESS_UNVERIFIED}${dated}`, tone: "unknown" };
  if (row.resolution === "changed") return { text: `${PROCESS_CHANGED}${dated}`, tone: "attention" };
  if (row.resolution === "ambiguous") return { text: `More than one record is reported for a process of this program. None is chosen, and these settings are applied to no process.${dated}`, tone: "attention" };
  if (row.evidence === "current") return { text: "Not listed in the current complete observation. That does not show that the program stopped or was removed for good; the settings are kept.", tone: "off" };
  if (row.evidence === "partial") return { text: "Not listed in the current observation, which is incomplete. Nothing follows from its absence.", tone: "unknown" };
  if (row.evidence === "dated") return { text: "Not listed in the last observation, which is not fresh now. Nothing follows from its absence.", tone: "unknown" };
  return { text: "The source has no observation yet, so nothing is known about this program's processes.", tone: "unknown" };
}
export function resolutionText(row) {
  if (row.kind === "process") return processResolutionText(row);
  const noun = NOUNS[row.kind];
  const dated = row.evidence === "dated" ? DATED : "";
  if (row.resolution === "matched") {
    return row.evidence === "current" ? { text: `Matches a ${noun} in the current observation.`, tone: "ok" }
      : { text: `Matches a ${noun} as last observed. The source is not fresh now.`, tone: "attention" };
  }
  if (row.resolution === "changed") {
    return { text: `${row.kind === "scheduled" ? "A file is at the same place and declares another label" : "A route is at the same address with another configuration"} than this name was given for. The name is shown on no record until you choose one.${dated}`, tone: "attention" };
  }
  if (row.resolution === "unverified") {
    return { text: `A ${noun} is at the same place, but it cannot be read now, so this name cannot be checked against it.${dated}`, tone: "unknown" };
  }
  if (row.resolution === "ambiguous") return { text: `More than one record is reported at this name's place. None is chosen.${dated}`, tone: "attention" };
  if (row.evidence === "current") return { text: `Not listed in the current complete observation. That does not show that the ${row.kind === "scheduled" ? "job" : "route"} stopped or was removed for good; the name is kept.`, tone: "off" };
  if (row.evidence === "partial") return { text: "Not listed in the current observation, which is incomplete. Nothing follows from its absence.", tone: "unknown" };
  if (row.evidence === "dated") return { text: "Not listed in the last observation, which is not fresh now. Nothing follows from its absence.", tone: "unknown" };
  return { text: "The source has no observation yet, so nothing is known about this name's record.", tone: "unknown" };
}

// The identity lines of a record a name is given to or may be given to.
export function targetIdentity(target) {
  return IDENTITIES[target.kind](target.record);
}
const identityLine = identity => `${identity.title} · ${identity.detail}`;

// The rows of the Saved names list for a filter text. A row states the name,
// its kind, its qualified resolution and, only where this page could confirm
// it, the reported identity. A name whose record is not shown states no label
// or path: none is stored. search is what the filter matches.
//
// A process entry is headed by its name, or as an unnamed process without
// one. It also states its note, its hidden choice and its scope line with the
// count of listed processes it covers, and the filter matches the note and
// the line of the hidden choice.
export function managerRows(names, filter = "") {
  const wanted = safe(filter.trim()).toLowerCase();
  const rows = names.rows.map(row => {
    const resolution = resolutionText(row);
    const settings = row.kind === "process";
    const identity = row.record ? `Given to: ${identityLine(IDENTITIES[row.kind](row.record))}` : "";
    // The record now at a changed name's place, when this page could confirm it. The processes at the place of a
    // process entry all run one program, so the first confirmed one states it.
    const present = row.candidates.filter(candidate => candidate.nameable && candidate.verified);
    const now = row.resolution === "changed" && (settings ? present.length >= 1 : present.length === 1) ? `Now reported there: ${identityLine(targetIdentity(present[0]))}` : "";
    const name = settings && row.name === "" ? UNNAMED_PROCESS : safe(row.name);
    const note = settings ? safe(row.note) : "";
    const scope = settings ? scopeLine(row.record, { resolution: row.resolution, count: row.covered }, names.coverage) : "";
    // The saved choice is stated whatever the entry resolves to: it is a setting, not a claim that a process is hidden now.
    const hidden = settings && row.hidden === true;
    return {
      nameId: row.nameId, kind: row.kind, name, note, hidden, scope, revision: row.revision, kindLabel: NAME_KIND_LABELS[row.kind], savedAt: row.savedAt,
      resolution: resolution.text, tone: resolution.tone, identity: [identity, now].filter(Boolean).join("\n"),
      search: `${name} ${NAME_KIND_LABELS[row.kind]} ${identity} ${now} ${note}${hidden ? ` ${HIDDEN_BY_DEFAULT}` : ""}`.toLowerCase(), row
    };
  });
  return wanted === "" ? rows : rows.filter(row => row.search.includes(wanted));
}

// What the list says above its rows: which records names are kept for, and where.
export function managerIntroText(names) {
  return `Your names for scheduled jobs and routes, and your names, notes and hidden choices for processes. ${nameStorageText(names)}`;
}

// The count line above the list.
export function managerCountText(total, matching, shown, filtering) {
  if (total === 0) return "";
  const names = `${total} saved ${total === 1 ? "name" : "names"}`;
  if (filtering) return matching === shown ? `${matching} of ${names} match` : `Showing ${shown} of ${matching} matches among ${names}`;
  return shown === total ? names : `Showing ${shown} of ${names}`;
}

// What the list says instead of rows.
export function managerEmptyText(names, filtering) {
  if (names.status === "loading") return "Reading saved names…";
  if (names.status === "failed" || names.status === "unavailable") return "No saved names can be shown now.";
  if (filtering) return "No saved name matches this filter.";
  return "No saved names yet. Open Evidence for a scheduled job, a route or a process and save a name there.";
}

// The records one saved name may be given to, for a filter text, with why
// none is offered when the list is empty. For a process entry each choice is
// a program, offered once with its executable, its directory and the scope
// line that says how many listed processes the settings would then cover.
export function targetChoices(names, row, filter = "") {
  const { targets, owned, held } = reassociationTargets(names, row);
  const wanted = safe(filter.trim()).toLowerCase();
  const settings = row.kind === "process";
  const choices = targets.map(target => {
    const identity = targetIdentity(target);
    const scope = settings ? scopeLine(target.record, { count: names.program(target.recordId)?.count ?? 0 }, names.coverage) : "";
    return { recordId: target.recordId, binding: target.binding, title: identity.title, detail: identity.detail, scope, search: identityLine(identity).toLowerCase() };
  }).filter(choice => wanted === "" || choice.search.includes(wanted));
  const notes = [];
  if (targets.length === 0) notes.push(settings ? "No program without saved settings is in a fresh observation now, so none can be selected."
    : `No ${row.kind === "scheduled" ? "scheduled job" : "route"} without a name is in a fresh observation now, so none can be selected.`);
  if (owned && settings) notes.push(`${owned} ${owned === 1 ? "program already has" : "programs already have"} saved settings and ${owned === 1 ? "is" : "are"} not offered: settings never replace others.`);
  else if (owned) notes.push(`${owned} ${owned === 1 ? "record already has" : "records already have"} a saved name and ${owned === 1 ? "is" : "are"} not offered: a name never replaces another.`);
  if (held) notes.push(`${held} ${held === 1 ? "record is" : "records are"} at the place of another saved name and ${held === 1 ? "is" : "are"} not offered: only that name can be given to ${held === 1 ? "it" : "them"}.`);
  if (names.truncated) notes.push("The dashboard describes fewer records than it observes; a record it leaves out is not offered.");
  return { choices, total: targets.length, note: notes.join(" ") };
}
