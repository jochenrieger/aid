// Pure helpers for the retained history page: display rows and gap episodes,
// the wording of an entry, the counts of the "since you last opened" strip,
// the saved last-seen value and bounded rendering. No DOM. Storage is reached
// only through the accessor a caller passes in.
import { SOURCE_NAMES, AVAILABILITY, safe, absolute, containerPort } from "./model.js";
import { HISTORY_REASONS } from "./history-model.js";

export const HISTORY_SEEN_KEY = "aid.history.seen.v1";
// The strip's storage flag. Off means nothing is read or saved and no strip
// is shown.
export const HISTORY_SEEN_STORED = true;
// A history list opens with its newest rows and draws at most the cap after
// Show more. Both bound the drawn rows only: every held entry stays held and
// is still read by the strip and the trend hints.
export const HISTORY_ROWS_INITIAL = 5;
export const HISTORY_ROWS_MAX = 200;

// Wording for every reason an entry can carry on the wire. The reducer reasons
// keep the session history's sentences; the browser-only reasons never arrive.
const REDUCER_REASONS = ["invalid-metadata", "engine-changed", "observation-order", "uncertain", "source-changed", "source-not-ready",
  "not-fresh", "record-limit", "port-limit", "unconfirmed-listeners", "observation-gap"];
export const RETAINED_REASONS = Object.freeze({
  ...Object.fromEntries(REDUCER_REASONS.map(reason => [reason, HISTORY_REASONS[reason]])),
  "change-limit": "One observation changed more than 500 records of this source. Its changes were discarded and comparison starts again.",
  "collector-restarted": "The collector started. Nothing was observed while it was not running, and nothing is claimed across the restart.",
  "rules-changed": "The collector started with newer history rules. Older entries stay as recorded and comparison starts again.",
  "ledger-repaired": "The collector started and repaired the ledger after an unreadable line. Entries after that line were lost.",
  "boot-changed": "The boot ID differs from the last recorded one: the Mac restarted in between. Nothing is claimed across it.",
  "boot-recorded": "The boot ID was verified and recorded. This is not a gap.",
  "ledger-backpressure": "The ledger writer fell behind and entries were discarded. Comparison starts again from a new baseline.",
  "coverage-churn": "Source coverage changed more than 20 times within an hour. Entries for this source were suppressed for the rest of that hour; one marker opens the window and one closes it."
});
// Wording for every reason the collector gives for serving no history.
export const RETAINED_UNAVAILABLE = Object.freeze({
  disabled: "Retained history is off: this collector was started with --history off. An existing ledger file is left untouched.",
  "foreign-host": "The ledger in the state directory belongs to another installation. AID does not read or delete it; dashboard history clear removes it.",
  "newer-format": "The ledger was written by a newer AID. This build leaves it untouched and serves no retained history.",
  "older-format": "The ledger uses an older format that this build cannot read. It is left untouched and no retained history is served.",
  "unsafe-file": "The ledger file is not private: wrong mode, a symbolic link or another owner. AID does not read or repair it.",
  oversize: "The ledger file is larger than the reader's limit of 5 MiB. AID does not read it.",
  unreadable: "The ledger file could not be read. AID does not repair it.",
  "write-failed": "Writing the ledger failed. Retained history is unavailable for the rest of this run; observations are still served."
});
const STORAGE = {
  live: "Stored on this Mac in the private state directory: up to about 5,000 entries, 4 MiB and seven days. Entries more than seven days older than the newest entry are hidden at once and deleted within about two hours of the collector running.",
  fixture: "Synthetic fixture data: held in the collector's memory with the same limits (about 5,000 entries, 4 MiB and seven days) and never written to disk."
};
const number = value => value.toLocaleString();
const plural = (value, one, many) => `${number(value)} ${value === 1 ? one : many}`;

