// Synthetic transport examples; never observations from the host.
export const ID = c => c.repeat(64);
export const START = Date.parse("2026-10-01T12:00:00Z");
export const stamp = delta => new Date(START + delta).toISOString();
export function definition(id = "a".repeat(63) + "1", extra = {}) {
  return { id, sourceId: "launchd-definitions", definitionPresent: true, label: "sample.interval",
    fileName: `sample-${id.slice(0, 8)}.plist`, parseStatus: "parsed",
    disabled: null, startInterval: null, startCalendarInterval: null, runAtLoad: null, keepAlive: null,
    issues: [], observedAt: stamp(0), ...extra };
}
export function snapshot(delta = 0) {
  const observedAt = stamp(delta);
  const source = (id, interval) => ({
    id, version: null, executablePath: null, resolvedExecutablePath: null, availability: "ok", freshness: "fresh",
    complete: true, coverage: id === "native" ? "synthetic-current-user" : "synthetic-configured-scope",
    lastAttempt: observedAt, lastSuccess: observedAt, observationTime: observedAt,
    observationScopeId: ({ containers: ID("e"), "launchd-definitions": ID("8"), "launchd-runtime": ID("6"), "launchd-disabled": ID("7") })[id] ?? null, observationGeneration: 1,
    durationMillis: 2, intervalMillis: interval, ttlMillis: interval * 3, recordCount: 1, diagnostics: []
  });
  return {
    schemaVersion: "7", collectorInstance: "synthetic-instance", generation: 1, generatedAt: observedAt, mode: "fixture",
    host: { id: "synthetic-host", os: "fixture", architecture: "synthetic", collectorVersion: "0.1.0", bootId: "synthetic-boot", bootIdReason: null },
    sources: [source("native", 5000), source("tailscale", 30000), source("ddev", 30000), { ...source("containers", 30000), recordCount: 3,
      availability: "partial", complete: false, diagnostics: [{ code: "synthetic-missing-fields", message: "One synthetic container has unreported fields." }] },
      { ...source("launchd-definitions", 30000), recordCount: 6, availability: "partial", complete: false,
        diagnostics: [{ code: "synthetic-definition-issues", message: "Some synthetic declarations are unreadable or ambiguous." }] },
      { ...source("launchd-runtime", 30000), recordCount: 3 }, { ...source("launchd-disabled", 30000), recordCount: 3 }],
    launchdDefinitions: [
      definition("a".repeat(63) + "1", { disabled: false, startInterval: 300, runAtLoad: true, issues: ["definition-label-ambiguous"], observedAt }),
      definition("b".repeat(63) + "1", { label: "sample.calendar", startCalendarInterval: [
        { minute: 15, hour: 9, day: null, weekday: 1, month: null },
        { minute: null, hour: 18, day: 1, weekday: null, month: 12 }], observedAt }),
      definition("c".repeat(63) + "1", { label: "sample.conditions", disabled: true, runAtLoad: false,
        keepAlive: { kind: "conditional", value: null, conditions: ["NetworkState", "PathState", "SuccessfulExit"], omitted: true },
        issues: ["definition-network-state-unimplemented", "definition-keep-alive-omitted"], observedAt }),
      definition("d".repeat(63) + "1", { fileName: "sample.binary.plist", parseStatus: "unparsed", label: null, issues: ["definition-binary-unsupported"], observedAt }),
      definition("e".repeat(63) + "1", { keepAlive: { kind: "boolean", value: true, conditions: [], omitted: false },
        issues: ["definition-label-ambiguous"], observedAt }),
      definition("f".repeat(63) + "1", { fileName: "sample.unreadable.plist", parseStatus: "unparsed", definitionPresent: null, label: null, issues: ["definition-file-unavailable"], observedAt })
    ],
    launchdRuntime: [
      { id: "a".repeat(63) + "2", sourceId: "launchd-runtime", label: "sample.interval", uid: 501, scopeId: ID("6"), selectionScopeId: ID("8"), selectionGeneration: 1, observedAt, context: "caller", listed: true, pid: 707, lastExit: 0 },
      { id: "b".repeat(63) + "2", sourceId: "launchd-runtime", label: "sample.calendar", uid: 501, scopeId: ID("6"), selectionScopeId: ID("8"), selectionGeneration: 1, observedAt, context: "caller", listed: false, pid: null, lastExit: null },
      { id: "c".repeat(63) + "2", sourceId: "launchd-runtime", label: "sample.conditions", uid: 501, scopeId: ID("6"), selectionScopeId: ID("8"), selectionGeneration: 1, observedAt, context: "caller", listed: true, pid: null, lastExit: -15 }
    ],
    launchdDisabled: [
      { id: "a".repeat(63) + "3", sourceId: "launchd-disabled", label: "sample.interval", uid: 501, scopeId: ID("7"), selectionScopeId: ID("8"), selectionGeneration: 1, observedAt, context: "gui", overrideState: "not-reported" },
      { id: "b".repeat(63) + "3", sourceId: "launchd-disabled", label: "sample.calendar", uid: 501, scopeId: ID("7"), selectionScopeId: ID("8"), selectionGeneration: 1, observedAt, context: "gui", overrideState: "disabled" },
      { id: "c".repeat(63) + "3", sourceId: "launchd-disabled", label: "sample.conditions", uid: 501, scopeId: ID("7"), selectionScopeId: ID("8"), selectionGeneration: 1, observedAt, context: "gui", overrideState: "enabled" }
    ],
    containers: [
      { id: "a".repeat(63) + "0", sourceId: "containers", engineId: ID("e"), containerId: ID("f"), names: ["/sample-api", "/sample-alias"], state: "running", reportedHealth: "healthy",
        ports: [{ privatePort: 8080, protocol: "tcp", publicPort: 18080, bindAddress: "127.0.0.1" }, { privatePort: 8081, protocol: "tcp", publicPort: 18081, bindAddress: null }], observedAt },
      { id: "b".repeat(63) + "0", sourceId: "containers", engineId: ID("e"), containerId: ID("d"), names: ["/sample-cache"], state: "exited", reportedHealth: "none",
        ports: [{ privatePort: 6379, protocol: "tcp", publicPort: null, bindAddress: null }], observedAt },
      { id: "c".repeat(63) + "0", sourceId: "containers", engineId: ID("e"), containerId: ID("9"), names: [], state: null, reportedHealth: null, ports: [], observedAt }
    ],
    processes: [{
      id: ID("1"), sourceId: "native", hostId: "synthetic-host", bootId: "synthetic-boot", pid: 101, ppid: 1, uid: 501,
      startTime: observedAt, startTimeReason: null, identityAuthoritative: true,
      displayLabel: "worker-preview", displayLabelReason: null, displayLabelProvenance: "ps-comm-process-controlled", displayLabelTruncated: false,
      executablePath: "/fixture/tools/server", executablePathReason: null, cwd: "/fixture/project", cwdReason: null, observedAt
    }],
    listeners: [{
      id: ID("2"), sourceId: "native", processId: ID("1"), processReason: null,
      reportedName: "worker-preview", reportedNameProvenance: "lsof-command-display", reportedNameReason: null,
      protocol: "tcp", family: "IPv4", address: "127.0.0.1", port: 4317, observedAt
    }],
    projects: [{ id: ID("3"), sourceId: "ddev", name: "sample-project", root: "/fixture/project", state: "paused", stateReason: null, reportedState: "paused", urls: ["https://fixture.test"], locality: "synthetic", coverage: "synthetic-fixture-only", observedAt }],
    exposures: [{
      id: ID("4"), sourceId: "tailscale", scope: "node", scopeId: "fixture", host: "fixture.example", port: 8443, mount: "/",
      listenerMode: "https", targetType: "http-proxy", target: "http://127.0.0.1:4317", funnel: false, supported: true, reason: null, observedAt
    }],
    correlations: [{
      id: ID("5"), exposureId: ID("4"), listenerIds: [ID("2")], processIds: [], projectIds: [], outcome: "matched",
      method: "synthetic-fixture", explanation: "Synthetic fixture evidence; no backend health was tested.", coverage: "synthetic-current-user",
      evidence: ["native", "tailscale"].map(sourceId => ({ sourceId, generation: 1, observedAt, freshness: "fresh" }))
    }]
  };
}

