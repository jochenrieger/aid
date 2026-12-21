// Shell coordinator for AID: owns login/logout, area switching, rail chip
// updates, focus/selection preservation, and shared live announcements.
import { mountArtifacts } from "./artifacts-view.js";
import { mountWork } from "./work-view.js";
import { inventoryReceipt } from "./artifacts-model.js";
import { age } from "./model.js";
import { DashboardClient } from "./client.js";
import { NO_NAMES, projectNames } from "./names-model.js";
import { text, setHidden, visible } from "./dom-helpers.js";
import { mountHistorySection } from "./history-section-view.js";
import { mountServices } from "./services-view.js";
import { mountEvidence } from "./evidence-view.js";
import { mountNamesManager } from "./names-manager-view.js";
import { mountPalette } from "./palette-view.js";
import { mountSettings } from "./settings-view.js";

const $ = id => document.getElementById(id);
const ui = Object.fromEntries([
  "login", "token", "login-button", "login-error", "dashboard", "logout", "subtitle", "skip",
  "remember-token", "storage-notice", "fixture-label", "source-coverage", "source-details",
  "source-detail-content", "connection-banner", "observations", "overview-view", "projects-view",
  "forwards-view", "processes-view", "receipt", "receipt-line", "receipt-mark", "evidence", "filter",
  "containers-view", "containers", "container-count", "container-message",
  "scheduled-view", "scheduled", "definition-count", "definition-message",
  "clear-filter", "fold-all", "fold-notice", "projects", "stopped", "stopped-count", "stopped-projects", "routes", "processes",
  "project-count", "route-count", "process-count", "project-message", "route-message", "process-message",
  "process-hiding", "hidden-process-count", "reveal-hidden",
  "session-history", "history-count", "history-coverage", "history-entries", "history-empty", "history-rows", "history-more",
  "retained-history", "retained-count", "retained-synthetic", "retained-receipt", "retained-status", "retained-bounds",
  "retained-empty", "retained-entries", "retained-rows", "retained-more", "history-strip", "history-strip-text", "history-seen-notice",
  "search-summary", "evidence-heading", "evidence-content", "close-evidence", "copy-evidence", "copy-evidence-label", "copy-status", "announcements",
  "palette-open", "palette", "palette-input", "palette-results", "palette-status",
  "bundle-matches", "bundle-matches-text", "bundle-matches-open",
  "names-open", "names-status", "names-manager", "close-names", "names-intro", "names-notice", "names-filter", "names-count",
  "names-empty", "names-list", "names-more", "names-action-status",
  "settings-open", "global-settings", "close-settings", "settings-notice", "settings-status",
  "settings-sources-list", "settings-container-runtime", "settings-save", "settings-reset",
  "settings-artifacts-section", "settings-artifacts-notice", "settings-artifacts-status",
  "settings-artifacts-roots", "settings-artifacts-root-path", "settings-artifacts-root-mode",
  "settings-artifacts-root-depth", "settings-artifacts-root-add", "settings-artifacts-sync-workspaces",
  "settings-artifacts-excludes", "settings-artifacts-exclude-input", "settings-artifacts-exclude-add",
  "settings-artifacts-harnesses", "settings-artifacts-save",
  "settings-open-work-setup", "settings-open-walkthrough", "settings-open-names"
].map(id => [id, $(id)]));

// Work is the landing area: only a hash that names another area opens that one.
const AREA_NAMES = ["work", "services", "artifacts"];
const areaOf = hash => hash === "#services" ? "services" : ["#artifacts", "#artifacts-view"].includes(hash) ? "artifacts" : "work";
// An old link of the removed preferences transfer. Its fragment leaves the address at once, before and after login,
// so that no catalogue identifier stays there. Nothing behind the prefix is decoded, kept, shown or sent.
const WORK_IMPORT_PREFIX = "#work-import=";
function discardWorkImport() {
  if (!location.hash.startsWith(WORK_IMPORT_PREFIX)) return false;
  window.history.replaceState(null, "", `${location.pathname}${location.search}#work`);
  return true;
}
discardWorkImport();

