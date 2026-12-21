// Evidence drawer: observation detail sections, copy-as-text feedback, and
// inline friendly-name / process-settings forms.
import {
  SOURCE_NAMES, AVAILABILITY, safe, unknown, timestamp, freshnessLabel, coverageLabel,
  records, projectState, projectUndecided, projectDerived, correlationPresentation,
  missingSelectionMessage, exposurePresentation, sourceTones, recordTone,
  containerStatus, containerState, containerHealth, containerPortsMessage
} from "./model.js";
import { trace } from "./overview-model.js";
import { LIMITS, evidencePresentation } from "./trace-plot-model.js";
import { HIDING_PAUSED_SAVE, hiddenSaveRefused, sentEdit, drawerSavedField, drawerSessionField } from "./hiding-view.js";
import { routeNaming } from "./route-names.js";
import { openNameForm, settleNameForm, validateName, validateSettings } from "./names-model.js";
import {
  NAME_PROBLEMS, divergedText, editingPause, nameEditing, nameOutcomeText,
  nameStorageText, scopeLine, settingsProblemText
} from "./names-view.js";
import { definitionDetails, freshnessField, sourceFor } from "./services-view.js";
import {
  create, text, literal, toned, button, ordered, makeDetails, updateDetails,
  setEnabled, visible, outsideDialogRect, trapTab,
  draftOf, cleanDraft, showBase, makeField, makeHiddenField
} from "./dom-helpers.js";

// The third form is the settings of a program: a name, a note and the hidden choice, saved together from the drawer of a confirmed process.
const NAME_FORMS = {
  definition: { kind: "scheduled", prefix: "scheduled", kept: "The job label stays visible." },
  exposure: { kind: "route", prefix: "route", kept: "The configured host, port, mount and target stay visible." },
  process: { kind: "process", prefix: "process", kept: "The reported labels stay visible.", settings: true }
};

