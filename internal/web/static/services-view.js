// Services workspace: source coverage strip, five observation sections,
// overview folds, deferred route trace plots, process hiding, search and
// row keyboard navigation.
import { bundleMatches, searchableInventory } from "./artifacts-model.js";
import {
  SOURCE_NAMES, AVAILABILITY, isSourceDisabledInSettings, safe, unknown, timestamp, effectiveFreshness, freshnessLabel, coverageLabel,
  sourceMessage, records, projectDerived,
  sourceTone, sourceTones, recordTone, observationKnown,
  projectStatus, containerStatus, listenerStatus, listenerGroupTone,
  containerState, containerHealth, containerPort, containerPortsMessage,
  definitionPresentation, definitionPresence, definitionIssueLabels, scheduledObservation, definitionCurrent
} from "./model.js";
import { overview, trace, processVisibility, sectionMatches, matchingSections, sectionMessage, sectionMessageTone } from "./overview-model.js";
import { tracePlot, candidateTexts, evidenceTones } from "./trace-plot-model.js";
import {
  HIDING_PAUSED, showAnnouncement, hidingMode, hidingStripText, hiddenCountSuffix, hiddenSearchSuffix,
  rowControl, lastingControl, lastingHint, lastingRequest, sentEdit, settleSavedChoice, clearSessionChoices,
  applyPress
} from "./hiding-view.js";
import { TREND_WORDING, groupHint } from "./trend-model.js";
import { processSummary } from "./route-names.js";
import { PROCESS_NAMED, PROCESS_NOTE_PREFIX, PROCESS_REPORTED, nameOutcomeText, namesNotice, processNoteTitle } from "./names-view.js";
import { SECTIONS, FOLD_SOURCES, readFolds, writeFolds, effectiveFolds, allFolded, foldAllLabel, toggleFold, setAll, foldSummary, foldSource } from "./folds.js";
import { highlightPlan } from "./palette-model.js";
import {
  create, text, literal, toned, toneMark, mark, icon, button, ordered,
  makeDetails, updateDetails, setEnabled, visible
} from "./dom-helpers.js";

const SOURCE_ICONS = {
  native: "cpu", tailscale: "route", ddev: "folder", containers: "cube",
  "launchd-definitions": "calendar", "launchd-runtime": "terminal", "launchd-disabled": "toggle"
};
const RECORD_ICONS = { "": "folder", "process-record": "cpu" };
const VISIBLE_STATE = { session: "none", savedHidden: false, effective: "visible" };
const PLOT_LINES = ".node-role, .node-value, .node-meta, .plot-hop > p, .plot-outcome, .plot-evidence li, .plot-limits";

export function sourceFor(record, snapshot) {
  return snapshot.sources.find(value => value.id === record.sourceId);
}

// The freshness line of a details list, with the tone of that word.
export function freshnessField(label, source, context) {
  return [label, toned(freshnessLabel(source, context), sourceTones(source, context).freshness)];
}

export function definitionDetails(record, source, snapshot, context) {
  const fields = definitionPresentation(record.raw);
  const observed = scheduledObservation(record.raw, snapshot, context);
  // The marks repeat the row's two pills and the read of the file. Declarations, dated evidence and a last exit carry none:
  // they are configuration or history, not a current state. Issues are amber whatever they concern.
  const issues = record.ambiguous || record.raw.issues.length !== 0;
  return [
    ["Definition file", literal(unknown(record.raw.fileName))], ["Classification", observed.classification],
    ["Definition presence", toned(definitionPresence(record.raw, source, context), recordTone(record, snapshot, context))],
    ["Disabled loading default", fields.disabled], ["Declared interval", fields.interval],
    ["Declared calendar", literal(fields.calendar)], ["RunAtLoad", fields.runAtLoad], ["KeepAlive", fields.keepAlive],
    ["Caller runtime", toned(observed.loaded, observed.status.tone)], ["Runtime PID", observed.runtimePID],
    ["GUI override", toned(observed.override, observed.overrideTone)], ["Last reported exit", observed.lastExit],
    ["Runtime evidence", observed.runtimeEvidence],
    ["Runtime observed", observed.runtime.row ? timestamp(observed.runtime.row.observedAt, context.now) : "No observation"],
    freshnessField("Runtime source", observed.runtime.source, context),
    ["GUI override evidence", observed.overrideEvidence],
    ["Override observed", observed.disabled.row ? timestamp(observed.disabled.row.observedAt, context.now) : "No observation"],
    freshnessField("Override source", observed.disabled.source, context),
    ["Effective enablement", fields.effectiveEnabled], ["Next execution", fields.nextRun],
    ["Definition issues", issues ? toned(literal(definitionIssueLabels(record)), "attention") : literal(definitionIssueLabels(record))]
  ];
}

// The source band's availability word, shared with the folded section headings.
function availabilityLabel(source) {
  if (isSourceDisabledInSettings(source)) return "Disabled";
  return source.availability === "ok" ? source.complete ? "Complete" : "Coverage unknown" : AVAILABILITY[source.availability];
}

// A state pill with its shape mark.
function makeBadge() {
  const element = create("div", "", "state-label");
  const tone = mark();
  const label = create("span");
  element.append(tone, label);
  return { element, tone, label };
}

function makeStage(label, connector = true) {
  const element = create("div", "", "trace-stage");
  const value = create("p", "", "stage-value literal");
  const meta = create("p", "", "stage-meta");
  const candidates = create("div");
  element.append(create("span", label, "stage-label"), value, meta, candidates);
  if (connector) { const line = create("span", "", "stage-connector"); line.setAttribute("aria-hidden", "true"); element.append(line); }
  return { element, value, meta, candidates };
}

// The Public pill of a Funnel route. The sentence after the word is its title and its hidden text; the pill is a configuration fact, not a status.
function exposureMark(sentence) {
  const element = create("span", "", "exposure-mark");
  element.title = `Public${sentence}`;
  element.append(icon("route"), create("span", "Public"), create("span", sentence, "visually-hidden"));
  return element;
}

function plotNode(role, label, value, meta, pill = null) {
  const element = create("li", "", "plot-node");
  element.dataset.node = role;
  const line = create("p", value, "node-value literal");
  if (pill) line.append(" ", pill);
  element.append(create("span", label, "node-role"), line, create("p", meta, "node-meta"));
  return element;
}

// The connector is drawn by CSS and says nothing the hop's text does not.
function plotHop(kind, value) {
  const element = create("li", "", "plot-hop");
  element.dataset.hop = kind;
  const line = create("span", "", "plot-connector");
  line.setAttribute("aria-hidden", "true");
  element.append(line, create("p", value));
  return element;
}

// Lists styled without markers keep their list role for screen readers.
function list(className = "") {
  const element = create("ol", "", className);
  element.setAttribute("role", "list");
  return element;
}