let workspace = areaOf(location.hash);
function captureWalkthroughRequest() {
  const url = new URL(location.href);
  if (url.searchParams.get("walkthrough") !== "1") return url.hash === "#walkthrough";
  url.searchParams.delete("walkthrough");
  window.history.replaceState(null, "", url.pathname + url.search + url.hash);
  return true;
}
let walkthroughRequested = captureWalkthroughRequest();
// Tracks whether Services DOM skipped updates while hidden on another workspace.
let servicesDirty = false;
// What the Work area last reported for the rail's chip, and a line it left for the login sheet.
let workState = null;
let workNotice = "";
// What the artifacts area last reported of its inventory read, for the rail's chip.
const NO_ARTIFACTS = { view: null, error: "", pending: false };
let artifactsState = NO_ARTIFACTS;
let state = null;
// Saved names belong to the dashboard's service. The page projects the client's last accepted read onto each validated snapshot;
// nothing of a name is kept in the browser, and logout and page exit clear the page's copy.
let names = NO_NAMES;
let lastAnnouncement = "";
let announceTimer = 0;

function clearAnnouncement() {
  clearTimeout(announceTimer);
  announceTimer = 0;
  lastAnnouncement = "";
  text(ui.announcements, "");
}
function announce(message, { deduplicate = false } = {}) {
  if (deduplicate && message === lastAnnouncement) return;
  lastAnnouncement = message;
  clearTimeout(announceTimer);
  announceTimer = 0;
  if (!message) { text(ui.announcements, ""); return; }
  if (ui.announcements.textContent === message) {
    ui.announcements.textContent = "";
    announceTimer = setTimeout(() => { announceTimer = 0; text(ui.announcements, message); }, 0);
  } else {
    text(ui.announcements, message);
  }
}
function captureTextSelection() {
  const selection = window.getSelection();
  // The services area and the Saved names drawer are what a render redraws.
  const held = node => ui.dashboard.contains(node) || ui["names-manager"].contains(node);
  if (!selection || selection.isCollapsed || !held(selection.anchorNode) || !held(selection.focusNode)) return null;
  return {
    anchor: selection.anchorNode, start: selection.anchorOffset, focus: selection.focusNode, end: selection.focusOffset,
    anchorText: selection.anchorNode.textContent, focusText: selection.focusNode.textContent
  };
}
// A selection the reader holds in the artifacts or work area. Neither is redrawn by a Services render, so nothing restores it.
function areaSelection() {
  const selection = window.getSelection();
  if (!selection || selection.isCollapsed) return false;
  for (const id of ["artifacts-view", "work-view"]) {
    const area = $(id);
    if (area.contains(selection.anchorNode) && area.contains(selection.focusNode)) return true;
  }
  return false;
}
function restoreTextSelection(saved) {
  if (!saved || !saved.anchor.isConnected || !saved.focus.isConnected || saved.anchor.textContent !== saved.anchorText || saved.focus.textContent !== saved.focusText) return;
  const selection = window.getSelection();
  if (selection.anchorNode !== saved.anchor || selection.anchorOffset !== saved.start || selection.focusNode !== saved.focus || selection.focusOffset !== saved.end) {
    selection.setBaseAndExtent(saved.anchor, saved.start, saved.focus, saved.end);
  }
}
function ensureNamesProjected() {
  if (!state?.active || !state.snapshot) return;
  const context = { now: state.now, uncertain: state.uncertain, receivedAt: state.receivedAt };
  names = projectNames(state.names, state.snapshot, context);
}

// The rail's chip states what the shown area holds: the catalogue read in work, the snapshot receipt in services,
// the saved inventory in artifacts.
function renderReceipt() {
  if (!state?.active) return;
  if (workspace === "work") {
    ui["receipt-line"].hidden = !workState;
    if (!workState) return;
    ui["receipt-mark"].dataset.tone = workState.tone;
    text(ui.receipt, workState.text);
    return;
  }
  if (workspace === "artifacts") {
    const chip = inventoryReceipt(artifactsState.view, artifactsState.error, artifactsState.pending);
    ui["receipt-mark"].dataset.tone = chip.tone;
    text(ui.receipt, chip.text);
    ui["receipt-line"].hidden = false;
    return;
  }
  ui["receipt-line"].hidden = !state.snapshot;
  if (!state.snapshot) return;
  // Green is the receipt alone: this browser holds a snapshot it is still refreshing. It says nothing about any source.
  ui["receipt-mark"].dataset.tone = state.uncertain ? "attention" : "ok";
  text(ui.receipt, `${state.uncertain ? "Page last updated" : "Page updated"} ${age(state.receivedAt, state.now)}`);
}