export function unconfirmedSnapshot(delta = 0) {
  const data = snapshot(delta);
  data.host.bootId = null;
  data.host.bootIdReason = "boot-identity-unavailable";
  data.processes = [];
  data.listeners[0].id = ID(delta === 0 ? "6" : "7");
  data.listeners[0].processId = null;
  data.listeners[0].processReason = "identity-unconfirmed";
  data.sources[0].recordCount = 1;
  data.generation = delta === 0 ? 1 : 2;
  data.sources.forEach(source => { source.observationGeneration = data.generation; });
  data.correlations[0].listenerIds = [data.listeners[0].id];
  data.correlations[0].evidence.forEach(evidence => { evidence.generation = data.generation; });
  return data;
}
export function unsupportedSnapshot() {
  const data = snapshot();
  const exposure = data.exposures[0];
  Object.assign(exposure, { host: "", port: 0, mount: "", listenerMode: "", targetType: "unknown", target: "", funnel: null, supported: false, reason: "unsupported-handler" });
  data.correlations[0].outcome = "unsupported";
  return data;
}
export function emptySnapshot() {
  const data = snapshot();
  for (const name of ["processes", "listeners", "projects", "exposures", "correlations", "containers", "launchdDefinitions", "launchdRuntime", "launchdDisabled"]) data[name] = [];
  data.sources.forEach(source => { source.recordCount = 0; });
  return data;
}
