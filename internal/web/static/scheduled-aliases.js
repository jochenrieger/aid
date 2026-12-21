// Scheduled definitions as saved names see them. A name belongs to the
// dashboard's service (names-model.js projects it); this module only says
// which fields of a definition a name is proven by, how that identity reads
// and why a file cannot be named. No DOM, transport, storage or host access.
import { safe } from "./model.js";

// The fields of the proof the service serves for a named or nameable
// definition, under the names the snapshot gives them. Device and inode
// numbers, the collector instance and the boot are no part of it.
export const SCHEDULED_PROOF_FIELDS = Object.freeze(["id", "fileName", "label"]);

// True when the definition of this page's snapshot is exactly the record the
// proof describes. A file whose label is unknown or unparsed never matches: a
// proof always carries a declared label, and an unknown one is not assumed.
export function scheduledProofMatches(proof, definition) {
  return SCHEDULED_PROOF_FIELDS.every(field => typeof proof[field] === "string" && definition[field] === proof[field]);
}

// The reported identity of a definition a name is given to: the declared
// label with its file. Two files that declare one label stay two records,
// told apart by their filenames. Both strings are escaped for display.
export function scheduledIdentity(proof) {
  return { title: safe(proof.label), detail: `Job file ${safe(proof.fileName)}` };
}

// Why the service offers no name for a file, by its reason.
export const SCHEDULED_TARGET_REASONS = Object.freeze({
  unrepresentable: "its filename or job label is too long to be named",
  "unsupported-source": "it is not in your ~/Library/LaunchAgents folder",
  "file-name-unknown": "its filename is unknown",
  "not-parsed": "the file is not a readable job file",
  "label-unknown": "it has no readable label",
  ambiguous: "more than one entry is reported for this file"
});
