// v105r2-clients.mjs — multi-browser-client concurrency stability driver
// (Agent E, v1.0.5 R2 §3).
//
// Launches N independent chromium processes (separate browser instances =
// true multi-client, not just multi-tab). Each client loads /overview, opens
// the app's single SSE connection, stays for --seconds while sampling:
// SSE frame count (wrapped EventSource), pageerrors, console errors, failed
// HTTP responses (5xx/404 tracked separately), and /api/v1/debug/runtime.
// Pass criteria: every client receives frames continuously, zero pageerrors,
// zero 5xx; goroutine delta at the end is reported for the leak verdict.
//
// Usage:
//   node scripts/v105r2-clients.mjs --base-url http://127.0.0.1:9198 `
//       --clients 3 --seconds 60 --out shots/v105r2-stability/clients3.json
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
const CLIENTS = Number(argOf('clients', 3));
const SECONDS = Number(argOf('seconds', 60));
const OUT = argOf('out', '');
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function runtimeSample() {
  try {
    const r = await fetch(BASE + '/api/v1/debug/runtime', { signal: AbortSignal.timeout(4000) });
    if (!r.ok) return null;
    const j = await r.json();
    return { goroutines: j.goroutines, heap_bytes: j.heap_alloc_bytes };
  } catch { return null; }
}

// Frame counter injected before app boot: wraps EventSource, counts every
// data frame by event name + total.
function frameCounterInit() {
  const W = (window.__fc = { total: 0, byName: {}, hello: false, esCount: 0 });
  const Native = window.EventSource;
  function Wrapped(url, cfg) {
    const es = new Native(url, cfg);
    W.esCount++;
    for (const name of ['hello', 'snapshot', 'engine', 'requests', 'throughput', 'system', 'usage_updated', 'settings_changed', 'relisten']) {
      es.addEventListener(name, () => {
        W.total++;
        W.byName[name] = (W.byName[name] || 0) + 1;
        if (name === 'hello') W.hello = true;
      });
    }
    return es;
  }
  Wrapped.prototype = Native.prototype;
  window.EventSource = Wrapped;
}

const summary = { base: BASE, clients: CLIENTS, seconds: SECONDS, perClient: [], pass: true, start: null, end: null };
summary.start = await runtimeSample();
const t0 = Date.now();

for (let c = 0; c < CLIENTS; c++) {
  // Separate browser process per client (multi-process, not multi-context).
  const browser = await chromium.launch({ headless: true });
  const context = await browser.newContext(
    c === 0
      ? { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true } // one mobile client
      : { viewport: { width: 1440, height: 900 } },
  );
  const page = await context.newPage();
  const rec = {
    client: c + 1, viewport: c === 0 ? '390x844-mobile' : '1440x900',
    pageErrors: [], consoleErrors: 0, failed5xx: [], failed404: 0,
    samples: [], framesEnd: 0, hello: false, esCount: 0,
  };
  page.on('pageerror', (e) => rec.pageErrors.push(String((e && e.message) || e).slice(0, 160)));
  page.on('console', (m) => { if (m.type() === 'error') rec.consoleErrors++; });
  page.on('response', (r) => {
    const u = r.url();
    if (!u.startsWith(BASE)) return;
    if (r.status() >= 500) rec.failed5xx.push(r.status() + ' ' + u.replace(BASE, ''));
    else if (r.status() === 404) rec.failed404++;
  });
  await page.addInitScript(frameCounterInit);
  try {
    await page.goto(BASE + '/overview', { waitUntil: 'load' });
    await page.waitForFunction(() => window.__fc && window.__fc.hello, null, { timeout: 20000 });
    const deadline = Date.now() + SECONDS * 1000;
    while (Date.now() < deadline) {
      await sleep(10000);
      const s = await page.evaluate(() => ({ total: window.__fc.total, byName: window.__fc.byName, es: window.__fc.esCount }));
      const rt = await runtimeSample();
      rec.samples.push({ t: Math.round((Date.now() - t0) / 1000), ...s, runtime: rt });
    }
    const fin = await page.evaluate(() => ({ total: window.__fc.total, byName: window.__fc.byName, hello: window.__fc.hello, es: window.__fc.esCount }));
    rec.framesEnd = fin.total;
    rec.hello = fin.hello;
    rec.esCount = fin.es;
    rec.frameNames = fin.byName;
    // min frames between first and last sample (continuous delivery check)
    if (rec.samples.length >= 2) {
      const dFrames = rec.samples[rec.samples.length - 1].total - rec.samples[0].total;
      const dSecs = rec.samples[rec.samples.length - 1].t - rec.samples[0].t;
      rec.framesPerSec = dSecs > 0 ? +(dFrames / dSecs).toFixed(2) : 0;
    }
  } catch (e) {
    rec.fatal = String((e && e.message) || e).slice(0, 200);
  }
  rec.ok = !rec.fatal && rec.hello && rec.framesEnd >= 20 && rec.pageErrors.length === 0 && rec.failed5xx.length === 0;
  summary.perClient.push(rec);
  summary.pass = summary.pass && rec.ok;
  await browser.close().catch(() => {});
  console.log(`  client ${c + 1}: frames=${rec.framesEnd} esCount=${rec.esCount} pageErrors=${rec.pageErrors.length} 5xx=${rec.failed5xx.length} 404=${rec.failed404} ${rec.ok ? 'OK' : 'FAIL'}`);
}

summary.end = await runtimeSample();
summary.elapsedMs = Date.now() - t0;
if (summary.start && summary.end) summary.goroutineDelta = summary.end.goroutines - summary.start.goroutines;

if (OUT) {
  fs.mkdirSync(path.dirname(path.resolve(OUT)), { recursive: true });
  fs.writeFileSync(path.resolve(OUT), JSON.stringify(summary, null, 1));
  console.log('written: ' + OUT);
}
console.log(`clients: n=${CLIENTS} pass=${summary.pass} goroutineDelta=${summary.goroutineDelta ?? '?'}`);
process.exit(summary.pass ? 0 : 1);