// Gap entries are observation gaps and every marker except boot-recorded. The
// boot markers of one verification stand apart from the restart they follow.
function rowType(entry) {
  if (entry.kind === "observation-gap") return "gap";
  if (entry.kind !== "marker") return null;
  return entry.reason === "boot-changed" || entry.reason === "boot-recorded" ? entry.reason : "gap";
}
// Display rows in ascending order. A resource entry, a baseline and a coverage
// change are rows of their own. Gap entries sharing one recordedAt with no
// resource entry between them are one row, whatever source-coverage entries
// lie between; so are the boot-changed markers and the boot-recorded markers
// of one verification. recordedAt is compared as the wire string. A row's key
// is its first sequence.
export function retainedRows(entries) {
  const rows = [];
  let open = new Map();
  for (const entry of entries) {
    if (entry.domain !== "source-coverage") open = new Map();
    const type = entry.domain === "source-coverage" ? rowType(entry) : null;
    const id = `${type}|${entry.recordedAt}`;
    const row = type === null ? undefined : open.get(id);
    if (row) { row.entries.push(entry); continue; }
    const next = { key: entry.sequence, type, recordedAt: entry.recordedAt, entries: [entry] };
    if (type !== null) open.set(id, next);
    rows.push(next);
  }
  return rows;
}
// Gap episodes: the rows of gap entries. A boot-recorded row is not a gap.
export function episodes(entries) {
  return retainedRows(entries).filter(row => row.type === "gap" || row.type === "boot-changed");
}
// What a history list draws of its ascending rows: the newest first, five of
// them or, once expanded, all up to the cap. more counts the rows Show more
// would add, beyond the rows past the cap, which no control draws. toggle
// names the control the list offers, or null when five rows hold everything.
export function historyWindow(rows, expanded) {
  const limit = expanded ? HISTORY_ROWS_MAX : HISTORY_ROWS_INITIAL;
  const shown = rows.slice(Math.max(0, rows.length - limit)).reverse();
  const reachable = Math.min(rows.length, HISTORY_ROWS_MAX);
  return {
    shown, total: rows.length, more: reachable - shown.length, beyond: rows.length - reachable,
    toggle: rows.length <= HISTORY_ROWS_INITIAL ? null : expanded ? "less" : "more"
  };
}
// The line above a list: the rows drawn against the rows this page could draw,
// the entries those rows stand for, and the rows past the cap. entries counts
// the entries the rows were built from; newest is false while paging has not
// reached the newest entry.
export function historyWindowText(window, { entries, newest = true }) {
  if (window.total === 0) return "";
  const drawn = window.shown.length;
  const position = drawn === window.total ? "" : newest ? "newest " : "latest ";
  const rows = `Rows shown: ${position}${number(drawn)} of ${number(window.total)}${newest ? "." : " loaded so far; newer entries are pending."}`;
  const held = ` Entries on this page: ${number(entries)}${entries === window.total ? "" : "; the entries of one gap or boot record share a row"}.`;
  const capped = window.beyond === 0 ? ""
    : ` ${plural(window.beyond, "older row is", "older rows are")} beyond this list's limit of ${number(HISTORY_ROWS_MAX)} rows and not drawn; their entries stay on this page.`;
  return `${rows}${held}${capped}`;
}
export function historyToggleLabel(window) {
  return window.toggle === "less" ? "Show less" : `Show more (${plural(window.more, "more row", "more rows")})`;
}

// The comparison state of one source in the session list and the tone of its
// mark. It is a current state of this page, unlike the entries, which are a
// dated record and keep their own dots. Waiting on a source that is not
// observed here is grey; any other wait is amber.
const HISTORY_STATES = {
  waiting: { label: "Waiting for baseline", tone: "unknown" }, baseline: { label: "Baseline established", tone: "ok" },
  tracking: { label: "Comparing observations", tone: "ok" }, gap: { label: "Comparison paused", tone: "attention" }
};
export function historySourceState(source) {
  const state = HISTORY_STATES[source?.status] ?? HISTORY_STATES.waiting;
  const unobserved = state === HISTORY_STATES.waiting && ["unsupported", "out-of-scope"].includes(source?.coverage?.availability);
  return unobserved ? { label: state.label, tone: "off" } : state;
}
// The tone of the notice above the retained list: red when the collector
// serves no history for a failure, amber while a page is awaited or was not
// refreshed, grey when history was switched off. Null means no notice.
export function retainedStatusTone({ view, waiting, notice, failed }) {
  const unavailable = !waiting && view && !view.available;
  if (unavailable && view.reason !== "disabled") return "bad";
  if (waiting || notice || failed) return "attention";
  return unavailable ? "off" : null;
}

