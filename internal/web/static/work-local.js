// Local server controls of the Work area (plans 024 and 025): the status
// envelope AID's server answers with, what one declared server (a project's
// dev or local production surface, or a legacy enrollment) shows and offers,
// and the nodes the Work host hands to the launcher's optional slot: a footer
// bar in a row or a card (the state, one Start or Stop, one Open) and every
// server with its address and phases in the details sheet. Nothing
// here fetches, stores or imports the launcher. The status is untrusted
// input: it is validated and bounded before any of it is shown, and an action
// is offered only where the server's own can_start or can_stop says so. The
// wire keeps its name, enrollments, for every server it lists.

import { validSourceContext } from "./work-model.js";

export const CONTROLS_SCHEMA = "aid.controls/v1";
export const CONTROLS_PATH = "/api/v1/work/local";
// The supervisor's IPC answer is at most 512 KiB and lists at most 128 servers.
export const CONTROLS_LIMIT = 512 * 1024;
export const ACTION_LIMIT = 1024;
export const ENROLLMENT_LIMIT = 128;
export const LOCAL_STATES = ["stopped", "starting", "running", "stopping", "failed", "external", "unknown"];
export const LOCAL_READINESS = ["unchecked", "checking", "ready", "failed"];
export const POLL_TRANSITION = 2000;
export const POLL_IDLE = 15000;

const AVAILABILITY = ["ok", "unavailable"];
const MANAGERS = ["command", "ddev"];
const ACTIONS = ["start", "stop"];
const ID = /^[a-z0-9-]{1,64}$/;
const CODE = /^[a-z0-9_]{0,64}$/;
const OPAQUE = /^[\x21-\x7e]{0,96}$/;
const CONTROL_CHARACTERS = /[\u0000-\u001f\u007f-\u009f]/;
const UNAVAILABLE = {
  supervisor_absent: "AID's control service is not running",
  supervisor_busy: "AID's control service is busy",
  protocol_unsupported: "AID's control service has a version that does not match this page"
};

// What the page says for the reason codes of a server. The service's own sentence, which must match its code word for
// word, is kept for a code this page does not know.
const REASONS = {
  setup_needs_review: "A startup file changed since this server was set up",
  ownership_unknown: "AID cannot tell whether an earlier run has ended. It does not start or stop anything here until that is clear",
  port_busy: "The local address is already in use",
  prerequisite_missing: "Something this server needs is missing or has changed",
  engine_unverified: "AID could not check the local container engine",
  admission_incomplete: "AID could not read the current state completely",
  start_failed: "The start ended without a running server",
  stop_failed: "The stop ended, but not everything that belongs to this server is gone",
  endpoint_unattributed: "The address answers, but AID cannot tell whether this server is the one answering",
  partial: "The environment runs, but a later step failed",
  persist_failed: "AID could not save the state of this run",
  busy: "AID is already starting or stopping this server",
  unknown_enrollment: "AID does not know this server",
  root_busy: "Another server of this project is starting, running or in an unclear state",
  source_unavailable: "The server settings of this project are missing or cannot be used"
};
const reasonWords = entry => Object.hasOwn(REASONS, entry.reason) ? `${REASONS[entry.reason]}.` : entry.message;
// A project's .aid.yml that offers no controls comes as an entry that can do nothing. No declared server can have this ID.
const MANIFEST_SURFACE = ".aid.yml";
export const serversOnly = list => list.filter(shown => shown.surface !== MANIFEST_SURFACE);
// The sentence for such an entry: that the file was not used, and the one fixed reason that came with it.
export function manifestWords(list) {
  const shown = list.find(each => each.surface === MANIFEST_SURFACE);
  if (!shown) return "";
  const what = `${manifestLine(shown, list.length > 1)} ${shown.notes[0] ?? shown.message}`.trim();
  return shown.known ? `${what} AID checks it again within about 30 seconds.` : what;
}
// Without a status from the control service this is only what it said last, and nothing is read again.
const manifestLine = (shown, partly = false) => `${shown.known ? "" : "Last known: "}AID could not use ${partly ? "part of " : ""}${shown.label}.`;

