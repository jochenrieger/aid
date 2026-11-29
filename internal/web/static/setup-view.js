// Work-owned setup and organization UI. Drafts remain in session memory.
import { editable, providerReady, optionalText, trimText, validRelativePath, validText, workspaceRoots, walkthroughSteps, resumeWalkthrough } from "./setup-model.js";
import { LEGACY_PRESETS, assign, assignmentCount, assignmentFor, migrationPreview, organizationAdapters, removeNamespace, rename, reorder } from "./work-organization.js";

const el = (tag, text, cls) => { const n = document.createElement(tag); if (text != null) n.textContent = text; if (cls) n.className = cls; return n; };
const button = (text, run, disabled = false) => { const b = el("button", text); b.type = "button"; b.disabled = disabled; b.addEventListener("click", run); return b; };
const paragraph = text => el("p", text);
const code = text => el("code", text);
let fieldSeq = 0;
function field(label, input, hint = "") {
  const l = el("label", null, "setup-field");
  if (!input.hasAttribute("aria-label")) input.setAttribute("aria-label", label);
  l.append(el("span", label), input);
  if (hint) {
    const small = el("small", hint);
    small.id = `setup-hint-${++fieldSeq}`;
    input.setAttribute("aria-describedby", small.id);
    l.append(small);
  }
  return l;
}
function input(value = "", oninput = () => {}) { const n = el("input"); n.value = value; n.addEventListener("input", () => oninput(n.value)); return n; }
const check = (label, checked, change) => { const i = input(); i.type = "checkbox"; i.checked = checked; i.addEventListener("change", () => change(i.checked)); const l = el("label", null, "setup-check"); l.append(i, el("span", label)); return l; };
const steps = ["Workspace", "Connect", "Groups", "Projects", "Review"];
const notices = {
  conflict: "Another change was saved first. Current settings have been read again. Your draft remains; review and submit it explicitly. No change was replayed.",
  unknown: "The save was not confirmed. It may have been saved. Writes are paused while AID reads its current state; review that state before trying again.",
  failed: "AID could not save this change. Nothing was changed by this write.",
  refused: "AID refused this change. Nothing was changed by this write.",
  unavailable: "Private settings are unavailable or cannot take writes. The catalogue remains usable.",
  busy: "Another settings change is still pending."
};
const refusalWords = {
  "label-duplicate": "A group with that name already exists (names ignore case).",
  "label-invalid": "Use a group name of 1 to 80 UTF-8 bytes without control characters.",
  "namespace-limit": "The 64 group limit has been reached.",
  "binding-limit": "The 2,048 checkout limit has been reached.",
  "path-invalid": "Enter a full folder path, such as ~/Developer. Leave off any trailing slash.",
  missing: "AID could not find that folder. Check the spelling or copy its path from Finder.",
  "not-directory": "Choose the folder that contains your projects.",
  "forbidden-location": "Choose a dedicated project folder, such as ~/Developer. Your home folder and system folders cannot be workspaces.",
  "symlink-component": "A path component is a link. Enter the canonical folder path instead.",
  "not-owned": "Choose a folder owned by your macOS account.",
  "writable-by-others": "Choose a folder where only your macOS account has write permission.",
  "not-local": "Choose a folder on a local APFS or Mac OS Extended volume.",
  unreadable: "AID could not read this folder. Check its permissions or choose another folder.",
  "root-changed": "The workspace folder identity changed. Validate and confirm the intended folder again.",
  "root-overlap": "That folder overlaps an already registered workspace folder.",
  "root-limit": "The 16 workspace folder limit has been reached.",
  "folder-exists": "That folder is already included.",
  "folder-unknown": "That folder is no longer in the included list.",
  "folder-limit": "The 512 included folder limit has been reached.",
  "catalogue-refused": "AID could not register the current catalogue folder. Existing Work remains available."
};

