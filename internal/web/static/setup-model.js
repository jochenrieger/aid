// Typed private setup answers. No filesystem, storage or control authority.
import { PREFERENCE_REASONS, WorkDataError } from "./work-model.js";
export const walkthroughSteps = [
  { id: "folder", label: "Project folder", heading: "Where do you keep your projects?" },
  { id: "summary", label: "What AID found", heading: "What AID found" }
];

export function resumeWalkthrough(root, savedStep) {
  if (root?.identity !== "matched") return 0;
  // A step saved by an earlier version is past the folder choice.
  return savedStep === "folder" ? 0 : 1;
}

export const object = value => Boolean(value) && typeof value === "object" && !Array.isArray(value);
export const exact = (value, keys) => object(value) && Object.keys(value).length === keys.length && keys.every(key => Object.hasOwn(value, key));
export const id = (value, prefix) => typeof value === "string" && new RegExp(`^${prefix}_[A-Za-z0-9_-]{21}[AQgw]$`).test(value);
const string = value => typeof value === "string";
const nullable = (value, test) => value === null || test(value);
const unique = values => new Set(values).size === values.length;
const bytes = value => new TextEncoder().encode(value).length;
// Do not normalize Unicode or approximate Go's case folding. The server judges duplicates.
export const trimText = value => value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "");
export function validText(value, limit) {
  return string(value) && value.length > 0 && bytes(value) <= limit && trimText(value) === value && !/[\p{Cc}\p{Cf}\uFFFD\uD800-\uDFFF]/u.test(value);
}
export const optionalText = value => trimText(value) || null;
const states = ["resolved", "unresolved", "retired"];
const reasons = ["producer-replaced", "record-absent", "project-id-changed", "path-missing", "identity-changed", "unchecked"];
const modes = ["none", "external", "bundled"];
const refuse = () => { throw new WorkDataError("invalid"); };
function envelope(value, schema, member, extras) {
  if (!object(value) || value.schema !== schema) throw new WorkDataError("schema");
  if (!exact(value, ["schema", "available", "persistent", "reason", "revision", member, ...extras]) || typeof value.available !== "boolean" || typeof value.persistent !== "boolean" || !Number.isSafeInteger(value.revision) || value.revision < 0) refuse();
  if (!value.available) {
    if (value.revision !== 0 || value[member] !== null || !PREFERENCE_REASONS.includes(value.reason)) refuse();
  } else if (value[member] === null || !(value.reason === null || value.reason === "durability-uncertain")) refuse();
}
const validRoot = r => exact(r, ["rootId", "path", "identity"]) && id(r.rootId, "rt") && string(r.path) && ["matched", "changed", "missing", "unchecked"].includes(r.identity);
const validExplicitFolder = f => exact(f, ["rootId", "relativePath", "path"]) && id(f.rootId, "rt") && validRelativePath(f.relativePath) && string(f.path);
function validWorkspace(w) {
  if (!object(w)) return false;
  const keys = Object.keys(w);
  const allowed = new Set(["title", "root", "roots", "explicitFolders", "suggestedRoots"]);
  if (!Object.hasOwn(w, "title") || !Object.hasOwn(w, "root") || keys.some(k => !allowed.has(k))) return false;
  if (!nullable(w.title, v => validText(v, 160)) || !nullable(w.root, validRoot)) return false;
  if (Object.hasOwn(w, "suggestedRoots") && (!Array.isArray(w.suggestedRoots) || w.suggestedRoots.length > 6 || !unique(w.suggestedRoots) || !w.suggestedRoots.every(path => string(path) && path.length > 0))) return false;
  if (Object.hasOwn(w, "roots") && (!Array.isArray(w.roots) || w.roots.length > 16 || !unique(w.roots.map(r => r?.rootId)) || !w.roots.every(validRoot))) return false;
  if (Object.hasOwn(w, "explicitFolders") && (!Array.isArray(w.explicitFolders) || w.explicitFolders.length > 512 || !unique(w.explicitFolders.map(f => f?.path)) || !w.explicitFolders.every(validExplicitFolder))) return false;
  return true;
}
export function workspaceRoots(workspace) {
  if (!workspace) return [];
  if (Array.isArray(workspace.roots) && workspace.roots.length > 0) return workspace.roots;
  return workspace.root ? [workspace.root] : [];
}
export function validateSetup(value, extras = []) {
  envelope(value, "aid.setup/1", "setup", extras);
  if (!value.available) return value;
  const s = value.setup;
  if (!exact(s, ["workspace", "provider", "bindings", "progress"]) || !validWorkspace(s.workspace)
    || !exact(s.provider, ["desired", "applied", "state"]) || !["in-sync", "apply-pending", "none-staged"].includes(s.provider.state)) refuse();
  const { desired: d, applied: a } = s.provider;
  if (!nullable(d, p => exact(p, ["producerId", "mode", "catalogueDirectory", "rootId"]) && modes.includes(p.mode)
    && (p.mode === "none" ? p.producerId === null : id(p.producerId, "pr")) && (p.mode === "external" ? string(p.catalogueDirectory) : p.catalogueDirectory === null)
    && (p.mode === "bundled" ? id(p.rootId, "rt") : p.rootId === null))
    || !exact(a, ["mode", "catalogueDirectory", "workspaceRoot"]) || !modes.includes(a.mode) || (a.mode !== "none" ? !string(a.catalogueDirectory) : a.catalogueDirectory !== null)
    || (a.mode === "bundled" ? !string(a.workspaceRoot) : a.workspaceRoot !== null)) refuse();
  if (!Array.isArray(s.bindings) || s.bindings.length > 2048 || !unique(s.bindings.map(b => b?.bindingId)) || !s.bindings.every(b => (exact(b, ["bindingId", "recordKey", "projectId", "path", "state", "reason"]) || exact(b, ["bindingId", "recordKey", "projectId", "path", "state", "reason", "main"]) && typeof b.main === "boolean")
    && id(b.bindingId, "bd") && string(b.recordKey) && nullable(b.projectId, string) && string(b.path) && states.includes(b.state) && (b.state === "unresolved" ? reasons.includes(b.reason) : b.reason === null))
    || !exact(s.progress, ["lastStep"]) || !["prerequisites", "install", "login", "workspace", "projects", "done"].includes(s.progress.lastStep)) refuse();
  return value;
}
export function validOrganization(o) {
  return exact(o, ["namespaces", "assignments", "legacyMigration"]) && ["available", "completed", "dismissed", "not-applicable"].includes(o.legacyMigration)
    && Array.isArray(o.namespaces) && o.namespaces.length <= 64 && unique(o.namespaces.map(n => n?.id))
    && o.namespaces.every(n => exact(n, ["id", "label"]) && id(n.id, "ns") && validText(n.label, 80))
    && Array.isArray(o.assignments) && o.assignments.length <= 2048 && unique(o.assignments.map(a => a?.bindingId))
    && o.assignments.every(a => exact(a, ["bindingId", "namespaceId", "displayName"]) && id(a.bindingId, "bd") && (a.namespaceId === null || o.namespaces.some(n => n.id === a.namespaceId)) && nullable(a.displayName, v => validText(v, 160)));
}
export function validateOrganization(value, extras = []) {
  envelope(value, "aid.work-organization/1", "organization", ["bindings", ...extras]);
  if (value.available && !validOrganization(value.organization)) refuse();
  if (!Array.isArray(value.bindings) || value.bindings.length > 2048 || !unique(value.bindings.map(b => b?.bindingId)) || !value.bindings.every(b => exact(b, ["bindingId", "recordKey", "projectId", "state"]) && id(b.bindingId, "bd") && string(b.recordKey) && nullable(b.projectId, string) && states.includes(b.state))) refuse();
  if (value.available && value.organization.assignments.some(a => !value.bindings.some(b => b.bindingId === a.bindingId))) refuse();
  return value;
}
export const editable = envelope => Boolean(envelope?.available && envelope.reason === null);
export function externalReady(envelope) {
  const s = envelope?.setup, p = s?.provider;
  return Boolean(editable(envelope) && s.workspace.root?.identity === "matched" && p.state === "in-sync" && p.desired?.mode === "external" && p.applied.mode === "external" && p.desired.catalogueDirectory === p.applied.catalogueDirectory);
}
export function providerReady(envelope, runtime) {
  const s = envelope?.setup, p = s?.provider, r = s?.workspace.root;
  if (externalReady(envelope)) {
    if (runtime?.mode !== "external" || !runtime.catalogueContext || runtime.workerOwned !== false) return false;
    // Selector-free legacy external has current directory proof but does not
    // claim confirmation of an immutable provider registration.
    if (runtime.producerId === null) return runtime.registrationDigest === null && runtime.registrationConfirmed === false;
    return runtime.producerId === p.desired.producerId && Boolean(runtime.registrationDigest) && runtime.registrationConfirmed === true;
  }
  return Boolean(editable(envelope) && r?.identity === "matched" && p.state === "in-sync" && p.desired?.mode === "bundled"
    && p.desired.rootId === r.rootId && p.applied.mode === "bundled" && p.applied.workspaceRoot === r.path
    && runtime?.mode === "bundled" && runtime.producerId === p.desired.producerId && runtime.registrationConfirmed && runtime.workerOwned);
}
export function validateRuntime(value) {
  const digest = v => nullable(v, s => string(s) && /^[a-f0-9]{64}$/.test(s));
  if (!exact(value, ["schema", "mode", "producerId", "registrationDigest", "catalogueContext", "registrationConfirmed", "workerOwned"])
    || value.schema !== "aid.setup-runtime/1" || !modes.includes(value.mode) || !nullable(value.producerId, v => id(v, "pr"))
    || !digest(value.registrationDigest) || !digest(value.catalogueContext) || typeof value.registrationConfirmed !== "boolean" || typeof value.workerOwned !== "boolean"
    || (value.producerId === null) !== (value.registrationDigest === null) || value.registrationConfirmed && value.catalogueContext === null
    || value.mode === "none" && (value.producerId !== null || value.workerOwned)
    || value.mode === "external" && (value.workerOwned || value.registrationConfirmed && value.producerId === null)
    || value.mode === "bundled" && (value.producerId === null || value.workerOwned && !value.registrationConfirmed)) refuse();
  return value;
}
const candidateReasons = ["symlink", "not-directory", "not-owned", "mount-point", "unreadable", "missing"];
export function validateEntry(value) {
  if (!exact(value, ["candidateId", "display", "markers", "record"]) || !id(value.candidateId, "cd") || !string(value.display)
    || !Array.isArray(value.markers) || value.markers.length > 2 || !unique(value.markers) || !value.markers.every(m => ["git", "project-yml"].includes(m))
    || !nullable(value.record, r => exact(r, ["recordKey", "projectId"]) && string(r.recordKey) && r.recordKey.length > 0 && nullable(r.projectId, string))) refuse();
  return value;
}
export function validateListing(value) {
  if (!exact(value, ["rootId", "parent", "entries", "omitted", "truncated", "incomplete", "nextCursor"]) || !id(value.rootId, "rt")
    || !nullable(value.parent, v => id(v, "cd")) || !Array.isArray(value.entries) || value.entries.length > 200 || !unique(value.entries.map(e => e?.candidateId))
    || !object(value.omitted) || !Object.entries(value.omitted).every(([k, v]) => candidateReasons.includes(k) && Number.isSafeInteger(v) && v > 0)
    || typeof value.truncated !== "boolean" || typeof value.incomplete !== "boolean" || !nullable(value.nextCursor, v => string(v) && v.length > 0)) refuse();
  value.entries.forEach(validateEntry); return value;
}
export function validateSearchEntry(value) {
  if (!exact(value, ["rootId", "relativePath", "display", "markers", "explicit", "registered", "record"]) || !id(value.rootId, "rt") || !validRelativePath(value.relativePath) || !string(value.display)
    || !Array.isArray(value.markers) || value.markers.length > 2 || !unique(value.markers) || !value.markers.every(m => ["git", "project-yml"].includes(m))
    || typeof value.explicit !== "boolean" || typeof value.registered !== "boolean"
    || !nullable(value.record, r => exact(r, ["recordKey", "projectId"]) && string(r.recordKey) && r.recordKey.length > 0 && nullable(r.projectId, string))) refuse();
  return value;
}
export function validateSearchResult(value) {
  if (!exact(value, ["rootId", "query", "entries", "truncated"]) || !id(value.rootId, "rt") || !string(value.query)
    || !Array.isArray(value.entries) || value.entries.length > 100 || typeof value.truncated !== "boolean") refuse();
  value.entries.forEach(validateSearchEntry);
  return value;
}
export const validRelativePath = value => string(value) && bytes(value) <= 1024 && !value.includes("\u0000") && value.split("/").length <= 16 && value.split("/").every(p => p && p !== "." && p !== "..");
export function validateSurvey(value, path) {
  if (!exact(value, ["path", "repositories", "partial"]) || value.path !== path || !Number.isSafeInteger(value.repositories) || value.repositories < 0 || typeof value.partial !== "boolean") refuse();
  return value;
}
// Only the server knows the current UID's home. It expands the supported
// shorthand; keep its canonical result visible for the attached operator review.
const stagedDirectoryMatches = (requested, actual) => requested === actual || string(actual) && actual.startsWith("/")
  && (requested === "~" || requested.startsWith("~/") && actual.endsWith(requested.slice(1)));
