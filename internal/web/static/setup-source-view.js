import { PROJECT_CHOICES, FLEET_CHOICES, sourceReady, validSourceRequest, sourceResultText } from "./setup-source-model.js";
const el = (tag, text, cls) => { const n = document.createElement(tag); if (text != null) n.textContent = text; if (cls) n.className = cls; return n; };
const button = (text, run, disabled = false) => { const n = el("button", text); n.type = "button"; n.disabled = disabled; n.addEventListener("click", run); return n; };
const paragraph = text => el("p", text);
const actions = (...children) => { const n = el("div", null, "setup-actions"); n.append(...children); return n; };
const messages = {
  drift: "The preview no longer matches the source. No replacement was published by this attempt. Generate a fresh preview and review it again.",
  expired: "This preview expired or was already consumed. Generate a fresh preview and review it again.",
  refused: "Source authoring was refused. Review the selected folder, explicit values and source ownership before requesting another preview.",
  unavailable: "Source authoring is unavailable. Keep the project incomplete or ask its owner to review the metadata.",
  unknown: "The outcome is unknown. An apply may have published changes. Do not retry it. Generate a fresh preview to compare the proposal against current source before any new confirmation.",
  busy: "Another settings operation is still pending."
};
export function createSetupSource({ client, scope, changed, refresh }) {
  let draft = null, preview = null, confirmed = false, request = null, turn = 0, message = "", results = null, heading = null, statusNode = null, previewNode = null;
  function syncStatus() {
    if (!statusNode?.isConnected) return false;
    statusNode.textContent = message;
    statusNode.hidden = !message;
    return true;
  }
  function renderPreview(container) {
    container.replaceChildren();
    container.hidden = !preview;
    if (!preview) return;
    container.append(paragraph(`Preview expires at ${preview.expiresAt}. It lasts at most ten minutes; changes require a fresh preview.`));
    for (const file of preview.files) {
      container.append(el("h4", file.relativePath), paragraph(file.digestBefore === null ? "Target was absent at preview." : `Before SHA-256: ${file.digestBefore}`), el("pre", file.patch, "setup-source-patch"));
    }
    const patch = preview.files.map(f => f.patch).join("\n");
    container.append(actions(button("Copy reviewed patch", async () => {
      const held = preview, version = turn;
      try { await navigator.clipboard.writeText(patch); if (preview === held && version === turn) { message = "Reviewed patch copied."; if (!syncStatus()) changed(); } }
      catch { if (preview === held && version === turn) { message = "Copy was unavailable. Use Download reviewed patch."; if (!syncStatus()) changed(); } }
    }), button("Download reviewed patch", () => {
      const url = URL.createObjectURL(new Blob([patch], { type: "text/plain;charset=utf-8" }));
      const a = el("a"); a.href = url; a.download = "aid-metadata.patch"; a.click();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    })));
    if (preview.applyAllowed && scope().runtime.mode === "bundled") {
      const applyButton = button("Apply reviewed metadata", () => { void run(true); }, !confirmed || !ready() || Boolean(request) || Date.parse(preview.expiresAt) <= Date.now());
      container.append(
        checkbox("I reviewed every returned patch and confirm these source replacements.", confirmed, value => { confirmed = value; applyButton.disabled = !confirmed || !ready() || Boolean(request) || Date.parse(preview.expiresAt) <= Date.now(); }),
        applyButton);
    } else container.append(paragraph("External producer: hand this reviewed patch to its owner. AID cannot apply it or refresh that producer."));
  }
  function invalidate({ discard = false } = {}) {
    turn++;
    const nextMessage = request ? "Waiting for the current source request to finish. Any obsolete preview will be discarded." : "";
    const hadPreview = preview !== null || confirmed;
    const discardedDraft = discard && draft !== null;
    const messageChanged = message !== nextMessage;
    preview = null; confirmed = false; client.discardSourcePreview?.();
    message = discard ? "" : nextMessage;
    if (discard) draft = null;
    if (!discardedDraft && statusNode?.isConnected && (!hadPreview || previewNode?.isConnected)) {
      if (hadPreview) renderPreview(previewNode);
      if (messageChanged) syncStatus();
      return false;
    }
    return discardedDraft || hadPreview || messageChanged;
  }
  const edit = () => { if (invalidate()) changed(); };
  const toggleEdit = () => { invalidate(); changed(); };
  const ready = () => { const s = scope(); return s.allowed && sourceReady(s.setup, s.runtime); };
  function select(candidate) {
    invalidate({ discard: true });
    draft = { candidate, projectSelected: false, fleetSelected: false, project: { schema: "cag-project/2", name: "", ...Object.fromEntries(Object.keys(PROJECT_CHOICES).map(k => [k, ""])), entry: "" }, fleet: { classification: "", development_state: "", note: "", work_context: "choice-required" } };
    changed(); heading?.focus();
  }
  const body = () => ({ rootId: scope().setup?.setup.workspace.root?.rootId, candidateId: draft?.candidate.candidateId, project: draft?.projectSelected ? { ...draft.project } : null, fleet: draft?.fleetSelected ? { ...draft.fleet } : null });
  async function run(apply) {
    if (request || !draft || !ready()) return;
    if (apply && (!preview?.applyAllowed || !confirmed || Date.parse(preview.expiresAt) <= Date.now())) { confirmed = false; message = messages.expired; changed(); return; }
    if (!apply && !validSourceRequest(body())) { message = "Select at least one shared target and explicitly complete every required value. You may also keep this project incomplete."; changed(); return; }
    if (!apply) invalidate();
    const owned = { turn, identity: scope().identity, apply, candidate: draft.candidate.display, mode: scope().runtime.mode };
    request = owned; confirmed = false; message = apply ? "Applying the reviewed preview once…" : "Generating a source preview…";
    const previewId = preview?.previewId;
    if (apply) preview = null;
    changed();
    let result;
    try { result = apply ? await client.applySource(previewId) : await client.previewSource(body()); }
    catch { result = { outcome: "unknown" }; }
    if (request !== owned) return;
    request = null;
    if (apply && result.outcome !== "cancelled") {
      results = { answer: result.answer ?? null, message: result.outcome === "applied" ? "" : messages[result.outcome] || messages.unknown, mode: owned.mode, identity: owned.identity, candidate: owned.candidate };
    }
    if (owned.turn !== turn || owned.identity !== scope().identity) { message = apply ? "The previous apply attempt ended. Its available outcomes remain above; any further write needs a fresh preview." : "The previous preview was discarded. Generate a fresh preview for the current draft."; changed(); return; }
    if (result.outcome === "previewed") {
      preview = result.preview;
      message = "Review the returned targets and every patch below. Nothing has been applied.";
    } else if (result.outcome === "applied") {
      message = "Per-file outcomes are shown below. Nothing was refreshed or rolled back. Any further write needs a fresh preview and confirmation.";
    } else if (result.outcome !== "cancelled") message = `${messages[result.outcome] || messages.unknown}${result.code ? ` (${result.code})` : ""}`;
    changed();
  }
  function checkbox(label, checked, change) {
    const n = el("input"); n.type = "checkbox"; n.name = `source-${label.replaceAll(/[^a-zA-Z0-9]/g, "-")}`; n.checked = checked; n.addEventListener("change", () => change(n.checked));
    const l = el("label", null, "setup-check"); l.append(n, el("span", label)); return l;
  }
  function formField(group, key, label, choices, hint = "") {
    const n = el(choices ? "select" : "input"); n.name = `source-${group}-${key}`; n.setAttribute("aria-label", label);
    if (choices) {
      const placeholder = new Option("Choose explicitly", "choice-required"); placeholder.disabled = true; n.append(placeholder);
      if (key === "work_context") n.append(new Option("Omit work context (null)", "omit"));
      choices.forEach(value => n.append(new Option(value.replaceAll("_", " "), value)));
      n.value = draft[group][key] === null ? "omit" : draft[group][key] || "choice-required";
    } else n.value = draft[group][key];
    n.addEventListener(choices ? "change" : "input", () => { draft[group][key] = key === "work_context" && n.value === "omit" ? null : n.value; edit(); });
    const l = el("label", null, "setup-field"); l.append(el("span", label), n); if (hint) l.append(el("small", hint)); return l;
  }
  function render(parent) {
    if (results) {
      const box = el("section", null, "setup-source-results setup-stack"); box.setAttribute("aria-label", "Metadata apply outcomes");
      box.append(el("h3", `Metadata outcomes for ${results.candidate}`));
      if (results.message) box.append(paragraph(results.message));
      for (const r of results.answer?.results ?? []) box.append(paragraph(sourceResultText(r)));
      box.append(paragraph("These are this attempt's outcomes, not proof of current file contents. Later files stop after a failure. No rollback or automatic retry occurs. Private aliases and groups are unchanged."),
        paragraph("A new catalogue record appears only after collection. A missing record stays pending. Changed identities keep personal choices unresolved until a separate explicit identity review."));
      if (results.answer && results.mode === "bundled") box.append(button("Show Work and refresh catalogue", () => { invalidate(); refresh(); }, !ready() || Boolean(request) || results.identity !== scope().identity));
      parent.append(box);
    }
    if (!draft) return;
    const box = el("section", null, "setup-source setup-stack"); box.setAttribute("aria-label", "Shared metadata");
    heading = el("h3", `Shared metadata for ${draft.candidate.display}`); heading.tabIndex = -1;
    box.append(heading, paragraph("Optional. Keep this project incomplete if these shared values are not settled. Personal aliases and groups are separate and never fill source organization."),
      paragraph("Existing source values have not been loaded. Enter each intended shared value and review its generated patch. Only the selected targets below will be proposed. Existing unrelated fields and comments stay with their owner."));
    if (!ready()) box.append(paragraph("Preview requires an explicitly confirmed current provider registration and matching workspace. Legacy external directory proof alone is insufficient. Return to Connect and confirm through the attached operator."));
    box.append(checkbox("Propose PROJECT.yml in the selected folder", draft.projectSelected, value => { draft.projectSelected = value; toggleEdit(); }));
    if (draft.projectSelected) {
      box.append(paragraph("Schema: cag-project/2 (fixed). Target: PROJECT.yml in the selected candidate; the preview returns its exact root-relative path."), formField("project", "name", "Declared project name"));
      const labels = { kind: "Project kind", org: "Source organization", hosting: "Source hosting", phase: "Project phase", cadence: "Project cadence", importance: "Project importance" };
      for (const [key, choices] of Object.entries(PROJECT_CHOICES)) box.append(formField("project", key, labels[key], choices));
      box.append(formField("project", "entry", "Existing entry file", null, "Exact path relative to the selected folder. Must already be a confined regular file; nothing is created."));
    }
    box.append(checkbox("Propose fleet.yml registration in the workspace", draft.fleetSelected, value => { draft.fleetSelected = value; toggleEdit(); }));
    if (draft.fleetSelected) {
      box.append(paragraph("Target: fleet.yml at the registered workspace root. The server derives the selected candidate's registration path. A non-Git folder generally needs this registration; PROJECT.yml alone does not ensure discovery."),
        formField("fleet", "classification", "Fleet classification", FLEET_CHOICES.classification),
        formField("fleet", "development_state", "Development state", FLEET_CHOICES.development_state), formField("fleet", "note", "Shared fleet note"),
        formField("fleet", "work_context", "Shared work context", FLEET_CHOICES.work_context), paragraph("Reference classification requires existing canonical-project metadata. This form cannot create it. The server may require owner handoff."));
    }
    statusNode = paragraph(message);
    statusNode.setAttribute("role", "status");
    statusNode.hidden = !message;
    box.append(statusNode);
    box.append(actions(button("Generate metadata preview", () => { void run(false); }, !ready() || Boolean(request)),
      button("Keep incomplete", () => { invalidate({ discard: true }); changed(); }, Boolean(request))));
    previewNode = el("div", null, "setup-source-preview setup-stack");
    renderPreview(previewNode);
    box.append(previewNode);
    parent.append(box);
  }
  return { select, render, invalidate, get busy() { return Boolean(request); }, remove(candidateId) { if (draft?.candidate.candidateId === candidateId) invalidate({ discard: true }); }, end() { invalidate({ discard: true }); request = null; results = null; } };
}
