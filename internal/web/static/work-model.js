// Pure rules of the Work area: the envelope AID's server answers with, the
// catalogue projection inside it, the launcher preferences as AID's service
// keeps them, every fixed sentence the area shows about them, and the rail's chip. Nothing here
// touches a document, a store or the network.

// HTTP-only proof. It never belongs to the owner projection or a browser copy.
export const validSourceContext = value => value === null || typeof value === "string" && /^[a-f0-9]{64}$/.test(value);

export const WORK_SCHEMA = "aid.work/v1";
export const DIRECTORY_SCHEMA = "aid-directory/1";
export const DIRECTORY_LIMIT = 4 * 1024 * 1024;
export const PRESENTATION_LIMIT = 512 * 1024;
export const THUMBNAIL_LIMIT = 512 * 1024;
export const THUMBNAIL_TYPES = ["image/png", "image/jpeg", "image/webp"];
// The same names the catalogue service accepts for operator-supplied covers.
export const THUMBNAIL_NAME = /^[a-z0-9][a-z0-9._-]{0,79}\.(png|jpg|jpeg|webp)$/;
export const WORK_STATUSES = ["ok", "unconfigured", "missing", "unsafe", "invalid", "too-large"];
export const CONNECTION_STATES = ["connected", "offline", "error"];
export const WORK_GROUPS = ["favourites", "helper", "projects", "skills", "unassigned", "all"];
export const WORK_VIEWS = ["compact", "cards"];
export const PIN_LIMIT = 256;

// Browser storage of the Work area. A fixture session has its own keys, so
// synthetic records and choices never replace the ones of the real catalogue.
// cache is this browser's copy of the preferences AID answered last. The two
// keys of the retired one-time adoption are neither read nor written.
export function workKeys(fixture = false) {
  const base = fixture ? "aid.work.fixture" : "aid.work";
  return {
    snapshot: `${base}.snapshot.v1`, cache: `${base}.preferences.v2`,
    generation: `${base}.clear-generation.v1`, lock: `${base}.private-storage.v1`
  };
}

const object = value => Boolean(value) && typeof value === "object" && !Array.isArray(value);
const reference = value => object(value) && [value.id, value.name, value.record_key].every(field => typeof field === "string");
const optional = (value, test) => value === undefined || test(value);
const nullable = (value, test) => value === undefined || value === null || test(value);
function validEntry(entry) {
  return object(entry) && typeof entry.id === "string" && typeof entry.record_key === "string" && typeof entry.name === "string"
    && (entry.kind === "project" || entry.kind === "tool")
    && optional(entry.collection, value => ["helpers", "personal", "customers", "friends", "internal", "skills", "unclassified"].includes(value))
    && nullable(entry.short_description, value => typeof value === "string" && [...value].length <= 240)
    && nullable(entry.cover, value => object(value) && Object.entries(value).every(([key, field]) => field === null || typeof field === "string" && (key !== "file" || THUMBNAIL_NAME.test(field))))
    && nullable(entry.tool_kind, value => ["app", "cli", "script", "skill", "workflow"].includes(value))
    && nullable(entry.owner, reference)
    && optional(entry.tool_use, value => ["cross-project", "project-specific", "unknown"].includes(value))
    && optional(entry.applies_to, value => Array.isArray(value) && value.length <= 32 && value.every(reference))
    && optional(entry.entry_instructions, value => Array.isArray(value) && value.length <= 64 && value.every(item => object(item) && ["skill", "workflow"].includes(item.kind) && typeof item.name === "string"))
    && optional(entry.endpoints, value => Array.isArray(value) && value.every(item => object(item) && typeof item.url === "string"))
    && optional(entry.run_commands, value => Array.isArray(value) && value.every(item => object(item) && typeof item.command === "string"))
    && optional(entry.capabilities, value => Array.isArray(value) && value.every(item => typeof item === "string" || object(item) || Array.isArray(item)));
}
// The projection contract of the catalogue service, field for field as the
// server checks it. A saved browser copy is checked again before it is shown.
export function validDirectory(value) {
  return object(value) && (value.schema === DIRECTORY_SCHEMA || value.schema === "cag-directory/1")
    && typeof value.metadata_at === "string" && Number.isFinite(Date.parse(value.metadata_at))
    && typeof value.generated_at === "string" && Number.isFinite(Date.parse(value.generated_at))
    && Array.isArray(value.projects) && value.projects.length <= 8192 && value.projects.every(validEntry);
}

