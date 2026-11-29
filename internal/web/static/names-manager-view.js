// Saved names drawer: lists every name the service holds, with inline
// Rename/Edit, Choose record, and Remove panels.
import { absolute } from "./model.js";
import { HIDING_PAUSED_SAVE, hiddenSaveRefused, sentEdit } from "./hiding-view.js";
import { openNameForm, settleNameForm, validateName, validateSettings } from "./names-model.js";
import {
  GONE_DRAFT, GONE_RESOLUTION, GONE_SETTINGS_DRAFT, HIDDEN_BY_DEFAULT, NAME_PROBLEMS, PROCESS_NOTE_PREFIX,
  editingPause, goneNameText, managerCountText, managerEmptyText, managerIntroText, managerRows,
  nameOutcomeText, namesNotice, removeSettingsText, settingsProblemText, targetChoices
} from "./names-view.js";
import {
  create, text, toneMark, icon, button, ordered, setEnabled, enabled,
  outsideDialogRect, trapTab, draftOf, cleanDraft, showBase, makeField, makeHiddenField
} from "./dom-helpers.js";

const NAMES_WINDOW = 50;
const TARGET_WINDOW = 30;
const PANEL_ACTIONS = { rename: "save", remove: "remove", target: "reassociate" };

export function mountNamesManager(ui, { client, services, getState, getNames, ensureNamesProjected, render }) {
  const namesRows = new Map();
  let namesShown = NAMES_WINDOW;
  let namesPanel = null;

  function closeNamesPanel() {
    namesPanel?.element.remove();
    namesPanel = null;
  }

  // Leaves the open row panel. Focus returns to the control that opened it, or to the list's first control when its row is gone.
  function leaveNamesPanel() {
    const { nameId, mode } = namesPanel;
    closeNamesPanel();
    renderNames();
    (namesRows.get(nameId)?.buttons[mode] ?? ui["close-names"]).focus({ preventScroll: true });
  }

  function closeNames({ focus = true } = {}) {
    const wasOpen = ui["names-manager"].open;
    closeNamesPanel();
    namesShown = NAMES_WINDOW;
    namesRows.clear();
    ui["names-filter"].value = "";
    ui["names-list"].replaceChildren();
    for (const id of ["names-intro", "names-notice", "names-count", "names-empty", "names-action-status"]) text(ui[id], "");
    if (wasOpen) ui["names-manager"].close();
    if (wasOpen && focus && getState()?.active) ui["names-open"].focus({ preventScroll: true });
  }

  function openNames() {
    const state = getState();
    if (!state?.active || !state.snapshot || ui["names-manager"].open) return;
    // Opening asks for a fresh read; one already in flight answers it.
    ensureNamesProjected();
    client.requestNames();
    ui["names-manager"].showModal();
    renderNames();
    ui["names-manager"].scrollTop = 0;
    ui["close-names"].focus({ preventScroll: true });
  }

  function makeNamesRow(nameId) {
    const element = create("li", "", "names-row");
    const head = create("div", "", "names-row-head");
    const title = create("h3", "", "names-name");
    title.append(create("bdi"));
    const kind = create("span", "", "names-kind");
    head.append(title, kind);
    // A process entry also states its note, its hidden choice and, under its identity, the scope of its settings.
    const note = create("p", "", "names-note");
    const hidden = create("p", HIDDEN_BY_DEFAULT, "names-hidden");
    hidden.prepend(icon("eye-off"));
    const resolution = create("p", "", "names-resolution");
    const identity = create("p", "", "names-identity literal");
    const scope = create("p", "", "names-scope");
    const saved = create("p", "", "names-saved");
    const actions = create("div", "", "names-actions");
    const buttons = {};
    for (const [mode, label] of [["rename", "Rename"], ["target", "Choose record"], ["remove", "Remove"]]) {
      buttons[mode] = button(label, () => toggleNamesPanel(nameId, mode), "names-action");
      actions.append(buttons[mode]);
    }
    element.append(head, note, hidden, resolution, identity, scope, saved, actions);
    return { element, title: title.firstChild, kind, note, hidden, resolution, identity, scope, saved, actions, buttons };
  }

  // A row panel holds the revision of the name it was opened on, as a name form does.
  // The panels of a process entry act on the settings of a program: each states the scope line, Edit holds the name, the note
  // and the hidden choice.
  function makeNamesPanel(row, mode) {
    const element = create(mode === "remove" ? "div" : "form", "", "names-panel");
    const settings = row.kind === "process";
    const panel = { nameId: row.nameId, kind: row.kind, settings, mode, name: row.name, form: openNameForm(row.row), element, input: null, noteInput: null, hiddenInput: null, removal: null, scope: null, note: "", diverged: false, pending: false, choice: null, drawn: null };
    if (settings) panel.scope = create("p", row.scope, "names-panel-text names-panel-scope");
    const message = create("p", "", "names-panel-message");
    message.setAttribute("aria-live", "polite");
    panel.message = message;
    const actions = create("div", "", "names-actions");
    const cancel = panel.cancel = button("Cancel", () => { if (namesPanel === panel) leaveNamesPanel(); }, "names-action");
    if (mode === "rename") {
      const label = create("label", "Name");
      const input = create("input", "", "field-input");
      input.id = "names-rename";
      input.type = "text";
      input.autocomplete = "off";
      input.spellcheck = false;
      input.value = row.row.name;
      label.htmlFor = input.id;
      message.id = "names-rename-message";
      input.setAttribute("aria-describedby", message.id);
      panel.input = panel.focus = input;
      panel.confirm = create("button", settings ? "Save" : "Save name");
      panel.confirm.type = "submit";
      element.append(label, input);
      if (settings) {
        const noted = makeField("names-edit-note", "Note");
        noted.input.value = row.row.note;
        noted.input.setAttribute("aria-describedby", message.id);
        panel.noteInput = noted.input;
        // The scope line under the checkbox is its description, so the choice is made with its scope in view.
        const hidden = makeHiddenField("names-edit-hidden", panel);
        hidden.input.checked = row.row.hidden;
        panel.scope.id = "names-edit-scope";
        hidden.input.setAttribute("aria-describedby", `${panel.scope.id} ${message.id}`);
        panel.hiddenInput = hidden.input;
        element.append(noted.label, noted.input, hidden.label, panel.scope);
      }
    } else if (mode === "remove") {
      // The removal of a process entry says what goes with it; renderNames keeps the sentence to the entry's hidden choice.
      panel.removal = create("p", settings ? removeSettingsText(row.row.hidden) : "Removing deletes this saved name only. Nothing about the observed record changes.", "names-panel-text");
      element.append(panel.removal);
      if (settings) element.append(panel.scope);
      panel.confirm = panel.focus = button(settings ? "Remove" : "Remove name", () => { void runNamesPanel(); }, "");
    } else {
      element.append(create("p", settings
        ? "Select the program these settings belong to. Each program of a fresh observation that has no saved settings is offered once, with the processes it covers. The settings then cover every process started that way."
        : "Select the record this name belongs to. Only records of a fresh observation that have no saved name are offered.", "names-panel-text"));
      if (settings) element.append(panel.scope);
      const label = create("label", "Filter records");
      const filter = create("input", "", "field-input");
      filter.id = "names-target-filter";
      filter.type = "search";
      filter.autocomplete = "off";
      filter.spellcheck = false;
      label.htmlFor = filter.id;
      filter.addEventListener("input", renderNames);
      panel.filterLabel = label;
      panel.filter = filter;
      panel.list = create("div", "", "names-targets");
      panel.list.setAttribute("role", "radiogroup");
      panel.list.setAttribute("aria-label", settings ? "Programs these settings can be given to" : "Records this name can be given to");
      panel.list.addEventListener("change", event => {
        // A request in flight keeps the record it was sent for.
        if (panel.pending) {
          for (const radio of panel.list.querySelectorAll("input")) radio.checked = radio.value === panel.choice?.recordId;
          return;
        }
        const chosen = panel.offered?.find(choice => choice.recordId === event.target.value);
        // The selection keeps the binding the service gave for the record as it was shown.
        panel.choice = chosen ? { recordId: chosen.recordId, binding: chosen.binding } : null;
        panel.note = "";
        renderNames();
      });
      panel.more = create("p", "", "names-panel-text");
      panel.selected = create("p", "", "names-panel-text names-selected");
      panel.confirm = create("button", settings ? "Use this program" : "Use this record");
      panel.confirm.type = "submit";
      panel.focus = panel.confirm;
      element.append(label, filter, panel.list, panel.more, panel.selected);
    }
    if (mode !== "remove") element.addEventListener("submit", event => {
      event.preventDefault();
      void runNamesPanel();
    });
    actions.append(panel.confirm, cancel);
    element.append(actions, message);
    return panel;
  }

  function toggleNamesPanel(nameId, mode) {
    const opener = namesRows.get(nameId)?.buttons[mode];
    if (!getState()?.active || !opener || !enabled(opener)) return;
    const same = namesPanel?.nameId === nameId && namesPanel.mode === mode;
    closeNamesPanel();
    text(ui["names-action-status"], "");
    const row = same ? null : managerRows(getNames()).find(candidate => candidate.nameId === nameId);
    if (row) namesPanel = makeNamesPanel(row, mode);
    renderNames();
    // A record list opens on its first record; without one the confirm control says what is missing.
    (namesPanel ? namesPanel.list?.querySelector("input") ?? namesPanel.focus : opener).focus({ preventScroll: true });
  }

  // The records a name may be given to. An unchanged list keeps its nodes, so a poll takes no option from under the pointer.
  function renderTargetChoices(panel, row) {
    const names = getNames();
    const all = targetChoices(names, row.row);
    // A short list needs no filter, and a hidden one filters nothing.
    panel.filterLabel.hidden = panel.filter.hidden = all.total <= 8;
    if (panel.filter.hidden) panel.filter.value = "";
    const offered = panel.filter.value.trim() === "" ? all : targetChoices(names, row.row, panel.filter.value);
    // A selected record that is no longer offered as it was shown is no selection.
    if (panel.choice && !all.choices.some(choice => choice.recordId === panel.choice.recordId && choice.binding === panel.choice.binding)) {
      panel.choice = null;
      panel.note = "The selected record changed or is no longer offered. Select a record again.";
    }
    const shown = offered.choices.slice(0, TARGET_WINDOW);
    panel.offered = shown;
    const drawn = JSON.stringify(shown.map(choice => [choice.recordId, choice.title, choice.detail, choice.scope]));
    if (drawn !== panel.drawn) {
      panel.drawn = drawn;
      const focused = panel.list.contains(document.activeElement) ? document.activeElement.value : null;
      panel.list.replaceChildren(...shown.map(choice => {
        const label = create("label", "", "names-target");
        const radio = create("input");
        radio.type = "radio";
        radio.name = "names-target";
        radio.value = choice.recordId;
        const words = create("span");
        words.append(create("bdi", choice.title, "names-target-title"), create("span", choice.detail, "names-target-detail literal"));
        // A program is offered with the scope its settings would take.
        if (choice.scope) words.append(create("span", choice.scope, "names-target-scope"));
        label.append(radio, words);
        return label;
      }));
      if (focused !== null) [...panel.list.querySelectorAll("input")].find(radio => radio.value === focused)?.focus({ preventScroll: true });
    }
    for (const radio of panel.list.querySelectorAll("input")) radio.checked = radio.value === panel.choice?.recordId;
    const chosen = panel.choice ? all.choices.find(choice => choice.recordId === panel.choice.recordId) : null;
    text(panel.more, [offered.note, offered.choices.length > shown.length ? `Showing the first ${shown.length} of ${offered.choices.length} records. Filter to narrow the list.` : "",
      offered.total > 0 && offered.choices.length === 0 ? "No record matches this filter." : ""].filter(Boolean).join(" "));
    panel.more.hidden = panel.more.textContent === "";
    // The reported identity of the selected record is stated before the choice is confirmed.
    text(panel.selected, !chosen ? panel.settings ? "No program selected." : "No record selected."
      : panel.settings ? `The settings of “${row.name}” will belong to: ${chosen.title} · ${chosen.detail}. ${chosen.scope}`
        : `“${row.name}” will belong to: ${chosen.title} · ${chosen.detail}`);
    return Boolean(chosen);
  }

  function renderNames() {
    const state = getState();
    if (!ui["names-manager"].open || !state?.active) return;
    const names = getNames();
    const listed = names.status === "ready" || names.status === "read-only";
    const filter = ui["names-filter"].value;
    const filtering = filter.trim() !== "";
    const all = managerRows(names);
    const matching = filtering ? managerRows(names, filter) : all;
    const rows = matching.slice(0, namesShown);
    // The row of the open panel stays drawn whatever the filter and the window say, so its draft is kept.
    const pinned = namesPanel ? all.find(row => row.nameId === namesPanel.nameId) : null;
    // A rename panel whose name left the list keeps its unsaved text, read-only in its row, until the user dismisses it.
    let gone = null;
    if (namesPanel && !pinned) {
      const draft = namesPanel.input !== null && !cleanDraft(namesPanel);
      // Without readable names nothing is concluded, and names of another host or collector take the panel and its text with them.
      if (!listed) closeNamesPanel();
      // The panel's own edit was answered with this list, so runNamesPanel words what it came to. Otherwise the list shows
      // only that the name is not saved now: not who removed it, and nothing about an edit sent from here.
      else if (!namesPanel.pending) {
        if (draft) gone = namesPanel;
        else {
          text(ui["names-action-status"], goneNameText(namesPanel.name, namesPanel.mode, namesPanel.kind));
          closeNamesPanel();
        }
      }
    } else if (pinned && !rows.some(row => row.nameId === pinned.nameId)) rows.push(pinned);
    text(ui["names-intro"], listed ? managerIntroText(names) : "");
    ui["names-intro"].hidden = !listed;
    const notice = namesNotice(names) || (names.editable || names.status === "loading" ? "" : editingPause(names, state.uncertain));
    text(ui["names-notice"], notice);
    ui["names-notice"].hidden = notice === "";
    ui["names-filter"].parentNode.hidden = all.length === 0;
    const count = managerCountText(all.length, matching.length, Math.min(matching.length, namesShown), filtering);
    text(ui["names-count"], count);
    ui["names-count"].hidden = count === "";
    const empty = matching.length === 0 ? managerEmptyText(names, filtering) : "";
    text(ui["names-empty"], empty);
    ui["names-empty"].hidden = empty === "";
    ui["names-more"].hidden = matching.length <= namesShown;
    ui["names-action-status"].hidden = ui["names-action-status"].textContent === "";
    const ids = new Set(rows.map(row => row.nameId));
    if (gone) ids.add(gone.nameId);
    for (const [id, item] of namesRows) if (!ids.has(id)) { item.element.remove(); namesRows.delete(id); }
    const open = names.editable && !state.names.busy;
    const itemOf = nameId => {
      let item = namesRows.get(nameId);
      if (!item) {
        item = makeNamesRow(nameId);
        namesRows.set(nameId, item);
      }
      return item;
    };
    const elements = rows.map(row => {
      const item = itemOf(row.nameId);
      text(item.title, row.name);
      text(item.kind, row.kindLabel);
      item.note.hidden = row.note === "";
      text(item.note, row.note === "" ? "" : `${PROCESS_NOTE_PREFIX}${row.note}`);
      item.hidden.hidden = !row.hidden;
      text(item.resolution, row.resolution);
      toneMark(item.resolution, row.tone);
      item.identity.hidden = row.identity === "";
      text(item.identity, row.identity);
      item.scope.hidden = row.scope === "";
      text(item.scope, row.scope);
      item.saved.hidden = false;
      text(item.saved, `Saved ${absolute(row.savedAt)}`);
      const panel = namesPanel?.nameId === row.nameId ? namesPanel : null;
      // The settings of a program are edited together, so its first action is Edit.
      text(item.buttons.rename, row.kind === "process" ? "Edit" : "Rename");
      for (const [mode, node] of Object.entries(item.buttons)) {
        node.setAttribute("aria-label", `${node.textContent} ${row.name}`);
        node.setAttribute("aria-expanded", String(panel?.mode === mode));
        setEnabled(node, open && !panel?.pending);
      }
      if (panel) {
        if (panel.element.parentNode !== item.element) item.element.append(panel.element);
        // The name as the row states it now, for what the panel's edit is said to have come to.
        panel.name = row.name;
        const settled = settleNameForm(panel.form, row.row, panel.input ? draftOf(panel) : null);
        panel.form = settled.form;
        if (settled.value !== null) showBase(panel);
        panel.diverged = settled.diverged;
        // The scope line follows the observation while the panel is open, and the removal says what the entry holds now.
        if (panel.scope) text(panel.scope, row.scope);
        if (panel.settings && panel.removal) text(panel.removal, removeSettingsText(row.hidden));
        // The fields keep focus and take no text while their edit is in flight: the accepted answer closes the panel, so text typed meanwhile would be lost.
        if (panel.input) panel.input.readOnly = panel.pending;
        if (panel.noteInput) panel.noteInput.readOnly = panel.pending;
        // The records and the selection stay as they were sent until the answer is in.
        const chosen = panel.mode !== "target" || (!panel.pending && renderTargetChoices(panel, row));
        setEnabled(panel.confirm, open && !panel.pending && chosen);
        panel.element.setAttribute("aria-busy", String(panel.pending));
        text(panel.cancel, "Cancel");
        text(panel.message, [!panel.diverged ? "" : panel.settings ? "These settings were changed in another browser. Confirming acts on them as they are now."
          : `This name was changed in another browser and is now “${row.name}”. Confirming acts on that name.`,
          open || panel.pending ? "" : editingPause(names, state.uncertain), panel.note].filter(Boolean).join(" "));
      }
      return item.element;
    });
    if (gone) {
      // The row states the last name read and nothing the service no longer reports about it.
      const item = itemOf(gone.nameId);
      text(item.title, gone.name);
      text(item.resolution, GONE_RESOLUTION);
      toneMark(item.resolution, "off");
      item.identity.hidden = item.saved.hidden = item.note.hidden = item.hidden.hidden = item.scope.hidden = true;
      for (const [mode, node] of Object.entries(item.buttons)) {
        node.setAttribute("aria-expanded", String(gone.mode === mode));
        setEnabled(node, false);
      }
      if (gone.element.parentNode !== item.element) item.element.append(gone.element);
      gone.input.readOnly = true;
      if (gone.noteInput) gone.noteInput.readOnly = true;
      setEnabled(gone.confirm, false);
      gone.element.setAttribute("aria-busy", "false");
      text(gone.cancel, "Dismiss");
      text(gone.message, [gone.settings ? GONE_SETTINGS_DRAFT : GONE_DRAFT, gone.note].filter(Boolean).join(" "));
      // The row keeps its place in the list and is not moved, so the field in it keeps focus.
      const at = [...ui["names-list"].children].indexOf(item.element);
      elements.splice(at < 0 ? elements.length : Math.min(at, elements.length), 0, item.element);
    }
    ordered(ui["names-list"], elements);
  }

  // One edit from a row panel. The panel closes only on the service's accepted answer; anything else keeps it and its draft.
  async function runNamesPanel() {
    const state = getState();
    const names = getNames();
    const panel = namesPanel;
    if (!panel || panel.pending || !state?.active || !enabled(panel.confirm)) return;
    const row = names.rows.find(candidate => candidate.nameId === panel.nameId);
    if (!row) return;
    const checked = panel.mode !== "rename" ? null : panel.settings ? validateSettings(panel.input.value, panel.noteInput.value, panel.hiddenInput.checked) : validateName(panel.input.value);
    if (checked?.problem) {
      const field = panel.settings && checked.field === "note" ? panel.noteInput : panel.input;
      field.setAttribute("aria-invalid", "true");
      panel.note = panel.settings ? settingsProblemText(checked) : NAME_PROBLEMS[checked.problem];
      renderNames();
      field.focus({ preventScroll: true });
      return;
    }
    // While hiding is paused Edit sets no hidden choice either; clearing one and saving beside one are sent.
    if (panel.mode === "rename" && panel.settings && hiddenSaveRefused(services.processProjection?.suspended, row.hidden === true, checked)) {
      panel.note = HIDING_PAUSED_SAVE;
      renderNames();
      panel.hiddenInput.focus({ preventScroll: true });
      return;
    }
    // The row states the saved name as it is now; confirming under the notice acts on that revision.
    if (panel.diverged) panel.form = openNameForm(row);
    panel.input?.removeAttribute("aria-invalid");
    panel.noteInput?.removeAttribute("aria-invalid");
    panel.note = "";
    panel.pending = true;
    const edit = { nameId: panel.nameId, ifRevision: panel.form.revision };
    // The names the edit is sent on, and the program this page confirmed for the entry, for what a change of its hidden choice says.
    const before = names;
    const program = row.record;
    const result = await (panel.mode === "remove" ? client.removeName(edit)
      : panel.mode !== "rename" ? client.reassociateName({ ...edit, recordId: panel.choice.recordId, expectedBinding: panel.choice.binding })
        : panel.settings ? client.replaceProcessSettings({ ...edit, name: checked.name, note: checked.note, hidden: checked.hidden })
          : client.renameName({ ...edit, name: checked.name }));
    const latest = getState();
    const latestNames = getNames();
    // An accepted change of the saved hidden choice (the checkbox, or Remove of a hidden entry) clears this page's session
    // choices for the entry's processes, whether or not the list is still open. Choose record changes no choice and
    // clears nothing. A logout ended every choice of the page already.
    let choice = "";
    if (panel.settings && latest?.active && latest.snapshot) {
      // Edit writes the ticked choice, Remove leaves none, and Choose record moves the entry with the choice it has.
      const settled = services.settleChoice(result, before, sentEdit(PANEL_ACTIONS[panel.mode], { nameId: panel.nameId, revision: edit.ifRevision }, panel.mode === "rename" ? checked.hidden === true : row.hidden === true, program));
      choice = settled.said;
      if (settled.change !== null) render(latest);
    }
    // A closed list, a logout or another panel ended this one meanwhile.
    if (namesPanel !== panel) return;
    panel.pending = false;
    const said = [nameOutcomeText(result, PANEL_ACTIONS[panel.mode], latestNames, panel.kind), choice].filter(Boolean).join(" ");
    if (result.outcome !== "saved") {
      panel.note = said;
      const corrected = result.outcome === "refused" && result.code === "note-invalid" && panel.noteInput ? panel.noteInput : panel.input;
      if (result.outcome === "refused" && (result.code === "name-invalid" || result.code === "note-invalid")) corrected?.setAttribute("aria-invalid", "true");
      renderNames();
      // The render ends a panel whose name is not listed any more; focus then rests on the list's first control.
      (namesPanel === panel ? corrected ?? panel.confirm : ui["close-names"]).focus({ preventScroll: true });
      return;
    }
    const mode = panel.mode;
    closeNamesPanel();
    text(ui["names-action-status"], `“${panel.name}”: ${said}`);
    renderNames();
    // Focus returns to the row's own control, or to the list's first control when the row is gone.
    (namesRows.get(panel.nameId)?.buttons[mode] ?? ui["close-names"]).focus({ preventScroll: true });
  }

  ui["names-open"].addEventListener("click", openNames);
  ui["close-names"].addEventListener("click", () => closeNames());
  // Escape leaves an open row panel first and gives focus back to the control that opened it; from the list itself it closes the list.
  ui["names-manager"].addEventListener("cancel", event => {
    event.preventDefault();
    if (!namesPanel) { closeNames(); return; }
    leaveNamesPanel();
  });
  let namesBackdropPress = false;
  ui["names-manager"].addEventListener("mousedown", event => { namesBackdropPress = event.target === ui["names-manager"] && outsideDialogRect(ui["names-manager"], event); });
  ui["names-manager"].addEventListener("click", event => {
    const pressed = namesBackdropPress; namesBackdropPress = false;
    if (event.detail > 0 && pressed && event.target === ui["names-manager"] && outsideDialogRect(ui["names-manager"], event) && !namesPanel?.pending) closeNames();
  });
  ui["names-filter"].addEventListener("input", () => { namesShown = NAMES_WINDOW; renderNames(); });
  ui["names-more"].addEventListener("click", () => {
    const drawn = ui["names-list"].children.length;
    namesShown += NAMES_WINDOW * 4;
    renderNames();
    // Focus follows to the first added row, so reading goes on where the list ended.
    const first = ui["names-list"].children[drawn];
    if (first) { first.tabIndex = -1; first.focus({ preventScroll: true }); }
  });
  trapTab(ui["names-manager"]);

  return {
    get open() { return ui["names-manager"].open; },
    get pending() { return Boolean(namesPanel?.pending); },
    openDialog: openNames,
    close: closeNames,
    closePanel: closeNamesPanel,
    render: renderNames
  };
}
