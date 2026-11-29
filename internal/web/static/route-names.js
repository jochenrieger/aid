// Readable names for configured routes. A default comes only from the current
// correlation and the confirmed process evidence a snapshot already holds; a
// friendly name is the user's saved name, which belongs to the dashboard's
// service (names-model.js projects it) and is proven by the route's whole
// configured identity. No DOM, transport, storage or host access: no file is
// read, no bundle is inspected and no service is inferred from a port.
import { correlationPresentation, effectiveFreshness, exposurePresentation, safe, unknown } from "./model.js";

const filled = value => typeof value === "string" && value !== "";
const pathParts = path => path.split("/").filter(part => part !== "");

// The bundle named in an absolute process label, without its extension:
// /Applications/Example.app/Contents/MacOS/Example gives Example. Only a
// component followed by a separator counts, so a cut label cannot shorten it.
// Of nested bundles the innermost is taken: it is the one that holds the
// executable the label names.
export function appBundleName(label) {
  if (!filled(label) || !label.startsWith("/")) return null;
  const parts = label.split("/");
  for (let index = parts.length - 2; index > 0; index--) {
    const name = parts[index].endsWith(".app") ? parts[index].slice(0, -4).trim() : "";
    if (name !== "") return name;
  }
  return null;
}

// Root's own home directory, by its usual paths.
const ROOT_HOMES = new Set(["root", "var/root", "private/var/root"]);
// The last component of a working directory when it can name a service:
// /workspace/example gives example. The root, a home directory (/Users/alice,
// /home/alice) and the directories that hold them say nothing about what runs
// there.
export function directoryName(cwd) {
  if (!filled(cwd) || !cwd.startsWith("/")) return null;
  const parts = pathParts(cwd);
  if (parts.length === 0 || ROOT_HOMES.has(parts.join("/"))) return null;
  if ((parts[0] === "Users" || parts[0] === "home") && parts.length <= 2) return null;
  const name = parts.at(-1).trim();
  return name === "" || name === "." || name === ".." ? null : name;
}

// The records one route's candidates are resolved against. The overview
// builds it once for all routes.
export function routeLookup(snapshot) {
  return {
    listeners: new Map(snapshot.listeners.map(listener => [listener.id, listener])),
    processes: new Map(snapshot.processes.map(process => [process.id, process]))
  };
}

// The default name of a route and where it comes from, or the reason there is
// none. A name exists only on a current matched correlation whose supplied
// candidates all resolve to one confirmed process: listeners of the same
// process count once, and no candidate is ranked or left out to get there.
export function derivedRouteName(correlation, snapshot, context, lookup = routeLookup(snapshot)) {
  const none = reason => ({ name: null, provenance: null, reason });
  if (!correlation) return none("no-correlation");
  if (correlation.outcome !== "matched") return none("not-matched");
  if (!correlationPresentation(correlation, snapshot, context).current) return none("not-current");
  if (correlation.listenerIds.length === 0) return none("no-candidates");
  let process = null;
  for (const id of correlation.listenerIds) {
    const listener = lookup.listeners.get(id);
    if (!listener) return none("candidate-missing");
    const owner = lookup.processes.get(listener.processId);
    if (owner?.identityAuthoritative !== true) return none("identity-unconfirmed");
    if (process !== null && process.id !== owner.id) return none("multiple-processes");
    process = owner;
  }
  const app = appBundleName(process.displayLabel);
  if (app !== null) return { name: app, provenance: "app-bundle", reason: null };
  const directory = directoryName(process.cwd);
  return directory === null ? none("no-useful-name") : { name: directory, provenance: "working-directory", reason: null };
}

// A route record is current while its source is fresh and the record carries
// that observation's time. A name on any other record names dated evidence.
export function routeCurrent(exposure, snapshot, context) {
  const source = snapshot.sources.find(value => value.id === "tailscale");
  return !context.uncertain && ["ok", "partial"].includes(source.availability) &&
    effectiveFreshness(source, context) === "fresh" && exposure.observedAt === source.observationTime;
}