export function mountSetup(root, client, { directory = () => null, presentation = () => null, sourceContext = () => null, changed = () => {}, opened = () => {}, refreshCatalogue = () => {}, openSettings, openProject } = {}) {
  let active = false, generation = 0, readTurn = 0, readPromise = null, pending = false, reading = false, currentStep = 0, isOpen = false;
  let guided = false, guideStep = null;
  const progressKey = "aid.walkthrough.step";
  let setup = null, organization = null, note = "", readProblem = false, modalKind = "", modalDraft = null;
  let draft = freshDraft(), runtime = null;
  let folderRevision = 0;
  let chooser = freshChooser(), chooserRequest = null;
  let searchState = freshSearch();
  const ready = () => providerReady(setup, runtime);
  const sourceIdentity = () => JSON.stringify([payload()?.workspace.root, payload()?.provider, runtime]);
  function freshChooser() { return { trail: [], page: null, selected: new Map(), exact: "", turn: 0, message: "" }; }
  function freshSearch() { return { rootId: "", query: "", result: null, message: "" }; }
  function resetFolderValidation() {
    folderRevision++;
    draft.validated = null;
    draft.confirmed = false;
    draft.folderError = "";
  }
  function invalidateScope() { mainNotices.clear(); chooser = { ...freshChooser(), turn: chooser.turn + 1 }; searchState = freshSearch(); draft.selected.clear(); resetFolderValidation(); if (modalKind === "project" && !modalDraft?.bindingId && dialog.open) dialog.close(); }
  const dialog = el("dialog", null, "setup-dialog"); dialog.setAttribute("aria-label", "Work settings change");
  dialog.tabIndex = -1;
  dialog.addEventListener("keydown", event => {
    if (event.key !== "Tab") return;
    const controls = [...dialog.querySelectorAll("input:not([disabled]), select:not([disabled]), button:not([disabled])")].filter(n => n.checkVisibility());
    const first = controls[0], last = controls.at(-1);
    if (event.shiftKey && (document.activeElement === first || document.activeElement === dialog)) { event.preventDefault(); last?.focus(); }
    else if (!event.shiftKey && (document.activeElement === last || document.activeElement === dialog)) { event.preventDefault(); first?.focus(); }
  });
  const panel = el("section", null, "setup-sheet"); panel.hidden = true;
  const top = el("div", null, "work-settings-bar"), title = el("h2", "My workspace");
  const settings = button("Work settings", () => { void open(); });
  settings.setAttribute("aria-expanded", "false");
  const walkthrough = button("Setup walkthrough", () => { void open(null, true); });
  top.append(title, walkthrough, settings); root.append(top, panel, dialog);
  let opener = null, dialogBackdropPress = false, modalSaving = false, pendingFocusControl = "";
  const modalBusy = () => pending || modalSaving;
  const outsideRect = (target, event) => {
    const rect = target.getBoundingClientRect();
    return event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom;
  };
  dialog.addEventListener("mousedown", event => { dialogBackdropPress = event.target === dialog && outsideRect(dialog, event); });
  dialog.addEventListener("click", event => {
    const pressed = dialogBackdropPress; dialogBackdropPress = false;
    if (event.detail > 0 && pressed && event.target === dialog && outsideRect(dialog, event) && !modalBusy()) dialog.close();
  });
  dialog.addEventListener("cancel", event => { if (modalBusy()) event.preventDefault(); });
  dialog.addEventListener("close", () => {
    modalKind = ""; modalDraft = null; dialog.replaceChildren();
    if (active) (opener?.isConnected ? opener : [...panel.querySelectorAll("button")].find(b => b.textContent === opener?.textContent) || settings).focus();
  });
  const mainNotices = new Map();
  const mainState = () => ({ ready: Boolean(!readProblem && setup?.available && sourceContext() !== null && runtime?.catalogueContext === sourceContext()), bindings: setup?.setup?.bindings ?? [] });
  const adapters = organizationAdapters(() => readProblem ? null : setup, () => readProblem ? null : organization, presentation, mainState);
  const payload = () => setup?.setup;
  const org = () => organization?.organization;
  const can = member => !pending && !reading && !readProblem && !chooserRequest && editable(member === "setup" ? setup : organization);
  function freshDraft() { return { path: "", title: "", validated: null, confirmed: false, folderError: "", mode: null, catalogue: "", suggestions: ["Work", "Internal", "Personal"].map(label => ({ label, selected: false })), selected: new Set(), migration: LEGACY_PRESETS.map(p => ({ ...p, selected: false })) }; }
  function notify() { adapters.refresh(); title.textContent = payload()?.workspace.title || "My workspace"; changed(); }
  // Private settings and current runtime reads, no polling. A revision conflict keeps the draft but cannot replay
  // it. Failed reads hide the overlay, rather than showing stale names as current.
  async function read() {
    if (!active || pending) return false;
    const version = generation, turn = ++readTurn;
    chooser.turn++;
    reading = true; render();
    const before = sourceIdentity();
    const run = (async () => {
      const [s, o, r] = await Promise.all([client.readSetup(), client.readWorkOrganization(), client.readSetupRuntime?.()]);
      if (!active || version !== generation || turn !== readTurn) return false;
      reading = false;
      readProblem = !s || !o || Boolean(s.problem || o.problem);
      if (s && !s.problem) setup = s;
      if (o && !o.problem) organization = o;
      runtime = r && !r.problem ? r : null;
      if (before !== sourceIdentity()) invalidateScope();
      notify(); render();
      return !readProblem;
    })();
    readPromise = run;
    try { return await run; }
    finally { if (readPromise === run) readPromise = null; }
  }
  async function mutate(operation, values, { preserveModal = false } = {}) {
    const member = ["saveOrganization", "createNamespace", "migrateOrganization"].includes(operation) ? "organization" : "setup";
    if (!active || !can(member)) return null;
    const version = generation;
    pending = true; note = "Saving…"; render();
    const result = await client.setupOperation(operation, { ifRevision: (member === "setup" ? setup : organization).revision, ...values });
    if (!active || version !== generation) return null;
    pending = false;
    if (result.outcome === "saved") {
      // Strip operation-only members; read payloads remain the exact envelopes.
      const { created: _created, skipped: _skipped, registered: _registered, ...envelope } = result.envelope;
      const before = sourceIdentity();
      if (member === "setup") setup = envelope; else organization = envelope;
      if (before !== sourceIdentity()) invalidateScope();
      note = (envelope.persistent ? "Saved." : "Saved in memory for this AID session only.");
      if (!preserveModal && dialog.open) dialog.close();
      notify(); render();
      return result.envelope;
    }
    if (result.outcome === "cancelled") return null;
    note = refusalWords[result.code] || notices[result.outcome] || notices.unknown;
    if (["unknown", "conflict", "failed", "refused"].includes(result.outcome)) {
      if (modalKind === "delete") modalDraft.confirm = false;
      const message = note;
      readProblem = true;
      await read();
      if (!active || version !== generation) return null;
      note = `${message}${readProblem ? " Current settings could not be read. Reload settings to continue." : ""}`;
    }
    render(); return null;
  }
  adapters.mainNotice = id => mainNotices.get(id) || "";
  adapters.canSelectMain = () => active && mainState().ready && ready() && can("setup");
  adapters.selectMain = async item => {
    mainNotices.delete(item.id);
    const version = generation;
    try {
      const current = () => active && version === generation && directory()?.projects.some(r => r.kind === "project" && r.record_key === item.record_key && r.id === item.id && r.repository === item.repository);
      if (!current() || !adapters.canSelectMain()) throw new Error("Reload Work settings and confirm the current provider before choosing a main folder.");
      let binding = adapters.binding(item);
      if (!binding) {
        const registered = await mutate("registerRecords", { rootId: payload().workspace.root.rootId, recordKeys: [item.record_key] });
        if (!registered || !current()) throw new Error(note || "Checkout registration was not confirmed.");
        await read();
        binding = adapters.binding(item);
      }
      if (!binding || !current() || !adapters.canSelectMain()) throw new Error("The current checkout binding could not be confirmed. Reload settings and retry.");
      if (!await mutate("selectMain", { bindingId: binding.bindingId })) throw new Error(note || "The main folder choice was not confirmed.");
      if (active && version === generation) { mainNotices.set(item.id, "Main folder saved."); changed(); }
    } catch (error) {
      if (active && version === generation) { mainNotices.set(item.id, error.message || "The main folder choice was not confirmed."); changed(); }
      throw error;
    }
  };
  adapters.editProject = (item, invoking) => {
    if (!active || !item || item.kind === "tool") return;
    if (!can("organization")) return;
    const b = adapters.binding(item);
    if (!b && (!ready() || !can("setup"))) return;
    projectEdit(item, b, invoking);
  };
  const saveOrg = (value, options) => mutate("saveOrganization", { organization: value }, options);
  function go(step) {
    if (guided) {
      guideStep = walkthroughSteps[step];
      try { localStorage.setItem(progressKey, guideStep); } catch { /* Keep progress for this session. */ }
    }
    chooser.turn++; pendingFocusControl = ""; currentStep = step; note = ""; render(true);
  }
  async function open(initialStep = null, walkthroughMode = false) {
    if (!active || isOpen) return;
    guided = walkthroughMode;
    isOpen = true; settings.disabled = true; settings.setAttribute("aria-expanded", "true"); panel.hidden = false; opened(true); currentStep = initialStep !== null ? initialStep : (payload()?.workspace.root ? 2 : 0);
    // A saved step only matters once the current root identity is verified.
    await read();
    while (active && isOpen && reading && readPromise) await readPromise;
    if (!active || !isOpen) return;
    if (guided) {
      try { guideStep = localStorage.getItem(progressKey); } catch { /* Use session progress. */ }
      currentStep = resumeWalkthrough(payload()?.workspace.root, guideStep);
    } else if (initialStep !== null) currentStep = initialStep;
    else currentStep = ready() ? 2 : payload()?.workspace.root ? 1 : 0;
    const savedPath = payload()?.workspace.root?.path;
    if (!draft.path && savedPath) {
      draft.path = savedPath;
      resetFolderValidation();
    }
    if (!draft.title) draft.title = payload()?.workspace.title || "";
    if (!draft.mode) draft.mode = payload()?.provider.desired?.mode || payload()?.provider.applied.mode || "bundled";
    if (!draft.catalogue) draft.catalogue = payload()?.provider.desired?.catalogueDirectory || payload()?.provider.applied.catalogueDirectory || "";
    render(true);
  }
  function close({ focus = true } = {}) {
    folderRevision++;
    chooser.turn++; pendingFocusControl = ""; isOpen = false;
    panel.hidden = true;
    if (dialog.open) dialog.close();
    render();
    opened(false);
    if (focus) (guided && !walkthrough.hidden ? walkthrough : settings).focus();
  }
  function notice(text) { const n = el("p", text, "setup-notice"); n.setAttribute("role", "status"); return n; }
  function actions(...children) { const n = el("div", null, "setup-actions"); n.append(...children); return n; }
  function namespaceSelect(value = null, omit = "", choiceRequired = false) {
    const n = el("select");
    if (choiceRequired) {
      const placeholder = new Option("Choose a group again", "choice-required"); placeholder.disabled = true; n.append(placeholder);
    }
    n.append(new Option("Unassigned", ""));
    for (const ns of org()?.namespaces ?? []) if (ns.id !== omit) n.append(new Option(ns.label, ns.id));
    n.value = choiceRequired ? "choice-required" : value || ""; return n;
  }
  // Keep the stale ID in the draft as evidence, never as an invisible pending
  // value or an implicit Unassigned. Only a new select change clears the hold.
  function reconcileModalNamespaces() {
    const d = modalDraft;
    if (!d || !org()) return;
    if (modalKind === "delete" || modalKind === "project") {
      const value = modalKind === "delete" ? d.replacement : d.namespaceId;
      if (value !== null && !org().namespaces.some(n => n.id === value)) {
        d.namespaceChoiceRequired = true;
        if (modalKind === "delete") d.confirm = false;
      }
    }
    if (modalKind === "delete" || modalKind === "namespace" && d.id) d.subjectMissing = !org().namespaces.some(n => n.id === d.id);
  }
  function showModal(kind, values, invoking) {
    modalKind = kind; modalDraft = values; opener = invoking || document.activeElement; renderModal(); dialog.showModal();
    dialog.querySelector("input, select, button")?.focus();
  }
  function renderModal() {
    if (!modalKind) return;
    reconcileModalNamespaces();
    const previous = document.activeElement, inside = dialog.contains(previous), key = previous?.getAttribute("data-focus"), start = previous?.selectionStart;
    const content = el("form", null, "setup-stack"); content.addEventListener("submit", event => { event.preventDefault(); void confirmModal(); });
    const d = modalDraft, heading = el("h2", modalKind === "delete" ? `Delete ${d.label}?` : modalKind === "project" ? "Personal project choices" : d.id ? "Rename group" : "Create group");
    content.append(heading);
    if (d.namespaceChoiceRequired) content.append(notice("The previously selected group is no longer available. Choose a group again, or explicitly choose Unassigned. Your other draft choices are kept."));
    if (d.subjectMissing) content.append(notice("This group was deleted in another session. Cancel and review the current groups; this change cannot be submitted."));
    if (modalKind === "delete") {
      if (org()) content.append(paragraph(`${assignmentCount(org(), d.id)} assigned checkouts will be reassigned. Deletion and reassignment save together.`));
      const select = namespaceSelect(d.replacement, d.id, d.namespaceChoiceRequired); select.setAttribute("data-focus", "replacement"); select.addEventListener("change", () => {
        if (select.value === "choice-required") return;
        d.replacement = select.value || null; d.namespaceChoiceRequired = false; d.confirm = false; renderModal();
      });
      content.append(field("Move assignments to", select), check("I confirm deletion and the replacement shown above.", d.confirm, value => { d.confirm = value; }));
    } else if (modalKind === "project") {
      content.append(paragraph(`Declared name: ${d.declared}`), code(d.path || "Checkout path is verified at registration."));
      if (d.unresolved) content.append(notice("This binding is unresolved. Choices remain here and will not attach to a replacement checkout. Reassociation requires a separate identity review."));
      const name = input(d.name, value => { d.name = value; }); name.setAttribute("data-focus", "name");
      const select = namespaceSelect(d.namespaceId, "", d.namespaceChoiceRequired); select.setAttribute("data-focus", "namespace"); select.addEventListener("change", () => {
        if (select.value === "choice-required") return;
        d.namespaceId = select.value || null; d.namespaceChoiceRequired = false; renderModal();
      });
      content.append(field("Personal name", name, "Optional. Blank uses the declared name. Up to 160 UTF-8 bytes."), field("Group", select), paragraph("These choices are private to AID. They do not rename folders, edit source organization or authorize server controls."));
      if (d.registered) content.append(notice("Checkout registration was saved. Its personal assignment is still pending; review the current choices and use Save to retry."));
    } else {
      const name = input(d.label, value => { d.label = value; }); name.setAttribute("data-focus", "label"); content.append(field("Group name", name, "1 to 80 UTF-8 bytes. Names ignore case; the server checks duplicates."));
    }
    if (note) content.append(notice(note));
    const cancel = button("Cancel", () => dialog.close(), modalBusy());
    const submit = el("button", modalBusy() ? "Saving…" : modalKind === "delete" ? "Delete and reassign" : "Save"); submit.type = "submit"; submit.disabled = modalBusy() || !can(modalKind === "project" && !d.bindingId ? "setup" : "organization") || Boolean(d.namespaceChoiceRequired || d.subjectMissing);
    content.append(actions(cancel, submit)); dialog.replaceChildren(content);
    if (key) { const next = dialog.querySelector(`[data-focus="${key}"]`); next?.focus(); if (typeof start === "number" && next?.type !== "checkbox" && next?.tagName === "INPUT") next.setSelectionRange(start, start); }
    else if (inside && dialog.open) dialog.focus();
  }
  async function confirmModal() {
    const d = modalDraft;
    if (!d || modalBusy()) return;
    reconcileModalNamespaces();
    if (d.namespaceChoiceRequired || d.subjectMissing || !can(modalKind === "project" && !d.bindingId ? "setup" : "organization")) { renderModal(); return; }
    const version = generation;
    if (modalKind === "delete") {
      if (!d.confirm) { note = "Confirm the replacement or Unassigned before deleting."; renderModal(); return; }
      modalSaving = true;
      try { await saveOrg(removeNamespace(org(), d.id, d.replacement)); }
      finally { if (version === generation) { modalSaving = false; if (active && dialog.open) renderModal(); } }
    } else if (modalKind === "namespace") {
      const label = trimText(d.label);
      if (!validText(label, 80)) { note = refusalWords["label-invalid"]; renderModal(); return; }
      modalSaving = true;
      try {
        if (d.id) await saveOrg(rename(org(), d.id, label));
        else await mutate("createNamespace", { label, afterId: org().namespaces.at(-1)?.id ?? null });
      } finally { if (version === generation) { modalSaving = false; if (active && dialog.open) renderModal(); } }
    } else if (modalKind === "project") {
      const name = optionalText(d.name);
      if (name !== null && !validText(name, 160)) { note = "Use a personal name of at most 160 UTF-8 bytes without control characters."; renderModal(); return; }
      if (!d.bindingId && (!ready() || !can("organization"))) { note = "Confirm the current running provider before registering a checkout."; renderModal(); return; }
      modalSaving = true;
      try {
        if (!d.bindingId) {
          const saved = await mutate(d.candidateId ? "registerCheckouts" : "registerRecords", { rootId: payload().workspace.root.rootId, ...(d.candidateId ? { candidateIds: [d.candidateId] } : { recordKeys: [d.recordKey] }) }, { preserveModal: true });
          if (!saved || !active || version !== generation) return;
          const binding = saved.setup.bindings.find(b => b.recordKey === d.recordKey && b.state === "resolved");
          if (!binding) { note = `Checkout was not registered. ${saved.skipped.length} skipped (${saved.skipped.map(s => s.reason).join(", ")}).`; render(); return; }
          d.bindingId = binding.bindingId; d.path = binding.path; d.registered = true;
          // Registration is durable before the second file. Read organization's
          // binding proof, without losing the pending private choices.
          await read();
          if (!active || version !== generation) return;
        }
        if (!can("organization") || !org()) { note = "Checkout registration remains saved. Organization settings cannot take an assignment now. Reload settings, then review and retry the private choices."; render(); return; }
        reconcileModalNamespaces();
        if (d.namespaceChoiceRequired) { renderModal(); return; }
        const saved = await saveOrg(assign(org(), d.bindingId, d.namespaceId, name), { preserveModal: true });
        if (!active || version !== generation) return;
        if (saved) { modalSaving = false; dialog.close(); note = "Personal choices saved."; render(); }
        else if (d.registered) { note = `Checkout registration remains saved. Personal assignment was not confirmed. ${note} Use Save to retry after reviewing current state.`; render(); }
      } finally {
        if (version === generation) {
          modalSaving = false;
          if (active && dialog.open) renderModal();
        }
      }
    }
  }
  function projectEdit(item, binding, invoking, candidate = null) {
    const choice = assignmentFor(org(), binding?.bindingId);
    note = "";
    showModal("project", { candidateId: candidate?.candidateId ?? null, recordKey: candidate?.record?.recordKey || item?.record_key || binding?.recordKey, bindingId: binding?.bindingId ?? null,
      declared: item?.name || candidate?.display || "Unavailable from the current source", path: binding?.path || item?.repository || "", name: choice.displayName || "", namespaceId: choice.namespaceId, unresolved: binding && binding.state !== "resolved", registered: false }, invoking);
  }
  function workspace(body) {
    const roots = workspaceRoots(payload()?.workspace);
    body.append(paragraph(guided
      ? "Choose the folder where you keep your projects. AID looks inside for Git repositories and linked worktrees. You can add more folders later in Work settings."
      : "Add one or more folders containing your projects. Git repositories and linked worktrees are discovered automatically. Private names and groups never change your files."));
    if (guided && roots.length) body.append(notice(`Current workspace: ${payload().workspace.root.path}. Confirming a different folder replaces this workspace.`));
    if (!guided && roots.length) {
      const list = el("div", null, "setup-list");
      for (const r of roots) {
        const row = el("div", null, "setup-item"), info = el("div", null, "setup-grow");
        info.append(code(r.path), el("small", `Identity: ${r.identity}`));
        row.append(info, button(`Remove folder ${r.path}`, async () => {
          const version = generation;
          const saved = await mutate("removeRoot", { rootId: r.rootId });
          if (!saved || !active || version !== generation) return;
          await read();
          if (active && version === generation) void refreshCatalogue({ reloadOnly: true });
        }, !can("setup")));
        list.append(row);
      }
      body.append(el("h4", "Registered workspace folders"), list);
    }
    const fixture = client.snapshot?.mode === "fixture";
    const path = input(draft.path, value => { draft.path = value; resetFolderValidation(); renderConfirmation(); }); path.name = "workspacePath";
    const name = input(draft.title, value => { draft.title = value; }); name.name = "workspaceTitle";
    const pathField = field("Workspace folder", path, fixture ? "Demo mode uses synthetic data. To check a folder on your Mac, open live AID." : "Enter a path such as ~/Developer, or select the folder in Finder and press Option-Command-C to copy its path.");
    const hintId = path.getAttribute("aria-describedby");
    const error = el("small", null, "error-message");
    error.id = "setup-folder-error";
    error.setAttribute("role", "alert");
    path.after(error);
    body.append(pathField);
    if (!fixture && payload()?.workspace.suggestedRoots?.length) {
      const labelId = `setup-suggested-roots-${++fieldSeq}`;
      const suggestions = el("div", null, "setup-root-suggestions");
      suggestions.setAttribute("role", "group");
      suggestions.setAttribute("aria-labelledby", labelId);
      const heading = el("span", "Detected folders on this Mac:", "setup-muted");
      heading.id = labelId;
      suggestions.append(heading);
      for (const folder of payload().workspace.suggestedRoots) {
        suggestions.append(button(`~/${folder.split("/").at(-1)}`, () => {
          draft.path = path.value = folder;
          validateBtn.click();
        }, !can("setup")));
      }
      body.append(suggestions);
    }
    body.append(field("Workspace title", name, "Optional. This name appears in Work. Leave it blank to use My workspace."));
    const confirmation = el("div", null, "setup-stack");
    function updateFolderActions() {
      if (guided) return;
      confirmBtn.disabled = !draft.confirmed || !can("setup");
      if (addExtraBtn) addExtraBtn.disabled = confirmBtn.disabled;
    }
    function renderConfirmation() {
      confirmation.replaceChildren();
      error.textContent = draft.folderError;
      error.hidden = !draft.folderError;
      path.setAttribute("aria-describedby", draft.folderError ? `${error.id} ${hintId}` : hintId);
      const refused = draft.validated?.verdict === "refused";
      path.setCustomValidity(refused ? draft.folderError : "");
      if (refused) path.setAttribute("aria-invalid", "true"); else path.removeAttribute("aria-invalid");
      updateFolderActions();
      if (draft.validated?.verdict !== "ok") return;
      const resolvedPath = code(draft.validated.canonicalPath);
      if (guided) {
        resolvedPath.id = "setup-confirm-path";
        confirmBtn.setAttribute("aria-describedby", resolvedPath.id);
        confirmation.append(paragraph("AID will look for projects in this folder:"), resolvedPath, confirmBtn);
      } else {
        confirmation.append(paragraph("Confirm the exact folder scope:"), resolvedPath, check("Use this canonical folder for Work setup.", draft.confirmed, value => {
          draft.confirmed = value;
          updateFolderActions();
        }));
      }
    }
    const validateBtn = button("Validate folder", async () => {
      if (pending || !can("setup")) return;
      resetFolderValidation();
      const version = generation, revision = folderRevision;
      pending = true; note = ""; render();
      const result = await client.setupOperation("validateRoot", { path: draft.path });
      if (!active || version !== generation) return;
      pending = false;
      if (revision === folderRevision) {
        if (result.outcome === "saved") {
          draft.validated = result.envelope;
          if (draft.validated.verdict === "refused") {
            draft.folderError = fixture ? "This demo cannot access folders on your Mac. Validate this path in live AID." : (refusalWords[draft.validated.reason] || "AID could not use this folder. Choose another project folder.");
          }
        } else draft.folderError = "AID could not complete the folder check. Select Validate folder to try again.";
      }
      render();
    }, !can("setup"));
    body.append(validateBtn, confirmation);
    path.addEventListener("keydown", event => {
      if (event.key !== "Enter" || event.isComposing) return;
      event.preventDefault();
      if (event.repeat || !can("setup")) return;
      if (draft.validated?.verdict !== "ok") validateBtn.click();
      else if (guided) confirmBtn.click();
    });
    if (!guided && payload()?.workspace.root) body.append(notice(`Registered folder: ${payload().workspace.root.path}. Identity: ${payload().workspace.root.identity}. Confirming a different folder replaces the primary registration, or use Add additional folder to scan multiple folders together.`));
    const saveTitleBtn = button("Save workspace title", async () => {
      const title = optionalText(draft.title);
      if (title !== null && !validText(title, 160)) { note = "Use a workspace title of at most 160 UTF-8 bytes without control characters."; render(); return; }
      await mutate("saveWorkspace", { title });
    }, !can("setup"));
    const addExtraBtn = roots.length ? button("Add additional folder", async () => {
      if (!draft.confirmed || draft.validated?.verdict !== "ok") { note = "Validate the folder and confirm its canonical path first."; render(); return; }
      const version = generation;
      const saved = await mutate("addRoot", { path: draft.path, confirmCanonicalPath: draft.validated.canonicalPath });
      if (!saved || !active || version !== generation) return;
      draft.path = ""; resetFolderValidation();
      await read();
      if (!active || version !== generation) return;
      if (ready()) void refreshCatalogue({ reloadOnly: true });
      note = "Workspace folder added. Projects are updating automatically.";
      render();
    }, !can("setup")) : null;
    const confirmBtn = button("Confirm folder and continue", async () => {
      if (draft.validated?.verdict !== "ok" || (!guided && !draft.confirmed)) { note = "Validate the folder and confirm its canonical path first."; render(); return; }
      const title = optionalText(draft.title);
      if (title !== null && !validText(title, 160)) { note = "Use a workspace title of at most 160 UTF-8 bytes without control characters."; render(); return; }
      const version = generation;
      const existing = payload().workspace.root;
      const saved = existing?.identity === "matched" && existing.path === draft.validated.canonicalPath ? setup : await mutate("registerRoot", { path: draft.path, confirmCanonicalPath: draft.validated.canonicalPath, replaceRootId: existing?.rootId ?? null });
      if (!saved || !active || version !== generation) return;
      if (title !== payload().workspace.title && !await mutate("saveWorkspace", { title })) { if (active && version === generation) { note = `Folder registration saved. The title was not confirmed. ${note}`; render(); } return; }
      await read();
      if (!active || version !== generation) return;
      if (guided) {
        go(1);
        void refreshCatalogue({ reloadOnly: true });
      } else if (ready() && payload()?.provider.applied.mode === "bundled") {
        void refreshCatalogue({ reloadOnly: true });
        go(2);
      } else {
        go(1);
      }
    }, !can("setup"));
    renderConfirmation();
    if (!guided) body.append(actions(...[saveTitleBtn, addExtraBtn, confirmBtn].filter(Boolean)));
  }
  function connect(body) {
    const p = payload()?.provider;
    body.append(paragraph("Choose who supplies Work's catalogue. Saving a choice stages private settings; it does not change the running source."));
    const modes = [["bundled", "AID catalogue", "AID's bundled collector uses the confirmed workspace."], ["external", "Existing external catalogue", "Its independent producer remains responsible for collection and shared metadata."], ["none", "No catalogue for now", "Keep private setup and browse the confirmed workspace. Registration waits for a current catalogue record."]];
    for (const [value, label, hint] of modes) {
      const radio = input(); radio.type = "radio"; radio.name = "setupProvider"; radio.value = value; radio.checked = draft.mode === value;
      radio.addEventListener("change", () => { draft.mode = value; draft.confirmed = false; render(); });
      const row = el("label", null, "setup-check"); row.append(radio, el("span", label)); body.append(row, el("small", hint, "setup-muted"));
    }
    if (draft.mode === "external") {
      const path = input(draft.catalogue, value => { draft.catalogue = value; }); path.name = "cataloguePath";
      body.append(field("Catalogue state folder", path, "An existing producer's state directory, not a project folder."));
    }
    body.append(button("Stage provider choice", async () => {
      const mode = draft.mode, catalogueDirectory = mode === "external" ? draft.catalogue : null;
      if (!mode || mode === "external" && !catalogueDirectory) { note = "Choose a provider and supply its existing state folder when external."; render(); return; }
      const saved = await mutate("stageProvider", { mode, catalogueDirectory });
      if (saved) { note = "Provider choice staged. The running source has not been changed by this save."; render(); }
    }, !can("setup") || !draft.mode || draft.mode === "bundled" && payload()?.workspace.root?.identity !== "matched"));
    body.append(paragraph(`Running configuration: ${p?.applied.mode || "unavailable"}. Staged choice: ${p?.desired?.mode || "none staged"}. State: ${p?.state || "unavailable"}.`));
    if (p?.desired?.catalogueDirectory) body.append(paragraph("Staged catalogue folder:"), code(p.desired.catalogueDirectory));
    if (p?.applied.catalogueDirectory) body.append(paragraph("Running catalogue folder:"), code(p.applied.catalogueDirectory));
    if (p?.applied.workspaceRoot) body.append(code(p.applied.workspaceRoot));
    if (runtime) body.append(paragraph(`Current runtime proof: ${runtime.mode}; registration ${runtime.registrationConfirmed ? "confirmed" : "not confirmed"}; bundled worker ${runtime.workerOwned ? "owned" : "not owned"}. Configuration proof does not establish collection success or project health.`));
    else body.append(notice("The current runtime proof could not be read. Reload settings to recheck it."));
    if (ready()) body.append(notice(runtime.producerId === null
      ? "The legacy external source has current directory proof and the workspace identity matches. This selector-free runtime does not confirm a frozen provider registration. Configuration proof does not establish collection success or project health."
      : "The running dashboard confirmed this provider registration. Workspace identity matches. This confirms configuration, not collector or project health."));
    else body.append(notice("The staged choice is not evidence that the running source changed. A matching current record is required before a checkout can be registered."));
    body.append(paragraph("In the attached terminal setup session, review current and proposed configuration and explicitly confirm apply:"), code("aid setup --apply"), paragraph("The browser cannot invoke the operator. Return after apply, reload or log in normally using the token file, then re-read the actual running state. A partial apply remains pending until both jobs are verified."),
      actions(button("Re-read applied state", () => { void read(); }, pending || reading), button("Log out to re-login", () => client.logout(), pending), button("Continue to groups", () => go(2), pending)));
  }
  function namespaces(body) {
    body.append(paragraph("Groups are optional private labels for sorting your projects. They do not infer source organization, create folders or grant permissions. Skip all to keep projects usefully Unassigned."));
    if (!org()) return;
    for (const suggestion of draft.suggestions) {
      const row = el("div", null, "setup-suggestion");
      const select = input(); select.type = "checkbox"; select.checked = suggestion.selected; select.setAttribute("aria-label", `Create ${suggestion.label || "suggested group"}`); select.addEventListener("change", () => { suggestion.selected = select.checked; });
      const name = input(suggestion.label, value => { suggestion.label = value; }); name.setAttribute("aria-label", "Suggested group name"); row.append(select, name); body.append(row);
    }
    body.append(actions(button("Skip all", () => { draft.suggestions.forEach(s => { s.selected = false; }); go(3); }), button("Create checked groups", async () => {
      const version = generation; let saved = 0;
      for (const { suggestion: s, label } of draft.suggestions.filter(s => s.selected).map(s => ({ suggestion: s, label: trimText(s.label) }))) {
        if (!validText(label, 80)) { note = `${saved} groups created. ${refusalWords["label-invalid"]}`; render(); return; }
        if (!await mutate("createNamespace", { label, afterId: org().namespaces.at(-1)?.id ?? null })) { if (active && version === generation) { note = `${saved} groups created before this change stopped. ${note}`; render(); } return; }
        if (!active || version !== generation) return;
        s.selected = false; saved++;
      }
      note = `${saved} groups created. Choose any label below or continue with Unassigned.`; render();
    }, !can("organization") || org().namespaces.length >= 64)));
    body.append(el("h3", "Group manager"));
    body.append(button("Create group", event => { note = ""; showModal("namespace", { id: null, label: "" }, event.currentTarget); }, !can("organization") || org().namespaces.length >= 64));
    const list = el("div", null, "setup-list");
    org().namespaces.forEach((n, index) => {
      const row = el("div", null, "setup-item"); row.append(el("strong", n.label), el("span", `${assignmentCount(org(), n.id)} assigned checkouts`, "setup-muted"),
        button(`Rename ${n.label}`, event => { note = ""; showModal("namespace", { id: n.id, label: n.label }, event.currentTarget); }, !can("organization")),
        button(`Move ${n.label} up`, () => { void saveOrg(reorder(org(), n.id, -1)); }, !can("organization") || index === 0),
        button(`Move ${n.label} down`, () => { void saveOrg(reorder(org(), n.id, 1)); }, !can("organization") || index === org().namespaces.length - 1),
        button(`Delete ${n.label}`, event => { note = ""; showModal("delete", { ...n, replacement: null, confirm: false }, event.currentTarget); }, !can("organization"))); list.append(row);
    });
    if (!org().namespaces.length) list.append(paragraph("No groups. All projects are Unassigned."));
    body.append(list, actions(button("Continue to projects", () => go(3))));
  }
  // Navigation validity and the client operation's lifetime are separate. An
  // edit, pause or stage change invalidates the answer without releasing the
  // operation lock. Settlement redraws even when that answer is obsolete.
  async function requestChooser(operation, values, rootId = payload()?.workspace.root?.rootId) {
    if (!active || !isOpen || chooserRequest || pending || reading || readProblem || !rootId) return null;
    const roots = workspaceRoots(payload()?.workspace);
    const matchedRoot = roots.find(r => r.rootId === rootId && r.identity === "matched");
    if (!matchedRoot) return null;
    const request = { generation, turn: ++chooser.turn, identity: sourceIdentity(), message: operation === "listDirectory" ? "Reading this folder only…" : operation === "searchDirectory" ? "Searching workspace folders…" : "Resolving this exact folder…" };
    chooserRequest = request; chooser.message = request.message; render();
    let result;
    try { result = await client.setupOperation(operation, { rootId, ...values }); }
    finally {
      if (chooserRequest === request) chooserRequest = null;
      if (active && generation === request.generation) {
        if (chooser.message === request.message) chooser.message = "";
        render();
      }
    }
    return active && isOpen && generation === request.generation && chooser.turn === request.turn && sourceIdentity() === request.identity ? result : null;
  }
  async function runFolderSearch() {
    const roots = workspaceRoots(payload()?.workspace).filter(r => r.identity === "matched");
    const targetRoot = roots.find(r => r.rootId === searchState.rootId) || roots[0];
    if (!targetRoot) return;
    searchState.rootId = targetRoot.rootId;
    const result = await requestChooser("searchDirectory", { query: searchState.query }, targetRoot.rootId);
    if (!result) return;
    if (result.outcome === "saved") {
      searchState.result = result.envelope;
      searchState.message = result.envelope.entries.length ? "" : "No matching folders found.";
    } else {
      searchState.result = null;
      searchState.message = `Folder search could not be completed (${result.code || result.outcome}).`;
    }
    render();
  }
  function searchFoldersView(body) {
    const roots = workspaceRoots(payload()?.workspace);
    const matchedRoots = roots.filter(r => r.identity === "matched");
    if (!matchedRoots.length) return;
    if (!matchedRoots.some(r => r.rootId === searchState.rootId)) searchState.rootId = matchedRoots[0].rootId;
    const locked = pending || reading || readProblem || Boolean(chooserRequest);
    body.append(el("h3", "Search workspace folders & non-Git projects"), paragraph("Search inside your workspace folders to include non-Git directories directly in Work. Folders are referenced by relative path and rechecked on every action."));
    if (matchedRoots.length > 1) {
      const sel = el("select");
      for (const r of matchedRoots) sel.append(new Option(r.path, r.rootId));
      sel.value = searchState.rootId;
      sel.addEventListener("change", () => { searchState.rootId = sel.value; searchState.result = null; searchState.message = ""; render(); });
      body.append(field("Workspace root to search", sel));
    }
    const queryInput = input(searchState.query, value => { searchState.query = value; }); queryInput.name = "folderSearchQuery";
    body.append(field("Search folders", queryInput, "Matches folder names and nested paths (skips .git and node_modules)."), button("Search folders", () => { void runFolderSearch(); }, locked));
    if (searchState.message) body.append(notice(searchState.message));
    if (searchState.result) {
      if (searchState.result.truncated) body.append(notice("Showing the first 100 matching folders. Refine your search to narrow results."));
      const list = el("div", null, "setup-list");
      const explicitSet = new Set((payload()?.workspace.explicitFolders ?? []).map(f => `${f.rootId}\0${f.relativePath}`));
      for (const entry of searchState.result.entries) {
        const isExplicit = explicitSet.has(`${entry.rootId}\0${entry.relativePath}`);
        const isGit = entry.markers.includes("git");
        const row = el("div", null, "setup-item"), info = el("div", null, "setup-grow");
        info.append(el("strong", entry.display), el("small", `${isGit ? "Git repository" : isExplicit ? "Included folder" : "Non-Git folder"}${entry.registered ? " · Registered" : ""}`));
        const actionBtn = isExplicit
          ? button(`Remove folder ${entry.display}`, async () => {
            const version = generation;
            const saved = await mutate("removeExplicitFolder", { rootId: entry.rootId, relativePath: entry.relativePath });
            if (!saved || !active || version !== generation) return;
            await read();
            if (active && version === generation) { void refreshCatalogue({ reloadOnly: true }); render(); }
          }, locked || !can("setup"))
          : !isGit
            ? button(`Include folder ${entry.display}`, async () => {
              const version = generation;
              const saved = await mutate("addExplicitFolder", { rootId: entry.rootId, relativePath: entry.relativePath });
              if (!saved || !active || version !== generation) return;
              await read();
              if (active && version === generation) { void refreshCatalogue({ reloadOnly: true }); render(); }
            }, locked || !can("setup"))
            : null;
        row.append(info, ...(actionBtn ? [actionBtn] : []));
        list.append(row);
      }
      body.append(list);
    }
    const explicitFolders = payload()?.workspace.explicitFolders ?? [];
    if (explicitFolders.length) {
      body.append(el("h4", "Included non-Git folders"));
      const list = el("div", null, "setup-list");
      for (const f of explicitFolders) {
        const row = el("div", null, "setup-item");
        row.append(code(f.path), button(`Remove included ${f.relativePath}`, async () => {
          const version = generation;
          const saved = await mutate("removeExplicitFolder", { rootId: f.rootId, relativePath: f.relativePath });
          if (!saved || !active || version !== generation) return;
          await read();
          if (active && version === generation) { void refreshCatalogue({ reloadOnly: true }); render(); }
        }, locked || !can("setup")));
        list.append(row);
      }
      body.append(list);
    }
  }
  async function navigate(trail, cursor = null) {
    const result = await requestChooser("listDirectory", { parent: trail.at(-1)?.candidateId ?? null, cursor });
    if (!result) return;
    if (result.outcome === "saved") { chooser.trail = trail; chooser.page = result.envelope; chooser.message = ""; }
    else {
      chooser.page = null;
      chooser.message = ["candidate-unknown", "cursor-unknown"].includes(result.code) ? "The folder or page ID expired or changed. Browse the workspace again, then select the folder again." : "This folder could not be read. Coverage is unknown, not empty. Re-read settings if the workspace changed.";
      if (["candidate-unknown", "cursor-unknown", "root-changed", "root-unknown"].includes(result.code)) { chooser.selected.clear(); chooser.trail = []; }
      if (["root-changed", "root-unknown"].includes(result.code)) await read();
    }
    render();
  }
  async function resolveExact() {
    if (chooserRequest || pending || reading) return;
    const relativePath = chooser.exact;
    if (!validRelativePath(relativePath)) { chooser.message = "Enter an exact relative path with 1 to 16 components, no empty, . or .. components, and at most 1,024 UTF-8 bytes."; render(); return; }
    const result = await requestChooser("resolveDirectory", { relativePath });
    if (!result) return;
    if (result.outcome === "saved") {
      if (chooser.selected.size >= 256) { chooser.message = "Select at most 256 folders per registration."; render(); return; }
      chooser.selected.set(result.envelope.candidateId, { ...result.envelope, relative: relativePath });
      chooser.message = "Exact folder selected. Registration is a separate action; no child folder was listed.";
    } else chooser.message = `Exact folder was not selected (${result.code || result.outcome}). No recursive discovery was run.`;
    render();
  }
  function chooserView(body) {
    const matched = payload()?.workspace.root?.identity === "matched", locked = !matched || pending || reading || readProblem || Boolean(chooserRequest);
    body.append(el("h3", "Workspace folders"), code(payload()?.workspace.root?.path || "Confirm a workspace in Workspace first."),
      button("Browse workspace", () => { void navigate([]); }, locked));
    const chooserStatus = notice(chooser.message);
    chooserStatus.hidden = !chooser.message;
    const exact = input(chooser.exact, value => {
      chooser.exact = value; chooser.turn++;
      if (chooserRequest) {
        chooserRequest.message = "Waiting for the previous folder request to finish. Its answer will be discarded.";
        chooser.message = chooserRequest.message;
        chooserStatus.textContent = chooser.message;
        chooserStatus.hidden = !chooser.message;
      }
    }); exact.name = "relativePath";
    body.append(field("Exact relative folder", exact, "Below the confirmed workspace. Display escapes are labels; opaque IDs identify listed folders."), button("Select exact folder", () => { void resolveExact(); }, locked), chooserStatus);
    if (chooser.page) {
      const page = chooser.page;
      body.append(paragraph(`Browsing: ${chooser.trail.map(e => e.display).join(" / ") || "workspace root"}. These are display labels; requests use opaque folder IDs.`));
      if (chooser.trail.length) body.append(button("Back to parent folder", () => { void navigate(chooser.trail.slice(0, -1)); }, locked));
      if (page.incomplete) body.append(notice("Incomplete listing: unreadable folders were omitted. Denied subtrees are not empty."));
      if (page.truncated) body.append(notice("Truncated listing: at most 4,096 names were read in this folder. Other names remain unknown; use an exact relative path if known."));
      if (Object.keys(page.omitted).length) body.append(notice(`Omitted entries: ${Object.entries(page.omitted).map(([reason, count]) => `${count} ${reason}`).join(", ")}.`));
      const list = el("div", null, "setup-list");
      for (const entry of page.entries) {
        const row = el("div", null, "setup-item"), info = el("div", null, "setup-grow");
        info.append(el("strong", entry.display), el("small", `Markers: ${entry.markers.join(", ") || "none"}. ${entry.record ? "One current applied record; incomplete metadata is allowed." : "No unique current applied record. Registration pending."}`));
        const box = check(`Select folder ${entry.display}`, chooser.selected.has(entry.candidateId), value => {
          if (value && chooser.selected.size >= 256) { chooser.message = "Select at most 256 folders per registration."; render(); return; }
          if (value) chooser.selected.set(entry.candidateId, entry); else chooser.selected.delete(entry.candidateId);
          render();
        });
        box.querySelector("input").disabled = locked; box.querySelector("input").name = `candidate-${entry.candidateId}`;
        row.append(box, info, button(`Browse ${entry.display}`, () => { void navigate([...chooser.trail, entry]); }, locked)); list.append(row);
      }
      if (!page.entries.length) list.append(paragraph(page.incomplete || page.truncated ? "No selectable folders in this page; coverage is partial." : "No selectable folders in this page."));
      body.append(list);
      if (page.nextCursor) body.append(button("More folders", () => { void navigate(chooser.trail, page.nextCursor); }, locked));
    }
    if (!chooser.selected.size) return;
    body.append(el("h3", "Selected folders"), paragraph("Registration rechecks current identity. Nothing here changes source files."));
    for (const entry of chooser.selected.values()) {
      const row = el("div", null, "setup-item"), binding = entry.record && payload().bindings.find(b => b.recordKey === entry.record.recordKey && b.projectId === entry.record.projectId && b.state === "resolved");
      row.append(code(entry.relative || entry.display), el("span", binding ? "Registered" : "Registration pending", "setup-muted"), button(`Remove selection ${entry.display}`, () => { chooser.selected.delete(entry.candidateId); render(); }, pending));
      if (!entry.record) row.append(paragraph("No unique current applied catalogue record. Keep this selection for later metadata or include a non-Git folder using Search workspace folders above."));
      else row.append(button(`Personal choices for folder ${entry.display}`, event => {
        const item = directory()?.projects?.find(r => r.record_key === entry.record.recordKey);
        projectEdit(item, binding, event.currentTarget, entry);
      }, !can("organization") || !binding && (!ready() || !can("setup"))));
      body.append(row);
    }
    body.append(button("Register selected folders", async () => {
      const selected = [...chooser.selected.values()], candidates = selected.filter(e => e.record && !payload().bindings.some(b => b.recordKey === e.record.recordKey && b.projectId === e.record.projectId && b.state === "resolved"));
      if (!candidates.length) { chooser.message = "No new matching records to register. Pending selections are retained; refresh the catalogue through its owner, then explicitly resolve or browse again."; render(); return; }
      const version = generation;
      const saved = await mutate("registerCheckouts", { rootId: payload().workspace.root.rootId, candidateIds: candidates.map(e => e.candidateId) });
      if (!saved || !active || version !== generation) return;
      await read(); if (!active || version !== generation) return;
      chooser.message = `${saved.registered.length} folder registrations saved; ${saved.skipped.length} skipped${saved.skipped.length ? ` (${saved.skipped.map(s => s.reason).join(", ")})` : ""}. New bindings remain Unassigned. Selections without a record are still pending.`;
      if (saved.skipped.some(s => s.reason === "candidate-unknown")) chooser.message += " Expired or changed IDs must be selected again through Browse workspace or an exact relative path.";
      render();
    }, locked || !ready() || !can("setup")));
  }
  function projects(body) {
    searchFoldersView(body);
    body.append(paragraph("Or browse one folder at a time under the confirmed workspace, or enter an exact relative path. Selecting a folder reads no contents and does not register it."));
    chooserView(body);
    body.append(el("h3", "Existing catalogue checkouts"), paragraph("These records can also be registered through the existing path. The server rechecks each exact path under the workspace; saved records grant no control authority."));
    if (!ready()) body.append(notice("Project registration needs a matching workspace and confirmed running provider. Return to Connect. Existing catalogue entries remain usable."));
    const records = (directory()?.projects ?? []).filter(r => r.kind === "project");
    if (!records.length) body.append(notice("No project records are available in the current catalogue. No discovery or source scan was run."));
    const rows = el("div", null, "setup-list");
    for (const item of records.slice(0, 2048)) {
      const b = adapters.binding(item), row = el("div", null, "setup-item"), context = el("div", null, "setup-grow");
      context.append(el("strong", adapters.name(item)), el("small", `Declared: ${item.name}`), code(b?.path || item.repository || item.record_key));
      row.append(check(`Select ${item.name} (${item.record_key})`, draft.selected.has(item.record_key), value => { if (value) draft.selected.add(item.record_key); else draft.selected.delete(item.record_key); }), context,
        button(`Edit personal choices for ${item.name}`, event => projectEdit(item, b, event.currentTarget), !can("organization") || !b && (!ready() || !can("setup")))); rows.append(row);
    }
    body.append(rows);
    if (records.length > 2048) body.append(notice(`${records.length - 2048} catalogue projects are outside this settings list. AID supports at most 2,048 private checkout bindings.`));
    body.append(actions(
      button("Register all discovered projects", async () => {
        const version = generation;
        const saved = await mutate("registerAllCheckouts", {});
        if (!saved || !active || version !== generation) return;
        await read();
        if (!active || version !== generation) return;
        note = `${saved.registered.length} project registrations saved; ${saved.skipped.length} skipped.`;
        render();
      }, !ready() || !can("setup")),
      button("Register selected checkouts", async () => {
        const recordKeys = [...draft.selected];
        if (!recordKeys.length) { note = "Select at least one checkout."; render(); return; }
        const version = generation;
        const saved = await mutate("registerRecords", { rootId: payload().workspace.root.rootId, recordKeys });
        if (!saved || !active || version !== generation) return;
        await read();
        if (!active || version !== generation) return;
        note = `${saved.registered.length} checkout registrations saved; ${saved.skipped.length} skipped${saved.skipped.length ? ` (${saved.skipped.map(s => s.reason).join(", ")})` : ""}. Registration alone leaves new checkouts Unassigned.`; render();
      }, !ready() || !can("setup"))
    ));
    const unresolved = payload()?.bindings.filter(b => b.state !== "resolved") ?? [];
    if (unresolved.length) {
      body.append(el("h3", "Unresolved saved checkouts"), paragraph("These choices stay with their original binding. No replacement directory is selected automatically. Reassociation needs a separate current identity review."));
      for (const b of unresolved) {
        const row = el("div", null, "setup-item"); row.append(code(b.path), el("span", `${b.state}: ${b.reason || "removed by you"}`), button("Edit retained choices", event => projectEdit(null, b, event.currentTarget), !can("organization"))); body.append(row);
      }
    }
    if (org()?.legacyMigration === "available") migration(body);
    body.append(actions(button("Continue to review", () => go(4))));
  }
  function migration(body) {
    const disclosure = el("details", null, "setup-migration"); disclosure.append(el("summary", "Optional: migrate legacy collections"), paragraph("Only checked presets and selected current checkout bindings are assigned. This does not classify future projects. Cancel or skip leaves current assignments unchanged."));
    for (const preset of draft.migration) {
      const row = el("div", null, "setup-suggestion");
      const box = input(); box.type = "checkbox"; box.checked = preset.selected; box.setAttribute("aria-label", `Migrate ${preset.collection}`); box.addEventListener("change", () => { preset.selected = box.checked; });
      const label = input(preset.label, value => { preset.label = value; }); label.setAttribute("aria-label", `Group for ${preset.collection}`); row.append(box, field(preset.collection, label)); disclosure.append(row);
    }
    disclosure.append(button("Preview checked migration", event => {
      const presets = draft.migration.filter(p => p.selected).map(({ collection, label }) => ({ collection, label: trimText(label) }));
      if (!presets.length || presets.some(p => !validText(p.label, 80))) { note = "Check at least one preset with a valid group name before previewing."; render(); return; }
      const preview = migrationPreview(directory(), payload(), org(), presets.map(p => p.collection), [...draft.selected]);
      const box = el("div", null, "setup-notice setup-migration-preview"); box.append(paragraph(`${preview.bindingIds.length} selected bindings will be submitted. Skips: ${Object.entries(preview.skipped).map(([reason, count]) => `${count} ${reason}`).join(", ")}.`), paragraph("Commit creates the checked groups and marks migration complete in one organization write."), button("Confirm migration", async () => {
        const saved = await mutate("migrateOrganization", { namespaces: presets, bindingIds: preview.bindingIds });
        if (saved) { note = `Migration saved. ${saved.created.length} groups created; ${saved.skipped.length} bindings skipped${saved.skipped.length ? ` (${saved.skipped.map(s => s.reason).join(", ")})` : ""}.`; render(); }
      }, !can("organization")));
      disclosure.querySelector(".setup-migration-preview")?.remove(); event.currentTarget.after(box);
    }, !can("organization")), button("Skip legacy migration permanently", () => { void saveOrg({ ...org(), legacyMigration: "dismissed" }); }, !can("organization")));
    body.append(disclosure);
  }
  function review(body) {
    body.append(paragraph("The running provider remains the source of projects and tools. Private setup changes no source metadata, running project session or server-control authority."),
      paragraph(`Workspace: ${payload()?.workspace.title || "My workspace"}`), code(payload()?.workspace.root?.path || "No workspace registered"),
      paragraph(`Provider registration: ${payload()?.provider.state || "unavailable"}`), paragraph(`${org()?.namespaces.length ?? 0} groups; ${payload()?.bindings.length ?? 0} saved checkout bindings. Unresolved choices remain visible in Projects settings.`),
      actions(button("Return to Work", close)));
    if (chooser.selected.size) body.append(notice(`${chooser.selected.size} folder selections remain in this login session. Selection alone is not a saved binding. Folders without a matching current record are still pending and can be deferred.`));
  }
  function discoveredProjects() {
    if (!ready() || runtime.catalogueContext !== sourceContext()) return null;
    return directory()?.projects.filter(item => item.kind === "project");
  }
  function discovery(body) {
    const projects = discoveredProjects();
    body.append(code(payload().workspace.root?.path || "Choose a workspace folder first."));
    const provider = payload().provider;
    if (provider.state === "apply-pending" && provider.desired) {
      body.append(notice(`Your staged catalogue choice (${provider.desired.mode}) is pending. The dashboard currently uses ${provider.applied.mode}. In Terminal, review and confirm the staged revision with:`), code("aid setup --apply"));
    } else if (provider.state === "in-sync" && provider.applied.mode === "none") {
      body.append(paragraph("Project discovery is off. To enable it, choose a catalogue in Work settings, then confirm the change in Terminal with:"), code("aid setup --apply"));
    } else if (!projects) body.append(notice("The project list is not available yet. Check again to reload it."));
    else if (!projects.length) body.append(paragraph("No Git projects found. Check that the workspace contains your repositories. You can finish now and add folders later in Work settings."));
    else {
      body.append(paragraph(`Found ${projects.length} project checkout${projects.length === 1 ? "" : "s"}.`));
      const list = el("ul");
      for (const project of projects.slice(0, 5)) list.append(el("li", project.name));
      body.append(list);
    }
    body.append(actions(button("Check again", () => { void refreshCatalogue(); }), button("Continue to Services", () => go(2))));
  }
  function optionalSettings(body) {
    const services = currentStep === 2;
    const section = services ? "Services" : "Artifacts";
    body.append(paragraph(services
      ? "Services shows which apps are listening on your Mac. Choose whether to include containers, DDEV projects, Tailscale routes and scheduled jobs. Leave auto-detect on unless you want to observe one container engine."
      : "Artifacts helps you find files left by coding tools. Choose which folders to scan, how deep to look, which names to exclude and which tools to include. Saving these choices does not start a scan."));
    body.append(paragraph("You can keep the current settings and change them later in Settings."));
    const next = button(`Skip ${section}`, () => go(currentStep + 1));
    body.append(actions(button(`Review ${section} settings`, event => {
      next.textContent = services ? "Continue to Artifacts" : "Continue to first project";
      openSettings(event.currentTarget, section.toLowerCase());
    }), next));
  }
  function firstProject(body) {
    const project = discoveredProjects()?.[0];
    if (project) {
      body.append(paragraph("Open the project to see its folder and available actions. If it has a server, you can start it from the project details."));
      body.append(button(`Finish and inspect ${project.name}`, () => { finish(); openProject(project.record_key || project.id); }));
    } else body.append(paragraph("You can finish without a project or a running server. When a repository appears in Work, select its name to inspect it."));
    body.append(button("Finish walkthrough", finish));
  }
  function finish() {
    guideStep = null;
    try { localStorage.removeItem(progressKey); } catch { /* Session progress has been reset. */ }
    close();
  }
  function render(focusHeading = false) {
    top.hidden = !active || guided && isOpen;
    walkthrough.hidden = Boolean(directory()?.projects.length && !guideStep);
    walkthrough.disabled = settings.disabled = isOpen;
    settings.setAttribute("aria-expanded", String(isOpen && !guided));
    walkthrough.setAttribute("aria-expanded", String(isOpen && guided));
    if (!active || !isOpen) return;
    const focused = document.activeElement, inputName = panel.contains(focused) ? focused.name : "", selection = focused?.selectionStart, selectionEnd = focused?.selectionEnd;
    const headingWasFocused = panel.contains(focused) && focused.tagName === "H3";
    const focusedControl = !inputName && panel.contains(focused) && focused.tagName === "BUTTON" ? (focused.dataset.control || focused.textContent) : "";
    const focusDropped = !focused || focused === document.body || focused === document.documentElement || panel.contains(focused);
    if (!focusDropped || inputName || focusHeading) pendingFocusControl = "";
    const controlTarget = focusedControl || (focusDropped ? pendingFocusControl : "");
    const head = el("div", null, "setup-head");
    const pause = button("Pause setup", close, guided && (pending || reading)); pause.dataset.control = "pause";
    head.append(el("h2", guided ? "Setup walkthrough" : "Set up Work"), pause);
    const layout = el("div", null, "setup-layout"), nav = el("nav", null, "setup-steps"); nav.setAttribute("aria-label", "Work setup stages");
    const labels = guided ? walkthroughSteps : steps;
    labels.forEach((label, index) => { const b = button(label, () => go(index), pending || guided && index > 0 && payload()?.workspace.root?.identity !== "matched"); b.dataset.control = `step-${index}`; if (index === currentStep) b.setAttribute("aria-current", "step"); nav.append(b); });
    const body = el("div", null, "setup-body setup-stack"), heading = el("h3", labels[currentStep]); heading.tabIndex = -1; body.append(heading);
    if (reading) body.append(notice("Reading private settings and rechecking registered identities…"));
    if (readProblem || !setup || !organization) body.append(notice("Private setup could not be read. Existing Work remains usable. No settings were reset."));
    if (setup && !setup.available) body.append(notice(`Workspace settings unavailable (${setup.reason}). The private file was not changed.`));
    if (organization && !organization.available) body.append(notice(`Organization unavailable (${organization.reason}). The private file was not changed.`));
    if ([setup, organization].some(s => s?.reason === "durability-uncertain")) body.append(notice("AID cannot confirm the last write is durable. Writes are frozen until the service restarts and authoritatively reopens the private files."));
    if ([setup, organization].some(s => s?.available && !s.persistent)) body.append(notice("This instance keeps private choices in memory only. They go when AID stops."));
    if (note) body.append(notice(note));
    const reloadButton = button("Reload settings", () => { void read(); }, pending || reading); reloadButton.dataset.control = "reload";
    const settingsReady = !readProblem && setup?.available && organization?.available;
    if (!guided || !settingsReady) body.append(reloadButton);
    if (settingsReady) (guided ? [workspace, discovery, optionalSettings, optionalSettings, firstProject] : [workspace, connect, namespaces, projects, review])[currentStep](body);
    if (currentStep > 0) { const back = button("Back", () => go(currentStep - 1), pending); back.dataset.control = "back"; body.append(actions(back)); }
    layout.append(nav, body); panel.replaceChildren(head, layout);
    if (dialog.open) renderModal();
    if (focusHeading || headingWasFocused) heading.focus({ preventScroll: !focusHeading });
    else if (inputName) { const next = panel.querySelector(`[name="${inputName}"]:checked`) || panel.querySelector(`[name="${inputName}"]`); next?.focus(); if (typeof selection === "number" && next?.type === "text") next.setSelectionRange(selection, typeof selectionEnd === "number" ? selectionEnd : selection); }
    else if (controlTarget) {
      const replacement = [...panel.querySelectorAll("button")].find(b => (b.dataset.control || b.textContent) === controlTarget);
      if (replacement && !replacement.disabled) { pendingFocusControl = ""; replacement.focus(); }
      else if (replacement) { pendingFocusControl = controlTarget; }
      else { pendingFocusControl = ""; if (controlTarget === "reload") heading.focus(); }
    }
  }
  top.hidden = true;
  return {
    adapters,
    begin() {
      try { guideStep = localStorage.getItem(progressKey); } catch { /* Use session progress. */ }
      walkthrough.disabled = false; active = true; generation++; draft = freshDraft(); chooser = freshChooser(); searchState = freshSearch(); modalSaving = false; pendingFocusControl = ""; settings.disabled = false; settings.setAttribute("aria-expanded", "false"); top.hidden = false; },
    end() { mainNotices.clear(); active = false; generation++; readTurn++; pending = reading = isOpen = modalSaving = false; pendingFocusControl = ""; setup = organization = runtime = null; chooserRequest = null; chooser = { ...freshChooser(), turn: chooser.turn + 1 }; searchState = freshSearch(); note = ""; readProblem = false; modalKind = ""; modalDraft = null; opener = null; draft = freshDraft(); if (dialog.open) dialog.close(); dialog.replaceChildren(); panel.replaceChildren(); panel.hidden = true; settings.disabled = false; settings.setAttribute("aria-expanded", "false"); title.textContent = "My workspace"; top.hidden = true; },
    read,
    open,
    close,
    hide() { chooser.turn++; if (dialog.open) dialog.close(); },
    closeDialog() { if (dialog.open && !modalBusy()) dialog.close(); },
    get isOpen() { return isOpen; },
    get dialogOpen() { return dialog.open; },
    get pending() { return modalBusy(); }
  };
}
