// Playwright browser verification for Plan 032-04 (Artifacts visual triage desk
// UI and Work integration) across desktop (1280x900) and mobile (390x844),
// light and dark appearances, with strict CSP and blob-URL revocation checks.
import assert from "node:assert/strict";

async function signIn(page, token) {
  await page.locator("#token").fill(token);
  await page.locator("#login-button").click();
  await page.locator("#workspace-switch").waitFor();
}

function makeRichInventory() {
  const now = Date.now();
  const daysAgo = d => new Date(now - d * 86400000).toISOString();
  const daysAhead = d => new Date(now + d * 86400000).toISOString();
  const staleScanAt = daysAgo(35);
  return {
    schema: "aid.artifacts/v1",
    status: "ok",
    reason: null,
    canScan: true,
    scan: { state: "idle", startedAt: null, finishedAt: null, error: null },
    inventory: {
      schema: "agent-artifacts.inventory/v2",
      state_dir: "/synthetic/private/agent-artifacts",
      scan: {
        started_at: staleScanAt,
        completed_at: staleScanAt,
        duration_seconds: 0.5,
        complete: true,
        roots: [{ path: "/synthetic/projects/demo", mode: "discover", max_depth: 8, status: "complete", files: 12, errors: [], excluded_count: 0 }],
        warnings: []
      },
      totals: { files: 12, bytes: 1024 * 1024 * 3, bundles: 6, protected_bundles: 1 },
      bundles: [
        {
          id: "aa-0000000000000001",
          path: "/synthetic/projects/demo/artifacts/screenshot-round",
          project: "/synthetic/projects/demo",
          kind: "directory",
          files: 3,
          bytes: 512 * 1024,
          newest_mtime: daysAgo(2),
          types: { png: 3 },
          git: { tracked: 0, ignored: 0, untracked: 3, not_repo: 0, unknown: 0 },
          protected: false,
          protection_reasons: [],
          complete: true,
          metadata_digest: "1".repeat(64),
          members: [
            { relative_path: "shot-01.png", type: "png", size: 2048 },
            { relative_path: "shot-02.png", type: "png", size: 2048 },
            { relative_path: "shot-03.png", type: "png", size: 2048 }
          ],
          members_total: 3,
          signals: {
            category: "screenshots",
            git_summary: "all-untracked",
            age_days: 2,
            suggested_lifespan: "ephemeral",
            suggestion_reasons: ["3 untracked PNG files"]
          },
          assessment: null,
          decision: null,
          review_state: "new",
          lifecycle_state: "needs_review"
        },
        {
          id: "aa-0000000000000002",
          path: "/synthetic/projects/demo/artifacts/verify-script",
          project: "/synthetic/projects/demo",
          kind: "directory",
          files: 2,
          bytes: 256 * 1024,
          newest_mtime: daysAgo(12),
          types: { sql: 1, bin: 1 },
          git: { tracked: 0, ignored: 0, untracked: 2, not_repo: 0, unknown: 0 },
          protected: false,
          protection_reasons: [],
          complete: true,
          metadata_digest: "2".repeat(64),
          members: [
            { relative_path: "check.sql", type: "sql", size: 512 },
            { relative_path: "dump.bin", type: "bin", size: 1024 }
          ],
          members_total: 2,
          signals: {
            category: "scripts",
            git_summary: "all-untracked",
            age_days: 12,
            suggested_lifespan: "review",
            suggestion_reasons: ["untracked SQL script"]
          },
          assessment: null,
          decision: null,
          review_state: "new",
          lifecycle_state: "needs_review"
        },
        {
          id: "aa-0000000000000003",
          path: "/synthetic/projects/demo/artifacts/owner-managed-session",
          project: "/synthetic/projects/demo",
          kind: "protected",
          files: 2,
          bytes: 256 * 1024,
          newest_mtime: daysAgo(1),
          types: { png: 2 },
          git: { tracked: 0, ignored: 2, untracked: 0, not_repo: 0, unknown: 0 },
          protected: true,
          protection_reasons: ["owner-managed application storage"],
          complete: true,
          metadata_digest: "3".repeat(64),
          members: [{ relative_path: "session.png", type: "png", size: 1024 }],
          members_total: 1,
          signals: { category: "screenshots", git_summary: "all-ignored", age_days: 1, suggested_lifespan: "protected", suggestion_reasons: ["protected bundle"] },
          assessment: null,
          decision: null,
          review_state: "protected",
          lifecycle_state: "protected"
        },
        {
          id: "aa-0000000000000004",
          path: "/synthetic/projects/other/artifacts/task-pr-check",
          project: "/synthetic/projects/other",
          kind: "directory",
          files: 2,
          bytes: 512 * 1024,
          newest_mtime: daysAgo(4),
          types: { zip: 2 },
          git: { tracked: 0, ignored: 0, untracked: 2, not_repo: 0, unknown: 0 },
          protected: false,
          protection_reasons: [],
          complete: true,
          metadata_digest: "4".repeat(64),
          members: [{ relative_path: "trace.zip", type: "zip", size: 4096 }],
          members_total: 1,
          signals: { category: "playwright", git_summary: "all-untracked", age_days: 4, suggested_lifespan: "task", suggestion_reasons: ["Playwright trace"] },
          provenance: { source: "manifest", declared_lifespan: "task", purpose: "PR #24 Playwright verification traces", branch: "feat/plan-032-06", ttl_hours: 168 },
          branch_status: "open",
          branch_status_reason: "Linked branch feat/plan-032-06 is still open",
          assessment: null,
          decision: { choice: "task", reason: "Active PR check", date: daysAgo(1), digest: "4".repeat(64), expires_at: daysAhead(1), branch: { repo: "/synthetic/projects/other", branch_name: "feat/plan-032-06", head_oid: "a".repeat(40) } },
          review_state: "decided",
          lifecycle_state: "expiring_soon"
        },
        {
          id: "aa-0000000000000005",
          path: "/private/tmp/verify-old-shots",
          project: null,
          kind: "directory",
          files: 2,
          bytes: 1024 * 1024,
          newest_mtime: daysAgo(40),
          types: { png: 2 },
          git: { tracked: 0, ignored: 0, untracked: 0, not_repo: 2, unknown: 0 },
          protected: false,
          protection_reasons: [],
          complete: true,
          metadata_digest: "5".repeat(64),
          members: [{ relative_path: "old.png", type: "png", size: 2048 }],
          members_total: 1,
          signals: { category: "screenshots", git_summary: "outside-repo", age_days: 40, suggested_lifespan: "ephemeral", suggestion_reasons: ["40d old tmp shots"] },
          assessment: null,
          decision: { choice: "ephemeral", reason: "Old tmp screenshots", date: daysAgo(2), digest: "5".repeat(64) },
          review_state: "decided",
          lifecycle_state: "purge_ready"
        },
        {
          id: "aa-0000000000000006",
          path: "/synthetic/home/.agent-runtime/runs/keep-baseline",
          project: null,
          kind: "directory",
          files: 1,
          bytes: 512 * 1024,
          newest_mtime: daysAgo(5),
          types: { md: 1 },
          git: { tracked: 0, ignored: 0, untracked: 0, not_repo: 1, unknown: 0 },
          protected: false,
          protection_reasons: [],
          complete: true,
          metadata_digest: "6".repeat(64),
          members: [{ relative_path: "notes.md", type: "md", size: 512 }],
          members_total: 1,
          signals: { category: "runtime-logs", git_summary: "outside-repo", age_days: 5, suggested_lifespan: "review", suggestion_reasons: [] },
          assessment: null,
          decision: { choice: "keep", reason: "Baseline notes", date: daysAgo(1), digest: "6".repeat(64) },
          review_state: "decided",
          lifecycle_state: "kept"
        }
      ],
      harness_rollups: [
        {
          id: "hr-0000000000000001",
          harness: "t3",
          bucket: "worktrees",
          path: "/synthetic/home/.t3/worktrees",
          protected: true,
          files: 42,
          bytes: 64 * 1024 * 1024,
          age_buckets: {
            under_7d: { files: 12, bytes: 16 * 1024 * 1024 },
            days_7_30: { files: 20, bytes: 32 * 1024 * 1024 },
            over_30d: { files: 10, bytes: 16 * 1024 * 1024 }
          },
          top_dirs: [
            {
              name: "demo/t3-orphaned-wt",
              path: "/synthetic/home/.t3/worktrees/demo/t3-orphaned-wt",
              files: 30,
              bytes: 48 * 1024 * 1024,
              worktree_status: "orphaned"
            }
          ],
          worktrees: {
            registered: 1,
            orphaned: 1,
            unknown: 0,
            orphaned_bytes: 48 * 1024 * 1024
          },
          complete: true,
          warnings: []
        }
      ]
    }
  };
}

