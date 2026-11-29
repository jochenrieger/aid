// Pure presentation of validated snapshots. The caller supplies the receipt
// and current browser clock; this module performs no transport or host access.
import { address, correlationPresentation, effectiveFreshness, observationKnown, projectActive, recordTone, records, safe, scheduledObservation, sourceMessage, sourceTone, unknown } from "./model.js";
import { routeLookup, routeNaming, shortLabel } from "./route-names.js";

function requireContext(context) {
  if (!context || !Number.isFinite(context.now) || typeof context.uncertain !== "boolean" || !Object.hasOwn(context, "receivedAt")) {
    throw new TypeError("Overview requires an explicit observation context");
  }
}

// aliases are the saved scheduled names and routeAliases the saved route
// names, as names-model.js projects them onto this snapshot: get(id) is the
// name the page could confirm for a record, or null. Both add what the page
// displays to a record's search text and neither changes an observed field.
// processAliases are the saved settings of programs: entry(id) is the name,
// the note and the hidden choice the page could confirm for one process
// through that process's own descriptor, or null. A saved name titles a
// confirmed group and is found by the search with the note; the reported
// short label stays beside it. The hidden choice is read by
// processVisibility below and changes nothing here: a hidden group stays in
// every list of this model. Routes keep showing and matching a process by its
// reported label alone.
export function overview(snapshot, query, context, aliases = null, routeAliases = null, processAliases = null) {
  requireContext(context);
  const all = records(snapshot, "services");
  const search = safe(query.trim()).toLowerCase();
  const matches = row => {
    if (row.search.includes(search)) return true;
    if (row.kind !== "listener") return false;
    const displayed = row.process?.identityAuthoritative
      ? [unknown(row.process.displayLabel, row.process.displayLabelReason), row.process.cwd]
      : ["Unconfirmed process"];
    return displayed.some(value => typeof value === "string" && safe(value).toLowerCase().includes(search));
  };
  const projects = all.filter(row => row.kind === "project");
  const visibleProjects = projects.filter(matches);
  const ddev = snapshot.sources.find(s => s.id === "ddev");
  // Only positively stopped projects from a complete, fresh source can fold away.
  const canCollapse = ddev.availability === "ok" && ddev.complete && effectiveFreshness(ddev, context) === "fresh";
  const stopped = visibleProjects.filter(row => canCollapse && row.raw.state === "stopped");
  const primary = visibleProjects.filter(row => !stopped.includes(row));
  const groups = new Map();
  for (const row of all.filter(row => row.kind === "listener")) {
    const confirmed = row.process?.identityAuthoritative === true;
    const key = confirmed ? row.process.id : row.id;
    if (!groups.has(key)) {
      // An unconfirmed group is never named: settings belong to a confirmed process alone.
      const settings = confirmed ? processAliases?.entry(key) ?? null : null;
      // The reported title is the short label. matches() above searches the full one.
      const reported = confirmed ? shortLabel(row.process) : "Unconfirmed process";
      const named = Boolean(settings?.name);
      const name = named ? safe(settings.name) : reported;
      groups.set(key, {
        id: key, confirmed, process: confirmed ? row.process : null,
        // name is the group's title wherever it is used: the saved name, else the reported short label. label is the
        // spoken form, which keeps the short label beside a saved name.
        name, reported, named, label: named ? `${name} (${reported})` : name,
        note: settings?.note ? safe(settings.note) : "", settings, rows: []
      });
    }
    groups.get(key).rows.push(row);
  }
  const allGroups = [...groups.values()];
  // A group is found by its listeners, by its short label and by the saved name and note the page shows for it.
  const groupMatches = group => [group.name, group.reported, group.note].some(value => value.toLowerCase().includes(search));
  const processGroups = allGroups.filter(group => group.rows.some(matches) || groupMatches(group));
  const allRoutes = records(snapshot, "forwards");
  // A route is found by the name the page shows for it as well as by its
  // configured address. name stays the address; naming is presentation only.
  const lookup = routeLookup(snapshot);
  for (const record of allRoutes) {
    record.naming = routeNaming(record, snapshot, context, routeAliases?.get(record.id) ?? null, lookup);
    record.search += ` ${record.naming.title} ${record.naming.derived.name ?? ""}`.toLowerCase();
  }
  const allContainers = records(snapshot, "containers");
  const allDefinitions = records(snapshot, "scheduled");
  for (const record of allDefinitions) {
    const observed = scheduledObservation(record.raw, snapshot, context);
    // The words of the badges come from the same observation as the caption.
    record.search += ` ${safe(`${observed.caption} ${observed.classification} ${observed.runtimeEvidence} ${observed.overrideEvidence} ${observed.status.label} ${observed.gui?.label ?? ""}`).toLowerCase()} ${safe(aliases?.get(record.id) ?? "").toLowerCase()}`;
  }
  const listenersByID = new Map(all.filter(row => row.kind === "listener").map(row => [row.id, row]));
  const routeMatches = row => matches(row) || (row.correlation?.listenerIds ?? []).some(id => {
    const candidate = listenersByID.get(id);
    return candidate && matches(candidate);
  });
  return {
    primary, stopped, projects, activeCount: projects.filter(row => projectActive(row.raw)).length,
    processGroups, allGroups, listenerCount: snapshot.listeners.length,
    routes: allRoutes.filter(routeMatches), allRoutes,
    containers: allContainers.filter(matches), allContainers,
    definitions: allDefinitions.filter(matches), allDefinitions
  };
}