// The session history and the retained history share one entry layout and its wording.
export const HISTORY_KINDS = { "baseline-established": "Baseline established", "coverage-changed": "Source coverage changed", "observation-gap": "Observation gap", "observed-added": "Now observed", "observed-removed": "No longer observed", "state-changed": "State changed", "reported-state-changed": "Reported state changed", "port-mappings-changed": "Port mappings changed", marker: "Collector marker" };
export const HISTORY_DOMAINS = { project: "Project", listener: "Listener", "configured-route": "Configured route", container: "Container", "source-coverage": "Source coverage" };
export const HISTORY_BASELINE = "Comparison starts here. Existing records are not counted as additions.";
export function historyValue(domain, value) {
  if (!value) return "";
  if (domain === "project") return `State: ${value.state}`;
  if (domain === "listener") return `${value.protocol.toUpperCase()} · ${value.family} · port ${value.port}`;
  if (domain === "container") {
    const ports = value.ports.map(containerPort).join("; ");
    return `Reported state: ${value.state ?? "unknown"} · ${value.portCount} port ${value.portCount === 1 ? "mapping" : "mappings"}${ports ? `: ${ports}` : ""}${value.portsTruncated ? ` (showing ${value.ports.length} of ${value.portCount}; details truncated)` : ""}`;
  }
  if (domain === "configured-route") return `${value.mode} · ${value.port > 0 ? `port ${value.port}` : "port unknown"} · ${value.funnel === true ? "Public (Funnel)" : value.funnel === false ? "Tailnet" : "Exposure unknown"}`;
  if (value.reason) return HISTORY_REASONS[value.reason] || "Comparison continuity is unavailable.";
  return `${AVAILABILITY[value.availability] || "Unknown"} · ${value.freshness} · ${value.complete ? "complete" : "incomplete"} · scope ${value.scope || "unknown"} · version ${value.version || "unknown"}`;
}
export function observationSpan(entry) {
  return entry.previousObservedAt ? `Source observations: ${absolute(entry.previousObservedAt)} → ${absolute(entry.observedAt)}.` : `Source observation: ${absolute(entry.observedAt)}.`;
}
// A retained row is one wire entry, or the gap entries or boot markers of one episode with a line per source.
export function retainedRowText(row) {
  const first = row.entries[0];
  const recorded = `Recorded by the collector: ${absolute(first.recordedAt)}.`;
  if (row.type === null) {
    const before = historyValue(first.domain, first.before), after = historyValue(first.domain, first.after);
    return {
      gap: false, title: `${HISTORY_KINDS[first.kind]} · ${HISTORY_DOMAINS[first.domain]}`, label: safe(first.label),
      detail: first.kind === "baseline-established" ? HISTORY_BASELINE : before && after ? `${before} → ${after}` : after || before,
      time: `${SOURCE_NAMES[first.source]} · ${observationSpan(first)} ${recorded}`
    };
  }
  const gap = row.type !== "boot-recorded";
  // A marker has no observation of its own: its earlier time is where the unobserved interval begins. Boot markers carry none.
  const lines = row.type !== "gap" ? [] : row.entries.map(entry => `${SOURCE_NAMES[entry.source]} · ${entry.kind === "marker"
    ? `Gap begins: ${absolute(entry.previousObservedAt)}.${entry.count === null ? "" : ` Suppressed entries: ${entry.count}.`}` : observationSpan(entry)}`);
  return {
    gap, title: `${HISTORY_KINDS[gap ? "observation-gap" : "marker"]} · ${HISTORY_DOMAINS["source-coverage"]}`,
    label: [...new Set(row.entries.map(entry => SOURCE_NAMES[entry.source]))].join(", "),
    detail: [...new Set(row.entries.map(entry => entry.reason))].map(reason => RETAINED_REASONS[reason]).join(" "),
    time: [...lines, recorded].join("\n")
  };
}

// The saved value is ledgerId:sequence, both public and opaque. Anything else
// is no value.
export function parseSeen(raw) {
  if (typeof raw !== "string" || raw.length > 49) return null;
  const match = /^([a-f0-9]{32}):(0|[1-9][0-9]{0,15})$/.exec(raw);
  const sequence = match ? Number(match[2]) : NaN;
  return Number.isSafeInteger(sequence) ? { ledgerId: match[1], sequence } : null;
}
export function formatSeen(ledgerId, sequence) { return `${ledgerId}:${sequence}`; }