const NO_NAME = {
  "no-correlation": "None: no correlation evidence supplied",
  "not-matched": "None: the route has no matched listener",
  "not-current": "None: the match is not current evidence, and no earlier name is kept",
  "no-candidates": "None: no listener candidate supplied",
  "candidate-missing": "None: a supplied listener candidate is not in this snapshot",
  "identity-unconfirmed": "None: a candidate has no confirmed process identity",
  "multiple-processes": "None: the candidates belong to more than one process, and none is ranked",
  "no-useful-name": "None: the process label names no app bundle, and the working directory is unknown, the root or a home directory"
};
const DERIVATIONS = {
  "app-bundle": "From the app bundle named in the process label of the one confirmed process behind every supplied candidate. No file was read.",
  "working-directory": "From the last component of the working directory of the one confirmed process behind every supplied candidate."
};
// saved is the key of the user's saved name: the page's data-named attribute
// and its stylesheet read it. Where the name is kept is the service's matter
// and no property of the naming.
const SOURCES = {
  saved: { indicator: "Named by you", provenance: "Friendly name given by you. It is not an observation." },
  "app-bundle": { indicator: "Name from the matched process's app bundle", provenance: "Derived default" },
  "working-directory": { indicator: "Name from the matched process's working directory", provenance: "Derived default" },
  configured: { indicator: "", provenance: "Configured route address; no name is derived" }
};
const DATED = {
  indicator: "Named by you · names the route as last observed",
  provenance: "Friendly name given by you. It names the route as last observed; the current configuration is unknown."
};

// What a route is called on the page. alias is the saved name the page could
// confirm for this route, or null. It wins over the derived default, and
// without either the title is the configured address itself. record.name stays that address in every case. Every string is
// escaped for display.
export function routeNaming(record, snapshot, context, alias = null, lookup = routeLookup(snapshot)) {
  const derived = derivedRouteName(record.correlation, snapshot, context, lookup);
  const source = alias !== null ? "saved" : derived.provenance ?? "configured";
  const dated = alias !== null && !routeCurrent(record.raw, snapshot, context);
  const title = alias !== null ? safe(alias) : derived.name !== null ? safe(derived.name) : record.name;
  return {
    title, source, dated, configured: record.name,
    // One spoken label: the title with the configured address it stands for.
    label: source === "configured" ? record.name : `${title} (${record.name})`,
    indicator: dated ? DATED.indicator : SOURCES[source].indicator,
    provenance: dated ? DATED.provenance : SOURCES[source].provenance,
    derived: {
      name: derived.name === null ? null : safe(derived.name), provenance: derived.provenance, reason: derived.reason,
      detail: derived.name === null ? NO_NAME[derived.reason] : DERIVATIONS[derived.provenance]
    }
  };
}

// The short form of a confirmed process's label: the bundle's name for a
// program inside an application bundle, else the last component of an
// absolute path, else the label as reported. The route row and the process
// group title show it; the plot and the Evidence drawer keep the full label.
export function shortLabel(process) {
  const label = process.displayLabel;
  if (!filled(label)) return unknown(label, process.displayLabelReason);
  const app = appBundleName(label);
  if (app !== null) return safe(app);
  const parts = label.startsWith("/") ? pathParts(label) : [];
  if (parts.length === 0) return safe(label);
  // A cut label may end inside its last component.
  return `${safe(parts.at(-1))}${process.displayLabelTruncated ? "…" : ""}`;
}
function shortDirectory(process) {
  const cwd = process.cwd;
  if (!filled(cwd)) return unknown(cwd, process.cwdReason);
  const parts = cwd.startsWith("/") ? pathParts(cwd) : [];
  return safe(parts.length ? parts.at(-1) : cwd);
}
// The process column of a route's compact row: the label and the working
// directory cut to their last component, the PID kept. The plot and the
// Evidence drawer keep the full label and path.
export function processSummary(candidate, current) {
  const process = candidate.process;
  if (process?.identityAuthoritative !== true) return { value: "Identity unconfirmed", meta: "No process attribution" };
  return {
    value: `${shortLabel(process)} · PID ${process.pid}`,
    meta: `${current ? "" : "Last observed · "}Directory ${shortDirectory(process)}`
  };
}

// The fields of the proof the service serves for a named or nameable route,
// under the names the snapshot gives them: the whole configured identity,
// which the route's ID covers only in part. The observation time is no part
// of it.
export const ROUTE_PROOF_FIELDS = Object.freeze(["id", "sourceId", "scope", "scopeId", "host", "port", "mount",
  "listenerMode", "targetType", "target", "funnel", "supported", "reason"]);

// True when the route of this page's snapshot is exactly the record the proof
// describes: every configured field, never a port, a host or an ID alone.
export function routeProofMatches(proof, exposure) {
  return ROUTE_PROOF_FIELDS.every(field => Object.hasOwn(proof, field) && exposure[field] === proof[field]);
}

// The reported identity of a route a name is given to: its configured address
// with its target and mode, as the route's own row words them.
export function routeIdentity(proof) {
  const shown = exposurePresentation(proof);
  return { title: shown.name, detail: `Target ${shown.target} · ${shown.meta}` };
}

// Why the service offers no name for a route, by its reason.
export const ROUTE_TARGET_REASONS = Object.freeze({
  unrepresentable: "its configured identity is outside the naming bounds",
  "unsupported-source": "it is not a Tailscale Serve route",
  ambiguous: "more than one record is reported for this route"
});
