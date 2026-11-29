// Saved names as the dashboard's service holds them: the rules of a name and
// of a note, the closed shape of the names envelope, what a refused edit
// means, and the read-only projection of an accepted envelope onto a validated
// snapshot. Nothing is kept in the browser. No DOM, transport or host access.
import { DataError, definitionCurrent, effectiveFreshness } from "./model.js";
import { SCHEDULED_PROOF_FIELDS, scheduledProofMatches } from "./scheduled-aliases.js";
import { ROUTE_PROOF_FIELDS, routeCurrent, routeProofMatches } from "./route-names.js";

export const NAME_BYTES = 120;
// The bound of the note of a process entry.
export const NOTE_BYTES = 240;
export const NAMES_PER_KIND = 2048;
export const NAME_KINDS = ["scheduled", "route", "process"];
// The enumerations of internal/names, in the order the contract lists them.
export const NAME_RESOLUTIONS = ["matched", "changed", "unverified", "ambiguous", "not-present"];
export const NAME_EVIDENCES = ["current", "partial", "dated", "unknown"];
export const NAME_REASONS = ["disabled", "unsafe-file", "unreadable", "oversize", "malformed", "foreign-host", "newer-version", "durability-uncertain"];
export const TARGET_REASONS = ["unrepresentable", "unsupported-source", "file-name-unknown", "not-parsed", "label-unknown", "ambiguous", "executable-unknown", "directory-unknown"];
const CANDIDATE_IDS = 16;
// The bound of each text field of a record proof.
const FIELD_BYTES = 512;

const object = v => v !== null && typeof v === "object" && !Array.isArray(v);
const string = v => typeof v === "string";
const bool = v => typeof v === "boolean";
const utf8Length = value => new TextEncoder().encode(value).length;
const digest = v => string(v) && /^[0-9a-f]{64}$/.test(v);
const nameID = v => string(v) && /^[0-9a-f]{32}$/.test(v);
const revision = v => Number.isSafeInteger(v) && v >= 0;
const date = v => string(v) && /^\d{4}-\d{2}-\d{2}T/.test(v) && Number.isFinite(Date.parse(v));
const field = v => string(v) && utf8Length(v) <= FIELD_BYTES;
const exact = (value, fields) => object(value) && Object.keys(value).length === Object.keys(fields).length &&
  Object.entries(fields).every(([key, check]) => Object.hasOwn(value, key) && check(value[key]));

// Letters that draw nothing: a name made of them would be invisible.
const BLANK_LETTERS = /[\u115f\u1160\u3164\uffa0\u2800]/gu;
// What a name may not hold: a lone surrogate, the replacement character a
// decoder puts in place of invalid bytes, and every control, format, direction
// and line separator character, the zero width joiner inside some combined
// emoji included.
const REFUSED = /[\p{Cs}\p{Cc}\p{Cf}\ufffd\u034f\u2028\u2029]/u;
// A name as the service takes it: trimmed, never escaped or rewritten. problem
// is null, "empty", "too-long" or "characters", as ValidateName in
// internal/names decides; internal/names/testdata/name-vectors.json holds both
// to the same cases.
export function validateName(value) {
  const checked = validateText(value, NAME_BYTES);
  return { name: checked.text, problem: checked.problem };
}
// A note follows the rules of a name through the same check, on one line and
// within its own bound. Unlike a name it may be empty: a note that is empty
// after trimming is no note and no problem, as ValidateNote decides.
export function validateNote(value) {
  const checked = validateText(value, NOTE_BYTES);
  return checked.problem === "empty" ? { note: "", problem: null } : { note: checked.text, problem: checked.problem };
}
function validateText(value, bytes) {
  if (!string(value)) return { text: null, problem: "characters" };
  const text = value.trim();
  if (text === "") return { text: null, problem: "empty" };
  // A lone surrogate has no UTF-8 form, so it is refused before bytes are counted.
  if (/\p{Cs}/u.test(text)) return { text: null, problem: "characters" };
  if (utf8Length(text) > bytes) return { text: null, problem: "too-long" };
  if (REFUSED.test(text) || !/[\p{L}\p{N}\p{P}\p{S}]/u.test(text.replace(BLANK_LETTERS, ""))) return { text: null, problem: "characters" };
  return { text, problem: null };
}
// The settings of a process entry as the service takes them: at least one of a
// name, a note and the hidden choice. field names the setting that is refused
// and problem says why; a form with no name, no note and no hidden choice is
// "empty" without a field, which the service answers as settings-empty. hidden
// is taken only as the boolean true.
export function validateSettings(name, note, hidden = false) {
  const refusal = (field, problem) => ({ name: null, note: null, hidden: null, field, problem });
  const named = validateName(name);
  if (named.problem !== null && named.problem !== "empty") return refusal("name", named.problem);
  const noted = validateNote(note);
  if (noted.problem !== null) return refusal("note", noted.problem);
  const settings = { name: named.name ?? "", note: noted.note, hidden: hidden === true };
  return settings.name === "" && settings.note === "" && !settings.hidden ? refusal(null, "empty") : { ...settings, field: null, problem: null };
}

