// Explicitly launched only by TestSourceBrowserIntegration. Real authenticated
// native fixture endpoints and embedded assets, with no route interception.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
const require = createRequire(import.meta.url);
let raw = "";
for await (const chunk of process.stdin) raw += chunk;
const config = JSON.parse(raw);
assert.equal(require("playwright/package.json").version, "1.62.1", "pinned Playwright prerequisite");
const { chromium } = await import("playwright");
const token = (await readFile(config.tokenFile, "utf8")).trim();
const browser = await chromium.launch({ headless: true, timeout: 15000 });
// Close Chromium before Go's outer deadline even if an individual browser
// operation stalls; browser/context closure also rejects any outstanding waits.
const watchdog = setTimeout(() => { void browser.close(); }, 60000);
let checks = 0;
const same = (actual, expected, name) => { assert.deepEqual(actual, expected, name); checks++; };
const check = (actual, name) => { assert.ok(actual, name); checks++; };
const applies = [];
try {
  const context = await browser.newContext({ viewport: { width: config.width, height: 900 } });
  await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin: config.base });
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  page.setDefaultNavigationTimeout(10000);
  const problems = [], posts = [];
  page.on("pageerror", error => problems.push(error.message));
  await page.exposeFunction("sourceCSPViolation", () => problems.push("production CSP violation"));
  await page.addInitScript(() => document.addEventListener("securitypolicyviolation", () => window.sourceCSPViolation()));
  page.on("request", request => {
    if (request.method() === "POST") posts.push({ path: new URL(request.url()).pathname, body: request.postDataJSON() });
  });
  const action = name => page.getByRole("button", { name, exact: true });
  const field = name => page.getByLabel(name, { exact: true });
  const api = (path, body) => page.evaluate(async ({ path, body, token }) => {
    const response = await fetch(path, { method: body === undefined ? "GET" : "POST", headers: { Authorization: `Bearer ${token}`, ...(body === undefined ? {} : { "Content-Type": "application/json" }) }, ...(body === undefined ? {} : { body: JSON.stringify(body) }), credentials: "omit", redirect: "error", cache: "no-store" });
    return { status: response.status, value: await response.json() };
  }, { path, body, token });
  const sourceResponse = (suffix, run) => {
    const response = page.waitForResponse(r => new URL(r.url()).pathname === `/api/v1/setup/source/${suffix}` && r.request().method() === "POST");
    return (async () => { await run(); const r = await response; return { status: r.status(), value: await r.json() }; })();
  };
  const document = await page.goto(config.base);
  check(document.headers()["content-security-policy"].includes("script-src 'self'"), "production embedded CSP");
  // Assign through evaluate so a Playwright fill failure cannot print a token.
  await page.locator("#token").evaluate((node, value) => { node.value = value; node.dispatchEvent(new Event("input", { bubbles: true })); }, token);
  await page.locator("#login-button").click();
  await action("Work settings").waitFor();
  const runtime = (await api("/api/v1/setup/runtime")).value;
  same([runtime.mode, runtime.registrationConfirmed, runtime.workerOwned], [config.scenario === "external" ? "external" : "bundled", true, config.scenario !== "external"], "actual current frozen producer/worker proof");
  check(/^[a-f0-9]{64}$/.test(runtime.registrationDigest) && /^[a-f0-9]{64}$/.test(runtime.catalogueContext), "actual registration and reader digests");
  const before = (await api("/api/v1/setup")).value;
  same([before.setup.workspace.root.rootId, before.setup.workspace.root.path, before.setup.workspace.root.identity], [config.rootId, config.rootPath, "matched"], "actual selected root proof");
  same(runtime.producerId, before.setup.provider.desired.producerId, "runtime proof matches the actual desired/applied producer");
  same(before.setup.provider.state, "in-sync", "actual frozen selection is in sync");
  const work = await api("/api/v1/work");
  same([work.status, work.value.status, work.value.directory.projects.length], [200, "ok", 0], "authored empty projection is read without collection");
  same(work.value.sourceContext, runtime.catalogueContext, "Work and runtime prove the same actual catalogue context");
  await action("Work settings").click();
  await page.getByRole("heading", { name: "Groups", exact: true }).waitFor();
  await action("Projects").click();
  await field("Exact relative folder").fill("example");
  const resolvedResponse = page.waitForResponse(r => new URL(r.url()).pathname === "/api/v1/setup/directory/resolve");
  await action("Select exact folder").click();
  const resolved = await (await resolvedResponse).json();
  await action("Review shared metadata for example").waitFor();
  check(resolved.candidateId.startsWith("cd_") && resolved.record === null, "real resolved candidate remains pending without a collected record");
  await action("Review shared metadata for example").click();
  same(await field("Propose PROJECT.yml in the selected folder").isChecked(), false, "PROJECT target starts optional");
  same(await field("Propose fleet.yml registration in the workspace").isChecked(), false, "fleet target starts optional");
  const project = config.scenario !== "fleet", fleet = config.scenario !== "project";
  if (project) {
    await field("Propose PROJECT.yml in the selected folder").check();
    await field("Declared project name").fill("Example");
    for (const [label, value] of [["Project kind", "personal"], ["Source organization", "jr"], ["Source hosting", "local"], ["Project phase", "build"], ["Project cadence", "weekly"], ["Project importance", "normal"]]) await field(label).selectOption(value);
    await field("Existing entry file").fill("README.md");
  }
  if (fleet) {
    await field("Propose fleet.yml registration in the workspace").check();
    await field("Fleet classification").selectOption("project");
    await field("Development state").selectOption("active");
    await field("Shared fleet note").fill("Synthetic authored project");
    await field("Shared work context").selectOption("omit");
  }
  const targets = [project && "PROJECT.yml", fleet && "fleet.yml"].filter(Boolean);
  const preview = async () => {
    const r = await sourceResponse("preview", () => action("Generate metadata preview").click());
    same(r.status, 200, "actual preview endpoint succeeds");
    await action("Copy reviewed patch").waitFor();
    same(r.value.files.map(f => f.target), targets, "only selected exact targets, in publication order");
    same(r.value.files.map(f => f.relativePath), targets.map(t => t === "PROJECT.yml" ? "example/PROJECT.yml" : t), "actual relative source targets");
    const sent = posts.filter(p => p.path.endsWith("/source/preview")).at(-1).body;
    same([sent.rootId, sent.candidateId, sent.project?.schema ?? null, sent.fleet?.work_context ?? null], [config.rootId, resolved.candidateId, project ? "cag-project/2" : null, null], "preview uses the actually selected IDs and typed values");
    same(await page.locator(".setup-source-patch").allTextContents(), r.value.files.map(f => f.patch), "UI renders the actual returned patch bytes literally");
    check(r.value.files.every(f => !f.patch.includes("authored entry never read")), "entry contents do not enter source patches");
    check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), "form/patch has no horizontal page overflow");
    same(posts.filter(p => p.path === "/api/v1/work/refresh").length, 0, "preview has not refreshed Work");
    return r.value;
  };
  let pv = await preview();
  same(pv.files.map(f => f.digestBefore), targets.map(() => null), "native targets were absent before publication");
  check(pv.files.every(f => f.patch.includes("+")), "real creation patch contains proposed source bytes");
  if (config.scenario === "external") {
    same(pv.applyAllowed, false, "confirmed external preview is handoff only");
    same(await action("Apply reviewed metadata").count(), 0, "external UI has no apply action");
    await action("Copy reviewed patch").click();
    const copied = await page.evaluate(() => navigator.clipboard.readText());
    same(copied, pv.files.map(f => f.patch).join("\n"), "explicit copy preserves only the actual reviewed patch");
    const download = page.waitForEvent("download");
    await action("Download reviewed patch").click();
    same(await readFile(await (await download).path(), "utf8"), copied, "explicit handoff download is byte-identical");
    const forged = await api("/api/v1/setup/source/apply", { previewId: pv.previewId });
    same([forged.status, forged.value.error], [422, "external-owner"], "actual server refuses forged external apply");
  } else {
    same(pv.applyAllowed, true, "actual matching bundled worker permits apply");
    same(await action("Apply reviewed metadata").isDisabled(), true, "returned preview still requires explicit confirmation");
    const apply = async () => {
      await page.getByLabel("I reviewed every returned patch", { exact: false }).check();
      const r = await sourceResponse("apply", () => action("Apply reviewed metadata").click());
      await page.getByRole("region", { name: "Metadata apply outcomes", exact: true }).waitFor();
      same(await action("Apply reviewed metadata").count(), 0, "apply consumes confirmation without a replay action");
      if (r.status === 200) {
        applies.push(r.value);
        same(r.value.refreshed, false, "actual apply does not refresh");
        same(r.value.results.map(f => f.target), targets, "actual per-file outcome order");
      }
      return r;
    };
    let result = await apply();
    const outcomes = page.locator(".setup-source-results");
    if (config.scenario === "drift" || config.scenario === "expired") {
      same([result.status, result.value.error], config.scenario === "drift" ? [409, "preview-drift"] : [410, "preview-expired"], "actual boundary refusal mapping");
      await outcomes.getByText(config.scenario === "drift" ? /no longer matches/ : /expired or was already consumed/).waitFor();
    } else {
      same(result.status, 200, "actual apply returns all publication outcomes");
      if (config.scenario === "partial") {
        same(result.value.results.map(r => [r.outcome, r.reason, r.visible]), [["applied", null, true], ["failed", "write-failed", false]], "real first publication survives later native create failure");
        await outcomes.getByText(/fleet.yml: failed/).waitFor();
      } else if (config.scenario === "uncertain") {
        same(result.value.results.map(r => [r.outcome, r.reason, r.visible]), [["failed", "durability-uncertain", true], ["refused", "earlier-file-failed", false]], "real native parent-sync fault stops later publication");
        await outcomes.getByText(/Durability is unknown/).waitFor();
      } else {
        same(result.value.results.map(r => [r.outcome, r.reason, r.visible]), targets.map(() => ["applied", null, true]), "actual native replacements are reported visible");
        await outcomes.getByText(/Replacement bytes were published/).first().waitFor();
      }
    }
    same(posts.filter(p => p.path === "/api/v1/work/refresh").length, 0, "outcomes alone never refresh");
    const replay = await api("/api/v1/setup/source/apply", { previewId: pv.previewId });
    same([replay.status, replay.value.error], [410, "preview-expired"], "actual server refuses consumed-preview replay");
    if (config.scenario === "both") {
      pv = await preview();
      same(pv.files.map(f => f.patch), ["", ""], "actual current bytes produce an empty no-op patch");
      check(pv.files.every(f => /^[a-f0-9]{64}$/.test(f.digestBefore)), "no-op preview proves actual existing digests");
      result = await apply();
      same(result.value.results.map(r => [r.outcome, r.reason, r.visible]), [["applied", null, false], ["applied", null, false]], "actual no-op applies publish no replacements");
      await outcomes.getByText(/No replacement was needed/).first().waitFor();
      const queued = page.waitForResponse(r => new URL(r.url()).pathname === "/api/v1/work/refresh");
      await action("Show Work and refresh catalogue").click();
      const queuedResponse = await queued;
      same([queuedResponse.status(), await queuedResponse.json()], [202, { schema: "aid.work-refresh/v1", accepted: true }], "explicit existing Work refresh is queue acceptance only");
      await page.getByText(/Catalogue refresh queued. Completion is not confirmed/).waitFor();
      // The seam acknowledges but never collects. Observe one normal bounded
      // follow read, then leave Work; no test-created polling loop is added.
      await page.waitForResponse(r => new URL(r.url()).pathname === "/api/v1/work" && r.request().method() === "GET");
      await action("Work settings").click();
      await action("Projects").click();
      same(posts.filter(p => p.path === "/api/v1/work/refresh").length, 1, "refresh is one explicit request, never retried");
      check((await page.locator(".setup-body").textContent()).includes("Registration pending"), "missing record remains pending after unconfirmed collection");
    }
  }
  const after = (await api("/api/v1/setup")).value;
  same([after.revision, after.setup.bindings], [before.revision, []], "source operations do not mutate private revision or reassign identity");
  same(posts.filter(p => p.path === "/api/v1/work/local" || p.path.includes("/organization/") || p.path.includes("/checkouts/")).length, 0, "source flow invokes no controls, binding or organization write");
  same(problems, [], "no script/CSP failures");
  await page.locator("#logout").click();
  await page.locator("#login:not([hidden])").waitFor();
  same(await page.locator(".setup-source-patch").count(), 0, "logout discards native source review");
  await context.close();
  process.stdout.write(JSON.stringify({ checks, applies }));
} finally {
  clearTimeout(watchdog);
  await browser.close();
}
