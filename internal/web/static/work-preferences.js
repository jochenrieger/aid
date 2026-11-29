// Work's favourites, their order, the list form and the opening tab as AID's
// service keeps them: what the page holds of them, the one-at-a-time queue of
// the user's choices, the conflict rule and the moment the launcher is mounted.
// Nothing here touches a document; the Work view wires it to the renderer.
//
// A favourite or an order applies only after AID confirmed it. The browser's
// copy is a cache that is written after every accepted answer and never the
// source of a save.
import {
  PREFERENCE_NOTICES as WORDS, defaultPreferences, reorderPins, samePreferences, togglePin, unavailableNotice
} from "./work-model.js";

export const CHOICE_DEADLINE = 12000;
export const REQUEST_TIMEOUT = 4000;

// host: {
//   client            readWorkPreferences({ timeout }) and saveWorkPreferences({ ifRevision, preferences }, { timeout })
//   store()           the session's Work store: cache, writeCache, removeCache
//   now(), setTimer(run, delay), clearTimer(id)
//   entries()         the entries of the catalogue the page holds, or null
//   catalogueDue()    the address names an entry, no catalogue is held and its first read has not ended
//   mount()           mount the launcher now, with value
//   update()          favourites or their order changed: hand them to the mounted launcher
//   report()          a notice changed
// }
export function createWorkPreferences(host) {
  let session = false, generation = 0;
  // What the page shows, and the last accepted answer of an available store: { revision, preferences } with
  // preferences null while nothing is saved. editable is true only while that answer carries no reason.
  let value = defaultPreferences(), held = null, editable = false, persistent = true;
  let mounted = false, ended = false, reading = false, again = false, outside = false;
  let active = null;
  const waiting = [];
  // Notices: what the last read said and what the last save ended with.
  let readNotice = "", notice = "";

  const live = at => session && at === generation;
  const samePins = (a, b) => a.length === b.length && a.every((pin, index) => pin === b[index]);
  // The mounted launcher is handed the favourites when they or their order changed. A list form or a tab that
  // changed elsewhere is held in value and applies at the next mount, so it rebuilds nothing.
  const handOver = before => { if (mounted && !samePins(before, value.pins)) host.update(); };
  const store = () => host.store();
  const base = () => held?.preferences ?? defaultPreferences();

  // An accepted answer of the service always replaces what the page holds and the cache.
  function accept(envelope) {
    persistent = envelope.persistent;
    if (!envelope.available) {
      held = null; editable = false;
      const cache = store().cache();
      if (!mounted) value = cache?.preferences ?? defaultPreferences();
      readNotice = envelope.reason === "durability-uncertain" ? WORDS.uncertain : unavailableNotice(envelope.reason, Boolean(cache));
      return;
    }
    held = { revision: envelope.revision, preferences: envelope.preferences };
    editable = envelope.reason === null;
    value = base();
    if (envelope.preferences) store().writeCache(envelope.revision, envelope.preferences); else store().removeCache();
    readNotice = envelope.reason !== null ? WORDS.uncertain : persistent ? "" : WORDS.memory;
  }
  function failRead() {
    held = null; editable = false;
    const cache = store().cache();
    if (!mounted) value = cache?.preferences ?? defaultPreferences();
    readNotice = cache ? WORDS.readFailedCache : WORDS.readFailed;
  }
  function tryMount() {
    if (mounted || !ended || !session || host.catalogueDue()) return;
    mounted = true;
    host.mount();
    // The page stated a pending read while the launcher was awaited: it is told that this has ended.
    host.report();
  }

  // One read of the service through the client. Resolves to whether an answer was accepted.
  async function fetchState(timeout = REQUEST_TIMEOUT) {
    const at = generation;
    const result = await host.client.readWorkPreferences({ timeout });
    if (!live(at)) return null;
    if (result === null) return false;
    if (result.problem) { failRead(); return false; }
    accept(result);
    return true;
  }
  // A read asked for from outside a choice: Work shown, Reload, a storage event, a returning page.
  async function read() {
    if (!session) return;
    if (active || waiting.length) { outside = true; return; }
    if (reading) { again = true; return; }
    const at = generation;
    reading = true;
    const result = await host.client.readWorkPreferences({ timeout: REQUEST_TIMEOUT });
    if (!live(at)) return;
    reading = false;
    if (result !== null) {
      const before = value.pins;
      if (result.problem) failRead(); else accept(result);
      ended = true;
      // The mount takes what was just read; a launcher that was mounted before is handed what changed.
      if (mounted) handOver(before); else tryMount();
      host.report();
    }
    if (again) { again = false; void read(); }
  }

  // The queue: one choice is active, the others wait in order.
  function enqueue(choice) {
    return new Promise((resolve, reject) => {
      if (!session) { reject(new Error("No session.")); return; }
      waiting.push({ ...choice, resolve, reject, settled: false, timer: null, deadline: null });
      void pump();
    });
  }
  function settle(choice, fulfilled, error) {
    if (choice.settled) return;
    choice.settled = true;
    if (choice.timer !== null) host.clearTimer(choice.timer);
    choice.timer = null;
    if (fulfilled) choice.resolve(); else choice.reject(error ?? new Error("Not saved."));
  }
  // The active choice and every waiting one end as not applied, the waiting ones without a request.
  function abandon(choice, words) {
    const others = waiting.splice(0);
    notice = [words, others.length ? WORDS.waiting : ""].filter(Boolean).join(" ");
    settle(choice, false);
    for (const other of others) settle(other, false);
  }
  async function pump() {
    if (active || !session) return;
    const at = generation;
    while (live(at) && waiting.length) {
      active = waiting.shift();
      const choice = active;
      try { await run(choice, at); }
      catch (error) { settle(choice, false, error); }
      if (!live(at)) return;
      settle(choice, false);
      active = null;
      // What a choice changed was handed to the launcher before its promise settled. Nothing is handed over again
      // here, so the line the renderer prints for a rejected choice stays.
      host.report();
    }
    if (!live(at)) return;
    if (outside) { outside = false; void read(); }
  }
  // What a choice makes of the held value. Throws what togglePin and reorderPins throw.
  function target(choice, from) {
    if (choice.kind === "pin") return togglePin(from, choice.entries() ?? [], choice.id, choice.pinned);
    if (choice.kind === "reorder") return reorderPins(from, choice.ids);
    if (choice.kind === "view") return { ...from, view: choice.view };
    return { ...from, filters: { group: choice.group } };
  }
  // The time a request of this choice may take, or 0 once its deadline has passed. The deadline starts with the
  // choice's first request.
  function allowance(choice) {
    if (choice.deadline === null) {
      choice.deadline = host.now() + CHOICE_DEADLINE;
      choice.timer = host.setTimer(() => { choice.timer = null; if (session) overdue(choice); }, CHOICE_DEADLINE);
    }
    return Math.max(0, Math.min(REQUEST_TIMEOUT, choice.deadline - host.now()));
  }
  const expired = choice => choice.settled || (choice.deadline !== null && host.now() >= choice.deadline);
  // The deadline passed: an answer that arrives later is ignored for the choice.
  function overdue(choice) {
    if (choice.settled) return;
    abandon(choice, WORDS.deadline);
    host.report();
  }
  async function send(choice, preferences, ifRevision, at) {
    const timeout = allowance(choice);
    if (timeout === 0) { overdue(choice); return null; }
    // A read from outside that is on its way ends with this save: it is made again after the queue.
    if (reading) outside = true;
    const result = await host.client.saveWorkPreferences({ ifRevision, preferences }, { timeout });
    if (!live(at) || choice.settled) return null;
    if (result.outcome === "cancelled") return null;
    if (expired(choice)) { overdue(choice); return null; }
    return result;
  }
  // The one read after a save that did not end as saved. Resolves to true for an accepted answer, false without
  // one, and null when the choice no longer counts.
  async function recover(choice, at) {
    const timeout = allowance(choice);
    if (timeout === 0) { overdue(choice); return null; }
    const before = value.pins;
    const accepted = await fetchState(timeout);
    if (accepted === null || !live(at)) return null;
    // What the read brought is shown, also when its choice has ended meanwhile.
    if (accepted) handOver(before);
    if (choice.settled) return null;
    if (expired(choice)) { overdue(choice); return null; }
    return accepted;
  }
  async function run(choice, at) {
    const visual = choice.kind === "view" || choice.kind === "group";
    let conflicted = false, madeOn = null;
    for (;;) {
      // While no accepted answer of a store that takes edits is held, nothing is sent.
      if (!editable || !held) { settle(choice, visual); return; }
      const from = base(), next = target(choice, from);
      if (samePreferences(next, from)) { settle(choice, true); return; }
      madeOn ??= from.pins;
      const result = await send(choice, next, held.revision, at);
      if (result === null) return;
      if (result.outcome === "saved") {
        accept(result.envelope);
        notice = "";
        handOver(from.pins);
        settle(choice, true);
        return;
      }
      const conflict = result.outcome === "conflict";
      const accepted = await recover(choice, at);
      if (accepted === null) return;
      if (!accepted) { abandon(choice, result.outcome === "unknown" ? WORDS.unknownUnread : WORDS.unread); return; }
      if (conflict && !conflicted) {
        conflicted = true;
        // A reorder is sent again only on the favourites and the order it was made on.
        if (choice.kind !== "reorder" || samePins(madeOn, base().pins)) continue;
        notice = WORDS.reorder;
        settle(choice, false);
        return;
      }
      notice = conflict ? WORDS.conflict : result.outcome === "refused" ? WORDS.refused : result.outcome === "unknown" ? WORDS.unknown : WORDS.failed;
      settle(choice, false);
      return;
    }
  }
  return {
    // An accepted login. The cache is read and nothing is mounted.
    begin() {
      if (session) return;
      session = true; generation += 1;
      held = null; editable = false; persistent = true; mounted = false; ended = false; reading = false; again = false; outside = false;
      readNotice = ""; notice = "";
      value = store().cache()?.preferences ?? defaultPreferences();
    },
    // The session ended. The view was ended before this, so the renderer prints nothing for these rejections.
    end() {
      if (!session) return;
      session = false; generation += 1;
      const open = [active, ...waiting.splice(0)].filter(Boolean);
      active = null;
      for (const choice of open) settle(choice, false);
      held = null; editable = false; mounted = false; ended = false; reading = false; again = false; outside = false;
      readNotice = ""; notice = "";
      value = defaultPreferences();
    },
    read,
    // Reload: the save notice goes and the service is read again.
    reload() { if (notice) { notice = ""; host.report(); } return read(); },
    // The catalogue's first read ended: mount if that was waited for.
    settle() { if (session) tryMount(); },
    pin: (id, pinned) => enqueue({ kind: "pin", id, pinned, entries: host.entries }),
    reorder: ids => enqueue({ kind: "reorder", ids: [...ids] }),
    // The list form and the tab apply to the page at once and are saved in the background.
    view(view) { if (session) enqueue({ kind: "view", view }).catch(() => {}); },
    group(group) { if (session) enqueue({ kind: "group", group }).catch(() => {}); },
    // A storage event for the cache. It is a notification only: the service is read again.
    storage() { if (session) void read(); },
    get value() { return value; },
    get mounted() { return mounted; },
    // Whether the launcher waits for the first read of this session to end.
    get awaited() { return session && !mounted; },
    get notices() { return [readNotice, notice].filter(Boolean); }
  };
}