function render(nextState, { skipHistory = false } = {}) {
  state = nextState;
  if (!skipHistory) historySection.updateSession(nextState);
  ui["login-button"].disabled = nextState.busy && !nextState.active;
  ui["login-button"].setAttribute("aria-busy", String(nextState.busy && !nextState.active));
  text(ui["login-button"], nextState.busy && !nextState.active ? "Logging in…" : "Log in");
  ui.token.disabled = nextState.busy && !nextState.active;
  ui["remember-token"].disabled = nextState.busy && !nextState.active;
  const storageNotice = [nextState.storageNotice, nextState.active ? "" : workNotice].filter(Boolean).join(" ");
  text(ui["storage-notice"], storageNotice);
  setHidden(ui["storage-notice"], !storageNotice);
  const invalid = String(Boolean(nextState.error));
  if (ui.token.getAttribute("aria-invalid") !== invalid) ui.token.setAttribute("aria-invalid", invalid);
  setHidden(ui["login-error"], !nextState.error);
  text(ui["login-error"], nextState.error);
  setHidden(ui.login, nextState.active);
  setHidden(ui.dashboard, !nextState.active || workspace !== "services");
  setHidden($("workspace-switch"), !nextState.active);
  setHidden($("artifacts-view"), !nextState.active || workspace !== "artifacts");
  setHidden($("work-view"), !nextState.active || workspace !== "work");
  setHidden(ui.logout, !nextState.active);
  setHidden(ui["palette-open"], !nextState.active);
  setHidden(ui["names-open"], !nextState.active);
  setHidden(ui["settings-open"], !nextState.active);
  setHidden(ui.subtitle, !nextState.active);
  setHidden(ui.skip, !nextState.active);
  if (!nextState.active) paletteView.reset();
  renderReceipt();
  if (!nextState.active || !nextState.snapshot) return;
  // A collector restart closes the palette before focus is recorded, so focus is kept where the palette was opened from.
  if (nextState.restart) paletteView.reset({ focus: true });
  const snapshot = nextState.snapshot;
  if (nextState.restart) {
    if (evidence.hasSelection) announce("AID restarted. The evidence shown before was cleared.");
    services.onRestart();
    evidence.clear();
    // An open row panel rested on names of the collector that ended.
    namesManager.closePanel();
    settingsView.close({ focus: false });
  }
  setHidden(ui["fixture-label"], snapshot.mode !== "fixture");
  const context = { now: nextState.now, uncertain: nextState.uncertain, receivedAt: nextState.receivedAt };
  if (workspace !== "services") {
    servicesDirty = true;
    workView.setupObserved();
    const namesOpen = namesManager.open;
    const paletteOpen = paletteView.open;
    if (namesOpen || paletteOpen) {
      const savedTextSelection = namesOpen ? captureTextSelection() : null;
      const focused = document.activeElement;
      const focusInNames = Boolean(namesOpen && focused && ui["names-manager"].contains(focused));
      names = projectNames(nextState.names, snapshot, context);
      if (namesOpen) namesManager.render();
      if (paletteOpen) paletteView.refresh();
      if (!paletteView.open && focusInNames) {
        if (focused !== document.activeElement && visible(focused)) focused.focus({ preventScroll: true });
        else if (focused !== document.body && !visible(focused)) ui["close-names"].focus({ preventScroll: true });
      }
      restoreTextSelection(savedTextSelection);
    }
    if (nextState.message) announce(nextState.message, { deduplicate: true });
    else if (lastAnnouncement.startsWith("Showing the last data received")) announce("The page is updating again", { deduplicate: true });
    return;
  }
  servicesDirty = false;
  const savedTextSelection = captureTextSelection();
  const focused = document.activeElement;
  const focusInServices = Boolean(focused && (ui.dashboard.contains(focused) || ui.evidence.contains(focused) || ui["names-manager"].contains(focused)));
  const windowScroll = { x: window.scrollX, y: window.scrollY };
  const drawerScroll = ui.evidence.scrollTop;
  // The names are projected anew for every snapshot: a name is shown only on the record whose identity the service proved.
  names = projectNames(nextState.names, snapshot, context);
  historySection.prepare(nextState);
  services.render(snapshot, context, nextState);
  historySection.render(nextState);
  evidence.render(context);
  namesManager.render();
  paletteView.refresh();
  if (!paletteView.open && (workspace === "services" || focusInServices)) {
    if (focused !== document.activeElement && visible(focused) && (!ui.evidence.contains(focused) || ui.evidence.open)) focused.focus({ preventScroll: true });
    else if (focused !== document.body && (!visible(focused) || (ui.evidence.contains(focused) && !ui.evidence.open))) {
      // A modal dialog makes the page inert, so focus that lost its element stays inside the open one.
      (ui.evidence.open ? ui["close-evidence"] : ui["names-manager"].open ? ui["close-names"] : services.processFocusFallback(focused)).focus({ preventScroll: true });
    }
  }
  if (ui.evidence.open) ui.evidence.scrollTop = drawerScroll;
  if (window.scrollX !== windowScroll.x || window.scrollY !== windowScroll.y) window.scrollTo(windowScroll.x, windowScroll.y);
  restoreTextSelection(savedTextSelection);
  const announced = lastAnnouncement;
  if (nextState.message) announce(nextState.message, { deduplicate: true });
  else if (lastAnnouncement.startsWith("Showing the last data received")) announce("The page is updating again", { deduplicate: true });
  // The strip is announced once, when it appears; later renders leave it alone. A connection message announced in this
  // render is not overwritten: the strip waits for the next render that announces none.
  if (historySection.hasStripAnnouncement && lastAnnouncement === announced) {
    const stripMessage = historySection.takeStripAnnouncement();
    clearTimeout(announceTimer);
    announceTimer = 0;
    text(ui.announcements, stripMessage);
    lastAnnouncement = nextState.message || stripMessage;
  }
}

