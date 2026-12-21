// Pure transport and validation rules for Artifacts scan configuration
// (aid.artifacts-config/1). No browser state, credentials, or DOM access.

export const ARTIFACTS_CONFIG_SCHEMA = "aid.artifacts-config/1";
export const ARTIFACTS_CONFIG_LIMIT = 262144;

export const ARTIFACTS_ROOT_MODES = Object.freeze([
  "discover",
  "bundles",
  "shallow",
  "protected"
]);

export const ARTIFACTS_ROOT_MODE_LABELS = Object.freeze({
  discover: "Discover projects",
  bundles: "Folder of outputs",
  shallow: "Top level only",
  protected: "Protected (read-only)"
});

export const ARTIFACTS_HARNESS_ITEMS = Object.freeze([
  { id: "claude", label: "Claude Code", detail: "~/.claude/file-history and worktrees" },
  { id: "codex", label: "Codex", detail: "~/.codex/generated_images, visualizations, .tmp, worktrees" },
  { id: "cursor", label: "Cursor", detail: "~/.cursor/tmp and browser-logs" },
  { id: "gemini", label: "Gemini", detail: "~/.gemini/tmp and antigravity brain" },
  { id: "t3", label: "T3 Code", detail: "~/.t3/userdata artifacts, attachments, worktrees" },
  { id: "system-temp", label: "Shared temp (/tmp)", detail: "User-owned entries in /private/tmp" }
]);

const VALID_HARNESS_IDS = new Set(ARTIFACTS_HARNESS_ITEMS.map(item => item.id));
const VALID_ROOT_MODES = new Set(ARTIFACTS_ROOT_MODES);

const object = v => v !== null && typeof v === "object" && !Array.isArray(v);
const exact = (v, keys) => object(v) && Object.keys(v).length === keys.length && keys.every(k => Object.hasOwn(v, k));
const bool = v => typeof v === "boolean";
const str = v => typeof v === "string";
const boundedInt = (v, min, max) => Number.isSafeInteger(v) && v >= min && v <= max;
const boundedSeconds = v => typeof v === "number" && Number.isFinite(v) && v > 0 && v <= 3600;

export class ArtifactsConfigDataError extends Error {
  constructor(code) { super(code); this.code = code; }
}

export function defaultArtifactsConfig() {
  return {
    roots: [],
    exclude: [],
    harnesses: ARTIFACTS_HARNESS_ITEMS.map(item => item.id),
    limits: { maxFiles: 100000, maxSeconds: 90 }
  };
}

export function cloneArtifactsConfig(value) {
  return {
    roots: Array.isArray(value?.roots)
      ? value.roots.map(r => ({ path: String(r.path ?? ""), mode: String(r.mode ?? "discover"), maxDepth: Number(r.maxDepth ?? 7) }))
      : [],
    exclude: Array.isArray(value?.exclude) ? value.exclude.map(String) : [],
    harnesses: Array.isArray(value?.harnesses) ? value.harnesses.map(String) : [],
    limits: {
      maxFiles: Number(value?.limits?.maxFiles ?? 100000),
      maxSeconds: Number(value?.limits?.maxSeconds ?? 90)
    }
  };
}

export function sameArtifactsConfig(a, b) {
  if (!a || !b) return false;
  if (a.limits?.maxFiles !== b.limits?.maxFiles || a.limits?.maxSeconds !== b.limits?.maxSeconds) return false;
  if (!Array.isArray(a.roots) || !Array.isArray(b.roots) || a.roots.length !== b.roots.length) return false;
  for (let i = 0; i < a.roots.length; i++) {
    if (a.roots[i].path !== b.roots[i].path || a.roots[i].mode !== b.roots[i].mode || a.roots[i].maxDepth !== b.roots[i].maxDepth) {
      return false;
    }
  }
  if (!Array.isArray(a.exclude) || !Array.isArray(b.exclude) || a.exclude.length !== b.exclude.length) return false;
  for (let i = 0; i < a.exclude.length; i++) {
    if (a.exclude[i] !== b.exclude[i]) return false;
  }
  if (!Array.isArray(a.harnesses) || !Array.isArray(b.harnesses) || a.harnesses.length !== b.harnesses.length) return false;
  for (let i = 0; i < a.harnesses.length; i++) {
    if (a.harnesses[i] !== b.harnesses[i]) return false;
  }
  return true;
}

