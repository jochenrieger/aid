// Pure transport and presentation rules. No browser state, credentials or logging.
export const SOURCE_NAMES = { native: "Listening processes", tailscale: "Tailscale", ddev: "DDEV", containers: "Containers", "launchd-definitions": "Scheduled job files", "launchd-runtime": "Scheduled job status", "launchd-disabled": "Scheduled job on/off state" };
// The icon of each source. Every source in SOURCE_NAMES has one.
export const SOURCE_ICONS = {
  native: "cpu", tailscale: "route", ddev: "folder", containers: "cube",
  "launchd-definitions": "calendar", "launchd-runtime": "terminal", "launchd-disabled": "toggle"
};
export const AVAILABILITY = {
  initializing: "Waiting", ok: "OK", partial: "Partial", unavailable: "Unavailable",
  unsupported: "Not supported", "out-of-scope": "Not covered"
};
const FRESHNESS = ["unknown", "fresh", "stale"];
const OUTCOMES = ["matched", "no-compatible-listener-observed", "indeterminate", "unsupported"];
const object = v => v !== null && typeof v === "object" && !Array.isArray(v);
const string = v => typeof v === "string";
const nullableString = v => v === null || string(v);
const integer = v => Number.isSafeInteger(v);
const nonnegative = v => integer(v) && v >= 0;
const bool = v => typeof v === "boolean";
const date = v => string(v) && /^\d{4}-\d{2}-\d{2}T/.test(v) && Number.isFinite(Date.parse(v));
const nullableDate = v => v === null || date(v);
const nullableInteger = v => v === null || integer(v);
const id = v => string(v) && /^[a-f0-9]{64}$/.test(v);
const nullableID = v => v === null || id(v);
const strings = v => Array.isArray(v) && v.every(string);
const ids = v => Array.isArray(v) && v.every(id);
const enumOf = values => v => values.includes(v);
const sourceID = enumOf(Object.keys(SOURCE_NAMES));
const freshness = enumOf(FRESHNESS);
const row = (value, fields) => object(value) && Object.entries(fields).every(([key, check]) => check(value[key]));
const entities = (values, fields) => Array.isArray(values) && values.every(v => row(v, fields)) && new Set(values.map(v => v.id)).size === values.length;
const entityBase = { id, sourceId: sourceID, observedAt: date };
const sourceFields = {
  id: sourceID, version: nullableString, executablePath: nullableString, resolvedExecutablePath: nullableString,
  availability: enumOf(Object.keys(AVAILABILITY)), freshness, complete: bool, coverage: string,
  lastAttempt: nullableDate, lastSuccess: nullableDate, observationTime: nullableDate, observationScopeId: nullableID,
  observationGeneration: nonnegative, durationMillis: nonnegative, intervalMillis: nonnegative,
  ttlMillis: nonnegative, recordCount: nonnegative,
  diagnostics: v => Array.isArray(v) && v.every(d => row(d, { code: string, message: string }))
};
const processFields = {
  ...entityBase, hostId: string, bootId: nullableString, pid: nonnegative, ppid: nullableInteger, uid: integer,
  startTime: nullableDate, startTimeReason: nullableString, identityAuthoritative: bool,
  displayLabel: nullableString, displayLabelReason: nullableString, displayLabelProvenance: string,
  displayLabelTruncated: bool, executablePath: nullableString, executablePathReason: nullableString,
  cwd: nullableString, cwdReason: nullableString
};
const listenerFields = {
  ...entityBase, processId: nullableID, processReason: nullableString, reportedName: nullableString,
  reportedNameProvenance: string, reportedNameReason: nullableString, protocol: string, family: string,
  address: string, port: v => nonnegative(v) && v <= 65535
};
const projectFields = {
  ...entityBase, name: string, root: string, state: string, stateReason: nullableString, reportedState: string, urls: strings,
  locality: string, coverage: string
};
const exposureFields = {
  ...entityBase, scope: string, scopeId: string, host: string, port: listenerFields.port, mount: string,
  listenerMode: string, targetType: string, target: string, funnel: v => v === null || bool(v),
  supported: bool, reason: nullableString
};
const utf8Length = value => new TextEncoder().encode(value).length;
const port = v => integer(v) && v >= 1 && v <= 65535;
function ipLiteral(value) {
  if (!string(value) || utf8Length(value) > 64) return false;
  const ipv4 = text => {
    const parts = text.split(".");
    return parts.length === 4 && parts.every(part => /^(0|[1-9][0-9]{0,2})$/.test(part) && Number(part) <= 255);
  };
  if (!value.includes(":")) return ipv4(value);
  if (!/^[0-9a-f:.]+$/i.test(value)) return false;
  let address = value;
  if (address.includes(".")) {
    const boundary = address.lastIndexOf(":");
    if (!ipv4(address.slice(boundary + 1))) return false;
    address = `${address.slice(0, boundary + 1)}0:0`;
  }
  const halves = address.split("::");
  if (halves.length > 2) return false;
  const groups = halves.flatMap(half => half === "" ? [] : half.split(":"));
  return groups.every(group => /^[0-9a-f]{1,4}$/i.test(group)) &&
    (halves.length === 2 ? groups.length < 8 : groups.length === 8);
}
const containerPortFields = {
  privatePort: port, protocol: enumOf(["tcp", "udp", "sctp"]),
  publicPort: v => v === null || port(v), bindAddress: v => v === null || ipLiteral(v)
};
const containerFields = {
  ...entityBase, engineId: id, containerId: id,
  names: v => Array.isArray(v) && v.length <= 16 && v.every(name => string(name) && utf8Length(name) <= 256),
  state: v => v === null || enumOf(["created", "running", "paused", "restarting", "exited", "removing", "dead"])(v),
  reportedHealth: v => v === null || enumOf(["none", "starting", "healthy", "unhealthy"])(v),
  ports: v => Array.isArray(v) && v.length <= 256 && v.every(value => row(value, containerPortFields))
};
export const DEFINITION_ISSUES = Object.freeze({
  "definition-binary-unsupported": "The file is a binary property list, which AID does not read",
  "definition-calendar-invalid": "The calendar schedule is invalid",
  "definition-calendar-limit": "The file has more calendar entries than AID reads",
  "definition-canceled": "Reading was canceled",
  "definition-depth-limit": "The file is nested too deeply for AID to read",
  "definition-disabled-invalid": "The Disabled key is invalid",
  "definition-duplicate-key": "The file repeats a key",
  "definition-file-limit": "The file is larger than AID reads",
  "definition-keep-alive-invalid": "The KeepAlive setting is invalid",
  "definition-keep-alive-omitted": "Some KeepAlive conditions are not shown",
  "definition-label-invalid": "The job label is missing or invalid",
  "definition-malformed": "The job file could not be read as a property list",
  "definition-network-state-unimplemented": "NetworkState is set, but macOS does not implement it",
  "definition-path-missing": "Declared PATH has missing folder(s)",
  "definition-program-missing": "The declared program file does not exist",
  "definition-program-not-executable": "The declared program exists, but is not an executable file",
  "definition-run-at-load-invalid": "The RunAtLoad setting is invalid",
  "definition-start-interval-invalid": "The interval is invalid",
  "definition-token-limit": "The file has more entries than AID reads",
  "definition-file-unavailable": "The file could not be read",
  "definition-file-not-regular": "This is not a regular file",
  "definition-file-changed": "The file changed while AID read it",
  "definition-total-byte-limit": "All job files together are larger than AID reads",
  "definition-file-byte-limit": "The file is larger than AID reads",
  "definition-label-ambiguous": "More than one job file uses this label",
  "definition-filename-invalid": "The filename is not supported"
});
const TARGET_DEFINITION_ISSUES = new Set([
  "definition-program-missing",
  "definition-program-not-executable",
  "definition-path-missing"
]);
const TARGET_STATUS = Object.freeze({
  missingProgram: "Declared program file does not exist",
  notExecutable: "Declared program is not executable",
  missingPath: "Declared PATH has missing folder(s)",
  exit78: "Exited with code 78 (configuration or missing program)"
});
const unique = values => new Set(values).size === values.length;
const exactRow = (value, fields) => row(value, fields) && Object.keys(value).length === Object.keys(fields).length;
const nullableRange = (min, max) => v => v === null || integer(v) && v >= min && v <= max;
const calendarFields = {
  minute: nullableRange(0, 59), hour: nullableRange(0, 23), day: nullableRange(1, 31),
  weekday: nullableRange(0, 7), month: nullableRange(1, 12)
};
const keepAliveFields = {
  kind: enumOf(["boolean", "conditional"]), value: v => v === null || bool(v),
  conditions: v => strings(v) && v.length <= 5 && unique(v) && v.every(enumOf(["SuccessfulExit", "Crashed", "PathState", "OtherJobEnabled", "NetworkState"])),
  omitted: bool
};
const definitionFields = {
  ...entityBase, definitionPresent: v => v === null || v === true,
  fileName: v => v === null || string(v) && utf8Length(v) <= 255 && v.endsWith(".plist") && !/[\\/\u0000]/.test(v),
  parseStatus: enumOf(["parsed", "empty-dictionary", "unparsed"]),
  label: v => v === null || string(v) && v.length > 0 && utf8Length(v) <= 256,
  disabled: v => v === null || bool(v), startInterval: nullableRange(1, 2147483647),
  startCalendarInterval: v => v === null || Array.isArray(v) && v.length <= 64 && v.every(entry => exactRow(entry, calendarFields)),
  runAtLoad: v => v === null || bool(v),
  keepAlive: v => v === null || exactRow(v, keepAliveFields) && (v.kind === "conditional" ? v.value === null : bool(v.value) && v.conditions.length === 0 && !v.omitted),
  issues: v => strings(v) && v.length <= 32 && unique(v) && v.every(code => Object.hasOwn(DEFINITION_ISSUES, code))
};
const selectedLaunchdFields = {
  ...entityBase, label: v => string(v) && v.length > 0 && utf8Length(v) <= 256,
  uid: v => integer(v) && v > 0 && v <= 2147483647, scopeId: id, selectionScopeId: id,
  selectionGeneration: v => integer(v) && v > 0
};
const runtimeFields = {
  ...selectedLaunchdFields, context: v => v === "caller", listed: v => v === null || bool(v),
  pid: nullableRange(1, 2147483647), lastExit: nullableRange(-2147483648, 2147483647)
};
const disabledFields = {
  ...selectedLaunchdFields, context: v => v === "gui",
  overrideState: enumOf(["enabled", "disabled", "not-reported", "unknown"])
};
const scopedSources = new Set(["containers", "launchd-definitions", "launchd-runtime", "launchd-disabled"]);
const correlationFields = {
  id, exposureId: nullableID, listenerIds: ids, processIds: ids, projectIds: ids,
  outcome: enumOf(OUTCOMES), method: string, explanation: string, coverage: string,
  evidence: v => Array.isArray(v) && v.every(e => row(e, {
    sourceId: sourceID, generation: nonnegative, observedAt: nullableDate, freshness
  }))
};