export async function artifactsTriageChecks(t, browser, { base, token }) {
  async function withPage(subtest, { viewport = { width: 1280, height: 900 }, colorScheme = "light" } = {}) {
    const context = await browser.newContext({
      viewport,
      colorScheme,
      reducedMotion: "reduce",
      permissions: ["clipboard-read", "clipboard-write"]
    });
    subtest.after(() => context.close());
    const cspViolations = [];
    await context.addInitScript(() => {
      const live = new Set();
      const origCreate = URL.createObjectURL.bind(URL);
      const origRevoke = URL.revokeObjectURL.bind(URL);
      URL.createObjectURL = blob => { const u = origCreate(blob); live.add(u); return u; };
      URL.revokeObjectURL = url => { live.delete(url); origRevoke(url); };
      window.__liveBlobs = live;
      document.addEventListener("securitypolicyviolation", ev => window.__reportCsp?.(`${ev.violatedDirective} ${ev.blockedURI}`));
    });
    await context.exposeFunction("__reportCsp", msg => cspViolations.push(msg));
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    const errors = [];
    page.on("pageerror", err => errors.push(err.message));
    await page.goto(base);
    return { context, page, errors, cspViolations };
  }

  await t.test("Real fixture previews: thumbnails, lightbox navigation/Escape focus return, text snippet, and strict blob revocation", async subtest => {
    const { page, errors, cspViolations } = await withPage(subtest, { viewport: { width: 1280, height: 900 }, colorScheme: "dark" });
    await signIn(page, token);
    await page.locator("#artifacts-tab").click();
    await page.locator(".artifact-row").first().waitFor();

    // Fixture mode refuses POST /api/v1/artifacts/decide with 503 decisions-unavailable (never weakened).
    await page.locator(".artifact-row").filter({ hasText: "screenshot-round" }).click();
    await page.locator(".artifact-contact-sheet .artifact-thumb-img:visible").first().waitFor();
    const thumbBlobsBefore = await page.evaluate(() => window.__liveBlobs.size);
    assert.ok(thumbBlobsBefore > 0, "authenticated blob thumbnails minted");

    // Click first thumbnail -> opens modal lightbox with mode=image
    const firstThumb = page.locator(".artifact-thumb-card").first();
    await firstThumb.click();
    const lightbox = page.locator("dialog.artifact-lightbox[open]");
    await lightbox.waitFor();
    await lightbox.locator(".artifact-lightbox-img:visible").waitFor();
    const firstMeta = await lightbox.locator(".artifact-lightbox-meta").textContent();
    assert.match(firstMeta, /^1 of /);

    // ArrowRight moves to next image, Escape closes and returns focus to clicked thumbnail
    await page.keyboard.press("ArrowRight");
    await page.waitForFunction(() => /^2 of /.test(document.querySelector(".artifact-lightbox-meta")?.textContent || ""));
    await page.keyboard.press("Escape");
    await lightbox.waitFor({ state: "hidden" });
    const focusedOnThumb = await page.evaluate(() => document.activeElement?.classList.contains("artifact-thumb-card"));
    assert.equal(focusedOnThumb, true, "Escape returns focus to clicked thumbnail");

    // Clicking Ephemeral in fixture mode shows explicit 503 refusal message (fixture mode never silently succeeds).
    await page.locator(".artifact-decide-btn[data-decide-choice='ephemeral']").click();
    await page.locator(".artifact-decide-error").waitFor();
    assert.match(await page.locator(".artifact-decide-error").textContent(), /cannot be saved here/);

    // Switch to SQL bundle -> previous blob thumbnails are revoked and text snippet renders via textContent
    await page.locator(".artifact-row").filter({ hasText: "sql-investigation" }).click();
    assert.equal(await page.evaluate(() => window.__liveBlobs.size), 0, "switching bundles revokes all previous preview blob URLs");

    // Finding 5: Activating a member snippet toggle via Enter keeps focus on that exact toggle button!
    const previewBtn = page.locator(".artifact-snippet-toggle").first();
    await previewBtn.focus();
    await page.keyboard.press("Enter");
    const snippet = page.locator(".artifact-snippet code").first();
    await snippet.waitFor();
    assert.match(await snippet.textContent(), /SELECT id, status FROM synthetic_items/);
    const snippetToggleKeptFocus = await page.evaluate(() => document.activeElement?.classList.contains("artifact-snippet-toggle") && document.activeElement.getAttribute("aria-expanded") === "true");
    assert.equal(snippetToggleKeptFocus, true, "Enter on snippet toggle preserves focus on that toggle button");

    // Finding 1: Switch back to screenshot bundle, mint blobs, leave to Services -> revokes all blob URLs and removes revoked img srcs from DOM.
    // Then return to Artifacts on the SAME unchanged inventory -> reloads fresh valid blob URLs!
    await page.locator(".artifact-row").filter({ hasText: "screenshot-round" }).click();
    await page.locator(".artifact-contact-sheet .artifact-thumb-img:visible").first().waitFor();
    const firstVisitBlobs = await page.evaluate(() => [...window.__liveBlobs]);
    assert.ok(firstVisitBlobs.length > 0);
    await page.locator("#services-tab").click();
    assert.equal(await page.evaluate(() => window.__liveBlobs.size), 0, "area switch revokes all preview blob URLs");
    assert.equal(await page.evaluate(() => document.querySelectorAll("#artifacts-view img[src^='blob:']").length), 0, "no revoked blob URLs remain in DOM when hidden");

    // Return to Artifacts on the SAME unchanged inventory -> fresh blob URLs minted and images decode cleanly
    await page.locator("#artifacts-tab").click();
    await page.locator(".artifact-contact-sheet .artifact-thumb-img:visible").first().waitFor();
    const secondVisitBlobs = await page.evaluate(() => [...window.__liveBlobs]);
    assert.ok(secondVisitBlobs.length > 0, "returning to Artifacts on same inventory re-fetches fresh blob URLs");
    assert.equal(secondVisitBlobs.every(u => !firstVisitBlobs.includes(u)), true, "returned previews use newly minted blob URLs");
    const decodedOk = await page.evaluate(() => {
      const img = document.querySelector("#artifacts-view .artifact-thumb-img:not([hidden])");
      return Boolean(img && img.complete && img.naturalWidth > 0);
    });
    assert.equal(decodedOk, true, "re-fetched blob thumbnail renders cleanly");

    // Finding 1: Tab visibility hide revokes live blob URLs and clears DOM; restoring visibility reloads fresh blob URLs
    await page.evaluate(() => {
      Object.defineProperty(document, "hidden", { configurable: true, get: () => true });
      Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
      document.dispatchEvent(new Event("visibilitychange"));
    });
    assert.equal(await page.evaluate(() => window.__liveBlobs.size), 0, "tab hide revokes all live preview blob URLs");
    assert.equal(await page.evaluate(() => document.querySelectorAll("#artifacts-view img[src^='blob:']").length), 0, "tab hide clears blob img src from DOM");
    await page.evaluate(() => {
      Object.defineProperty(document, "hidden", { configurable: true, get: () => false });
      Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await page.locator(".artifact-contact-sheet .artifact-thumb-img:visible").first().waitFor();
    assert.ok(await page.evaluate(() => window.__liveBlobs.size) > 0, "tab restore re-fetches fresh blob URLs");

    // Logout -> revokes all blob URLs
    await page.locator("#logout").click();
    await page.locator("#login:not([hidden])").waitFor();
    assert.equal(await page.evaluate(() => window.__liveBlobs.size), 0, "logout revokes all preview blob URLs");

    assert.deepEqual(errors, []);
    assert.deepEqual(cspViolations, []);
  });

  await t.test("Scopes, By-Project grouping, filter chips, 1-click/bulk/keyboard triage and Work project jump (desktop + mobile, light + dark)", async subtest => {
    for (const [label, viewport, colorScheme] of [
      ["desktop-light", { width: 1280, height: 900 }, "light"],
      ["mobile-dark", { width: 390, height: 844 }, "dark"]
    ]) {
      await subtest.test(label, async inner => {
        const { context, page, errors, cspViolations } = await withPage(inner, { viewport, colorScheme });
        const state = makeRichInventory();
        const decideBodies = [];
        const scanBodies = [];
        let artifactGets = 0;

        await context.route("**/api/v1/work", async route => {
          const response = await route.fetch();
          const body = await response.json();
          if (body?.directory?.projects?.[0]) {
            body.directory.projects[0].repository = "/synthetic/projects/demo";
          }
          await route.fulfill({ response, body: JSON.stringify(body) });
        });
        await context.route("**/api/v1/artifacts", async route => {
          artifactGets++;
          await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(state) });
        });
        await context.route("**/api/v1/artifacts/scan", async route => {
          scanBodies.push(route.request().postDataJSON());
          await route.fulfill({ status: 202, contentType: "application/json", body: JSON.stringify(state) });
        });
        const undoById = new Map();
        await context.route("**/api/v1/artifacts/decide", async route => {
          const body = route.request().postDataJSON();
          decideBodies.push(body);
          for (const d of body.decisions || []) {
            const target = state.inventory.bundles.find(b => b.id === d.id);
            if (!target) continue;
            if (d.choice === "undo") {
              const saved = undoById.get(d.id);
              if (!saved || saved.writeId !== d.undoOf || target.decision?.write_id !== d.undoOf) {
                await route.fulfill({ status: 409, contentType: "application/json", body: JSON.stringify({ error: "undo-unavailable" }) });
                return;
              }
              Object.assign(target, saved.before);
              undoById.delete(d.id);
              continue;
            }
            const before = { review_state: target.review_state, decision: target.decision ?? null, lifecycle_state: target.lifecycle_state };
            target.review_state = "decided";
            target.decision = {
              choice: d.choice,
              reason: d.reason || "Triage decision",
              date: new Date().toISOString(),
              digest: target.metadata_digest,
              write_id: `dw-${decideBodies.length}-${d.id}`,
              ...(d.ttlDays ? { expires_at: new Date(Date.now() + d.ttlDays * 86400000).toISOString() } : {})
            };
            target.lifecycle_state = d.choice === "ephemeral" ? "purge_ready"
              : d.choice === "task" ? "active_task"
                : d.choice === "keep" ? "kept"
                  : d.choice === "preserve" ? "preserve" : "deferred";
            undoById.set(d.id, { writeId: target.decision.write_id, before });
          }
          await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(state) });
        });

        await signIn(page, token);
        // Zero background artifact reads on Work load (Plan 019 invariant).
        await page.locator("#work-view .dir-groups button").filter({ hasText: "All" }).click();
        await page.locator("#work-view [data-entry-id]").first().waitFor();
        assert.equal(artifactGets, 0, "Work load triggers zero artifact requests");
        assert.equal(await page.locator("#work-view .work-artifacts-badge").count(), 0, "no badge before inventory is loaded");

        // Switch to Artifacts
        await page.locator("#artifacts-tab").click();
        await page.locator(".artifact-row").first().waitFor();

        // Check zero horizontal overflow
        const overflow1 = await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth);
        assert.equal(overflow1, true, `${label}: no horizontal overflow on Artifacts desk`);

        // Staleness cue (> 24h old scan)
        await page.locator(".artifact-stale-age:visible").waitFor();
        assert.match(await page.locator(".artifact-stale-age").textContent(), /Scanned 5 weeks ago/);
        assert.equal(await page.locator(".artifact-scan.is-stale").count(), 1);

        // Verify all 6 scope tabs + Trash queue honest wording + Purge confirmation dialog,
        // Escape focus return, confirmed Moved to Trash receipt, and refused-item messaging.
        const purgeBodies = [];
        await context.route("**/api/v1/artifacts/purge", async route => {
          const body = route.request().postDataJSON();
          purgeBodies.push(body);
          const moved = [];
          const refused = [];
          const results = [];
          for (const target of body.targets || []) {
            const idx = state.inventory.bundles.findIndex(b => b.id === target.id);
            if (idx < 0) continue;
            const b = state.inventory.bundles[idx];
            if (purgeBodies.length === 1 && !body.overrideCooldown && b.id === "aa-0000000000000005") {
              // First call: simulate 1 refused recently-modified item to exercise refusal list + override flow.
              refused.push(b);
              results.push({
                id: b.id, path: b.path, digest: b.metadata_digest,
                files: b.files, bytes: b.bytes, outcome: "refused",
                errorCode: "recently-modified", message: "Modified within the last 5 minutes"
              });
            } else {
              moved.push(b);
              state.inventory.bundles.splice(idx, 1);
              results.push({
                id: b.id, path: b.path, digest: b.metadata_digest,
                files: b.files, bytes: b.bytes, outcome: "moved",
                destinations: [b.path.split("/").at(-1)]
              });
            }
          }
          const movedBytes = moved.reduce((sum, b) => sum + b.bytes, 0);
          const summary = moved.length === 1
            ? `Moved 1 item (${Math.round(movedBytes / (1024 * 1024))} MiB) to Trash`
            : `Moved ${moved.length} items (${movedBytes} B) to Trash`;
          const cooldownChallenge = refused.length > 0 && refused.every(() => true) ? "challenge-browser-1" : undefined;
          await route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify({
              schema: "aid.artifacts-purge-result/v1",
              batchId: `prg-browser-${purgeBodies.length}`,
              timestamp: new Date().toISOString(),
              sink: "trash",
              movedCount: moved.length,
              movedBytes,
              refusedCount: refused.length,
              summary,
              ...(cooldownChallenge ? { cooldownChallenge } : {}),
              results,
              envelope: state
            })
          });
        });

        const scopes = page.getByRole("group", { name: "Show bundles" });
        await scopes.getByRole("button", { name: /^Trash queue/ }).click();
        const purgeBanner = page.locator(".artifact-purge-banner:visible");
        await purgeBanner.waitFor();
        const bannerText = await purgeBanner.textContent();
        assert.match(bannerText, /queued for Trash/);
        assert.doesNotMatch(bannerText, /\bfreed\b|\breclaimed\b/i);

        // Open Purge confirmation dialog, verify exact path + honest recovery copy + 0 Git-tracked files verified + macOS Trash,
        // press Escape -> closes and returns focus cleanly to trigger button!
        const purgeBtn = page.locator(".artifact-purge-action");
        assert.match(await purgeBtn.textContent(), /^Move 1 item to Trash \(1 MiB\)$/);
        await purgeBtn.click();
        const purgeDialog = page.locator("dialog.artifact-purge-dialog[open]");
        await purgeDialog.waitFor();
        const dlgText = await purgeDialog.textContent();
        assert.match(dlgText, /\/private\/tmp\/verify-old-shots/);
        assert.match(dlgText, /0 Git-tracked files verified/);
        assert.match(dlgText, /You can drag moved items back from the Trash/);
        assert.doesNotMatch(dlgText, /Native Finder Undo/i);
        assert.doesNotMatch(dlgText, /\bfreed\b|\breclaimed\b/i);

        await page.keyboard.press("Escape");
        await purgeDialog.waitFor({ state: "hidden" });
        const focusReturnedToPurgeBtn = await page.evaluate(() => document.activeElement?.classList.contains("artifact-purge-action"));
        assert.equal(focusReturnedToPurgeBtn, true, "Escape closes purge dialog and returns focus to trigger button");

        // Re-open and confirm -> first response refuses item with recently-modified + cooldownChallenge and offers cooldown override!
        await purgeBtn.click();
        await purgeDialog.waitFor();
        await purgeDialog.locator(".artifact-purge-dialog-confirm").click();
        await purgeDialog.waitFor({ state: "hidden" });
        const receipt = page.locator(".artifact-purge-receipt:visible");
        await receipt.waitFor();
        const refusedReceiptText = await receipt.textContent();
        assert.match(refusedReceiptText, /Moved 0 items/);
        assert.match(refusedReceiptText, /5 minutes/);
        assert.doesNotMatch(refusedReceiptText, /\bfreed\b|\breclaimed\b/i);
        assert.equal(purgeBodies[0].confirm, true);
        assert.equal(purgeBodies[0].overrideCooldown, undefined);

        // Click explicit second-step cooldown override -> opens override dialog, confirms move with bound cooldownChallenge, shows Moved 1 item (1 MiB) to Trash!
        const overrideBtn = receipt.locator(".artifact-purge-override");
        await overrideBtn.click();
        await purgeDialog.waitFor();
        assert.match(await purgeDialog.locator(".artifact-purge-dialog-cooldown:visible").textContent(), /5 minutes/);
        await purgeDialog.locator(".artifact-purge-dialog-confirm").click();
        await purgeDialog.waitFor({ state: "hidden" });
        await page.waitForFunction(() => document.querySelector(".artifact-purge-receipt")?.textContent?.includes("Moved 1 item (1 MiB) to Trash"));
        const movedReceiptText = await receipt.textContent();
        assert.doesNotMatch(movedReceiptText, /\bfreed\b|\breclaimed\b/i);
        assert.equal(purgeBodies[1].confirm, true);
        assert.equal(purgeBodies[1].overrideCooldown, true);
        assert.equal(purgeBodies[1].cooldownChallenge, "challenge-browser-1");
        assert.equal(await page.locator(".artifact-row").count(), 0, "Trash queue refreshed immediately after move");

        // Verify file-group with >20 members (25 files, inline capped at 20) fetches
        // GET /api/v1/artifacts/bundles/{id}/members, keeps Confirm disabled until loaded,
        // renders ALL 25 exact member paths with zero hidden remainder, and handles partial move!
        const all25Members = Array.from({ length: 25 }, (_, i) => ({
          path: `/synthetic/projects/demo/shot-${String(i).padStart(2, "0")}.png`,
          relative_path: `shot-${String(i).padStart(2, "0")}.png`,
          type: "png",
          size: 4096
        }));
        const fgBundle = {
          id: "aa-0000000000000009",
          path: "/synthetic/projects/demo",
          project: "/synthetic/projects/demo",
          kind: "file-group",
          files: 25,
          bytes: 25 * 4096,
          newest_mtime: new Date(Date.now() - 10 * 86400e3).toISOString(),
          types: { png: 25 },
          git: { tracked: 0, ignored: 0, untracked: 25, not_repo: 0, unknown: 0 },
          protected: false,
          protection_reasons: [],
          complete: true,
          metadata_digest: "9".repeat(64),
          members: all25Members.slice(0, 20).map(({ relative_path, type, size }) => ({ relative_path, type, size })),
          members_total: 25,
          signals: { category: "screenshots", git_summary: "all-untracked", age_days: 10, suggested_lifespan: "ephemeral", suggestion_reasons: ["25 loose screenshots"] },
          assessment: null,
          decision: { choice: "ephemeral", reason: "Temp shots", date: new Date(Date.now() - 2 * 86400e3).toISOString(), digest: "9".repeat(64) },
          review_state: "decided",
          lifecycle_state: "purge_ready"
        };
        let releaseMembersPage1 = null;
        let membersFetchCount = 0;
        await context.route("**/api/v1/artifacts/bundles/aa-0000000000000009/members*", async route => {
          membersFetchCount++;
          const u = new URL(route.request().url());
          const offset = Number(u.searchParams.get("offset") || "0");
          if (offset === 0) {
            await new Promise(resolve => { releaseMembersPage1 = resolve; });
            await route.fulfill({
              status: 200,
              contentType: "application/json",
              body: JSON.stringify({
                schema: "aid.artifact-bundle-members/v1",
                bundle_id: "aa-0000000000000009",
                path: "/synthetic/projects/demo",
                kind: "file-group",
                metadata_digest: "9".repeat(64),
                members_total: 25,
                offset: 0,
                limit: 1000,
                has_more: true,
                next_offset: 15,
                members: all25Members.slice(0, 15)
              })
            });
            return;
          }
          await route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify({
              schema: "aid.artifact-bundle-members/v1",
              bundle_id: "aa-0000000000000009",
              path: "/synthetic/projects/demo",
              kind: "file-group",
              metadata_digest: "9".repeat(64),
              members_total: 25,
              offset: 15,
              limit: 1000,
              has_more: false,
              next_offset: null,
              members: all25Members.slice(15)
            })
          });
        });

        state.inventory.bundles.push(fgBundle);
        await page.locator(".artifact-toolbar button[aria-label='Refresh results']").click();
        await page.waitForFunction(() => document.querySelectorAll(".artifact-row").length === 1);

        await purgeBtn.click();
        await purgeDialog.waitFor();
        // Confirm button MUST stay disabled while paginated 25-member list is loading!
        await page.waitForFunction(() => document.querySelector(".artifact-purge-dialog-confirm")?.disabled === true);
        assert.match(await purgeDialog.locator(".artifact-purge-dialog-confirm").textContent(), /Loading the file list/);
        releaseMembersPage1();
        await page.waitForFunction(() => document.querySelector(".artifact-purge-dialog-confirm")?.disabled === false);
        assert.equal(membersFetchCount, 2, "dialog must paginate across multiple pages of /members for >20 file-group");
        const renderedMembers = await purgeDialog.locator(".artifact-purge-dialog-member-path").allTextContents();
        assert.equal(renderedMembers.length, 25, "all 25 exact file paths must be rendered in confirmation dialog");
        assert.equal(renderedMembers[0], "/synthetic/projects/demo/shot-00.png");
        assert.equal(renderedMembers[24], "/synthetic/projects/demo/shot-24.png");
        const fgDlgText = await purgeDialog.textContent();
        assert.doesNotMatch(fgDlgText, /\+\s*\d+\s+more\s+files/i, "zero hidden remainder count allowed");
        await context.unroute("**/api/v1/artifacts/bundles/aa-0000000000000009/members*");

        // Simulate the REAL 503 decisions-partially-published anomaly response:
        // client.js clears inventory to null and resets scope to review, yet the
        // anomaly warning banner with exact Trash destination MUST stay visible
        // in the DOM and NEVER say "left untouched"!
        await context.unroute("**/api/v1/artifacts/purge");
        let fgPurgeCall = 0;
        const fgPurgeBodies = [];
        await context.route("**/api/v1/artifacts/purge", async route => {
          fgPurgeCall++;
          fgPurgeBodies.push(JSON.parse(route.request().postData() || "{}"));
          if (fgPurgeCall === 1) {
            await route.fulfill({
              status: 503,
              contentType: "application/json",
              body: JSON.stringify({
                error: "decisions-partially-published",
                batchId: "prg-browser-anomaly",
                summary: "Moved 0 items (0 B) to Trash; 1 identity anomaly (inspect Trash)",
                movedCount: 0,
                partialCount: 0,
                movedFiles: 0,
                movedBytes: 0,
                results: [{
                  id: "aa-0000000000000009",
                  path: "/synthetic/projects/demo",
                  digest: "9".repeat(64),
                  files: 25,
                  bytes: 25 * 4096,
                  outcome: "refused",
                  errorCode: "post-move-identity-mismatch",
                  destinations: ["shot-00.png"],
                  anomalyDestinations: ["/Users/synthetic/.Trash/shot-00.png"]
                }]
              })
            });
            return;
          }
          if (fgPurgeCall === 2) {
            // Subsequent batch refused solely for 5m cooldown while earlier anomaly
            // is STILL un-dismissed: cooldown override button MUST stay enabled!
            await route.fulfill({
              status: 200,
              contentType: "application/json",
              body: JSON.stringify({
                schema: "aid.artifacts-purge-result/v1",
                batchId: "prg-browser-cooldown-after-anomaly",
                timestamp: new Date().toISOString(),
                sink: "trash",
                movedCount: 0,
                partialCount: 0,
                movedFiles: 0,
                movedBytes: 0,
                refusedCount: 1,
                summary: "Moved 0 items (0 B) to Trash",
                cooldownChallenge: "challenge-after-anomaly",
                results: [{
                  id: "aa-0000000000000009",
                  path: "/synthetic/projects/demo",
                  digest: "9".repeat(64),
                  files: 25,
                  bytes: 25 * 4096,
                  outcome: "refused",
                  errorCode: "recently-modified",
                  message: "modified within the last 5 minutes"
                }],
                envelope: state
              })
            });
            return;
          }
          state.inventory.bundles = state.inventory.bundles.filter(b => b.id !== "aa-0000000000000009");
          await route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify({
              schema: "aid.artifacts-purge-result/v1",
              batchId: "prg-browser-partial",
              timestamp: new Date().toISOString(),
              sink: "trash",
              movedCount: 0,
              partialCount: 1,
              movedFiles: 1,
              movedBytes: 4096,
              refusedCount: 0,
              summary: "Moved 1 file (4 KiB) from 1 partial bundle to Trash",
              results: [{
                id: "aa-0000000000000009",
                path: "/synthetic/projects/demo",
                digest: "9".repeat(64),
                files: 25,
                bytes: 25 * 4096,
                movedFiles: 1,
                movedBytes: 4096,
                outcome: "partial",
                errorCode: "cross-volume-refused",
                movedMembers: [{ source: "/synthetic/projects/demo/shot-00.png", destination: "shot-00.png", bytes: 4096 }],
                refusedMembers: [{ source: "/synthetic/projects/demo/shot-01.png", bytes: 4096, errorCode: "cross-volume-refused" }]
              }],
              envelope: state
            })
          });
        });
        await purgeDialog.locator(".artifact-purge-dialog-confirm").click();
        await purgeDialog.waitFor({ state: "hidden" });
        // Confirm real 503 path cleared inventory and returned to the saved layout
        // (the Trash queue the user chose), while the receipt + exact Trash
        // destination remain visible in the DOM!
        await page.waitForFunction(() => document.querySelector(".artifact-purge-receipt:not([hidden])")?.textContent?.includes("not verified"));
        assert.equal(await page.locator(".artifact-row").count(), 0, "503 clears the inventory rows");
        assert.equal(await scopes.getByRole("button", { name: /^Trash queue/ }).getAttribute("aria-pressed"), "true", "503 keeps the saved scope");
        assert.equal(await receipt.isVisible(), true, "anomaly receipt MUST remain visible even when 503 clears inventory");
        const anomalyReceiptText = await receipt.textContent();
        assert.match(anomalyReceiptText, /moved, but not verified \(check the Trash\)/i);
        assert.match(anomalyReceiptText, /\/Users\/synthetic\/\.Trash\/shot-00\.png/);
        assert.doesNotMatch(anomalyReceiptText, /(was|were) not moved|left untouched/i, "post-move identity anomaly must NEVER say left untouched");

        // Refresh results back and return to Trash queue (earlier anomaly STILL un-dismissed).
        await page.locator(".artifact-toolbar button[aria-label='Refresh results']").click();
        await page.waitForFunction(() => document.querySelectorAll(".artifact-row").length > 0);
        await scopes.getByRole("button", { name: /^Trash queue/ }).click();
        await page.waitForFunction(() => document.querySelectorAll(".artifact-row").length === 1);

        // Re-open dialog -> fgPurgeCall === 2 returns cooldown refusal with cooldownChallenge.
        // Assert BOTH retained anomaly Trash destination AND working cooldown override button!
        await context.route("**/api/v1/artifacts/bundles/aa-0000000000000009/members*", async route => {
          await route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify({
              schema: "aid.artifact-bundle-members/v1",
              bundle_id: "aa-0000000000000009",
              path: "/synthetic/projects/demo",
              kind: "file-group",
              metadata_digest: "9".repeat(64),
              members_total: 25,
              offset: 0,
              limit: 1000,
              has_more: false,
              next_offset: null,
              members: all25Members
            })
          });
        });
        await purgeBtn.click();
        await purgeDialog.waitFor();
        await page.waitForFunction(() => document.querySelector(".artifact-purge-dialog-confirm")?.disabled === false);
        await purgeDialog.locator(".artifact-purge-dialog-confirm").click();
        await purgeDialog.waitFor({ state: "hidden" });
        const overrideAfterAnomalyBtn = receipt.locator(".artifact-purge-override");
        await overrideAfterAnomalyBtn.waitFor();
        assert.equal(await overrideAfterAnomalyBtn.isEnabled(), true, "retained anomaly from earlier batch must NOT block cooldown override for a later batch");
        const cooldownWithAnomalyText = await receipt.textContent();
        assert.match(cooldownWithAnomalyText, /\/Users\/synthetic\/\.Trash\/shot-00\.png/, "retained anomaly Trash destination must stay visible alongside cooldown override");

        // Click cooldown override -> submits overrideCooldown: true + challenge-after-anomaly (fgPurgeCall === 3).
        await overrideAfterAnomalyBtn.click();
        await purgeDialog.waitFor();
        await page.waitForFunction(() => document.querySelector(".artifact-purge-dialog-confirm")?.disabled === false);
        await context.unroute("**/api/v1/artifacts/bundles/aa-0000000000000009/members*");
        await purgeDialog.locator(".artifact-purge-dialog-confirm").click();
        await purgeDialog.waitFor({ state: "hidden" });
        await page.waitForFunction(() => document.querySelector(".artifact-purge-receipt")?.textContent?.includes("partial bundle"));
        assert.equal(fgPurgeBodies[2].overrideCooldown, true);
        assert.equal(fgPurgeBodies[2].cooldownChallenge, "challenge-after-anomaly");
        const partialReceiptText = await receipt.textContent();
        assert.match(partialReceiptText, /Moved 1 file \(4 KiB\) from 1 partial bundle to Trash/);
        assert.match(partialReceiptText, /Moved 1 of 25 files to Trash/);
        assert.doesNotMatch(partialReceiptText, /(was|were) not moved|left untouched/i, "partial move must never claim bundle was left untouched");
        // Un-dismissed anomaly warning + exact Trash destination MUST survive a subsequent purge until explicit Dismiss!
        assert.match(partialReceiptText, /moved, but not verified \(check the Trash\)/i, "pending anomaly warning must persist across subsequent purges");
        assert.match(partialReceiptText, /\/Users\/synthetic\/\.Trash\/shot-00\.png/, "exact anomaly Trash destination must persist across subsequent purges");
        await receipt.locator(".artifact-purge-receipt-dismiss").click();
        await receipt.waitFor({ state: "hidden" });

        // Verify 503 purge-receipt-exceeded-response-limit (hasAnomalies: true)
        // retains its per-entry purge-log.jsonl recovery guidance across a
        // subsequent normal purge until explicit Dismiss!
        state.inventory.bundles.push(makeRichInventory().inventory.bundles[4]);
        await page.locator(".artifact-toolbar button[aria-label='Refresh results']").click();
        await page.waitForFunction(() => document.querySelectorAll(".artifact-row").length === 1);
        await context.unroute("**/api/v1/artifacts/purge");
        let limitStepCall = 0;
        await context.route("**/api/v1/artifacts/purge", async route => {
          limitStepCall++;
          if (limitStepCall === 1) {
            await route.fulfill({
              status: 503,
              contentType: "application/json",
              headers: { "X-AID-Purge-Batch-ID": "prg-browser-limit-88" },
              body: JSON.stringify({
                error: "purge-receipt-exceeded-response-limit",
                batchId: "prg-browser-limit-88",
                hasAnomalies: true,
                message: "Some moved items could not be verified, and the result was too long to show. Check the Trash and purge-log.jsonl."
              })
            });
            return;
          }
          await route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify({
              schema: "aid.artifacts-purge-result/v1",
              batchId: "prg-browser-normal-after-limit",
              timestamp: new Date().toISOString(),
              sink: "trash",
              movedCount: 1,
              movedFiles: 1,
              movedBytes: 1024,
              refusedCount: 0,
              summary: "Moved 1 item (1 KiB) to Trash",
              results: [{
                id: "aa-0000000000000005",
                path: "/private/tmp/verify-old-shots",
                digest: "5".repeat(64),
                files: 1,
                bytes: 1024,
                outcome: "moved",
                destinations: ["verify-old-shots"]
              }],
              envelope: state
            })
          });
        });
        await purgeBtn.click();
        await purgeDialog.waitFor();
        await purgeDialog.locator(".artifact-purge-dialog-confirm").click();
        await purgeDialog.waitFor({ state: "hidden" });
        await page.waitForFunction(() => document.querySelector(".artifact-purge-receipt:not([hidden])")?.textContent?.includes("prg-browser-limit-88"));
        // Refresh results back and run a subsequent normal purge while limit anomaly is STILL un-dismissed.
        await page.locator(".artifact-toolbar button[aria-label='Refresh results']").click();
        await page.waitForFunction(() => document.querySelectorAll(".artifact-row").length > 0);
        await scopes.getByRole("button", { name: /^Trash queue/ }).click();
        await page.waitForFunction(() => document.querySelectorAll(".artifact-row").length === 1);
        await purgeBtn.click();
        await purgeDialog.waitFor();
        await purgeDialog.locator(".artifact-purge-dialog-confirm").click();
        await purgeDialog.waitFor({ state: "hidden" });
        await page.waitForFunction(() => document.querySelector(".artifact-purge-receipt")?.textContent?.includes("Moved 1 item (1 KiB) to Trash"));
        const retainedLimitText = await receipt.textContent();
        assert.match(retainedLimitText, /prg-browser-limit-88/, "retained limit-error batchId must survive subsequent normal purge");
        assert.match(retainedLimitText, /purge-log\.jsonl/, "retained purge-log.jsonl recovery guidance must survive subsequent normal purge");
        await receipt.locator(".artifact-purge-receipt-dismiss").click();
        await receipt.waitFor({ state: "hidden" });

        // Bundle 5 is already in state for the remaining All/filter assertions below.

        await scopes.getByRole("button", { name: /^Task & deferred/ }).click();
        assert.equal(await page.locator(".artifact-row").count(), 1);
        // Verify declared provenance and branch status render in the detail pane
        await page.locator(".artifact-detail").getByText("Where it comes from").waitFor();
        assert.match(await page.locator(".artifact-detail").textContent(), /PR #24 Playwright verification traces/);
        assert.match(await page.locator(".artifact-detail").textContent(), /feat\/plan-032-06/);

        await scopes.getByRole("button", { name: /^Keep & archive/ }).click();
        assert.equal(await page.locator(".artifact-row").count(), 1);
        assert.equal(await page.locator(".artifact-harness-section:visible").count(), 0, "Harness section hidden outside Protected scope");

        await scopes.getByRole("button", { name: /^Protected/ }).click();
        assert.equal(await page.locator(".artifact-row").count(), 1);
        // Plan 032-06: Collapsible read-only Coding tool folders and system temp section in Protected scope
        const harnessSection = page.locator(".artifact-harness-section");
        await harnessSection.waitFor();
        assert.equal(await harnessSection.evaluate(el => el.open), false, "Harness section starts collapsed");
        await harnessSection.locator(".artifact-harness-summary").click();
        assert.equal(await harnessSection.evaluate(el => el.open), true, "Harness section expands on click");
        const harnessText = await harnessSection.textContent();
        assert.match(harnessText, /Read-only/);
        assert.match(harnessText, /1 orphaned worktree/);
        assert.match(harnessText, /<7d/);
        assert.match(harnessText, /7-30d/);
        assert.match(harnessText, />30d/);
        assert.match(harnessText, /Orphaned worktrees no longer belong to a repository AID can find/);
        assert.equal(await harnessSection.locator("button").filter({ hasText: /delete|purge|trash|remove/i }).count(), 0, "Zero delete or purge buttons in Harness section");
        await harnessSection.locator(".artifact-harness-copy").first().click();
        assert.equal(await page.evaluate(() => navigator.clipboard.readText()), "/synthetic/home/.t3/worktrees");
        const overflowHarness = await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth);
        assert.equal(overflowHarness, true, `${label}: no horizontal overflow with Coding tool folders and system temp expanded`);
        // Collapse it back cleanly
        await harnessSection.locator(".artifact-harness-summary").click();
        // Finding 3: Protected bundle disables ephemeral/task/preserve while keeping Keep and Defer enabled (server parity).
        assert.equal(await page.locator(".artifact-decide-btn[data-decide-choice='ephemeral']").isDisabled(), true, "protected bundle disables ephemeral");
        assert.equal(await page.locator(".artifact-decide-btn[data-decide-choice='task']").isDisabled(), true, "protected bundle disables task");
        assert.equal(await page.locator(".artifact-decide-btn[data-decide-choice='preserve']").isDisabled(), true, "protected bundle disables archive");
        assert.equal(await page.locator(".artifact-decide-btn[data-decide-choice='keep']").isDisabled(), false, "protected bundle keeps Keep enabled");
        assert.equal(await page.locator(".artifact-decide-btn[data-decide-choice='defer']").isDisabled(), false, "protected bundle keeps Defer enabled");
        assert.equal(await page.locator(".artifact-decide-combo.is-disabled").count(), 1, "disabled Task split button carries unified disabled styling");
        assert.equal(await page.locator(".artifact-decide-combo .artifact-select-wrap .artifact-select-chevron").count(), 2, "Task and Defer dropdowns use styled SVG chevron wrapper");

        // Switch to All + By project grouping & collapse/expand all + scoped project rescan
        await scopes.getByRole("button", { name: /^All / }).click();
        assert.equal(await page.locator(".artifact-row").count(), 6);
        assert.equal(await page.locator(".artifact-collapse-all").isVisible(), false, "Collapse all hidden in Flat list mode");
        await page.getByRole("button", { name: "By project", exact: true }).click();
        const groups = page.locator(".artifact-project-group");
        assert.equal(await groups.count(), 4, "2 projects + /private/tmp + .agent-runtime");

        // Collapse all / Expand all toggle in By project view
        const collapseAllBtn = page.locator(".artifact-collapse-all");
        await collapseAllBtn.waitFor({ state: "visible" });
        assert.equal(await collapseAllBtn.textContent(), "Collapse all");
        await collapseAllBtn.click();
        assert.equal(await collapseAllBtn.textContent(), "Expand all");
        assert.equal(await collapseAllBtn.getAttribute("aria-pressed"), "true");
        assert.equal(await page.locator(".artifact-row").count(), 0, "Collapse all hides all grouped bundle rows");
        assert.equal(await page.locator(".artifact-project-toggle[aria-expanded='true']").count(), 0, "all groups report aria-expanded=false");
        assert.equal(await page.locator(".artifact-select-visible").isDisabled(), true, "Select visible disables when all groups are collapsed");

        // Opening a bundle from the Command Palette while all groups are collapsed expands its group and focuses the row,
        // and an unchanged inventory refresh arriving while that row holds focus preserves focus across the By-Project redraw.
        await page.locator("#palette-open").click();
        await page.locator("#palette[open]").waitFor();
        await page.locator("#palette-input").fill("verify-script");
        await page.locator("#palette-results .palette-option").filter({ hasText: "verify-script" }).first().click();
        // Stage 2: verbs for the selected artifact bundle ("Open in Artifacts")
        await page.locator("#palette-results .palette-option").filter({ hasText: "Open in Artifacts" }).first().click();
        await page.locator("#palette[open]").waitFor({ state: "hidden" });
        assert.equal(await page.evaluate(() => document.activeElement?.dataset?.bundleId), "aa-0000000000000002", "Command Palette open expands collapsed project group and focuses target row");
        assert.equal(await page.locator(".artifact-row[data-bundle-id='aa-0000000000000002']").getAttribute("aria-pressed"), "true");

        // Wait until any refresh started by opening the Command Palette settles before installing the hold.
        await page.waitForFunction(() => document.querySelector(".artifact-toolbar button[aria-label='Refresh results']")?.getAttribute("aria-disabled") === "false");

        // Trigger a deterministic unchanged-inventory GET /api/v1/artifacts while row 2 is focused;
        // verify the old DOM row detaches on redraw and focus is preserved on the replacement row.
        let releaseUnchangedArtifacts = null;
        let markRouteEntered = null;
        const routeEntered = new Promise(resolve => { markRouteEntered = resolve; });
        const heldArtifactsRoute = async route => {
          if (route.request().method() === "GET") {
            const released = new Promise(resolve => { releaseUnchangedArtifacts = resolve; });
            markRouteEntered();
            await released;
            await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(state) });
            return;
          }
          await route.fallback();
        };
        await context.route("**/api/v1/artifacts", heldArtifactsRoute);
        const heldRequest = page.waitForRequest(req => new URL(req.url()).pathname === "/api/v1/artifacts" && req.method() === "GET");
        await page.evaluate(() => document.querySelector(".artifact-toolbar button[aria-label='Refresh results']")?.click());
        await heldRequest;
        let routeTimer;
        try {
          await Promise.race([
            routeEntered,
            new Promise((_, reject) => { routeTimer = setTimeout(() => reject(new Error("timed out waiting for held artifacts GET route")), 5000); })
          ]);
        } finally {
          clearTimeout(routeTimer);
        }
        assert.equal(await page.evaluate(() => document.activeElement?.dataset?.bundleId), "aa-0000000000000002", "row stays focused across pending By-Project redraw while unchanged refresh is in flight");
        const origFocusedRow = await page.locator(".artifact-row[data-bundle-id='aa-0000000000000002']").elementHandle();
        await context.unroute("**/api/v1/artifacts", heldArtifactsRoute);
        releaseUnchangedArtifacts();
        await page.waitForFunction(node => !node.isConnected, origFocusedRow);
        await origFocusedRow.dispose();
        assert.equal(await page.evaluate(() => document.activeElement?.dataset?.bundleId), "aa-0000000000000002", "unchanged-inventory By-Project redraw preserves focused bundle row");

        await collapseAllBtn.click();
        assert.equal(await collapseAllBtn.textContent(), "Expand all");
        await collapseAllBtn.click();
        assert.equal(await collapseAllBtn.textContent(), "Collapse all");
        assert.equal(await page.locator(".artifact-row").count(), 6, "Expand all restores every bundle row");

        // Scoped project rescan sends {"project": canonicalPath}
        await Promise.all([
          page.waitForRequest(req => req.url().endsWith("/api/v1/artifacts/scan") && req.method() === "POST"),
          groups.first().locator(".artifact-project-rescan").click()
        ]);
        assert.deepEqual(scanBodies[0], { project: "/synthetic/projects/demo" });

        // Collapse first group individually
        const firstToggle = groups.first().locator(".artifact-project-toggle");
        await firstToggle.click();
        assert.equal(await firstToggle.getAttribute("aria-expanded"), "false");
        await firstToggle.click();
        assert.equal(await firstToggle.getAttribute("aria-expanded"), "true");

        // Sort selector also orders project groups in By project mode (e.g. Largest first vs Name vs Oldest first)
        const sortSelect = page.locator(".artifact-sort-select");
        await sortSelect.selectOption("name");
        assert.deepEqual(
          await groups.locator(".artifact-project-name").allTextContents(),
          ["demo", "other", "Outside projects · .agent-runtime", "Outside projects · /private/tmp"]
        );
        await sortSelect.selectOption("bytes");
        assert.deepEqual(
          await groups.locator(".artifact-project-name").allTextContents(),
          ["demo", "other", "Outside projects · /private/tmp", "Outside projects · .agent-runtime"],
          "Largest first puts 1 MiB /private/tmp ahead of 512 KiB .agent-runtime and keeps larger project first"
        );

        // Switching from Name sort into Task & deferred displays Expiring soonest and allows re-selecting Name
        await sortSelect.selectOption("name");
        await scopes.getByRole("button", { name: /^Task & deferred/ }).click();
        assert.equal(await sortSelect.inputValue(), "expires", "Task & deferred scope shows effective expiry sort in sort control");
        await sortSelect.selectOption("name");
        assert.equal(await sortSelect.inputValue(), "name", "choosing Name in Task & deferred fires change cleanly");
        await scopes.getByRole("button", { name: /^All / }).click();
        assert.equal(await sortSelect.inputValue(), "name", "leaving Task & deferred restores explicit sort option");
        await sortSelect.selectOption("recent");

        // Switch back to Flat list & verify search + grouped multi-select filter dropdowns
        await page.getByRole("button", { name: "Flat list", exact: true }).click();
        assert.equal(await collapseAllBtn.isVisible(), false, "Collapse all hides again in Flat list mode");
        assert.equal(await page.locator(".artifact-toolbar .artifact-search").count(), 0, "search input moved out of top toolbar");
        assert.equal(await page.locator(".artifact-filters .artifact-search input").isVisible(), true, "search input sits in filter row");
        assert.equal(await page.locator(".artifact-filter-trigger").count(), 3, "3 grouped multi-select filter dropdowns (Type, Age, Signals)");

        // Test search clear button inside filter row
        const searchInput = page.locator(".artifact-filters .artifact-search input");
        await searchInput.fill("verify-script");
        assert.equal(await page.locator(".artifact-row").count(), 1);
        await page.locator(".artifact-search-clear:visible").click();
        assert.equal(await page.locator(".artifact-row").count(), 6);

        // Test multi-select filter dropdowns, Type union + cross-group AND, group Clear focus, Command Palette Escape, Signals overflow & Clear filters
        const ageTrigger = page.locator(".artifact-filter-trigger[data-filter-group='age']");
        const typeTrigger = page.locator(".artifact-filter-trigger[data-filter-group='type']");
        const signalsTrigger = page.locator(".artifact-filter-trigger[data-filter-group='signals']");
        assert.equal(await typeTrigger.getAttribute("aria-haspopup"), null, "disclosure trigger omits menu aria-haspopup");

        // Opening Type and selecting two types by clicking anywhere on the option row (text/row, not just the checkbox)
        // keeps the menu open and uses OR union within Type (3 screenshots + 1 script = 4 bundles)
        await typeTrigger.click();
        await page.locator("#artifact-filter-menu-type:visible").waitFor();
        await page.locator("#artifact-filter-menu-type .artifact-filter-option", { hasText: "Screenshots & media" }).locator("span").click();
        assert.equal(await page.locator("#artifact-filter-menu-type").isVisible(), true, "clicking option row text keeps filter menu open");
        assert.equal(await page.locator("input.artifact-filter-check[data-filter-chip='screenshots']").isChecked(), true, "clicking option row text checks the checkbox");
        const scriptsRow = page.locator("#artifact-filter-menu-type .artifact-filter-option", { hasText: "Scripts" });
        const scriptsBox = await scriptsRow.boundingBox();
        await page.mouse.click(scriptsBox.x + scriptsBox.width - 12, scriptsBox.y + scriptsBox.height / 2);
        assert.equal(await page.locator("input.artifact-filter-check[data-filter-chip='scripts']").isChecked(), true, "clicking far-right empty area of option row checks the checkbox");
        assert.equal(await typeTrigger.locator(".artifact-filter-count").textContent(), "2", "multi-select count badge shows 2");
        assert.equal(await page.locator(".artifact-row").count(), 4, "two Type selections match union (3 screenshots + 1 script)");

        // Intersecting with Age -> older-30d narrows to 1 bundle and closes Type menu
        await ageTrigger.click();
        assert.equal(await page.locator("#artifact-filter-menu-type").isVisible(), false, "opening Age dropdown closes Type dropdown");
        await page.locator("#artifact-filter-menu-age:visible").waitFor();
        await page.locator("input.artifact-filter-check[data-filter-chip='older-30d']").check();
        assert.equal(await page.locator(".artifact-row").count(), 1, "(screenshots OR scripts) AND older-30d narrows to 1 bundle");
        assert.equal(await ageTrigger.getAttribute("data-active"), "true");
        assert.match(await ageTrigger.textContent(), /Age: Older than 30d/);

        // Group Clear moves keyboard focus to the first checkbox instead of dropping focus on a hidden button
        await typeTrigger.click();
        await page.locator("#artifact-filter-menu-type:visible").waitFor();
        const typeClear = page.locator("#artifact-filter-menu-type .artifact-filter-group-clear");
        await typeClear.focus();
        await page.keyboard.press("Enter");
        assert.equal(await page.evaluate(() => document.activeElement?.dataset?.filterChip), "screenshots", "group Clear moves focus to first checkbox");

        // Escape closes open filter dropdown and returns focus to its trigger
        await page.keyboard.press("Escape");
        assert.equal(await page.locator("#artifact-filter-menu-type").isVisible(), false, "Escape closes open filter dropdown");
        assert.equal(await page.evaluate(() => document.activeElement?.dataset?.filterGroup), "type", "Escape returns focus to filter trigger");

        // Opening Command Palette while a filter dropdown is open dismisses the dropdown and lets Escape close the palette cleanly
        await signalsTrigger.click();
        await page.locator("#artifact-filter-menu-signals:visible").waitFor();
        const overflowSignals = await page.evaluate(() => {
          const r = document.querySelector("#artifact-filter-menu-signals")?.getBoundingClientRect();
          return Boolean(r) && r.left >= 0 && r.right <= window.innerWidth && document.documentElement.scrollWidth <= window.innerWidth;
        });
        assert.equal(overflowSignals, true, `${label}: Signals dropdown stays inside viewport with zero overflow`);
        await page.keyboard.press("Control+k");
        await page.locator("#palette[open]").waitFor();
        assert.equal(await page.locator("#artifact-filter-menu-signals").isVisible(), false, "opening Command Palette closes open filter dropdown");
        await page.keyboard.press("Escape");
        await page.locator("#palette[open]").waitFor({ state: "hidden" });

        // Verify Signals dropdown fits cleanly at 800px and re-aligns when resizing live to 900px while open with wide active labels
        const origViewport = page.viewportSize();
        if (origViewport && origViewport.width >= 1000) {
          await typeTrigger.click();
          await page.locator("input.artifact-filter-check[data-filter-chip='screenshots']").check();
          await page.keyboard.press("Escape");
          await page.setViewportSize({ width: 800, height: 900 });
          await signalsTrigger.click();
          await page.locator("#artifact-filter-menu-signals:visible").waitFor();
          const overflow800 = await page.evaluate(() => {
            const r = document.querySelector("#artifact-filter-menu-signals")?.getBoundingClientRect();
            return Boolean(r) && r.left >= 0 && r.right <= window.innerWidth && document.documentElement.scrollWidth <= window.innerWidth;
          });
          assert.equal(overflow800, true, `${label}: Signals dropdown stays inside 800px viewport`);
          await page.setViewportSize({ width: 900, height: 900 });
          await page.waitForFunction(() => {
            const r = document.querySelector("#artifact-filter-menu-signals")?.getBoundingClientRect();
            return Boolean(r) && r.left >= 0 && r.right <= window.innerWidth && document.documentElement.scrollWidth <= window.innerWidth;
          });
          await page.keyboard.press("Escape");
          await page.setViewportSize(origViewport);
        }

        await page.getByRole("button", { name: "Clear filters", exact: true }).click();
        assert.equal(await page.locator(".artifact-row").count(), 6);
        assert.equal(await ageTrigger.getAttribute("data-active"), null, "Clear filters resets Age active state");
        assert.equal(await typeTrigger.getAttribute("data-active"), null, "Clear filters resets Type active state");

        // Test `?` keyboard shortcuts modal from toolbar button
        const helpBtn = page.locator(".artifact-help-toggle");
        await helpBtn.click();
        const shortcutsDialog = page.locator("dialog.artifact-shortcuts-dialog[open]");
        await shortcutsDialog.waitFor();
        assert.equal(await helpBtn.getAttribute("aria-expanded"), "true");
        assert.equal(await shortcutsDialog.locator(".artifact-shortcuts-row").count(), 6, "shortcuts modal renders all 6 shortcut rows");
        assert.ok(await shortcutsDialog.locator("kbd.artifact-kbd").count() >= 6, "shortcuts modal renders styled keycap chips");
        const overflowShortcuts = await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth);
        assert.equal(overflowShortcuts, true, `${label}: no horizontal overflow with shortcuts modal open`);
        await page.keyboard.press("Escape");
        await shortcutsDialog.waitFor({ state: "hidden" });
        assert.equal(await helpBtn.getAttribute("aria-expanded"), "false");
        assert.equal(await page.evaluate(() => document.activeElement?.classList.contains("artifact-help-toggle")), true, "Escape returns focus to ? button");

        // Finding 3 + Finding 4 + Finding 5 in All scope:
        // Select a protected bundle + an eligible bundle via checkbox Space key; verify focus preservation,
        // checkbox shortcut exclusion (e/t do NOT fire), disabled Ephemeral / Task 7d on mixed selection,
        // and bulk Keep unchecking remaining visible rows after success.
        const protCheck = page.locator(".artifact-row-check[data-bundle-id='aa-0000000000000003']");
        const eligCheck = page.locator(".artifact-row-check[data-bundle-id='aa-0000000000000006']");
        await protCheck.focus();
        await page.keyboard.press("Space");
        assert.equal(await protCheck.isChecked(), true, "Space checks row checkbox");
        assert.equal(await page.evaluate(() => document.activeElement?.dataset?.bundleId), "aa-0000000000000003", "Space on checkbox preserves focus on that checkbox");
        const decidesBeforeKeyOnCheck = decideBodies.length;
        await page.keyboard.press("e");
        await page.keyboard.press("t");
        assert.equal(decideBodies.length, decidesBeforeKeyOnCheck, "e and t on a focused checkbox do not fire triage decisions");

        await eligCheck.click();
        await page.locator(".artifact-bulk-bar:visible").waitFor();
        assert.equal(await page.locator(".artifact-bulk-btn[data-bulk-action='ephemeral']").isDisabled(), true, "mixed selection disables Ephemeral");
        assert.equal(await page.locator(".artifact-bulk-btn[data-bulk-action='task']").isDisabled(), true, "mixed selection disables Task 7d");
        assert.equal(await page.locator(".artifact-bulk-btn[data-bulk-action='keep']").isDisabled(), false, "mixed selection keeps Keep enabled");
        await page.locator(".artifact-bulk-explain:visible").waitFor();

        // Bulk Keep succeeds and immediately unchecks remaining visible checkboxes!
        await page.locator(".artifact-bulk-btn[data-bulk-action='keep']").click();
        await page.locator(".artifact-bulk-bar").waitFor({ state: "hidden" });
        assert.equal(await page.locator(".artifact-row-check:checked").count(), 0, "bulk success unchecks remaining visible rows");

        // Finding 4: 1-click decision in All scope immediately re-enables controls and duration selectors on success.
        await page.locator(".artifact-row[data-bundle-id='aa-0000000000000006']").click();
        await page.locator(".artifact-decide-btn[data-decide-choice='task']").click();
        await page.waitForFunction(() => document.querySelector(".artifact-decide-notice")?.textContent?.includes("Saved:"));
        assert.equal(await page.locator(".artifact-decide-select").first().isDisabled(), false, "Task duration selector re-enables after 1-click decision");
        assert.equal(await page.locator(".artifact-decide-btn[data-decide-choice='task']").getAttribute("aria-disabled"), "false", "Decision button exits busy state after 1-click success");

        // Return to Needs review and test keyboard triage (? modal, j / k / e)
        await scopes.getByRole("button", { name: /^Needs review/ }).click();
        assert.equal(await page.locator(".artifact-row").count(), 2);
        const firstRow = page.locator(".artifact-row").first();
        await firstRow.focus();
        // Pressing ? from the bundle list opens the shortcuts modal, blocks background triage keys,
        // and restores focus to the live bundle row even if an inventory refresh rebuilds the list while open.
        const decidesBeforeHelpKey = decideBodies.length;
        await page.keyboard.press("?");
        await shortcutsDialog.waitFor();
        await page.keyboard.press("e");
        assert.equal(decideBodies.length, decidesBeforeHelpKey, "e does not fire while shortcuts modal is open");
        const origRowHandle = await page.locator(".artifact-row").first().elementHandle();
        state.inventory.scan.duration_seconds = Number(state.inventory.scan.duration_seconds || 0.5) + 0.1;
        await Promise.all([
          page.waitForResponse(res => new URL(res.url()).pathname === "/api/v1/artifacts" && res.request().method() === "GET"),
          page.evaluate(() => document.querySelector(".artifact-toolbar button[aria-label='Refresh results']")?.click())
        ]);
        await page.waitForFunction(node => !node.isConnected, origRowHandle);
        await origRowHandle.dispose();
        await page.waitForFunction(() => document.querySelector(".artifact-row")?.dataset?.bundleId === "aa-0000000000000001");
        await page.keyboard.press("?");
        await shortcutsDialog.waitFor({ state: "hidden" });
        assert.equal(await page.evaluate(() => document.activeElement?.dataset?.bundleId), "aa-0000000000000001", "closing shortcuts modal restores focus to live bundle row after inventory redraw");

        await page.keyboard.press("j");
        assert.equal(await page.evaluate(() => document.activeElement?.dataset?.bundleId), "aa-0000000000000002");
        await page.keyboard.press("k");
        assert.equal(await page.evaluate(() => document.activeElement?.dataset?.bundleId), "aa-0000000000000001");
        // Ephemeral via keyboard `e` -> saves decision and advances in Needs review
        const decideIdxBeforeE = decideBodies.length;
        await page.keyboard.press("e");
        await page.waitForFunction(() => document.querySelectorAll(".artifact-row").length === 1);
        assert.equal(decideBodies[decideIdxBeforeE].schema, "aid.artifacts-decide/v1");
        assert.equal(decideBodies[decideIdxBeforeE].decisions[0].choice, "ephemeral");

        // The decision toast offers Undo; Undo restores the bundle to Needs review and returns focus to it.
        const toast = page.locator(".artifact-toast");
        await toast.waitFor();
        assert.equal(await toast.getAttribute("role"), "status");
        assert.match(await toast.locator(".artifact-toast-text").textContent(), /^Marked Ephemeral: /);
        const ephemeralWrite = state.inventory.bundles.find(b => b.id === "aa-0000000000000001").decision.write_id;
        const decideIdxBeforeUndo = decideBodies.length;
        await toast.getByRole("button", { name: "Undo" }).click();
        await page.waitForFunction(() => document.querySelectorAll(".artifact-row").length === 2);
        assert.deepEqual(decideBodies[decideIdxBeforeUndo].decisions, [{ id: "aa-0000000000000001", digest: "1".repeat(64), choice: "undo", undoOf: ephemeralWrite }]);
        await page.waitForFunction(() => document.querySelector(".artifact-toast-text")?.textContent?.startsWith("Undone:"));
        assert.equal(await toast.getByRole("button", { name: "Undo" }).isHidden(), true, "Undone toast offers no second undo");
        assert.equal(await page.evaluate(() => document.activeElement?.dataset?.bundleId), "aa-0000000000000001", "undo returns focus to the restored bundle row");
        const overflowToast = await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth);
        assert.equal(overflowToast, true, `${label}: toast causes no horizontal overflow`);
        await toast.getByRole("button", { name: "Dismiss notification" }).click();
        await toast.waitFor({ state: "hidden" });
        // A click decision that moves the bundle out of Needs review leaves no
        // "Saved" note on the next bundle; the toast reports it, and Undo restores it.
        await page.locator(".artifact-row[data-bundle-id='aa-0000000000000001']").click();
        await page.locator(".artifact-decide-btn[data-decide-choice='keep']").click();
        await page.waitForFunction(() => document.querySelectorAll(".artifact-row").length === 1);
        await toast.waitFor();
        assert.equal(await page.locator(".artifact-decide-notice").count(), 0, "no Saved note on the next bundle");
        await toast.getByRole("button", { name: "Undo" }).click();
        await page.waitForFunction(() => document.querySelectorAll(".artifact-row").length === 2);
        await toast.getByRole("button", { name: "Dismiss notification" }).click();
        await toast.waitFor({ state: "hidden" });
        // Mark it ephemeral again so the Work badge checks below see one purge-ready bundle.
        await page.locator(".artifact-row[data-bundle-id='aa-0000000000000001']").focus();
        await page.keyboard.press("e");
        await page.waitForFunction(() => document.querySelectorAll(".artifact-row").length === 1);
        await toast.getByRole("button", { name: "Dismiss notification" }).click();
        await toast.waitFor({ state: "hidden" });

        // Finding 6 & v2 Work badge parity: after marking bundle 1 ephemeral, demo has 1 purge_ready ->
        // badge displays '1 for the Trash' and opens 'purge' scope (1 row, matching badge count 100%).
        await page.locator("#work-tab").click();
        const badge = page.locator("#work-view .work-artifacts-badge").first();
        await badge.waitFor();
        assert.equal(await badge.textContent(), "1 for the Trash");
        assert.equal(await badge.getAttribute("data-artifact-scope"), "purge");
        await badge.click();
        await page.locator("#artifacts-view:not([hidden])").waitFor();
        await page.locator(".artifact-project-chip:visible").waitFor();
        assert.equal(await scopes.getByRole("button", { name: /^Trash queue/ }).getAttribute("aria-pressed"), "true", "clicking '1 for the Trash' badge opens Trash queue");
        assert.equal(await page.locator(".artifact-row").count(), 1, "Trash queue row count matches '1 for the Trash' badge");

        // Change bundle 1 from ephemeral to keep -> demo now has 0 purge_ready (mix of kept, protected, review) ->
        // Work badge updates to '3 artifacts' with scope 'all' and clicking it lands on all 3 rows.
        await page.locator(".artifact-decide-btn[data-decide-choice='keep']").click();
        await page.waitForFunction(() => document.querySelectorAll(".artifact-row").length === 0);
        await page.locator("#work-tab").click();
        await badge.waitFor();
        assert.equal(await badge.textContent(), "3 artifacts");
        assert.equal(await badge.getAttribute("data-artifact-scope"), "all");
        await badge.click();
        await page.locator("#artifacts-view:not([hidden])").waitFor();
        assert.equal(await scopes.getByRole("button", { name: /^All / }).getAttribute("aria-pressed"), "true", "clicking updated Work badge opens All scope");
        assert.equal(await page.locator(".artifact-row").count(), 3, "All scope row count matches '3 artifacts' badge");

        // Verify bulk Task 7d on remaining Needs review bundle works cleanly
        await scopes.getByRole("button", { name: /^Needs review/ }).click();
        await page.locator(".artifact-row-check").first().click();
        await page.locator(".artifact-bulk-bar:visible").waitFor();
        const decideIdxBeforeBatch = decideBodies.length;
        await page.locator(".artifact-bulk-bar").getByRole("button", { name: "Task (7d)", exact: true }).click();
        await page.waitForFunction(() => document.querySelectorAll(".artifact-row").length === 0);
        assert.equal(decideBodies[decideIdxBeforeBatch].decisions[0].choice, "task");
        assert.equal(decideBodies[decideIdxBeforeBatch].decisions[0].ttlDays, 7);

        // Verify mounted text snippets are removed from DOM when leaving Artifacts
        await scopes.getByRole("button", { name: /^All / }).click();
        await page.locator(".artifact-row[data-bundle-id='aa-0000000000000002']").click();
        await page.locator(".artifact-snippet-toggle").first().click();
        await page.locator(".artifact-snippet-box pre code").waitFor();
        await page.locator("#services-tab").click();
        assert.equal(await page.locator(".artifact-snippet-box").count(), 0, "leaving Artifacts removes mounted text snippet DOM");
        await page.locator("#artifacts-tab").click();
        await page.locator("#artifacts-view:not([hidden])").waitFor();

        // Finding 1: A decision settling while Artifacts is hidden starts ZERO preview fetches.
        const previewRequestsWhileHidden = [];
        page.on("request", req => {
          if (new URL(req.url()).pathname.startsWith("/api/v1/artifacts/preview/")) previewRequestsWhileHidden.push(req.url());
        });
        // Hold the decide POST so we can switch away to Services before it resolves
        let releaseHiddenDecide;
        await context.route("**/api/v1/artifacts/decide", async route => {
          await new Promise(resolve => { releaseHiddenDecide = resolve; });
          await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(state) });
        });
        await page.locator(".artifact-row[data-bundle-id='aa-0000000000000001']").click();
        await page.locator(".artifact-decide-btn[data-decide-choice='keep']").click();
        await page.locator("#services-tab").click();
        previewRequestsWhileHidden.length = 0;
        releaseHiddenDecide();
        await page.waitForTimeout(150);
        assert.deepEqual(previewRequestsWhileHidden, [], "decision settling while Artifacts is hidden starts zero preview fetches");

        // Final overflow check
        const overflow2 = await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth);
        assert.equal(overflow2, true, `${label}: no horizontal overflow after Work jump`);

        assert.deepEqual(errors, []);
        assert.deepEqual(cspViolations, []);
      });
    }
  });

  await t.test("Artifacts layout (scope, grouping, folded groups, sort, filters) survives a reload", async subtest => {
    const { context, page, errors, cspViolations } = await withPage(subtest);
    const state = makeRichInventory();
    await context.route("**/api/v1/artifacts", async route => {
      await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(state) });
    });
    await signIn(page, token);
    await page.locator("#artifacts-tab").click();
    await page.locator(".artifact-row").first().waitFor();
    const scopes = page.locator(".artifact-scopes");
    await scopes.getByRole("button", { name: /^All / }).click();
    await page.locator(".artifact-group-toggle").getByRole("button", { name: "By project" }).click();
    await page.locator(".artifact-collapse-all").click();
    await page.locator(".artifact-sort-select").selectOption("bytes");
    await page.locator(".artifact-filter-trigger[data-filter-group='type']").click();
    await page.locator("[data-filter-chip='screenshots']").check();
    await page.locator(".artifact-filter-trigger[data-filter-group='type']").click();
    const groupsBefore = await page.locator(".artifact-project-group").count();
    assert.ok(groupsBefore > 0, "By project shows at least one group");

    await page.reload();
    if (await page.locator("#token").isVisible()) await signIn(page, token);
    if (await page.locator("#artifacts-view").isHidden()) await page.locator("#artifacts-tab").click();
    await page.locator(".artifact-project-group").first().waitFor();
    assert.equal(await scopes.getByRole("button", { name: /^All / }).getAttribute("aria-pressed"), "true", "scope survives reload");
    assert.equal(await page.locator(".artifact-group-toggle").getByRole("button", { name: "By project" }).getAttribute("aria-pressed"), "true", "grouping survives reload");
    assert.equal(await page.locator(".artifact-sort-select").inputValue(), "bytes", "sort survives reload");
    assert.equal(await page.locator("[data-filter-chip='screenshots']").isChecked(), true, "filter chip survives reload");
    assert.equal(await page.locator(".artifact-collapse-all").textContent(), "Expand all", "folded groups survive reload");
    assert.equal(await page.locator(".artifact-project-toggle[aria-expanded='true']").count(), 0, "every project group stays folded");
    assert.equal(await page.locator(".artifact-search input, input[aria-label='Search artifact bundles']").first().inputValue(), "", "search text is not saved");
    assert.deepEqual(errors, []);
    assert.deepEqual(cspViolations, []);
  });
}