// Optional authenticated evidence stays in session memory, outside the saved
// browser projection. Mismatched or malformed evidence is simply unknown.
export function workPresentation(value, directory, sourceContext) {
  const path = v => typeof v === "string" && v.startsWith("/") && v.length <= 1024 && !/[\x00\r\n]/.test(v);
  if (!object(value) || !sourceContext || value.sourceContext !== sourceContext || !directory?.generation || value.generation !== directory.generation
    || !Array.isArray(value.projects) || value.projects.length > 8192 || JSON.stringify(value).length > PRESENTATION_LIMIT) return null;
  let count = 0; const seen = new Set();
  for (const row of value.projects) {
    const matches = directory.projects.filter(r => r.kind === "project" && r.record_key === row?.recordKey && r.id === row.id && r.repository === row.path);
    if (!object(row) || seen.has(row.recordKey) || matches.length !== 1 || !path(row.path) || !(row.mainPath === null || path(row.mainPath))
      || !Array.isArray(row.folders) || (count += row.folders.length) > 4096 || new Set(row.folders.map(f => f?.path)).size !== row.folders.length
      || !row.folders.every(f => object(f) && path(f.path) && typeof f.available === "boolean" && (f.branch === null || typeof f.branch === "string" && f.branch.length <= 1024))) return null;
    seen.add(row.recordKey);
  }
  return value;
}

export class WorkDataError extends Error {
  constructor(code) { super(code); this.code = code; }
}
// Provider authority is never part of the saved projection. Older or malformed
// envelopes remain readable, but cannot authorize collection.
export function workProvider(value) {
  if (!object(value) || Object.keys(value).length !== 3 || !["mode", "refreshAvailable", "reason"].every(key => Object.hasOwn(value, key))
    || !["none", "external", "bundled", "fixture"].includes(value.mode) || typeof value.refreshAvailable !== "boolean"
    || !(value.reason === null || typeof value.reason === "string")) return null;
  // Match work.Service.provider and applicationCatalogue.Status. A failed
  // collection remains explicitly retryable; stopped/terminal workers do not.
  const reasons = value.mode === "bundled"
    ? value.refreshAvailable ? [null, "catalogue-refresh-failed"] : ["catalogue-not-running", "catalogue-unavailable"]
    : value.refreshAvailable ? [] : { none: ["refresh-unconfigured"], external: ["refresh-external"], fixture: ["refresh-fixture"] }[value.mode];
  if (!reasons.includes(value.reason)) return null;
  return { mode: value.mode, refreshAvailable: value.refreshAvailable, reason: value.reason };
}
// The answer of GET /api/v1/work. An ok answer carries a valid projection and
// every other status carries none; anything else is not this contract.
export function validateWork(value) {
  if (!object(value) || value.schema !== WORK_SCHEMA) throw new WorkDataError("schema");
  if (!validSourceContext(value.sourceContext) || !WORK_STATUSES.includes(value.status) || !(value.reason === null || typeof value.reason === "string")
    || !object(value.connection) || !CONNECTION_STATES.includes(value.connection.state) || typeof value.connection.message !== "string") throw new WorkDataError("invalid");
  if (value.status === "ok" ? !validDirectory(value.directory) : value.directory !== null && value.directory !== undefined) throw new WorkDataError("invalid");
  return {
    status: value.status, reason: value.reason, sourceContext: value.sourceContext,
    provider: workProvider(value.provider),
    connection: { state: value.connection.state, message: value.connection.message },
    ...(workPresentation(value.presentation, value.directory, value.sourceContext) ? { presentation: value.presentation } : {}),
    directory: value.status === "ok" ? value.directory : null
  };
}

