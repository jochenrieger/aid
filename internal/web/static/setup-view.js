// Work-owned setup and organization UI. Drafts remain in session memory.
import { bindingWords, editable, omittedWords, optionalText, providerReady, resumeWalkthrough, rootWords, skipReasons, sourceName, storeWords, trimText, validRelativePath, validText, walkthroughSteps, workspaceRoots } from "./setup-model.js";
import { artifactsChoice, artifactsWords, projectsWords, servicesChoice, servicesWords, surveyWords } from "./setup-summary-model.js";
import { NEW_GROUP, UNASSIGNED, applyMove, createProjectList, movePlan, moveResult, projectRows, skipWords } from "./setup-groups.js";
import { assign, assignmentCount, assignmentFor, organizationAdapters, removeNamespace, rename, reorder } from "./work-organization.js";

const counted = (count, noun) => `${count} ${noun}${count === 1 ? "" : "s"}`;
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
const steps = ["Workspace", "Source", "Groups", "Projects", "Review"];
const notices = {
  conflict: "Another change was saved first. The current settings are shown, and your own changes are still here. Check them and save again.",
  unknown: "AID did not confirm the change. It may have been saved. Check the current settings before you try again.",
  failed: "AID could not save this change. Nothing was changed.",
  refused: "AID refused this change. Nothing was changed.",
  unavailable: "The settings are unavailable or cannot be saved. Your projects stay visible.",
  busy: "Another settings change is still pending."
};
const refusalWords = {
  "label-duplicate": "A group with that name already exists (names ignore case).",
  "label-invalid": "Enter a group name of up to 80 letters (accented letters and emoji count more than once).",
  "namespace-limit": "The 64 group limit has been reached.",
  "binding-limit": "AID supports up to 2,048 project folders. The limit has been reached.",
  "path-invalid": "Enter a full folder path, such as ~/Developer. Leave off any trailing slash.",
  missing: "AID could not find that folder. Check the spelling or copy its path from Finder.",
  "not-directory": "Choose the folder that contains your projects.",
  "forbidden-location": "Choose a dedicated project folder, such as ~/Developer. Your home folder and system folders cannot be workspaces.",
  "symlink-component": "Part of this path is a link. Enter the path of the actual folder instead.",
  "not-owned": "Choose a folder owned by your macOS account.",
  "writable-by-others": "Choose a folder where only your macOS account has write permission.",
  "not-local": "Choose a folder on a local APFS or Mac OS Extended volume.",
  unreadable: "AID could not read this folder. Check its permissions or choose another folder.",
  "root-changed": "The workspace folder changed while AID was using it. Choose the folder again.",
  "root-overlap": "That folder overlaps an already registered workspace folder.",
  "root-limit": "The 16 workspace folder limit has been reached.",
  "folder-exists": "That folder is already included.",
  "folder-unknown": "That folder is no longer in the included list.",
  "folder-limit": "The 512 included folder limit has been reached.",
  "catalogue-refused": "AID could not use the current project list folder. Your projects stay visible."
};