// The fields of the proof the service serves for a listening process, under
// the names the snapshot gives them: the kernel-reported executable path and
// the working directory. A PID, a start time and the reported labels are no
// part of it.
export const PROCESS_PROOF_FIELDS = Object.freeze(["id", "executablePath", "cwd"]);
// True when the process of this page's snapshot is exactly the record the
// proof describes. A process whose path or directory is unknown never matches.
export function processProofMatches(proof, process) {
  return PROCESS_PROOF_FIELDS.every(field => typeof proof[field] === "string" && process[field] === proof[field]);
}
// A process record is current while the native source is fresh and the record
// carries that observation's time.
export function processCurrent(process, snapshot, context) {
  const source = snapshot.sources.find(value => value.id === "native");
  return !context.uncertain && ["ok", "partial"].includes(source.availability) &&
    effectiveFreshness(source, context) === "fresh" && process.observedAt === source.observationTime;
}

const scheduledProof = {
  id: digest, fileName: v => field(v) && v !== "", label: v => field(v) && v !== ""
};
const routeProof = {
  id: digest, sourceId: field, scope: field, scopeId: field, host: field, port: v => Number.isSafeInteger(v), mount: field,
  listenerMode: field, targetType: field, target: field, funnel: v => v === null || bool(v), supported: bool,
  reason: v => v === null || field(v)
};
const processProof = { id: digest, executablePath: v => field(v) && v !== "", cwd: v => field(v) && v !== "" };
const PROOFS = { scheduled: scheduledProof, route: routeProof, process: processProof };
const kind = v => NAME_KINDS.includes(v);
// A scheduled or route entry has a name, no note and no hidden choice. A
// process entry has at least one of a name, a note and the hidden choice, each
// text as the service would store it again.
const settled = row => row.kind === "process"
  ? (row.name === "" || validateName(row.name).name === row.name) && validateNote(row.note).note === row.note && (row.name !== "" || row.note !== "" || row.hidden)
  : validateName(row.name).name === row.name && row.note === "" && !row.hidden;
const nameFields = {
  // hidden is the lasting choice of a process entry to hide its program's processes by default.
  nameId: nameID, kind, name: string, note: string, hidden: bool, revision: v => revision(v) && v > 0, savedAt: date,
  resolution: v => NAME_RESOLUTIONS.includes(v), evidence: v => NAME_EVIDENCES.includes(v),
  record: v => v === null || object(v), candidateIds: v => Array.isArray(v) && v.length <= CANDIDATE_IDS && v.every(digest)
};
const targetFields = {
  kind, recordId: field, nameable: bool, reason: v => v === null || TARGET_REASONS.includes(v), current: bool,
  key: v => v === null || digest(v), binding: v => v === null || digest(v), nameId: v => v === null || nameID(v),
  record: v => v === null || object(v)
};
const NAMES_SCHEMA_VERSION = "2";
const envelopeFields = {
  namesSchemaVersion: v => v === NAMES_SCHEMA_VERSION, hostId: v => string(v) && v !== "" && v.length <= 256, mode: v => v === "live" || v === "fixture",
  available: bool, reason: v => v === null || NAME_REASONS.includes(v), persistent: bool, revision,
  resolvedAgainst: v => exact(v, { collectorInstance: w => string(w) && w !== "" && w.length <= 256, generation: revision }),
  names: Array.isArray, targets: Array.isArray, targetsTruncated: bool
};

