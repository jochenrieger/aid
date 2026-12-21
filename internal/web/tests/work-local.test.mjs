import test from "node:test";
import assert from "node:assert/strict";
import {
  ACTION_LIMIT, CONTROLS_LIMIT, CONTROLS_SCHEMA, ControlsDataError, ENROLLMENT_LIMIT, POLL_IDLE, POLL_TRANSITION, announcement, chosenLocal, compactPair, controlAction, orderedLocal,
  localLaunch, manifestWords, offeredAction, outcomeNote, pollDelay, presentLocal, publicSite, replacesPrimary, safeLocalUrl, serversOnly, unavailableWords, validateControls
} from "../static/work-local.js";
import { localEntry, localEnvelope as rawLocalEnvelope } from "./work-local-helpers.mjs";
const localEnvelope = (...args) => ({ sourceContext: null, ...rawLocalEnvelope(...args) });

const code = run => { try { run(); } catch (error) { return error instanceof ControlsDataError ? error.code : `other: ${error}`; } return null; };

test("an accepted envelope keeps the known members only, each checked", () => {
  const raw = localEnvelope([localEntry({ extra: "ignored", phases: [{ id: "command", label: "Server", state: "stopped", readiness: "unchecked", reason: "", message: "", argv: ["never"] }] })]);
  raw.socket = "/never/shown";
  const view = validateControls(raw);
  assert.deepEqual(Object.keys(view), ["availability", "reason", "sourceContext", "epoch", "observed_at", "enrollments"]);
  assert.deepEqual(Object.keys(view.enrollments[0]), ["id", "record_key", "surface_id", "label", "manager", "state", "readiness", "reason", "message", "revision", "run_id", "changed_at", "can_start", "can_stop", "url", "phases", "notes"]);
  assert.deepEqual(Object.keys(view.enrollments[0].phases[0]), ["id", "label", "state", "readiness", "reason", "message"]);
  const without = localEntry(); delete without.notes;
  assert.deepEqual(validateControls(localEnvelope([without])).enrollments[0].notes, [], "notes may be absent");
  assert.deepEqual(validateControls({ schema: CONTROLS_SCHEMA, sourceContext: null, availability: "unavailable", reason: "supervisor_absent", epoch: "", observed_at: "", enrollments: [] }).enrollments, []);
  // Plan 025 lists every declared surface of the catalogue's projects: the supervisor answers with at most 128 of them in at most 512 KiB.
  assert.deepEqual([ENROLLMENT_LIMIT, CONTROLS_LIMIT], [128, 512 * 1024]);
  const full = localEnvelope(Array.from({ length: ENROLLMENT_LIMIT }, (_, index) => localEntry({ id: `en-${index}`, surface_id: index % 2 ? "production" : "dev", reason: index % 2 ? "root_busy" : "source_unavailable" })));
  assert.ok(JSON.stringify(full).length <= CONTROLS_LIMIT, "a full envelope of plain entries fits the body limit");
  assert.equal(validateControls(full).enrollments.length, ENROLLMENT_LIMIT, "the new reason codes pass as any code does");
});

test("anything outside the contract is refused whole", () => {
  assert.equal(code(() => validateControls({ ...localEnvelope(), schema: "aid.controls/v2" })), "schema");
  const bad = [
    null, [], { ...localEnvelope(), availability: "maybe" }, { ...localEnvelope(), enrollments: {} }, { ...localEnvelope(), epoch: "" },
    { ...localEnvelope(), epoch: "has space" }, { ...localEnvelope(), observed_at: "yesterday" }, { ...localEnvelope(), reason: "Not A Code" },
    { ...localEnvelope(), availability: "unavailable", epoch: "" },
    localEnvelope(Array.from({ length: ENROLLMENT_LIMIT + 1 }, (_, index) => localEntry({ id: `en-${index}` }))),
    localEnvelope([localEntry(), localEntry()]),
    ...[{ id: "EN 1" }, { id: "" }, { record_key: "" }, { record_key: 7 }, { manager: "shell" }, { state: "paused" }, { readiness: "green" }, { revision: -1 }, { revision: 1.5 }, { revision: "7" },
      { can_start: "yes" }, { can_stop: 1 }, { can_start: true, can_stop: true }, { label: "x".repeat(81) }, { label: "two\nlines" }, { message: "x".repeat(241) }, { run_id: "x".repeat(97) }, { changed_at: "soon" }, { url: 7 },
      { phases: Array.from({ length: 5 }, () => localEntry().phases[0]) }, { phases: [{ id: "command" }] }, { phases: "none" }, { notes: ["a", "b", "c", "d", "e"] }, { notes: [7] }, { notes: ["x".repeat(81)] }
    ].map(change => localEnvelope([localEntry(change)]))
  ];
  for (const [index, value] of bad.entries()) assert.equal(code(() => validateControls(value)), "invalid", `case ${index}`);
});