export function mountEvidence(ui, { client, services, historySection, getState, getNames, render, announce }) {
  let selected = null;
  let evidenceOrigin = null;
  let nameEditor = null;
  const evidenceSections = new Map();
  let copyTimer = 0;
  let copyRun = 0;

  function section(title, fields) {
    let item = evidenceSections.get(title);
    if (!item) {
      const element = create("section", "", "evidence-section");
      const details = makeDetails();
      element.append(create("h3", title), details.element);
      item = { element, details };
      evidenceSections.set(title, item);
    }
    updateDetails(item.details, fields);
    return item.element;
  }

  function evidenceData(record, snapshot, context) {
    const names = getNames();
    const source = sourceFor(record, snapshot);
    const raw = record.raw;
    const identity = [["Record ID", literal(record.id)], ["Type", record.kind === "listener" ? "Listening process" : record.kind === "project" ? "DDEV project" : record.kind === "container" ? "Container" : record.kind === "definition" ? "Scheduled job file (LaunchAgent)" : "Tailscale route"]];
    const sections = [];
    if (record.kind === "listener") {
      identity.push(["Reported name", literal(unknown(raw.reportedName, raw.reportedNameReason))], ["Name from", literal(safe(raw.reportedNameProvenance))]);
      if (record.process) {
        const process = record.process;
        identity.push(
          ["Process record ID", literal(process.id)], ["PID / PPID", literal(`${process.pid} / ${unknown(process.ppid)}`)],
          ["UID", literal(String(process.uid))], ["Identity", process.identityAuthoritative ? "Confirmed process" : "Not confirmed: a PID alone does not identify a process"],
          ["argv[0] label", literal(unknown(process.displayLabel, process.displayLabelReason))],
          ["Label from", literal(safe(process.displayLabelProvenance))], ["Label shortened", process.displayLabelTruncated ? "Yes" : "No"],
          ["Executable path", literal(unknown(process.executablePath, process.executablePathReason))],
          ["Working directory", literal(unknown(process.cwd, process.cwdReason))],
          ["Process start", process.startTime === null ? unknown(null, process.startTimeReason) : timestamp(process.startTime, context.now)],
          ["Boot ID", literal(unknown(process.bootId))], ["Process last seen", timestamp(process.observedAt, context.now)]
        );
      } else identity.push(["Process", unknown(null, raw.processReason)]);
      sections.push(["Listener", [["Address", literal(record.address)], ["Address family", literal(safe(raw.family))], ["Protocol", literal(safe(raw.protocol))], ["Port", literal(String(raw.port))]]]);
      sections.push(["Explanation", [["What AID saw", "AID saw this process listening. It did not test whether the application works or can be reached."], ["Name limits", "The process name and argv[0] are labels and can differ from the program file. The executable path comes from macOS; AID did not read the file."]]]);
    } else if (record.kind === "container") {
      identity.push(["Container engine ID", literal(raw.engineId)], ["Container ID", literal(raw.containerId)],
        ["Reported names", literal(raw.names.length ? raw.names.map(safe).join("\n") : "Unknown")]);
      const status = containerStatus(record, snapshot, context);
      sections.push(["Reported by the engine", [["Reported state", toned(containerState(raw), status.state.tone)], ["Health reported by the engine", toned(containerHealth(raw), status.health.tone)],
        ["Health code", raw.reportedHealth === null ? "Unknown" : literal(raw.reportedHealth)],
        ["Port entries", literal(containerPortsMessage(raw, source, context))]]]);
      sections.push(["Limits", [["AID health check", "Not tested"], ["Reachability", "Not tested"],
        ["Published ports", "A published port is a setting. It does not mean the port is reachable, also not from the Internet. A missing address is shown as unknown."],
        ["Identity", "The container ID is unique within this engine. AID does not link the container to a process or project."],
        ["Health report", "The health comes from the engine, not from AID. A container without a health check has none to report."]]]);
    } else if (record.kind === "definition") {
      const alias = names.scheduled.get(record.id);
      if (alias !== null) identity.push(["Friendly name", literal(safe(alias))], ["Where the name is kept", nameStorageText(names)]);
      identity.push(["Job label", literal(unknown(raw.label))], ["Same label elsewhere", record.ambiguous || raw.issues.includes("definition-label-ambiguous") ? "More than one job file uses this label. Each is listed separately." : "No other job file read here uses this label"]);
      sections.push(["Job file, status and on/off state", definitionDetails(record, source, snapshot, context)]);
      sections.push(["Limits", [
        ["What is listed", "Only job files directly in ~/Library/LaunchAgents. Jobs of other users, system jobs, jobs inside apps and cron are not listed."],
        ["Disabled", "The Disabled key in the job file is only a default. macOS can override it, which is shown as the on/off state. AID does not work out which one wins."],
        ["Status", "The status is what launchctl reports to AID. AID has not verified that it asks in the same session as your desktop, and it does not match the process ID with the list of processes."],
        ["Last exit code", "The last value launchctl knows, without a time. Zero does not prove that the job ran or works. Negative values are signal numbers."],
        ["Schedule", "The schedule is what the job file says; a missing calendar field means any value. Runs can be skipped or combined while the Mac sleeps or the job is already running. AID does not calculate the next run."],
        ["Other triggers", "A job without an interval or calendar can still run. KeepAlive values and other triggers in the file are not shown."],
        ["Job file", "AID shows the filename only, not the full path or contents. A matching label does not show which file macOS loaded."]
      ]]);
    } else if (record.kind === "project") {
      const derived = projectDerived(raw);
      identity.push([derived ? "Name" : "Reported name", literal(safe(raw.name))], [derived ? "Project directory" : "Reported directory", literal(safe(raw.root))]);
      const projectStateFields = [["State", toned(projectState(raw), recordTone(record, snapshot, context))], [derived ? "DDEV status" : "State code", literal(raw.reportedState ? safe(raw.reportedState) : derived ? "Could not be determined" : "")]];
      if (projectUndecided(raw)) projectStateFields.push(["Why", projectUndecided(raw)]);
      if (raw.stateReason !== null) projectStateFields.push(["State reason code", literal(safe(raw.stateReason))]);
      projectStateFields.push([derived ? "URLs" : "Reported URLs", literal(raw.urls.length ? raw.urls.map(safe).join("\n") : derived ? "Not read" : "None reported")], ["Location code", literal(safe(raw.locality))], ["Coverage code", literal(safe(raw.coverage))]);
      sections.push([derived ? "Project state" : "Reported project", projectStateFields]);
      sections.push(["Explanation", [["Limits", derived
        ? "AID works out the state from DDEV's project registry and the container engine, following DDEV's rules. It does not run ddev list. The state does not show whether the application works."
        : "The DDEV state does not show whether the application works."]]]);
    } else {
      const fields = exposurePresentation(raw);
      // The name the row shows, where it comes from and what the default would be. A selection that left the snapshot is read
      // as uncertain and is no record of the current snapshot, so it shows neither a derived default nor a saved name.
      const alias = names.route.get(record.id);
      const naming = routeNaming(record, snapshot, context, alias);
      identity.push(["Name shown", literal(naming.title)], ["Name from", naming.provenance]);
      if (alias !== null) identity.push(["Where the name is kept", nameStorageText(names)]);
      identity.push(["Automatic name", naming.derived.name === null ? naming.derived.detail : literal(naming.derived.name)]);
      if (naming.derived.name !== null) identity.push(["Automatic name from", naming.derived.detail]);
      identity.push(["Route", literal(record.name)], ["Scope", literal(fields.scope)], ["Scope ID", literal(fields.scopeId)]);
      sections.push(["Route and target", [
        ["Route host", literal(fields.host)], ["Route port", literal(fields.port)], ["Mount point", literal(fields.mount)],
        ["Listener mode", literal(fields.listenerMode)], ["Target type", literal(fields.targetType)], ["Target", literal(fields.target)],
        ["Configured access", raw.funnel === true ? "Public (Funnel)" : raw.funnel === false ? "Tailnet only" : "Unknown"],
        ["Funnel flag", raw.funnel === null ? "Unknown" : raw.funnel ? "true" : "false"],
        ["Target support", fields.support],
        ["Reachability", "Not tested"]
      ]]);
      const correlation = record.correlation;
      const presentation = correlationPresentation(correlation, snapshot, context);
      const explanation = [["Outcome", toned(presentation.label, recordTone(record, snapshot, context))], ["Details", presentation.detail]];
      // The row's directory, with the reason when there is none to show.
      explanation.push(["Target working directory", record.directory ? literal(record.directory) : correlation?.outcome === "matched"
        ? "Not shown: the matching processes have no single confirmed working directory"
        : "None: the route has no current match"]);
      if (correlation) explanation.push(
        ["Match ID", literal(correlation.id)], ["Match method code", literal(safe(correlation.method))],
        ["Explanation", safe(correlation.explanation)], ["Scope code", literal(safe(correlation.coverage))],
        ["Listener IDs", literal(correlation.listenerIds.length ? correlation.listenerIds.join("\n") : "None")],
        ["Process IDs", literal(correlation.processIds.length ? correlation.processIds.join("\n") : "None")],
        ["Project IDs", literal(correlation.projectIds.length ? correlation.projectIds.join("\n") : "None")]
      );
      sections.push(["How the route was matched", explanation]);
      if (correlation) for (const evidence of correlation.evidence) {
        // The freshness is the entry's own, as the plot's evidence line reads it: evidence of an earlier observation is dated whatever its source says now.
        const shown = evidencePresentation(evidence, snapshot, context);
        sections.push([`${SOURCE_NAMES[evidence.sourceId]} used for the match`, [
          ["Source ID", literal(evidence.sourceId)], ["Reading number", literal(String(evidence.generation))],
          ["Last seen", timestamp(evidence.observedAt, context.now)], ["Freshness", toned(shown.freshness, shown.freshnessTone)],
          ["Freshness code", safe(evidence.freshness)]
        ]]);
      }
    }
    // A selection that left the snapshot is read with an uncertain context, so every mark below is amber for it.
    const tones = sourceTones(source, context);
    return [
      ["Identity", identity],
      ["Where and when AID read this", [
        ["Source", SOURCE_NAMES[source.id]], ["Source ID", literal(source.id)],
        ["Entry last seen", timestamp(raw.observedAt, context.now)], ["Source last read", timestamp(source.observationTime, context.now)],
        ["Reading number", literal(String(source.observationGeneration))], ["Freshness", toned(freshnessLabel(source, context), tones.freshness)],
        ["AID run ID", literal(safe(snapshot.collectorInstance))], ["Update number", literal(String(snapshot.generation))],
        ["Updated", timestamp(snapshot.generatedAt, context.now)]
      ]],
      ...sections,
      ["Completeness and problems", [["Availability", toned(AVAILABILITY[source.availability], tones.availability)], ["Completeness", toned(coverageLabel(source), tones.coverage)], ["Scope code", literal(safe(source.coverage))], ["Data", snapshot.mode === "fixture" ? "Sample data" : "Live data from this Mac"], ["Diagnostics", literal(source.diagnostics.length ? source.diagnostics.map(d => `${safe(d.code)}: ${safe(d.message)}`).join("\n") : "None reported")]]]
    ];
  }

  function selectionSections(context) {
    const state = getState();
    const names = getNames();
    const record = selected.record;
    if (selected.kind === "process") {
      const first = record.rows[0];
      const sections = evidenceData(first, selected.snapshot, context);
      // Both choice fields read the current projection: a selection that has
      // gone missing keeps its last evidence but shows no saved or session choice.
      const hidingState = services.processProjection.states.get(record.id);
      const choices = [drawerSavedField(hidingState), drawerSessionField(hidingState)].filter(Boolean);
      sections[0][1].unshift(["Process group ID", literal(record.id)], ["Grouping", record.confirmed ? "Confirmed process" : "Process not confirmed; this listener is listed on its own"], ...choices);
      // The saved name and note of the program, where the page confirmed them on this process. The reported name and the
      // argv[0] label stay below. A selection that left the snapshot keeps the settings it was last shown with.
      if (record.named) sections[0][1].push(["Friendly name", literal(record.name)], ["Where the name is kept", nameStorageText(names)]);
      if (record.note) sections[0][1].push(["Note", literal(record.note)]);
      // Where a confirmed process has no settings form, the Identity section says why.
      if (record.confirmed && !nameEditor) {
        const note = selected.missing ? "Not available: this process is not in the latest reading. Saved names lists every entry." : nameEditing(names, "process", record.id).note;
        if (note) sections[0][1].push(["Saved settings", note]);
      }
      sections.push(["All listeners", record.rows.map(row => [row.id, literal(row.address)])]);
      for (const row of record.rows.slice(1)) sections.push([`Listener ${row.id}`, [
        ["Record ID", literal(row.id)], ["Address", literal(row.address)], ["Family", safe(row.raw.family)],
        ["Protocol", safe(row.raw.protocol)], ["Reported name", literal(unknown(row.raw.reportedName, row.raw.reportedNameReason))],
        ["Name from", literal(safe(row.raw.reportedNameProvenance))],
        ["Process ID", literal(unknown(row.raw.processId, row.raw.processReason))], ["Last seen", timestamp(row.raw.observedAt, context.now)]
      ]]);
      // One field per listener, labelled with its address; an address that repeats in the group also carries the record ID.
      // A group can leave the snapshot while one of its listeners stays under another group, so only a listener that left too reads as missing.
      const present = selected.missing ? new Set(records(state.snapshot, "services").map(row => row.id)) : null;
      const repeated = address => record.rows.filter(row => row.address === address).length > 1;
      sections.push(["Saved history", record.rows.map(row => [repeated(row.address) ? `${row.address} · ${row.id}` : row.address,
        historySection.trendDetail(row, "listener", selected.missing && !present.has(row.id), state.snapshot)])]);
      return sections;
    }
    const sections = evidenceData(record, selected.snapshot, context);
    // Where a record of a nameable kind has no name form, the Identity section says why.
    if (NAME_FORMS[record.kind] && !nameEditor) {
      const note = selected.missing ? "Not available: this entry is not in the latest reading. Saved names lists every name." : nameEditing(names, NAME_FORMS[record.kind].kind, record.id).note;
      if (note) sections[0][1].push(["Changing the name", note]);
    }
    if (record.kind === "exposure") {
      const result = trace(selected.snapshot, record, context);
      sections.push(["Route match", [["Outcome", toned(result.label, result.tone)], ["Evidence", toned(result.evidenceState, result.evidenceTone)],
        ["Limits", LIMITS]]]);
      for (const candidate of result.candidates) {
        for (const [title, fields] of evidenceData(candidate, selected.snapshot, context)) {
          sections.push([`Matching listener ${candidate.id}: ${title}`, fields]);
        }
      }
    }
    // The last section of the drawer. Scheduled work has none, and neither have a route's candidates.
    if (historySection.hasTrendNoun(record.kind)) sections.push(["Saved history", [[`This ${historySection.trendNoun(record.kind)}`, historySection.trendDetail(record, record.kind, selected.missing, state.snapshot)]]]);
    return sections;
  }

  function makeNameEditor(spec, recordId, proof, target) {
    const names = getNames();
    // The settings form takes the layout of the route's name form.
    const element = create("form", "", spec.settings ? "route-alias-editor process-settings-editor" : `${spec.prefix}-alias-editor`);
    const label = create("label", "Friendly name");
    const input = create("input", "", "field-input");
    input.id = `${spec.prefix}-friendly-name`;
    input.type = "text";
    input.autocomplete = "off";
    input.spellcheck = false;
    label.htmlFor = input.id;
    const hint = create("p");
    hint.id = `${input.id}-hint`;
    const pause = create("p");
    pause.id = `${input.id}-state`;
    const message = create("p");
    message.id = `${input.id}-message`;
    message.setAttribute("aria-live", "polite");
    input.setAttribute("aria-describedby", `${hint.id} ${pause.id} ${message.id}`);
    const actions = create("div", "", spec.settings ? "route-alias-actions" : `${spec.prefix}-alias-actions`);
    const save = create("button", spec.settings ? "Save" : "Save name");
    save.type = "submit";
    // The form holds what it was opened on: the record's identity, the service's binding for it and the saved name's revision.
    const editor = {
      kind: spec.kind, settings: spec.settings === true, kept: spec.kept, recordId, proof, binding: target.binding, form: openNameForm(names[spec.kind].entry(recordId)),
      element, input, noteInput: null, hiddenInput: null, save, hint, pause, message, note: "", scope: "", diverged: false, shown: null, canSave: false, canRemove: false, pending: false
    };
    editor.remove = button(spec.settings ? "Remove" : "Remove name", () => { void submitName(editor, "remove"); });
    element.addEventListener("submit", event => {
      event.preventDefault();
      void submitName(editor, "save");
    });
    actions.append(save, editor.remove);
    if (spec.settings) {
      const heading = create("h3", "Your settings for this program");
      heading.id = `${spec.prefix}-settings-heading`;
      element.setAttribute("aria-labelledby", heading.id);
      const note = makeField(`${spec.prefix}-note`, "Note");
      note.input.setAttribute("aria-describedby", `${hint.id} ${pause.id} ${message.id}`);
      editor.noteInput = note.input;
      // The hint under the form holds the scope line, so the choice is made with its scope in view.
      const hidden = makeHiddenField(`${spec.prefix}-hidden`, editor);
      hidden.input.setAttribute("aria-describedby", `${hint.id} ${pause.id} ${message.id}`);
      editor.hiddenInput = hidden.input;
      element.append(heading, label, input, note.label, note.input, hidden.label, actions, hint, pause, message);
    } else element.append(label, input, actions, hint, pause, message);
    showBase(editor);
    return editor;
  }

  // The friendly-name form of a definition's or a route's drawer, and the settings form of a confirmed process's drawer.
  function renderNameEditor() {
    const state = getState();
    const names = getNames();
    const spec = selected && !selected.missing && (selected.kind !== "process" || selected.record.confirmed) ? NAME_FORMS[selected.kind] : undefined;
    const id = spec ? selected.record.id : null;
    const proof = spec ? names.proof(spec.kind, id) : null;
    const editing = spec ? nameEditing(names, spec.kind, id) : null;
    const target = editing?.form ? editing.target : null;
    if (nameEditor && (proof === null || nameEditor.kind !== spec.kind || nameEditor.recordId !== id || nameEditor.proof !== proof || (target && target.binding !== nameEditor.binding))) {
      nameEditor.element.remove();
      nameEditor = null;
    }
    if (!nameEditor) {
      if (!target) return null;
      nameEditor = makeNameEditor(spec, id, proof, target);
    }
    const editor = nameEditor;
    if (target) {
      // Against the name the service reports now: a clean form follows it, a draft keeps the revision it was opened on.
      const entry = names[editor.kind].entry(id);
      const settled = settleNameForm(editor.form, entry, draftOf(editor));
      editor.form = settled.form;
      if (settled.value !== null) showBase(editor);
      editor.diverged = settled.diverged;
      editor.shown = entry;
      // The scope of a program's settings, with the number of listed processes it covers now.
      if (editor.settings) {
        const program = names.program(id);
        editor.scope = scopeLine(program ?? target.record, { count: program?.count ?? 0 }, names.coverage);
      }
    }
    // Without a confirmed description nothing is concluded: the form keeps what it holds and offers no edit.
    const open = target !== null && names.editable && !state.names.busy && !editor.pending;
    editor.canSave = open && target.current;
    editor.canRemove = open && (editor.diverged ? editor.shown !== null : editor.form.nameId !== null);
    setEnabled(editor.save, editor.canSave);
    setEnabled(editor.remove, editor.canRemove);
    text(editor.save, editor.settings
      ? editor.diverged ? editor.shown === null ? "Save again" : "Replace saved settings" : "Save"
      : editor.diverged ? editor.shown === null ? "Save name again" : "Replace saved name" : "Save name");
    // The fields keep focus and take no text while their edit is in flight: the answer settles them, so text typed meanwhile would be lost.
    editor.input.readOnly = editor.pending;
    if (editor.noteInput) editor.noteInput.readOnly = editor.pending;
    editor.element.setAttribute("aria-busy", String(editor.pending));
    // The hint says where the settings are kept, which processes they cover and what stays visible beside them.
    text(editor.hint, [nameStorageText(names), editor.scope, editor.kept].filter(Boolean).join(" "));
    const paused = target === null ? editing.note || editingPause(names, state.uncertain)
      : !names.editable ? editingPause(names, state.uncertain)
        : target.current ? "" : "Saving here needs a current reading of this entry. In Saved names you can rename or remove every name.";
    editor.pause.hidden = paused === "";
    text(editor.pause, paused);
    text(editor.message, [editor.diverged ? divergedText(editor.shown, editor.kind) : "", editor.note].filter(Boolean).join(" "));
    return editor.element;
  }

  // One edit from the form. Only the service's accepted answer is worded as saved; anything else leaves the draft in the field,
  // says what is known and lets the names be read again.
  async function submitName(editor, action) {
    const state = getState();
    const names = getNames();
    if (nameEditor !== editor || editor.pending || !state?.active || !(action === "save" ? editor.canSave : editor.canRemove)) return;
    // The settings of a program are a name, a note and the hidden choice; a form with none of them is not sent.
    const checked = action !== "save" ? null : editor.settings ? validateSettings(editor.input.value, editor.noteInput.value, editor.hiddenInput.checked) : validateName(editor.input.value);
    if (checked?.problem) {
      const field = editor.settings && checked.field === "note" ? editor.noteInput : editor.input;
      field.setAttribute("aria-invalid", "true");
      editor.note = editor.settings ? settingsProblemText(checked)
        : checked.problem === "empty" && editor.form.nameId !== null ? "Enter a name, or use Remove name." : NAME_PROBLEMS[checked.problem];
      render(state);
      field.focus({ preventScroll: true });
      return;
    }
    // While hiding is paused the checkbox sets no hidden choice, as the row's Hide always sets none.
    if (action === "save" && editor.settings && hiddenSaveRefused(services.processProjection?.suspended, names.process.entry(editor.recordId)?.hidden === true, checked)) {
      editor.note = HIDING_PAUSED_SAVE;
      render(state);
      editor.hiddenInput.focus({ preventScroll: true });
      return;
    }
    // A draft over a name that changed elsewhere acts on the name the form now states: pressing the relabelled button is that choice.
    if (editor.diverged) editor.form = openNameForm(editor.shown);
    editor.input.removeAttribute("aria-invalid");
    editor.noteInput?.removeAttribute("aria-invalid");
    editor.note = "";
    editor.pending = true;
    const target = { recordId: editor.recordId, expectedBinding: editor.binding, ifRevision: editor.form.revision };
    // The names and the entry the edit is sent on, at the revision the form holds: a render during the request settles the
    // form on the answer. The pair of the program is kept, because the process of this drawer may leave the snapshot meanwhile.
    const before = names;
    const sent = !editor.settings ? null
      : sentEdit(action, editor.form.nameId === null ? null : { nameId: editor.form.nameId, revision: editor.form.revision }, checked?.hidden === true, names.program(editor.recordId));
    const result = await (action !== "save" ? client.removeName({ nameId: editor.form.nameId, ifRevision: editor.form.revision })
      : editor.settings ? client.saveProcessSettings({ ...target, name: checked.name, note: checked.note, hidden: checked.hidden })
        : client.saveName({ kind: editor.kind, ...target, name: checked.name }));
    const latest = getState();
    const latestNames = getNames();
    // An accepted change of the saved hidden choice clears this page's session choices for its processes, whether or not
    // the drawer is still open. A logout ended every choice of the page already.
    let said = "";
    if (sent !== null && latest?.active && latest.snapshot) {
      const settled = services.settleChoice(result, before, sent);
      said = settled.said;
      // The form is gone (the drawer closed, or its process left the snapshot): the page shows the saved choice and says so.
      if (settled.change !== null && nameEditor !== editor) {
        render(latest);
        announce(said);
      }
    }
    // A closed drawer, a logout or another record ended this form meanwhile.
    if (nameEditor !== editor) return;
    editor.pending = false;
    editor.note = [nameOutcomeText(result, action, latestNames, editor.kind), said].filter(Boolean).join(" ");
    let corrected = editor.input;
    if (result.outcome === "saved") {
      // The accepted answer is the held view: the form rests on the settings it reports, and the fields show them as kept.
      const entry = latestNames[editor.kind].entry(editor.recordId);
      const clean = cleanDraft(editor);
      editor.form = openNameForm(entry);
      if (action === "save" ? entry !== null : clean) showBase(editor);
    } else if (result.outcome === "refused" && result.code === "name-invalid") editor.input.setAttribute("aria-invalid", "true");
    else if (result.outcome === "refused" && result.code === "note-invalid" && editor.noteInput) {
      corrected = editor.noteInput;
      corrected.setAttribute("aria-invalid", "true");
    }
    render(latest);
    // A refusal is corrected in the field, and after a removal the pressed button rests.
    if (ui.evidence.open && (result.outcome !== "saved" || action === "remove")) corrected.focus({ preventScroll: true });
  }

  function renderEvidence(context) {
    if (!selected) return;
    const state = getState();
    const names = getNames();
    let title = ui["evidence-content"].querySelector(".evidence-content-title");
    let note = ui["evidence-content"].querySelector(".evidence-selection-note");
    if (!title) {
      title = create("p", "", "evidence-content-title");
      title.append(create("bdi"));
      note = create("p", "", "evidence-selection-note");
      ui["evidence-content"].append(title, note);
    }
    const evidenceContext = selected.missing ? { ...context, uncertain: true, receivedAt: selected.receivedAt } : context;
    // A route is headed as its row is: the friendly name, else the derived default, else the configured address the Identity section always lists.
    text(title.firstChild, selected.kind === "exposure" ? routeNaming(selected.record, selected.snapshot, evidenceContext, names.route.get(selected.record.id)).title : unknown(selected.record.name));
    const reasons = [];
    if (selected.missing) {
      const missingRecord = selected.kind === "process" && !selected.record.confirmed ? selected.record.rows[0] : selected.record;
      const latestSource = state?.snapshot?.sources.find(source => source.id === missingRecord.sourceId);
      reasons.push(`${missingSelectionMessage(missingRecord, latestSource, context)} Last received ${timestamp(selected.receivedAt, context.now)}.`);
    }
    else if (selected.outsideFilter) reasons.push("This entry does not match the search.");
    if (context.uncertain) reasons.push("This is the last data received. The current state is unknown.");
    note.hidden = reasons.length === 0;
    text(note, reasons.join(" "));
    // The form is settled before the sections, which say why a record has none.
    const editor = renderNameEditor();
    const sections = selectionSections(evidenceContext);
    const activeTitles = new Set(sections.map(([heading]) => heading));
    for (const [heading, item] of evidenceSections) if (!activeTitles.has(heading)) { item.element.remove(); evidenceSections.delete(heading); }
    ordered(ui["evidence-content"], [title, note, ...(editor ? [editor] : []), ...sections.map(([heading, fields]) => section(heading, fields))]);
  }

  function resetCopyFeedback() {
    copyRun += 1;
    clearTimeout(copyTimer);
    copyTimer = 0;
    delete ui["copy-evidence"].dataset.copyState;
    text(ui["copy-evidence-label"], "Copy as text");
    text(ui["copy-status"], "");
  }

  function clearEvidence() {
    selected = null;
    nameEditor = null;
    resetCopyFeedback();
    evidenceSections.clear();
    ui["evidence-content"].replaceChildren();
    if (ui.evidence.open) ui.evidence.close();
  }

  function returnEvidenceFocus() {
    const origin = evidenceOrigin;
    evidenceOrigin = null;
    if (visible(origin) && !ui.evidence.contains(origin)) origin.focus({ preventScroll: true });
    else (getState()?.active ? services.processFocusFallback(origin) : ui.token).focus({ preventScroll: true });
  }

  function dismissEvidence() {
    clearEvidence();
    const state = getState();
    if (state?.active) render(state);
    returnEvidenceFocus();
  }

  function evidenceText() {
    // Only what the drawer renders: the title, then each section's heading and its label and value pairs.
    const lines = [ui["evidence-content"].querySelector(".evidence-content-title")?.textContent ?? ""];
    const note = ui["evidence-content"].querySelector(".evidence-selection-note");
    if (note && !note.hidden) lines.push(note.textContent);
    for (const item of ui["evidence-content"].querySelectorAll(".evidence-section")) {
      lines.push("", item.querySelector("h3").textContent);
      // A value rendered on several lines keeps them, indented under its label.
      for (const field of item.querySelectorAll(".details-list > div")) lines.push(`${field.querySelector("dt").textContent}: ${field.querySelector("dd").textContent.replaceAll("\n", "\n  ")}`);
    }
    return lines.join("\n");
  }

  async function copyEvidence() {
    // Clear before the write so a repeat within the window is a fresh status change, announced again.
    resetCopyFeedback();
    const run = copyRun;
    let copied = true;
    try { await navigator.clipboard.writeText(evidenceText()); } catch { copied = false; }
    // A reset (close, reopen, newer copy) during the write wins over this outcome.
    if (run !== copyRun || !ui.evidence.open) return;
    // The status lives inside the modal dialog, so it is announced while the drawer is open; clearing it is silent.
    ui["copy-evidence"].dataset.copyState = copied ? "copied" : "failed";
    text(ui["copy-evidence-label"], copied ? "Copied" : "Copy failed");
    text(ui["copy-status"], copied ? "Evidence copied as text." : "Copy failed. Evidence was not copied.");
    clearTimeout(copyTimer);
    copyTimer = setTimeout(resetCopyFeedback, 1500);
  }

  ui["close-evidence"].addEventListener("click", dismissEvidence);
  ui["copy-evidence"].addEventListener("click", () => { void copyEvidence(); });
  ui.evidence.addEventListener("cancel", event => { event.preventDefault(); dismissEvidence(); });
  let evidenceBackdropPress = false;
  ui.evidence.addEventListener("mousedown", event => { evidenceBackdropPress = event.target === ui.evidence && outsideDialogRect(ui.evidence, event); });
  ui.evidence.addEventListener("click", event => {
    const pressed = evidenceBackdropPress; evidenceBackdropPress = false;
    if (event.detail > 0 && pressed && event.target === ui.evidence && outsideDialogRect(ui.evidence, event) && !nameEditor?.pending) dismissEvidence();
  });
  trapTab(ui.evidence);

  return {
    get open() { return ui.evidence.open; },
    get selectedId() { return selected?.record.id ?? null; },
    get hasSelection() { return Boolean(selected); },
    get pending() { return Boolean(nameEditor?.pending); },
    setOrigin(node) { evidenceOrigin = node; },
    clearOrigin() { evidenceOrigin = null; },
    updateSelection(snapshot, context, model, { primary, stopped, matchingProcesses, routes, containers, definitions }) {
      if (!selected) return;
      const allRecords = selected.kind === "process" ? null : [...records(snapshot, "services"), ...model.allRoutes, ...model.allContainers, ...model.allDefinitions];
      const current = selected.kind === "process" ? model.allGroups.find(group => group.id === selected.record.id) : allRecords.find(record => record.id === selected.record.id);
      if (current) {
        selected = {
          ...selected, record: current, snapshot, receivedAt: context.receivedAt, missing: false,
          outsideFilter: selected.kind === "process" ? !matchingProcesses.has(current.id)
            : !primary.has(current.id) && !stopped.has(current.id) && !routes.has(current.id) && !containers.has(current.id) && !definitions.has(current.id) && !model.processGroups.some(group => group.rows.some(row => row.id === current.id))
        };
      } else selected.missing = true;
    },
    inspect(id, kind, origin) {
      const state = getState();
      if (!state?.active || !state.snapshot) return;
      const context = { now: state.now, uncertain: state.uncertain, receivedAt: state.receivedAt };
      const record = services.findRecord(state.snapshot, context, id, kind);
      if (!record) return;
      evidenceOrigin = origin;
      selected = { record, kind, snapshot: state.snapshot, receivedAt: state.receivedAt, missing: false, outsideFilter: false };
      render(state);
      ui.evidence.showModal();
      ui.evidence.scrollTop = 0;
      ui["close-evidence"].focus({ preventScroll: true });
    },
    render: renderEvidence,
    dismiss: dismissEvidence,
    clear() {
      evidenceOrigin = null;
      clearEvidence();
    }
  };
}
