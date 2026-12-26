#!/usr/bin/env node
// Runs the browser suite, or only the named areas:
//   node scripts/test-work-browser.mjs [renderer|layout|work|thumbnails|shell|triage ...]
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { rendererChecks } from "../internal/web/tests/browser/directory-renderer.mjs";
import { fixtureServer } from "../internal/web/tests/browser/fixture-server.mjs";
import { layoutChecks } from "../internal/web/tests/browser/layout-smoke.mjs";
import { shellChecks } from "../internal/web/tests/browser/shell-services-artifacts.mjs";
import { sessionRestartChecks } from "../internal/web/tests/browser/session-restart.mjs";
import { workChecks } from "../internal/web/tests/browser/work-shell.mjs";
import { thumbnailChecks } from "../internal/web/tests/browser/work-thumbnails.mjs";
import { artifactsTriageChecks } from "../internal/web/tests/browser/artifacts-triage.mjs";

const root = fileURLToPath(new URL("..", import.meta.url));

// Each area runs alone or with the others. All but the renderer use the fixture server.
const areas = {
  renderer: ["Launcher renderer", async (renderer, browser) => { renderer.diagnostic(`${await rendererChecks(browser)} synthetic assertions`); }],
  layout: ["Layout at desktop, laptop, tablet and phone widths", layoutChecks],
  work: ["Work shell", workChecks],
  thumbnails: ["Project thumbnails", thumbnailChecks],
  shell: ["Shell, Services and Artifacts", shellChecks],
  session: ["Staying signed in", sessionRestartChecks],
  triage: ["Artifacts visual triage desk", artifactsTriageChecks],
};
const asked = process.argv.slice(2);
const unknown = asked.filter(name => !Object.hasOwn(areas, name));
if (unknown.length > 0) {
  console.error(`Unknown browser area: ${unknown.join(", ")}. Areas: ${Object.keys(areas).join(", ")}.`);
  process.exit(2);
}
const selected = Object.keys(areas).filter(name => asked.length === 0 || asked.includes(name));

test(`Dashboard browser${asked.length > 0 ? ` (${selected.join(", ")})` : ""}`, async t => {
  let chromium;
  try { ({ chromium } = await import("playwright")); }
  catch (error) { throw new Error("The pinned Playwright dependency is required. Run npm ci.", { cause: error }); }
  let browser;
  try { browser = await chromium.launch({ headless: true }); }
  catch (error) { throw new Error("Chromium for the pinned Playwright version is required.", { cause: error }); }
  t.after(() => browser.close());

  let instance = null;
  for (const name of selected) {
    const [title, run] = areas[name];
    if (name !== "renderer") instance ??= await fixtureServer(t, root);
    await t.test(title, area => run(area, browser, instance));
  }
});