// The plot of one route as trace-plot-model.js lays it out. Lanes are positional: a repeated listener id gives two.
// The outcome line takes the route's tone and each evidence line its own; nodes and hops are evidence text and carry none.
function renderPlot(panel, plot, evidenceMarks) {
  const chain = list("plot-chain");
  chain.append(
    plotNode("route", "Configured route", plot.route.value, plot.route.meta, plot.route.exposure === "public" ? exposureMark(plot.route.exposureText) : null),
    plotHop("target", plot.targetHop), plotNode("target", "Configured target", plot.target.value, plot.target.meta));
  const lanes = list("plot-lanes");
  const addLane = (items, className = "plot-lane") => {
    const lane = create("li", "", className);
    const sequence = list();
    sequence.append(...items);
    lane.append(sequence);
    lanes.append(lane);
  };
  for (const lane of plot.lanes) {
    const items = [plotHop("listener", lane.listenerHop), plotNode("listener", lane.role, lane.listener.value, lane.listener.meta)];
    if (lane.process) items.push(plotHop("process", lane.processHop), plotNode("process", "Process", lane.process.value, lane.process.meta));
    for (const project of lane.projects) items.push(plotHop("project", project.hop), plotNode("project", "Project", project.value, project.meta));
    addLane(items);
  }
  if (plot.gap) {
    const node = plotNode("gap", "No listener candidate", plot.gap.label, plot.gap.detail);
    if (plot.gap.explanation !== null) node.append(create("p", `Recorded explanation: ${plot.gap.explanation}`, "node-meta"));
    addLane([plotHop("gap", plot.gap.hop), node], "plot-lane gap");
  }
  const closing = [create("p", `Outcome: ${plot.outcome.label} · Evidence state: ${plot.outcome.evidenceState}`, "plot-outcome")];
  closing[0].dataset.mark = plot.tone;
  if (plot.outcome.explanation !== null) closing.push(create("p", `Recorded explanation: ${plot.outcome.explanation}`, "plot-outcome"));
  const evidence = create("ul", "", "plot-evidence");
  evidence.setAttribute("role", "list");
  evidence.append(...plot.evidence.map((item, index) => {
    const line = create("li", item);
    line.dataset.mark = evidenceMarks[index];
    return line;
  }));
  const next = [chain, lanes, ...closing, evidence, create("p", plot.limits, "plot-limits")];
  // The shape names every node, hop, pill, gap line, closing line and evidence item from page constants. An unchanged shape
  // keeps the elements and takes the new texts, so a selection inside the plot survives a poll, as the rows' texts do.
  const lines = root => root.querySelectorAll(PLOT_LINES);
  const shape = next.map(node => [...node.querySelectorAll('[data-node], [data-hop], .exposure-mark, [data-node="gap"] .node-meta, .plot-evidence li'), node].map(item => item.className + (item.dataset?.node ?? "") + (item.dataset?.hop ?? "")).join("|")).join("/");
  const shown = [...lines(panel)];
  const holder = create("div");
  holder.append(...next);
  const incoming = [...lines(holder)];
  // The line count guards against a panel emptied elsewhere.
  if (panel.dataset.shape === shape && shown.length === incoming.length) {
    shown.forEach((line, index) => {
      toneMark(line, incoming[index].dataset.mark ?? null);
      // A value line that carries the pill keeps it: only its leading text changes, and only when it changed, as text() does.
      if (line.childElementCount) { const value = incoming[index].firstChild.data; if (line.firstChild.data !== value) line.firstChild.data = value; }
      else text(line, incoming[index].textContent);
    });
    return;
  }
  panel.dataset.shape = shape;
  panel.replaceChildren(...holder.childNodes);
}

function flushRoutePlot(row) {
  if (!row?.pendingPlot) return;
  const { plot, snapshot, record, context } = row.pendingPlot;
  row.pendingPlot = null;
  renderPlot(row.panel, plot, evidenceTones(snapshot, record, context));
}

// One quiet line right after a caption, a note or a meta line. Its wording
// comes from trend-model.js; the line goes when there is nothing to say.
function applyHint(parent, after, row, hint, prefix) {
  if (!hint || hint.text === null) {
    row.trend?.element.remove();
    return;
  }
  if (!row.trend) {
    const element = create("p", "", "trend-hint");
    const hidden = create("span", "", "visually-hidden");
    const line = create("span", "", "trend-hint-text");
    element.append(icon("history", "icon trend-hint-icon"), hidden, line);
    row.trend = { element, hidden, line };
  }
  text(row.trend.hidden, prefix);
  text(row.trend.line, hint.text);
  if (row.trend.element.title !== hint.detail) row.trend.element.title = hint.detail;
  if (row.trend.element.previousSibling !== after) parent.insertBefore(row.trend.element, after.nextSibling);
}