test("only an address of this machine is kept for Open local", () => {
  for (const url of ["http://127.0.0.1:3110/", "http://localhost:3110/app", "https://synthetic.ddev.site/", "https://synthetic.ddev.site:8443/x", "http://[::1]:5173/", "http://app.localhost:8080/"]) assert.equal(safeLocalUrl(url), new URL(url).href, url);
  for (const url of ["", "javascript:alert(1)", "file:///etc/hosts", "ftp://127.0.0.1/", "https://example.com/", "https://127.0.0.1.example.com/", "https://ddev.site.example.com/", "http://user:secret@127.0.0.1/", "http://127.0.0.1 /", "//127.0.0.1/", "127.0.0.1:3110", "https://evilddev.site/", "http://128.0.0.1/", `http://localhost/${"x".repeat(2048)}`, null, 7])
    assert.equal(safeLocalUrl(url), null, String(url).slice(0, 40));
  const kept = validateControls(localEnvelope([localEntry({ state: "running", readiness: "ready", url: "https://example.com/" })])).enrollments[0];
  assert.equal(kept.url, "", "a foreign address is dropped, the entry stays");
});

test("an action is exactly the five members and is refused before sending when malformed", () => {
  const body = controlAction({ id: "en-1", action: "start", epoch: "e-1", revision: 7, run_id: "", command: "never", path: "/never", url: "http://never", manager: "ddev" });
  assert.equal(body, '{"id":"en-1","action":"start","epoch":"e-1","revision":7,"run_id":""}');
  assert.equal(controlAction({ id: "a".repeat(64), action: "stop", epoch: "e".repeat(96), revision: Number.MAX_SAFE_INTEGER, run_id: "r".repeat(96) }).length <= ACTION_LIMIT, true);
  for (const change of [{ id: "EN" }, { id: undefined }, { action: "restart" }, { action: undefined }, { epoch: "" }, { epoch: undefined }, { revision: -1 }, { revision: "7" }, { revision: undefined }, { run_id: undefined }, { run_id: "a b" }])
    assert.equal(code(() => controlAction({ id: "en-1", action: "start", epoch: "e-1", revision: 7, run_id: "", ...change })), "invalid", JSON.stringify(change));
});