export function validateArtifactsConfig(value) {
  if (!exact(value, ["roots", "exclude", "harnesses", "limits"])) {
    throw new ArtifactsConfigDataError("invalid");
  }
  if (!Array.isArray(value.roots) || value.roots.length > 200) {
    throw new ArtifactsConfigDataError("invalid");
  }
  const roots = value.roots.map(r => {
    if (!exact(r, ["path", "mode", "maxDepth"]) || !str(r.path) || !r.path || !VALID_ROOT_MODES.has(r.mode) || !boundedInt(r.maxDepth, 0, 100)) {
      throw new ArtifactsConfigDataError("invalid");
    }
    return { path: r.path, mode: r.mode, maxDepth: r.maxDepth };
  });
  if (!Array.isArray(value.exclude) || value.exclude.length > 100 || !value.exclude.every(item => str(item) && item.length > 0 && item.length <= 256)) {
    throw new ArtifactsConfigDataError("invalid");
  }
  if (!Array.isArray(value.harnesses) || value.harnesses.length > ARTIFACTS_HARNESS_ITEMS.length || !value.harnesses.every(item => str(item) && VALID_HARNESS_IDS.has(item))) {
    throw new ArtifactsConfigDataError("invalid");
  }
  if (new Set(value.harnesses).size !== value.harnesses.length) {
    throw new ArtifactsConfigDataError("invalid");
  }
  if (!exact(value.limits, ["maxFiles", "maxSeconds"]) || !boundedInt(value.limits.maxFiles, 1, 10000000) || !boundedSeconds(value.limits.maxSeconds)) {
    throw new ArtifactsConfigDataError("invalid");
  }
  return {
    roots,
    exclude: [...value.exclude],
    harnesses: [...value.harnesses],
    limits: { maxFiles: value.limits.maxFiles, maxSeconds: value.limits.maxSeconds }
  };
}

export function validateArtifactsConfigEnvelope(value) {
  if (object(value) && str(value.schema) && value.schema !== ARTIFACTS_CONFIG_SCHEMA) {
    throw new ArtifactsConfigDataError("schema");
  }
  if (!exact(value, [
    "schema", "available", "writable", "persistent", "reason",
    "configPath", "legacySource", "customHarnessRoots", "exists", "revision",
    "builtInHarnesses", "workspaceRoots", "config"
  ])) {
    throw new ArtifactsConfigDataError("invalid");
  }
  if (
    value.schema !== ARTIFACTS_CONFIG_SCHEMA ||
    !bool(value.available) ||
    !bool(value.writable) ||
    !bool(value.persistent) ||
    (value.reason !== null && !str(value.reason)) ||
    !str(value.configPath) ||
    !bool(value.legacySource) ||
    !bool(value.customHarnessRoots) ||
    !bool(value.exists) ||
    !str(value.revision) ||
    !Array.isArray(value.builtInHarnesses) ||
    !value.builtInHarnesses.every(id => str(id) && VALID_HARNESS_IDS.has(id)) ||
    !Array.isArray(value.workspaceRoots) ||
    !value.workspaceRoots.every(str)
  ) {
    throw new ArtifactsConfigDataError("invalid");
  }
  const config = validateArtifactsConfig(value.config);
  return {
    schema: value.schema,
    available: value.available,
    writable: value.writable,
    persistent: value.persistent,
    reason: value.reason,
    configPath: value.configPath,
    legacySource: value.legacySource,
    customHarnessRoots: value.customHarnessRoots,
    exists: value.exists,
    revision: value.revision,
    builtInHarnesses: [...value.builtInHarnesses],
    workspaceRoots: [...value.workspaceRoots],
    config
  };
}

export function artifactsConfigSaveOutcome(status, code) {
  if (status === 409) {
    return code === "scan-running" ? "scan-running" : "conflict";
  }
  if (status === 422) return "invalid";
  if (status === 503) {
    return code === "artifacts-config-write-uncertain" ? "uncertain" : "unavailable";
  }
  if ([400, 403, 405, 413, 415].includes(status)) return "refused";
  return "unknown";
}

export function artifactsConfigNotice(envelope, problem) {
  if (problem === "schema") return "AID was updated; reload this page.";
  if (problem === "timeout") return "Loading Artifacts settings timed out. Close and reopen to try again.";
  if (problem === "network" || problem === "data") return "The Artifacts settings could not be read.";
  if (!envelope) return "";
  if (!envelope.available) {
    if (envelope.reason === "artifacts-config-invalid") return `AID could not read the settings in ${envelope.configPath}. Check the file format, then reopen settings.`;
    if (envelope.reason === "artifacts-config-unsafe") return `Check ownership and access permissions for ${envelope.configPath} and its parent folders, then reopen settings.`;
    return "AID could not open Artifacts settings.";
  }
  const parts = [];
  if (envelope.legacySource) parts.push("These settings come from the older file ~/.config/agent-artifacts/roots.json. When you save, AID writes them to ~/.config/aid/artifacts.json.");
  if (!envelope.exists) parts.push("Keep the suggested folders or change them, then select Save Artifacts settings.");
  if (envelope.customHarnessRoots) parts.push("Your settings file lists its own coding tool folders (harness_roots). They replace the ones below and are kept when you save.");
  if (!envelope.persistent) parts.push("Sample data: changes to these settings are lost when AID stops.");
  return parts.join(" ");
}

export function missingWorkspaceRoots(config, workspaceRoots) {
  if (!Array.isArray(workspaceRoots) || workspaceRoots.length === 0) return [];
  const present = new Set((config?.roots ?? []).map(r => r.path));
  return workspaceRoots.filter(p => p && !present.has(p));
}
