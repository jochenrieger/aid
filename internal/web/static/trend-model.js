// Trend hints: one quiet line per overview row, read only from the retained
// history view the page already holds. A hint says what the ledger recorded,
// never what is true now, and it never bridges a gap. The rules, the guards
// and every sentence live in plan 014. Pure: no DOM, no storage, no network
// and no module state; every time comes in as an argument.
import { SOURCE_NAMES, absolute, age, duration } from "./model.js";
import { historyValue } from "./history-view.js";

// The sentences of plan 014, word for word. A name in braces is filled in by
// the model: time and previous are absolute observation times, source is the
// source's display name.
export const TREND_WORDING = Object.freeze({
  prefix: "Retained history: ",
  groupPrefix: "Retained history of this process's listeners: ",
  preconditions: "Retained history is not read right now: the retained view is unavailable, waiting for the collector, not refreshed, still loading or older than the snapshot. Retained changes shows its state.",
  added: "Newly observed {age}",
  projectState: "State changed to {state} {age}",
  projectChanged: "State changed {age}",
  containerState: "Reported state changed to {state} {age}",
  containerChanged: "Reported state changed {age}",
  routeChanged: "Route settings changed {age}",
  portsChanged: "Port mappings changed {age}",
  changed: "Changed {age}",
  unchanged: "No recorded change for at least {duration}",
  latestOnly: "Compared since the latest observation only",
  gap: "Not compared since an observation gap",
  portPrefix: "Port {port}: ",
  portFamilyPrefix: "Port {port} ({family}): ",
  addedDetail: "The collector recorded this {noun} as newly observed in its observation at {time}.",
  addedPrevious: "It was not in the previous observation of {source} at {previous}.",
  changedDetail: "The collector recorded a change in its observation at {time}: {before} → {after}.",
  removedDetail: "The newest retained entry for this {noun} is a removal, which the current snapshot does not match. The view and the snapshot are out of step.",
  unchangedDetail: "No change was recorded for this {noun} since the baseline of {source} at {time}, so it was in every accepted observation the view covers since then. Comparison starts at the baseline; it may have been present earlier.",
  gapDetail: "{source} is behind an observation gap and no baseline has followed it in the retained view. Nothing is claimed about this {noun} until a baseline is recorded. Retained changes lists the gap entries.",
  noneDetail: "No retained entry for this {noun} in the current view.",
  withheldSource: "This page is not comparing {source} right now, so it cannot tell whether the retained view is current. Changes this session says why.",
  withheldRecent: "The retained view was received before, or less than three seconds after, a change this page saw. It is read again after the next refresh.",
  timeUnavailable: "The entry's observation time is unavailable.",
  timeAhead: "The entry's observation time is ahead of this browser's clock.",
  sourceTimeUnavailable: "The observation time of {source} is unavailable.",
  outOfStep: "The snapshot's observation of {source} is older than the baseline in the retained view. The view and the snapshot are out of step.",
  missingRemoved: "The collector recorded this {noun} as no longer observed in its observation at {time}.",
  missing: "This {noun} is not in the current snapshot; retained history is not read for it."
});
const W = TREND_WORDING;
// One pass over the template, so a filled-in value is never read as a name.
const fill = (template, values) => template.replace(/\{(\w+)\}/g, (_, name) => values[name]);

const RESOURCE_KINDS = new Set(["observed-added", "observed-removed", "state-changed", "reported-state-changed", "port-mappings-changed"]);
// The markers that put the reducer behind a barrier. The boot markers are not
// among them: the restart markers of the same open already are the barrier.
const BARRIER_REASONS = new Set(["collector-restarted", "rules-changed", "ledger-repaired", "ledger-backpressure", "coverage-churn"]);
const isBarrier = entry => entry.kind === "observation-gap" || (entry.kind === "marker" && BARRIER_REASONS.has(entry.reason));
// The withhold margin after a change this page saw, and how far the history
// receipt may lie behind the snapshot's. Both in milliseconds.
const MARGIN = 3000;
const RECEIPT_BOUND = 45000;
const millis = value => {
  const time = typeof value === "string" ? Date.parse(value) : NaN;
  return Number.isFinite(time) ? time : null;
};
const anchorOf = entry => ({ sequence: entry.sequence, kind: entry.kind });
const silent = detail => ({ text: null, detail, anchor: null });

