// v105-case4-probe.mjs - one-off (Agent F, v1.0.5 stage 2): reproduce v102
// components case 4 DOM state to diagnose the summaryTotalDom timeout.
// Spawns v102-dom-server with case-4 opts (pause + seeds), opens /usage,
// dumps summary-bar DOM at three points: initial, after switching to the
// requests detail tab, after paging the daily table to page 2.
// Usage: node tests\v105-case4-probe.mjs [exePath] [port]
import { spawn } from 'node:child_process';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { createRequire } from 'node:module';

const require = createRequire(fileURLToPath(new URL('../frontend/package.json', import.meta.url)));
const { chromium } = require('playwright');

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const exe = process.argv[2] || path.join(root, 'tests', '.v102c-server-75064.exe');
const port = Number(process.argv[3] || 9461);
const dataDir = path.join(root, 'tests', '.v105-case4-probe-data');

const proc = spawn(exe, [
  '-addr', `127.0.0.1:${port}`,
  '-data-dir', dataDir,
  '-interval-ms', '1000',
  '-seed-days', '7',
  '-seed-requests', '45',
  '-seed-requests-spread', '0',
  '-pause',
  '-static-dir', path.join(root, 'frontend', 'dist'),
], { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
let log = '';
proc.stdout.on('data', d => (log += d));
proc.stderr.on('data', d => (log += d));

const dump = async (page, tag) => {
  const info = await page.evaluate(() => ({
    wrap: document.querySelectorAll('.summary-wrap').length,
    usCell: document.querySelectorAll('.summary-wrap .us-cell').length,
    statLine: document.querySelectorAll('.summary-wrap .us-cell .stat-line').length,
    value: document.querySelectorAll('.summary-wrap .us-cell .stat-line .value').length,
    valueRow: document.querySelectorAll('.summary-wrap .us-cell .stat-line .value-row').length,
    segItems: [...document.querySelectorAll('button.seg-item')].map(b => (b.textContent || '').trim()).slice(0, 12),
    wrapText: (document.querySelector('.summary-wrap')?.innerText || '').replace(/\s+/g, ' ').slice(0, 220),
    usCellPaths: [...document.querySelectorAll('.summary-wrap .us-cell')].slice(0, 2).map(c => c.innerHTML.slice(0, 260)),
  }));
  console.log(`--- ${tag} ---`);
  console.log(JSON.stringify(info, null, 1));
};

const waitReady = async () => {
  for (let i = 0; i < 120; i++) {
    if (log.includes('READY')) return;
    if (proc.exitCode !== null) throw new Error('server exited: ' + log.slice(-800));
    await new Promise(r => setTimeout(r, 250));
  }
  throw new Error('no READY: ' + log.slice(-800));
};

(async () => {
  await waitReady();
  const browser = await chromium.launch({ headless: true });
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  page.on('pageerror', e => console.log('[pageerror]', e.message));
  await page.goto(`http://127.0.0.1:${port}/usage`, { waitUntil: 'load' });
  await page.waitForTimeout(3000);
  await dump(page, 'initial (daily tab)');
  await page.locator('button.seg-item', { hasText: '请求记录' }).first().click();
  await page.waitForTimeout(800);
  await dump(page, 'after requests tab');
  const btns = page.locator('.pager .pager-btn');
  await btns.nth(1).click();
  await page.waitForTimeout(1200);
  await dump(page, 'after daily page 2');
  await browser.close();
  proc.kill();
})().catch(e => { console.error('PROBE ERR', e.message); proc.kill(); process.exit(1); });