// The names envelope of GET /api/v1/names and of every accepted edit, held to
// its closed shape: unknown members, values outside the enumerations and the
// bounds, and parts that contradict each other are refused as a whole.
export function validateNames(value) {
  if (object(value) && string(value.namesSchemaVersion) && value.namesSchemaVersion !== NAMES_SCHEMA_VERSION) throw new DataError("schema");
  if (!exact(value, envelopeFields)) throw new DataError("invalid");
  const invalid = () => { throw new DataError("invalid"); };
  if (!value.available) {
    // A store that serves no names carries its reason and nothing else.
    if (value.reason === null || value.revision !== 0 || value.names.length || value.targets.length || value.targetsTruncated) invalid();
    return value;
  }
  const counts = { scheduled: 0, route: 0, process: 0 };
  const names = new Map();
  for (const row of value.names) {
    if (!exact(row, nameFields) || !settled(row) || names.has(row.nameId) || row.revision > value.revision || ++counts[row.kind] > NAMES_PER_KIND) invalid();
    // Only a matched name carries the proof of its record, and it lists no candidate.
    const matched = row.resolution === "matched";
    if (matched !== (row.record !== null) || (matched && (!exact(row.record, PROOFS[row.kind]) || row.candidateIds.length !== 0))) invalid();
    if (row.resolution === "not-present" && row.candidateIds.length !== 0) invalid();
    names.set(row.nameId, row);
  }
  const listed = { scheduled: 0, route: 0, process: 0 };
  const nameable = new Set();
  const owned = new Set();
  for (const target of value.targets) {
    if (!exact(target, targetFields) || ++listed[target.kind] > NAMES_PER_KIND) invalid();
    if (!target.nameable) {
      // A record that cannot be named carries its reason and no part of an identity.
      if (target.reason === null || target.key !== null || target.binding !== null || target.record !== null || target.nameId !== null) invalid();
      continue;
    }
    const id = `${target.kind}/${target.recordId}`;
    if (target.reason !== null || target.key === null || target.binding === null || !exact(target.record, PROOFS[target.kind]) ||
        target.record.id !== target.recordId || nameable.has(id)) invalid();
    nameable.add(id);
    if (target.nameId === null) continue;
    // The name a target carries is a matched name of its kind with the same proof, and no other target carries it.
    const row = names.get(target.nameId);
    if (!row || row.kind !== target.kind || row.record === null) invalid();
    // The processes of one program share their entry: each target that carries it proves the executable path and the
    // directory of the entry's own record, under its own record ID.
    if (target.kind === "process") {
      if (target.record.executablePath !== row.record.executablePath || target.record.cwd !== row.record.cwd) invalid();
      continue;
    }
    if (row.record.id !== target.recordId || owned.has(target.nameId)) invalid();
    owned.add(target.nameId);
  }
  return value;
}