export class DataError extends Error {
  constructor(code) { super(code); this.code = code; }
}
export function validateSnapshot(value) {
  if (object(value) && string(value.schemaVersion) && value.schemaVersion !== "7") throw new DataError("schema");
  // Schema 7 has no catalogue: plan 021 retired the explanations file. The check below tolerates members it does not
  // name, so a snapshot that still carries this one is refused here.
  if (object(value) && Object.hasOwn(value, "catalogue")) throw new DataError("invalid");
  if (!row(value, {
    schemaVersion: v => v === "7", collectorInstance: v => string(v) && v.length > 0,
    generation: nonnegative, generatedAt: date, mode: enumOf(["live", "fixture"]),
    host: v => row(v, { id: string, os: string, architecture: string, collectorVersion: string, bootId: nullableString, bootIdReason: nullableString }),
    sources: v => entities(v, sourceFields) && v.length === 7,
    processes: v => entities(v, processFields), listeners: v => entities(v, listenerFields),
    projects: v => entities(v, projectFields), exposures: v => entities(v, exposureFields),
    containers: v => entities(v, containerFields) && v.length <= 2048,
    launchdDefinitions: v => entities(v, definitionFields) && v.length <= 2048 && v.every(entry => exactRow(entry, definitionFields)),
    launchdRuntime: v => entities(v, runtimeFields) && v.length <= 2048 && v.every(entry => exactRow(entry, runtimeFields) &&
      (entry.listed === true ? entry.lastExit !== null : entry.pid === null && entry.lastExit === null)),
    launchdDisabled: v => entities(v, disabledFields) && v.length <= 2048 && v.every(entry => exactRow(entry, disabledFields)),
    correlations: v => entities(v, correlationFields)
  })) throw new DataError("invalid");
  // Impossible source ownership is corrupt data, not a reason to mislabel provenance.
  if (value.processes.some(v => v.sourceId !== "native") || value.listeners.some(v => v.sourceId !== "native") ||
      value.projects.some(v => v.sourceId !== "ddev") || value.exposures.some(v => v.sourceId !== "tailscale") ||
      value.containers.some(v => v.sourceId !== "containers") || value.launchdDefinitions.some(v => v.sourceId !== "launchd-definitions") ||
      value.launchdRuntime.some(v => v.sourceId !== "launchd-runtime") || value.launchdDisabled.some(v => v.sourceId !== "launchd-disabled")) throw new DataError("invalid");
  if (value.sources.some(source => scopedSources.has(source.id)
    ? ["ok", "partial"].includes(source.availability) && source.observationScopeId === null : source.observationScopeId !== null)) throw new DataError("invalid");
  for (const [key, sourceID] of [["launchdRuntime", "launchd-runtime"], ["launchdDisabled", "launchd-disabled"]]) {
    const rows = value[key], source = value.sources.find(item => item.id === sourceID);
    if (!unique(rows.map(item => item.label)) || rows.some(item => item.scopeId !== source.observationScopeId)) throw new DataError("invalid");
  }
  if (value.launchdDefinitions.some(item => item.parseStatus === "empty-dictionary" &&
    (item.definitionPresent !== true || item.label !== null || item.issues.some(code => code !== "definition-filename-invalid") ||
     [item.disabled, item.startInterval, item.startCalendarInterval, item.runAtLoad, item.keepAlive].some(field => field !== null)))) throw new DataError("invalid");
  const containerKeys = value.containers.map(v => `${v.engineId}:${v.containerId}`);
  if (new Set(containerKeys).size !== containerKeys.length) throw new DataError("invalid");
  const containerSource = value.sources.find(source => source.id === "containers");
  if ((["ok", "partial"].includes(containerSource.availability) && containerSource.observationScopeId === null) ||
      value.containers.some(container => container.engineId !== containerSource.observationScopeId)) throw new DataError("invalid");
  const resourceIDs = [...value.processes, ...value.listeners, ...value.projects, ...value.exposures, ...value.containers, ...value.launchdDefinitions, ...value.launchdRuntime, ...value.launchdDisabled, ...value.correlations].map(v => v.id);
  if (new Set(resourceIDs).size !== resourceIDs.length || value.correlations.some(v => new Set(v.evidence.map(e => e.sourceId)).size !== v.evidence.length)) throw new DataError("invalid");
  return value;
}

