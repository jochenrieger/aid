// Host of the launcher renderer (directory.js) in the Work area. It owns what
// the renderer leaves to a host: the authenticated read, the saved browser
// copy and its clearing across tabs, the covers, and the wiring of the
// preferences. AID's service keeps the favourites, their order, the list form
// and the opening tab (work-preferences.js): a favourite or an order applies
// only after the service confirmed it, the launcher is mounted once per
// session after the first read of them has ended, and it is never mounted
// anew for a change.
//
// It also owns the local server controls (plan 024): it reads their status
// while the area and the page are shown, joins it to entries by the exact
// record key, and hands the launcher one node per row, card and details sheet
// through its optional slot. Where those servers are the destination of a
// launch control the launcher drew there, the host hides that control while
// its servers are listed and shows it again when they are not; a public site
// beside the bar becomes a quiet Website link. Enter and Option+digit on such a
// record open what the bar's Open opens now, else the details, and never start
// or stop anything; every other launch is the launcher's own. The status and the
// server chosen on a record with several live in this page's memory only; they
// are never part of the catalogue copy or the preferences.
//
// Nothing of the catalogue is shown before begin(), which the page calls after
// an accepted login, and end() removes every record, cover and URL parameter.
// end({ forget: true }) is a logout or a refused credential: it also removes
// the saved copy and moves the clear generation, which scrubs the other tabs.
// A hidden page ends without forgetting, so the copy can be shown again after
// the next login when the catalogue cannot be read.
import { CATALOGUE_MEMORY_ONLY as MEMORY_ONLY, coverKeys, shownDirectory, workProblem, workReceipt } from "./work-model.js";
import { matchWorkProjectArtifacts, summarizeArtifactsByProject } from "./artifacts-model.js";
import { createWorkPreferences } from "./work-preferences.js";
import { mountSetup } from "./setup-view.js";
import { createWorkStore } from "./work-store.js";
import { createCovers } from "./work-covers.js";
import { createThumbnails, withCovers } from "./work-thumbnails.js";
import { announcement, createLocalSlot, localLaunch, outcomeNote, ownServer, patchLocalSlot, pollDelay, presentLocal, publicSite, replacesPrimary, serversOnly, unavailableWords } from "./work-local.js";

const el = (tag, value, cls) => { const node = document.createElement(tag); if (value != null) node.textContent = String(value); if (cls) node.className = cls; return node; };
const URL_KEYS = ["q", "scope", "kind", "lifecycle", "involvement", "area", "entry", "group", "filter"];
// The controls of an open details sheet that can hold focus, in document order.
const FOCUSABLE = "a[href], button, summary, input, select, textarea";
const CLEARED = "Saved browser copy cleared. Favourites and layout are kept. Choose Reload to read the project list again.";