test("Start and Stop follow the server's permissions alone", () => {
  const offered = change => offeredAction(localEntry(change));
  assert.equal(offered({ state: "stopped", can_start: true }), "start");
  assert.equal(offered({ state: "stopped", can_start: false }), null, "stopped does not imply Start");
  assert.equal(offered({ state: "failed", can_start: false, can_stop: false }), null, "failed does not imply Start");
  assert.equal(offered({ state: "failed", can_start: false, can_stop: true }), "stop", "a partial run offers what it can prove");
  assert.equal(offered({ state: "failed", can_start: true, can_stop: true }), null, "both at once is not a permission: nothing is guessed");
  assert.equal(offered({ state: "running", can_start: false, can_stop: true }), "stop");
  assert.equal(offered({ state: "running", can_start: false, can_stop: false }), null);
  assert.equal(offered({ state: "starting", can_start: false, can_stop: true }), "stop", "a start the server can cancel offers Stop before a listener exists");
  assert.equal(offered({ state: "starting", can_start: false, can_stop: false }), null, "a legacy start the server cannot cancel offers nothing");
  assert.equal(offered({ state: "starting", can_start: true, can_stop: false }), null, "no second Start while starting");
  assert.equal(offered({ state: "starting", can_start: true, can_stop: true }), null);
  assert.equal(offered({ state: "stopping", can_start: false, can_stop: true }), null, "a stop under way cannot be cancelled or repeated");
  assert.equal(offered({ state: "external", can_start: false, can_stop: true }), "stop", "a server started outside AID offers Stop exactly when the server permits it");
  assert.equal(offered({ state: "external", can_start: false, can_stop: false }), null, "and nothing when it does not: the page infers no ownership");
  assert.equal(offered({ state: "unknown", can_start: false, can_stop: false }), null);
});

