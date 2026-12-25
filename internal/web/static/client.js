import { validateArtifacts } from "./artifacts-model.js";
import { SETUP_OPERATIONS, confirmsOperation, editable, exact, id, setupOutcome, validRelativePath, validateOperationAnswer, validateOrganization, validateRuntime, validateSetup, validateSurvey } from "./setup-model.js";
import { DataError, validateHistory, validateSnapshot } from "./model.js";
import { confirmsEdit, nameWriteOutcome, validateNames, validateNamesEdit } from "./names-model.js";
import { browserSessionKeys } from "./session-key.js";
import { CONTROLS_LIMIT, CONTROLS_PATH, ControlsDataError, controlAction, validateControls } from "./work-local.js";
import { COVERS_LIMIT, COVERS_PATH, CoversDataError, validateCovers } from "./work-thumbnails.js";
import {
  DIRECTORY_LIMIT, PRESENTATION_LIMIT, PREFERENCES_LIMIT, THUMBNAIL_LIMIT, THUMBNAIL_NAME, THUMBNAIL_TYPES, WorkDataError, preferencesSaveOutcome, samePreferences, validatePreferencesEnvelope,
  validateWork
} from "./work-model.js";
import {
  SERVICES_SETTINGS_LIMIT, ServicesSettingsDataError, sameServicesSettings, servicesSettingsSaveOutcome, validateServicesSettingsEnvelope
} from "./settings-model.js";
import {
  ARTIFACTS_CONFIG_LIMIT, ArtifactsConfigDataError, artifactsConfigSaveOutcome, validateArtifactsConfigEnvelope
} from "./artifacts-config-model.js";

const RETAINED = "Showing the last data received; the current state is unknown.";
const TOKEN_KEY = "aid.debug.tab-token";
const SESSION_KEY = "aid.session.key";
// Retained history: the size of a full page, the bound of the held view, the
// requests one trigger may make and the successful polls between two triggers.
const HISTORY_PAGE = 1000;
const HISTORY_HELD = 5500;
const HISTORY_ROUNDS = 5;
const HISTORY_POLLS = 6;
const ARTIFACTS_SEARCH_COOLDOWN_MS = 5000;
const UTF8 = new TextEncoder();
const HISTORY_NOTICES = {
  schema: "AID was updated; reload this page to see saved history",
  identity: "Saved history belongs to another AID installation; showing the last entries received",
  regression: "Saved history was older than the entries shown; showing the last entries received"
};

// The held view is merged by sequence, holds nothing below retainedFrom and
// keeps the newest entries within its bound. An empty or unavailable view on
// the collector holds no entries here either. Entries the collector removed
// from the middle of its range stay in the result; the caller compares its
// length with entryCount.
function mergeHistory(held, page) {
  const bySequence = new Map();
  for (const entry of held?.entries ?? []) bySequence.set(entry.sequence, entry);
  for (const entry of page.entries) bySequence.set(entry.sequence, entry);
  const entries = page.retainedFrom === null ? [] : [...bySequence.values()]
    .filter(entry => entry.sequence >= page.retainedFrom).sort((a, b) => a.sequence - b.sequence).slice(-HISTORY_HELD);
  return {
    hostId: page.hostId, mode: page.mode, available: page.available, reason: page.reason, ledgerId: page.ledgerId,
    sequence: page.sequence, retainedFrom: page.retainedFrom, dropped: page.dropped, entryCount: page.entryCount, entries
  };
}

export class RequestError extends Error {
  constructor(code) { super(code); this.code = code; }
}

export function errorMessage(error, login = false) {
  if (error?.code === "unauthorized") return login ? "Token not accepted" : "Session ended. Log in again";
  if (error?.code === "authority") return "Open the exact URL printed when AID started";
  if (error?.code === "schema") return "AID was updated. Reload this page";
  if (error?.code === "network") return "AID is not reachable";
  return "AID's data could not be read";
}

