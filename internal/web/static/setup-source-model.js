// Fixed source forms mirror the embedded schemas in internal/catalogue/internal/schema.
// These are explicit user proposals, never observations or inferred defaults.
import { exact, id, providerReady, setupOutcome, validRelativePath, validText } from "./setup-model.js";
import { WorkDataError } from "./work-model.js";
export const PROJECT_CHOICES = Object.freeze({
  kind: ["client-website", "client-app", "internal-tool", "internal-website", "oss-extension", "personal", "campaign", "infra"],
  org: ["connecta", "jr"], hosting: ["github", "gitlab", "bitbucket", "local"],
  phase: ["idea", "setup", "build", "launch", "maintain", "sunset", "archived"],
  cadence: ["daily", "weekly", "monthly", "dormant-ok"], importance: ["high", "normal", "low"]
});
export const FLEET_CHOICES = Object.freeze({ classification: ["project", "reference"], development_state: ["active", "maintenance", "paused", "retired"], work_context: ["customer", "agency_internal", "personal", "mixed", "unknown"] });
export const sourceReady = (setup, runtime) => providerReady(setup, runtime) && runtime.registrationConfirmed === true && runtime.producerId !== null && Boolean(runtime.registrationDigest);
export const sourceTargets = body => [body.project && "PROJECT.yml", body.fleet && "fleet.yml"].filter(Boolean);
const text = value => typeof value === "string" && new TextEncoder().encode(value).length <= 65536 && !/[\p{Cc}\p{Cf}\uFFFD\uD800-\uDFFF]/u.test(value);
export function validSourceRequest(body) {
  return exact(body, ["rootId", "candidateId", "project", "fleet"]) && id(body.rootId, "rt") && id(body.candidateId, "cd") && sourceTargets(body).length > 0
    && (body.project === null || exact(body.project, ["schema", "name", ...Object.keys(PROJECT_CHOICES), "entry"])
      && body.project.schema === "cag-project/2" && validText(body.project.name, 65536) && validRelativePath(body.project.entry)
      && Object.entries(PROJECT_CHOICES).every(([key, choices]) => choices.includes(body.project[key])))
    && (body.fleet === null || exact(body.fleet, Object.keys(FLEET_CHOICES).filter(k => k !== "work_context").concat("note", "work_context"))
      && text(body.fleet.note) && FLEET_CHOICES.classification.includes(body.fleet.classification) && FLEET_CHOICES.development_state.includes(body.fleet.development_state)
      && (body.fleet.work_context === null || FLEET_CHOICES.work_context.includes(body.fleet.work_context)))
    && new TextEncoder().encode(JSON.stringify(body)).length <= 65536;
}
const fail = () => { throw new WorkDataError("invalid"); };
const targets = ["PROJECT.yml", "fleet.yml"];
const orderedTargets = files => files.length > 0 && files.length <= 2 && files.every((f, i) => targets.includes(f?.target) && (i === 0 || targets.indexOf(files[i - 1].target) < targets.indexOf(f.target)));
export function validateSourcePreview(value) {
  if (!exact(value, ["previewId", "expiresAt", "applyAllowed", "files", "refusals"]) || !id(value.previewId, "pv")
    || typeof value.expiresAt !== "string" || !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(value.expiresAt) || (!Number.isFinite(Date.parse(value.expiresAt)) || new Date(value.expiresAt).toISOString().slice(0, 19) !== value.expiresAt.slice(0, 19))
    || typeof value.applyAllowed !== "boolean" || !Array.isArray(value.files) || !orderedTargets(value.files)
    || !value.files.every(f => exact(f, ["target", "relativePath", "digestBefore", "patch"]) && typeof f.relativePath === "string"
      && (f.target === "fleet.yml" ? f.relativePath === "fleet.yml" : f.relativePath.endsWith("/PROJECT.yml") && validRelativePath(f.relativePath.slice(0, -12)) && f.relativePath.split("/").every(p => validText(p, 255)))
      && (f.digestBefore === null || typeof f.digestBefore === "string" && /^[a-f0-9]{64}$/.test(f.digestBefore)) && typeof f.patch === "string")
    || !Array.isArray(value.refusals) || value.refusals.length !== 0) fail();
  return value;
}
const reasons = ["write-failed", "mode-failed", "sync-failed", "publish-failed", "durability-uncertain", "preview-drift", "earlier-file-failed"];
export function validateSourceApply(value) {
  if (!exact(value, ["results", "refreshed"]) || value.refreshed !== false || !Array.isArray(value.results) || !orderedTargets(value.results)
    || !value.results.every(r => exact(r, ["target", "outcome", "reason", "visible"]) && typeof r.visible === "boolean"
      && (r.outcome === "applied" ? r.reason === null : ["refused", "failed"].includes(r.outcome) && reasons.includes(r.reason))
      && (r.outcome !== "refused" || !r.visible) && (r.reason !== "durability-uncertain" || r.outcome === "failed" && r.visible))) fail();
  return value;
}
export const confirmsSourceTargets = (answer, expected, member) => answer[member].length === expected.length && answer[member].every((f, i) => f.target === expected[i]);
export function sourceOutcome(status, code) {
  if (status === 409 && code === "preview-drift") return "drift";
  if (status === 410 && code === "preview-expired") return "expired";
  if (status === 422 && ["fields-invalid", "source-unpatchable", "source-unsafe", "source-owner", "external-owner", "root-unknown", "root-changed", "candidate-unknown"].includes(code)) return "refused";
  if (status === 503 && ["source-unavailable", "setup-unavailable", "preview-capacity"].includes(code)) return "unavailable";
  return [400, 403, 405, 413, 415].includes(status) ? setupOutcome(status, code) : "unknown";
}
export function sourceResultText(r) {
  const publication = r.visible ? "Replacement bytes were published; they may have changed since." : r.outcome === "applied" ? "No replacement was needed." : "No replacement was published for this file.";
  return `${r.target}: ${r.outcome}${r.reason ? ` (${r.reason})` : ""}. ${publication}${r.reason === "durability-uncertain" ? " Durability is unknown." : ""}`;
}