function clearPrivateDOM({ message, focus, announce: shouldAnnounce, forget = false }) {
  servicesDirty = false;
  workView.end({ forget });
  workState = null;
  $("work-view").hidden = true;
  artifactsView.clear();
  artifactsState = NO_ARTIFACTS;
  services.renderBundleMatches();
  $("workspace-switch").hidden = true;
  $("artifacts-view").hidden = true;
  ui.token.value = "";
  ui["remember-token"].checked = false;
  // The page's copy of the names, unfinished edits, the list and the notice go with the session. The service keeps the names.
  names = NO_NAMES;
  namesManager.close({ focus: false });
  settingsView.clear();
  historySection.clear();
  state = null;
  evidence.clear();
  // The palette's query and results name observations, so they go with the session.
  paletteView.reset();
  services.clear();
  ["receipt", "login-error", "announcements"].forEach(id => text(ui[id], ""));
  ui["receipt-line"].hidden = true;
  delete ui["receipt-mark"].dataset.tone;
  ui["fixture-label"].hidden = true;
  ui.dashboard.hidden = true;
  ui.login.hidden = false;
  ui.token.disabled = false;
  clearAnnouncement();
  if (shouldAnnounce) announce(message);
  if (focus) ui.token.focus();
}

const client = new DashboardClient({
  sessionStorage: () => window.sessionStorage,
  allowCookieRestore: true,
  fetch: (url, options) => fetch(url, options), wall: () => Date.now(), monotonic: () => performance.now(),
  visible: () => document.visibilityState !== "hidden", setTimer: (fn, ms) => setTimeout(fn, ms), clearTimer: id => clearTimeout(id),
  change: render, clear: clearPrivateDOM,
  loginComplete: success => {
    ui.token.value = "";
    if (success) {
      workNotice = "";
      workView.begin({ fixture: client.snapshot?.mode === "fixture" });
      announce("Connected"); switchWorkspace(workspace);
      const openWalkthrough = walkthroughRequested && workspace === "work";
      walkthroughRequested = false;
      if (openWalkthrough) {
        workView.openSetup(true);
      } else {
        (workspace === "services" ? ui["overview-view"] : $(`${workspace}-tab`)).focus();
      }
    }
    else ui.token.focus();
  }
});

