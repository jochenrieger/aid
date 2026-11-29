// Covers of the Work area. A cover is fetched with the session's credential by
// the client and shown through an object URL this module mints, lists as
// trusted for the renderer and revokes. Bounds: four requests at a time, 128
// covers and 64 MiB held. A cover a card shows is never revoked to make room:
// when every held cover is shown, a further one is not loaded and its card
// keeps its title. Every result is checked against the epoch it was asked in,
// so nothing asked before a logout, a clear or a page hide is minted or kept.
import { THUMBNAIL_NAME, coverKey } from "./work-model.js";

export const COVER_REQUESTS = 4;
export const COVER_ENTRIES = 128;
export const COVER_BYTES = 64 * 1024 * 1024;

// load(name, signal, { cancel }) resolves to a Blob or null. createURL and
// revokeURL are the page's URL functions. canLoad reports whether requests may
// start now (e.g. tab and Work area visible).
export function createCovers({ load, createURL, revokeURL, canLoad = () => true, requests = COVER_REQUESTS, entries: maxEntries = COVER_ENTRIES, bytes: maxBytes = COVER_BYTES }) {
  const trusted = new Set();
  const held = new Map();     // key -> { key, url, size, consumers, used, doomed, dead }
  const pending = new Map();  // key -> { promise, controller, dropped, inFlight, cancelled, settled, finish }
  const failed = new Set();   // keys that did not load since the last retry()
  const queue = [];
  // The covers the current projection names, once one was given. A cover outside it is neither asked for nor minted.
  let members = null;
  let epoch = 0, active = 0, clock = 0, total = 0, paused = false;
  const named = key => members === null || members.has(key);

  function revoke(entry) {
    if (entry.dead) return;
    entry.dead = true;
    if (held.get(entry.key) === entry) held.delete(entry.key);
    trusted.delete(entry.url);
    total -= entry.size;
    revokeURL(entry.url);
  }
  // Makes room by dropping covers no card shows, least recently used first.
  function room(extraBytes = 0) {
    const fits = () => held.size + pending.size < maxEntries && total + extraBytes <= maxBytes;
    if (fits()) return true;
    for (const entry of [...held.values()].filter(entry => entry.consumers === 0).sort((a, b) => a.used - b.used)) {
      revoke(entry);
      if (fits()) return true;
    }
    return fits();
  }
  function handle(entry) {
    entry.consumers++;
    entry.used = ++clock;
    let released = false;
    return {
      url: entry.url,
      release() {
        if (released) return;
        released = true;
        entry.consumers--;
        if (entry.consumers === 0 && entry.doomed) revoke(entry);
      }
    };
  }
  function pump() {
    while (!paused && canLoad() && active < requests && queue.length) queue.shift()();
  }
  function fetchCover(key, file) {
    const asked = epoch;
    // dropped: the projection stopped naming this cover while it was asked for. The loader may ignore the abort,
    // so its answer is judged again here and never minted.
    const request = { controller: null, dropped: false, inFlight: false, cancelled: false, settled: false, finish: null, promise: null };
    const current = () => asked === epoch && !request.dropped && named(key);
    const promise = new Promise(resolve => {
      request.finish = value => {
        if (request.settled) return;
        request.settled = true;
        resolve(value);
      };
      const attempt = async () => {
        if (request.settled || !current()) {
          if (pending.get(key) === request) pending.delete(key);
          request.finish(null);
          return;
        }
        if (paused || !canLoad()) {
          queue.unshift(attempt);
          return;
        }
        const controller = new AbortController();
        request.controller = controller;
        request.inFlight = true;
        request.cancelled = false;
        active++;
        let blob = null;
        try {
          blob = await load(file, controller.signal, { cancel: () => { request.cancelled = true; } });
        } catch {
          blob = null;
        }
        active--;
        request.inFlight = false;
        if (request.controller === controller) request.controller = null;
        if (request.settled || !current()) {
          if (pending.get(key) === request) pending.delete(key);
          request.finish(null);
          pump();
          return;
        }
        if (request.cancelled || controller.signal.aborted || paused || !canLoad()) {
          // Cancelled by hide, leave or pause: keep pending and re-queue for resume without marking failed.
          queue.push(attempt);
          pump();
          return;
        }
        // The slot this request counted as is free again before room is judged for its own cover.
        if (pending.get(key) === request) pending.delete(key);
        let entry = null;
        if (!blob) failed.add(key);
        // Too much is shown already: not a failure, the next list asks again.
        else if (room(blob.size)) {
          const url = createURL(blob);
          entry = { key, url, size: blob.size, consumers: 0, used: ++clock, doomed: false, dead: false };
          held.set(key, entry);
          trusted.add(url);
          total += blob.size;
        }
        request.finish(entry);
        pump();
      };
      queue.push(attempt);
    });
    request.promise = promise;
    pending.set(key, request);
    pump();
    return promise;
  }
  return {
    trusted,
    get size() { return held.size; },
    get bytes() { return total; },
    get loading() { return pending.size; },
    // Resolves to { url, release } for a cover a card may show, or null. The caller releases it when the card goes.
    async acquire(file, capturedAt) {
      if (typeof file !== "string" || !THUMBNAIL_NAME.test(file)) return null;
      const key = coverKey(file, capturedAt), asked = epoch;
      if (!named(key)) return null;
      const ready = held.get(key);
      // A cover the projection dropped is neither handed out nor fetched again while a card still shows it.
      if (ready) return ready.doomed ? null : handle(ready);
      if (failed.has(key)) return null;
      let request = pending.get(key);
      if (!request) {
        if (!room()) return null;
        fetchCover(key, file);
        request = pending.get(key);
      }
      const entry = await request.promise;
      if (!entry || asked !== epoch || entry.dead || entry.doomed || !named(key)) return null;
      return handle(entry);
    },
    // Pause new fetches and cancel in-flight ones without marking them failed.
    pause() {
      paused = true;
      for (const request of pending.values()) {
        if (request.inFlight) {
          request.cancelled = true;
          request.controller?.abort();
        }
      }
    },
    // Resume queued or cancelled fetches once the tab and Work area are visible.
    resume() {
      paused = false;
      pump();
    },
    // A new projection: covers it no longer names go, at once when no card shows them and on release otherwise.
    keep(keys) {
      members = new Set(keys);
      // A request for a cover the projection dropped, or names with another capture time, ends here: its slot is
      // free for a later request of the same cover and its answer is discarded.
      for (const [key, request] of [...pending]) {
        if (members.has(key)) continue;
        request.dropped = true;
        pending.delete(key);
        request.controller?.abort();
        request.finish(null);
      }
      for (const entry of [...held.values()]) {
        if (keys.has(entry.key)) { entry.doomed = false; continue; }
        if (entry.consumers === 0) revoke(entry); else entry.doomed = true;
      }
      for (const key of [...failed]) if (!keys.has(key)) failed.delete(key);
    },
    // Reload asks again for what failed.
    retry() { failed.clear(); },
    // Logout, a cleared copy and a hidden page: every request ends and every address is revoked, shown or not.
    reset() {
      epoch++;
      paused = false;
      members = null;
      for (const request of pending.values()) {
        request.controller?.abort();
        request.finish(null);
      }
      pending.clear();
      queue.length = 0;
      failed.clear();
      for (const entry of [...held.values()]) revoke(entry);
    }
  };
}