// What the area says when a read did not end in a current projection. The
// words are fixed here: nothing a server or a file wrote is shown as a reason.
export const WORK_PROBLEMS = {
  unconfigured: "No workspace folder is configured yet. Choose Setup walkthrough to discover projects in a folder, or run aid workspace add <dir>.",
  missing: "AID is looking for projects for the first time. Reload in a moment.",
  unsafe: "AID did not read the saved project list, because its file or folder is not private to your account.",
  invalid: "AID did not read the saved project list, because it does not have the expected format.",
  "too-large": "AID did not read the saved project list, because it is too large.",
  network: "AID did not answer the request for the project list.",
  timeout: "Reading the project list timed out.",
  schema: "AID was updated; reload this page.",
  data: "AID's answer to the request for the project list could not be used."
};
export const workProblem = code => WORK_PROBLEMS[code] ?? WORK_PROBLEMS.data;

export const defaultPreferences = () => ({ pins: [], view: "compact", filters: { group: "favourites" }, collectionsVersion: 2 });
// Why a value is not a set of launcher preferences in the current format, or
// null. It bounds no identifier's length; strictPreferences adds that rule.
export function preferencesProblem(value, { idLimit = Infinity } = {}) {
  if (!object(value)) return "The saved settings have an unexpected format.";
  if (!Array.isArray(value.pins)) return "The favourites are not a list.";
  if (value.pins.length > PIN_LIMIT) return `More than ${PIN_LIMIT} favourites.`;
  if (value.pins.some(pin => typeof pin !== "string" || pin === "")) return "A favourite has no valid ID.";
  if (value.pins.some(pin => [...pin].length > idLimit)) return `A favourite's ID is longer than ${idLimit} characters.`;
  if (new Set(value.pins).size !== value.pins.length) return "A favourite is listed twice.";
  if (!WORK_VIEWS.includes(value.view)) return "The layout is neither compact nor cards.";
  if (!object(value.filters) || !WORK_GROUPS.includes(value.filters.group)) return "The opening tab is not one of the six tabs in Work.";
  if (value.collectionsVersion !== 2) return "The saved settings are not in the current format.";
  return null;
}
const normalPreferences = value => ({ pins: [...value.pins], view: value.view, filters: { group: value.filters.group }, collectionsVersion: 2 });
// A favourite needs one unambiguous catalogue identity.
export function togglePin(preferences, entries, id, pinned) {
  if (entries.filter(entry => entry.id === id).length !== 1) throw new Error("This entry cannot be a favourite, because another entry has the same ID.");
  const pins = pinned ? [...new Set([...preferences.pins, id])] : preferences.pins.filter(pin => pin !== id);
  if (pins.length > PIN_LIMIT) throw new Error("Too many favourites.");
  return { ...preferences, pins };
}
// The renderer orders the favourites it shows; pins it cannot show keep their place behind them.
export function reorderPins(preferences, ids) {
  const known = new Set(preferences.pins);
  if (new Set(ids).size !== ids.length || ids.some(id => !known.has(id))) throw new Error("Only saved favourites can be reordered.");
  return { ...preferences, pins: [...ids, ...preferences.pins.filter(pin => !ids.includes(pin))] };
}
// What the renderer is given: the validated projection with the favourites
// applied. The stored projection itself never carries these derived
// fields, and no cover address of a projection reaches the renderer.
export function shownDirectory(directory, preferences) {
  if (!directory) return null;
  return {
    ...directory, projects: directory.projects.map(entry => {
      const { url: _url, ...cover } = entry.cover ?? {};
      return { ...entry, cover: entry.cover ? cover : entry.cover, pinned: preferences.pins.includes(entry.id), pin_order: preferences.pins.indexOf(entry.id) };
    })
  };
}
export const coverKey = (file, capturedAt) => `${file}\n${capturedAt ?? ""}`;
export function coverKeys(directory) {
  const keys = new Set();
  for (const entry of directory?.projects ?? []) if (typeof entry.cover?.file === "string") keys.add(coverKey(entry.cover.file, entry.cover.captured_at));
  return keys;
}

