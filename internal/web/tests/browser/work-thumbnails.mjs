// Project thumbnails in the real shell against this run's own fixture instance: its capture is a synthetic
// picture after a short wait, no browser is started and nothing is written. The instance is left as it was found.
import assert from "node:assert/strict";

const PATH = "/api/v1/work/covers";
const DESK = '[data-entry-id="project:desk-clock"]', FIELD = '[data-entry-id="project:field-notes"]';

export async function thumbnailChecks(t, browser, instance) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  t.after(() => context.close());
  const page = await context.newPage(), problems = [];
  page.setDefaultTimeout(8000);
  page.on("pageerror", error => problems.push(String(error)));
  page.on("console", message => { if (/Content Security Policy/i.test(message.text())) problems.push(message.text()); });
  const panel = page.locator(".dir-dialog .work-thumbnail"), press = name => panel.getByRole("button", { name, exact: true });
  const says = text => panel.getByText(text).waitFor();
  const open = async entry => { await page.locator(`${entry} .dir-title`).first().click(); await panel.waitFor(); };
  const focused = () => page.evaluate(() => document.activeElement?.closest("label")?.textContent || document.activeElement?.textContent);

  await page.goto(`${instance.base}/#work`);
  await page.locator("input[type=password]").first().fill(instance.token);
  await page.keyboard.press("Enter");
  await page.locator(".dir-toolbar").waitFor();
  await page.getByRole("button", { name: /^Projects/ }).first().click();
  await page.locator(DESK).waitFor();

  await t.test("a picture of a running server is taken, shown and kept in focus", async () => {
    await open(DESK);
    await says("None yet. The title is shown instead.");
    await page.waitForFunction(() => document.querySelector(".work-thumbnail .dir-mini")?.getAttribute("aria-disabled") === "false");
    await press("Take a picture").click();
    await says("Taking a picture of the local server…");
    await press("Take again").waitFor();
    await says(/^Taken from the local server, /);
    assert.equal(await focused(), "Take again");
    await page.waitForFunction(() => { const image = document.querySelector(".work-thumbnail img"); return image && !image.hidden && image.naturalWidth === 640; });
    assert.match(await page.locator(".work-local-live").textContent(), /^Thumbnail taken\.$/);
    await page.locator(".dir-dialog").getByRole("button", { name: "Close details" }).click();
    await page.locator(".dir-view").click();
    await page.waitForFunction(selector => document.querySelector(`${selector} .dir-cover img`)?.naturalWidth === 640, DESK);
  });

  await t.test("a chosen image is redrawn in the page and replaces it", async () => {
    const bytes = await page.evaluate(async () => {
      const canvas = document.createElement("canvas"); canvas.width = 3000; canvas.height = 1000;
      const context = canvas.getContext("2d"); context.fillStyle = "#264"; context.fillRect(0, 0, 3000, 1000);
      const blob = await new Promise(resolve => canvas.toBlob(resolve, "image/png"));
      return Array.from(new Uint8Array(await blob.arrayBuffer()));
    });
    await open(DESK);
    const sent = page.waitForRequest(request => request.url().endsWith(PATH) && request.method() === "POST");
    await panel.locator("input[type=file]").setInputFiles({ name: "synthetic.png", mimeType: "image/png", buffer: Buffer.from(bytes) });
    const body = (await sent).postDataJSON();
    assert.deepEqual([Object.keys(body), body.action, body.project, Buffer.from(body.image, "base64").subarray(0, 3).toString("hex")], [["action", "project", "image"], "choose", "desk-clock", "ffd8ff"]);
    await says(/^Your image, /);
    await page.waitForFunction(() => document.querySelector(".work-thumbnail img")?.naturalWidth === 1280);
    await panel.locator("input[type=file]").setInputFiles({ name: "notes.png", mimeType: "image/png", buffer: Buffer.from("not an image") });
    await says("This file could not be read as an image. Use PNG, JPEG or WebP.");
  });

  await t.test("a removed picture gives the title back", async () => {
    await press("Remove").click();
    await says("None yet. The title is shown instead.");
    assert.equal(await press("Remove").count(), 0);
    await page.locator(".dir-dialog").getByRole("button", { name: "Close details" }).click();
    await page.locator(`${DESK} .dir-cover[data-titled]`).waitFor();
  });

  await t.test("a project switched off hides the catalogue's cover too, and a stopped server offers no capture", async () => {
    await page.locator(`${FIELD} .dir-cover img`).waitFor();
    await open(FIELD);
    await says("From the catalogue.");
    await says("Start the local server to take a picture.");
    assert.equal(await press("Take a picture").getAttribute("aria-disabled"), "true");
    await panel.getByLabel("Never show a thumbnail").check();
    await says("Switched off. The title is shown instead.");
    assert.equal(await focused(), "Never show a thumbnail");
    assert.equal(await press("Take a picture").count(), 0);
    await page.locator(".dir-dialog").getByRole("button", { name: "Close details" }).click();
    await page.waitForFunction(selector => document.querySelector(selector) && !document.querySelector(`${selector} .dir-cover img`), FIELD);
    await open(FIELD);
    await panel.getByLabel("Never show a thumbnail").uncheck();
    await says("From the catalogue.");
    await page.locator(".dir-dialog").getByRole("button", { name: "Close details" }).click();
  });

  await t.test("a refusal is said in fixed words", async () => {
    await page.route(`**${PATH}`, route => route.request().method() === "POST" ? route.fulfill({ status: 409, contentType: "application/json", body: '{"error":"server-not-running"}' }) : route.continue());
    await open(DESK);
    await page.waitForFunction(() => document.querySelector(".work-thumbnail .dir-mini")?.getAttribute("aria-disabled") === "false");
    await press("Take a picture").click();
    await says("The local server is not running or not ready.");
    await page.unroute(`**${PATH}`);
    await page.locator(".dir-dialog").getByRole("button", { name: "Close details" }).click();
  });

  await t.test("automatic capture is off until it is switched on", async () => {
    const automatic = page.getByLabel("Take missing project thumbnails from running local servers");
    assert.equal(await automatic.isChecked(), false);
    for (const on of [true, false]) {
      const answer = page.waitForResponse(response => response.url().endsWith(PATH) && response.request().method() === "POST");
      await automatic.setChecked(on);
      assert.equal((await (await answer).json()).automatic, on);
    }
  });

  await t.test("the panel fits a phone, and nothing breaks the page's policy", async () => {
    await page.setViewportSize({ width: 393, height: 852 });
    await open(DESK);
    assert.equal(await page.evaluate(() => { const box = document.querySelector(".work-thumbnail"); return box.scrollWidth <= box.clientWidth + 1; }), true);
    await page.locator(".dir-dialog").getByRole("button", { name: "Close details" }).click();
    // The list form goes back to what the instance began with.
    const saved = page.waitForResponse(response => response.url().endsWith("/api/v1/work/preferences/save"));
    await page.locator(".dir-view").click();
    assert.equal((await saved).status(), 200);
    assert.deepEqual(problems, []);
  });
}
