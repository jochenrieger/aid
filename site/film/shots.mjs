// Screenshots for site/assets: the scratch instance (sample projects) and `aid demo`, dark appearance, home path masked.
import { copyFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { spawn } from 'node:child_process';
import { join } from 'node:path';
import { homedir } from 'node:os';
const require = createRequire(process.env.PLAYWRIGHT_FROM ?? new URL('../../package.json', import.meta.url).pathname);
// Usage: node shots.mjs <fresh-signin-url> <bundleDir>. Run it through record.sh.
const { chromium } = require('playwright');
const [, , FRESH_LINK, BUNDLE] = process.argv;
const OUT = new URL('../assets', import.meta.url).pathname;
const home = homedir();
const mask = `(() => { const home = ${JSON.stringify(home)}; const fix = n => { if (n.nodeValue && n.nodeValue.includes(home)) n.nodeValue = n.nodeValue.split(home).join('/Users/you'); };
  const sweep = r => { const w = document.createTreeWalker(r, NodeFilter.SHOW_TEXT); for (let n = w.nextNode(); n; n = w.nextNode()) fix(n); };
  const go = () => { sweep(document.body); new MutationObserver(l => l.forEach(m => m.type === 'characterData' ? fix(m.target) : m.addedNodes.forEach(n => n.nodeType === 3 ? fix(n) : n.nodeType === 1 && sweep(n)))).observe(document.body, { subtree: true, childList: true, characterData: true }); };
  document.body ? go() : document.addEventListener('DOMContentLoaded', go); })();`;
const b = await chromium.launch();
const shoot = async (link, steps) => {
  const ctx = await b.newContext({ viewport: { width: 1280, height: 760 }, deviceScaleFactor: 2, colorScheme: 'dark' });
  await ctx.addInitScript(mask);
  const p = await ctx.newPage();
  await p.goto(link); await p.waitForTimeout(2500);
  await steps(p);
  await ctx.close();
};
const tab = (p, name) => p.locator('nav[aria-label="Directory groups"] button', { hasText: name }).click();
await shoot(FRESH_LINK, async p => {
  const groups = p.locator('nav[aria-label="Directory groups"]');
  for (const [tabName, total] of [['Favourites', 8], ['Projects', 114], ['Helper', 128], ['AI Skills', 55], ['All', 297]]) {
    const count = await groups.locator('button', { hasText: tabName }).locator('small').innerText();
    if (Number(count) !== total) throw new Error(`${tabName} count disagrees with the page: ${count}`);
  }
  await p.setViewportSize({ width: 1180, height: 760 });
  await tab(p, 'Favourites');
  await p.locator('.dir-favourites article.dir-card').nth(7).waitFor();
  await p.getByText('Running', { exact: true }).first().waitFor();
  await p.mouse.move(1170, 750);
  await p.screenshot({ path: `${OUT}/work-favourites.png` });
  copyFileSync(`${OUT}/work-favourites.png`, new URL('../../docs/images/work.png', import.meta.url));
  await tab(p, 'Projects'); await p.waitForTimeout(1500);
  await p.getByRole('heading', { name: /Web apps/ }).waitFor();
  await p.locator('.dir-section:not(.dir-favourites) article.dir-card').first().waitFor();
  await p.screenshot({ path: `${OUT}/work-projects.png` });
  await tab(p, 'All');
  await p.setViewportSize({ width: 1000, height: 590 });
  await p.getByRole('searchbox').fill('mockup');
  await p.getByText('3 matches', { exact: false }).first().waitFor();
  await p.mouse.move(990, 580);
  await p.screenshot({ path: new URL('../../docs/images/search.png', import.meta.url).pathname });
});
const demo = spawn(join(BUNDLE, 'bin/aid'), ['demo', '--port', '43150', '--no-open'], { stdio: ['ignore', 'pipe', 'pipe'] });
const link = await new Promise(resolve => { let t = ''; const look = c => { t += c; const m = t.match(/http:\/\/127\.0\.0\.1:43150\/auth\/bootstrap\?code=\S+/); if (m) resolve(m[0]); }; demo.stdout.on('data', look); demo.stderr.on('data', look); });
await shoot(link, async p => {
  await p.locator('header').getByText('Services', { exact: true }).click(); await p.waitForTimeout(2500); await p.mouse.move(1270, 750);
  await p.screenshot({ path: `${OUT}/services.png` });
  await p.locator('header').getByText('Artifacts', { exact: true }).click(); await p.waitForTimeout(2500); await p.mouse.move(1270, 750);
  await p.screenshot({ path: `${OUT}/artifacts.png` });
});
demo.kill('SIGINT');
await b.close();
console.log('done');