// The answer to an accepted edit: the names envelope with one more member,
// subject, the name ID of the entry that edit wrote or removed. The service
// builds the envelope from the document the edit committed, so it holds that
// edit and no later one of another browser. A read has no subject, and its
// validator above refuses one: a page that knows only the read shape takes an
// edit answer for an unconfirmed outcome and reads the names again. Returns
// { envelope, subject } with the envelope in the read's shape. An answer
// without a subject, with one that is no name ID, or from a store that takes
// no edit is refused whole.
export function validateNamesEdit(value) {
  if (object(value) && string(value.namesSchemaVersion) && value.namesSchemaVersion !== NAMES_SCHEMA_VERSION) throw new DataError("schema");
  if (!object(value) || !Object.hasOwn(value, "subject") || !nameID(value.subject)) throw new DataError("invalid");
  const { subject, ...envelope } = value;
  validateNames(envelope);
  if (!envelope.available || envelope.reason !== null) throw new DataError("invalid");
  return { envelope, subject };
}
// True when an edit answer confirms the edit this page sent. removes says
// that the edit was a removal, and nameId is the entry it addressed, or null
// for a creation. The subject must be that entry. An entry the edit wrote is
// listed in the answer, and one it removed is not: anything else is not the
// answer to this edit, and nothing is concluded from it.
export function confirmsEdit(edit, { removes = false, nameId = null } = {}) {
  if (nameId !== null && edit.subject !== nameId) return false;
  return edit.envelope.names.some(row => row.nameId === edit.subject) !== removes;
}

// What the answer to an edit means, by its status and error code. Every
// refusal the service decides before it writes leaves the names as they were:
// a conflict asks for a newer read, failed says the store took no write. Any
// other answer, a write whose durability the service could not confirm and a
// response that did not fit included, is unknown: the edit may have been
// committed, so nothing is claimed until the names are read again.
const WRITE_REFUSALS = {
  "bad-request": 400, "origin-required": 403, "unexpected-origin": 403, "unexpected-host": 403, "method-not-allowed": 405,
  "revision-conflict": 409, "needs-reassociation": 409, "target-named": 409, "target-missing": 409, "target-not-fresh": 409,
  "target-changed": 409, "entry-limit": 409, "revision-limit": 409, "body-limit": 413, "unsupported-media-type": 415,
  "name-invalid": 422, "note-invalid": 422, "settings-empty": 422, "target-unnameable": 422, "target-ambiguous": 422, "kind-mismatch": 422,
  "names-unavailable": 503, "names-write-failed": 503
};
export function nameWriteOutcome(status, code) {
  if (!string(code) || !Object.hasOwn(WRITE_REFUSALS, code) || WRITE_REFUSALS[code] !== status) return { outcome: "unknown", code: null };
  if (code === "revision-conflict") return { outcome: "conflict", code };
  return { outcome: status === 503 ? "failed" : "refused", code };
}

const NO_VIEW = Object.freeze({ get: () => null, entry: () => null });
// What qualifies the number of listed processes a program's settings cover:
// see scopeCountText in names-view.js for the sentence each one selects.
const NO_COVERAGE = Object.freeze({ stale: false, held: false, truncated: false, behind: false });
// The projection of a page without names: before the first read, after a
// failed one, and for an envelope of another host, mode or collector.
function without(status, problem = null) {
  return {
    status, problem, editable: false, persistent: false, reason: null, truncated: false, revision: 0,
    scheduled: NO_VIEW, route: NO_VIEW, process: NO_VIEW, proof: () => null, target: () => null, program: () => null,
    covered: () => [], coverage: NO_COVERAGE, rows: [], targets: []
  };
}
export const NO_NAMES = Object.freeze(without("loading"));

const MATCHERS = { scheduled: scheduledProofMatches, route: routeProofMatches, process: processProofMatches };
const PROOF_FIELDS = { scheduled: SCHEDULED_PROOF_FIELDS, route: ROUTE_PROOF_FIELDS, process: PROCESS_PROOF_FIELDS };

// The processes the Processes view lists as confirmed groups: those with a
// confirmed identity that a listener names as its owner. A process without a
// listener is not observed for naming and is never counted.
export function listedProcesses(snapshot) {
  const owners = new Set(snapshot.listeners.map(listener => listener.processId).filter(id => id !== null));
  return snapshot.processes.filter(process => process.identityAuthoritative === true && owners.has(process.id));
}

