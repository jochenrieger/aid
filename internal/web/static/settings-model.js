// Pure transport and validation rules for Global Services settings
// (aid.services-settings/1). No browser state, credentials, or DOM access.

import { storeWords } from "./setup-model.js";

export const SERVICES_SETTINGS_SCHEMA = "aid.services-settings/1";
export const SERVICES_SETTINGS_LIMIT = 16384;

export const CONTAINER_RUNTIMES = Object.freeze([
  "auto",
  "orbstack",
  "docker-desktop",
  "colima",
  "lima",
  "podman"
]);

export const CONTAINER_RUNTIME_LABELS = Object.freeze({
  auto: "Auto-detect",
  orbstack: "OrbStack",
  "docker-desktop": "Docker Desktop",
  colima: "Colima",
  lima: "Lima",
  podman: "Podman"
});

export const SERVICES_SOURCE_ITEMS = Object.freeze([
  { key: "containers", label: "Containers", detail: "Show running containers and the ports they publish on this Mac." },
  { key: "ddev", label: "DDEV projects", detail: "Show local development projects managed by DDEV." },
  { key: "tailscale", label: "Tailscale Serve", detail: "Show addresses that Tailscale forwards to apps on this Mac." },
  { key: "launchd", label: "Scheduled work", detail: "Show background jobs configured for your macOS account." }
]);

const REASONS = new Set([
  "disabled",
  "unsafe-file",
  "unreadable",
  "oversize",
  "malformed",
  "foreign-host",
  "newer-version",
  "durability-uncertain"
]);

const object = v => v !== null && typeof v === "object" && !Array.isArray(v);
const exact = (v, keys) => object(v) && Object.keys(v).length === keys.length && keys.every(k => Object.hasOwn(v, k));
const bool = v => typeof v === "boolean";
const revision = v => Number.isSafeInteger(v) && v >= 0;

export class ServicesSettingsDataError extends Error {
  constructor(code) { super(code); this.code = code; }
}

export function defaultServicesSettings() {
  return {
    sources: {
      containers: true,
      ddev: true,
      tailscale: true,
      launchd: true
    },
    containerRuntime: "auto"
  };
}

export function cloneServicesSettings(value) {
  return {
    sources: {
      containers: Boolean(value?.sources?.containers),
      ddev: Boolean(value?.sources?.ddev),
      tailscale: Boolean(value?.sources?.tailscale),
      launchd: Boolean(value?.sources?.launchd)
    },
    containerRuntime: typeof value?.containerRuntime === "string" ? value.containerRuntime : "auto"
  };
}

export function sameServicesSettings(a, b) {
  if (!a || !b) return false;
  return a.containerRuntime === b.containerRuntime &&
    a.sources?.containers === b.sources?.containers &&
    a.sources?.ddev === b.sources?.ddev &&
    a.sources?.tailscale === b.sources?.tailscale &&
    a.sources?.launchd === b.sources?.launchd;
}

export function validateServicesSettings(value) {
  if (!exact(value, ["sources", "containerRuntime"])) throw new ServicesSettingsDataError("invalid");
  if (!exact(value.sources, ["containers", "ddev", "tailscale", "launchd"])) throw new ServicesSettingsDataError("invalid");
  if (!bool(value.sources.containers) || !bool(value.sources.ddev) || !bool(value.sources.tailscale) || !bool(value.sources.launchd)) {
    throw new ServicesSettingsDataError("invalid");
  }
  if (typeof value.containerRuntime !== "string" || !CONTAINER_RUNTIMES.includes(value.containerRuntime)) {
    throw new ServicesSettingsDataError("invalid");
  }
  return cloneServicesSettings(value);
}

export function validateServicesSettingsEnvelope(value) {
  if (object(value) && typeof value.schema === "string" && value.schema !== SERVICES_SETTINGS_SCHEMA) {
    throw new ServicesSettingsDataError("schema");
  }
  if (!exact(value, ["schema", "available", "persistent", "reason", "revision", "settings"])) {
    throw new ServicesSettingsDataError("invalid");
  }
  if (value.schema !== SERVICES_SETTINGS_SCHEMA || !bool(value.available) || !bool(value.persistent) || !revision(value.revision)) {
    throw new ServicesSettingsDataError("invalid");
  }
  if (!value.available) {
    if (!REASONS.has(value.reason) || value.revision !== 0 || value.settings !== null) {
      throw new ServicesSettingsDataError("invalid");
    }
    return { schema: value.schema, available: false, persistent: value.persistent, reason: value.reason, revision: 0, settings: null };
  }
  if (value.revision === 0) {
    if (value.reason !== null || value.settings !== null) throw new ServicesSettingsDataError("invalid");
    return { schema: value.schema, available: true, persistent: value.persistent, reason: null, revision: 0, settings: null };
  }
  if (value.reason !== null && value.reason !== "durability-uncertain") throw new ServicesSettingsDataError("invalid");
  const settings = validateServicesSettings(value.settings);
  return { schema: value.schema, available: true, persistent: value.persistent, reason: value.reason, revision: value.revision, settings };
}

export function servicesSettingsSaveOutcome(status, code) {
  if (status === 409 && (code === "revision-conflict" || code === "revision-limit")) return "conflict";
  if (status === 503 && ["services-settings-unavailable", "services-settings-write-failed", "services-settings-write-uncertain"].includes(code)) {
    return code === "services-settings-write-uncertain" ? "uncertain" : "unavailable";
  }
  if ([400, 403, 405, 413, 415, 422].includes(status)) return "refused";
  return "unknown";
}

export function servicesSettingsNotice(envelope, problem) {
  if (problem === "schema") return "AID was updated; reload this page.";
  if (problem === "timeout") return "Loading settings timed out. Close and reopen to try again.";
  if (problem === "network" || problem === "data") return "The Services settings could not be read.";
  if (!envelope) return "";
  if (!envelope.available) return `The Services settings are not available: ${storeWords(envelope.reason)}.`;
  if (envelope.reason === "durability-uncertain") return "AID could not confirm that the last change was saved to disk. Settings cannot be changed until AID restarts.";
  if (!envelope.persistent) return "Changes to these settings are kept in memory only and are lost when AID stops.";
  return "";
}
