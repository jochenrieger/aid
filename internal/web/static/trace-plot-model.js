// Pure model of the route trace plot: the nodes, hops and closing lines of one
// route, read from the snapshot the page holds and the row's trace result. The
// collector decided the candidates and their outcome; nothing is parsed, matched
// or ranked here, and no text claims reachability or ownership.
import { AVAILABILITY, SOURCE_NAMES, correlationPresentation, coverageLabel, effectiveFreshness, exposurePresentation, freshnessLabel, projectState, safe, sourceTone, sourceTones, timestamp, unknown } from "./model.js";
import { trace } from "./overview-model.js";

const EXPOSURES = { public: "Public (Funnel)", tailnet: "Tailnet", unknown: "Exposure unknown" };
const EXPOSURE_TEXT = ": configured Funnel exposure. Reachability is not tested.";
const ASSOCIATION_METHOD = "canonical-cwd-ancestry";
const PROJECT_HOP = "Process directory within the canonical project directory, as the collector resolved it · ownership not proven";
// The drawer reads the same sentence.
export const LIMITS = "Every supplied listener candidate is retained. Address compatibility does not prove reachability or project ownership.";

const sourceOf = (snapshot, id) => snapshot.sources.find(source => source.id === id);
// An evidence entry stands for a source's current observation only with that
// observation's generation and time.
const sameObservation = (entry, source) => entry.generation === source.observationGeneration && entry.observedAt === source.observationTime;

// The listener and process texts of one candidate, as the row's chain shows them.
export function candidateTexts(candidate, current, context) {
  const confirmed = candidate.process?.identityAuthoritative === true;
  return {
    listener: {
      value: candidate.address,
      meta: `${safe(candidate.raw.family)} · ${current ? "Observed" : "Last observed"} ${timestamp(candidate.raw.observedAt, context.now)}`
    },
    process: {
      value: confirmed ? `${unknown(candidate.process.displayLabel, candidate.process.displayLabelReason)} · PID ${candidate.process.pid}` : "Identity unconfirmed",
      meta: confirmed ? `CWD ${unknown(candidate.process.cwd, candidate.process.cwdReason)}` : "No process attribution"
    }
  };
}

// An association is current only on fresh complete native and DDEV sources
// whose current observation its evidence carries.
function associationCurrent(snapshot, association, context) {
  return ["native", "ddev"].every(id => {
    const source = sourceOf(snapshot, id);
    const entry = association.evidence.find(item => item.sourceId === id);
    return source && source.availability === "ok" && source.complete && effectiveFreshness(source, context) === "fresh" &&
      entry && entry.freshness === "fresh" && sameObservation(entry, source);
  });
}

// The project nodes of one confirmed process on this route, in the collector's
// order. An association is never dropped for not being current; one that names
// an unconfirmed or absent process, or an absent project, gives no node.
export function projectsFor(snapshot, correlation, processId, context) {
  if (!correlation || snapshot.processes.find(process => process.id === processId)?.identityAuthoritative !== true) return [];
  const projects = new Map(snapshot.projects.map(project => [project.id, project]));
  const routeCurrent = correlationPresentation(correlation, snapshot, context).current;
  // The state word follows the DDEV source alone, as the project row does.
  const prefix = effectiveFreshness(sourceOf(snapshot, "ddev"), context) === "fresh" ? "" : "Last known: ";
  const nodes = [];
  for (const association of snapshot.correlations) {
    if (association.exposureId !== null || association.method !== ASSOCIATION_METHOD || association.outcome !== "matched" ||
        !association.processIds.includes(processId)) continue;
    const current = routeCurrent && associationCurrent(snapshot, association, context);
    for (const id of association.projectIds) {
      const project = projects.get(id);
      if (!project || !correlation.projectIds.includes(id)) continue;
      nodes.push({
        hop: `${PROJECT_HOP}${current ? "" : " · last known observation"}`,
        value: safe(project.name), meta: `Root ${safe(project.root)} · ${prefix}${projectState(project)}`
      });
    }
  }
  return nodes;
}

// The hop repeats the collector's outcome and literal method and adds no verb.
function listenerHop(correlation, current) {
  const method = safe(correlation.method);
  if (correlation.outcome !== "matched") return `Retained candidate · method ${method} · no current match`;
  return current ? `Compatible by method ${method}` : `Last known observation: compatible by method ${method}`;
}

function processHop(candidate) {
  if (candidate.process?.identityAuthoritative === true) return "Attributed by the native source";
  if (candidate.raw.processId !== null) return "Process identity unconfirmed";
  // An empty reason says nothing, as unknown() treats it.
  const reason = candidate.raw.processReason;
  return `No process attribution${reason ? ` (${safe(reason)})` : ""}`;
}

