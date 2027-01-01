// v105r2-matrix.mjs — v1.0.5 R2 responsive/state matrix baseline (Agent E,
// contract §10). Drives ONE instance through a set of display states and
// captures viewport × page × theme screenshots + in-page audit metrics
// (shared AUDIT_JS lib, identical to the round-1 matrix).
//
// States:
//   idle        engine online, no generation (baseline)
//   generating  real engine generation: background loop of POST
//               /v1/completions (max_tokens) keeps the engine decoding for
//               the whole subset
//   multi       3 concurrent generation loops (multi-slot decoding)
//   offline     engine.base_url -> dead port (PUT), subset, PUT back
//   bignumber   instance carries a large seeded DB (no engine manipulation)
//   missing     instance carries a fresh empty DB (first-run states)
//
// Usage:
//   node scripts/v105r2-matrix.mjs --base-url http://127.0.0.1:9198 `
//       --engine-url http://127.0.0.1:9091 --states idle,generating,multi,offline `
//       --out shots/v105r2-matrix --tag r2base
// ASCII output paths; screenshots + manifest.json land in --out.
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import fs from 'node:fs';
import { AUDIT_JS } from './v105r2-audit-lib.mjs';

const require = createRequire(fileURLToPath(new URL('../frontend/package.json', import.meta.url)));
const { chromium } = require('playwright');

const args = process.argv.slice(2);
const argOf = (name, dflt) => {
  const i = args.indexOf('--' + name);
  return i >= 0 && args[i + 1] && !args[i + 1].startsWith('--') ? args[i + 1] : dflt;
};
const BASE = argOf('base-url', 'http://127.0.0.1:9198').replace(/\/+$/, '');
const ENGINE = argOf('engine-url', 'http://127.0.0.1:9091').replace(/\/+$/, '');
const OUT = argOf('out', 'shots/v105r2-matrix');
const TAG = argOf('tag', 'r2base');
const STATES = argOf('states', 'idle,generating,multi,offline').split(',').map((s) => s.trim()).filter(Boolean);
const VIEWPORTS = argOf('viewports', '320x568,360x640,390x844,430x932,768x1024,1024x768,1280x720,1440x900,1920x1080')
  .split(',').map((s) => s.trim()).filter(Boolean).map((s) => {
    const [w, h] = s.split('x').map(Number);
    return { w, h, label: s };
  });
const PAGES = argOf('pages', 'overview,usage,system,settings').split(',').map((s) => s.trim()).filter(Boolean);
const THEMES = argOf('themes', 'light,dark').split(',').map((s) => s.trim()).filter(Boolean);
const SETTLE_MS = Number(argOf('settle-ms', 1200));

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
fs.mkdirSync(OUT, { recursive: true });

async function api(pathname, init) {
  const r = await fetch(BASE + pathname, init);
  const text = await r.text();
  let json = null;
  try { json = JSON.parse(text); } catch { /* non-json */ }
  if (!r.ok) throw new Error(`${init?.method || 'GET'} ${pathname} -> ${r.status} ${text.slice(0, 120)}`);
  return json;
}
const putJSON = (pathname, body) => api(pathname, {
  method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
});

async function engineMetrics() {
  try {
    const r = await fetch(ENGINE + '/metrics', { signal: AbortSignal.timeout(4000) });
    if (!r.ok) return null;
    return await r.json();
  } catch { return null; }
}

async function waitUntil(pred, timeoutMs, intervalMs = 300) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (await pred()) return true;
    await sleep(intervalMs);
  }
  return false;
}

// ---------------------------------------------------------------------------
// generation loops (real engine)
// ---------------------------------------------------------------------------
let genStop = false;
function startGenLoops(n, maxTokens) {
  genStop = false;
  const prompt = 'Count from 1 to 200 slowly. Write each number on its own line, then reflect briefly on the sequence.';
  for (let i = 0; i < n; i++) {
    (async () => {
      while (!genStop) {
        try {
          await fetch(ENGINE + '/v1/completions', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ prompt, max_tokens: maxTokens, stream: false, temperature: 0.7 }),
            signal: AbortSignal.timeout(180000),
          });
        } catch { /* engine busy/restart: loop keeps the state alive */ }
      }
    })();
  }
}
async function stopGenLoops() {
  genStop = true;
  await waitUntil(async () => {
    const m = await engineMetrics();
    return m && m.live && (m.live.state === 'completed' || m.live.state === 'idle') && !(m.live.running > 0);
  }, 90000, 1000);
}

// ---------------------------------------------------------------------------
// state appliers
// ---------------------------------------------------------------------------
async function applyState(state, ctx) {
  if (state === 'idle') {
    await waitUntil(async () => {
      const m = await engineMetrics();
      return m && m.live && m.live.state !== 'decoding';
    }, 30000);
    return;
  }
  if (state === 'generating') {
    startGenLoops(1, 800);
    const ok = await waitUntil(async () => {
      const m = await engineMetrics();
      return m && m.live && (m.live.state === 'decoding' || (m.live.running || 0) >= 1);
    }, 30000);
    if (!ok) console.log('WARN: generating state never observed decoding (continuing)');
    return;
  }
  if (state === 'multi') {
    startGenLoops(3, 600);
    const ok = await waitUntil(async () => {
      const m = await engineMetrics();
      return m && m.live && (m.live.running || 0) >= 2;
    }, 40000);
    if (!ok) console.log('WARN: multi state never observed running>=2 (continuing)');
    return;
  }
  if (state === 'offline') {
    const cur = await api('/api/v1/settings');
    ctx.origEngineUrl = cur?.settings?.engine?.base_url || 'http://127.0.0.1:9091';
    await putJSON('/api/v1/settings', { engine: { base_url: 'http://127.0.0.1:9' } });
    const ok = await waitUntil(async () => {
      const ov = await api('/api/v1/overview');
      return ov?.engine && ov.engine.online === false;
    }, 30000);
    if (!ok) console.log('WARN: offline state never observed (continuing)');
    return;
  }
  // bignumber / missing: instance-carried states, nothing to drive.
}

