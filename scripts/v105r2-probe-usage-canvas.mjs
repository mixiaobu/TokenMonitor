// v105r2-probe-usage-canvas.mjs — temporary diagnostic: why does the usage
// page have no <canvas> after navigating from overview? Dumps chart container
// state (size, mounted TrendChart, zrender init) at several time points.
import { spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import fs from 'node:fs';
import { createRequire } from 'node:module';

const require = createRequire(fileURLToPath(new URL('../frontend/package.json', import.meta.url)));
const { chromium } = require('playwright');
const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

const exePath = path.join(root, 'tmp', 'v105r2-domserver.exe');
const dataDir = path.join(root, 'tests', '.v105r2-probe-data');
fs.rmSync(dataDir, { recursive: true, force: true });

const goBuild = spawn('C:\\Go\\bin\\go.exe', ['build', '-o', exePath, './tests/v102-dom-server'], { cwd: root, stdio: 'inherit' });
await new Promise((res, rej) => goBuild.on('exit', (c) => (c === 0 ? res() : rej(new Error('build fail ' + c)))));

const port = 9487;
const proc = spawn(exePath, [
  '-addr', `127.0.0.1:${port}`,
  '-data-dir', dataDir,
  '-interval-ms', '1000',
  '-static-dir', path.join(root, 'frontend', 'dist'),
  '-live-engine',
  '-seed-days', '45',
], { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
let log = '';
proc.stdout.on('data', (d) => (log += d));
proc.stderr.on('data', (d) => (log += d));
await new Promise((resolve, reject) => {
  const timer = setTimeout(() => reject(new Error('timeout:\n' + log)), 60000);
  const iv = setInterval(() => { if (log.includes('READY')) { clearTimeout(timer); clearInterval(iv); resolve(); } }, 150);
  proc.on('exit', (c) => { if (!log.includes('READY')) { clearTimeout(timer); reject(new Error('exit ' + c + ':\n' + log)); } });
});

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const browser = await chromium.launch({ headless: true });
const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
const page = await context.newPage();
const errors = [];
page.on('pageerror', (e) => errors.push(String(e.message || e)));
page.on('console', (m) => { if (m.type() === 'error') errors.push('console: ' + m.text().slice(0, 200)); });
const trendLog = [];
page.on('response', async (resp) => {
  const u = resp.url();
  if (!u.includes('/api/v1/usage/trend')) return;
  let body = '';
  try { body = (await resp.text()).slice(0, 220); } catch { /* ignore */ }
  trendLog.push({ t: Date.now() % 100000, url: u.replace('http://127.0.0.1:' + port, ''), status: resp.status(), body });
});

const dump = async (label) => {
  const d = await page.evaluate(() => {
    const wrap = document.querySelector('.trend-wrap');
    const tc = document.querySelector('.trend-chart');
    const canvases = document.querySelectorAll('canvas');
    const info = {
      url: location.pathname,
      canvasCount: canvases.length,
      canvasInfo: Array.from(canvases).slice(0, 4).map((c) => ({ w: c.width, h: c.height, cw: c.clientWidth, ch: c.clientHeight, parent: c.parentElement ? c.parentElement.className : '' })),
      wrapExists: !!wrap,
      wrapRect: wrap ? { w: wrap.clientWidth, h: wrap.clientHeight, visible: !!wrap.offsetParent } : null,
      trendChartExists: !!tc,
      trendChartRect: tc ? { w: tc.clientWidth, h: tc.clientHeight, visible: !!tc.offsetParent } : null,
      trendChartChildren: tc ? tc.children.length : -1,
      trendChartHTMLHead: tc ? tc.innerHTML.slice(0, 160) : '',
      isEmptyState: !!document.querySelector('.trend-wrap .empty-state, .empty-state'),
      emptyText: (document.querySelector('.trend-wrap') || {}).textContent?.trim().slice(0, 60) || '',
      panelTitles: Array.from(document.querySelectorAll('.panel-title, h2')).map((h) => h.textContent.trim()).slice(0, 8),
      docHidden: document.hidden,
      visState: document.visibilityState,
    };
    return info;
  });
  console.log(label, JSON.stringify(d, null, 1));
};

await page.goto(`http://127.0.0.1:${port}/overview`, { waitUntil: 'load' });
await sleep(4000);
await dump('== overview after 4s ==');

await page.locator('a.nav-item', { hasText: '用量' }).first().click();
await sleep(1000);
await dump('== usage +1s ==');
await sleep(4000);
await dump('== usage +5s ==');

await page.locator('button.seg-item', { hasText: '昨日' }).first().click();
await sleep(2500);
await dump('== usage after 昨日 +2.5s ==');

console.log('pageErrors:', JSON.stringify(errors.slice(0, 6), null, 1));
console.log('trendRequests:', JSON.stringify(trendLog.slice(-12), null, 1));
await browser.close();
try { proc.kill(); } catch { /* done */ }
await sleep(800);
try { fs.rmSync(dataDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 300 }); } catch { /* locked; ignore */ }