test("each state has its mark, words and one button that keeps its place", () => {
  const shown = (change, options) => presentLocal(localEntry(change), options);
  const brief = view => [view.tone, view.words, view.button && [view.button.label, view.button.enabled, view.button.action, ...(view.button.busy ? [true] : [])]];
  assert.deepEqual(brief(shown({ state: "stopped", can_start: true })), ["off", "Stopped", ["Start", true, "start"]]);
  assert.deepEqual(brief(shown({ state: "starting", can_start: false })), ["attention", "Starting", ["Start", false, null, true]], "legacy uncancellable start: the verb stays, inert, and the words say Starting");
  // A build or start the server can cancel: the words stay Starting, the same button says Stop and is enabled.
  const cancellable = shown({ state: "starting", can_start: false, can_stop: true, surface_id: "production", label: "production" });
  assert.deepEqual([...brief(cancellable), cancellable.label, cancellable.url, cancellable.surface], ["attention", "Starting", ["Stop", true, "stop"], "production", "", "production"]);
  // A start in phases names the phase under way.
  const phased = shown({ state: "starting", can_stop: true, can_start: false, phases: [{ id: "environment", label: "Environment", state: "running", readiness: "ready", reason: "", message: "" }, { id: "vite", label: "Vite", state: "starting", readiness: "unchecked", reason: "", message: "" }] });
  assert.equal(phased.words, "Starting · Vite");
  const ghost = shown({ state: "starting", can_stop: true, can_start: false, phases: [{ id: "environment", label: "DDEV environment", state: "running", readiness: "ready", reason: "", message: "" }, { id: "ghost", label: "Ghost server", state: "starting", readiness: "checking", reason: "", message: "" }] });
  assert.equal(ghost.words, "Starting · Ghost server", "the Ghost phase is named like any other");
  assert.deepEqual(brief(shown({ state: "starting", can_start: false, can_stop: true }, { pending: "stop" })), ["attention", "Starting", ["Stop", false, null, true]], "the sent Stop waits for its answer");
  assert.equal(shown({ state: "starting", can_start: false, can_stop: true }, { pending: "stop" }).button.reason, "Another action is in progress");
  assert.deepEqual(brief(shown({ state: "stopping", can_start: false, can_stop: true })), ["attention", "Stopping", ["Stop", false, null, true]], "stopping is inert whatever can_stop says");
  assert.deepEqual(brief(shown({ state: "starting", can_start: true, can_stop: true })), ["attention", "Starting", ["Start", false, null, true]], "contradictory permissions stay inert");
  assert.equal(shown({ label: "", surface_id: "dev" }).label, "dev", "the declared surface id names the server when no label came");
  assert.deepEqual(brief(shown({ state: "running", readiness: "ready", can_start: false, can_stop: true })), ["ok", "Running", ["Stop", true, "stop"]]);
  assert.deepEqual(brief(shown({ state: "running", readiness: "failed", can_start: false, can_stop: true })), ["attention", "Running · not ready", ["Stop", true, "stop"]]);
  assert.deepEqual(brief(shown({ state: "running", readiness: "checking", can_start: false, can_stop: true })), ["attention", "Running · checking", ["Stop", true, "stop"]]);
  assert.deepEqual(brief(shown({ state: "stopping", can_start: false })), ["attention", "Stopping", ["Stop", false, null, true]]);
  assert.equal(shown({ state: "stopping", can_start: false }).button.reason, "Stopping", "a busy button names the transition as its reason");
  const failed = shown({ state: "failed", can_start: false, reason: "setup_needs_review", message: "A startup file changed since this server was set up." });
  assert.deepEqual([...brief(failed), failed.summary, failed.button.reason], ["bad", "Failed", ["Start", false, null], "Failed · A startup file changed since this server was set up.", "A startup file changed since this server was set up."]);
  const unknown = shown({ state: "unknown", can_start: false, reason: "ownership_unknown" });
  assert.deepEqual([...brief(unknown), unknown.active], ["unknown", "Unknown", ["Start", false, null], false], "unknown is never called stopped and offers nothing");
  // A server started outside AID is running as any other; Stop follows can_stop alone and no origin is stated on the bar.
  const external = shown({ state: "external", readiness: "ready", can_start: false, can_stop: false, reason: "started_outside", message: "Not verified as this project's process.", url: "http://127.0.0.1:3110/" });
  assert.equal(external.button.busy, false, "a refused Stop is not a transition");
  assert.deepEqual([...brief(external), external.url, external.summary, external.button.reason, external.active], ["ok", "Running", ["Stop", false, null], "http://127.0.0.1:3110/", "Running", "Not verified as this project's process.", true]);
  const verified = shown({ state: "external", readiness: "ready", can_start: false, can_stop: true, url: "http://127.0.0.1:3110/" });
  assert.deepEqual(brief(verified), ["ok", "Running", ["Stop", true, "stop"]], "a verified terminal-started server has the same Stop as one AID started");
  assert.deepEqual(brief(shown({ state: "external", readiness: "checking", can_start: false, can_stop: true })), ["attention", "Running · checking", ["Stop", true, "stop"]]);
  assert.equal(shown({ state: "stopping", can_start: false, url: "http://127.0.0.1:3110/" }).url, "", "no address for a server that does not run");
  // Open only once readiness is confirmed; the address stays for the details.
  const checking = shown({ state: "running", readiness: "checking", can_start: false, can_stop: true, url: "http://127.0.0.1:3110/" });
  assert.deepEqual([checking.url, checking.address, checking.host, checking.openReason], ["", "http://127.0.0.1:3110/", "127.0.0.1:3110", "Not ready yet"]);
  assert.deepEqual([shown({ state: "stopped", url: "http://127.0.0.1:3110/" }).openReason, shown({ state: "starting", url: "http://127.0.0.1:3110/" }).openReason, shown({ state: "running", readiness: "ready" }).openReason],
    ["Not running", "Opens once the server is ready", "No local address is set"]);
  // A run AID owns whose endpoint answer cannot be tied to it: running, never ready, no address, Stop kept.
  const unattributed = validateControls(localEnvelope([localEntry({ state: "running", readiness: "unchecked", reason: "endpoint_unattributed", message: "The address answers, but AID cannot tell whether this server is the one answering.", can_start: false, can_stop: true, url: "" })])).enrollments[0];
  assert.equal(unattributed.reason, "endpoint_unattributed");
  const loose = presentLocal(unattributed);
  assert.deepEqual([...brief(loose), loose.url, loose.message, loose.summary], ["attention", "Running · not checked", ["Stop", true, "stop"], "", "The address answers, but AID cannot tell whether this server is the one answering.", "Running · not checked"]);
  // The action this page sent: the same button, disabled, until the answer.
  assert.deepEqual(brief(shown({ state: "stopped", can_start: true }, { pending: "start" })), ["off", "Stopped", ["Start", false, null, true]]);
  assert.deepEqual(brief(shown({ state: "running", readiness: "ready", can_start: false, can_stop: true }, { pending: "stop" })), ["ok", "Running", ["Stop", false, null, true]]);
  // Supervisor not reached: the last known entry is unknown and offers nothing, not even its address.
  const lost = shown({ state: "running", readiness: "ready", can_start: false, can_stop: true, url: "http://127.0.0.1:3110/" }, { available: false, problem: unavailableWords("supervisor_absent") });
  assert.deepEqual([...brief(lost), lost.url, lost.button.reason, lost.openReason, lost.active], ["unknown", "Unknown · AID's control service is not running", ["Stop", false, null], "", "AID's control service is not running", "AID's control service is not running", false]);
});