export class ControlsDataError extends Error {
  constructor(code) { super(code); this.code = code; }
}
const invalid = () => { throw new ControlsDataError("invalid"); };
const object = value => Boolean(value) && typeof value === "object" && !Array.isArray(value);
const words = (value, limit) => typeof value === "string" && value.length <= limit && !CONTROL_CHARACTERS.test(value) ? value : invalid();
const pattern = (value, test) => typeof value === "string" && test.test(value) ? value : invalid();
const one = (value, allowed) => allowed.includes(value) ? value : invalid();
const flag = value => typeof value === "boolean" ? value : invalid();
const stamp = (value, required) => typeof value === "string" && value.length <= 40 && (value === "" ? !required : Number.isFinite(Date.parse(value))) ? value : invalid();
const bounded = (value, limit) => Array.isArray(value) && value.length <= limit ? value : invalid();

// An address this page may offer as "Open local": http or https, no
// credentials, and a host that names this machine by itself (localhost, a
// loopback literal) or by DDEV's public loopback domain. The supervisor
// resolves and checks the enrolled address; the browser cannot resolve, so it
// accepts by name only and offers nothing for any other host.
export function safeLocalUrl(value) {
  if (typeof value !== "string" || value === "" || value.length > 2048 || CONTROL_CHARACTERS.test(value) || /\s/.test(value)) return null;
  let url;
  try { url = new URL(value); } catch { return null; }
  if (!["http:", "https:"].includes(url.protocol) || url.username || url.password) return null;
  const host = url.hostname.toLowerCase();
  const loopback = host === "localhost" || host.endsWith(".localhost") || host === "[::1]" || /^127(\.\d{1,3}){3}$/.test(host) || host.endsWith(".ddev.site");
  return loopback ? url.href : null;
}

function validPhase(value) {
  if (!object(value)) invalid();
  return {
    id: pattern(value.id, ID), label: words(value.label, 80), state: one(value.state, LOCAL_STATES), readiness: one(value.readiness, LOCAL_READINESS),
    reason: pattern(value.reason, CODE), message: words(value.message, 240)
  };
}
function validEntry(value) {
  if (!object(value)) invalid();
  const record = words(value.record_key, 512);
  if (record === "") invalid();
  const url = words(value.url, 2048);
  // One server is never both startable and stoppable; a status that says so is not the contract.
  if (flag(value.can_start) && flag(value.can_stop)) invalid();
  return {
    id: pattern(value.id, ID), record_key: record, surface_id: words(value.surface_id, 128), label: words(value.label, 80),
    manager: one(value.manager, MANAGERS), state: one(value.state, LOCAL_STATES), readiness: one(value.readiness, LOCAL_READINESS),
    reason: pattern(value.reason, CODE), message: words(value.message, 240),
    revision: Number.isSafeInteger(value.revision) && value.revision >= 0 ? value.revision : invalid(),
    run_id: pattern(value.run_id, OPAQUE), changed_at: stamp(value.changed_at, false),
    can_start: flag(value.can_start), can_stop: flag(value.can_stop),
    // An address that is not a safe local one is not kept at all.
    url: safeLocalUrl(url) ?? "",
    phases: bounded(value.phases, 4).map(validPhase),
    notes: value.notes === undefined ? [] : bounded(value.notes, 4).map(note => words(note, 80))
  };
}
// The envelope as this page keeps it: known members only, every one checked.
export function validateControls(value) {
  if (!object(value)) invalid();
  if (value.schema !== CONTROLS_SCHEMA) throw new ControlsDataError("schema");
  if (!validSourceContext(value.sourceContext)) invalid();
  const sourceContext = value.sourceContext;
  const availability = one(value.availability, AVAILABILITY);
  const enrollments = bounded(value.enrollments, ENROLLMENT_LIMIT).map(validEntry);
  if (new Set(enrollments.map(entry => entry.id)).size !== enrollments.length) invalid();
  const epoch = pattern(value.epoch, OPAQUE);
  if (availability === "ok" ? epoch === "" : enrollments.length > 0) invalid();
  return { availability, reason: pattern(value.reason, CODE), sourceContext, epoch, observed_at: stamp(value.observed_at, availability === "ok"), enrollments };
}

// The complete body of an action: the five members and nothing else. The page
// names an enrollment and repeats what it saw; it never sends a command, a
// path, an address or a manager.
export function controlAction({ id, action, epoch, revision, run_id }) {
  if (typeof id !== "string" || !ID.test(id) || !ACTIONS.includes(action) || typeof epoch !== "string" || epoch === "" || !OPAQUE.test(epoch)
    || !Number.isSafeInteger(revision) || revision < 0 || typeof run_id !== "string" || !OPAQUE.test(run_id)) throw new ControlsDataError("invalid");
  const body = JSON.stringify({ id, action, epoch, revision, run_id });
  if (body.length > ACTION_LIMIT) throw new ControlsDataError("invalid");
  return body;
}

