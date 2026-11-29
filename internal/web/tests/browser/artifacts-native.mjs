// Real embedded UI, authenticated API and separate native collector. No route
// interception, fabricated API response, fixture envelope or user profile.
import assert from 'node:assert/strict';
import { readFile, stat } from 'node:fs/promises';
import { join } from 'node:path';
import { createRequire } from 'node:module';
const require = createRequire(import.meta.url);
let input = '';
for await (const chunk of process.stdin) input += chunk;
const config = JSON.parse(input);
assert.ok(['scan', 'missing'].includes(config.phase));
assert.equal(require('playwright/package.json').version, '1.62.1');
const { chromium } = await import('playwright');
const token = (await readFile(config.tokenFile, 'utf8')).trim();
const browser = await chromium.launch({ headless: true, executablePath: config.chromium, timeout: 15000 });
const watchdog = setTimeout(() => { void browser.close(); }, 55000);
let checks = 0;
const same = (a, b, message) => { assert.deepEqual(a, b, message); checks++; };
const check = (value, message) => { assert.ok(value, message); checks++; };
const absent = async file => { try { await stat(file); return false; } catch (e) { if (e.code === 'ENOENT') return true; throw e; } };
try {
  const context = await browser.newContext({ viewport: { width: 1440, height: 950 } });
  try {
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    page.setDefaultNavigationTimeout(10000);
    const errors = [], writes = [], outside = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.exposeFunction('artifactCSPViolation', () => errors.push('production CSP violation'));
    await page.addInitScript(() => document.addEventListener('securitypolicyviolation', () => window.artifactCSPViolation()));
    page.on('request', r => {
      if (new URL(r.url()).origin !== config.base) outside.push(new URL(r.url()).origin);
      if (!['GET', 'HEAD'].includes(r.method())) writes.push({ path: new URL(r.url()).pathname, body: r.postData() });
    });
    const read = async () => {
      const result = await page.evaluate(async token => {
        const r = await fetch('/api/v1/artifacts', { headers: { Authorization: `Bearer ${token}` }, cache: 'no-store', credentials: 'omit', redirect: 'error' });
        return { status: r.status, value: await r.json() };
      }, token);
      same(result.status, 200, 'authenticated saved inventory GET succeeds');
      same(result.value.schema, 'aid.artifacts/v1', 'real Artifacts envelope');
      return result.value;
    };
    await page.goto(config.base);
    const unauthenticated = await page.evaluate(async () => (await fetch('/api/v1/artifacts')).status);
    same(unauthenticated, 401, 'inventory requires authentication');
    await page.locator('#token').evaluate((node, value) => { node.value = value; node.dispatchEvent(new Event('input', { bubbles: true })); }, token);
    await page.locator('#login-button').click();
    await page.locator('#workspace-switch:not([hidden])').waitFor();
    same(await page.locator('#remember-token').isChecked(), false, 'ephemeral login does not remember credentials');
    await page.locator('#artifacts-tab').click();
    await page.locator('#artifacts-view:not([hidden])').waitFor();
    const scan = page.getByRole('button', { name: config.phase === 'scan' ? 'Scan folders' : 'Scan roots', exact: true });
    const initial = await read();
    same(initial.canScan, false, 'missing prerequisites disable the scan');
    if (config.phase === 'scan') {
      same(initial.status, 'missing', 'no authored inventory before explicit scan');
      same(initial.inventory, null, 'GET fabricates no inventory');
      same(initial.scan.startedAt, null, 'opening page does not start collector');
      same(initial.scanBlocker, 'config-missing', 'server identifies the missing config');
      await page.getByRole('button', { name: 'Review scan folders' }).waitFor();
      check(await absent(config.configFile), 'opening Artifacts does not save defaults');
      check(await absent(join(config.state, 'inventory.json')), 'opening page publishes no file');
    } else {
      same(initial.status, 'ok', 'saved native inventory readable without collector');
      check(await scan.isDisabled(), 'missing collector disables Scan');
      same(initial.scanBlocker, 'collector-unavailable', 'missing scanner is distinct from missing settings');
      await page.getByText(/could not use its bundled scanner/).waitFor();
      check(initial.inventory.bundles.some(b => b.members.some(m => m.path === config.candidate || m.relative_path === 'evidence.sql')), 'saved actual candidate remains in native inventory');
    }
    // Reads and navigation never start the scanner.
    const browse = async () => {
      const search = page.getByRole('searchbox', { name: 'Search artifact bundles', exact: true });
      if (await search.isVisible()) {
        await search.fill('evidence');
        await search.fill('');
      }
      await page.locator('#services-tab').click();
      await page.locator('#filter').fill('evidence');
      await page.locator('#filter').fill('');
      await page.locator('#work-tab').click();
      await page.locator('#artifacts-tab').click();
      await page.getByRole('button', { name: 'Refresh inventory', exact: true }).click();
      return read();
    };
    const before = await browse();
    same(before.scan, initial.scan, 'GET, search, refresh and navigation do not scan');
    same(before.inventory, initial.inventory, 'reads preserve inventory');
    same(writes, [], 'no scan, control or setup write from navigation');
    let completed = before;
    if (config.phase === 'scan') {
      check(await absent(join(config.state, 'inventory.json')), 'search/navigation still publish no inventory');
      check(await absent(join(config.home, 'git-invocations')), 'reads never invoke the Git double');
      await page.getByRole('button', { name: 'Review scan folders' }).click();
      const settings = page.getByRole('dialog');
      await settings.getByRole('heading', { name: 'Artifacts scanning' }).waitFor();
      await settings.getByText(config.root, { exact: true }).waitFor();
      for (const dir of await settings.locator('.settings-root-path').allTextContents()) {
        if (dir !== config.root) await settings.getByRole('button', { name: `Remove root ${dir}`, exact: true }).click();
      }
      for (const checkbox of await settings.locator('#settings-artifacts-harnesses input').all()) await checkbox.uncheck();
      same(writes, [], 'review and draft changes do not save or scan');
      await settings.getByRole('button', { name: 'Save Artifacts settings' }).click();
      await settings.waitFor({ state: 'hidden' });
      await scan.waitFor();
      check(await scan.isEnabled(), 'saving returns directly to the enabled scan');
      same(await page.evaluate(() => document.activeElement.textContent), 'Scan folders', 'focus returns to the next action');
      const profile = JSON.parse(await readFile(config.configFile, 'utf8'));
      same(profile.roots, [{ path: config.root, mode: 'discover', max_depth: 7 }], 'scan is confined to the suggested workspace');
      same(profile.harnesses, [], 'shared temp and host harnesses are excluded');
      same((await read()).scan.startedAt, null, 'save does not start the scanner');
      const pending = page.waitForResponse(r => new URL(r.url()).pathname === '/api/v1/artifacts/scan' && r.request().method() === 'POST').then(response => ({ response }), error => ({ error }));
      await scan.click();
      const result = await pending;
      if (result.error) throw result.error;
      same(result.response.status(), 202, 'explicit POST accepted asynchronously');
      same(result.response.request().postData(), '{}', 'existing strict empty object request');
      const accepted = await result.response.json();
      check(accepted.scan.startedAt, '202 reports acceptance with a start time, not assumed completion');
      const deadline = Date.now() + 15000;
      do {
        completed = await read();
        if (completed.scan.state !== 'running') break;
        await new Promise(resolve => setTimeout(resolve, 100));
      } while (Date.now() < deadline);
      same(completed.scan.state, 'idle', 'native child actually completed');
      same(completed.scan.error, null, 'completion has no runner error');
      same(completed.status, 'ok', 'native publication is readable');
      check(completed.scan.finishedAt, 'completed scan has finish evidence');
      check(completed.inventory.bundles.some(b => b.members.some(m => m.path === config.candidate || m.relative_path === 'evidence.sql')), 'actual collector published authored candidate');
    }
    // The conservative Git double leaves the candidate uncertain. All is an
    // explicit display filter, not an assertion that Git proved it clean.
    await page.getByRole('button', { name: /^All / }).click();
    await page.locator('.artifact-row').first().waitFor();
    await page.getByText('evidence.sql', { exact: true }).waitFor();
    check((await page.locator('.artifact-detail').textContent()).includes('evidence.sql'), 'UI displays real native member');
    const fileBefore = await readFile(join(config.state, 'inventory.json'));
    const disk = JSON.parse(fileBefore);
    same(disk.schema, completed.inventory.schema, 'native publication schema matches served inventory');
    // The existing API intentionally projects member metadata, omitting native
    // filesystem identity fields. Compare actual record identity and content.
    const receipt = b => ({ id: b.id, path: b.path, metadata_digest: b.metadata_digest, files: b.files, bytes: b.bytes, members: b.members.map(m => ({ relative_path: m.relative_path, size: m.size, type: m.type })) });
    same(disk.bundles.map(receipt), completed.inventory.bundles.map(receipt), 'display data comes from real on-disk publication');
    const after = await browse();
    same(after.scan, completed.scan, 'later navigation does not rescan');
    same(after.inventory, completed.inventory, 'later reads retain actual native result');
    same(await readFile(join(config.state, 'inventory.json')), fileBefore, 'reads do not rewrite native inventory');
    same(writes.map(w => w.path), config.phase === 'scan' ? ['/api/v1/artifacts/config/save', '/api/v1/artifacts/scan'] : [], 'only the explicit settings save and scan write');
    same(errors, [], 'no script or production CSP errors');
    same(outside, [], 'page requests stay on the authored loopback application');
    await page.locator('#logout').click();
    await page.locator('#login:not([hidden])').waitFor();
    same(await page.locator('#token').inputValue(), '', 'logout clears synthetic credential');
    process.stdout.write(JSON.stringify({ checks }));
  } finally { await context.close(); }
} finally {
  clearTimeout(watchdog);
  await browser.close();
}
