// Development-only module. Normal embedded pages never load this script.
// It reads only a public build nonce, never credentials or observations.
export function startDevReload({ revision, fetch: fetcher, reload, setTimer = setTimeout, clearTimer = clearTimeout }) {
  let stopped = false;
  let timer;
  let request;
  async function poll() {
    if (stopped) return;
    request = new AbortController();
    const timeout = setTimer(() => request?.abort(), 2000);
    try {
      const response = await fetcher("/__dev/revision.json", {
        method: "GET", mode: "same-origin", credentials: "omit", cache: "no-store", redirect: "error", signal: request.signal,
      });
      if (response.status !== 200) throw new Error("dev-server-unavailable");
      const text = await response.text();
      if (text.length > 96) throw new Error("invalid-dev-revision");
      const value = JSON.parse(text);
      if (!value || Object.keys(value).length !== 1 || !/^[a-f0-9]{32}$/.test(value.revision)) throw new Error("invalid-dev-revision");
      if (!stopped && value.revision !== revision) {
        stopped = true;
        reload();
      }
    } catch {
      // A restart is briefly unreachable. Keep the page until the new server
      // answers with a valid identity; failed builds leave the old one running.
    } finally {
      clearTimer(timeout);
      request = null;
      if (!stopped) timer = setTimer(poll, 800);
    }
  }
  timer = setTimer(poll, 800);
  return () => { stopped = true; clearTimer(timer); request?.abort(); };
}

if (typeof window !== "undefined") {
  let stop;
  const start = () => {
    stop?.();
    stop = startDevReload({ revision: "__AID_DEV_REVISION__", fetch: window.fetch.bind(window), reload: () => window.location.reload() });
  };
  start();
  window.addEventListener("pagehide", () => stop());
  window.addEventListener("pageshow", event => { if (event.persisted) start(); });
}
