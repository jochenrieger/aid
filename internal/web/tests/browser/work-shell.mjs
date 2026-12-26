// The Work area in the real shell, served by this checkout's server in fixture mode with its production headers.
// The instance is owned by this run: a private temporary state directory, a free loopback port, and it is stopped
// and removed at the end. Nothing here touches a running AID, a catalogue or a saved browser profile. Delays,
// refusals and failures are injected at the browser's network and storage boundary.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { serverWorkProviders } from "../work-helpers.mjs";
import { validateRuntime } from "../../static/setup-model.js";

const CSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' blob:; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'";
// A fixture session's keys. cache is the copy of what AID answered last. RETIRED are the earlier value and the marker
// of the one-time adoption that plan 022 unit 2 retired: the page never reads, writes or removes them.
const KEYS = { snapshot: "aid.work.fixture.snapshot.v1", cache: "aid.work.fixture.preferences.v2", generation: "aid.work.fixture.clear-generation.v1" };
const RETIRED = ["aid.work.fixture.preferences.v1", "aid.work.fixture.adoption.v1"];
const REAL_KEYS = ["aid.work.snapshot.v1", "aid.work.preferences.v1", "aid.work.clear-generation.v1", "aid.work.preferences.v2", "aid.work.adoption.v1"];
const MEMORY = "Favourites and layout are kept in memory only. They are lost when AID stops.";
const TABS = ["Favourites", "Helper", "Projects", "AI Skills", "All"];
const PROJECT_NAMES = ["Desk clock", "Field notes", "Northwind portal", "Studio atlas", "Archive kit", "Garden plan", "Weekend index"];
const DESKTOP = { width: 1440, height: 900 }, MOBILE = { width: 393, height: 852 };
// The footers as laid out: the last shown footer element of every card in one grid row ends on one line, whatever
// the card holds (server bar, Open or Copy pill, Details), and every shown server bar is one line with its state
// joined to its action and, when the server is ready, a square Open standing apart; without a ready address there
// is no Open at all.
const FOOTERS = () => {
  const box = node => node.getBoundingClientRect(), shown = node => box(node).height > 0, rows = new Map();
  for (const card of Array.from(document.querySelectorAll("#work-view .dir-card")).filter(shown)) {
    const end = Array.from(card.querySelector(".dir-card-body").children).filter(shown).at(-1), top = Math.round(box(card).top);
    rows.set(top, [...(rows.get(top) ?? []), box(end).bottom]);
  }
  const bars = Array.from(document.querySelectorAll("#work-view .dir-local:not([hidden]) > .work-local-bar")).filter(shown);
  return [rows.size > 0 && Array.from(rows.values()).every(ends => Math.max(...ends) - Math.min(...ends) <= 1),
    bars.length > 0 && bars.every(bar => { const [state, act, open] = Array.from(bar.children).slice(1).map(box), link = bar.querySelector(".work-local-open");
      const ready = link.hasAttribute("href"), apart = ready ? Math.abs(act.top - open.top) <= 1 && open.left - act.right > 3 && Math.abs(open.width - open.height) <= 1 : !link.checkVisibility() && open.width === 0;
      return box(bar).height <= Math.max(state.height, act.height, open.height) + 1 && Math.abs(state.top - act.top) <= 1 && Math.abs(state.right - act.left) <= 1 && apart; })];
};
// How a card's bar holds its words beside the action and Open: the words, then whether they are whole (busy words
// must be) or keep a useful width (a summary may truncate, but keeps about a state word at 12px), whether the mark
// lies inside its segment, and whether an Open without a ready address is absent (and a ready one shown).
const CARD_FIT = ([key, whole]) => {
  const bar = document.querySelector(`#work-view .dir-card[data-entry-id="${key}"] .dir-local:not([hidden]) > .work-local-bar`), box = node => node.getBoundingClientRect();
  const state = bar.querySelector(".work-local-state"), mark = box(state.querySelector(".work-local-mark")), words = state.querySelector(".work-local-words"), open = bar.querySelector(".work-local-open"), segment = box(state);
  const fits = whole ? words.clientWidth > 0 && words.clientWidth + 1 >= words.scrollWidth : words.clientWidth >= Math.min(words.scrollWidth, 40);
  const inert = open.hasAttribute("href") ? open.checkVisibility() && box(open).width >= 33.5 : open.hidden && !open.checkVisibility() && box(open).width === 0;
  return [words.textContent, fits, mark.left >= segment.left - 0.5 && mark.right <= segment.right + 0.5 && mark.right <= box(words).left + 0.5, inert];
};
// A card's slot width, its Open's width, whether that Open is absent and whether a shown Open is a square holding
// its arrow with the word spoken only.
const TIER = key => {
  const local = document.querySelector(`#work-view .dir-card[data-entry-id="${key}"] .dir-local:not([hidden])`), open = local.querySelector(".work-local-open"), box = open.getBoundingClientRect(), arrow = open.querySelector(".work-local-arrow")?.getBoundingClientRect(), word = open.querySelector("b").getBoundingClientRect();
  const square = Boolean(arrow) && Math.abs(box.width - box.height) <= 1 && arrow.width > 0 && arrow.left >= box.left && arrow.right <= box.right && word.width <= 1;
  return [parseFloat(getComputedStyle(local).width), box.width, !open.checkVisibility(), square];
};
// Whether an object URL no longer loads as an image, which is the only way the page's policy lets one load.
const DEAD = url => new Promise(resolve => { const probe = new Image(); probe.onload = () => resolve(false); probe.onerror = () => resolve(true); probe.src = url; });
const prefs = (pins, view = "compact", group = "favourites") => ({ pins, view, filters: { group }, collectionsVersion: 2 });

// The preferences of an instance through its API, with that instance's own credential: read, and seed, which
// replaces whatever it holds and answers with the envelope.
const serviceOf = instance => ({
  async read() { return (await fetch(`${instance.base}/api/v1/work/preferences`, { headers: { Authorization: `Bearer ${instance.token}` } })).json(); },
  async seed(preferences) {
    const held = await this.read();
    const response = await fetch(`${instance.base}/api/v1/work/preferences/save`, { method: "POST", headers: { Authorization: `Bearer ${instance.token}`, "Content-Type": "application/json", Origin: instance.base }, body: JSON.stringify({ ifRevision: held.revision, preferences }) });
    assert.equal(response.status, 200, "the preferences could not be seeded");
    return response.json();
  }
});