// The records the query matched, by overview section id in page order. The
// page's fold rules and the palette's jump read the same lists.
export function sectionMatches(model) {
  return { projects: [...model.primary, ...model.stopped], routes: model.routes, processes: model.processGroups, containers: model.containers, scheduled: model.definitions };
}
// The ids of the sections with at least one match.
export function matchingSections(matches) {
  return new Set(Object.keys(matches).filter(id => matches[id].length > 0));
}

// What each section is for. An empty section's message ends with it, so an
// empty view says what it is for, not only that it is empty. Observations
// only: no sentence promises health or reachability.
export const SECTION_EXPLANATIONS = {
  projects: "This section lists each DDEV project the registry or the local engine reports, with its directory and the state derived from both by DDEV's rules.",
  routes: "This section lists each Tailscale Serve route with its configured target and the compatible listener candidates the collector supplies.",
  listeners: "This section groups the listeners observed for the current user's processes by confirmed process, with each listener's address and port and the process's working directory; an unconfirmed listener keeps its own row.",
  containers: "This section lists the containers a verified local engine reports, with their reported state, reported health and port configuration.",
  definitions: "This section lists the definition files in the current user's LaunchAgents scope with their declared intervals, calendar entries, RunAtLoad and KeepAlive settings, the caller-context runtime observations and the GUI overrides."
};
const SEARCH_HINTS = { definitions: "label, filename, state, ID, or declaration", containers: "name, ID, state, or port" };
// The message under a section heading: the search miss, the source's own
// sentence when the section is empty or its source is not ok and complete,
// and the explanation when no row exists outside a search. Empty means hidden.
export function sectionMessage({ type, source, mode, context, count, shown, searching }) {
  const messages = [];
  if (searching && !shown) messages.push(`No matching ${type === "listeners" ? "processes or listeners" : type}. Try a different ${SEARCH_HINTS[type] ?? "name, port, or directory"}.`);
  if (!count || source.availability !== "ok" || !source.complete) {
    messages.push(`${context.uncertain && observationKnown(source) ? "Last received: " : ""}${sourceMessage(source, mode, type, context)}`);
  }
  if (!count && !searching) messages.push(SECTION_EXPLANATIONS[type]);
  // The source sentences carry no final stop of their own; joined, each gets one.
  return messages.map(sentence => /[.!?]$/.test(sentence) ? sentence : `${sentence}.`).join(" ");
}
// The tone of that message: its source's, when the message carries the
// source's own sentence and the source is degraded. An empty section on a
// fresh complete source, an unsupported source and a search miss stay neutral.
export function sectionMessageTone({ source, context, count }) {
  if (count && source.availability === "ok" && source.complete) return null;
  const tone = sourceTone(source, context);
  return tone === "ok" || tone === "off" ? null : tone;
}

