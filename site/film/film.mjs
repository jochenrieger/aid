// Records the AID getting-started how-to: a stage page frames the app in a browser window with a caption band,
// chapter dots, a drawn cursor, click ripples, highlight boxes and code notes. Frames come from CDP screencast and are
// encoded with ffmpeg.
//
// Needs two running AID instances on scratch state (never the daily one):
//   FRESH  a just-installed AID whose setup walkthrough has not run, with sample repos in ~/Developer
//   DEMO   `aid demo` (sample data) for the Services and Artifacts chapter
// Usage: node film.mjs <fresh-signin-url> <bundleDir> <outDir>. Run it through record.sh, which prepares both.
import { execFileSync, spawn } from 'node:child_process';
import { mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { homedir } from 'node:os';
import { join } from 'node:path';

const require = createRequire(process.env.PLAYWRIGHT_FROM ?? new URL('../../package.json', import.meta.url).pathname);
const { chromium } = require('playwright');

const [, , FRESH_LINK, BUNDLE, OUT] = process.argv;
const ORIGIN = new URL(FRESH_LINK).origin, DEMO = 'http://127.0.0.1:43150';
let demoProc;
/** Starts `aid demo` and resolves with its one-time sign-in link. */
const startDemo = () => new Promise((resolve, reject) => {
  demoProc = spawn(join(BUNDLE, 'bin/aid'), ['demo', '--port', '43150', '--no-open'], { stdio: ['ignore', 'pipe', 'pipe'] });
  let text = '';
  const look = chunk => { text += chunk; const m = text.match(/http:\/\/127\.0\.0\.1:43150\/auth\/bootstrap\?code=\S+/); if (m) resolve(m[0]); };
  demoProc.stdout.on('data', look); demoProc.stderr.on('data', look);
  demoProc.on('exit', code => reject(new Error('aid demo exited ' + code)));
});
const frames = join(OUT, 'frames');
rmSync(frames, { recursive: true, force: true });
mkdirSync(frames, { recursive: true });

const W = 1920, H = 1080, SCALE = 1.25, APP_W = 1440, APP_H = 724, BAR = 44, LEFT = (W - APP_W * SCALE) / 2, TOP = 16;
const logoSvg = readFileSync(new URL('../../internal/web/static/icon.svg', import.meta.url), 'utf8');
const HOME = homedir();

// Mask the home folder and hide other suggestions and the host's live listener count.
const cosmetic = `(() => {
  const home = ${JSON.stringify(HOME)};
  const fixText = node => { if (node.nodeValue && node.nodeValue.includes(home)) node.nodeValue = node.nodeValue.split(home).join('/Users/you'); };
  const hideOther = root => {
    root.querySelector?.('.setup-area[aria-label="Services"] .setup-found')?.style.setProperty('display', 'none');
    for (const card of root.querySelectorAll?.('.setup-folder') ?? []) {
      if (!card.textContent.includes('~/Developer')) card.style.display = 'none';
    }
  };
  const sweep = root => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let n = walker.nextNode(); n; n = walker.nextNode()) fixText(n);
    hideOther(root);
  };
  const start = () => {
    sweep(document.body);
    new MutationObserver(list => { for (const m of list) { if (m.type === 'characterData') fixText(m.target); else m.addedNodes.forEach(n => n.nodeType === 3 ? fixText(n) : n.nodeType === 1 && sweep(n)); } hideOther(document.body); })
      .observe(document.body, { subtree: true, childList: true, characterData: true });
  };
  if (document.body) start(); else document.addEventListener('DOMContentLoaded', start);
})();`;

const stage = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>stage</title><style>
  html, body { margin: 0; width: ${W}px; height: ${H}px; overflow: hidden; color: #eef6fb;
    font: 450 18px/1.45 -apple-system, BlinkMacSystemFont, "SF Pro Text", system-ui, sans-serif; -webkit-font-smoothing: antialiased; }
  body { background: radial-gradient(1200px 700px at 50% 0%, #133457 0%, #06111f 72%); }
  .window { position: absolute; left: ${LEFT}px; top: ${TOP}px; width: ${APP_W * SCALE}px; height: ${BAR + APP_H * SCALE}px; border-radius: 14px; overflow: hidden;
    background: #06111f; box-shadow: 0 0 0 1px #2c4460, 0 30px 80px #000a; }
  .bar { height: ${BAR}px; background: #14243a; display: flex; align-items: center; gap: 18px; padding: 0 18px; box-sizing: border-box; }
  .lights { width: 11px; height: 11px; border-radius: 50%; background: #ff8587; box-shadow: 19px 0 #f8c569, 38px 0 #76d9b2; margin-right: 44px; }
  .url { flex: 1; max-width: 620px; margin: 0 auto; height: 26px; border-radius: 8px; background: #0b1626; color: #9fb3c8; font-size: 14px; display: flex; align-items: center; justify-content: center; white-space: nowrap; }
  .url b { color: #eef6fb; font-weight: 500; }
  .pad { width: 110px; }
  iframe { border: 0; width: ${APP_W}px; height: ${APP_H}px; transform: scale(${SCALE}); transform-origin: 0 0; display: block; background: #06111f; }
  .veil { position: absolute; left: ${LEFT}px; top: ${TOP + BAR}px; width: ${APP_W * SCALE}px; height: ${APP_H * SCALE}px; overflow: hidden; border-radius: 0 0 14px 14px; pointer-events: none; }
  .hl { position: absolute; border-radius: 12px; border: 3px solid #36c5f0; box-shadow: 0 0 0 9999px rgb(6 17 31 / .42), 0 0 0 6px rgb(54 197 240 / .25), 0 0 28px rgb(54 197 240 / .55);
    opacity: 0; transition: opacity .35s ease, left .45s cubic-bezier(.2,.8,.2,1), top .45s cubic-bezier(.2,.8,.2,1), width .45s cubic-bezier(.2,.8,.2,1), height .45s cubic-bezier(.2,.8,.2,1); }
  .hl.on { opacity: 1; }
  .hl.soft { box-shadow: 0 0 0 6px rgb(54 197 240 / .25), 0 0 28px rgb(54 197 240 / .55); }
  .note { position: absolute; z-index: 20; width: 560px; padding: 22px 26px; border-radius: 16px; background: #0b1828f2; border: 1px solid #2a5878; box-shadow: 0 24px 60px #0009;
    opacity: 0; transform: translateY(12px); transition: opacity .4s ease, transform .4s ease; pointer-events: none; }
  .note.on { opacity: 1; transform: none; }
  .note h4 { margin: 0 0 12px; font-size: 17px; font-weight: 620; color: #7fdcf8; letter-spacing: .01em; display: flex; align-items: center; gap: 10px; }
  .note h4 i { width: 9px; height: 9px; border-radius: 50%; background: #36c5f0; }
  .note pre { margin: 0; font: 500 17px/1.55 ui-monospace, "SF Mono", Menlo, monospace; color: #dbe9f4; white-space: pre; }
  .note pre b { color: #7fdcf8; font-weight: 600; } .note pre s { text-decoration: none; color: #f8c569; }
  .band { position: absolute; left: ${LEFT}px; right: ${LEFT}px; top: ${TOP + BAR + APP_H * SCALE + 14}px; bottom: 10px; display: flex; align-items: center; gap: 26px; }
  .chip { flex: none; display: inline-flex; align-items: center; gap: 10px; height: 40px; padding: 0 16px; border-radius: 999px; background: #0f2a40; border: 1px solid #2a6a8a; color: #7fdcf8;
    font-size: 16px; font-weight: 620; letter-spacing: .01em; white-space: nowrap; }
  .chip i { width: 9px; height: 9px; border-radius: 50%; background: #36c5f0; }
  .cap { flex: 1; min-width: 0; font-size: 25px; line-height: 1.3; letter-spacing: -.012em; color: #eef6fb; text-wrap: balance; transition: opacity .28s ease, transform .28s ease; }
  .cap.out { opacity: 0; transform: translateY(8px); }
  .cap em { font-style: normal; color: #7fdcf8; font-weight: 600; }
  .cap kbd { font: 600 19px ui-monospace, Menlo, monospace; padding: 1px 8px; border-radius: 6px; background: #13304a; border: 1px solid #2a6a8a; color: #dff4fd; }
  .dots { flex: none; display: flex; gap: 8px; }
  .dots i { width: 26px; height: 5px; border-radius: 3px; background: #223852; transition: background .3s; }
  .dots i.on { background: #36c5f0; }
  .cursor { position: absolute; left: 0; top: 0; width: 36px; height: 36px; z-index: 30; transform: translate(960px, 560px); pointer-events: none; filter: drop-shadow(0 3px 5px #0008); }
  .cursor svg { display: block; transition: transform .12s; transform-origin: 4px 3px; }
  .cursor.down svg { transform: scale(.82); }
  .ripple { position: absolute; z-index: 29; width: 16px; height: 16px; margin: -8px 0 0 -8px; border-radius: 50%; border: 3px solid #36c5f0; background: rgb(54 197 240 / .28); pointer-events: none;
    animation: ripple .65s cubic-bezier(.2,.7,.3,1) forwards; }
  @keyframes ripple { to { transform: scale(5.2); opacity: 0; } }
  .card { position: absolute; inset: 0; z-index: 50; display: flex; flex-direction: column; align-items: center; justify-content: center; text-align: center; gap: 22px;
    background: radial-gradient(1100px 650px at 50% 35%, #123a5e 0%, #06111f 72%); opacity: 0; pointer-events: none; transition: opacity .6s ease; }
  .card.on { opacity: 1; }
  .card .logo { display: flex; align-items: center; gap: 16px; font-size: 40px; font-weight: 700; letter-spacing: -.02em; }
  .card .logo svg { width: 64px; height: 64px; }
  .card h1 { margin: 18px 0 0; font-size: 84px; line-height: 1.05; letter-spacing: -.055em; font-weight: 650; max-width: 1500px; }
  .card p { margin: 0; font-size: 30px; color: #adc0d2; max-width: 1150px; line-height: 1.4; }
  .card small { margin-top: 22px; font-size: 19px; color: #7d90a6; letter-spacing: .02em; }
  .card ol { list-style: none; margin: 14px 0 0; padding: 0; display: flex; flex-wrap: wrap; justify-content: center; gap: 16px; max-width: 1500px; }
  .card li { display: flex; align-items: center; gap: 12px; font-size: 22px; color: #dbe6ef; background: #0c1a2c; border: 1px solid #22364e; border-radius: 14px; padding: 14px 20px; }
  .card li b { display: grid; place-items: center; width: 32px; height: 32px; border-radius: 50%; background: #0f2a40; border: 1px solid #2f7396; color: #7fdcf8; font-size: 17px; }
  .term { width: 1180px; text-align: left; border-radius: 16px; overflow: hidden; background: #0a1420; border: 1px solid #263b55; box-shadow: 0 30px 80px #000a; margin-top: 10px; }
  .term .tb { height: 38px; background: #142235; display: flex; align-items: center; padding: 0 16px; color: #8aa0b8; font-size: 14px; gap: 60px; }
  .term .tb .lights { margin-right: 0; }
  .term pre { margin: 0; padding: 26px 30px 30px; font: 500 21px/1.6 ui-monospace, "SF Mono", Menlo, monospace; color: #dbe9f4; white-space: pre-wrap; }
  .term pre b { color: #76d9b2; font-weight: 600; } .term pre i { font-style: normal; color: #7d90a6; } .term pre em { font-style: normal; color: #7fdcf8; }
</style></head><body>
  <div class="window"><div class="bar"><span class="lights"></span><span class="url" id="url"></span><span class="pad"></span></div><iframe id="app" src="about:blank"></iframe></div>
  <div class="veil"><div class="hl" id="hl"></div></div>
  <div class="note" id="note"></div>
  <div class="band"><span class="chip" id="chip"><i></i><span></span></span><div class="cap out" id="cap"></div><div class="dots" id="dots"></div></div>
  <div class="cursor" id="cursor"><svg viewBox="0 0 24 24" width="36" height="36"><path d="M4 3l15.5 8.2-6.6 1.7-2.4 6.6z" fill="#fff" stroke="#06111f" stroke-width="1.6" stroke-linejoin="round"/></svg></div>
  <div class="card on" id="card"></div>
<script>
  const $ = id => document.getElementById(id), wait = ms => new Promise(done => setTimeout(done, ms));
  let at = { x: 960, y: 560 };
  window.demo = {
    url(path) { $('url').innerHTML = '127.0.0.1:3140<b>' + path + '</b>'; },
    chapters(count, current) { $('dots').innerHTML = Array.from({ length: count }, (_, i) => '<i class="' + (i <= current ? 'on' : '') + '"></i>').join(''); },
    async caption(chip, html) {
      const cap = $('cap'); cap.classList.add('out'); await wait(240);
      $('chip').lastElementChild.textContent = chip; cap.innerHTML = html; cap.classList.remove('out');
    },
    async move(x, y, ms) {
      const c = $('cursor'); c.style.transition = 'transform ' + ms + 'ms cubic-bezier(.3,.1,.2,1)'; c.style.transform = 'translate(' + (x - 4) + 'px,' + (y - 3) + 'px)';
      at = { x, y }; await wait(ms + 40);
    },
    async press() {
      const c = $('cursor'); c.classList.add('down');
      const r = document.createElement('div'); r.className = 'ripple'; r.style.left = at.x + 'px'; r.style.top = at.y + 'px'; document.body.append(r); setTimeout(() => r.remove(), 700);
      await wait(130); c.classList.remove('down');
    },
    highlight(box, soft) {
      const h = $('hl'); if (!box) { h.classList.remove('on'); return; }
      h.classList.toggle('soft', !!soft);
      Object.assign(h.style, { left: box.x + 'px', top: box.y + 'px', width: box.w + 'px', height: box.h + 'px' }); h.classList.add('on');
    },
    note(html, x, y) { const n = $('note'); if (html === null) { n.classList.remove('on'); return; } n.innerHTML = html; n.style.left = x + 'px'; n.style.top = y + 'px'; n.classList.add('on'); },
    card(html) { const c = $('card'); if (html === null) { c.classList.remove('on'); return; } c.innerHTML = html; c.classList.add('on'); },
    src(url) { $('app').src = url; }
  };
</script></body></html>`;

const browser = await chromium.launch({ headless: true });
const context = await browser.newContext({ viewport: { width: W, height: H }, deviceScaleFactor: 1, colorScheme: 'dark', reducedMotion: 'no-preference' });
await context.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: ORIGIN });
await context.addInitScript(cosmetic);
const page = await context.newPage();
// Sign in to both instances at the top level, then open the stage.
await page.goto(FRESH_LINK); await page.waitForURL(/#/);
// The app refuses to be framed. Only in this recording browser, let the stage frame its documents.
const frameable = async route => {
  if (route.request().resourceType() !== 'document' || route.request().url().includes('/auth/')) return route.continue();
  const response = await route.fetch();
  const headers = { ...response.headers() };
  delete headers['x-frame-options'];
  if (headers['content-security-policy']) headers['content-security-policy'] = headers['content-security-policy'].replace("frame-ancestors 'none'", "frame-ancestors http://127.0.0.1:*");
  return route.fulfill({ response, headers });
};
await context.route(`${ORIGIN}/**`, frameable);
await context.route(`${DEMO}/**`, frameable);
await page.route(`${ORIGIN}/__stage`, route => route.fulfill({ contentType: 'text/html; charset=utf-8', body: stage }));
await page.goto(`${ORIGIN}/__stage`);
const SPEED = Number(process.env.FILM_SPEED || 1);
const sleep = ms => page.waitForTimeout(Math.round(ms * SPEED));
const demo = (fn, ...args) => page.evaluate(([name, a]) => window.demo[name](...a), [fn, args]);
await demo('src', `${ORIGIN}/#work`);
const app = page.frameLocator('#app');
const frame = () => page.frames().find(f => f !== page.mainFrame());

// ---- capture -----------------------------------------------------------------------------------
const cdp = await context.newCDPSession(page);
const shots = [];
let writing = Promise.resolve();
cdp.on('Page.screencastFrame', ({ data, metadata, sessionId }) => {
  const name = `f${String(shots.length).padStart(6, '0')}.jpg`;
  shots.push({ name, time: metadata.timestamp });
  writing = writing.then(() => writeFileSync(join(frames, name), Buffer.from(data, 'base64')));
  cdp.send('Page.screencastFrameAck', { sessionId }).catch(() => {});
});

// ---- helpers -----------------------------------------------------------------------------------
const veil = { x: LEFT, y: TOP + BAR };
/** Scrolls the app smoothly until the element is fully in view (no-op when it already is). */
const ensureVisible = async locator => {
  const parts = Array.isArray(locator) ? locator : [locator];
  const moved = await parts[0].evaluate(el => {
    const r = el.getBoundingClientRect();
    if (r.top >= 8 && r.bottom <= innerHeight - 8) return false;
    el.scrollIntoView({ block: r.height > innerHeight * 0.8 ? 'start' : 'center', behavior: 'smooth' });
    return true;
  });
  if (moved) await sleep(900);
};
const box = async (locator, pad = 8) => {
  const parts = Array.isArray(locator) ? locator : [locator];
  const rects = (await Promise.all(parts.map(l => l.boundingBox()))).filter(Boolean);
  const x1 = Math.min(...rects.map(r => r.x)), y1 = Math.min(...rects.map(r => r.y)), x2 = Math.max(...rects.map(r => r.x + r.width)), y2 = Math.max(...rects.map(r => r.y + r.height));
  return { x: x1 - pad, y: y1 - pad, w: x2 - x1 + 2 * pad, h: y2 - y1 + 2 * pad };
};
const highlight = async (locator, { pad = 8, soft = false } = {}) => {
  await ensureVisible(locator);
  const b = await box(locator, pad);
  await demo('highlight', { x: b.x - veil.x - 3, y: b.y - veil.y - 3, w: b.w, h: b.h }, soft);
  await sleep(480);
};
const clearHighlight = async () => { await demo('highlight', null); await sleep(300); };
let cursor = { x: 960, y: 560 };
const moveTo = async (locator, dx = 0, dy = 0) => {
  await locator.waitFor();
  await ensureVisible(locator);
  const r = await locator.boundingBox();
  const x = r.x + r.width / 2 + dx, y = r.y + r.height / 2 + dy;
  const ms = Math.round(Math.min(950, Math.max(420, Math.hypot(x - cursor.x, y - cursor.y) * 0.9)));
  await demo('move', x, y, ms);
  await page.mouse.move(x, y, { steps: 4 });
  cursor = { x, y };
  await sleep(160);
};
const click = async (locator, dx = 0, dy = 0) => {
  await moveTo(locator, dx, dy);
  await demo('press');
  await page.mouse.down(); await page.mouse.up();
  await sleep(420);
};
const park = async () => {
  const x = LEFT + 1100 * SCALE, y = TOP + BAR + 100 * SCALE;
  await demo('move', x, y, 520); await page.mouse.move(x, y, { steps: 3 }); cursor = { x, y }; await sleep(120);
};
const CHAPTERS = ['Pick your folder', 'Find projects', 'Start a server', 'Helpers & skills', 'Favourites', 'Services & Artifacts'];
const chapter = async (index, path) => { await demo('chapters', CHAPTERS.length, index); if (path) await demo('url', path); };
const say = async (chip, html, extra = 0) => {
  await demo('caption', chip, html);
  const words = html.replace(/<[^>]+>/g, '').split(/\s+/).length;
  await sleep(Math.max(2600, words * 300) + extra);
};
const sayNoWait = (chip, html) => demo('caption', chip, html);
const note = async (title, code, x, y) => { await demo('note', `<h4><i></i>${title}</h4><pre>${code}</pre>`, x, y); await sleep(450); };
const clearNote = async () => { await demo('note', null); await sleep(350); };
const tab = name => app.locator('nav[aria-label="Directory groups"] button', { hasText: name });
const logo = `<div class="logo">${logoSvg}AID</div>`;

// ---- before the film: open the walkthrough behind the title card --------------------------------
await app.getByRole('button', { name: /Setup walkthrough/ }).first().waitFor();
await app.getByRole('button', { name: /Setup walkthrough/ }).first().click();
await app.getByRole('button', { name: 'Use this folder' }).first().waitFor();
await app.getByText('114 Git repositories', { exact: true }).waitFor();
await page.locator('#app').screenshot({ style: '#card, #cursor { display: none !important }', path: new URL('../../docs/images/setup.png', import.meta.url).pathname });
await demo('url', '/#work');
await demo('chapters', CHAPTERS.length, -1);
await demo('card', `${logo}<h1>Getting started with AID</h1><p>Find a script or skill across 114 projects, even if you forgot where you put it.</p>
  <ol>${CHAPTERS.map((c, i) => `<li><b>${i + 1}</b>${c}</li>`).join('')}</ol><small>How-to · recorded with sample projects</small>`);
await sleep(400);
await cdp.send('Page.startScreencast', { format: 'jpeg', quality: 92, maxWidth: W, maxHeight: H, everyNthFrame: 1 });
await sleep(5200);
await demo('card', `${logo}<h1>Install in one line</h1>
  <div class="term"><div class="tb"><span class="lights"></span>Terminal</div><pre><b>$</b> curl -fsSL https://raw.githubusercontent.com/jochenrieger/aid/main/scripts/install.sh | sh -s -- --version v0.9.0-rc.3
<i>Checksum verified · AID lists what it will install and asks first</i>
<em>AID opens in your browser, already signed in.</em></pre></div><small>No sudo, Go or Xcode needed</small>`);
await sleep(6400);
await sayNoWait(CHAPTERS[0], '');
await demo('card', null);
await sleep(900);

// 1. Pick your folder
await chapter(0, '/#work');
await say(CHAPTERS[0], 'The first time, AID opens the <em>setup walkthrough</em>. It has two short steps.');
const suggestion = app.locator('div, li, article', { has: app.getByRole('button', { name: 'Use this folder' }) }).filter({ hasText: '~/Developer' }).last();
await highlight(suggestion, { pad: 6 });
await say(CHAPTERS[0], 'AID suggests folders that hold Git projects. Our sample folder <em>~/Developer</em> holds 114.');
await clearHighlight();
await sayNoWait(CHAPTERS[0], 'Pick it with <em>Use this folder</em>.');
await click(suggestion.getByRole('button', { name: 'Use this folder' }));
await sayNoWait(CHAPTERS[0], 'AID reads the project names and the tools listed in each <em>TOOLS.yml</em>.');
await app.getByRole('heading', { name: 'What AID found' }).waitFor({ timeout: 30_000 });
await app.getByText('114 projects found.').first().waitFor({ timeout: 30_000 });
await sleep(700);
await park();
const found = name => app.getByRole('button', { name: `Open ${name}` }).locator(`xpath=ancestor::*[.//button[normalize-space()="Change"]][.//*[normalize-space()="${name === 'Work' ? 'Projects' : name}"]][1]`);
await highlight(found('Work'), { pad: 4 });
await say(CHAPTERS[0], '<em>Work</em> now lists all 114 projects. Your files stay exactly as they are.');
await highlight(found('Services'), { pad: 4 });
await say(CHAPTERS[0], '<em>Services</em> lists the apps listening on your Mac, plus containers, DDEV projects and Tailscale.');
await highlight(found('Artifacts'), { pad: 4 });
await say(CHAPTERS[0], '<em>Artifacts</em> helps you clean up files your coding tools leave behind. Nothing is scanned until you start it.');
await clearHighlight();
await sayNoWait(CHAPTERS[0], 'All of this can be changed later. Choose <em>Finish</em>.');
const finish = app.getByRole('button', { name: 'Finish' });
await moveTo(finish);
await demo('press');
await demo('card', `${logo}<h1>Make Work your own</h1><p>Here’s the same folder after we’ve added groups and starred a few tools.</p>
  <small>Work settings → Groups · Choose the grid button for cards</small>`);
await page.waitForTimeout(650);
await finish.click();
await tab('Projects').waitFor();

// Prepare the next scene using AID's own saved groups and preferences.
await frame().evaluate(async () => {
  if (location.origin !== 'http://127.0.0.1:43160') throw new Error('Expected the film instance');
  const api = async (path, body) => {
    const response = await fetch('/api/v1/' + path, {
      method: body ? 'POST' : 'GET',
      headers: { 'Content-Type': 'application/json', 'X-AID-Session': sessionStorage.getItem('aid.session.key') },
      body: JSON.stringify(body)
    });
    if (!response.ok) throw new Error(`${path}: ${response.status}`);
    return response.json();
  };
  const { setup: { workspace, bindings } } = await api('setup');
  if (!workspace.root.path.endsWith('/Developer') || bindings.length !== 114) throw new Error('Expected the sample workspace');
  let org = await api('work/organization');
  for (const label of ['Web apps', 'APIs', 'Documentation', 'Design studio']) {
    org = await api('work/organization/namespaces/create', {
      ifRevision: org.revision, label, afterId: org.organization.namespaces.at(-1)?.id ?? null
    });
  }
  const [apps, apis, docs, studio] = org.organization.namespaces;
  const assignments = bindings.map(({ bindingId, path }) => {
    const group = path.endsWith('-api') ? apis : path.endsWith('-docs') ? docs :
      /\/(brand-kit|studio-site)$/.test(path) ? studio : apps;
    return { bindingId, namespaceId: group.id, displayName: null };
  });
  await api('work/organization/save', { ifRevision: org.revision, organization: { ...org.organization, assignments } });
  const { directory } = await api('work');
  const pins = ['Field Notes', 'palette', 'Studio Site', 'beacon-review', 'alpine-atlas-links']
    .map(name => directory.projects.find(item => item.name === name).id);
  const { revision } = await api('work/preferences');
  await api('work/preferences/save', {
    ifRevision: revision, preferences: { pins, view: 'cards', filters: { group: 'projects' }, collectionsVersion: 2 }
  });
});
await frame().goto(ORIGIN + '/?group=projects&scene=cards#work');
await app.getByRole('heading', { name: /Web apps/ }).waitFor();
await app.getByRole('button', { name: 'Switch to compact list' }).waitFor();
await sleep(3000);
await demo('card', null);
await sleep(900);

// 2. Find projects
await chapter(1, '/#work');
await highlight(app.locator('nav[aria-label="Directory groups"]'), { pad: 6, soft: true });
await say(CHAPTERS[1], '<em>Work</em> is your home page. The tabs sort projects, helpers and AI skills.');
await clearHighlight();
await click(tab('Projects'));
await sleep(700);
const cards = app.locator('article.dir-card');
await park();
await highlight(app.getByRole('heading', { name: /Web apps/ }), { pad: 4, soft: true });
await say(CHAPTERS[1], 'Use <em>Work settings</em> to create groups like Web apps. Your folders stay where they are.');
await clearHighlight();
const copy = app.getByRole('button', { name: /^Copy .* for Alpine Atlas$/ });
await highlight(copy.locator('xpath=..'), { pad: 4 });
await say(CHAPTERS[1], 'AID spots common commands such as <em>npm run dev</em> or <em>make dev</em>.');
await sayNoWait(CHAPTERS[1], '<em>Copy</em> puts the command on your clipboard. AID never runs it for you.');
await click(copy);
await sleep(1600);
await clearHighlight();
const search = app.getByRole('searchbox');
await click(search);
await sayNoWait(CHAPTERS[1], 'Looking for something? Press <kbd>/</kbd> and type.');
await app.getByRole('searchbox').pressSequentially('shop', { delay: 170 });
await sleep(900);
await highlight(app.locator('article.dir-card', { hasText: 'Northwind Shop' }), { pad: 4, soft: true });
await say(CHAPTERS[1], 'Search matches names, descriptions, groups, commands and addresses.', -400);
await clearHighlight();

// 3. Start a server
await chapter(2);
const shopCard = app.locator('article.dir-card', { hasText: 'Northwind Shop' });
const shopStart = shopCard.getByRole('button', { name: /^Start/ });
await shopStart.waitFor();
await highlight(shopCard, { pad: 4 });
await note('northwind-shop/.aid.yml', `<b>servers</b>:
  - <b>id</b>: web
    <b>label</b>: Shop preview
    <b>url</b>: http://127.0.0.1:4310/
    <b>command</b>: [<s>python3</s>, -m, http.server, <s>"4310"</s>]`, LEFT + 1040, TOP + BAR + 120);
await say(CHAPTERS[2], 'A project with a small <em>.aid.yml</em> file gets a <em>Start</em> button. DDEV projects get one without it.', 600);
await clearNote();
await clearHighlight();
await sayNoWait(CHAPTERS[2], 'Choose <em>Start</em>. AID runs the declared command and watches for the server to start.');
await click(shopStart);
await shopCard.getByText('Running', { exact: true }).waitFor({ timeout: 30_000 });
await sleep(1200);
await highlight(shopCard, { pad: 4 });
await say(CHAPTERS[2], '<em>Running.</em> The arrow opens the page. <em>Stop</em> ends this preview.');
await clearHighlight();
await click(shopCard.locator('button.dir-title'));
await app.getByRole('button', { name: 'Edit group / name' }).waitFor();
await sleep(700);
await park();
await say(CHAPTERS[2], 'The project details show folders and branches, addresses, and where each piece of information came from.');
await say(CHAPTERS[2], 'Here you can also give a project your own name or put it in a group.', -300);
await page.keyboard.press('Escape');
await sleep(700);

await sayNoWait(CHAPTERS[2], 'Star the shop to keep its server controls close at hand.');
await click(shopCard.locator('.dir-pin'));
await shopCard.locator('.dir-pin[aria-pressed=true]').waitFor();
await sleep(800);

// 4. Helpers & skills
await chapter(3);
await click(tab('All'));
await sayNoWait(CHAPTERS[3], 'Which project had that <em>mockup</em> script? Search <em>All</em> for the one word you remember.');
await click(search);
await search.pressSequentially('mockup', { delay: 200 });
await sleep(1800);
await park();
const mockup = cards.filter({ has: app.locator('button.dir-title', { hasText: 'mockup' }) });
const variants = cards.filter({ has: app.locator('button.dir-title', { hasText: 'variants' }) });
await highlight(mockup, { pad: 4 });
await say(CHAPTERS[3], 'Here it is. <em>Copy</em> gives you the command, including the path to the project.');
await clearHighlight();
await note('brand-kit/TOOLS.yml · excerpt', `<b>tools</b>:
  - <b>id</b>: mockup
    <b>summary</b>: Render a page mockup from a short brief.
    <b>kind</b>: <s>script</s>
    <b>path</b>: scripts
    <b>entry</b>: scripts/mockup.py`, LEFT + 940, TOP + BAR + 610);
await say(CHAPTERS[3], 'List scripts in <em>TOOLS.yml</em> at the project root. Add a command to give them a <em>Copy</em> button.', 600);
await clearNote();
await highlight(variants, { pad: 4 });
await say(CHAPTERS[3], 'The same word found a skill by its description. Copy <em>variants</em> into your coding agent.');
await clearHighlight();

// 5. Favourites
await chapter(4);
await sayNoWait(CHAPTERS[4], 'Star the script and the skill so you can skip the search next time.');
for (const row of [mockup, variants]) {
  await click(row.locator('.dir-pin'));
  await sleep(600);
}
await tab('Favourites').locator('small', { hasText: '8' }).waitFor();
await click(tab('Favourites'));
await sleep(1200);
await park();
await say(CHAPTERS[4], 'Your <em>Favourites</em> are together here. Drag to reorder, or launch with <kbd>⌥1</kbd> to <kbd>⌥9</kbd>.');
await highlight(app.getByRole('button', { name: /^Appearance/ }), { pad: 5 });
await say(CHAPTERS[4], 'AID follows your Mac’s appearance. Use this button to choose your own theme.');
await clearHighlight();

// 6. Services & Artifacts, on sample data
await chapter(5);
await demo('card', `${logo}<h1>Services &amp; Artifacts</h1><p>A quick look at the other two pages, shown with AID's built-in sample data.</p><small>Try it yourself any time: aid demo</small>`);
const demoLink = await startDemo();
// Sign in to the demo in a second tab (the sign-in link refuses to work inside a frame), then load it in the stage.
const side = await context.newPage();
await side.goto(demoLink); await side.waitForURL(/#/); await side.close();
await demo('src', `${DEMO}/#work`);
for (let i = 0; i < 150 && !page.frames().some(f => f.url().startsWith(DEMO + '/#')); i++) await page.waitForTimeout(200);
await app.getByRole('button', { name: 'Log out' }).waitFor({ timeout: 30_000 });
await sleep(800);
await click(app.locator('header').getByText('Services', { exact: true }));
await demo('url', '/#services');
await app.getByText('Source details and problems').first().waitFor({ timeout: 30_000 });
const sources = app.getByText('Listening processes', { exact: true }).first();
await sleep(1200);
await demo('card', null);
await sleep(700);
await park();
await highlight(sources.locator('xpath=ancestor::*[count(.//*[normalize-space()="Scheduled job files"])>0][1]'), { pad: 4, soft: true });
await say(CHAPTERS[5], '<em>Services</em> reads each source on your Mac and says whether its reading is complete and current.');
await clearHighlight();
await highlight(app.getByRole('heading', { name: 'DDEV projects' }).first().locator('xpath=ancestor::section[1]'), { pad: 2, soft: true }).catch(() => {});
await say(CHAPTERS[5], 'DDEV projects, forwards, processes, containers and scheduled jobs, in one searchable list.');
await clearHighlight();
await click(app.locator('header').getByText('Artifacts', { exact: true }));
await demo('url', '/#artifacts');
await app.getByText('screenshot-round').first().waitFor({ timeout: 30_000 });
await sleep(1000);
await park();
await say(CHAPTERS[5], '<em>Artifacts</em> groups the screenshots, logs and scratch files your agents leave behind into bundles.');
const decide = app.getByRole('button', { name: 'Keep' }).first().locator('xpath=ancestor::*[.//button[normalize-space()="Archive"]][1]');
await highlight(decide, { pad: 6 });
await say(CHAPTERS[5], 'Decide per bundle: ephemeral, task, keep, archive or defer. Files only move to the Trash when you confirm.');
await clearHighlight();
const settings = app.getByRole('button', { name: 'Settings', exact: true });
await highlight(settings, { pad: 5 });
await say(CHAPTERS[5], '<em>Settings</em> holds the sources, scan folders and the setup walkthrough, whenever you need them again.', -300);
await clearHighlight();

// Outro
await demo('card', `${logo}<h1>That's the tour.</h1><p>Next time you build a useful tool, list it in TOOLS.yml so you can find it again.</p>
  <ol>${CHAPTERS.map((c, i) => `<li><b>${i + 1}</b>${c}</li>`).join('')}</ol><small>Free and open source · github.com/jochenrieger/aid</small>`);
await sleep(5600);
const stoppedAt = Date.now() / 1000;
await cdp.send('Page.stopScreencast');
await writing;
await browser.close();
demoProc?.kill('SIGINT');

// ---- encode ------------------------------------------------------------------------------------
const lines = [];
shots.forEach((shot, i) => {
  const next = shots[i + 1], duration = next ? Math.max(0.001, next.time - shot.time) : Math.max(0.5, stoppedAt - shot.time);
  lines.push(`file '${join(frames, shot.name)}'`, `duration ${duration.toFixed(4)}`);
});
lines.push(`file '${join(frames, shots.at(-1).name)}'`);
writeFileSync(join(OUT, 'frames.txt'), lines.join('\n') + '\n');
const seconds = shots.at(-1).time - shots[0].time;
console.log(`${shots.length} frames over ${seconds.toFixed(1)} s (${(shots.length / seconds).toFixed(1)} fps on average)`);
const target = join(OUT, 'aid-getting-started.mp4');
execFileSync('ffmpeg', ['-y', '-loglevel', 'error', '-f', 'concat', '-safe', '0', '-i', join(OUT, 'frames.txt'), '-vf', 'fps=30,format=yuv420p', '-c:v', 'libx264', '-preset', 'slow', '-crf', '18',
  '-movflags', '+faststart', target], { stdio: 'inherit' });
console.log(target);