test("a row or a card controls the chosen server, else the first active one, else the first", () => {
  const list = [presentLocal(localEntry({ id: "en-dev", surface_id: "development", label: "Dev" })), presentLocal(localEntry({ id: "en-prod", surface_id: "production", label: "Local production", state: "running", readiness: "ready", can_start: false, can_stop: true }))];
  assert.equal(chosenLocal(list).id, "en-prod", "nothing chosen: the running one");
  assert.equal(chosenLocal(list, "en-dev").id, "en-dev", "a chip's choice holds whatever runs");
  assert.equal(chosenLocal(list, "en-gone").id, "en-prod", "a choice no longer listed falls back");
  assert.equal(chosenLocal([presentLocal(localEntry({ id: "en-a" })), presentLocal(localEntry({ id: "en-b" }))]).id, "en-a");
  assert.equal(chosenLocal([]), null);
});

test("a chip pair is shortened to dev and prod only for one development and one production surface with the same prefix", () => {
  const pair = (...surfaces) => { const map = compactPair(surfaces.map((surface, index) => presentLocal(localEntry({ id: `en-${index}`, surface_id: surface, label: `Declared ${index}` })))); return map && [map.get("en-0"), map.get("en-1")]; };
  for (const [surfaces, want] of [[["development", "local-production"], ["dev", "prod"]], [["prod", "dev"], ["prod", "dev"]], [["dev", "production"], ["dev", "prod"]],
    [["web-dev", "web-prod"], ["dev", "prod"]], [["site_development", "site_local-production"], ["dev", "prod"]], [["local-dev", "local-production"], ["dev", "prod"]], [["a.b.production", "a.b.dev"], ["prod", "dev"]],
    [["web", "web-local-production"], ["dev", "prod"]], [["web-production", "web"], ["prod", "dev"]], [["api_prod", "api"], ["prod", "dev"]]])
    assert.deepEqual(pair(...surfaces), want, `${surfaces} reads the short words`);
  for (const surfaces of [["web", "production"], ["dev", "development"], ["prod", "production"], ["web-dev", "api-prod"], ["webdev", "webprod"], ["devx", "prodx"], ["dev-web", "prod-web"],
    ["web", "web-dev"], ["web", "web-development"], ["web", "api-production"], ["web-", "web-production"], ["dev", "prod", "production"], ["dev"], ["Development", "Production"], ["dev", ""]])
    assert.equal(pair(...surfaces), null, `${surfaces} keeps the declared labels`);
  assert.equal(presentLocal(localEntry({ surface_id: "dev", label: "Development server" })).label, "Development server", "the server's own label is unchanged");
});