export const SETUP_OPERATIONS = Object.freeze({
  validateRoot: ["/api/v1/setup/root/validate", null, ["path"]],
  registerRoot: ["/api/v1/setup/root/register", "setup", ["ifRevision", "path", "confirmCanonicalPath", "replaceRootId"]],
  addRoot: ["/api/v1/setup/root/add", "setup", ["ifRevision", "path", "confirmCanonicalPath"]],
  removeRoot: ["/api/v1/setup/root/remove", "setup", ["ifRevision", "rootId"]],
  saveWorkspace: ["/api/v1/setup/workspace/save", "setup", ["ifRevision", "title"]],
  stageExternal: ["/api/v1/setup/provider/stage", "setup", ["ifRevision", "mode", "catalogueDirectory"]],
  stageProvider: ["/api/v1/setup/provider/stage", "setup", ["ifRevision", "mode", "catalogueDirectory"]],
  listDirectory: ["/api/v1/setup/directory/list", null, ["rootId", "parent", "cursor"]],
  resolveDirectory: ["/api/v1/setup/directory/resolve", null, ["rootId", "relativePath"]],
  searchDirectory: ["/api/v1/setup/directory/search", null, ["rootId", "query"]],
  addExplicitFolder: ["/api/v1/setup/folders/add", "setup", ["ifRevision", "rootId", "relativePath"]],
  removeExplicitFolder: ["/api/v1/setup/folders/remove", "setup", ["ifRevision", "rootId", "relativePath"]],
  registerCheckouts: ["/api/v1/setup/checkouts/register", "setup", ["ifRevision", "rootId", "candidateIds"]],
  registerAllCheckouts: ["/api/v1/setup/checkouts/register-all", "setup", ["ifRevision"]],
  registerRecords: ["/api/v1/setup/checkouts/register-records", "setup", ["ifRevision", "rootId", "recordKeys"]],
  selectMain: ["/api/v1/setup/checkouts/main", "setup", ["ifRevision", "bindingId"]],
  saveOrganization: ["/api/v1/work/organization/save", "organization", ["ifRevision", "organization"]],
  createNamespace: ["/api/v1/work/organization/namespaces/create", "organization", ["ifRevision", "label", "afterId"]],
  migrateOrganization: ["/api/v1/work/organization/migrate", "organization", ["ifRevision", "namespaces", "bindingIds"]]
});
export function validateOperationAnswer(operation, value) {
  if (operation === "listDirectory") return validateListing(value);
  if (operation === "resolveDirectory") return validateEntry(value);
  if (operation === "searchDirectory") return validateSearchResult(value);
  if (operation === "validateRoot") {
    if (!(exact(value, ["canonicalPath", "verdict"]) && value.verdict === "ok" && string(value.canonicalPath)) && !(exact(value, ["canonicalPath", "verdict", "reason"]) && value.verdict === "refused" && nullable(value.canonicalPath, string) && string(value.reason))) refuse();
    return value;
  }
  if (operation === "registerRecords" || operation === "registerCheckouts" || operation === "registerAllCheckouts") {
    validateSetup(value, ["registered", "skipped"]);
    const key = operation === "registerCheckouts" ? "candidateId" : "recordKey";
    if (!Array.isArray(value.registered) || !unique(value.registered) || !value.registered.every(v => id(v, "bd") && value.setup?.bindings.some(b => b.bindingId === v)) || !Array.isArray(value.skipped) || !unique(value.skipped.map(s => s?.[key])) || !value.skipped.every(s => exact(s, [key, "reason"]) && (key === "candidateId" ? id(s[key], "cd") : string(s[key])) && ["record-absent", "record-ambiguous", "already-bound", "candidate-unknown", ...(key === "recordKey" ? ["outside-root"] : [])].includes(s.reason))) refuse();
  } else if (operation === "createNamespace") {
    validateOrganization(value, ["created"]);
    if (!id(value.created, "ns") || !value.organization?.namespaces.some(n => n.id === value.created)) refuse();
  } else if (operation === "migrateOrganization") {
    validateOrganization(value, ["created", "skipped"]);
    if (!Array.isArray(value.created) || !value.created.every(n => exact(n, ["collection", "namespaceId"]) && ["customers", "internal", "personal", "friends"].includes(n.collection) && id(n.namespaceId, "ns")) || !Array.isArray(value.skipped) || !value.skipped.every(s => exact(s, ["bindingId", "reason"]) && id(s.bindingId, "bd") && ["unresolved", "collection-unmapped", "already-assigned"].includes(s.reason))) refuse();
  } else if (SETUP_OPERATIONS[operation]?.[1] === "setup") validateSetup(value);
  else validateOrganization(value);
  return value;
}
// A valid envelope alone is not confirmation of the particular write sent.
export function confirmsOperation(operation, body, value, candidates = []) {
  if (operation === "validateRoot") return true;
  if (operation === "listDirectory") return value.rootId === body.rootId && value.parent === body.parent;
  if (operation === "resolveDirectory") return true;
  if (operation === "searchDirectory") return value.rootId === body.rootId;
  const multiStep = ["registerRoot", "addRoot", "removeRoot", "addExplicitFolder", "removeExplicitFolder"].includes(operation);
  if (!editable(value) || value.revision < body.ifRevision || (!multiStep && value.revision > body.ifRevision + 1)) return false;
  if (operation === "saveWorkspace") return value.setup.workspace.title === body.title;
  if (operation === "registerRoot") return value.setup.workspace.root?.path === body.confirmCanonicalPath && value.setup.workspace.root.identity === "matched";
  if (operation === "addRoot") return workspaceRoots(value.setup.workspace).some(r => r.path === body.confirmCanonicalPath && r.identity === "matched");
  if (operation === "removeRoot") return !workspaceRoots(value.setup.workspace).some(r => r.rootId === body.rootId);
  if (operation === "addExplicitFolder") return (value.setup.workspace.explicitFolders ?? []).some(f => f.rootId === body.rootId && f.relativePath === body.relativePath);
  if (operation === "removeExplicitFolder") return !(value.setup.workspace.explicitFolders ?? []).some(f => f.rootId === body.rootId && f.relativePath === body.relativePath);
  if (operation === "registerAllCheckouts") return unique(value.registered) && value.registered.every(v => value.setup.bindings.some(b => b.bindingId === v));
  if (operation === "stageExternal") return value.setup.provider.desired?.mode === "external" && value.setup.provider.desired.catalogueDirectory === body.catalogueDirectory;
  if (operation === "stageProvider") return value.setup.provider.desired?.mode === body.mode && (body.mode === "external" ? stagedDirectoryMatches(body.catalogueDirectory, value.setup.provider.desired.catalogueDirectory) : value.setup.provider.desired.catalogueDirectory === null)
    && (body.mode !== "bundled" || value.setup.provider.desired.rootId === value.setup.workspace.root?.rootId);
  if (operation === "registerCheckouts") {
    const requested = candidates.filter(c => c.rootId === body.rootId && body.candidateIds.includes(c.candidateId));
    const skipped = value.skipped.map(s => s.candidateId), remaining = requested.filter(c => !skipped.includes(c.candidateId));
    const matchingRoot = workspaceRoots(value.setup.workspace).find(r => r.rootId === body.rootId && r.identity === "matched");
    return Boolean(matchingRoot) && unique(remaining.map(c => c.record?.recordKey)) && unique(body.candidateIds) && requested.length === body.candidateIds.length && skipped.every(v => body.candidateIds.includes(v))
      && value.registered.length + skipped.length === body.candidateIds.length && remaining.every(c => c.record && value.setup.bindings.some(b => value.registered.includes(b.bindingId) && b.state === "resolved" && b.recordKey === c.record.recordKey && b.projectId === c.record.projectId));
  }
  if (operation === "saveOrganization") {
    const a = value.organization, b = body.organization;
    const assignments = rows => rows.filter(r => r.namespaceId !== null || r.displayName !== null).map(r => `${r.bindingId}\n${r.namespaceId}\n${r.displayName}`).sort();
    return a.legacyMigration === b.legacyMigration && JSON.stringify(a.namespaces) === JSON.stringify(b.namespaces) && JSON.stringify(assignments(a.assignments)) === JSON.stringify(assignments(b.assignments));
  }
  if (operation === "createNamespace") return value.organization.namespaces.some(n => n.id === value.created && n.label === body.label);
  if (operation === "registerRecords") {
    const registered = value.setup.bindings.filter(b => value.registered.includes(b.bindingId));
    return unique(value.registered) && registered.every(b => body.recordKeys.includes(b.recordKey)) && value.skipped.every(s => body.recordKeys.includes(s.recordKey))
      && body.recordKeys.every(key => registered.some(b => b.recordKey === key) || value.skipped.some(s => s.recordKey === key));
  }
  if (operation === "selectMain") {
    const target = value.setup.bindings.find(b => b.bindingId === body.bindingId);
    return Boolean(target && target.state === "resolved" && target.main === true
      && (target.projectId === null || !value.setup.bindings.some(b => b.bindingId !== target.bindingId && b.projectId === target.projectId && b.main === true)));
  }
  if (operation === "migrateOrganization") return value.organization.legacyMigration === "completed" && value.created.length === body.namespaces.length
    && value.created.every(n => body.namespaces.some(p => p.collection === n.collection && value.organization.namespaces.some(s => s.id === n.namespaceId && s.label === p.label)))
    && value.skipped.every(s => body.bindingIds.includes(s.bindingId));
  return false;
}
const refusedCodes = new Set(["bad-request", "unexpected-host", "unexpected-origin", "origin-required", "method-not-allowed", "body-limit", "unsupported-media-type", "revision-limit", "root-refused", "confirmation-mismatch", "root-exists", "root-unknown", "root-changed", "root-limit", "root-overlap", "folder-exists", "folder-unknown", "folder-limit", "binding-limit", "title-invalid", "provider-invalid", "root-required", "catalogue-refused", "organization-invalid", "label-invalid", "label-duplicate", "namespace-limit", "assignment-limit", "binding-unknown", "binding-retired", "binding-not-retired", "binding-referenced", "already-bound", "record-absent", "namespace-unknown", "migration-unavailable", "candidate-unknown", "cursor-unknown", "path-invalid", "candidate-refused"]);
export function setupOutcome(status, code) {
  if (status === 409 && code === "revision-conflict") return "conflict";
  if (status === 503 && ["setup-unavailable", "setup-write-failed", "work-organization-unavailable", "work-organization-write-failed"].includes(code)) return "failed";
  if (refusedCodes.has(code) && ({400:["bad-request"],403:["unexpected-host", "unexpected-origin", "origin-required"],405:["method-not-allowed"],409:["revision-limit"],413:["body-limit"],415:["unsupported-media-type"]}[status]?.includes(code) || status === 422 && !["bad-request", "unexpected-host", "unexpected-origin", "origin-required", "method-not-allowed", "revision-limit", "body-limit", "unsupported-media-type"].includes(code))) return "refused";
  return "unknown";
}

