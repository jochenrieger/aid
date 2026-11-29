#!/usr/bin/env node
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { rendererChecks } from "../internal/web/tests/browser/directory-renderer.mjs";
import { fixtureServer } from "../internal/web/tests/browser/fixture-server.mjs";
import { shellChecks } from "../internal/web/tests/browser/shell-services-artifacts.mjs";
import { workChecks } from "../internal/web/tests/browser/work-shell.mjs";
import { artifactsTriageChecks } from "../internal/web/tests/browser/artifacts-triage.mjs";

const root = fileURLToPath(new URL("..", import.meta.url));

test("Dashboard browser", async t => {
  let chromium;
  try { ({ chromium } = await import("playwright")); }
  catch (error) { throw new Error("The pinned Playwright dependency is required. Run npm ci.", { cause: error }); }
  let browser;
  try { browser = await chromium.launch({ headless: true }); }
  catch (error) { throw new Error("Chromium for the pinned Playwright version is required.", { cause: error }); }
  t.after(() => browser.close());

  await t.test("Launcher renderer", async renderer => {
    renderer.diagnostic(`${await rendererChecks(browser)} synthetic assertions`);
  });
  const instance = await fixtureServer(t, root);
  await t.test("Work shell", work => workChecks(work, browser, instance));
  await t.test("Shell, Services and Artifacts", shell => shellChecks(shell, browser, instance));
  await t.test("Artifacts visual triage desk", triage => artifactsTriageChecks(triage, browser, instance));
});
