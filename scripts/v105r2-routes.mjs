// v105r2-routes.mjs — route-switch stability driver (Agent E, v1.0.5 R2 §3).
//
// Clicks the SPA nav (a.nav-item) N times round-robin across the four pages,
// verifying each switch lands (pathname + router-link-active + main.content
// rendered). Samples /api/v1/debug/runtime every --sample-every switches.
// Collects pageerrors / console errors / failed switches. Writes a JSON
// summary; the PS orchestrator owns process-level before/after snapshots.
//
// Usage:
//   node scripts/v105r2-routes.mjs --base-url http://127.0.0.1:9198 `
//       --switches 500 --sample-every 25 --out shots/v105r2-stability/routes500.json
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import fs from 'node:fs';

const require = createRequire(fileURLToPath(new URL('../frontend/package.json', import.meta.url)));
const { chromium } = require('playwright');

const args = process.argv.slice(2);
const argOf = (name, dflt) => {
  const i = args.indexOf('--' + name);
  return i >= 0 && args[i + 1] && !args[i + 1].startsWith('--') ? args[i + 1] : dflt;
};
const BASE = argOf('base-url', 'http://127.0.0.1:9198');
const SWITCHES = Number(argOf('switches', 500));
const SAMPLE_EVERY = Number(argOf('sample-every', 25));
const OUT = argOf('out', '');

const PAGES = ['/overview', '/usage', '/system', '/settings'];
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function runtimeSample() {
  try {
    const r = await fetch(BASE + '/api/v1/debug/runtime', { signal: AbortSignal.timeout(4000) });
    if (!r.ok) return null;
    const j = await r.json();
    return { goroutines: j.goroutines, heap_bytes: j.heap_alloc_bytes, ts: Date.now() };
  } catch {
    return null;
  }
}

const browser = await chromium.launch({ headless: true });
const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
const page = await context.newPage();
const pageErrors = [];
let consoleErrors = 0;
page.on('pageerror', (e) => pageErrors.push(String((e && e.message) || e).slice(0, 200)));
page.on('console', (m) => { if (m.type() === 'error') consoleErrors++; });

const summary = {
  base: BASE, switches: SWITCHES, sampleEvery: SAMPLE_EVERY,
  failures: 0, failSamples: [], pageErrors: [], consoleErrors: 0,
  runtimeSamples: [], start: null, end: null,
};

try {
  await page.goto(BASE + '/overview', { waitUntil: 'load' });
  await page.waitForFunction(() => {
    const m = document.querySelector('main.content');
    return !!m && m.children.length > 0;
  }, null, { timeout: 20000 });
  summary.start = await runtimeSample();

  const t0 = Date.now();
  for (let i = 1; i <= SWITCHES; i++) {
    const target = PAGES[i % PAGES.length];
    const link = page.locator(`a.nav-item[href="${target}"]`).first();
    let ok = true;
    let reason = '';
    try {
      await link.click({ timeout: 5000 });
      await page.waitForFunction((p) => {
        if (location.pathname !== p) return false;
        const active = document.querySelector(`a.nav-item[href="${p}"].router-link-active`);
        if (!active) return false;
        const m = document.querySelector('main.content');
        return !!m && m.children.length > 0 && (document.body.innerText || '').length > 20;
      }, target, { timeout: 8000 });
    } catch (e) {
      ok = false;
      reason = String((e && e.message) || e).split('\n')[0].slice(0, 140);
    }
    if (!ok) {
      summary.failures++;
      if (summary.failSamples.length < 12) summary.failSamples.push({ i, target, reason });
    }
    if (i % SAMPLE_EVERY === 0 || i === SWITCHES) {
      const s = await runtimeSample();
      if (s) summary.runtimeSamples.push({ i, ...s });
    }
    if (i % 100 === 0) console.log(`  routes ${i}/${SWITCHES} (${((Date.now() - t0) / 1000).toFixed(0)}s, failures=${summary.failures})`);
  }
  summary.end = await runtimeSample();
  summary.elapsedMs = Date.now() - t0;
} catch (e) {
  summary.fatal = String((e && e.stack) || e).split('\n').slice(0, 3).join(' | ');
} finally {
  summary.pageErrors = pageErrors;
  summary.consoleErrors = consoleErrors;
  await browser.close().catch(() => {});
}

summary.pass = !summary.fatal && summary.failures === 0 && pageErrors.length === 0;
if (OUT) {
  fs.mkdirSync(path.dirname(path.resolve(OUT)), { recursive: true });
  fs.writeFileSync(path.resolve(OUT), JSON.stringify(summary, null, 1));
  console.log('written: ' + OUT);
}
console.log(`routes: switches=${SWITCHES} failures=${summary.failures} pageErrors=${pageErrors.length} consoleErrors=${consoleErrors} ${summary.pass ? 'PASS' : 'FAIL'}`);
process.exit(summary.pass ? 0 : 1);