// The preferences as AID's service keeps them (GET /api/v1/work/preferences
// and its save). Version 1 of this schema name was a fragment format and never
// an API answer.
export const PREFERENCES_SCHEMA = "aid.work-preferences/2";
export const PREFERENCES_LIMIT = 512 * 1024;
export const PIN_BYTES = 200;
export const PREFERENCE_REASONS = ["disabled", "unsafe-file", "unreadable", "oversize", "malformed", "foreign-host", "newer-version", "durability-uncertain"];
const exactly = (value, names) => object(value) && Object.keys(value).length === names.length && names.every(name => Object.hasOwn(value, name));
const encoder = new TextEncoder();
// Why AID does not store one identifier, or null. A lone surrogate counts as
// the replacement character, which is what a decoder puts in its place.
export function pinLimit(pin) {
  if (encoder.encode(pin).length > PIN_BYTES) return `A favourite's ID is longer than ${PIN_BYTES} bytes.`;
  if (/\p{Cc}/u.test(pin)) return "A favourite's ID contains a control character.";
  if (/[\uFFFD\uD800-\uDFFF]/u.test(pin)) return "A favourite's ID contains an invalid character.";
  return null;
}
// The first identifier of readable preferences that AID does not store, as its sentence, or null.
export function preferencesLimit(preferences) {
  for (const pin of preferences.pins) { const limit = pinLimit(pin); if (limit) return limit; }
  return null;
}
// The strict rule of AID's file, the request, the service's answer and the
// cache: exactly the four members, filters with exactly group, and every value
// rule. Returns the preferences in their normal form, or null.
export function strictPreferences(value) {
  if (!exactly(value, ["pins", "view", "filters", "collectionsVersion"]) || !exactly(value.filters, ["group"])) return null;
  if (preferencesProblem(value) !== null || preferencesLimit(value) !== null) return null;
  return normalPreferences(value);
}
export const samePreferences = (a, b) => Boolean(a) && Boolean(b) && a.view === b.view && a.filters.group === b.filters.group
  && a.pins.length === b.pins.length && a.pins.every((pin, index) => pin === b.pins[index]);
// The envelope in exactly one of its three states: unavailable with a reason,
// nothing saved, or saved. Anything else is not this contract.
export function validatePreferencesEnvelope(value) {
  if (!object(value) || value.schema !== PREFERENCES_SCHEMA) throw new WorkDataError("schema");
  const refuse = () => { throw new WorkDataError("invalid"); };
  if (!exactly(value, ["schema", "available", "persistent", "reason", "revision", "preferences"]) || typeof value.available !== "boolean" || typeof value.persistent !== "boolean"
    || !Number.isSafeInteger(value.revision) || value.revision < 0) refuse();
  const { available, persistent, reason, revision } = value;
  if (!available) {
    if (!PREFERENCE_REASONS.includes(reason) || revision !== 0 || value.preferences !== null) refuse();
    return { available, persistent, reason, revision, preferences: null };
  }
  if (revision === 0) {
    if (reason !== null || value.preferences !== null) refuse();
    return { available, persistent, reason, revision, preferences: null };
  }
  const preferences = strictPreferences(value.preferences);
  if (!preferences || !(reason === null || reason === "durability-uncertain")) refuse();
  return { available, persistent, reason, revision, preferences };
}
// This browser's cache of the last answer that carried preferences:
// {"revision":N,"preferences":{...}}. A value that fails the strict rule counts as absent.
export function readPreferencesCache(raw) {
  if (typeof raw !== "string") return null;
  let value;
  try { value = JSON.parse(raw); } catch { return null; }
  if (!exactly(value, ["revision", "preferences"]) || !Number.isSafeInteger(value.revision) || value.revision < 1) return null;
  const preferences = strictPreferences(value.preferences);
  return preferences ? { revision: value.revision, preferences } : null;
}
// What a refused save says: the status each error code of the save route
// belongs to. A code that does not match its status says nothing.
const SAVE_REFUSALS = {
  "bad-request": 400, "unexpected-host": 403, "unexpected-origin": 403, "origin-required": 403, "method-not-allowed": 405, "body-limit": 413, "unsupported-media-type": 415,
  "preferences-invalid": 422, "revision-conflict": 409, "revision-limit": 409,
  "work-preferences-unavailable": 503, "work-preferences-write-failed": 503, "work-preferences-write-uncertain": 503
};
// conflict: another save came first. refused and failed: the service says
// nothing changed. unknown: it did not say, or the write may have landed.
export function preferencesSaveOutcome(status, code) {
  if (typeof code !== "string" || !Object.hasOwn(SAVE_REFUSALS, code) || SAVE_REFUSALS[code] !== status || code === "work-preferences-write-uncertain") return "unknown";
  if (code === "revision-conflict") return "conflict";
  return status === 503 ? "failed" : "refused";
}