// Retained history. The closed sets, shapes and bounds are those of the
// collector's entry schema and of api/openapi.yaml.
const HISTORY_GAP_REASONS = ["invalid-metadata", "engine-changed", "observation-order", "uncertain", "source-changed", "source-not-ready",
  "not-fresh", "record-limit", "port-limit", "unconfirmed-listeners", "observation-gap", "change-limit"];
const HISTORY_RESTART_REASONS = ["collector-restarted", "rules-changed", "ledger-repaired"];
const HISTORY_BOOT_REASONS = ["boot-changed", "boot-recorded"];
const HISTORY_MARKER_REASONS = [...HISTORY_RESTART_REASONS, ...HISTORY_BOOT_REASONS, "ledger-backpressure", "coverage-churn"];
const HISTORY_UNAVAILABLE_REASONS = ["disabled", "foreign-host", "newer-format", "older-format", "unsafe-file", "oversize", "unreadable", "write-failed"];
// Each resource domain belongs to one source.
const HISTORY_DOMAIN_SOURCES = { listener: "native", project: "ddev", "configured-route": "tailscale", container: "containers" };
const historySequence = v => integer(v) && v >= 1;
// A label is at most 120 code points; bounded metadata counts UTF-16 code units.
const historyLabel = v => string(v) && Array.from(v).length <= 120;
const historyBounded = v => string(v) && v.length <= 120;
const historyProjections = {
  listener: { port: listenerFields.port, family: enumOf(["IPv4", "IPv6", "unknown"]), protocol: enumOf(["tcp", "udp", "unknown"]) },
  project: { state: enumOf(["running", "paused", "stopped", "unknown"]) },
  "configured-route": { port: listenerFields.port, mode: enumOf(["http", "https", "tcp", "tls-terminated-tcp", "unknown"]), funnel: v => v === null || bool(v) },
  container: {
    state: containerFields.state, ports: v => Array.isArray(v) && v.length <= 8 && v.every(value => exactRow(value, containerPortFields)),
    portCount: v => nonnegative(v) && v <= 256, portsTruncated: bool
  },
  "source-coverage": {
    availability: enumOf(Object.keys(AVAILABILITY)), freshness, complete: bool, scope: historyLabel, version: v => v === null || historyLabel(v)
  }
};
const historyEntryFields = {
  sequence: historySequence,
  kind: enumOf(["observed-added", "observed-removed", "state-changed", "reported-state-changed", "port-mappings-changed",
    "baseline-established", "coverage-changed", "observation-gap", "marker"]),
  domain: enumOf(Object.keys(historyProjections)), source: enumOf(Object.values(HISTORY_DOMAIN_SOURCES)),
  entityId: nullableID, label: historyLabel, before: v => v === null || object(v), after: v => v === null || object(v),
  reason: v => v === null || HISTORY_GAP_REASONS.includes(v) || HISTORY_MARKER_REASONS.includes(v), count: v => v === null || nonnegative(v),
  collectorInstance: v => v === null || historyBounded(v), bootId: v => v === null || historyBounded(v) && v.length > 0,
  observedAt: nullableDate, previousObservedAt: nullableDate, recordedAt: date
};
// The domain fixes the shape of both projections; the kind fixes which fields
// an entry may carry.
function historyEntry(entry) {
  if (!exactRow(entry, historyEntryFields)) return false;
  const projection = v => v === null || exactRow(v, historyProjections[entry.domain]) && (entry.domain !== "container" || v.portCount >= v.ports.length);
  if (!projection(entry.before) || !projection(entry.after)) return false;
  const coverage = entry.domain === "source-coverage";
  const both = entry.before !== null && entry.after !== null, neither = entry.before === null && entry.after === null;
  if (entry.kind === "marker") {
    return coverage && HISTORY_MARKER_REASONS.includes(entry.reason) && entry.entityId === null && entry.label === "" && neither &&
      entry.observedAt === null && entry.collectorInstance !== null &&
      (!HISTORY_BOOT_REASONS.includes(entry.reason) || entry.bootId !== null && entry.previousObservedAt === null) &&
      (!HISTORY_RESTART_REASONS.includes(entry.reason) || entry.bootId === null) &&
      (entry.count === null || entry.reason === "coverage-churn");
  }
  if (entry.count !== null || entry.collectorInstance !== null || entry.bootId !== null) return false;
  if (entry.kind === "observation-gap") return coverage && HISTORY_GAP_REASONS.includes(entry.reason) && entry.entityId === null && neither;
  if (entry.reason !== null) return false;
  if (entry.kind === "baseline-established") return coverage && entry.entityId === null && neither;
  if (entry.kind === "coverage-changed") return coverage && entry.entityId === null && both;
  if (coverage || entry.entityId === null || HISTORY_DOMAIN_SOURCES[entry.domain] !== entry.source) return false;
  if (entry.kind === "observed-added") return entry.before === null && entry.after !== null;
  if (entry.kind === "observed-removed") return entry.before !== null && entry.after === null;
  return both && (entry.kind === "state-changed") === (entry.domain !== "container");
}
const historyFields = {
  historySchemaVersion: v => v === "1", hostId: string, mode: enumOf(["live", "fixture"]), available: bool,
  reason: v => v === null || HISTORY_UNAVAILABLE_REASONS.includes(v), ledgerId: v => v === null || string(v) && /^[a-f0-9]{32}$/.test(v),
  sequence: nonnegative, retainedFrom: v => v === null || historySequence(v), dropped: nonnegative,
  entryCount: v => nonnegative(v) && v <= 5500, truncated: bool,
  entries: v => Array.isArray(v) && v.length <= 1000 && v.every(historyEntry)
};
export function validateHistory(value) {
  if (object(value) && string(value.historySchemaVersion) && value.historySchemaVersion !== "1") throw new DataError("schema");
  if (!exactRow(value, historyFields)) throw new DataError("invalid");
  if (!value.available) {
    // An unavailable history carries its reason and nothing else.
    if (value.reason === null || value.ledgerId !== null || value.sequence !== 0 || value.retainedFrom !== null || value.dropped !== 0 ||
        value.entryCount !== 0 || value.truncated || value.entries.length !== 0) throw new DataError("invalid");
    return value;
  }
  if (value.reason !== null || value.ledgerId === null || (value.retainedFrom === null) !== (value.entryCount === 0) ||
      value.entries.length > value.entryCount) throw new DataError("invalid");
  // Sequences ascend but are not contiguous: coalescing and pruning leave holes.
  let previous = (value.retainedFrom ?? 1) - 1;
  for (const entry of value.entries) {
    if (entry.sequence <= previous || entry.sequence > value.sequence) throw new DataError("invalid");
    previous = entry.sequence;
  }
  return value;
}