export function mountSetup(root, client, { directory = () => null, presentation = () => null, sourceContext = () => null, changed = () => {}, opened = () => {}, refreshCatalogue = () => {}, openSettings, openProject, openArea = () => {}, showProjects = () => {}, observation = () => null, artifacts = () => null } = {}) {
  let active = false, generation = 0, readTurn = 0, readPromise = null, pending = false, reading = false, currentStep = 0, isOpen = false;
  let guided = false, guideStep = null;
  const progressKey = "aid.walkthrough.step";
  let setup = null, organization = null, note = "", readProblem = false, modalKind = "", modalDraft = null;
  let draft = freshDraft(), runtime = null;
  let folderRevision = 0;
  let chooser = freshChooser(), chooserRequest = null;
  let searchState = freshSearch();
  // The walkthrough's own state. counts holds what AID counted in suggested
  // folders; choices holds the Services and Artifacts settings read for the
  // last step. Both end with the walkthrough.
  let survey = null, counts = new Map(), choosing = "", following = null, choices = {}, choiceTurn = 0, settingsControl = "";
  // checking is a new look the user asked for. checked is its outcome in words
  // when it was not confirmed. switching holds a checked folder that would
  // replace the registered one and waits for the user's confirmation.
  let summaryNodes = null, checking = false, checked = "", switching = null;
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
  function invalidateScope() { switching = null; mainNotices.clear(); chooser = { ...freshChooser(), turn: chooser.turn + 1 }; searchState = freshSearch(); draft.selected.clear(); resetFolderValidation(); if (modalKind === "project" && !modalDraft?.bindingId && dialog.open) dialog.close(); }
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
  // Outside the redrawn panel, so that a screen reader hears each change once.
  const live = el("p", "", "visually-hidden"); live.setAttribute("role", "status");
  top.append(title, walkthrough, settings); root.append(top, panel, live, dialog);
  let opener = null, dialogBackdropPress = false, modalSaving = false, moving = false, pendingFocusControl = "";
  const modalBusy = () => pending || modalSaving || moving;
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
    if (active) (opener?.isConnected ? opener : [...panel.querySelectorAll("button")].find(b => (b.dataset.control || b.textContent) === (opener?.dataset.control || opener?.textContent)) || settings).focus();
  });
  const mainNotices = new Map();
  const mainState = () => ({ ready: Boolean(!readProblem && setup?.available && sourceContext() !== null && runtime?.catalogueContext === sourceContext()), bindings: setup?.setup?.bindings ?? [] });
  const adapters = organizationAdapters(() => readProblem ? null : setup, () => readProblem ? null : organization, presentation, mainState);
  const payload = () => setup?.setup;
  const org = () => organization?.organization;
  const can = member => !pending && !reading && !readProblem && !chooserRequest && editable(member === "setup" ? setup : organization);
  function freshDraft() { return { path: "", title: "", validated: null, confirmed: false, folderError: "", mode: null, catalogue: "", selected: new Set() }; }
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
  async function mutate(operation, values, { preserveModal = false, quiet = false } = {}) {
    const member = ["saveOrganization", "createNamespace"].includes(operation) ? "organization" : "setup";
    if (!active || !can(member)) return null;
    const version = generation;
    pending = true; note = quiet ? "" : "Saving…"; render();
    const result = await client.setupOperation(operation, { ifRevision: (member === "setup" ? setup : organization).revision, ...values });
    if (!active || version !== generation) return null;
    pending = false;
    if (result.outcome === "saved") {
      // Strip operation-only members; read payloads remain the exact envelopes.
      const { created: _created, skipped: _skipped, registered: _registered, ...envelope } = result.envelope;
      const before = sourceIdentity();
      if (member === "setup") setup = envelope; else organization = envelope;
      if (before !== sourceIdentity()) invalidateScope();
      note = quiet ? "" : (envelope.persistent ? "Saved." : "Saved in memory for this AID session only.");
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
      if (!current() || !adapters.canSelectMain()) throw new Error("Reload Work settings and confirm the source of the project list before you choose a main folder.");
      let binding = adapters.binding(item);
      if (!binding) {
        const registered = await mutate("registerRecords", { rootId: payload().workspace.root.rootId, recordKeys: [item.record_key] });
        if (!registered || !current()) throw new Error(note || "AID did not confirm that the folder was added.");
        await read();
        binding = adapters.binding(item);
      }
      if (!binding || !current() || !adapters.canSelectMain()) throw new Error("AID could not confirm this folder. Reload the settings and try again.");
      if (!await mutate("selectMain", { bindingId: binding.bindingId })) throw new Error(note || "The main folder choice was not confirmed.");
      if (active && version === generation) { mainNotices.set(item.id, "Main folder saved."); changed(); }
    } catch (error) {
      if (active && version === generation) { mainNotices.set(item.id, error.message || "The main folder choice was not confirmed."); changed(); }
      throw error;
    }
  };
  adapters.manageGroups = () => { void open(2); };
  const canEdit = binding => can("organization") && Boolean(binding || ready() && can("setup"));
  adapters.canEditProject = item => active && item?.kind === "project" && canEdit(adapters.binding(item));
  adapters.editProject = (item, invoking) => {
    if (adapters.canEditProject(item)) projectEdit(item, adapters.binding(item), invoking);
  };
  const saveOrg = (value, options) => mutate("saveOrganization", { organization: value }, options);
  function go(step) {
    if (guided) {
      guideStep = walkthroughSteps[step].id;
      try { localStorage.setItem(progressKey, guideStep); } catch { /* Keep progress for this session. */ }
    }
    switching = null; checked = "";
    chooser.turn++; pendingFocusControl = ""; currentStep = step; note = ""; render(true);
    if (guided && step === 1) void showSummary(); else stopFollowing();
  }
  async function open(initialStep = null, walkthroughMode = false) {
    if (!active || isOpen) return;
    guided = walkthroughMode;
    isOpen = true; settings.disabled = true; settings.setAttribute("aria-expanded", "true"); panel.hidden = false; opened(true); currentStep = guided ? resumeWalkthrough(payload()?.workspace.root, guideStep) : initialStep !== null ? initialStep : (payload()?.workspace.root ? 2 : 0);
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
    if (guided && currentStep === 1) void showSummary();
  }
  function close({ focus = true } = {}) {
    folderRevision++;
    chooser.turn++; pendingFocusControl = ""; isOpen = false;
    endGuide();
    panel.hidden = true;
    if (dialog.open) dialog.close();
    render();
    opened(false);
    if (focus) (guided && !walkthrough.hidden ? walkthrough : settings).focus();
  }
  function notice(text) { const n = el("p", text, "setup-notice"); n.setAttribute("role", "status"); return n; }
  function actions(...children) { const n = el("div", null, "setup-actions"); n.append(...children); return n; }
  function namespaceSelect(value = null, omit = "", choiceRequired = false, create = false) {
    const n = el("select");
    if (choiceRequired) {
      const placeholder = new Option("Choose a group again", "choice-required"); placeholder.disabled = true; n.append(placeholder);
    }
    n.append(new Option("Unassigned", ""));
    for (const ns of org()?.namespaces ?? []) if (ns.id !== omit) n.append(new Option(ns.label, ns.id));
    if (create) n.append(new Option("New group…", NEW_GROUP));
    n.value = choiceRequired ? "choice-required" : value || ""; return n;
  }
  // Keep the stale ID in the draft as evidence, never as an invisible pending
  // value or an implicit Unassigned. Only a new select change clears the hold.
  function reconcileModalNamespaces() {
    const d = modalDraft;
    if (!d || !org()) return;
    if (modalKind === "delete" || modalKind === "project") {
      const value = modalKind === "delete" ? d.replacement : d.namespaceId;
      if (value !== null && value !== NEW_GROUP && !org().namespaces.some(n => n.id === value)) {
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
    const d = modalDraft, heading = el("h2", modalKind === "delete" ? `Delete ${d.label}?` : modalKind === "project" ? "Group and name" : d.id ? "Rename group" : "Create group");
    content.append(heading);
    if (d.namespaceChoiceRequired) content.append(notice("The group you chose no longer exists. Choose another group or Unassigned. Your other changes are kept."));
    if (d.subjectMissing) content.append(notice("This group was deleted in another browser. Choose Cancel and check the current groups."));
    if (modalKind === "delete") {
      if (org()) content.append(paragraph(`${counted(assignmentCount(org(), d.id), "project")} will move to the group you choose. Both changes are saved together.`));
      const select = namespaceSelect(d.replacement, d.id, d.namespaceChoiceRequired); select.setAttribute("data-focus", "replacement"); select.addEventListener("change", () => {
        if (select.value === "choice-required") return;
        d.replacement = select.value || null; d.namespaceChoiceRequired = false; d.confirm = false; renderModal();
      });
      content.append(field("Move its projects to", select), check("Delete this group and move its projects as shown above.", d.confirm, value => { d.confirm = value; }));
    } else if (modalKind === "project") {
      content.append(paragraph(`Original name: ${d.declared}`), code(d.path || "AID checks the folder when you add it."));
      if (d.unresolved) content.append(notice("AID cannot match this project to a folder right now. Your choices are kept, but they are not applied to another folder."));
      const name = input(d.name, value => { d.name = value; }); name.setAttribute("data-focus", "name");
      const select = namespaceSelect(d.namespaceId, "", d.namespaceChoiceRequired, true); select.setAttribute("data-focus", "namespace"); select.addEventListener("change", () => {
        if (select.value === "choice-required") return;
        d.namespaceId = select.value || null; d.namespaceChoiceRequired = false; renderModal();
      });
      content.append(field("Personal name", name, "Optional. Leave it blank to use the original name."), field("Group", select));
      if (d.namespaceId === NEW_GROUP) {
        const label = input(d.newLabel, value => { d.newLabel = value; }); label.setAttribute("data-focus", "new-label"); content.append(field("New group name", label));
      }
      content.append(paragraph("These choices are private to AID. They do not rename folders, change project files or turn on server controls."));
      if (d.registered) content.append(notice("The folder was added, but its group and name are not saved yet. Check them and choose Save again."));
    } else {
      const name = input(d.label, value => { d.label = value; }); name.setAttribute("data-focus", "label"); content.append(field("Group name", name, "Up to 80 letters (accented letters and emoji count more than once). AID ignores case when it looks for duplicates."));
    }
    if (note) content.append(notice(note));
    const cancel = button("Cancel", () => dialog.close(), modalBusy());
    const submit = el("button", modalBusy() ? "Saving…" : modalKind === "delete" ? "Delete and move" : "Save"); submit.type = "submit"; submit.disabled = modalBusy() || !can(modalKind === "project" && !d.bindingId ? "setup" : "organization") || Boolean(d.namespaceChoiceRequired || d.subjectMissing);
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
      if (!d.confirm) { note = "Choose where the projects go and tick the box before you delete the group."; renderModal(); return; }
      modalSaving = true;
      try { await saveOrg(removeNamespace(org(), d.id, d.replacement)); }
      finally { if (version === generation) { modalSaving = false; if (active && dialog.open) renderModal(); } }
    } else if (modalKind === "namespace") {
      const label = trimText(d.label);
      if (!validText(label, 80)) { note = refusalWords["label-invalid"]; renderModal(); return; }
      modalSaving = true;
      try {
        if (d.id) await saveOrg(rename(org(), d.id, label));
        else await createGroup(label);
      } finally { if (version === generation) { modalSaving = false; if (active && dialog.open) renderModal(); } }
    } else if (modalKind === "project") {
      const name = optionalText(d.name);
      if (name !== null && !validText(name, 160)) { note = "Enter a name of up to 160 letters (accented letters and emoji count more than once)."; renderModal(); return; }
      const newLabel = trimText(d.newLabel);
      if (d.namespaceId === NEW_GROUP && !validText(newLabel, 80)) { note = refusalWords["label-invalid"]; renderModal(); return; }
      if (!d.bindingId && (!ready() || !can("organization"))) { note = "Confirm the source of the project list before you add a folder."; renderModal(); return; }
      modalSaving = true;
      try {
        if (!d.bindingId) {
          const saved = await mutate(d.candidateId ? "registerCheckouts" : "registerRecords", { rootId: payload().workspace.root.rootId, ...(d.candidateId ? { candidateIds: [d.candidateId] } : { recordKeys: [d.recordKey] }) }, { preserveModal: true });
          if (!saved || !active || version !== generation) return;
          const binding = saved.setup.bindings.find(b => b.recordKey === d.recordKey && b.state === "resolved");
          if (!binding) { note = `The folder was not added. ${skipReasons(saved.skipped)}`; render(); return; }
          d.bindingId = binding.bindingId; d.path = binding.path; d.registered = true;
          // Registration is durable before the second file. Read organization's
          // binding proof, without losing the pending private choices.
          await read();
          if (!active || version !== generation) return;
        }
        if (!can("organization") || !org()) { note = "The folder was added, but its group and name cannot be saved now. Reload the settings, then try again."; render(); return; }
        if (d.namespaceId === NEW_GROUP) {
          const created = await createGroup(newLabel, { preserveModal: true });
          if (!active || version !== generation) return;
          if (!created) { if (d.registered) { note = `The folder was added, but the group was not created. ${note}`; render(); } return; }
          d.namespaceId = created; d.newLabel = "";
        }
        reconcileModalNamespaces();
        if (d.namespaceChoiceRequired) { renderModal(); return; }
        const saved = await saveOrg(assign(org(), d.bindingId, d.namespaceId, name), { preserveModal: true });
        if (!active || version !== generation) return;
        if (saved) { modalSaving = false; dialog.close(); note = "Group and name saved."; render(); }
        else if (d.registered) { note = `The folder was added, but AID did not confirm its group and name. ${note} Check them and choose Save again.`; render(); }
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
      declared: item?.name || candidate?.display || "Not in the current project list", path: binding?.path || item?.repository || "", name: choice.displayName || "", namespaceId: choice.namespaceId, newLabel: "", unresolved: binding && binding.state !== "resolved", registered: false }, invoking);
  }
  function workspace(body) {
    const roots = workspaceRoots(payload()?.workspace);
    body.append(paragraph("Add one or more folders containing your projects. AID finds Git repositories and linked worktrees by itself. Names and groups you give never change your files."));
    if (roots.length) {
      const list = el("div", null, "setup-list");
      for (const r of roots) {
        const row = el("div", null, "setup-item"), info = el("div", null, "setup-grow");
        info.append(code(r.path), el("small", rootWords[r.identity]));
        row.append(info, button(`Remove folder ${r.path}`, async () => {
          const version = generation;
          const saved = await mutate("removeRoot", { rootId: r.rootId });
          if (!saved || !active || version !== generation) return;
          await read();
          if (active && version === generation) void refreshCatalogue({ reloadOnly: true });
        }, !can("setup")));
        list.append(row);
      }
      body.append(el("h4", "Your workspace folders"), list);
    }
    const fixture = client.snapshot?.mode === "fixture";
    const path = input(draft.path, value => { draft.path = value; resetFolderValidation(); renderConfirmation(); }); path.name = "workspacePath";
    const name = input(draft.title, value => { draft.title = value; }); name.name = "workspaceTitle";
    const pathField = field("Workspace folder", path, fixture ? "The demo uses sample data and cannot open folders on your Mac." : "Enter a path such as ~/Developer, or select the folder in Finder and press Option-Command-C to copy its path.");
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
      confirmation.append(paragraph("Is this the right folder?"), resolvedPath, check("Use this folder in Work.", draft.confirmed, value => {
        draft.confirmed = value;
        updateFolderActions();
      }));
    }
    const validateBtn = button("Check folder", async () => {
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
            draft.folderError = fixture ? "The demo cannot open folders on your Mac." : (refusalWords[draft.validated.reason] || "AID could not use this folder. Choose another project folder.");
          }
        } else draft.folderError = "AID could not complete the folder check. Choose Check folder to try again.";
      }
      render();
    }, !can("setup"));
    body.append(validateBtn, confirmation);
    path.addEventListener("keydown", event => {
      if (event.key !== "Enter" || event.isComposing) return;
      event.preventDefault();
      if (event.repeat || !can("setup")) return;
      if (draft.validated?.verdict !== "ok") validateBtn.click();
    });
    if (payload()?.workspace.root) body.append(notice(`Main workspace folder: ${payload().workspace.root.path}. Confirming a different folder replaces it. To use several folders together, choose Add another folder.`));
    const saveTitleBtn = button("Save workspace title", async () => {
      const title = optionalText(draft.title);
      if (title !== null && !validText(title, 160)) { note = "Enter a title of up to 160 letters (accented letters and emoji count more than once)."; render(); return; }
      await mutate("saveWorkspace", { title });
    }, !can("setup"));
    const addExtraBtn = roots.length ? button("Add another folder", async () => {
      if (!draft.confirmed || draft.validated?.verdict !== "ok") { note = "Check the folder and confirm its path first."; render(); return; }
      const version = generation;
      const saved = await mutate("addRoot", { path: draft.path, confirmCanonicalPath: draft.validated.canonicalPath });
      if (!saved || !active || version !== generation) return;
      draft.path = ""; resetFolderValidation();
      await read();
      if (!active || version !== generation) return;
      if (ready()) void refreshCatalogue({ reloadOnly: true });
      note = `Workspace folder added. ${externalList() ? "The project list still comes from the other program." : "Projects are updating automatically."}`;
      render();
    }, !can("setup")) : null;
    const confirmBtn = button("Confirm folder and continue", async () => {
      if (draft.validated?.verdict !== "ok" || !draft.confirmed) { note = "Check the folder and confirm its path first."; render(); return; }
      const title = optionalText(draft.title);
      if (title !== null && !validText(title, 160)) { note = "Enter a title of up to 160 letters (accented letters and emoji count more than once)."; render(); return; }
      const version = generation;
      const existing = payload().workspace.root;
      const saved = existing?.identity === "matched" && existing.path === draft.validated.canonicalPath ? setup : await mutate("registerRoot", { path: draft.path, confirmCanonicalPath: draft.validated.canonicalPath, replaceRootId: existing?.rootId ?? null });
      if (!saved || !active || version !== generation) return;
      if (title !== payload().workspace.title && !await mutate("saveWorkspace", { title })) { if (active && version === generation) { note = `The folder was saved, but AID did not confirm the title. ${note}`; render(); } return; }
      await read();
      if (!active || version !== generation) return;
      if (ready() && payload()?.provider.applied.mode === "bundled") {
        void refreshCatalogue({ reloadOnly: true });
        go(2);
      } else {
        go(1);
      }
    }, !can("setup"));
    renderConfirmation();
    body.append(actions(...[saveTitleBtn, addExtraBtn, confirmBtn].filter(Boolean)));
  }
  function connect(body) {
    const p = payload()?.provider;
    // ready() proves that the saved source runs. No list is in use without one.
    const off = p?.state === "in-sync" && p.desired?.mode === "none", inUse = ready() || off;
    body.append(paragraph("Choose where the project list in Work comes from. A new choice takes effect only after you confirm it in Terminal."));
    const modes = [["bundled", "Find projects with AID", "AID looks for Git projects in your workspace folders."], ["external", "Use a project list from another program", "That program creates and updates the list. AID only reads it."], ["none", "No project list for now", "Work stays empty. Your groups and names are kept."]];
    for (const [value, label, hint] of modes) {
      const radio = input(); radio.type = "radio"; radio.name = "setupProvider"; radio.value = value; radio.checked = draft.mode === value;
      radio.addEventListener("change", () => { draft.mode = value; draft.confirmed = false; render(); });
      const row = el("label", null, "setup-check"); row.append(radio, el("span", label)); body.append(row, el("small", hint, "setup-muted"));
    }
    if (draft.mode === "external") {
      const path = input(draft.catalogue, value => { draft.catalogue = value; }); path.name = "cataloguePath";
      body.append(field("Folder of the project list", path, "The folder in which the other program saves its list, not a project folder."));
    }
    body.append(button("Save this choice", async () => {
      const mode = draft.mode, catalogueDirectory = mode === "external" ? draft.catalogue : null;
      if (!mode || mode === "external" && !catalogueDirectory) { note = "Choose a source. For another program, also enter the folder of its project list."; render(); return; }
      const saved = await mutate("stageProvider", { mode, catalogueDirectory });
      if (saved) { note = ready() ? "Choice saved. This source is already in use." : "Choice saved. It takes effect after you confirm it in Terminal with the command below."; render(); }
    }, !can("setup") || !draft.mode || draft.mode === "bundled" && payload()?.workspace.root?.identity !== "matched"));
    body.append(paragraph(`In use now: ${sourceName(p?.applied.mode)}. Your saved choice: ${p?.desired?.mode ? sourceName(p.desired.mode) : "none"}.`));
    if (p?.desired?.catalogueDirectory) body.append(paragraph("Folder of the saved choice:"), code(p.desired.catalogueDirectory));
    if (p?.applied.catalogueDirectory) body.append(paragraph("Folder in use now:"), code(p.applied.catalogueDirectory));
    if (p?.applied.workspaceRoot) body.append(code(p.applied.workspaceRoot));
    if (runtime && !inUse) body.append(paragraph(`The running AID reports: ${sourceName(runtime.mode)}; settings ${runtime.registrationConfirmed ? "confirmed" : "not confirmed"}${runtime.mode === "bundled" ? `; project search ${runtime.workerOwned ? "active" : "not active"}` : ""}.`));
    else if (!runtime) body.append(notice("AID could not check which source is in use. Reload the settings to check again."));
    if (ready()) body.append(notice(runtime.producerId === null
      ? "The project list from another program is in use and matches your workspace folder. This does not show whether that program keeps the list up to date."
      : "This source is in use and matches your workspace folder. This does not show whether the project list is up to date."));
    else if (!off) body.append(notice("Your choice is not in use yet. You can put projects into groups once it is."));
    if (!inUse) body.append(paragraph("To use your choice, run this in Terminal and confirm the change it shows:"), code("aid setup --apply"), paragraph("AID restarts when you confirm. Then come back here, log in again if needed and choose Check again."));
    body.append(actions(button("Check again", () => { void read(); }, pending || reading), ...(inUse ? [] : [button("Log out to log in again", () => client.logout(), pending)]), button("Continue to groups", () => go(2), pending)));
  }
  // Why projects cannot be put into groups now, with the one step that helps.
  function groupsBlocked() {
    if (payload()?.workspace.root?.identity !== "matched") return ["To put projects into groups, choose your workspace folder first.", "Choose workspace folder", () => go(0)];
    if (!ready()) return ["To put projects into groups, confirm the source of your project list first.", "Go to Source", () => go(1)];
    if (!mainState().ready || !directory()) return ["The project list is not available right now, so AID cannot show which project is in which group.", "Check again", async () => { await refreshCatalogue({ reloadOnly: true }); await read(); }];
    return null;
  }
  let listed = { sources: [], rows: [] };
  function currentRows() {
    const sources = [setup, organization, runtime, directory(), presentation(), sourceContext()];
    if (sources.some((source, index) => source !== listed.sources[index])) listed = { sources, rows: projectRows(adapters.projectGroups((directory()?.projects ?? []).filter(r => r.kind === "project")), adapters) };
    return listed.rows;
  }
  const matchedRoots = () => workspaceRoots(payload()?.workspace).filter(r => r.identity === "matched");
  const createGroup = async (label, options) => (await mutate("createNamespace", { label, afterId: org().namespaces.at(-1)?.id ?? null }, options))?.created ?? null;
  // Up to three confirmed writes: the new group, the projects AID does not know
  // yet, and then every group choice in one save. A step that fails ends the
  // move, and the answer says what is already saved.
  async function moveProjects(selected, choice, newLabel) {
    if (modalBusy() || !can("organization") || !can("setup") || groupsBlocked()) return { text: notices.unavailable, reasons: [] };
    const version = generation, current = () => active && version === generation, label = trimText(newLabel), done = [], quiet = { quiet: true };
    if (choice === NEW_GROUP && !validText(label, 80)) return { text: refusalWords["label-invalid"], reasons: [] };
    // Earlier steps stay saved, so a note such as "Nothing was changed." would be
    // wrong after one. A last save without an answer may still have moved them.
    const stopped = () => {
      const saved = done.join(" and "), unsure = note.startsWith(notices.unknown) && saving;
      const text = unsure ? [note, ...(saved ? [`${saved}.`] : [])].join(" ") : saved ? `${saved}, but no project was moved.` : [...(note ? [note] : []), "No project was moved."].join(" ");
      // The list is not on the page while a settings file cannot be used.
      note = !readProblem && payload() && org() ? "" : text;
      return { text, reasons: [] };
    };
    let saving = false;
    moving = true; note = ""; render();
    try {
      let to = choice === UNASSIGNED ? null : choice;
      if (choice === NEW_GROUP) {
        to = await createGroup(label, quiet);
        if (!current()) return null;
        if (!to) return stopped();
        projectList.created(to); done.push(`The group ${label} was created`);
      }
      const plan = movePlan(selected, to, matchedRoots(), adapters), skipped = [];
      let added = 0;
      for (const step of plan.register) {
        const saved = await mutate("registerRecords", step, quiet);
        if (!current()) return null;
        if (!saved) return stopped();
        added += saved.registered.length; skipped.push(...saved.skipped);
        if (added) done.splice(choice === NEW_GROUP ? 1 : 0, 1, `${counted(added, "project folder")} ${added === 1 ? "was" : "were"} added to AID`);
      }
      // The organization answers for the new folders only after a fresh read.
      if (plan.register.length) {
        const fresh = await read();
        if (!current()) return null;
        // Another browser may have removed the group, or a file may be unusable now.
        if (!fresh || !can("setup") || !can("organization") || to !== null && !org().namespaces.some(n => n.id === to)) return stopped();
      }
      const moved = plan.changed.filter(row => row.members.some(m => adapters.binding(m)));
      const unmoved = plan.changed.filter(row => !moved.includes(row)).map(row => ({ row, reason: skipWords(row, skipped, matchedRoots()) }));
      saving = true;
      if (moved.length && !await saveOrg(applyMove(org(), moved, to, adapters), quiet)) return current() ? stopped() : null;
      if (!current()) return null;
      draft.selected.clear();
      return moveResult({ selected: selected.length, moved, unmoved, label: org().namespaces.find(n => n.id === to)?.label ?? "Unassigned", shownAsUnassigned: to !== null });
    } finally { if (current()) { moving = false; render(); } }
  }
  const projectList = createProjectList({
    ticked: () => draft.selected, move: moveProjects,
    edit: (row, invoking) => projectEdit(row.main, adapters.binding(row.main), invoking),
    chooseMain: row => { close({ focus: false }); openProject(row.key); }
  });
  function namespaces(body) {
    body.append(paragraph("Groups are optional labels for sorting your projects. They are private to AID and do not create folders. Projects without a group are listed under Unassigned."));
    const blocked = groupsBlocked(), rows = blocked ? [] : currentRows(), spaces = org().namespaces;
    const bound = new Set(rows.flatMap(row => row.members.map(m => adapters.binding(m)?.bindingId)));
    const head = el("div", null, "setup-title");
    head.append(el("h3", "Your groups"), button("Create group", event => { note = ""; showModal("namespace", { id: null, label: "" }, event.currentTarget); }, !can("organization") || spaces.length >= 64));
    const list = el("div", null, "setup-list");
    const small = (text, label, run, disabled) => { const b = button(text, run, disabled); b.setAttribute("aria-label", label); b.dataset.control = label; return b; };
    const count = (id, label) => {
      if (blocked) return el("span", counted(id === UNASSIGNED ? 0 : assignmentCount(org(), id), "project"), "setup-muted");
      const total = rows.filter(row => (row.group ?? UNASSIGNED) === id).length, lost = org().assignments.filter(a => a.namespaceId === id && !bound.has(a.bindingId)).length;
      const show = small(counted(total, "project"), `Show projects in ${label}: ${total}`, () => projectList.show(id)); show.classList.add("setup-count");
      if (!lost) return show;
      const both = el("span"); both.append(show, el("small", `${lost} more ${lost === 1 ? "needs" : "need"} attention, see below`)); return both;
    };
    spaces.forEach((n, index) => {
      const row = el("div", null, "setup-item"), locked = !can("organization"), name = el("span", null, "setup-grow"); name.append(el("strong", n.label), count(n.id, n.label));
      row.append(name,
        small("Rename", `Rename ${n.label}`, event => { note = ""; showModal("namespace", { id: n.id, label: n.label }, event.currentTarget); }, locked),
        small("Up", `Move ${n.label} up`, () => { void saveOrg(reorder(org(), n.id, -1)); }, locked || index === 0),
        small("Down", `Move ${n.label} down`, () => { void saveOrg(reorder(org(), n.id, 1)); }, locked || index === spaces.length - 1),
        small("Delete", `Delete ${n.label}`, event => { note = ""; showModal("delete", { ...n, replacement: null, confirm: false }, event.currentTarget); }, locked)); list.append(row);
    });
    if (!blocked) { const row = el("div", null, "setup-item"), name = el("span", null, "setup-grow"); name.append(el("span", "Unassigned"), count(UNASSIGNED, "Unassigned")); row.append(name); list.append(row); }
    body.append(head, list.childElementCount ? list : el("p", "No groups yet.", "setup-muted"));
    if (blocked) { const [text, label, run] = blocked, box = el("div", null, "setup-notice setup-blocked"); box.append(paragraph(text), button(label, run, pending || reading)); body.append(box); }
    else if (!rows.length) body.append(notice("No projects are listed right now."));
    else {
      projectList.update({ rows, namespaces: spaces, busy: moving || pending || reading, editable: row => canEdit(adapters.binding(row.main)) });
      body.append(projectList.element);
    }
    const unresolved = payload()?.bindings.filter(b => b.state !== "resolved") ?? [];
    if (unresolved.length) {
      body.append(el("h3", "Saved projects that need attention"), paragraph("Their groups and names are kept. AID does not apply them to another folder by itself."));
      for (const b of unresolved) {
        const row = el("div", null, "setup-item"); row.append(code(b.path), el("span", b.reason ? bindingWords[b.reason] ?? "Folder not found or changed" : "Removed by you"), button("Edit group and name", event => projectEdit(null, b, event.currentTarget), !can("organization"))); body.append(row);
      }
    }
    body.append(actions(button("Continue to projects", () => go(3))));
  }
  // Navigation validity and the client operation's lifetime are separate. An
  // edit, pause or stage change invalidates the answer without releasing the
  // operation lock. Settlement redraws even when that answer is obsolete.
  async function requestChooser(operation, values, rootId = payload()?.workspace.root?.rootId) {
    if (!active || !isOpen || chooserRequest || pending || reading || readProblem || !rootId) return null;
    const roots = workspaceRoots(payload()?.workspace);
    const matchedRoot = roots.find(r => r.rootId === rootId && r.identity === "matched");
    if (!matchedRoot) return null;
    const request = { generation, turn: ++chooser.turn, identity: sourceIdentity(), message: operation === "listDirectory" ? "Reading this folder only…" : operation === "searchDirectory" ? "Searching workspace folders…" : "Checking this folder…" };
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
      searchState.message = "The folder search could not be completed. Try again.";
    }
    render();
  }
  // Folders without Git only reach the list that AID collects itself.
  const externalList = () => payload()?.provider.applied.mode === "external";
  function searchFoldersView(body) {
    const roots = workspaceRoots(payload()?.workspace);
    const matchedRoots = roots.filter(r => r.identity === "matched");
    if (!matchedRoots.length) return;
    if (externalList()) { includedFolders(body); return; }
    if (!matchedRoots.some(r => r.rootId === searchState.rootId)) searchState.rootId = matchedRoots[0].rootId;
    const locked = pending || reading || readProblem || Boolean(chooserRequest);
    body.append(el("h3", "Add folders without Git"), paragraph("Search your workspace folders for projects without Git and include them in Work."));
    if (matchedRoots.length > 1) {
      const sel = el("select");
      for (const r of matchedRoots) sel.append(new Option(r.path, r.rootId));
      sel.value = searchState.rootId;
      sel.addEventListener("change", () => { searchState.rootId = sel.value; searchState.result = null; searchState.message = ""; render(); });
      body.append(field("Workspace folder to search", sel));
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
        info.append(el("strong", entry.display), el("small", `${isGit ? "Git repository" : isExplicit ? "Included folder" : "Folder without Git"}${entry.registered ? " · Added" : ""}`));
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
    includedFolders(body);
  }
  function includedFolders(body) {
    const locked = pending || reading || readProblem || Boolean(chooserRequest);
    const explicitFolders = payload()?.workspace.explicitFolders ?? [];
    if (explicitFolders.length) {
      body.append(el("h4", "Included folders without Git"));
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
      chooser.message = ["candidate-unknown", "cursor-unknown"].includes(result.code) ? "The list is out of date. Browse the workspace again, then select the folder again." : "This folder could not be read, so AID does not know what is in it. Reload the settings if the workspace changed.";
      if (["candidate-unknown", "cursor-unknown", "root-changed", "root-unknown"].includes(result.code)) { chooser.selected.clear(); chooser.trail = []; }
      if (["root-changed", "root-unknown"].includes(result.code)) await read();
    }
    render();
  }
  async function resolveExact() {
    if (chooserRequest || pending || reading) return;
    const relativePath = chooser.exact;
    if (!validRelativePath(relativePath)) { chooser.message = "Enter a path inside the workspace folder, such as clients/shop. It may have up to 16 parts and must not contain . or .. parts."; render(); return; }
    const result = await requestChooser("resolveDirectory", { relativePath });
    if (!result) return;
    if (result.outcome === "saved") {
      if (chooser.selected.size >= 256) { chooser.message = "Select at most 256 folders at a time."; render(); return; }
      chooser.selected.set(result.envelope.candidateId, { ...result.envelope, relative: relativePath });
      chooser.message = "Folder selected. Choose Add selected folders to add it.";
    } else chooser.message = "This folder was not selected. Check the path and try again.";
    render();
  }
  function chooserView(body) {
    const matched = payload()?.workspace.root?.identity === "matched", locked = !matched || pending || reading || readProblem || Boolean(chooserRequest);
    body.append(el("h3", "Workspace folders"), code(payload()?.workspace.root?.path || "Choose a workspace folder under Workspace first."),
      button("Browse workspace", () => { void navigate([]); }, locked));
    const chooserStatus = notice(chooser.message);
    chooserStatus.hidden = !chooser.message;
    const exact = input(chooser.exact, value => {
      chooser.exact = value; chooser.turn++;
      if (chooserRequest) {
        chooserRequest.message = "Waiting for the previous request to finish.";
        chooser.message = chooserRequest.message;
        chooserStatus.textContent = chooser.message;
        chooserStatus.hidden = !chooser.message;
      }
    }); exact.name = "relativePath";
    body.append(field("Path inside the workspace folder", exact, "For example clients/shop."), button("Select this folder", () => { void resolveExact(); }, locked), chooserStatus);
    if (chooser.page) {
      const page = chooser.page;
      body.append(paragraph(`Browsing: ${chooser.trail.map(e => e.display).join(" / ") || "workspace folder"}`));
      if (chooser.trail.length) body.append(button("Back to parent folder", () => { void navigate(chooser.trail.slice(0, -1)); }, locked));
      if (page.incomplete) body.append(notice("This list is incomplete: some folders could not be read."));
      if (page.truncated) body.append(notice("This folder has more than 4,096 entries, so some are missing here. Enter the path if you know it."));
      if (Object.keys(page.omitted).length) body.append(notice(`Not listed: ${omittedWords(page.omitted)}.`));
      const list = el("div", null, "setup-list");
      for (const entry of page.entries) {
        const row = el("div", null, "setup-item"), info = el("div", null, "setup-grow");
        info.append(el("strong", entry.display), el("small", `${entry.markers.length ? `Contains ${entry.markers.join(", ")}. ` : ""}${entry.record ? "In the project list." : "No clear match in the project list yet."}`));
        const box = check(`Select folder ${entry.display}`, chooser.selected.has(entry.candidateId), value => {
          if (value && chooser.selected.size >= 256) { chooser.message = "Select at most 256 folders at a time."; render(); return; }
          if (value) chooser.selected.set(entry.candidateId, entry); else chooser.selected.delete(entry.candidateId);
          render();
        });
        box.querySelector("input").disabled = locked; box.querySelector("input").name = `candidate-${entry.candidateId}`;
        row.append(box, info, button(`Browse ${entry.display}`, () => { void navigate([...chooser.trail, entry]); }, locked)); list.append(row);
      }
      if (!page.entries.length) list.append(paragraph(page.incomplete || page.truncated ? "No folders to select here, but the list is incomplete." : "No folders to select here."));
      body.append(list);
      if (page.nextCursor) body.append(button("More folders", () => { void navigate(chooser.trail, page.nextCursor); }, locked));
    }
    if (!chooser.selected.size) return;
    body.append(el("h3", "Selected folders"), paragraph("AID checks each folder again when you add it. Your files stay as they are."));
    for (const entry of chooser.selected.values()) {
      const row = el("div", null, "setup-item"), binding = entry.record && payload().bindings.find(b => b.recordKey === entry.record.recordKey && b.projectId === entry.record.projectId && b.state === "resolved");
      row.append(code(entry.relative || entry.display), el("span", binding ? "Added" : "Not added yet", "setup-muted"), button(`Deselect ${entry.display}`, () => { chooser.selected.delete(entry.candidateId); render(); }, pending));
      if (!entry.record) row.append(paragraph(`AID found no clear match for this folder in the project list yet.${externalList() ? "" : " If it does not use Git, include it under Add folders without Git above."}`));
      else row.append(button(`Edit group and name of ${entry.display}`, event => {
        const item = directory()?.projects?.find(r => r.record_key === entry.record.recordKey);
        projectEdit(item, binding, event.currentTarget, entry);
      }, !canEdit(binding)));
      body.append(row);
    }
    body.append(button("Add selected folders", async () => {
      const selected = [...chooser.selected.values()], candidates = selected.filter(e => e.record && !payload().bindings.some(b => b.recordKey === e.record.recordKey && b.projectId === e.record.projectId && b.state === "resolved"));
      if (!candidates.length) { chooser.message = "There is nothing new to add: the selected folders are already added or have no clear match in the project list yet."; render(); return; }
      const version = generation;
      const saved = await mutate("registerCheckouts", { rootId: payload().workspace.root.rootId, candidateIds: candidates.map(e => e.candidateId) });
      if (!saved || !active || version !== generation) return;
      await read(); if (!active || version !== generation) return;
      chooser.message = `${counted(saved.registered.length, "folder")} added to Unassigned; ${saved.skipped.length} skipped. ${skipReasons(saved.skipped)}`;
      if (saved.skipped.some(s => s.reason === "candidate-unknown")) chooser.message += " Select those folders again.";
      render();
    }, locked || !ready() || !can("setup")));
  }
  function projects(body) {
    body.append(paragraph("Projects in the list need no extra step here. To give them a group or a name of your own, use Groups."));
    searchFoldersView(body);
    body.append(paragraph("You can browse your workspace folder or enter a path inside it. Selecting a folder does not add it yet."));
    chooserView(body);
    body.append(actions(button("Continue to review", () => go(4))));
  }
  function review(body) {
    body.append(paragraph("These settings are private to AID. They do not change your project files or running servers."),
      paragraph(`Workspace: ${payload()?.workspace.title || "My workspace"}`), code(payload()?.workspace.root?.path || "No workspace folder yet"),
      paragraph(`Source of the project list: ${sourceName(payload()?.provider.applied.mode)}`), paragraph(`${counted(org()?.namespaces.length ?? 0, "group")}; ${counted(payload()?.bindings.length ?? 0, "project")} added.`),
      actions(button("Return to Work", close)));
    if (chooser.selected.size) body.append(notice(`Selected but not added yet: ${counted(chooser.selected.size, "folder")}. Go back to Projects to add them.`));
  }
  function discoveredProjects() {
    if (!ready() || runtime.catalogueContext !== sourceContext()) return null;
    return directory()?.projects.filter(item => item.kind === "project");
  }
  const say = text => { if (live.textContent !== text) live.textContent = text; };
  const named = (control, b, label = "") => { b.dataset.control = control; if (label) b.setAttribute("aria-label", label); return b; };
  const primary = b => { b.classList.add("setup-primary"); return b; };
  const shortFolder = path => `~/${path.split("/").at(-1)}`;
  function stopSurvey() { survey?.abort(); survey = null; }
  function stopFollowing() { if (following) clearTimeout(following.timer); following = null; }
  function endGuide() { stopSurvey(); stopFollowing(); counts = new Map(); choosing = ""; choiceTurn++; choices = {}; settingsControl = ""; summaryNodes = null; checking = false; checked = ""; switching = null; say(""); }
  // Counts run one folder at a time and only while the folder step is shown.
  async function runSurvey() {
    const wanted = active && isOpen && guided && currentStep === 0 && !switching && !pending && !readProblem;
    if (!wanted) { stopSurvey(); return; }
    const due = () => (payload()?.workspace.suggestedRoots ?? []).filter(path => !counts.has(path));
    if (survey || reading || !due().length) return;
    const owned = survey = new AbortController();
    const show = (path, answer) => { for (const node of panel.querySelectorAll("[data-folder]")) if (node.dataset.folder === path) node.textContent = surveyWords(answer); };
    let busy = 0;
    for (let path = due()[0]; path; path = due()[0]) {
      const answer = await client.surveySuggestion(path, { signal: owned.signal });
      if (survey !== owned) return;
      if (!answer) break;
      show(path, answer);
      // Other pages are counting. Ask again for a while, then leave the words.
      if (answer.problem === "busy" && ++busy < 10) {
        await new Promise(resolve => { setTimeout(resolve, 1500); });
        if (survey !== owned) return;
        continue;
      }
      counts.set(path, answer);
    }
    if (survey !== owned) return;
    survey = null;
    say((payload()?.workspace.suggestedRoots ?? []).filter(path => counts.has(path)).map(path => `${shortFolder(path)}: ${surveyWords(counts.get(path))}`).join(". "));
  }
  // One action checks the folder and saves the exact path the check answered.
  // A folder that would replace a registered one is confirmed first.
  async function chooseFolder(path, control) {
    if (choosing || !can("setup")) return;
    const version = generation, current = () => active && isOpen && version === generation;
    const refuse = message => refuseFolder(path, message);
    resetFolderValidation();
    choosing = control; pending = true; note = ""; say("Checking the folder…"); render();
    const answer = await client.setupOperation("validateRoot", { path });
    if (!active || version !== generation) return;
    pending = false;
    if (!isOpen) { choosing = ""; return; }
    say("");
    if (answer.outcome !== "saved") { refuse("AID could not check this folder. Try again."); return; }
    if (answer.envelope.verdict !== "ok") {
      refuse(client.snapshot?.mode === "fixture" ? "This demo cannot open folders on your Mac. Use live AID to choose this folder." : refusalWords[answer.envelope.reason] || "AID could not use this folder. Choose another project folder.");
      return;
    }
    while (reading && readPromise) await readPromise;
    if (!current()) return;
    if (!can("setup")) { refuse("AID could not save this folder. Try again."); return; }
    const confirmed = answer.envelope.canonicalPath, existing = payload().workspace.root;
    if (existing?.identity === "matched" && existing.path === confirmed) { await folderSaved(confirmed); return; }
    if (!existing) { await saveFolder(path, confirmed, null, refuse); return; }
    // Replacing a registered folder loses choices, so this only asks. Nothing
    // is saved before the user confirms the exact folder shown.
    choosing = ""; switching = { path, confirmed, rootId: existing.rootId, control };
    render(true);
  }
  function refuseFolder(path, message) {
    // The error belongs to the path field, so a refused suggestion is put there too.
    Object.assign(draft, { path, manual: true, folderError: message });
    choosing = ""; switching = null; note = ""; render();
    panel.querySelector('[name="workspacePath"]')?.focus();
  }
  async function saveFolder(path, confirmed, replaceRootId, refuse) {
    const version = generation;
    const saved = await mutate("registerRoot", { path, confirmCanonicalPath: confirmed, replaceRootId });
    if (!active || !isOpen || version !== generation) return;
    if (saved) { await folderSaved(confirmed); return; }
    // Without readable settings the field is not shown and the notice stays.
    if (readProblem) { choosing = ""; switching = null; render(true); } else refuse(note || notices.unknown);
  }
  async function folderSaved(confirmed) {
    const version = generation;
    choosing = ""; switching = null; draft.path = confirmed; draft.manual = false;
    await read();
    if (active && isOpen && version === generation) go(1);
  }
  // What a replacement ends, as the server does it: folders included below the
  // old one are dropped, and a new project source starts, which leaves every
  // earlier registration and the names, groups and main folders on it behind.
  function replacementLosses(rootId, same) {
    const folders = (payload().workspace.explicitFolders ?? []).filter(f => f.rootId === rootId).length, losses = [];
    if (folders) losses.push(`${folders === 1 ? "The folder" : `The ${folders} folders`} without Git that you included from the current folder will no longer be listed in Work.`);
    if (payload().provider.desired?.mode === "bundled" || payload().provider.applied?.mode === "bundled") losses.push("Personal names, groups and main-folder choices you gave to projects stay saved, but they no longer apply to any project. Switching back later does not restore them.");
    if (workspaceRoots(payload().workspace).length > 1) losses.push("Your other workspace folders stay registered.");
    losses.push(same ? "Files in this folder stay as they are." : "Files in both folders stay as they are.");
    return losses;
  }
  function switchStep(body) {
    const root = payload().workspace.root, same = root.path === switching.confirmed, wait = Boolean(choosing) || !can("setup");
    const folder = (label, path) => { const row = el("div"); row.append(el("dt", label), el("dd")); row.lastChild.append(code(path)); return row; };
    const paths = el("dl", null, "setup-switch");
    if (same) paths.append(folder("Folder", root.path)); else paths.append(folder("Current folder", root.path), folder("New folder", switching.confirmed));
    const losses = el("ul", null, "setup-losses"); losses.id = "setup-switch-losses";
    for (const words of replacementLosses(root.rootId, same)) losses.append(el("li", words));
    body.append(paragraph(same ? "This folder moved or changed since you chose it. Using it again registers it as a new folder." : "AID will look for projects in the new folder instead of the current one."), paths, losses);
    const { path, confirmed, rootId, control } = switching;
    const cancel = named("cancel-switch", button("Cancel", () => {
      switching = null; render(); say("The project folder was not changed.");
      const back = [...panel.querySelectorAll("button")].find(b => b.dataset.control === control);
      (back?.checkVisibility() ? back : panel.querySelector("h3"))?.focus();
    }, wait));
    const confirm = primary(named("confirm-switch", button(choosing ? "Switching…" : same ? "Use this folder again" : "Switch to new folder", () => {
      if (choosing || !can("setup")) return;
      choosing = "confirm-switch"; say("Switching the folder…");
      void saveFolder(path, confirmed, rootId, message => refuseFolder(path, message));
    }, wait)));
    confirm.setAttribute("aria-describedby", losses.id);
    // Escape leaves the question the way Cancel does.
    body.addEventListener("keydown", event => {
      if (event.key !== "Escape" || wait) return;
      event.preventDefault(); event.stopPropagation(); cancel.click();
    });
    body.append(actions(cancel, confirm));
  }
  function folderStep(body) {
    const root = payload().workspace.root, fixture = client.snapshot?.mode === "fixture";
    const suggestions = payload().workspace.suggestedRoots ?? [], locked = Boolean(choosing) || !can("setup");
    const label = (control, text) => choosing === control ? "Checking…" : text;
    body.append(paragraph("Choose the folder that holds your projects. AID lists the Git repositories and linked worktrees inside it. Your files stay as they are."));
    const cards = el("ul", null, "setup-folders");
    const card = (path, name, detail, action) => {
      const item = el("li", null, "setup-folder"), info = el("div", null, "setup-grow");
      info.append(el("strong", name), code(path), detail); item.append(info, action); cards.append(item);
    };
    if (root) {
      const keep = primary(named("keep", button(label("keep", "Keep this folder"), () => { void chooseFolder(root.path, "keep"); }, locked)));
      card(root.path, "Current folder", el("small", root.identity === "matched" ? "AID uses this folder now." : "This folder moved or changed since you chose it."), keep);
    }
    for (const path of suggestions) {
      const words = el("small", surveyWords(counts.get(path))); words.dataset.folder = path;
      const use = named(`use ${path}`, button(label(`use ${path}`, root ? "Switch to this folder" : "Use this folder"), () => { void chooseFolder(path, `use ${path}`); }, locked));
      use.setAttribute("aria-label", `${use.textContent}: ${shortFolder(path)}`);
      card(path, shortFolder(path), words, root ? use : primary(use));
    }
    if (cards.childElementCount) body.append(cards);
    if (root) body.append(paragraph("AID uses one main folder here and asks before it switches. To use several folders together, add them in Work settings."));
    const form = el("form", null, "setup-stack");
    const path = input(draft.path, value => { draft.path = value; if (draft.folderError) { resetFolderValidation(); showError(); } });
    path.name = "workspacePath"; path.readOnly = Boolean(choosing); path.autocomplete = "off"; path.spellcheck = false;
    const pathField = field("Folder path", path, fixture ? "The demo uses sample data and cannot open folders on your Mac." : "For example ~/Developer. In Finder, select the folder and press Option-Command-C to copy its path.");
    const hintId = path.getAttribute("aria-describedby"), error = el("small", null, "error-message");
    error.id = "setup-folder-error"; error.setAttribute("role", "alert"); path.after(error);
    function showError() {
      error.textContent = draft.folderError; error.hidden = !draft.folderError;
      path.setAttribute("aria-describedby", draft.folderError ? `${error.id} ${hintId}` : hintId);
      if (draft.folderError) path.setAttribute("aria-invalid", "true"); else path.removeAttribute("aria-invalid");
    }
    showError();
    const submit = named("typed", el("button", label("typed", "Use this path"))); submit.type = "submit"; submit.disabled = locked;
    if (!cards.childElementCount) primary(submit);
    form.noValidate = true;
    form.addEventListener("submit", event => {
      event.preventDefault();
      if (trimText(draft.path)) void chooseFolder(trimText(draft.path), "typed");
      else { draft.folderError = "Enter the path of your project folder."; showError(); path.focus(); }
    });
    form.append(pathField, submit);
    if (!cards.childElementCount) {
      if (!fixture) body.append(paragraph("AID did not find a common project folder such as ~/Developer or ~/Projects. Enter the path of yours. If you do not have one yet, create it in Finder first."));
      body.append(form);
      return;
    }
    const other = el("details", null, "setup-other"), summary = el("summary", "Use another folder");
    other.open = Boolean(draft.manual); other.addEventListener("toggle", () => { draft.manual = other.open; });
    other.append(summary, form); body.append(other);
  }
  // The folder was just chosen or the walkthrough reopened: AID may still be
  // reading it. This follows with plain reads for at most a minute.
  async function showSummary() {
    void readChoices();
    stopFollowing();
    const owned = following = { timer: null }, version = generation, end = Date.now() + 60000;
    const current = () => active && version === generation && isOpen && following === owned;
    patchSummary();
    for (let attempt = 0; current(); attempt++) {
      if (discoveredProjects() || !discoveryExpected() || Date.now() >= end) break;
      if (attempt) await new Promise(resolve => { owned.timer = setTimeout(resolve, Math.min(1000 * attempt, 5000)); });
      if (!current()) return;
      await refreshCatalogue({ reloadOnly: true });
      while (current() && reading && readPromise) await readPromise;
    }
    if (!current()) return;
    following = null;
    render();
    say(foundWords());
  }
  // The card and the announcement always use the same words.
  function foundWords() {
    const projects = discoveredProjects();
    return projects ? projectsWords(projects) : !discoveryExpected() ? "AID is not looking for projects." : following ? "Looking for projects…" : "The project list is not ready yet.";
  }
  async function checkAgain() {
    if (checking) return;
    const version = generation;
    checking = true; checked = ""; render(); say("AID is checking this folder again.");
    const outcome = await refreshCatalogue();
    if (version === generation && outcome !== "running") await refreshEnded(outcome === "read");
  }
  // The check the user asked for is over, whether or not it found anything.
  async function refreshEnded(confirmed) {
    if (!checking || checking === "ending") return;
    const version = generation;
    checking = "ending";
    // The read that ended it also rereads the settings; show both at once.
    await Promise.resolve();
    while (reading && readPromise) await readPromise;
    if (checking !== "ending" || !active || !isOpen || version !== generation) return;
    checking = false;
    checked = confirmed ? "" : "AID could not confirm the new check. This is the last known result.";
    render();
    say([foundWords(), checked].filter(Boolean).join(" "));
  }
  async function readChoices() {
    const turn = ++choiceTurn;
    void client.refreshArtifacts?.(false, false, true);
    const [services, scans] = await Promise.all([client.readServicesSettings?.(), client.readArtifactsConfig?.()]);
    if (!active || !isOpen || turn !== choiceTurn) return;
    // A read that another one replaced answers null and changes nothing.
    if (services) choices.services = services;
    if (scans) choices.artifacts = scans;
    patchSummary();
  }
  const discoveryExpected = () => {
    const provider = payload()?.provider;
    return !readProblem && Boolean(payload()?.workspace.root) && provider?.state !== "apply-pending" && provider?.applied.mode !== "none";
  };
  // New observations change these words in place, so focus and reading position stay.
  function patchSummary() {
    if (!summaryNodes || !isOpen) return;
    const put = (node, text) => { if (node.textContent !== text) node.textContent = text; };
    put(summaryNodes.projects, foundWords());
    put(summaryNodes.services, servicesWords(observation()));
    put(summaryNodes.servicesChoice, choices.services ? servicesChoice(choices.services) : "Reading settings…");
    const scan = artifactsWords(artifacts());
    put(summaryNodes.artifacts, scan.found); put(summaryNodes.artifactsNext, scan.next);
    put(summaryNodes.artifactsChoice, choices.artifacts ? artifactsChoice(choices.artifacts) : "Reading settings…");
  }
  function summaryStep(body) {
    const projects = discoveredProjects(), { provider, workspace: { root } } = payload();
    const area = (name, choice, ...controls) => {
      const row = el("section", null, "setup-area"), info = el("div", null, "setup-grow"), words = el("p", "", "setup-found");
      row.setAttribute("aria-label", name);
      const detail = el("div", null, "setup-muted"); detail.append(...choice);
      info.append(el("h4", name), words, detail);
      const side = el("div", null, "setup-area-actions"); side.append(...controls);
      row.append(info, side); body.append(row);
      return words;
    };
    const leave = name => named(`open ${name}`, button(`Open ${name}`, () => { finish(); if (name !== "Work") openArea(name.toLowerCase()); }));
    const change = name => named(`change ${name}`, button("Change", event => {
      settingsControl = `change ${name}`;
      openSettings(event.currentTarget, name.toLowerCase());
    }), `Change ${name} settings`);
    const choice = [code(root?.path || "No folder chosen")];
    if (projects?.length) {
      const names = el("ul", null, "setup-names");
      // One link per project, as Work lists them: several checkouts share one entry.
      const groups = adapters.projectGroups(projects).map(group => ({ key: `aid-project:${group.id}`, name: adapters.name(group.item) })).sort((a, b) => a.name.localeCompare(b.name));
      for (const { key, name } of groups.slice(0, 5)) {
        const item = el("li");
        item.append(named(`project ${key}`, button(name, () => { finish(); openProject(key); }), `${name}: open details`)); names.append(item);
      }
      if (groups.length > 5) names.append(el("li", `and ${groups.length - 5} more`));
      choice.push(names);
    } else if (provider.state === "apply-pending" && provider.desired) {
      choice.push(paragraph("A different source for your project list is waiting for you to confirm it. In Terminal, run:"), code("aid setup --apply"));
    } else if (provider.applied.mode === "none" && provider.state === "in-sync") {
      choice.push(paragraph("Project discovery is off. Choose a source in Work settings, then confirm it in Terminal with:"), code("aid setup --apply"));
    } else if (projects) choice.push(paragraph("Choose another folder, or finish now and add folders later in Work settings."));
    if (checking) choice.push(paragraph("AID is checking this folder again."));
    else if (checked) choice.push(paragraph(checked));
    // aria-disabled keeps keyboard focus on the button while the check runs.
    const again = named("again", button(checking ? "Checking…" : "Check again", () => { void checkAgain(); }));
    again.setAttribute("aria-disabled", String(Boolean(checking)));
    summaryNodes = {
      projects: area("Projects", choice, ...(projects?.length ? [leave("Work")] : []), named("folder", button("Change", () => go(0), pending), "Change project folder"), ...(projects?.length ? [] : [again])),
      servicesChoice: el("p"), artifactsNext: el("p"), artifactsChoice: el("p")
    };
    summaryNodes.services = area("Services", [summaryNodes.servicesChoice, paragraph("A listening port does not show whether an app works.")], leave("Services"), change("Services"));
    summaryNodes.artifacts = area("Artifacts", [summaryNodes.artifactsNext, summaryNodes.artifactsChoice], leave("Artifacts"), change("Artifacts"));
    patchSummary();
    body.append(paragraph("You can change all of this later in Settings. To name this workspace, open Work settings."), actions(primary(named("finish", button("Finish", finish)))));
  }
  function finish() {
    guideStep = null;
    try { localStorage.removeItem(progressKey); } catch { /* Session progress has been reset. */ }
    close();
    showProjects();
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
    const layout = el("div", null, "setup-layout"), nav = el("nav", null, "setup-steps"); nav.setAttribute("aria-label", "Work settings steps");
    const labels = guided ? walkthroughSteps.map(step => step.label) : steps;
    labels.forEach((label, index) => { const b = button(label, () => go(index), pending || guided && index > 0 && payload()?.workspace.root?.identity !== "matched"); b.dataset.control = `step-${index}`; if (index === currentStep) b.setAttribute("aria-current", "step"); nav.append(b); });
    const body = el("div", null, "setup-body setup-stack"), heading = el("h3", !guided ? labels[currentStep] : switching ? (payload()?.workspace.root?.path === switching.confirmed ? "Use this folder again?" : "Switch project folder?") : walkthroughSteps[currentStep].heading); heading.tabIndex = -1; body.append(heading);
    if (reading && !moving && (!guided || !setup)) body.append(notice("Reading settings and checking your folders…"));
    if (readProblem || !setup || !organization) body.append(notice("AID could not read your setup. Your projects remain available and no settings were reset."));
    if (setup && !setup.available) body.append(notice(`The workspace settings are not available (${storeWords(setup.reason)}). The file was not changed.`));
    if (organization && !organization.available) body.append(notice(`The groups and names are not available (${storeWords(organization.reason)}). The file was not changed.`));
    if ([setup, organization].some(s => s?.reason === "durability-uncertain")) body.append(notice("AID could not confirm that the last change was saved to disk. Settings cannot be changed until AID restarts."));
    if ([setup, organization].some(s => s?.available && !s.persistent)) body.append(notice("These settings are kept in memory only. They are lost when AID stops."));
    if (note) body.append(notice(note));
    const reloadButton = button("Reload settings", () => { void read(); }, pending || reading); reloadButton.dataset.control = "reload";
    const settingsReady = !readProblem && setup?.available && organization?.available;
    if (!guided || !settingsReady) body.append(reloadButton);
    if (settingsReady) (guided ? [switching ? switchStep : folderStep, summaryStep] : [workspace, connect, namespaces, projects, review])[currentStep](body);
    if (!guided && currentStep > 0) { const back = button("Back", () => go(currentStep - 1), pending); back.dataset.control = "back"; body.append(actions(back)); }
    if (!guided || currentStep !== 1 || !settingsReady) summaryNodes = null;
    layout.append(nav, body); panel.replaceChildren(head, layout);
    void runSurvey();
    if (dialog.open) renderModal();
    if (!focusHeading && !headingWasFocused && panel.contains(focused)) focused.focus({ preventScroll: true });
    else if (focusHeading || headingWasFocused) heading.focus({ preventScroll: !focusHeading });
    else if (inputName) { const next = panel.querySelector(`[name="${inputName}"]:checked`) || panel.querySelector(`[name="${inputName}"]`); next?.focus(); if (typeof selection === "number" && next?.type === "text") next.setSelectionRange(selection, typeof selectionEnd === "number" ? selectionEnd : selection); }
    else if (controlTarget) {
      const replacement = [...panel.querySelectorAll("button")].find(b => (b.dataset.control || b.textContent) === controlTarget);
      if (replacement && !replacement.disabled) { pendingFocusControl = ""; replacement.focus(); }
      else if (replacement) { pendingFocusControl = controlTarget; }
      else { pendingFocusControl = ""; if (["reload", "again"].includes(controlTarget)) heading.focus(); }
    }
  }
  top.hidden = true;
  return {
    adapters,
    begin() {
      try { guideStep = localStorage.getItem(progressKey); } catch { /* Use session progress. */ }
      walkthrough.disabled = false; active = true; generation++; draft = freshDraft(); chooser = freshChooser(); searchState = freshSearch(); modalSaving = moving = false; projectList.reset(); pendingFocusControl = ""; settings.disabled = false; settings.setAttribute("aria-expanded", "false"); top.hidden = false; },
    end() { endGuide(); mainNotices.clear(); active = false; generation++; readTurn++; pending = reading = isOpen = modalSaving = moving = false; pendingFocusControl = ""; setup = organization = runtime = null; chooserRequest = null; chooser = { ...freshChooser(), turn: chooser.turn + 1 }; searchState = freshSearch(); note = ""; readProblem = false; modalKind = ""; modalDraft = null; opener = null; draft = freshDraft(); listed = { sources: [], rows: [] }; projectList.reset(); if (dialog.open) dialog.close(); dialog.replaceChildren(); panel.replaceChildren(); panel.hidden = true; settings.disabled = false; settings.setAttribute("aria-expanded", "false"); title.textContent = "My workspace"; top.hidden = true; },
    read,
    open,
    close,
    // The page received a new observation or inventory answer.
    observed: patchSummary,
    refreshEnded(confirmed) { void refreshEnded(confirmed); },
    // The settings drawer closed over the last step, whoever opened it.
    settingsClosed() {
      const control = settingsControl; settingsControl = "";
      if (!active || !isOpen || !guided || currentStep !== 1) return;
      void readChoices();
      // Focus is ours only when the walkthrough opened the drawer. A redraw
      // behind it replaced the button it was opened from.
      if (control && !panel.contains(document.activeElement)) [...panel.querySelectorAll("button")].find(b => b.dataset.control === control)?.focus();
    },
    hide() { stopSurvey(); chooser.turn++; if (dialog.open) dialog.close(); },
    closeDialog() { if (dialog.open && !modalBusy()) dialog.close(); },
    get isOpen() { return isOpen; },
    get dialogOpen() { return dialog.open; },
    get pending() { return modalBusy(); }
  };
}
