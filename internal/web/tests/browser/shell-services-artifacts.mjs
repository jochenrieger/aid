import assert from "node:assert/strict";

const areas = [["work", "work-view"], ["services", "observations"], ["artifacts", "artifacts-view"]];
const editName = "Synthetic forward alias";
const programName = "Synthetic server program";

async function signIn(page, token, remember = false) {
  await page.locator("#token").fill(token);
  if (remember) await page.locator("#remember-token").check();
  await page.locator("#login-button").click();
  await page.locator("#workspace-switch").waitFor();
  await page.locator("#palette-open").waitFor();
}

async function openEvidence(page, section) {
  await page.locator(`#${section} .evidence-button:visible`).first().click();
  const drawer = page.locator("#evidence[open]");
  await drawer.waitFor();
  return drawer;
}

async function checkGeometry(page, selector, controls) {
  const dialog = page.locator(`${selector}[open]`);
  await dialog.waitFor();
  const dimensions = await dialog.evaluate(node => {
    const rect = node.getBoundingClientRect();
    return {
      inside: rect.left >= 0 && rect.right <= innerWidth + 1 && rect.top >= 0 && rect.bottom <= innerHeight + 1,
      pageFits: document.documentElement.scrollWidth <= innerWidth + 1,
      dialogFits: node.scrollWidth <= node.clientWidth + 1,
      rect: rect.toJSON(),
      widths: [node.clientWidth, node.scrollWidth],
    };
  });
  assert.ok(dimensions.inside && dimensions.pageFits && dimensions.dialogFits,
    `${selector} fits the viewport and has no horizontal overflow: ${JSON.stringify(dimensions)}`);
  for (const control of controls) {
    const item = dialog.locator(control);
    await item.scrollIntoViewIfNeeded();
    // Trial actions account for viewport clipping, overlays and hit testing.
    await item.click({ trial: true });
  }
}

