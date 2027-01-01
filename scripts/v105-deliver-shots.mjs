// v105-deliver-shots.mjs - v1.0.5 deliverable screenshot set (Agent F).
//
// 16 named matrix shots (pc 1440x900 / phone 390x844 x light/dark x 4 pages),
// re-shot through the app's own system-theme resolution path:
//   appearance.theme = "system"; light shots feed matchMedia via
//   page.emulateMedia({ colorScheme: 'light' }) (Agent E proved this stable
//   here); dark shots feed emulateMedia({ colorScheme: 'dark' }) because
//   headless chromium does NOT inherit the OS theme (probe: default reports
//   light while the OS is dark) - the app still resolves through its
//   matchMedia/system path either way.
// Plus extras: settings fullPage (pc + phone), overview during a REAL engine
// generation (long /v1/chat/completions to the engine, n_predict>=1500),
// usage detail with data (fullPage), system GPU details expanded, chart
// tooltip with the semantic % formatter. Tray menu = v105-tray-shot.ps1.
//
// Usage (repo root):
//   node scripts\v105-deliver-shots.mjs [--base-url http://127.0.0.1:9197] [--out shots\v105-deliver]
// ASCII only.

import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import fs from 'node:fs';

const require = createRequire(fileURLToPath(new URL('../frontend/package.json', import.meta.url)));
const { chromium } = require('playwright');

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
function arg(name, dflt) {
  const i = process.argv.indexOf('--' + name);
  return i > 0 ? process.argv[i + 1] : dflt;
}
const BASE = (arg('base-url', 'http://127.0.0.1:9197')).replace(/\/+$/, '');
const OUT = path.isAbsolute(arg('out', path.join('shots', 'v105-deliver')))
  ? arg('out', path.join('shots', 'v105-deliver'))
  : path.join(repoRoot, arg('out', path.join('shots', 'v105-deliver')));
const ENGINE = 'http://127.0.0.1:9091';
const SETTLE_MS = 2000;

fs.mkdirSync(OUT, { recursive: true });
const files = [];
const notes = [];

async function api(method, url, body) {
  const r = await fetch(url, {
    method,
    headers: body ? { 'Content-Type': 'application/json' } : undefined,
    body: body ? JSON.stringify(body) : undefined,
  });
  if (!r.ok) throw new Error(`${method} ${url} -> ${r.status} ${await r.text()}`);
  return r.json();
}

async function gotoPage(page, pg) {
  await page.goto(`${BASE}/${pg}`, { waitUntil: 'load' });
  await page.waitForFunction(() => {
    const m = document.querySelector('main.content');
    return !!m && m.children.length > 0 && (document.body.innerText || '').length > 40;
  }, null, { timeout: 15000 }).catch(() => {});
  await page.evaluate(() => document.fonts.ready);
  await new Promise(r => setTimeout(r, SETTLE_MS));
}

async function shot(page, name, fullPage = false) {
  const p = path.join(OUT, name);
  await page.screenshot({ path: p, fullPage });
  files.push(name);
  console.log(`  ${name}${fullPage ? ' (fullPage)' : ''}`);
}

