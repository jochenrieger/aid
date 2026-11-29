export const FOLDS_KEY = "aid.folds.v1";
// The overview sections in page order.
export const SECTIONS = ["projects", "routes", "processes", "containers", "scheduled"];
// The sources each section reads, its own first: the one its count and message
// read. A folded heading states the worst of them in the source band's words.
export const FOLD_SOURCES = {
  projects: ["ddev"], routes: ["tailscale"], processes: ["native"], containers: ["containers"],
  scheduled: ["launchd-definitions", "launchd-runtime", "launchd-disabled"]
};

// Folds are public preference data like the appearance choice: section ids
// only, independent of authentication, observation state and the lifecycle of
// a dashboard session. The stored value is a JSON array of the folded ids.
// storage is a Storage or a function returning one, since reaching it can throw.
const open = storage => typeof storage === "function" ? storage() : storage;

export function readFolds(storage) {
  try {
    const saved = JSON.parse(open(storage).getItem(FOLDS_KEY));
    if (!Array.isArray(saved)) return new Set();
    return new Set(SECTIONS.filter(id => saved.includes(id)));
  } catch {
    return new Set();
  }
}
export function writeFolds(storage, folds) {
  try {
    const folded = SECTIONS.filter(id => folds.has(id));
    const store = open(storage);
    // Everything expanded is the default and leaves no preference behind.
    if (folded.length) store.setItem(FOLDS_KEY, JSON.stringify(folded));
    else store.removeItem(FOLDS_KEY);
    return true;
  } catch {
    return false;
  }
}
// The sections to render folded. Folds belong to the overview: a tab view shows
// its section open. A search opens every section with matches and leaves the
// folds themselves alone, so they return when the query clears.
export function effectiveFolds({ folds, view, query, matches }) {
  if (view !== "overview") return new Set();
  const searching = Boolean(String(query ?? "").trim());
  return new Set(SECTIONS.filter(id => folds.has(id) && !(searching && matches.has(id))));
}
export function allFolded(folds) {
  return SECTIONS.every(id => folds.has(id));
}
export function foldAllLabel(folds) {
  return allFolded(folds) ? "Expand all" : "Collapse all";
}
export function toggleFold(folds, id) {
  const next = new Set(folds);
  if (!SECTIONS.includes(id)) return next;
  if (next.has(id)) next.delete(id); else next.add(id);
  return next;
}
export function setAll(folded) {
  return new Set(folded ? SECTIONS : []);
}
// Worst first. A folded summary exists so that unknown, stale and partial
// states stay visible, so the source that says least about the section wins:
// one with no observation to offer (unavailable, unsupported, out of scope),
// then one still awaited, then a partial one, then an ok one whose coverage
// is not complete (the page labels it "Coverage unknown"), then a complete
// one. Freshness follows the same idea: unknown says less than stale. A
// missing source has no availability and counts as unavailable, as does a
// word outside the table.
const AVAILABILITY_RANK = ["unavailable", "unsupported", "out-of-scope", "initializing", "partial", "ok-incomplete", "ok"];
const FRESHNESS_RANK = ["unknown", "stale", "fresh"];
const rank = (table, value) => Math.max(table.indexOf(value), 0);
const availabilityKey = candidate => candidate.availability === "ok" && candidate.complete !== true ? "ok-incomplete" : candidate.availability;
// candidates are { id, availability, complete, freshness } in FOLD_SOURCES
// order, the freshness being the effective one the caller computed. Returns
// the candidate with the worst availability and, among equals, the worst
// freshness. A tie goes to the earlier one, so the section's own source wins
// it.
export function worstSource(candidates) {
  let worst = null;
  for (const candidate of candidates) {
    if (worst === null) { worst = candidate; continue; }
    const availability = rank(AVAILABILITY_RANK, availabilityKey(candidate)) - rank(AVAILABILITY_RANK, availabilityKey(worst));
    if (availability < 0 || (availability === 0 && rank(FRESHNESS_RANK, candidate.freshness) < rank(FRESHNESS_RANK, worst.freshness))) worst = candidate;
  }
  return worst;
}
// The source a folded heading states: the worst one, named only when it is
// not the section's own (the first candidate), whose state the heading would
// have shown anyway.
export function foldSource(candidates) {
  const worst = worstSource(candidates);
  return { worst, named: worst !== null && worst !== candidates[0] };
}
// One line for a folded heading: the source state in the source band's words, then the counts the rows would have shown.
// source names the source the state belongs to when it is not the section's own.
export function foldSummary({ source = "", availability, freshness, extras = [] }) {
  const line = [availability, freshness, ...extras].filter(Boolean).join(" · ");
  return source ? `${source}: ${line}` : line;
}
