import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { mkdir, mkdtemp, readFile, readdir, realpath, rm, stat } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { setTimeout as delay } from "node:timers/promises";

const FILE = "browser-sessions.json";

// One state directory and one port across restarts. Sessions are saved in live
// mode only, so that mode runs here with an empty private home: it observes
// this machine read-only, and no observation is asserted on or printed.
function dashboard(t, binary, scratch, options) {
  const state = join(scratch, "state"), home = join(scratch, "home");
  let child = null, port = 0;
  const stop = async () => {
    if (!child) return;
    const stopping = child;
    child = null;
    const closed = new Promise(resolve => stopping.once("close", resolve));
    if (stopping.exitCode !== null || stopping.signalCode !== null) return;
    stopping.kill("SIGINT");
    const timeout = new AbortController();
    const ended = await Promise.race([closed.then(() => true), delay(8000, false, { signal: timeout.signal }).catch(() => true)]);
    timeout.abort();
    if (!ended) { stopping.kill("SIGKILL"); await closed; }
  };
  const start = async () => {
    await mkdir(home, { recursive: true, mode: 0o700 });
    child = spawn(binary, ["serve", "--port", String(port), "--state-dir", state, "--history", "off", ...options], {
      cwd: scratch, stdio: ["ignore", "pipe", "pipe"], env: { HOME: home, TMPDIR: tmpdir(), PATH: "/usr/bin:/bin" },
    });
    let stderr = "";
    child.stderr.setEncoding("utf8").on("data", chunk => { stderr = (stderr + chunk).slice(-2000); });
    const timeout = new AbortController();
    const base = await Promise.race([
      new Promise(resolve => createInterface({ input: child.stdout }).on("line", line => {
        const address = /^AID listening: (http:\/\/127\.0\.0\.1:\d+)$/.exec(line);
        if (address) resolve(address[1]);
      })),
      new Promise((_, reject) => child.once("close", code => reject(new Error(`Dashboard stopped (${code}): ${stderr}`)))),
      delay(15000, null, { signal: timeout.signal }).then(() => { throw new Error("Dashboard did not start"); }),
    ]).finally(() => timeout.abort());
    port = Number(new URL(base).port);
    return base;
  };
  const readToken = async () => (await readFile(join(state, "auth.token"), "utf8")).trim();
  const signInURL = async base => {
    const token = await readToken();
    const answer = await fetch(`${base}/api/v1/auth/bootstrap`, {
      method: "POST", headers: { Authorization: `Bearer ${token}`, Origin: base, "Content-Type": "application/json" }, body: "{}",
    });
    assert.equal(answer.status, 200);
    return `${base}/auth/bootstrap?code=${encodeURIComponent((await answer.json()).code)}`;
  };
  t.after(stop);
  return { state, start, stop, readToken, signInURL, restart: async () => { await stop(); return start(); } };
}

