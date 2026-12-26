import assert from "node:assert/strict";
import { setTimeout as delay } from "node:timers/promises";

// The cheap check for a stylesheet or markup change: every workspace area at desktop,
// laptop, tablet and phone widths must fit the viewport and load without a console
// error, a page error, a failed request or an error response. Journeys stay in
// the area suites.
const viewports = [
  ["desktop", { width: 1280, height: 900 }],
  ["laptop", { width: 1000, height: 760 }],
  ["tablet", { width: 850, height: 1024 }],
  ["phone", { width: 390, height: 844 }],
];
const areas = [["work", "work-view"], ["services", "observations"], ["artifacts", "artifacts-view"]];

// The elements that reach past the right edge, widest first, to name the cause.
const overflow = () => {
  const root = document.documentElement, width = root.clientWidth;
  if (root.scrollWidth <= width + 1) return null;
  const wide = [...document.body.querySelectorAll("*")]
    .map(node => ({ node, right: node.getBoundingClientRect().right }))
    .filter(({ node, right }) => right > width + 1 && node.getClientRects().length > 0)
    .sort((a, b) => b.right - a.right)
    .slice(0, 3)
    .map(({ node, right }) => `${node.tagName.toLowerCase()}${node.id ? `#${node.id}` : ""}${node.classList.length ? `.${[...node.classList].join(".")}` : ""} to ${Math.round(right)}px`);
  return `page is ${root.scrollWidth}px wide in a ${width}px viewport: ${wide.join("; ")}`;
};

export async function layoutChecks(t, browser, { base, token }) {
  // A fixture cannot prove a runtime, so it refuses that one request by design.
  const refused = `${base}/api/v1/setup/runtime`;
  for (const [label, viewport] of viewports) {
    await t.test(`${label} ${viewport.width}x${viewport.height}`, async () => {
      const context = await browser.newContext({ viewport });
      const problems = [];
      // Requests that have no answer yet. A body nobody reads never finishes
      // loading, so the answer, not the end of the body, ends the wait.
      const pending = new Set();
      try {
        const page = await context.newPage();
        page.on("request", request => pending.add(request));
        page.on("requestfailed", request => {
          pending.delete(request);
          // The client cancels its own requests when the view changes.
          if (request.failure()?.errorText !== "net::ERR_ABORTED") problems.push(`failed request: ${request.method()} ${new URL(request.url()).pathname} (${request.failure()?.errorText})`);
        });
        page.on("pageerror", error => problems.push(`page error: ${error.message}`));
        page.on("response", response => {
          pending.delete(response.request());
          const designed = response.status() === 503 && response.url() === refused && response.request().method() === "GET";
          if (response.status() >= 400 && !designed) problems.push(`HTTP ${response.status()}: ${response.request().method()} ${new URL(response.url()).pathname}`);
        });
        page.on("console", message => {
          const designed = message.location().url === refused && /\b503\b/.test(message.text());
          if (message.type() === "error" && !designed) problems.push(`console error: ${message.text()}`);
        });
        // A view is ready when its requests have ended and stayed ended for a
        // moment. The load state says nothing after a change of the hash.
        const settled = async () => {
          for (let quiet = 0, waited = 0; quiet < 300; waited += 50) {
            assert.ok(waited < 15000, `no answer after 15 seconds: ${[...pending].map(request => new URL(request.url()).pathname).join(", ")}`);
            await delay(50);
            quiet = pending.size === 0 ? quiet + 50 : 0;
          }
        };

        await page.goto(base);
        await page.locator("#token").waitFor();
        await settled();
        assert.equal(await page.evaluate(overflow), null, "sign-in fits the viewport");
        await page.locator("#token").fill(token);
        await page.locator("#login-button").click();
        await page.locator("#workspace-switch").waitFor();

        for (const [area, id] of areas) {
          await page.evaluate(hash => { location.hash = hash; }, `#${area}`);
          await page.locator(`#${id}`).waitFor({ state: "visible" });
          await settled();
          assert.equal(await page.evaluate(overflow), null, `${area} fits the viewport`);
          if (label !== "phone") {
            const brand = await page.locator(".brand").boundingBox();
            const actions = await page.locator(".header-actions").boundingBox();
            assert.ok(actions.y < brand.y + brand.height, `${area} keeps the controls beside the brand`);
            const rightGap = viewport.width - actions.x - actions.width;
            assert.ok(Math.abs(rightGap - brand.x) < 1, `${area} keeps the controls at the right edge`);
          }
        }
        assert.deepEqual(problems, [], "no console error, page error, failed request or error response");
      } finally {
        await context.close();
      }
    });
  }
}