(async () => {
  const orig = await api('GET', `${BASE}/api/v1/settings`);
  const origTheme = orig?.settings?.appearance?.theme ?? 'system';
  notes.push(`original appearance.theme=${origTheme} (restored on exit)`);
  await api('PUT', `${BASE}/api/v1/settings`, { appearance: { theme: 'system' } });
  notes.push('theme=system for all shots; light/dark fed via emulateMedia (headless chromium default colorScheme=light, OS is dark)');

  const browser = await chromium.launch({ headless: true });
  const page = await browser.newPage({ deviceScaleFactor: 1 });
  page.setDefaultTimeout(20000);

  try {
    // ---- 16 named matrix shots ----
    for (const [vp, w, h] of [['pc', 1440, 900], ['phone', 390, 844]]) {
      for (const theme of ['light', 'dark']) {
        await page.setViewportSize({ width: w, height: h });
        await page.emulateMedia({ colorScheme: theme });
        for (const pg of ['overview', 'usage', 'system', 'settings']) {
          await gotoPage(page, pg);
          await shot(page, `${vp}-${pg}-${theme}.png`);
        }
      }
    }

    // ---- settings fullPage (pc + phone, light) ----
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.emulateMedia({ colorScheme: 'light' });
    await gotoPage(page, 'settings');
    await shot(page, 'pc-settings-full-light.png', true);
    await page.setViewportSize({ width: 390, height: 844 });
    await gotoPage(page, 'settings');
    await shot(page, 'phone-settings-full-light.png', true);

    // ---- overview during a real engine generation ----
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.emulateMedia({ colorScheme: 'light' });
    const models = await api('GET', `${ENGINE}/v1/models`);
    const model = models?.data?.[0]?.id;
    if (!model) throw new Error('no engine model');
    const before = await api('GET', `${BASE}/api/v1/overview`);
    const genBody = {
      model,
      messages: [{ role: 'user', content: 'Write a very detailed essay of at least 1500 tokens about the history of operating systems, covering multitasking, virtual memory, file systems and scheduling.' }],
      stream: true,
      n_predict: 2000,
    };
    let chunks = 0;
    const genRes = await fetch(`${ENGINE}/v1/chat/completions`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(genBody),
    });
    if (!genRes.ok) throw new Error(`generation POST -> ${genRes.status}`);
    const consume = (async () => {
      const reader = genRes.body.getReader();
      const dec = new TextDecoder();
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        chunks += dec.decode(value, { stream: true }).split('\n\n').length;
      }
    })().catch(() => {});
    // wait until the instance polls the engine and the generation is visible
    let during = before;
    for (let i = 0; i < 12; i++) {
      await new Promise(r => setTimeout(r, 1000));
      during = await api('GET', `${BASE}/api/v1/overview`);
      const t0 = before?.today || {};
      const t1 = during?.today || {};
      if ((t1.request_count || 0) > (t0.request_count || 0)) break;
    }
    notes.push(`generation: model=${model} n_predict=2000 stream; sse chunks seen=${chunks}; overview.today before=${JSON.stringify({ req: before?.today?.request_count, tok: before?.today?.total_tokens })} during=${JSON.stringify({ req: during?.today?.request_count, tok: during?.today?.total_tokens })}`);
    await gotoPage(page, 'overview');
    await shot(page, 'pc-overview-generating-light.png');
    await consume;

    // ---- usage detail with data (fullPage) ----
    await gotoPage(page, 'usage');
    await page.waitForFunction(() =>
      document.querySelectorAll('.day-card').length > 0 ||
      document.querySelectorAll('table tbody tr').length > 0, null, { timeout: 10000 }).catch(() => {});
    await new Promise(r => setTimeout(r, 800));
    await shot(page, 'pc-usage-detail-light.png', true);

    // ---- system GPU details expanded ----
    await gotoPage(page, 'system');
    await page.click('button.details-toggle');
    await page.waitForSelector('.details-body', { timeout: 5000 }).catch(() => {});
    await new Promise(r => setTimeout(r, 500));
    await shot(page, 'pc-system-gpu-details-light.png');

    // ---- chart tooltip (semantic % formatter) ----
    await gotoPage(page, 'system');
    const canvas = page.locator('.mini-trend canvas').first();
    const box = await canvas.boundingBox();
    if (!box) throw new Error('no mini-trend canvas on system page');
    await page.mouse.move(box.x + box.width * 0.6, box.y + box.height * 0.5);
    await new Promise(r => setTimeout(r, 700));
    const tipTexts = await page.evaluate(() => {
      const out = [];
      for (const el of document.querySelectorAll('div')) {
        const cs = getComputedStyle(el);
        if (cs.position !== 'absolute') continue;
        const t = (el.textContent || '').trim();
        if (!t || t.length > 200) continue;
        const r = el.getBoundingClientRect();
        if (r.width < 40 || r.height < 20) continue;
        out.push(t.replace(/\s+/g, ' ').slice(0, 120));
      }
      return [...new Set(out)].slice(0, 6);
    });
    notes.push(`tooltip capture candidates: ${JSON.stringify(tipTexts)}`);
    await shot(page, 'pc-system-tooltip-light.png');
  } finally {
    try { await api('PUT', `${BASE}/api/v1/settings`, { appearance: { theme: origTheme } }); } catch (e) { console.error('theme restore failed:', e.message); }
    await browser.close();
  }

  fs.writeFileSync(path.join(OUT, 'deliver-manifest.json'), JSON.stringify({
    generated_at: new Date().toISOString(),
    base_url: BASE,
    files,
    notes,
  }, null, 1));
  console.log(`\n== deliver shots done: ${files.length} files ==`);
  console.log(`dir: ${OUT}`);
})().catch(e => { console.error('FATAL', e); process.exit(1); });