export async function workChecks(t, browser, instance) {
  const { base, token } = instance;
  const service = serviceOf(instance), seed = preferences => service.seed(preferences);
  // Waits until the service holds what the page was to save.
  async function saved(holds) {
    for (let attempt = 0; attempt < 100; attempt++) { if (holds(await service.read())) return; await new Promise(resolve => setTimeout(resolve, 50)); }
    throw new Error("the service did not come to hold the expected preferences");
  }
  let checks = 0;
  const check = (condition, name) => { assert.equal(condition, true, name); checks++; };
  const same = (actual, expected, name) => { assert.deepEqual(actual, expected, name); checks++; };
  const problems = [];
  const contexts = [];
  let fixtureContext = null; // Read from the actual backend, used only by authored mock envelopes.
  // Used only to release a deliberately held request. Forward the actual
  // server response bytes and proof unchanged, without decoding or defaults.
  async function forwardFixture(route) {
    try { await route.fulfill({ response: await route.fetch() }); }
    catch (error) {
      if (!/Route is already handled|has been closed|Request context disposed|Target closed|net::ERR_ABORTED/.test(String(error))) throw error;
    }
  }
  async function session(options = {}, origin = base) {
    const context = await browser.newContext({ viewport: DESKTOP, ...options });
    contexts.push(context);
    await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin });
    // Every object URL the page mints and has not revoked, and every policy violation the browser reports.
    await context.addInitScript(() => {
      const live = new Set(), create = URL.createObjectURL.bind(URL), revoke = URL.revokeObjectURL.bind(URL);
      URL.createObjectURL = blob => { const url = create(blob); live.add(url); return url; };
      URL.revokeObjectURL = url => { live.delete(url); revoke(url); };
      window.__liveBlobs = live;
      document.addEventListener("securitypolicyviolation", event => window.__cspReport?.(`${event.violatedDirective} ${event.blockedURI}`));
    });
    await context.exposeFunction("__cspReport", entry => { problems.push(`csp: ${entry}`); });
    return context;
  }
  async function tab(context, { hash = "", query = "", base: origin = base } = {}) {
    const page = await context.newPage();
    page.workRequests = [];
    // The local server status is polled; it is counted apart from the catalogue's requests, which never are. The
    // reads and saves of the preferences are counted apart as well.
    page.localRequests = [];
    page.prefRequests = [];
    page.on("request", request => { const path = new URL(request.url()).pathname; if (path === "/api/v1/work/local") page.localRequests.push(request); else if (path.startsWith("/api/v1/work/preferences")) page.prefRequests.push(request); else if (path.startsWith("/api/v1/work") && !path.startsWith("/api/v1/work/organization")) page.workRequests.push(request); });
    page.on("pageerror", error => problems.push(`page error: ${error}`));
    page.on("console", message => { if (message.type() === "error" && /Content Security Policy|Refused to/i.test(message.text())) problems.push(`console: ${message.text()}`); });
    await page.goto(`${origin}/${query}${hash}`);
    await page.waitForSelector("#login:not([hidden])");
    return page;
  }
  async function login(page, { wait = /^Project list updated/, secret = token } = {}) {
    await page.fill("#token", secret);
    await page.click("#login-button");
    if (wait) { await page.waitForSelector("#workspace-switch:not([hidden])"); await page.waitForFunction(pattern => new RegExp(pattern).test(document.getElementById("receipt").textContent), wait.source); }
  }
  const chip = page => page.evaluate(() => ({ text: document.getElementById("receipt").textContent, tone: document.getElementById("receipt-mark").dataset.tone }));
  const stored = (page, key) => page.evaluate(name => localStorage.getItem(name), key);
  const names = page => page.evaluate(() => Array.from(document.querySelectorAll("#work-view [data-entry-id] .dir-title")).map(node => node.textContent));
  const workText = page => page.evaluate(() => document.getElementById("work-view").textContent);
  const liveBlobs = page => page.evaluate(() => window.__liveBlobs.size);
  const workTab = (page, label) => page.locator("#work-view .dir-groups button", { hasText: label }).first().click();
  const reload = page => page.locator("#work-view .dir-connection > button").click();
  const status = page => page.evaluate(() => document.querySelector("#work-view .work-status").textContent);
  const cache = page => page.evaluate(key => JSON.parse(localStorage.getItem(key)), KEYS.cache);
  const cards = page => page.evaluate(() => Array.from(document.querySelectorAll("#work-view .dir-favourites .dir-card")).map(node => node.dataset.entryId));
  // The pin control of an entry in the list of the shown tab, in rows or cards.
  const pin = (page, id) => page.locator(`#work-view .dir-section:not(.dir-favourites) [data-entry-id="${id}"] .dir-pin`).first().click();
  // A favourite is shown only after AID confirmed it: the tab's count says when.
  const favourites = (page, count) => page.waitForFunction(text => document.querySelector("#work-view .dir-groups button")?.textContent === text, `Favourites${count}`);
  // The Work stylesheet has its rules for the one-row toolbar; layout is measured only after that.
  const toolbarStyled = page => page.waitForFunction(() => { const within = rules => Array.from(rules).some(rule => (rule.selectorText || "").includes(".dir-toolbar") || (rule.cssRules && within(rule.cssRules))); return Array.from(document.styleSheets).some(sheet => { try { return within(sheet.cssRules); } catch { return false; } }); }, null, { timeout: 5000 })
    .catch(() => { throw new Error("work.css has no .dir-toolbar rule: the one-row toolbar layout cannot be measured"); });
  // Scrolls the page and reads the toolbar's band: [marked as stuck, held at the top edge].
  async function band(page, y) {
    await page.evaluate(top => window.scrollTo(0, top), y);
    await page.waitForFunction(want => document.querySelector("#work-view .dir-toolbar").classList.contains("is-stuck") === want, y > 0, { timeout: 3000 }).catch(() => {});
    return page.evaluate(() => { const bar = document.querySelector("#work-view .dir-toolbar"); return [bar.classList.contains("is-stuck"), Math.abs(bar.getBoundingClientRect().top) < 1]; });
  }
  // Tabs, list form, search and filter of Work, left to right, with what the page width leaves over.
  const toolbar = page => page.evaluate(() => {
    const bar = document.querySelector("#work-view .dir-toolbar"), box = element => element.getBoundingClientRect(), shown = element => { const size = box(element); return size.width > 0 && size.height > 0; };
    const tabs = Array.from(bar.querySelectorAll(".dir-groups button")), search = bar.querySelector("input[type=search]"), filter = bar.querySelector(".dir-filter-button"), form = bar.querySelector(".dir-view");
    const top = Math.min(...tabs.map(tab => box(tab).top)), bottom = Math.max(...tabs.map(tab => box(tab).bottom));
    return {
      order: Array.from(bar.querySelectorAll(".dir-tabrow, .dir-groups, .dir-view, .dir-find, input[type=search], .dir-filter")).map(element => element.className || "search").join(" "),
      hints: document.querySelectorAll("#work-view .dir-hints").length,
      shown: [...tabs, form, search, filter].every(shown),
      sameRow: [form, search, filter].every(element => box(element).top < bottom && box(element).bottom > top) && tabs.every(tab => box(tab).top < box(tabs[0]).bottom),
      leftToRight: box(tabs.at(-1)).right <= box(form).left + 1 && box(form).right <= box(search).left + 1 && box(search).right <= box(filter).left + 1,
      fits: [bar, bar.querySelector(".dir-groups"), form, search, filter].every(element => box(element).left >= 0 && box(element).right <= window.innerWidth + 1) && document.documentElement.scrollWidth <= window.innerWidth,
    };
  });
  // Holds the catalogue read (or a cover) of one page until released; `answer` replaces the server's answer.
  async function hold(page, pattern, answer) {
    let release;
    const gate = new Promise(resolve => { release = resolve; });
    let seen, settled;
    const arrived = new Promise(resolve => { seen = resolve; }), handled = new Promise(resolve => { settled = resolve; });
    await page.route(pattern, async route => {
      seen(); await gate;
      try { await (answer ? route.fulfill(answer) : forwardFixture(route)); }
      catch { /* The page gave the request up. */ }
      finally { settled(); }
    });
    const timely = Promise.race([arrived, new Promise((_, reject) => setTimeout(() => reject(new Error(`no request for ${pattern} within 15 s`)), 15000).unref())]);
    timely.catch(() => {});
    return { get arrived() { return timely; }, release: async () => { release(); await handled; await page.unroute(pattern); } };
  }
  const json = (body, status = 200) => ({ status, contentType: "application/json", body: JSON.stringify(body) });
  const refusal = (status, reason) => json({ schema: "aid.work/v1", sourceContext: null, status, reason, connection: { state: "error", message: "Synthetic server words." }, directory: null });
  // The local server status is read again when a timer of the Work host runs. In the contexts that follow those
  // reads, the test owns that one timer: the page loads work-view.js through this module, which hands the unchanged
  // host its timer seam (environment.setTimer and clearTimer) and nothing else. A timer of two or fifteen seconds is
  // a read that is due: it is held until the test runs it, and its delay and its cancellation are recorded. Every
  // other timer of the host, such as the deadline of a preference choice, runs on the page's own clock as before. The
  // host itself is fetched from the server under a query the route does not match. The client's request deadlines
  // are not the host's timers and stay real.
  const POLL_CLOCK = `import { mountWork as mount } from "/work-view.js?host";
const timers = new Map(), polls = window.__workPolls = { queued: 0, cancelled: [] };
let last = 0;
const held = () => Array.from(timers).filter(([, timer]) => timer.held);
polls.due = () => held().map(([, timer]) => timer.delay);
polls.run = () => {
  const due = held();
  if (due.length !== 1) throw new Error("expected one due read, found " + due.length);
  timers.delete(due[0][0]);
  due[0][1].run();
};
const setTimer = (run, delay) => {
  const id = ++last, hold = delay === 2000 || delay === 15000;
  timers.set(id, { run, delay, held: hold, native: hold ? null : window.setTimeout(() => { timers.delete(id); run(); }, delay) });
  if (hold) polls.queued += 1;
  return id;
};
const clearTimer = id => {
  const timer = timers.get(id);
  if (!timer) return;
  timers.delete(id);
  if (timer.held) polls.cancelled.push(timer.delay); else window.clearTimeout(timer.native);
};
export const mountWork = (root, client, options = {}) => mount(root, client, { ...options, environment: { ...options.environment, setTimer, clearTimer } });
`;
  const ownPolls = context => context.route(url => url.pathname === "/work-view.js" && url.search === "", route => route.fulfill({ status: 200, contentType: "text/javascript; charset=utf-8", headers: { "Content-Security-Policy": CSP, "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff" }, body: POLL_CLOCK }));
  // The delays of the reads that are due. One is queued only after the answer of the read before it was applied to
  // the page, so this also waits for that answer: bounded by a request, never by the polling interval.
  async function due(page) {
    await page.waitForFunction(() => window.__workPolls.due().length > 0, null, { timeout: 8000 });
    return page.evaluate(() => window.__workPolls.due());
  }
  // Runs the read that is due, as its timer would, without waiting for its answer.
  const fire = page => page.evaluate(() => { const queued = window.__workPolls.queued; window.__workPolls.run(); return queued; });
  // Runs the read that is due and returns once its answer was applied and the next read is queued, with its delay.
  async function poll(page) {
    await due(page);
    const queued = await fire(page);
    await page.waitForFunction(before => window.__workPolls.queued > before, queued, { timeout: 8000 });
    return page.evaluate(() => window.__workPolls.due());
  }
  const pollLog = page => page.evaluate(() => ({ due: window.__workPolls.due(), queued: window.__workPolls.queued, cancelled: window.__workPolls.cancelled.length }));

  const feature = async (name, run) => {
    await t.test(name, async () => {
      const first = checks;
      try {
        await run();
      } finally {
        for (const context of contexts.splice(0)) await context.close();
      }
      t.diagnostic(`${name}: ${checks - first} assertions`);
    });
  };

  await feature("Fixture provenance and production headers", async () => {
    // No route rewrites these server envelopes. Require actual explicit fixture
    // provenance, and use it only where a later test authors a mock response.
    const liveWork = await (await fetch(`${base}/api/v1/work`, { headers: { Authorization: `Bearer ${token}` } })).json();
    const liveControls = await (await fetch(`${base}/api/v1/work/local`, { headers: { Authorization: `Bearer ${token}` } })).json();
    check(liveWork.schema === "aid.work/v1" && liveWork.status === "ok" && typeof liveWork.sourceContext === "string"
      && /^[a-f0-9]{64}$/.test(liveWork.sourceContext) && !Object.hasOwn(liveWork.directory, "sourceContext"), "the actual backend emits a proved Work fixture outside the owner projection");
    same([liveControls.schema, liveControls.availability, liveControls.sourceContext], ["aid.controls/v1", "ok", liveWork.sourceContext], "the actual backend control fixture proves the same source without browser rewriting");
    fixtureContext = liveWork.sourceContext;
    const actualRuntimeResponse=await fetch(`${base}/api/v1/setup/runtime`,{headers:{Authorization:`Bearer ${token}`}});
    const actualRuntime=await actualRuntimeResponse.json();
    if(actualRuntimeResponse.status===200) check(validateRuntime(actualRuntime)===actualRuntime,"the actual backend runtime proof is read and validated without rewriting");
    else same([actualRuntimeResponse.status,actualRuntime],[503,{error:"runtime-unavailable"}],"the actual fixture backend can refuse runtime proof without a browser-manufactured substitute");
    same((await fetch(`${base}/api/v1/setup/runtime`)).status,401,"the actual runtime route refuses an unauthenticated read");
    // Production headers on the shell and the new assets.
    for (const path of ["/", "/directory.js", "/directory.css", "/work.css", "/work-view.js", "/work-model.js", "/work-store.js", "/work-preferences.js", "/work-covers.js", "/work-thumbnails.js", "/work-local.js", "/setup-model.js", "/setup-view.js", "/setup-groups.js", "/work-organization.js"]) {
      const response = await fetch(base + path);
      same([response.status, response.headers.get("content-security-policy")], [200, CSP], `production CSP on ${path}`);
    }
    same([(await fetch(`${base}/api/v1/work`)).status, (await fetch(`${base}/api/v1/work/thumbnails/synthetic-cover.png`)).status], [401, 401], "both Work routes refuse an unauthenticated request");
    same([(await fetch(`${base}/api/v1/work/preferences`)).status, (await fetch(`${base}/api/v1/work/preferences/save`, { method: "POST", headers: { "Content-Type": "application/json", Origin: base }, body: "{}" })).status], [401, 401], "the preferences read and save refuse an unauthenticated request");
    same(await service.read(), { schema: "aid.work-preferences/2", available: true, persistent: false, reason: null, revision: 1, preferences: prefs(["field-notes", "desk-clock", "northwind", "studio-atlas"]) }, "a fresh sample instance holds four synthetic favourites, in memory");
    const first = await tab(await session());
    await login(first);
    same([await cards(first), await first.evaluate(() => document.querySelector("#work-view .dir-groups [aria-pressed=true]").firstChild.textContent)],
      [["project:field-notes", "project:desk-clock", "project:northwind", "project:studio-atlas"], "Favourites"], "the sample data opens on its favourites");
    // The tests below start without favourites and pin their own.
    await seed(prefs([]));

  });

  await feature("Landing, launcher controls and keyboard", async () => {
    // 1. Landing, rail, labels, launcher controls and keyboard, at desktop width.
    {
      const context = await session();
      const page = await tab(context);
      check(await page.evaluate(() => document.getElementById("work-view").hidden && !document.querySelector("#work-view .directory") && document.querySelector("#work-view .work-stage").childElementCount === 0 && document.querySelector("#work-view .work-status").textContent === ""), "nothing of Work is rendered before login");
      same([page.workRequests.length, page.prefRequests.length], [0, 0], "no catalogue or preferences request before login");
      await login(page);
      same(await page.evaluate(() => [location.hash, document.querySelector("#workspace-switch [aria-current=page]").id, Array.from(document.querySelectorAll("#workspace-switch button")).map(node => node.textContent.trim())]),
        ["#work", "work-tab", ["Work", "Services", "Artifacts"]], "Work is the landing area and first in the rail");
      same(await page.evaluate(() => [document.getElementById("dashboard").hidden, document.getElementById("artifacts-view").hidden, document.getElementById("work-view").hidden, document.getElementById("skip").textContent, document.activeElement.id]),
        [true, true, false, "Skip to work", "work-tab"], "only Work is shown and focus is on its tab");
      const receipt = await chip(page);
      check(/^Project list updated .*\d/.test(receipt.text) && !receipt.text.includes("Invalid") && receipt.tone === "present", "the chip dates the catalogue read with a neutral mark, never green");
      same(await page.evaluate(() => Array.from(document.querySelectorAll("#work-view .dir-groups button")).map(node => node.firstChild.textContent)), TABS, "functional tabs with Unassigned within Projects");
      same(await page.evaluate(() => [document.querySelector("#work-view .dir-groups button").textContent, document.querySelectorAll("#work-view h1").length, document.querySelectorAll("h1").length]), ["Favourites0", 0, 1], "no favourites and one page heading");
      same([await stored(page, KEYS.cache), ...await Promise.all([...RETIRED, ...REAL_KEYS].map(key => stored(page, key)))], [JSON.stringify({ revision: 2, preferences: prefs([]) }), null, null, null, null, null, null, null],
        "the cache holds only what AID answered, and a fixture never touches the real catalogue's keys");
      same([page.prefRequests.length, page.prefRequests[0].method(), new URL(page.prefRequests[0].url()).pathname, page.prefRequests[0].headers().authorization === `Bearer ${token}`, page.prefRequests[0].url().includes(token)], [1, "GET", "/api/v1/work/preferences", true, false],
        "the preferences are read once on activation, with the credential in the header only");
      same(await status(page), MEMORY, "a fixture instance says that it keeps favourites and layout in memory only");
      check((await stored(page, KEYS.snapshot)).includes("Field notes"), "the projection is saved as this browser's copy");
      check(!/"pinned"|"pin_order"|blob:/.test(await stored(page, KEYS.snapshot)), "the saved copy holds no derived pin or address");
      same(page.workRequests.filter(request => new URL(request.url()).pathname === "/api/v1/work").length, 1, "one catalogue read on activation");
      const read = page.workRequests[0];
      check(read.headers().authorization === `Bearer ${token}` && !read.url().includes(token) && !read.url().includes("?"), "the credential travels in the header only");
      await page.waitForTimeout(6500);
      same(page.workRequests.filter(request => new URL(request.url()).pathname === "/api/v1/work").length, 1, "the catalogue is never polled");

      await workTab(page, "All");
      same((await names(page)).length, 10, "All lists the ten fixture entries");
      check(await page.evaluate(() => location.search === "?group=all" && location.hash === "#work"), "the tab is in the address beside the area");
      await workTab(page, "Projects");
      check(await page.evaluate(() => Array.from(document.querySelectorAll("#work-view .dir-section > h2")).map(node => node.firstChild.textContent).join("|")) === "Unassigned", "Projects stays useful before any private namespace exists");
      await page.locator("#work-view .dir-filter-button").click();
      await page.locator("#work-view .dir-menu [data-value=unassigned]").click();
      same([await names(page), await page.evaluate(() => location.search)], [PROJECT_NAMES, "?group=projects&filter=unassigned"], "Unassigned is a namespace filter in the address");
      // One toolbar row, as in Services and Artifacts: tabs and list form, then the search and filter of the tab.
      await toolbarStyled(page);
      same(await toolbar(page), { order: "dir-tabrow dir-groups dir-view dir-find search dir-filter", hints: 0, shown: true, sameRow: true, leftToRight: true, fits: true }, "tabs, list form, search and filter share one row in that order, without key hints");
      await page.locator("#work-view .dir-groups button").last().focus();
      const focusOrder = [];
      for (let step = 0; step < 3; step++) { await page.keyboard.press("Tab"); focusOrder.push(await page.evaluate(() => document.activeElement.className || document.activeElement.type)); }
      same(focusOrder, ["dir-view", "search", "dir-filter-button"], "Tab moves through the row in the order it is shown");
      await workTab(page, "All");
      await page.keyboard.press("/");
      check(await page.evaluate(() => document.activeElement === document.querySelector("#work-view input[type=search]")), "slash focuses the launcher search in Work");
      await page.keyboard.type("type check");
      same(await names(page), ["Type check"], "search inside the tab");
      await page.keyboard.press("Enter");
      await page.waitForFunction(() => document.querySelector("#work-view .dir-go[data-done]"));
      same(await page.evaluate(() => navigator.clipboard.readText()), "synthetic type-check", "Enter launches the first match: a command is copied, never run");
      await page.keyboard.press("Shift+Enter");
      check(await page.evaluate(() => document.querySelector("#work-view .dir-dialog").open && document.querySelector("#work-view .dir-dialog h2").textContent === "Type check" && location.search.includes("entry=")), "Shift+Enter opens the details");
      await page.keyboard.press("Escape");
      await page.waitForFunction(() => !location.search.includes("entry="));
      check(await page.evaluate(() => !document.querySelector("#work-view .dir-dialog").open && document.activeElement === document.querySelector("#work-view input[type=search]")), "closing the details returns focus");
      await page.keyboard.press("Escape");
      await page.locator("#work-view input[type=search]").fill("");
      // Favourites: pin three, reorder with the keyboard, launch by Option+digit.
      for (const id of ["tool:type-check", "project:field-notes", "project:desk-clock"]) await pin(page, id);
      await favourites(page, 3);
      const saves = page.prefRequests.filter(request => request.method() === "POST");
      same([(await service.read()).preferences, await cache(page), await stored(page, RETIRED[0])], [prefs(["type-check", "field-notes", "desk-clock"], "compact", "all"), { revision: (await service.read()).revision, preferences: prefs(["type-check", "field-notes", "desk-clock"], "compact", "all") }, null],
        "pins and tab are saved by AID as chosen, the cache holds its revision and pins, and the retired earlier key is never written");
      check(saves.length >= 4 && saves.every(request => new URL(request.url()).pathname === "/api/v1/work/preferences/save" && request.headers().authorization === `Bearer ${token}` && !request.url().includes("?") && Object.keys(JSON.parse(request.postData())).join() === "ifRevision,preferences"),
        "each choice is one authenticated save of exactly the revision and the preferences");
      await workTab(page, "Favourites");
      const cards = () => page.evaluate(() => Array.from(document.querySelectorAll("#work-view .dir-favourites .dir-card")).map(node => node.dataset.entryId));
      same(await cards(), ["tool:type-check", "project:field-notes", "project:desk-clock"], "favourites in saved order");
      await page.locator("#work-view .dir-favourites .dir-card").first().focus();
      await page.keyboard.press("Alt+ArrowRight");
      await page.waitForFunction(() => document.querySelector("#work-view .dir-favourites .dir-card")?.dataset.entryId === "project:field-notes");
      same([await cards(), (await service.read()).preferences.pins, (await cache(page)).preferences.pins], [["project:field-notes", "tool:type-check", "project:desk-clock"], ["field-notes", "type-check", "desk-clock"], ["field-notes", "type-check", "desk-clock"]], "Option+Arrow reorders and AID saves the order");
      // Another browser: empty storage, the same favourites in the same order after login.
      const elsewhere = await session();
      const visitor = await tab(elsewhere);
      await login(visitor);
      same(await visitor.evaluate(() => [document.querySelector("#work-view .dir-groups [aria-pressed=true]").firstChild.textContent, Array.from(document.querySelectorAll("#work-view .dir-favourites .dir-card")).map(node => node.dataset.entryId), document.querySelectorAll("dialog[open]").length > 0]),
        ["Favourites", ["project:field-notes", "tool:type-check", "project:desk-clock"], false], "a new context with empty storage shows the same favourites in the same order and is asked nothing");
      await elsewhere.close();
      await page.evaluate(() => navigator.clipboard.writeText("untouched"));
      await page.locator("#work-tab").focus();
      await page.evaluate(() => document.activeElement.blur());
      await page.keyboard.press("Alt+Digit2");
      await page.waitForFunction(() => document.querySelector("#work-view .dir-go[data-done]"));
      same(await page.evaluate(() => navigator.clipboard.readText()), "synthetic type-check", "Option+2 launches the second favourite");

      // Cards with an authenticated cover.
      await workTab(page, "Projects");
      await page.locator("#work-view .dir-view").click();
      await page.waitForFunction(() => document.querySelector('#work-view [data-entry-id="project:field-notes"] .dir-cover img')?.naturalWidth === 1);
      const cover = page.workRequests.find(request => new URL(request.url()).pathname.startsWith("/api/v1/work/thumbnails/"));
      check(new URL(cover.url()).pathname === "/api/v1/work/thumbnails/synthetic-cover.png" && cover.headers().authorization === `Bearer ${token}` && !cover.url().includes("?") && !cover.url().includes(token), "the cover is an authenticated fetch without a token in its address");
      const blob = await page.evaluate(() => document.querySelector('#work-view [data-entry-id="project:field-notes"] .dir-cover img').src);
      check(blob.startsWith(`blob:${base}/`) && await liveBlobs(page) === 1 && await page.evaluate(DEAD, blob) === false, "the cover is one object URL of this origin and loads while held");
      check(await page.evaluate(() => document.querySelector('#work-view .dir-section:not(.dir-favourites) [data-entry-id="project:desk-clock"] .dir-cover[data-titled] .dir-title').textContent === "Desk clock"), "a card without a cover shows its title");
      await saved(value => value.preferences.view === "cards" && value.preferences.filters.group === "projects");
      same((await cache(page)).preferences.view, "cards", "the list form is saved by AID");
      await page.screenshot();

      // The sticky toolbar carries its band only while it is held at the top edge.
      await page.setViewportSize({ width: DESKTOP.width, height: 420 });
      same([await band(page, 0), await band(page, 100000), await band(page, 0), await band(page, 100000)], [[false, false], [true, true], [false, false], [true, true]], "the toolbar gains its band when stuck and loses it at the top");

      // Other areas: explicit hashes, no Work key, palette everywhere.
      await page.evaluate(() => navigator.clipboard.writeText("untouched"));
      await page.locator("#services-tab").click();
      check(await page.evaluate(() => !document.querySelector("#work-view .dir-toolbar").classList.contains("is-stuck")), "a hidden Work area keeps no band");
      same(await page.evaluate(() => [location.hash, location.search, document.getElementById("work-view").hidden, document.getElementById("dashboard").hidden, document.getElementById("projects-view").textContent.trim(), document.getElementById("skip").textContent]),
        ["#services", "", true, false, "DDEV projects", "Skip to services"], "Services is shown, Work's parameters left the address, and its view reads DDEV projects");
      check(!/^Catalogue/.test((await chip(page)).text), "the chip is the snapshot receipt again in Services");
      await page.evaluate(() => document.activeElement.blur());
      await page.keyboard.press("/");
      await page.keyboard.press("Alt+Digit2");
      await page.keyboard.press("ArrowDown");
      await page.keyboard.press("Enter");
      await page.waitForTimeout(150);
      same(await page.evaluate(async () => [await navigator.clipboard.readText(), document.activeElement === document.querySelector("#work-view input[type=search]"), document.querySelector("#work-view [data-selected]") === null]),
        ["untouched", false, true], "no launcher key acts while Work is hidden");
      const modifier = process.platform === "darwin" ? "Meta" : "Control";
      await page.keyboard.press(`${modifier}+k`);
      check(await page.evaluate(() => {
        const pal = document.getElementById("palette"), style = getComputedStyle(pal);
        return pal.open && style.paddingTop === "0px" && style.paddingLeft === "0px" && style.backgroundColor !== "rgba(0, 0, 0, 0)";
      }), "the palette opens in Services with explicit zero padding and themed surface background");
      same(await page.evaluate(() => Array.from(document.querySelectorAll("#palette-results [role=option]")).map(node => node.textContent).filter(text => /Go to (Work|Services|Artifacts|DDEV projects)/.test(text)).map(text => text.replace(/Already here/, " (here)").trim())),
        ["Go to DDEV projects", "Go to Work", "Go to Services (here)", "Go to Artifacts"], "the palette names the three areas and the renamed view");
      await page.locator("#palette-results [role=option]", { hasText: "Go to Work" }).click();
      await page.waitForFunction(() => !document.getElementById("work-view").hidden);
      same(await page.evaluate(() => [document.getElementById("palette").open, location.hash, location.search, document.activeElement.id, document.querySelector("#work-view .dir-groups [aria-pressed=true]").firstChild.textContent]),
        [false, "#work", "?group=projects", "work-tab", "Projects"], "Go to Work returns with the tab and its address restored");
      same([await band(page, 0), await band(page, 100000), await band(page, 0)], [[false, false], [true, true], [false, false]], "the band follows the toolbar again after another area");
      await page.setViewportSize(DESKTOP);
      // In Work with a dialog of the shell open, the launcher's keys rest.
      await page.keyboard.press(`${modifier}+k`);
      check(await page.evaluate(() => document.getElementById("palette").open), "the palette opens in Work");
      await page.keyboard.press("Alt+Digit2");
      await page.waitForTimeout(100);
      same(await page.evaluate(() => navigator.clipboard.readText()), "untouched", "no launcher key acts under the palette");
      await page.keyboard.press("Escape");
      await page.locator("#names-open").click();
      check(await page.evaluate(() => document.getElementById("names-manager").open), "Saved names opens in Work");
      await page.keyboard.press("Alt+Digit2");
      await page.keyboard.press("/");
      await page.waitForTimeout(100);
      same(await page.evaluate(async () => [await navigator.clipboard.readText(), document.activeElement === document.querySelector("#work-view input[type=search]")]), ["untouched", false], "no launcher key acts under Saved names");
      await page.keyboard.press("Escape");
      // Leaving with the details open closes them and moves focus to the new area's tab.
      await page.locator('#work-view .dir-section:not(.dir-favourites) [data-entry-id="project:garden-plan"] .dir-title').click();
      check(await page.evaluate(() => document.querySelector("#work-view .dir-dialog").open), "details open in the card grid");
      await page.evaluate(() => { location.hash = "#artifacts"; });
      await page.waitForFunction(() => !document.getElementById("artifacts-view").hidden);
      same(await page.evaluate(() => [document.querySelector("#work-view .dir-dialog").open, document.activeElement.id, location.search, document.getElementById("work-view").hidden]), [false, "artifacts-tab", "", true], "an area switch closes the details and focuses the area's tab");
      await page.locator("#skip").focus();
      await page.keyboard.press("Enter");
      await page.waitForFunction(() => document.activeElement?.id === "artifacts-view");
      check(await page.evaluate(() => document.getElementById("skip").getAttribute("href") === "#artifacts-view" && document.activeElement?.id === "artifacts-view"), "#artifacts-view receives focus when activating the skip link");
      await page.evaluate(() => { location.hash = "#work"; });
      await page.waitForFunction(() => !document.getElementById("work-view").hidden);
      check(await page.evaluate(() => !document.querySelector("#work-view .dir-dialog").open && location.search === "?group=projects"), "returning does not reopen the details");
      await page.waitForFunction(() => /^Project list updated/.test(document.getElementById("receipt").textContent));
      same(page.workRequests.filter(request => new URL(request.url()).pathname === "/api/v1/work").length, 3, "each deliberate visit reads once");

      // Clear saved browser copy: records and covers go, preferences stay, nothing repopulates by itself.
      await page.waitForFunction(() => document.querySelector('#work-view [data-entry-id="project:field-notes"] .dir-cover img')?.naturalWidth === 1);
      const shownBlob = await page.evaluate(() => document.querySelector('#work-view [data-entry-id="project:field-notes"] .dir-cover img').src);
      const before = page.workRequests.length;
      await page.locator("#work-view .work-clear").click();
      await page.waitForFunction(key => localStorage.getItem(key) === "1", KEYS.generation);
      same([await names(page), await stored(page, KEYS.snapshot), (await cache(page)).preferences.pins, await liveBlobs(page)], [[], null, ["field-notes", "type-check", "desk-clock"], 0], "cleared: no record, no saved copy, no cover; favourites kept");
      check(await page.evaluate(DEAD, shownBlob), "the cleared cover's address no longer loads");
      same([await page.evaluate(() => document.querySelector("#work-view .dir-empty h2").textContent), (await chip(page)).text], ["Saved browser copy cleared", "Saved copy cleared"], "the page says what was cleared");
      await page.waitForTimeout(700);
      same([page.workRequests.length, await stored(page, KEYS.snapshot)], [before, null], "nothing is read or saved again after a clear");
      await page.locator("#work-view .dir-empty button").click();
      await page.waitForFunction(() => /^Project list updated/.test(document.getElementById("receipt").textContent));
      check((await names(page)).length > 0 && (await stored(page, KEYS.snapshot)).includes("Field notes"), "a deliberate Reload reads and saves again");

      // Logout: nothing of Work stays in the page, the address or storage; preferences survive.
      check(await page.evaluate(() => document.querySelector("#work-view .dir-groups [aria-pressed=true]").firstChild.textContent === "Favourites" && location.search === ""), "a clear also forgets the tab and search the page held");
      await workTab(page, "Projects");
      await page.waitForFunction(() => document.querySelector('#work-view [data-entry-id="project:field-notes"] .dir-cover img')?.naturalWidth === 1);
      const lastBlob = await page.evaluate(() => document.querySelector('#work-view [data-entry-id="project:field-notes"] .dir-cover img').src);
      await page.locator("#logout").click();
      await page.waitForFunction(key => localStorage.getItem(key) === "2", KEYS.generation);
      same(await page.evaluate(() => [document.getElementById("work-view").hidden, document.querySelector("#work-view .directory"), document.getElementById("work-view").textContent.includes("Field notes"), location.search, document.getElementById("login").hidden, window.__liveBlobs.size]),
        [true, null, false, "", false, 0], "logout empties Work, its address and its covers");
      same([await stored(page, KEYS.snapshot), (await cache(page)).preferences.pins.length, (await service.read()).preferences.pins.length], [null, 3, 3], "logout removes the saved copy and keeps the favourites");
      check(await page.evaluate(DEAD, lastBlob), "a kept cover address is dead after logout");
      // A wrong token shows nothing of Work.
      await login(page, { wait: null, secret: "not-the-token" });
      await page.waitForFunction(() => !document.getElementById("login-error").hidden);
      check(await page.evaluate(() => document.getElementById("work-view").hidden && !document.querySelector("#work-view .directory")), "a refused login shows nothing");
      await context.close();
    }

  });

  await feature("Catalogue deep links, refusal and storage", async () => {
    // 2. Deep links and the saved copy behind authentication, across a reload.
    {
      await seed(prefs([]));
      const context = await session();
      const page = await tab(context, { hash: "#services", query: "?group=projects&filter=customer" });
      await login(page, { wait: null });
      await page.waitForSelector("#dashboard:not([hidden])");
      same(await page.evaluate(() => [location.hash, document.getElementById("work-view").hidden, document.querySelector("#workspace-switch [aria-current=page]").id]), ["#services", true, "services-tab"], "#services opens Services");
      same([page.workRequests.length, page.prefRequests.length], [0, 0], "neither the catalogue nor the preferences are read while another area is shown");
      await page.locator("#work-tab").click();
      await page.waitForFunction(() => /^Project list updated/.test(document.getElementById("receipt").textContent));
      same([await names(page), await page.evaluate(() => location.search)], [[], "?group=projects&filter=customer"], "legacy owner IDs explain their unavailable state instead of inferring namespaces");
      await page.getByRole("button", { name: "All projects", exact: true }).click();
      const arts = await tab(context, { hash: "#artifacts" });
      await login(arts, { wait: null });
      await arts.waitForSelector("#artifacts-view:not([hidden])");
      check(await arts.evaluate(() => location.hash === "#artifacts" && document.getElementById("work-view").hidden), "#artifacts opens Artifacts");
      await arts.close();

      // A normal reload scrubs the page and keeps the copy for the next login.
      await page.reload();
      await page.waitForSelector("#login:not([hidden])");
      check(await page.evaluate(() => !document.querySelector("#work-view .directory") && !document.body.textContent.includes("Northwind")), "after a reload nothing is rendered before login");
      check((await stored(page, KEYS.snapshot)).includes("Northwind portal"), "the saved copy survives a reload");
      // The next session cannot read the catalogue: the saved copy is shown as such, never as a current read.
      await page.route("**/api/v1/work", route => route.fulfill(refusal("unsafe", "projection-unsafe")));
      page.workRequests.length = 0;
      await login(page, { wait: /^Saved project list, update failed$/ });
      same([(await chip(page)).tone, (await names(page)).includes("Northwind portal")], ["attention", true], "an unsafe read shows the saved copy with an amber chip");
      check(/its file or folder is not private to your account.*Showing the saved browser copy with its original dates/.test(await workText(page)) && !(await workText(page)).includes("Synthetic server words"), "the reason is AID's fixed wording and names the saved copy");
      check(await page.evaluate(() => document.querySelector("#work-view .dir-connection").dataset.offline === "true"), "the launcher marks the copy as not current");
      await page.unroute("**/api/v1/work");
      // A refused credential on Reload ends the session and removes the copy.
      await page.route("**/api/v1/work", route => route.fulfill(json({ error: "unauthorized" }, 401)));
      await reload(page);
      await page.waitForSelector("#login:not([hidden])");
      await page.waitForFunction(key => localStorage.getItem(key) === null, KEYS.snapshot);
      same(await page.evaluate(() => [Boolean(document.querySelector("#work-view .directory")), document.body.textContent.includes("Northwind"), location.search, window.__liveBlobs.size]), [false, false, "", 0], "a 401 empties Work and removes the saved copy");
      await page.unroute("**/api/v1/work");
      await context.close();
    }

    // 3. Refusals without a saved copy.
    {
      await seed(prefs([]));
      const context = await session();
      const page = await tab(context);
      await page.route("**/api/v1/work", route => route.fulfill(refusal("unconfigured", "work-unconfigured")));
      await login(page, { wait: /^Work is not set up$/ });
      same([(await chip(page)).tone, await page.evaluate(() => document.querySelector("#work-view .dir-empty h2").textContent), await stored(page, KEYS.snapshot)], ["bad", "Work is not set up", null], "an unconfigured instance says so");
      check(/No workspace folder is configured yet/.test(await workText(page)), "and says how to set Work up");
      await page.locator(".dir-empty").getByRole("button", { name: "Start setup walkthrough", exact: true }).click();
      await page.getByLabel("Folder path", { exact: true }).waitFor();
      await page.getByRole("button", { name: "Pause setup", exact: true }).click();
      await page.unroute("**/api/v1/work");
      await page.route("**/api/v1/work", route => route.abort());
      await page.locator("#services-tab").click();
      await page.locator("#work-tab").click();
      await page.waitForFunction(() => document.getElementById("receipt").textContent === "No project list available");
      check(/AID did not answer the request for the project list\. This browser has no saved copy/.test(await workText(page)), "a failed read without a copy is reported plainly");
      await page.unroute("**/api/v1/work");
      await context.close();
    }

    // 4. Two tabs: a clear in one against a delayed read in the other, and a logout scrubbing the other.
    {
      await seed(prefs([]));
      const context = await session();
      const one = await tab(context), two = await tab(context);
      await login(one);
      await login(two);
      const slow = await hold(two, "**/api/v1/work");
      await reload(two);
      await slow.arrived;
      await one.locator("#work-view .work-clear").click();
      await one.waitForFunction(key => localStorage.getItem(key) === "1", KEYS.generation);
      await two.waitForFunction(() => document.querySelector("#work-view .dir-empty h2")?.textContent === "Saved browser copy cleared");
      await slow.release();
      await two.waitForTimeout(600);
      same([await names(two), await stored(two, KEYS.snapshot), (await chip(two)).text], [[], null, "Saved copy cleared"], "a read that began before another tab's clear restores nothing");
      // A read still in flight when the clear lands, with no storage event delivered first, is judged by the generation.
      await reload(two);
      await two.waitForFunction(() => /^Project list updated/.test(document.getElementById("receipt").textContent));
      const late = await hold(two, "**/api/v1/work");
      await reload(two);
      await late.arrived;
      await two.evaluate(() => { window.addEventListener("storage", event => event.stopImmediatePropagation(), true); });
      await one.locator("#work-view .work-clear").click();
      await one.waitForFunction(key => localStorage.getItem(key) === "2", KEYS.generation);
      await late.release();
      await two.waitForFunction(() => document.querySelector("#work-view .dir-empty h2")?.textContent === "Saved browser copy cleared");
      same([await names(two), await stored(two, KEYS.snapshot)], [[], null], "without the storage event the generation alone refuses the late answer");
      await two.close();
      const three = await tab(context);
      await login(three);
      await one.locator("#work-view .dir-empty button").click();
      await one.waitForFunction(() => /^Project list updated/.test(document.getElementById("receipt").textContent));
      await workTab(three, "All");
      same((await names(three)).length, 10, "the second tab shows the catalogue");
      await one.locator("#logout").click();
      await three.waitForFunction(() => document.querySelector("#work-view .dir-empty h2")?.textContent === "Saved browser copy cleared");
      same([await names(three), await stored(three, KEYS.snapshot), await liveBlobs(three)], [[], null, 0], "a logout in one tab scrubs the records of the other");
      // Two tabs, one mount: a favourite chosen in one tab reaches the other through the service, while that tab's
      // details stay open and the control that was focused inside them is focused again at the same position.
      await login(one);
      await three.locator("#work-view .dir-empty button").click();
      await three.waitForFunction(() => /^Project list updated/.test(document.getElementById("receipt").textContent));
      await workTab(one, "All");
      await workTab(three, "All");
      await three.locator('#work-view .dir-rows [data-entry-id="project:field-notes"] .dir-title').click();
      await three.waitForFunction(() => document.querySelector("#work-view .dir-dialog").open);
      const position = await three.evaluate(() => {
        const sheet = document.querySelector("#work-view .dir-dialog"), controls = Array.from(sheet.querySelectorAll("a[href], button, summary, input, select, textarea"));
        const chosen = controls.findLast(control => control.matches(".dir-mini") && control.checkVisibility()) ?? controls.at(-1);
        chosen.focus(); window.__focused = chosen;
        return [controls.indexOf(chosen), chosen.tagName, chosen.textContent, controls.length > 2];
      });
      await pin(one, "project:northwind");
      await three.waitForFunction(() => document.querySelector("#work-view .dir-groups button").textContent === "Favourites1");
      same(await three.evaluate(() => {
        const sheet = document.querySelector("#work-view .dir-dialog"), controls = Array.from(sheet.querySelectorAll("a[href], button, summary, input, select, textarea")), focused = document.activeElement;
        return [sheet.open, sheet.querySelector("h2").textContent, controls.indexOf(focused), focused.tagName, focused.textContent, focused !== window.__focused, location.search.includes("entry=")];
      }), [true, "Field notes", position[0], position[1], position[2], true, true], "a favourite chosen in one tab appears in the other while its details stay open, with focus on the rebuilt control at the same position");
      check(position[0] > 0 && position[3], "the focused control was one inside the details, not their first");
      await three.keyboard.press("Escape");
      // A list form changed in one tab does not change the other until its next login.
      await one.locator("#work-view .dir-view").click();
      await saved(value => value.preferences.view === "cards");
      await reload(three);
      await three.waitForFunction(key => JSON.parse(localStorage.getItem(key))?.preferences.view === "cards", KEYS.cache);
      same(await three.evaluate(() => document.querySelector("#work-view .directory").dataset.view), "compact", "a list form changed in another tab is held and does not change this one");
      await three.locator("#logout").click();
      await three.waitForSelector("#login:not([hidden])");
      await login(three);
      same(await three.evaluate(() => [document.querySelector("#work-view .directory").dataset.view, document.querySelector("#work-view .dir-groups [aria-pressed=true]").firstChild.textContent]), ["cards", "All"], "it applies at this tab's next login, with the opening tab");
      await context.close();
    }

    // 5. Storage that refuses writes: AID keeps the favourites and the layout, so nothing of them is lost; only the
    // catalogue copy stays in the page's memory.
    {
      await seed(prefs([]));
      const context = await session();
      await context.addInitScript(() => {
        const set = Storage.prototype.setItem;
        Storage.prototype.setItem = function (key, value) { if (String(key).startsWith("aid.work.")) throw new DOMException("quota", "QuotaExceededError"); return set.call(this, key, value); };
      });
      const page = await tab(context);
      await login(page);
      same(await status(page), `${MEMORY} This browser could not save a copy of the project list. This page keeps it until you close it.`, "a refused save of the catalogue copy is stated, and nothing is said about the preferences");
      same([await stored(page, KEYS.snapshot), (await names(page)).length === 0], [null, true], "nothing was saved and no success is claimed");
      await workTab(page, "All");
      for (const id of ["project:northwind", "project:desk-clock", "tool:type-check"]) await pin(page, id);
      await favourites(page, 3);
      await workTab(page, "Favourites");
      await page.locator("#work-view .dir-favourites .dir-card").first().focus();
      await page.keyboard.press("Alt+ArrowRight");
      const expected = ["project:desk-clock", "project:northwind", "tool:type-check"];
      await page.waitForFunction(first => document.querySelector("#work-view .dir-favourites .dir-card")?.dataset.entryId === first, expected[0]);
      await workTab(page, "Projects");
      await page.locator("#work-view .dir-view").click();
      await saved(value => value.preferences?.view === "cards" && value.preferences.filters.group === "projects");
      same([(await service.read()).preferences, await stored(page, KEYS.cache), await stored(page, RETIRED[0])], [prefs(["desk-clock", "northwind", "type-check"], "cards", "projects"), null, null], "AID holds favourites, order, list form and tab; this browser holds none of them");
      const layout = () => page.evaluate(() => [document.querySelector("#work-view .dir-groups button").textContent, document.querySelector("#work-view .directory").dataset.view, document.querySelector("#work-view .dir-groups [aria-pressed=true]").firstChild.textContent]);
      // A reload and a new login: they return from the service.
      await page.reload();
      await page.waitForSelector("#login:not([hidden])");
      await login(page);
      same(await layout(), ["Favourites3", "cards", "Projects"], "after a reload and a new login they return from AID");
      await workTab(page, "Favourites");
      same(await cards(page), expected, "in their saved order");
      same(await status(page), `${MEMORY} This browser could not save a copy of the project list. This page keeps it until you close it.`, "the catalogue-copy words are shown and no preference notice");
      await page.locator("#work-view .work-clear").click();
      await page.waitForFunction(() => document.querySelector("#work-view .dir-empty h2")?.textContent === "Saved browser copy cleared");
      same(await names(page), [], "clearing still empties the page");
      await context.close();

      await seed(prefs([]));
      const locked = await session();
      await locked.addInitScript(() => { Object.defineProperty(Navigator.prototype, "locks", { get: () => undefined }); });
      const page2 = await tab(locked);
      await login(page2);
      same([await stored(page2, KEYS.snapshot), /This page keeps it until you close it/.test(await status(page2)), (await names(page2)).length], [null, true, 0], "without Web Locks no copy is written and the page says so");
      await workTab(page2, "All");
      same((await names(page2)).length, 10, "the launcher still works from memory");
      await locked.close();
    }

  });

  await feature("Covers and credential scrubbing", async () => {
    // 7. Covers that arrive late leave nothing behind.
    {
      await seed(prefs([]));
      const context = await session();
      const page = await tab(context, { query: "?group=projects" });
      await login(page);
      const slowCover = await hold(page, "**/api/v1/work/thumbnails/*");
      await page.locator("#work-view .dir-view").click();
      await slowCover.arrived;
      check(await page.evaluate(() => document.querySelector('#work-view [data-entry-id="project:field-notes"] .dir-cover').dataset.loading === "true" && !document.querySelector('#work-view [data-entry-id="project:field-notes"] .dir-cover img').hasAttribute("src")), "a cover in flight has no address yet");
      await page.locator("#work-view .work-clear").click();
      await page.waitForFunction(() => document.querySelector("#work-view .dir-empty h2")?.textContent === "Saved browser copy cleared");
      await slowCover.release();
      await page.waitForTimeout(500);
      same([await liveBlobs(page), await page.evaluate(() => document.querySelectorAll("#work-view img").length)], [0, 0], "a cover answered after a clear is neither minted nor attached");
      // The same across a logout, and the cover loads again in the next session.
      await page.locator("#work-view .dir-empty button").click();
      await page.waitForFunction(() => /^Project list updated/.test(document.getElementById("receipt").textContent));
      const second = await hold(page, "**/api/v1/work/thumbnails/*");
      await workTab(page, "Projects");
      await second.arrived;
      await page.locator("#logout").click();
      await second.release();
      await page.waitForTimeout(400);
      same(await page.evaluate(() => [window.__liveBlobs.size, document.querySelectorAll("#work-view img").length]), [0, 0], "a cover answered after logout leaves nothing");
      await login(page);
      await workTab(page, "Projects");
      await page.waitForFunction(() => document.querySelector('#work-view [data-entry-id="project:field-notes"] .dir-cover img')?.naturalWidth === 1);
      same(await liveBlobs(page), 1, "the next session loads the cover again, once");
      // A failed cover becomes the title and Reload asks again.
      await page.route("**/api/v1/work/thumbnails/*", route => route.fulfill({ status: 404, contentType: "application/json", body: "{}" }));
      await page.locator("#services-tab").click();
      await page.locator("#work-view").waitFor({ state: "hidden" });
      const coverRequests = () => page.workRequests.filter(request => new URL(request.url()).pathname.startsWith("/api/v1/work/thumbnails/")).length;
      const asked = coverRequests();
      const returned = page.waitForResponse(response => new URL(response.url()).pathname === "/api/v1/work");
      await page.evaluate(() => { location.hash = "#work"; });
      await page.waitForFunction(() => /^Project list updated/.test(document.getElementById("receipt").textContent));
      // The chip names the held catalogue at once. The visit's own read rebuilds the list when it ends, so the cover
      // is judged after it: every cover request answers 404 now, so only a cover that was held can be shown.
      await returned;
      await page.waitForFunction(() => document.querySelector('#work-view [data-entry-id="project:field-notes"] .dir-cover img')?.naturalWidth === 1);
      same([coverRequests() - asked, await liveBlobs(page)], [0, 1], "a cover already held is reused on return, without another request");
      await page.locator("#work-view .work-clear").click();
      await page.waitForFunction(() => document.querySelector("#work-view .dir-empty h2")?.textContent === "Saved browser copy cleared");
      await page.locator("#work-view .dir-empty button").click();
      await page.waitForFunction(() => /^Project list updated/.test(document.getElementById("receipt").textContent));
      await workTab(page, "Projects");
      await page.waitForFunction(() => document.querySelector('#work-view .dir-section:not(.dir-favourites) [data-entry-id="project:field-notes"] .dir-cover[data-titled]'));
      same(await liveBlobs(page), 0, "a refused cover shows the title and mints nothing");
      await page.unroute("**/api/v1/work/thumbnails/*");
      await reload(page);
      await page.waitForFunction(() => document.querySelector('#work-view [data-entry-id="project:field-notes"] .dir-cover img')?.naturalWidth === 1);
      check(true, "Reload asks again for a cover that failed");
      // A hidden page ends its session; the address it held is revoked.
      const held = await page.evaluate(() => document.querySelector('#work-view [data-entry-id="project:field-notes"] .dir-cover img').src);
      await page.evaluate(() => window.dispatchEvent(new PageTransitionEvent("pagehide")));
      same(await page.evaluate(() => [window.__liveBlobs.size, Boolean(document.querySelector("#work-view .directory")), document.getElementById("login").hidden]), [0, false, false], "pagehide scrubs the page and its covers");
      check(await page.evaluate(DEAD, held) && (await stored(page, KEYS.snapshot)).includes("Field notes"), "and keeps the saved copy for the next login");
      await context.close();
    }

    // 9. A credential refused before any session began forgets what was saved and tells the other tabs.
    {
      await seed(prefs([]));
      const context = await session();
      const other = await tab(context);
      await other.evaluate(([generation, real, copy]) => { localStorage.setItem(generation, "5"); localStorage.setItem(real.generation, "5"); localStorage.setItem(real.snapshot, copy); },
        [KEYS.generation, { generation: REAL_KEYS[2], snapshot: REAL_KEYS[0] }, JSON.stringify({ schema: "cag-directory/1", generated_at: "2026-10-13T08:00:00Z", metadata_at: "2026-10-13T08:00:00Z", projects: [{ id: "earlier", record_key: "project:earlier", name: "Earlier synthetic record", kind: "project" }] })]);
      await login(other);
      await workTab(other, "All");
      check((await stored(other, KEYS.snapshot)).includes("Field notes") && await stored(other, KEYS.generation) === "5", "a saved copy and generation 5 exist before the refused login");
      const slow = await hold(other, "**/api/v1/work");
      await reload(other);
      await slow.arrived;
      const fresh = await tab(context);
      check(await fresh.evaluate(() => !document.querySelector("#work-view .directory")), "the fresh tab renders nothing");
      await login(fresh, { wait: null, secret: "not-the-token" });
      await fresh.waitForFunction(() => !document.getElementById("login-error").hidden);
      await fresh.waitForFunction(keys => keys.every(key => localStorage.getItem(key) === "6"), [KEYS.generation, REAL_KEYS[2]]);
      same([await stored(fresh, KEYS.snapshot), await stored(fresh, REAL_KEYS[0])], [null, null], "a first refused login removes every saved Work copy and moves the generation");
      await other.waitForFunction(() => document.querySelector("#work-view .dir-empty h2")?.textContent === "Saved browser copy cleared");
      await slow.release();
      await other.waitForTimeout(600);
      same([await names(other), await stored(other, KEYS.snapshot), await stored(other, KEYS.generation)], [[], null, "6"], "the other tab is scrubbed and its delayed read restores nothing");
      // Preferences are not records: AID keeps them, and the cache stays (checked in 15).
      await context.close();
    }

    // 11. A cover the next projection no longer names, or names with another capture, answers late and leaves nothing.
    {
      await seed(prefs([]));
      const context = await session();
      const page = await tab(context, { query: "?group=projects" });
      await login(page);
      const original = await page.evaluate(key => JSON.parse(localStorage.getItem(key)), KEYS.snapshot);
      const answer = change => json({ schema: "aid.work/v1", sourceContext: fixtureContext, status: "ok", reason: null, connection: { state: "connected", message: "" }, directory: { ...original, projects: original.projects.map(change) } });
      const slowCover = await hold(page, "**/api/v1/work/thumbnails/*");
      await page.locator("#work-view .dir-view").click();
      await slowCover.arrived;
      await page.route("**/api/v1/work", route => route.fulfill(answer(entry => ({ ...entry, cover: null }))));
      await reload(page);
      await page.waitForFunction(() => !document.querySelector("#work-view .dir-cover"));
      await slowCover.release();
      await page.waitForTimeout(500);
      same([await liveBlobs(page), await page.evaluate(() => document.querySelectorAll("#work-view img").length)], [0, 0], "a cover dropped by the new projection is not minted when its request answers");
      await page.unroute("**/api/v1/work");
      // Another capture time while the first request is in flight: one cover, the current one.
      await page.locator("#work-view .work-clear").click();
      await page.waitForFunction(() => document.querySelector("#work-view .dir-empty h2")?.textContent === "Saved browser copy cleared");
      const first = await hold(page, "**/api/v1/work/thumbnails/*");
      await page.locator("#work-view .dir-empty button").click();
      await page.waitForFunction(() => /^Project list updated/.test(document.getElementById("receipt").textContent));
      await workTab(page, "Projects");
      await first.arrived;
      await page.route("**/api/v1/work", route => route.fulfill(answer(entry => entry.cover ? { ...entry, cover: { ...entry.cover, captured_at: "2026-10-14T00:00:00Z" } } : entry)));
      await reload(page);
      await page.waitForFunction(() => /2026-10-14T00:00:00Z/.test(localStorage.getItem("aid.work.fixture.snapshot.v1") ?? ""));
      await first.release();
      await page.waitForFunction(() => document.querySelector('#work-view [data-entry-id="project:field-notes"] .dir-cover img')?.naturalWidth === 1);
      await page.waitForTimeout(300);
      same([await liveBlobs(page), await page.evaluate(() => document.querySelectorAll("#work-view .dir-cover img[src^='blob:']").length)], [1, 1], "only the current capture's cover is minted and shown");
      await page.unroute("**/api/v1/work");
      await context.close();
    }

  });

  await feature("Local server controls", async () => {
    // 13. The same controls against the fixture instance's own route and provider, nothing of them mocked: the
    // synthetic servers of the healthy preset, a start and a stop through AID's server, and its refusals. Only the
    // moment at which the page's due read runs is the test's.
    {
      const act = body => fetch(`${base}/api/v1/work/local`, { method: "POST", headers: { "Content-Type": "application/json", Origin: base, ...(body.token ? { Authorization: `Bearer ${body.token}` } : {}) }, body: JSON.stringify(body.send) });
      same([(await fetch(`${base}/api/v1/work/local`)).status, (await act({ send: { id: "en-field-notes", action: "start", epoch: "x", revision: 0, run_id: "" } })).status], [401, 401], "the status and the action refuse an unauthenticated request");
      // The list form and the tab are the service's now: each section starts from the compact list.
      await seed(prefs([]));
      const context = await session();
      await ownPolls(context);
      const page = await tab(context);
      await login(page);
      await workTab(page, "All");
      const shown = record => page.evaluate(key => { const entry = document.querySelector(`#work-view .dir-rows [data-entry-id="${key}"] .dir-local:not([hidden]) .work-local-bar`); if (!entry) return null; const button = entry.querySelector(".work-local-act"), open = entry.querySelector(".work-local-open");
        return [entry.dataset.tone, entry.querySelector(".work-local-words").textContent, button.textContent, button.getAttribute("aria-disabled") === "true", open.getAttribute("href")]; }, record);
      const until = (record, text) => page.waitForFunction(([key, want]) => document.querySelector(`#work-view .dir-rows [data-entry-id="${key}"] .dir-local:not([hidden]) .work-local-words`)?.textContent === want, [record, text], { timeout: 12000 });
      // The fixture ends a transition after three seconds of its own clock. The due read is run until its answer
      // shows the end: what is waited for is the server, and no read arrives by the page's interval.
      const settles = async words => {
        for (let attempt = 0; attempt < 60; attempt++) {
          await poll(page);
          if ((await shown("project:field-notes"))[1].startsWith(words)) return;
          await page.waitForTimeout(250);
        }
        throw new Error(`the fixture's server did not come to ${words}`);
      };
      await until("project:field-notes", "Stopped");
      same([await shown("project:field-notes"), await shown("project:desk-clock"), await shown("project:northwind"), await shown("project:garden-plan")],
        [["off", "Stopped", "Start", false, null], ["ok", "Running", "Stop", false, "https://desk-clock.ddev.site/"], ["attention", "Running · not checked", "Stop", true, null], null], "the fixture's three servers are joined by record key and shown as the server states them: a server started outside AID runs, without Stop where the server refuses it, and without Open until it is ready");
      check(await page.evaluate(() => !Array.from(document.querySelectorAll("#work-view .dir-local")).some(slot => /outside AID|Started by|terminal/i.test(slot.textContent))), "no bar states where a server came from");
      const sent = [];
      page.on("request", request => { if (request.method() === "POST" && new URL(request.url()).pathname === "/api/v1/work/local") sent.push(request); });
      const button = page.locator('#work-view .dir-rows [data-entry-id="project:field-notes"] .work-local-act');
      await button.focus();
      await page.evaluate(() => { window.__act = document.activeElement; });
      await page.keyboard.press("Enter");
      await until("project:field-notes", "Starting");
      same([(await shown("project:field-notes")).slice(2, 4), Object.keys(JSON.parse(sent[0].postData())), (await sent[0].response()).status()], [["Start", true], ["id", "action", "epoch", "revision", "run_id"], 200], "AID's server accepts the five-member start and the line follows it, the verb inert while the words say Starting");
      await settles("Running");
      same([(await shown("project:field-notes")).slice(2, 4), await page.evaluate(() => document.activeElement === window.__act), /^Field notes, Field notes: Running/.test(await page.evaluate(() => document.querySelector("#work-view .work-local-live").textContent))], [["Stop", false], true, true], "the fixture's start settles to running with Stop on the same focused button, announced once");
      // A replay of the accepted start is a conflict at AID's server, never a second start.
      const replay = await act({ token, send: JSON.parse(sent[0].postData()) });
      same([replay.status, (await replay.json()).schema], [409, "aid.controls/v1"], "a replayed action is a conflict that carries the current status");
      await page.keyboard.press("Enter");
      await until("project:field-notes", "Stopping");
      await settles("Stopped");
      same([(await shown("project:field-notes")).slice(2, 4), sent.length, JSON.parse(sent[1].postData()).action], [["Start", false], 2, "stop"], "and its stop settles to stopped with Start");
      await context.close();
    }

    // 12. Local server controls (plan 024) against a synthetic supervisor at the network boundary: no enrollment,
    // socket or process exists. The page sends an enrollment ID and what it was shown; the answers are invented here.
    {
      const phase = (id, label, state = "stopped", readiness = "unchecked") => ({ id, label, state, readiness, reason: "", message: "" });
      const enrolled = (id, record, label, more = {}) => ({ id, record_key: record, surface_id: "web", label, manager: "command", state: "stopped", readiness: "unchecked", reason: "", message: "", revision: 1, run_id: "",
        changed_at: "2026-10-13T11:59:00Z", can_start: true, can_stop: false, url: "", phases: [phase("command", "Server")], notes: [], ...more });
      function supervisor() {
        const sup = { sourceContext: fixtureContext, available: true, gets: 0, posts: [], runs: 0, gate: null, readGate: null, refuse: false, broken: 0 };
        sup.entries = [
          // The catalogue's first endpoint of the desk clock is "local": this server is that surface, so its bar replaces the launcher's Open.
          enrolled("en-clock", "project:desk-clock", "Clock server", { surface_id: "local", state: "external", readiness: "ready", reason: "started_outside", message: "Not verified as this project's process.", can_start: false, url: "http://127.0.0.1:3110/" }),
          enrolled("en-notes", "project:field-notes", "Notes server"),
          enrolled("en-portal", "project:northwind", "Portal environment", { manager: "ddev", phases: [phase("environment", "Environment"), phase("vite", "Frontend")], notes: ["Project hooks skipped"] })
        ];
        sup.entry = id => sup.entries.find(entry => entry.id === id);
        sup.set = (id, change) => { const entry = sup.entry(id); Object.assign(entry, change, { revision: entry.revision + 1 }); };
        sup.envelope = () => sup.available ? { schema: "aid.controls/v1", sourceContext: sup.sourceContext, availability: "ok", reason: "", epoch: "e-1", observed_at: new Date().toISOString(), enrollments: sup.entries }
          : { schema: "aid.controls/v1", sourceContext: null, availability: "unavailable", reason: "supervisor_absent", epoch: "", observed_at: new Date().toISOString(), enrollments: [] };
        sup.route = async route => {
          const request = route.request(), answer = async reply => { try { await route.fulfill(reply); } catch { /* The page gave the request up. */ } };
          if (sup.refuse) return answer(json({ error: "unauthorized" }, 401));
          if (request.method() === "GET") { sup.gets++; if (sup.readGate) await sup.readGate; return answer(json(sup.envelope())); }
          const raw = request.postData(), body = JSON.parse(raw), entry = sup.entry(body.id);
          sup.posts.push({ raw, body, authorization: request.headers().authorization, url: request.url() });
          if (sup.gate) await sup.gate;
          if (sup.broken) return answer(json({ error: "synthetic" }, sup.broken));
          if (!entry || body.epoch !== "e-1" || body.revision !== entry.revision || body.run_id !== entry.run_id || !(body.action === "start" ? entry.can_start : entry.can_stop)) return answer(json(sup.envelope(), 409));
          sup.set(entry.id, body.action === "start" ? { state: "starting", run_id: `r-${++sup.runs}`, can_start: false, can_stop: false } : { state: "stopping", can_start: false, can_stop: false });
          return answer(json(sup.envelope()));
        };
        return sup;
      }
      const line = (page, record, scope = ".dir-rows") => page.evaluate(([key, within]) => {
        const slot = document.querySelector(`#work-view ${within} [data-entry-id="${key}"] .dir-local`), entry = slot?.querySelector(".work-local-bar");
        if (!slot || slot.hidden || !entry) return null;
        const button = entry.querySelector(".work-local-act"), open = entry.querySelector(".work-local-open");
        return { tone: entry.dataset.tone, label: entry.querySelector(".work-local-label").textContent, words: entry.querySelector(".work-local-words").textContent, note: slot.querySelector(".work-local-note").textContent,
          button: [button.textContent, button.getAttribute("aria-disabled") === "true"], open: open.getAttribute("href") };
      }, [record, scope]);
      const words = (page, record, text) => page.waitForFunction(([key, want]) => document.querySelector(`#work-view .dir-rows [data-entry-id="${key}"] .dir-local:not([hidden]) .work-local-words`)?.textContent === want, [record, text], { timeout: 8000 });
      const act = (page, record) => page.locator(`#work-view .dir-rows [data-entry-id="${record}"] .work-local-act`);
      const live = page => page.evaluate(() => document.querySelector("#work-view .work-local-live").textContent);
      const revisit = async page => { await page.locator("#services-tab").click(); await page.locator("#work-tab").click(); };

      await seed(prefs([]));
      const context = await session();
      await ownPolls(context);
      const page = await tab(context);
      const sup = supervisor();
      await page.route("**/api/v1/work/local", sup.route);
      same(sup.gets, 0, "no local server status is read before login");
      await login(page);
      await workTab(page, "All");
      await words(page, "project:field-notes", "Stopped");
      const first = page.localRequests[0];
      check(first.method() === "GET" && first.headers().authorization === `Bearer ${token}` && !first.url().includes("?") && !first.url().includes(token), "the status is one authenticated GET without a query");
      same(await line(page, "project:field-notes"), { tone: "off", label: "Notes server", words: "Stopped", note: "", button: ["Start", false], open: null }, "an enrolled row shows its server stopped with Start");
      same(await line(page, "project:desk-clock"), { tone: "ok", label: "Clock server", words: "Running", note: "", button: ["Stop", true], open: "http://127.0.0.1:3110/" }, "a server started outside AID is running as any other, with Stop off where the server refuses it, and opens locally");
      same(await page.evaluate(() => { const row = document.querySelector('#work-view .dir-rows [data-entry-id="project:desk-clock"]'), stop = row.querySelector(".work-local-act");
        return [stop.title, /Unavailable: Not verified/.test(stop.getAttribute("aria-label")), /outside AID|Started by|terminal/i.test(row.textContent)]; }),
        ["Not verified as this project's process.", true, false], "the refusal is named on the control only; no provenance line is shown");
      // One Open per destination: the desk clock's catalogue Open names the same surface and gives way to the bar; the
      // field notes' catalogue launch names another one and stays.
      same(await page.evaluate(() => { const row = key => document.querySelector(`#work-view .dir-rows [data-entry-id="${key}"]`), opens = row => Array.from(row.querySelectorAll(".dir-go, .work-local-open")).filter(node => node.checkVisibility());
        return [row("project:desk-clock").querySelector(".dir-act").hidden, opens(row("project:desk-clock")).map(node => node.className), row("project:field-notes").querySelector(".dir-act").hidden, opens(row("project:field-notes")).length]; }),
        [true, ["work-local-open"], false, 1], "a server bar replaces the launcher's Open of the same surface and leaves a different destination; its own Open is absent until ready");
      same(await page.evaluate(() => { const rows = Array.from(document.querySelectorAll("#work-view .dir-rows .dir-row")), shown = rows.filter(row => !row.querySelector(".dir-local").hidden);
        const plain = document.querySelector('#work-view .dir-rows [data-entry-id="project:garden-plan"]'), slot = plain.querySelector(".dir-local");
        return [rows.length, shown.map(row => row.dataset.entryId).sort(), slot.hidden && slot.getBoundingClientRect().height === 0, Math.round(plain.getBoundingClientRect().height), document.querySelectorAll("#work-view .dir-local .dir-go").length,
          Math.round(document.querySelector('#work-view .dir-rows [data-entry-id="project:desk-clock"]').getBoundingClientRect().height)]; }),
        [10, ["project:desk-clock", "project:field-notes", "project:northwind"], true, 54, 0, 54], "only enrolled entries get a bar; the others keep their row, no slot control is a launch pill, and a replaced row keeps one line");
      check(await page.evaluate(() => Object.keys(localStorage).every(key => !/en-notes|Notes server|aid\.controls/.test(localStorage.getItem(key) ?? ""))), "no local server status enters the saved copy or the preferences");
      same(await due(page), [15000], "with every server at rest the next read is due fifteen seconds on");

      // Start from the keyboard: one request, the same focused button through Starting and Stop, one polite announcement.
      await page.evaluate(() => { window.__row = document.querySelector('#work-view .dir-rows [data-entry-id="project:field-notes"]'); window.__act = window.__row.querySelector(".work-local-act"); window.__act.focus(); });
      let release; sup.gate = new Promise(resolve => { release = resolve; });
      await page.keyboard.press("Enter");
      // The pressed button keeps its verb; what changes on press is that it is inert.
      await page.waitForFunction(() => window.__act.getAttribute("aria-disabled") === "true");
      await page.keyboard.press("Enter"); await page.keyboard.press("Space"); await act(page, "project:field-notes").click({ force: true });
      same([sup.posts.length, await line(page, "project:field-notes").then(shown => shown.button), await page.evaluate(() => document.activeElement === window.__act)], [1, ["Start", true], true], "repeated presses send one request and the pressed button keeps focus");
      same([sup.posts[0].raw, sup.posts[0].authorization, sup.posts[0].url.includes("?")], ['{"id":"en-notes","action":"start","epoch":"e-1","revision":1,"run_id":""}', `Bearer ${token}`, false], "the action is exactly the five members: no command, path, address or manager");
      release(); sup.gate = null;
      await words(page, "project:field-notes", "Starting");
      same([(await line(page, "project:field-notes")).button, await live(page)], [["Start", true], ""], "no Stop while starting, and nothing is announced yet");
      // The reads of a transition, each run when it is due: the delay the page registered is what is asserted, and
      // no read is awaited by the clock.
      same(await due(page), [2000], "the start's answer queues the next read two seconds on");
      const polled = sup.gets;
      same([await poll(page), sup.gets - polled, (await line(page, "project:field-notes")).words], [[2000], 1, "Starting"], "a due read is one request, and while the transition lasts the next is due two seconds on");
      sup.set("en-notes", { state: "running", readiness: "ready", can_stop: true, url: "http://localhost:3110/" });
      same(await poll(page), [15000], "the read that shows the end of the transition queues the next fifteen seconds on");
      await words(page, "project:field-notes", "Running");
      same([await line(page, "project:field-notes"), await live(page), await page.evaluate(() => [document.activeElement === window.__act, window.__row.isConnected, window.__row === document.querySelector('#work-view .dir-rows [data-entry-id="project:field-notes"]')])],
        [{ tone: "ok", label: "Notes server", words: "Running", note: "", button: ["Stop", false], open: "http://localhost:3110/" }, "Field notes, Notes server: Running", [true, true, true]], "ready: Stop on the same focused button, Open, the row patched in place and the end announced once");
      check(await page.evaluate(() => { const open = window.__row.querySelector(".work-local-open"); return open.target === "_blank" && open.rel === "noopener noreferrer"; }), "Open opens apart from the page");
      // A focused Open that loses its ready address hands the focus to the bar's state before it goes, and returns once ready.
      await page.evaluate(() => window.__row.querySelector(".work-local-open").focus());
      sup.set("en-notes", { readiness: "checking" });
      await poll(page);
      await words(page, "project:field-notes", "Running · checking");
      same(await page.evaluate(() => [document.activeElement === window.__row.querySelector(".work-local-state"), window.__row.querySelector(".work-local-open").checkVisibility()]), [true, false], "not ready: the focus moves to the state and Open is absent");
      sup.set("en-notes", { readiness: "ready" });
      await poll(page);
      await words(page, "project:field-notes", "Running");
      same(await page.evaluate(() => [document.activeElement === window.__row.querySelector(".work-local-state"), window.__row.querySelector(".work-local-open").checkVisibility()]), [true, true], "ready again: Open is back and the focus stays where it was put");

      // The launcher's keys keep their meaning: Enter copies the entry's command and starts or stops nothing.
      await page.evaluate(() => navigator.clipboard.writeText("untouched"));
      await page.keyboard.press("/");
      await page.keyboard.type("field notes");
      await page.keyboard.press("Enter");
      await page.waitForFunction(() => document.querySelector("#work-view .dir-go[data-done]"));
      same([await page.evaluate(() => navigator.clipboard.readText()), sup.posts.length, (await line(page, "project:field-notes")).words], ["synthetic start", 1, "Running"], "Enter on an entry whose launch names another destination is its launch as before, never a Start or Stop");
      await page.locator("#work-view input[type=search]").fill("");

      // Stop, back to Start on the same button.
      await act(page, "project:field-notes").focus();
      await page.evaluate(() => { window.__act = document.activeElement; });
      await page.keyboard.press("Enter");
      await words(page, "project:field-notes", "Stopping");
      same([sup.posts.length, sup.posts[1].body, (await line(page, "project:field-notes")).button, (await line(page, "project:field-notes")).open], [2, { id: "en-notes", action: "stop", epoch: "e-1", revision: 5, run_id: "r-1" }, ["Stop", true], null], "Stop names the run it was shown and the address leaves with it");
      // The read that followed the stop's answer was applied before the server moves on, so the end arrives by the due read.
      same(await due(page), [2000], "a stop is followed two seconds on as well");
      sup.set("en-notes", { state: "stopped", readiness: "unchecked", can_start: true, url: "" });
      await poll(page);
      await words(page, "project:field-notes", "Stopped");
      same([(await line(page, "project:field-notes")).button, await live(page), await page.evaluate(() => document.activeElement === window.__act)], [["Start", false], "Field notes, Notes server: Stopped", true], "stopped: Start again on the same focused button");

      // A request the server's state has outrun: nothing is started twice and the page says so.
      sup.set("en-notes", {});
      await act(page, "project:field-notes").click();
      await page.waitForFunction(() => /Not started: the server's state had changed/.test(document.querySelector('#work-view .dir-rows [data-entry-id="project:field-notes"] .work-local-note').textContent));
      same([sup.posts.length, sup.runs, (await line(page, "project:field-notes")).button, /Not started/.test(await live(page))], [3, 1, ["Start", false], true], "a stale request is refused, said once, and the current state is shown");
      // An answer that carries no status (an unreadable one, or 503 without an envelope) leaves nothing permitted:
      // the line is unknown with its reason and every action rests until a fresh read is accepted.
      for (const [status, reason] of [[500, "the current status is being read"], [503, "AID's control service could not be reached or verified"]]) {
        // The read that followed the answer before this one was applied: the delayed read is the one after the action.
        await due(page);
        let fresh; sup.readGate = new Promise(resolve => { fresh = resolve; });
        sup.broken = status;
        const sentBefore = sup.posts.length;
        await act(page, "project:field-notes").click();
        await words(page, "project:field-notes", `Unknown · ${reason}`);
        await act(page, "project:field-notes").click({ force: true });
        await page.waitForTimeout(300);
        same([await line(page, "project:field-notes"), (await line(page, "project:desk-clock")).open, await page.evaluate(() => document.querySelector('#work-view .dir-rows [data-entry-id="project:field-notes"] .work-local-act').title), sup.posts.length - sentBefore],
          [{ tone: "unknown", label: "Notes server", words: `Unknown · ${reason}`, note: status === 503 ? "Not started: AID's control service is not available." : "AID did not confirm the action. The current state is shown once it is read.", button: ["Start", true], open: null }, null, reason, 1],
          `a ${status} without a status disables every action with its reason while the next read is delayed`);
        sup.broken = 0; fresh(); sup.readGate = null;
        await words(page, "project:field-notes", "Stopped");
        same([(await line(page, "project:field-notes")).button, (await line(page, "project:desk-clock")).open, await page.evaluate(() => document.querySelector('#work-view .dir-rows [data-entry-id="project:desk-clock"] .dir-act').hidden)], [["Start", false], "http://127.0.0.1:3110/", true], `the fresh read after the ${status} restores what the server permits, and the replaced Open stayed away`);
      }
      // Failed without permission: Start is not assumed. The server's words explain, the button rests.
      sup.set("en-notes", { state: "failed", reason: "setup_needs_review", message: "Setup needs review.", can_start: false });
      await revisit(page);
      await words(page, "project:field-notes", "Failed · A startup file changed since this server was set up.");
      await act(page, "project:field-notes").click({ force: true });
      await page.waitForTimeout(200);
      same([await line(page, "project:field-notes"), sup.posts.length, await page.evaluate(() => document.querySelector('#work-view .dir-rows [data-entry-id="project:field-notes"] .work-local-act').title)],
        [{ tone: "bad", label: "Notes server", words: "Failed · A startup file changed since this server was set up.", note: "", button: ["Start", true], open: null }, 5, "A startup file changed since this server was set up."], "a failed server offers Start only when the server permits it");

      // Details: phases and setup notes of one enrollment; cards carry the same line.
      sup.set("en-portal", { state: "failed", reason: "partial", message: "The environment runs; a later phase failed.", can_start: false, can_stop: true, phases: [phase("environment", "Environment", "running", "ready"), { ...phase("vite", "Frontend", "failed"), message: "The start deadline passed." }] });
      await revisit(page);
      await words(page, "project:northwind", "Failed · The environment runs, but a later step failed.");
      same((await line(page, "project:northwind")).button, ["Stop", false], "a partial run offers the Stop the server can prove");
      await page.locator('#work-view .dir-rows [data-entry-id="project:northwind"] .dir-title').click();
      same(await page.evaluate(() => { const section = document.querySelector("#work-view .dir-dialog .dir-local"); return [section.querySelector("h3").textContent, section.querySelectorAll(".work-local-entry").length, Array.from(section.querySelectorAll("dt")).map(node => node.textContent), Array.from(section.querySelectorAll("dd")).slice(0, 3).map(node => node.textContent),
        Array.from(section.querySelectorAll(".work-local-notes li")).map(node => node.textContent), section.querySelector(".work-local-message").textContent, section.querySelector("small a").getAttribute("href"), /ddev|command/i.test(section.textContent), section.querySelector(".work-local-open").hasAttribute("href")]; }),
        ["Local server", 1, ["Address", "Environment", "Frontend", "Last change"], ["Not set", "Running", "Failed · The start deadline passed."], ["Project hooks skipped"], "The environment runs, but a later step failed.", "#services", false, false], "the details name the address, the two phases, the hook policy, the failure and the last change, and no manager or command");
      check(await page.evaluate(() => { const bar = document.querySelector("#work-view .dir-dialog .work-local-bar"), state = getComputedStyle(bar.querySelector(".work-local-state")), act = getComputedStyle(bar.querySelector(".work-local-act"));
        return state.borderLeftWidth === "0px" && ["borderTopLeftRadius", "borderTopRightRadius", "borderBottomLeftRadius", "borderBottomRightRadius"].every(corner => act[corner] !== "0px"); }), "the details keep a plain state and a standalone action button, not the cards' joined pill");
      await page.screenshot();
      await page.keyboard.press("Escape");
      await page.waitForFunction(() => { const sheet = document.querySelector("#work-view .dir-dialog"); return !sheet.open && sheet.childElementCount === 0; });
      check(true, "closing the details leaves no control behind");
      await workTab(page, "Projects");
      await page.locator("#work-view .dir-view").click();
      await page.waitForFunction(() => document.querySelector('#work-view .dir-section:not(.dir-favourites) [data-entry-id="project:northwind"] .work-local-words')?.textContent.startsWith("Failed"));
      same(await page.evaluate(() => { const cards = Array.from(document.querySelectorAll("#work-view .dir-section:not(.dir-favourites) .dir-card")); return [cards.filter(card => !card.querySelector(".dir-local").hidden).map(card => card.dataset.entryId).sort(), cards.every(card => card.querySelector(".dir-card-actions").previousElementSibling.classList.contains("dir-local")), document.documentElement.scrollWidth <= window.innerWidth]; }),
        [["project:desk-clock", "project:field-notes", "project:northwind"], true, true], "cards carry the line above their launch action");
      same(await page.evaluate(FOOTERS), [true, true], "every card's footer ends on its grid row's line, and each bar is one line with the state joined to its action");
      await page.screenshot();
      await page.locator("#work-view .dir-view").click();
      await workTab(page, "All");

      // The state opens the details of its entry; they list the address, and the launcher's Open of the same surface
      // is not repeated there. Closing them returns focus to the state.
      await page.locator('#work-view .dir-rows [data-entry-id="project:desk-clock"] .work-local-state').click();
      await page.waitForFunction(() => document.querySelector("#work-view .dir-dialog")?.open);
      same(await page.evaluate(() => [document.querySelector("#work-view .dir-dialog h2").textContent, document.querySelectorAll("#work-view .dir-dialog .dir-local .work-local-entry").length, document.querySelector("#work-view .dir-dialog .work-local-extra code")?.textContent,
        Array.from(document.querySelectorAll("#work-view .dir-dialog .dir-endpoints")).filter(node => node.checkVisibility()).length, document.querySelector("#work-view .dir-dialog .work-local-open").getAttribute("href")]),
        ["Desk clock", 1, "http://127.0.0.1:3110/", 0, "http://127.0.0.1:3110/"], "the state opens the details: one server with its address and one Open");
      await page.keyboard.press("Escape");
      await page.waitForFunction(() => !document.querySelector("#work-view .dir-dialog").open);
      check(await page.evaluate(() => document.activeElement?.matches('[data-entry-id="project:desk-clock"] .work-local-state')), "closing the details returns focus to the state");

      // A server started outside AID that the server verified: the same Stop, sent as any other.
      sup.set("en-clock", { can_stop: true });
      await poll(page);
      await page.waitForFunction(() => !document.querySelector('#work-view .dir-rows [data-entry-id="project:desk-clock"] .work-local-act').hasAttribute("aria-disabled"));
      const clockRevision = sup.entry("en-clock").revision, sentClock = sup.posts.length;
      await act(page, "project:desk-clock").click();
      await words(page, "project:desk-clock", "Stopping");
      same([sup.posts.length - sentClock, sup.posts.at(-1).body, (await line(page, "project:desk-clock")).open], [1, { id: "en-clock", action: "stop", epoch: "e-1", revision: clockRevision, run_id: "" }, null],
        "Stop of a verified server started outside AID is the ordinary five-member stop, and Open leaves with it");
      sup.set("en-clock", { state: "external", readiness: "ready", can_stop: false });
      await poll(page);
      await words(page, "project:desk-clock", "Running");

      // Enter on a record whose launch the bar replaced: what the bar's Open opens now, else the details; never the
      // hidden catalogue address, a Start or a Stop.
      const enter = async text => { await page.locator("#work-view input[type=search]").fill(text); await page.keyboard.press("Enter"); await page.waitForTimeout(100); };
      await page.evaluate(() => { window.__opened = []; window.open = url => { window.__opened.push(url); return null; }; });
      const sentKeys = sup.posts.length;
      await enter("desk clock");
      same([await page.evaluate(() => [window.__opened, document.querySelector("#work-view .dir-dialog").open]), sup.posts.length - sentKeys], [[["http://127.0.0.1:3110/"], false], 0], "Enter opens the ready server's address, not the replaced catalogue address");
      await page.locator("#work-view input[type=search]").fill("");
      sup.set("en-clock", { readiness: "checking" });
      await poll(page);
      await words(page, "project:desk-clock", "Running · checking");
      await enter("desk clock");
      await page.waitForFunction(() => document.querySelector("#work-view .dir-dialog")?.open);
      same([await page.evaluate(() => [window.__opened.length, document.querySelector("#work-view .dir-dialog h2").textContent]), sup.posts.length - sentKeys], [[1, "Desk clock"], 0], "before it is ready Enter opens the details and sends nothing");
      await page.keyboard.press("Escape");
      await page.waitForFunction(() => !document.querySelector("#work-view .dir-dialog").open);
      await page.locator("#work-view input[type=search]").fill("");
      sup.set("en-clock", { readiness: "ready" });
      await poll(page);
      await words(page, "project:desk-clock", "Running");

      // An .aid.yml that cannot be used: the row says so without a bar, and the details give the reason.
      const manifestNote = "It is not valid YAML.";
      sup.entries.push(enrolled("en-manifest", "project:archive-kit", ".aid.yml", { surface_id: ".aid.yml", state: "unknown", reason: "source_unavailable", message: "The project declaration of this server is missing or invalid.", can_start: false, phases: [], notes: [manifestNote] }));
      await poll(page);
      const manifestRow = page.locator('#work-view .dir-rows [data-entry-id="project:archive-kit"]');
      await manifestRow.locator(".work-local-note").getByText("AID could not use .aid.yml. Open the details to see why.", { exact: true }).waitFor();
      same([await manifestRow.locator(".work-local-bar").isVisible(), await manifestRow.locator(".dir-act").isVisible()], [false, true], "the row offers no Start or Stop for it and keeps its Details");
      await manifestRow.locator(".dir-title").click();
      const manifestSheet = page.locator("#work-view .dir-dialog .dir-local");
      same([await manifestSheet.locator(".work-local-manifest").textContent(), await manifestSheet.locator(".work-local-bar").count()], [`AID could not use .aid.yml. ${manifestNote} AID checks it again within about 30 seconds.`, 0], "the details say why the project has no controls");
      await page.keyboard.press("Escape");
      // The control service stops answering: what it said last stays, without a promise to read the file again.
      sup.available = false;
      await poll(page);
      await manifestRow.locator(".work-local-note").getByText("Last known: AID could not use .aid.yml. Open the details to see why.", { exact: true }).waitFor();
      sup.available = true;
      await poll(page);
      sup.entries = sup.entries.filter(entry => entry.id !== "en-manifest");
      await poll(page);
      await manifestRow.locator(".dir-local").waitFor({ state: "hidden" });
      // Two servers of one project: a chip each, the bar controls the chosen one, and the choice and the focus
      // survive reads. A server that runs but is not ready offers no Open.
      sup.entries.push(enrolled("en-notes-prod", "project:field-notes", "Local production", { surface_id: "production", can_start: false, reason: "root_busy", message: "Another server of this project runs from the same folder." }));
      sup.set("en-notes", { state: "running", readiness: "checking", reason: "", message: "", can_start: false, can_stop: true, url: "http://localhost:3110/" });
      await poll(page);
      await words(page, "project:field-notes", "Running · checking");
      const chips = () => page.evaluate(() => Array.from(document.querySelectorAll('#work-view .dir-rows [data-entry-id="project:field-notes"] .work-local-mode')).map(chip => [chip.textContent, chip.getAttribute("aria-pressed")]));
      const notReady = () => page.evaluate(() => { const open = document.querySelector('#work-view .dir-rows [data-entry-id="project:field-notes"] .work-local-open'); return [open.hasAttribute("href"), open.getAttribute("aria-disabled"), open.title, open.checkVisibility()]; });
      same([await chips(), await line(page, "project:field-notes"), await notReady()],
        [[["Notes server", "true"], ["Local production", "false"]], { tone: "attention", label: "Notes server", words: "Running · checking", note: "", button: ["Stop", false], open: null }, [false, "true", "Not ready yet", false]],
        "the running server is chosen, has Stop and no shown Open until it is ready, and the record's second server gets a chip");
      await page.evaluate(() => { window.__chip = document.querySelectorAll('#work-view .dir-rows [data-entry-id="project:field-notes"] .work-local-mode')[1]; window.__chip.focus(); });
      await page.keyboard.press("Enter");
      const production = { tone: "off", label: "Local production", words: "Stopped · Another server of this project is starting, running or in an unclear state.", note: "", button: ["Start", true], open: null };
      same([await chips(), await line(page, "project:field-notes"), await page.evaluate(() => document.activeElement === window.__chip)], [[["Notes server", "false"], ["Local production", "true"]], production, true], "a chip moves the bar to its server and keeps focus");
      await poll(page);
      await page.waitForTimeout(100);
      same([await chips(), await line(page, "project:field-notes"), await page.evaluate(() => document.activeElement === window.__chip)], [[["Notes server", "false"], ["Local production", "true"]], production, true], "a read keeps the choice and the focused chip");
      // Declared as a development and a local production surface, the chips read dev and prod; the full names and
      // states stay in the spoken labels and tooltips, and the choice, the focused chip and the bar's server hold.
      const pairChips = () => page.evaluate(() => { const modes = document.querySelector('#work-view .dir-rows [data-entry-id="project:field-notes"] .work-local-modes');
        return [modes.hasAttribute("data-pair"), Array.from(modes.children).map(chip => [chip.textContent, chip.getAttribute("aria-pressed"), chip.getAttribute("aria-label"), chip.title]), document.activeElement === window.__chip,
          document.querySelector('#work-view .dir-rows [data-entry-id="project:field-notes"] .work-local-bar').dataset.id]; });
      const prodSaid = `Local production: ${production.words}`;
      sup.set("en-notes", { surface_id: "development" });
      await poll(page);
      same(await pairChips(), [true, [["dev", "false", "Notes server: Running · checking", "Notes server: Running · checking"], ["prod", "true", prodSaid, prodSaid]], true, "en-notes-prod"], "a dev/prod pair shows the short words and keeps the choice, the focus and the full names");
      await page.evaluate(() => document.querySelector('#work-view .dir-rows [data-entry-id="project:field-notes"] .work-local-mode').focus());
      await page.keyboard.press("Enter");
      same([(await pairChips())[3], (await line(page, "project:field-notes")).label, await act(page, "project:field-notes").getAttribute("aria-label")], ["en-notes", "Notes server", "Stop Notes server of Field notes"], "choosing dev moves the bar and its action to the development server");
      await page.evaluate(() => window.__chip.focus());
      await page.keyboard.press("Enter");
      sup.set("en-notes", { surface_id: "web" });
      await poll(page);
      same([await pairChips(), await chips()], [[false, [["Notes server", "false", "Notes server: Running · checking", "Running · checking"], ["Local production", "true", prodSaid, production.words]], true, "en-notes-prod"],
        [["Notes server", "false"], ["Local production", "true"]]], "a list that is no longer a pair drops the marker and shows the declared labels again");
      await revisit(page);
      await words(page, "project:field-notes", production.words);
      same([await chips(), await page.evaluate(() => Object.keys(localStorage).every(key => !/en-notes-prod|Local production/.test(localStorage.getItem(key) ?? "")))],
        [[["Notes server", "false"], ["Local production", "true"]], true], "the choice holds in this page's memory across a visit of another area and is not saved");
      sup.entries.pop();
      sup.set("en-notes", { state: "failed", readiness: "unchecked", reason: "setup_needs_review", message: "Setup needs review.", can_start: false, can_stop: false, url: "" });
      await poll(page);
      await words(page, "project:field-notes", "Failed · A startup file changed since this server was set up.");
      same(await chips(), [], "a record with one server again has no chips");

      // A hidden Work area follows nothing, even in a transition; returning reads at once.
      sup.set("en-notes", { state: "starting", reason: "", message: "" });
      same([await poll(page), (await line(page, "project:field-notes")).words], [[2000], "Starting"], "the page knows of the transition and its next read is due two seconds on");
      const resting = sup.gets, shownLog = await pollLog(page);
      await page.locator("#services-tab").click();
      await page.locator("#work-view").waitFor({ state: "hidden" });
      const hiddenLog = await pollLog(page);
      same([hiddenLog.due, await page.evaluate(from => window.__workPolls.cancelled.slice(from), shownLog.cancelled), hiddenLog.queued - shownLog.queued, sup.gets], [[], [2000], 0, resting], "leaving the area cancels the read that was due, queues none and sends none");
      // Supervisor gone: the last known servers are unknown and offer nothing.
      sup.available = false;
      await page.locator("#work-tab").click();
      await words(page, "project:field-notes", "Unknown · AID's control service is not running");
      same(sup.gets, resting + 1, "nothing was read while the other area was shown, and returning reads once, at once");
      same([await line(page, "project:field-notes"), await line(page, "project:desk-clock"), await page.evaluate(() => document.querySelector('#work-view .dir-rows [data-entry-id="project:desk-clock"] .dir-act').hidden)], [{ tone: "unknown", label: "Notes server", words: "Unknown · AID's control service is not running", note: "", button: ["Start", true], open: null },
        { tone: "unknown", label: "Clock server", words: "Unknown · AID's control service is not running", note: "", button: ["Stop", true], open: null }, true], "without the supervisor nothing is offered, nothing is called stopped, and the replaced Open does not come back as a dead link");
      await page.evaluate(() => { window.__opened = []; window.open = url => { window.__opened.push(url); return null; }; });
      const sentLost = sup.posts.length;
      await enter("desk clock");
      await page.waitForFunction(() => document.querySelector("#work-view .dir-dialog")?.open);
      same([await page.evaluate(() => window.__opened.length), sup.posts.length - sentLost], [0, 0], "without the supervisor Enter opens the details: the last ready address is not used");
      await page.keyboard.press("Escape");
      await page.waitForFunction(() => !document.querySelector("#work-view .dir-dialog").open);
      await page.locator("#work-view input[type=search]").fill("");
      const before = sup.posts.length;
      await act(page, "project:field-notes").click({ force: true });
      await page.waitForTimeout(200);
      same(sup.posts.length, before, "no action is sent without the supervisor");
      sup.available = true;
      sup.set("en-notes", { state: "stopped", can_start: true });
      await revisit(page);
      await words(page, "project:field-notes", "Stopped");

      // An answer that arrives after logout restores nothing, and a refused credential ends the session.
      // The read in flight at the logout is the due one, run by the test and held at the network boundary.
      same(await due(page), [15000], "at rest again the next read is due fifteen seconds on");
      let answerLate; sup.readGate = new Promise(resolve => { answerLate = resolve; });
      const asked = sup.gets, sessionLog = await pollLog(page);
      await fire(page);
      for (let attempt = 0; attempt < 160 && sup.gets === asked; attempt++) await page.waitForTimeout(50);
      same(sup.gets, asked + 1, "the due read is sent when its timer runs");
      await page.locator("#logout").click();
      await page.waitForSelector("#login:not([hidden])");
      answerLate(); sup.readGate = null;
      await page.waitForTimeout(400);
      same(await page.evaluate(() => [document.querySelectorAll("#work-view .dir-local").length, document.getElementById("work-view").textContent.includes("Notes server"), document.querySelector("#work-view .work-local-live").textContent]), [0, false, ""], "a status answered after logout shows nothing");
      const lateLog = await pollLog(page);
      same([lateLog.due, lateLog.queued - sessionLog.queued, sup.gets], [[], 0, asked + 1], "the late answer queues no read, so nothing is polled after logout");
      // A logout while a read is due cancels it.
      await login(page);
      await workTab(page, "All");
      await words(page, "project:field-notes", "Stopped");
      same(await due(page), [15000], "a new session queues its own read");
      const endLog = await pollLog(page), sentBeforeEnd = sup.gets;
      await page.locator("#logout").click();
      await page.waitForSelector("#login:not([hidden])");
      same([(await pollLog(page)).due, await page.evaluate(from => window.__workPolls.cancelled.slice(from), endLog.cancelled), sup.gets], [[], [15000], sentBeforeEnd], "logout cancels the read that was due and sends none");
      await login(page);
      await workTab(page, "All");
      await words(page, "project:field-notes", "Stopped");
      sup.refuse = true;
      await revisit(page);
      await page.waitForSelector("#login:not([hidden])");
      same(await page.evaluate(() => [Boolean(document.querySelector("#work-view .directory")), document.querySelectorAll("#work-view .dir-local").length]), [false, 0], "a 401 on the status ends the session and removes every control");
      sup.refuse = false;
      await context.close();

      // The line at 393 px and in the dark: no overflow, 44 px controls, the same words.
      // 320 px is narrower than two cards can hold: one card per row.
      for (const [name, viewport, colorScheme] of [["desktop-dark", DESKTOP, "dark"], ["wide-dark", { width: 1600, height: 1000 }, "dark"], ["mobile-light", MOBILE, "light"], ["mobile-dark", MOBILE, "dark"], ["narrow-light", { width: 320, height: 700 }, "light"]]) {
        const mobile = viewport.width < 600;
        await seed(prefs([]));
        const themed = await session({ viewport, colorScheme, ...(mobile ? { deviceScaleFactor: 3, hasTouch: true, isMobile: true } : {}) });
        if (mobile) await ownPolls(themed);
        const view = await tab(themed);
        const again = supervisor();
        again.set("en-notes", { state: "running", readiness: "ready", can_start: false, can_stop: true, url: "http://127.0.0.1:3110/" });
        await view.route("**/api/v1/work/local", again.route);
        await login(view);
        await view.locator("#work-view .dir-groups button", { hasText: "All" }).first()[mobile ? "tap" : "click"]();
        await words(view, "project:field-notes", "Running");
        const fits = () => view.evaluate(() => { const lines = Array.from(document.querySelectorAll("#work-view .dir-local:not([hidden]) .work-local-bar")); return [lines.length, document.documentElement.scrollWidth <= window.innerWidth, lines.every(entry => { const box = entry.getBoundingClientRect(); return box.width > 0 && box.left >= 0 && box.right <= window.innerWidth + 1; }),
          Array.from(document.querySelectorAll("#work-view .dir-local:not([hidden]) .work-local-act:not([hidden]), #work-view .dir-local:not([hidden]) .work-local-open:not([hidden])")).every(control => { const box = control.getBoundingClientRect(), home = control.closest(".dir-card, .dir-row").getBoundingClientRect(), arrow = control.matches(".work-local-open") ? control.querySelector(".work-local-arrow").getBoundingClientRect() : null;
            // Inside its own card or row, not only the viewport, at full size, with the whole verb shown or the arrow inside its square.
            return box.left >= home.left - 0.5 && box.right <= home.right + 0.5 && box.height >= (matchMedia("(pointer: coarse)").matches ? 44 : 30) && (arrow ? arrow.width > 0 && arrow.left >= box.left && arrow.right <= box.right + 0.5 && Math.abs(box.width - box.height) <= 1 : control.scrollWidth <= control.clientWidth + 1); })]; });
        same(await fits(), [3, true, true, true], `${name}: three bars in the rows, within the width, with full-size controls`);
        same((await view.evaluate(FOOTERS))[1], true, `${name}: each row's bar is one line with the state joined to its action`);
        await view.locator('#work-view .dir-rows [data-entry-id="project:field-notes"]').scrollIntoViewIfNeeded();
        await view.screenshot();
        // A dev/prod pair: one line of two equal segments across the slot, the short words whole, the full names spoken.
        const PAIR = within => { const local = document.querySelector(`#work-view ${within}[data-entry-id="project:field-notes"] .dir-local`), modes = local.querySelector(".work-local-modes"), chips = Array.from(modes.children), box = node => node.getBoundingClientRect();
          const style = getComputedStyle(local), inner = box(local).width - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight), [one, two] = chips.map(box);
          return [modes.hasAttribute("data-pair"), chips.map(chip => chip.textContent), chips.map(chip => chip.getAttribute("aria-label").split(":")[0]), Math.abs(box(modes).width - inner) <= 1, Math.abs(one.width - two.width) <= 1 && Math.abs(one.top - two.top) <= 1,
            chips.every(chip => { const label = chip.querySelector(".work-local-label"); return label.scrollWidth <= label.clientWidth + 1; }), box(modes).height <= Math.max(one.height, two.height) + 7]; };
        const pairWant = [true, ["dev", "prod"], ["Notes server", "Local production"], true, true, true, true];
        // The production server is listed before the development one: the chips still read dev then prod.
        again.entries.unshift(enrolled("en-notes-prod", "project:field-notes", "Local production", { surface_id: "local-production" }));
        again.set("en-notes", { surface_id: "dev" });
        await revisit(view);
        await view.waitForFunction(() => document.querySelector('#work-view .dir-rows [data-entry-id="project:field-notes"] .work-local-modes[data-pair]'), null, { timeout: 8000 });
        same([await view.evaluate(PAIR, ".dir-row"), (await view.evaluate(FOOTERS))[1]], [pairWant, true], `${name}: a row's dev/prod pair is one line of equal segments with full spoken names`);
        await view.screenshot();
        await view.locator("#work-view .dir-view")[mobile ? "tap" : "click"]();
        await view.waitForFunction(() => document.querySelector("#work-view .dir-card .dir-local:not([hidden])"));
        same(await view.evaluate(PAIR, ".dir-card"), pairWant, `${name}: a card's dev/prod pair is one line of equal segments with full spoken names`);
        await view.locator('#work-view .dir-card[data-entry-id="project:field-notes"]').first().scrollIntoViewIfNeeded();
        await view.screenshot();
        again.entries.shift();
        again.set("en-notes", { surface_id: "web" });
        await revisit(view);
        await view.waitForFunction(() => {
          const slot = document.querySelector('#work-view .dir-card[data-entry-id="project:field-notes"] .dir-local:not([hidden])');
          return slot?.querySelector(".work-local-modes").hidden && slot.querySelector(".work-local-act").getAttribute("aria-disabled") !== "true";
        }, null, { timeout: 8000 });
        same((await fits()).slice(1), [true, true, true], `${name}: the cards' bars fit too`);
        same(await view.evaluate(FOOTERS), [true, true], `${name}: every card's footer ends on its grid row's line, with no separate status line`);
        await view.locator('#work-view .dir-card[data-entry-id="project:field-notes"]').first().scrollIntoViewIfNeeded();
        await view.screenshot();
        if (mobile) {
          const notes = "project:field-notes", fit = (key, whole) => view.evaluate(CARD_FIT, [key, whole]);
          const shows = text => view.waitForFunction(want => document.querySelector('#work-view .dir-card[data-entry-id="project:field-notes"] .work-local-words').textContent === want, text, { timeout: 8000 });
          if (viewport.width < 388) same(await view.evaluate(() => getComputedStyle(document.querySelector("#work-view .dir-grid")).gridTemplateColumns.split(" ").length), 1, `${name}: one card per row`);
          await view.locator('#work-view .dir-card[data-entry-id="project:field-notes"] .work-local-act').first().tap();
          await shows("Stopping");
          same([again.posts.length, again.posts[0].body.action], [1, "stop"], `${name}: a tap on Stop sends one stop`);
          same([await fit(notes, true), await view.evaluate(FOOTERS)], [["Stopping", true, true, true], [true, true]], `${name}: while stopping the words stay whole on one line beside the inert Stop, with no Open`);
          await view.locator('#work-view .dir-card[data-entry-id="project:field-notes"]').first().scrollIntoViewIfNeeded();
          await view.screenshot();
          // The other transitions and attention states, as the server states them at the polling seam.
          again.set("en-notes", { state: "starting", can_start: false, can_stop: false });
          await poll(view); await shows("Starting");
          same([await fit(notes, true), await view.evaluate(FOOTERS)], [["Starting", true, true, true], [true, true]], `${name}: an uncancellable start keeps its words whole`);
          again.set("en-notes", { state: "starting", can_stop: true, phases: [phase("build", "Build", "starting"), phase("command", "Server")] });
          await poll(view); await shows("Starting · Build");
          same([await fit(notes, false), await view.evaluate(() => document.querySelector('#work-view .dir-card[data-entry-id="project:field-notes"] .work-local-act').getAttribute("aria-disabled"))], [["Starting · Build", true, true, true], null], `${name}: a cancellable start keeps its words and an enabled Stop`);
          for (const [change, text] of [[{ state: "running", readiness: "failed", can_stop: true, phases: [phase("command", "Server", "running", "failed")] }, "Running · not ready"],
            [{ state: "failed", can_stop: false, message: "Setup needs review." }, "Failed · Setup needs review."], [{ state: "unknown", message: "Ownership could not be verified." }, "Unknown · Ownership could not be verified."]]) {
            again.set("en-notes", change);
            await poll(view); await shows(text);
            same([await fit(notes, false), await view.evaluate(FOOTERS)], [[text, true, true, true], [true, true]], `${name}: ${text} keeps useful words on one line`);
          }
          if (viewport.width === MOBILE.width) {
            // Both sides of each narrow tier in the same two-column geometry, by resizing this context: slots of
            // 169/170, 189/190 and 229/230px. An Open without a ready address is absent at every width, so the words
            // keep its room; a ready Open is a 44px square with its arrow throughout.
            const TIERS = [[422, 169], [424, 170], [462, 189], [464, 190], [542, 229], [544, 230]];
            for (const [change, text, whole] of [[{ state: "stopping", can_start: false, can_stop: false }, "Stopping", true], [{ state: "starting", can_stop: false }, "Starting", true],
              [{ state: "unknown", message: "Ownership could not be verified." }, "Unknown · Ownership could not be verified.", false], [{ state: "running", readiness: "ready", can_stop: true }, "Running", null]]) {
              again.set("en-notes", change);
              await poll(view); await shows(text);
              for (const [width, slot] of TIERS) {
                await view.setViewportSize({ width, height: viewport.height });
                const [measured, open, absent, square] = await view.evaluate(TIER, notes), narrow = slot <= 229, label = `${name}: ${text} at ${width}px (slot ${slot})`;
                same([narrow ? measured <= slot : measured >= slot, await view.evaluate(FOOTERS)], [true, [true, true]], `${label}: the slot is on its side of the tier and the bar is one line`);
                if (whole !== null) same(await fit(notes, whole), [text, true, true, true], `${label}: the words ${whole ? "stay whole" : "keep a useful width"} beside the action and Open`);
                same([absent, absent ? open === 0 : open >= 43.5, square], [whole !== null, true, whole === null], `${label}: ${whole !== null ? "an Open without a ready address is absent" : "the ready Open is a 44px square with its arrow"}`);
                if (text === "Stopping" && [424, 544].includes(width)) {
                  await view.locator('#work-view .dir-card[data-entry-id="project:field-notes"]').first().scrollIntoViewIfNeeded();
                  await view.screenshot();
                }
              }
            }
            await view.setViewportSize(viewport);
          }
          again.available = false;
          await due(view); await fire(view); await shows("Unknown · AID's control service is not running");
          same(await Promise.all(["project:field-notes", "project:desk-clock", "project:northwind"].map(key => fit(key, false))), Array(3).fill(["Unknown · AID's control service is not running", true, true, true]), `${name}: an unreached supervisor leaves every bar its words`);
        }
        await themed.close();
      }
    }

  });

  await feature("Preferences, conflicts and pending saves", async () => {
    // 6. The launcher is mounted once, after the first read of the preferences has ended.
    {
      await seed(prefs(["field-notes"], "cards", "projects"));
      const context = await session();
      const page = await tab(context);
      const slow = await hold(page, "**/api/v1/work/preferences");
      await login(page, { wait: null });
      await page.waitForSelector("#workspace-switch:not([hidden])");
      await slow.arrived;
      await page.waitForFunction(key => localStorage.getItem(key) !== null, KEYS.snapshot);
      same(await page.evaluate(() => [document.querySelector("#work-view .work-stage").childElementCount, document.getElementById("receipt").textContent, document.getElementById("work-view").hidden]), [0, "Reading project list…", false],
        "while the first read of the preferences is held the stage is empty and the chip states a pending read, though the catalogue has answered");
      // Before the mount the area switch, the palette and the shell's keys work.
      const modifier = process.platform === "darwin" ? "Meta" : "Control";
      await page.locator("#services-tab").click();
      same(await page.evaluate(() => [location.hash, document.getElementById("dashboard").hidden]), ["#services", false], "the area switch works before the mount");
      await page.keyboard.press(`${modifier}+k`);
      check(await page.evaluate(() => document.getElementById("palette").open), "the palette opens before the mount");
      await page.locator("#palette-results [role=option]", { hasText: "Go to Work" }).click();
      await page.waitForFunction(() => !document.getElementById("work-view").hidden);
      same(await page.evaluate(() => [document.getElementById("palette").open, document.querySelector("#work-view .work-stage").childElementCount]), [false, 0], "and returns to Work, which still waits");
      await slow.release();
      await page.waitForFunction(() => /^Project list updated/.test(document.getElementById("receipt").textContent));
      const layout = target => target.evaluate(() => [document.querySelector("#work-view .dir-groups [aria-pressed=true]").firstChild.textContent, document.querySelector("#work-view .directory").dataset.view, document.querySelector("#work-view .dir-groups button").textContent]);
      same(await layout(page), ["Projects", "cards", "Favourites1"], "a context with empty storage and no tab in the address opens on the service's tab and list form");
      same(await cache(page), { revision: (await service.read()).revision, preferences: prefs(["field-notes"], "cards", "projects") }, "the cache holds the revision and the preferences AID answered");
      const linked = await tab(context, { query: "?group=all" });
      await login(linked);
      same(await layout(linked), ["All", "cards", "Favourites1"], "a tab named in the address wins over the opening tab");
      await linked.close();
      // The read answered 503: the launcher mounts from the cache, with the read-failed words.
      await page.reload();
      await page.waitForSelector("#login:not([hidden])");
      await page.route("**/api/v1/work/preferences", route => route.fulfill(json({ error: "synthetic" }, 503)));
      await login(page);
      same([await layout(page), await status(page)], [["Projects", "cards", "Favourites1"], "AID's saved favourites and layout could not be read. They are shown as this browser last saw them and cannot be changed until you reload them."],
        "a failed read mounts from this browser's cache and says so");
      const posts = [];
      page.on("request", request => { if (request.method() === "POST" && request.url().endsWith("/preferences/save")) posts.push(request); });
      await workTab(page, "All");
      await pin(page, "project:northwind");
      await page.waitForFunction(() => document.querySelector('#work-view .dir-section:not(.dir-favourites) [data-entry-id="project:northwind"] .dir-pin')?.disabled === false);
      same([posts.length, await page.evaluate(() => [document.querySelector("#work-view .dir-groups button").textContent, document.querySelector("#work-view .dir-status")?.textContent.includes("could not be saved")]), await status(page)],
        [0, ["Favourites1", false], "AID's saved favourites and layout could not be read. They are shown as this browser last saw them and cannot be changed until you reload them."],
        "until a read is accepted a favourite is refused without a request and keeps the connection status intact");
      await page.unroute("**/api/v1/work/preferences");
      await reload(page);
      await page.waitForFunction(text => document.querySelector("#work-view .work-status").textContent === text, MEMORY);
      await pin(page, "project:northwind");
      await favourites(page, 2);
      check(true, "Reload reads them and favourites can be changed again");
      await context.close();
      // Without a cache the defaults are shown.
      const bare = await session();
      const fresh = await tab(bare);
      await fresh.route("**/api/v1/work/preferences", route => route.fulfill(json({ error: "synthetic" }, 503)));
      await login(fresh);
      same([await layout(fresh), await status(fresh), await stored(fresh, KEYS.cache)], [["Favourites", "compact", "Favourites0"], "AID's saved favourites and layout could not be read. Choose Reload to try again.", null], "a failed read without a cache mounts from the defaults");
      await bare.close();
      // A details link with no saved catalogue copy: the preferences answer first and the launcher waits for the catalogue.
      const deep = await session();
      const detail = await tab(deep, { query: "?entry=project%3Afield-notes" });
      const catalogue = await hold(detail, "**/api/v1/work");
      const detailAnswer = detail.waitForResponse(response => new URL(response.url()).pathname === "/api/v1/work").then(response => response.text());
      const answered = detail.waitForResponse(response => new URL(response.url()).pathname === "/api/v1/work/preferences");
      await login(detail, { wait: null });
      await catalogue.arrived;
      await answered;
      await detail.waitForTimeout(300);
      same(await detail.evaluate(() => [document.querySelector("#work-view .work-stage").childElementCount, location.search]), [0, "?entry=project%3Afield-notes"], "the mount waits for the catalogue read when the address names an entry");
      await catalogue.release();
      await detail.waitForFunction(() => document.querySelector("#work-view .dir-dialog")?.open).catch(async error => {
        let proof = "unread";
        try {
          const raw = JSON.parse(await detailAnswer), { validateWork } = await import("../../static/work-model.js");
          try { validateWork(raw); proof = "valid"; }
          catch (fault) { proof = JSON.stringify({ code: fault.code, schema: raw.schema, status: raw.status, sourceContext: raw.sourceContext, connection: raw.connection, first: raw.directory?.projects?.[0] }); }
        } catch (fault) { proof = String(fault); }
        throw new Error(`${error}
Synthetic details response: ${proof}
Synthetic details state: ${JSON.stringify(await detail.evaluate(() => ({ receipt: document.getElementById("receipt").textContent, text: document.getElementById("work-view").textContent, search: location.search })))}`);
      });
      same(await detail.evaluate(() => [document.querySelector("#work-view .dir-dialog h2").textContent, location.search.includes("entry=")]), ["Field notes", true], "the details open once the catalogue arrives");
      await deep.close();
      // A clear while the first read of the preferences is on its way ends that read with the area's other requests.
      // It is made again, so the launcher is still mounted.
      const early = await session();
      const waiting = await tab(early);
      const first = await hold(waiting, "**/api/v1/work/preferences");
      await login(waiting, { wait: null });
      await first.arrived;
      await waiting.locator("#work-view .work-clear").click();
      await waiting.waitForFunction(key => localStorage.getItem(key) !== null && localStorage.getItem(key) !== "0", KEYS.generation);
      await first.release();
      await waiting.waitForFunction(() => document.querySelector("#work-view .dir-empty h2")?.textContent === "Saved browser copy cleared");
      same(await waiting.evaluate(() => [Boolean(document.querySelector("#work-view .directory")), document.getElementById("receipt").textContent]),
        [true, "Saved copy cleared"], "a clear before the mount still leaves a mounted launcher that says what was cleared");
      await early.close();
    }

    // 10. Two browsers on one service: conflicts, the one retry and the reorder rule.
    {
      await seed(prefs([], "compact", "all"));
      const first = await session(), second = await session();
      const one = await tab(first), two = await tab(second);
      await login(one);
      await login(two);
      // Both hold the same revision. The second favourite meets a conflict, is retried once and stands beside the first.
      await pin(one, "project:northwind");
      await favourites(one, 1);
      const sent = [];
      two.on("request", request => { if (request.method() === "POST" && request.url().endsWith("/preferences/save")) sent.push(request); });
      await pin(two, "project:desk-clock");
      await favourites(two, 2);
      same([sent.length, (await sent[0].response()).status(), (await sent[1].response()).status(), (await service.read()).preferences.pins, await status(two)], [2, 409, 200, ["northwind", "desk-clock"], MEMORY], "the second favourite is retried once and both exist");
      await reload(one);
      await favourites(one, 2);
      check(true, "and both favourites exist in the first browser after Reload");
      // A second 409: the retry is held while the other browser saves again.
      await pin(one, "tool:type-check");
      await favourites(one, 3);
      let saves = 0, release;
      const gate = new Promise(resolve => { release = resolve; });
      let retried;
      const retrying = new Promise(resolve => { retried = resolve; });
      await two.route("**/api/v1/work/preferences/save", async route => { saves += 1; if (saves === 2) { retried(); await gate; } try { await route.continue(); } catch { /* The page gave the request up. */ } });
      await pin(two, "project:field-notes");
      await retrying;
      await pin(one, "project:garden-plan");
      await favourites(one, 4);
      release();
      await two.waitForFunction(text => document.querySelector("#work-view .work-status").textContent.includes(text), "Favourites or layout were changed in another tab or browser. The newer version is shown, and your last change was not applied.");
      await two.unroute("**/api/v1/work/preferences/save");
      same([saves, await two.evaluate(() => document.querySelector("#work-view .dir-groups button").textContent), (await service.read()).preferences.pins, await two.evaluate(() => document.querySelector("#work-view .dir-status").textContent.includes("could not be saved"))],
        [2, "Favourites4", ["northwind", "desk-clock", "type-check", "garden-plan"], false], "a second conflict is not retried: the conflict words and the service's state are shown without duplicating into .dir-status");
      // A reorder on an order the other browser changed is not retried.
      await workTab(one, "Favourites");
      await workTab(two, "Favourites");
      await reload(two);
      await two.waitForFunction(text => document.querySelector("#work-view .work-status").textContent === text, MEMORY);
      await one.locator("#work-view .dir-favourites .dir-card").first().focus();
      await one.keyboard.press("Alt+ArrowRight");
      await one.waitForFunction(() => document.querySelector("#work-view .dir-favourites .dir-card")?.dataset.entryId === "project:desk-clock");
      sent.length = 0;
      await two.locator("#work-view .dir-favourites .dir-card").last().focus();
      await two.keyboard.press("Alt+ArrowLeft");
      await two.waitForFunction(text => document.querySelector("#work-view .work-status").textContent.includes(text), "The favourites were changed in another tab or browser. Their current order is shown. Reorder again if you still want to.");
      same([sent.length, await cards(two), (await service.read()).preferences.pins], [1, ["project:desk-clock", "project:northwind", "tool:type-check", "project:garden-plan"], ["desk-clock", "northwind", "type-check", "garden-plan"]],
        "a reorder on a changed order is not retried and the current order is shown");
      // A mere tab click in the other browser leaves the order as it was made on: the reorder is retried and stands.
      await workTab(one, "Helper");
      await saved(value => value.preferences.filters.group === "helper");
      sent.length = 0;
      await two.locator("#work-view .dir-favourites .dir-card").last().focus();
      await two.keyboard.press("Alt+ArrowLeft");
      await saved(value => value.preferences.pins.join() === "desk-clock,northwind,garden-plan,type-check");
      await two.waitForFunction(() => document.querySelector("#work-view .dir-favourites .dir-card:last-child")?.dataset.entryId === "tool:type-check");
      same([sent.length, (await service.read()).preferences.filters.group, await status(two)], [2, "helper", MEMORY], "after a tab click elsewhere the reorder is retried once and stands, beside the other browser's tab");
      await first.close();
      await second.close();
    }

    // 14. Saves that are held, fail, or end without an answer.
    {
      const seeded = await seed(prefs(["field-notes"], "compact", "all"));
      const context = await session();
      const page = await tab(context);
      await login(page);
      const reads = () => page.prefRequests.filter(request => request.method() === "GET").length;
      const control = id => page.evaluate(key => { const button = document.querySelector(`#work-view .dir-rows [data-entry-id="${key}"] .dir-pin`); return [button.disabled, button.getAttribute("aria-pressed")]; }, id);
      // Held: the control is disabled and the favourite is not shown before AID confirmed it.
      let held = await hold(page, "**/api/v1/work/preferences/save");
      await pin(page, "project:northwind");
      await held.arrived;
      same([await control("project:northwind"), await page.evaluate(() => document.querySelector("#work-view .dir-groups button").textContent), (await cache(page)).revision], [[true, "false"], "Favourites1", seeded.revision], "while the save is held the pin control is disabled and the favourite is not shown");
      // A Reload during the held save sends no read of the preferences until the save ended. Its catalogue read
      // rebuilds the list: the control it puts in place of the pressed one stays disabled while the save is pending.
      await page.evaluate(() => { window.__pressed = document.querySelector('#work-view .dir-rows [data-entry-id="project:northwind"] .dir-pin'); });
      const replaced = () => page.evaluate(() => { const button = document.querySelector('#work-view .dir-rows [data-entry-id="project:northwind"] .dir-pin'); return [button !== window.__pressed, button.disabled, button.getAttribute("aria-pressed")]; });
      const before = reads();
      const landed = page.waitForResponse(response => new URL(response.url()).pathname === "/api/v1/work");
      await reload(page);
      await landed;
      await page.waitForFunction(() => /^Project list updated/.test(document.getElementById("receipt").textContent));
      await page.waitForFunction(() => document.querySelector('#work-view .dir-rows [data-entry-id="project:northwind"] .dir-pin') !== window.__pressed);
      await page.waitForTimeout(400);
      same(reads(), before, "a Reload during a held save sends no preferences read");
      same([await replaced(), await page.evaluate(() => document.querySelector("#work-view .dir-groups button").textContent)], [[true, true, "false"], "Favourites1"], "the control a Reload put in place of the pressed one is disabled while the save is pending");
      const posted = page.prefRequests.filter(request => request.method() === "POST").length;
      await page.locator('#work-view .dir-rows [data-entry-id="project:northwind"] .dir-pin').click({ force: true });
      await page.waitForTimeout(200);
      same([page.prefRequests.filter(request => request.method() === "POST").length, (await replaced())[1]], [posted, true], "a press on it makes no second choice");
      await held.release();
      await favourites(page, 2);
      same(await control("project:northwind"), [false, "true"], "once the save has settled the control is enabled again and shows the favourite");
      for (let attempt = 0; attempt < 60 && reads() === before; attempt++) await page.waitForTimeout(50);
      await page.waitForTimeout(300);
      same([reads(), (await cache(page)).preferences.pins, (await cache(page)).revision], [before + 1, ["field-notes", "northwind"], seeded.revision + 1], "the read follows the save once, and page and cache hold the saved value");
      // 503: the failed words appear in .work-status without overwriting .dir-status, the control stays usable, the cache stays as it was.
      await page.route("**/api/v1/work/preferences/save", route => route.fulfill(json({ error: "work-preferences-write-failed" }, 503)));
      await pin(page, "project:desk-clock");
      await page.waitForFunction(text => document.querySelector("#work-view .work-status")?.textContent.includes(text), "AID could not save your last change to favourites and layout. Nothing was changed.");
      same([await status(page), await page.evaluate(() => document.querySelector("#work-view .dir-status")?.textContent.includes("could not be saved")), await control("project:desk-clock"), await cache(page)], [`${MEMORY} AID could not save your last change to favourites and layout. Nothing was changed.`, false, [false, "false"], { revision: seeded.revision + 1, preferences: prefs(["field-notes", "northwind"], "compact", "all") }],
        "a failed save shows the failed words once, keeps .dir-status intact, leaves the control usable and the cache as it was");
      await page.unroute("**/api/v1/work/preferences/save");
      // An answer aborted after the service wrote: unknown, and the read shows the favourite as saved.
      await page.route("**/api/v1/work/preferences/save", async route => { await route.fetch(); await route.abort(); });
      await pin(page, "project:desk-clock");
      await favourites(page, 3);
      same([await status(page), (await service.read()).preferences.pins], [`${MEMORY} AID did not confirm your last change to favourites and layout. What AID holds now is shown.`, ["field-notes", "northwind", "desk-clock"]], "an aborted answer shows the unknown words and then the favourite as saved");
      // With the following read failing as well.
      await page.route("**/api/v1/work/preferences", route => route.abort());
      await pin(page, "tool:type-check");
      await page.waitForFunction(text => document.querySelector("#work-view .work-status").textContent.includes(text), "AID did not confirm your last change to favourites and layout, and its state could not be read again. The change may or may not be saved. Choose Reload to check.");
      same(await page.evaluate(() => document.querySelector("#work-view .dir-groups button").textContent), "Favourites3", "without a read nothing is claimed: the page shows what it held");
      await page.unroute("**/api/v1/work/preferences");
      await page.unroute("**/api/v1/work/preferences/save");
      await reload(page);
      await favourites(page, 4);
      same(await status(page), MEMORY, "Reload reads what AID holds and clears the notice");
      // A save that ends after a switch to Services is shown when Work returns.
      held = await hold(page, "**/api/v1/work/preferences/save");
      await pin(page, "project:garden-plan");
      await held.arrived;
      await page.locator("#services-tab").click();
      await held.release();
      await saved(value => value.preferences.pins.includes("garden-plan"));
      await page.locator("#work-tab").click();
      await favourites(page, 5);
      check((await cache(page)).preferences.pins.includes("garden-plan"), "a save that ends after a switch to Services is shown when Work returns");
      // A logout during a held save leaves no disabled control and no line after the next login.
      held = await hold(page, "**/api/v1/work/preferences/save");
      await pin(page, "project:studio-atlas");
      await held.arrived;
      await page.locator("#logout").click();
      await page.waitForSelector("#login:not([hidden])");
      await held.release();
      await login(page);
      same([await page.evaluate(() => [document.querySelectorAll("#work-view .dir-pin[disabled]").length, document.querySelector("#work-view .dir-status").textContent.includes("could not be saved")]), await status(page)], [[0, false], MEMORY], "a logout during a held save leaves no disabled control and no line after the next login");
      await context.close();
    }

    // 14b. A favourite whose save is on its way, and one that waits behind it, stay disabled through every rebuild of
    // the list: a search, a tab, the list form, the details, a storage event and a catalogue read that lands. Each
    // path is its own short case: the client gives a save four seconds, so a save is held across one path only and
    // released at once. The two favourites are pinned in one case and unpinned in the next.
    {
      const seeded = await seed(prefs(["field-notes"], "compact", "all"));
      const context = await session();
      const page = await tab(context);
      await login(page);
      // The other tab of the storage case is opened before any save is held.
      const elsewhere = await tab(context);
      const posts = () => page.prefRequests.filter(request => request.method() === "POST").length;
      const shown = () => page.evaluate(() => document.querySelector("#work-view .dir-groups button").textContent);
      // Whether the pin control of each entry in the shown list is disabled, or null where the list does not hold it.
      const disabled = () => page.evaluate(() => ["project:desk-clock", "tool:type-check", "project:garden-plan"].map(key => document.querySelector(`#work-view .dir-section:not(.dir-favourites) [data-entry-id="${key}"] .dir-pin`)?.disabled ?? null));
      // While a case holds: its first save waits at one gate, every later one at the other.
      let gates = null, taken = 0, revision = seeded.revision, pinned = false;
      await page.route("**/api/v1/work/preferences/save", async route => { const mine = gates?.[Math.min(taken++, 1)]; if (mine) await mine.gate; try { await route.continue(); } catch { /* The page gave the request up. */ } });
      // One case. Both favourites are chosen: the first save is held and the second choice waits behind it. along
      // runs the one path and its assertions. Then one save was sent and nothing is shown before AID confirmed it,
      // both saves are released and the case ends when AID holds what was chosen. further counts the saves that the
      // path itself queued behind the favourites.
      async function held(name, along, { further = 0, staged = null } = {}) {
        gates = [0, 1].map(() => { let open; const gate = new Promise(resolve => { open = resolve; }); return { gate, open }; });
        taken = 0;
        const before = posts(), count = pinned ? 3 : 1;
        await pin(page, "project:desk-clock");
        await pin(page, "tool:type-check");
        for (let attempt = 0; attempt < 60 && posts() === before; attempt++) await page.waitForTimeout(50);
        same([posts() - before, await disabled()], [1, [true, true, false]], `${name}: the favourite being saved and the one waiting behind it are disabled, another entry is not`);
        await along();
        same([posts() - before, await shown()], [1, `Favourites${count}`], `${name}: one save was sent and nothing is shown before AID confirmed it`);
        gates[0].open();
        if (staged) await staged();
        gates[1].open();
        pinned = !pinned;
        revision += 2 + further;
        await favourites(page, pinned ? 3 : 1);
        await saved(value => value.revision === revision);
        gates = null;
        same(await disabled(), [false, false, false], `${name}: when both choices have settled their controls are enabled`);
      }
      // A waiting second favourite, and a press on each disabled control. The first save settles alone: its control
      // is enabled and shows the favourite, the waiting one is still disabled.
      await held("waiting", async () => {
        for (const id of ["project:desk-clock", "tool:type-check"]) await page.locator(`#work-view .dir-rows [data-entry-id="${id}"] .dir-pin`).click({ force: true });
        await page.waitForTimeout(200);
      }, { staged: async () => {
        await favourites(page, 2);
        same([await disabled(), await page.evaluate(() => document.querySelector('#work-view .dir-rows [data-entry-id="project:desk-clock"] .dir-pin').getAttribute("aria-pressed"))], [[false, true, false], "true"], "when the first save has settled its control is enabled, and the favourite behind it stays disabled");
      } });
      await held("search", async () => {
        await page.locator("#work-view input[type=search]").fill("desk");
        same(await disabled(), [true, null, null], "a search rebuilds the list and the pending control stays disabled");
        await page.locator("#work-view input[type=search]").fill("");
        same(await disabled(), [true, true, false], "and both are disabled again in the full list");
      });
      await held("details", async () => {
        await page.locator('#work-view .dir-rows [data-entry-id="project:desk-clock"] .dir-title').click();
        await page.waitForFunction(() => document.querySelector("#work-view .dir-dialog").open);
        await page.keyboard.press("Escape");
        await page.waitForFunction(() => !document.querySelector("#work-view .dir-dialog").open);
        same(await disabled(), [true, true, false], "the details leave them disabled");
      });
      // A storage event: another tab replaces the saved catalogue copy, which is shown here.
      await held("storage event", async () => {
        await elsewhere.evaluate(key => { const copy = JSON.parse(localStorage.getItem(key)); copy.generated_at = "2026-10-13T09:00:00Z"; localStorage.setItem(key, JSON.stringify(copy)); }, KEYS.snapshot);
        await page.waitForFunction(() => document.querySelector("#work-view .dir-connection").textContent.includes("saved browser copy was updated in another tab"));
        same(await disabled(), [true, true, false], "a storage event rebuilds the list and they stay disabled");
      });
      await elsewhere.close();
      // A catalogue read that lands.
      await held("catalogue read", async () => {
        const landed = page.waitForResponse(response => new URL(response.url()).pathname === "/api/v1/work");
        await reload(page);
        await landed;
        await page.waitForFunction(() => !document.querySelector("#work-view .dir-connection").textContent.includes("saved browser copy was updated in another tab"));
        same(await disabled(), [true, true, false], "a catalogue read that lands rebuilds the list and they stay disabled");
      });
      // A tab, and the list form. These choices wait behind the favourites and are saved after them.
      await held("tab", async () => {
        await workTab(page, "Projects");
        const projects = await disabled();
        check(projects[0] === true && projects[2] !== true, "another tab lists the pending favourite disabled");
        await workTab(page, "All");
        same(await disabled(), [true, true, false], "and the first tab again");
      }, { further: 2 });
      await held("list form", async () => {
        await page.locator("#work-view .dir-view").click();
        same([await page.evaluate(() => document.querySelector("#work-view .directory").dataset.view), await disabled()], ["cards", [true, true, false]], "the card grid shows them disabled too");
        await page.locator("#work-view .dir-view").click();
        same(await disabled(), [true, true, false], "and the compact list again");
      }, { further: 2 });
      await page.unroute("**/api/v1/work/preferences/save");
      const final = await service.read();
      same([final.revision - seeded.revision, final.preferences, await disabled(), await status(page)], [18, prefs(["field-notes", "desk-clock", "type-check"], "compact", "all"), [false, false, false], MEMORY],
        "when every choice has settled all controls are enabled and AID holds both favourites, the compact list and the tab, after exactly the saves that were chosen");
      await context.close();
    }

    // 15. Clear and logout leave the preference cache, and the keys of the retired adoption are left as they were:
    // a browser that still holds an earlier value and no marker is asked nothing and sends nothing.
    {
      const seeded = await seed(prefs(["field-notes"], "compact", "all"));
      const context = await session();
      const page = await tab(context);
      const earlierValue = JSON.stringify(prefs(["desk-clock"], "cards", "projects"));
      await page.evaluate(([key, value]) => localStorage.setItem(key, value), [RETIRED[0], earlierValue]);
      const posts = [];
      page.on("request", request => { if (request.method() === "POST" && request.url().endsWith("/preferences/save")) posts.push(request); });
      await login(page);
      await page.waitForTimeout(400);
      const kept = [JSON.stringify({ revision: seeded.revision, preferences: seeded.preferences }), earlierValue, null];
      const three = () => Promise.all([KEYS.cache, ...RETIRED].map(key => stored(page, key)));
      same([await three(), await page.evaluate(() => document.querySelectorAll("dialog[open]").length), posts.length, await status(page), (await service.read()).preferences],
        [kept, 0, 0, MEMORY, seeded.preferences], "an earlier value is neither offered nor sent, AID's preferences apply, and only the cache is written");
      await page.locator("#work-view .work-clear").click();
      await page.waitForFunction(key => localStorage.getItem(key) === null, KEYS.snapshot);
      same([await three(), await stored(page, KEYS.snapshot)], [kept, null], "Clear saved browser copy removes the catalogue copy and leaves the cache and the retired keys");
      await page.locator("#work-view .dir-empty button").click();
      await page.waitForFunction(() => /^Project list updated/.test(document.getElementById("receipt").textContent));
      await page.locator("#logout").click();
      await page.waitForFunction(key => localStorage.getItem(key) === null, KEYS.snapshot);
      same([await three(), await page.evaluate(() => Object.keys(localStorage).filter(key => /aid\.work\.(preferences|adoption)/.test(key)))], [kept, []], "logout leaves them too, and a fixture never writes the real keys");
      await context.close();
    }

  });

  await feature("Retired links and responsive Work", async () => {
    // 18. An old link of the removed transfer: its fragment is discarded and nothing of it is used.
    {
      await seed(prefs([]));
      const payload = Buffer.from(JSON.stringify({ schema: "aid.work-preferences/1", preferences: prefs(["northwind", "desk-clock"], "cards", "projects") }), "utf8").toString("base64url");
      const context = await session();
      const page = await tab(context, { hash: `#work-import=${payload}` });
      same(await page.evaluate(() => [location.hash, location.href.includes("work-import")]), ["#work", false], "an old transfer fragment leaves the address at once, before login");
      const posts = [];
      page.on("request", request => { if (request.method() === "POST" && request.url().endsWith("/preferences/save")) posts.push(request); });
      await login(page);
      await page.waitForTimeout(400);
      same([await page.evaluate(() => [document.querySelectorAll("dialog[open]").length > 0, document.querySelector("#work-view .dir-groups button").textContent, document.querySelector("#work-view .dir-groups [aria-pressed=true]").firstChild.textContent, location.hash]), await status(page), posts.length,
        await Promise.all(RETIRED.map(key => stored(page, key)))], [[false, "Favourites0", "Favourites", "#work"], MEMORY, 0, [null, null]], "no dialog, no notice, no save, and nothing of it reaches storage");
      // The same when the fragment is set in an open tab.
      await page.locator("#services-tab").click();
      await page.evaluate(hash => { location.hash = hash; }, `#work-import=${payload}`);
      await page.waitForFunction(() => location.hash === "#work" && !document.getElementById("work-view").hidden);
      await page.waitForFunction(() => /^Project list updated/.test(document.getElementById("receipt").textContent));
      await page.waitForTimeout(300);
      same([await page.evaluate(() => [document.querySelectorAll("dialog[open]").length > 0, document.querySelector("#work-view .dir-groups button").textContent, location.href.includes("work-import")]), await status(page), posts.length, (await service.read()).preferences],
        [[false, "Favourites0", false], MEMORY, 0, prefs([])], "set in an open tab it is discarded the same way and Work is the area shown");
      await context.close();
    }

    // 8. Dark at desktop, light and dark at 393 px: the core flow and no overflow. The favourites are seeded through
    // the API.
    for (const [name, viewport, colorScheme] of [["desktop-dark", DESKTOP, "dark"], ["mobile-light", MOBILE, "light"], ["mobile-dark", MOBILE, "dark"]]) {
      const mobile = viewport === MOBILE;
      await seed(prefs(["field-notes", "desk-clock", "northwind", "type-check"], "cards", "projects"));
      const context = await session({ viewport, colorScheme, ...(mobile ? { deviceScaleFactor: 3, hasTouch: true, isMobile: true } : {}) });
      const page = await tab(context);
      await login(page);
      await page.waitForFunction(() => document.querySelector('#work-view .dir-section:not(.dir-favourites) [data-entry-id="project:field-notes"] .dir-cover img')?.naturalWidth === 1);
      same(await page.evaluate(() => [document.documentElement.scrollWidth <= window.innerWidth, document.querySelectorAll("#work-view .dir-groups button").length, document.querySelectorAll("#work-view .dir-favourites .dir-card").length]), [true, 5, 3], `${name}: tabs and favourites without horizontal overflow`);
      // The launcher opened on the service's list form and tab: the band follows its toolbar.
      await page.setViewportSize({ width: viewport.width, height: 420 });
      same([await band(page, 100000), await band(page, 0)], [[true, true], [false, false]], `${name}: the band follows the toolbar of a launcher mounted on the service's layout`);
      await page.setViewportSize(viewport);
      await page.screenshot();
      if (mobile) {
        const title = page.locator('#work-view .dir-favourites [data-entry-id="project:northwind"] .dir-title');
        await title.scrollIntoViewIfNeeded();
        await title.tap();
        check(await page.evaluate(() => { const dialog = document.querySelector("#work-view .dir-dialog"), box = dialog.getBoundingClientRect(); return dialog.open && box.left >= 0 && box.right <= window.innerWidth + 1; }), `${name}: details fit the width`);
        await page.locator('#work-view .dir-detail-head button[aria-label="Close details"]').tap();
        await toolbarStyled(page);
        const narrow = await toolbar(page);
        same([narrow.order, narrow.hints, narrow.shown, narrow.fits], ["dir-tabrow dir-groups dir-view dir-find search dir-filter", 0, true, true], `${name}: tabs, search and filter fit the width in their order, without key hints`);
        await page.locator("#work-view .dir-filter-button").tap();
        check(await page.evaluate(() => { const box = document.querySelector("#work-view .dir-menu").getBoundingClientRect(); return box.width > 0 && box.left >= 0 && box.right <= window.innerWidth + 1 && document.documentElement.scrollWidth <= window.innerWidth; }), `${name}: the filter's list fits the width`);
        await page.locator("#work-view .dir-menu [data-value=unassigned]").tap();
        same([Array.from(new Set(await names(page))).sort(), await page.evaluate(() => location.search), (await toolbar(page)).fits], [[...PROJECT_NAMES].sort(), "?group=projects&filter=unassigned", true], `${name}: the tab's filter narrows the list`);
        await page.locator("#work-view .dir-groups button", { hasText: "All" }).first().tap();
        await page.locator("#work-view .dir-view").tap();
        await page.locator("#work-view input[type=search]").fill("clock");
        same([await names(page), await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)], [["Desk clock"], true], `${name}: search and compact rows fit`);
        await page.locator("#services-tab").tap();
        same(await page.evaluate(() => [location.hash, location.search, document.documentElement.scrollWidth <= window.innerWidth, document.getElementById("projects-view").textContent.trim()]), ["#services", "", true, "DDEV projects"], `${name}: Services and its renamed view`);
        await page.locator("#work-tab").tap();
        await page.waitForFunction(() => /^Project list updated/.test(document.getElementById("receipt").textContent));
        same(await page.evaluate(() => [location.search, document.querySelector("#work-view input[type=search]").value]), ["?q=clock&group=all", "clock"], `${name}: the search returns with the area`);
        await page.locator("#work-view .work-clear").tap();
        await page.waitForFunction(() => document.querySelector("#work-view .dir-empty h2")?.textContent === "Saved browser copy cleared");
        await page.waitForFunction(key => localStorage.getItem(key) === null, KEYS.snapshot);
        same([await names(page), await liveBlobs(page)], [[], 0], `${name}: clear`);
        await page.locator("#logout").tap();
        await page.waitForSelector("#login:not([hidden])");
        same(await page.evaluate(() => [Boolean(document.querySelector("#work-view .directory")), location.search]), [false, ""], `${name}: logout`);
      }
      await context.close();
    }

  });

  await feature("Catalogue refresh and stale completions", async () => {
    // U5: the real host and renderer with a deliberately non-cancelling client.
    // The host must reject old completions itself, even when a transport ignores
    // cancellation. All records, proofs, requests and browser storage are synthetic.
    {
      const context = await session(), page = await tab(context);
      await page.waitForFunction(() => Boolean(window.Directory));
      await page.evaluate(async ({ key }) => {
        const { mountWork } = await import("/work-view.js?proof-host");
        const { validateControls } = await import("/work-local.js");
        const { validateWork } = await import("/work-model.js");
        const root = document.createElement("section"); root.id = "proof-work"; document.body.append(root);
        const stamp = "2026-10-16T10:00:00Z";
        const directory = name => ({ schema: "cag-directory/1", generated_at: stamp, metadata_at: stamp, projects: [
          { id: "same", record_key: "project:same", kind: "project", name, collection: "personal" }
        ] });
        const requests = { work: [], local: [], action: [] }, timers = new Map(); let timerID = 0;
        const wait = kind => new Promise(resolve => requests[kind].push({ resolve, answered: false }));
        const resolve = (kind, index, result) => { const pending = requests[kind][index]; if (!pending || pending.answered) throw new Error("no pending " + kind + " " + index); pending.answered = true; pending.resolve(result); };
        const client = {
          showWork() {}, readWork: () => wait("work"), readLocal: () => wait("local"), readCovers: async () => null,
          actLocal(body) { const result = wait("action"); requests.action.at(-1).body = body; return result; },
          readWorkPreferences: async () => ({ available: true, persistent: false, reason: null, revision: 1,
            preferences: { pins: [], view: "compact", filters: { group: "projects" }, collectionsVersion: 2 } }),
          readSetup: async () => null, readWorkOrganization: async () => null
        };
        const controls = (sourceContext, running = false) => validateControls({ schema: "aid.controls/v1", sourceContext, availability: "ok", reason: "", epoch: "proof-epoch", observed_at: stamp,
          enrollments: [{ id: "same", record_key: "project:same", surface_id: "dev", label: "Synthetic server", manager: "command", state: running ? "running" : "stopped", readiness: "unchecked", reason: "", message: "",
            revision: running ? 2 : 1, run_id: running ? "proof-run" : "", changed_at: stamp, can_start: !running, can_stop: running, url: "", phases: [], notes: [] }] });
        // A saved copy can contain an untrusted extra member. It grants nothing.
        localStorage.setItem(key, JSON.stringify({ ...directory("Saved A"), sourceContext: "b".repeat(64) }));
        const view = mountWork(root, client, { environment: {
          hidden: () => false, setTimer(run, delay) { const id = ++timerID; timers.set(id, { run, delay }); return id; }, clearTimer: id => timers.delete(id)
        } });
        window.__proof = { requests, view, directory,
          work(index, name, sourceContext, problem = null) {
            if (problem) return resolve("work", index, { problem });
            const { directory: records, connection, sourceContext: proof } = validateWork({ schema: "aid.work/v1", status: "ok", reason: null,
              connection: { state: "connected", message: "" }, directory: directory(name), sourceContext });
            resolve("work", index, { directory: records, connection, sourceContext: proof });
          },
          local: (index, sourceContext, running = false) => resolve("local", index, controls(sourceContext, running)),
          action: (index, sourceContext, running = false) => resolve("action", index, { outcome: "accepted", controls: controls(sourceContext, running) }),
          poll() { const due = [...timers].find(([, timer]) => [2000, 15000].includes(timer.delay)); if (!due) throw new Error("no due proof poll"); timers.delete(due[0]); due[1].run(); }
        };
        view.begin({ fixture: true }); view.show(true);
      }, { key: KEYS.snapshot });
      const waitRequests = (kind, count) => page.waitForFunction(([kind, count]) => window.__proof.requests[kind].length >= count, [kind, count]);
      const nameIs = name => page.waitForFunction(want => document.querySelector("#proof-work .dir-title")?.textContent === want, name);
      const button = () => page.evaluate(() => { const node = document.querySelector("#proof-work .dir-local:not([hidden]) .work-local-act");
        return node ? [node.textContent, node.getAttribute("aria-disabled") !== "true"] : null; });
      const ready = verb => page.waitForFunction(want => { const node = document.querySelector("#proof-work .dir-local:not([hidden]) .work-local-act"); return node?.textContent === want && node.getAttribute("aria-disabled") !== "true"; }, verb);
      const idle = () => page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
      const replyWork = (index, name, proof, problem) => page.evaluate(args => window.__proof.work(...args), [index, name, proof, problem]);
      const replyLocal = (index, proof, running = false) => page.evaluate(args => window.__proof.local(...args), [index, proof, running]);
      const reloadProof = () => page.evaluate(() => { void window.__proof.view.reload(); });
      const clickProof = () => page.evaluate(() => document.querySelector("#proof-work .dir-local:not([hidden]) .work-local-act").click());
      const A = "a".repeat(64), B = "b".repeat(64), C = "c".repeat(64);
      await waitRequests("work", 1); await nameIs("Saved A");
      await idle();
      same(await button(), null, "saved A and delayed live B never join B's controls, even with a stored digest and identical keys");
      await replyWork(0, null, null, "network"); await idle();
      same([await button(), await page.locator("#proof-work .dir-title").textContent()], [null, "Saved A"], "failed live B cannot authorize saved A records with identical keys");
      await reloadProof(); await waitRequests("work", 2);
      await replyWork(1, "Live B", B); await waitRequests("local", 1); await replyLocal(0, B); await ready("Start");
      same([await button(), JSON.parse(await stored(page, KEYS.snapshot))], [["Start", true], await page.evaluate(() => window.__proof.directory("Live B"))], "only matching live B enables Start; the saved bytes stay exactly the owner projection");
      await page.evaluate(() => { window.__staleB = document.querySelector("#proof-work .work-local-act"); window.__proof.poll(); });
      await waitRequests("local", 2); // An old B poll remains in flight across reload and failure.
      await reloadProof(); await waitRequests("work", 3);
      await page.evaluate(() => window.__staleB.click()); await replyLocal(1, B); await idle();
      same([await button(), await page.evaluate(() => window.__proof.requests.action.length)], [null, 0], "reload immediately revokes stale Start and an earlier matching poll cannot restore it");
      await replyWork(2, null, null, "network"); await idle();
      same([await button(), await page.locator("#proof-work .dir-title").textContent()], [null, "Live B"], "a failed live read retains last-good records read-only");
      await reloadProof(); await waitRequests("work", 4); await replyWork(3, "Retained B", null);
      await nameIs("Retained B"); await idle();
      same(await button(), null, "a successful envelope with null source proof is retained display, never Start or Stop authority");
      await reloadProof(); await waitRequests("work", 5); await replyWork(4, "Live C", C);
      await waitRequests("local", 3); await replyLocal(2, B); await idle();
      same(await button(), null, "live C with the same record and enrollment keys refuses B controls");
      await page.evaluate(() => window.__proof.poll()); await idle();
      same([await button(), await page.evaluate(() => window.__proof.requests.local.length)], [null, 3], "a changed answering source ends the association and cannot recover from an earlier matching control result");
      await reloadProof(); await waitRequests("work", 6); await replyWork(5, "Fresh C", C);
      await waitRequests("local", 4); await replyLocal(3, C); await ready("Start");
      await page.evaluate(() => window.__staleB.click()); await idle();
      same(await page.evaluate(() => window.__proof.requests.action.length), 0, "a detached B button cannot act on the newly proved C association");
      await clickProof(); await waitRequests("action", 1);
      same(await page.evaluate(() => window.__proof.requests.action[0].body), { id: "same", action: "start", epoch: "proof-epoch", revision: 1, run_id: "" }, "proved Start keeps the five-member action unchanged");
      await reloadProof(); await waitRequests("work", 7); await replyWork(6, "Current C", C);
      await waitRequests("local", 5); await replyLocal(4, C, true); await ready("Stop");
      await page.evaluate(proof => window.__proof.action(0, proof, false), C); await idle();
      same(await button(), ["Stop", true], "an old action completion cannot replace a newer live directory association, even with the same proof");
      await page.evaluate(() => { window.__staleStop = document.querySelector("#proof-work .work-local-act"); window.__staleStop.click(); });
      await waitRequests("action", 2);
      same(await page.evaluate(() => window.__proof.requests.action[1].body.action), "stop", "proved Stop uses the same association gate as Start");
      const other = await tab(context);
      const replace = name => other.evaluate(({ key, name }) => {
        const stamp = "2026-10-16T10:00:00Z";
        localStorage.setItem(key, JSON.stringify({ schema: "cag-directory/1", generated_at: stamp, metadata_at: stamp,
          projects: [{ id: "same", record_key: "project:same", kind: "project", name, collection: "personal" }], sourceContext: "c".repeat(64) }));
      }, { key: KEYS.snapshot, name });
      await replace("Cross-tab A"); await nameIs("Cross-tab A");
      await page.evaluate(proof => { window.__staleStop.click(); window.__proof.action(1, proof, false); }, C); await idle();
      same([await button(), await page.evaluate(() => window.__proof.requests.action.length)], [null, 2], "cross-tab replacement revokes Stop, ignores late action completion and never trusts a stored proof");
      await reloadProof(); await waitRequests("work", 8);
      await replace("Cross-tab B"); await nameIs("Cross-tab B");
      await replyWork(7, "Late C", C); await idle();
      same([await page.locator("#proof-work .dir-title").textContent(), await button()], ["Cross-tab B", null], "a Work completion from before storage replacement cannot overwrite or authorize the replacement");
      await reloadProof(); await waitRequests("work", 9); await replyWork(8, "Reproved C", C);
      await waitRequests("local", 6); await replyLocal(5, C, true); await ready("Stop");
      same(await button(), ["Stop", true], "matching current live Work and controls reestablish normal availability after replacement");
      await page.evaluate(key => window.dispatchEvent(new StorageEvent("storage", { key, storageArea: localStorage, newValue: localStorage.getItem(key) })), KEYS.snapshot);
      await idle();
      same(await button(), null, "a storage replacement notification invalidates even a byte-identical owner projection");
      await reloadProof(); await waitRequests("work", 10); await replyWork(9, "Before clear", C);
      await waitRequests("local", 7); await replyLocal(6, C); await ready("Start");
      await page.evaluate(() => { window.__proof.poll(); document.querySelector("#proof-work .work-clear").click(); });
      await waitRequests("local", 8); await replyLocal(7, C); await idle();
      same([await button(), await page.locator("#proof-work .dir-title").count(), await stored(page, KEYS.snapshot)], [null, 0, null], "clear/resetCopy ends earlier polls and removes records without preserving authority");
      await reloadProof(); await waitRequests("work", 11);
      await page.evaluate(() => window.__proof.view.end({ forget: true }));
      await replyWork(10, "After logout", C); await idle();
      same([await page.locator("#proof-work .directory").count(), await stored(page, KEYS.snapshot)], [0, null], "logout rejects late Work and leaves no saved record or source proof");
      await page.evaluate(() => { window.__proof.view.begin({ fixture: true }); window.__proof.view.show(true); });
      await waitRequests("work", 12); await replyWork(11, "New login A", A); await nameIs("New login A");
      const nextLocal = await page.evaluate(() => window.__proof.requests.local.length - 1);
      await replyLocal(nextLocal, A); await ready("Start");
      same(await button(), ["Start", true], "a new login establishes only its own matching live association");
      await page.evaluate(() => window.__proof.view.end({ forget: true }));
      await context.close();
    }

  });

  await feature("Setup walkthrough", async () => {
    // Synthetic setup answers over the fixture's real Work, Services and Artifacts answers. No folder is read.
    const iid = (prefix, n = 0) => { const bytes = Buffer.alloc(16); bytes.writeUInt32BE(n); return `${prefix}_${bytes.toString("base64url")}`; };
    for (const options of [{ viewport: DESKTOP }, { viewport: { width: 390, height: 844 }, colorScheme: "dark", reducedMotion: "reduce" }]) {
      await seed(prefs([]));
      const context = await session(options), home = "/Users/example", posts = [];
      const s = { schema: "aid.setup/1", available: true, persistent: true, reason: null, revision: 0, setup: { workspace: { title: null, root: null, suggestedRoots: [`${home}/Developer`, `${home}/dev`, `${home}/src`] },
        provider: { desired: null, applied: { mode: "none", catalogueDirectory: null, workspaceRoot: null }, state: "none-staged" }, bindings: [], progress: { lastStep: "login" } } };
      const o = { schema: "aid.work-organization/1", available: true, persistent: true, reason: null, revision: 0, organization: { namespaces: [], assignments: [], legacyMigration: "not-applicable" }, bindings: [] };
      let surveyBusy = true, releaseSurvey, heldSurvey = new Promise(resolve => { releaseSurvey = resolve; }), missing = 0, registerFault = false;
      await context.route(url => url.pathname === "/api/v1/work", route => {
        if (!s.setup.workspace.root) return route.fulfill(refusal("unconfigured", "work-unconfigured"));
        // Discovery is still running for the first reads after the choice.
        if (missing-- > 0) return route.fulfill(refusal("missing", "projection-missing"));
        // One project gets a second checkout, which is another record and the same project.
        return route.fetch().then(async response => {
          const work = await response.json(), project = work.directory.projects.find(entry => entry.kind === "project");
          work.directory.projects.push({ ...project, record_key: `${project.record_key}@second`, repository: "/synthetic/second" });
          return route.fulfill({ response, json: work });
        }).catch(() => {});
      });
      await context.route(url => url.pathname.startsWith("/api/v1/setup") || url.pathname === "/api/v1/work/organization", async route => {
        const request = route.request(), path = new URL(request.url()).pathname;
        if (path === "/api/v1/work/organization") return route.fulfill(json(o));
        if (path === "/api/v1/setup/runtime") return route.fulfill(json(s.setup.workspace.root
          ? { schema: "aid.setup-runtime/1", mode: "bundled", producerId: iid("pr"), registrationDigest: "a".repeat(64), catalogueContext: fixtureContext, registrationConfirmed: true, workerOwned: true }
          : { schema: "aid.setup-runtime/1", mode: "none", producerId: null, registrationDigest: null, catalogueContext: null, registrationConfirmed: false, workerOwned: false }));
        if (request.method() === "GET") return route.fulfill(json(s));
        const body = request.postDataJSON(); posts.push({ path, body });
        if (path.endsWith("/root/survey")) {
          if (surveyBusy) { surveyBusy = false; return route.fulfill(json({ error: "survey-busy" }, 503)); }
          if (body.path.endsWith("/Developer")) return route.fulfill(json({ path: body.path, repositories: 23, partial: false }));
          if (body.path.endsWith("/dev")) return route.fulfill(json({ path: body.path, repositories: 170, partial: true }));
          await heldSurvey;
          return route.fulfill(json({ path: body.path, repositories: 0, partial: false })).catch(() => {});
        }
        if (path.endsWith("/root/validate")) {
          if (body.path.endsWith("/dev")) return route.fulfill(json({ canonicalPath: body.path, verdict: "refused", reason: "writable-by-others" }));
          if (body.path === "~/gone") return route.fulfill(json({ canonicalPath: null, verdict: "refused", reason: "missing" }));
          return route.fulfill(json({ canonicalPath: body.path.replace("~", home), verdict: "ok" }));
        }
        assert.ok(path.endsWith("/root/register"), path);
        if (registerFault) { registerFault = false; return route.fulfill(json({ error: "root-overlap" }, 422)); }
        const root = { rootId: iid("rt", ++s.revision), path: body.confirmCanonicalPath, identity: "matched" };
        s.setup.workspace = { title: null, root, suggestedRoots: [`${home}/src`] };
        s.setup.provider = { desired: { producerId: iid("pr"), mode: "bundled", catalogueDirectory: null, rootId: root.rootId }, applied: { mode: "bundled", catalogueDirectory: "/synthetic/catalogue", workspaceRoot: root.path }, state: "in-sync" };
        missing = 2;
        return route.fulfill(json(s));
      });
      const page = await tab(context, { hash: "#walkthrough" });
      await login(page, { wait: null });
      const button = name => page.getByRole("button", { name, exact: true }), heading = name => page.getByRole("heading", { name, exact: true });
      const focusText = () => page.evaluate(() => document.activeElement?.textContent);
      const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);
      const words = folder => page.locator(`[data-folder="${home}/${folder}"]`);
      await heading("Where do you keep your projects?").waitFor();
      await words("Developer").getByText("Count not available yet", { exact: true }).waitFor();
      await words("dev").getByText("At least 170 Git repositories", { exact: true }).waitFor();
      same([await words("Developer").textContent(), await words("src").textContent()], ["23 Git repositories", "Counting Git repositories…"], "each detected folder shows its own count as it arrives");
      check(!await page.getByLabel("Folder path", { exact: true }).isVisible(), "typing a path is the secondary route");
      check(await fits(), "the folder choice fits the page");
      same(posts.filter(p => !p.path.endsWith("/root/survey")), [], "showing the choices checks and saves nothing");

      // Every control of a step shows keyboard focus, without relying on an outline.
      const unmarked = () => page.evaluate(() => [...document.querySelectorAll(".setup-sheet button, .setup-sheet summary, .setup-sheet input")].filter(n => !n.disabled && n.checkVisibility()).filter(n => {
        n.blur(); const before = getComputedStyle(n).boxShadow; n.focus();
        return !n.matches(":focus-visible") || getComputedStyle(n).boxShadow === before || !getComputedStyle(n).boxShadow.includes("inset");
      }).map(n => n.textContent || n.name));
      await page.keyboard.press("Tab");
      same(await unmarked(), [], "every control of the folder step shows keyboard focus");
      await button("Use this folder: ~/dev").click();
      const field = page.getByLabel("Folder path", { exact: true }), error = page.locator("#setup-folder-error");
      await error.getByText(/This demo cannot open folders/).waitFor();
      check(await field.evaluate((n, path) => n === document.activeElement && n.value === path && n.getAttribute("aria-invalid") === "true" && n.ariaDescribedByElements.some(e => e.id === "setup-folder-error"), `${home}/dev`), "a refused suggestion reports at the path field, which takes focus");
      await field.fill("~/gone");
      check(!await error.isVisible() && await field.evaluate(n => !n.hasAttribute("aria-invalid")), "editing clears the error");
      await field.press("Enter");
      await error.getByText(/This demo cannot open folders/).waitFor();
      await field.fill("");
      await field.press("Enter");
      await error.getByText(/Enter the path/).waitFor();
      registerFault = true;
      await field.fill("~/work");
      await field.press("Enter");
      await error.getByText(/overlaps/).waitFor();
      same(s.setup.workspace.root, null, "a refused folder is not saved");
      releaseSurvey();

      const before = posts.length;
      await button("Use this folder: ~/Developer").focus();
      await page.keyboard.press("Enter");
      await heading("What AID found").waitFor();
      same(posts.slice(before).filter(p => !p.path.endsWith("/root/survey")).map(p => [p.path, p.body.confirmCanonicalPath ?? p.body.path]), [["/api/v1/setup/root/validate", `${home}/Developer`], ["/api/v1/setup/root/register", `${home}/Developer`]], "one press checks the folder and saves exactly the path that was checked");
      same(await focusText(), "What AID found", "the next step takes focus");
      await page.getByText("Looking for projects…", { exact: true }).waitFor();
      const projects = page.getByRole("region", { name: "Projects", exact: true }), services = page.getByRole("region", { name: "Services", exact: true }), artifacts = page.getByRole("region", { name: "Artifacts", exact: true });
      await projects.getByText(/^\d+ projects found/).waitFor();
      same(await focusText(), "What AID found", "results arriving do not move focus");
      await page.waitForFunction(() => /projects found/.test(document.querySelector(".work-setup > [role=status]").textContent));
      const listening = await services.locator(".setup-found").textContent();
      check(/^\d+ process(es)? listening on \d+ address(es)?(, and \d+ more address(es)? with no confirmed process)?\.$/.test(listening), "observed listeners are counted");
      check(/port does not show whether an app works/.test(await services.textContent()), "a listening port is not presented as health");
      await services.getByText(/^Shows listening apps, containers, DDEV projects, Tailscale addresses and scheduled jobs\./).waitFor();
      await artifacts.getByText(/Nothing is scanned until you start it\.$/).waitFor();
      await artifacts.getByText(/A scan is not available right now/).waitFor();
      check(await fits(), "the summary fits the page");
      const links = await projects.locator(".setup-names button").allTextContents(), rest = Number((await projects.locator(".setup-names li").last().textContent()).match(/^and (\d+) more$/)?.[1] ?? 0);
      const [distinct, checkouts] = (await projects.locator(".setup-found").textContent()).match(/\d+/g).map(Number);
      same([new Set(links).size, links.length + rest, checkouts], [links.length, distinct, distinct + 1], "a project with two checkouts is one project and one link");
      await page.keyboard.press("Tab");
      same(await unmarked(), [], "every control of the summary shows keyboard focus");
      // Settings opened from the header refreshes the summary and keeps its own focus.
      await page.getByRole("button", { name: "Settings", exact: true }).click();
      await page.locator("#settings-source-ddev:enabled").waitFor();
      const reread = page.waitForResponse(r => new URL(r.url()).pathname === "/api/v1/services/settings");
      await page.keyboard.press("Escape");
      await reread;
      same(await page.evaluate(() => document.activeElement.id), "settings-open", "closing settings opened from the header leaves focus there");

      await button("Change Services settings").click();
      await page.getByRole("dialog", { name: "Settings" }).waitFor();
      await page.keyboard.press("Escape");
      same(await page.evaluate(() => document.activeElement.getAttribute("aria-label")), "Change Services settings", "closing settings returns to the control that opened them");
      await button("Pause setup").click();
      await button("Setup walkthrough").click();
      await heading("What AID found").waitFor();
      await button("Change project folder").click();
      await button("Keep this folder").click();
      await heading("What AID found").waitFor();
      const registers = () => posts.filter(p => p.path.endsWith("/root/register"));
      same(registers().length, 2, "keeping the folder does not register it again");

      // A registered folder is replaced only after a confirmation that names both.
      const first = structuredClone(s.setup.workspace.root);
      s.setup.workspace.explicitFolders = [{ rootId: first.rootId, relativePath: "notes", path: `${first.path}/notes` }];
      await button("Pause setup").click();
      await button("Setup walkthrough").click();
      await button("Change project folder").click();
      const confirmation = heading("Switch project folder?"), panelText = () => page.locator(".setup-body").innerText();
      await button("Switch to this folder: ~/src").focus();
      await page.keyboard.press("Enter");
      await confirmation.waitFor();
      same(await focusText(), "Switch project folder?", "the confirmation takes focus");
      const asked = await panelText();
      for (const words of [first.path, `${home}/src`, "The folder without Git that you included", "no longer apply to any project", "Files in both folders stay as they are."]) check(asked.includes(words), `the confirmation states: ${words}`);
      check(await fits(), "the confirmation fits the page");
      await page.keyboard.press("Tab");
      same(await unmarked(), [], "every control of the confirmation shows keyboard focus");
      await button("Cancel").focus();
      await page.keyboard.press("Enter");
      await heading("Where do you keep your projects?").waitFor();
      same([await page.evaluate(() => document.activeElement.getAttribute("aria-label")), registers().length, s.setup.workspace.root], ["Switch to this folder: ~/src", 2, first], "cancelling changes nothing and returns to the button");
      await page.getByText("Use another folder", { exact: true }).click();
      await field.fill("~/next");
      await field.press("Enter");
      await confirmation.waitFor();
      same(registers().length, 2, "a typed path asks as well");
      await page.keyboard.press("Escape");
      await heading("Where do you keep your projects?").waitFor();
      same([registers().length, s.setup.workspace.root], [2, first], "Escape cancels the confirmation and changes nothing");
      await field.fill("~/next");
      await field.press("Enter");
      await confirmation.waitFor();
      await button("Switch to new folder").focus();
      await page.keyboard.press("Enter");
      await heading("What AID found").waitFor();
      same(registers().slice(2).map(p => [p.body.confirmCanonicalPath, p.body.replaceRootId]), [[`${home}/next`, first.rootId]], "confirming replaces exactly the folder that was shown");
      await projects.getByText(/^\d+ projects found/).waitFor();
      await button("Open Services").click();
      const shown = await page.locator("#process-count").textContent(), [processes, confirmedAddresses, others = 0] = listening.match(/\d+/g).map(Number);
      same([await page.evaluate(() => [location.hash, document.activeElement.id]), shown.startsWith(`${processes} ${processes === 1 ? "process" : "processes"} · ${confirmedAddresses + others} ${confirmedAddresses + others === 1 ? "listener" : "listeners"}${others ? ` · ${others} unconfirmed` : ""}`)], [["#services", "services-tab"], true], "Services opens with the same numbers");
      await page.locator("#work-tab").click();
      await page.getByRole("button", { name: "Settings", exact: true }).click();
      await page.getByRole("dialog", { name: "Settings" }).getByRole("button", { name: "Setup walkthrough" }).click();
      const saves = page.prefRequests.filter(r => r.method() === "POST").length;
      await button("Finish").click();
      await page.waitForFunction(() => document.querySelector("#work-view .dir-groups [aria-pressed=true]")?.textContent.startsWith("Projects"));
      check((await names(page)).length > 0, "finishing shows the projects that were found");
      same([page.prefRequests.filter(r => r.method() === "POST").length, (await service.read()).preferences.filters.group], [saves, "favourites"], "and leaves the saved opening tab alone");
      await context.close();
    }
  });

  await feature("Setup and project organization", async () => {
    // U4: production assets/CSP and the real host/client with complete typed
    // synthetic API answers. No real workspace is read or operator invoked.
    for (const viewport of [DESKTOP, { width: 390, height: 844 }]) {
      await seed(prefs([], "compact", "projects"));
      const context = await session({ viewport });
      const iid = (prefix, n = 0) => { const bytes=Buffer.alloc(16);bytes.writeUInt32BE(n);return `${prefix}_${bytes.toString('base64url')}`; };
      const s = { schema:"aid.setup/1",available:true,persistent:true,reason:null,revision:0,setup:{workspace:{title:null,root:null},provider:{desired:null,applied:{mode:"external",catalogueDirectory:"/synthetic/catalogue",workspaceRoot:null},state:"none-staged"},bindings:[],progress:{lastStep:"workspace"}} };
      const o = { schema:"aid.work-organization/1",available:true,persistent:true,reason:null,revision:0,organization:{namespaces:[],assignments:[],legacyMigration:"available"},bindings:[] };
      const records=[{id:"same",record_key:"project:same@one",kind:"project",name:"Declared one",repository:"/synthetic/projects/one",collection:"customers"},
        {id:"same",record_key:"project:same@two",kind:"project",name:"Declared two",repository:"/synthetic/projects/two",collection:"unclassified"}];
      const stamp="2026-10-15T12:00:00Z", posts=[]; let serial=1, failAssignment=false, failMainOnce=false, conflictDelete=false, conflictNamespaces=null, uncertain=false;
      const candidate = (n, display, record = null, markers = []) => ({candidateId:iid("cd",n),display,record,markers});
      const folders = [candidate(1,"one",{recordKey:records[0].record_key,projectId:"same"},["git","project-yml"]),candidate(2,"missing"),candidate(3,"nested",null,["git"]),candidate(4,"incomplete",{recordKey:"project:incomplete",projectId:null},["git"])];
      let expireCursor=false, expireCandidate=false, delayedFolder=null, delayedResolve=null, delayedValidation=null;
      let unavailableStore = null, delayedSettings = null;
      await context.route(url=>url.pathname==="/api/v1/work/refresh",route=>route.fulfill(json({error:"refresh-unavailable"},503)));
      // The whole U4 setup API below is authored synthetic state, including this
      // legacy external selection. Actual backend runtime/Work/control proofs
      // above are separately read unchanged; none is rewritten to claim external.
      const legacyRuntime=()=>({schema:"aid.setup-runtime/1",mode:"external",producerId:null,registrationDigest:null,catalogueContext:fixtureContext,registrationConfirmed:false,workerOwned:false});
      let runtimeAnswer=legacyRuntime();
      const candidatePaths = new Map(folders.map(e=>[e.candidateId,`/synthetic/projects/${e.display}`]));
      const proof=()=>{o.bindings=s.setup.bindings.map(({path,reason,main,...b})=>b);};
      await context.route(url=>url.pathname==="/api/v1/work",route=>route.fulfill(json({schema:"aid.work/v1",sourceContext:fixtureContext,status:"ok",reason:null,connection:{state:"connected",message:""},directory:{schema:"cag-directory/1",metadata_at:stamp,generated_at:stamp,projects:records}})));
      await context.route(url=>url.pathname.startsWith("/api/v1/setup")||url.pathname.startsWith("/api/v1/work/organization"),async route=>{
        const url=new URL(route.request().url()), path=url.pathname, request=route.request();proof();
        if(path==="/api/v1/setup/runtime")return route.fulfill(json(runtimeAnswer||{error:"runtime-unavailable"},runtimeAnswer?200:503));
        if (request.method() === "GET" && path === unavailableStore) {
          const envelope = path === "/api/v1/setup" ? { ...s, setup: null } : { ...o, organization: null, bindings: [] };
          return route.fulfill(json({ ...envelope, available: false, reason: "unreadable", revision: 0 }));
        }
        if (path === "/api/v1/setup" && delayedSettings) await delayedSettings;
        if(request.method()==="GET")return route.fulfill(json(path==="/api/v1/setup"?s:o));
        const b=request.postDataJSON();posts.push({path,body:b});
        if (path.endsWith("/root/validate")) {
          if (delayedValidation) await delayedValidation;
          if (!b.path || b.path === "~/dev") return route.fallback();
          if (b.path === "/synthetic/unavailable") return route.fulfill(json({error:"unavailable"},503));
          return route.fulfill(json({canonicalPath:b.path,verdict:"ok"}));
        }
        if(path.endsWith("/directory/list")){
          if(delayedFolder){const wait=delayedFolder;delayedFolder=null;await wait;}
          if(b.cursor&&expireCursor)return route.fulfill(json({error:"cursor-unknown"},422));
          if(b.parent&&expireCandidate)return route.fulfill(json({error:"candidate-unknown"},422));
          const entries=b.parent?[candidate(5,"child",null,["project-yml"])]:b.cursor?[folders[3]]:folders.slice(0,3);
          return route.fulfill(json({rootId:b.rootId,parent:b.parent,entries,omitted:b.parent?{}:{unreadable:1,symlink:2},truncated:!b.parent,incomplete:!b.parent,nextCursor:!b.parent&&!b.cursor?"page-two":null}));
        }
        if(path.endsWith("/directory/resolve")){
          if(delayedResolve){const wait=delayedResolve;delayedResolve=null;await wait;}
          if(expireCandidate)return route.fulfill(json({error:"candidate-refused",reason:"missing"},422));
          const entry=b.relativePath==="nested/child"?candidate(5,"child",null,["project-yml"]):folders.find(e=>e.display===b.relativePath);
          return route.fulfill(json(entry||{error:"candidate-refused",reason:"missing"},entry?200:422));
        }
        const organization=path.startsWith("/api/v1/work/organization"), target=organization?o:s;
        if(b.ifRevision!==target.revision)return route.fulfill(json({error:"revision-conflict"},409));
        if(organization&&path.endsWith("/save")&&(conflictDelete||conflictNamespaces)){conflictDelete=false;const change=conflictNamespaces;conflictNamespaces=null;change?.();o.revision++;return route.fulfill(json({error:"revision-conflict"},409));}
        if(organization&&path.endsWith("/save")&&failAssignment){failAssignment=false;return route.fulfill(json({error:"work-organization-write-failed"},503));}
        if(organization&&path.endsWith("/save")&&uncertain){o.reason="durability-uncertain";return route.fulfill(json({error:"work-organization-write-uncertain"},503));}
        if(path.endsWith("/checkouts/main")&&failMainOnce){failMainOnce=false;return route.fulfill(json({error:"setup-write-failed"},503));}
        target.revision++;
        if(path.endsWith("/root/register"))s.setup.workspace.root={rootId:iid("rt"),path:b.confirmCanonicalPath,identity:"matched"};
        else if(path.endsWith("/workspace/save"))s.setup.workspace.title=b.title;
        else if(path.endsWith("/provider/stage")){s.setup.provider.desired={producerId:b.mode==="none"?null:iid("pr",serial++),mode:b.mode,catalogueDirectory:b.catalogueDirectory,rootId:b.mode==="bundled"?s.setup.workspace.root.rootId:null};s.setup.provider.state="apply-pending";}
        else if(path.endsWith("/checkouts/register")){
          const registered=[],skipped=[];
          for(const candidateId of b.candidateIds){const entry=folders.find(e=>e.candidateId===candidateId);
            if(expireCandidate){skipped.push({candidateId,reason:"candidate-unknown"});continue;}
            if(!entry?.record){skipped.push({candidateId,reason:"record-absent"});continue;}
            if(s.setup.bindings.some(x=>x.recordKey===entry.record.recordKey)){skipped.push({candidateId,reason:"already-bound"});continue;}
            const bindingId=iid("bd",serial++);s.setup.bindings.push({bindingId,...entry.record,path:candidatePaths.get(candidateId),state:"resolved",reason:null});registered.push(bindingId);}
          proof();return route.fulfill(json({...s,registered,skipped}));
        }
        else if(path.endsWith("/register-records")){
          const registered=[],skipped=[];
          for(const key of b.recordKeys){if(s.setup.bindings.some(x=>x.recordKey===key)){skipped.push({recordKey:key,reason:"already-bound"});continue;}
            const row=records.find(r=>r.record_key===key),bindingId=iid("bd",serial++);s.setup.bindings.push({bindingId,recordKey:key,projectId:row.id,path:row.repository,state:"resolved",reason:null});registered.push(bindingId);}
          proof();return route.fulfill(json({...s,registered,skipped}));
        }
        else if(path.endsWith("/checkouts/main")){
          for(const binding of s.setup.bindings)binding.main=binding.bindingId===b.bindingId;
        }
        else if(path.endsWith("/namespaces/create")){
          const created=iid("ns",serial++);o.organization.namespaces.push({id:created,label:b.label});return route.fulfill(json({...o,created}));
        }
        else if(path.endsWith("/save"))o.organization=b.organization;
        return route.fulfill(json(target));
      });
      const page=await tab(context);await login(page);
      const setupButton = name => page.getByRole("button", { name, exact: true });
      const openWalkthrough = async () => {
        await setupButton("Settings").click();
        await page.getByRole("dialog", { name: "Settings" }).getByRole("button", { name: "Setup walkthrough" }).click();
      };
      // Before setup is ready the details say what the edit needs.
      const editButton = setupButton("Edit group / name"), needed = page.getByText(/choose a workspace folder and confirm the source of the project list before you change the group, name or main folder/);
      await page.locator(".dir-title:visible").first().click();
      same([await editButton.isDisabled(), await needed.count(), await page.getByText(/before you change the main folder/).count()], [true, 1, 0], "one sentence says what a group, name or main folder needs");
      check(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), "the explanation fits the window");
      await page.getByRole("button", { name: "Close details" }).click();
      for (const [path, message] of [["/api/v1/setup", "The workspace settings are not available"], ["/api/v1/work/organization", "The groups and names are not available"]]) {
        unavailableStore = path;
        await openWalkthrough();
        await page.getByText(new RegExp(message)).waitFor();
        unavailableStore = null;
        await setupButton("Reload settings").press("Enter");
        await setupButton("Use this path").waitFor();
        check(await page.evaluate(() => document.activeElement?.textContent === "Where do you keep your projects?"), "recovered walkthrough returns focus to its heading");
        await setupButton("Pause setup").click();
      }
      await page.getByRole("button",{name:"Work settings",exact:true}).click();
      await page.getByRole("heading",{name:"Workspace",exact:true}).waitFor();
      const workspacePath = page.getByLabel("Workspace folder", { exact: true });
      const folderError = page.locator("#setup-folder-error");
      await workspacePath.fill("~/dev");
      await setupButton("Check folder").click();
      await folderError.waitFor();
      check((await folderError.textContent()).includes("The demo cannot open folders on your Mac"), "the actual fixture says that it opens no folder");
      check(await workspacePath.evaluate(n => n.validity.customError && n.getAttribute("aria-invalid") === "true" && n.ariaDescribedByElements.includes(n.nextElementSibling)), "the refused folder carries its inline error");
      await workspacePath.fill("/synthetic/unavailable");
      check(!await folderError.isVisible() && await workspacePath.evaluate(n => n.validity.valid && !n.hasAttribute("aria-invalid")), "editing clears the previous error and invalid state");
      await setupButton("Check folder").click();
      await folderError.getByText(/try again/).waitFor();
      check(await workspacePath.evaluate(n => n.validity.valid), "a failed validation request allows retry without declaring the path invalid");
      let releaseValidation;
      delayedValidation = new Promise(resolve => { releaseValidation = resolve; });
      await workspacePath.fill("/synthetic/projects");
      await setupButton("Check folder").click();
      await workspacePath.fill("/synthetic/other");
      await workspacePath.fill("/synthetic/projects");
      releaseValidation();
      await page.waitForFunction(() => !Array.from(document.querySelectorAll(".setup-body button")).find(b => b.textContent === "Check folder").disabled);
      delayedValidation = null;
      check(!await folderError.isVisible() && !await page.getByLabel("Use this folder in Work.").count(), "editing during validation discards the old reply even if the same text is restored");
      await page.getByLabel("Workspace title",{exact:false}).fill("Synthetic workspace");
      await page.getByRole("button",{name:"Check folder",exact:true}).click();
      await page.getByLabel("Use this folder in Work.",{exact:true}).check();
      await page.getByRole("button",{name:"Confirm folder and continue",exact:true}).click();
      await page.getByRole("heading",{name:"Source",exact:true}).waitFor();
      same(s.setup.workspace.title,"Synthetic workspace","private workspace title saved after root registration");
      await setupButton("Workspace").click();
      await workspacePath.fill("");
      await setupButton("Check folder").click();
      await folderError.waitFor();
      await setupButton("Pause setup").click();
      await setupButton("Work settings").click();
      await setupButton("Workspace").click();
      same(await workspacePath.inputValue(), "/synthetic/projects", "reopening restores the saved workspace path");
      check(!await folderError.isVisible() && await workspacePath.evaluate(n => n.validity.valid && !n.hasAttribute("aria-invalid")), "restoring the saved folder clears the empty draft's error");
      await setupButton("Source").click();
      for(const [choice,mode] of [["Find projects with AID","bundled"],["No project list for now","none"],["Use a project list from another program","external"]]){
        await page.getByLabel(choice,{exact:true}).check();
        await page.getByRole("button",{name:"Save this choice",exact:true}).click();
        await page.getByText("Choice saved. It takes effect after you confirm it in Terminal with the command below.",{exact:true}).waitFor();
        same(s.setup.provider.desired.mode,mode,`${mode} choice uses the existing typed staging route`);
        same(s.setup.provider.applied.mode,"external","staging never rewrites running source configuration");
        if (mode === "none") {
          await setupButton("Pause setup").click();
          await openWalkthrough();
          await page.getByText(/waiting for you to confirm it/).waitFor();
          await page.waitForFunction(() => document.querySelector(".work-setup > [role=status]").textContent === "AID is not looking for projects.");
          same(await page.getByRole("region", { name: "Projects", exact: true }).locator(".setup-found").textContent(), "AID is not looking for projects.", "the card and the announcement agree while discovery is not expected");
          await page.getByText("aid setup --apply", { exact: true }).waitFor();
          await setupButton("Pause setup").click();
          await setupButton("Work settings").click();
        }
      }
      await page.getByText("aid setup --apply",{exact:true}).waitFor();
      check(!posts.some(p=>/apply|service|source/.test(p.path)),"onboarding invokes no operator, apply-setup or source API");
      check(await page.getByText(/Your choice is not in use yet/).count()===1,"staging never claims a changed running source and permits an incomplete exit");
      await page.getByRole("button",{name:"Log out",exact:true}).click();
      await page.waitForSelector("#login:not([hidden])");
      check(!await page.locator("#work-view").textContent().then(t=>t.includes("/synthetic/projects")),"logout scrubs canonical paths and setup drafts");
      // External operator/startup result, supplied by the fixture, never by a page control.
      s.setup.provider.state="in-sync";s.revision++;
      await login(page);await page.getByRole("button",{name:"Work settings",exact:true}).click();
      await page.getByRole("heading",{name:"Groups",exact:true}).waitFor();
      await setupButton("Continue to projects").click();
      const folderPosts=()=>posts.filter(p=>p.path.includes("/directory/"));
      await setupButton("Browse workspace").waitFor();
      same(folderPosts().length,0,"entering Projects never starts folder discovery");
      const editFolder = async () => { await setupButton("Browse workspace").click(); await page.getByLabel("Select folder one",{exact:true}).check(); await setupButton("Edit group and name of one").click(); };
      await editFolder();
      check(await page.evaluate(()=>document.querySelector('.setup-dialog').contains(document.activeElement)),"personal choices dialog receives keyboard focus");
      await page.keyboard.press('Shift+Tab');
      check(await page.evaluate(()=>document.querySelector('.setup-dialog').contains(document.activeElement)),"native dialog contains keyboard focus");
      await page.getByLabel("Personal name",{exact:false}).fill("Personal alias");
      failAssignment=true;await page.locator(".setup-dialog button[type=submit]").click();
      await page.locator(".setup-dialog").getByText(/AID did not confirm its group and name/).waitFor();
      same([s.setup.bindings.length,o.organization.assignments.length],[1,0],"binding commits before organization and remains Unassigned on assignment failure");
      await page.locator(".setup-dialog button[type=submit]").click();
      await page.waitForFunction(()=>!document.querySelector('.setup-dialog').open);
      same(o.organization.assignments[0].displayName,"Personal alias","explicit assignment retry preserves alias draft");
      // U6: chooser is explicit, bounded and leaves absent records pending.
      await setupButton("Deselect one").click();
      await page.getByText(/This list is incomplete/).waitFor();
      check(await page.getByText(/has more than 4,096 entries/).count()===1,"truncation remains visible");
      check(await page.getByText(/Not listed: 1 unreadable folders, 2 symbolic links/).count()===1,"closed omission counts remain visible");
      await page.getByLabel("Select folder missing",{exact:true}).check();
      await page.getByText(/AID found no clear match for this folder in the project list yet/).waitFor();
      same(folderPosts().length,1,"selecting a folder does not list children");
      check(await page.evaluate(()=>document.activeElement?.name?.startsWith('candidate-')),"folder checkbox retains keyboard focus after selection");
      check(await page.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth),`chooser fits ${viewport.width}px without horizontal overflow`);
      await page.screenshot();

      await page.getByRole("button",{name:"Browse nested",exact:true}).click();
      await page.getByRole("button",{name:"Browse child",exact:true}).waitFor();
      same(folderPosts().at(-1).body,{rootId:s.setup.workspace.root.rootId,parent:folders[2].candidateId,cursor:null},"nested navigation uses the parent opaque ID");
      await page.getByRole("button",{name:"Back to parent folder",exact:true}).click();
      await page.getByRole("button",{name:"More folders",exact:true}).waitFor();
      await page.getByRole("button",{name:"More folders",exact:true}).click();
      await page.getByLabel("Select folder incomplete",{exact:true}).check();
      same(folderPosts().at(-1).body.cursor,"page-two","More uses only the server cursor");
      await page.getByRole("button",{name:"Edit group and name of incomplete",exact:true}).click();
      await page.getByLabel("Personal name",{exact:false}).fill("Incomplete alias");
      failAssignment=true;await page.locator(".setup-dialog button[type=submit]").click();
      await page.locator(".setup-dialog").getByText(/AID did not confirm its group and name/).waitFor();
      check(s.setup.bindings.some(b=>b.recordKey==="project:incomplete"&&b.projectId===null),"one applied incomplete record can register without invented identity");
      await page.locator(".setup-dialog button[type=submit]").click();await page.waitForFunction(()=>!document.querySelector('.setup-dialog').open);
      check(o.organization.assignments.some(a=>a.displayName==="Incomplete alias"&&a.namespaceId===null),"incomplete private assignment retries separately and stays Unassigned");
      await page.getByRole("button",{name:"Edit group and name of incomplete",exact:true}).click();
      await page.getByLabel("Personal name",{exact:false}).fill("");
      await page.locator(".setup-dialog button[type=submit]").click();await page.waitForFunction(()=>!document.querySelector('.setup-dialog').open);

      await page.getByRole("button",{name:"Add selected folders",exact:true}).click();
      await page.getByText(/There is nothing new to add/).waitFor();
      check(!s.setup.bindings.some(b=>b.recordKey.includes("missing")),"no catalogue record means no fabricated binding");
      await page.getByLabel("Path inside the workspace folder",{exact:true}).focus();
      await page.evaluate(()=>{const el=document.querySelector('input[name="relativePath"]');window.__relInputNode=el;el.value="nested/child";el.setSelectionRange(2,6);el.dispatchEvent(new Event("input",{bubbles:true}));});
      same(await page.evaluate(()=>{const el=document.querySelector('input[name="relativePath"]');return [el===window.__relInputNode,document.activeElement===el,el.selectionStart,el.selectionEnd];}),[true,true,2,6],"typing in Exact relative folder updates draft in place without rebuilding the input node or selection");
      await page.getByRole("button",{name:"Select this folder",exact:true}).click();
      await page.getByText(/Folder selected\. Choose Add selected folders/).waitFor();
      same(folderPosts().at(-1).body,{rootId:s.setup.workspace.root.rootId,relativePath:"nested/child"},"exact paths use resolve without recursive listing");
      const beforeInvalid=folderPosts().length;
      await page.getByLabel("Path inside the workspace folder",{exact:true}).fill("nested/../child");
      await page.getByRole("button",{name:"Select this folder",exact:true}).click();
      same(folderPosts().length,beforeInvalid,"unsafe relative paths are refused before request");
      await page.getByRole("button",{name:"Browse workspace",exact:true}).click();
      await page.getByRole("button",{name:"More folders",exact:true}).waitFor();
      expireCursor=true;await page.getByRole("button",{name:"More folders",exact:true}).click();
      await page.getByText(/The list is out of date/).waitFor();
      same(await page.getByRole("heading",{name:"Selected folders",exact:true}).count(),0,"cursor expiry clears stale selection rather than treating partial coverage as empty");
      expireCursor=false;await page.getByRole("button",{name:"Browse workspace",exact:true}).click();
      await page.getByRole("button",{name:"Browse nested",exact:true}).waitFor();
      expireCandidate=true;await page.getByRole("button",{name:"Browse nested",exact:true}).click();
      await page.getByText(/The list is out of date/).waitFor();expireCandidate=false;
      let releaseFolder;delayedFolder=new Promise(resolve=>{releaseFolder=resolve;});
      await page.getByRole("button",{name:"Browse workspace",exact:true}).click();
      await page.getByRole("button",{name:"Groups",exact:true}).click();releaseFolder();
      await page.getByRole("heading",{name:"Groups",exact:true}).waitFor();
      await page.getByRole("button",{name:"Projects",exact:true}).click();
      same(await page.getByRole("button",{name:"More folders",exact:true}).count(),0,"late navigation answer cannot repopulate a later visit");
      // R1: editing either operation's target invalidates its answer, but the
      // actual client remains locked until settlement. Recovery needs no stage
      // change or unrelated settings reload, and retains text and focus.
      for(const operation of ["list","resolve"]){
        await page.getByLabel("Path inside the workspace folder",{exact:true}).fill("one");
        let release;const held=new Promise(resolve=>{release=resolve;});
        if(operation==="list")delayedFolder=held;else delayedResolve=held;
        const sentBefore=folderPosts().length,postCount=posts.length;
        await page.getByRole("button",{name:operation==="list"?"Browse workspace":"Select this folder",exact:true}).click();
        await page.waitForFunction(op=>document.querySelector('.setup-body').textContent.includes(op==="list"?'Reading this folder only':'Checking this folder'),operation);
        await page.getByLabel("Path inside the workspace folder",{exact:true}).fill("missing");
        check(await page.getByRole("button",{name:"Browse workspace",exact:true}).isDisabled()&&await page.getByRole("button",{name:"Select this folder",exact:true}).isDisabled(),`${operation}: editing does not release the outstanding client lock`);
        same(folderPosts().length,sentBefore+1,`${operation}: input changes issue no overlapping chooser request`);
        await page.getByRole("button",{name:"Workspace",exact:true}).click();
        check(await page.getByRole("button",{name:"Save workspace title",exact:true}).isDisabled(),`${operation}: settings mutation remains blocked while the obsolete chooser operation settles`);
        await page.getByRole("button",{name:"Projects",exact:true}).click();
        await page.getByLabel("Path inside the workspace folder",{exact:true}).focus();release();
        await page.getByRole("button",{name:"Select this folder",exact:true}).waitFor({state:"visible"});
        await page.waitForFunction(()=>!Array.from(document.querySelectorAll('.setup-body button')).find(b=>b.textContent==='Select this folder').disabled);
        same([await page.getByLabel("Path inside the workspace folder",{exact:true}).inputValue(),await page.evaluate(()=>document.activeElement?.name)],["missing","relativePath"],`${operation}: settlement keeps the current draft and keyboard focus`);
        check(!await page.locator('.setup-body').textContent().then(t=>/Reading this folder only|Checking this folder|Waiting for the previous request/.test(t)),`${operation}: obsolete request status clears on settlement`);
        same(posts.length,postCount+1,`${operation}: no settings mutation or request replay occurred`);
        same(await page.getByRole("heading",{name:"Selected folders",exact:true}).count(),0,`${operation}: obsolete list/resolve answer adds no selection`);
        await page.getByRole("button",{name:"Select this folder",exact:true}).click();
        await page.getByText(/Folder selected\. Choose Add selected folders/).waitFor();
        same(folderPosts().at(-1).body.relativePath,"missing",`${operation}: a subsequent explicit selection succeeds with the edited draft`);
        await page.getByRole("button",{name:"Deselect missing",exact:true}).click();
      }

      // Both title paths keep the root and producer identities stable.
      const identityBefore=JSON.stringify([s.setup.workspace.root,s.setup.provider.desired]), rootsBefore=posts.filter(p=>p.path.endsWith('/root/register')).length;
      await page.getByRole("button",{name:"Workspace",exact:true}).click();
      await page.getByLabel("Workspace title",{exact:false}).fill("Renamed workspace");
      await page.getByRole("button",{name:"Save workspace title",exact:true}).click();
      await page.getByText("Saved.",{exact:true}).waitFor();
      same(JSON.stringify([s.setup.workspace.root,s.setup.provider.desired]),identityBefore,"title save preserves root and producer IDs");
      await page.getByRole("button",{name:"Check folder",exact:true}).click();
      await page.getByLabel("Use this folder in Work.",{exact:true}).check();
      await page.getByRole("button",{name:"Confirm folder and continue",exact:true}).click();
      await page.getByRole("heading",{name:"Source",exact:true}).waitFor();
      same(posts.filter(p=>p.path.endsWith('/root/register')).length,rootsBefore,"same path confirmation does not replace root registration");
      // R1: explicit external selection refusal/mismatch is not readiness;
      // valid legacy proof is supported without a frozen-registration claim.
      const explicitRuntime=()=>({...legacyRuntime(),producerId:s.setup.provider.desired.producerId,registrationDigest:"a".repeat(64),registrationConfirmed:true});
      const proofCases=[
        ["refused explicit",{...explicitRuntime(),registrationConfirmed:false,catalogueContext:null},false],
        ["mismatched explicit",{...explicitRuntime(),producerId:iid("pr",1234)},false],
        ["unavailable",null,false],
        ["legacy",legacyRuntime(),true],
        ["confirmed explicit",explicitRuntime(),true]
      ];
      for(const [label,answer,available] of proofCases){
        runtimeAnswer=answer;
        await page.getByRole("button",{name:"Check again",exact:true}).click();
        await page.waitForFunction(()=>!document.querySelector('.setup-body').textContent.includes('Reading settings and checking'));
        same(await page.getByText(/This source is in use and matches your workspace folder/).count(),label==="confirmed explicit"?1:0,`${label}: confirmation copy follows current explicit proof`);
        if(label==="legacy")check(await page.getByText(/The project list from another program is in use/).count()===1,"valid legacy proof is described separately from explicit registration");
        same(await page.getByText("aid setup --apply",{exact:true}).count(),available?0:1,`${label}: only a source that is not in use asks for the Terminal step`);
        await page.getByRole("button",{name:"Groups",exact:true}).click();
        same([await page.locator(".setup-projects").count(),await setupButton("Go to Source").count()],available?[1,0]:[0,1],`${label}: moving projects follows current proof`);
        await page.getByRole("button",{name:"Source",exact:true}).click();
      }
      // Slice 2: cag-project/2 authoring form is removed from core UI; Projects offers
      // recursive folder search and one-click non-Git folder inclusion without expiring IDs.
      runtimeAnswer=legacyRuntime();await page.getByRole("button",{name:"Check again",exact:true}).click();
      await page.waitForFunction(()=>!document.querySelector('.setup-body').textContent.includes('Reading settings and checking'));
      await page.getByRole("button",{name:"Projects",exact:true}).click();
      await page.getByLabel("Path inside the workspace folder",{exact:true}).fill("missing");
      await page.getByRole("button",{name:"Select this folder",exact:true}).click();await page.getByText(/Folder selected\. Choose Add selected folders/).waitFor();
      const folderActions = async () => [await setupButton("Search folders").count(), await setupButton("Remove included notes").count()];
      const reloadSettings = async () => { await setupButton("Reload settings").click(); await page.waitForFunction(() => !document.querySelector(".setup-body").textContent.includes("Reading settings and checking")); };
      same(await folderActions(), [0, 0], "an external project list offers no folders without Git");
      s.setup.workspace.explicitFolders = [{ rootId: s.setup.workspace.root.rootId, relativePath: "notes", path: "/synthetic/projects/notes" }];
      await reloadSettings();
      same(await folderActions(), [0, 1], "folders included earlier can still be removed");
      delete s.setup.workspace.explicitFolders;
      await reloadSettings();
      await page.getByRole("button",{name:"Projects",exact:true}).click();
      await page.getByLabel("Path inside the workspace folder",{exact:true}).fill("missing");
      await page.getByRole("button",{name:"Select this folder",exact:true}).click();await page.getByText(/Folder selected\. Choose Add selected folders/).waitFor();
      s.setup.workspace.root.identity="changed";
      await page.getByRole("button",{name:"Reload settings",exact:true}).click();
      await page.waitForFunction(()=>!document.querySelector('.setup-body').textContent.includes('Reading settings and checking'));
      same(await page.getByRole("heading",{name:"Selected folders",exact:true}).count(),0,"actual root identity drift clears selection");
      check(await page.getByRole("button",{name:"Browse workspace",exact:true}).isDisabled(),"changed root cannot be browsed");
      s.setup.workspace.root.identity="matched";
      const appliedBefore=structuredClone(s.setup.provider.applied),desiredBefore=structuredClone(s.setup.provider.desired);
      s.setup.provider.applied={mode:"none",catalogueDirectory:null,workspaceRoot:null};
      s.setup.provider.desired={mode:"none",producerId:null,catalogueDirectory:null,rootId:null};s.setup.provider.state="in-sync";s.revision++;runtimeAnswer={...legacyRuntime(),mode:"none",catalogueContext:null};
      await page.getByRole("button",{name:"Pause setup",exact:true}).click();
      await page.getByRole("button",{name:"Work settings",exact:true}).click();
      await page.getByRole("heading",{name:"Source",exact:true}).waitFor();
      check(await page.getByText(/In use now: no project list/).count()===1,"resume rechecks running source rather than trusting saved step");
      await setupButton("Pause setup").click();
      await openWalkthrough();
      await page.getByText(/Project discovery is off/).waitFor();
      await setupButton("Pause setup").click();
      await setupButton("Work settings").click();
      await page.getByRole("button",{name:"Projects",exact:true}).click();
      await page.getByLabel("Path inside the workspace folder",{exact:true}).fill("missing");
      await page.getByRole("button",{name:"Select this folder",exact:true}).click();await page.getByText(/Folder selected\. Choose Add selected folders/).waitFor();
      same(await folderActions(), [1, 0], "folder search is offered without an external list");
      check(await page.getByRole("button",{name:"Add selected folders",exact:true}).isDisabled(),"none can select an exact folder but cannot fabricate bindings");
      s.setup.provider.applied=appliedBefore;s.setup.provider.desired=desiredBefore;s.setup.provider.state="in-sync";s.revision++;runtimeAnswer=legacyRuntime();
      const reloadBtn = page.getByRole("button",{name:"Reload settings",exact:true});
      await reloadBtn.focus();
      await page.keyboard.press("Enter");
      await page.waitForFunction(()=>!document.querySelector('.setup-body').textContent.includes('Reading settings and checking'));
      check(await page.evaluate(() => document.activeElement?.textContent === "Reload settings" && !document.activeElement?.disabled), "Reload settings restores focus after completing the read");
      same(await page.getByRole("heading",{name:"Selected folders",exact:true}).count(),0,"provider identity drift clears candidate selection");


      await page.getByRole("button",{name:"Groups",exact:true}).click();
      await page.getByRole("button",{name:"Create group",exact:true}).click();
      check(await page.evaluate(() => {
        const rect = document.querySelector("#work-view .setup-dialog").getBoundingClientRect();
        return rect.left > 0 && rect.right < window.innerWidth && rect.top > 0 && rect.bottom < window.innerHeight
          && Math.abs((rect.left + rect.right) / 2 - window.innerWidth / 2) < 8
          && Math.abs((rect.top + rect.bottom) / 2 - window.innerHeight / 2) < 8;
      }), ".setup-dialog renders centered on both axes rather than as a full-height right drawer");
      const setupDlgBox = await page.locator("#work-view .setup-dialog").boundingBox();
      await page.mouse.click(setupDlgBox.x + 6, setupDlgBox.y + 6);
      check(await page.evaluate(() => document.querySelector("#work-view .setup-dialog").open), "clicking inside .setup-dialog padding does not dismiss it");
      await page.mouse.click(Math.max(4, setupDlgBox.x - 16), Math.max(4, setupDlgBox.y - 16));
      check(await page.evaluate(() => !document.querySelector("#work-view .setup-dialog").open), "clicking outside .setup-dialog dismisses it when not pending");
      await page.getByRole("button",{name:"Create group",exact:true}).click();
      await page.locator(".setup-dialog").getByLabel("Group name",{exact:false}).fill("Agency");
      await page.locator(".setup-dialog button[type=submit]").click();await page.waitForFunction(()=>!document.querySelector('.setup-dialog').open);
      const space=o.organization.namespaces[0].id;
      await page.getByRole("button",{name:"Projects",exact:true}).click();
      await editFolder();
      await page.getByLabel("Group",{exact:true}).selectOption(space);
      await page.locator(".setup-dialog button[type=submit]").click();await page.waitForFunction(()=>!document.querySelector('.setup-dialog').open);
      await page.getByRole("button",{name:"Pause setup",exact:true}).click();
      await workTab(page,"Projects");
      same(await names(page),["same"],"same-ID copies stay one neutral project until main is chosen");
      let releaseSettings;
      delayedSettings = new Promise(resolve => { releaseSettings = resolve; });
      await setupButton("Reload").click();
      await page.locator('#work-view .dir-title').click();
      check(await editButton.isDisabled(), "the edit waits while the settings are read");
      releaseSettings(); delayedSettings = null;
      await page.locator("dialog.dir-dialog[open]").getByText("Choose the main folder below before you change the group or name.", { exact: true }).waitFor();
      same(await needed.count(), 0, "an open details dialog follows the finished settings read");
      await page.getByLabel("Main project folder",{exact:true}).selectOption("project:same@one");
      failMainOnce=true;
      await page.getByRole("button",{name:"Use as main folder",exact:true}).click();
      await page.locator('.dir-project-folders [role=status]').filter({hasText:'AID could not save this change'}).waitFor();
      check(!s.setup.bindings.some(b=>b.main),"a refused main choice never promotes a member");
      same(await names(page),["same"],"failed main choice remains neutral with an actionable drawer notice");
      await page.getByLabel("Main project folder",{exact:true}).selectOption("project:same@one");
      await page.getByRole("button",{name:"Use as main folder",exact:true}).click();
      await page.waitForFunction(()=>document.querySelector('#work-view .dir-title')?.textContent==='Personal alias');
      check(await page.locator('.dir-project-folders [role=status]').textContent().then(t=>t.includes('Main folder saved.')&&!t.includes('not confirmed')),"Use as main folder confirms saved without unknown-save warning");
      same(posts.at(-1).path,"/api/v1/setup/checkouts/main","main selection uses the typed private setup route");
      same(posts.at(-1).body.bindingId,s.setup.bindings[0].bindingId,"main selection names the existing exact binding");
      await page.locator('.dir-detail-head button[aria-label="Close details"]').click();
      await page.waitForFunction(() => document.activeElement?.textContent === "Personal alias", { timeout: 2000 }).catch(() => {});
      same(await page.evaluate(() => ({ tag: document.activeElement?.tagName, cls: document.activeElement?.className, text: document.activeElement?.textContent, open: document.querySelector("#work-view .dir-dialog")?.open })), { tag: "BUTTON", cls: "dir-title", text: "Personal alias", open: false }, "closing details after saving main folder restores focus to the renamed project row");
      same(await page.evaluate(() => Array.from(document.querySelectorAll("main")).filter(n => n.checkVisibility()).length), 1, "Work view has a single visible <main> landmark");
      check((await names(page)).some(n=>n==="Personal alias"),"personal name applies to the Work renderer");
      check((await stored(page,KEYS.snapshot)).includes("Declared one")&&!(await stored(page,KEYS.snapshot)).includes("Personal alias"),"private alias never enters saved catalogue copy");
      await page.locator('#work-view .dir-title',{hasText:'Personal alias'}).click();
      check(await page.locator('.dir-dialog').textContent().then(t=>t.includes('Declared one')&&t.includes('/synthetic/projects/one')),"details retain declared name and checkout path");
      await page.locator('.dir-detail-head button[aria-label="Close details"]').click();
      await page.getByRole("button",{name:"Work settings",exact:true}).click();
      await page.getByRole("button",{name:"Rename Agency",exact:true}).click();
      await page.locator(".setup-dialog").getByLabel("Group name",{exact:false}).fill("Agency customer");
      await page.locator(".setup-dialog button[type=submit]").click();await page.waitForFunction(()=>!document.querySelector('.setup-dialog').open);
      same(o.organization.namespaces[0].id,space,"rename preserves opaque identity");
      // R1: another session removes selected namespace IDs. A 409 must keep
      // the alias but require a new choice, never an invisible old ID or an
      // implicit Unassigned. Run the same paths at desktop and narrow widths.
      const addSpace=label=>{const id=iid("ns",serial++);o.organization.namespaces.push({id,label});o.revision++;return id;};
      const dropSpace=id=>{o.organization.namespaces=o.organization.namespaces.filter(n=>n.id!==id);o.organization.assignments=o.organization.assignments.map(a=>a.namespaceId===id?{...a,namespaceId:null}:a);};
      const replacementB=addSpace("Replacement B"), replacementC=addSpace("Replacement C");
      await page.getByRole("button",{name:"Reload settings",exact:true}).click();
      await page.getByRole("button",{name:"Delete Replacement C",exact:true}).waitFor();
      const editRow = page.getByRole("button",{name:/^Edit group and name of/});
      await editRow.click();
      await page.getByLabel("Personal name",{exact:true}).fill("Alias draft after conflict");
      await page.getByLabel("Group",{exact:true}).selectOption(replacementB);
      const beforeProjectConflict=posts.length, projectRevision=o.revision;
      conflictNamespaces=()=>dropSpace(replacementB);
      await page.locator('.setup-dialog button[type=submit]').click();
      await page.locator('.setup-dialog').getByText(/The group you chose no longer exists/).waitFor();
      same([posts.length-beforeProjectConflict,posts.at(-1).body.ifRevision,posts.at(-1).body.organization.assignments[0].namespaceId],[1,projectRevision,replacementB],"project conflict sends only the reviewed old revision and choice, with no replay");
      same([await page.getByLabel("Personal name",{exact:true}).inputValue(),await page.getByLabel("Group",{exact:true}).inputValue(),await page.locator('.setup-dialog button[type=submit]').isDisabled()],["Alias draft after conflict","choice-required",true],"missing project namespace is disclosed and blocked without losing alias draft");
      await page.locator('.setup-dialog form').evaluate(form=>form.requestSubmit());
      same(posts.length,beforeProjectConflict+1,"form submission cannot bypass the missing project choice hold");
      await page.getByLabel("Group",{exact:true}).selectOption(replacementC);
      const secondProjectRevision=o.revision;conflictNamespaces=()=>dropSpace(replacementC);
      await page.locator('.setup-dialog button[type=submit]').click();
      await page.locator('.setup-dialog').getByText(/The group you chose no longer exists/).waitFor();
      same([posts.length-beforeProjectConflict,posts.at(-1).body.ifRevision,await page.getByLabel("Personal name",{exact:true}).inputValue(),await page.getByLabel("Group",{exact:true}).inputValue()],[2,secondProjectRevision,"Alias draft after conflict","choice-required"],"repeated project conflict requires another explicit choice and preserves the alias");
      await page.getByLabel("Group",{exact:true}).selectOption("");
      const projectRetryRevision=o.revision;
      await page.locator('.setup-dialog button[type=submit]').click();await page.waitForFunction(()=>!document.querySelector('.setup-dialog').open);
      same(posts.at(-1).body,{ifRevision:projectRetryRevision,organization:{namespaces:[{id:space,label:"Agency customer"}],assignments:[{bindingId:s.setup.bindings[0].bindingId,namespaceId:null,displayName:"Alias draft after conflict"}],legacyMigration:"available"}},"explicit project Unassigned retry sends the fresh revision and retained alias only");
      // The host can refresh while a dialog is open. Exercise that read using
      // the existing settings refresh handler without dismissing the draft.
      const refreshSpace=addSpace("Refresh choice");
      await page.getByRole("button",{name:"Reload settings",exact:true}).click();
      await page.waitForFunction(()=>!document.querySelector('.setup-body').textContent.includes('Reading settings and checking'));
      await editRow.click();
      await page.getByLabel("Personal name",{exact:true}).fill("Alias draft after refresh");
      await page.getByLabel("Group",{exact:true}).selectOption(refreshSpace);
      dropSpace(refreshSpace);o.revision++;
      await page.getByRole("button",{name:"Reload settings",exact:true}).evaluate(button=>button.click());
      await page.locator('.setup-dialog').getByText(/The group you chose no longer exists/).waitFor();
      const afterRefreshPosts=posts.length;
      same([await page.getByLabel("Personal name",{exact:true}).inputValue(),await page.getByLabel("Group",{exact:true}).inputValue(),await page.locator('.setup-dialog button[type=submit]').isDisabled()],["Alias draft after refresh","choice-required",true],"refresh invalidates a missing project selection and keeps the unrelated alias");
      await page.getByRole("button",{name:"Reload settings",exact:true}).evaluate(button=>button.click());
      await page.waitForFunction(()=>!document.querySelector('.setup-body').textContent.includes('Reading settings and checking'));
      same([posts.length,await page.getByLabel("Group",{exact:true}).inputValue()],[afterRefreshPosts,"choice-required"],"repeated refresh does not silently select Unassigned or replay a write");
      await page.getByLabel("Group",{exact:true}).selectOption(space);
      const refreshedRevision=o.revision;
      await page.locator('.setup-dialog button[type=submit]').click();await page.waitForFunction(()=>!document.querySelector('.setup-dialog').open);
      same([posts.at(-1).body.ifRevision,o.organization.assignments[0].namespaceId,o.organization.assignments[0].displayName],[refreshedRevision,space,"Alias draft after refresh"],"explicit project namespace retry uses the refreshed revision and alias");
      await page.getByRole("button",{name:"Groups",exact:true}).click();
      const deleteB=addSpace("Delete replacement B"), deleteC=addSpace("Delete replacement C");
      await page.getByRole("button",{name:"Reload settings",exact:true}).click();
      await page.getByRole("button",{name:"Delete Delete replacement C",exact:true}).waitFor();
      await page.getByRole("button",{name:"Delete Agency customer",exact:true}).click();
      check(await page.locator('.setup-dialog').textContent().then(t=>t.includes('1 project will move')),"deletion shows exact assignment count");
      await page.keyboard.press('Escape');
      same(await page.evaluate(()=>document.activeElement.getAttribute("aria-label")),"Delete Agency customer","native dialog cancellation restores focus");
      await page.getByRole("button",{name:"Delete Agency customer",exact:true}).click();
      await page.getByLabel("Move its projects to",{exact:true}).selectOption(deleteB);
      await page.getByLabel("Delete this group and move",{exact:false}).check();
      const beforeDelete=posts.length, deleteRevision=o.revision;conflictNamespaces=()=>dropSpace(deleteB);
      await page.locator('.setup-dialog button[type=submit]').click();
      await page.locator('.setup-dialog').getByText(/The group you chose no longer exists/).waitFor();
      same([posts.length-beforeDelete,posts.at(-1).body.ifRevision,posts.at(-1).body.organization.assignments[0].namespaceId],[1,deleteRevision,deleteB],"delete conflict sends one reviewed replacement write and never replays");
      same([await page.getByLabel("Move its projects to",{exact:true}).inputValue(),await page.getByLabel("Delete this group and move",{exact:false}).isChecked(),await page.locator('.setup-dialog button[type=submit]').isDisabled()],["choice-required",false,true],"missing replacement is visibly unavailable and requires both a new choice and confirmation");
      await page.getByLabel("Delete this group and move",{exact:false}).check();
      await page.locator('.setup-dialog form').evaluate(form=>form.requestSubmit());
      same(posts.length,beforeDelete+1,"reconfirmation alone cannot submit a missing delete replacement");
      await page.getByLabel("Move its projects to",{exact:true}).selectOption(deleteC);
      await page.getByLabel("Delete this group and move",{exact:false}).check();
      const secondDeleteRevision=o.revision;conflictNamespaces=()=>dropSpace(deleteC);
      await page.locator('.setup-dialog button[type=submit]').click();
      await page.locator('.setup-dialog').getByText(/The group you chose no longer exists/).waitFor();
      same([posts.length-beforeDelete,posts.at(-1).body.ifRevision,await page.getByLabel("Move its projects to",{exact:true}).inputValue()],[2,secondDeleteRevision,"choice-required"],"repeated delete conflict returns to explicit choice without replay");
      await page.getByLabel("Move its projects to",{exact:true}).selectOption("");
      await page.getByLabel("Delete this group and move",{exact:false}).check();
      const deleteRetryRevision=o.revision;
      await page.locator('.setup-dialog button[type=submit]').click();await page.waitForFunction(()=>!document.querySelector('.setup-dialog').open);
      same(posts.at(-1).body,{ifRevision:deleteRetryRevision,organization:{namespaces:[],assignments:[{bindingId:s.setup.bindings[0].bindingId,namespaceId:null,displayName:"Alias draft after refresh"}],legacyMigration:"available"}},"explicit delete Unassigned retry atomically reassigns with fresh revision and retains alias");
      s.setup.bindings[0].state="unresolved";s.setup.bindings[0].reason="identity-changed";
      await page.getByRole("button",{name:"Reload settings",exact:true}).click();
      await page.getByRole("heading",{name:"Saved projects that need attention",exact:true}).waitFor();
      check(await page.locator('.setup-body').textContent().then(t=>t.includes('/synthetic/projects/one')&&t.includes('The folder was replaced')),"unresolved choices remain visible without retargeting");
      await page.getByRole("button",{name:"Edit group and name",exact:true}).click();
      await page.getByLabel("Personal name",{exact:false}).fill("Retained alias");uncertain=true;
      await page.locator('.setup-dialog button[type=submit]').click();
      await page.getByText(/saved to disk/).first().waitFor();
      check(await page.locator('.setup-dialog button[type=submit]').isDisabled(),"durability uncertainty freezes organization writes");
      await page.keyboard.press('Escape');
      await page.getByRole("button",{name:"Groups",exact:true}).click();
      check(await page.evaluate(()=>document.activeElement.textContent==='Groups'&&document.activeElement.tagName==='H3'),"stage navigation focuses its heading");
      check(await page.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth),`setup fits ${viewport.width}px without horizontal overflow`);
      await page.screenshot();
      await page.getByRole("button",{name:"Pause setup",exact:true}).click();
      await page.locator('#logout').click();await page.waitForSelector('#login:not([hidden])');
      check(await page.evaluate(()=>!document.getElementById('work-view').textContent.includes('Retained alias')&&!Object.keys(localStorage).some(k=>/setup|organization/.test(k))),"logout clears new private records with no localStorage copy");
      await context.close();
    }

  });

  await feature("Group management", async () => {
    // Synthetic projects from another program's list, over typed setup answers. No real workspace is read.
    const iid = (prefix, n = 0) => { const bytes = Buffer.alloc(16); bytes.writeUInt32BE(n); return `${prefix}_${bytes.toString("base64url")}`; };
    const project = (n, collection, folder = `site-${n}`) => ({ id: `site-${n}`, record_key: `project:site-${n}@${folder}`, kind: "project", name: `Site ${String(n).padStart(2, "0")}`, repository: `/synthetic/projects/${folder}`, collection });
    for (const viewport of [DESKTOP, { width: 390, height: 844 }]) {
      await seed(prefs([], "compact", "projects"));
      const context = await session({ viewport }), posts = [];
      // Sites 1 to 12 are customers, 13 to 16 internal. Site 12 is gone, and site 16 has two folders without a main one.
      const records = [...Array.from({ length: 16 }, (_, i) => project(i + 1, i < 12 ? "customers" : "internal")), project(16, "internal", "site-16-next")];
      const root = { rootId: iid("rt"), path: "/synthetic/projects", identity: "matched" };
      const s = { schema: "aid.setup/1", available: true, persistent: true, reason: null, revision: 0, setup: { workspace: { title: null, root: null }, provider: { desired: null, applied: { mode: "external", catalogueDirectory: "/synthetic/catalogue", workspaceRoot: null }, state: "none-staged" }, bindings: [], progress: { lastStep: "workspace" } } };
      const o = { schema: "aid.work-organization/1", available: true, persistent: true, reason: null, revision: 0, organization: { namespaces: [], assignments: [], legacyMigration: "available" }, bindings: [] };
      let serial = 1, other = null, failSave = "", added = null, unusable = false;
      await context.route(url => url.pathname === "/api/v1/work", route => route.fulfill(json({ schema: "aid.work/v1", sourceContext: fixtureContext, status: "ok", reason: null, connection: { state: "connected", message: "" }, directory: { schema: "cag-directory/1", metadata_at: "2026-10-15T12:00:00Z", generated_at: "2026-10-15T12:00:00Z", projects: records } })));
      await context.route(url => url.pathname.startsWith("/api/v1/setup") || url.pathname.startsWith("/api/v1/work/organization"), route => {
        const request = route.request(), path = new URL(request.url()).pathname, target = path.startsWith("/api/v1/work/") ? o : s;
        const proof = () => { o.bindings = s.setup.bindings.map(({ bindingId, recordKey, projectId, state }) => ({ bindingId, recordKey, projectId, state })); };
        proof();
        if (path === "/api/v1/setup/runtime") return route.fulfill(json({ schema: "aid.setup-runtime/1", mode: "external", producerId: null, registrationDigest: null, catalogueContext: fixtureContext, registrationConfirmed: false, workerOwned: false }));
        if (request.method() === "GET") return route.fulfill(json(target === o && unusable ? { ...o, available: false, reason: "unreadable", revision: 0, organization: null, bindings: [] } : target));
        const body = request.postDataJSON(); posts.push({ path: path.split("/").at(-1), body });
        if (path.endsWith("/save") && other) { other(); other = null; o.revision++; }
        if (body.ifRevision !== target.revision) return route.fulfill(json({ error: "revision-conflict" }, 409));
        if (path.endsWith("/save") && failSave) { const error = failSave; failSave = ""; return route.fulfill(json({ error }, 503)); }
        target.revision++;
        if (path.endsWith("/create")) { const created = iid("ns", serial++); o.organization.namespaces.push({ id: created, label: body.label }); return route.fulfill(json({ ...o, created })); }
        if (path.endsWith("/save")) { o.organization = body.organization; return route.fulfill(json(o)); }
        assert.ok(path.endsWith("/register-records"), path);
        const registered = [], skipped = [];
        for (const key of body.recordKeys) {
          const row = records.find(r => r.record_key === key), bindingId = iid("bd", serial++);
          if (key.includes("@site-12")) { skipped.push({ recordKey: key, reason: "outside-root" }); continue; }
          s.setup.bindings.push({ bindingId, recordKey: key, projectId: row.id, path: row.repository, state: "resolved", reason: null }); registered.push(bindingId);
        }
        proof(); added?.(); added = null;
        return route.fulfill(json({ ...s, registered, skipped }));
      });
      const page = await tab(context); await login(page);
      const button = name => page.getByRole("button", { name, exact: true }), field = name => page.getByLabel(name, { exact: true });
      const shown = () => page.evaluate(() => [...document.querySelectorAll("li.setup-project")].filter(n => !n.hidden).length);
      const ticks = () => page.evaluate(() => document.querySelectorAll("li.setup-project input:checked").length);
      const moved = text => page.locator(".setup-move-status").getByText(text).waitFor();
      const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);
      const manage = async () => { await workTab(page, "Projects"); await page.locator(".dir-filter-button").click(); await page.getByRole("option", { name: "Manage groups", exact: true }).click(); await page.getByRole("heading", { name: "Groups", exact: true }).waitFor(); };

      // Nothing is set up: one sentence and one button, and groups can be created already.
      await manage();
      same([await page.getByText("To put projects into groups, choose your workspace folder first.", { exact: true }).count(), await page.locator(".setup-projects").count()], [1, 0], "a missing workspace folder is named instead of a page of disabled controls");
      await button("Create group").click(); await page.locator(".setup-dialog").getByLabel("Group name", { exact: true }).fill("Archive"); await page.keyboard.press("Enter");
      await button("Rename Archive").waitFor();
      s.setup.workspace.root = root;
      await button("Reload settings").click(); await button("Go to Source").click();
      await page.getByRole("heading", { name: "Source", exact: true }).waitFor();
      s.setup.provider = { ...s.setup.provider, desired: { producerId: iid("pr"), mode: "external", catalogueDirectory: "/synthetic/catalogue", rootId: null }, state: "in-sync" };
      await button("Check again").click(); await page.getByText(/is in use and matches your workspace folder/).waitFor();
      await button("Continue to groups").click(); await page.locator(".setup-projects").waitFor();
      same(await shown(), 16, "every project is one row, also one with two folders");

      // Filter by collection, select all, move to a new group: one click saves it all.
      await field("Collection").selectOption("customers");
      same(await shown(), 12, "the collection narrows the list");
      await button("Select all shown").click();
      await field("Collection").selectOption("internal");
      check((await page.locator(".setup-pick").first().textContent()).startsWith("12 selected, 12 not shown"), "ticks survive a filter and the hidden ones are counted");
      await button("Show selected").click();
      same(await shown(), 0, "selected rows still follow the collection filter");
      await field("Collection").selectOption(""); same(await shown(), 12, "the selection can be shown on its own");
      await field("Move to").selectOption({ label: "New group…" }); await field("New group name").fill("Studio clients");
      posts.length = 0;
      await button("Move 12 projects").focus(); await page.keyboard.press("Enter");
      await moved("11 projects moved to Studio clients. 1 not moved.");
      same(posts.map(p => p.path), ["create", "register-records", "save"], "a new group, unknown folders and all choices are three writes, each sent once");
      same([posts[2].body.organization.assignments.length, o.organization.legacyMigration], [11, "available"], "the whole move is one save and keeps the stored migration state");
      check(/AID cannot open the folder.*Site 12/.test(await page.locator(".setup-projects > .setup-notice").textContent()), "each project that did not move is named with its reason");
      same([await ticks(), await page.evaluate(() => document.activeElement.textContent)], [0, "Move"], "a finished move clears the ticks and keeps the keyboard focus");
      check(await fits(), `the list fits ${viewport.width}px`);
      const studio = o.organization.namespaces.at(-1).id;

      // A project without a main folder moves, and both the row and the result say what Work shows.
      await field("Find a project").fill("site-16"); same(await shown(), 1, "search finds a folder");
      await field("Select Site 16 (/synthetic/projects/site-16, /synthetic/projects/site-16-next)").check();
      await field("Move to").selectOption(studio); await button("Move 1 project").click(); await moved("1 project moved to Studio clients.");
      check(/under Unassigned until you choose a main folder.*Site 16/.test(await page.locator(".setup-projects > .setup-notice").textContent()) && await page.getByText(/No main folder yet/).count() === 1, "the missing main folder is explained in the row and in the result");
      await button("Choose main folder of Site 16").click();
      await field("Main project folder").waitFor();
      same([await button("Edit group / name").isDisabled(), await page.getByText("Choose the main folder below before you change the group or name.", { exact: true }).count()], [true, 1], "the group and name wait for the main folder, and one sentence says so");
      await button("Close details").click();

      // Work filters by the new group; a group's row opens its projects.
      await page.locator(".dir-filter-button").click(); await page.getByRole("option", { name: /^Studio clients/ }).click();
      same((await names(page)).length, 11, "Work shows the group");
      await manage();
      await page.getByRole("button", { name: "Show projects in Studio clients: 12", exact: true }).click();
      same([await shown(), await field("In group").inputValue(), await page.evaluate(() => document.activeElement.textContent)], [12, studio, "Projects"], "one click shows the projects of a group");

      // Another browser saves first: ticks and target stay, nothing is half saved, and the second try works.
      await button("Select all shown").click(); await field("Move to").selectOption({ label: "Unassigned" });
      const before = structuredClone(o.organization.assignments); other = () => { o.organization.namespaces[0].label = "Archive 2026"; };
      await button("Move 12 projects").click(); await moved(/Another change was saved first.*No project was moved/);
      same([await ticks(), await field("Move to").inputValue(), o.organization.assignments], [12, "unassigned", before], "a conflict keeps the ticks and the target and saves nothing");
      await button("Move 12 projects").click(); await moved("12 projects moved to Unassigned.");
      same([o.organization.assignments, o.organization.namespaces[0].label], [[], "Archive 2026"], "the second try moves them back and keeps the other browser's change");

      // Folders are saved before their group. A group save that fails says so, and a removed target must be chosen again.
      await field("In group").selectOption(""); await field("Find a project").fill("Site 13"); await button("Select all shown").click(); await field("Move to").selectOption(studio);
      const words = () => page.locator(".setup-move-status").textContent(), added13 = "1 project folder was added to AID";
      // Takes the folder out again, as if it had never been added.
      const forget = async () => { s.setup.bindings.pop(); s.revision++; await button("Reload settings").click(); await page.waitForFunction(() => !document.querySelector(".setup-body").textContent.includes("Reading settings and checking")); };
      posts.length = 0; unusable = false; added = () => { unusable = true; };
      await button("Move 1 project").click(); await page.locator(".setup-body > .setup-notice").getByText(`${added13}, but no project was moved.`, { exact: true }).waitFor();
      same([posts.map(p => p.path), await page.locator(".setup-projects").count()], [["register-records"], 0], "unusable groups stop the move after the folders, and the page still says what was saved");
      unusable = false; await forget();
      same([await ticks(), await field("Move to").inputValue()], [1, studio], "the tick and the target are there again with the groups");
      const spaces = structuredClone(o.organization.namespaces);
      posts.length = 0; added = () => { o.organization.namespaces = spaces.filter(n => n.id !== studio); o.revision++; };
      await button("Move 1 project").click(); await moved(/The group you chose no longer exists/);
      same([await words(), posts.map(p => p.path), await ticks(), await field("Move to").inputValue()], [`${added13}, but no project was moved. The group you chose no longer exists. Choose another one. Your selection is kept.`, ["register-records"], 1, ""], "a group removed between the two steps stops the move before its save");
      o.organization.namespaces = spaces; o.revision++; await forget(); await field("Move to").selectOption(studio);
      failSave = "work-organization-write-uncertain"; await button("Move 1 project").click(); await moved(/may have been saved/);
      same(await words(), `AID did not confirm the change. It may have been saved. Check the current settings before you try again. ${added13}.`, "an unconfirmed group save never claims that nothing moved");
      await forget();
      failSave = "work-organization-write-failed"; await button("Move 1 project").click(); await moved(/no project was moved/);
      same(await words(), `${added13}, but no project was moved.`, "a failed group save never claims that nothing was changed");
      same([await ticks(), o.organization.assignments.length], [1, 0], "a half finished move is disclosed and keeps the tick");
      other = () => { o.organization.namespaces = o.organization.namespaces.filter(n => n.id !== studio); };
      await button("Move 1 project").click(); await moved(/The group you chose no longer exists/);
      same([await ticks(), await field("Move to").inputValue()], [1, ""], "a group removed elsewhere is never replaced silently");
      await button("Pause setup").click();

      // The details can name a new group as well.
      await workTab(page, "Projects"); await page.locator(".dir-title", { hasText: "Site 14" }).click();
      await button("Edit group / name").click();
      await page.locator(".setup-dialog").getByLabel("Group", { exact: true }).selectOption({ label: "New group…" }); await page.locator(".setup-dialog").getByLabel("New group name", { exact: true }).fill("Lab");
      await page.locator(".setup-dialog button[type=submit]").click(); await page.waitForFunction(() => !document.querySelector(".setup-dialog").open);
      const lab = o.organization.namespaces.find(n => n.label === "Lab").id, site14 = s.setup.bindings.find(b => b.projectId === "site-14").bindingId;
      same(o.organization.assignments, [{ bindingId: site14, namespaceId: lab, displayName: null }], "the project is in the group that was just named");
      await context.close();
    }
  });

  await feature("Bundled catalogue refresh", async () => {
    // U5: only these intercepted envelopes claim a bundled provider. No real
    // collector runs. Hold the host's follow/deadline timers, leaving client
    // timeouts and every other browser interaction unchanged.
    {
      const original = await (await fetch(`${base}/api/v1/work`, { headers: { Authorization: `Bearer ${token}` } })).json();
      const available = { mode: "bundled", refreshAvailable: true, reason: null };
      const olderCopy = { ...structuredClone(original.directory), generation:"f".repeat(32), metadata_at:"2025-01-01T12:00:00Z", generated_at:"2025-01-01T12:00:00Z",
        last_attempt:{success:false,attempted_at:"2025-01-02T12:00:00Z",errors:["Old browser-copy failure, not current attempt evidence."]},
        projects:original.directory.projects.map(item=>({...structuredClone(item),name:`Old browser ${item.name}`})) };
      const matchingCopy = { ...structuredClone(olderCopy), generation:"e".repeat(32) };
      const clockModule = `import { mountWork as mount } from "/work-view.js?refresh-host";
const held = new Map(); let id = 0, now = 0, hidden = false;
window.__refreshClock = {
  due: () => Array.from(held.values(), timer => timer.delay),
  run: delay => { const entry = Array.from(held).find(([, timer]) => timer.delay === delay); if (!entry) throw new Error("no timer " + delay); held.delete(entry[0]); now += delay; entry[1].run(); },
  hide: value => { hidden = value; document.dispatchEvent(new Event("visibilitychange")); }
};
export const mountWork = (root, client, options = {}) => mount(root, client, { ...options, environment: { ...options.environment,
  now: () => now, hidden: () => hidden || document.hidden,
  setTimer: (run, delay) => { if (delay !== 3000 && delay !== 60000) return window.setTimeout(run, delay); const key = "refresh-" + (++id); held.set(key, { run, delay }); return key; },
  clearTimer: key => { if (typeof key === "string") held.delete(key); else window.clearTimeout(key); }
} });`;
      const openRefresh = async (...providers) => {
        const provider = providers.length ? providers[0] : available;
        const context = await session();
        await context.route(url => url.pathname === "/work-view.js" && !url.search, route => route.fulfill({status:200,contentType:"text/javascript",body:clockModule}));
        const page = await tab(context);
        if(providers[1]?.cache) await page.evaluate(({key,copy})=>localStorage.setItem(key,JSON.stringify(copy)),{key:KEYS.snapshot,copy:providers[1].cache});
        const state = { body: { ...structuredClone(original), provider, directory: { ...structuredClone(original.directory), generation: "a".repeat(32) } }, gets: 0, posts: [], reply: json({schema:"aid.work-refresh/v1",accepted:true},202), postGate: null, getGate: null, getStatus: 200 };
        if (providers[1]?.serverDirectory) state.body.directory=structuredClone(providers[1].serverDirectory);
        if (providers[1]?.missing) state.body = { ...state.body, status: "missing", reason: "projection-missing", directory: null };
        if (provider?.reason === "catalogue-refresh-failed") {
          state.body.connection = { state: "offline", message: "The last update of the project list failed. Showing the saved list." };
          if (state.body.directory) state.body.directory.last_attempt = { success: false, attempted_at: "2026-10-15T12:00:00Z", errors: ["Synthetic collection failure."] };
        }
        await page.route("**/api/v1/work", async route => {
          state.gets++;
          let done;state.lastGetDone=new Promise(resolve=>{done=resolve;});
          try {if(state.getGate) await state.getGate;await route.fulfill(json(state.body,state.getStatus));}
          catch { /* cancelled visit */ } finally {done();}
        });
        await page.route("**/api/v1/work/refresh", async route => { state.posts.push(route.request()); if (state.postGate) await state.postGate; try { await route.fulfill(state.reply); } catch { /* cancelled visit */ } });
        await login(page, {wait:null});
        await page.waitForFunction(() => document.querySelector("#work-view .dir-connection > button")?.getAttribute("aria-disabled") === "false");
        return { context, page, state };
      };
      const timers = page => page.evaluate(() => window.__refreshClock.due());
      const tick = (page, delay) => page.evaluate(value => window.__refreshClock.run(value), delay);
      const queued = page => page.waitForFunction(() => document.querySelector("#work-view .work-status").textContent.includes("AID accepted the update request."));
      const ready = page => page.waitForFunction(() => document.querySelector("#work-view .dir-connection > button")?.textContent === "Refresh" && document.querySelector("#work-view .dir-connection > button").getAttribute("aria-disabled") !== "true");
      const waitFollow = page => page.waitForFunction(() => window.__refreshClock.due().includes(3000));
      const waitStopped = page => page.waitForFunction(() => window.__refreshClock.due().length === 0);
      const refreshButton = page => page.locator("#work-view .dir-connection > button");

      for (const provider of [undefined, {mode:"none",refreshAvailable:false,reason:null}, {mode:"external",refreshAvailable:false,reason:null},
        {mode:"fixture",refreshAvailable:false,reason:null}, {...available,refreshAvailable:"true"}, {...available,extra:true}, {...available,reason:"identity-changed"}]) {
        const {context,page,state} = await openRefresh(provider);
        await reload(page);
        await page.waitForFunction(() => document.querySelector("#work-view .dir-connection > button").getAttribute("aria-disabled") !== "true");
        same([state.posts.length,state.gets,await refreshButton(page).textContent(),await timers(page)],[0,2,"Reload",[]],"legacy, nonbundled and malformed provider envelopes remain GET-only");
        await context.close();
      }
      for (const provider of serverWorkProviders) {
        const {context,page,state}=await openRefresh(provider);
        same([state.posts.length,await refreshButton(page).textContent()],[0,provider.refreshAvailable?"Refresh":"Reload"],`server state ${provider.mode}/${provider.reason} preserves explicit refresh eligibility`);
        await refreshButton(page).click();
        if(provider.refreshAvailable){
          await queued(page);
          same([state.posts.length,state.gets],[1,1],"both healthy and retryable failed workers accept one explicit refresh without inferring completion");
          if(provider.reason==="catalogue-refresh-failed") check((await workText(page)).includes("Showing the last good list"),"retryable failure retains the dated last-good projection and failure evidence");
        } else {
          await page.waitForFunction(()=>document.querySelector("#work-view .dir-connection > button")?.getAttribute("aria-disabled")==="false");
          same([state.posts.length,state.gets,await timers(page)],[0,2,[]],"terminal, stopped and independent providers remain GET-only");
        }
        await context.close();
      }
      {
        const {context,page,state} = await openRefresh();
        same([state.posts.length,state.gets,await refreshButton(page).textContent()],[0,1,"Refresh"],"login and showing Work never POST");
        let release; state.postGate = new Promise(resolve => {release=resolve;});
        await refreshButton(page).focus(); await page.keyboard.press("Enter");
        await page.waitForFunction(() => document.querySelector("#work-view .dir-connection > button").textContent === "Requesting update");
        await page.evaluate(() => { const button=document.querySelector("#work-view .dir-connection > button"); button.dispatchEvent(new MouseEvent("click")); button.dispatchEvent(new MouseEvent("click")); });
        same([state.posts.length,await status(page).then(text=>text.includes("queued")),await page.evaluate(()=>document.activeElement===document.querySelector("#work-view .dir-connection > button"))],[1,false,true],"pending presses coalesce and do not claim queue acceptance before 202");
        same([state.posts[0].method(),state.posts[0].postData(),state.posts[0].headers().authorization,state.posts[0].headers()["content-type"],state.posts[0].headers().origin],
          ["POST","{}",`Bearer ${token}`,"application/json",base],"browser sends exactly the authenticated same-origin empty JSON action");
        release(); state.postGate=null; await queued(page);
        same([state.gets,await timers(page),await status(page).then(text=>text.includes("This page checks for the result"))],[1,[60000,3000],true],"202 is queued only; the saved projection has not changed");
        const savedBefore=JSON.parse(await stored(page,KEYS.snapshot));
        await page.locator("#work-view .work-reload").click();
        await page.waitForFunction(() => document.querySelector("#work-view .work-reload").getAttribute("aria-disabled") !== "true");
        same([state.posts.length,state.gets],[1,2],"Reload remains an independent GET while refresh is queued");
        await workTab(page,"All");
        await page.locator('#work-view .dir-section:not(.dir-favourites) [data-entry-id="project:desk-clock"] .dir-title').click();
        await page.waitForFunction(()=>document.querySelector("#work-view .dir-dialog").open);
        await page.locator('#work-view .dir-detail-head button[aria-label="Close details"]').focus();
        await tick(page,3000); await waitFollow(page);
        check(await page.evaluate(()=>document.querySelector("#work-view .dir-dialog").open&&document.activeElement===document.querySelector('#work-view .dir-detail-head button[aria-label="Close details"]')),"unchanged follow-up keeps the details and focused Close control");
        state.body.directory.last_attempt={success:false,attempted_at:"2026-10-16T12:00:00Z",errors:["Synthetic attempt failure."]};
        state.body.provider={...available,reason:"catalogue-refresh-failed"};
        state.body.connection={state:"offline",message:"The last update of the project list failed. Showing the saved list."};
        await tick(page,3000); await waitStopped(page);
        check((await status(page)).includes("An update of the project list failed")&&(await status(page)).includes("annot tell whether this was your request"),"a new attempt is observation, never an attributed completion");
        same([state.posts.length,JSON.parse(await stored(page,KEYS.snapshot)).metadata_at,JSON.parse(await stored(page,KEYS.snapshot)).projects],
          [1,savedBefore.metadata_at,savedBefore.projects],"failed-attempt evidence preserves dated last-good records");
        await page.keyboard.press("Escape"); await ready(page);
        state.body.directory.generation="b".repeat(32); state.body.directory.last_attempt.success=true;
        state.body.provider=available; state.body.connection={state:"connected",message:""};
        await refreshButton(page).click(); await queued(page); await tick(page,3000); await waitStopped(page);
        check((await status(page)).includes("AID looked for projects again")&&!(await status(page)).includes("refresh completed"),"a changed generation stops bounded following without a completion claim");
        await context.close();
      }
      {
        const {context,page,state} = await openRefresh();
        await refreshButton(page).click(); await queued(page);
        for(let n=0;n<18;n++){await tick(page,3000);await waitFollow(page);}
        await tick(page,3000); await waitStopped(page);
        same([state.posts.length,state.gets,await status(page).then(text=>text.includes("update was not confirmed"))],[1,19,true],"unchanged projection stops after at most 18 follow-up GETs and never retries POST");
        await refreshButton(page).click(); await queued(page);
        let release;state.getGate=new Promise(resolve=>{release=resolve;});
        const heldRead=page.waitForRequest(request=>new URL(request.url()).pathname==="/api/v1/work");await tick(page,3000);await heldRead;
        await tick(page,60000);await waitStopped(page);
        check((await status(page)).includes("not confirmed within 60 seconds"),"the overall deadline stops a held GET");
        release();state.getGate=null;
        await context.close();
      }
      for(const missing of [false,true]) for(const leave of ["navigate","hidden","logout","settings"]){
        const {context,page,state}=await openRefresh(available,{missing});
        await refreshButton(page).click();await queued(page);
        if(missing){await tick(page,3000);await waitFollow(page);}
        if(leave==="navigate") await page.locator("#services-tab").click();
        else if(leave==="logout") await page.locator("#logout").click();
        else if(leave==="settings") await page.getByRole("button",{name:"Work settings",exact:true}).click();
        else await page.evaluate(()=>window.__refreshClock.hide(true));
        await waitStopped(page);same([state.posts.length,state.gets],[1,missing?2:1],`${leave} cancels following, including pending first collection, without another GET`);
        if(leave==="navigate"){await page.locator("#work-tab").click();await ready(page);same(state.posts.length,1,"returning to Work reads but never resubmits");}
        if(leave==="hidden"){await page.evaluate(()=>window.__refreshClock.hide(false));same(await timers(page),[],"returning to a visible page never resumes refresh following");}
        await context.close();
      }
      for (const missing of [false,true]) for (const clear of ["here", "other-tab"]) {
        const {context,page,state}=await openRefresh(available,{missing});
        let release; state.postGate=new Promise(resolve=>{release=resolve;});
        await refreshButton(page).click();
        await page.waitForFunction(()=>document.querySelector("#work-view .dir-connection > button").textContent==="Requesting update");
        if(clear==="here") await page.locator("#work-view .work-clear").click();
        else {
          const other=await context.newPage();await other.goto(base);
          await other.evaluate(keys=>{localStorage.removeItem(keys.snapshot);localStorage.setItem(keys.generation,String(Number(localStorage.getItem(keys.generation)||"0")+1));},KEYS);
        }
        await page.waitForFunction(()=>document.querySelector("#work-view .dir-empty h2")?.textContent==="Saved browser copy cleared");
        await waitStopped(page);
        await page.waitForFunction(key=>localStorage.getItem(key)===null,KEYS.snapshot);
        release();state.postGate=null;
        same([state.posts.length,state.gets,await stored(page,KEYS.snapshot).then(value=>value===null),await status(page).then(text=>text.includes("accepted"))],[1,1,true,false],`${clear} clear cancels the sent request and late acceptance restores no records or queued state`);
        await context.close();
      }
      {
        const {context,page,state}=await openRefresh();await refreshButton(page).click();await queued(page);
        state.body.directory.generation="c".repeat(32);
        await page.locator("#work-view .work-reload").click();await waitStopped(page);
        same([state.posts.length,state.gets,await status(page).then(text=>text.includes("AID looked for projects again"))],[1,2,true],"an ordinary Reload observing a new generation immediately ends following");
        await context.close();
      }
      {
        const {context,page,state}=await openRefresh();
        await page.locator("#work-view .work-clear").click();
        await page.waitForFunction(key=>localStorage.getItem(key)===null,KEYS.snapshot);
        const projection=state.body.directory;
        state.body={...state.body,status:"missing",reason:"projection-missing",directory:null};
        await page.locator("#work-view .dir-empty button").click();await ready(page);
        check(!(await workText(page)).includes("once its source is running"),"bundled missing-projection copy uses the bundled action");
        await refreshButton(page).click();await queued(page);
        same([state.posts.length,state.gets,await stored(page,KEYS.snapshot)],[1,2,null],"a current available bundled provider permits Refresh before any last-good exists");
        state.body={...state.body,status:"ok",reason:null,directory:{...projection,generation:"d".repeat(32)}};
        await tick(page,3000);await waitStopped(page);
        check((await status(page)).includes("AID looked for projects again")&&await stored(page,KEYS.snapshot).then(value=>value!==null),"the first saved generation is observed without inferring health or request attribution");
        await context.close();
      }
      // Reviewer regressions: first publication may take several follow-up reads;
      // the real retryable failure reason must neither erase provider identity
      // nor mistake an already-known failure for the new request's outcome.
      for(const cache of [null,olderCopy,matchingCopy]) for(const initialProvider of [available,{...available,reason:"catalogue-refresh-failed"}]){
        const {context,page,state}=await openRefresh(initialProvider,{missing:true,cache});
        await refreshButton(page).click();await queued(page);
        for(let n=0;n<2;n++){await tick(page,3000);await waitFollow(page);}
        same([state.posts.length,state.gets,await timers(page),await stored(page,KEYS.snapshot),await status(page).then(text=>text.includes("AID accepted the update request.")&&!text.includes("looked for projects again"))],
          [1,3,[60000,3000],cache?JSON.stringify(cache):null,true],"missing current-provider responses stay queued independently of absent, unrelated or same-generation browser copies");
        if(cache) check((await workText(page)).includes("Old browser Desk clock")&&(await workText(page)).includes("2025"),"retained browser records keep their original dates and are not treated as current attempt evidence");
        state.body={...state.body,status:"ok",reason:null,provider:available,connection:{state:"connected",message:""},directory:{...structuredClone(original.directory),generation:"e".repeat(32)}};
        await tick(page,3000);await waitStopped(page);
        same([state.posts.length,state.gets,await status(page).then(text=>text.includes("AID looked for projects again")&&text.includes("annot tell whether this was your request")),await stored(page,KEYS.snapshot).then(value=>value!==null)],
          [1,4,true,true],"a delayed first generation appears without POST retry or attributed completion");
        same(JSON.parse(await stored(page,KEYS.snapshot)).metadata_at,original.directory.metadata_at,"the actual response replaces old display dates even when the browser generation already matched");
        await context.close();
      }
      for(const cache of [olderCopy,matchingCopy]) {
        const serverLastGood={...structuredClone(original.directory),generation:"b".repeat(32)};
        const {context,page,state}=await openRefresh(available,{cache,serverDirectory:serverLastGood});
        await refreshButton(page).click();await queued(page);
        await tick(page,3000);await waitFollow(page);
        same([state.posts.length,state.gets,JSON.parse(await stored(page,KEYS.snapshot)).generation],[1,2,serverLastGood.generation],"an unchanged server last-good response does not finish against an unrelated browser generation or attempt");
        state.body={...state.body,status:"missing",reason:"projection-missing",directory:null};
        await tick(page,3000);await waitFollow(page);
        same(JSON.parse(await stored(page,KEYS.snapshot)).generation,serverLastGood.generation,"a missing current response retains server last-good for display without treating it as a current response");
        state.body={...state.body,status:"ok",reason:null,directory:structuredClone(serverLastGood)};
        await tick(page,3000);await waitFollow(page);
        same([state.posts.length,state.gets],[1,4],"restoring the same server generation and attempt does not falsely finish the pending request");
        state.body.directory.last_attempt={success:false,attempted_at:"2027-01-01T12:00:00Z",errors:["Synthetic new server attempt."]};
        state.body.provider={...available,reason:"catalogue-refresh-failed"};
        await tick(page,3000);await waitStopped(page);
        check((await status(page)).includes("An update of the project list failed")&&JSON.parse(await stored(page,KEYS.snapshot)).metadata_at===serverLastGood.metadata_at,"only new current-server attempt evidence stops following while last-good dates remain");
        await context.close();
      }
      {
        const external={mode:"external",refreshAvailable:false,reason:"refresh-external"};
        const {context,page,state}=await openRefresh(external,{serverDirectory:olderCopy});
        await page.waitForFunction(({key,generation})=>JSON.parse(localStorage.getItem(key)||"null")?.generation===generation,{key:KEYS.snapshot,generation:olderCopy.generation});
        await page.evaluate(()=>window.dispatchEvent(new Event("pagehide")));
        await page.waitForSelector("#login:not([hidden])");
        check(await stored(page,KEYS.snapshot).then(value=>value===JSON.stringify(olderCopy)),"ending a session without logout preserves only the browser projection");
        state.body={...state.body,status:"missing",reason:"projection-missing",directory:null,provider:available};
        await login(page,{wait:null});await ready(page);
        same([state.posts.length,state.gets],[0,2],"a new login into a missing bundled provider reads once and cannot inherit external session authority");
        await refreshButton(page).click();await queued(page);await tick(page,3000);await waitFollow(page);
        same([state.posts.length,state.gets,await stored(page,KEYS.snapshot).then(value=>value===JSON.stringify(olderCopy))],[1,3,true],"the previous session's cache remains display-only during current-provider initialization");
        state.body={...state.body,status:"ok",reason:null,directory:{...structuredClone(original.directory),generation:olderCopy.generation}};
        await tick(page,3000);await waitStopped(page);
        same(JSON.parse(await stored(page,KEYS.snapshot)).metadata_at,original.directory.metadata_at,"the first current-server projection is observed even when its generation equals the prior session's copy");
        await context.close();
      }
      for(const leave of ["hidden","navigate"]){
        const {context,page,state}=await openRefresh(available,{missing:true,cache:olderCopy});
        await refreshButton(page).click();await queued(page);await tick(page,3000);await waitFollow(page);
        if(leave==="hidden") await page.evaluate(()=>window.__refreshClock.hide(true));
        else await page.locator("#services-tab").click();
        await waitStopped(page);
        if(leave==="hidden"){
          await page.evaluate(()=>window.__refreshClock.hide(false));
          same([state.posts.length,state.gets,await refreshButton(page).textContent()],[1,2,"Reload"],"visibility restoration cannot recover refresh authority from the displayed browser copy");
          await refreshButton(page).click();
        } else await page.locator("#work-tab").click();
        await ready(page);
        same([state.posts.length,state.gets],[1,3],"reentering Work validates the current provider with GET, never resuming or retrying POST");
        await refreshButton(page).click();await queued(page);await tick(page,3000);await waitFollow(page);
        same([state.posts.length,state.gets,await stored(page,KEYS.snapshot).then(value=>value===JSON.stringify(olderCopy))],[2,4,true],"a new explicit refresh after reentry uses the new missing response as its baseline and preserves the old display");
        await context.close();
      }
      {
        const {context,page,state}=await openRefresh(available,{missing:true,cache:olderCopy});
        await refreshButton(page).click();await queued(page);await tick(page,3000);await waitFollow(page);
        let release;state.getGate=new Promise(resolve=>{release=resolve;});
        const heldRead=page.waitForRequest(request=>new URL(request.url()).pathname==="/api/v1/work");await tick(page,3000);await heldRead;
        const other=await context.newPage();await other.goto(base);
        await other.evaluate(keys=>{localStorage.removeItem(keys.snapshot);localStorage.setItem(keys.generation,String(Number(localStorage.getItem(keys.generation)||"0")+1));},KEYS);
        await page.waitForFunction(()=>document.querySelector("#work-view .dir-empty h2")?.textContent==="Saved browser copy cleared");await waitStopped(page);
        state.body={...state.body,status:"ok",reason:null,directory:structuredClone(original.directory)};
        const lateReadDone=state.lastGetDone;release();state.getGate=null;await lateReadDone;
        same([state.posts.length,state.gets,await stored(page,KEYS.snapshot),await refreshButton(page).textContent(),await status(page).then(text=>text.includes("AID looked for projects again"))],[1,3,null,"Reload",false],"a cross-tab clear cancels the owned read; its late generation restores neither copy, attempt evidence nor authority");
        await context.close();
      }
      {
        const {context,page,state}=await openRefresh();await refreshButton(page).click();await queued(page);
        const other=await context.newPage();await other.goto(base);
        await other.evaluate(({key,copy})=>localStorage.setItem(key,JSON.stringify(copy)),{key:KEYS.snapshot,copy:olderCopy});
        await waitStopped(page);
        await page.waitForFunction(()=>document.querySelector("#work-view .dir-connection > button")?.textContent==="Reload");
        same([state.posts.length,state.gets,await status(page).then(text=>text.includes("AID looked for projects again"))],[1,1,false],"another tab's saved generation is never treated as provider attempt evidence");
        await refreshButton(page).click();await ready(page);await refreshButton(page).click();await queued(page);await tick(page,3000);await waitFollow(page);
        same([state.posts.length,state.gets],[2,3],"only a fresh server GET restores authority and supplies the baseline after another tab updates display data");
        await context.close();
      }
      for(const cache of [null,olderCopy]) for(const outcome of ["failed","unavailable","not-running","refused","other-missing","invalid","malformed","unauthorized"]){
        const {context,page,state}=await openRefresh(available,{missing:true,cache});
        await refreshButton(page).click();await queued(page);await tick(page,3000);await waitFollow(page);
        if(outcome==="failed") state.body.provider={...available,reason:"catalogue-refresh-failed"};
        if(outcome==="unavailable"||outcome==="not-running") state.body.provider={...available,refreshAvailable:false,reason:outcome==="unavailable"?"catalogue-unavailable":"catalogue-not-running"};
        if(outcome==="refused") state.body={...state.body,status:"unsafe",reason:"projection-unsafe"};
        if(outcome==="other-missing") state.body.reason="unexpected-missing";
        if(outcome==="invalid") state.body={...state.body,status:"invalid",reason:"projection-invalid"};
        if(outcome==="malformed") state.body={};
        if(outcome==="unauthorized"){state.getStatus=401;state.body={error:"unauthorized"};}
        await tick(page,3000);await waitStopped(page);
        if(outcome==="unauthorized") {await page.waitForSelector("#login:not([hidden])");await page.waitForFunction(key=>localStorage.getItem(key)===null,KEYS.snapshot);}
        same([state.posts.length,state.gets,await stored(page,KEYS.snapshot).then(value=>value===(outcome==="unauthorized"||!cache?null:JSON.stringify(cache)))],[1,3,true],`${outcome} stops current-provider following, preserving display-only copies except on logout, without POST retry`);
        if(outcome!=="unauthorized") check((await status(page)).includes(outcome==="failed"?"update of the project list failed":"update could not be confirmed"),"failure and refusal copy does not claim request completion");
        if(outcome==="failed"){
          await ready(page);await refreshButton(page).click();await queued(page);await tick(page,3000);await waitFollow(page);
          same(state.posts.length,2,"an explicit new retry of the reported transient failure is followed despite unchanged old failure evidence");
        }
        await context.close();
      }
      for(const cache of [null,olderCopy]) {
        const {context,page,state}=await openRefresh(available,{missing:true,cache});
        const retainedWords=cache?"Showing the saved project list with its original dates":"There is no saved project list";
        await refreshButton(page).click();await queued(page);
        for(let n=0;n<18;n++){await tick(page,3000);await waitFollow(page);}
        await tick(page,3000);await waitStopped(page);
        same([state.posts.length,state.gets,await status(page).then(text=>text.includes("update was not confirmed")&&text.includes(retainedWords)),await stored(page,KEYS.snapshot).then(value=>value===(cache?JSON.stringify(cache):null))],[1,19,true,true],"current-provider initialization stops at 18 follow-up reads independently of any retained copy");
        await ready(page);await refreshButton(page).click();await queued(page);
        let release;state.getGate=new Promise(resolve=>{release=resolve;});
        const heldRead=page.waitForRequest(request=>new URL(request.url()).pathname==="/api/v1/work");await tick(page,3000);await heldRead;
        await tick(page,60000);await waitStopped(page);
        check((await status(page)).includes("not confirmed within 60 seconds")&&(await status(page)).includes(retainedWords),"initialization never extends the total deadline, including a held GET and retained browser copy");
        release();state.getGate=null;await context.close();
      }
      for(const reply of [json({error:"refresh-unavailable"},503),json({schema:"wrong",accepted:true},202),json({error:"unauthorized"},401)]){
        const {context,page,state}=await openRefresh();state.reply=reply;
        await refreshButton(page).click();
        if(reply.status===401){await page.waitForSelector("#login:not([hidden])");check(!await workText(page).then(text=>text.includes("Desk clock")),"401 scrubs saved records and request state");}
        else await page.waitForFunction(()=>document.querySelector("#work-view .work-status").textContent.includes("Choose Reload to check"));
        same([state.posts.length,state.gets,await timers(page)],[1,1,[]],"refused and malformed acceptance never start following or retry");
        await context.close();
      }
      for(const changed of ["provider","read-failure"]){
        const {context,page,state}=await openRefresh();await refreshButton(page).click();await queued(page);
        if(changed==="provider") state.body.provider={mode:"external",refreshAvailable:false,reason:null};
        else state.body={...state.body,status:"unsafe",reason:"directory-identity-changed",directory:null};
        await tick(page,3000);await waitStopped(page);
        check((await status(page)).includes("update could not be confirmed")&&(await workText(page)).includes("Desk clock"),"changed authority or read refusal stops following while retaining dated metadata");
        same([state.posts.length,state.gets],[1,2],"context changes do not trigger POST recovery");await context.close();
      }
    }

  });

  await feature("Work polling and deferred Services rendering", async () => {
    // 031-02 efficiency checks:
    // 1. Hidden Services DOM skips mutations while Work is active across snapshot polls, flushes on switch,
    //    and keeps Saved Names and Command Palette fresh when opened from Work.
    // 2. Route trace plots defer rendering until row expansion or beforeprint.
    // 3. Work local server polling pauses while Work settings is open and resumes on close.
    {
      const context = await session();
      await ownPolls(context);
      let snapshotPolls = 0, onNextSnapshot = null;
      await context.route("**/api/v1/snapshot", async route => {
        snapshotPolls++;
        await forwardFixture(route);
        const notify = onNextSnapshot;
        onNextSnapshot = null;
        notify?.();
      });
      const page = await tab(context);
      await login(page);
      // Confirm we are on Work and wait for initial snapshot + local poll to settle.
      await due(page);
      same(await page.evaluate(() => document.getElementById("dashboard").hidden), true, "Work starts with #dashboard hidden");
      // Observe any DOM mutations inside hidden #dashboard while snapshot polls continue on Work.
      await page.evaluate(() => {
        window.__dashMutations = 0;
        window.__dashObserver = new MutationObserver(records => { window.__dashMutations += records.length; });
        window.__dashObserver.observe(document.getElementById("dashboard"), { subtree: true, childList: true, attributes: true, characterData: true });
      });
      // Wait for at least one more 5 s snapshot poll while staying on Work.
      const beforePolls = snapshotPolls;
      await new Promise((resolve, reject) => {
        const timer = setTimeout(() => reject(new Error("no background snapshot poll within 10 s")), 10000);
        onNextSnapshot = () => { clearTimeout(timer); resolve(); };
      });
      // Allow client.js microtasks for the received snapshot and /api/v1/names to settle.
      await new Promise(resolve => setTimeout(resolve, 150));
      check(snapshotPolls > beforePolls, "snapshot polling stays active in the background while on Work");
      same(await page.evaluate(() => window.__dashMutations), 0, "hidden Services DOM has zero mutations during snapshot polls on Work");

      // Opening Saved Names and Command Palette while on Work keeps them fresh.
      await page.locator("#names-open").click();
      await page.waitForFunction(() => document.getElementById("names-manager")?.open === true);
      check(await page.evaluate(() => document.getElementById("names-content").textContent.trim().length > 0), "Saved Names renders fresh content when opened from Work");
      await page.locator("#close-names").click();
      await page.locator("#palette-open").click();
      await page.waitForFunction(() => document.getElementById("palette")?.open === true);
      check(await page.evaluate(() => document.querySelectorAll("#palette-results [role='option']").length > 0), "Command Palette lists fresh items when opened from Work");
      await page.keyboard.press("Escape");

      // Work local server polling pauses while Work settings is open and resumes when closed.
      const beforeSetupLog = await pollLog(page);
      const localBeforeSetup = page.localRequests.length;
      await page.getByRole("button", { name: "Work settings", exact: true }).click();
      await page.locator(".setup-sheet:not([hidden])").waitFor();
      const duringSetupLog = await pollLog(page);
      same([duringSetupLog.due, duringSetupLog.cancelled > beforeSetupLog.cancelled, page.localRequests.length], [[], true, localBeforeSetup], "opening Work settings cancels scheduled local server polls and sends no poll");
      await page.getByRole("button", { name: "Pause setup", exact: true }).click();
      await page.waitForFunction(() => document.querySelector(".setup-sheet")?.hidden !== false);
      const afterSetupDue = await due(page);
      check(afterSetupDue.length > 0, "closing Work settings resumes local server polling");

      // Switching to Services flushes pending updates immediately.
      await page.locator("#services-tab").click();
      await page.waitForFunction(() => document.getElementById("dashboard").hidden === false);
      check(await page.evaluate(() => window.__dashMutations > 0), "switching to Services flushes deferred DOM updates immediately");
      await page.evaluate(() => window.__dashObserver.disconnect());

      // Route trace plots stay empty while collapsed, render on expand, and flush on beforeprint.
      const plotCheck = await page.evaluate(() => {
        const plots = Array.from(document.querySelectorAll("#routes .trace-plot"));
        return { count: plots.length, allEmpty: plots.every(el => el.childElementCount === 0) };
      });
      check(plotCheck.count > 0 && plotCheck.allEmpty, "collapsed route trace plots defer SVG rendering until expanded");
      // Expand first route row and confirm its plot renders.
      await page.locator("#routes .trace-verdict-group button[aria-expanded]").first().click();
      check(await page.evaluate(() => document.querySelector("#routes .trace-plot")?.childElementCount > 0), "expanding a route row flushes its deferred trace plot");
      // Collapse it, clear its plot, trigger a Services re-render so pendingPlot is queued while collapsed,
      // then dispatch beforeprint and verify beforeprint flushes the deferred plot without expanding.
      await page.locator("#routes .trace-verdict-group button[aria-expanded]").first().click();
      await page.evaluate(() => {
        for (const el of document.querySelectorAll("#routes .trace-plot")) el.replaceChildren();
      });
      await page.fill("#filter", " ");
      await page.fill("#filter", "");
      check(await page.evaluate(() => Array.from(document.querySelectorAll("#routes .trace-plot")).every(el => el.childElementCount === 0)), "re-rendering collapsed routes queues pending plots without drawing SVG");
      await page.evaluate(() => window.dispatchEvent(new Event("beforeprint")));
      check(await page.evaluate(() => Array.from(document.querySelectorAll("#routes .trace-plot")).every(el => el.childElementCount > 0)), "beforeprint flushes deferred route trace plots for collapsed rows");
      await context.close();
    }

  });
  await feature("Page errors and Content Security Policy", async () => {
    same(problems, [], "no page error and no Content Security Policy violation in any flow");
  });
}