// A server AID started, or one started elsewhere whose process or containers the supervisor identified.
export const ownServer = entry => entry?.state === "running" || (entry?.state === "external" && (entry.can_stop || entry.manager === "ddev"));
export const inTransition = entry => entry.state === "starting" || entry.state === "stopping";
export const pollDelay = (entries, pending = false) => pending || entries.some(inTransition) ? POLL_TRANSITION : POLL_IDLE;
export const unavailableWords = reason => UNAVAILABLE[reason] ?? "AID's control service could not be reached or verified";

// A server started outside AID is running as any other: its state, its readiness and what the server permits are
// what the page shows. Where it came from is the server's business; a refused Stop names its reason.
const RUNS = ["running", "external"];
const ACTIVE = ["starting", "running", "stopping", "external"];
function stateWords(state, readiness) {
  if (RUNS.includes(state)) return readiness === "ready" ? "Running" : readiness === "checking" ? "Running · checking" : readiness === "failed" ? "Running · not ready" : "Running · not checked";
  return { stopped: "Stopped", starting: "Starting", stopping: "Stopping", failed: "Failed", unknown: "Unknown" }[state];
}
function stateTone(state, readiness) {
  if (RUNS.includes(state)) return readiness === "ready" ? "ok" : "attention";
  return { stopped: "off", starting: "attention", stopping: "attention", failed: "bad", unknown: "unknown" }[state];
}
// The action the server permits now, or null. A start may be cancelled: Stop
// is offered while starting when the server says can_stop, so a build that
// is still running can be ended before a listener exists. A server started
// outside AID offers Stop exactly when the server says can_stop. Nothing is
// offered while stopping, for a Start while starting (it would be a second
// start), or when both actions are claimed at once: the page does not guess.
export function offeredAction(entry) {
  if (entry.state === "stopping" || (entry.can_start && entry.can_stop)) return null;
  return entry.can_stop ? "stop" : entry.can_start && entry.state !== "starting" ? "start" : null;
}
const hostOf = url => { try { return new URL(url).host; } catch { return ""; } };
// What one declared server shows. available is false while the supervisor is
// not reached or the status could not be read: the last known entry is then
// unknown and offers nothing. pending is the action this page sent and has no
// answer for yet. The button keeps one node through every state, so its verb
// and whether it is enabled are all that change. The words still say Starting
// while the button offers Stop: the status and the permission are separate.
// The label is the declared surface's own; the page infers no mode from it.
// Open is offered only for a server that runs and answers ready; the address
// itself is kept for the details.
export function presentLocal(entry, { available = true, problem = "", pending = null, note = "" } = {}) {
  const action = available && !pending ? offeredAction(entry) : null;
  const verb = pending ?? action ?? (entry.state === "starting" ? "start" : [...RUNS, "stopping"].includes(entry.state) ? "stop" : "start");
  // A transition the server does not let this page cancel, or an action this page sent and has no answer for, keeps
  // the button inert with its verb; the state words say what is under way. A cancellable start shows Stop.
  const busy = pending !== null || (available && (entry.state === "stopping" || (entry.state === "starting" && !action)));
  const lost = problem || unavailableWords("");
  // A start that runs in phases names the one under way.
  const phase = entry.state === "starting" && entry.phases.length > 1 ? entry.phases.find(each => each.state === "starting") : null;
  const said = !available ? `Unknown · ${lost}` : phase ? `Starting · ${phase.label || phase.id}` : stateWords(entry.state, entry.readiness);
  const message = available ? reasonWords(entry) : "";
  const why = !available ? lost : pending ? "Another action is in progress" : busy ? said : reasonWords(entry) || "Not available in this state";
  const url = available && RUNS.includes(entry.state) && entry.readiness === "ready" ? entry.url : "";
  const openReason = url ? "" : !available ? lost : !entry.url ? "No local address is set"
    : RUNS.includes(entry.state) ? "Not ready yet" : entry.state === "starting" ? "Opens once the server is ready" : "Not running";
  return {
    id: entry.id, surface: entry.surface_id, label: entry.label || entry.surface_id || "Local server", tone: available ? stateTone(entry.state, entry.readiness) : "unknown",
    active: available && ACTIVE.includes(entry.state),
    words: said,
    // The bar's one line: a failure or a refusal carries its reason; a running server's diagnostics stay in the details.
    summary: message && available && ["failed", "unknown", "stopped"].includes(entry.state) ? `${said} · ${message}` : said,
    message, changedAt: available ? entry.changed_at : "", note,
    button: { verb, label: verb === "stop" ? "Stop" : "Start", enabled: action !== null, action, busy, reason: action !== null ? "" : why },
    url, address: entry.url, host: hostOf(url || entry.url), openReason,
    phases: entry.phases.map(each => ({ id: each.id, label: each.label || each.id, tone: available ? stateTone(each.state, each.readiness) : "unknown", words: available ? stateWords(each.state, each.readiness) : "Unknown", message: available ? reasonWords(each) : "" })),
    notes: entry.notes, known: available,
    evidence: !available || ["failed", "unknown"].includes(entry.state)
  };
}
// The server a row or a card controls among the record's servers (results of presentLocal): the one chosen on this
// page while it is still listed, else the first that is active, else the first.
export function chosenLocal(list, chosen = "") {
  return list.find(shown => shown.id === chosen) ?? list.find(shown => shown.active) ?? list[0] ?? null;
}
// The short chip words of a record whose servers are exactly one development and one local production surface, by
// the declared surface IDs alone: the same prefix (empty, or before a "-", "_" or ".") before an exact final token,
// or a bare prefix beside its own production surface ("web" and "web-local-production"), where the bare one is
// the development server. Returns a Map of server ID to "dev" or "prod", or null for anything else, which keeps
// the declared labels. It names a chip only and infers no command, state or permission.
const PAIR_TOKENS = [["development", "dev"], ["dev", "dev"], ["local-production", "prod"], ["production", "prod"], ["prod", "prod"]];
function pairReadings(surface) {
  const readings = [];
  for (const [token, kind] of PAIR_TOKENS) {
    if (surface === token) readings.push([kind, ""]);
    else if (surface.endsWith(token) && "-_.".includes(surface.at(-token.length - 1))) readings.push([kind, surface.slice(0, -token.length - 1)]);
  }
  return readings;
}
export function compactPair(list) {
  if (list.length !== 2 || list.some(shown => typeof shown.surface !== "string" || shown.surface === "")) return null;
  const [one, two] = list.map(shown => pairReadings(shown.surface));
  const found = kind => new Map([[list[0].id, kind], [list[1].id, kind === "dev" ? "prod" : "dev"]]);
  for (const [kind, prefix] of one) {
    if (two.some(([other, rest]) => other !== kind && rest === prefix)) return found(kind);
    if (kind === "prod" && prefix !== "" && list[1].surface === prefix) return found("prod");
  }
  if (two.some(([kind, prefix]) => kind === "prod" && prefix !== "" && list[0].surface === prefix)) return found("dev");
  return null;
}
// The servers in the order a row, a card or the details show them: a dev/prod pair always reads dev then prod,
// whatever the declaration or the status lists first; anything else keeps the listed order.
export function orderedLocal(list) {
  const pair = list.length > 1 ? compactPair(list) : null;
  return { pair, list: pair ? [...list].sort((a, b) => (pair.get(a.id) === "dev" ? 0 : 1) - (pair.get(b.id) === "dev" ? 0 : 1)) : list };
}
// Whether the record's servers replace one of the launcher's controls, judged by the action that control performs
// (directory.js lists each it drew: the primary Open or command, and a command beside it): the same declared surface,
// the same address, or the command the project declares for one of them. A different destination, a public site or a
// command of something else stays the launcher's.
const canonical = url => { try { return new URL(url).href; } catch { return ""; } };
export function replacesPrimary(list, primary) {
  if (!primary || !list.length) return false;
  return list.some(shown => {
    if (primary.type === "open") {
      const id = primary.endpoint?.id;
      return (typeof id === "string" && id !== "" && id === shown.surface) || (shown.address !== "" && canonical(primary.url) === canonical(shown.address));
    }
    return primary.type === "copy" && typeof primary.command?.source === "string" && shown.surface !== "" && primary.command.source === `PROJECT.yml surfaces.${shown.surface}.up`;
  });
}
// A launcher control that stays beside the bar and opens an address outside this machine is a public site: it is
// shown as a quiet Website link. A local address, a command or anything else keeps its own form.
export const publicSite = action => action?.type === "open" && typeof action.url === "string" && action.url !== "" && safeLocalUrl(action.url) === null;
// Enter and Option+digit on a record whose servers replace the primary action: what the bar's Open opens now for the
// chosen server, else the details. Never a Start or a Stop. null leaves the press to the launcher.
export function localLaunch(all, primary, chosen = "") {
  const list = serversOnly(all);
  if (!replacesPrimary(list, primary)) return null;
  // The same server the bar shows: the dev-first order decides which one is first.
  const current = chosenLocal(orderedLocal(list).list, chosen);
  return current?.url ? { open: current.url } : { details: true };
}
// The one line a finished transition is announced with, or "" when nothing
// ended: a poll that changes nothing says nothing.
export function announcement(previous, next, name) {
  if (!previous || !inTransition(previous) || inTransition(next)) return "";
  return `${[name, next.label].filter(Boolean).join(", ")}: ${stateWords(next.state, next.readiness)}${next.message && next.state !== "external" ? `. ${reasonWords(next)}` : ""}`;
}
// What the page says after an action's answer that changed nothing.
export function outcomeNote(outcome, action) {
  const verb = action === "stop" ? "stopped" : "started";
  if (outcome === "conflict") return `Not ${verb}: the server's state had changed. The current state is shown.`;
  if (outcome === "unavailable") return `Not ${verb}: AID's control service is not available.`;
  if (outcome === "refused") return `Not ${verb}: AID refused the request.`;
  if (outcome === "busy") return `Not ${verb}: another action is in progress.`;
  if (outcome === "unknown") return "AID did not confirm the action. The current state is shown once it is read.";
  return "";
}
export function clock(value, now = new Date()) {
  const date = new Date(value);
  if (!value || !Number.isFinite(+date)) return "";
  return date.toDateString() === now.toDateString() ? date.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" })
    : date.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}