test("a dev/prod pair is shown dev first whatever order it is listed in; anything else keeps its order", () => {
  const servers = (...surfaces) => surfaces.map((surface, index) => presentLocal(localEntry({ id: `en-${index}`, surface_id: surface })));
  const ids = list => list.map(shown => shown.id);
  const swapped = orderedLocal(servers("gallery-local-production", "gallery-development"));
  assert.deepEqual([ids(swapped.list), swapped.pair.get("en-1")], [["en-1", "en-0"], "dev"], "prod listed first is shown second");
  assert.deepEqual(ids(orderedLocal(servers("web", "web-local-production")).list), ["en-0", "en-1"], "dev listed first stays first");
  const plain = servers("library", "watch-later-desk");
  assert.deepEqual([orderedLocal(plain).list, orderedLocal(plain).pair], [plain, null], "declared labels keep the listed order and the same list");
  assert.deepEqual([orderedLocal([]).list, orderedLocal([]).pair], [[], null]);
  const three = servers("game-preview", "film-development", "film-local-production");
  assert.deepEqual(ids(orderedLocal(three).list), ["en-0", "en-1", "en-2"], "three servers are no pair");
  // Enter opens what the bar shows: with both servers of a prod-first pair ready and nothing chosen, that is dev.
  const ready = surface => localEntry({ surface_id: surface, state: "running", readiness: "ready", can_start: false, can_stop: true, url: `http://127.0.0.1:${surface.endsWith("production") ? 3111 : 3110}/` });
  const both = [presentLocal({ ...ready("gallery-local-production"), id: "en-prod" }), presentLocal({ ...ready("gallery-development"), id: "en-dev" })];
  const primary = { type: "open", title: "Address", url: "http://127.0.0.1:3110/", text: "", endpoint: { id: "gallery-development", url: "http://127.0.0.1:3110/" }, command: null };
  assert.deepEqual([chosenLocal(orderedLocal(both).list).id, localLaunch(both, primary)], ["en-dev", { open: "http://127.0.0.1:3110/" }], "the bar and Enter agree on dev");
  assert.deepEqual(localLaunch(both, primary, "en-prod"), { open: "http://127.0.0.1:3111/" }, "a chosen prod is opened");
});

test("a launcher control gives way only to the same declared server", () => {
  const list = [presentLocal(localEntry({ surface_id: "development", url: "http://localhost:4321/" }))];
  const open = (id, url) => ({ type: "open", title: "Address", url, text: "", endpoint: id === undefined ? null : { id, url }, command: null });
  assert.equal(replacesPrimary(list, open("development", "https://example.com/")), true, "the catalogue endpoint of the same surface, by its ID");
  assert.equal(replacesPrimary(list, open("other", "http://localhost:4321")), true, "the same address, canonically");
  assert.equal(replacesPrimary(list, open(undefined, "http://localhost:4321/")), true);
  assert.equal(replacesPrimary(list, open("live", "https://example.com/")), false, "a public site stays");
  assert.equal(replacesPrimary(list, open("local", "http://localhost:5173/")), false, "a different local destination stays");
  assert.equal(replacesPrimary(list, open("", "http://127.0.0.1:9/")), false, "an empty ID matches nothing");
  const copy = source => ({ type: "copy", title: "Start", url: "", text: "pnpm dev", endpoint: null, command: { command: "pnpm dev", source } });
  assert.equal(replacesPrimary(list, copy("PROJECT.yml surfaces.development.up")), true, "the command the project declares for that surface");
  assert.equal(replacesPrimary(list, copy("PROJECT.yml surfaces.production.up")), false);
  assert.equal(replacesPrimary(list, copy("package.json scripts.dev")), false, "no command is read for what it runs");
  assert.equal(replacesPrimary(list, null), false);
  assert.equal(replacesPrimary([], open("development", "")), false, "without a listed server the launcher keeps its action");
  // Unavailable keeps the replacement: the bar is still there, with its server unknown.
  assert.equal(replacesPrimary([presentLocal(localEntry({ surface_id: "development" }), { available: false })], open("development", "")), true);
});

test("a public site beside the bar is told apart from a local destination and a command", () => {
  const open = url => ({ type: "open", title: "Address", url, text: "", endpoint: { id: "live", url }, command: null });
  assert.equal(publicSite(open("https://example.com/")), true);
  assert.equal(publicSite(open("http://localhost:5173/")), false, "a different local destination keeps its Open");
  assert.equal(publicSite(open("https://alpha.ddev.site/")), false);
  assert.equal(publicSite({ type: "copy", title: "Start", url: "", text: "pnpm dev", endpoint: null, command: { command: "pnpm dev", source: "" } }), false);
  assert.equal(publicSite(null), false);
});