// One evidence entry in the first form that applies: the plot's line with the
// tone of its mark, and the freshness word the drawer shows with its own. The
// source speaks only for its current observation; evidence that is not that
// observation is dated and amber whatever the source says now.
export function evidencePresentation(entry, snapshot, context) {
  const name = SOURCE_NAMES[entry.sourceId];
  if (entry.observedAt === null) {
    return { text: `${name}: no observation recorded`, tone: "unknown", freshness: "Unknown: no observation recorded", freshnessTone: "unknown" };
  }
  const source = sourceOf(snapshot, entry.sourceId);
  if (!source || !sameObservation(entry, source) || entry.freshness !== source.freshness) {
    const tone = context.uncertain ? "unknown" : "attention";
    return {
      text: `${name}: evidence of ${timestamp(entry.observedAt, context.now)} · not the source's current observation`, tone,
      freshness: "Dated: not the source's current observation", freshnessTone: tone
    };
  }
  const word = source.availability !== "ok" ? AVAILABILITY[source.availability] : source.complete ? "" : coverageLabel(source);
  return {
    text: `${name}: observed ${timestamp(entry.observedAt, context.now)} · ${freshnessLabel(source, context)}${word ? ` · ${word}` : ""}`, tone: sourceTone(source, context),
    freshness: freshnessLabel(source, context), freshnessTone: sourceTones(source, context).freshness
  };
}
// One item per evidence entry in the collector's order.
function evidenceItems(snapshot, correlation, context) {
  if (!correlation || correlation.evidence.length === 0) return [{ text: "No source evidence supplied", tone: "unknown" }];
  return correlation.evidence.map(entry => evidencePresentation(entry, snapshot, context));
}
// The marks of the plot's evidence lines, one per line of tracePlot().evidence.
export function evidenceTones(snapshot, route, context) {
  return evidenceItems(snapshot, route.correlation ?? null, context).map(item => item.tone);
}

export function tracePlot(snapshot, route, context, result = trace(snapshot, route, context)) {
  const correlation = route.correlation ?? null;
  const fields = exposurePresentation(route.raw);
  const exposure = route.raw.funnel === true ? "public" : route.raw.funnel === false ? "tailnet" : "unknown";
  // trace().candidates holds only the ids that name a record; the plot keeps
  // a lane for every supplied id, so candidate numbers count them all, and a
  // repeated id gets a lane per occurrence.
  const ids = correlation?.listenerIds ?? [];
  const listeners = new Map(result.candidates.map(row => [row.id, row]));
  const lanes = ids.map((id, index) => {
    const role = ids.length > 1 ? `Observed listener, candidate ${index + 1} of ${ids.length}` : "Observed listener";
    const hop = listenerHop(correlation, result.current);
    const candidate = listeners.get(id);
    if (!candidate) {
      return { role, listenerHop: hop, listener: { value: "Listener record not in this snapshot", meta: "" }, processHop: null, process: null, projects: [] };
    }
    const texts = candidateTexts(candidate, result.current, context);
    return {
      role, listenerHop: hop, listener: texts.listener, processHop: processHop(candidate), process: texts.process,
      projects: projectsFor(snapshot, correlation, candidate.raw.processId, context)
    };
  });
  const explanation = correlation && correlation.explanation !== "" ? safe(correlation.explanation) : null;
  // The gap node shows the recorded explanation as its detail or as a second
  // line; the outcome line carries it only when no gap node does.
  const gap = ids.length ? null : {
    hop: "No listener candidate supplied", label: result.label, detail: result.gapDetail,
    explanation: explanation !== null && explanation !== result.gapDetail ? explanation : null
  };
  return {
    route: {
      value: fields.host, meta: `${fields.listenerMode} · Port ${fields.port} · Mount ${fields.mount} · ${EXPOSURES[exposure]}`,
      exposure, exposureText: exposure === "public" ? EXPOSURE_TEXT : null
    },
    targetHop: `From the Serve configuration · ${timestamp(route.raw.observedAt, context.now)} · ${freshnessLabel(sourceOf(snapshot, "tailscale"), context)}${correlation?.outcome === "unsupported" ? " · not correlated" : ""}`,
    target: { value: fields.target, meta: `Target type ${fields.targetType} · ${fields.support}` },
    lanes, gap,
    outcome: { label: result.label, evidenceState: result.evidenceState, explanation: gap ? null : explanation },
    evidence: evidenceItems(snapshot, correlation, context).map(item => item.text),
    limits: LIMITS, connected: result.connected, tone: result.tone
  };
}
