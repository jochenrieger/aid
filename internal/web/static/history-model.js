// Net differences between received observations, not a complete event log.
// Only bounded detached projections survive a call. No browser APIs or storage.
import { AVAILABILITY, SOURCE_NAMES, effectiveFreshness, safe } from "./model.js";

const ENTRY_LIMIT = 200;
const RECORD_LIMIT = 10000;
const TEXT_LIMIT = 120;
const PORT_LIMIT = 10000;
const PORT_DETAIL_LIMIT = 8;
const CONTAINER_STATES = ["created", "running", "paused", "restarting", "exited", "removing", "dead"];
const opaqueID = value => typeof value === "string" && /^[a-f0-9]{64}$/.test(value);
export const HISTORY_SOURCE_IDS = Object.freeze(["native", "tailscale", "ddev", "containers"]);
const known = (value, choices) => choices.includes(value) ? value : "unknown";
const equal = (a, b) => JSON.stringify(a) === JSON.stringify(b);
const bounded = value => typeof value === "string" && value.length <= TEXT_LIMIT;
const label = value => Array.from(safe(String(value ?? ""))).slice(0, TEXT_LIMIT).join("");
const shortName = (value, fallback) => {
  if (typeof value !== "string" || /^[a-z][a-z0-9+.-]*:\/\//i.test(value)) return fallback;
  // argv[0] can name a full executable path. Keep only the basename.
  return value.split(/[\\/]/).at(-1) || fallback;
};
const timestamp = value => {
  const time = typeof value === "number" ? value : typeof value === "string" ? Date.parse(value) : NaN;
  return Number.isFinite(time) && Math.abs(time) <= 8640000000000000 ? new Date(time).toISOString() : null;
};

export const HISTORY_REASONS = Object.freeze({
  uncertain: "Refresh continuity is uncertain. Waiting for a newer complete observation.",
  "source-not-ready": "Source observations are unavailable, partial or incomplete.",
  "not-fresh": "Source observations are stale or their freshness is unknown.",
  "observation-order": "Source observation order is inconsistent. Changes cannot be compared.",
  "observation-gap": "Observations are separated by the previous freshness limit.",
  "source-changed": "Source version or coverage scope changed.",
  "engine-changed": "The observed engine namespace changed. Container changes cannot be compared across engines.",
  "record-limit": "History coverage exceeded its 10,000-record source limit.",
  "port-limit": "Container history exceeded its 10,000-input-port baseline limit.",
  "invalid-metadata": "Source metadata exceeds the history contract or is invalid.",
  "identity-limit": "Dashboard identity exceeds the history limit. Session history was cleared.",
  "unconfirmed-listeners": "Unconfirmed listeners are omitted. Listener changes cannot be compared safely.",
  "awaiting-observation": "Waiting for the first complete fresh observation.",
  "awaiting-newer": "Waiting for a newer complete observation to establish a baseline."
});

export function emptyHistory() {
  return { identity: null, entries: [], sources: {}, nextId: 1, restartKey: null };
}

function initialSource() {
  return { status: "waiting", reason: "awaiting-observation", coverage: null, omittedListeners: 0,
    generation: 0, observedAt: null, observationKey: null, barrier: -1,
    records: [], recordsGeneration: null, ttlMillis: 0, continuity: null };
}

// URL is used only as a standard, synchronous IP-literal parser. No URL,
// hostname, path or browser/network operation survives this projection.
function canonicalBind(value) {
  if (value === null) return null;
  if (typeof value !== "string" || value.length > 64) return undefined;
  const ipv4 = text => text.split(".").length === 4 && text.split(".").every(part =>
    /^(0|[1-9][0-9]{0,2})$/.test(part) && Number(part) <= 255);
  if (!value.includes(":")) return ipv4(value) ? value : undefined;
  // The character set also rejects a zoned address, which is invalid metadata.
  if (!/^[0-9a-f:.]+$/i.test(value) || (value.includes(".") && !ipv4(value.slice(value.lastIndexOf(":") + 1)))) return undefined;
  try {
    const text = new URL(`http://[${value}]/`).hostname.slice(1, -1);
    // Go's netip text, which the collector's reducer uses, prints an
    // IPv4-mapped address with a dotted tail.
    const mapped = /^::ffff:([0-9a-f]{1,4}):([0-9a-f]{1,4})$/.exec(text);
    if (!mapped) return text;
    const high = parseInt(mapped[1], 16), low = parseInt(mapped[2], 16);
    return `::ffff:${high >> 8}.${high & 255}.${low >> 8}.${low & 255}`;
  } catch {
    return undefined;
  }
}

function projectPorts(ports) {
  if (!Array.isArray(ports) || ports.length > 256) return null;
  const tuples = new Map();
  const port = value => Number.isSafeInteger(value) && value >= 1 && value <= 65535;
  for (const raw of ports) {
    if (!raw || !port(raw.privatePort) || !["tcp", "udp", "sctp"].includes(raw.protocol) ||
        !(raw.publicPort === null || port(raw.publicPort))) return null;
    const bindAddress = canonicalBind(raw.bindAddress);
    if (bindAddress === undefined) return null;
    const tuple = { privatePort: raw.privatePort, protocol: raw.protocol, publicPort: raw.publicPort, bindAddress };
    tuples.set(JSON.stringify(tuple), tuple);
  }
  const compare = (a, b) => a < b ? -1 : a > b ? 1 : 0;
  return [...tuples.values()].sort((a, b) => a.privatePort - b.privatePort || compare(a.protocol, b.protocol) ||
    (a.publicPort ?? 0) - (b.publicPort ?? 0) || compare(a.bindAddress ?? "", b.bindAddress ?? ""));
}

function entryValue(record) {
  if (!record) return null;
  if (record.domain !== "container") return { ...record.value };
  // Entry presentation is a detached preview, not the complete comparison
  // baseline: {state, ports(max 8), portCount, portsTruncated} on each side.
  const { state, ports } = record.value;
  return { state, ports: ports.slice(0, PORT_DETAIL_LIMIT).map(tuple => ({ ...tuple })),
    portCount: ports.length, portsTruncated: ports.length > PORT_DETAIL_LIMIT };
}

function projectRecords(snapshot, id, observationScopeId) {
  const rows = id === "native" ? snapshot.listeners : id === "ddev" ? snapshot.projects : id === "containers" ? snapshot.containers : snapshot.exposures;
  if (rows.length > RECORD_LIMIT) return { records: [], omitted: 0, reason: "record-limit" };
  const processes = id === "native"
    ? new Map(snapshot.processes.filter(process => process.identityAuthoritative).map(process => [process.id, process])) : null;
  let omitted = 0;
  let inputPorts = 0;
  const seen = new Set();
  const records = [];
  for (const row of rows) {
    if (!opaqueID(row.id) || row.sourceId !== id || (id === "containers" && seen.has(row.id))) {
      return { records: [], omitted, reason: "invalid-metadata" };
    }
    if (id === "containers") seen.add(row.id);
    if (id === "native") {
      const process = processes.get(row.processId);
      if (!process) { omitted++; continue; }
      records.push({ id: row.id, domain: "listener", label: label(`${shortName(row.reportedName || process.displayLabel, "Listener")} (port ${row.port})`),
        value: { port: row.port, family: known(row.family, ["IPv4", "IPv6"]), protocol: known(row.protocol, ["tcp", "udp"]) } });
    } else if (id === "ddev") {
      records.push({ id: row.id, domain: "project", label: label(shortName(row.name, "Project")),
        value: { state: known(row.state, ["running", "paused", "stopped"]) } });
    } else if (id === "containers") {
      if (!opaqueID(observationScopeId) || row.engineId !== observationScopeId ||
          !(row.state === null || CONTAINER_STATES.includes(row.state)) || !Array.isArray(row.ports)) {
        return { records: [], omitted, reason: "invalid-metadata" };
      }
      inputPorts += row.ports.length;
      if (inputPorts > PORT_LIMIT) return { records: [], omitted, reason: "port-limit" };
      const ports = projectPorts(row.ports);
      if (ports === null) return { records: [], omitted, reason: "invalid-metadata" };
      const fallback = `Container ${row.id.slice(0, 12)}`;
      records.push({ id: row.id, domain: "container", label: label(shortName(row.names?.[0], fallback)),
        value: { state: row.state, ports } });
    } else {
      const host = bounded(row.host) && /^[a-z0-9._:\[\]-]+$/i.test(row.host) ? row.host : "Configured route";
      records.push({ id: row.id, domain: "configured-route", label: label(`${host} (port ${row.port})`),
        value: { port: row.port, mode: known(row.listenerMode, ["http", "https", "tcp", "tls-terminated-tcp"]),
          funnel: typeof row.funnel === "boolean" ? row.funnel : null } });
    }
  }
  records.sort((a, b) => a.id < b.id ? -1 : a.id > b.id ? 1 : 0);
  return { records, omitted, reason: null };
}

function append(state, entry, now) {
  state.entries.push({ id: state.nextId++, entityId: null, before: null, after: null,
    previousObservedAt: null, observedAt: null, ...entry, detectedAt: timestamp(now) });
  if (state.entries.length > ENTRY_LIMIT) state.entries.shift();
}

function gap(state, source, reason, id, previousObservedAt, observedAt, now) {
  if (source.status !== "gap" && source.status !== "waiting") {
    append(state, { domain: "source-coverage", kind: "observation-gap", sourceId: id,
      label: SOURCE_NAMES[id], after: { reason }, previousObservedAt, observedAt }, now);
  }
  source.status = source.status === "waiting" ? "waiting" : "gap";
  source.reason = reason;
  source.barrier = Math.max(source.barrier, source.generation);
}

/** Input is DashboardClient's validated state. Filtering and hiding are irrelevant.
 * A read exposing a gap becomes the recovery barrier. A later eligible read
 * establishes a baseline; it never claims changes across that gap.
 */
export function updateHistory(previous, client) {
  if (!client.active || !client.snapshot) return emptyHistory();
  const snapshot = client.snapshot;
  const parts = [snapshot.collectorInstance, snapshot.host.id, snapshot.host.bootId];
  if (parts.some(value => value !== null && !bounded(value))) {
    const cleared = emptyHistory();
    cleared.sources = Object.fromEntries(HISTORY_SOURCE_IDS.map(id => [id, { ...initialSource(), reason: "identity-limit" }]));
    return cleared;
  }
  const identity = { collectorInstance: parts[0], hostId: parts[1], bootId: parts[2] };
  const restartKey = client.restart ? JSON.stringify([identity.collectorInstance, snapshot.generation]) : null;
  const reset = !equal(previous.identity, identity) || (client.restart && restartKey !== previous.restartKey);
  const base = reset ? emptyHistory() : previous;
  // The entry objects are kept across updates: trend-model.js tells a new
  // entry from a held one by identity.
  const state = { ...base, identity, restartKey: client.restart ? restartKey : base.restartKey,
    entries: [...base.entries], sources: { ...base.sources } };

  for (const id of HISTORY_SOURCE_IDS) {
    const raw = snapshot.sources.find(source => source.id === id);
    const old = base.sources[id] || initialSource();
    const source = { ...old };
    state.sources[id] = source;
    const context = { now: client.now, uncertain: client.uncertain };
    const observedAt = timestamp(raw?.observationTime);
    const observationKey = typeof raw?.observationTime === "string" && raw.observationTime.length <= 64 ? raw.observationTime : null;
    const generation = raw?.observationGeneration;
    const validEngineScope = id !== "containers" || raw &&
      (raw.observationScopeId === null || opaqueID(raw.observationScopeId)) &&
      (!["ok", "partial"].includes(raw.availability) || opaqueID(raw.observationScopeId));
    const validMetadata = raw && Number.isSafeInteger(generation) && generation >= 0 &&
      validEngineScope &&
      bounded(raw.coverage) && (raw.version === null || bounded(raw.version)) &&
      Number.isSafeInteger(raw.ttlMillis) && raw.ttlMillis > 0 &&
      (raw.observationTime === null || (observedAt !== null && observationKey !== null)) &&
      timestamp(client.now) !== null;
    const fresh = effectiveFreshness(raw, context);
    // The server expires at >= TTL, so use that boundary even if a cached
    // presentation helper still reports fresh at exactly TTL.
    const effective = fresh === "fresh" && raw && client.now - Date.parse(observedAt) >= raw.ttlMillis ? "stale" : fresh;
    const coverage = { availability: raw && Object.hasOwn(AVAILABILITY, raw.availability) ? raw.availability : "unavailable",
      freshness: known(effective, ["fresh", "stale"]), complete: raw?.complete === true,
      scope: label(raw?.coverage), version: raw?.version === null || !raw ? null : label(raw.version) };
    source.coverage = coverage;
    if (old.coverage && !equal(old.coverage, coverage)) {
      append(state, { domain: "source-coverage", kind: "coverage-changed", sourceId: id,
        label: SOURCE_NAMES[id], before: { ...old.coverage }, after: { ...coverage },
        previousObservedAt: old.observedAt, observedAt }, client.now);
    }
    const projection = projectRecords(snapshot, id, raw?.observationScopeId);
    source.omittedListeners = projection.omitted;
    const reversed = Number.isSafeInteger(generation) && (generation < old.generation ||
      (observedAt !== null && old.observedAt !== null && Date.parse(observedAt) < Date.parse(old.observedAt)));
    const sameGenerationChanged = generation === old.generation && old.recordsGeneration === generation &&
      (observationKey !== old.observationKey || !equal(projection.records, old.records));
    // Compare exact bounded keys, not their escaped/truncated display labels.
    const continuity = validMetadata ? { scope: raw.coverage, version: raw.version,
      ...(id === "containers" ? { observationScopeId: raw.observationScopeId } : {}) } : null;
    const changedScope = old.continuity && continuity && !equal(old.continuity, continuity);
    const changedEngine = id === "containers" && old.continuity && continuity &&
      old.continuity.observationScopeId !== continuity.observationScopeId;
    const timeGap = old.recordsGeneration !== null && generation > old.generation && observedAt !== null &&
      Date.parse(observedAt) - Date.parse(old.observedAt) >= old.ttlMillis;
    const reason = !validMetadata ? "invalid-metadata" : changedEngine ? "engine-changed"
      : reversed || sameGenerationChanged ? "observation-order"
      : client.uncertain ? "uncertain" : changedScope ? "source-changed"
      : coverage.availability !== "ok" || !coverage.complete ? "source-not-ready"
      : effective !== "fresh" ? "not-fresh" : projection.reason ? projection.reason
      : projection.omitted > 0 ? "unconfirmed-listeners" : timeGap ? "observation-gap" : null;
    if (Number.isSafeInteger(generation) && generation >= old.generation) {
      source.generation = generation;
      if (!reversed && !sameGenerationChanged && observedAt !== null) {
        source.observedAt = observedAt;
        source.observationKey = observationKey;
      }
    }
    if (continuity) source.continuity = continuity;
    if (reason) {
      gap(state, source, reason, id, old.observedAt, observedAt, client.now);
      continue;
    }
    if ((old.status === "gap" || old.status === "waiting") && generation <= old.barrier) {
      source.reason = "awaiting-newer";
      continue;
    }
    if (old.status === "baseline" || old.status === "tracking") {
      if (generation === old.generation) continue;
      const before = new Map(old.records.map(record => [record.id, record]));
      const after = new Map(projection.records.map(record => [record.id, record]));
      for (const entityId of [...new Set([...before.keys(), ...after.keys()])].sort()) {
        const a = before.get(entityId), b = after.get(entityId);
        const kinds = !a ? ["observed-added"] : !b ? ["observed-removed"] : id === "containers" ? [
          ...(a.value.state !== null && b.value.state !== null && a.value.state !== b.value.state ? ["reported-state-changed"] : []),
          ...(!equal(a.value.ports, b.value.ports) ? ["port-mappings-changed"] : [])
        ] : !equal(a.value, b.value) ? ["state-changed"] : [];
        for (const kind of kinds) append(state, { domain: (b || a).domain, kind, sourceId: id, entityId,
          label: (b || a).label, before: entryValue(a), after: entryValue(b),
          previousObservedAt: old.observedAt, observedAt }, client.now);
      }
      source.status = "tracking";
    } else {
      append(state, { domain: "source-coverage", kind: "baseline-established", sourceId: id,
        label: SOURCE_NAMES[id], observedAt }, client.now);
      source.status = "baseline";
    }
    source.reason = null;
    source.records = projection.records;
    source.recordsGeneration = generation;
    source.ttlMillis = raw.ttlMillis;
  }
  return state;
}