// Plain words for the codes Work settings would otherwise show as they are. An unknown code keeps its own name.
const said = (words, code) => Object.hasOwn(words, code) ? words[code] : code;
export const sourceName = mode => said({ bundled: "found by AID", external: "from another program", none: "no project list" }, mode ?? "unknown");
export const rootWords = { matched: "Checked: this is the folder you chose.", changed: "This folder was replaced since you chose it. Remove it and add it again.", missing: "AID cannot find this folder.", unchecked: "AID has not checked this folder yet." };
export const bindingWords = {
  "producer-replaced": "The source of the project list changed", "record-absent": "No longer in the project list", "project-id-changed": "The project ID changed",
  "path-missing": "Folder not found", "identity-changed": "The folder was replaced", unchecked: "Not checked yet"
};
const SKIPS = {
  "record-absent": "not in the project list", "record-ambiguous": "listed more than once", "already-bound": "already added", "candidate-unknown": "selection out of date",
  "outside-root": "outside the workspace folder", unresolved: "not matched to a folder", "collection-unmapped": "collection not selected", "already-assigned": "already in a group"
};
const OMISSIONS = { symlink: "symbolic links", "not-directory": "files", "not-owned": "folders of other accounts", "mount-point": "other volumes", unreadable: "unreadable folders", missing: "folders that are gone" };
const counted = (counts, words) => Object.entries(counts).map(([code, count]) => `${count} ${said(words, code)}`).join(", ");
export const omittedWords = counts => counted(counts, OMISSIONS);
// Why folders or projects were skipped, as one sentence, or "" when none was.
export function skipReasons(skipped) {
  const counts = {};
  for (const { reason } of skipped) counts[reason] = (counts[reason] ?? 0) + 1;
  return skipped.length ? `Skipped: ${counted(counts, SKIPS)}.` : "";
}
export const storeWords = reason => said({
  disabled: "saving is turned off", "unsafe-file": "the file or its folder is not private to your account", unreadable: "it cannot be opened", oversize: "it is larger than AID reads",
  malformed: "it has an unexpected format", "foreign-host": "it belongs to another installation", "newer-version": "it was written by a newer AID"
}, reason);
