// Fresh account and restart with a newly added repository. Every application response is real. No
// interception, fabricated catalogue, test control route or user browser profile.
import assert from "node:assert/strict";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { createRequire } from "node:module";
const require = createRequire(import.meta.url);
let input = "";
for await (const chunk of process.stdin) input += chunk;
const config = JSON.parse(input);
assert.ok(["empty", "project"].includes(config.phase));
assert.equal(require("playwright/package.json").version, "1.62.1", "installed pinned Playwright prerequisite");
const { chromium } = await import("playwright");
const token = (await readFile(config.tokenFile, "utf8")).trim();
const browser = await chromium.launch({ headless: true, timeout: 15000 });
const watchdog = setTimeout(() => { void browser.close(); }, 130000);
let checks = 0, revision = 0;
const same = (actual, expected, message) => { assert.deepEqual(actual, expected, message); checks++; };
const check = (actual, message) => { assert.ok(actual, message); checks++; };
try {
  const context = await browser.newContext({ viewport: { width: 1440, height: 950 } });
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  page.setDefaultNavigationTimeout(10000);
  const errors = [], posts = [];
  page.on("pageerror", error => errors.push(error.message));
  await page.exposeFunction("onboardingCSPViolation", () => errors.push("production CSP violation"));
  await page.addInitScript(() => document.addEventListener("securitypolicyviolation", () => window.onboardingCSPViolation()));
  page.on("request", request => {
    if (request.method() === "POST") posts.push({ path: new URL(request.url()).pathname, body: request.postDataJSON() });
  });
  const button = name => page.getByRole("button", { name, exact: true });
  const field = name => page.getByLabel(name, { exact: true });
  const responseTo = async (path, action, matches = () => true) => {
    // Handle a response timeout immediately, including while the click itself
    // is waiting, so Node cannot exit on an unhandled rejection before finally.
    const pending = page.waitForResponse(r => new URL(r.url()).pathname === path && r.request().method() === "POST" && matches(r.request().postDataJSON())).then(response => ({ response }), error => ({ error }));
    await action();
    const result = await pending;
    if (result.error) throw result.error;
    const response = result.response;
    return { status: response.status(), value: await response.json() };
  };
  const read = async path => {
    const result = await page.evaluate(async ({ path, token }) => {
      const r = await fetch(path, { headers: { Authorization: `Bearer ${token}` }, cache: "no-store", redirect: "error", credentials: "omit" });
      return { status: r.status, value: await r.json() };
    }, { path, token });
    assert.equal(result.status, 200, `${path}: actual authenticated read`);
    return result.value;
  };
  const login = async (guided = false) => {
    await page.locator("#login:not([hidden])").waitFor();
    // The credential cannot enter a fill diagnostic or command argument.
    await page.locator("#token").evaluate((n, value) => { n.value = value; n.dispatchEvent(new Event("input", { bubbles: true })); }, token);
    await page.locator("#login-button").click();
    await (guided ? button("Pause setup") : button("Work settings")).waitFor();
  };
  const document = await page.goto(config.base + "#walkthrough");
  check(document.headers()["content-security-policy"].includes("script-src 'self'"), "actual embedded production CSP");
  same((await context.request.get(config.base + "/api/v1/setup")).status(), 401, "signed-out request cannot read workspace choices");
  await login(true);
  const heading = name => page.getByRole("heading", { name, exact: true });
  const walkthrough = () => button("Setup walkthrough").click();
  const openFromSettings = async () => {
    await button("Settings").click();
    await page.getByRole("dialog", { name: "Settings" }).getByRole("button", { name: "Setup walkthrough" }).click();
  };
  same(new URL(page.url()).hash, "#work", "authenticated walkthrough link is consumed");
  if (config.phase === "empty") {
    const initial = await read("/api/v1/setup");
    same(initial.setup.bindings, [], "fresh account has no bindings");
    const folder = field("Workspace folder");
    const confirm = button("Confirm folder and continue");
    await field("Workspace title").fill("Walkthrough workspace");
    const validated = await responseTo("/api/v1/setup/root/validate", () => button("~/Developer").click());
    same(await folder.inputValue(), config.workspace, "suggestion fills the workspace folder");
    same([validated.status, validated.value.canonicalPath], [200, config.workspace], "canonical folder validated");
    await confirm.waitFor();
    await folder.fill(config.workspace + "/missing");
    check(!await confirm.count(), "editing the path withdraws the previous confirmation");
    await button("Validate folder").click();
    await page.getByText(/AID could not find that folder/).waitFor();
    check(await folder.evaluate(n => n.validity.customError && n.getAttribute("aria-invalid") === "true" && n.ariaDescribedByElements.some(e => e.textContent.includes("could not find that folder"))), "the missing-folder error belongs to the workspace path");
    await folder.fill(config.workspace);
    check(await folder.evaluate(n => n.validity.valid && !n.hasAttribute("aria-invalid")), "editing the missing path clears the invalid state");
    await folder.press("Enter");
    await confirm.waitFor();
    await folder.press("Enter");
    await heading("Discovery").waitFor();
    await page.getByText(/No Git projects found/).waitFor();
    check(await heading("Discovery").evaluate(h => h === document.activeElement), "discovery keeps keyboard focus after its results arrive");
    same((await read("/api/v1/setup")).setup.workspace.root.identity, "matched", "native root identity");
    const runtime = await read("/api/v1/setup/runtime");
    same([runtime.mode, runtime.workerOwned, runtime.registrationConfirmed], ["bundled", true, true], "workspace enables discovery directly");
    await button("Continue to Services").click();
    await button("Review Services settings").click();
    await page.locator("#settings-source-ddev").uncheck();
    await button("Save changes").click();
    await page.getByText("Services settings saved.", { exact: true }).waitFor();
    await page.keyboard.press("Escape");
    check(await button("Review Services settings").evaluate(b => b === document.activeElement), "Escape restores focus");
    await button("Pause setup").click();
    await page.reload();
    if (await page.locator("#login:not([hidden])").count()) await login();
    await walkthrough();
    await heading("Services").waitFor();
    await button("Skip Services").click();
    const before = posts.length;
    await button("Skip Artifacts").click();
    await button("Finish walkthrough").click();
    same(posts.length, before, "skipping and finishing do not write settings");
    await button("Work settings").click();
    await button("Workspace").click();
    await folder.press("Enter");
    await page.getByLabel("Use this canonical folder for Work setup.", { exact: true }).waitFor();
    await folder.press("Enter");
    same(await confirm.isDisabled(), true, "Enter in Work settings does not bypass canonical confirmation checkbox");
    await button("Pause setup").click();
  } else {
    await page.setViewportSize({ width: 390, height: 844 });
    await heading("Discovery").waitFor();
    await page.getByText(/No Git projects found/).waitFor();
    const git = `${config.workspace}/example/.git`;
    await mkdir(git, { mode: 0o700 });
    await writeFile(`${git}/HEAD`, "ref: refs/heads/main\n", { mode: 0o600 });
    const refresh = await responseTo("/api/v1/work/refresh", () => button("Check again").click());
    same(refresh.status, 202, "Discovery queued a live bundled refresh");
    await page.getByText("Found 1 project checkout.").waitFor();
    await responseTo("/api/v1/work/refresh", () => button("Check again").click());
    await button("Pause setup").click();
    const reload = page.locator("#work-view .dir-connection > button");
    same([await reload.textContent(), await reload.getAttribute("aria-disabled")], ["Reload", "false"], "closing Discovery releases the queued refresh");
    await reload.click();
    await page.waitForFunction(() => document.querySelector("#work-view .dir-connection > button")?.textContent === "Refresh");
    await openFromSettings();
    await button("Continue to Services").click();
    await button("Review Services settings").click();
    await page.waitForFunction(() => !document.querySelector("#settings-source-ddev").disabled);
    same(await page.locator("#settings-source-ddev").isChecked(), false, "saved Services setting survived restart");
    await button("Close settings").click();
    await button("Continue to Artifacts").click();
    await button("Review Artifacts settings").click();
    await heading("Artifacts scanning").waitFor();
    check(await page.locator("#global-settings").evaluate(d => d.scrollWidth <= d.clientWidth), "drawer fits phone width");
    await field("Custom exclusions").fill("walkthrough-cache");
    await button("Add").click();
    await button("Save Artifacts settings").click();
    await page.getByText("Artifacts settings saved.", { exact: true }).waitFor();
    check((await read("/api/v1/artifacts/config")).config.exclude.includes("walkthrough-cache"), "saved exclusion read from fixture config");
    await button("Close settings").click();
    await button("Continue to first project").click();
    const inspect = page.getByRole("button", { name: /^Finish and inspect / });
    await inspect.focus();
    await page.keyboard.press("Enter");
    await page.locator(".dir-dialog[open]").waitFor();
    same((await read("/api/v1/setup")).setup.workspace.title, "Walkthrough workspace", "saved workspace survived restart");
    check(!await button("Start").count(), "manifest-free project needs no server");
    check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), "project details fit phone width");
    await page.keyboard.press("Escape");
    await button("Work settings").click();
    await button("Connect").click();
    await field("Existing external catalogue").check();
    await page.locator('[name="cataloguePath"]').fill(config.catalogue);
    const staged = await responseTo("/api/v1/setup/provider/stage", () => button("Stage provider choice").click());
    same([staged.status, staged.value.setup.provider.state], [200, "apply-pending"], "external selection remains pending");
    revision = staged.value.revision;
    await button("Pause setup").click();
    await button("Settings").click();
    await page.getByRole("dialog", { name: "Settings" }).getByRole("button", { name: "Setup walkthrough" }).click();
    await heading("Discovery").waitFor();
    await page.getByText(/staged catalogue choice \(external\) is pending/).waitFor();
    await page.getByText("aid setup --apply", { exact: true }).waitFor();
  }
  const allowed = new Set(["/api/v1/auth/claim", ...(config.phase === "empty" ? [
    "/api/v1/setup/root/validate", "/api/v1/setup/root/register", "/api/v1/setup/workspace/save", "/api/v1/services/settings/save"
  ] : ["/api/v1/work/refresh", "/api/v1/artifacts/config/save", "/api/v1/setup/provider/stage"])]);
  same(posts.map(p => p.path).filter(path => !allowed.has(path)), [], "only explicit workspace and Settings operations were posted");
  check(!posts.some(p => p.path.startsWith("/api/v1/work/local")), "inspecting a project never starts or stops it");
  same(errors, [], "no script or CSP errors");
  process.stdout.write(JSON.stringify({ checks, revision }));
} finally {
  clearTimeout(watchdog);
  await browser.close();
}