// The names of one read as this page may show them. held is the client's
// names state: the last accepted envelope, the problem of the last refresh and
// whether a request is in flight. A name or a target is attached to a record
// of the page's own validated snapshot only where the host, the mode and the
// collector are the same and every field of the served proof equals that
// record's field: never by a label, a port or a generation alone. A record
// whose label is unknown therefore carries no name, and a name on a record of
// an earlier observation stays on dated evidence: freshness is the snapshot's.
// A name that is not matched keeps its place: heldBy on a target is the ID of
// the saved name whose place that record is reported at, so the record takes
// no second name and only that name may be given to it.
//
// The settings of a process entry are attached per target, not through the
// proof on the saved name: a process of this page's snapshot takes an entry
// only when a descriptor carries that entry's nameId, has the process's ID and
// proves the process's own executable path and directory. A process whose
// descriptor is missing, cut or different takes nothing and keeps its
// reported title, so every doubt fails toward the observation. The same holds
// for a saved hidden choice, which is a setting of the entry: it reaches a
// process only with the entry, so a process this page could not confirm is
// never hidden by it. program(id) is that descriptor's identity for one
// process with the number of listed processes it covers; covered(nameId) lists
// the processes one entry is applied to; coverage says what qualifies such a
// number.
//
// status is loading, failed, unavailable, read-only or ready; editable says
// that edits may be offered at all. target(kind, id) describes a record for
// naming and is null when the service lists none; proof(kind, id) is the
// record's own identity as one comparable text. rows are the saved names for
// the manager, and targets the records a name may be given to.
export function projectNames(held, snapshot, context) {
  const view = held?.view ?? null;
  if (!view || !snapshot) return without(held?.problem ? "failed" : "loading", held?.problem ?? null);
  if (view.hostId !== snapshot.host.id || view.mode !== snapshot.mode) return without("failed", "identity");
  if (view.resolvedAgainst.collectorInstance !== snapshot.collectorInstance) return without("failed", "collector");
  if (!view.available) return { ...without("unavailable", held.problem ?? null), reason: view.reason, persistent: view.persistent };

  const own = {
    scheduled: new Map(snapshot.launchdDefinitions.map(record => [record.id, record])),
    route: new Map(snapshot.exposures.map(record => [record.id, record])),
    process: new Map(snapshot.processes.map(record => [record.id, record]))
  };
  const definitions = snapshot.sources.find(source => source.id === "launchd-definitions");
  const fresh = {
    scheduled: record => definitionCurrent(record, definitions, context),
    route: record => routeCurrent(record, snapshot, context),
    process: record => processCurrent(record, snapshot, context)
  };
  const verified = (kind, proof) => {
    const record = own[kind].get(proof.id);
    return record !== undefined && MATCHERS[kind](proof, record);
  };
  const entries = { scheduled: new Map(), route: new Map(), process: new Map() };
  const byName = new Map();
  // The records now reported at the place of a name that is not matched; a matched name lists none.
  const places = { scheduled: new Map(), route: new Map(), process: new Map() };
  for (const row of view.names) {
    const shown = row.record !== null && verified(row.kind, row.record);
    if (shown && row.kind !== "process") entries[row.kind].set(row.record.id, row);
    byName.set(row.nameId, { row, shown });
    for (const id of row.candidateIds) if (!places[row.kind].has(id)) places[row.kind].set(id, row.nameId);
  }
  // A record ID two descriptors share is ambiguous, whatever each says.
  const described = { scheduled: new Map(), route: new Map(), process: new Map() };
  const repeated = { scheduled: new Set(), route: new Set(), process: new Set() };
  for (const target of view.targets) {
    if (described[target.kind].has(target.recordId)) repeated[target.kind].add(target.recordId);
    described[target.kind].set(target.recordId, target);
  }
  const describe = target => {
    if (repeated[target.kind].has(target.recordId)) return { kind: target.kind, recordId: target.recordId, nameable: false, reason: "ambiguous", verified: false, current: false, key: null, binding: null, nameId: null, heldBy: null, record: null };
    const proven = target.nameable && verified(target.kind, target.record);
    return {
      kind: target.kind, recordId: target.recordId, nameable: target.nameable, reason: target.reason, verified: proven,
      // Current needs the service's judgement and this page's own: a record of an earlier observation is no target.
      current: proven && target.current && fresh[target.kind](own[target.kind].get(target.recordId)),
      key: proven ? target.key : null, binding: proven ? target.binding : null, nameId: proven ? target.nameId : null,
      heldBy: places[target.kind].get(target.recordId) ?? null, record: proven ? target.record : null
    };
  };
  // The listed processes by the key and by the entry of their own proven descriptor: what a program's settings cover on this page.
  const listed = listedProcesses(snapshot);
  const byKey = new Map(), byEntry = new Map();
  // A listed process the envelope does not describe, or describes with a proof this page could not confirm, leaves the
  // coverage incomplete whatever the envelope's generation: a count is then a lower bound and is never worded as exact.
  let undescribed = false;
  for (const process of listed) {
    const target = described.process.get(process.id);
    if (target === undefined) { undescribed = true; continue; }
    const proven = describe(target);
    if (!proven.verified) {
      // Two descriptors for one record are ambiguous whatever each says, and the map keeps only the last of them.
      if (target.nameable || repeated.process.has(process.id)) undescribed = true;
      continue;
    }
    byKey.set(proven.key, (byKey.get(proven.key) ?? 0) + 1);
    if (proven.nameId === null) continue;
    entries.process.set(process.id, byName.get(proven.nameId).row);
    byEntry.set(proven.nameId, [...(byEntry.get(proven.nameId) ?? []), proven]);
  }
  const kindView = kind => ({
    get: id => entries[kind].get(id)?.name ?? null,
    entry: id => {
      const row = entries[kind].get(id);
      return row ? { nameId: row.nameId, name: row.name, note: row.note, hidden: row.hidden, revision: row.revision } : null;
    }
  });
  const problem = held.problem ?? null;
  const writable = view.reason === null;
  const native = snapshot.sources.find(source => source.id === "native");
  return {
    status: writable ? "ready" : "read-only", problem, reason: view.reason, persistent: view.persistent,
    // A view that was not refreshed, or a snapshot that is no longer received, confirms nothing an edit could rest on.
    editable: writable && problem === null && !context.uncertain,
    truncated: view.targetsTruncated, revision: view.revision,
    scheduled: kindView("scheduled"), route: kindView("route"), process: kindView("process"),
    // The first row of the count table that applies decides the sentence: a native source that is not fresh, or not ok
    // and complete; a held envelope after a failed refresh; cut descriptors; an envelope resolved against an earlier
    // snapshot, or a listed process it does not describe or describes with a proof this page could not confirm.
    coverage: {
      stale: native.availability !== "ok" || !native.complete || effectiveFreshness(native, context) !== "fresh",
      held: problem !== null, truncated: view.targetsTruncated,
      behind: view.resolvedAgainst.generation < snapshot.generation || undescribed
    },
    proof(kind, id) {
      const record = own[kind].get(id);
      if (!record) return null;
      const values = PROOF_FIELDS[kind].map(name => record[name]);
      // A definition without a known filename and label has no identity a name could be bound to, and neither has a
      // process without a reported executable path and directory.
      return kind !== "route" && values.some(value => value === null) ? null : JSON.stringify(values);
    },
    target(kind, id) {
      const target = described[kind].get(id);
      return target ? describe(target) : null;
    },
    // The program of one listed process as its own proven descriptor states it, or null: the executable path and the
    // directory, the number of listed processes that descriptor's key covers, and the entry that is applied to it.
    program(id) {
      const target = described.process.get(id);
      const proven = target && listed.some(process => process.id === id) ? describe(target) : null;
      if (!proven?.verified) return null;
      return { executablePath: proven.record.executablePath, cwd: proven.record.cwd, count: byKey.get(proven.key), nameId: proven.nameId };
    },
    // The IDs of the listed processes one process entry is applied to on this page, in snapshot order.
    covered(nameId) {
      return (byEntry.get(nameId) ?? []).map(target => target.recordId);
    },
    rows: view.names.map(row => {
      // For a process entry the page states the pair of a process it confirmed through that process's own descriptor.
      const covered = row.kind === "process" ? byEntry.get(row.nameId) ?? [] : null;
      return {
        nameId: row.nameId, kind: row.kind, name: row.name, note: row.note, hidden: row.hidden, revision: row.revision, savedAt: row.savedAt,
        resolution: row.resolution, evidence: row.evidence,
        // The identity a row states is the proof this page could confirm on its own snapshot, and nothing else.
        record: covered ? covered[0]?.record ?? null : byName.get(row.nameId).shown ? row.record : null,
        covered: covered ? covered.length : null,
        candidates: row.candidateIds.map(id => described[row.kind].get(id)).filter(Boolean).map(describe)
      };
    }),
    targets: view.targets.map(describe).filter(target => target.nameable && target.verified)
  };
}