// Every sentence the area shows about the preferences. The words are fixed
// here, as WORK_PROBLEMS are: nothing a server or a file wrote is shown.
export const PREFERENCE_NOTICES = {
  conflict: "Favourites or layout were changed in another tab or browser. The newer version is shown, and your last change was not applied.",
  deadline: "AID did not answer your last change to favourites and layout within 12 seconds. The change may or may not be saved. Choose Reload to check.",
  reorder: "The favourites were changed in another tab or browser. Their current order is shown. Reorder again if you still want to.",
  failed: "AID could not save your last change to favourites and layout. Nothing was changed.",
  refused: "AID refused your last change to favourites and layout. Nothing was changed.",
  unknown: "AID did not confirm your last change to favourites and layout. What AID holds now is shown.",
  unknownUnread: "AID did not confirm your last change to favourites and layout, and its state could not be read again. The change may or may not be saved. Choose Reload to check.",
  unread: "Your last change to favourites and layout was not saved, and AID's state could not be read again. Choose Reload to check.",
  waiting: "A change to favourites and layout made meanwhile was not sent.",
  readFailedCache: "AID's saved favourites and layout could not be read. They are shown as this browser last saw them and cannot be changed until you reload them.",
  readFailed: "AID's saved favourites and layout could not be read. Choose Reload to try again.",
  uncertain: "AID could not confirm that your last change was saved to disk. Favourites and layout cannot be changed until AID restarts.",
  memory: "Favourites and layout are kept in memory only. They are lost when AID stops."
};
export const PREFERENCE_REASON_WORDS = {
  disabled: "saving is turned off",
  "unsafe-file": "the settings file or its folder is not private to your account",
  unreadable: "the settings file could not be read",
  oversize: "the settings file is larger than AID reads",
  malformed: "the settings file does not have the expected format",
  "foreign-host": "the settings file belongs to another installation",
  "newer-version": "the settings file was written by a newer AID"
};
// A store that serves nothing. cached says the page shows this browser's copy.
export const unavailableNotice = (reason, cached) => `AID cannot keep favourites and layout now: ${PREFERENCE_REASON_WORDS[reason] ?? PREFERENCE_REASON_WORDS.unreadable}. The file was not changed.${cached ? " They are shown as this browser last saw them." : ""}`;
export const CATALOGUE_MEMORY_ONLY = "This browser could not save a copy of the project list. This page keeps it until you close it.";

function clock(value, now) {
  const date = new Date(value), today = new Date(now);
  if (!Number.isFinite(+date)) return "";
  const time = date.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
  return date.toDateString() === today.toDateString() ? time : `${date.toLocaleDateString(undefined, { day: "numeric", month: "short" })} ${time}`;
}
// The rail's chip in Work. It dates the catalogue's own metadata and is never
// green: a projection read on request says nothing about a running service.
// state: { directory, connection, read: null|"ok"|<problem code>, pending, cleared }.
export function workReceipt(state, now = Date.now()) {
  const { directory = null, connection = null, read = null, pending = false, cleared = false } = state ?? {};
  if (!directory) {
    if (pending) return { tone: "unknown", text: "Reading project list…" };
    if (cleared) return { tone: "attention", text: "Saved copy cleared" };
    if (read === "unconfigured") return { tone: "bad", text: "Work is not set up" };
    return { tone: "bad", text: "No project list available" };
  }
  if (read !== "ok") return { tone: "attention", text: pending ? "Saved project list, updating…" : read === null ? "Saved project list, not updated now" : "Saved project list, update failed" };
  if (directory.last_attempt?.success === false) {
    const failed = clock(directory.last_attempt.attempted_at, now);
    return { tone: "attention", text: `Update failed${failed ? ` ${failed}` : ""}, showing the last good list` };
  }
  if (connection?.state !== "connected") return { tone: "attention", text: "Saved project list, update unavailable" };
  return { tone: "present", text: `Project list updated ${clock(directory.metadata_at, now)}` };
}