// What the hints need from a held view, in one pass. Entries ascend by
// sequence, so a later entry replaces an earlier one, and a barrier ends the
// tracking start until the next baseline. states holds, for a container whose
// newest entry is a port entry, the state entry of the same observation: that
// entry gives the line.
export function trendIndex(view) {
  const entities = new Map(), sources = new Map(), states = new Map();
  for (const entry of view?.entries ?? []) {
    let source = sources.get(entry.source);
    if (!source) sources.set(entry.source, source = { barrier: null, baseline: null, start: null });
    if (isBarrier(entry)) {
      source.barrier = entry;
      source.start = null;
    } else if (entry.kind === "baseline-established") {
      source.baseline = source.start = entry;
    } else if (RESOURCE_KINDS.has(entry.kind)) {
      const key = `${entry.source}|${entry.entityId}`, previous = entities.get(key);
      if (entry.domain === "container" && entry.kind === "port-mappings-changed" && previous?.kind === "reported-state-changed" && previous.observedAt === entry.observedAt) states.set(key, previous);
      else states.delete(key);
      entities.set(key, entry);
    }
  }
  return { entities, sources, states };
}

// Whether a session history update added an entry a hint rests on: a
// baseline or a resource entry. The reducer keeps its entry objects from one
// update to the next and starts from an empty state after an identity reset,
// so an entry is new when the previous state does not hold the object. The
// page asks for the retained view again after the next poll when this is true.
const HINT_KINDS = new Set(["baseline-established", ...RESOURCE_KINDS]);
export function sessionAdded(previous, next) {
  const held = new Set(previous?.entries ?? []);
  return (next?.entries ?? []).some(entry => HINT_KINDS.has(entry.kind) && !held.has(entry));
}

// What the withhold guard needs from the session history. Its entries name
// their source sourceId and are held in the order they were appended.
export function sessionIndex(history) {
  const status = new Map(), baselineAt = new Map(), entityAt = new Map();
  for (const [id, source] of Object.entries(history.sources)) status.set(id, source.status);
  for (const entry of history.entries) {
    if (entry.kind === "baseline-established") baselineAt.set(entry.sourceId, entry.detectedAt);
    else if (RESOURCE_KINDS.has(entry.kind)) entityAt.set(entry.entityId, entry.detectedAt);
  }
  return { status, baselineAt, entityAt, evicted: history.nextId - 1 > history.entries.length, oldestAt: history.entries[0]?.detectedAt ?? null };
}

// The preconditions: an available view is shown, its last refresh did not
// fail, it reaches the envelope sequence, and its receipt is at most 45
// seconds older than the snapshot's. The bound is one-sided: a view newer
// than its snapshot is normal.
export function trendShown({ view, failed, receivedAt, snapshotReceivedAt }) {
  if (!view || view.available !== true || failed !== false) return false;
  const last = view.entries.at(-1);
  if (last && last.sequence !== view.sequence) return false;
  const receipt = millis(receivedAt), snapshot = millis(snapshotReceivedAt);
  return receipt !== null && snapshot !== null && snapshot - receipt <= RECEIPT_BOUND;
}

// The rule 1 line follows the entry's kind and domain, never the caller's noun.
function line(entry, when) {
  const state = entry.after?.state ?? null;
  if (entry.kind === "observed-added") return fill(W.added, { age: when });
  if (entry.kind === "state-changed" && entry.domain === "project") {
    return state === null || state === "unknown" ? fill(W.projectChanged, { age: when }) : fill(W.projectState, { state, age: when });
  }
  if (entry.kind === "reported-state-changed" && entry.domain === "container") {
    return state === null ? fill(W.containerChanged, { age: when }) : fill(W.containerState, { state, age: when });
  }
  if (entry.kind === "state-changed" && entry.domain === "configured-route") return fill(W.routeChanged, { age: when });
  if (entry.kind === "port-mappings-changed") return fill(W.portsChanged, { age: when });
  return fill(W.changed, { age: when });
}
function entryDetail(entry, noun, source) {
  const time = absolute(entry.observedAt);
  if (entry.kind !== "observed-added") {
    return fill(W.changedDetail, { time, before: historyValue(entry.domain, entry.before), after: historyValue(entry.domain, entry.after) });
  }
  const added = fill(W.addedDetail, { noun, time });
  return entry.previousObservedAt === null ? added : `${added} ${fill(W.addedPrevious, { source, previous: absolute(entry.previousObservedAt) })}`;
}
// The ledger lag guard. The view may be behind what this page saw: the
// session's source is not comparing, or the view was received less than the
// margin after a baseline or a change of the session. An evicted session
// entry is at most as new as the oldest held one. A time that cannot be read
// counts as inside the margin.
function withheld(session, source, entityId, receivedAt) {
  const status = session.status.get(source);
  if (status !== "baseline" && status !== "tracking") return W.withheldSource;
  const receipt = millis(receivedAt);
  const inside = detectedAt => {
    if (detectedAt === undefined) return false;
    const seen = millis(detectedAt);
    return receipt === null || seen === null || receipt - seen < MARGIN;
  };
  return inside(session.baselineAt.get(source)) || inside(session.entityAt.get(entityId)) || (session.evicted && inside(session.oldestAt))
    ? W.withheldRecent : null;
}