test("Enter and Option+digit on a replaced launch open the chosen server's ready address, else the details, never Start or Stop", () => {
  const dev = { id: "en-dev", surface_id: "development", label: "Dev", url: "http://localhost:4321/" };
  const prod = { id: "en-prod", surface_id: "production", label: "Local production", url: "http://localhost:8080/" };
  const ready = { state: "running", readiness: "ready", can_start: false, can_stop: true };
  const servers = (a = {}, b = {}, options = {}) => [presentLocal(localEntry({ ...dev, ...a }), options), presentLocal(localEntry({ ...prod, ...b }), options)];
  // A: the catalogue endpoint of the development surface is unreachable, so the launcher drew its declared start
  // command instead. B: a command of something else.
  const commandA = { type: "copy", title: "Start", url: "", text: "pnpm dev", endpoint: null, command: { command: "pnpm dev", source: "PROJECT.yml surfaces.development.up" } };
  const commandB = { type: "copy", title: "Build", url: "", text: "pnpm build", endpoint: null, command: { command: "pnpm build", source: "package.json scripts.build" } };
  const openA = { type: "open", title: "Dev", url: "https://example.com/dev", text: "", endpoint: { id: "development", url: "https://example.com/dev" }, command: null };
  assert.deepEqual(localLaunch(servers(ready), commandA), { open: "http://localhost:4321/" }, "the bar's Open, not the command and not a Start");
  assert.deepEqual(localLaunch(servers(ready), openA), { open: "http://localhost:4321/" }, "the bar's Open, not the catalogue address");
  assert.equal(localLaunch(servers(ready), commandB), null, "a distinct command stays the launcher's");
  assert.equal(localLaunch(servers(ready), null), null, "no primary action: the launcher's Details");
  assert.deepEqual(localLaunch(servers(), commandA), { details: true }, "a stopped server is not started by a key");
  assert.deepEqual(localLaunch(servers({ state: "running", readiness: "checking", can_start: false, can_stop: true }), commandA), { details: true }, "nor opened before it is ready");
  assert.deepEqual(localLaunch(servers({ state: "starting", can_start: false, can_stop: true }), openA), { details: true }, "nor stopped while it starts");
  // The chosen server decides, whichever server the launcher's action named.
  assert.deepEqual(localLaunch(servers(ready, ready), commandA, "en-prod"), { open: "http://localhost:8080/" });
  assert.deepEqual(localLaunch(servers(ready, {}), commandA, "en-prod"), { details: true }, "a chosen server that is not ready opens nothing, even when the other one is");
  assert.deepEqual(localLaunch(servers(ready, ready, { available: false }), openA), { details: true }, "a lost supervisor opens nothing");
  assert.equal(localLaunch([], openA), null, "without a listed server, after a logout or a read that drops it, the launcher's own launch is back");
});