export function trace(snapshot, route, context, listenersByID = null) {
  requireContext(context);
  const presentation = correlationPresentation(route.correlation, snapshot, context);
  const byID = listenersByID ?? new Map(records(snapshot, "services").filter(row => row.kind === "listener").map(row => [row.id, row]));
  const candidates = (route.correlation?.listenerIds ?? []).map(key => byID.get(key)).filter(Boolean);
  const multiple = candidates.length > 1;
  const matched = route.correlation?.outcome === "matched";
  const unsupported = route.correlation?.outcome === "unsupported";
  const missing = route.correlation?.outcome === "no-compatible-listener-observed";
  // An unsupported target is read from the route's own source and from no
  // listener evidence, so that source alone dates it: grey while its
  // observation is fresh, dated and amber once it is not.
  const fresh = effectiveFreshness(snapshot.sources.find(source => source.id === route.sourceId), context);
  const unsupportedState = fresh === "fresh" ? "Not correlated: unsupported target"
    : `${context.uncertain ? "Last received" : "Last known observation"}: not correlated, unsupported target`;
  const unsupportedTone = fresh === "fresh" ? "off" : fresh === "stale" ? "attention" : "unknown";
  return {
    ...presentation, candidates, multiple,
    connected: presentation.current && matched,
    tone: recordTone(route, snapshot, context),
    gapDetail: missing && presentation.current ? "Within current-user observations. No process attributed." : presentation.detail,
    evidenceState: unsupported ? unsupportedState : presentation.current && (matched || missing) ? "Fresh and complete" : "Indeterminate: source evidence cannot establish a current match",
    // Green here is for the evidence alone; the outcome keeps its own tone.
    evidenceTone: unsupported ? unsupportedTone : presentation.current && (matched || missing) ? "ok" : "unknown",
    label: multiple && presentation.current ? "Multiple compatible listeners observed" : presentation.label,
    addresses: candidates.map(row => address(row.raw))
  };
}

// Session choices and saved hidden choices change only the process list. The
// complete overview and trace remain the evidence model, including every
// listener candidate.
//
// There are two sources of hiding and no third. A session choice is this
// page's own, per process: hiddenIds and shownIds. A saved choice is the
// hidden setting of a program's entry, and it reaches a process only through
// the settings the model carries for that group: overview() takes them from
// the names projection, which attaches an entry to a process solely through
// that process's own proven descriptor. A process without one (no usable
// names, a descriptor that is missing, cut or different, an entry that is
// unverified, ambiguous or changed, an unreadable path or directory, an
// unconfirmed listener) has no settings here and is therefore never hidden by
// a saved choice. Session hidden wins, session shown overrides a saved hidden
// choice, and a native source that is not ok, complete and fresh suspends
// both: nothing is hidden then, and the counts say what is retained.
export function processVisibility(snapshot, model, query, context, hiddenIds, revealHidden = false, shownIds = new Set()) {
  requireContext(context);
  const native = snapshot.sources.find(source => source.id === "native");
  const suspended = native.availability !== "ok" || !native.complete || effectiveFreshness(native, context) !== "fresh";
  const currentIds = new Set(snapshot.processes.map(process => process.id));
  // An incomplete observation cannot establish that a selected identity vanished.
  const retain = ids => new Set([...ids].filter(id => suspended || currentIds.has(id)));
  const retainedIds = retain(hiddenIds);
  const retainedShownIds = retain(shownIds);
  const states = new Map();
  for (const group of model.allGroups) {
    if (!group.confirmed) continue;
    const session = retainedIds.has(group.id) ? "hidden" : retainedShownIds.has(group.id) ? "shown" : "none";
    const savedHidden = group.settings?.hidden === true;
    states.set(group.id, {
      session, savedHidden,
      effective: session === "hidden" ? "session-hidden" : savedHidden && session === "none" ? "saved-hidden" : "visible"
    });
  }
  // Unconfirmed groups carry no state and are never hidden.
  const marked = group => group.confirmed && states.get(group.id).effective !== "visible";
  const markedGroups = model.allGroups.filter(marked);
  const savedHiddenGroups = markedGroups.filter(group => states.get(group.id).effective === "saved-hidden");
  const hiding = !suspended && !query.trim() && !revealHidden;
  const suppressedGroups = hiding ? model.processGroups.filter(marked) : [];
  const suppressedIds = new Set(suppressedGroups.map(group => group.id));
  // Every number counts processes, never entries: one saved choice that covers three listed processes counts three. A
  // process hidden both ways counts once, under the session, and a session-shown one under neither. Under suspension
  // the session count is the retained set, which may name unobserved identities.
  const sessionCount = suspended ? retainedIds.size : markedGroups.length - savedHiddenGroups.length;
  const counts = { session: sessionCount, saved: savedHiddenGroups.length, total: sessionCount + savedHiddenGroups.length };
  return {
    retainedIds, retainedShownIds, states, savedHiddenGroups, counts, markedGroups, suppressedGroups, suspended,
    visibleGroups: model.processGroups.filter(group => !suppressedIds.has(group.id))
  };
}