export async function shellChecks(t, browser, { base, token }) {
  const flow = (name, run, viewport = { width: 1280, height: 900 }) => t.test(name, async subtest => {
    const context = await browser.newContext({ viewport, reducedMotion: "reduce", permissions: ["clipboard-read", "clipboard-write"] });
    subtest.after(() => context.close());
    const page = await context.newPage();
    page.setDefaultTimeout(6000);
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));
    await page.goto(base);
    await run(page, context);
    assert.deepEqual(errors, [], "no uncaught page errors");
  });

  await flow("Authentication, skip links and main landmark", async page => {
    assert.equal(await page.getByRole("main").count(), 1);
    assert.equal(await page.locator("#skip").isVisible(), false);
    await page.locator("#token").focus();
    await page.keyboard.press("Meta+k");
    assert.equal(await page.locator("#palette[open]").count(), 0, "shortcut is guarded at login");
    await signIn(page, token, true);
    assert.ok(await page.evaluate(() => sessionStorage.getItem("aid.debug.tab-token") !== null));
    assert.equal(await page.locator("#token").inputValue(), "");
    for (const [area, target] of areas) {
      await page.locator(`#${area}-tab`).click();
      assert.equal(await page.getByRole("main").count(), 1, area);
      const selected = page.locator(`#${area}-tab`);
      assert.equal(await selected.getAttribute("aria-current"), "page");
      const skip = page.locator("#skip");
      assert.equal(await skip.getAttribute("href"), `#${target}`);
      await skip.focus();
      await page.keyboard.press("Enter");
      assert.equal(await page.evaluate(() => document.activeElement.id), target);
    }

    await page.getByRole("searchbox", { name: "Search artifact bundles" }).fill("sql");
    await page.locator(".artifact-row").first().waitFor();
    await page.locator("#services-tab").click();
    await page.locator("#filter").fill("fixture");
    await page.locator("#routes .trace-verdict-group").first().waitFor();
    await page.locator("#logout").click();
    await page.locator("#login").waitFor();
    assert.equal(await page.getByRole("main").count(), 1);
    assert.equal(await page.locator("#skip").isVisible(), false);
    assert.equal(await page.locator("#workspace-switch").isVisible(), false);
    assert.equal(await page.locator("#filter").inputValue(), "");
    assert.equal(await page.getByRole("searchbox", { name: "Search artifact bundles", includeHidden: true }).inputValue(), "");
    assert.equal(await page.locator(".artifact-row, #routes .trace-route, #work-view .dir-card, #work-view .dir-row").count(), 0);
    assert.equal(await page.evaluate(() => sessionStorage.getItem("aid.debug.tab-token")), null);
    await page.reload();
    await page.locator("#login").waitFor();
    assert.equal(await page.locator("#logout").isVisible(), false);
  });

  await flow("One-time bootstrap URL sets HttpOnly cookie, survives reload, and clears on logout", async (page, context) => {
    const riskText = await page.locator("#remember-risk").textContent();
    assert.match(riskText, /Treat it like a password/, "the sign-in page says the token is a secret");
    const origin = new URL(base).origin;
    const mintResp = await fetch(`${origin}/api/v1/auth/bootstrap`, {
      method: "POST",
      headers: { Authorization: `Bearer ${token}`, Origin: origin, "Content-Type": "application/json" },
      body: "{}"
    });
    assert.equal(mintResp.status, 200);
    const { code } = await mintResp.json();
    assert.ok(code && code.length >= 32, "bootstrap code minted");

    await page.goto(`${origin}/auth/bootstrap?code=${encodeURIComponent(code)}&walkthrough=1`);
    await page.locator("#workspace-switch").waitFor();
    await page.getByRole("button", { name: "Pause setup", exact: true }).waitFor();
    assert.equal(new URL(page.url()).hash, "#work", "guided sign-in opens Work");
    assert.equal(new URL(page.url()).pathname, "/", "redirected to clean /");
    assert.equal(new URL(page.url()).search, "", "bootstrap code stripped from URL");
    assert.equal(new URL(page.url()).hash.includes("aid-claim"), false, "bootstrap claim fragment scrubbed from URL");
    assert.equal(await page.evaluate(() => document.cookie), "", "session cookie is HttpOnly and unreadable to JS");
    const cookies = await context.cookies(origin);
    const expectedCookieName = `aid_session_${new URL(origin).port || "3140"}`;
    const sessionCookie = cookies.find(c => c.name === expectedCookieName);
    assert.ok(sessionCookie && sessionCookie.httpOnly && sessionCookie.sameSite === "Strict", `expected HttpOnly SameSite=Strict cookie ${expectedCookieName}, got ${JSON.stringify(cookies)}`);
    assert.ok(await page.evaluate(() => Boolean(sessionStorage.getItem("aid.session.key"))), "origin-scoped session key claimed into sessionStorage");

    // Reload survives cookie auth with no manual re-login.
    await page.reload();
    await page.locator("#workspace-switch").waitFor();

    assert.equal(await page.getByRole("button", { name: "Pause setup", exact: true }).isVisible(), false, "reload returns to normal Work");

    // Logout revokes the cookie so reload returns to login.
    await page.locator("#logout").click();
    await page.locator("#login").waitFor();
    assert.equal(await page.evaluate(() => sessionStorage.getItem("aid.session.key")), null, "session key cleared on logout");
    await page.reload();
    await page.locator("#login").waitFor();
    assert.equal(await page.locator("#logout").isVisible(), false);

    // Non-Work walkthrough marker is consumed on first login and does not leak to a later login.
    await page.goto(`${origin}/?walkthrough=1#services`);
    await signIn(page, token);
    assert.equal(new URL(page.url()).search, "", "walkthrough query cleared on Services landing");
    assert.equal(await page.getByRole("button", { name: "Pause setup", exact: true }).isVisible(), false, "walkthrough does not open on Services");
    await page.locator("#work-tab").click();
    await page.locator("#logout").click();
    await page.locator("#login").waitFor();
    await signIn(page, token);
    assert.equal(await page.getByRole("button", { name: "Pause setup", exact: true }).isVisible(), false, "consumed walkthrough flag does not reopen on later login");
  });

  await flow("Services views, folds, route trace and printing", async page => {
    await signIn(page, token);
    await page.locator("#services-tab").click();
    await page.locator(".trace-route").first().waitFor();
    const sections = ["projects", "routes", "processes", "containers", "scheduled"];
    for (const [view, section] of [["projects", "projects"], ["forwards", "routes"], ["processes", "processes"], ["containers", "containers"], ["scheduled", "scheduled"]]) {
      await page.locator(`#${view}-view`).click();
      assert.equal(await page.locator(`#${view}-view`).getAttribute("aria-current"), "page");
      for (const id of sections) assert.equal(await page.locator(`#${id}-section`).isVisible(), id === section, id);
    }
    await page.locator("#overview-view").click();
    for (const id of sections) assert.equal(await page.locator(`#${id}-section`).isVisible(), true, id);
    const projectFold = page.locator("#projects-section .fold-toggle");
    await projectFold.click();
    assert.equal(await projectFold.getAttribute("aria-expanded"), "false");
    assert.equal(await page.locator("#projects-body").isVisible(), false);
    await projectFold.click();
    await page.locator("#projects-body").waitFor();
    await page.locator("#fold-all").click();
    assert.equal(await page.locator(".fold-toggle[aria-expanded=true]:visible").count(), 0);
    await page.locator("#fold-all").click();
    await page.locator("#routes-body").waitFor();

    const plot = page.locator("#routes .trace-plot").first();
    assert.equal(await plot.locator(".plot-chain").count(), 0);
    const trace = page.locator("#routes .trace-verdict-group button[aria-expanded]").first();
    await trace.click();
    assert.equal(await trace.getAttribute("aria-expanded"), "true");
    await plot.locator(".plot-chain").waitFor();
    await trace.click();
    const plots = page.locator("#routes .trace-plot");
    await plots.evaluateAll(nodes => nodes.forEach(node => node.replaceChildren()));
    await page.locator("#filter").fill(" ");
    await page.locator("#filter").clear();
    assert.equal(await plots.locator(".plot-chain").count(), 0);
    await page.evaluate(() => window.dispatchEvent(new Event("beforeprint")));
    for (const routePlot of await plots.all()) assert.equal(await routePlot.locator(".plot-chain").count(), 1);
    assert.equal(await trace.getAttribute("aria-expanded"), "false", "printing draws plots without expanding the trace");
  });

  for (const viewport of [{ width: 1280, height: 900 }, { width: 390, height: 844 }]) {
    await flow(`Scheduled work flags exit 78, missing program and missing PATH at ${viewport.width}x${viewport.height}`, async page => {
      await signIn(page, token);
      await page.locator("#services-tab").click();
      await page.locator("#scheduled-view").click();
      await page.locator("#scheduled .definition-record").first().waitFor();

      const cases = [
        ["synthetic.exit78", "Failed (exit 78)", "bad", /Exited with code 78 \(configuration or missing program\)/, /78 \(EX_CONFIG: configuration error, missing program or bad permissions\)/],
        ["synthetic.missing-program", "Broken: missing program", "bad", /Declared program file does not exist/, /definition-program-missing: The declared program file does not exist/],
        ["synthetic.missing-path", "Warning: missing PATH", "attention", /Declared PATH has missing folder\(s\)/, /definition-path-missing: Declared PATH has missing folder\(s\)/]
      ];
      for (const [label, badge, tone, captionPattern, evidencePattern] of cases) {
        const row = page.locator("#scheduled .definition-record").filter({ hasText: label });
        await row.waitFor();
        const pill = row.locator(".record-badges .state-label").first();
        assert.equal(await pill.textContent(), badge, `${label} badge`);
        assert.equal(await pill.getAttribute("data-tone"), tone, `${label} tone`);
        assert.match(await row.locator(".record-caption").last().textContent(), captionPattern, `${label} caption`);

        await row.locator(".evidence-button").click();
        const drawer = page.locator("#evidence[open]");
        await drawer.waitFor();
        assert.match(await drawer.textContent(), evidencePattern, `${label} evidence`);
        await drawer.locator("#close-evidence").click();
        await drawer.waitFor({ state: "hidden" });
      }
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1), true, "no horizontal overflow on Scheduled work");
    }, viewport);
  }

  await flow("Evidence copy, names, process settings and Saved Names", async page => {
    await signIn(page, token);
    await page.locator("#services-tab").click();
    await page.locator("#forwards-view").click();
    let drawer = await openEvidence(page, "routes");
    await drawer.locator("#copy-evidence").click();
    await drawer.getByText("Copied", { exact: true }).waitFor();
    assert.match(await page.evaluate(() => navigator.clipboard.readText()), /fixture\.example/);
    await drawer.getByLabel("Friendly name").fill(editName);
    await drawer.getByRole("button", { name: "Save name", exact: true }).click();
    await drawer.getByRole("button", { name: "Remove name", exact: true }).waitFor();
    await drawer.locator("#close-evidence").click();
    await page.locator("#routes").getByText(editName, { exact: true }).waitFor();

    await page.locator("#processes-view").click();
    drawer = await openEvidence(page, "processes");
    await drawer.getByLabel("Friendly name").fill(programName);
    await drawer.getByLabel("Note", { exact: true }).fill("Authored browser fixture note");
    await drawer.getByRole("button", { name: "Save", exact: true }).click();
    await drawer.getByRole("button", { name: "Remove", exact: true }).waitFor();
    await drawer.locator("#close-evidence").click();
    await page.locator("#processes").getByText(programName, { exact: true }).waitFor();

    await page.locator("#names-open").click();
    const manager = page.locator("#names-manager[open]");
    await manager.getByText(editName, { exact: true }).waitFor();
    await manager.getByText(/Authored browser fixture note/).waitFor();
    const row = manager.locator("li").filter({ hasText: editName });
    await row.getByRole("button", { name: `Rename ${editName}`, exact: true }).click();
    await manager.getByLabel("Name", { exact: true }).fill("Renamed synthetic forward");
    await manager.getByRole("button", { name: "Save name", exact: true }).click();
    await manager.getByText("Renamed synthetic forward", { exact: true }).waitFor();
    await page.keyboard.press("Escape");
    await manager.waitFor({ state: "hidden" });
    assert.equal(await page.evaluate(() => document.activeElement.id), "names-open");
  });

  await flow("Global Settings drawer opens from header rail and toggles Services sources quietly", async (page) => {
    await signIn(page, token);
    // Open Global Settings from the landing area (Work).
    await page.locator("#settings-open").click();
    const drawer = page.locator("#global-settings[open]");
    await drawer.waitFor();
    await page.waitForFunction(() => !document.getElementById("settings-source-ddev").disabled);
    assert.match(await drawer.locator("#server-build").textContent(), /^\d+\.\d+\.\d+/, "the version is under About AID");
    assert.equal(await page.locator("header #server-build").count(), 0, "and no longer in the header");
    // Disable DDEV and Tailscale and select Colima.
    await drawer.locator("#settings-source-ddev").uncheck();
    await drawer.locator("#settings-source-tailscale").uncheck();
    await drawer.locator("#settings-container-runtime").selectOption("colima");
    await drawer.locator("#settings-save").click();
    await drawer.locator("#settings-status").getByText("Services settings saved.", { exact: true }).waitFor();
    await page.keyboard.press("Escape");
    await drawer.waitFor({ state: "hidden" });
    assert.equal(await page.evaluate(() => document.activeElement.id), "settings-open");

    // Switch to Services and verify DDEV and Tailscale are quietly disabled with neutral tone.
    await page.locator("#services-tab").click();
    await page.locator("#project-message").getByText(/DDEV: Disabled in Settings/).waitFor();
    await page.locator("#route-message").getByText(/Tailscale: Disabled in Settings/).waitFor();
    const tones = await page.evaluate(() => {
      const cards = [...document.querySelectorAll("#source-coverage .source")];
      const byTitle = Object.fromEntries(cards.map(c => [c.querySelector("dt span")?.textContent, {
        tone: c.dataset.tone,
        avail: c.querySelector(".source-availability")?.textContent
      }]));
      return byTitle;
    });
    assert.equal(tones.DDEV?.tone, "off");
    assert.equal(tones.DDEV?.avail, "Disabled");
    assert.equal(tones.Tailscale?.tone, "off");
    assert.equal(tones.Tailscale?.avail, "Disabled");

    // Re-open Settings from Services and reset back to defaults so subsequent flows stay clean.
    await page.locator("#settings-open").click();
    await drawer.waitFor();
    await page.waitForFunction(() => !document.getElementById("settings-reset").disabled);
    await drawer.locator("#settings-reset").click();
    await drawer.locator("#settings-save").click();
    await drawer.locator("#settings-status").getByText("Services settings saved.", { exact: true }).waitFor();
    await drawer.locator("#close-settings").click();
    await drawer.waitFor({ state: "hidden" });
  });

  await flow("Command Palette keyboard navigation, jumps and modal guards", async (page, context) => {
    await signIn(page, token);
    const palette = page.locator("#palette[open]");
    const search = palette.getByRole("combobox");
    await page.keyboard.press("Meta+k");
    await search.waitFor();
    const initial = await search.getAttribute("aria-activedescendant");
    assert.ok(initial);
    await page.keyboard.press("ArrowDown");
    assert.notEqual(await search.getAttribute("aria-activedescendant"), initial);
    await page.keyboard.press("ArrowUp");
    assert.equal(await search.getAttribute("aria-activedescendant"), initial);
    await search.fill("Processes");
    await palette.getByRole("option", { name: "Go to Processes" }).waitFor();
    await page.keyboard.press("Enter");
    await palette.waitFor({ state: "hidden" });
    assert.equal(await page.locator("#processes-view").getAttribute("aria-current"), "page");
    assert.equal(await page.evaluate(() => document.activeElement.id), "processes-heading");

    const drawer = await openEvidence(page, "processes");
    await drawer.locator(".evidence-content-title").evaluate(title => {
      const selection = window.getSelection();
      selection.selectAllChildren(title);
    });
    await page.keyboard.press("Meta+k");
    assert.equal(await palette.count(), 0, "selected text blocks the single-key chord");
    await page.evaluate(() => window.getSelection().removeAllRanges());
    await drawer.locator("#close-evidence").focus();
    await page.keyboard.press("Meta+k");
    await search.waitFor();
    assert.equal(await drawer.count(), 0, "opening the palette dismisses the idle Evidence drawer");
    assert.equal(await page.locator("dialog[open]").count(), 1);
    await search.fill("Artifacts");
    await palette.getByRole("option", { name: "Go to Artifacts" }).waitFor();
    await page.keyboard.press("Enter");
    await palette.waitFor({ state: "hidden" });
    assert.equal(await page.locator("#artifacts-tab").getAttribute("aria-current"), "page");
    assert.equal(await page.evaluate(() => document.activeElement.id), "artifacts-tab");

    await page.locator("#work-tab").click();
    await page.getByRole("button", { name: "Work settings", exact: true }).click();
    await page.getByRole("button", { name: "Groups", exact: true }).click();
    await page.getByRole("button", { name: "Create group", exact: true }).click();
    const dialog = page.locator(".setup-dialog[open]");
    await dialog.getByLabel("Group name").fill("Synthetic pending edit");
    const save = dialog.getByRole("button", { name: "Save", exact: true });
    const namespaceWrite = "**/api/v1/work/organization/namespaces/create";
    const release = Promise.withResolvers();
    await context.route(namespaceWrite, async route => {
      await release.promise;
      await route.fulfill({ status: 400, json: { error: "label-invalid" } });
    });
    try {
      await Promise.all([page.waitForRequest(namespaceWrite), save.click()]);
      await page.keyboard.press("Meta+k");
      assert.equal(await palette.count(), 0, "the shortcut is guarded during a pending modal save");
      assert.equal(await dialog.count(), 1);
      assert.equal(await dialog.getByLabel("Group name").inputValue(), "Synthetic pending edit");
    } finally {
      release.resolve();
    }
    await dialog.getByRole("button", { name: "Cancel" }).click();
  });

  await flow("Artifact scopes, search, copy and scan state", async (page, context) => {
    await signIn(page, token);
    await page.locator("#artifacts-tab").click();
    const rows = page.locator(".artifact-row");
    await rows.first().waitFor();
    const scopes = page.getByRole("group", { name: "Show bundles" });
    assert.equal(await scopes.getByRole("button", { name: /^Needs review/ }).getAttribute("aria-pressed"), "true");
    assert.equal(await rows.count(), 2);
    const scan = page.getByRole("button", { name: "Scan folders" });
    assert.equal(await scan.isDisabled(), true, "the real fixture cannot invoke a scanner");
    await page.getByRole("button", { name: /^Partial scan:/ }).click();
    await page.locator("#artifact-coverage").getByText(/^The totals include only files AID could see/).waitFor();
    await scopes.getByRole("button", { name: /^Protected/ }).click();
    assert.equal(await rows.count(), 1);
    assert.match(await rows.first().textContent(), /owner-managed-session/);
    await scopes.getByRole("button", { name: /^Keep & archive/ }).click();
    assert.equal(await rows.count(), 1);
    assert.match(await rows.first().textContent(), /release-/);
    await scopes.getByRole("button", { name: /^Trash queue/ }).click();
    assert.equal(await rows.count(), 0);
    await scopes.getByRole("button", { name: /^All / }).click();
    assert.equal(await rows.count(), 4);
    const search = page.getByRole("searchbox", { name: "Search artifact bundles" });
    await search.fill("absent synthetic name");
    assert.equal(await rows.count(), 0);
    await page.getByText(/No bundles match/).waitFor();
    await search.fill("sql-investigation");
    assert.equal(await rows.count(), 1);
    await rows.first().click();
    const id = await rows.first().getAttribute("data-bundle-id");
    await page.getByRole("button", { name: "Copy bundle ID" }).click();
    await page.locator(".artifact-copy-status").getByText("Copied", { exact: true }).waitFor();
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), id);

    // The real server disables scanning in fixture mode. Exercise the UI
    // transitions using its inventory and a synthetic scan response.
    const route = "**/api/v1/artifacts";
    let scanState = { state: "idle", startedAt: null, finishedAt: null, error: null };
    const requests = [];
    const started = new Date().toISOString();
    const response = await context.request.get(`${base}/api/v1/artifacts`, { headers: { Authorization: `Bearer ${token}` } });
    assert.equal(response.status(), 200);
    const inventory = await response.json();
    const reply = route => route.fulfill({ json: { ...inventory, canScan: true, scan: scanState } });
    await context.route(route, reply);
    await context.route(`${route}/scan`, async route => {
      requests.push(route.request());
      scanState = { ...scanState, state: "running", startedAt: started };
      await reply(route);
    });
    const refresh = page.getByRole("button", { name: "Refresh results" });
    await refresh.click();
    await scan.click();
    await page.getByText(/Scanning your folders/).waitFor();
    assert.equal(await scan.getAttribute("aria-disabled"), "true");
    assert.equal(await rows.count(), 1, "the filtered inventory stays visible");
    scanState = { ...scanState, state: "failed", finishedAt: started, error: "scan-timeout" };
    await refresh.click();
    await page.getByText(/The scanner reached its time limit/).waitFor();
    assert.equal(await rows.count(), 1);
    assert.equal(requests.length, 1);
    assert.equal(requests[0].method(), "POST");
    assert.deepEqual(requests[0].postDataJSON(), {});
  });

  await flow("Command Palette Work entries appear first, open details, copy commands, never invoke local servers and clear on logout", async page => {
    const localPosts = [];
    page.on("request", request => {
      if (request.method() === "POST" && new URL(request.url()).pathname === "/api/v1/work/local") localPosts.push(request.url());
    });
    await signIn(page, token);
    // Wait for the authenticated Work catalogue to load before searching from another area.
    await page.locator("#work-view .dir-groups button").filter({ hasText: "All" }).click();
    await page.locator("#work-view .dir-rows [data-entry-id]").first().waitFor();
    await page.locator("#services-tab").click();
    await page.locator("#routes .trace-route").first().waitFor();

    const palette = page.locator("#palette[open]");
    const search = palette.getByRole("combobox");
    await page.keyboard.press("Meta+k");
    await search.waitFor();
    await search.fill("a");
    // Wait for both Work and Services matches to render and verify Work is listed first among record groups.
    await palette.locator(".palette-group").filter({ hasText: /^Work$/ }).waitFor();
    const groups = await palette.locator(".palette-group").allTextContents();
    const workIndex = groups.indexOf("Work");
    assert.ok(workIndex >= 0, `Work group present: ${JSON.stringify(groups)}`);
    const serviceGroupIndex = groups.findIndex(label => ["DDEV projects", "Forwards", "Processes", "Containers", "Scheduled work"].includes(label));
    assert.ok(serviceGroupIndex >= 0, `Services group present alongside Work: ${JSON.stringify(groups)}`);
    assert.ok(workIndex < serviceGroupIndex, `Work appears before Services: ${JSON.stringify(groups)}`);

    // Search for a Work entry with a declared command ("Type check" in the synthetic fixture).
    await search.fill("Type check");
    const workOption = palette.getByRole("option").filter({ hasText: "Type check" }).first();
    await workOption.waitFor();
    await workOption.click();
    // Verbs stage: only read-only open and copy verbs are offered, never start or stop.
    const verbs = await palette.getByRole("option").allTextContents();
    assert.ok(verbs.some(v => v.includes("Open in Work")), `Open in Work verb present: ${JSON.stringify(verbs)}`);
    assert.ok(verbs.some(v => v.includes("Copy command")), `Copy command verb present: ${JSON.stringify(verbs)}`);
    assert.ok(verbs.every(v => !/\b(start|stop|restart)\b/i.test(v)), `No start/stop verb in palette: ${JSON.stringify(verbs)}`);

    // Choosing Copy command copies the declared command without starting or stopping anything.
    await palette.getByRole("option", { name: /^Copy command/ }).click();
    await palette.waitFor({ state: "hidden" });
    const copied = await page.evaluate(() => navigator.clipboard.readText());
    assert.ok(copied.trim().length > 0, `clipboard contains declared command: ${JSON.stringify(copied)}`);

    // Choosing Open in Work from Services switches to Work and opens the details dialog.
    await page.keyboard.press("Meta+k");
    await search.waitFor();
    await search.fill("Type check");
    await palette.getByRole("option").filter({ hasText: "Type check" }).first().click();
    await palette.getByRole("option", { name: /^Open in Work/ }).click();
    await palette.waitFor({ state: "hidden" });
    assert.equal(await page.locator("#work-tab").getAttribute("aria-current"), "page");
    const detail = page.locator("#work-view .dir-dialog[open]");
    await detail.waitFor();
    assert.equal(await detail.locator("h2").textContent(), "Type check");
    await detail.locator("[aria-label='Close details']").click();
    assert.equal(localPosts.length, 0, "Command Palette never starts or stops local servers");

    // Jumping via palette when a Work search excludes the target AND Work settings is open
    // cleanly closes Work settings (both visually and logically) and opens the entry's details.
    await page.locator("#work-view .dir-find input").fill("zz-no-match-query");
    await page.getByRole("button", { name: "Work settings", exact: true }).click();
    const settingsBtn = page.getByRole("button", { name: "Work settings", exact: true });
    await page.locator("#work-view .setup-sheet:not([hidden])").waitFor();
    assert.equal(await settingsBtn.getAttribute("aria-expanded"), "true");
    await page.keyboard.press("Meta+k");
    await search.waitFor();
    await search.fill("Type check");
    await palette.getByRole("option").filter({ hasText: "Type check" }).first().click();
    await palette.getByRole("option", { name: /^Open in Work/ }).click();
    await palette.waitFor({ state: "hidden" });
    await detail.waitFor();
    assert.equal(await detail.locator("h2").textContent(), "Type check");
    assert.equal(await settingsBtn.getAttribute("aria-expanded"), "false", "Work settings logically closed");
    assert.equal(await page.locator("#work-view .setup-sheet:not([hidden])").count(), 0, "Work settings panel hidden");
    await detail.locator("[aria-label='Close details']").click();
    assert.equal(await page.locator("#work-view .setup-sheet:not([hidden])").count(), 0, "Work settings stays closed after details close");
    await page.locator("#work-view .dir-find input").fill("");
    assert.equal(localPosts.length, 0, "Command Palette never starts or stops local servers");

    // Clearing the saved browser copy removes Work entries from the palette immediately.
    await page.locator("#work-view .work-clear").click();
    await page.locator("#work-view .dir-empty h2").waitFor();
    await page.keyboard.press("Meta+k");
    await search.waitFor();
    await search.fill("Type check");
    assert.equal(await palette.locator(".palette-group").filter({ hasText: /^Work$/ }).count(), 0, "Work entries vanish after clearing saved copy");
    await page.keyboard.press("Escape");
    await palette.waitFor({ state: "hidden" });

    // Logging out keeps palette inaccessible and reveals no Work entries.
    await page.locator("#logout").click();
    await page.locator("#login").waitFor();
    await page.keyboard.press("Meta+k");
    assert.equal(await palette.count(), 0, "palette remains guarded after logout");
    assert.equal(localPosts.length, 0, "no local server actions occurred");
  });

  await flow("Services restores focus when a poll removes a focused process row while palette is closed", async page => {
    let dropFirstProcess = false;
    let droppedId = null;
    await page.route("**/api/v1/snapshot", async route => {
      const response = await route.fetch();
      const body = await response.json();
      if (dropFirstProcess && Array.isArray(body.processes) && body.processes.length > 0) {
        if (!droppedId) droppedId = body.processes[0].id;
        body.processes = body.processes.filter(p => p.id !== droppedId);
        if (Array.isArray(body.listeners)) {
          body.listeners = body.listeners.filter(l => l.processId !== droppedId);
        }
        body.generatedAt = new Date(Date.now() + 60000).toISOString();
      }
      await route.fulfill({ response, body: JSON.stringify(body) });
    });
    await signIn(page, token);
    await page.locator("#services-tab").click();
    await page.locator("#processes-view").click();
    const firstBtn = page.locator("#processes .evidence-button:visible").first();
    await firstBtn.waitFor();
    await firstBtn.focus();
    const beforeCount = await page.locator("#processes .record").count();
    assert.ok(beforeCount > 0, "at least one process row present");
    assert.equal(await page.locator("#palette[open]").count(), 0, "palette is closed");

    dropFirstProcess = true;
    await page.waitForFunction(expected => document.querySelectorAll("#processes .record").length < expected, beforeCount, { timeout: 10000 });
    const activeTag = await page.evaluate(() => ({ tag: document.activeElement?.tagName ?? "", id: document.activeElement?.id ?? "", inDashboard: Boolean(document.querySelector("#dashboard")?.contains(document.activeElement)) }));
    assert.notEqual(activeTag.tag, "BODY", `focus must not fall to document.body after poll removes focused process row: ${JSON.stringify(activeTag)}`);
    assert.ok(activeTag.inDashboard, `focus stayed inside Services dashboard: ${JSON.stringify(activeTag)}`);
  });

  for (const viewport of [{ width: 1280, height: 900 }, { width: 390, height: 844 }]) {
    await flow(`Modal geometry at ${viewport.width}x${viewport.height}`, async page => {
      await signIn(page, token);
      await page.locator("#work-view .dir-groups button").filter({ hasText: "All" }).click();
      await page.locator("#work-view .dir-find input").fill("Type check");
      await page.locator("#work-view .dir-find input").press("Shift+Enter");
      await checkGeometry(page, ".dir-dialog", ["button[aria-label='Close details']"]);
      await page.locator(".dir-dialog [aria-label='Close details']").click();

      await page.getByRole("button", { name: "Work settings", exact: true }).click();
      await page.getByRole("button", { name: "Groups", exact: true }).click();
      await page.getByRole("button", { name: "Create group", exact: true }).click();
      await checkGeometry(page, ".setup-dialog", ["input", "button[type=submit]", "button:has-text('Cancel')"]);
      await page.locator(".setup-dialog").getByRole("button", { name: "Cancel" }).click();

      await page.locator("#services-tab").click();
      for (const [viewId, sectionId, inputId] of [
        ["processes", "processes", "#process-friendly-name"],
        ["forwards", "routes", "#route-friendly-name"],
        ["scheduled", "scheduled", "#scheduled-friendly-name"],
      ]) {
        await page.locator(`#${viewId}-view`).click();
        const drawer = await openEvidence(page, sectionId);
        await checkGeometry(page, "#evidence", ["#copy-evidence", "#close-evidence", inputId, "form button[type=submit]"]);
        await drawer.locator("#close-evidence").click();
      }

      await page.locator("#artifacts-tab").click();
      await page.locator(".artifact-configure-roots").waitFor();
      await page.locator(".artifact-configure-roots").click();
      await checkGeometry(page, "#global-settings", [
        "#close-settings",
        "#settings-artifacts-root-path",
        "#settings-artifacts-root-add",
        "#settings-artifacts-exclude-input",
        "#settings-artifacts-exclude-add"
      ]);
      await page.locator("#close-settings").click();
      await page.locator("#global-settings[open]").waitFor({ state: "hidden" });

      await page.keyboard.press("Meta+k");
      await checkGeometry(page, "#palette", ["#palette-input", "[role=option][aria-selected=true]"]);
      await page.keyboard.press("Escape");
      await page.locator("#palette[open]").waitFor({ state: "hidden" });
    }, viewport);
  }

  await flow("Global Settings configures Artifacts scan roots, exclusions, and harness presets", async page => {
    await signIn(page, token);
    await page.locator("#artifacts-tab").click();
    await page.locator(".artifact-configure-roots").click();
    const drawer = page.locator("#global-settings[open]");
    await drawer.waitFor();

    // Wait for initial config to populate roots list.
    await drawer.locator("#settings-artifacts-roots .settings-root-row").first().waitFor();

    // Add a ~/code scan root and an exclusion, and uncheck one harness preset.
    await drawer.locator("#settings-artifacts-root-path").fill("~/code");
    await drawer.locator("#settings-artifacts-root-mode").selectOption("discover");
    await drawer.locator("#settings-artifacts-root-add").click();
    await drawer.locator("#settings-artifacts-roots").getByText("~/code").waitFor();

    await drawer.locator("#settings-artifacts-exclude-input").fill("*.bak");
    await drawer.locator("#settings-artifacts-exclude-add").click();
    await drawer.locator("#settings-artifacts-excludes").getByText("*.bak").waitFor();

    await drawer.locator("#settings-harness-cursor").uncheck();
    await drawer.locator("#settings-artifacts-save").click();
    await drawer.locator("#settings-artifacts-status").getByText("Artifacts settings saved.").waitFor();

    // Close and reopen Settings to verify changes persisted in the running session.
    await drawer.locator("#close-settings").click();
    await drawer.waitFor({ state: "hidden" });

    await page.locator("#settings-open").click();
    await drawer.waitFor();
    await drawer.locator("#settings-artifacts-roots").getByText("/Users/demo/code").waitFor();
    await drawer.locator("#settings-artifacts-excludes").getByText("*.bak").waitFor();
    assert.equal(await drawer.locator("#settings-harness-cursor").isChecked(), false);
    assert.equal(await drawer.locator("#settings-harness-claude").isChecked(), true);

    // Signing out must clear rendered private roots/exclusions from the Settings DOM.
    await drawer.locator("#close-settings").click();
    await drawer.waitFor({ state: "hidden" });
    await page.locator("#logout").click();
    await page.locator("#login").waitFor();
    assert.equal(await page.locator("#settings-artifacts-roots .settings-root-row").count(), 0);
    assert.equal(await page.locator("#settings-artifacts-excludes .settings-chip").count(), 0);
  });

  await flow("First scan save replaces a stale inventory read before returning keyboard focus", async page => {
    const inventory = "**/api/v1/artifacts";
    const stale = Promise.withResolvers(), fresh = Promise.withResolvers();
    let hold = Promise.resolve();
    let blocker = "config-missing";
    await page.route(inventory, async route => {
      const json = { schema: "aid.artifacts/v1", status: "missing", inventory: null, reason: null,
        canScan: false, scanBlocker: blocker, scan: { state: "idle" } };
      await hold;
      await route.fulfill({ json });
    });
    await signIn(page, token);
    await page.locator("#artifacts-tab").click();
    await page.getByRole("button", { name: "Review scan folders" }).click();
    const drawer = page.locator("#global-settings[open]");
    await drawer.locator("#settings-harness-cursor").click();
    try {
      hold = stale.promise;
      await Promise.all([page.waitForRequest(inventory), page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")))]);
      hold = fresh.promise;
      blocker = "git-unavailable";
      await Promise.all([page.waitForRequest(inventory), drawer.locator("#settings-artifacts-save").click()]);
      assert.ok(await drawer.isVisible(), "the saved settings stay open until scan readiness is known");
    } finally {
      stale.resolve();
      fresh.resolve();
    }
    await drawer.waitFor({ state: "hidden" });
    await page.getByText(/The scanner needs Git/).waitFor();
    assert.ok(await page.getByRole("button", { name: "Scan folders" }).isDisabled());
    assert.equal(await page.evaluate(() => document.activeElement.id), "settings-open");
  });
}