// Single-flight request slot owning one AbortController, one timeout timer,
// optional external AbortSignal forwarding, and optional race settlement.
class RequestSlot {
  #controller = null;
  #timer = null;
  #end = null;
  #detach = null;
  #clearTimer;
  constructor(clearTimer) { this.#clearTimer = clearTimer; }
  get active() { return this.#controller !== null; }
  isCurrent(controller) { return this.#controller === controller; }
  open({ setTimer, timeout, onTimeout, signal = null, withEnded = false }) {
    const controller = new AbortController();
    this.#controller = controller;
    let ended = null;
    if (withEnded) ended = new Promise(resolve => { this.#end = resolve; });
    if (signal) {
      const abort = () => controller.abort();
      signal.addEventListener("abort", abort, { once: true });
      this.#detach = () => signal.removeEventListener("abort", abort);
    }
    if (timeout > 0) {
      this.#timer = setTimer(() => {
        if (this.#controller !== controller) return;
        onTimeout(controller, value => this.#end?.(value));
      }, timeout);
    }
    return { controller, ended };
  }
  close(controller = this.#controller) {
    if (controller !== this.#controller) return;
    if (this.#timer !== null) this.#clearTimer(this.#timer);
    this.#timer = null;
    this.#detach?.();
    this.#detach = null;
    this.#controller = null;
    this.#end = null;
  }
  cancel(endValue = undefined) {
    if (this.#timer !== null) this.#clearTimer(this.#timer);
    this.#timer = null;
    this.#detach?.();
    this.#detach = null;
    const controller = this.#controller, end = this.#end;
    this.#controller = null;
    this.#end = null;
    controller?.abort();
    end?.(endValue);
  }
}

// A single session owns its request, timeout and poll. Dependencies
// are injected only to exercise synthetic lifecycle/clock cases without a server.
// Retained history, saved names, artifacts, Work catalogue/preferences/local
// controls and setup routes share one authenticated same-origin transport under
// the same session/epoch lifecycle.
export class DashboardClient {
  #setupRequests = new Set();
  #setupWrite = false;
  #setupEditable = { setup: false, organization: false };
  #setupExternalDirectory = null;
  #setupCandidates = new Map();
  #setupIdentity = null;
  #setupRuntimeIdentity = null;
  #workProvider = null;
  #workVisible = false;
  #workCovers = new Set();
  #preferencesEditable = false;
  #servicesSettingsEditable = false;
  #artifactsConfigEditable = false;
  #artifactsBackground = false;
  #artifactsScanInFlight = false;
  #artifactsPoll = null;
  #artifactsVisible = false;
  #artifactsSearchFailedAt = null;
  #artifactsGeneration = 0;
  #artifactsChange = () => {};
  #artifactPreviews = new Set();
  artifacts = null;
  artifactsError = "";
  #token = "";
  #cookieAuth = false;
  #sessionKey = "";
  #cookieProbe = null;
  #renewal = null;
  #loggingOut = false;
  #epoch = 0;
  #session = 0;
  #pollTimer = null;
  #lastClock = null;
  #pollFailures = 0;
  #remember = false;
  #historyPolls = 0;
  #historyAsked = false;
  #historyDue = false;
  #snapshotSlot;
  #historySlot;
  #namesSlot;
  #namesWriteSlot;
  #artifactsSlot;
  #artifactsDecideSlot;
  #artifactsPurgeSlot;
  #workSlot;
  #workRefreshSlot;
  #localSlot;
  #localActionSlot;
  #coversSlot;
  #coversActionSlot;
  #preferencesSlot;
  #preferencesWriteSlot;
  #servicesSettingsSlot;
  #servicesSettingsWriteSlot;
  #servicesSettingsWriteDone = null;
  #servicesSettingsReadSeq = 0;
  #artifactsConfigSlot;
  #artifactsConfigWriteSlot;
  #artifactsConfigWriteDone = null;
  #artifactsConfigReadSeq = 0;

  constructor({ fetch: fetcher, wall, monotonic, visible, setTimer, clearTimer, change, clear, loginComplete, sessionStorage = () => null, allowCookieRestore = false, sessionKeys = browserSessionKeys() }) {
    this.sessionStorage = sessionStorage;
    this.allowCookieRestore = allowCookieRestore;
    this.sessionKeys = sessionKeys;
    this.storageNotice = "";
    this.fetcher = fetcher;
    this.wall = wall;
    this.monotonic = monotonic;
    this.visible = visible;
    this.setTimer = setTimer;
    this.clearTimer = clearTimer;
    this.change = change;
    this.clear = clear;
    this.loginComplete = loginComplete;
    this.snapshot = null;
    this.receipt = null;
    this.active = false;
    this.busy = false;
    this.uncertain = false;
    this.message = "";
    this.error = "";
    this.history = null;
    this.historyNotice = "";
    this.historyFailed = false;
    this.historyReceipt = null;
    this.historySettled = false;
    this.names = null;
    this.namesProblem = null;
    this.namesReceipt = null;
    this.#snapshotSlot = new RequestSlot(clearTimer);
    this.#historySlot = new RequestSlot(clearTimer);
    this.#namesSlot = new RequestSlot(clearTimer);
    this.#namesWriteSlot = new RequestSlot(clearTimer);
    this.#artifactsSlot = new RequestSlot(clearTimer);
    this.#artifactsDecideSlot = new RequestSlot(clearTimer);
    this.#artifactsPurgeSlot = new RequestSlot(clearTimer);
    this.#workSlot = new RequestSlot(clearTimer);
    this.#workRefreshSlot = new RequestSlot(clearTimer);
    this.#localSlot = new RequestSlot(clearTimer);
    this.#localActionSlot = new RequestSlot(clearTimer);
    this.#coversSlot = new RequestSlot(clearTimer);
    this.#coversActionSlot = new RequestSlot(clearTimer);
    this.#preferencesSlot = new RequestSlot(clearTimer);
    this.#preferencesWriteSlot = new RequestSlot(clearTimer);
    this.#servicesSettingsSlot = new RequestSlot(clearTimer);
    this.#servicesSettingsWriteSlot = new RequestSlot(clearTimer);
    this.#artifactsConfigSlot = new RequestSlot(clearTimer);
    this.#artifactsConfigWriteSlot = new RequestSlot(clearTimer);
  }

  // Shared authenticated same-origin fetch transport. Keeps bearer tokens
  // inside this class (credentials: "omit") and binds cookie sessions to this
  // origin with X-AID-Session + credentials: "same-origin".
  //
  // A request key ends when AID restarts. The server refuses it before it reads
  // the request, so a 401 did nothing and the same request may be sent once
  // more with a renewed key.
  async #fetch(path, options = {}) {
    const session = this.#session;
    const sentKey = this.#sessionKey;
    const response = await this.#send(path, options);
    if (response.status !== 401 || !this.#cookieAuth || session !== this.#session || options.signal?.aborted) return response;
    if (sentKey === this.#sessionKey) {
      const { outcome, sessionKey } = await this.#renewSession();
      if (session !== this.#session) return response;
      if (outcome === "failed") throw new RequestError("network");
      if (outcome !== "renewed") return response;
      this.#adoptSessionKey(sessionKey);
    }
    return this.#send(path, options);
  }
  #send(path, { method = "GET", body, signal } = {}) {
    const hasBody = body !== undefined;
    const headers = {};
    if (this.#cookieAuth) headers["X-AID-Session"] = this.#sessionKey;
    else headers.Authorization = `Bearer ${this.#token}`;
    if (hasBody) headers["Content-Type"] = "application/json";
    return this.fetcher(path, {
      method,
      headers,
      ...(hasBody ? { body: typeof body === "string" ? body : JSON.stringify(body) } : {}),
      signal,
      credentials: this.#cookieAuth ? "same-origin" : "omit",
      redirect: "error",
      cache: "no-store"
    });
  }

  // Reads a JSON response body with an optional size bound in UTF-8 bytes.
  async #parseBody(response, { maxBytes = null, byteLength = true, onTooLarge = null } = {}) {
    if (maxBytes === null) return response.json();
    const raw = await response.text();
    const size = byteLength ? UTF8.encode(raw).length : raw.length;
    if (size > maxBytes) {
      if (onTooLarge) throw onTooLarge();
      return { __oversize: true };
    }
    return JSON.parse(raw);
  }

  // Sends an authenticated JSON POST/GET and returns { status, data }, or null on transport failure.
  // Returns 401 immediately once headers arrive so a stalled body cannot mask an ended session.
  // Error bodies are read for their code only, never rendered.
  async #requestStatusJSON(path, { method = "POST", body, signal, maxBytes = null, byteLength = true } = {}) {
    try {
      const response = await this.#fetch(path, { method, body, signal });
      if (response.status === 401) return { status: 401, data: null };
      let data = null;
      try {
        const parsed = await this.#parseBody(response, { maxBytes, byteLength });
        if (!parsed?.__oversize) data = parsed;
      } catch { /* An unreadable or oversized body leaves the outcome unknown. */ }
      return { status: response.status, data, headers: response.headers };
    } catch {
      return null;
    }
  }

  // A refused credential on any authenticated route ends the session and forgets saved copies. The private page is
  // cleared at once and nothing is revoked: the server has already refused, and a passing refusal must not end a
  // sign-in that a reload could still resume.
  #refused() {
    this.logout({ message: errorMessage(new RequestError("unauthorized")), focus: true, announce: true, revokeCookie: false });
    this.loginComplete(false);
  }

  state(restart = false) {
    return {
      active: this.active, busy: this.busy, snapshot: this.snapshot, uncertain: this.uncertain,
      storageNotice: this.storageNotice,
      message: this.message, error: this.error, receivedAt: this.receipt ? new Date(this.receipt.wall).toISOString() : null,
      now: this.wall(), restart,
      history: {
        view: this.history, notice: this.historyNotice, failed: this.historyFailed,
        receivedAt: this.historyReceipt === null ? null : new Date(this.historyReceipt).toISOString(),
        pending: this.#historySlot.active, settled: this.historySettled
      },
      names: {
        view: this.names, problem: this.namesProblem,
        receivedAt: this.namesReceipt === null ? null : new Date(this.namesReceipt).toISOString(),
        pending: this.#namesSlot.active, busy: this.#namesWriteSlot.active
      }
    };
  }
  #notify(restart = false) { this.change(this.state(restart)); }

  // --- Artifacts domain ---
  watchArtifacts(change) { this.#artifactsChange = change; }
  #notifyArtifacts() { this.#artifactsChange({ view: this.artifacts, error: this.artifactsError, pending: this.#artifactsSlot.active && !this.#artifactsBackground }); }
  #cancelArtifacts() {
    if (this.#artifactsPoll !== null) this.clearTimer(this.#artifactsPoll);
    this.#artifactsPoll = null;
    this.#artifactsScanInFlight = false;
    this.#artifactsSlot.cancel();
  }
  #cancelArtifactPreviews() {
    for (const entry of this.#artifactPreviews) entry.cancel();
    this.#artifactPreviews.clear();
  }
  // Ends a read the page no longer waits for and says so, so that no listener keeps showing it as pending.
  #dropArtifacts() {
    const waiting = this.#artifactsSlot.active;
    this.#cancelArtifacts();
    this.#cancelArtifactPreviews();
    if (waiting) this.#notifyArtifacts();
  }
  #clearArtifacts() {
    this.#artifactsGeneration++;
    this.#cancelArtifacts(); this.#cancelArtifactPreviews(); this.#artifactsDecideSlot.cancel(undefined); this.#artifactsPurgeSlot.cancel(undefined);
    this.#artifactsVisible = false; this.#artifactsSearchFailedAt = null;
    this.artifacts = null; this.artifactsError = ""; this.#notifyArtifacts();
  }
  showArtifacts(show) {
    this.#artifactsVisible = show;
    if (!show) { this.#dropArtifacts(); return; }
    this.#artifactsSearchFailedAt = null;
    void this.refreshArtifacts();
  }
  // One read of the saved inventory for a search the user started outside the artifacts area.
  searchArtifacts() {
    if (this.artifacts || this.#artifactsSlot.active) return;
    if (this.#artifactsSearchFailedAt !== null) {
      const elapsed = this.monotonic() - this.#artifactsSearchFailedAt;
      if (elapsed >= 0 && elapsed < ARTIFACTS_SEARCH_COOLDOWN_MS) return;
    }
    void this.refreshArtifacts(false, false, true);
  }
  scanArtifacts(project = "") {
    return this.refreshArtifacts(true, false, false, typeof project === "string" ? project : "");
  }
  async refreshArtifacts(scan = false, background = false, search = false, project = "") {
    if (!this.active || !this.visible() || (!this.#artifactsVisible && !(search && !scan)) || this.#artifactsSlot.active) return;
    if (scan && (!this.artifacts?.canScan || this.artifacts.scan.state === "running" || this.#artifactsDecideSlot.active || this.#artifactsPurgeSlot.active)) return;
    this.#cancelArtifacts();
    const epoch = this.#epoch;
    const generation = ++this.#artifactsGeneration;
    this.#artifactsBackground = background;
    this.#artifactsScanInFlight = Boolean(scan);
    const hadError = Boolean(this.artifactsError);
    this.artifactsError = "";
    const { controller } = this.#artifactsSlot.open({
      setTimer: this.setTimer,
      timeout: 10000,
      onTimeout: ctrl => {
        if (epoch !== this.#epoch || generation !== this.#artifactsGeneration || !this.#artifactsSlot.isCurrent(ctrl)) return;
        if (search) this.#artifactsSearchFailedAt = this.monotonic();
        this.#cancelArtifacts();
        this.artifactsError = scan ? "Scan request timed out. Refresh to check its state." : "Loading the scan results timed out. Refresh to try again.";
        if (!scan && this.artifacts?.scan.state === "running") {
          this.artifactsError = background ? "Scan status timed out. Checking again." : "Loading the scan results timed out. Checking the scan status again.";
          this.#scheduleArtifactPoll();
        }
        this.#notifyArtifacts();
      }
    });
    const current = () => epoch === this.#epoch && generation === this.#artifactsGeneration && this.#artifactsSlot.isCurrent(controller);
    const trimmedProject = scan && typeof project === "string" ? project.trim() : "";
    const scanBody = trimmedProject ? JSON.stringify({ project: trimmedProject }) : "{}";
    if (!background) this.#notifyArtifacts();
    try {
      if (background && this.artifacts?.scan.state === "running") {
        const answer = await this.#requestStatusJSON("/api/v1/artifacts/scan-status", {
          method: "GET", signal: controller.signal, maxBytes: 4096
        });
        if (!current()) return;
        if (answer?.status === 401) { this.#cancelArtifacts(); this.#refused(); return; }
        const progress = answer?.data;
        if (answer?.status !== 200 || !["running", "idle", "failed"].includes(progress?.state)) throw new Error("invalid scan status");
        if (progress.state === "running" && progress.startedAt === this.artifacts.scan.startedAt) {
          this.#cancelArtifacts();
          if (hadError) this.#notifyArtifacts();
          this.#scheduleArtifactPoll();
          return;
        }
      }
      const response = await this.#fetch(scan ? "/api/v1/artifacts/scan" : "/api/v1/artifacts", {
        method: scan ? "POST" : "GET", ...(scan ? { body: scanBody } : {}), signal: controller.signal
      });
      if (!current()) return;
      if (response.status === 401) { this.#cancelArtifacts(); this.#refused(); return; }
      if (scan && response.status === 503) throw new RequestError("scan-unavailable");
      if (scan && response.status === 422) throw new RequestError("invalid-project");
      if (!response.ok && !(scan && response.status === 409)) throw new Error("request");
      const data = validateArtifacts(await this.#parseBody(response));
      if (!current()) return;
      this.artifacts = data;
      this.#artifactsSearchFailedAt = null;
    } catch (error) {
      if (!current()) return;
      if (search) this.#artifactsSearchFailedAt = this.monotonic();
      this.artifactsError = error?.code === "scan-unavailable"
        ? "AID refused the scan. Refresh the results, then check your scan folders in Settings."
        : error?.code === "invalid-project"
          ? "AID refused to scan this project, because it is outside your scan folders."
          : scan ? "Scan could not be confirmed. Refresh to check its state."
            : "The scan results could not be refreshed. Any results shown are the last ones received.";
    }
    if (!current()) return;
    this.#cancelArtifacts(); this.#notifyArtifacts();
    this.#scheduleArtifactPoll();
  }
  #scheduleArtifactPoll() {
    if (this.artifacts?.scan.state === "running" && this.#artifactsVisible && this.visible()) {
      this.#artifactsPoll = this.setTimer(() => { this.#artifactsPoll = null; void this.refreshArtifacts(false, true); }, 1500);
    }
  }
  async decideArtifacts(items) {
    const result = (outcome, extra = {}) => ({ outcome, status: 0, errorCode: null, view: null, ...extra });
    if (!this.active) return result("cancelled");
    if (this.#artifactsDecideSlot.active || this.#artifactsPurgeSlot.active) return result("busy", { errorCode: "busy" });
    if (this.artifacts?.scan.state === "running" || this.#artifactsScanInFlight) return result("conflict", { status: 409, errorCode: "scan-running" });
    if (!Array.isArray(items) || items.length === 0 || items.length > 200) return result("invalid", { status: 400, errorCode: "bad-request" });
    // Cancel any pre-existing inventory GET (never an in-flight scan POST) and bump generation so a delayed GET can never overwrite a confirmed decision.
    const hadPendingRead = this.#artifactsSlot.active && !this.#artifactsBackground;
    this.#artifactsGeneration++;
    this.#cancelArtifacts();
    if (hadPendingRead) this.#notifyArtifacts();
    const session = this.#session;
    let timedOut = false;
    const { controller, ended } = this.#artifactsDecideSlot.open({
      setTimer: this.setTimer,
      timeout: 15000,
      withEnded: true,
      onTimeout: (ctrl, resolveEnd) => {
        if (session !== this.#session || !this.#artifactsDecideSlot.isCurrent(ctrl)) return;
        timedOut = true;
        ctrl.abort();
        resolveEnd(null);
      }
    });
    const current = () => session === this.#session && this.#artifactsDecideSlot.isCurrent(controller);
    const payload = { schema: "aid.artifacts-decide/v1", decisions: items };
    const answer = await Promise.race([
      this.#requestStatusJSON("/api/v1/artifacts/decide", { method: "POST", body: payload, signal: controller.signal }),
      ended
    ]);
    if (answer === undefined || !current()) return result("cancelled");
    this.#artifactsDecideSlot.close(controller);
    if (answer === null) return result("network", { errorCode: timedOut ? "timeout" : "network" });
    if (answer.status === 401) { this.#refused(); return result("cancelled", { status: 401, errorCode: "unauthorized" }); }
    const errorCode = typeof answer.data?.error === "string" ? answer.data.error : null;
    if (answer.status === 200) {
      try {
        const data = validateArtifacts(answer.data);
        this.#artifactsGeneration++;
        this.#cancelArtifacts();
        this.artifacts = data;
        this.artifactsError = "";
        this.#notifyArtifacts();
        return result("saved", { status: 200, view: data });
      } catch {
        return result("invalid", { status: 200, errorCode: "invalid-response" });
      }
    }
    if (answer.status === 409) {
      const code = ["digest-mismatch", "scan-running", "state-locked", "undo-unavailable"].includes(errorCode) ? errorCode : "conflict";
      if (code === "scan-running" && this.#artifactsVisible && this.visible() && !this.#artifactsScanInFlight) {
        const hadPendingRead = this.#artifactsSlot.active && !this.#artifactsBackground;
        this.#artifactsGeneration++;
        this.#cancelArtifacts();
        if (hadPendingRead) this.#notifyArtifacts();
        void this.refreshArtifacts(false, true);
      }
      return result("conflict", { status: 409, errorCode: code });
    }
    if (answer.status === 422) return result("refused", { status: 422, errorCode: errorCode || "decision-not-allowed" });
    if (answer.status === 404) return result("not-found", { status: 404, errorCode: errorCode || "bundle-not-found" });
    if (answer.status === 400) return result("invalid", { status: 400, errorCode: errorCode || "bad-request" });
    if (answer.status === 503) {
      const code = errorCode === "decisions-partially-published" ? "decisions-partially-published" : "decisions-unavailable";
      if (code === "decisions-partially-published") {
        // Withdraw the superseded inventory immediately so stale purge counts and bundles disappear.
        this.#artifactsGeneration++;
        this.#cancelArtifacts();
        const prev = this.artifacts;
        this.artifacts = {
          schema: "aid.artifacts/v1",
          status: "unavailable",
          reason: code,
          inventory: null,
          canScan: Boolean(prev?.canScan),
          scan: prev?.scan ? { ...prev.scan } : { state: "idle", startedAt: null, finishedAt: null, error: null }
        };
        this.artifactsError = "";
        this.#notifyArtifacts();
      }
      return result("unavailable", { status: 503, errorCode: code });
    }
    return result("network", { status: answer.status, errorCode: errorCode || "unknown" });
  }
  async purgeArtifacts({ targets, confirm = false, overrideCooldown = false, cooldownChallenge = "" } = {}) {
    const result = (outcome, extra = {}) => ({ outcome, status: 0, errorCode: null, view: null, purge: null, ...extra });
    if (!this.active) return result("cancelled");
    if (this.#artifactsDecideSlot.active || this.#artifactsPurgeSlot.active) return result("busy", { errorCode: "busy" });
    if (this.artifacts?.scan.state === "running" || this.#artifactsScanInFlight) return result("conflict", { status: 409, errorCode: "scan-running" });
    if (confirm !== true || !Array.isArray(targets) || targets.length === 0 || targets.length > 100) {
      return result("invalid", { status: 400, errorCode: "bad-request" });
    }
    if (overrideCooldown === true && (typeof cooldownChallenge !== "string" || !cooldownChallenge)) {
      return result("invalid", { status: 400, errorCode: "cooldown-override-requires-prior-refusal" });
    }
    const hadPendingRead = this.#artifactsSlot.active && !this.#artifactsBackground;
    this.#artifactsGeneration++;
    this.#cancelArtifacts();
    if (hadPendingRead) this.#notifyArtifacts();
    const session = this.#session;
    let timedOut = false;
    const { controller, ended } = this.#artifactsPurgeSlot.open({
      setTimer: this.setTimer,
      timeout: 75000,
      withEnded: true,
      onTimeout: (ctrl, resolveEnd) => {
        if (session !== this.#session || !this.#artifactsPurgeSlot.isCurrent(ctrl)) return;
        timedOut = true;
        ctrl.abort();
        resolveEnd(null);
      }
    });
    const current = () => session === this.#session && this.#artifactsPurgeSlot.isCurrent(controller);
    const payload = {
      schema: "aid.artifacts-purge/v1",
      targets,
      confirm: true,
      ...(overrideCooldown === true ? { overrideCooldown: true, cooldownChallenge } : {})
    };
    const answer = await Promise.race([
      this.#requestStatusJSON("/api/v1/artifacts/purge", { method: "POST", body: payload, signal: controller.signal }),
      ended
    ]);
    if (answer === undefined || !current()) return result("cancelled");
    this.#artifactsPurgeSlot.close(controller);
    if (answer === null) return result("network", { errorCode: timedOut ? "timeout" : "network" });
    if (answer.status === 401) { this.#refused(); return result("cancelled", { status: 401, errorCode: "unauthorized" }); }
    const errorCode = typeof answer.data?.error === "string" ? answer.data.error : null;
    if (answer.status === 200) {
      try {
        const body = answer.data;
        if (!body || body.schema !== "aid.artifacts-purge-result/v1" || !Array.isArray(body.results) || typeof body.summary !== "string") {
          return result("invalid", { status: 200, errorCode: "invalid-response" });
        }
        const env = validateArtifacts(body.envelope);
        this.#artifactsGeneration++;
        this.#cancelArtifacts();
        this.artifacts = env;
        this.artifactsError = "";
        this.#notifyArtifacts();
        return result("purged", { status: 200, view: env, purge: body });
      } catch {
        return result("invalid", { status: 200, errorCode: "invalid-response" });
      }
    }
    if (answer.status === 409) {
      const code = ["scan-running", "state-locked"].includes(errorCode) ? errorCode : "conflict";
      if (code === "scan-running" && this.#artifactsVisible && this.visible() && !this.#artifactsScanInFlight) {
        const hadPending = this.#artifactsSlot.active && !this.#artifactsBackground;
        this.#artifactsGeneration++;
        this.#cancelArtifacts();
        if (hadPending) this.#notifyArtifacts();
        void this.refreshArtifacts(false, true);
      }
      return result("conflict", { status: 409, errorCode: code });
    }
    if (answer.status === 400) return result("invalid", { status: 400, errorCode: errorCode || "bad-request" });
    if (answer.status === 503) {
      const code = errorCode === "decisions-partially-published"
        ? "decisions-partially-published"
        : errorCode === "purge-receipt-exceeded-response-limit"
          ? "purge-receipt-exceeded-response-limit"
          : "purge-unavailable";
      let partialPurge = null;
      if (code === "decisions-partially-published" || code === "purge-receipt-exceeded-response-limit") {
        if (code === "decisions-partially-published" && answer.data && typeof answer.data.summary === "string" && Array.isArray(answer.data.results)) {
          partialPurge = answer.data;
        } else if (code === "purge-receipt-exceeded-response-limit") {
          const batchId = (typeof answer.data?.batchId === "string" && answer.data.batchId)
            || (typeof answer.headers?.get === "function" ? (answer.headers.get("X-AID-Purge-Batch-ID") || "") : "");
          const hasAnomalies = answer.data?.hasAnomalies === true;
          const defaultMsg = hasAnomalies
            ? "Some moved items could not be verified, and the result was too long to show. Check the Trash and purge-log.jsonl."
            : "The move to the Trash finished, but its result was too long to show. See purge-log.jsonl, then refresh.";
          const msg = (typeof answer.data?.message === "string" && answer.data.message) ? answer.data.message : defaultMsg;
          const summary = hasAnomalies
            ? (batchId
              ? `In batch ${batchId}, some moved items could not be verified, and the result was too long to show. Check the Trash and purge-log.jsonl, then rescan.`
              : "Some moved items could not be verified, and the result was too long to show. Check the Trash and purge-log.jsonl, then rescan.")
            : (batchId
              ? `Batch ${batchId} finished, but its result was too long to show. See purge-log.jsonl, then refresh.`
              : "The move to the Trash finished, but its result was too long to show. See purge-log.jsonl, then refresh.");
          partialPurge = {
            schema: "aid.artifacts-purge-result/v1",
            error: code,
            batchId,
            hasAnomalies,
            summary,
            movedCount: 0,
            partialCount: 0,
            movedFiles: 0,
            movedBytes: 0,
            results: hasAnomalies
              ? [{
                id: batchId || "purge-batch",
                path: batchId ? `Batch ${batchId}` : "The batch",
                outcome: "refused",
                errorCode: "post-move-identity-mismatch",
                message: msg,
                anomalyDestinations: []
              }]
              : []
          };
        }
        this.#artifactsGeneration++;
        this.#cancelArtifacts();
        const prev = this.artifacts;
        this.artifacts = {
          schema: "aid.artifacts/v1",
          status: "unavailable",
          reason: code,
          inventory: null,
          canScan: Boolean(prev?.canScan),
          scan: prev?.scan ? { ...prev.scan } : { state: "idle", startedAt: null, finishedAt: null, error: null }
        };
        this.artifactsError = "";
        this.#notifyArtifacts();
      }
      return result("unavailable", { status: 503, errorCode: code, purge: partialPurge });
    }
    return result("network", { status: answer.status, errorCode: errorCode || "unknown" });
  }
  async fetchArtifactBundleMembers(bundleID, { offset = 0, limit = 1000, signal } = {}) {
    const empty = (status = 0, errorCode = "cancelled") => ({ ok: false, status, errorCode, data: null });
    if (typeof bundleID !== "string" || !/^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/.test(bundleID)) return empty(400, "invalid-bundle-id");
    if (!Number.isSafeInteger(offset) || offset < 0) return empty(400, "bad-request");
    if (!Number.isSafeInteger(limit) || limit < 1 || limit > 5000) return empty(400, "bad-request");
    if (!this.active || signal?.aborted) return empty(0, "cancelled");
    const session = this.#session, epoch = this.#epoch, request = new AbortController();
    let timedOut = false, cancelled = false;
    const cancel = () => { cancelled = true; request.abort(); };
    signal?.addEventListener("abort", cancel, { once: true });
    const entry = { cancel };
    this.#artifactPreviews.add(entry);
    const timer = this.setTimer(() => { timedOut = true; request.abort(); }, 10000);
    const inactive = () => session !== this.#session || !this.active || cancelled || epoch !== this.#epoch;
    try {
      const params = [];
      if (offset > 0) params.push(`offset=${offset}`);
      if (limit !== 1000) params.push(`limit=${limit}`);
      const query = params.length ? `?${params.join("&")}` : "";
      const path = `/api/v1/artifacts/bundles/${encodeURIComponent(bundleID)}/members${query}`;
      const response = await this.#fetch(path, { signal: request.signal });
      if (inactive()) return empty(0, "cancelled");
      if (response.status === 401) { this.#refused(); return empty(401, "unauthorized"); }
      if (!response.ok) {
        let errorCode = response.status === 404 ? "bundle-not-found" : "artifacts-unavailable";
        try {
          const parsed = await this.#parseBody(response, { maxBytes: 4096 });
          if (typeof parsed?.error === "string") errorCode = parsed.error;
        } catch { /* Keep status-derived code. */ }
        if (inactive()) return empty(0, "cancelled");
        return empty(response.status, errorCode);
      }
      const parsed = await this.#parseBody(response, { maxBytes: 8 * 1024 * 1024 });
      if (inactive()) return empty(0, "cancelled");
      if (
        !parsed ||
        parsed.__oversize ||
        parsed.schema !== "aid.artifact-bundle-members/v1" ||
        parsed.bundle_id !== bundleID ||
        typeof parsed.metadata_digest !== "string" ||
        !Number.isSafeInteger(parsed.members_total) ||
        parsed.members_total < 0 ||
        typeof parsed.has_more !== "boolean" ||
        !Array.isArray(parsed.members)
      ) {
        return empty(200, "invalid-response");
      }
      if (parsed.has_more && (!Number.isSafeInteger(parsed.next_offset) || parsed.next_offset <= offset)) {
        return empty(200, "invalid-response");
      }
      return { ok: true, status: 200, errorCode: null, data: parsed };
    } catch {
      return empty(0, timedOut ? "timeout" : (cancelled || signal?.aborted || inactive()) ? "cancelled" : "network");
    } finally {
      this.clearTimer(timer);
      this.#artifactPreviews.delete(entry);
      signal?.removeEventListener("abort", cancel);
    }
  }
  async fetchArtifactPreview(bundleID, memberIndex, mode, { signal } = {}) {
    const empty = (status = 0, errorCode = "cancelled") => ({ ok: false, status, errorCode, blob: null, contentType: "", text: null });
    if (typeof bundleID !== "string" || !/^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/.test(bundleID)) return empty(400, "invalid-bundle-id");
    if (!Number.isSafeInteger(memberIndex) || memberIndex < 0) return empty(400, "invalid-member-index");
    if (!["thumb", "image", "text"].includes(mode)) return empty(400, "invalid-mode");
    if (!this.active || !this.visible() || !this.#artifactsVisible || signal?.aborted) return empty(0, "cancelled");
    const session = this.#session, epoch = this.#epoch, request = new AbortController();
    let timedOut = false, cancelled = false;
    const cancel = () => { cancelled = true; request.abort(); };
    signal?.addEventListener("abort", cancel, { once: true });
    const entry = { cancel };
    this.#artifactPreviews.add(entry);
    const timer = this.setTimer(() => { timedOut = true; request.abort(); }, 10000);
    const inactive = () => session !== this.#session || !this.active || cancelled || epoch !== this.#epoch || !this.visible() || !this.#artifactsVisible;
    try {
      const path = `/api/v1/artifacts/preview/${encodeURIComponent(bundleID)}/${memberIndex}?mode=${mode}`;
      const response = await this.#fetch(path, { signal: request.signal });
      if (inactive()) return empty(0, "cancelled");
      if (response.status === 401) { this.#refused(); return empty(401, "unauthorized"); }
      const contentType = (response.headers?.get?.("Content-Type") ?? "").split(";")[0].trim().toLowerCase();
      if (!response.ok) {
        let errorCode = response.status === 415 ? "preview-unsupported" : response.status === 413 ? "preview-too-large" : response.status === 409 ? "preview-changed" : "preview-not-found";
        try {
          const parsed = await this.#parseBody(response, { maxBytes: 4096 });
          if (typeof parsed?.error === "string") errorCode = parsed.error;
        } catch { /* Keep status-derived code. */ }
        if (inactive()) return empty(0, "cancelled");
        return empty(response.status, errorCode);
      }
      if (mode === "text") {
        const parsed = await this.#parseBody(response, { maxBytes: 32 * 1024 });
        if (inactive()) return empty(0, "cancelled");
        if (!parsed || parsed.__oversize || parsed.schema !== "aid.artifact-preview-text/v1" || !Array.isArray(parsed.lines) || typeof parsed.truncated !== "boolean") {
          return empty(200, "preview-invalid");
        }
        return { ok: true, status: 200, errorCode: null, blob: null, contentType: contentType || "application/json", text: parsed };
      }
      const allowedTypes = ["image/png", "image/jpeg", "image/gif"];
      const byteLimit = 4 * 1024 * 1024;
      const contentLength = Number(response.headers?.get?.("Content-Length") ?? 0);
      if (!allowedTypes.includes(contentType) || (Number.isFinite(contentLength) && contentLength > byteLimit)) {
        return empty(response.status, "preview-unsupported");
      }
      const rawBytes = await response.arrayBuffer();
      if (inactive()) return empty(0, "cancelled");
      if (rawBytes.byteLength === 0 || rawBytes.byteLength > byteLimit) return empty(response.status, "preview-too-large");
      return { ok: true, status: 200, errorCode: null, blob: new Blob([rawBytes], { type: contentType }), contentType, text: null };
    } catch {
      return empty(0, timedOut ? "timeout" : (cancelled || signal?.aborted || inactive()) ? "cancelled" : "network");
    } finally {
      this.clearTimer(timer);
      this.#artifactPreviews.delete(entry);
      signal?.removeEventListener("abort", cancel);
    }
  }

  // --- Work, Setup, Preferences and Local Controls domain ---
  #cancelWorkRefresh() {
    this.#workProvider = null;
    this.#workRefreshSlot.cancel();
  }
  #cancelWorkCovers() {
    for (const entry of this.#workCovers) entry.cancel();
    this.#workCovers.clear();
  }
  #clearWork() {
    for (const request of this.#setupRequests) request.abort();
    this.#setupRequests.clear();
    this.#setupWrite = false;
    this.#setupEditable = { setup: false, organization: false };
    this.#setupExternalDirectory = null;
    this.#setupCandidates.clear(); this.#setupIdentity = this.#setupRuntimeIdentity = null;
    this.#cancelWorkRefresh();
    this.#workSlot.cancel();
    this.#localSlot.cancel();
    this.#coversSlot.cancel();
    this.#localActionSlot.cancel();
    this.#coversActionSlot.cancel();
    this.#preferencesSlot.cancel();
    this.#preferencesWriteSlot.cancel(undefined);
    this.#preferencesEditable = false;
    this.#servicesSettingsSlot.cancel();
    this.#servicesSettingsWriteSlot.cancel(undefined);
    this.#servicesSettingsWriteDone = null;
    this.#servicesSettingsReadSeq++;
    this.#servicesSettingsEditable = false;
    this.#artifactsConfigSlot.cancel();
    this.#artifactsConfigWriteSlot.cancel(undefined);
    this.#artifactsConfigWriteDone = null;
    this.#artifactsConfigReadSeq++;
    this.#artifactsConfigEditable = false;
    this.#workVisible = false;
    this.#cancelWorkCovers();
  }
  // The Work area is shown or left. Leaving ends a read in flight. A save of the preferences that was sent goes on.
  showWork(show) {
    this.#workVisible = show;
    if (!show) {
      this.#cancelWorkRefresh();
      this.#workSlot.cancel();
      this.#localSlot.cancel();
      this.#coversSlot.cancel();
      this.#preferencesSlot.cancel();
      this.#cancelWorkCovers();
    }
  }

  // Fixed setup/organization routes only. Answers and drafts live in the Work
  // host, never in browser storage. A logout ends even a fetcher that ignores abort.
  async #privateWork(path, body, validate, member, { limit = 3 * 1024 * 1024, timeout = 10000, signal = null } = {}) {
    if (!this.active) return null;
    const session = this.#session, request = new AbortController();
    this.#setupRequests.add(request);
    let expired = false;
    const aborted = new Promise(resolve => request.signal.addEventListener("abort", () => resolve(null), { once: true }));
    const timer = this.setTimer(() => { expired = true; request.abort(); }, timeout);
    const cancel = () => request.abort();
    if (signal?.aborted) cancel(); else signal?.addEventListener("abort", cancel, { once: true });
    const sending = this.#requestStatusJSON(path, { method: body === undefined ? "GET" : "POST", body, signal: request.signal, maxBytes: limit, byteLength: true });
    const answer = await Promise.race([sending, aborted]);
    this.clearTimer(timer);
    signal?.removeEventListener("abort", cancel);
    this.#setupRequests.delete(request);
    if (session !== this.#session || !this.active) return null;
    if (answer?.status === 401) { this.#refused(); return null; }
    if (answer?.status === 200) {
      try {
        const envelope = validate(answer.data);
        if (member) this.#setupEditable[member] = editable(envelope);
        if (member === "setup") {
          this.#setupExternalDirectory = envelope.setup?.provider.applied.mode === "external" ? envelope.setup.provider.applied.catalogueDirectory : null;
          const identity = JSON.stringify([envelope.setup?.workspace.root, envelope.setup?.provider]);
          if (identity !== this.#setupIdentity) this.#setupCandidates.clear();
          this.#setupIdentity = identity;
        }
        return { outcome: "saved", envelope };
      } catch { /* A malformed success confirms nothing. */ }
    }
    if (member) this.#setupEditable[member] = false;
    return { outcome: body === undefined ? "unread" : setupOutcome(answer?.status, answer?.data?.error), code: answer?.data?.error ?? (expired ? "timeout" : "network") };
  }
  async readSetup() {
    const result = await this.#privateWork("/api/v1/setup", undefined, validateSetup, "setup");
    return result?.envelope ?? (result ? { problem: "unread" } : null);
  }
  async readWorkOrganization() {
    const result = await this.#privateWork("/api/v1/work/organization", undefined, validateOrganization, "organization");
    return result?.envelope ?? (result ? { problem: "unread" } : null);
  }
  async readSetupRuntime() {
    const result = await this.#privateWork("/api/v1/setup/runtime", undefined, validateRuntime, null, { limit: 8192, timeout: 2000 });
    if (!result) return null;
    const identity = JSON.stringify(result.envelope ?? null);
    if (identity !== this.#setupRuntimeIdentity) this.#setupCandidates.clear();
    this.#setupRuntimeIdentity = identity;
    return result.envelope ?? { problem: "unread" };
  }
  // Counts the Git repositories below one suggested folder. It is a read beside
  // the setup operations, so it never holds one up; null means it was cancelled.
  async surveySuggestion(path, { signal } = {}) {
    if (signal?.aborted) return null;
    const result = await this.#privateWork("/api/v1/setup/root/survey", { path }, value => validateSurvey(value, path), null, { limit: 8192, timeout: 5000, signal });
    if (!result || signal?.aborted) return null;
    return result.outcome === "saved" ? result.envelope : { problem: result.code === "survey-busy" ? "busy" : "unread" };
  }
  async setupOperation(operation, body) {
    const spec = SETUP_OPERATIONS[operation];
    if (!spec || !exact(body, spec[2])) return { outcome: "refused" };
    if (!this.active) return { outcome: "cancelled" };
    if (this.#setupWrite) return { outcome: "busy" };
    if (spec[1] && !this.#setupEditable[spec[1]]) return { outcome: "unavailable" };
    if (operation === "stageExternal" && (body.mode !== "external" || !this.#setupExternalDirectory || body.catalogueDirectory !== this.#setupExternalDirectory)) return { outcome: "refused" };
    if (operation === "stageProvider" && (!["none", "external", "bundled"].includes(body.mode) || (body.mode === "external" ? typeof body.catalogueDirectory !== "string" || !body.catalogueDirectory : body.catalogueDirectory !== null))) return { outcome: "refused" };
    if (["listDirectory", "resolveDirectory", "searchDirectory", "registerCheckouts", "removeRoot", "addExplicitFolder", "removeExplicitFolder"].includes(operation) && !id(body.rootId, "rt")) return { outcome: "refused" };
    if (operation === "listDirectory" && (!(body.parent === null || id(body.parent, "cd")) || !(body.cursor === null || typeof body.cursor === "string" && body.cursor.length > 0))) return { outcome: "refused" };
    if (["resolveDirectory", "addExplicitFolder", "removeExplicitFolder"].includes(operation) && !validRelativePath(body.relativePath)) return { outcome: "refused" };
    if (operation === "searchDirectory" && typeof body.query !== "string") return { outcome: "refused" };
    if (operation === "registerCheckouts" && (!Array.isArray(body.candidateIds) || !body.candidateIds.length || body.candidateIds.length > 256 || new Set(body.candidateIds).size !== body.candidateIds.length || body.candidateIds.some(v => !id(v, "cd") || this.#setupCandidates.get(v)?.rootId !== body.rootId))) return { outcome: "refused" };
    this.#setupWrite = true;
    const session = this.#session;
    const identity = this.#setupIdentity, proofIdentity = this.#setupRuntimeIdentity, candidates = [...this.#setupCandidates.values()];
    const result = await this.#privateWork(spec[0], body, value => validateOperationAnswer(operation, value), spec[1]);
    if (session === this.#session) this.#setupWrite = false;
    if (!result) return { outcome: "cancelled" };
    if (result.outcome === "saved" && (!confirmsOperation(operation, body, result.envelope, candidates) || !spec[1] && operation !== "validateRoot" && (identity !== this.#setupIdentity || proofIdentity !== this.#setupRuntimeIdentity))) {
      if (spec[1]) this.#setupEditable[spec[1]] = false;
      return { outcome: "unknown" };
    }
    if (result.outcome === "saved" && ["listDirectory", "resolveDirectory"].includes(operation)) {
      for (const entry of operation === "listDirectory" ? result.envelope.entries : [result.envelope]) {
        this.#setupCandidates.set(entry.candidateId, { ...entry, rootId: body.rootId });
      }
      while (this.#setupCandidates.size > 16384) this.#setupCandidates.delete(this.#setupCandidates.keys().next().value);
    }
    return result;
  }

  async readWorkPreferences({ timeout = 4000 } = {}) {
    if (!this.active || !this.visible() || !this.#workVisible || this.#preferencesSlot.active || this.#preferencesWriteSlot.active) return null;
    const epoch = this.#epoch;
    let timedOut = false;
    const { controller } = this.#preferencesSlot.open({
      setTimer: this.setTimer,
      timeout: Math.min(4000, timeout),
      onTimeout: ctrl => { if (epoch === this.#epoch && this.#preferencesSlot.isCurrent(ctrl)) { timedOut = true; ctrl.abort(); } }
    });
    const current = () => epoch === this.#epoch && this.#preferencesSlot.isCurrent(controller);
    try {
      const response = await this.#fetch("/api/v1/work/preferences", { signal: controller.signal });
      if (!current()) return null;
      if (response.status === 401) { this.#preferencesSlot.close(controller); this.#refused(); return null; }
      if (!response.ok) throw new RequestError("http");
      const parsed = await this.#parseBody(response, { maxBytes: PREFERENCES_LIMIT, onTooLarge: () => new WorkDataError("invalid") });
      if (!current()) return null;
      const envelope = validatePreferencesEnvelope(parsed);
      this.#preferencesSlot.close(controller);
      this.#preferencesEditable = envelope.available && envelope.reason === null;
      return envelope;
    } catch (error) {
      if (!current()) return null;
      this.#preferencesSlot.close(controller);
      // A read that failed confirms nothing: no save rests on what was read before it.
      this.#preferencesEditable = false;
      return { problem: timedOut ? "timeout" : error instanceof WorkDataError ? (error.code === "schema" ? "schema" : "data") : error instanceof SyntaxError ? "data" : "network" };
    }
  }
  async saveWorkPreferences({ ifRevision, preferences } = {}, { timeout = 4000 } = {}) {
    const result = (outcome, more = {}) => ({ outcome, ...more });
    if (!this.active) return result("cancelled");
    if (this.#preferencesWriteSlot.active) return result("busy");
    if (!this.#preferencesEditable) return result("unavailable");
    const session = this.#session;
    // A read sent before this save would answer with the state the save replaces.
    this.#preferencesSlot.cancel();
    const { controller, ended } = this.#preferencesWriteSlot.open({
      setTimer: this.setTimer,
      timeout: Math.min(4000, timeout),
      withEnded: true,
      onTimeout: (ctrl, resolveEnd) => {
        if (session !== this.#session || !this.#preferencesWriteSlot.isCurrent(ctrl)) return;
        ctrl.abort();
        resolveEnd(null);
      }
    });
    const current = () => session === this.#session && this.#preferencesWriteSlot.isCurrent(controller);
    const answer = await Promise.race([this.#requestStatusJSON("/api/v1/work/preferences/save", { body: { ifRevision, preferences }, signal: controller.signal }), ended]);
    // undefined is the session's end; a late answer of an ended save is ignored as well.
    if (answer === undefined || !current()) return result("cancelled");
    this.#preferencesWriteSlot.close(controller);
    if (answer === null) return result("unknown");
    if (answer.status === 401) { this.#refused(); return result("cancelled"); }
    if (answer.status !== 200) return result(preferencesSaveOutcome(answer.status, answer.data?.error));
    let envelope = null;
    try { envelope = validatePreferencesEnvelope(answer.data); } catch { /* Not the accepted answer: the outcome stays unknown. */ }
    if (envelope === null || !envelope.available || envelope.reason !== null || !samePreferences(envelope.preferences, preferences)) return result("unknown");
    return result("saved", { envelope });
  }

  async readServicesSettings({ timeout = 4000 } = {}) {
    if (!this.active) return null;
    const session = this.#session;
    const seq = ++this.#servicesSettingsReadSeq;
    // Cancel any superseded read from a previous drawer open.
    this.#servicesSettingsSlot.cancel();
    // If a save is still in flight, wait for it to settle before reading fresh state.
    if (this.#servicesSettingsWriteDone) {
      await this.#servicesSettingsWriteDone;
      if (!this.active || session !== this.#session || seq !== this.#servicesSettingsReadSeq) return null;
    }
    const epoch = this.#epoch;
    let timedOut = false;
    const { controller } = this.#servicesSettingsSlot.open({
      setTimer: this.setTimer,
      timeout: Math.min(4000, timeout),
      onTimeout: ctrl => { if (epoch === this.#epoch && this.#servicesSettingsSlot.isCurrent(ctrl)) { timedOut = true; ctrl.abort(); } }
    });
    const current = () => epoch === this.#epoch && seq === this.#servicesSettingsReadSeq && this.#servicesSettingsSlot.isCurrent(controller);
    try {
      const response = await this.#fetch("/api/v1/services/settings", { signal: controller.signal });
      if (!current()) return null;
      if (response.status === 401) { this.#servicesSettingsSlot.close(controller); this.#refused(); return null; }
      if (!response.ok) throw new RequestError("http");
      const parsed = await this.#parseBody(response, { maxBytes: SERVICES_SETTINGS_LIMIT, onTooLarge: () => new ServicesSettingsDataError("invalid") });
      if (!current()) return null;
      const envelope = validateServicesSettingsEnvelope(parsed);
      this.#servicesSettingsSlot.close(controller);
      this.#servicesSettingsEditable = envelope.available && envelope.reason === null;
      return envelope;
    } catch (error) {
      if (!current()) return null;
      this.#servicesSettingsSlot.close(controller);
      this.#servicesSettingsEditable = false;
      return { problem: timedOut ? "timeout" : error instanceof ServicesSettingsDataError ? (error.code === "schema" ? "schema" : "data") : error instanceof SyntaxError ? "data" : "network" };
    }
  }
  async saveServicesSettings({ ifRevision, settings } = {}, { timeout = 4000 } = {}) {
    const result = (outcome, more = {}) => ({ outcome, ...more });
    if (!this.active) return result("cancelled");
    if (this.#servicesSettingsWriteSlot.active) return result("busy");
    if (!this.#servicesSettingsEditable) return result("unavailable");
    const session = this.#session;
    this.#servicesSettingsReadSeq++;
    this.#servicesSettingsSlot.cancel();
    let resolveWriteDone;
    const writeDone = new Promise(resolve => { resolveWriteDone = resolve; });
    this.#servicesSettingsWriteDone = writeDone;
    const finishWrite = () => {
      if (this.#servicesSettingsWriteDone === writeDone) this.#servicesSettingsWriteDone = null;
      resolveWriteDone();
    };
    const { controller, ended } = this.#servicesSettingsWriteSlot.open({
      setTimer: this.setTimer,
      timeout: Math.min(4000, timeout),
      withEnded: true,
      onTimeout: (ctrl, resolveEnd) => {
        if (session !== this.#session || !this.#servicesSettingsWriteSlot.isCurrent(ctrl)) return;
        ctrl.abort();
        resolveEnd(null);
      }
    });
    const current = () => session === this.#session && this.#servicesSettingsWriteSlot.isCurrent(controller);
    try {
      const answer = await Promise.race([this.#requestStatusJSON("/api/v1/services/settings/save", { body: { ifRevision, settings }, signal: controller.signal }), ended]);
      if (answer === undefined || !current()) return result("cancelled");
      this.#servicesSettingsWriteSlot.close(controller);
      if (answer === null) return result("unknown");
      if (answer.status === 401) { this.#refused(); return result("cancelled"); }
      if (answer.status !== 200) return result(servicesSettingsSaveOutcome(answer.status, answer.data?.error));
      let envelope = null;
      try { envelope = validateServicesSettingsEnvelope(answer.data); } catch { /* Invalid envelope keeps outcome unknown. */ }
      if (envelope === null || !envelope.available || envelope.reason !== null || !sameServicesSettings(envelope.settings, settings)) return result("unknown");
      this.refreshSnapshot();
      return result("saved", { envelope });
    } finally {
      finishWrite();
    }
  }
  refreshSnapshot() {
    if (!this.active || this.busy || !this.visible()) return;
    this.#stopPoll();
    void this.#load(false);
  }
  async readArtifactsConfig({ timeout = 4000 } = {}) {
    if (!this.active) return null;
    const session = this.#session;
    const seq = ++this.#artifactsConfigReadSeq;
    this.#artifactsConfigSlot.cancel();
    if (this.#artifactsConfigWriteDone) {
      await this.#artifactsConfigWriteDone;
      if (!this.active || session !== this.#session || seq !== this.#artifactsConfigReadSeq) return null;
    }
    const epoch = this.#epoch;
    let timedOut = false;
    const { controller } = this.#artifactsConfigSlot.open({
      setTimer: this.setTimer,
      timeout: Math.min(4000, timeout),
      onTimeout: ctrl => { if (epoch === this.#epoch && this.#artifactsConfigSlot.isCurrent(ctrl)) { timedOut = true; ctrl.abort(); } }
    });
    const current = () => epoch === this.#epoch && seq === this.#artifactsConfigReadSeq && this.#artifactsConfigSlot.isCurrent(controller);
    try {
      const response = await this.#fetch("/api/v1/artifacts/config", { signal: controller.signal });
      if (!current()) return null;
      if (response.status === 401) { this.#artifactsConfigSlot.close(controller); this.#refused(); return null; }
      if (!response.ok) throw new RequestError("http");
      const parsed = await this.#parseBody(response, { maxBytes: ARTIFACTS_CONFIG_LIMIT, onTooLarge: () => new ArtifactsConfigDataError("invalid") });
      if (!current()) return null;
      const envelope = validateArtifactsConfigEnvelope(parsed);
      this.#artifactsConfigSlot.close(controller);
      this.#artifactsConfigEditable = envelope.available && envelope.writable;
      return envelope;
    } catch (error) {
      if (!current()) return null;
      this.#artifactsConfigSlot.close(controller);
      this.#artifactsConfigEditable = false;
      return { problem: timedOut ? "timeout" : error instanceof ArtifactsConfigDataError ? (error.code === "schema" ? "schema" : "data") : error instanceof SyntaxError ? "data" : "network" };
    }
  }
  async saveArtifactsConfig({ ifRevision, config } = {}, { timeout = 4000 } = {}) {
    const result = (outcome, more = {}) => ({ outcome, ...more });
    if (!this.active) return result("cancelled");
    if (this.#artifactsConfigWriteSlot.active) return result("busy");
    if (!this.#artifactsConfigEditable) return result("unavailable");
    const session = this.#session;
    this.#artifactsConfigReadSeq++;
    this.#artifactsConfigSlot.cancel();
    let resolveWriteDone;
    const writeDone = new Promise(resolve => { resolveWriteDone = resolve; });
    this.#artifactsConfigWriteDone = writeDone;
    const finishWrite = () => {
      if (this.#artifactsConfigWriteDone === writeDone) this.#artifactsConfigWriteDone = null;
      resolveWriteDone();
    };
    const { controller, ended } = this.#artifactsConfigWriteSlot.open({
      setTimer: this.setTimer,
      timeout: Math.min(4000, timeout),
      withEnded: true,
      onTimeout: (ctrl, resolveEnd) => {
        if (session !== this.#session || !this.#artifactsConfigWriteSlot.isCurrent(ctrl)) return;
        ctrl.abort();
        resolveEnd(null);
      }
    });
    const current = () => session === this.#session && this.#artifactsConfigWriteSlot.isCurrent(controller);
    try {
      const answer = await Promise.race([this.#requestStatusJSON("/api/v1/artifacts/config/save", { body: { ifRevision, config }, signal: controller.signal }), ended]);
      if (answer === undefined || !current()) return result("cancelled");
      this.#artifactsConfigWriteSlot.close(controller);
      if (answer === null) return result("unknown");
      if (answer.status === 401) { this.#refused(); return result("cancelled"); }
      if (answer.status !== 200) return result(artifactsConfigSaveOutcome(answer.status, answer.data?.error));
      let envelope = null;
      try { envelope = validateArtifactsConfigEnvelope(answer.data); } catch { /* Invalid envelope keeps outcome unknown. */ }
      if (envelope === null || !envelope.available) return result("unknown");
      if (!this.#artifactsScanInFlight) {
        this.#cancelArtifacts();
        // Saving resolves this blocker even if the next inventory read fails.
        if (this.artifacts?.scanBlocker === "config-missing") {
          this.artifacts = { ...this.artifacts, scanBlocker: undefined };
        }
        if (this.#artifactsVisible && this.visible()) await this.refreshArtifacts();
        else this.#notifyArtifacts();
      }
      return result("saved", { envelope });
    } finally {
      finishWrite();
    }
  }

  // A bounded body as a validated status envelope. Throws for anything else.
  async #controlsOf(response) {
    const parsed = await this.#parseBody(response, { maxBytes: CONTROLS_LIMIT, onTooLarge: () => new ControlsDataError("invalid") });
    return validateControls(parsed);
  }
  async readLocal() {
    if (!this.active || !this.visible() || !this.#workVisible) return null;
    this.#localSlot.cancel();
    const epoch = this.#epoch;
    let timedOut = false;
    const { controller } = this.#localSlot.open({
      setTimer: this.setTimer,
      timeout: 5000,
      onTimeout: ctrl => { if (epoch === this.#epoch && this.#localSlot.isCurrent(ctrl)) { timedOut = true; ctrl.abort(); } }
    });
    const current = () => epoch === this.#epoch && this.#localSlot.isCurrent(controller);
    try {
      const response = await this.#fetch(CONTROLS_PATH, { signal: controller.signal });
      if (!current()) return null;
      if (response.status === 401) { this.#localSlot.close(controller); this.#refused(); return null; }
      if (!response.ok) throw new RequestError("http");
      const envelope = await this.#controlsOf(response);
      if (!current()) return null;
      this.#localSlot.close(controller);
      return envelope;
    } catch (error) {
      if (!current()) return null;
      this.#localSlot.close(controller);
      return { problem: timedOut ? "timeout" : error instanceof ControlsDataError ? (error.code === "schema" ? "schema" : "data") : error instanceof SyntaxError ? "data" : "network" };
    }
  }
  async actLocal(request) {
    const result = (outcome, controls = null) => ({ outcome, controls });
    if (!this.active || !this.visible() || !this.#workVisible) return result("cancelled");
    if (this.#localActionSlot.active) return result("busy");
    let body;
    try { body = controlAction(request ?? {}); } catch { return result("refused"); }
    const session = this.#session;
    // A read sent before this action would answer with the state the action replaces.
    this.#localSlot.cancel();
    const { controller } = this.#localActionSlot.open({
      setTimer: this.setTimer,
      timeout: 15000,
      onTimeout: ctrl => { if (session === this.#session && this.#localActionSlot.isCurrent(ctrl)) ctrl.abort(); }
    });
    const current = () => session === this.#session && this.#localActionSlot.isCurrent(controller);
    let response = null, controls = null;
    try {
      response = await this.#fetch(CONTROLS_PATH, { method: "POST", body, signal: controller.signal });
      if (current() && [200, 409, 503].includes(response.status)) {
        // Error bodies are read for the envelope only, never rendered.
        try { controls = await this.#controlsOf(response); } catch { /* Not the contract: the outcome stands without a state. */ }
      }
    } catch { response = null; }
    if (!current()) return result("cancelled");
    this.#localActionSlot.close(controller);
    if (response === null) return result("unknown");
    if (response.status === 401) { this.#refused(); return result("cancelled"); }
    if (response.status === 200) return controls ? result("accepted", controls) : result("unknown");
    if (response.status === 409) return result("conflict", controls);
    if (response.status === 503) return result("unavailable", controls);
    return [400, 404, 413, 415].includes(response.status) ? result("refused") : result("unknown");
  }

  async readWork({ timeout = 10000, signal } = {}) {
    if (!this.active || !this.visible() || !this.#workVisible || this.#workSlot.active || signal?.aborted) return null;
    const epoch = this.#epoch;
    let timedOut = false;
    this.#workProvider = null;
    const { controller } = this.#workSlot.open({
      setTimer: this.setTimer,
      timeout: Math.max(1, Math.min(10000, timeout)),
      signal,
      onTimeout: ctrl => { if (epoch === this.#epoch && this.#workSlot.isCurrent(ctrl)) { timedOut = true; ctrl.abort(); } }
    });
    const current = () => epoch === this.#epoch && this.#workSlot.isCurrent(controller);
    const aborted = new Promise(resolve => controller.signal.addEventListener("abort", () => resolve(null), { once: true }));
    try {
      const sending = (async () => {
        const response = await this.#fetch("/api/v1/work", { signal: controller.signal });
        if (response.status === 401) throw new RequestError("unauthorized");
        if (!response.ok) throw new RequestError("http");
        const parsed = await this.#parseBody(response, { maxBytes: DIRECTORY_LIMIT + PRESENTATION_LIMIT + 4096, onTooLarge: () => new WorkDataError("too-large") });
        return validateWork(parsed);
      })();
      const envelope = await Promise.race([sending, aborted]);
      if (!current()) return null;
      this.#workSlot.close(controller);
      if (!envelope) return timedOut ? { problem: "timeout" } : null;
      this.#workProvider = envelope.provider ? { ...envelope.provider } : null;
      const provider = envelope.provider ? { provider: envelope.provider, ...(envelope.status !== "ok" ? { reason: envelope.reason } : {}) } : {};
      return envelope.status === "ok" ? { directory: envelope.directory, connection: envelope.connection, sourceContext: envelope.sourceContext, ...(envelope.presentation ? { presentation: envelope.presentation } : {}), ...provider }
        : { problem: envelope.status, sourceContext: envelope.sourceContext, ...(envelope.presentation ? { presentation: envelope.presentation } : {}), ...provider };
    } catch (error) {
      if (!current()) return null;
      this.#workSlot.close(controller);
      if (error?.code === "unauthorized") { this.#refused(); return null; }
      const data = error instanceof WorkDataError ? (["schema", "too-large"].includes(error.code) ? error.code : "data") : error instanceof SyntaxError ? "data" : "network";
      return { problem: timedOut ? "timeout" : data };
    }
  }
  async refreshWork({ signal } = {}) {
    if (!this.active || !this.visible() || !this.#workVisible || signal?.aborted) return { outcome: "cancelled" };
    if (this.#workRefreshSlot.active) return { outcome: "busy" };
    if (this.#workProvider?.mode !== "bundled" || !this.#workProvider.refreshAvailable || this.#workSlot.active) return { outcome: "unavailable" };
    const epoch = this.#epoch;
    let timedOut = false;
    this.#workProvider = null;
    const { controller } = this.#workRefreshSlot.open({
      setTimer: this.setTimer,
      timeout: 4000,
      signal,
      onTimeout: ctrl => { timedOut = true; ctrl.abort(); }
    });
    const current = () => epoch === this.#epoch && this.#workRefreshSlot.isCurrent(controller);
    const aborted = new Promise(resolve => controller.signal.addEventListener("abort", () => resolve(null), { once: true }));
    try {
      const sending = (async () => {
        const response = await this.#fetch("/api/v1/work/refresh", { method: "POST", body: "{}", signal: controller.signal });
        if (response.status === 401) return { status: 401 };
        const parsed = await this.#parseBody(response, { maxBytes: 4096 });
        if (parsed?.__oversize) return null;
        return { status: response.status, data: parsed };
      })();
      const answer = await Promise.race([sending, aborted]);
      if (!current()) return { outcome: "cancelled" };
      if (answer?.status === 401) { this.#refused(); return { outcome: "cancelled" }; }
      if (controller.signal.aborted && !timedOut) return { outcome: "cancelled" };
      if (answer?.status === 202 && exact(answer.data, ["schema", "accepted"]) && answer.data.schema === "aid.work-refresh/v1" && answer.data.accepted === true) return { outcome: "accepted" };
      if (answer?.status === 503 && answer.data?.error === "refresh-unavailable") return { outcome: "unavailable" };
      if ([400, 403, 405, 413, 415].includes(answer?.status)) return { outcome: "refused" };
      return { outcome: "unknown" };
    } catch { return { outcome: current() ? "unknown" : "cancelled" }; }
    finally { this.#workRefreshSlot.close(controller); }
  }
  // AID's own project thumbnails: their state, and one change at a time.
  async readCovers() {
    if (!this.active || !this.visible() || !this.#workVisible) return null;
    this.#coversSlot.cancel();
    const epoch = this.#epoch;
    const { controller } = this.#coversSlot.open({
      setTimer: this.setTimer,
      timeout: 5000,
      onTimeout: ctrl => { if (epoch === this.#epoch && this.#coversSlot.isCurrent(ctrl)) ctrl.abort(); }
    });
    const current = () => epoch === this.#epoch && this.#coversSlot.isCurrent(controller);
    const answer = await this.#requestStatusJSON(COVERS_PATH, { method: "GET", signal: controller.signal, maxBytes: COVERS_LIMIT });
    if (!current()) return null;
    this.#coversSlot.close(controller);
    if (answer?.status === 401) { this.#refused(); return null; }
    if (answer?.status !== 200) return { problem: "network" };
    if (answer.data === null) return { problem: "data" };
    try { return validateCovers(answer.data); } catch (error) { return { problem: error instanceof CoversDataError && error.code === "schema" ? "schema" : "data" }; }
  }
  async changeCovers(body) {
    const result = (outcome, more = {}) => ({ outcome, code: "", view: null, ...more });
    if (!this.active || !this.visible() || !this.#workVisible) return result("cancelled");
    if (this.#coversActionSlot.active) return result("busy");
    const session = this.#session;
    // A read sent before this change would answer with the state it replaces.
    this.#coversSlot.cancel();
    const { controller } = this.#coversActionSlot.open({
      setTimer: this.setTimer,
      timeout: 10000,
      onTimeout: ctrl => { if (session === this.#session && this.#coversActionSlot.isCurrent(ctrl)) ctrl.abort(); }
    });
    const answer = await this.#requestStatusJSON(COVERS_PATH, { body, signal: controller.signal, maxBytes: COVERS_LIMIT });
    if (session !== this.#session || !this.#coversActionSlot.isCurrent(controller)) return result("cancelled");
    this.#coversActionSlot.close(controller);
    if (answer === null) return result("unknown");
    if (answer.status === 401) { this.#refused(); return result("cancelled"); }
    if (answer.status !== 200 && answer.status !== 202) return result("refused", { code: typeof answer.data?.error === "string" ? answer.data.error : "" });
    try { return result("accepted", { view: validateCovers(answer.data) }); } catch { return result("unknown"); }
  }
  async workThumbnail(name, signal, { onCancel } = {}) {
    if (typeof name !== "string" || !THUMBNAIL_NAME.test(name)) return null;
    if (!this.active || !this.visible() || !this.#workVisible || signal?.aborted) {
      onCancel?.();
      return null;
    }
    const session = this.#session, epoch = this.#epoch, request = new AbortController();
    let timedOut = false, cancelled = false;
    const cancel = () => { cancelled = true; request.abort(); };
    signal?.addEventListener("abort", cancel, { once: true });
    const entry = { cancel };
    this.#workCovers.add(entry);
    const timer = this.setTimer(() => { timedOut = true; request.abort(); }, 10000);
    const inactive = () => session !== this.#session || !this.active || cancelled || epoch !== this.#epoch || !this.visible() || !this.#workVisible;
    try {
      const response = await this.#fetch(`/api/v1/work/thumbnails/${encodeURIComponent(name)}`, { signal: request.signal });
      if (inactive()) { onCancel?.(); return null; }
      if (response.status === 401) { this.#refused(); onCancel?.(); return null; }
      const type = (response.headers.get("Content-Type") ?? "").split(";")[0].trim().toLowerCase();
      if (!response.ok || !THUMBNAIL_TYPES.includes(type) || Number(response.headers.get("Content-Length") ?? 0) > THUMBNAIL_LIMIT) return null;
      const bytes = await response.arrayBuffer();
      if (inactive()) { onCancel?.(); return null; }
      if (bytes.byteLength === 0 || bytes.byteLength > THUMBNAIL_LIMIT) return null;
      return new Blob([bytes], { type });
    } catch {
      if (!timedOut && (cancelled || signal?.aborted || inactive())) onCancel?.();
      return null;
    } finally {
      this.clearTimer(timer);
      this.#workCovers.delete(entry);
      signal?.removeEventListener("abort", cancel);
    }
  }

  // --- Session lifecycle & snapshot poller ---
  #clearHistory() {
    this.#historySlot.cancel();
    this.#historyPolls = 0;
    this.#historyAsked = false;
    this.#historyDue = false;
    this.history = null;
    this.historyNotice = "";
    this.historyFailed = false;
    this.historyReceipt = null;
    this.historySettled = false;
  }
  // The held names go with the session and with the collector they were
  // resolved against. An edit already sent is cancelled only with the session.
  #clearNames(session = true) {
    this.#namesSlot.cancel();
    if (session) this.#namesWriteSlot.cancel(undefined);
    this.names = null;
    this.namesProblem = null;
    this.namesReceipt = null;
  }
  #cancelSnapshot() {
    this.#snapshotSlot.cancel();
    this.busy = false;
  }
  #stopPoll() {
    if (this.#pollTimer !== null) this.clearTimer(this.#pollTimer);
    this.#pollTimer = null;
  }
  #forgetSavedToken() {
    try { this.sessionStorage()?.removeItem(TOKEN_KEY); }
    catch { this.storageNotice = "Could not clear the saved token. Clear this site's browser data before leaving this device."; }
  }
  #forgetSessionKey() {
    try { this.sessionStorage()?.removeItem(SESSION_KEY); }
    catch { /* Best-effort clear of origin-scoped session key. */ }
  }
  // Proves this browser's earlier sign-in with its stored signing key and
  // returns a new request key. "refused" means the sign-in has ended or this
  // browser holds no key, "unavailable" that the key could not be read, and
  // "failed" that the genuine AID could not be asked. Concurrent callers share
  // one attempt, and the end of the session cancels it.
  #renewSession() {
    if (!this.#renewal) {
      const controller = new AbortController();
      const renewal = { controller, outcome: null };
      renewal.outcome = this.#proveSession(controller).finally(() => {
        if (this.#renewal === renewal) this.#renewal = null;
      });
      this.#renewal = renewal;
    }
    return this.#renewal.outcome;
  }
  #cancelRenewal() {
    const renewal = this.#renewal;
    this.#renewal = null;
    renewal?.controller.abort();
  }
  async #proveSession(controller) {
    const ended = outcome => ({ outcome, sessionKey: "" });
    const timer = this.setTimer(() => controller.abort(), 4000);
    const stopped = new Promise((_, reject) => controller.signal.addEventListener("abort", () => reject(new RequestError("network")), { once: true }));
    const post = async (path, body) => {
      const response = await this.fetcher(path, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
        signal: controller.signal,
        credentials: "same-origin",
        redirect: "error",
        cache: "no-store"
      });
      if (response.status === 401) return null;
      if (!response.ok) throw new RequestError("http");
      return this.#parseBody(response);
    };
    const prove = async () => {
      let attempt;
      try { attempt = await this.sessionKeys.load(); }
      catch { return ended("unavailable"); }
      if (!attempt) return ended("refused");
      const issued = await post("/api/v1/auth/challenge", { nonce: attempt.nonce });
      if (!issued) return ended("refused");
      const signature = await attempt.answer(issued.challenge, issued.proof);
      // Not the AID that this browser signed in to: nothing is signed for it.
      if (!signature) return ended("failed");
      const resumed = await post("/api/v1/auth/resume", { challenge: issued.challenge, signature });
      if (!resumed) return ended("refused");
      if (typeof resumed.sessionKey !== "string" || !resumed.sessionKey) throw new RequestError("invalid");
      return { outcome: "renewed", sessionKey: resumed.sessionKey };
    };
    try { return await Promise.race([prove(), stopped]); }
    catch { return ended("failed"); }
    finally { this.clearTimer(timer); }
  }
  // Only the holder of the running session calls this, never the attempt itself.
  #adoptSessionKey(sessionKey) {
    this.#sessionKey = sessionKey;
    this.#saveSessionKey(sessionKey);
  }
  #saveSessionKey(sessionKey) {
    try { this.sessionStorage()?.setItem(SESSION_KEY, sessionKey); }
    catch { /* Session still works in page memory even if tab storage is blocked. */ }
  }
  #forgetSigningKey() {
    this.sessionKeys.forget().catch(() => { /* The server session is revoked, so a leftover key opens nothing. */ });
  }
  // Whether this browser may hold a sign-in that the next reload would resume.
  // Storage that fails or does not answer counts as yes.
  async #mayHoldSignIn() {
    let timer;
    const unanswered = new Promise(resolve => { timer = this.setTimer(() => resolve(true), 1000); });
    try { return await Promise.race([this.sessionKeys.load().then(Boolean), unanswered]); }
    catch { return true; }
    finally { this.clearTimer(timer); }
  }
  #cancelCookieProbe() {
    if (this.#cookieProbe !== null) {
      const controller = this.#cookieProbe;
      this.#cookieProbe = null;
      controller.abort();
    }
  }
  async restore(claimSecret = null) {
    if (this.busy || this.active) return;
    let saved = null;
    let savedSessionKey = null;
    try {
      const storage = this.sessionStorage();
      saved = storage?.getItem(TOKEN_KEY) ?? null;
      savedSessionKey = storage?.getItem(SESSION_KEY) ?? null;
    } catch {
      this.storageNotice = "Tab storage is unavailable. Log in again; the token will stay in page memory.";
      this.#notify();
      if (!this.allowCookieRestore) return;
    }
    if (saved && !claimSecret) {
      await this.login(saved, { remember: true, restoring: true });
      return;
    }
    if (this.allowCookieRestore) {
      await this.#restoreCookie(savedSessionKey, claimSecret);
    }
  }
  async #restoreCookie(savedSessionKey = null, claimSecret = null) {
    if (this.busy || this.active || this.#cookieProbe !== null) return;
    const epoch = this.#epoch;
    const controller = new AbortController();
    this.#cookieProbe = controller;
    const current = () => epoch === this.#epoch && this.#cookieProbe === controller && !this.active && !this.busy;
    try {
      let sessionKey = claimSecret ? null : savedSessionKey;
      if (claimSecret) {
        // The server enrolls this browser only with a key it has already stored.
        const signingKey = await this.sessionKeys.create().catch(() => null);
        if (!current()) return;
        const claimResp = await this.fetcher("/api/v1/auth/claim", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ claim: claimSecret, ...(signingKey ? { publicKey: signingKey.publicKey } : {}) }),
          signal: controller.signal,
          credentials: "same-origin",
          redirect: "error",
          cache: "no-store"
        });
        if (!current() || !claimResp.ok) return;
        const claimData = await this.#parseBody(claimResp);
        if (!current() || typeof claimData?.sessionKey !== "string" || !claimData.sessionKey) return;
        sessionKey = claimData.sessionKey;
        let kept = false;
        try {
          await signingKey?.keep(claimData.serverKey);
          kept = Boolean(signingKey);
        } catch { /* Reported below; the sign-in itself stands. */ }
        if (!current()) return;
        this.#saveSessionKey(sessionKey);
        if (!kept) this.storageNotice = "This browser could not save your sign-in. Run `aid open` again after AID restarts, or after 24 hours.";
      }
      const probe = () => this.fetcher("/api/v1/snapshot", {
        method: "GET",
        headers: { "X-AID-Session": sessionKey },
        signal: controller.signal,
        credentials: "same-origin",
        redirect: "error",
        cache: "no-store"
      });
      let response = sessionKey ? await probe() : null;
      if (!current()) return;
      // A new tab has no request key, and one from before a restart has ended.
      if (!claimSecret && (!response || response.status === 401)) {
        ({ sessionKey } = await this.#renewSession());
        if (!current()) return;
        if (sessionKey) {
          this.#saveSessionKey(sessionKey);
          response = await probe();
        }
        if (!current()) return;
      }
      if (!response) return;
      if (response.status === 401) {
        this.#forgetSessionKey();
        return;
      }
      if (!response.ok) return;
      const snapshot = validateSnapshot(await this.#parseBody(response));
      if (!current()) return;
      this.#cookieProbe = null;
      this.#cookieAuth = true;
      this.#sessionKey = sessionKey;
      this.#token = "";
      this.#remember = false;
      this.snapshot = snapshot;
      this.receipt = { wall: this.wall(), mono: this.monotonic() };
      this.#lastClock = { ...this.receipt };
      this.active = true;
      this.#pollFailures = 0;
      this.uncertain = false;
      this.message = "";
      this.error = "";
      // From here on this tab has no use for the permanent token. Kept, it would win over the cookie on the next reload.
      this.#forgetSavedToken();
      this.#notify(false);
      this.loginComplete(true);
      void this.#refreshHistory(false);
      void this.#refreshNames(false);
      if (this.#pollTimer === null) this.#schedule();
    } catch {
      // Unauthenticated or unreachable during silent cookie probe: stay on the
      // login sheet without touching deep links, focus, or error state.
    } finally {
      if (this.#cookieProbe === controller) this.#cookieProbe = null;
    }
  }
  pageHidden() {
    // Clear private DOM and in-memory state even for the back/forward cache.
    // Only a previously accepted, opted-in token or origin-scoped cookie session key may survive navigation.
    this.#reset({ message: "", focus: false, announce: false });
  }
  logout(options = {}) {
    // A token sign-in is revoked like a cookie one: this browser may be signed in as well, and the next reload would
    // silently resume that.
    if (options.revokeCookie !== false && (this.#cookieAuth || (this.active && this.allowCookieRestore))) {
      return this.#logoutServer(options);
    }
    this.#logoutPage(options);
  }
  #logoutPage(options) {
    this.storageNotice = "";
    this.#forgetSavedToken();
    this.#forgetSessionKey();
    this.#reset({ forget: true, ...options });
  }
  // Ends the sign-in on the server before the page reports it. Until that is confirmed the page stays as it is, says
  // so, and Log out can be tried again.
  async #logoutServer(options = {}) {
    if (this.#loggingOut) return false;
    this.#loggingOut = true;
    const session = this.#session;
    let timer = null;
    try {
      if (!this.#cookieAuth && !await this.#mayHoldSignIn()) {
        if (session !== this.#session) return false;
        this.#logoutPage(options);
        return true;
      }
      if (session !== this.#session) return false;
      const controller = new AbortController();
      timer = this.setTimer(() => controller.abort(), 4000);
      const revoke = () => this.fetcher("/api/v1/auth/logout", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          ...(this.#cookieAuth ? { "X-AID-Session": this.#sessionKey } : { Authorization: `Bearer ${this.#token}` })
        },
        body: "{}",
        signal: controller.signal,
        credentials: "same-origin",
        redirect: "error",
        cache: "no-store"
      });
      let response = await revoke();
      // After a restart the old request key is refused while the sign-in itself
      // still stands, so prove it again and revoke that. A refused token was
      // replaced, which ended every sign-in.
      if (response.status === 401 && this.#cookieAuth) {
        const { outcome, sessionKey } = await this.#renewSession();
        // A refusal or a reset from another request ended this page meanwhile.
        if (session !== this.#session) return false;
        if (outcome === "failed" || outcome === "unavailable") throw new RequestError("network");
        if (outcome === "renewed") {
          this.#adoptSessionKey(sessionKey);
          response = await revoke();
        }
      }
      // Only the session of this browser's current cookie owns the stored key. An older tab leaves a newer sign-in alone.
      let cookieRevoked = false;
      if (response.ok) {
        try { cookieRevoked = (await this.#parseBody(response))?.cookieRevoked === true; } catch { /* The status is the answer. */ }
      }
      if (cookieRevoked) this.#forgetSigningKey();
      if (session !== this.#session) return response.ok;
      if (!response.ok && response.status !== 401) throw new RequestError("http");
      this.#logoutPage(options);
      return true;
    } catch {
      if (session !== this.#session) return false;
      this.storageNotice = "Could not revoke the server session. This browser may still be signed in. Check that AID is reachable and try Log out again, or run `aid open --revoke-all`.";
      this.#notify();
      return false;
    } finally {
      if (timer !== null) this.clearTimer(timer);
      this.#loggingOut = false;
    }
  }
  #reset({ message = "Signed out", focus = true, announce = true, forget = false } = {}) {
    this.#epoch++;
    this.#session++;
    this.#cancelCookieProbe();
    this.#cancelRenewal();
    this.#stopPoll();
    this.#cancelSnapshot();
    this.#clearHistory();
    this.#clearNames();
    this.#clearArtifacts();
    this.#clearWork();
    this.#token = "";
    this.#cookieAuth = false;
    this.#sessionKey = "";
    this.#remember = false;
    this.snapshot = null;
    this.receipt = null;
    this.#lastClock = null;
    this.#pollFailures = 0;
    this.active = false;
    this.uncertain = false;
    this.message = "";
    this.error = message === "Signed out" ? "" : message;
    this.clear({ message, focus, announce, forget });
    this.#notify();
  }
  async login(candidate, { remember = false, restoring = false } = {}) {
    if (this.busy || this.active) return;
    this.#cancelCookieProbe();
    this.#cancelRenewal();
    this.storageNotice = "";
    if (!restoring) this.#forgetSavedToken();
    this.#cookieAuth = false;
    this.#remember = remember;
    this.#epoch++;
    this.#session++;
    this.#clearHistory();
    this.#clearNames();
    this.#clearArtifacts();
    this.#clearWork();
    this.#token = candidate.trim();
    candidate = "";
    this.#pollFailures = 0;
    if (!/^[A-Za-z0-9_-]+$/.test(this.#token)) {
      this.logout({ message: "Token not accepted", focus: true, announce: true, revokeCookie: false });
      this.loginComplete(false);
      return;
    }
    this.error = "";
    this.busy = true;
    this.#notify();
    await this.#load(true);
  }
  #demote(message) {
    this.uncertain = true;
    this.message = message ? `${RETAINED} ${message}` : RETAINED;
    this.#notify();
  }
  #checkClock() {
    const current = { wall: this.wall(), mono: this.monotonic() };
    const previous = this.#lastClock;
    this.#lastClock = current;
    const wallStep = previous ? current.wall - previous.wall : 0;
    const monoStep = previous ? current.mono - previous.mono : 0;
    const discontinuity = previous && (wallStep < 0 || monoStep < 0 || Math.abs(wallStep - monoStep) > 2000);
    const gap = this.receipt && (current.wall - this.receipt.wall > 10000 || current.mono - this.receipt.mono > 10000 || current.wall < this.receipt.wall);
    if (this.active && (discontinuity || gap)) this.#demote();
  }
  #schedule() {
    this.#stopPoll();
    if (!this.active || !this.visible()) return;
    this.#pollTimer = this.setTimer(() => {
      this.#pollTimer = null;
      this.#checkClock();
      this.#schedule();
      void this.#load(false);
    }, 5000);
  }
  visibilityChanged() {
    if (!this.visible()) {
      if (!this.active && this.busy) {
        this.#reset({ message: "", focus: false, announce: false, forget: false });
        this.loginComplete(false);
        return;
      }
      this.#epoch++;
      this.#stopPoll();
      this.#cancelSnapshot();
      this.#historySlot.cancel();
      this.#namesSlot.cancel();
      this.#dropArtifacts();
      this.#cancelWorkRefresh();
      this.#workSlot.cancel();
      this.#localSlot.cancel();
      this.#coversSlot.cancel();
      this.#preferencesSlot.cancel();
      this.#servicesSettingsSlot.cancel();
      this.#artifactsConfigSlot.cancel();
      this.#cancelWorkCovers();
      return;
    }
    if (!this.active) return;
    this.#artifactsSearchFailedAt = null;
    this.#checkClock();
    this.#demote();
    void this.#load(false);
    void this.#refreshHistory();
    if (this.#artifactsVisible) void this.refreshArtifacts();
  }

  // --- Saved names domain ---
  requestNames() { void this.#refreshNames(); }
  saveName({ kind, recordId, expectedBinding, name, ifRevision }) {
    return this.#writeNames("/api/v1/names/save", { kind, recordId, expectedBinding, name, ifRevision });
  }
  renameName({ nameId, name, ifRevision }) { return this.#writeNames("/api/v1/names/save", { nameId, name, ifRevision }); }
  removeName({ nameId, ifRevision }) { return this.#writeNames("/api/v1/names/remove", { nameId, ifRevision }); }
  reassociateName({ nameId, ifRevision, recordId, expectedBinding }) {
    return this.#writeNames("/api/v1/names/reassociate", { nameId, ifRevision, recordId, expectedBinding });
  }
  saveProcessSettings({ recordId, expectedBinding, name, note, hidden, ifRevision }) {
    return this.#writeNames("/api/v1/names/save", { kind: "process", recordId, expectedBinding, name, note, hidden: hidden === true, ifRevision });
  }
  replaceProcessSettings({ nameId, name, note, hidden, ifRevision }) {
    return this.#writeNames("/api/v1/names/save", { nameId, name, note, hidden: hidden === true, ifRevision });
  }
  #namesProblemOf(envelope) {
    const snapshot = this.snapshot;
    if (envelope.hostId !== snapshot.host.id || envelope.mode !== snapshot.mode) return "identity";
    if (envelope.resolvedAgainst.collectorInstance !== snapshot.collectorInstance) return "collector";
    if (this.names && envelope.revision < this.names.revision) return "regression";
    return null;
  }
  #acceptNames(envelope) {
    this.names = envelope;
    this.namesProblem = null;
    this.namesReceipt = this.wall();
  }
  #failNames(problem) {
    this.namesProblem = problem;
    this.#notify();
  }
  async #refreshNames(supersede = false) {
    if (!this.active || !this.visible() || this.#namesWriteSlot.active) return;
    if (this.#namesSlot.active) {
      if (!supersede) return;
      this.#namesSlot.cancel();
    }
    const epoch = this.#epoch;
    const { controller } = this.#namesSlot.open({
      setTimer: this.setTimer,
      timeout: 4000,
      onTimeout: ctrl => {
        if (epoch !== this.#epoch || !this.#namesSlot.isCurrent(ctrl)) return;
        this.#namesSlot.cancel();
        this.#failNames("network");
      }
    });
    const current = () => epoch === this.#epoch && this.#namesSlot.isCurrent(controller);
    let envelope;
    try {
      const response = await this.#fetch("/api/v1/names", { signal: controller.signal });
      if (!current()) return;
      if (response.status === 401) throw new RequestError("unauthorized");
      if (!response.ok) throw new RequestError("http");
      envelope = validateNames(await this.#parseBody(response));
      if (!current()) return;
    } catch (error) {
      if (!current()) return;
      this.#namesSlot.close(controller);
      if (error?.code === "unauthorized") this.#refused();
      else this.#failNames(error?.code === "schema" ? "schema" : error instanceof DataError ? "invalid" : "network");
      return;
    }
    this.#namesSlot.close(controller);
    const problem = this.#namesProblemOf(envelope);
    if (problem !== null) {
      this.#failNames(problem);
      return;
    }
    this.#acceptNames(envelope);
    this.#notify();
  }
  async #writeNames(path, body) {
    const result = (outcome, code = null) => ({ outcome, code });
    if (!this.active) return result("cancelled");
    if (this.#namesWriteSlot.active) return result("busy");
    // An edit rests on an accepted, refreshed view of a store that takes edits and on a snapshot still being received.
    const held = this.names;
    if (!held || this.namesProblem !== null || this.uncertain || !held.available || held.reason !== null) return result("unavailable");
    const session = this.#session;
    // A read sent before this edit would answer with the state the edit replaces.
    this.#namesSlot.cancel();
    const { controller, ended } = this.#namesWriteSlot.open({
      setTimer: this.setTimer,
      timeout: 4000,
      withEnded: true,
      onTimeout: (ctrl, resolveEnd) => {
        if (session !== this.#session || !this.#namesWriteSlot.isCurrent(ctrl)) return;
        ctrl.abort();
        resolveEnd(null);
      }
    });
    const current = () => session === this.#session && this.#namesWriteSlot.isCurrent(controller);
    this.#notify();
    if (!current()) return result("cancelled");
    const answer = await Promise.race([this.#requestStatusJSON(path, { body, signal: controller.signal }), ended]);
    // undefined is the session's end; a late answer of an ended edit is ignored as well.
    if (answer === undefined || !current()) return result("cancelled");
    this.#namesWriteSlot.close(controller);
    if (answer?.status === 401) { this.#refused(); return result("cancelled"); }
    let outcome = result("unknown");
    if (answer?.status === 200) {
      let edit = null;
      try { edit = validateNamesEdit(answer.data); } catch { /* Not the accepted answer: the outcome stays unknown. */ }
      if (edit !== null && this.#namesProblemOf(edit.envelope) === null &&
          confirmsEdit(edit, { removes: path === "/api/v1/names/remove", nameId: typeof body.nameId === "string" ? body.nameId : null })) {
        this.#acceptNames(edit.envelope);
        outcome = { ...result("saved"), subject: edit.subject };
      }
    } else if (answer !== null) outcome = nameWriteOutcome(answer.status, answer.data?.error);
    this.#notify();
    // Whatever was not confirmed is settled by the service's own state, never by this page's memory of the edit.
    if (outcome.outcome !== "saved") void this.#refreshNames();
    return outcome;
  }

  // --- Retained history domain ---
  requestHistory() { void this.#refreshHistory(); }
  requestHistoryAfterPoll() { if (this.active) this.#historyAsked = true; }
  #failHistory(notice = "") {
    this.historyFailed = true;
    this.historyNotice = notice;
    this.#notify();
  }
  async #refreshHistory(supersede = false) {
    if (!this.active || !this.visible()) return;
    if (this.#historySlot.active) {
      if (!supersede) return;
      this.#historySlot.cancel();
    }
    const epoch = this.#epoch;
    for (let round = 1; ; round++) {
      const held = this.history?.available ? this.history : null;
      const cursor = held ? held.entries.at(-1)?.sequence ?? held.sequence : null;
      const { controller } = this.#historySlot.open({
        setTimer: this.setTimer,
        timeout: 4000,
        onTimeout: ctrl => {
          if (epoch !== this.#epoch || !this.#historySlot.isCurrent(ctrl)) return;
          this.#historySlot.cancel();
          this.#failHistory();
        }
      });
      const current = () => epoch === this.#epoch && this.#historySlot.isCurrent(controller);
      if (round === 1) {
        this.#notify();
        if (!current()) return;
      }
      let page;
      try {
        const response = await this.#fetch(cursor === null ? "/api/v1/history" : `/api/v1/history?after=${cursor}`, { signal: controller.signal });
        if (!current()) return;
        if (response.status === 401) throw new RequestError("unauthorized");
        if (!response.ok) throw new RequestError("http");
        page = validateHistory(await this.#parseBody(response));
        if (!current()) return;
      } catch (error) {
        if (!current()) return;
        this.#historySlot.close(controller);
        if (error?.code === "unauthorized") this.#refused();
        else this.#failHistory(error?.code === "schema" ? HISTORY_NOTICES.schema : "");
        return;
      }
      this.#historySlot.close(controller);
      if (page.hostId !== this.snapshot.host.id || page.mode !== this.snapshot.mode) {
        this.#failHistory(HISTORY_NOTICES.identity);
        return;
      }
      let reset = false;
      if (held && page.available) {
        const same = page.ledgerId === held.ledgerId;
        if (same && page.sequence < held.sequence) {
          this.#failHistory(HISTORY_NOTICES.regression);
          return;
        }
        const lower = same && page.retainedFrom !== null &&
          (held.retainedFrom === null ? page.retainedFrom <= held.sequence : page.retainedFrom < held.retainedFrom);
        reset = !same || lower;
      }
      const merged = reset ? null : mergeHistory(page.available ? held : null, page);
      if (reset || merged.entries.length > page.entryCount) {
        this.history = null;
        this.historyReceipt = null;
        if (round < HISTORY_ROUNDS) continue;
        this.#failHistory();
        return;
      }
      this.history = merged;
      this.historyReceipt = this.wall();
      this.historyFailed = false;
      this.historyNotice = "";
      if (page.entries.length > 0 && (page.truncated || page.entries.length >= HISTORY_PAGE) && round < HISTORY_ROUNDS) continue;
      this.historySettled = true;
      this.#notify();
      return;
    }
  }

  // --- Snapshot load ---
  async #load(login) {
    if ((!login && (!this.active || this.busy || !this.visible())) || this.#snapshotSlot.active) return;
    const epoch = this.#epoch;
    const wasActive = this.active;
    let failureHandled = false;
    const failPoll = message => {
      if (failureHandled) return;
      failureHandled = true;
      this.#pollFailures++;
      if (this.#pollFailures >= 12) this.logout({ message: "The connection to AID ended after repeated failed updates. Reload this page to reconnect", focus: true, announce: true, forget: false, revokeCookie: false });
      else this.#demote(message);
    };
    this.busy = true;
    const { controller } = this.#snapshotSlot.open({
      setTimer: this.setTimer,
      timeout: 4000,
      onTimeout: ctrl => {
        if (epoch !== this.#epoch || !this.#snapshotSlot.isCurrent(ctrl)) return;
        ctrl.abort();
        if (login) {
          this.logout({ message: "AID is not reachable", focus: true, announce: true, forget: false, revokeCookie: false });
          this.loginComplete(false);
        } else failPoll("AID is not reachable");
      }
    });
    const current = () => epoch === this.#epoch && this.#snapshotSlot.isCurrent(controller);
    try {
      const response = await this.#fetch("/api/v1/snapshot", { signal: controller.signal });
      if (!current()) return;
      if (controller.signal.aborted) throw new RequestError("network");
      if (response.status === 401) throw new RequestError("unauthorized");
      if (response.status === 403) {
        let body;
        try { body = await this.#parseBody(response); } catch { /* Never render error bodies. */ }
        if (body?.error === "unexpected-host" || body?.error === "unexpected-origin") throw new RequestError("authority");
      }
      if (!response.ok) throw new RequestError("http");
      const snapshot = validateSnapshot(await this.#parseBody(response));
      if (!current()) return;
      if (controller.signal.aborted) throw new RequestError("network");
      const restart = this.snapshot !== null && this.snapshot.collectorInstance !== snapshot.collectorInstance;
      if (this.snapshot && !restart && (snapshot.generation < this.snapshot.generation || snapshot.sources.some(source => {
        const previous = this.snapshot.sources.find(v => v.id === source.id);
        return previous && source.observationGeneration < previous.observationGeneration;
      }))) throw new DataError("invalid");
      if (restart || (this.names !== null && (this.names.hostId !== snapshot.host.id || this.names.mode !== snapshot.mode))) this.#clearNames(false);
      this.snapshot = snapshot;
      this.receipt = { wall: this.wall(), mono: this.monotonic() };
      this.#lastClock = { ...this.receipt };
      this.active = true;
      this.#pollFailures = 0;
      this.uncertain = false;
      this.message = "";
      this.error = "";
      if (login && this.#remember) {
        try {
          const storage = this.sessionStorage();
          if (!storage) throw new Error("storage-unavailable");
          storage.setItem(TOKEN_KEY, this.#token);
        } catch {
          this.storageNotice = "Token could not be remembered in this tab. Reloading will require login again.";
        }
      }
      if (this.#historyAsked) {
        this.#historyAsked = false;
        this.#historyDue = true;
      }
      this.#notify(restart);
      if (login) this.loginComplete(true);
      const sixth = !login && ++this.#historyPolls >= HISTORY_POLLS;
      if (sixth) this.#historyPolls = 0;
      const due = this.#historyDue && (restart || !this.#historySlot.active);
      if (due) this.#historyDue = false;
      if (login || restart || sixth || due) void this.#refreshHistory(restart);
      void this.#refreshNames(restart);
    } catch (error) {
      if (!current()) return;
      const recognised = error instanceof RequestError || error instanceof DataError;
      const message = errorMessage(recognised ? error : new RequestError(error instanceof SyntaxError ? "invalid" : "network"), login);
      if (error?.code === "unauthorized" || login) {
        this.logout({ message, focus: true, announce: true, forget: error?.code === "unauthorized", revokeCookie: false });
        this.loginComplete(false);
      } else failPoll(message);
    } finally {
      if (current()) {
        this.#cancelSnapshot();
        if (this.active !== wasActive) this.#notify();
        if (this.#pollTimer === null) this.#schedule();
      }
    }
  }
}