/* Nodes. A slot is created once per row, card or details sheet and patched in
   place afterwards, so a status change never rebuilds the list and a focused
   button stays the same element. A row or a card holds one bar: the state,
   which opens the details, then two slots that never move, the one action the
   server permits and Open, a square arrow shown only with a ready address. A record with two or more servers gets a chip per
   server above the bar; the bar controls the chosen one. The details list
   every server with its address, phases and notes. */
// The entry's name and the host's actions of each slot, kept beside the node.
const HOSTS = new WeakMap();
const make = (tag, cls, value) => { const node = document.createElement(tag); if (cls) node.className = cls; if (value != null) node.textContent = value; return node; };
const say = (node, value) => { if (node.textContent !== value) node.textContent = value; };
const attribute = (node, name, value) => { if (value == null) node.removeAttribute(name); else if (node.getAttribute(name) !== value) node.setAttribute(name, value); };
const mark = () => { const node = make("span", "work-local-mark"); node.setAttribute("aria-hidden", "true"); return node; };
// The arrow every Open shows: the same stroke as the launcher's icons.
const arrow = () => {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg"), path = document.createElementNS("http://www.w3.org/2000/svg", "path");
  for (const [key, value] of [["width", "16"], ["height", "16"], ["viewBox", "0 0 16 16"], ["aria-hidden", "true"], ["class", "work-local-arrow"]]) svg.setAttribute(key, value);
  for (const [key, value] of [["d", "M4.5 11.5 11.5 4.5M6 4.5h5.5V10"], ["fill", "none"], ["stroke", "currentColor"], ["stroke-width", "1.5"], ["stroke-linecap", "round"], ["stroke-linejoin", "round"]]) path.setAttribute(key, value);
  svg.append(path);
  return svg;
};