// The records a saved name may be moved to: current, confirmed on this page's
// snapshot, of the name's kind, not named and not at the place of another
// name. owned counts the records left out because another name has them: a
// name never replaces another. held counts those left out because they are
// reported at the place of another name that is not matched: the service
// gives such a record to that name alone.
//
// A process entry is moved to a program, not to one process: the processes of
// one program share a key, so each unnamed program is offered once, through
// its first process, and a program another entry names is counted once.
export function reassociationTargets(names, row) {
  const seen = new Set();
  // The first process of each program stands for it.
  const once = target => row.kind !== "process" || (!seen.has(`${target.nameId === null}/${target.key}`) && Boolean(seen.add(`${target.nameId === null}/${target.key}`)));
  const candidates = names.targets.filter(target => target.kind === row.kind && target.current && target.nameId !== row.nameId).filter(once);
  const unnamed = candidates.filter(target => target.nameId === null);
  const free = unnamed.filter(target => target.heldBy === null || target.heldBy === row.nameId);
  const first = new Set(row.candidates.map(candidate => candidate.recordId));
  // The records at the name's own place come first.
  return {
    targets: [...free.filter(target => first.has(target.recordId)), ...free.filter(target => !first.has(target.recordId))],
    owned: candidates.filter(target => target.nameId !== null).length,
    held: unnamed.length - free.length
  };
}