const historySection = mountHistorySection(ui, {
  client, getState: () => state, render, announce
});

let evidence = null;
const services = mountServices(ui, {
  client, historySection,
  getState: () => state,
  getNames: () => names,
  getArtifactsState: () => artifactsState,
  getWorkspace: () => workspace,
  getSelectedId: () => evidence?.selectedId ?? null,
  isEvidenceOpen: () => Boolean(evidence?.open),
  setEvidenceOrigin: node => evidence?.setOrigin(node),
  onInspect: (id, kind, origin) => evidence?.inspect(id, kind, origin),
  onUpdateSelection: (snapshot, context, model, sets) => evidence?.updateSelection(snapshot, context, model, sets),
  onOpenArtifactsSearch: wanted => { switchWorkspace("artifacts"); artifactsView.find(wanted); },
  markServicesDirty: () => { servicesDirty = true; },
  render, announce,
  resetLastAnnouncement: () => { lastAnnouncement = null; }
});

evidence = mountEvidence(ui, {
  client, services, historySection,
  getState: () => state,
  getNames: () => names,
  render, announce
});

const namesManager = mountNamesManager(ui, {
  client, services,
  getState: () => state,
  getNames: () => names,
  ensureNamesProjected,
  render
});

const settingsView = mountSettings(ui, {
  client,
  getState: () => state,
  onOpenWorkSetup: guided => {
    switchWorkspace("work");
    workView.openSetup(guided);
  },
  onOpenNames: () => {
    ui["names-open"].click();
  },
  announce
});

const artifactsView = mountArtifacts($("artifacts-view"), client, {
  // The chip, an open palette's bundle results, the services search line and Work badges all rest on the held inventory state.
  onState: next => {
    artifactsState = next;
    renderReceipt();
    paletteView.refresh();
    services.renderBundleMatches();
    workView.setArtifacts(next.view?.inventory ?? null);
    workView.setupObserved();
  },
  onGone: () => { announce("That bundle is no longer listed"); },
  onOpenSettings: (origin, returnToArtifacts = false) => settingsView.open(origin, { section: "artifacts", walkthrough: returnToArtifacts, returnToArtifacts })
});

const workView = mountWork($("work-view"), client, {
  onOpenSetupSettings: (origin, section) => settingsView.open(origin, { section, walkthrough: true }),
  onOpenArea: area => { switchWorkspace(area); $(`${area}-tab`).focus({ preventScroll: true }); },
  observed: () => state?.snapshot ? { snapshot: state.snapshot, context: { now: state.now, uncertain: state.uncertain, receivedAt: state.receivedAt } } : null,
  artifactsState: () => artifactsState.view,
  onState: next => { workState = next; renderReceipt(); paletteView.refresh(); },
  // A line for the login sheet, where the storage notices are read.
  onNotice: message => { workNotice = message; if (state && !state.active) render(state); },
  onOpenArtifactsProject: (projectPath, opts) => {
    switchWorkspace("artifacts");
    artifactsView.filterProject(projectPath, opts);
  }
});

ui["global-settings"].addEventListener("close", () => workView.setupSettingsClosed());

const paletteView = mountPalette(ui, {
  client, services, evidence, namesManager, workView, artifactsView,
  getState: () => state,
  getNames: () => names,
  getArtifactsState: () => artifactsState,
  getWorkspace: () => workspace,
  ensureNamesProjected,
  switchWorkspace,
  captureTextSelection,
  areaSelection,
  render, announce,
  resetLastAnnouncement: () => { lastAnnouncement = null; }
});