// environment: { renderer, storage, locks, createURL, revokeURL, addStorageListener, removeStorageListener }.
// onState tells the page what the rail's chip states; onNotice hands it a line for the login sheet.
export function mountWork(root, client, { onState = () => {}, onNotice = () => {}, onOpenArtifactsProject = () => {}, onOpenSetupSettings, onOpenArea = () => {}, observed = () => null, artifactsState = () => null, environment = {} } = {}) {
  const env = {
    renderer: () => window.Directory,
    storage: () => window.localStorage,
    locks: () => navigator.locks,
    createURL: blob => URL.createObjectURL(blob),
    revokeURL: url => URL.revokeObjectURL(url),
    addStorageListener: listener => window.addEventListener("storage", listener),
    removeStorageListener: listener => window.removeEventListener("storage", listener),
    open: url => { window.open(url, "_blank", "noopener,noreferrer"); },
    setTimer: (run, delay) => window.setTimeout(run, delay),
    clearTimer: id => window.clearTimeout(id),
    hidden: () => document.hidden,
    now: () => performance.now(),
    ...environment
  };
  const covers = createCovers({
    load: (name, signal, hooks) => client.workThumbnail(name, signal, { onCancel: hooks?.cancel }),
    createURL: env.createURL,
    revokeURL: env.revokeURL,
    canLoad: () => workShown()
  });

  // The rail's switch names the area; the heading stays for heading navigation.
  const heading = el("h2", "Work", "visually-hidden");
  const status = el("p", "", "work-status"); status.setAttribute("role", "status");
  // The end of a start or stop is said here once, politely; a poll that changes nothing says nothing.
  const live = el("p", "", "visually-hidden work-local-live"); live.setAttribute("role", "status"); live.setAttribute("aria-live", "polite");
  const stage = el("div", null, "work-stage");
  const setupRoot = el("div", null, "work-setup");
  const toolbar = el("div", null, "work-toolbar");
  const clearButton = el("button", "Clear saved browser copy", "work-clear"); clearButton.type = "button";
  const reloadButton = el("button", "Reload", "work-reload"); reloadButton.type = "button"; reloadButton.hidden = true;
  const startWalkthrough = el("button", "Start setup walkthrough");
  startWalkthrough.type = "button";
  startWalkthrough.addEventListener("click", () => { void setup.open(0, true); });
  reloadButton.addEventListener("click", () => { void reload(true); });
  toolbar.append(reloadButton, clearButton);
  root.replaceChildren(heading, setupRoot, status, live, stage, toolbar);

  // AID's own thumbnails lie over the catalogue's covers only where they are shown: the held catalogue, its saved copy
  // and what other parts read of it never carry them.
  const thumbnails = createThumbnails({
    client, covers, setTimer: env.setTimer, clearTimer: env.clearTimer, shown: () => workShown(),
    // AID takes pictures only of servers known to be the project's own; a port that merely answers is not.
    servers: id => (directory?.projects ?? []).filter(entry => entry.kind === "project" && entry.id === id && entry.record_key)
      .flatMap(entry => localFor(entry.record_key)).filter(shown => shown.url && ownServer(local.known.get(shown.id))),
    coverOf: id => dressed()?.projects.find(entry => entry.kind === "project" && entry.id === id && typeof entry.cover?.file === "string")?.cover ?? null,
    changed: () => { if (directory) covers.keep(coverKeys(dressed())); display(); },
    announce: words => { live.textContent = words; }
  });
  const dressed = () => withCovers(directory, thumbnails.view);
  toolbar.prepend(thumbnails.automatic);

  let session = false, shown = false, fixture = false, store = null;
  let view = null, directory = null, connection = null, presentation = null, directoryProof = null;
  let epoch = 0, generation = "0", pending = false, read = null, cleared = false, unread = false;
  let clearing = false, memoryOnly = false, notice = "", pinNotice = "", pendingEntry = null;
  // directory is display-only last-good data and may belong to another saved
  // catalogue or visit. Only the current validated GET response supplies
  // refresh authority and the attempt/generation baseline. It is never cached.
  let currentResponse = null, launcherOptions = null, refresh = null, refreshNotice = "";
  // The exact displayed live directory, never a key-based or saved-copy join.
  // Every invalidation also ends pending Work, poll and action completions.
  let associationGeneration = 0, liveAssociation = null;
  function invalidateAssociation() {
    associationGeneration += 1; liveAssociation = null;
    stopLocal(false);
    local.notes.clear(); local.sourceContext = null;
    local.available = false; local.epoch = "";
    patchLocal();
  }
  const associated = () => liveAssociation !== null && liveAssociation.directory === directory
    && liveAssociation.generation === associationGeneration;
  const controlsAssociated = () => associated() && local.sourceContext === liveAssociation.sourceContext;
  const refreshAvailable = () => currentResponse?.provider?.mode === "bundled" && currentResponse.provider.refreshAvailable;
  const refreshRetained = () => directory ? "Showing the saved project list with its original dates." : "There is no saved project list.";
  const workShown = () => session && shown && !env.hidden() && !setup.isOpen;
  // This visit owns its POST, follow-up GETs and both timers. Leaving never
  // resumes collection watching. There is no receipt tying an attempt to us.
  function stopRefresh(words = "", completed = false) {
    const owned = refresh;
    refresh = null;
    if (owned) {
      env.clearTimer(owned.timer); env.clearTimer(owned.deadline);
      owned.request.abort();
      setup.refreshEnded(completed);
    }
    refreshNotice = words;
  }
  function refreshControls() {
    const available = refreshAvailable(), busy = Boolean(refresh);
    const label = busy ? (refresh.accepted ? "Update requested" : "Requesting update") : available ? "Refresh" : "Reload";
    if (launcherOptions) launcherOptions.refreshLabel = label;
    const emptyAction = (!directory || directory.projects.length === 0) && (available || busy);
    for (const button of stage.querySelectorAll(`.dir-connection > button, .dir-empty button${emptyAction ? "" : "[data-work-refresh]"}`)) {
      if (button === startWalkthrough) continue;
      if (button.closest(".dir-empty")) button.setAttribute("data-work-refresh", "true");
      if (button.textContent !== label) button.textContent = label;
      // aria-disabled keeps keyboard focus while the guarded handler coalesces presses.
      button.setAttribute("aria-disabled", String(busy || pending));
    }
    reloadButton.hidden = !available && !busy && !(pending && !reloadButton.hidden);
    reloadButton.setAttribute("aria-disabled", String(pending));
    const emptyPanel = !cleared && read === "unconfigured" && !directory && stage.querySelector(".dir-empty");
    if (emptyPanel && startWalkthrough.parentNode !== emptyPanel) emptyPanel.append(startWalkthrough);
    else if (!emptyPanel) startWalkthrough.remove();
  }
  const observation = value => ({
    generation: typeof value?.generation === "string" && /^[a-f0-9]{32}$/.test(value.generation) ? value.generation : null,
    attempt: typeof value?.last_attempt?.attempted_at === "string" && Number.isFinite(Date.parse(value.last_attempt.attempted_at))
      && typeof value.last_attempt.success === "boolean" ? `${value.last_attempt.attempted_at}:${value.last_attempt.success}` : null
  });
  function observeRefresh(result) {
    // An older read may finish its browser-storage write after a newer read
    // or a context change. Only the latest response can advance this request.
    if (!refresh?.accepted || result !== currentResponse) return;
    const next = observation(result?.directory), baseline = refresh.baseline, provider = result?.provider;
    const newFailure = provider?.reason === "catalogue-refresh-failed" && refresh.providerReason !== "catalogue-refresh-failed";
    refresh.providerReason = provider?.reason;
    // The current response, independently of displayed last-good data, tells
    // whether a projection exists. Missing is expected before publication;
    // neither a browser copy nor a held server generation is attempt evidence.
    // An already-known failure cannot identify the new request's outcome.
    const initializing = result?.problem === "missing" && result.reason === "projection-missing";
    if (!result || provider?.mode !== "bundled" || !provider.refreshAvailable) {
      stopRefresh(`The update could not be confirmed, because the project list could not be read. ${refreshRetained()} Choose Reload to check.`);
    } else if ((next.generation && next.generation !== baseline.generation) || (next.attempt && next.attempt !== baseline.attempt)) {
      stopRefresh(result?.directory?.last_attempt?.success === false
        ? "An update of the project list failed. Showing the last good list with its original dates. AID cannot tell whether this was your request or its regular update."
        : "AID looked for projects again. It cannot tell whether this was your request or its regular update.", result?.directory?.last_attempt?.success !== false);
    } else if (newFailure) {
      stopRefresh(`An update of the project list failed. ${refreshRetained()} AID cannot tell whether this was your request or its regular update.`);
    } else if (result.problem && !initializing) {
      stopRefresh(`The update could not be confirmed, because the project list could not be read. ${refreshRetained()} Choose Reload to check.`);
    }
  }
  async function refreshCatalogue(inSetup = false) {
    const visible = () => session && shown && !env.hidden() && setup.isOpen === inSetup;
    if (refresh || pending || !visible()) return;
    if (!refreshAvailable()) { void reload(true); return; }
    const owned = { request: new AbortController(), timer: null, deadline: null, start: env.now(), baseline: observation(currentResponse?.directory), providerReason: currentResponse.provider.reason, reads: 0 };
    refresh = owned;
    refreshNotice = "Requesting an update of the project list.";
    owned.deadline = env.setTimer(() => {
      if (refresh !== owned) return;
      stopRefresh(`The update was not confirmed within 60 seconds. ${refreshRetained()} Choose Reload to check.`);
      display(); report();
    }, 60000);
    refreshControls(); report();
    const result = await client.refreshWork({ signal: owned.request.signal });
    if (refresh !== owned || !visible()) return;
    if (result.outcome !== "accepted") {
      currentResponse = null;
      stopRefresh(result.outcome === "unavailable" || result.outcome === "refused"
        ? `AID refused the update, or it is not available. ${refreshRetained()} Choose Reload to check.`
        : `AID did not confirm the update request. ${refreshRetained()} Choose Reload to check.`);
      display(); report(); return;
    }
    owned.accepted = true;
    refreshNotice = "AID accepted the update request. This page checks for the result for up to 60 seconds while Work is open.";
    refreshControls(); report();
    const follow = async () => {
      if (refresh !== owned || !visible()) return;
      const left = 60000 - (env.now() - owned.start);
      if (left <= 0 || owned.reads >= 18) {
        stopRefresh(`The update was not confirmed. ${refreshRetained()} Choose Reload to check.`);
        display(); report(); return;
      }
      owned.reads += 1;
      await reload(false, { signal: owned.request.signal, timeout: Math.min(10000, left) });
      if (refresh !== owned || !visible()) return;
      owned.timer = env.setTimer(() => { owned.timer = null; void follow(); }, Math.min(3000, left));
      refreshControls(); report();
    };
    owned.timer = env.setTimer(() => { owned.timer = null; void follow(); }, 3000);
  }
  function onVisibility() {
    if (!env.hidden()) {
      if (workShown()) covers.resume();
      return;
    }
    covers.pause();
    const waiting = Boolean(refresh);
    stopRefresh(waiting ? "The update was not confirmed. Choose Reload to read the project list again." : "");
    currentResponse = null;
    refreshControls(); report();
  }
  // The walkthrough ends on the projects it found. A new account has no
  // favourites yet, so its opening tab would be empty. Showing Projects here is
  // not the user's choice of an opening tab, so that preference is not saved.
  let keepOpeningTab = false;
  function showFoundProjects() {
    if (!view || setup.isOpen || !directory?.projects.length || directory.projects.some(entry => prefs.value.pins.includes(entry.id))) return;
    const tab = [...stage.querySelectorAll(".dir-groups button")].find(button => button.firstElementChild?.textContent === "Projects");
    keepOpeningTab = true;
    try { tab?.click(); } finally { keepOpeningTab = false; }
  }
  const setup = mountSetup(setupRoot, client, {
    openSettings: onOpenSetupSettings,
    openArea: onOpenArea, showProjects: showFoundProjects, observation: observed, artifacts: artifactsState,
    openProject: entry => view?.openEntry(entry),
    directory: () => read === "ok" ? directory : null,
    presentation: () => presentation?.directory === directory ? presentation.value : null,
    sourceContext: () => directoryProof?.directory === directory ? directoryProof.value : null,
    refreshCatalogue: async ({ reloadOnly = false } = {}) => {
      if (!reloadOnly && refresh) return;
      // A read that is already under way would swallow the user's request for a new one.
      for (let wait = 0; !reloadOnly && pending && wait < 100; wait++) await new Promise(resolve => env.setTimer(resolve, 100));
      const result = await reload(true);
      if (!reloadOnly && result?.provider?.mode === "bundled" && result.provider.refreshAvailable) await refreshCatalogue(true);
      // "running" means the collection goes on and refreshEnded follows.
      return refresh ? "running" : result && !result.problem ? "read" : "failed";
    },
    changed: () => display(),
    opened: open => {
      stage.hidden = toolbar.hidden = open;
      if (open || refresh) currentResponse = null;
      stopRefresh(); report();
      if (open) { covers.pause(); watchBand(false); view?.suspend(); stopLocal(false); thumbnails.stop(); }
      else if (shown) { view?.resume(); watchBand(true); if (!env.hidden()) covers.resume(); if (unread && !cleared) void reload(); else { void pollLocal(); void thumbnails.read(); } }
    }
  });

  // Until the launcher is mounted the chip states a pending read, whatever the catalogue read already brought.
  const state = () => prefs.awaited ? { directory: null, connection: null, read: null, pending: true, cleared: false } : { directory, connection, read, pending, cleared };
  // The preferences as the service keeps them and the queue of the user's choices.
  const prefs = createWorkPreferences({
    client, store: () => store, now: env.now, setTimer: env.setTimer, clearTimer: env.clearTimer,
    entries: () => directory?.projects ?? null,
    // A details link is opened by the renderer at mount and dropped when its records do not hold the entry, so the
    // mount waits for a catalogue read in flight when the address names one and no catalogue is held.
    catalogueDue: () => pending && !directory && new URL(location.href).searchParams.has("entry"),
    mount: () => mountLauncher(), update: () => display(), report: () => report()
  });

  // Favourites whose save is on its way or waits its turn, by entry key. The renderer disables the control that was
  // pressed, but every rebuild of its list puts a new, enabled one in its place: a catalogue read that lands, a
  // storage event, a tab, a filter, a search, the list form, or another favourite that was confirmed. The host
  // watches the stage and keeps the controls of these entries disabled until their choice has settled.
  let pinning = new Map(), pinWatch = null;
  // Read-only summary of already-loaded artifact inventory by canonical project path.
  // Work never starts an artifact read or scan; badges appear only when an inventory is already held.
  let artifactsSummary = null, patchingArtifacts = false;
  const artifactBadgeState = new WeakMap();
  function artifactMatchForEntry(entryId) {
    if (!artifactsSummary || !directory?.projects) return null;
    const groups = setup.adapters.projectGroups(directory.projects);
    const group = groups.find(g => `aid-project:${g.id}` === entryId
      || (g.item.record_key || g.item.id) === entryId
      || g.members.some(member => (member.record_key || member.id) === entryId));
    const item = group?.item || directory.projects.find(p => (p.record_key || p.id) === entryId);
    if (!item || item.kind === "tool") return null;
    const paths = [
      setup.adapters.checkout(item),
      item.repository,
      ...(group?.folders?.map(f => f.path) || []),
      ...(group?.members?.map(m => m.repository) || [])
    ];
    return matchWorkProjectArtifacts(artifactsSummary, paths);
  }
  function updateArtifactBadge(btn, match, name) {
    const scope = match.scope || (match.purgeReady > 0 ? "purge" : (match.needsReview > 0 && match.needsReview === match.total ? "review" : "all"));
    const paths = Array.isArray(match.projectPaths) && match.projectPaths.length ? match.projectPaths : [match.projectPath];
    artifactBadgeState.set(btn, { projectPaths: paths, scope, label: name || "" });
    // Guard DOM writes so MutationObserver on stage never loops when text is unchanged.
    if (btn.textContent !== match.label) btn.textContent = match.label;
    const cls = `work-artifacts-badge${match.purgeReady > 0 ? " is-purge" : ""}`;
    if (btn.className !== cls) btn.className = cls;
    if (btn.dataset.artifactProject !== match.projectPath) btn.dataset.artifactProject = match.projectPath;
    const joinedPaths = paths.join("\n");
    if (btn.dataset.artifactProjects !== joinedPaths) btn.dataset.artifactProjects = joinedPaths;
    if (btn.dataset.artifactScope !== scope) btn.dataset.artifactScope = scope;
    const nextTitle = `${match.total.toLocaleString()} ${match.total === 1 ? "artifact" : "artifacts"} (${match.needsReview.toLocaleString()} to review, ${match.purgeReady.toLocaleString()} queued for Trash)`;
    if (btn.title !== nextTitle) btn.title = nextTitle;
    const nextAria = `Open ${match.label} for ${name || "project"} in Artifacts`;
    if (btn.getAttribute("aria-label") !== nextAria) btn.setAttribute("aria-label", nextAria);
  }
  function makeArtifactBadge(match, name) {
    const btn = el("button", "", "work-artifacts-badge");
    btn.type = "button";
    updateArtifactBadge(btn, match, name);
    btn.addEventListener("click", event => {
      event.stopPropagation();
      const current = artifactBadgeState.get(btn);
      if (!current) return;
      onOpenArtifactsProject(current.projectPaths, { scope: current.scope, label: current.label });
    });
    return btn;
  }
  function patchArtifactBadges() {
    if (patchingArtifacts) return;
    patchingArtifacts = true;
    try {
      if (!session || !artifactsSummary || !directory) {
        for (const badge of stage.querySelectorAll(".work-artifacts-badge")) badge.remove();
        return;
      }
      for (const node of stage.querySelectorAll("[data-entry-id]")) {
        const entryId = node.dataset.entryId;
        const match = artifactMatchForEntry(entryId);
        const existing = node.querySelector(":scope > .work-artifacts-badge, :scope > .dir-card-body > .work-artifacts-badge");
        if (!match) { existing?.remove(); continue; }
        const name = node.getAttribute("aria-label") || "";
        if (existing) {
          // Always refresh live target paths, scope and text so click handlers never freeze stale review counts.
          updateArtifactBadge(existing, match, name);
          continue;
        }
        const badge = makeArtifactBadge(match, name);
        if (node.classList.contains("dir-row")) {
          const localSlotNode = node.querySelector(":scope > .dir-local");
          if (localSlotNode) localSlotNode.before(badge);
          else node.append(badge);
        } else {
          const body = node.querySelector(":scope > .dir-card-body");
          if (body) {
            const anchor = body.querySelector(":scope > .dir-local, :scope > .dir-card-actions");
            if (anchor) anchor.before(badge);
            else body.append(badge);
          }
        }
      }
      const dialog = stage.querySelector(".dir-dialog[open]");
      if (dialog) {
        const existing = dialog.querySelector(".work-artifacts-badge");
        const entryParam = new URL(location.href).searchParams.get("entry") || "";
        let match = entryParam ? artifactMatchForEntry(entryParam) : null;
        if (!match) {
          const repoValues = [];
          const dts = dialog.querySelectorAll(".dir-detail-facts dt");
          for (const dt of dts) {
            if (dt.textContent === "Repository" || dt.textContent === "Folder") {
              const dd = dt.nextElementSibling;
              if (dd?.textContent) repoValues.push(dd.textContent);
            }
          }
          match = matchWorkProjectArtifacts(artifactsSummary, repoValues);
        }
        const heading = dialog.querySelector("h2")?.textContent || "";
        if (!match) existing?.remove();
        else if (existing) updateArtifactBadge(existing, match, heading);
        else {
          const badge = makeArtifactBadge(match, heading);
          const purpose = dialog.querySelector(".dir-detail-purpose");
          if (purpose) purpose.after(badge);
          else dialog.querySelector(".dir-detail-head")?.after(badge);
        }
      }
    } finally {
      patchingArtifacts = false;
    }
  }
  function holdPins() {
    if (!pinning.size) return;
    for (const control of stage.querySelectorAll("[data-entry-id] button.dir-pin:not([disabled])")) {
      if (pinning.has(control.closest("[data-entry-id]").dataset.entryId)) control.disabled = true;
    }
  }
  function pin(id, pinned, key = id) {
    pinNotice = "";
    const waiting = pinning;
    waiting.set(key, (waiting.get(key) ?? 0) + 1);
    return prefs.pin(id, pinned).finally(() => {
      const left = (waiting.get(key) ?? 1) - 1;
      if (left > 0) { waiting.set(key, left); return; }
      waiting.delete(key);
      if (waiting !== pinning) return;
      // The control that was pressed is the renderer's to enable. One that a rebuild put in its place is the host's.
      for (const control of stage.querySelectorAll("[data-entry-id] button.dir-pin[disabled]")) {
        if (control.closest("[data-entry-id]").dataset.entryId === key) control.disabled = false;
      }
    });
  }
  function onPinError(kind) {
    if (!session) return;
    // Preferences notices already state the authoritative service reason in .work-status.
    // Only supply a fallback when a rejection had no preference notice (for example an ambiguous identity).
    pinNotice = prefs.notices.length ? "" : kind === "reorder" ? "Favourite order could not be saved. Try again." : "Favourite could not be saved. Try again.";
    report();
  }

  // Local servers. known holds the entries of the last accepted status by enrollment ID; they stay, marked unknown,
  // while the supervisor is not reached. generation ends every answer of an earlier visit or session; turn lets the
  // newest request own the poll. Slots are the nodes the launcher holds for this host, each with the launcher's
  // controls drawn beside it. knownContext permits unknown display of previous
  // same-source status only; sourceContext is the current control proof. chosen
  // is the server picked by a chip, by record key.
  const local = { generation: 0, turn: 0, timer: null, known: new Map(), epoch: "", sourceContext: null, knownContext: null, available: false, problem: "", waiting: new Map(), notes: new Map(), slots: new Set(), chosen: new Map(), pruning: false };
  const localFor = key => (associated() && local.knownContext === liveAssociation.sourceContext ? [...local.known.values()] : []).filter(entry => entry.record_key === key)
    .map(entry => presentLocal(entry, { available: local.available && controlsAssociated(), problem: local.problem, pending: local.waiting.get(entry.id) ?? null, note: local.notes.get(entry.id)?.text ?? "" }));
  function pruneLocal() { for (const held of local.slots) if (!held.slot.isConnected) local.slots.delete(held); }
  function patchHeld(held, now) {
    const list = held.directory === directory && held.associationGeneration === associationGeneration ? localFor(held.key) : [];
    patchLocalSlot(held.slot, list, now, local.chosen.get(held.key) ?? "");
    // A launcher control for the same server gives way to the bar while the server is listed, whatever its state;
    // anything else it offers stays. The holder goes only with the last of its controls.
    const gone = held.controls.map((control, index) => held.originals[index] || replacesPrimary(list, control.action));
    held.controls.forEach((control, index) => { if (control.node.hidden !== gone[index]) control.node.hidden = gone[index]; });
    if (held.container) held.container.hidden = held.original || (gone.length > 0 && gone.every(Boolean));
    held.website?.(serversOnly(list).length > 0 && !gone[0] && publicSite(held.controls[0]?.action));
  }
  function patchLocal() {
    pruneLocal();
    const now = new Date();
    for (const held of local.slots) patchHeld(held, now);
    thumbnails.patch();
  }
  // The launcher asks on every build of a row, a card or the details. Every entry with a record key gets a slot, hidden
  // until a status names it, so a status that arrives later needs no rebuild of the list. context, when the launcher
  // gives one, lists the controls it drew with the action each performs, the node that holds them, how to show a
  // public site quietly and how to open the entry's details.
  function hostSlot(item, place, context) {
    const slot = localSlot(item, place, context);
    if (!session || place !== "detail" || item?.kind !== "project" || typeof item.id !== "string") return slot;
    const both = el("div");
    if (slot) both.append(slot);
    both.append(thumbnails.panel(item.id, setup.adapters.name(item)));
    return both;
  }
  function localSlot(item, place, context = {}) {
    if (!session || typeof item?.record_key !== "string" || item.record_key === "") return null;
    const displayed = directory, association = associationGeneration;
    const key = item.record_key, container = context?.container instanceof Node ? context.container : null;
    const controls = Array.isArray(context?.controls) ? context.controls.filter(control => control?.node instanceof Node && control.action) : [];
    const slot = createLocalSlot(place, setup.adapters.name(item), id => { void actLocal(id, displayed, association, key); }, {
      choose: id => { local.chosen.set(key, id); patchLocal(); },
      details: () => { if (typeof context?.openDetails === "function") context.openDetails(); else slot.closest("[data-entry-id]")?.querySelector(".dir-title")?.click(); }
    });
    const held = { slot, key, directory: displayed, associationGeneration: association, container, controls, originals: controls.map(control => control.node.hidden), original: container?.hidden ?? false,
      website: typeof context?.asWebsite === "function" ? on => { try { context.asWebsite(on); } catch { /* Presentation only. */ } } : null };
    local.slots.add(held);
    patchHeld(held, new Date());
    // The nodes of the build before this one have left the page once this build is attached.
    if (!local.pruning) { local.pruning = true; queueMicrotask(() => { local.pruning = false; pruneLocal(); }); }
    return slot;
  }
  // The launcher asks before Enter or Option+digit launches an entry. The answer is decided from the status held now,
  // so a read, a chip or a lost supervisor changes it at once and nothing of an earlier answer is kept.
  function launchLocal(item, primary, context) {
    if (!session || typeof item?.record_key !== "string" || item.record_key === "") return false;
    const step = localLaunch(localFor(item.record_key), primary, local.chosen.get(item.record_key) ?? "");
    if (!step) return false;
    if (step.open) env.open(step.open); else context?.openDetails?.();
    return true;
  }
  function applyLocal(result) {
    // An answering source changed. An earlier matching result must not restore
    // the join; a fresh live Work read must establish another association.
    if (associated() && !result.problem && result.availability === "ok" && result.sourceContext !== null
      && result.sourceContext !== liveAssociation.sourceContext) invalidateAssociation();
    if (!associated() || result.problem || result.availability !== "ok"
      || result.sourceContext === null || result.sourceContext !== liveAssociation.sourceContext) {
      local.available = false; local.epoch = ""; local.sourceContext = null;
      local.problem = result.problem ? "local server status could not be read" : unavailableWords(result.reason);
      patchLocal();
      return;
    }
    const before = local.known, names = new Map((directory?.projects ?? []).map(item => [item.record_key, setup.adapters.name(item)]));
    const ended = [];
    local.known = new Map(result.enrollments.map(entry => [entry.id, entry]));
    for (const entry of local.known.values()) {
      const said = local.available ? announcement(before.get(entry.id), entry, names.get(entry.record_key) ?? "") : "";
      if (said) ended.push(said);
    }
    // A note about a refused action stays until its server's state moves on.
    for (const [id, note] of local.notes) if (local.known.get(id)?.revision !== note.revision) local.notes.delete(id);
    local.available = true; local.problem = ""; local.epoch = result.epoch; local.sourceContext = result.sourceContext; local.knownContext = result.sourceContext;
    if (ended.length) live.textContent = ended.join(" ");
    patchLocal();
  }
  const localShown = () => session && shown && !env.hidden() && !setup.isOpen;
  function scheduleLocal() {
    if (local.timer !== null) env.clearTimer(local.timer);
    local.timer = null;
    if (!localShown()) return;
    local.timer = env.setTimer(() => { local.timer = null; void pollLocal(); }, pollDelay([...local.known.values()], local.waiting.size > 0));
  }
  async function pollLocal() {
    if (local.timer !== null) env.clearTimer(local.timer);
    local.timer = null;
    if (!localShown()) return;
    if (!associated()) { scheduleLocal(); return; }
    if (local.waiting.size > 0) { scheduleLocal(); return; }
    const association = liveAssociation, associationVersion = associationGeneration;
    const generation = local.generation, turn = ++local.turn;
    const result = await client.readLocal();
    // A newer request owns the poll, or the visit ended. A read that was not made rests until the page or area returns.
    if (generation !== local.generation || turn !== local.turn || associationVersion !== associationGeneration
      || association !== liveAssociation || result === null) return;
    if (!associated()) { scheduleLocal(); return; }
    applyLocal(result);
    scheduleLocal();
  }
  // One explicit press. The request repeats what this page was shown; what is permitted is the server's word alone.
  async function actLocal(id, displayed, associationVersion, key) {
    if (!controlsAssociated() || displayed !== directory || associationVersion !== associationGeneration) return;
    const association = liveAssociation;
    const entry = local.known.get(id), shownNow = entry && presentLocal(entry, { available: local.available, pending: local.waiting.get(id) ?? null });
    const action = entry?.record_key === key && displayed.projects.some(item => item.record_key === key)
      && shownNow?.button?.enabled ? shownNow.button.action : null;
    if (!action || !localShown() || local.waiting.size > 0) return;
    const generation = local.generation, turn = ++local.turn;
    local.waiting.set(id, action); local.notes.delete(id);
    patchLocal();
    const result = await client.actLocal({ id, action, epoch: local.epoch, revision: entry.revision, run_id: entry.run_id });
    if (generation !== local.generation || turn !== local.turn || associationVersion !== associationGeneration
      || association !== liveAssociation || !associated()) return;
    local.waiting.delete(id);
    if (result.controls) {
      applyLocal(result.controls);
      if (association !== liveAssociation) return;
    }
    // An answer without a status says nothing of what the server permits now: what the page held is unknown and
    // offers nothing until a fresh read is accepted. A request that was never sent changes nothing.
    else if (result.outcome !== "cancelled") {
      local.available = false; local.epoch = "";
      local.problem = result.outcome === "unavailable" ? unavailableWords("") : "the current status is being read";
    }
    const note = result.outcome === "accepted" || result.outcome === "cancelled" ? "" : outcomeNote(result.outcome, action);
    if (note) {
      local.notes.set(id, { text: note, revision: local.known.get(id)?.revision ?? -1 });
      live.textContent = `${entry.label || "Local server"}: ${note}`;
    }
    patchLocal();
    void pollLocal();
  }
  // Ends the visit's requests. forget also drops what was known: a logout leaves no status behind.
  function stopLocal(forget) {
    local.generation += 1;
    if (local.timer !== null) env.clearTimer(local.timer);
    local.timer = null;
    local.waiting.clear();
    if (forget) { local.known.clear(); local.notes.clear(); local.chosen.clear(); local.slots.clear(); local.available = false; local.problem = ""; local.epoch = ""; local.sourceContext = null; local.knownContext = null; live.textContent = ""; }
    else patchLocal();
  }
  function report() {
    refreshControls();
    status.textContent = [...prefs.notices, notice, pinNotice, refreshNotice, memoryOnly ? MEMORY_ONLY : ""].filter(Boolean).join(" ");
    onState(session ? workReceipt(state()) : null);
  }
  const readProblem = code => currentResponse?.provider?.mode === "bundled" && ["missing", "unconfigured"].includes(code)
    ? "There is no project list yet. Choose Refresh to look for projects now."
    : workProblem(code);
  const unavailable = () => cleared ? { heading: "Saved browser copy cleared", body: CLEARED, label: "Reload" }
    : read === "unconfigured" ? { heading: "Work is not set up", body: readProblem("unconfigured"), label: null }
      : pending ? { heading: "Reading the project list", body: "AID is reading the saved project list.", label: null }
        : { heading: "No project list available", body: `${read && read !== "ok" ? readProblem(read) : "The project list has not been read."} This browser has no saved copy.`, label: "Reload" };

  // Presentation only, as in Services: the launcher's toolbar gains its band once it is stuck under the top edge.
  // The host puts the shell's one-pixel sentinel before the renderer's toolbar and watches it. One sentinel and one
  // observer per mounted view, removed with it; a hidden area or an ended session never shows the band, whatever
  // entry the observer still delivers.
  let band = null;
  function watchBand(on) {
    if (band) { band.observer.disconnect(); band.sentinel.remove(); band.bar.classList.remove("is-stuck"); band = null; }
    const bar = on && view ? stage.querySelector(".dir-toolbar") : null;
    if (!bar || typeof IntersectionObserver !== "function") return;
    const sentinel = el("div", null, "toolbar-sentinel"); sentinel.setAttribute("aria-hidden", "true");
    bar.before(sentinel);
    const observer = new IntersectionObserver(entries => {
      const entry = entries.at(-1);
      bar.classList.toggle("is-stuck", session && shown && !entry.isIntersecting && entry.boundingClientRect.top < 0);
    });
    observer.observe(sentinel);
    band = { bar, sentinel, observer };
  }

  // Hands the catalogue and the favourites to the mounted launcher. update() rebuilds an open details sheet, so focus
  // inside it is put back on the control at the same position when that is still the same control, else on Close.
  function display() {
    if (!session || !view) return;
    const sheet = stage.querySelector(".dir-dialog"), focused = document.activeElement;
    const refreshFocused = focused?.matches(".dir-connection > button");
    const at = sheet?.open && focused && sheet.contains(focused) ? Array.from(sheet.querySelectorAll(FOCUSABLE)).indexOf(focused) : -1;
    const tag = focused?.tagName, words = focused?.textContent;
    view.update(shownDirectory(dressed(), prefs.value), connection);
    holdPins(); refreshControls(); patchArtifactBadges();
    if (refreshFocused) stage.querySelector(".dir-connection > button")?.focus();
    else if (focused === startWalkthrough && startWalkthrough.isConnected) startWalkthrough.focus();
    if (at < 0 || !sheet.open) return;
    const next = sheet.querySelectorAll(FOCUSABLE)[at];
    (next && next.tagName === tag && next.textContent === words ? next : sheet.querySelector(".dir-detail-head button"))?.focus();
  }
  // Once per session, when the first read of the preferences has ended: the renderer takes the list form and the
  // opening tab at mount only, and destroying it would drop focus and an open details sheet.
  function mountLauncher() {
    if (!session || view) return;
    const chosen = prefs.value;
    launcherOptions = {
      snapshot: shownDirectory(dressed(), chosen), connection, embedded: true, inlineToolbar: true, hideTheme: true, hideTitle: true, refreshLabel: "Reload", theme: "system",
      view: chosen.view, defaultFilters: chosen.filters, involvementLabels: directory?.involvement_labels || {},
      trustedImages: covers.trusted, loadCover: (file, capturedAt) => covers.acquire(file, capturedAt), unavailable,
      local: hostSlot, launch: launchLocal, organization: setup.adapters,
      onRefresh: () => { void refreshCatalogue(); },
      // Each promise settles when AID confirmed the choice or when it is known not to be applied.
      onPin: (id, pinned, key) => pin(id, pinned, key),
      onReorder: ids => { pinNotice = ""; return prefs.reorder(ids); },
      onPinError,
      onView: next => prefs.view(next),
      onGroup: group => { if (!keepOpeningTab) prefs.group(group); }
    };
    launcherOptions.refreshLabel = refreshAvailable() ? "Refresh" : "Reload";
    view = env.renderer().mount(stage, launcherOptions);
    refreshControls();
    // The renderer rebuilds its list by itself too, so the pending favourites are held on every change of the stage.
    if (typeof MutationObserver === "function") { pinWatch = new MutationObserver(() => { holdPins(); refreshControls(); patchArtifactBadges(); }); pinWatch.observe(stage, { childList: true, subtree: true }); }
    patchArtifactBadges();
    if (shown && !setup.isOpen) {
      watchBand(true);
      if (pendingEntry) { const wanted = pendingEntry; pendingEntry = null; view.openEntry(wanted); }
    } else view.suspend();
  }
  // The records and their covers leave the page. The preferences stay.
  function scrub() {
    invalidateAssociation();
    stopRefresh(); currentResponse = null;
    epoch += 1;
    client.showWork(false); client.showWork(session && shown);
    directory = null; presentation = null; directoryProof = null; pending = false; pinNotice = ""; pendingEntry = null;
    covers.reset(); thumbnails.reset();
    view?.resetPrivacy();
  }
  function resetCopy() {
    setup.end(); setup.begin(); stage.hidden = toolbar.hidden = false;
    if (shown) view?.resume();
    scrub();
    cleared = true; read = null; unread = false;
    connection = { state: "error", message: CLEARED };
    display(); report();
    // The scrub ended the client's requests of this area; the local server status is followed again.
    void pollLocal();
    // A read of the preferences went with them. While Work is shown it is made again, so a launcher that still
    // waits for its first read is mounted.
    if (shown) void prefs.read();
  }
  async function clearCopy() {
    if (!session) return;
    const asked = epoch + 1;
    // No read starts until the new generation is known, so none is judged against the old one.
    clearing = true;
    resetCopy();
    const result = await store.clear();
    clearing = false;
    if (result.generation !== null) generation = result.generation;
    if (!session || asked !== epoch) return;
    if (!result.removed) { notice = "The saved browser copy could not be removed from this browser's storage. Clear this site's data to remove it."; report(); }
  }
  // One read of the catalogue, and with it one of the preferences. explicit is the user's Reload.
  async function reload(explicit = false, options = {}) {
    if (pending || clearing || !session || !shown) return;
    invalidateAssociation();
    const associationVersion = associationGeneration;
    const version = epoch, expected = generation;
    const current = () => session && version === epoch && associationVersion === associationGeneration;
    pending = true; currentResponse = null; cleared = false; unread = false; pinNotice = "";
    if (explicit && !refresh) refreshNotice = "";
    if (!options.signal) void (explicit ? prefs.reload() : prefs.read());
    covers.retry();
    if (!directory) { connection = { state: "error", message: "" }; display(); }
    report();
    const result = await client.readWork(options);
    if (!current()) return;
    pending = false;
    if (result === null) { unread = true; observeRefresh(null); if (!directory) display(); report(); return; }
    // A clear in another tab, or a logout there, since this read began: its answer is not shown.
    try { if (store.generation() !== expected) { generation = store.generation(); resetCopy(); return; } } catch { /* No shared storage. */ }
    currentResponse = result;
    if (result.problem) {
      read = result.problem;
      connection = { state: directory ? "offline" : "error", message: `${readProblem(result.problem)}${directory ? " Showing the saved browser copy with its original dates." : ""}` };
      observeRefresh(result);
      if ((!options.signal && directory) || (setup.isOpen && !refresh)) void setup.read();
      display(); report(); prefs.settle();
      void thumbnails.read();
      return result;
    }
    directory = result.directory; directoryProof = typeof result.sourceContext === "string" ? { directory, value: result.sourceContext } : null; presentation = result.presentation ? { directory, value: result.presentation } : null; connection = result.connection; read = "ok";
    if (typeof result.sourceContext === "string") liveAssociation = { directory, sourceContext: result.sourceContext, generation: associationVersion };
    covers.keep(coverKeys(dressed()));
    try {
      const outcome = await store.save(directory, { expected, current });
      if (!current()) return;
      if (outcome === "stale" || store.generation() !== expected) { generation = store.generation(); resetCopy(); return; }
    } catch {
      if (!current()) return;
      memoryOnly = true;
    }
    observeRefresh(result);
    if (!options.signal || (setup.isOpen && !refresh)) void setup.read();
    display(); report(); prefs.settle();
    void pollLocal();
    void thumbnails.read();
    return result;
  }
  function onStorage(event) {
    if (!session || !store) return;
    let area = null;
    try { area = env.storage(); } catch { return; }
    if (event.storageArea !== area) return;
    // The preference cache is a notification only: the service is read again.
    if (event.key === store.keys.cache) { prefs.storage(); return; }
    if (event.key === null) prefs.storage();
    if (event.key !== null && ![store.keys.generation, store.keys.snapshot].includes(event.key)) return;
    invalidateAssociation(); stopRefresh(); currentResponse = null;
    epoch += 1; pending = false;
    const version = epoch;
    // Events can arrive after a newer local clear. They are a notification only: the current state is read under the writer lock.
    store.locked(() => {
      if (!session || version !== epoch) return;
      const current = store.generation();
      if (current !== generation) { generation = current; resetCopy(); }
      const saved = cleared ? null : store.snapshot();
      if (saved) {
        if (JSON.stringify(saved) !== JSON.stringify(directory)) {
          stopRefresh(); currentResponse = null;
          directory = saved; read = null;
          covers.keep(coverKeys(dressed()));
          connection = { state: "offline", message: "The saved browser copy was updated in another tab. Choose Reload to update this one." };
        }
      } else if (directory && !memoryOnly) resetCopy();
      display(); report();
    }).catch(() => { /* Without shared storage authority no event can restore records. */ });
  }

  clearButton.addEventListener("click", () => { void clearCopy(); });

  return {
    // An accepted login. Nothing was read from storage before this.
    begin({ fixture: synthetic = false } = {}) {
      if (session) return;
      session = true; fixture = synthetic; epoch += 1;
      store = createWorkStore({ storage: env.storage, locks: env.locks, fixture });
      currentResponse = null; directory = null; read = null; cleared = false; unread = false; pending = false; memoryOnly = false; notice = ""; pinNotice = ""; pendingEntry = null;
      // The cache of the preferences is read and nothing is mounted: the launcher follows the first read of them.
      prefs.begin();
      connection = { state: "offline", message: "Showing the saved browser copy with its original dates. AID is reading the project list." };
      try {
        generation = store.generation();
        directory = store.snapshot();
      } catch { memoryOnly = true; }
      if (directory) covers.keep(coverKeys(dressed())); else connection = { state: "error", message: "" };
      env.addStorageListener(onStorage);
      document.addEventListener("visibilitychange", onVisibility);
      setup.begin();
      report();
    },
    end({ forget = false } = {}) {
      setup.end(); stage.hidden = toolbar.hidden = false;
      const was = session, last = store;
      if (was) {
        scrub();
        stopLocal(true);
        session = false; shown = false;
        client.showWork(false);
        env.removeStorageListener(onStorage);
        document.removeEventListener("visibilitychange", onVisibility);
        watchBand(false);
        pinWatch?.disconnect(); pinWatch = null; pinning = new Map();
        view?.destroy(); view = null; launcherOptions = null;
        // The view is ended first, so the renderer prints nothing for the choices that are rejected now.
        prefs.end();
      }
      stage.replaceChildren();
      artifactsSummary = null;
      currentResponse = null; directory = null; connection = null; read = null; cleared = false; notice = ""; pinNotice = ""; pendingEntry = null; memoryOnly = false;
      const url = new URL(location.href);
      if (URL_KEYS.some(key => url.searchParams.has(key))) {
        for (const key of URL_KEYS) url.searchParams.delete(key);
        try { window.history.replaceState(null, "", url); } catch { /* The address is not this page's to change. */ }
      }
      status.textContent = "";
      onState(null);
      if (!forget) return;
      // A logout or a refused credential forgets the saved copy and moves the generation, which ends pending writes
      // and scrubs the other tabs. A session forgets its own copy. A credential refused before any session began
      // says nothing of the kind of instance, so every saved Work copy of this origin goes.
      const stores = was && last ? [last] : [false, true].map(synthetic => createWorkStore({ storage: env.storage, locks: env.locks, fixture: synthetic }));
      void Promise.all(stores.map(each => each.clear())).then(results => {
        if (results.some(result => !result.removed)) onNotice("The saved Work copy could not be removed from this browser. Clear this site's data before leaving this device.");
      });
    },
    // The area is shown or left. Showing it reads the catalogue once; leaving silences its keys.
    show(next) {
      next = Boolean(next) && session;
      if (next === shown) return;
      shown = next;
      client.showWork(shown);
      if (!shown) {
        covers.pause();
        invalidateAssociation();
        stopRefresh(); currentResponse = null;
        setup.hide();
        watchBand(false);
        view?.suspend();
        stopLocal(false);
        thumbnails.stop();
        // A read in flight was ended by the client; its late answer belongs to no visit.
        epoch += 1;
        if (pending) unread = true;
        pending = false;
        report();
        return;
      }
      if (view && !setup.isOpen) { view.resume(); watchBand(true); }
      if (!env.hidden() && !setup.isOpen) covers.resume();
      void reload();
      void pollLocal();
      void thumbnails.read();
    },
    // The page became visible again. A read the hidden page gave up is made now; the local server status, which a
    // hidden page does not follow, is read again. Nothing else is reread.
    visible() {
      if (!session || !shown || setup.isOpen) return;
      covers.resume();
      if (unread && !cleared) void reload();
      // The hidden page gave its read of the preferences up as well.
      else void prefs.read();
      void pollLocal();
      void thumbnails.read();
    },
    // Read-only view of the held authenticated Work catalogue for Command Palette search.
    // Never reads files or reveals data before authentication or after logout/clear.
    searchableWork() {
      return session && directory ? { directory, organization: setup.adapters } : null;
    },
    // Opens one held Work entry's details sheet. Never starts or stops any local server.
    openEntry(entryId) {
      if (!session || !directory || typeof entryId !== "string" || !entryId) return false;
      if (setup.isOpen) setup.close({ focus: false });
      if (view) return view.openEntry(entryId);
      const exists = setup.adapters.projectGroups(directory.projects).some(group => `aid-project:${group.id}` === entryId
        || (group.item.record_key || group.item.id) === entryId
        || group.members.some(member => (member.record_key || member.id) === entryId));
      if (!exists) return false;
      pendingEntry = entryId;
      return true;
    },
    setArtifacts(inventory) {
      artifactsSummary = summarizeArtifactsByProject(inventory);
      patchArtifactBadges();
    },
    closeDetails() { view?.closeDetails(); },
    setupObserved() { setup.observed(); },
    setupSettingsClosed() { setup.settingsClosed(); },
    closeSetupDialog() { setup.closeDialog(); },
    openSetup(guided = false) {
      if (!session || setup.pending) return;
      if (setup.isOpen) setup.close({ focus: false });
      void setup.open(0, guided);
    },
    get modalOpen() { return Boolean(view?.detailsOpen || setup.dialogOpen); },
    get modalPending() { return Boolean(setup.pending || view?.detailsPending); },
    get setupDialogOpen() { return setup.dialogOpen; },
    get setupPending() { return setup.pending; },
    reload: () => reload()
  };
}