export function mountServices(ui, {
  client, historySection, getState, getNames, getArtifactsState, getWorkspace,
  getSelectedId, isEvidenceOpen, setEvidenceOrigin, onInspect, onUpdateSelection,
  onOpenArtifactsSearch, markServicesDirty, render, announce, resetLastAnnouncement
}) {
  const $ = id => document.getElementById(id);
  let view = "overview";
  let query = "";
  let stoppedOpen = false;
  let hiddenProcesses = new Set();
  // Session-shown overrides of a saved hidden choice; same lifetime as the hidden set.
  let shownProcesses = new Set();
  let revealHidden = false;
  // The process projection of the last render: the hiding states for the rows, the drawer and the focus fallback.
  let processProjection = null;
  // The press of a lasting button the service has not answered yet, as { id } of its process. One names edit runs at a time.
  let lastingPending = null;
  // Overview folds are a public preference like the appearance choice: they outlive the session and work without storage.
  const foldStorage = () => window.localStorage;
  let folds = readFolds(foldStorage);
  const foldViews = new Map(SECTIONS.map(id => {
    const section = $(`${id}-section`);
    return [id, { section, body: $(`${id}-body`), toggle: section.querySelector(".fold-toggle"), summary: section.querySelector(".fold-summary"), title: section.querySelector("h2").textContent }];
  }));
  const expanded = new Set();
  const projectViews = new Map();
  const processViews = new Map();
  const routeViews = new Map();
  const containerViews = new Map();
  const definitionViews = new Map();
  const sourceViews = new Map();
  const sourceDetails = new Map();
  const ROW_MAPS = { projects: projectViews, routes: routeViews, processes: processViews, containers: containerViews, scheduled: definitionViews };
  // The row a palette jump landed on keeps a ring for a moment.
  let targetRow = null;
  let targetTimer = 0;

  function clearTarget() {
    clearTimeout(targetTimer);
    targetTimer = 0;
    targetRow?.classList.remove("is-target");
    targetRow = null;
  }
  function markTarget(element) {
    clearTarget();
    targetRow = element;
    element.classList.add("is-target");
    targetTimer = setTimeout(clearTarget, 1600);
  }

  function evidenceButton(id, kind) {
    const node = button("", event => onInspect(id, kind, event.currentTarget));
    node.append(icon("evidence"), create("span", "Evidence"));
    node.dataset.inspectId = id;
    return node;
  }

  // The expander of a row, for records and routes: a chevron button that toggles the panel and remembers the choice for the session.
  function makeExpander(id, panel, onOpen = null) {
    const expander = button("", () => {
      // Search opens matching groups while retaining the user's explicit preference.
      if (panel.hidden) expanded.add(id); else expanded.delete(id);
      panel.hidden = !panel.hidden;
      expander.setAttribute("aria-expanded", String(!panel.hidden));
      if (!panel.hidden) onOpen?.();
    }, "expander");
    const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    svg.setAttribute("viewBox", "0 0 16 16");
    svg.setAttribute("aria-hidden", "true");
    const path = document.createElementNS(svg.namespaceURI, "path");
    path.setAttribute("d", "m6 3 5 5-5 5");
    svg.append(path);
    expander.append(svg);
    expander.setAttribute("aria-controls", panel.id);
    return expander;
  }

  function makeDisclosure(id, className = "", glyph = RECORD_ICONS[className] || "folder") {
    const element = create("article", "", `record ${className}`.trim());
    const top = create("div", "", `record-top ${className ? "process-top" : ""}`.trim());
    const panel = create("div", "", "record-expanded");
    panel.id = `detail-${id}`;
    const expander = makeExpander(id, panel);
    const identity = create("div", "", "record-identity");
    const name = create("h3", "", "record-name");
    const caption = create("p", "", "record-caption");
    const textWrap = create("div", "", "record-text");
    textWrap.append(name, caption);
    identity.append(icon(glyph, "icon record-glyph"), textWrap);
    const directory = create("p", "", "record-directory literal");
    top.append(expander, identity, directory);
    element.append(top, panel);
    return { id, element, top, panel, expander, name, caption, directory };
  }

  function disclosure(row, id, label, searching) {
    const state = getState();
    // Keep a user's panel open while its focused content is being updated.
    row.panel.hidden = !(expanded.has(id) || searching || (!state?.restart && row.panel.contains(document.activeElement)));
    row.expander.setAttribute("aria-expanded", String(!row.panel.hidden));
    row.expander.setAttribute("aria-label", label);
  }

  function renderSources(snapshot, context) {
    for (const id of Object.keys(SOURCE_NAMES)) {
      const source = snapshot.sources.find(value => value.id === id);
      let nodes = sourceViews.get(id);
      if (!nodes) {
        const element = create("div", "", "source");
        const term = create("dt");
        const tone = mark();
        term.append(icon(SOURCE_ICONS[id] || "radar", "icon source-icon"), create("span", SOURCE_NAMES[id]));
        // One status line per card: the mark in the icon's column, then availability and freshness as running text.
        const status = create("dd", "", "source-status");
        const line = create("span");
        const availabilityText = create("span", "", "source-availability");
        const observation = create("span", "", "source-observation");
        const freshness = create("span", "", "source-freshness");
        const coverage = create("span", "", "source-scope");
        observation.append(freshness, " ", coverage);
        line.append(availabilityText, " ", observation);
        status.append(tone, line);
        const reason = create("dd", "", "source-reason");
        element.append(term, status, reason);
        nodes = { element, tone, availabilityText, freshness, coverage, reason };
        sourceViews.set(id, nodes);
        ui["source-coverage"].append(element);
      }
      nodes.element.dataset.tone = nodes.tone.dataset.tone = sourceTone(source, context);
      text(nodes.availabilityText, availabilityLabel(source));
      text(nodes.freshness, freshnessLabel(source, context));
      nodes.freshness.dataset.freshness = effectiveFreshness(source, context);
      text(nodes.coverage, coverageLabel(source));
      const disabled = snapshot.mode === "live" && id === "ddev" && source.availability === "unsupported";
      const reason = disabled ? sourceMessage(source, snapshot.mode, "projects") : source.availability === "partial" ? "Some observations may be missing" : "";
      nodes.reason.hidden = !reason;
      text(nodes.reason, reason);
      let details = sourceDetails.get(id);
      if (!details) {
        const element = create("section");
        const fields = makeDetails();
        element.append(create("h3", SOURCE_NAMES[id]), fields.element);
        details = { element, fields };
        sourceDetails.set(id, details);
        ui["source-detail-content"].append(element);
      }
      const tones = sourceTones(source, context);
      updateDetails(details.fields, [
        ["Source ID", literal(source.id)],
        ["Availability", toned(AVAILABILITY[source.availability], tones.availability)],
        ["Freshness", toned(freshnessLabel(source, context), tones.freshness)],
        ["API source state", safe(source.freshness)],
        ["Coverage", toned(coverageLabel(source), tones.coverage)],
        ["Reported scope", literal(safe(source.coverage))],
        ["Observation", timestamp(source.observationTime, context.now)],
        ["Source generation", literal(String(source.observationGeneration))],
        ["Last attempt", timestamp(source.lastAttempt, context.now)],
        ["Last success", timestamp(source.lastSuccess, context.now)],
        ["Last duration", `${source.durationMillis} ms`],
        ["Interval / TTL", `${source.intervalMillis} ms / ${source.ttlMillis} ms`],
        ["Reported records", String(source.recordCount)],
        ["Version", literal(unknown(source.version))],
        ["Executable", literal(unknown(source.executablePath))],
        ["Resolved executable", literal(unknown(source.resolvedExecutablePath))],
        ["Diagnostics", literal(source.diagnostics.length ? source.diagnostics.map(d => `${safe(d.code)}: ${safe(d.message)}`).join("\n") : "None reported")]
      ]);
    }
  }

  function updateProject(record, snapshot, context, searching) {
    let row = projectViews.get(record.id);
    if (!row) {
      row = makeDisclosure(record.id);
      row.caption.hidden = true;
      row.status = create("div", "", "record-state state-label");
      row.tone = mark();
      row.label = create("span");
      row.status.append(row.tone, row.label);
      row.button = evidenceButton(record.id, "project");
      row.top.append(row.status, row.button);
      row.details = makeDetails();
      row.panel.append(row.details.element);
      projectViews.set(record.id, row);
    }
    const source = sourceFor(record, snapshot);
    text(row.name, record.name);
    text(row.directory, record.address);
    const status = projectStatus(record, snapshot, context);
    text(row.label, status.label);
    row.status.dataset.tone = row.tone.dataset.tone = status.tone;
    row.button.setAttribute("aria-label", `Evidence for ${record.name} project`);
    // The caption is hidden on a project row; the hint still sits after it.
    applyHint(row.caption.parentNode, row.caption, row, historySection.hintFor(record, "project", snapshot), TREND_WORDING.prefix);
    updateDetails(row.details, [
      ["State evidence", projectDerived(record.raw) ? "Derived from registry and local engine" : "Source-reported state"],
      ["Directory", literal(record.address)],
      ["URLs", literal(record.raw.urls.length ? record.raw.urls.map(safe).join("\n") : projectDerived(record.raw) ? "Not derived" : "None reported")],
      ["Observed", timestamp(record.raw.observedAt, context.now)],
      freshnessField("Freshness", source, context),
      ["Limits", "Project state does not establish application health or native process ownership."]
    ]);
    disclosure(row, record.id, `${record.name} project details`, searching);
    row.element.classList.toggle("selected", getSelectedId() === record.id);
    return row;
  }

  function updateListeners(parent, cache, rows, snapshot, context, hints) {
    const ids = new Set(rows.map(record => record.id));
    for (const [id, item] of cache) if (!ids.has(id)) { item.element.remove(); cache.delete(id); }
    const elements = rows.map((record, index) => {
      let item = cache.get(record.id);
      if (!item) {
        const element = create("div", "", "listener-row");
        const description = create("div");
        const value = create("p", "", "literal");
        const meta = create("p", "", "listener-meta");
        const btn = evidenceButton(record.id, "listener");
        description.append(value, meta);
        element.append(icon("plug", "icon listener-icon"), description, btn);
        item = { element, value, meta, button: btn };
        cache.set(record.id, item);
      }
      text(item.value, record.address);
      const status = listenerStatus(record, snapshot, context);
      text(item.meta, `${safe(record.raw.family)} · ${status.label} · ${timestamp(record.raw.observedAt, context.now)}`);
      toneMark(item.meta, status.tone);
      item.button.setAttribute("aria-label", `Evidence for listener ${record.address}`);
      // Each listener keeps its own hint as a line of its own, not a segment of the meta.
      applyHint(item.meta.parentNode, item.meta, item, hints[index], TREND_WORDING.prefix);
      return item.element;
    });
    ordered(parent, elements);
  }

  function updateContainer(record, snapshot, context, searching) {
    let row = containerViews.get(record.id);
    if (!row) {
      row = makeDisclosure(record.id, "", "cube");
      row.element.classList.add("container-record");
      row.status = create("div", "", "record-state state-label");
      row.tone = mark();
      row.label = create("span");
      row.status.append(row.tone, row.label);
      row.button = evidenceButton(record.id, "container");
      row.top.append(row.status, row.button);
      row.details = makeDetails();
      row.panel.append(row.details.element);
      containerViews.set(record.id, row);
    }
    const source = sourceFor(record, snapshot);
    const raw = record.raw;
    text(row.name, record.name);
    // Two indicators: the pill is the reported state, the caption line with its own mark the reported health.
    const status = containerStatus(record, snapshot, context);
    text(row.caption, status.health.label);
    toneMark(row.caption, status.health.tone);
    const summary = raw.ports.slice(0, 2).map(containerPort).join("\n");
    text(row.directory, raw.ports.length ? `${summary}${raw.ports.length > 2 ? `\n+${raw.ports.length - 2} more port entries` : ""}` : containerPortsMessage(raw, source, context));
    text(row.label, status.state.label);
    row.status.dataset.tone = row.tone.dataset.tone = status.state.tone;
    row.button.setAttribute("aria-label", `Evidence for ${record.name} container`);
    applyHint(row.caption.parentNode, row.caption, row, historySection.hintFor(record, "container", snapshot), TREND_WORDING.prefix);
    updateDetails(row.details, [
      ["Reported names", literal(raw.names.length ? raw.names.map(safe).join("\n") : "Unknown")],
      ["Reported state", toned(containerState(raw), status.state.tone)], ["Reported health status", toned(containerHealth(raw), status.health.tone)],
      ["Port entries", literal(containerPortsMessage(raw, source, context))],
      ["Observed", timestamp(raw.observedAt, context.now)], freshnessField("Freshness", source, context),
      ["Limits", "AID has not tested application health or reachability. Publication does not establish Internet access or native process ownership."]
    ]);
    disclosure(row, record.id, `${record.name} container details`, searching);
    row.element.classList.toggle("selected", getSelectedId() === record.id);
    return row;
  }

  function updateDefinition(record, snapshot, context, searching) {
    let row = definitionViews.get(record.id);
    if (!row) {
      row = makeDisclosure(record.id, "", "calendar");
      row.element.classList.add("definition-record");
      row.nameText = create("bdi");
      row.name.replaceChildren(row.nameText);
      row.actualLabel = create("p", "", "record-caption literal");
      row.name.after(row.actualLabel);
      row.directory.classList.remove("literal");
      // Two pills side by side: the caller-context runtime and, only when one is reported, the explicit GUI override.
      row.status = create("div", "", "record-state record-badges");
      row.runtime = makeBadge();
      row.gui = makeBadge();
      row.status.append(row.runtime.element, row.gui.element);
      row.button = evidenceButton(record.id, "definition");
      row.top.append(row.status, row.button);
      row.details = makeDetails();
      row.panel.append(row.details.element);
      definitionViews.set(record.id, row);
    }
    const source = sourceFor(record, snapshot);
    const names = getNames();
    // A saved name heads the row only where the file reads with the identity the name was given for; the declared label stays under it.
    const alias = names.scheduled.get(record.id);
    const displayName = alias === null ? record.name : safe(alias);
    text(row.nameText, displayName);
    row.actualLabel.hidden = alias === null;
    text(row.actualLabel, alias === null ? "" : `Declared label: ${unknown(record.raw.label)}`);
    const observed = scheduledObservation(record.raw, snapshot, context);
    text(row.caption, `${observed.caption}${record.ambiguous ? " · Duplicate label" : ""}`);
    const dated = !definitionCurrent(record.raw, source, context);
    text(row.directory, `${dated ? "Last declaration: " : ""}${definitionPresentation(record.raw).summary}`);
    text(row.runtime.label, observed.status.label);
    row.runtime.element.dataset.tone = row.runtime.tone.dataset.tone = observed.status.tone;
    row.gui.element.hidden = observed.gui === null;
    text(row.gui.label, observed.gui?.label ?? "");
    if (observed.gui) row.gui.element.dataset.tone = row.gui.tone.dataset.tone = observed.gui.tone;
    row.button.setAttribute("aria-label", `Evidence for ${displayName} definition`);
    updateDetails(row.details, [
      ...definitionDetails(record, source, snapshot, context),
      ["Observed", timestamp(record.raw.observedAt, context.now)], freshnessField("Freshness", source, context),
      ["Limits", "Caller runtime and GUI overrides are separate observations about a label. A matching name does not identify the loaded file. No purpose, health or ownership is inferred."]
    ]);
    disclosure(row, record.id, `${displayName} definition details`, searching);
    row.element.classList.toggle("selected", getSelectedId() === record.id);
    return row;
  }

  // The lasting button of one confirmed process, as the row draws it and as a press reads it.
  function lastingControlFor(id, hidingState, suspended) {
    const state = getState();
    return lastingControl(hidingState, getNames(), id, { suspended, busy: state.names.busy || lastingPending !== null, uncertain: state.uncertain });
  }

  function updateProcess(group, snapshot, context, searching, visibility) {
    let row = processViews.get(group.id);
    if (!row) {
      row = makeDisclosure(group.id, "process-record");
      const observed = create("div", "", "process-observed");
      row.count = create("p", "", "state-label");
      row.ports = create("p", "", "literal process-ports");
      observed.append(row.count, row.ports);
      row.button = evidenceButton(group.id, "process");
      row.top.append(observed, row.button);
      row.listeners = new Map();
      row.element.dataset.processId = group.id;
      row.listenerContent = create("div");
      row.sessionControl = create("div", "", "process-session-control");
      row.hideButton = button("", () => toggleProcess(group.id), "process-hide-button");
      row.hideIcon = icon("eye-off");
      row.hideLabel = create("span");
      row.hideButton.append(row.hideIcon, row.hideLabel);
      row.sessionHint = create("p");
      row.sessionHint.id = `process-session-${group.id}`;
      row.hideButton.setAttribute("aria-describedby", row.sessionHint.id);
      row.sessionControl.append(row.hideButton, row.sessionHint);
      // The lasting choice sits beside the session choice. Its scope line stands under it before it is pressed and is its description.
      row.lastingControl = create("div", "", "process-session-control process-lasting-control");
      row.lastingButton = button("", () => { void toggleLasting(group.id); }, "process-hide-button process-lasting-button");
      row.lastingIcon = icon("eye-off");
      row.lastingLabel = create("span");
      row.lastingButton.append(row.lastingIcon, row.lastingLabel);
      row.lastingHint = create("p");
      row.lastingHint.id = `process-lasting-${group.id}`;
      row.lastingButton.setAttribute("aria-describedby", row.lastingHint.id);
      row.lastingControl.append(row.lastingButton, row.lastingHint);
      row.panel.append(row.listenerContent, row.sessionControl, row.lastingControl);
      // The title can hold the user's own text, so it is isolated from the direction of what surrounds it.
      row.title = create("bdi");
      row.name.append(row.title);
      // Under a saved name: the reported short label and who named the process.
      row.reported = create("p", "", "record-caption literal process-reported");
      row.name.after(row.reported);
      // The user's note: one muted line under the caption.
      row.userNote = create("p", "", "process-note");
      row.userNoteText = create("span", "", "process-note-text");
      row.userNote.append(icon("note", "icon process-note-icon"), create("span", PROCESS_NOTE_PREFIX, "visually-hidden"), row.userNoteText);
      processViews.set(group.id, row);
    }
    const source = snapshot.sources.find(item => item.id === "native");
    const names = getNames();
    // A saved name heads the row only where the page confirmed it on this process; the reported short label stays under it.
    text(row.title, unknown(group.name));
    row.element.dataset.named = group.named ? "saved" : "";
    row.reported.hidden = !group.named;
    text(row.reported, group.named ? `${PROCESS_REPORTED} ${group.reported} · ${PROCESS_NAMED}` : "");
    const qualifier = effectiveFreshness(source, context) !== "fresh" ? ` · ${freshnessLabel(source, context)}` : source.complete && source.availability === "ok" ? "" : " · Partial source";
    text(row.caption, `${group.confirmed ? `PID ${group.process.pid}` : "Identity unavailable"}${qualifier}`);
    text(row.directory, group.confirmed ? unknown(group.process.cwd, group.process.cwdReason) : "Working directory unknown");
    // The user's note annotates the program, not the observation, so freshness does not remove it.
    let last = row.caption;
    if (group.note) {
      text(row.userNoteText, group.note);
      const title = processNoteTitle(group.note);
      if (row.userNote.title !== title) row.userNote.title = title;
      if (last.nextSibling !== row.userNote) last.after(row.userNote);
      last = row.userNote;
    } else row.userNote.remove();
    // One line for the group from its listeners' hints, under the note when one is shown.
    const hints = group.rows.map(record => historySection.hintFor(record, "listener", snapshot));
    const groupLine = groupHint(group.rows.map((record, index) => ({ port: record.raw.port, family: safe(record.raw.family), hint: hints[index] })));
    applyHint(row.caption.parentNode, last, row, groupLine, TREND_WORDING.groupPrefix);
    text(row.count, `${group.rows.length} ${group.rows.length === 1 ? "listener" : "listeners"}`);
    // The mark is for the observation the count states, not for the number.
    toneMark(row.count, listenerGroupTone(snapshot, context));
    text(row.ports, group.rows.map(record => `:${record.raw.port}`).join("  "));
    // Spoken labels keep the reported short label beside a saved name.
    row.button.setAttribute("aria-label", `Evidence for ${unknown(group.label)}${group.confirmed ? `, PID ${group.process.pid}` : ", unconfirmed identity"}`);
    updateListeners(row.listenerContent, row.listeners, group.rows, snapshot, context, hints);
    row.sessionControl.hidden = !group.confirmed;
    const hidingState = group.confirmed ? visibility.states.get(group.id) : VISIBLE_STATE;
    const control = rowControl(hidingState);
    text(row.hideLabel, control.label);
    row.hideIcon.firstChild.setAttribute("href", `#${control.icon}`);
    row.hideButton.setAttribute("aria-label", `${control.namePrefix} ${unknown(group.label)}${group.confirmed ? `, PID ${group.process.pid}` : ""}`);
    // Show and Restore lift hiding and need no fresh observation; only Hide is refused while hiding is paused.
    row.hideButton.setAttribute("aria-disabled", String(control.action === "hide" && visibility.suspended));
    text(row.sessionHint, visibility.suspended ? HIDING_PAUSED
      : searching ? "Search also shows matching hidden processes."
        : "Only this process list changes. Routes and evidence keep every listener.");
    // The lasting choice of the process's program. An unconfirmed group has none, and without usable names none is offered.
    const lasting = group.confirmed ? lastingControlFor(group.id, hidingState, visibility.suspended) : null;
    row.lastingControl.hidden = !lasting?.offered;
    if (lasting?.offered) {
      text(row.lastingLabel, lasting.label);
      row.lastingIcon.firstChild.setAttribute("href", `#${lasting.icon}`);
      row.lastingButton.setAttribute("aria-label", `${lasting.namePrefix} ${unknown(group.label)}, PID ${group.process.pid}`);
      setEnabled(row.lastingButton, lasting.enabled);
      row.lastingButton.setAttribute("aria-busy", String(lastingPending?.id === group.id));
      text(row.lastingHint, lastingHint(lasting, names));
    }
    const identityLabel = group.confirmed ? `${unknown(group.label)}, PID ${group.process.pid}` : `Unconfirmed listener ${group.rows[0].address}`;
    disclosure(row, group.id, `${identityLabel} listeners`, searching);
    row.element.classList.toggle("selected", getSelectedId() === group.id);
    return row;
  }

  function updateRoute(record, snapshot, context, listenersByID = null) {
    let row = routeViews.get(record.id);
    if (!row) {
      const element = create("article", "", "trace-route");
      const chain = create("div", "", "trace-chain");
      const stages = [makeStage("Configured route"), makeStage("Configured target"), makeStage("Observed listener"), makeStage("Process", false)];
      stages[0].value.classList.add("route-name");
      // A named route leads with its name and says where the name comes from; the configured host, port and mount stay under it.
      const title = create("p", "", "route-title");
      title.append(create("bdi"));
      const titleNote = create("p", "", "route-title-note");
      stages[0].value.before(title, titleNote);
      // The host has its own node, so the Public pill can follow it in the same line.
      const host = create("span");
      stages[0].value.append(host);
      chain.append(...stages.map(stage => stage.element));
      const bottom = create("div", "", "trace-bottom");
      const group = create("div", "", "trace-verdict-group");
      const panel = create("div", "", "trace-plot");
      panel.id = `plot-${record.id}`;
      panel.setAttribute("role", "group");
      panel.hidden = true;
      const expander = makeExpander(record.id, panel, () => flushRoutePlot(routeViews.get(record.id)));
      const verdict = create("p", "", "trace-verdict");
      const tone = mark();
      const label = create("span");
      verdict.append(tone, label);
      group.append(expander, verdict);
      const evidence = evidenceButton(record.id, "exposure");
      bottom.append(group, evidence);
      element.append(chain, bottom, panel);
      row = { id: record.id, element, stages, title, titleNote, host, tone, label, button: evidence, expander, panel, candidates: new Map(), pendingPlot: null };
      routeViews.set(record.id, row);
    }
    const result = trace(snapshot, record, context, listenersByID);
    const plot = tracePlot(snapshot, record, context, result);
    const source = sourceFor(record, snapshot);
    row.element.dataset.connected = String(result.connected);
    row.element.dataset.tone = row.tone.dataset.tone = result.tone;
    // The overview names the route; without an alias or a derived default the configured address is the only heading.
    const naming = record.naming;
    const named = naming.source !== "configured";
    row.title.hidden = row.titleNote.hidden = !named;
    row.element.dataset.named = naming.source;
    text(row.title.firstChild, named ? naming.title : "");
    text(row.titleNote, named ? naming.indicator : "");
    text(row.host, plot.route.value);
    // The row can change between updates, so the pill goes when the route is no longer public.
    if (plot.route.exposure !== "public") row.pill?.forEach(node => node.remove());
    else {
      row.pill ??= [document.createTextNode(" "), exposureMark(plot.route.exposureText)];
      if (!row.pill[1].parentNode) row.stages[0].value.append(...row.pill);
    }
    text(row.stages[0].meta, plot.route.meta);
    applyHint(row.stages[0].element, row.stages[0].meta, row, historySection.hintFor(record, "exposure", snapshot), TREND_WORDING.prefix);
    text(row.stages[1].value, plot.target.value);
    text(row.stages[1].meta, `Tailscale · ${timestamp(record.raw.observedAt, context.now)} · ${freshnessLabel(source, context)}`);
    text(row.label, result.label);
    row.button.setAttribute("aria-label", `Evidence for route ${naming.label}`);
    // A search opens no plot: the chain already shows the matched candidates.
    disclosure(row, record.id, `Plot for route ${naming.label}`, false);
    row.panel.setAttribute("aria-label", `Plot for route ${naming.label}`);
    // Defer plot DOM construction while the plot panel stays closed; expanding or beforeprint flushes it.
    row.pendingPlot = { plot, snapshot, record, context };
    if (!row.panel.hidden) flushRoutePlot(row);
    const hasCandidates = result.candidates.length !== 0;
    for (const stage of row.stages.slice(2)) {
      stage.value.hidden = stage.meta.hidden = hasCandidates;
      stage.element.classList.toggle("gap", !hasCandidates);
    }
    row.stages[3].element.classList.toggle("process-gap", !hasCandidates);
    text(row.stages[2].value, result.label);
    text(row.stages[2].meta, result.gapDetail);
    text(row.stages[3].value, "No process attributed");
    text(row.stages[3].meta, "No compatible listener identity supplied");
    const ids = new Set(result.candidates.map(candidate => candidate.id));
    for (const [id, item] of row.candidates) if (!ids.has(id)) { item.listener.element.remove(); item.process.element.remove(); row.candidates.delete(id); }
    const items = result.candidates.map((candidate, index) => {
      let item = row.candidates.get(candidate.id);
      if (!item) {
        const makeCandidate = () => {
          const element = create("div", "", "candidate");
          const label = create("span", "", "candidate-label");
          const value = create("p", "", "stage-value literal");
          const meta = create("p", "", "stage-meta literal");
          element.append(label, value, meta);
          return { element, label, value, meta };
        };
        item = { listener: makeCandidate(), process: makeCandidate() };
        row.candidates.set(candidate.id, item);
      }
      for (const stage of [item.listener, item.process]) { stage.label.hidden = !result.multiple; text(stage.label, `Candidate ${index + 1}`); }
      // The plot's lanes read the same function for the listener. The row's process column is cut to last components;
      // the plot and the drawer keep the full label and path.
      const texts = candidateTexts(candidate, result.current, context);
      const summary = processSummary(candidate, result.current);
      text(item.listener.value, texts.listener.value);
      text(item.listener.meta, texts.listener.meta);
      text(item.process.value, summary.value);
      text(item.process.meta, summary.meta);
      return item;
    });
    ordered(row.stages[2].candidates, items.map(item => item.listener.element));
    ordered(row.stages[3].candidates, items.map(item => item.process.element));
    return row;
  }

  function prune(cache, ids) {
    for (const [id, row] of cache) if (!ids.has(id)) { row.element.remove(); cache.delete(id); expanded.delete(id); }
  }

  // The overview the page and the palette read for a query, with the saved names of every kind, so every caller searches the same projection.
  function overviewFor(snapshot, search, context) {
    const names = getNames();
    return overview(snapshot, search, context, names.scheduled, names.route, names.process);
  }

  function visibilityFor(snapshot, model, search, context) {
    return processVisibility(snapshot, model, search, context, hiddenProcesses, revealHidden, shownProcesses);
  }

  function toggleProcess(id) {
    const state = getState();
    if (!state?.active || !state.snapshot) return;
    const context = { now: state.now, uncertain: state.uncertain, receivedAt: state.receivedAt };
    const model = overviewFor(state.snapshot, query, context);
    const group = model.allGroups.find(candidate => candidate.id === id);
    if (!group?.confirmed) return;
    const visibility = visibilityFor(state.snapshot, model, query, context);
    hiddenProcesses = visibility.retainedIds;
    shownProcesses = visibility.retainedShownIds;
    const control = rowControl(visibility.states.get(id));
    if (control.action === "hide" && visibility.suspended) {
      announce(HIDING_PAUSED);
      return;
    }
    applyPress(hiddenProcesses, shownProcesses, id, control.next);
    render(state);
    announce(control.action === "restore" ? "Process restored in the process list."
      : control.action === "show" ? showAnnouncement
        : `Process hidden for this session.${query.trim() || revealHidden ? " Search and reveal keep matching hidden processes visible." : ""} Routes and evidence retain its listeners.`);
  }

  // What this page's own names edit did to a saved hidden choice.
  function settleChoice(result, before, sent) {
    const settled = settleSavedChoice(result, before, getNames(), sent);
    clearSessionChoices(hiddenProcesses, shownProcesses, settled.cleared);
    return settled;
  }

  // A press of the lasting button: Hide always or Show again for the program of one process. Nothing changes and nothing
  // is announced before the service's accepted answer.
  async function toggleLasting(id) {
    const state = getState();
    if (!state?.active || !state.snapshot || lastingPending !== null) return;
    const context = { now: state.now, uncertain: state.uncertain, receivedAt: state.receivedAt };
    const model = overviewFor(state.snapshot, query, context);
    const group = model.allGroups.find(candidate => candidate.id === id);
    if (!group?.confirmed) return;
    const visibility = visibilityFor(state.snapshot, model, query, context);
    const control = lastingControlFor(id, visibility.states.get(id), visibility.suspended);
    if (!control.offered) return;
    if (!control.enabled) {
      if (control.pause) announce(control.pause);
      return;
    }
    const before = getNames();
    const entry = before.process.entry(id);
    const request = lastingRequest(control, entry, id);
    // What the answer is settled on: the entry at the revision sent, or none for a new one, and the choice this press writes.
    const sent = sentEdit(request.method === "removeName" ? "remove" : "save", entry, request.body.hidden === true, control.program);
    const press = { id };
    lastingPending = press;
    render(state);
    const result = await client[request.method](request.body);
    // A logout ended the session meanwhile, and with it every choice of this page.
    if (lastingPending !== press) return;
    lastingPending = null;
    const latest = getState();
    if (!latest?.active || !latest.snapshot) return;
    // The pressed process may have left the snapshot during the request; the choice covers its program all the same.
    const { change, said } = settleChoice(result, before, sent);
    render(latest);
    if (result.outcome === "cancelled") return;
    if (change === null) {
      announce(nameOutcomeText(result, request.method === "removeName" ? "remove" : "save", getNames(), "process") || "The saved choice did not change.");
      return;
    }
    // The scope is the entry's; the count is the number of listed processes the entry covers now.
    announce(said);
  }

  function renderRegister(snapshot, context) {
    const model = overviewFor(snapshot, query, context);
    const visibility = visibilityFor(snapshot, model, query, context);
    hiddenProcesses = visibility.retainedIds;
    shownProcesses = visibility.retainedShownIds;
    processProjection = visibility;
    if (visibility.counts.total === 0) revealHidden = false;
    const searching = Boolean(query.trim());
    const hiding = hidingMode({ suspended: visibility.suspended, searching, revealed: revealHidden });
    const primary = new Set(model.primary.map(row => row.id));
    const stopped = new Set(model.stopped.map(row => row.id));
    const processes = new Set(visibility.visibleGroups.map(group => group.id));
    const matchingProcesses = new Set(model.processGroups.map(group => group.id));
    const routes = new Set(model.routes.map(row => row.id));
    const containers = new Set(model.containers.map(row => row.id));
    const definitions = new Set(model.definitions.map(row => row.id));
    onUpdateSelection(snapshot, context, model, { primary, stopped, matchingProcesses, routes, containers, definitions });
    prune(projectViews, new Set(model.projects.map(row => row.id)));
    prune(processViews, new Set(model.allGroups.map(group => group.id)));
    prune(routeViews, new Set(model.allRoutes.map(row => row.id)));
    prune(containerViews, new Set(model.allContainers.map(row => row.id)));
    prune(definitionViews, new Set(model.allDefinitions.map(row => row.id)));
    const projectRows = model.projects.map(record => {
      const row = updateProject(record, snapshot, context, searching && (primary.has(record.id) || stopped.has(record.id)));
      row.element.hidden = !primary.has(record.id) && !stopped.has(record.id);
      return row;
    });
    ordered(ui.projects, projectRows.filter(row => !stopped.has(row.id)).map(row => row.element));
    ordered(ui["stopped-projects"], model.stopped.map(record => projectViews.get(record.id).element));
    // Move previously folded rows back when source evidence no longer supports folding.
    ui.stopped.hidden = model.stopped.length === 0;
    const stoppedFocus = ui["stopped-projects"].contains(document.activeElement);
    ui.stopped.open = searching || stoppedOpen || stoppedFocus;
    text(ui["stopped-count"], `${model.stopped.length} stopped ${model.stopped.length === 1 ? "project" : "projects"}`);
    ordered(ui.processes, model.allGroups.map(group => { const row = updateProcess(group, snapshot, context, searching && processes.has(group.id), visibility); row.element.hidden = !processes.has(group.id); return row.element; }));
    ui.processes.hidden = visibility.visibleGroups.length === 0;
    const listenersByID = new Map();
    for (const group of model.allGroups) for (const row of group.rows) listenersByID.set(row.id, row);
    ordered(ui.routes, model.allRoutes.map(record => { const row = updateRoute(record, snapshot, context, listenersByID); row.element.hidden = !routes.has(record.id); return row.element; }));
    ordered(ui.containers, model.allContainers.map(record => { const row = updateContainer(record, snapshot, context, searching && containers.has(record.id)); row.element.hidden = !containers.has(record.id); return row.element; }));
    ordered(ui.scheduled, model.allDefinitions.map(record => { const row = updateDefinition(record, snapshot, context, searching && definitions.has(record.id)); row.element.hidden = !definitions.has(record.id); return row.element; }));
    const matched = matchingSections(sectionMatches(model));
    // The count a folded heading keeps from the stopped group; zero stays unsaid.
    // The process pill already ends with the hidden count, so it is not repeated.
    const foldExtras = { projects: model.stopped.length ? [`${model.stopped.length} stopped`] : [] };
    const folded = effectiveFolds({ folds, view, query, matches: matched });
    for (const id of SECTIONS) {
      const nodes = foldViews.get(id);
      const isFolded = folded.has(id);
      nodes.section.hidden = view !== "overview" && view !== id;
      // A folded heading reads as one line of contents: the summary replaces the description.
      nodes.section.classList.toggle("folded", isFolded);
      nodes.body.hidden = isFolded;
      nodes.toggle.hidden = view !== "overview";
      // A search holds every section with matches open, so its toggle rests until the query clears.
      nodes.toggle.disabled = view === "overview" && searching && matched.has(id);
      nodes.toggle.setAttribute("aria-expanded", String(!isFolded));
      nodes.toggle.setAttribute("aria-label", `${isFolded ? "Expand" : "Collapse"} ${nodes.title}`);
      // The summary states the worst of the section's sources and names it when that is not the section's own.
      const candidates = FOLD_SOURCES[id].map(sourceId => {
        const source = snapshot.sources.find(item => item.id === sourceId);
        return { id: sourceId, availability: source.availability, complete: source.complete, freshness: effectiveFreshness(source, context), source };
      });
      const { worst, named } = foldSource(candidates);
      nodes.summary.hidden = !isFolded;
      text(nodes.summary, isFolded ? foldSummary({ source: named ? SOURCE_NAMES[worst.id] : "", availability: availabilityLabel(worst.source), freshness: freshnessLabel(worst.source, context), extras: foldExtras[id] ?? [] }) : "");
      // The folded line states that source, so it carries the mark of that source's card.
      toneMark(nodes.summary, isFolded ? sourceTone(worst.source, context) : null);
    }
    ui["fold-all"].hidden = view !== "overview";
    // Like the toggles, the control rests while a search holds any section open.
    ui["fold-all"].disabled = view === "overview" && searching && matched.size > 0;
    text(ui["fold-all"], foldAllLabel(folds));
    const knownCount = (id, value) => {
      const source = snapshot.sources.find(item => item.id === id);
      if (!observationKnown(source)) return "Counts unknown until source is observed";
      const prefix = context.uncertain ? "Last received: " : effectiveFreshness(source, context) !== "fresh" || source.availability !== "ok" || !source.complete ? "Last observed: " : "";
      return prefix + value;
    };
    text(ui["project-count"], knownCount("ddev", searching ? `${model.primary.length + model.stopped.length} of ${model.projects.length} projects` : `${model.activeCount} active / ${model.projects.length} total`));
    text(ui["route-count"], knownCount("tailscale", searching ? `${model.routes.length} of ${model.allRoutes.length} routes` : `${model.allRoutes.length} configured ${model.allRoutes.length === 1 ? "route" : "routes"}`));
    text(ui["container-count"], knownCount("containers", searching ? `${model.containers.length} of ${model.allContainers.length} containers` : `${model.allContainers.length} reported ${model.allContainers.length === 1 ? "container" : "containers"}`));
    text(ui["definition-count"], knownCount("launchd-definitions", searching ? `${model.definitions.length} of ${model.allDefinitions.length} definitions` : `${model.allDefinitions.length} ${model.allDefinitions.length === 1 ? "definition" : "definitions"}`));
    const confirmed = model.allGroups.filter(group => group.confirmed).length;
    const unconfirmed = model.allGroups.length - confirmed;
    text(ui["process-count"], knownCount("native", searching ? `${model.processGroups.length} of ${model.allGroups.length} groups` : `${confirmed} processes / ${model.listenerCount} listeners${unconfirmed ? ` / ${unconfirmed} unconfirmed` : ""}${hiddenCountSuffix(hiding, visibility.suppressedGroups.length)}`));
    ui["process-hiding"].hidden = visibility.counts.total === 0;
    text(ui["hidden-process-count"], hidingStripText(hiding, visibility.counts));
    // Hidden counts are the user's choices and stay neutral; only the pause, which follows the native source, is amber.
    toneMark(ui["hidden-process-count"], hiding === "suspended" ? "attention" : null);
    text(ui["reveal-hidden"], revealHidden ? "Hide again" : "Show hidden");
    ui["reveal-hidden"].setAttribute("aria-pressed", String(revealHidden));
    for (const [id, type, count, shown, target] of [
      ["ddev", "projects", model.projects.length, model.primary.length + model.stopped.length, "project-message"],
      ["tailscale", "routes", model.allRoutes.length, model.routes.length, "route-message"],
      ["native", "listeners", model.listenerCount, model.processGroups.length, "process-message"],
      ["containers", "containers", model.allContainers.length, model.containers.length, "container-message"],
      ["launchd-definitions", "definitions", model.allDefinitions.length, model.definitions.length, "definition-message"]
    ]) {
      const source = snapshot.sources.find(item => item.id === id);
      const message = sectionMessage({ type, source, mode: snapshot.mode, context, count, shown, searching });
      ui[target].hidden = message === "";
      text(ui[target], message);
      toneMark(ui[target], message === "" ? null : sectionMessageTone({ source, context, count }));
    }
    ui["clear-filter"].hidden = !searching;
    const descriptions = [];
    if (view === "overview" || view === "projects") descriptions.push(`${model.primary.length + model.stopped.length} projects`);
    if (view === "overview" || view === "routes") descriptions.push(`${model.routes.length} forwards`);
    if (view === "overview" || view === "processes") descriptions.push(`${visibility.visibleGroups.length} process groups${hiddenSearchSuffix(hiding, visibility.suppressedGroups.length)}`);
    if (view === "overview" || view === "containers") descriptions.push(`${model.containers.length} containers`);
    if (view === "overview" || view === "scheduled") descriptions.push(`${model.definitions.length} definitions`);
    text(ui["search-summary"], `${searching ? "Search results: " : "Showing "}${descriptions.join(", ")}.`);
  }

  // The services search also counts the bundles of a held inventory its query matches, and offers them in the artifacts area.
  function renderBundleMatches() {
    if (getWorkspace() !== "services") {
      markServicesDirty();
      return;
    }
    const found = getState()?.active ? bundleMatches(searchableInventory(getArtifactsState()), query) : null;
    text(ui["bundle-matches-text"], found ? found.text : "");
    ui["bundle-matches"].hidden = !found;
  }

  function setView(next) {
    view = next;
    for (const node of document.querySelectorAll("[data-view]")) {
      if (node.dataset.view === view) node.setAttribute("aria-current", "page"); else node.removeAttribute("aria-current");
    }
  }

  function applyFolds(next) {
    folds = next;
    const saved = writeFolds(foldStorage, folds);
    text(ui["fold-notice"], saved ? "" : "Folds apply to this page. This choice could not be saved.");
    ui["fold-notice"].hidden = saved;
    render(getState());
  }

  function processFocusFallback(origin) {
    const id = origin?.closest("[data-process-id]")?.dataset.processId;
    const marked = id && (hiddenProcesses.has(id) || processProjection?.states.get(id)?.effective === "saved-hidden");
    return marked && visible(ui["reveal-hidden"]) ? ui["reveal-hidden"] : ui.filter;
  }

  // Presentation only: the toolbar gains its band once it is stuck under the top edge.
  const toolbar = document.querySelector(".workspace-toolbar");
  const toolbarSentinel = document.querySelector(".toolbar-sentinel");
  if (toolbar && toolbarSentinel && typeof IntersectionObserver === "function") {
    // A hidden dashboard never shows the band, whatever entry the observer still delivers.
    new IntersectionObserver(entries => {
      const entry = entries.at(-1);
      toolbar.classList.toggle("is-stuck", !ui.dashboard.hidden && !entry.isIntersecting && entry.boundingClientRect.top < 0);
    }).observe(toolbarSentinel);
  }

  // Keyboard rows: j and k step through the visible row expanders, a record's and a route's alike.
  function rowStops() {
    return [...ui.observations.querySelectorAll(".record .expander, .trace-route .expander")].filter(visible);
  }
  function focusRow(stop) {
    stop.focus();
    // Focus can scroll a row to the top edge, where the stuck toolbar would cover it.
    const covered = toolbar ? toolbar.getBoundingClientRect().bottom - stop.getBoundingClientRect().top : 0;
    if (covered > 0) window.scrollBy(0, -covered - 8);
  }

  // Wire Services controls
  for (const node of document.querySelectorAll("[data-view]")) node.addEventListener("click", () => {
    const state = getState();
    if (!state?.active || node.dataset.view === view) return;
    setView(node.dataset.view);
    render(state);
  });
  ui.filter.addEventListener("input", () => {
    query = ui.filter.value;
    const state = getState();
    if (!state?.active) return;
    // The search also covers the saved artifact inventory, which is read once for it.
    if (query.trim()) client.searchArtifacts();
    render(state, { skipHistory: true });
  });
  ui["bundle-matches-open"].addEventListener("click", () => {
    if (!getState()?.active) return;
    onOpenArtifactsSearch(query);
  });
  ui["clear-filter"].addEventListener("click", () => {
    const state = getState();
    if (!state?.active) return;
    query = "";
    ui.filter.value = "";
    render(state, { skipHistory: true });
    ui.filter.focus();
  });
  ui["reveal-hidden"].addEventListener("click", () => {
    const state = getState();
    if (!state?.active) return;
    revealHidden = !revealHidden;
    render(state);
  });
  for (const [id, nodes] of foldViews) nodes.toggle.addEventListener("click", () => {
    if (!getState()?.active || view !== "overview") return;
    applyFolds(toggleFold(folds, id));
  });
  ui["fold-all"].addEventListener("click", () => {
    if (!getState()?.active || view !== "overview") return;
    applyFolds(setAll(!allFolded(folds)));
  });
  // Record the user activation, not queued toggle events from live reconciliation.
  ui.stopped.querySelector("summary").addEventListener("click", () => { if (!query.trim()) stoppedOpen = !ui.stopped.open; });

  document.addEventListener("keydown", event => {
    if (event.defaultPrevented || event.isComposing || event.metaKey || event.ctrlKey || event.altKey || event.shiftKey) return;
    if (!getState()?.active || isEvidenceOpen() || document.querySelector("dialog[open]")) return;
    const active = document.activeElement ?? document.body;
    if (active.isContentEditable || ["INPUT", "SELECT", "TEXTAREA"].includes(active.tagName)) return;
    // Single-letter keys act only while focus is on a row (WCAG 2.1.4); Tab is the way in.
    const row = active.closest(".record, .trace-route");
    if (!row) return;
    if (event.key === "j" || event.key === "k") {
      const stops = rowStops();
      if (!stops.length) return;
      event.preventDefault();
      const at = stops.findIndex(stop => row.contains(stop));
      const next = stops[at + (event.key === "j" ? 1 : -1)];
      if (next) focusRow(next);
    } else if (event.key === "e") {
      if (event.repeat) return;
      // The row's own Evidence button, also from inside an expanded panel.
      const target = row.querySelector(":scope > .record-top .evidence-button, :scope > .trace-bottom .evidence-button");
      if (!visible(target)) return;
      event.preventDefault();
      target.click();
      // Closing the drawer returns focus to the control the key was pressed on.
      if (isEvidenceOpen()) setEvidenceOrigin(active);
    } else if (event.key === "Escape") {
      // A search keeps matching record panels open, so Escape is not consumed for a no-op while searching. It holds no route plot open.
      const top = row.querySelector(":scope > .record-top");
      if (event.repeat || (top && query.trim())) return;
      const expander = row.querySelector(":scope > .record-top .expander, :scope > .trace-bottom .expander");
      if (expander?.getAttribute("aria-expanded") !== "true") return;
      event.preventDefault();
      expander.click();
      // Collapsing from inside a record panel would strand focus, so it returns to the expander. A plot holds nothing to focus.
      if (top && !top.contains(active)) expander.focus({ preventScroll: true });
    }
  });

  return {
    get view() { return view; },
    get query() { return query; },
    get processProjection() { return processProjection; },
    overviewFor,
    visibilityFor,
    findRecord(snapshot, context, id, kind) {
      const model = overviewFor(snapshot, query, context);
      return kind === "process" ? model.allGroups.find(group => group.id === id)
        : [...records(snapshot, "services"), ...model.allRoutes, ...model.allContainers, ...model.allDefinitions].find(record => record.id === id);
    },
    setView,
    settleChoice,
    processFocusFallback,
    renderBundleMatches,
    clearToolbarStuck() { toolbar?.classList.remove("is-stuck"); },
    flushPlots() { for (const row of routeViews.values()) flushRoutePlot(row); },
    onRestart() {
      expanded.clear();
      hiddenProcesses.clear();
      shownProcesses.clear();
      revealHidden = false;
    },
    render(snapshot, context, nextState) {
      const namesProblem = namesNotice(getNames());
      text(ui["names-status"], namesProblem);
      ui["names-status"].hidden = !namesProblem;
      renderSources(snapshot, context);
      ui["connection-banner"].hidden = !nextState.message;
      text(ui["connection-banner"], nextState.message);
      // The banner speaks only while the page shows a retained snapshot.
      toneMark(ui["connection-banner"], nextState.message ? "attention" : null);
      renderRegister(snapshot, context);
      renderBundleMatches();
    },
    // Shows the row as highlightPlan says and returns its view, or null when the row has left the page.
    jumpToRow(item) {
      const state = getState();
      const context = { now: state.now, uncertain: state.uncertain, receivedAt: state.receivedAt };
      let model = overviewFor(state.snapshot, query, context);
      // The page's own search is settled first: when it filters the row out it is cleared, as the clear button does.
      if (query.trim() && !sectionMatches(model)[item.section].some(record => record.id === item.id)) {
        query = "";
        ui.filter.value = "";
        model = overviewFor(state.snapshot, query, context);
      }
      const plan = highlightPlan(item, { view, folds: effectiveFolds({ folds, view, query, matches: matchingSections(sectionMatches(model)) }) });
      if (plan.view !== view) setView(plan.view);
      // Revealing is what the Show hidden control does; no session choice changes.
      if (plan.reveal === "hidden-process" && !visibilityFor(state.snapshot, model, query, context).visibleGroups.some(group => group.id === plan.rowId)) revealHidden = true;
      if (plan.reveal === "stopped-project") stoppedOpen = true;
      // The user asked to see the row, so the unfold is saved like one made from the heading.
      if (plan.unfold) applyFolds(toggleFold(folds, plan.unfold)); else render(state);
      const row = ROW_MAPS[item.section].get(plan.rowId);
      // Every row has an expander, a route's opens its plot; it is the focus stop, as for the row keys.
      const stop = row?.expander;
      if (!visible(stop)) {
        announce("That row is no longer shown");
        return null;
      }
      focusRow(stop);
      markTarget(row.element);
      // A palette outcome is always news, also when it repeats the last one.
      resetLastAnnouncement();
      announce(`Jumped to ${item.label}`);
      return row;
    },
    focusHeading(viewId) {
      // A named view shows its own section; the overview starts with the first one.
      const heading = $(`${viewId === "overview" ? SECTIONS[0] : viewId}-heading`);
      heading.tabIndex = -1;
      focusRow(heading);
    },
    expandRow(row) {
      if (row.expander.getAttribute("aria-expanded") !== "true") row.expander.click();
      // A panel a search holds open stays open after the search, since the user asked for it.
      else expanded.add(row.id);
    },
    clear() {
      ui.filter.value = "";
      query = "";
      stoppedOpen = false;
      hiddenProcesses.clear();
      shownProcesses.clear();
      lastingPending = null;
      processProjection = null;
      text(ui["names-status"], "");
      ui["names-status"].hidden = true;
      revealHidden = false;
      clearTarget();
      expanded.clear();
      projectViews.clear();
      processViews.clear();
      routeViews.clear();
      containerViews.clear();
      definitionViews.clear();
      sourceViews.clear();
      sourceDetails.clear();
      ["source-coverage", "source-detail-content", "projects", "stopped-projects", "routes", "processes", "containers", "scheduled"].forEach(id => ui[id].replaceChildren());
      ["project-count", "route-count", "process-count", "container-count", "definition-count", "stopped-count", "search-summary", "project-message", "route-message", "process-message", "container-message", "definition-message", "hidden-process-count", "connection-banner"].forEach(id => text(ui[id], ""));
      ["project-message", "route-message", "process-message", "container-message", "definition-message", "hidden-process-count", "connection-banner"].forEach(id => toneMark(ui[id], null));
      ui["process-hiding"].hidden = true;
      // The folds are public and stay; a folded heading's summary words source state and goes with the session.
      for (const nodes of foldViews.values()) { text(nodes.summary, ""); nodes.summary.hidden = true; toneMark(nodes.summary, null); }
      text(ui["reveal-hidden"], "Show hidden");
      ui["reveal-hidden"].setAttribute("aria-pressed", "false");
      ui["source-details"].open = false;
      ui.observations.querySelector(".workspace-toolbar")?.classList.remove("is-stuck");
      ui.stopped.open = false;
      ui.stopped.hidden = true;
      ui["clear-filter"].hidden = true;
      setView("overview");
    }
  };
}