async function restoreState(state, ctx) {
  if (state === 'generating' || state === 'multi') await stopGenLoops();
  if (state === 'offline' && ctx.origEngineUrl) {
    await putJSON('/api/v1/settings', { engine: { base_url: ctx.origEngineUrl } });
    await waitUntil(async () => {
      const ov = await api('/api/v1/overview');
      return ov?.engine && ov.engine.online === true;
    }, 30000);
  }
}

// ---------------------------------------------------------------------------
// main
// ---------------------------------------------------------------------------
(async () => {
  const orig = await api('/api/v1/settings');
  const origTheme = orig?.settings?.appearance?.theme ?? 'light';
  console.log(`matrix: base=${BASE} engine=${ENGINE} states=${STATES.join(',')} viewports=${VIEWPORTS.length} pages=${PAGES.length} themes=${THEMES.join(',')}`);

  const browser = await chromium.launch({ headless: true });
  const context = await browser.newContext({ deviceScaleFactor: 1 });
  const page = await context.newPage();
  page.setDefaultTimeout(25000);

  const manifest = {
    generated_at: new Date().toISOString(),
    base: BASE, engine: ENGINE, tag: TAG,
    viewports: VIEWPORTS.map((v) => v.label),
    pages: PAGES, themes: THEMES, states: STATES,
    original_theme: origTheme,
    entries: [],
  };
  const ctx = {};
  let shotCount = 0;

  try {
    for (const state of STATES) {
      console.log(`== state ${state} ==`);
      await applyState(state, ctx);
      for (const theme of THEMES) {
        await putJSON('/api/v1/settings', { appearance: { theme } });
        await sleep(500);
        for (const vp of VIEWPORTS) {
          await page.setViewportSize({ width: vp.w, height: vp.h });
          for (const pg of PAGES) {
            try {
              await page.goto(`${BASE}/${pg}`, { waitUntil: 'load' });
              await page.waitForFunction(() => {
                const m = document.querySelector('main.content');
                return !!m && m.children.length > 0 && (document.body.innerText || '').length > 20;
              }, null, { timeout: 20000 }).catch(() => {});
              await page.evaluate(() => document.fonts.ready);
              await sleep(SETTLE_MS);
              const audit = await page.evaluate(AUDIT_JS);
              const name = `${TAG}-${vp.label}-${pg}-${theme}-${state}.png`;
              await page.screenshot({ path: path.join(OUT, name) });
              shotCount++;
              manifest.entries.push({ file: name, vp: vp.label, page: pg, theme, state, ...audit });
              const flag = audit.overflowX > 0 ? ` OVERFLOW+${audit.overflowX}` : '';
              console.log(`  ${name} ctl<28=${audit.controlCount} clipX=${audit.clippedXCount} wrap=${audit.wrappedGroups.length}${flag}`);
            } catch (e) {
              console.log(`  FAIL ${pg} @ ${vp.label} ${theme} ${state}: ${String((e && e.message) || e).slice(0, 120)}`);
              manifest.entries.push({ file: `(failed)`, vp: vp.label, page: pg, theme, state, error: String((e && e.message) || e).slice(0, 200) });
            }
          }
        }
      }
      await restoreState(state, ctx);
    }
  } finally {
    await putJSON('/api/v1/settings', { appearance: { theme: origTheme } }).catch(() => {});
    await browser.close().catch(() => {});
  }

  // summary
  const sum = {
    total: manifest.entries.length,
    overflow: manifest.entries.filter((e) => e.overflowX > 0).length,
    overflowEntries: manifest.entries.filter((e) => e.overflowX > 0).map((e) => `${e.vp}/${e.page}/${e.theme}/${e.state}: +${e.overflowX}`),
    wrapped: manifest.entries.filter((e) => (e.wrappedGroups || []).length > 0).length,
    wrappedEntries: manifest.entries.filter((e) => (e.wrappedGroups || []).length > 0).map((e) => `${e.vp}/${e.page}/${e.theme}/${e.state}: ${e.wrappedGroups.length} groups`),
    smallControls: manifest.entries.filter((e) => (e.controlCount || 0) > 0).length,
    clipped: manifest.entries.filter((e) => (e.clippedXCount || 0) > 0).length,
    errors: manifest.entries.filter((e) => e.error).length,
  };
  manifest.summary = sum;
  fs.writeFileSync(path.join(OUT, 'manifest.json'), JSON.stringify(manifest, null, 1));
  console.log(`\nmatrix done: ${shotCount} shots, errors=${sum.errors}, overflow=${sum.overflow}, wrapped=${sum.wrapped}, smallCtl=${sum.smallControls}, clipped=${sum.clipped}`);
  console.log('manifest: ' + path.join(OUT, 'manifest.json'));
})().catch((e) => {
  console.error('FATAL: ' + String((e && e.stack) || e));
  process.exit(2);
});