// place is "row", "card" or "detail". hooks: act(id, action), choose(id) for a chip, details() for the state.
// The slot stays hidden until a server is shown in it.
export function createLocalSlot(place, name, onAct, { choose = null, details = null } = {}) {
  const slot = make(place === "detail" ? "section" : "div", "dir-local");
  slot.dataset.place = place;
  slot.hidden = true;
  HOSTS.set(slot, { name, act: onAct, choose, details });
  if (place === "detail") slot.append(make("h3", null, "Local server"));
  else {
    const modes = make("div", "work-local-modes"); modes.setAttribute("role", "group"); modes.setAttribute("aria-label", `Servers of ${name}`); modes.hidden = true;
    slot.append(modes, createBar(slot, place), make("span", "work-local-note"));
  }
  return slot;
}
// One bar. Its buttons act on the server the bar shows when they are pressed, so a chip changes what they do
// without replacing them.
function createBar(slot, place) {
  const bar = make("div", "work-local-bar");
  bar.setAttribute("role", "group");
  const label = make("span", "work-local-label");
  label.hidden = place !== "detail";
  const state = make(place === "detail" ? "span" : "button", "work-local-state");
  if (place !== "detail") { state.type = "button"; state.addEventListener("click", () => HOSTS.get(slot)?.details?.()); }
  state.append(mark(), make("span", "work-local-words"));
  const button = make("button", "work-local-act"); button.type = "button";
  button.addEventListener("click", () => { if (button.getAttribute("aria-disabled") !== "true" && bar.dataset.id) HOSTS.get(slot)?.act?.(bar.dataset.id, button.dataset.action); });
  const open = make("a", "work-local-open"); open.target = "_blank"; open.rel = "noopener noreferrer";
  open.append(arrow(), make("b", null, "Open"));
  if (place === "detail") open.append(make("code"));
  bar.append(label, state, button, open);
  return bar;
}
function patchBar(slot, bar, shown) {
  const [label, state, button, open] = bar.children, host = HOSTS.get(slot), detail = slot.dataset.place === "detail";
  bar.dataset.id = shown.id;
  bar.dataset.tone = shown.tone;
  attribute(bar, "aria-label", `Local server ${shown.label} of ${host.name}`);
  say(label, shown.label);
  say(state.lastElementChild, detail ? shown.words : shown.summary);
  attribute(state, "title", detail ? null : shown.summary);
  if (!detail) attribute(state, "aria-label", `${shown.label} of ${host.name}: ${shown.summary}. Details`);
  say(button, shown.button.label);
  button.dataset.action = shown.button.action ?? "";
  button.dataset.verb = shown.button.verb;
  attribute(button, "aria-disabled", shown.button.enabled ? null : "true");
  attribute(button, "title", shown.button.reason || null);
  attribute(button, "aria-label", `${shown.button.label} ${shown.label} of ${host.name}${shown.button.reason ? `. Unavailable: ${shown.button.reason}` : ""}`);
  // Open keeps its node and its place. In a row or a card it is shown only with a ready address, as a square arrow;
  // the details keep a disabled link that names why there is nothing to open. An Open that holds the focus hands it
  // to the bar's state before it goes, so a lost readiness or supervisor never drops the keyboard.
  const gone = !detail && !shown.url;
  if (gone && !open.hidden && document.activeElement === open) state.focus();
  open.hidden = gone;
  attribute(open, "href", shown.url || null);
  attribute(open, "role", shown.url ? null : "link");
  attribute(open, "tabindex", shown.url ? null : "0");
  attribute(open, "aria-disabled", shown.url ? null : "true");
  attribute(open, "title", shown.url ? shown.host : shown.openReason);
  attribute(open, "aria-label", shown.url ? `Open ${shown.label} of ${host.name} at ${shown.host}` : `Open ${shown.label} of ${host.name}. Unavailable: ${shown.openReason}`);
  if (detail) say(open.lastElementChild, shown.host);
}
function patchModes(slot, modes, list, current, pair) {
  const several = list.length > 1;
  modes.hidden = !several;
  // A dev/prod pair is one full-width row of two equal segments with the short words; the full names stay spoken.
  modes.toggleAttribute("data-pair", pair !== null);
  if (!several) { modes.replaceChildren(); return; }
  const held = new Map(Array.from(modes.children).map(chip => [chip.dataset.id, chip]));
  let before = null;
  for (const shown of list) {
    let chip = held.get(shown.id);
    held.delete(shown.id);
    if (!chip) {
      chip = make("button", "work-local-mode"); chip.type = "button"; chip.dataset.id = shown.id;
      chip.append(mark(), make("span", "work-local-label"));
      chip.addEventListener("click", () => HOSTS.get(slot)?.choose?.(chip.dataset.id));
    }
    chip.dataset.tone = shown.tone;
    say(chip.lastElementChild, pair?.get(shown.id) ?? shown.label);
    attribute(chip, "aria-pressed", String(shown === current));
    attribute(chip, "title", pair ? `${shown.label}: ${shown.summary}` : shown.summary);
    attribute(chip, "aria-label", `${shown.label}: ${shown.summary}`);
    if ((before ? before.nextElementSibling : modes.firstElementChild) !== chip) { if (before) before.after(chip); else modes.prepend(chip); }
    before = chip;
  }
  for (const gone of held.values()) gone.remove();
}
// The details sheet adds what a bar has no room for: the address, the phases, the last change, why an action is
// unavailable, the explanation, the setup notes and where the observations are. It is rebuilt only when its
// content changes.
function patchExtra(entry, shown, now) {
  const at = clock(shown.changedAt, now), refused = shown.button.enabled || shown.button.busy ? "" : shown.button.reason;
  const signature = JSON.stringify([shown.message, shown.address, shown.phases, shown.notes, shown.evidence, at, refused, shown.button.verb]);
  let extra = entry.querySelector(".work-local-extra");
  if (extra?.dataset.signature === signature) return;
  const next = make("div", "work-local-extra");
  next.dataset.signature = signature;
  if (shown.message) next.append(make("p", "work-local-message", shown.message));
  const facts = make("dl", "dir-detail-facts"), address = make("dd");
  address.append(shown.address ? make("code", null, shown.address) : "Not set");
  facts.append(make("dt", null, "Address"), address);
  for (const phase of shown.phases) {
    const value = make("dd", "work-local-phase");
    value.dataset.tone = phase.tone;
    value.append(mark(), make("span", "work-local-words", phase.message ? `${phase.words} · ${phase.message}` : phase.words));
    facts.append(make("dt", null, phase.label), value);
  }
  if (refused && refused !== shown.message) facts.append(make("dt", null, `${shown.button.verb === "stop" ? "Stop" : "Start"} unavailable`), make("dd", null, refused));
  if (at) facts.append(make("dt", null, "Last change"), make("dd", null, at));
  next.append(facts);
  if (shown.notes.length) { const notes = make("ul", "work-local-notes"); for (const note of shown.notes) notes.append(make("li", null, note)); next.append(notes); }
  if (shown.evidence) {
    const pointer = make("small", null, "What runs on this Mac is listed in ");
    const link = make("a", null, "Services"); link.href = "#services";
    pointer.append(link, ".");
    next.append(pointer);
  }
  if (extra) extra.replaceWith(next); else entry.append(next);
}
// Shows the given servers (results of presentLocal) in a slot, keeping the bars, chips and buttons it already
// holds. chosen is the server picked on this page for a row or a card, if any.
export function patchLocalSlot(slot, shown, now = new Date(), chosen = "") {
  const { pair, list } = orderedLocal(serversOnly(shown)), manifest = manifestWords(shown);
  slot.hidden = shown.length === 0;
  if (slot.dataset.place !== "detail") {
    const [modes, bar, note] = slot.children, current = chosenLocal(list, chosen);
    patchModes(slot, modes, list, current, pair);
    bar.hidden = !current;
    if (current) { patchBar(slot, bar, current); say(note, current.note); }
    else { say(note, manifest ? `${manifestLine(shown[0])} Open the details to see why.` : ""); }
    return;
  }
  say(slot.firstElementChild, list.length > 1 ? "Local servers" : "Local server");
  const held = new Map(Array.from(slot.querySelectorAll(".work-local-entry")).map(entry => [entry.dataset.id, entry]));
  let before = slot.firstElementChild, problem = slot.querySelector(":scope > .work-local-manifest");
  if (!manifest) problem?.remove();
  else {
    if (!problem) problem = make("p", "work-local-note work-local-manifest");
    say(problem, manifest);
    if (before.nextElementSibling !== problem) before.after(problem);
    before = problem;
  }
  for (const shown of list) {
    let entry = held.get(shown.id);
    held.delete(shown.id);
    if (!entry) { entry = make("div", "work-local-entry"); entry.dataset.id = shown.id; entry.append(createBar(slot, "detail"), make("span", "work-local-note")); }
    patchBar(slot, entry.firstElementChild, shown);
    say(entry.children[1], shown.note);
    patchExtra(entry, shown, now);
    if (before.nextElementSibling !== entry) before.after(entry);
    before = entry;
  }
  for (const gone of held.values()) gone.remove();
}
