// Synthetic browser pieces for the Work tests: a storage area, Web Locks and a projection.
export function memoryStorage(initial = {}) {
  const data = new Map(Object.entries(initial));
  const storage = {
    fail: null, // "read", "write" or "all": the browser refuses that kind of access
    getItem(key) { if (storage.fail === "read" || storage.fail === "all") throw new Error("storage refused"); return data.has(key) ? data.get(key) : null; },
    setItem(key, value) { if (storage.fail === "write" || storage.fail === "all") throw new Error("quota"); data.set(key, String(value)); },
    removeItem(key) { if (storage.fail === "all") throw new Error("storage refused"); data.delete(key); },
    data
  };
  return storage;
}
// Exclusive locks in request order, as navigator.locks grants them.
export function memoryLocks() {
  let tail = Promise.resolve();
  return {
    request(_name, action) {
      const run = tail.then(() => action());
      tail = run.catch(() => {});
      return run;
    }
  };
}
export function deferred() {
  let resolve, reject;
  const promise = new Promise((a, b) => { resolve = a; reject = b; });
  return { promise, resolve, reject };
}
export const flush = () => new Promise(resolve => setImmediate(resolve));
export const STAMP = "2026-10-13T08:50:00Z";
export function entry(id, extra = {}) {
  return { id, record_key: `project:${id}`, name: `Synthetic ${id}`, kind: "project", collection: "personal", scope: "personal", ...extra };
}
export function directory(entries = [entry("alpha"), entry("beta", { cover: { file: "beta.png", source: "Manual thumbnail", captured_at: STAMP } })], extra = {}) {
  return { schema: "cag-directory/1", generated_at: STAMP, metadata_at: STAMP, last_attempt: { success: true, attempted_at: STAMP, errors: [] }, warnings: [], projects: entries, ...extra };
}
export const envelope = (dir = directory(), connection = { state: "connected", message: "" }) => ({ schema: "aid.work/v1", status: "ok", reason: null, connection, directory: dir });
export const refusal = (status, reason) => ({ schema: "aid.work/v1", status, reason, connection: { state: "error", message: "Synthetic server words that are never shown." }, directory: null });

// Current server-emitted states: work.Service.provider and
// api.applicationCatalogue.Status; api/work_test.go exercises the bundled rows.
// Model tests independently check coverage of OpenAPI's provider reason enum.
export const serverWorkProviders = [
  { mode: "none", refreshAvailable: false, reason: "refresh-unconfigured" },
  { mode: "external", refreshAvailable: false, reason: "refresh-external" },
  { mode: "fixture", refreshAvailable: false, reason: "refresh-fixture" },
  { mode: "bundled", refreshAvailable: true, reason: null },
  { mode: "bundled", refreshAvailable: true, reason: "catalogue-refresh-failed" },
  { mode: "bundled", refreshAvailable: false, reason: "catalogue-not-running" },
  { mode: "bundled", refreshAvailable: false, reason: "catalogue-unavailable" }
];