test("polling is fast only while something moves, and only an ended transition is announced", () => {
  assert.equal(pollDelay([localEntry()]), POLL_IDLE);
  assert.equal(pollDelay([]), POLL_IDLE);
  assert.equal(pollDelay([localEntry(), localEntry({ id: "en-2", state: "starting" })]), POLL_TRANSITION);
  assert.equal(pollDelay([localEntry({ state: "stopping" })]), POLL_TRANSITION);
  assert.equal(pollDelay([localEntry()], true), POLL_TRANSITION, "an action without an answer yet");
  assert.deepEqual([POLL_TRANSITION, POLL_IDLE], [2000, 15000]);
  const starting = localEntry({ state: "starting" }), ready = localEntry({ state: "running", readiness: "ready" });
  assert.equal(announcement(starting, ready, "Synthetic alpha"), "Synthetic alpha, Synthetic server: Running");
  assert.equal(announcement(starting, localEntry({ state: "failed", message: "The start deadline passed." }), ""), "Synthetic server: Failed. The start deadline passed.");
  assert.equal(announcement(localEntry({ state: "stopping" }), localEntry(), "A"), "A, Synthetic server: Stopped");
  assert.equal(announcement(localEntry({ state: "starting", can_stop: true }), localEntry({ state: "stopping" }), "A"), "", "a Stop during Starting is announced when it ends, not when it begins");
  for (const [before, after] of [[undefined, ready], [ready, ready], [localEntry(), starting], [starting, starting], [starting, localEntry({ state: "stopping" })]]) assert.equal(announcement(before, after, "A"), "");
  assert.equal(outcomeNote("accepted", "start"), "");
  assert.match(outcomeNote("conflict", "start"), /^Not started: the server's state had changed/);
  assert.match(outcomeNote("unavailable", "stop"), /^Not stopped: AID's control service is not available/);
});


test("controls keep only a strictly validated nullable HTTP source context", () => {
  for (const sourceContext of [null, "0123456789abcdef".repeat(4)]) {
    assert.equal(validateControls(localEnvelope([], { sourceContext })).sourceContext, sourceContext);
    assert.equal(validateControls(localEnvelope([], { sourceContext, availability: "unavailable", epoch: "" })).sourceContext, sourceContext);
  }
  for (const sourceContext of [undefined, "", "f".repeat(63), "f".repeat(65), "F".repeat(64), "z".repeat(64), 0, false, [], {}]) {
    assert.equal(code(() => validateControls(localEnvelope([], { sourceContext }))), "invalid");
  }
  const missing = localEnvelope(); delete missing.sourceContext;
  assert.equal(code(() => validateControls(missing)), "invalid");
  assert.deepEqual(Object.keys(JSON.parse(controlAction({ id: "en-1", action: "stop", epoch: "e-1", revision: 7, run_id: "r-1", sourceContext: "f".repeat(64) }))),
    ["id", "action", "epoch", "revision", "run_id"]);
});

test("a known reason code is said in the page's words, and an unknown one keeps the service's sentence", () => {
  const said = change => presentLocal(localEntry({ can_start: false, ...change }));
  const busy = said({ reason: "root_busy", message: "A sentence of the service." });
  assert.equal(busy.message, "Another server of this project is starting, running or in an unclear state.");
  assert.equal(busy.button.reason, busy.message);
  assert.equal(said({ reason: "a_later_code", message: "A sentence of the service." }).message, "A sentence of the service.");
  assert.equal(said({ reason: "constructor", message: "" }).message, "");
  assert.equal(said({ phases: [{ id: "vite", label: "Vite", state: "failed", readiness: "failed", reason: "start_failed", message: "x" }] }).phases[0].message, "The start ended without a running server.");
});

test("an unusable .aid.yml says why, offers nothing and takes no server's place", () => {
  const note = "The cwd folder of a server is missing or not inside this project.";
  const broken = presentLocal(localEntry({ id: "en-file", surface_id: ".aid.yml", label: "aid.yml", state: "unknown", reason: "source_unavailable", can_start: false, notes: [note] }));
  const server = presentLocal(localEntry({ state: "running", readiness: "ready", can_start: false, can_stop: true, url: "http://127.0.0.1:3000/" }));
  assert.equal(broken.button.enabled, false);
  assert.equal(manifestWords([server]), "");
  assert.equal(manifestWords([broken]), `AID could not use aid.yml. ${note} AID checks it again within about 30 seconds.`);
  // Nothing is read again while the control service does not answer.
  const lost = presentLocal(localEntry({ surface_id: ".aid.yml", label: "aid.yml", state: "unknown", reason: "source_unavailable", can_start: false, notes: [note] }), { available: false });
  assert.equal(manifestWords([lost]), `Last known: AID could not use aid.yml. ${note}`);
  assert.match(manifestWords([broken, server]), /^AID could not use part of aid\.yml\. /);
  assert.deepEqual(serversOnly([broken, server]), [server]);
  const local = { type: "open", endpoint: { id: "web" }, url: "http://127.0.0.1:3000/" };
  assert.deepEqual([localLaunch([broken, server], local), localLaunch([broken], local)], [{ open: "http://127.0.0.1:3000/" }, null]);
});