// Rules 1 to 4 for one entity. text is the line or null; detail is the drawer
// sentence, the first that applies: rule 3 or rule 4, the withhold, the
// removal or the time, then the rule. anchor is the entry the line rests on.
export function trendHint(index, { source, entityId, noun, sourceObservationTime, now, session, receivedAt }) {
  const key = `${source}|${entityId}`, name = SOURCE_NAMES[source];
  const entry = index.entities.get(key) ?? null;
  const { barrier = null, baseline = null, start = null } = index.sources.get(source) ?? {};
  // Order is sequence order, never time order.
  const newer = other => other === null || entry.sequence > other.sequence;
  const recorded = entry !== null && newer(barrier) && newer(baseline);
  if (!recorded && start === null) {
    // Rule 3 and rule 4 claim nothing, so they are never withheld.
    return barrier === null ? silent(fill(W.noneDetail, { noun }))
      : { text: W.gap, detail: fill(W.gapDetail, { source: name, noun }), anchor: anchorOf(barrier) };
  }
  const guard = withheld(session, source, entityId, receivedAt);
  if (guard !== null) return silent(fill(guard, { source: name }));
  if (recorded) {
    // The row exists in the snapshot while the view's newest word is a removal.
    if (entry.kind === "observed-removed") return silent(fill(W.removedDetail, { noun }));
    const observed = millis(entry.observedAt);
    if (observed === null) return silent(W.timeUnavailable);
    // Times are compared here; the sentence age returns is not matched.
    if (observed > now) return silent(W.timeAhead);
    return { text: line(index.states.get(key) ?? entry, age(entry.observedAt, now)), detail: entryDetail(entry, noun, name), anchor: anchorOf(entry) };
  }
  // Rule 2 spans two observation times of one source; the browser clock plays no part.
  const from = millis(start.observedAt), to = millis(sourceObservationTime);
  if (from === null || to === null) return silent(fill(W.sourceTimeUnavailable, { source: name }));
  if (to < from) return silent(fill(W.outOfStep, { source: name }));
  return {
    text: to - from < 1000 ? W.latestOnly : fill(W.unchanged, { duration: duration(start.observedAt, sourceObservationTime) }),
    detail: fill(W.unchangedDetail, { noun, source: name, time: absolute(start.observedAt) }), anchor: anchorOf(start)
  };
}

// A selection that is no longer in the snapshot gets no rule: only a removal
// newer than the source's newest barrier and newest baseline (the same
// conditions as rule 1), with its time, is quoted.
export function missingSelectionDetail(index, { source, entityId, noun }) {
  const entry = index.entities.get(`${source}|${entityId}`) ?? null;
  const { barrier = null, baseline = null } = index.sources.get(source) ?? {};
  const newer = other => other === null || entry.sequence > other.sequence;
  const removed = entry !== null && entry.kind === "observed-removed" && newer(barrier) && newer(baseline) && entry.observedAt !== null;
  return removed ? fill(W.missingRemoved, { noun, time: absolute(entry.observedAt) }) : fill(W.missing, { noun });
}

// One line for a process group. hints are the listeners in the row's order.
// When every listener has a hint and the texts are equal, that text stands
// for the group and port is null. Otherwise the hint with the highest anchor
// sequence is shown behind its port, with the family when another listener of
// the group shares the port; a tie goes to the first.
export function groupHint(hints) {
  const shown = hints.filter(item => item.hint && item.hint.text !== null);
  if (!shown.length) return null;
  let newest = shown[0];
  for (const item of shown) if (item.hint.anchor.sequence > newest.hint.anchor.sequence) newest = item;
  const { text, detail } = newest.hint;
  if (shown.length === hints.length && shown.every(item => item.hint.text === text)) return { text, detail, port: null };
  const shared = hints.filter(item => item.port === newest.port).length > 1;
  return { text: `${fill(shared ? W.portFamilyPrefix : W.portPrefix, newest)}${text}`, detail, port: newest.port };
}
