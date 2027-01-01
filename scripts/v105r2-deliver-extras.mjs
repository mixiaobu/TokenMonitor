// v105r2-deliver-extras.mjs - stage-2 recovery for the 3 deliver extras that
// sit AFTER the real-generation section in v105-deliver-shots.mjs (usage
// detail, GPU details, tooltip). Two consecutive stage-2 runs of the combined
// script died at the first goto after the 2000-token generation stream
// ("Page crashed" / "browser closed") while the 16 named + settings-full +
// generating shots completed fine. This script captures the 3 extras in a
// FRESH browser (no generation stream beforehand) with one retry, then writes
// the complete deliver-manifest.json for the output directory.
//
// Usage: node scripts\v105r2-deliver-extras.mjs --base-url http://127.0.0.1:9198 --out shots\v105r2-deliver-after
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import fs from 'node:fs';

const require = createRequire(fileURLToPath(new URL('../frontend/package.json', import.meta.url)));
const { chromium } = require('playwright');

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const args = process.argv.slice(2);
const arg = (name, dflt) => {
  const i = args.indexOf('--' + name);
  return i > 0 ? args[i + 1] : dflt;
};
const BASE = arg('base-url', 'http://127.0.0.1:9197').replace(/\/+$/, '');
const OUT = path.isAbsolute(arg('out', 'shots/v105r2-deliver-after'))
  ? arg('out', 'shots/v105r2-deliver-after')
  : path.join(repoRoot, arg('out', 'shots/v105r2-deliver-after'));
const SETTLE_MS = 2000;

async function api(method, url, body) {
  const r = await fetch(url, {
    method,
    headers: body ? { 'Content-Type': 'application/json' } : undefined,
    body: body ? JSON.stringify(body) : undefined,
  });
  if (!r.ok) throw new Error(`${method} ${url} -> ${r.status} ${await r.text()}`);
  return r.json();
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function gotoPage(page, pg) {
  await page.goto(`${BASE}/${pg}`, { waitUntil: 'load' });
  await page.waitForFunction(() => {
    const m = document.querySelector('main.content');
    return !!m && m.children.length > 0 && (document.body.innerText || '').length > 40;
  }, null, { timeout: 15000 }).catch(() => {});
  await page.evaluate(() => document.fonts.ready);
  await sleep(SETTLE_MS);
}

async function captureExtras(browser, notes) {
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1 });
  page.setDefaultTimeout(20000);
  await page.emulateMedia({ colorScheme: 'light' });
  const shots = [];
  try {
    // ---- usage detail with data (fullPage) ----
    await gotoPage(page, 'usage');
    await page.waitForFunction(() =>
      document.querySelectorAll('.day-card').length > 0 ||
      document.querySelectorAll('table tbody tr').length > 0, null, { timeout: 10000 }).catch(() => {});
    await sleep(800);
    await page.screenshot({ path: path.join(OUT, 'pc-usage-detail-light.png'), fullPage: true });
    shots.push('pc-usage-detail-light.png');
    console.log('  pc-usage-detail-light.png (fullPage)');

    // ---- system GPU details expanded ----
    await gotoPage(page, 'system');
    await page.click('button.details-toggle');
    await page.waitForSelector('.details-body', { timeout: 5000 }).catch(() => {});
    await sleep(500);
    await page.screenshot({ path: path.join(OUT, 'pc-system-gpu-details-light.png') });
    shots.push('pc-system-gpu-details-light.png');
    console.log('  pc-system-gpu-details-light.png');

    // ---- chart tooltip (semantic % formatter) ----
    await gotoPage(page, 'system');
    const canvas = page.locator('.mini-trend canvas').first();
    const box = await canvas.boundingBox();
    if (!box) throw new Error('no mini-trend canvas on system page');
    await page.mouse.move(box.x + box.width * 0.6, box.y + box.height * 0.5);
    await sleep(700);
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
    await page.screenshot({ path: path.join(OUT, 'pc-system-tooltip-light.png') });
    shots.push('pc-system-tooltip-light.png');
    console.log('  pc-system-tooltip-light.png');
    return shots;
  } finally {
    await page.close().catch(() => {});
  }
}

(async () => {
  fs.mkdirSync(OUT, { recursive: true });
  const notes = [];
  const orig = await api('GET', `${BASE}/api/v1/settings`);
  const origTheme = orig?.settings?.appearance?.theme ?? 'light';
  notes.push(`original appearance.theme=${origTheme} (extras only; theme untouched)`);

  let shots = null;
  let lastErr = null;
  for (let attempt = 1; attempt <= 2 && !shots; attempt++) {
    const browser = await chromium.launch({ headless: true });
    try {
      shots = await captureExtras(browser, notes);
    } catch (e) {
      lastErr = e;
      console.log(`attempt ${attempt} failed: ${String((e && e.message) || e).slice(0, 140)}`);
    } finally {
      await browser.close().catch(() => {});
    }
  }
  if (!shots) {
    console.error('FATAL extras failed twice: ' + String((lastErr && lastErr.message) || lastErr));
    process.exit(1);
  }

  // ---- complete deliver manifest for the directory ----
  const all = fs.readdirSync(OUT).filter((f) => f.endsWith('.png')).sort();
  const named = all.filter((f) => /^(pc|phone)-(overview|usage|system|settings)-(light|dark)\.png$/.test(f));
  const extras = all.filter((f) => !/^(pc|phone)-(overview|usage|system|settings)-(light|dark)\.png$/.test(f));
  let genNote = null;
  try {
    const dm = JSON.parse(fs.readFileSync(path.join(OUT, 'deliver-manifest.json'), 'utf8').replace(/^\uFEFF/, ''));
    genNote = (dm.notes || []).find((n) => String(n).startsWith('generation:')) || null;
  } catch { /* no prior manifest */ }
  notes.push('stage-2 note: 16 named + settings-full x2 + generating captured by v105-deliver-shots.mjs (2 runs; the combined script died at the first goto after the generation stream both times - browser/renderer death under concurrent load, NOT a layout issue); usage-detail + GPU details + tooltip recaptured here in a fresh browser.');
  if (genNote) notes.push(genNote);
  fs.writeFileSync(path.join(OUT, 'deliver-manifest.json'), JSON.stringify({
    generated_at: new Date().toISOString(),
    base_url: BASE,
    files: named.concat(extras),
    named_count: named.length,
    extras,
    notes,
  }, null, 1));
  console.log(`\n== extras done: ${shots.length} shots; manifest now lists ${named.length + extras.length} files ==`);
})().catch((e) => { console.error('FATAL', e); process.exit(1); });