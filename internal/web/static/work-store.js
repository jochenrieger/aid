// The Work area's browser storage: the saved copy of the catalogue projection
// and the clear generation that every tab of this origin shares, and the cache
// of the preferences AID's service answered last. All writes of private records run under one Web Lock, and
// a write is abandoned once the generation it started under has moved, so a
// read or a tab that began before a clear never restores what was cleared.
// The store holds identifiers and a validated projection only: no credential,
// no cover address and no image.
//
// AID holds the preferences, so the cache is written without the lock and a
// refused write is reported, never thrown: nothing is lost. clear() leaves the
// cache. The keys of the retired one-time adoption are not touched.
import { DIRECTORY_LIMIT, readPreferencesCache, validDirectory, workKeys } from "./work-model.js";

export class WorkStorageError extends Error {
  constructor(code) { super(code); this.code = code; }
}
// storage and locks are functions, since reading either property can itself be refused by the browser.
export function createWorkStore({ storage, locks, fixture = false }) {
  const keys = workKeys(fixture);
  const area = () => {
    const found = storage();
    if (!found) throw new WorkStorageError("storage-unavailable");
    return found;
  };
  const generation = () => area().getItem(keys.generation) || "0";
  function locked(action) {
    let manager;
    try { manager = locks(); } catch { manager = null; }
    if (!manager) return Promise.reject(new WorkStorageError("locks-unavailable"));
    return manager.request(keys.lock, action);
  }
  function snapshot() {
    const raw = area().getItem(keys.snapshot);
    if (raw === null || raw.length > DIRECTORY_LIMIT) return null;
    let value;
    try { value = JSON.parse(raw); } catch { return null; }
    return validDirectory(value) ? value : null;
  }
  return {
    keys, generation, locked, snapshot,
    // What AID answered last, as { revision, preferences }, or null without a copy that passes the strict rule.
    cache() { try { return readPreferencesCache(area().getItem(keys.cache)); } catch { return null; } },
    // Synchronous, so no delayed write is left behind. Each reports whether the browser took it.
    writeCache(revision, preferences) { try { area().setItem(keys.cache, JSON.stringify({ revision, preferences })); return true; } catch { return false; } },
    removeCache() { try { area().removeItem(keys.cache); return true; } catch { return false; } },
    // Saves a projection read under the generation `expected`. Resolves to
    // "saved", or to "stale" without writing when the caller is no longer
    // current or a clear happened since. Rejects when the copy cannot be saved.
    save(directory, { expected, current = () => true, withLock = () => {} }) {
      const raw = JSON.stringify(directory);
      if (raw.length > DIRECTORY_LIMIT) return Promise.reject(new WorkStorageError("too-large"));
      return locked(() => {
        if (!current() || generation() !== expected) return "stale";
        withLock();
        area().setItem(keys.snapshot, raw);
        return "saved";
      });
    },
    // Removes the saved projection and moves the generation, which ends every
    // pending write and tells the other tabs. Without Web Locks no write is
    // possible, but an older copy is still removed. Resolves to the new
    // generation and to whether the copy is verifiably gone.
    async clear() {
      try {
        return await locked(() => {
          const next = String(Number(generation()) + 1);
          area().setItem(keys.generation, next);
          area().removeItem(keys.snapshot);
          return { removed: area().getItem(keys.snapshot) === null, generation: next };
        });
      } catch {
        try {
          const store = area();
          store.removeItem(keys.snapshot);
          let next = null;
          try { next = String(Number(generation()) + 1); store.setItem(keys.generation, next); } catch { next = null; }
          return { removed: store.getItem(keys.snapshot) === null, generation: next };
        } catch { return { removed: false, generation: null }; }
      }
    }
  };
}