// Counts of what the held view holds beyond the saved value: resource changes
// and gap episodes. Null means nothing is shown: no saved value, another
// ledger, or a saved sequence the ledger has not reached. atLeast marks a
// lower bound: some sequence between the saved one and the envelope sequence
// is not held, wherever it lies. The collector assigns sequences without
// holes, so a missing one was pruned, excluded by age or coalesced away, lies
// before the capped tail or has not been paged in yet.
export function stripCounts(view, seen) {
  if (!view?.available || !seen || seen.ledgerId !== view.ledgerId || seen.sequence > view.sequence) return null;
  const newer = view.entries.filter(entry => entry.sequence > seen.sequence);
  return {
    changes: newer.filter(entry => entry.domain !== "source-coverage").length,
    gaps: episodes(newer).length,
    atLeast: newer.length < view.sequence - seen.sequence
  };
}
// Nothing to report stays quiet: no strip without counts, or when both counts
// are zero and nothing was capped or pruned.
export function stripShown(counts) {
  return Boolean(counts && (counts.changes || counts.gaps || counts.atLeast));
}
export function stripText(counts) {
  const prefix = counts.atLeast ? "at least " : "";
  const limits = [counts.gaps > 0 ? "changes during gaps are unknown" : "", counts.atLeast ? "entries no longer held were not counted" : ""].filter(Boolean);
  return `Since you last opened AID in this browser: ${prefix}${plural(counts.changes, "change", "changes")}, ${prefix}${plural(counts.gaps, "observation gap", "observation gaps")}${limits.length ? `; ${limits.join("; ")}` : ""}.`;
}
// Called once, when the paging rounds of a session's first settled trigger
// have ended. The strip is computed against the saved value, which then
// advances to the highest held sequence, or to the envelope sequence when no
// entry is held. An unavailable history reaches no storage. Fixture mode
// reads but never saves, so a synthetic ledger cannot replace the position of
// a real one. Blocked storage leaves the page usable and returns a notice.
export function settleSeen({ view, storage, stored = HISTORY_SEEN_STORED }) {
  if (!stored || !view?.available) return { counts: null, notice: "" };
  const notices = [];
  let raw = null;
  try { raw = storage().getItem(HISTORY_SEEN_KEY); }
  catch { notices.push("The last seen history position could not be read in this browser. Changes since your last visit are not counted."); }
  const counts = stripCounts(view, parseSeen(raw));
  const next = formatSeen(view.ledgerId, view.entries.at(-1)?.sequence ?? view.sequence);
  if (view.mode !== "fixture" && next !== raw) {
    try { storage().setItem(HISTORY_SEEN_KEY, next); }
    catch { notices.push("The last seen history position could not be saved in this browser. The next visit cannot count changes since this one."); }
  }
  return { counts, notice: notices.join(" ") };
}

// A held view is the newest part of the collector's view only once it reaches
// the envelope sequence. Until then paging has not ended and newer entries
// are still to come.
const reachesNewest = view => view.entries.at(-1)?.sequence === view.sequence;
// The disclosure's count: what this page holds of the collector's view.
export function retainedCount(view) {
  if (!view) return "";
  if (!view.available) return "unavailable";
  const held = view.entries.length;
  if (held >= view.entryCount) return plural(held, "entry", "entries");
  return reachesNewest(view) ? `newest ${number(held)} of ${number(view.entryCount)}` : `${number(held)} of ${number(view.entryCount)} loaded, newer entries pending`;
}
// The line above the retained list. An unavailable or absent view has no rows to count.
export function retainedWindowText(view, window) {
  if (!view?.available) return "";
  return historyWindowText(window, { entries: view.entries.length, newest: view.entries.length >= view.entryCount || reachesNewest(view) });
}
// Where the entries live, what this page holds of them and the dropped count.
// The collector loses its running dropped count on an unclean exit, hence
// "at least".
export function retainedStatements(view) {
  const held = view.entries.length;
  const capped = held >= view.entryCount ? ""
    : reachesNewest(view) ? ` This page holds the newest ${number(held)} of ${number(view.entryCount)} retained entries.`
    : ` This page has loaded ${number(held)} of ${number(view.entryCount)} retained entries; newer entries are pending.`;
  const dropped = view.dropped > 0
    ? `At least ${plural(view.dropped, "entry was", "entries were")} removed by the entry and size limits or discarded at the change limit or under load since this ledger began; entries removed by age are not counted.`
    : "No removed or discarded entries are recorded for this ledger; the count is a lower bound, because an unclean collector exit loses the running count, and entries removed by age are not counted.";
  return `${STORAGE[view.mode] ?? STORAGE.live}${capped} ${dropped}`;
}