function switchWorkspace(next) {
  // A dialog was opened over the area that is left, so the switch closes it and focus goes to the tab of the area now shown.
  const hadModal = next !== workspace && (paletteView.open || namesManager.open || settingsView.isOpen || evidence.open || workView.modalOpen || artifactsView.modalOpen);
  if (next !== "work") workView.closeDetails();
  if (next !== "artifacts") artifactsView.leave();
  if (hadModal) {
    if (paletteView.open) paletteView.reset();
    if (namesManager.open) namesManager.close({ focus: false });
    if (settingsView.isOpen) settingsView.close({ focus: false });
    if (evidence.open) evidence.clear();
  }
  workspace = next;
  for (const area of AREA_NAMES) {
    if (area === next) $(`${area}-tab`).setAttribute("aria-current", "page"); else $(`${area}-tab`).removeAttribute("aria-current");
  }
  ui.dashboard.hidden = !client.active || next !== "services";
  if (next !== "services") services.clearToolbarStuck();
  $("artifacts-view").hidden = !client.active || next !== "artifacts";
  $("work-view").hidden = !client.active || next !== "work";
  ui.skip.href = next === "artifacts" ? "#artifacts-view" : next === "work" ? "#work-view" : "#observations";
  ui.skip.textContent = next === "artifacts" ? "Skip to artifacts" : next === "work" ? "Skip to work" : "Skip to services";
  // The section is shown before its view resumes, so the launcher writes its address and asks for covers while visible.
  workView.show(client.active && next === "work");
  if (next === "services" && servicesDirty && state?.active && state.snapshot) {
    render(state, { skipHistory: true });
  } else {
    renderReceipt();
  }
  if (hadModal && client.active) $(`${next}-tab`).focus({ preventScroll: true });
  client.showArtifacts(client.active && next === "artifacts");
  if (client.active && next === "artifacts") artifactsView.enter();
  if (location.hash !== `#${next}`) historyReplaceWorkspace(next);
}
function historyReplaceWorkspace(next) { window.history.replaceState(null, "", `#${next}`); }

for (const area of AREA_NAMES) $(`${area}-tab`).addEventListener("click", () => switchWorkspace(area));
window.addEventListener("hashchange", () => {
  // An old transfer link set in this tab: discarded like one that arrived with the page, and Work is the area shown.
  if (discardWorkImport()) { switchWorkspace("work"); return; }
  if (["#work", "#artifacts", "#artifacts-view", "#services"].includes(location.hash)) switchWorkspace(areaOf(location.hash));
});

function login() {
  if (client.busy || client.active) return;
  let candidate = ui.token.value;
  ui.token.value = "";
  if (!candidate.trim()) {
    text(ui["login-error"], "Enter the AID token");
    ui["login-error"].hidden = false;
    ui.token.setAttribute("aria-invalid", "true");
    announce("Enter the AID token");
    ui.token.focus();
    candidate = "";
    return;
  }
  void client.login(candidate, { remember: ui["remember-token"].checked });
  candidate = "";
}
ui["login-button"].addEventListener("click", login);
ui.token.addEventListener("keydown", event => { if (event.key === "Enter") { event.preventDefault(); login(); } });
ui.logout.addEventListener("click", () => client.logout());

document.addEventListener("visibilitychange", () => {
  const isPageVisible = document.visibilityState !== "hidden";
  client.visibilityChanged();
  artifactsView.visibilityChanged(isPageVisible);
  if (isPageVisible) workView.visible();
});
window.addEventListener("beforeprint", () => {
  if (workspace === "services" && servicesDirty && state?.active && state.snapshot) {
    render(state, { skipHistory: true });
  }
  services.flushPlots();
});
window.addEventListener("pagehide", () => { paletteView.reset(); client.pageHidden(); });
window.addEventListener("pageshow", event => { if (event.persisted) void client.restore(); });
function consumeBootstrapClaim() {
  const prefix = "#aid-claim=";
  if (!location.hash.startsWith(prefix)) return null;
  let secret = null;
  try {
    secret = decodeURIComponent(location.hash.slice(prefix.length));
  } catch {
    secret = null;
  }
  window.history.replaceState(null, "", location.pathname + location.search);
  return secret && secret.length >= 32 ? secret : null;
}
const initialClaimSecret = consumeBootstrapClaim();
ui["remember-token"].checked = false;
render(client.state());
void client.restore(initialClaimSecret);