export async function sessionRestartChecks(t, browser, { binary }) {
  const flow = (name, options, run) => t.test(name, { skip: process.platform !== "darwin" && "sessions are saved on macOS only" }, async subtest => {
    const scratch = await realpath(await mkdtemp(join(tmpdir(), "aid-browser-session-")));
    subtest.after(() => rm(scratch, { recursive: true, force: true }));
    const server = dashboard(subtest, binary, scratch, options);
    const context = await browser.newContext({ viewport: { width: 1280, height: 900 }, reducedMotion: "reduce" });
    subtest.after(() => context.close());
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    await run({ server, context, page });
  });
  const signedIn = page => page.locator("#logout:not([hidden])").waitFor();
  const signedOut = page => page.locator("#login:not([hidden])").waitFor();

  await flow("A reload, a new tab and an open page stay signed in across restarts until logout", [], async ({ server, context, page }) => {
    const base = await server.start();
    await page.goto(base);
    await signedOut(page);
    assert.match(await page.locator("#login-help").textContent(), /run aid open/);
    // A token kept in this tab goes once the browser itself is signed in.
    await page.evaluate(() => sessionStorage.setItem("aid.debug.tab-token", "synthetic-token"));
    await page.goto(await server.signInURL(base));
    await signedIn(page);
    assert.equal(await page.evaluate(() => sessionStorage.getItem("aid.debug.tab-token")), null);
    const cookie = (await context.cookies(base)).find(entry => entry.name.startsWith("aid_session_"));
    assert.ok(cookie.httpOnly && cookie.sameSite === "Strict" && cookie.expires > Date.now() / 1000 + 80 * 86400, "the private cookie outlives the browser");
    assert.equal((await stat(join(server.state, FILE))).mode & 0o777, 0o600);

    await server.restart();
    await page.reload();
    await signedIn(page);

    // Nothing of the earlier tab is needed: this is a bookmark after a reboot.
    const resumed = page.waitForResponse(response => response.url().endsWith("/api/v1/auth/resume"), { timeout: 30000 });
    await server.restart();
    const bookmark = await context.newPage();
    bookmark.setDefaultTimeout(10000);
    await bookmark.goto(base);
    await signedIn(bookmark);
    // The page that stayed open recovers on its own with its next refresh.
    assert.equal((await resumed).status(), 200);
    await signedIn(page);

    // The key can sign for this page and cannot be read out of the browser.
    const stored = await bookmark.evaluate(() => new Promise((resolve, reject) => {
      const open = indexedDB.open("aid-session", 1);
      open.onerror = () => reject(open.error);
      open.onsuccess = () => {
        const read = open.result.transaction("keys").objectStore("keys").get("current");
        read.onsuccess = () => {
          open.result.close();
          const { privateKey, serverKey } = read.result;
          const exported = key => crypto.subtle.exportKey(key === privateKey ? "pkcs8" : "raw", key).then(() => true, () => false);
          Promise.all([exported(privateKey), exported(serverKey)]).then(results => resolve([privateKey.type, ...results]));
        };
      };
    }));
    assert.deepEqual(stored, ["private", false, false]);

    await bookmark.locator("#logout").click();
    await signedOut(bookmark);
    await server.restart();
    await bookmark.reload();
    await signedOut(bookmark);
    await delay(500);
    assert.equal(await bookmark.locator("#logout").isVisible(), false, "a restart does not undo logout");
  });

  await flow("Sample mode forgets its sign-ins with the process and writes no session file", ["--fixture", "healthy"], async ({ server, context, page }) => {
    const base = await server.start();
    await page.goto(await server.signInURL(base));
    await signedIn(page);

    // A tab signed in by token logs the whole browser out: a reload must not resume the browser's own sign-in.
    const tokenTab = await context.newPage();
    tokenTab.setDefaultTimeout(10000);
    await tokenTab.goto(`${base}/icon.svg`);
    await tokenTab.evaluate(token => sessionStorage.setItem("aid.debug.tab-token", token), await server.readToken());
    const bearer = tokenTab.waitForRequest(request => request.url().endsWith("/api/v1/snapshot"));
    await tokenTab.goto(base);
    assert.ok((await bearer).headers().authorization?.startsWith("Bearer "), "the tab uses its token");
    await signedIn(tokenTab);
    await tokenTab.locator("#logout").click();
    await signedOut(tokenTab);
    await tokenTab.reload();
    await signedOut(tokenTab);
    await delay(500);
    assert.equal(await tokenTab.locator("#logout").isVisible(), false, "the reload stays signed out");
    await tokenTab.close();

    await page.goto(await server.signInURL(base));
    await signedIn(page);
    await page.reload();
    await signedIn(page);
    await server.restart();
    await page.reload();
    await signedOut(page);
    await delay(500);
    assert.equal(await page.locator("#logout").isVisible(), false);
    assert.deepEqual((await readdir(server.state)).filter(name => name.startsWith("browser-sessions")), []);
  });
}