// The revision and the saved settings an open form rests on: the name and, for
// a process entry, the note and the hidden choice. An entry of another kind
// has neither, so its form compares the name alone.
const trimmed = value => string(value) ? value.trim() : "";
const settingsOf = entry => ({ name: entry?.name ?? "", note: entry?.note ?? "", hidden: entry?.hidden === true });
const sameSettings = (a, b) => a.name === b.name && a.note === b.note && a.hidden === b.hidden;
export function openNameForm(entry) {
  return { nameId: entry?.nameId ?? null, revision: entry?.revision ?? 0, base: settingsOf(entry) };
}
// One step of an open form against the saved settings the service reports now
// (entry, or null for none) and what its fields hold: draft is { name, note,
// hidden } with note and hidden left out by a form that has no such field, or
// null for a panel without a field. Every setting is compared, never one text
// alone. A form whose fields hold the saved settings follows the service: its
// revision and base are taken, and value holds what the fields must show when
// they changed. A form with an unsaved draft in either field keeps the revision it
// was opened on, so its next edit cannot silently replace newer settings:
// diverged says the saved settings changed or went meanwhile, and the draft is
// never touched.
export function settleNameForm(form, entry, draft) {
  const now = openNameForm(entry);
  if (form.nameId === now.nameId && form.revision === now.revision) return { form, value: null, diverged: false };
  const text = { name: trimmed(draft?.name), note: trimmed(draft?.note), hidden: draft?.hidden === true };
  if (sameSettings(text, now.base)) return { form: now, value: null, diverged: false };
  if (sameSettings(text, form.base)) return { form: now, value: now.base, diverged: false };
  return { form, value: null, diverged: true };
}