export function safe(value) {
  return String(value).replace(/[\p{Cc}\p{Cf}\u034f\u2028\u2029]/gu, c => {
    const hex = c.codePointAt(0).toString(16).toUpperCase();
    return hex.length > 4 ? `\\u{${hex}}` : `\\u${hex.padStart(4, "0")}`;
  });
}
export function unknown(value, reason) {
  return value === null || value === "" ? `Unknown${reason ? ` (${safe(reason)})` : ""}` : safe(value);
}
export function absolute(value) {
  if (value === null) return "Unknown";
  return new Intl.DateTimeFormat(undefined, {
    year: "numeric", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", second: "2-digit", timeZoneName: "short"
  }).format(new Date(value));
}
// The figure of an elapsed span: seconds under a minute, then minutes, hours and days.
function figure(elapsed) {
  const seconds = Math.floor(elapsed / 1000);
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  return hours < 24 ? `${hours}h` : `${Math.floor(hours / 24)}d`;
}
export function age(value, now) {
  if (value === null) return "age unknown";
  const elapsed = now - Date.parse(value);
  if (elapsed < 0) return "time is ahead of this browser";
  return `${figure(elapsed)} ago`;
}
// The span between two times in the figure age gives, without "ago". Null when
// a time is missing or unreadable or when the span runs backwards.
export function duration(from, to) {
  if (from === null || to === null) return null;
  const elapsed = Date.parse(to) - Date.parse(from);
  return Number.isFinite(elapsed) && elapsed >= 0 ? figure(elapsed) : null;
}
export function timestamp(value, now) { return value === null ? "Unknown" : `${absolute(value)} (${age(value, now)})`; }
export function effectiveFreshness(source, context) {
  if (!source || source.observationTime === null) return "unknown";
  if (context.uncertain) return "unknown";
  const elapsed = context.now - Date.parse(source.observationTime);
  if (elapsed < -2000) return "unknown";
  if (source.freshness === "fresh" && (source.ttlMillis <= 0 || elapsed > source.ttlMillis)) return "stale";
  return source.freshness;
}
export function freshnessLabel(source, context) {
  if (context.uncertain) return `Unknown: not refreshed since ${absolute(context.receivedAt)}`;
  return { unknown: "Unknown", fresh: "Current", stale: "Stale" }[effectiveFreshness(source, context)];
}
export function coverageLabel(source) {
  if (source.availability === "ok" && source.complete) return "Complete";
  if (source.availability === "partial" && !source.complete) return "Partial";
  return "Completeness unknown";
}
export function observationKnown(source) { return source?.observationTime !== null && source?.observationTime !== undefined; }
export function isSourceDisabledInSettings(source) {
  return source?.availability === "out-of-scope" && Array.isArray(source.diagnostics) && source.diagnostics.some(d => d.code === "source-disabled-in-settings");
}
export function sourceMessage(source, mode, type, context = null) {
  const name = SOURCE_NAMES[source.id];
  if (isSourceDisabledInSettings(source)) return `${name}: Disabled in Settings`;
  if (mode === "live" && source.id === "ddev" && source.availability === "unsupported") return "AID does not read DDEV on this Mac.";
  if (source.availability === "initializing") return `${name}: Waiting for the first reading`;
  if (source.availability === "unavailable") return `${name}: Could not be read`;
  if (source.availability === "unsupported") return `${name}: Not supported`;
  if (source.availability === "out-of-scope") return `${name}: Not covered`;
  if (source.availability === "partial") return `${name}: Some entries may be missing`;
  if (!observationKnown(source)) return `${name}: Waiting for the first reading`;
  if (!source.complete) return `${name}: AID cannot tell whether this list is complete`;
  const empty = type === "listeners" ? "No listening processes found for your account." : type === "routes" ? "No Tailscale Serve routes configured" : type === "containers" ? "The container engine reports no containers" : type === "definitions" ? "No job files found in ~/Library/LaunchAgents. Jobs defined elsewhere are not listed here." : "No DDEV projects registered";
  const fresh = context ? effectiveFreshness(source, context) : source.freshness;
  return !context?.uncertain && fresh !== "fresh" ? `Last reading (${fresh}): ${empty}` : empty;
}
const compare = (a, b) => a < b ? -1 : a > b ? 1 : 0;
// One spelling of a host and of a host with its port for displayed and copied
// addresses. The caller escapes a host it displays and decides the brackets.
export function bracketHost(host, bracket) {
  return bracket ? `[${host}]` : host;
}
export function hostPort(host, port, bracket) {
  return `${bracketHost(host, bracket)}:${port}`;
}
export function addressParts(listener) {
  const host = bracketHost(safe(listener.address), listener.family === "IPv6");
  return { host, port: String(listener.port), protocol: safe(listener.protocol).toUpperCase() };
}
export function address(listener) {
  const parts = addressParts(listener);
  return `${parts.host}:${parts.port} ${parts.protocol}`;
}
// Tones select a status mark and its colour. Green ("ok") is a current
// observation that reports what its label says: a fresh complete source, an
// observed listener, a reported running state, a compatible route. Grey is
// neutral: a filled mark ("present") for something listed but idle, a ring
// ("off") for paused, stopped, absent, disabled or unsupported. Amber is a
// reported transition and stale or partial evidence ("attention"), or an
// unknown ("unknown"). Red ("bad") is a reported failure. No tone states
// application health, and a value that is no longer current never keeps the
// green or red it had.
export function sourceTone(source, context) {
  if (context.uncertain) return "unknown";
  if (source.availability === "unavailable") return "bad";
  if (source.availability === "unsupported" || source.availability === "out-of-scope") return "off";
  const fresh = effectiveFreshness(source, context);
  if (source.availability === "initializing" || fresh === "unknown") return "unknown";
  return source.availability === "ok" && source.complete && fresh === "fresh" ? "ok" : "attention";
}
// The tone of anything read from a source whose observation is not current,
// or null while that source is fresh and was read. It is decided before any
// reported value, so a retained record shows amber whatever it last said.
function datedTone(source, context) {
  const fresh = effectiveFreshness(source, context);
  if (fresh === "fresh") return ["ok", "partial"].includes(source.availability) ? null : "unknown";
  return fresh === "stale" ? "attention" : "unknown";
}
// The tones of a source's availability, freshness and coverage words, each
// judged for what that word alone reports.
export function sourceTones(source, context) {
  if (context.uncertain) return { availability: "unknown", freshness: "unknown", coverage: "unknown" };
  if (source.availability === "unsupported" || source.availability === "out-of-scope") return { availability: "off", freshness: "off", coverage: "off" };
  const fresh = effectiveFreshness(source, context);
  const dated = fresh === "fresh" ? null : fresh === "stale" ? "attention" : "unknown";
  const availability = source.availability === "unavailable" ? "bad" : source.availability === "initializing" ? "unknown"
    : dated ?? (source.availability === "ok" ? "ok" : "attention");
  const coverage = source.availability === "ok" && source.complete ? dated ?? "ok" : source.availability === "partial" ? "attention" : "unknown";
  return { availability, freshness: dated ?? "ok", coverage };
}
const PROJECT_STATE_TONES = { running: "ok", paused: "off", stopped: "off" };
// DDEV's own words for a project that is neither running nor stopped.
const PROJECT_REASON_TONES = { starting: "attention", restarting: "attention", unhealthy: "bad", "project-directory-missing": "attention", "config-missing": "attention" };
const CONTAINER_STATE_TONES = { running: "ok", created: "off", paused: "off", exited: "off", restarting: "attention", removing: "attention", dead: "bad" };
const CONTAINER_HEALTH_TONES = { healthy: "ok", none: "off", starting: "attention", unhealthy: "bad" };
// A word outside the table, or no word, is unknown.
const toneOf = (table, key) => string(key) && Object.hasOwn(table, key) ? table[key] : "unknown";
export function recordTone(record, snapshot, context) {
  const source = snapshot.sources.find(v => v.id === record.sourceId);
  const dated = datedTone(source, context);
  if (dated) return dated;
  if (record.kind === "listener") return "ok";
  // A read definition is green for the read alone; its issues are listed apart.
  if (record.kind === "definition") return definitionCurrent(record.raw, source, context) && record.raw.definitionPresent === true ? "ok" : "unknown";
  if (record.kind === "container") return toneOf(CONTAINER_STATE_TONES, record.raw.state);
  if (record.kind === "project") return Object.hasOwn(PROJECT_STATE_TONES, record.raw.state) ? PROJECT_STATE_TONES[record.raw.state] : toneOf(PROJECT_REASON_TONES, record.raw.stateReason);
  if (!record.correlation || !correlationPresentation(record.correlation, snapshot, context).current) return "unknown";
  return { matched: "ok", "no-compatible-listener-observed": "attention", indeterminate: "unknown", unsupported: "off" }[record.correlation.outcome];
}
// The pill a project row leads with: the state word, dated once the source is
// not current, and its tone.
export function projectStatus(record, snapshot, context) {
  const dated = datedTone(snapshot.sources.find(v => v.id === record.sourceId), context);
  return { label: `${dated ? "Last known: " : ""}${projectState(record.raw)}`, tone: recordTone(record, snapshot, context) };
}
// A container's reported state and reported health are two reports with a tone
// each: running says nothing about health and unhealthy nothing about running.
export function containerStatus(record, snapshot, context) {
  const dated = datedTone(snapshot.sources.find(v => v.id === record.sourceId), context);
  return {
    state: { label: `${dated ? "Last reported: " : ""}${containerState(record.raw)}`, tone: recordTone(record, snapshot, context) },
    health: { label: `${dated ? "Last reported health" : "Reported health"}: ${containerHealth(record.raw)}`, tone: dated ?? toneOf(CONTAINER_HEALTH_TONES, record.raw.reportedHealth) }
  };
}
// An observed listener is presence and is stated as that.
export function listenerStatus(record, snapshot, context) {
  const tone = recordTone(record, snapshot, context);
  return { label: tone === "ok" ? "Listening" : "Last seen", tone };
}
// The listener count of a process stands for all its listeners, which only a
// complete observation supports: a fresh partial one keeps each listener's
// own green and leaves the count amber.
export function listenerGroupTone(snapshot, context) {
  const source = snapshot.sources.find(v => v.id === "native");
  return datedTone(source, context) ?? (source.availability === "ok" && source.complete ? "ok" : "attention");
}
// A live DDEV state is derived from the registry and the local engine. An
// unknown state carries its reason: DDEV's own word, or why it was not decided.
const PROJECT_REASONS = {
  starting: "Starting", unhealthy: "Unhealthy", restarting: "Restarting",
  "project-directory-missing": "Directory missing", "config-missing": "Configuration missing",
  "engine-unavailable": "Unknown: engine not available"
};
// Why a live state could not be determined. The code itself stays in the evidence.
const PROJECT_UNDECIDED = {
  "engine-unavailable": "The container engine did not answer.",
  "container-state-unmapped": "A container is in a state that DDEV's rules do not cover.",
  "container-duplicate": "More than one container claims the same role.",
  "health-unavailable": "The container engine did not report the health of a running container.",
  "db-omission-undetermined": "There is no database container, and AID cannot tell whether the project leaves it out on purpose.",
  "identity-conflict": "More than one project uses the same name or folder.",
  "global-overrides-unsupported": "DDEV has global override files, which AID does not read.",
  "global-directory-incomplete": "AID could not read DDEV's global settings completely.",
  "global-directory-unavailable": "AID could not read DDEV's global settings.",
  "global-directory-changed": "DDEV's global settings changed while AID read them."
};
export const projectUndecided = project => project.state === "unknown" && Object.hasOwn(PROJECT_UNDECIDED, project.stateReason) ? PROJECT_UNDECIDED[project.stateReason] : "";
export function projectDerived(project) {
  return ["derived-registry-engine", "registry-only", "engine-only"].includes(project.coverage);
}
export function projectState(project) {
  const labels = { running: "Running", paused: "Paused", stopped: "Stopped" };
  if (Object.hasOwn(labels, project.state)) return labels[project.state];
  if (string(project.stateReason) && project.stateReason !== "") {
    return Object.hasOwn(PROJECT_REASONS, project.stateReason) ? PROJECT_REASONS[project.stateReason] : "Unknown: could not be determined";
  }
  return `Unknown state (${safe(project.reportedState || project.state)})`;
}
export function missingSelectionMessage(record, source = null, context = null) {
  if (record.kind === "definition") {
    const eligible = source?.availability === "ok" && source.complete && context && effectiveFreshness(source, context) === "fresh";
    return source?.availability === "partial" || source?.availability === "ok" && !source.complete
      ? "Not in the latest reading, which was incomplete, so the job file may still be there. The older evidence stays here until you close it."
      : eligible ? "The job file is not in the current complete reading. A job loaded from elsewhere may still exist. The older evidence stays here until you close it."
        : "AID cannot tell whether the job file is still there. The older evidence stays here until you close it.";
  }
  return record.kind === "listener" && record.raw.processId === null
    ? "AID could not confirm which process owns this port, so it cannot follow it from one reading to the next. The older evidence stays here until you close it."
    : "No longer in the latest reading. The older evidence stays here until you close it.";
}
// A row may drop its repeated identity only directly below a shown row of the
// same confirmed process that displays the same name and meta.
export function continuesProcessGroup(record, previousShown) {
  return record.kind === "listener" && previousShown?.kind === "listener" && record.process?.identityAuthoritative === true &&
    record.raw.processId === previousShown.raw.processId && record.name === previousShown.name && record.meta === previousShown.meta;
}
export function exposurePresentation(exposure) {
  const reason = exposure.reason || "not-reported";
  const field = (value, hasUnknownValue = false) => unknown(hasUnknownValue && value === "unknown" ? null : value, reason);
  const result = {
    host: field(exposure.host), port: exposure.port === 0 ? unknown(null, reason) : String(exposure.port),
    mount: field(exposure.mount), listenerMode: field(exposure.listenerMode, true),
    targetType: field(exposure.targetType, true), target: field(exposure.target),
    scope: field(exposure.scope, true), scopeId: field(exposure.scopeId),
    support: exposure.supported ? "Supported" : `Unsupported (${safe(reason)})`
  };
  result.name = exposure.host && exposure.port && exposure.mount
    ? `${result.host}:${result.port}${result.mount}`
    : `Host ${result.host} · Port ${result.port} · Mount ${result.mount}`;
  const mode = exposure.listenerMode && exposure.listenerMode !== "unknown" ? result.listenerMode.toUpperCase() : result.listenerMode;
  result.meta = `Configured access: ${exposure.funnel === true ? "public" : exposure.funnel === false ? "tailnet only" : "unknown"} · ${result.scope} scope · ${mode}`;
  return result;
}
export function correlationPresentation(correlation, snapshot, context) {
  if (!correlation) return { label: "Match unclear", detail: "No match information", current: false };
  const labels = { matched: "Matching listener found", "no-compatible-listener-observed": "No matching listener found", indeterminate: "Match unclear", unsupported: "Not supported" };
  const sources = new Map(snapshot.sources.map(v => [v.id, v]));
  const complete = ["native", "tailscale"].every(id => {
    const s = sources.get(id);
    const e = correlation.evidence.find(v => v.sourceId === id);
    return s && s.availability === "ok" && s.complete && effectiveFreshness(s, context) === "fresh" &&
      e && e.freshness === "fresh" && e.generation === s.observationGeneration && e.observedAt === s.observationTime;
  });
  if ((correlation.outcome === "matched" || correlation.outcome === "no-compatible-listener-observed") && !complete) {
    return { label: `Last known: ${labels[correlation.outcome]}`, detail: "Current match unknown", current: false };
  }
  if (context.uncertain) return { label: `Last received: ${labels[correlation.outcome]}`, detail: "Current match unknown", current: false };
  return { label: labels[correlation.outcome], detail: safe(correlation.explanation), current: complete };
}
// The working directory of a listener's process tells where a local server was
// started. It is shown only for a confirmed process identity. "/" says nothing
// about a project and stays in Evidence only.
export function workingDirectory(process) {
  return process?.identityAuthoritative === true && string(process.cwd) && process.cwd !== "" && process.cwd !== "/" ? safe(process.cwd) : "";
}
// A route's target directory is the working directory shared by the processes
// of every matched listener. Without a match, or without one common known
// directory, there is none.
export function targetDirectory(correlation, listeners, processes) {
  if (!correlation || correlation.outcome !== "matched" || correlation.listenerIds.length === 0) return "";
  const directories = correlation.listenerIds.map(id => workingDirectory(processes.get(listeners.get(id)?.processId)));
  return directories.every(directory => directory === directories[0]) ? directories[0] : "";
}
// A project counts as active when its state is running or DDEV's starting,
// unhealthy or restarting. A project whose state could not be decided is
// listed with the others, even if containers of it run.
export function projectActive(project) {
  return project.state === "running" || ["starting", "unhealthy", "restarting"].includes(project.stateReason);
}
export function containerState(container) {
  return container.state === null ? "Unknown" : container.state[0].toUpperCase() + container.state.slice(1);
}
export function containerHealth(container) {
  return container.reportedHealth === null ? "Unknown" : container.reportedHealth === "none" ? "None reported" :
    container.reportedHealth[0].toUpperCase() + container.reportedHealth.slice(1);
}
export function containerPort(mapping) {
  const privatePort = `${mapping.privatePort}/${mapping.protocol.toUpperCase()}`;
  if (mapping.publicPort === null) return `${privatePort} · Not published`;
  const bind = mapping.bindAddress === null ? "Unknown address" : bracketHost(mapping.bindAddress, mapping.bindAddress.includes(":"));
  return `${bind}:${mapping.publicPort} → ${privatePort} · Published`;
}
export function containerPortsMessage(container, source, context) {
  if (container.ports.length) return container.ports.map(containerPort).join("\n");
  return source.availability === "ok" && source.complete && effectiveFreshness(source, context) === "fresh"
    ? "No port mappings reported" : "Ports unknown: no usable port entries in this reading";
}
const unreadableDefinitionIssues = new Set([
  "definition-binary-unsupported", "definition-canceled", "definition-depth-limit", "definition-duplicate-key",
  "definition-file-limit", "definition-malformed", "definition-token-limit", "definition-file-unavailable",
  "definition-file-not-regular", "definition-file-changed", "definition-total-byte-limit", "definition-file-byte-limit"
]);
function absentDeclaration(definition, fieldIssues) {
  if (definition.definitionPresent === null || definition.issues.some(code => unreadableDefinitionIssues.has(code))) return "Unknown: the job file could not be read";
  return definition.issues.some(code => fieldIssues.includes(code)) ? "Unknown: the setting is invalid" : "Not specified";
}
export function definitionCurrent(definition, source, context) {
  return ["ok", "partial"].includes(source.availability) && effectiveFreshness(source, context) === "fresh" &&
    definition.observedAt === source.observationTime;
}
export function definitionPresence(definition, source, context) {
  if (definition.definitionPresent === null) return "Unknown whether the file is there";
  const current = definitionCurrent(definition, source, context);
  return current ? definition.parseStatus === "empty-dictionary" ? "File read" : "Job file read" : "Read earlier; unknown whether it is still there";
}
export function definitionPresentation(definition) {
  const boolean = (value, codes) => value === null ? absentDeclaration(definition, codes) : value ? "Yes, as set in the job file" : "No, as set in the job file";
  const interval = definition.startInterval === null ? absentDeclaration(definition, ["definition-start-interval-invalid"])
    : `Every ${definition.startInterval} ${definition.startInterval === 1 ? "second" : "seconds"}`;
  const calendar = definition.startCalendarInterval === null ? absentDeclaration(definition, ["definition-calendar-invalid", "definition-calendar-limit"])
    : definition.startCalendarInterval.length ? definition.startCalendarInterval.map((entry, index) =>
      `Entry ${index + 1}: ${Object.keys(calendarFields).map(key => `${key[0].toUpperCase() + key.slice(1)} ${entry[key] === null ? "any (wildcard)" : entry[key]}`).join(" · ")}`).join("\n")
      : "No calendar entries";
  const kinds = {
    SuccessfulExit: "Last exit was successful", Crashed: "Job crashed", PathState: "A path exists",
    OtherJobEnabled: "Another job is enabled", NetworkState: "Network state (not implemented by macOS)"
  };
  const keepAlive = definition.keepAlive;
  const keepAliveLabel = keepAlive === null ? absentDeclaration(definition, ["definition-keep-alive-invalid"])
    : keepAlive.kind === "boolean" ? boolean(keepAlive.value, [])
      : `${keepAlive.conditions.length ? `Conditions: ${keepAlive.conditions.map(kind => kinds[kind]).join(", ")}` : "No known conditions"}. Their values are not shown.${keepAlive.omitted ? " Other conditions are not shown." : ""}`;
  const timers = [];
  if (definition.startInterval !== null) timers.push(interval);
  if (definition.startCalendarInterval !== null) timers.push(`${definition.startCalendarInterval.length} calendar ${definition.startCalendarInterval.length === 1 ? "entry" : "entries"}`);
  const summary = timers.length ? timers.join("\n")
    : absentDeclaration(definition, ["definition-start-interval-invalid", "definition-calendar-invalid", "definition-calendar-limit"]).startsWith("Unknown")
      ? "Schedule unknown" : "No interval or calendar schedule";
  return {
    disabled: boolean(definition.disabled, ["definition-disabled-invalid"]), interval, calendar,
    runAtLoad: boolean(definition.runAtLoad, ["definition-run-at-load-invalid"]), keepAlive: keepAliveLabel, summary,
    loaded: "Unknown: AID does not read loaded jobs", runtimePID: "Unknown: the job status was not read",
    effectiveEnabled: "Unknown: the job status and on/off state do not settle this",
    nextRun: "Unknown: the job file does not say when it runs next"
  };
}
// Exact names are associated only within the captured definitions scope and
// generation. The caller context is deliberately not identified as the GUI domain.
export function scheduledObservation(definition, snapshot, context) {
  const definitions = snapshot.sources.find(source => source.id === "launchd-definitions");
  const validLabel = definition.parseStatus === "parsed" && definition.definitionPresent === true && definition.label !== null;
  const currentDefinition = validLabel && !context.uncertain && ["ok", "partial"].includes(definitions.availability) &&
    effectiveFreshness(definitions, context) === "fresh" && definition.observedAt === definitions.observationTime;
  const observation = (key, sourceID, positive) => {
    const source = snapshot.sources.find(item => item.id === sourceID);
    const row = validLabel ? snapshot[key].find(item => item.label === definition.label && item.selectionScopeId === definitions.observationScopeId) : null;
    const current = Boolean(row && currentDefinition && row.selectionGeneration === definitions.observationGeneration &&
      row.scopeId === source.observationScopeId && effectiveFreshness(source, context) === "fresh" &&
      row.observedAt === source.observationTime && ["ok", "partial"].includes(source.availability) &&
      (positive(row) || source.availability === "ok" && source.complete));
    return { row: row ?? null, source, current };
  };
  const runtime = observation("launchdRuntime", "launchd-runtime", row => row.listed === true);
  const disabled = observation("launchdDisabled", "launchd-disabled", row => ["enabled", "disabled"].includes(row.overrideState));
  runtime.current &&= runtime.row.listed !== null;
  disabled.current &&= disabled.row.overrideState !== "unknown";
  const runtimeValue = row => row?.listed === true ? row.pid === null ? "Listed by launchctl, no process ID" : `PID ${row.pid} reported by launchctl`
    : row?.listed === false ? "Not listed by launchctl" : "No status reported";
  const overrideValue = row => row?.overrideState === "disabled" ? `Disabled in macOS (user ID ${row.uid})`
    : row?.overrideState === "enabled" ? `Enabled in macOS (user ID ${row.uid})`
      : row?.overrideState === "not-reported" ? `No on/off setting in macOS (user ID ${row.uid})` : "On/off state not read";
  const historical = (item, format) => item.row ? `${item.current ? "" : "Last seen: "}${format(item.row)}` : "Not read";
  const empty = definition.parseStatus === "empty-dictionary";
  const readCurrent = definitionCurrent(definition, definitions, context);
  const programMissing = definition.issues.includes("definition-program-missing");
  const programNotExecutable = definition.issues.includes("definition-program-not-executable");
  const programBroken = programMissing || programNotExecutable;
  const pathMissing = definition.issues.includes("definition-path-missing");
  const hasOtherIssues = definition.issues.some(code => !TARGET_DEFINITION_ISSUES.has(code));
  const exit78 = !empty && runtime.current && runtime.row.listed === true && runtime.row.pid === null && runtime.row.lastExit === 78;
  const classification = empty ? "Empty file; no job" : definition.parseStatus === "unparsed" ? "The job file could not be read as a property list"
    : definition.label === null ? "The job label is missing or invalid"
      : hasOtherIssues ? "Read, with problems in the file"
        : definition.issues.length ? "Read; target problem found" : "Read";
  const captions = [empty ? `${readCurrent ? "" : "Last read: "}Empty file · no job`
    : exit78 ? TARGET_STATUS.exit78
      : runtime.current ? runtimeValue(runtime.row) : "Status unknown"];
  if (!empty && disabled.current) captions.push(overrideValue(disabled.row));
  if (!empty && readCurrent && definition.disabled === true && (!disabled.current || disabled.row.overrideState === "not-reported")) {
    captions.push("Disabled in job file");
  }
  if (readCurrent && programMissing) captions.push(TARGET_STATUS.missingProgram);
  if (readCurrent && programNotExecutable) captions.push(TARGET_STATUS.notExecutable);
  if (readCurrent && pathMissing) captions.push(TARGET_STATUS.missingPath);
  if (hasOtherIssues || (!readCurrent && definition.issues.length)) captions.push("Problems in the job file");
  // The row's badges. The first surfaces current broken-target or exit-78
  // failures before the caller-context launchctl state; neither red nor green
  // survives once its source observation is dated or uncertain. The second
  // exists only for a current explicit GUI override and is never merged with
  // the first: an enabled override is green for the override alone, never for
  // the job.
  const status = empty ? { label: `${readCurrent ? "" : "Last read: "}No job`, tone: readCurrent ? "off" : "unknown" }
    : readCurrent && programMissing ? { label: "Broken: missing program", tone: "bad" }
      : readCurrent && programNotExecutable ? { label: "Broken: program not executable", tone: "bad" }
        : exit78 ? { label: "Failed (exit 78)", tone: "bad" }
          : readCurrent && pathMissing ? { label: "Warning: missing PATH", tone: "attention" }
            : !runtime.current ? { label: "Status unknown", tone: "unknown" }
              : runtime.row.listed === false ? { label: "Not listed (launchctl)", tone: "off" }
                : runtime.row.pid === null ? { label: "Listed, no process ID", tone: "present" } : { label: "Running (launchctl)", tone: "ok" };
  const explicit = !empty && disabled.current && ["enabled", "disabled"].includes(disabled.row.overrideState);
  const overrideTone = empty ? status.tone : !disabled.current ? "unknown" : disabled.row.overrideState === "enabled" ? "ok" : "off";
  const gui = explicit ? { label: `macOS: ${disabled.row.overrideState}`, tone: overrideTone } : null;
  const loaded = empty ? "Not applicable: the file defines no job" : runtime.current ? runtimeValue(runtime.row) : "Unknown: no current status for this job";
  const withRuntime = detail => runtime.current ? `${runtimeValue(runtime.row)} · ${detail}` : detail;
  const statusDetail = empty ? loaded
    : readCurrent && programMissing ? withRuntime(TARGET_STATUS.missingProgram)
      : readCurrent && programNotExecutable ? withRuntime(TARGET_STATUS.notExecutable)
        : exit78 ? TARGET_STATUS.exit78
          : readCurrent && pathMissing ? withRuntime(TARGET_STATUS.missingPath)
            : loaded;
  const lastExitValue = runtime.row?.lastExit;
  const lastExit = lastExitValue === null || lastExitValue === undefined || !runtime.row ? "No last exit reported" :
    `${lastExitValue < 0 ? `Signal ${-lastExitValue} (${lastExitValue})`
      : lastExitValue === 78 ? "78 (EX_CONFIG: configuration error, missing program or bad permissions)"
        : lastExitValue}, as launchctl last reported it; the time is not known${runtime.current ? "" : " (older reading)"}`;
  return {
    runtime, disabled, status, statusDetail, gui, overrideTone,
    lastExitTone: exit78 ? "bad" : null,
    issuesTone: readCurrent && programBroken ? "bad" : "attention",
    classification: `${readCurrent ? "" : "Last read: "}${classification}`, caption: captions.join(" · "),
    loaded,
    runtimePID: runtime.current ? runtime.row.pid === null ? "No running process reported" : String(runtime.row.pid) : "Unknown",
    runtimeEvidence: historical(runtime, runtimeValue), overrideEvidence: historical(disabled, overrideValue),
    override: empty ? "Not applicable: the file defines no job" : disabled.current ? overrideValue(disabled.row) : "Unknown: no current on/off state for this job",
    lastExit
  };
}
export function definitionIssueLabels(record) {
  const issues = new Set(record.raw.issues);
  if (record.ambiguous) issues.add("definition-label-ambiguous");
  return [...issues].map(code => `${code}: ${DEFINITION_ISSUES[code]}`).join("\n") || "None reported";
}
export function records(snapshot, view) {
  if (view === "scheduled") {
    const labels = new Map();
    for (const definition of snapshot.launchdDefinitions) if (definition.label !== null) labels.set(definition.label, (labels.get(definition.label) || 0) + 1);
    return snapshot.launchdDefinitions.map(definition => {
      const name = safe(definition.label ?? definition.fileName ?? "Unidentified job file");
      const ambiguous = definition.issues.includes("definition-label-ambiguous") || definition.label !== null && labels.get(definition.label) > 1;
      const presentation = definitionPresentation(definition);
      const record = { id: definition.id, kind: "definition", sourceId: definition.sourceId, raw: definition, name, ambiguous };
      record.search = `${name} ${safe(definition.fileName ?? "")} ${definition.parseStatus} ${definition.id} LaunchAgents Disabled StartInterval StartCalendarInterval RunAtLoad KeepAlive ${definition.keepAlive?.conditions.join(" ") ?? ""} ${Object.values(presentation).join(" ")} ${definitionIssueLabels(record)}`.toLowerCase();
      return record;
    }).sort((a, b) => compare(a.name.toLowerCase(), b.name.toLowerCase()) || compare(a.name, b.name) || compare(a.id, b.id));
  }
  if (view === "containers") {
    return snapshot.containers.map(container => {
      const name = container.names.length ? safe(container.names[0].replace(/^\//, "")) || "Name unknown" : "Name unknown";
      return { id: container.id, kind: "container", sourceId: container.sourceId, raw: container, name,
        search: safe(`${container.names.join(" ")} ${container.containerId} ${container.state ?? "unknown"} ${container.ports.map(containerPort).join(" ")}`).toLowerCase() };
    }).sort((a, b) => Number(b.raw.state === "running") - Number(a.raw.state === "running") ||
      compare(a.name.toLowerCase(), b.name.toLowerCase()) || compare(a.id, b.id));
  }
  const processes = new Map(snapshot.processes.map(v => [v.id, v]));
  if (view === "forwards") {
    const correlations = new Map(snapshot.correlations.filter(v => v.exposureId !== null).map(v => [v.exposureId, v]));
    const listenersByID = new Map(snapshot.listeners.map(v => [v.id, v]));
    return snapshot.exposures.map(exposure => {
      const presentation = exposurePresentation(exposure);
      const correlation = correlations.get(exposure.id);
      const directory = targetDirectory(correlation, listenersByID, processes);
      return {
        id: exposure.id, kind: "exposure", sourceId: exposure.sourceId, raw: exposure,
        correlation, name: presentation.name, address: presentation.target, meta: presentation.meta, directory,
        search: `${presentation.name} ${presentation.target} ${presentation.meta} ${directory}`.toLowerCase()
      };
    }).sort((a, b) => compare(safe(a.raw.scope), safe(b.raw.scope)) || compare(safe(a.raw.host), safe(b.raw.host)) || a.raw.port - b.raw.port || compare(safe(a.raw.mount), safe(b.raw.mount)) || compare(a.id, b.id));
  }
  const listeners = snapshot.listeners.map(listener => {
    const process = processes.get(listener.processId);
    const name = listener.reportedName ? safe(listener.reportedName) : process?.identityAuthoritative && process.displayLabel ? safe(process.displayLabel) : "Unknown";
    const meta = process ? `PID ${process.pid}${process.identityAuthoritative ? "" : " · Process not confirmed"}` : "Owner unknown";
    const location = address(listener);
    const directory = workingDirectory(process);
    return { id: listener.id, kind: "listener", sourceId: listener.sourceId, raw: listener, process, name, address: location, meta, directory, search: `${name} ${location} ${meta} ${directory}`.toLowerCase() };
  }).sort((a, b) => compare(a.name, b.name) || compare(a.process?.pid ?? Infinity, b.process?.pid ?? Infinity) || compare(a.raw.family, b.raw.family) || compare(a.raw.address, b.raw.address) || a.raw.port - b.raw.port || compare(a.id, b.id));
  // Active projects first, then the others, each by name without regard to case.
  const projects = snapshot.projects.map(project => ({
    id: project.id, kind: "project", sourceId: project.sourceId, raw: project, name: safe(project.name), address: safe(project.root),
    meta: "DDEV project", directory: "", search: `${safe(project.name)} ${safe(project.root)} DDEV project`.toLowerCase()
  })).sort((a, b) => Number(projectActive(b.raw)) - Number(projectActive(a.raw)) || compare(a.name.toLowerCase(), b.name.toLowerCase()) || compare(a.name, b.name) || compare(a.id, b.id));
  return [...listeners, ...projects];
}
export function filtered(rows, query) {
  const literal = safe(query).toLowerCase();
  return literal ? rows.filter(row => row.search.includes(literal)) : rows;
}
export function countLabel(snapshot, view, all, shown, query, uncertain) {
  const prefix = uncertain ? "Last received: " : "";
  const hasFilter = query !== "";
  const parts = [];
  if (view === "services") {
    if (observationKnown(snapshot.sources.find(v => v.id === "native"))) {
      const listeners = all.filter(v => v.kind === "listener");
      const visible = shown.filter(v => v.kind === "listener");
      const processes = new Set(listeners.filter(v => v.process?.identityAuthoritative).map(v => v.process.id));
      const n = hasFilter ? `${visible.length} of ${listeners.length}` : String(listeners.length);
      parts.push(`${n} ${listeners.length === 1 ? "listener" : "listeners"} across ${processes.size} identified ${processes.size === 1 ? "process" : "processes"}`);
    }
    if (observationKnown(snapshot.sources.find(v => v.id === "ddev"))) {
      const n = all.filter(v => v.kind === "project").length;
      const visible = shown.filter(v => v.kind === "project").length;
      parts.push(`${hasFilter ? `${visible} of ${n}` : n} DDEV ${n === 1 ? "project" : "projects"}`);
    }
  } else if (observationKnown(snapshot.sources.find(v => v.id === "tailscale"))) {
    parts.push(`${hasFilter ? `${shown.length} of ${all.length}` : all.length} ${all.length === 1 ? "route" : "routes"}`);
  }
  return parts.length ? prefix + parts.join(" · ") : "Counts appear after the first reading";
}
