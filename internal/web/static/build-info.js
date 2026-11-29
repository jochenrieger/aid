// Public server identity is read once. This module has no auth or storage access.
const UNAVAILABLE = { label: "Unavailable", title: "Server build identification unavailable. Reload the page to try again." };
const revisionPattern = /^[a-f0-9]{12}$/;
const versionPattern = /^[0-9]+\.[0-9]+\.[0-9]+(?:-[a-zA-Z0-9.-]+)?(?:\+[a-zA-Z0-9.-]+)?$/;

export function formatBuildInfo(value) {
  if (!value || typeof value !== "object" || Array.isArray(value) || Object.keys(value).length !== 4 ||
      value.status !== "ok" || typeof value.version !== "string" || value.version.length > 64 || !versionPattern.test(value.version) ||
      !(value.revision === null || typeof value.revision === "string" && revisionPattern.test(value.revision)) ||
      !(value.modified === null || typeof value.modified === "boolean") || (value.revision === null && value.modified !== null)) {
    throw new Error("invalid-build-info");
  }
  const modification = value.modified === null ? "unknown" : value.modified ? "modified" : "unmodified";
  const label = value.revision === null ? `${value.version} (revision unavailable; modification unknown)` :
    `${value.version} · ${value.revision}${value.modified === true ? " (modified)" : value.modified === null ? " (modification unknown)" : ""}`;
  return { label, title: `Application version ${value.version}; embedded Git revision ${value.revision ?? "unavailable"}; source modification status: ${modification}. Reported by the server when this page loaded.` };
}

export function readBuildInfo({ fetch: fetcher, change, setTimer = setTimeout, clearTimer = clearTimeout }) {
  const controller = new AbortController();
  let active = true;
  let cancelled = false;
  const timer = setTimer(() => {
    if (!active) return;
    finish(UNAVAILABLE);
    controller.abort();
  }, 4000);
  function finish(value) {
    if (!active) return;
    active = false;
    clearTimer(timer);
    change(value);
  }
  (async () => {
    try {
      const response = await fetcher("/healthz", { method: "GET", mode: "same-origin", credentials: "omit", cache: "no-store", redirect: "error", signal: controller.signal });
      if (!active) return;
      if (response.status !== 200) throw new Error("build-info-unavailable");
      const body = await response.text();
      if (!active) return;
      if (body.length > 512) throw new Error("build-info-limit");
      finish(formatBuildInfo(JSON.parse(body)));
    } catch {
      finish(UNAVAILABLE);
    }
  })();
  return { cancel() {
    if (cancelled) return;
    cancelled = true;
    active = false;
    clearTimer(timer);
    controller.abort();
    // A page-cache return must not present the earlier server as current.
    change(UNAVAILABLE);
  } };
}

export function bindBuildInfo({ target, fetch: fetcher, addEventListener, setTimer = setTimeout, clearTimer = clearTimeout }) {
  let request = null;
  const start = () => {
    request?.cancel();
    request = readBuildInfo({
      fetch: fetcher,
      change: value => {
        target.textContent = value.label;
        target.title = value.title;
      },
      setTimer,
      clearTimer
    });
  };
  start();
  addEventListener("pagehide", () => request?.cancel());
  addEventListener("pageshow", event => { if (event.persisted) start(); });
}

if (typeof document !== "undefined") {
  const target = document.getElementById("server-build");
  if (target) {
    bindBuildInfo({
      target,
      fetch: (url, options) => fetch(url, options),
      addEventListener: (type, listener) => window.addEventListener(type, listener)
    });
  }
}
