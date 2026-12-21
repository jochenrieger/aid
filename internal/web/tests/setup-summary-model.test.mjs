import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { artifactsChoice, artifactsWords, projectsWords, servicesChoice, servicesWords, surveyWords } from "../static/setup-summary-model.js";
import { defaultArtifactsConfig } from "../static/artifacts-config-model.js";
import { defaultServicesSettings } from "../static/settings-model.js";

test("a folder count is exact, a lower bound or not known", () => {
  assert.equal(surveyWords(undefined), "Counting Git repositories…");
  assert.equal(surveyWords({ repositories: 1, partial: false }), "1 Git repository");
  assert.equal(surveyWords({ repositories: 1200, partial: true }), "At least 1,200 Git repositories");
  assert.equal(surveyWords({ repositories: 0, partial: false }), "No Git repositories found");
  assert.equal(surveyWords({ repositories: 0, partial: true }), "No Git repositories found in the part of this folder AID could check.");
  assert.equal(surveyWords({ problem: "busy" }), "Count not available yet");
  assert.match(surveyWords({ problem: "unread" }), /could not count/);
});
test("worktrees of one project are folders, not more projects", () => {
  assert.equal(projectsWords([]), "No Git repositories found in this folder.");
  assert.equal(projectsWords([{ id: "a" }]), "1 project found.");
  assert.equal(projectsWords([{ id: "a" }, { id: "a" }, { id: "b" }]), "2 projects found in 3 folders, worktrees included.");
});
test("listeners are counted only from a usable observation and never called healthy", () => {
  const snapshot = JSON.parse(readFileSync(new URL("live-shaped.json", import.meta.url), "utf8"));
  const native = snapshot.sources.find(source => source.id === "native");
  Object.assign(native, { availability: "ok", complete: true, freshness: "fresh", ttlMillis: 10000, observationTime: "2026-10-02T12:35:00Z" });
  const now = Date.parse(native.observationTime) + 1000, context = { now, uncertain: false, receivedAt: native.observationTime };
  const words = (change = {}, at = context) => { Object.assign(native, change); return servicesWords({ snapshot, context: at }); };
  assert.equal(words(), "2 listening addresses with no confirmed process.", "unconfirmed processes are not counted as processes");
  assert.equal(words({}, { ...context, now: now + 60000 }), "Last observed: 2 listening addresses with no confirmed process.");
  assert.equal(words({ availability: "partial", complete: false }), "At least 2 listening addresses with no confirmed process.");
  // Addresses of confirmed processes and the others are never one number.
  Object.assign(snapshot.processes[0], { identityAuthoritative: true });
  snapshot.listeners[0].processId = snapshot.processes[0].id;
  assert.equal(words({ availability: "ok", complete: true }), "1 process listening on 1 address, and 1 more address with no confirmed process.");
  Object.assign(snapshot.processes[1], { identityAuthoritative: true });
  snapshot.listeners[1].processId = snapshot.processes[1].id;
  assert.equal(words(), "2 processes listening on 2 addresses.");
  assert.match(words({ availability: "unavailable" }), /does not know yet/);
  assert.match(words({ availability: "ok", observationTime: null }), /does not know yet/);
  assert.match(servicesWords(null), /does not know yet/);
  Object.assign(native, { complete: true, observationTime: new Date(now).toISOString() }); snapshot.listeners = [];
  assert.equal(words(), "No listening apps observed right now.");
  assert.match(words({ availability: "partial", complete: false }), /incomplete or is out of date/);
});
test("the Services choice names what is shown and what is off", () => {
  assert.equal(servicesChoice({ available: true, settings: null }), "Shows listening apps, containers, DDEV projects, Tailscale addresses and scheduled jobs. The container engine is detected automatically.");
  const settings = defaultServicesSettings(); settings.sources.ddev = false; settings.containerRuntime = "orbstack";
  assert.equal(servicesChoice({ available: true, settings }), "Shows listening apps, containers, Tailscale addresses and scheduled jobs. Turned off: DDEV projects. Container engine: OrbStack.");
  for (const envelope of [null, { problem: "network" }, { available: false }]) assert.match(servicesChoice(envelope), /could not read/);
});
test("Artifacts says whether a scan is possible and that it starts by hand", () => {
  const view = { scan: { state: "idle" }, inventory: null, canScan: true };
  assert.deepEqual(artifactsWords(view), { found: "No scan results yet.", next: "You can start a scan in Artifacts." });
  assert.match(artifactsWords({ ...view, canScan: false, scanBlocker: "config-missing" }).next, /Review the suggested folders/);
  assert.match(artifactsWords({ ...view, canScan: false, scanBlocker: "git-unavailable" }).next, /not available right now/);
  assert.equal(artifactsWords({ ...view, scan: { state: "running" } }).found, "A scan is running.");
  assert.match(artifactsWords({ ...view, inventory: {} }).found, /earlier scan/);
  assert.deepEqual(artifactsWords({ ...view, status: "unavailable" }), { found: "AID could not read the saved scan results.", next: "Open Artifacts to see why. You can start a scan in Artifacts." });
  assert.deepEqual(artifactsWords({ ...view, status: "missing", scan: { state: "failed" } }), { found: "The last scan failed.", next: "Open Artifacts to see why. You can start a scan in Artifacts." });
  assert.equal(artifactsWords({ ...view, inventory: {}, scan: { state: "failed" } }).found, "Results from an earlier scan are available. The last scan failed.");
  assert.match(artifactsWords({ ...view, status: "unavailable", canScan: false, scanBlocker: "git-unavailable" }).found, /could not read/);
  assert.match(artifactsWords(null).found, /not known/);
  const config = { ...defaultArtifactsConfig(), roots: [{ path: "/a", mode: "discover", maxDepth: 7 }, { path: "/b", mode: "protected", maxDepth: 12 }] };
  assert.equal(artifactsChoice({ available: true, exists: false, config }), "Suggested scan: 1 folder and files left by 5 coding tools. Nothing is scanned until you start it.");
  assert.match(artifactsChoice({ available: true, exists: true, customHarnessRoots: true, config }), /^Scans cover 1 folder\./);
  assert.match(artifactsChoice({ problem: "timeout" }), /could not read/);
});
