// Authored names envelopes for the processes of a fixture snapshot, in the
// service's shape, and their projection onto that snapshot. Nothing here comes
// from a host: every name, note, key and binding is synthetic.
import { projectNames, validateNames } from "../static/names-model.js";
import { stamp } from "./fixtures.mjs";

const NAME = number => number.toString(16).padStart(32, "0");
export const proofOf = process => ({ id: process.id, executablePath: process.executablePath, cwd: process.cwd });
const pairOf = record => `${record.executablePath}\n${record.cwd}`;

// The envelope the service would answer for data. Every confirmed listener
// owner with a readable executable path and directory gets a descriptor, and
// the processes of one program (the same executable and directory) share key,
// binding and entry. settings lists the saved entries: { of, name, note,
// hidden } gives those settings to the program of the process with ID of.
// extra overrides members of the envelope; a function may rework it instead.
export function namesEnvelope(data, settings = [], extra = {}) {
  const owners = new Set(data.listeners.map(listener => listener.processId).filter(id => id !== null));
  const described = data.processes.filter(process => process.identityAuthoritative === true && owners.has(process.id) && process.executablePath !== null && process.cwd !== null);
  // A program has the same key and binding in every envelope, as the service's keyed digests have: both depend on
  // the pair alone, never on which processes a snapshot lists or in which order.
  const digest = (record, lead) => {
    let hash = 0x811c9dc5;
    for (const character of pairOf(record)) hash = Math.imul(hash ^ character.codePointAt(0), 0x01000193) >>> 0;
    return lead + hash.toString(16).padStart(63, "0");
  };
  const names = settings.map((entry, index) => {
    const owner = data.processes.find(process => process.id === entry.of);
    // An entry whose program is not among the described processes is kept and is not present.
    const first = owner ? described.find(process => pairOf(process) === pairOf(owner)) : undefined;
    // An entry is numbered by its place in the list unless it says which entry it is: id gives its name ID and
    // revision the revision of the edit that last wrote it.
    return {
      nameId: NAME(entry.id ?? index + 1), kind: "process", name: entry.name ?? "", note: entry.note ?? "", hidden: entry.hidden === true, revision: entry.revision ?? index + 1, savedAt: stamp(0),
      resolution: first ? "matched" : "not-present", evidence: "current", record: first ? proofOf(first) : null, candidateIds: []
    };
  });
  const targets = described.map(process => ({
    kind: "process", recordId: process.id, nameable: true, reason: null, current: true, key: digest(process, "a"), binding: digest(process, "b"),
    nameId: names.find(row => row.record !== null && pairOf(row.record) === pairOf(process))?.nameId ?? null, record: proofOf(process)
  }));
  const envelope = {
    namesSchemaVersion: "2", hostId: data.host.id, mode: data.mode, available: true, reason: null, persistent: false, revision: Math.max(names.length, ...names.map(row => row.revision)),
    resolvedAgainst: { collectorInstance: data.collectorInstance, generation: data.generation }, names, targets, targetsTruncated: false
  };
  if (typeof extra === "function") extra(envelope);
  else Object.assign(envelope, extra);
  return envelope;
}

// The client's names state around an accepted envelope.
export const heldNames = (view, extra = {}) => ({ view, problem: null, pending: false, busy: false, receivedAt: stamp(0), ...extra });

// The names projection of a page that holds the envelope for data and shows
// shown, which is data unless the page's snapshot has moved on meanwhile.
export function savedNames(data, settings, context, { envelope = {}, held = {}, shown = data } = {}) {
  return projectNames(heldNames(validateNames(namesEnvelope(data, settings, envelope)), held), shown, context);
}
export const nameIdOf = number => NAME(number);
