// Words of the setup walkthrough: what a suggested folder holds, and what the
// last step may say about Services and Artifacts. Every number is one the page
// received; a listening port is never described as a working app.
import { effectiveFreshness, records } from "./model.js";
import { CONTAINER_RUNTIME_LABELS, defaultServicesSettings } from "./settings-model.js";

const plural = (count, one, many = `${one}s`) => `${count.toLocaleString("en")} ${count === 1 ? one : many}`;
const list = items => items.length < 2 ? items.join("") : `${items.slice(0, -1).join(", ")} and ${items.at(-1)}`;

export function surveyWords(survey) {
  if (!survey) return "Counting Git repositories…";
  if (survey.problem === "busy") return "Count not available yet";
  if (survey.problem) return "AID could not count the Git repositories here. You can still use this folder.";
  if (!survey.repositories) return survey.partial ? "No Git repositories found in the part of this folder AID could check." : "No Git repositories found";
  return `${survey.partial ? "At least " : ""}${plural(survey.repositories, "Git repository", "Git repositories")}`;
}

export function projectsWords(projects) {
  const names = new Set(projects.map(project => project.id)).size;
  if (!projects.length) return "No Git repositories found in this folder.";
  return `${plural(names, "project")} found${projects.length > names ? ` in ${plural(projects.length, "folder")}, worktrees included` : ""}.`;
}

// observation is { snapshot, context } as the page holds it, or null. Like
// Services, it counts processes only where their identity is confirmed and
// names the listeners without one separately.
export function servicesWords(observation) {
  const source = observation?.snapshot.sources.find(s => s.id === "native");
  if (!source || source.observationTime === null || !["ok", "partial"].includes(source.availability)) return "AID does not know yet which apps are listening.";
  const rows = records(observation.snapshot, "services").filter(row => row.kind === "listener");
  const confirmed = rows.filter(row => row.process?.identityAuthoritative), unconfirmed = rows.length - confirmed.length;
  const processes = new Set(confirmed.map(row => row.process.id)).size, addresses = count => plural(count, "address", "addresses");
  const current = effectiveFreshness(source, observation.context) === "fresh";
  const complete = source.availability === "ok" && source.complete;
  if (!rows.length) return complete && current ? "No listening apps observed right now." : "No listening apps observed, but the check was incomplete or is out of date.";
  const seen = !processes ? `${plural(unconfirmed, "listening address", "listening addresses")} with no confirmed process`
    : `${plural(processes, "process", "processes")} listening on ${addresses(confirmed.length)}${unconfirmed ? `, and ${unconfirmed} more ${unconfirmed === 1 ? "address" : "addresses"} with no confirmed process` : ""}`;
  return `${current ? "" : "Last observed: "}${complete ? "" : "at least "}${seen}.`.replace(/^at/, "At");
}

const SOURCE_WORDS = { containers: "containers", ddev: "DDEV projects", tailscale: "Tailscale addresses", launchd: "scheduled jobs" };
export function servicesChoice(envelope) {
  if (!envelope?.available) return "AID could not read the Services settings.";
  const settings = envelope.settings ?? defaultServicesSettings(), keys = Object.keys(SOURCE_WORDS);
  const on = keys.filter(key => settings.sources[key]), off = keys.filter(key => !settings.sources[key]);
  const words = [`Shows ${list(["listening apps", ...on.map(key => SOURCE_WORDS[key])])}.`];
  if (off.length) words.push(`Turned off: ${list(off.map(key => SOURCE_WORDS[key]))}.`);
  if (settings.sources.containers) words.push(settings.containerRuntime === "auto" ? "The container engine is detected automatically." : `Container engine: ${CONTAINER_RUNTIME_LABELS[settings.containerRuntime]}.`);
  return words.join(" ");
}

// view is the last answer about the saved inventory and the scanner, or null.
export function artifactsWords(view) {
  if (!view) return { found: "Scan status not known yet.", next: "Open Artifacts to check it." };
  if (view.scan.state === "running") return { found: "A scan is running.", next: "Open Artifacts to follow it." };
  const failed = view.scan.state === "failed";
  const found = view.inventory ? `Results from an earlier scan are available.${failed ? " The last scan failed." : ""}`
    : view.status === "unavailable" ? "AID could not read the saved scan results."
      : failed ? "The last scan failed." : "No scan results yet.";
  const why = failed || !view.inventory && view.status === "unavailable" ? "Open Artifacts to see why. " : "";
  if (view.canScan) return { found, next: `${why}You can start a scan in Artifacts.` };
  if (view.scanBlocker === "config-missing") return { found, next: `${why}Review the suggested folders in Artifacts before ${view.inventory || failed ? "the next" : "the first"} scan.` };
  return { found, next: "A scan is not available right now. Open Artifacts to see why." };
}

export function artifactsChoice(envelope) {
  if (!envelope?.available) return "AID could not read the Artifacts settings.";
  const folders = envelope.config.roots.filter(root => root.mode !== "protected").length, tools = envelope.config.harnesses.filter(id => id !== "system-temp").length;
  const scope = list([folders ? plural(folders, "folder") : "", tools && !envelope.customHarnessRoots ? `files left by ${plural(tools, "coding tool")}` : ""].filter(Boolean));
  return `${envelope.exists ? "Scans cover" : "Suggested scan:"} ${scope || "no folders"}. Nothing is scanned until you start it.`;
}
