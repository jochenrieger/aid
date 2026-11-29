// Session history and retained history timelines, plus the "since you last
// opened" strip and the trend-hint state read by Services rows and Evidence.
import { SOURCE_NAMES, absolute, age } from "./model.js";
import { emptyHistory, updateHistory, HISTORY_REASONS, HISTORY_SOURCE_IDS } from "./history-model.js";
import {
  RETAINED_UNAVAILABLE, HISTORY_KINDS, HISTORY_DOMAINS, HISTORY_BASELINE, historyValue, observationSpan,
  retainedRows, retainedRowText, historyWindow, historyWindowText, historyToggleLabel, retainedWindowText,
  retainedCount, retainedStatements, settleSeen, stripShown, stripText, historySourceState, retainedStatusTone
} from "./history-view.js";
import { TREND_WORDING, trendIndex, sessionIndex, sessionAdded, trendShown, trendHint, missingSelectionDetail } from "./trend-model.js";
import { create, text, toneMark, ordered, visible } from "./dom-helpers.js";

const TREND_NOUNS = { listener: "listener", project: "project", exposure: "route", container: "container" };

export function mountHistorySection(ui, { client, getState, render, announce }) {
  let history = emptyHistory();
  const historyViews = new Map();
  const historySources = new Map();
  // Both history lists open with their newest rows. Show more is a choice of
  // this page: a poll keeps it, closing the list, logging out or another
  // collector, host, boot or ledger ends it.
  let historyExpanded = false;
  let retainedExpanded = false;
  // Retained history: the client's view the rows were built from, the rows and
  // the choice they were last drawn for. After a collector restart the view
  // held at that moment stays hidden until a newer page is accepted.
  let retainedSource = null;
  let retainedAll = [];
  let retainedDrawn = null;
  let retainedWaiting = false;
  let retainedStale = null;
  // The view Retained changes shows in this render. It is decided before the
  // rows, because the trend hints read the same view.
  let shownView = null;
  // Trend hints: the index of the shown view, rebuilt only for a new view
  // object, and what the rows and the drawer of this render read. The state is
  // null while the preconditions of plan 014 do not hold.
  let trendCache = null;
  let trendState = null;
  let seenSettled = false;
  let stripAnnouncement = "";
  const retainedViews = new Map();

  // The session history and the retained history share one entry layout; its wording lives in history-view.js.
  function makeHistoryRow() {
    const element = create("li", "", "history-entry");
    const title = create("h3");
    const label = create("p", "", "literal history-label");
    const detail = create("p", "", "history-detail");
    const time = create("p", "", "history-time");
    element.append(title, label, detail, time);
    return { element, title, label, detail, time };
  }

  // The line above a history list and its Show more control; history-view.js words both.
  function drawHistoryWindow(line, toggle, lineText, shown) {
    line.hidden = !lineText;
    text(line, lineText);
    toggle.hidden = shown.toggle === null;
    text(toggle, historyToggleLabel(shown));
  }

  function renderHistory() {
    for (const id of HISTORY_SOURCE_IDS) {
      let nodes = historySources.get(id);
      if (!nodes) {
        const element = create("div");
        const title = create("dt", SOURCE_NAMES[id]);
        const status = create("dd", "", "history-source-state");
        const note = create("dd", "", "history-source-note");
        element.append(title, status, note);
        nodes = { element, status, note };
        historySources.set(id, nodes);
        ui["history-coverage"].append(element);
      }
      const source = history.sources[id];
      // The comparison state is current and takes a mark; the entries below are a dated record and keep their dots.
      const comparison = historySourceState(source);
      text(nodes.status, comparison.label);
      toneMark(nodes.status, comparison.tone);
      const omitted = source?.omittedListeners ? ` ${source.omittedListeners} unconfirmed ${source.omittedListeners === 1 ? "listener" : "listeners"} omitted.` : "";
      text(nodes.note, `${source?.reason ? HISTORY_REASONS[source.reason] : `Last source observation: ${absolute(source?.observedAt ?? null)}.`}${omitted}`);
    }
    const count = history.entries.length;
    const dropped = history.nextId - 1 > count;
    text(ui["history-count"], `${count} ${count === 1 ? "entry" : "entries"}${dropped ? " · oldest discarded" : ""}`);
    ui["history-empty"].hidden = count !== 0;
    // Only the rows of the window are drawn; an entry outside it keeps no element.
    const shown = historyWindow(history.entries, historyExpanded);
    drawHistoryWindow(ui["history-rows"], ui["history-more"], historyWindowText(shown, { entries: count }), shown);
    const ids = new Set(shown.shown.map(entry => entry.id));
    for (const [id, row] of historyViews) if (!ids.has(id)) { row.element.remove(); historyViews.delete(id); }
    ordered(ui["history-entries"], shown.shown.map(entry => {
      let row = historyViews.get(entry.id);
      if (!row) {
        row = makeHistoryRow();
        row.element.dataset.historyId = String(entry.id);
        historyViews.set(entry.id, row);
      }
      row.element.dataset.gap = String(entry.kind === "observation-gap");
      text(row.title, `${HISTORY_KINDS[entry.kind]} · ${HISTORY_DOMAINS[entry.domain]}`);
      text(row.label, entry.label);
      const before = historyValue(entry.domain, entry.before), after = historyValue(entry.domain, entry.after);
      const detail = entry.kind === "baseline-established" ? HISTORY_BASELINE
        : before && after ? `${before} → ${after}` : after || before;
      text(row.detail, detail);
      text(row.time, `${SOURCE_NAMES[entry.sourceId]} · ${observationSpan(entry)} Detected in this browser: ${absolute(entry.detectedAt)}.`);
      return row.element;
    }));
  }

  function clearRetained() {
    retainedSource = null;
    // The hints read the same view, so their index and state go with it.
    shownView = null;
    trendCache = null;
    trendState = null;
    retainedAll = [];
    retainedExpanded = false;
    retainedDrawn = null;
    retainedViews.clear();
    ui["retained-entries"].replaceChildren();
    ui["retained-more"].hidden = true;
    ui["retained-rows"].hidden = true;
    text(ui["retained-rows"], "");
    ui["history-strip"].hidden = true;
    text(ui["history-strip-text"], "");
    stripAnnouncement = "";
  }

  // Runs before the rows render: the disclosure and the trend hints show the same view.
  function decideShownView(nextState) {
    const held = nextState.history;
    if (nextState.restart) {
      // A restarted collector may have rewritten the ledger's tail, so the rendered view and the strip go until a newer page is accepted.
      clearRetained();
      retainedWaiting = true;
      retainedStale = held.view;
    } else if (retainedWaiting && held.view !== retainedStale) {
      retainedWaiting = false;
      retainedStale = null;
    }
    shownView = retainedWaiting ? null : held.view;
  }

  // Once per render, before the rows: whether the retained view is read at all, and with what.
  function prepareTrend(nextState) {
    const held = nextState.history;
    if (!trendShown({ view: shownView, failed: held.failed, receivedAt: held.receivedAt, snapshotReceivedAt: nextState.receivedAt })) {
      trendState = null;
      return;
    }
    // Every accepted page is a new view object; the index is rebuilt only then.
    if (trendCache?.view !== shownView) trendCache = { view: shownView, index: trendIndex(shownView) };
    trendState = { index: trendCache.index, session: sessionIndex(history), receivedAt: held.receivedAt, now: nextState.now };
  }

  function renderRetained(nextState) {
    const held = nextState.history;
    // Once per session, when a trigger's paging rounds have first ended on an available view: count against the saved position, then advance it.
    // An unavailable view settles nothing, so a restart that makes history available later still does. settled stays true once set, so a run still paging is waited out.
    if (held.settled && !held.pending && !seenSettled && shownView?.available) {
      seenSettled = true;
      const seen = settleSeen({ view: shownView, storage: () => window.localStorage });
      text(ui["history-seen-notice"], seen.notice);
      ui["history-seen-notice"].hidden = !seen.notice;
      if (stripShown(seen.counts)) {
        stripAnnouncement = stripText(seen.counts);
        text(ui["history-strip-text"], stripAnnouncement);
        ui["history-strip"].hidden = false;
      }
    }
    // Every accepted page is a new view object; the rows are rebuilt only then.
    if (shownView !== retainedSource) {
      // Another ledger, host or mode is another record: its list opens with the newest rows again.
      if (retainedSource && ["ledgerId", "hostId", "mode"].some(key => shownView?.[key] !== retainedSource[key])) retainedExpanded = false;
      retainedSource = shownView;
      retainedAll = shownView?.available ? retainedRows(shownView.entries) : [];
      retainedDrawn = null;
    }
    if (retainedDrawn !== retainedExpanded) {
      retainedDrawn = retainedExpanded;
      // Only the rows of the window are drawn; a row outside it keeps no element.
      const shown = historyWindow(retainedAll, retainedExpanded);
      drawHistoryWindow(ui["retained-rows"], ui["retained-more"], retainedWindowText(shownView, shown), shown);
      const keys = new Set(shown.shown.map(row => row.key));
      for (const [key, item] of retainedViews) if (!keys.has(key)) { item.element.remove(); retainedViews.delete(key); }
      ordered(ui["retained-entries"], shown.shown.map(row => {
        let item = retainedViews.get(row.key);
        if (!item) {
          item = makeHistoryRow();
          retainedViews.set(row.key, item);
        }
        const content = retainedRowText(row);
        item.element.dataset.gap = String(content.gap);
        text(item.title, content.title);
        item.label.hidden = !content.label;
        text(item.label, content.label);
        text(item.detail, content.detail);
        text(item.time, content.time);
        return item.element;
      }));
    }
    const count = retainedCount(shownView);
    ui["retained-count"].hidden = !count;
    text(ui["retained-count"], count);
    ui["retained-synthetic"].hidden = (held.view ?? nextState.snapshot).mode !== "fixture";
    const notices = [];
    if (retainedWaiting) notices.push("Collector restarted. Waiting for a new page of retained history.");
    else if (shownView && !shownView.available) notices.push(RETAINED_UNAVAILABLE[shownView.reason]);
    if (held.notice) notices.push(`${held.notice}.`);
    if (held.failed) notices.push(held.receivedAt ? `Retained history not refreshed since ${absolute(held.receivedAt)}.` : "Retained history not refreshed.");
    ui["retained-status"].hidden = notices.length === 0;
    text(ui["retained-status"], notices.join(" "));
    const retainedTone = retainedStatusTone({ view: shownView, waiting: retainedWaiting, notice: held.notice, failed: held.failed });
    toneMark(ui["retained-status"], retainedTone);
    // The count pill is a count and stays neutral, except where it says the history is unavailable.
    toneMark(ui["retained-count"], shownView && !shownView.available ? retainedTone : null);
    text(ui["retained-receipt"], held.receivedAt ? `Retained history received ${age(held.receivedAt, nextState.now)} (browser receipt)`
      : held.pending ? "Requesting retained history…" : "No retained history received yet");
    ui["retained-bounds"].hidden = !shownView?.available;
    text(ui["retained-bounds"], shownView?.available ? retainedStatements(shownView) : "");
    ui["retained-empty"].hidden = !shownView?.available || retainedAll.length !== 0;
  }

  // The hint of one record from the retained view, or null while it is not read.
  function hintFor(record, kind, snapshot) {
    if (!trendState) return null;
    const source = snapshot.sources.find(value => value.id === record.sourceId);
    return trendHint(trendState.index, {
      source: record.sourceId, entityId: record.id, noun: TREND_NOUNS[kind],
      sourceObservationTime: source.observationTime,
      now: trendState.now, session: trendState.session, receivedAt: trendState.receivedAt
    });
  }

  // The drawer sentence for one record: why the retained view is not read, what
  // it holds for a record that left the snapshot, or the detail of the row's hint.
  function trendDetail(record, kind, missing, snapshot) {
    if (!trendState) return TREND_WORDING.preconditions;
    return missing ? missingSelectionDetail(trendState.index, { source: record.sourceId, entityId: record.id, noun: TREND_NOUNS[kind] })
      : hintFor(record, kind, snapshot).detail;
  }

  // Show more and Show less of one history list. flip changes the list's choice and returns it.
  function toggleHistoryRows(list, line, toggle, flip) {
    const state = getState();
    if (!state?.active) return;
    const drawn = list.children.length;
    const expandedNow = flip();
    render(state);
    // Show more: focus follows to the first added row, so reading goes on where the list ended.
    const first = expandedNow ? list.children[drawn] : null;
    if (first) {
      first.tabIndex = -1;
      first.focus({ preventScroll: true });
    } else if (visible(toggle)) {
      // Show less: the control keeps focus and stays in view under the shorter list.
      toggle.focus({ preventScroll: true });
      toggle.scrollIntoView({ block: "nearest" });
    }
    announce(line.textContent);
  }

  // A closed list returns to its newest rows, and the rows drawn for Show more leave the page with it.
  ui["session-history"].addEventListener("toggle", () => {
    if (ui["session-history"].open || !historyExpanded) return;
    historyExpanded = false;
    const state = getState();
    if (state?.active) render(state);
  });
  // Opening the retained disclosure asks for a refresh; a run already in flight absorbs the request.
  ui["retained-history"].addEventListener("toggle", () => {
    const state = getState();
    if (ui["retained-history"].open) { if (state?.active) client.requestHistory(); return; }
    if (!retainedExpanded) return;
    retainedExpanded = false;
    if (state?.active) render(state);
  });
  ui["history-strip"].addEventListener("click", () => {
    if (!getState()?.active) return;
    ui["retained-history"].open = true;
    ui["retained-history"].querySelector("summary").focus();
  });
  ui["history-more"].addEventListener("click", () => toggleHistoryRows(ui["history-entries"], ui["history-rows"], ui["history-more"], () => (historyExpanded = !historyExpanded)));
  ui["retained-more"].addEventListener("click", () => toggleHistoryRows(ui["retained-entries"], ui["retained-rows"], ui["retained-more"], () => (retainedExpanded = !retainedExpanded)));

  return {
    updateSession(nextState) {
      const earlier = history;
      history = updateHistory(history, nextState);
      // A collector restart, or another collector, host or boot, starts the session list again and with it the choice to show more.
      if (nextState.restart || JSON.stringify(earlier.identity) !== JSON.stringify(history.identity)) historyExpanded = false;
      // The collector needs a moment to record what this render just saw, so the retained view is read again after the next successful poll.
      if (sessionAdded(earlier, history)) client.requestHistoryAfterPoll();
    },
    prepare(nextState) {
      decideShownView(nextState);
      prepareTrend(nextState);
    },
    render(nextState) {
      renderHistory();
      renderRetained(nextState);
    },
    hintFor,
    trendDetail,
    hasTrendNoun: kind => Boolean(TREND_NOUNS[kind]),
    trendNoun: kind => TREND_NOUNS[kind],
    takeStripAnnouncement() {
      const message = stripAnnouncement;
      stripAnnouncement = "";
      return message;
    },
    get hasStripAnnouncement() { return Boolean(stripAnnouncement); },
    clear() {
      history = emptyHistory();
      historyViews.clear();
      historySources.clear();
      historyExpanded = false;
      ui["session-history"].open = false;
      ui["history-coverage"].replaceChildren();
      ui["history-entries"].replaceChildren();
      text(ui["history-count"], "");
      text(ui["history-rows"], "");
      ui["history-rows"].hidden = true;
      ui["history-more"].hidden = true;
      ui["history-empty"].hidden = false;
      for (const notes of document.querySelectorAll(".history-notes")) notes.open = false;
      // The retained view and the strip go with the session. The saved last-seen position is public and stays.
      clearRetained();
      retainedWaiting = false;
      retainedStale = null;
      seenSettled = false;
      ui["retained-history"].open = false;
      ["retained-count", "retained-receipt", "retained-status", "retained-bounds", "history-seen-notice"].forEach(id => text(ui[id], ""));
      ["retained-count", "retained-synthetic", "retained-status", "retained-bounds", "retained-empty", "history-seen-notice"].forEach(id => { ui[id].hidden = true; });
      ["retained-count", "retained-status"].forEach(id => toneMark(ui[id], null));
    }
  };
}
