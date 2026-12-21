// Command palette dialog: keyboard navigation, modal guards, Work/Services/Artifacts
// jumps, and read-only copy verbs. Never starts or stops any local server.
import { searchableInventory } from "./artifacts-model.js";
import { paletteResults, paletteVerbs, paletteState, paletteReduce, paletteCountText, paletteRows } from "./palette-model.js";
import { create, text, visible } from "./dom-helpers.js";

const PALETTE_KEYS = new Map([
  ["ArrowDown", { type: "move", delta: 1 }], ["ArrowUp", { type: "move", delta: -1 }],
  ["Home", { type: "home" }], ["End", { type: "end" }], ["Escape", { type: "close" }]
]);
const COPY_ANNOUNCEMENTS = {
  "copy-address": "Address copied",
  "copy-directory": "Directory copied",
  "copy-bundle-id": "Bundle ID copied",
  "copy-path": "Path copied",
  "copy-work-command": "Command copied"
};

export function mountPalette(ui, {
  client, services, evidence, namesManager, workView, artifactsView,
  getState, getNames, getArtifactsState, getWorkspace, ensureNamesProjected,
  switchWorkspace, captureTextSelection, areaSelection, render, announce, resetLastAnnouncement
}) {
  const $ = id => document.getElementById(id);
  // The command palette lives in this page's memory only: the reducer state, the
  // results for its query, the element focus returns to and what the list shows.
  let palette = paletteState();
  let paletteList = null;
  let paletteOrigin = null;
  let paletteDrawn = "";
  let paletteFailed = null;
  let paletteRun = 0;

  // Decided once: the modifier the opener names. Both Cmd-K and Ctrl-K open the palette on every platform.
  const paletteName = `Search and commands (${/mac|iphone|ipad/i.test(navigator.userAgentData?.platform || navigator.platform || "") ? "Cmd" : "Ctrl"}-K)`;
  ui["palette-open"].setAttribute("aria-label", paletteName);
  ui["palette-open"].title = paletteName;

  // The same arguments renderRegister gives the overview and the visibility, for the palette's query.
  function searchPalette() {
    const state = getState();
    const names = getNames();
    const context = { now: state.now, uncertain: state.uncertain, receivedAt: state.receivedAt };
    const model = services.overviewFor(state.snapshot, palette.query, context);
    const visibility = services.visibilityFor(state.snapshot, model, palette.query, context);
    return paletteResults({
      snapshot: state.snapshot, model, visibility, query: palette.query, context,
      aliases: names.scheduled,
      artifacts: searchableInventory(getArtifactsState()),
      work: workView.searchableWork()
    });
  }

  // Draws the rows the model lists for the stage, the current view and a failed copy.
  function renderPalette() {
    const rows = paletteRows(palette, paletteList, { view: services.view, area: getWorkspace(), failed: paletteFailed });
    const drawn = JSON.stringify(rows);
    const options = ui["palette-results"].getElementsByClassName("palette-option");
    // The active option is scrolled into view only when the highlight moved or the list changed.
    const moved = drawn !== paletteDrawn || options[palette.index]?.getAttribute("aria-selected") !== "true";
    // An unchanged list keeps its nodes, so a refresh does not take an option from under the pointer.
    if (drawn !== paletteDrawn) {
      paletteDrawn = drawn;
      let index = 0;
      ui["palette-results"].replaceChildren(...rows.map(row => {
        if (!row.option) {
          const node = create("div", row.label, row.className);
          node.setAttribute("role", "presentation");
          return node;
        }
        const node = create("div", "", "palette-option");
        node.id = `palette-option-${index}`;
        node.dataset.index = String(index++);
        node.setAttribute("role", "option");
        if (row.disabled) node.setAttribute("aria-disabled", "true");
        node.append(create("span", row.label, "palette-label"));
        if (row.badge) node.append(create("span", row.badge, "palette-badge"));
        // The states of the record's row, each with the mark of its tone.
        for (const status of row.states) {
          const chip = create("span", status.label, "palette-state");
          chip.dataset.mark = status.tone;
          node.append(chip);
        }
        node.append(create("span", row.meta, "palette-meta"));
        return node;
      }));
    }
    [...options].forEach((node, index) => node.setAttribute("aria-selected", String(index === palette.index)));
    const active = options[palette.index];
    ui["palette-input"].setAttribute("aria-expanded", String(options.length > 0));
    if (active) ui["palette-input"].setAttribute("aria-activedescendant", active.id);
    else ui["palette-input"].removeAttribute("aria-activedescendant");
    if (active && moved) active.scrollIntoView({ block: "nearest" });
  }

  // A render while the palette is open recomputed the page, so the results follow the same snapshot.
  function refreshPalette() {
    if (!ui.palette.open || !paletteList || !getState()?.active || !getState()?.snapshot) return;
    const previous = paletteList, stage = palette.stage;
    paletteList = searchPalette();
    palette = paletteReduce(palette, { type: "results", previous }, paletteList);
    // The status follows a list that changed under the reader: a chosen item that has left, or other matches in the
    // results. In the verbs stage it keeps what it says of the item, such as a copy that failed.
    if (palette.stage !== stage || (palette.stage === "results" && paletteList.total !== previous.total)) {
      text(ui["palette-status"], palette.stage === "verbs" ? `Actions for ${palette.item.label}` : paletteCountText(paletteList));
    }
    renderPalette();
  }

  function returnPaletteFocus(origin) {
    if (!getState()?.active) return;
    (visible(origin) ? origin : ui["palette-open"]).focus({ preventScroll: true });
  }

  // Closes the palette and clears its query and results. Logout and navigation leave focus to their own handling.
  function resetPalette({ focus = false } = {}) {
    const wasOpen = ui.palette.open;
    const origin = paletteOrigin;
    paletteRun += 1;
    paletteOrigin = null;
    palette = paletteState();
    paletteList = null;
    paletteDrawn = "";
    paletteFailed = null;
    ui["palette-input"].value = "";
    ui["palette-input"].setAttribute("aria-expanded", "false");
    ui["palette-input"].removeAttribute("aria-activedescendant");
    ui["palette-results"].replaceChildren();
    text(ui["palette-status"], "");
    if (wasOpen) ui.palette.close();
    if (wasOpen && focus) returnPaletteFocus(origin);
  }

  function openPalette() {
    const state = getState();
    if (!state?.active || !state.snapshot || ui.palette.open || workView.modalPending) return;
    // A drawer or Work dialog closes first and hands focus back to its opener, which is then where the palette returns it.
    if (evidence.open) evidence.dismiss();
    if (namesManager.open) namesManager.close();
    if (workView.setupDialogOpen) workView.closeSetupDialog();
    if (workView.modalOpen) workView.closeDetails();
    const active = document.activeElement;
    resetPalette();
    ensureNamesProjected();
    // The palette also searches the saved artifact inventory, which is read once for it.
    client.searchArtifacts();
    paletteOrigin = active && active !== document.body ? active : ui["palette-open"];
    paletteList = searchPalette();
    ui.palette.showModal();
    renderPalette();
    ui["palette-input"].focus({ preventScroll: true });
  }

  async function copyFromPalette(action) {
    const verb = paletteVerbs(action.item, { view: services.view, area: getWorkspace() }).find(candidate => candidate.id === action.verb);
    const run = paletteRun;
    let copied = true;
    try { await navigator.clipboard.writeText(verb.value); } catch { copied = false; }
    // A close, logout or restart during the write wins over this outcome.
    if (run !== paletteRun || !ui.palette.open) return;
    if (!copied) {
      // The palette stays open, so the outcome is said inside the modal dialog and shown on the verb.
      paletteFailed = action.verb;
      // Cleared first, so a repeated failure is spoken again.
      text(ui["palette-status"], "");
      text(ui["palette-status"], "Could not copy");
      renderPalette();
      return;
    }
    resetPalette({ focus: true });
    resetLastAnnouncement();
    announce(COPY_ANNOUNCEMENTS[action.verb] || "Copied");
  }

  function runPaletteAction(action) {
    if (action.verb.startsWith("copy-")) {
      void copyFromPalette(action);
      return;
    }
    // The page behind a modal dialog is inert, so the palette closes before the page moves.
    const origin = paletteOrigin;
    resetPalette();
    if (action.verb === "area") {
      switchWorkspace(action.area);
      $(`${action.area}-tab`).focus({ preventScroll: true });
      return;
    }
    if (action.verb === "open-work") {
      switchWorkspace("work");
      resetLastAnnouncement();
      if (workView.openEntry(action.item.id)) announce(`Opened ${action.item.label}`);
      else {
        announce("That Work entry is no longer listed");
        $("work-tab").focus({ preventScroll: true });
      }
      return;
    }
    if (action.verb === "open-bundle") {
      switchWorkspace("artifacts");
      resetLastAnnouncement();
      if (artifactsView.open(action.item.id)) announce(`Opened ${action.item.label}`);
      else {
        announce("That bundle is no longer listed");
        $("artifacts-tab").focus({ preventScroll: true });
      }
      return;
    }
    // Views and rows belong to the services area, so the page shows it before it moves there.
    if (getWorkspace() !== "services") switchWorkspace("services");
    if (action.verb === "switch") {
      services.setView(action.view);
      render(getState());
      services.focusHeading(action.view);
      return;
    }
    const row = services.jumpToRow(action.item);
    if (!row) {
      returnPaletteFocus(origin);
      return;
    }
    if (action.verb === "evidence") row.button.click();
    else if (action.verb === "expand") services.expandRow(row);
  }

  function paletteDispatch(event) {
    const state = getState();
    if (!ui.palette.open || !paletteList || !state?.active || !state.snapshot) return;
    const before = palette;
    paletteFailed = null;
    palette = paletteReduce(before, event, paletteList);
    if (palette.closed) { resetPalette({ focus: true }); return; }
    if (palette.action) { runPaletteAction(palette.action); return; }
    if (event.type === "query" || paletteList.query !== palette.query) {
      // Back can clear the query, so the field follows the state.
      if (ui["palette-input"].value !== palette.query) ui["palette-input"].value = palette.query;
      paletteList = searchPalette();
      text(ui["palette-status"], paletteCountText(paletteList));
    } else if (palette.stage !== before.stage) {
      text(ui["palette-status"], palette.stage === "verbs" ? `Actions for ${palette.item.label}` : paletteCountText(paletteList));
    } else if (event.type === "select") {
      // Nothing happened: the highlighted option is unavailable, and the status says why.
      const chosen = paletteRows(palette, paletteList, { view: services.view, area: getWorkspace(), failed: paletteFailed }).filter(row => row.option)[palette.index];
      if (chosen?.disabled) text(ui["palette-status"], chosen.meta);
    }
    renderPalette();
  }

  ui["palette-open"].addEventListener("click", openPalette);
  ui["palette-input"].addEventListener("input", () => {
    // A read that failed or was cancelled is tried again while the user keeps searching.
    if (ui["palette-input"].value.trim()) client.searchArtifacts();
    paletteDispatch({ type: "query", value: ui["palette-input"].value });
  });
  ui.palette.addEventListener("cancel", event => { event.preventDefault(); paletteDispatch({ type: "close" }); });
  // A press on the backdrop lands on the dialog itself; it closes the palette where no Escape key exists.
  // A drag that began in the field and ended outside the panel is a text selection, not a dismissal.
  let paletteBackdropPress = false;
  ui.palette.addEventListener("mousedown", event => { paletteBackdropPress = event.target === ui.palette; });
  ui.palette.addEventListener("click", event => { if (event.target === ui.palette && paletteBackdropPress) paletteDispatch({ type: "close" }); });
  // The field keeps focus while an option is pressed. Hovering never moves the highlight.
  ui["palette-results"].addEventListener("mousedown", event => event.preventDefault());
  ui["palette-results"].addEventListener("click", event => {
    const option = event.target.closest(".palette-option");
    if (!option) return;
    paletteDispatch({ type: "move", delta: Number(option.dataset.index) - palette.index });
    paletteDispatch({ type: "select", view: services.view, area: getWorkspace() });
  });
  let swallowEnterRepeats = false;
  ui.palette.addEventListener("keydown", event => {
    if (event.isComposing) return;
    // The field is the dialog's only control, so Tab stays on it.
    if (event.key === "Tab") { event.preventDefault(); return; }
    if (event.metaKey || event.ctrlKey || event.altKey || event.shiftKey) return;
    // Every record needs a query, so the field is never empty in the verbs stage: there Backspace steps back and keeps the query.
    const back = event.key === "Backspace" && (palette.stage === "verbs" || ui["palette-input"].value === "");
    const keyed = back ? { type: "back" } : event.key === "Enter" ? { type: "select", view: services.view, area: getWorkspace() } : PALETTE_KEYS.get(event.key);
    if (!keyed) return;
    event.preventDefault();
    // A held key moves the highlight but never chooses, steps back or closes twice.
    if (event.repeat && keyed.type !== "move") return;
    // An action chosen with Enter may hand focus to a button; the repeats of that same press must not activate it.
    if (keyed.type === "select") swallowEnterRepeats = true;
    paletteDispatch(keyed);
  });
  document.addEventListener("keydown", event => {
    if (swallowEnterRepeats && event.key === "Enter" && event.repeat) { event.preventDefault(); event.stopPropagation(); }
  }, true);
  document.addEventListener("keyup", event => { if (event.key === "Enter") swallowEnterRepeats = false; });
  document.addEventListener("keydown", event => {
    if (event.defaultPrevented || event.isComposing || event.altKey || event.shiftKey || !(event.metaKey || event.ctrlKey) || event.key?.toLowerCase() !== "k") return;
    if (!getState()?.active) return;
    // An open palette closes on the shortcut whatever the page holds; the browser's own binding never fires meanwhile.
    if (ui.palette.open) {
      event.preventDefault();
      if (!event.repeat) paletteDispatch({ type: "close" });
      return;
    }
    // Not while the token is typed, not during a pending modal save, and not over a text selection the page is holding for the reader.
    if (document.activeElement === ui.token || captureTextSelection() || areaSelection() || workView.modalPending) return;
    event.preventDefault();
    if (!event.repeat) openPalette();
  });

  return {
    get open() { return ui.palette.open; },
    show: openPalette,
    refresh: refreshPalette,
    reset: resetPalette
  };
}
