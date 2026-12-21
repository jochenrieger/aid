// Global Settings drawer: accessible from the top header rail across Work,
// Services, and Artifacts. Manages persistent Services source toggles and
// container runtime selection, Artifacts scan roots/exclusions/harness presets,
// plus direct navigation to Workspace setup and Saved names.
import {
  CONTAINER_RUNTIMES, CONTAINER_RUNTIME_LABELS, SERVICES_SOURCE_ITEMS,
  cloneServicesSettings, defaultServicesSettings, sameServicesSettings, servicesSettingsNotice
} from "./settings-model.js";
import {
  ARTIFACTS_HARNESS_ITEMS, ARTIFACTS_ROOT_MODES, ARTIFACTS_ROOT_MODE_LABELS,
  artifactsConfigNotice, cloneArtifactsConfig, defaultArtifactsConfig,
  missingWorkspaceRoots, sameArtifactsConfig
} from "./artifacts-config-model.js";
import { create, text, setHidden, outsideDialogRect, trapTab } from "./dom-helpers.js";

export function mountSettings(ui, { client, getState, onOpenWorkSetup, onOpenNames, announce }) {
  const dialog = ui["global-settings"];
  const openBtn = ui["settings-open"];
  const closeBtn = ui["close-settings"];
  const noticeEl = ui["settings-notice"];
  const statusEl = ui["settings-status"];
  const togglesEl = ui["settings-sources-list"];
  const runtimeSelect = ui["settings-container-runtime"];
  const saveBtn = ui["settings-save"];
  const resetBtn = ui["settings-reset"];
  const workSetupBtn = ui["settings-open-work-setup"];
  const namesBtn = ui["settings-open-names"];

  // Artifacts config section elements.
  const artifactsSection = ui["settings-artifacts-section"];
  const artNoticeEl = ui["settings-artifacts-notice"];
  const artStatusEl = ui["settings-artifacts-status"];
  const artRootsList = ui["settings-artifacts-roots"];
  const artRootPathInput = ui["settings-artifacts-root-path"];
  const artRootModeSelect = ui["settings-artifacts-root-mode"];
  const artRootDepthInput = ui["settings-artifacts-root-depth"];
  const artRootAddBtn = ui["settings-artifacts-root-add"];
  const artSyncBtn = ui["settings-artifacts-sync-workspaces"];
  const artExcludesList = ui["settings-artifacts-excludes"];
  const artExcludeInput = ui["settings-artifacts-exclude-input"];
  const artExcludeAddBtn = ui["settings-artifacts-exclude-add"];
  const artHarnessesEl = ui["settings-artifacts-harnesses"];
  const artSaveBtn = ui["settings-artifacts-save"];

  // Services settings state.
  let envelope = null;
  let problem = null;
  let draft = defaultServicesSettings();
  let loading = false;
  let saving = false;
  let loadSeq = 0;
  let statusText = "";

  // Artifacts config state.
  let artEnvelope = null;
  let artProblem = null;
  let artDraft = defaultArtifactsConfig();
  let artLoading = false;
  let artSaving = false;
  let artLoadSeq = 0;
  let artStatusText = "";

  let opener = openBtn;
  let returnOnArtifactsSave = false;

  // Populate static Services toggle rows and runtime options once.
  const checkboxes = new Map();
  for (const item of SERVICES_SOURCE_ITEMS) {
    const label = create("label", "", "settings-toggle");
    const input = create("input");
    input.type = "checkbox";
    input.id = `settings-source-${item.key}`;
    input.checked = true;
    input.addEventListener("change", () => {
      draft = cloneServicesSettings({
        ...draft,
        sources: { ...draft.sources, [item.key]: input.checked }
      });
      statusText = "";
      renderServices();
    });
    const copy = create("span", "", "settings-toggle-copy");
    copy.append(create("span", item.label, "settings-toggle-title"), create("span", item.detail, "settings-toggle-detail"));
    label.append(input, copy);
    togglesEl.append(label);
    checkboxes.set(item.key, input);
  }
  for (const rt of CONTAINER_RUNTIMES) {
    const opt = create("option", CONTAINER_RUNTIME_LABELS[rt] || rt);
    opt.value = rt;
    runtimeSelect.append(opt);
  }
  runtimeSelect.addEventListener("change", () => {
    draft = cloneServicesSettings({ ...draft, containerRuntime: runtimeSelect.value });
    statusText = "";
    renderServices();
  });

  // Populate static Artifacts mode options and harness checkboxes once.
  for (const mode of ARTIFACTS_ROOT_MODES) {
    const opt = create("option", ARTIFACTS_ROOT_MODE_LABELS[mode] || mode);
    opt.value = mode;
    artRootModeSelect.append(opt);
  }
  artRootModeSelect.addEventListener("change", () => {
    const mode = artRootModeSelect.value;
    if (mode === "shallow") artRootDepthInput.value = "0";
    else if (mode === "discover") artRootDepthInput.value = "7";
    else if (mode === "bundles") artRootDepthInput.value = "8";
    else if (mode === "protected") artRootDepthInput.value = "12";
  });

  const harnessCheckboxes = new Map();
  for (const item of ARTIFACTS_HARNESS_ITEMS) {
    const label = create("label", "", "settings-toggle");
    const input = create("input");
    input.type = "checkbox";
    input.id = `settings-harness-${item.id}`;
    input.checked = true;
    input.addEventListener("change", () => {
      const next = ARTIFACTS_HARNESS_ITEMS
        .map(h => h.id)
        .filter(id => id === item.id ? input.checked : artDraft.harnesses.includes(id));
      artDraft = cloneArtifactsConfig({ ...artDraft, harnesses: next });
      artStatusText = "";
      renderArtifacts();
    });
    const copy = create("span", "", "settings-toggle-copy");
    copy.append(create("span", item.label, "settings-toggle-title"), create("span", item.detail, "settings-toggle-detail"));
    label.append(input, copy);
    artHarnessesEl.append(label);
    harnessCheckboxes.set(item.id, input);
  }

  function committedSettings() {
    return envelope?.settings ? cloneServicesSettings(envelope.settings) : defaultServicesSettings();
  }

  function editable() {
    return Boolean(!loading && !saving && envelope?.available && envelope.reason === null);
  }

  function committedArtifactsConfig() {
    return artEnvelope?.config ? cloneArtifactsConfig(artEnvelope.config) : defaultArtifactsConfig();
  }

  function artifactsEditable() {
    return Boolean(!artLoading && !artSaving && artEnvelope?.available && artEnvelope.writable);
  }

  function renderServices() {
    const notice = servicesSettingsNotice(envelope, problem);
    text(noticeEl, notice);
    setHidden(noticeEl, !notice);
    text(statusEl, statusText);
    setHidden(statusEl, !statusText);

    const canEdit = editable();
    for (const [key, input] of checkboxes) {
      input.checked = Boolean(draft.sources[key]);
      input.disabled = !canEdit;
    }
    runtimeSelect.value = draft.containerRuntime;
    runtimeSelect.disabled = !canEdit;

    const dirty = !sameServicesSettings(draft, committedSettings());
    const isDefault = sameServicesSettings(draft, defaultServicesSettings());
    saveBtn.disabled = !canEdit || !dirty;
    saveBtn.setAttribute("aria-busy", String(saving));
    text(saveBtn, saving ? "Saving…" : "Save changes");
    resetBtn.disabled = !canEdit || isDefault;
  }

  function renderArtifacts() {
    const notice = artifactsConfigNotice(artEnvelope, artProblem);
    text(artNoticeEl, notice);
    setHidden(artNoticeEl, !notice);
    text(artStatusEl, artStatusText);
    setHidden(artStatusEl, !artStatusText);

    const canEdit = artifactsEditable();

    artRootsList.replaceChildren();
    if (artDraft.roots.length === 0) {
      const empty = create("li", "No scan folders yet. Add at least one before saving.", "settings-empty-row");
      artRootsList.append(empty);
    } else {
      artDraft.roots.forEach((root, index) => {
        const li = create("li", "", "settings-root-row");
        const main = create("div", "", "settings-root-main");
        const pathEl = create("code", root.path, "settings-root-path");
        const meta = create("span", `${ARTIFACTS_ROOT_MODE_LABELS[root.mode] || root.mode} · depth ${root.maxDepth}`, "settings-root-meta");
        main.append(pathEl, meta);
        const rmBtn = create("button", "Remove", "settings-chip-remove");
        rmBtn.type = "button";
        rmBtn.disabled = !canEdit || artDraft.roots.length <= 1;
        rmBtn.setAttribute("aria-label", `Remove folder ${root.path}`);
        rmBtn.addEventListener("click", () => {
          if (!artifactsEditable() || artDraft.roots.length <= 1) return;
          const nextRoots = artDraft.roots.filter((_, i) => i !== index);
          artDraft = cloneArtifactsConfig({ ...artDraft, roots: nextRoots });
          artStatusText = "";
          renderArtifacts();
        });
        li.append(main, rmBtn);
        artRootsList.append(li);
      });
    }

    artRootPathInput.disabled = !canEdit;
    artRootModeSelect.disabled = !canEdit;
    artRootDepthInput.disabled = !canEdit;
    artRootAddBtn.disabled = !canEdit;

    const missingWS = missingWorkspaceRoots(artDraft, artEnvelope?.workspaceRoots ?? []);
    setHidden(artSyncBtn, missingWS.length === 0);
    artSyncBtn.disabled = !canEdit || missingWS.length === 0;
    if (missingWS.length > 0) {
      text(artSyncBtn, missingWS.length === 1 ? "Add 1 workspace folder" : `Add ${missingWS.length} workspace folders`);
    }

    artExcludesList.replaceChildren();
    if (artDraft.exclude.length === 0) {
      const empty = create("li", "No exclusions of your own. The built-in safety exclusions always apply.", "settings-empty-row");
      artExcludesList.append(empty);
    } else {
      artDraft.exclude.forEach((pat, index) => {
        const li = create("li", "", "settings-chip");
        li.append(create("code", pat, "settings-chip-label"));
        const rmBtn = create("button", "×", "settings-chip-remove");
        rmBtn.type = "button";
        rmBtn.disabled = !canEdit;
        rmBtn.setAttribute("aria-label", `Remove exclusion ${pat}`);
        rmBtn.addEventListener("click", () => {
          if (!artifactsEditable()) return;
          const nextExclude = artDraft.exclude.filter((_, i) => i !== index);
          artDraft = cloneArtifactsConfig({ ...artDraft, exclude: nextExclude });
          artStatusText = "";
          renderArtifacts();
        });
        li.append(rmBtn);
        artExcludesList.append(li);
      });
    }
    artExcludeInput.disabled = !canEdit;
    artExcludeAddBtn.disabled = !canEdit;

    const customHarnesses = Boolean(artEnvelope?.customHarnessRoots);
    for (const [id, input] of harnessCheckboxes) {
      input.checked = artDraft.harnesses.includes(id);
      input.disabled = !canEdit || customHarnesses;
    }

    const dirty = !sameArtifactsConfig(artDraft, committedArtifactsConfig()) || Boolean(artEnvelope && (!artEnvelope.exists || artEnvelope.legacySource));
    artSaveBtn.disabled = !canEdit || !dirty || artDraft.roots.length === 0;
    artSaveBtn.setAttribute("aria-busy", String(artSaving));
    text(artSaveBtn, artSaving ? "Saving…" : (artEnvelope?.legacySource ? "Save to the new settings file" : "Save Artifacts settings"));
  }

  function addRootFromInputs() {
    if (!artifactsEditable()) return;
    const rawPath = artRootPathInput.value.trim();
    if (!rawPath) {
      artStatusText = "Enter an absolute path or ~/folder to add a scan folder.";
      renderArtifacts();
      return;
    }
    if (artDraft.roots.some(r => r.path === rawPath)) {
      artStatusText = "That folder is already in the list.";
      renderArtifacts();
      return;
    }
    const mode = ARTIFACTS_ROOT_MODES.includes(artRootModeSelect.value) ? artRootModeSelect.value : "discover";
    const parsedDepth = Number.parseInt(artRootDepthInput.value, 10);
    const maxDepth = Number.isSafeInteger(parsedDepth) && parsedDepth >= 0 && parsedDepth <= 100 ? parsedDepth : (mode === "shallow" ? 0 : 7);
    artDraft = cloneArtifactsConfig({
      ...artDraft,
      roots: [{ path: rawPath, mode, maxDepth }, ...artDraft.roots]
    });
    artRootPathInput.value = "";
    artStatusText = "";
    renderArtifacts();
  }

  function addExcludeFromInput() {
    if (!artifactsEditable()) return;
    const pat = artExcludeInput.value.trim();
    if (!pat) return;
    if (pat === "." || pat === ".." || pat.includes("/") || pat.includes("\\")) {
      artStatusText = "Enter a single folder or file name, or a pattern such as *.bak. Paths are not accepted.";
      renderArtifacts();
      return;
    }
    if (artDraft.exclude.includes(pat)) {
      artStatusText = "That exclusion is already in the list.";
      renderArtifacts();
      return;
    }
    artDraft = cloneArtifactsConfig({
      ...artDraft,
      exclude: [...artDraft.exclude, pat]
    });
    artExcludeInput.value = "";
    artStatusText = "";
    renderArtifacts();
  }

  async function loadServices() {
    const seq = ++loadSeq;
    loading = true;
    problem = null;
    statusText = "";
    renderServices();
    const res = await client.readServicesSettings();
    if (seq !== loadSeq || !dialog.open || !getState()?.active) return;
    loading = false;
    if (!res) {
      renderServices();
      return;
    }
    if (res.problem) {
      problem = res.problem;
      envelope = null;
    } else {
      envelope = res;
      problem = null;
      draft = committedSettings();
    }
    renderServices();
  }

  async function loadArtifacts({ preserveDraft = false, keepStatus = false } = {}) {
    const seq = ++artLoadSeq;
    artLoading = true;
    artProblem = null;
    if (!keepStatus) artStatusText = "";
    renderArtifacts();
    const res = await client.readArtifactsConfig();
    if (seq !== artLoadSeq || !dialog.open || !getState()?.active) return;
    artLoading = false;
    if (!res) {
      renderArtifacts();
      return;
    }
    if (res.problem) {
      artProblem = res.problem;
      artEnvelope = null;
    } else {
      artEnvelope = res;
      artProblem = null;
      if (!preserveDraft) {
        artDraft = committedArtifactsConfig();
      }
    }
    renderArtifacts();
  }

  async function saveServices() {
    if (!editable()) return;
    const seq = loadSeq;
    saving = true;
    statusText = "";
    renderServices();
    const res = await client.saveServicesSettings({
      ifRevision: envelope.revision,
      settings: cloneServicesSettings(draft)
    });
    if (seq !== loadSeq || !dialog.open || !getState()?.active) return;
    saving = false;
    if (res.outcome === "saved") {
      envelope = res.envelope;
      draft = committedSettings();
      statusText = "Services settings saved.";
      announce("Services settings saved");
      renderServices();
      return;
    }
    if (res.outcome === "conflict") {
      statusText = "Settings changed elsewhere. Reloading latest values…";
      renderServices();
      await loadServices();
      return;
    }
    if (res.outcome === "uncertain") {
      statusText = "AID could not confirm that the settings were saved to disk. Reloading…";
      renderServices();
      await loadServices();
      return;
    }
    if (res.outcome === "unavailable") {
      statusText = "Services settings could not be saved right now.";
    } else if (res.outcome === "refused") {
      statusText = "AID refused those settings.";
    } else if (res.outcome !== "cancelled") {
      statusText = "Could not confirm whether settings were saved.";
    }
    renderServices();
  }

  async function saveArtifacts() {
    if (!artifactsEditable()) return;
    const seq = artLoadSeq;
    artSaving = true;
    artStatusText = "";
    renderArtifacts();
    const res = await client.saveArtifactsConfig({
      ifRevision: artEnvelope.revision,
      config: cloneArtifactsConfig(artDraft)
    });
    if (seq !== artLoadSeq || !dialog.open || !getState()?.active) return;
    artSaving = false;
    if (res.outcome === "saved") {
      artEnvelope = res.envelope;
      artDraft = committedArtifactsConfig();
      artStatusText = "Artifacts settings saved.";
      announce("Artifacts settings saved");
      renderArtifacts();
      if (returnOnArtifactsSave) close();
      return;
    }
    if (res.outcome === "conflict") {
      artStatusText = "Artifacts settings changed on disk. Your edits were kept; review and click Save again to overwrite, or close to discard.";
      renderArtifacts();
      await loadArtifacts({ preserveDraft: true, keepStatus: true });
      return;
    }
    if (res.outcome === "uncertain") {
      artStatusText = "AID could not confirm that the Artifacts settings were saved to disk. The current settings are shown.";
      renderArtifacts();
      await loadArtifacts({ preserveDraft: false, keepStatus: true });
      return;
    }
    if (res.outcome === "scan-running") {
      artStatusText = "Artifacts settings cannot be saved while a scan or another Artifacts action is running.";
    } else if (res.outcome === "invalid") {
      artStatusText = "Not saved. Scan folders must be real folders (no symbolic links), must not hold credentials and must not overlap AID's own folders. Exclusions must be names or patterns such as *.bak.";
    } else if (res.outcome === "unavailable") {
      artStatusText = "Artifacts settings could not be saved right now.";
    } else if (res.outcome === "refused") {
      artStatusText = "AID refused those Artifacts settings.";
    } else if (res.outcome !== "cancelled") {
      artStatusText = "Could not confirm whether Artifacts settings were saved.";
    }
    renderArtifacts();
  }

  function open(origin = openBtn, { section = null, walkthrough = false, returnToArtifacts = false } = {}) {
    if (!getState()?.active || dialog.open) return;
    opener = origin ?? openBtn;
    returnOnArtifactsSave = returnToArtifacts;
    for (const group of dialog.querySelectorAll(".settings-group")) {
      group.hidden = walkthrough && group.getAttribute("aria-labelledby") !== `settings-${section}-heading`;
    }
    dialog.showModal();
    dialog.scrollTop = 0;
    closeBtn.focus({ preventScroll: true });
    if (!walkthrough || section === "services") void loadServices();
    if (!walkthrough || section === "artifacts") void loadArtifacts();
    if (!walkthrough && section === "artifacts" && artifactsSection) {
      artifactsSection.scrollIntoView({ block: "start", behavior: "instant" });
    }
  }

  function close({ focus = true } = {}) {
    const wasOpen = dialog.open;
    loadSeq++;
    artLoadSeq++;
    loading = false;
    saving = false;
    artLoading = false;
    artSaving = false;
    statusText = "";
    artStatusText = "";
    if (wasOpen) dialog.close();
    if (wasOpen && focus && getState()?.active) {
      (opener?.isConnected && !opener.disabled ? opener : openBtn).focus({ preventScroll: true });
    }
  }

  openBtn.addEventListener("click", () => open(openBtn));
  closeBtn.addEventListener("click", () => close());
  saveBtn.addEventListener("click", () => { void saveServices(); });
  resetBtn.addEventListener("click", () => {
    if (!editable()) return;
    draft = defaultServicesSettings();
    statusText = "";
    renderServices();
  });
  artRootAddBtn.addEventListener("click", addRootFromInputs);
  artRootPathInput.addEventListener("keydown", event => {
    if (event.key === "Enter") { event.preventDefault(); addRootFromInputs(); }
  });
  artSyncBtn.addEventListener("click", () => {
    if (!artifactsEditable()) return;
    const missing = missingWorkspaceRoots(artDraft, artEnvelope?.workspaceRoots ?? []);
    if (missing.length === 0) return;
    const added = missing.map(path => ({ path, mode: "discover", maxDepth: 7 }));
    artDraft = cloneArtifactsConfig({ ...artDraft, roots: [...added, ...artDraft.roots] });
    artStatusText = "";
    renderArtifacts();
  });
  artExcludeAddBtn.addEventListener("click", addExcludeFromInput);
  artExcludeInput.addEventListener("keydown", event => {
    if (event.key === "Enter") { event.preventDefault(); addExcludeFromInput(); }
  });
  artSaveBtn.addEventListener("click", () => { void saveArtifacts(); });
  workSetupBtn.addEventListener("click", () => {
    close({ focus: false });
    onOpenWorkSetup?.();
  });
  ui["settings-open-walkthrough"].addEventListener("click", () => {
    close({ focus: false });
    onOpenWorkSetup?.(true);
  });
  namesBtn.addEventListener("click", () => {
    close({ focus: false });
    onOpenNames?.();
  });
  dialog.addEventListener("cancel", event => {
    event.preventDefault();
    close();
  });
  dialog.addEventListener("click", event => {
    if (event.target === dialog && outsideDialogRect(dialog, event)) close();
  });
  trapTab(dialog);

  function clear() {
    close({ focus: false });
    envelope = null;
    problem = null;
    draft = defaultServicesSettings();
    artEnvelope = null;
    artProblem = null;
    artDraft = defaultArtifactsConfig();
    statusText = "";
    artStatusText = "";
    artRootPathInput.value = "";
    artExcludeInput.value = "";
    artRootsList.replaceChildren();
    artExcludesList.replaceChildren();
    text(noticeEl, "");
    setHidden(noticeEl, true);
    text(statusEl, "");
    setHidden(statusEl, true);
    text(artNoticeEl, "");
    setHidden(artNoticeEl, true);
    text(artStatusEl, "");
    setHidden(artStatusEl, true);
    setHidden(artSyncBtn, true);
  }

  return {
    get isOpen() { return dialog.open; },
    open,
    close,
    clear
  };
}
