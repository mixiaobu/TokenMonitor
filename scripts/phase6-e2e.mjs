#!/usr/bin/env node
/**
 * phase6-e2e.mjs — TokenMonitor Phase-6 independent acceptance harness.
 *
 * RE-RUNNABLE by the lead on the release build with NO edits:
 *   node scripts/phase6-e2e.mjs [--base-url http://127.0.0.1:9191] [--alt-port 9293]
 *       [--lan-ip 192.168.102.5] [--no-browser] [--headed] [--keep-browser]
 *       [--cycles 10] [--evidence-dir docs/evidence]
 *
 * Covers (per phase-6 acceptance spec):
 *   S1  health + settings baseline (READ first; everything restores at the end)
 *   S2  SSE baseline: real URL, headers, hello/snapshot, event cadence, last-update
 *   S3  SSE unexpected disconnect (raw socket RST) + recovery (+ sse_clients delta)
 *   S4  listen-port switch: 409 = REAL bind failure (contract R2 §9). Two holder
 *       classes, two strict outcomes: 1a reuse holder (Node SO_REUSEADDR) -> Go bind
 *       succeeds -> 200 + hot note; 1b exclusive holder (.NET SO_EXCLUSIVEADDRUSE)
 *       -> 409 port_in_use + rollback. Then hot re-listen, relisten frame,
 *       new/old origin reachability, SSE on new port.
 *   S5  bind-address switch: 0.0.0.0 <-> 127.0.0.1, LAN-IP reachability follows
 *   S6  LAN access off -> on (display-level: lan_urls/recommended; TCP stays up)
 *   S7  Basalt offline/recovery — SIMULATED via engine.base_url -> dead port
 *   S8  high-frequency collector start/stop (rapid demo_mode toggles) + leak heuristics
 *   S9  browser @ 127.0.0.1 origin: SSE probe (URL/readyState/counts/last-update),
 *       4 pages render, screenshots
 *   S10 browser @ localhost + LAN-IP origins: same probes (host-address divergence)
 *   S11 browser @ mobile viewport 390x844 (SIMULATED — no real phone): 4 pages,
 *       overflow check, SSE
 *   S12 browser SSE unexpected disconnect: CDP Fetch.failRequest x2 -> backoff -> recover
 *   S13 browser SSE relisten redial across a port switch (both directions)
 *   S14 Wails native window: process + self-established SSE connections (INFO; deep
 *       window checks are MANUAL — see report)
 *   S15 restore original settings + verify
 *
 * Honesty: every row is marked REAL / SIMULATED / UNVERIFIABLE. A bare "online"
 * badge is never used as SSE evidence — the EventSource probe records the
 * constructed URL, readyState transitions, per-event-type counts and timestamps.
 *
 * Exit code: 0 = no FAIL rows, 1 = at least one FAIL. PARTIAL/SKIP do not fail.
 */

import http from 'node:http';
import net from 'node:net';
import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import { spawn, execSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(__dirname, '..');

// ---------------------------------------------------------------------------
// args
// ---------------------------------------------------------------------------
const argv = process.argv.slice(2);
function arg(name, dflt) {
  const i = argv.indexOf('--' + name);
  if (i !== -1 && argv[i + 1] && !argv[i + 1].startsWith('--')) return argv[i + 1];
  return dflt;
}
const hasFlag = (name) => argv.includes('--' + name);

const args = {
  baseUrl: arg('base-url', 'http://127.0.0.1:9191').replace(/\/+$/, ''),
  altPort: parseInt(arg('alt-port', '9293'), 10),
  lanIp: arg('lan-ip', ''),
  noBrowser: hasFlag('no-browser'),
  headed: hasFlag('headed'),
  keepBrowser: hasFlag('keep-browser'),
  cycles: parseInt(arg('cycles', '10'), 10),
  evidenceDir: arg('evidence-dir', 'docs/evidence'),
  browser: arg('browser', ''),
};

const TS = new Date().toISOString().replace(/[-:]/g, '').replace(/T/, '-').slice(0, 15); // YYYYMMDD-HHmmss
const EVIDENCE_DIR = path.isAbsolute(args.evidenceDir) ? args.evidenceDir : path.join(ROOT, args.evidenceDir);
fs.mkdirSync(EVIDENCE_DIR, { recursive: true });

// ---------------------------------------------------------------------------
// state
// ---------------------------------------------------------------------------
const results = []; // { id, name, result, mode, detail, data, ms }
let baseline = null; // original settings (S1)
let currentPort = null; // tracked live port (control plane follows it)
let effectiveAltPort = null; // R3: S4's resolved alt port (dynamic), reused by S13
let currentBase = args.baseUrl; // data-plane origin under test
let debugAvail = false;
let lanIp = args.lanIp;
let healthVersion = '?';
const screenshots = []; // { file, label }
const findings = []; // bug/finding notes
const manual = []; // things the lead must verify manually

function controlBase() { return `http://127.0.0.1:${currentPort}`; }
function originOf(u) { const x = new URL(u); return `${x.protocol}//${x.hostname.includes(':') ? '[' + x.hostname + ']' : x.hostname}:${x.port}`; }

// ---------------------------------------------------------------------------
// utilities
// ---------------------------------------------------------------------------
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const iso = (ms) => new Date(ms).toISOString();
const nowMs = () => Date.now();

async function httpJSON(method, url, body, timeoutMs = 8000) {
  const ctrl = new AbortController();
  const t = setTimeout(() => ctrl.abort(), timeoutMs);
  try {
    const res = await fetch(url, {
      method,
      signal: ctrl.signal,
      headers: body !== undefined ? { 'Content-Type': 'application/json' } : undefined,
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
    const text = await res.text();
    let json = null;
    try { json = JSON.parse(text); } catch { /* non-JSON */ }
    return { status: res.status, ok: res.ok, headers: Object.fromEntries(res.headers.entries()), json, text };
  } finally { clearTimeout(t); }
}

/** TCP reachability probe. Resolves true/false (never throws). */
function tcpReachable(host, port, timeoutMs = 2500) {
  return new Promise((resolve) => {
    const s = net.connect({ host, port });
    const done = (v) => { s.destroy(); resolve(v); };
    s.setTimeout(timeoutMs);
    s.once('connect', () => done(true));
    s.once('timeout', () => done(false));
    s.once('error', () => done(false));
  });
}

// ---------------------------------------------------------------------------
// R3 (contract §5) port-holder utilities: dynamic ports, ready sync, release
// ---------------------------------------------------------------------------

/** OS-assigned free port (bind 0), excluding reserved ports and live ports. */
async function findFreePort(reserved = []) {
  for (let attempt = 0; attempt < 10; attempt++) {
    const p = await new Promise((res, rej) => {
      const s = net.createServer();
      s.once('error', rej);
      s.listen(0, '127.0.0.1', () => { const n = s.address().port; s.close(() => res(n)); });
    });
    if (!reserved.includes(p) && p !== currentPort && p !== baseline?.network?.port) return p;
  }
  throw new Error('findFreePort: no free port after 10 attempts');
}

/** Wait until the port has NO listener (holder released). true = freed. */
async function waitForPortFree(port, timeoutMs = 8000) {
  const deadline = nowMs() + timeoutMs;
  while (nowMs() < deadline) {
    if (!(await tcpReachable('127.0.0.1', port, 1000))) return true;
    await sleep(300);
  }
  return false;
}

/**
 * .NET exclusive-holder ready sync (R3): bind confirmation = first successful
 * connect, then `settle` consecutive successes before the holder is trusted;
 * a dead holder process (early exit) fails fast. Replaces fixed sleeps — no
 * blind waiting, no blind retries.
 */
async function waitForDotNetHolder(proc, port, { timeoutMs = 30000, settle = 2 } = {}) {
  const deadline = nowMs() + timeoutMs;
  let consecutive = 0;
  let firstOk = false;
  while (nowMs() < deadline) {
    if (proc && proc.exitCode !== null) return false;
    const ok = await tcpReachable('127.0.0.1', port, 1000);
    if (ok) {
      if (!firstOk) { firstOk = true; consecutive = 1; }
      else consecutive++;
      if (consecutive >= settle + 1) return true;
    } else {
      consecutive = 0;
    }
    await sleep(250);
  }
  return false;
}

// ---------------------------------------------------------------------------
// settings PUTs that survive a cut response connection (relisten quirk)
// ---------------------------------------------------------------------------
// CURRENT-BUILD BUG (observed 2026-12-30): a settings PUT that triggers a
// re-listen (port / bind_address change) can have its HTTP response connection
// cut mid-write — the old listener is shut down before the response flushes —
// so the client sees ECONNRESET / "fetch failed" even though the change WAS
// applied server-side. The release build may fix this, so we tolerate BOTH:
// if a response arrives we use it; if it is cut we resync the live port by
// health-polling. Every settings PUT in this harness goes through putSettings.
let cutFindingRecorded = false;

async function tryHealth(port, timeoutMs = 2000) {
  if (!Number.isInteger(port) || port <= 0) return false;
  try {
    const r = await httpJSON('GET', `http://127.0.0.1:${port}/api/v1/health`, undefined, timeoutMs);
    return r.status === 200;
  } catch { return false; }
}

/** Re-sync currentPort by health-polling candidate ports. Returns live port or null.
 *
 *  When explicit `candidates` are given (the caller expects the app to be on one of
 *  them after the settings PUT), phase 1 waits for a CANDIDATE to come up and will
 *  NOT settle for a stale non-candidate port. This matters for hot re-listen: the app
 *  sends the PUT response before the OLD listener closes, so for ~0.5s both the old
 *  port (still draining) and the not-yet-bound new port coexist. The old code returned
 *  the first live port with currentPort polled FIRST, so it latched the dying old port
 *  and pinned currentPort there — cascading "app unreachable" failures into every later
 *  scenario. Phase 2 (any live port) only runs when there are no candidates, or none
 *  came up within the grace window (e.g. a 409 port_in_use where the app never moved). */
async function resyncPort(candidates = [], timeoutMs = 6000) {
  const list = [];
  const push = (p) => { const n = parseInt(p, 10); if (Number.isInteger(n) && n > 0 && !list.includes(n)) list.push(n); };
  for (const c of candidates) push(c);
  push(currentPort);
  push(args.baseUrl.match(/:(\d+)/)?.[1]);
  push(baseline?.network?.port);
  const candSet = new Set();
  for (const c of candidates) { const n = parseInt(c, 10); if (Number.isInteger(n) && n > 0) candSet.add(n); }
  const t0 = nowMs();
  // Phase 1: wait for an explicit candidate to come up (grace window for re-listen).
  const phase1Ms = candSet.size ? Math.min(timeoutMs, 3000) : 0;
  while (candSet.size && nowMs() - t0 < phase1Ms) {
    for (const p of list) {
      if (candSet.has(p) && (await tryHealth(p))) {
        if (p !== currentPort) currentPort = p;
        return p;
      }
    }
    await sleep(200);
  }
  // Phase 2: no candidates, or none came up (PUT may not have moved the app) → any live port.
  while (nowMs() - t0 < timeoutMs) {
    for (const p of list) {
      if (await tryHealth(p)) {
        if (p !== currentPort) currentPort = p;
        return p;
      }
    }
    await sleep(250);
  }
  return null;
}

/**
 * PUT /api/v1/settings tolerating a cut response connection.
 * Returns { cut, status, ok, json, text, port, settings }:
 *   port     — port the app answered on AFTER the change (resynced), null if unreachable
 *   settings — fresh settings object read back from the live port (may be null)
 */
async function putSettings(body, candidates = []) {
  let r = null;
  let cut = false;
  try {
    r = await httpJSON('PUT', controlBase() + '/api/v1/settings', body);
  } catch { cut = true; }
  const port = await resyncPort(candidates);
  let settings = null;
  if (port) {
    try {
      const s = await httpJSON('GET', controlBase() + '/api/v1/settings', undefined, 5000);
      settings = s.json?.settings || null;
    } catch { /* leave null */ }
  }
  if (cut && !cutFindingRecorded) {
    cutFindingRecorded = true;
    findings.push('Settings PUTs that trigger a re-listen (port/bind_address change) can cut the response connection: client sees "fetch failed"/ECONNRESET although the change applied (old listener shut down before the response flushed). Frontend may show a spurious error toast on such changes. Repro: keep a REST client connection open, PUT {"network":{"port":<free-port>}}, observe the PUT response never completes.');
  }
  return { cut, status: r ? r.status : null, ok: r ? r.ok : false, json: r ? r.json : null, text: r ? r.text : null, port, settings };
}

/** Raw SSE client over http. Returns { state, done, destroy }. */
function rawSSE(origin) {
  const state = {
    status: 0, headers: null, error: null,
    frames: [], types: {}, pings: 0,
    hello: null, snapshot: null, relistens: [],
    firstEvent: null, lastEvent: null, lastFrame: null,
  };
  let buffer = '';
  let settled = false;
  const req = http.get(new URL('/api/v1/events', origin), { headers: { Accept: 'text/event-stream' } }, (res) => {
    state.status = res.statusCode;
    state.headers = Object.fromEntries(
      Object.entries(res.headers).filter(([k]) => ['content-type', 'cache-control', 'x-accel-buffering', 'access-control-allow-origin', 'connection'].includes(k))
    );
    res.setEncoding('utf8');
    res.on('data', (chunk) => {
      buffer += chunk;
      let idx;
      while ((idx = buffer.indexOf('\n\n')) !== -1) {
        const raw = buffer.slice(0, idx);
        buffer = buffer.slice(idx + 2);
        if (!raw.trim()) continue;
        if (raw.startsWith(':')) { state.pings++; continue; } // heartbeat comment
        let ev = 'message';
        const dataLines = [];
        for (const line of raw.split('\n')) {
          if (line.startsWith('event:')) ev = line.slice(6).trim();
          else if (line.startsWith('data:')) dataLines.push(line.slice(5).trim());
        }
        const dataStr = dataLines.join('\n');
        const f = {
          type: ev,
          data: dataStr.length > 240 ? dataStr.slice(0, 240) + '…' : dataStr,
          t: nowMs(),
        };
        state.frames.push(f);
        state.types[ev] = (state.types[ev] || 0) + 1;
        state.lastFrame = f;
        if (state.firstEvent == null) state.firstEvent = f.t;
        state.lastEvent = f.t;
        if (ev === 'hello' && !state.hello) state.hello = f;
        if (ev === 'snapshot' && !state.snapshot) state.snapshot = f;
        if (ev === 'relisten') state.relistens.push(f);
      }
    });
  });
  req.on('error', (e) => { state.error = String(e && e.message || e); });
  const done = new Promise((resolve) => {
    const fin = () => { if (!settled) { settled = true; resolve(state); } };
    req.on('close', fin);
    req.on('error', fin);
    setTimeout(fin, 10 * 60 * 1000); // safety
  });
  return { state, done, destroy: () => req.destroy() };
}

/** Wait until cond(state) is true or timeout. Returns boolean. */
async function waitUntil(fn, timeoutMs, pollMs = 200) {
  const t0 = nowMs();
  while (nowMs() - t0 < timeoutMs) {
    if (fn()) return true;
    await sleep(pollMs);
  }
  return fn();
}

async function debugStats() {
  if (!debugAvail) return null;
  try {
    const r = await httpJSON('GET', controlBase() + '/api/v1/debug/stats', undefined, 3000);
    return r.ok ? r.json : null;
  } catch { return null; }
}

function sseSummary(st) {
  const total = Object.values(st.types).reduce((a, b) => a + b, 0);
  return {
    url: st._url || '(raw)',
    status: st.status,
    hello: !!st.hello,
    snapshot: !!st.snapshot,
    types: st.types,
    totalEvents: total,
    pings: st.pings,
    firstEvent: st.firstEvent ? iso(st.firstEvent) : null,
    lastEvent: st.lastEvent ? iso(st.lastEvent) : null,
    lastEventAgeMs: st.lastEvent ? nowMs() - st.lastEvent : null,
    relistens: st.relistens.map((f) => f.data),
    error: st.error,
    headers: st.headers,
  };
}

// ---------------------------------------------------------------------------
// result recording
// ---------------------------------------------------------------------------
let currentSteps = null; // scenarios push progress here; run() preserves it on exception
async function run(id, name, mode, fn) {
  const t0 = nowMs();
  currentSteps = null;
  const row = { id, name, mode, result: 'FAIL', detail: '', data: {} };
  try {
    const out = await fn();
    row.result = (out && out.result) || 'FAIL';
    row.detail = (out && out.detail) || '';
    row.data = (out && out.data) || {};
  } catch (e) {
    row.result = 'FAIL';
    const partial = currentSteps && currentSteps.length ? ' | reached: ' + currentSteps.join(' -> ') : '';
    row.detail = 'EXCEPTION: ' + (e && e.message ? e.message : String(e)) + partial;
  }
  row.ms = nowMs() - t0;
  results.push(row);
  const tag = row.result.padEnd(7);
  console.log(`[${tag}] ${id} ${name} (${row.ms}ms) :: ${String(row.detail).replace(/\s+/g, ' ').slice(0, 200)}`);
  return row;
}

function noteFinding(text) { findings.push(text); console.log('  FINDING: ' + text); }
function noteManual(text) { manual.push(text); }

// ---------------------------------------------------------------------------
// CDP client (minimal, over undici WebSocket)
// ---------------------------------------------------------------------------
class CDP {
  constructor(ws) {
    this.ws = ws;
    this.nextId = 1;
    this.pending = new Map();
    this.handlers = [];
    ws.addEventListener('message', (ev) => {
      let m;
      try { m = JSON.parse(typeof ev.data === 'string' ? ev.data : ev.data.toString()); } catch { return; }
      if (m.id !== undefined && this.pending.has(m.id)) {
        const { res, rej } = this.pending.get(m.id);
        this.pending.delete(m.id);
        if (m.error) rej(new Error(`${m.error.message} (${m.error.code ?? ''})`));
        else res(m.result);
      } else if (m.method) {
        for (const h of this.handlers) { try { h(m); } catch { /* ignore */ } }
      }
    });
  }
  send(method, params = {}, timeoutMs = 20000) {
    return new Promise((res, rej) => {
      const id = this.nextId++;
      this.pending.set(id, { res, rej });
      this.ws.send(JSON.stringify({ id, method, params }));
      setTimeout(() => { if (this.pending.has(id)) { this.pending.delete(id); rej(new Error(`CDP timeout: ${method}`)); } }, timeoutMs);
    });
  }
  onEvent(fn) { this.handlers.push(fn); }
  close() { try { this.ws.close(); } catch { /* ignore */ } }
}

async function wsConnect(url) {
  const ws = new WebSocket(url);
  await new Promise((res, rej) => {
    const t = setTimeout(() => rej(new Error('ws connect timeout')), 8000);
    ws.addEventListener('open', () => { clearTimeout(t); res(); }, { once: true });
    ws.addEventListener('error', (e) => { clearTimeout(t); rej(new Error('ws error: ' + (e.message || ''))); }, { once: true });
  });
  return ws;
}

// ---------------------------------------------------------------------------
// browser launch
// ---------------------------------------------------------------------------
function firstExisting(paths) {
  for (const p of paths) { try { if (fs.existsSync(p)) return p; } catch { /* ignore */ } }
  return null;
}

async function launchBrowser() {
  const exe = args.browser || firstExisting([
    'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe',
    'C:\\Program Files (x86)\\Google\\Chrome\\Application\\chrome.exe',
    '%LOCALAPPDATA%\\Google\\Chrome\\Application\\chrome.exe',
    'C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe',
    'C:\\Program Files\\Microsoft\\Edge\\Application\\msedge.exe',
  ]);
  if (!exe) throw new Error('no Chrome/Edge executable found (pass --browser <path>)');
  const resolved = exe.replace(/^%LOCALAPPDATA%$/, process.env.LOCALAPPDATA || os.homedir() + '\\AppData\\Local');
  const ud = fs.mkdtempSync(path.join(os.tmpdir(), 'tm-e2e-'));
  const browserArgs = [
    ...(args.headed ? [] : ['--headless=new']),
    '--remote-debugging-port=0',
    `--user-data-dir=${ud}`,
    '--no-first-run', '--no-default-browser-check',
    '--disable-gpu', '--disable-features=TranslateUI',
    '--window-size=1280,900',
    'about:blank',
  ];
  const proc = spawn(resolved, browserArgs, { stdio: 'ignore', detached: false, windowsHide: !!args.headed });
  // wait for DevToolsActivePort
  const portFile = path.join(ud, 'DevToolsActivePort');
  let devtoolsPort = null;
  for (let i = 0; i < 120; i++) {
    if (fs.existsSync(portFile)) {
      const txt = fs.readFileSync(portFile, 'utf8').trim();
      const p = parseInt(txt.split('\n')[0], 10);
      if (p > 0) { devtoolsPort = p; break; }
    }
    await sleep(100);
  }
  if (!devtoolsPort) { try { proc.kill(); } catch { /* ignore */ } throw new Error('browser did not write DevToolsActivePort'); }
  // find the about:blank page target
  let pageTarget = null;
  for (let i = 0; i < 50 && !pageTarget; i++) {
    try {
      const list = await (await fetch(`http://127.0.0.1:${devtoolsPort}/json/list`)).json();
      pageTarget = list.find((t) => t.type === 'page');
    } catch { /* retry */ }
    if (!pageTarget) await sleep(100);
  }
  if (!pageTarget) { try { proc.kill(); } catch { /* ignore */ } throw new Error('no page target found'); }
  const ws = await wsConnect(pageTarget.webSocketDebuggerUrl);
  const cdp = new CDP(ws);
  return { proc, cdp, ud };
}

// ---------------------------------------------------------------------------
// EventSource probe (injected before page scripts, every document)
// ---------------------------------------------------------------------------
const PROBE_SCRIPT = `
window.__E2E_SSE__ = { records: [], consoleErrors: [] };
(function () {
  try {
    var qs = new URLSearchParams(location.search);
    window.__E2E_SSE_FAIL__ = parseInt(qs.get('e2e_fail') || '0', 10) || 0;
  } catch (e) { window.__E2E_SSE_FAIL__ = 0; }
  var TYPES = ['hello','snapshot','engine','system','throughput','requests','settings_changed','relisten'];
  var Native = window.EventSource;
  function ProbeES(url, cfg) {
    var es = new Native(url, cfg);
    var rec = { url: String(url), created: Date.now(), readyState: es.readyState,
                opened: false, openAt: null, firstEvent: null, lastEvent: null,
                errors: 0, closed: false, counts: {} };
    window.__E2E_SSE__.records.push(rec);
    es.addEventListener('open', function () { rec.readyState = es.readyState; rec.opened = true; rec.openAt = Date.now(); });
    es.addEventListener('error', function () { rec.errors++; rec.readyState = es.readyState; });
    for (var i = 0; i < TYPES.length; i++) {
      (function (t) {
        es.addEventListener(t, function () {
          rec.counts[t] = (rec.counts[t] || 0) + 1;
          rec.lastEvent = Date.now();
          if (rec.firstEvent == null) rec.firstEvent = Date.now();
        });
      })(TYPES[i]);
    }
    var origClose = es.close.bind(es);
    es.close = function () { rec.closed = true; origClose(); };
    es.__rec = rec;
    return es;
  }
  ProbeES.prototype = Native.prototype;
  ProbeES.CONNECTING = 0; ProbeES.OPEN = 1; ProbeES.CLOSED = 2;
  window.EventSource = ProbeES;
  var origErr = console.error;
  console.error = function () {
    try { window.__E2E_SSE__.consoleErrors.push(Array.prototype.map.call(arguments, String).join(' ').slice(0, 300)); } catch (e) {}
    return origErr.apply(console, arguments);
  };
  window.addEventListener('error', function (e) {
    try { window.__E2E_SSE__.consoleErrors.push('UNCAUGHT: ' + (e.message || '') + ' @ ' + (e.filename || '?') + ':' + (e.lineno || '?')); } catch (err) {}
  });
  window.addEventListener('unhandledrejection', function (e) {
    try { window.__E2E_SSE__.consoleErrors.push('UNHANDLED REJECTION: ' + String((e.reason && e.reason.message) || e.reason).slice(0, 200)); } catch (err) {}
  });
})();
`;

async function evalJS(cdp, expression) {
  const r = await cdp.send('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true });
  if (r.exceptionDetails) throw new Error('page eval: ' + JSON.stringify(r.exceptionDetails.exception?.description || r.exceptionDetails.text));
  return r.result.value;
}

async function probeSummary(cdp) {
  return evalJS(cdp, `(() => {
    const s = window.__E2E_SSE__ || { records: [], consoleErrors: [] };
    return {
      baseUrl: (window.__TM_BASE_URL__ !== undefined) ? window.__TM_BASE_URL__ : null,
      pageOrigin: location.origin,
      href: location.href,
      now: Date.now(),
      vis: document.visibilityState,
      title: document.title,
      appChildren: (document.querySelector('#app') || { childElementCount: -1 }).childElementCount,
      bodyTextLen: (document.body && document.body.innerText || '').length,
      scrollW: document.documentElement.scrollWidth,
      innerW: window.innerWidth,
      failBudget: window.__E2E_SSE_FAIL__,
      consoleErrors: s.consoleErrors.slice(0, 10),
      records: s.records.map(r => ({ ...r, ageMs: Date.now() - r.created,
        lastEventAgeMs: r.lastEvent ? Date.now() - r.lastEvent : null })),
    };
  })()`);
}

async function waitForAppRender(cdp, timeoutMs = 15000) {
  const t0 = nowMs();
  while (nowMs() - t0 < timeoutMs) {
    try {
      const st = await evalJS(cdp, `({ rs: document.readyState, app: (document.querySelector('#app')||{}).childElementCount ?? -1 })`);
      if (st.rs === 'complete' && st.app > 0) return true;
    } catch { /* nav in flight */ }
    await sleep(250);
  }
  return false;
}

async function navigate(cdp, url) {
  // Robust navigation: headless Chrome occasionally never answers Page.navigate
  // (observed: timeout while the very next navigate succeeds — the response is
  // lost/slow, the channel is fine). Retry up to 3x; after a timeout, verify via
  // location.href whether the navigation actually committed anyway. Never throws:
  // returns false when the page is not usable, so scenarios degrade to PARTIAL
  // with data instead of dying on an exception.
  const attempts = 3;
  for (let i = 0; i < attempts; i++) {
    let committed = false;
    try {
      await cdp.send('Page.navigate', { url }, 8000);
      committed = true;
    } catch (e) {
      let href = null;
      try { href = await evalJS(cdp, 'location.href'); } catch { /* renderer busy */ }
      const target = url.split('#')[0];
      if (href && (href === target || href.startsWith(target))) {
        committed = true;
        console.log(`  navigate: response lost for ${url} but page committed (href=${href}) — treating as success`);
      } else {
        console.log(`  navigate attempt ${i + 1}/${attempts} failed for ${url}: ${e.message} (href=${href})`);
      }
    }
    if (committed) {
      if (await waitForAppRender(cdp)) return true;
      console.log(`  navigate: app not rendered within 15s after ${url} (attempt ${i + 1}/${attempts})`);
    }
    if (i < attempts - 1) await sleep(700);
  }
  return false;
}

async function shot(cdp, label) {
  try {
    const r = await cdp.send('Page.captureScreenshot', { format: 'png' });
    const file = path.join(EVIDENCE_DIR, `phase6-screenshot-${TS}-${label}.png`);
    fs.writeFileSync(file, Buffer.from(r.data, 'base64'));
    screenshots.push({ file, label });
    return file;
  } catch (e) {
    console.log('  screenshot failed (' + label + '): ' + e.message);
    return null;
  }
}

// ---------------------------------------------------------------------------
// scenarios
// ---------------------------------------------------------------------------

async function s1_baseline() {
  return run('S1', 'health + settings baseline', 'REAL', async () => {
    const h = await httpJSON('GET', args.baseUrl + '/api/v1/health');
    if (!h.ok || !h.json || h.json.status !== 'ok') {
      return { result: 'FAIL', detail: `health not ok: ${h.status} ${h.text?.slice(0, 120)}` };
    }
    healthVersion = h.json.version || '?';
    const s = await httpJSON('GET', controlBase() + '/api/v1/settings');
    if (!s.ok || !s.json?.settings) return { result: 'FAIL', detail: 'settings GET failed: ' + s.status };
    baseline = s.json.settings;
    currentPort = baseline.network.port;
    currentBase = originOf(args.baseUrl) ;
    // keep baseUrl consistent with actual port
    const u = new URL(args.baseUrl);
    if (parseInt(u.port, 10) !== currentPort) {
      // base-url port mismatch — trust settings for control, keep base for data checks
      console.log(`  NOTE: --base-url port ${u.port} != settings port ${currentPort}; data checks use --base-url`);
    }
    // debug availability
    const d = await httpJSON('GET', controlBase() + '/api/v1/debug/stats', undefined, 2500);
    debugAvail = d.ok;
    // LAN IP discovery
    if (!lanIp) {
      lanIp = baseline.network?.recommended?.address
        || (baseline.network?.lan_urls || []).map((x) => { try { return new URL(x).hostname; } catch { return ''; } })
            .find((h2) => h2 && h2 !== '127.0.0.1' && h2 !== 'localhost' && !h2.startsWith('169.254.'))
        || '';
    }
    const es = await httpJSON('GET', controlBase() + '/api/v1/engine/status');
    const online = es.json?.engine?.online;
    const detail = `health=${h.json.status} version=${h.json.version} demo_mode=${h.json.demo_mode}; ` +
      `settings: port=${currentPort} bind=${baseline.network.bind_address} lan_enabled=${baseline.network.lan_enabled} ` +
      `lan_urls=${JSON.stringify(baseline.network.lan_urls)} recommended=${baseline.network.recommended?.address ?? 'null'}; ` +
      `engine.base_url=${baseline.engine.base_url} engine.online=${online}; debug/stats=${debugAvail ? 'AVAILABLE' : 'absent (release-build expected)'}; lanIp=${lanIp || 'NONE'}`;
    return {
      result: online === true ? 'PASS' : 'PARTIAL',
      detail: online === true ? detail : detail + ' [engine not online at baseline!]',
      data: { health: h.json, settings: baseline, debugAvail, lanIp, engineOnline: online },
    };
  });
}

async function s2_sse_baseline() {
  return run('S2', 'SSE baseline (raw stream): URL/headers/hello/snapshot/cadence', 'REAL', async () => {
    const url = controlBase() + '/api/v1/events';
    const c = rawSSE(url);
    c.state._url = url;
    const gotHelloSnap = await waitUntil(() => c.state.hello && c.state.snapshot, 12000);
    // observe cadence for 8s total
    await sleep(Math.max(0, 8000 - (nowMs() - (c.state.firstEvent || nowMs()))));
    c.destroy();
    await c.done;
    const st = c.state;
    const sum = sseSummary(st);
    const problems = [];
    if (st.status !== 200) problems.push(`status=${st.status}`);
    if (!/text\/event-stream/.test(st.headers?.['content-type'] || '')) problems.push('content-type not text/event-stream');
    if (!gotHelloSnap) problems.push('hello/snapshot not received within 12s');
    const live = (st.types.engine || 0) + (st.types.system || 0) + (st.types.throughput || 0) + (st.types.requests || 0);
    if (live < 1) problems.push('no live (non-hello/snapshot) events within 8s window');
    if (st.lastEvent && nowMs() - st.lastEvent > 5000) problems.push(`last event stale by ${nowMs() - st.lastEvent}ms`);
    const result = problems.length === 0 ? 'PASS' : (st.hello && st.snapshot ? 'PARTIAL' : 'FAIL');
    return {
      result,
      detail: problems.length ? problems.join('; ') :
        `URL=${url} status=200 ct=${st.headers?.['content-type']} hello+snapshot OK; events=${JSON.stringify(st.types)}; lastEvent age=${sum.lastEventAgeMs}ms`,
      data: { sse: sum },
    };
  });
}

async function s3_sse_disconnect() {
  return run('S3', 'SSE unexpected disconnect (raw RST) + recovery', 'REAL', async () => {
    const url = controlBase() + '/api/v1/events';
    // --- part 1: kill a live stream, server + new connection must survive ---
    const a = rawSSE(url); a.state._url = url + ' [A]';
    const aOk = await waitUntil(() => a.state.hello, 8000);
    if (!aOk) { a.destroy(); return { result: 'FAIL', detail: 'stream A never got hello' }; }
    const framesBefore = a.state.frames.length;
    a.destroy(); // abrupt socket close (RST on Windows)
    await sleep(700);
    const h = await httpJSON('GET', controlBase() + '/api/v1/health');
    const b = rawSSE(url); b.state._url = url + ' [B]';
    const bOk = await waitUntil(() => b.state.hello && b.state.snapshot, 8000);
    // let B collect a couple of live events, then check cadence continues
    await sleep(4500);
    const bLive = (b.state.types.engine || 0) + (b.state.types.system || 0) + (b.state.types.throughput || 0) + (b.state.types.requests || 0);
    const bSummary = sseSummary(b.state);
    b.destroy();
    // --- part 2: sse_clients delta (debug build only) ---
    let clientsNote = 'debug/stats absent → client-cleanup delta UNVERIFIABLE on this build';
    let clientsOk = null;
    const d0 = await debugStats();
    if (d0) {
      const c1 = rawSSE(url); const c2 = rawSSE(url);
      await waitUntil(() => c1.state.hello && c2.state.hello, 6000);
      await sleep(400);
      const d1 = await debugStats();
      c1.destroy(); c2.destroy();
      let d2 = null;
      const t0 = nowMs();
      while (nowMs() - t0 < 8000) { d2 = await debugStats(); if (d2 && d2.sse_clients <= (d0.sse_clients ?? 0) + 0) break; await sleep(500); }
      clientsOk = d1 && d2 && (d1.sse_clients - d0.sse_clients) >= 2 && d2.sse_clients <= d0.sse_clients;
      clientsNote = `sse_clients: base=${d0.sse_clients} +2conn=${d1.sse_clients} after-destroy=${d2?.sse_clients} (expect back to base within 8s)`;
    }
    const problems = [];
    if (h.status !== 200) problems.push('health failed after RST');
    if (!bOk) problems.push('new stream after RST did not get hello+snapshot');
    else if (bLive < 1) problems.push('recovered stream got no live events in 4.5s');
    if (clientsOk === false) problems.push('sse_clients did not return to baseline after destroy: ' + clientsNote);
    return {
      result: problems.length ? 'FAIL' : 'PASS',
      detail: problems.length ? problems.join('; ') :
        `RST killed stream A (frames=${framesBefore}); health OK; new stream B: hello+snapshot OK, live events=${bLive}, lastEvent age=${bSummary.lastEventAgeMs}ms. ${clientsNote}`,
      data: { streamA: { frames: framesBefore }, streamB: bSummary, clientsNote },
    };
  });
}

async function s4_port_switch() {
  return run('S4', 'listen-port switch (reuse-holder success / exclusive-holder 409 + hot re-listen + relisten frame)', 'REAL', async () => {
    const P0 = currentPort;
    const steps = [];
    currentSteps = steps;
    // R3 (contract §5): dynamic ports. --alt-port is the PREFERENCE; when it is
    // taken (stale listener / another instance) the OS assigns a free port
    // instead of failing outright. P2 (1b exclusive) must stay independent of
    // P1: the 1a Node holders' wildcard sockets can linger (close() pending on
    // keep-alive connections) and a lingering 0.0.0.0:P1 REUSEADDR socket makes
    // the .NET Loopback bind on P1 FAIL (Windows: a non-REUSEADDR specific bind
    // conflicts with an open wildcard; verified via tmp/bindprobe + manual
    // repro), silently turning 1b into another "app moved" case.
    let P1 = args.altPort;
    if (P1 === P0 || (await tcpReachable('127.0.0.1', P1))) {
      P1 = await findFreePort([P0, args.altPort]);
      steps.push(`alt port ${args.altPort} unavailable (== current or in use) -> dynamic P1=${P1}`);
    }
    effectiveAltPort = P1; // S13 reuses the resolved port
    let P2 = P1 + 1;
    if (P2 === P0 || (await tcpReachable('127.0.0.1', P2))) {
      P2 = await findFreePort([P0, P1]);
      steps.push(`P2 ${P1 + 1} unavailable -> dynamic P2=${P2}`);
    }
    const fail = (m) => { steps.push('FAIL: ' + m); return { result: 'FAIL', detail: steps.join(' | '), data: { steps, P0, P1, P2 } }; };

    // 1) port-in-use semantics (contract R2 §9): 409 = the NEW listener's real
    //    bind failure. Two holder classes, two strict outcomes (no loosening):
    //    1a) REUSE holder — Node/libuv sets SO_REUSEADDR (both stacks, since
    //        0.0.0.0:P and [::]:P can coexist on Windows). A SO_REUSEADDR
    //        holder does NOT block Go's bind → success IS the correct
    //        outcome: 200 + restart_required=false + hot-update note + app moved.
    //    1b) EXCLUSIVE holder — .NET TcpListener with ExclusiveAddressUse=true
    //        sets SO_EXCLUSIVEADDRUSE, which blocks ANY second bind regardless
    //        of the newcomer's flags → real EADDRINUSE → 409 port_in_use +
    //        rollback + original listener keeps serving.
    // 1a) reuse holder -> success + note.
    const holders = [];
    for (const host of ['::', '0.0.0.0']) {
      try {
        const h = net.createServer();
        // R3: track accepted sockets — keep-alive sockets outlive close() and
        // would linger on P1; destroy them before closing (reliable release).
        const sockSet = new Set();
        h.on('connection', (s) => { sockSet.add(s); s.on('close', () => sockSet.delete(s)); });
        await new Promise((res, rej) => { h.once('error', rej); h.listen(P1, host, res); });
        holders.push({ server: h, sockSet, addr: h.address().address }); // listen cb = bind confirmation
      } catch (e) { steps.push(`holder ${host}:${P1} bind failed (${e.code}) — continuing`); }
    }
    steps.push(`1a reuse holders on ${P1}: [${holders.map((x) => x.addr).join(', ')}] (bind confirmed)`);
    if (holders.length === 0) return fail(`could not bind holder on ${P1} at all`);
    const rReuse = await putSettings({ network: { port: P1 } }, [P1]);
    for (const x of holders) {
      for (const s of x.sockSet) { try { s.destroy(); } catch { /* already closed */ } }
      try { x.server.close(); } catch { /* noop */ }
    }
    steps.push(`1a reuse-holder: cut=${rReuse.cut} status=${rReuse.status} note=${String(rReuse.json?.note || '').slice(0, 60)} nowOnPort=${rReuse.port}`);
    if (rReuse.status !== 200) {
      return fail(`reuse holder: expected 200 (Windows SO_REUSEADDR holder does not block Go bind) but got status=${rReuse.status} cut=${rReuse.cut} ${String(rReuse.text || '').slice(0, 150)}`);
    }
    if (rReuse.json?.restart_required !== false) return fail(`reuse holder: restart_required should be false (hot re-listen), got ${JSON.stringify(rReuse.json?.restart_required)}`);
    if (!String(rReuse.json?.note || '').includes('热更新')) return fail(`reuse holder: note should announce the hot update, got "${rReuse.json?.note}"`);
    if (rReuse.port !== P1) return fail(`reuse holder: app did not move to ${P1} (nowOn=${rReuse.port})`);
    const hReuse = await httpJSON('GET', `http://127.0.0.1:${P1}/api/v1/health`);
    if (hReuse.status !== 200) return fail('reuse holder: health on new port failed');
    steps.push(`1a PASS: reuse holder coexists; app hot-moved to ${P1} (note carried)`);
    // switch back to P0 before the exclusive-holder scenario
    const backReuse = await putSettings({ network: { port: P0 } }, [P0]);
    if (backReuse.port !== P0) return fail(`reuse holder: switch back to ${P0} failed (nowOn=${backReuse.port})`);
    steps.push(`1a switch back to ${P0}: status=${backReuse.status} nowOn=${backReuse.port}`);
    // R3 reliable release: holders closed + app back on P0 -> P1 must be free
    const p1Freed = await waitForPortFree(P1, 6000);
    steps.push(`1a release: P1 ${p1Freed ? 'freed' : 'STILL LISTENING after 6s (holder close pending?)'}`);

    // 1b) exclusive holder -> 409 + rollback (on the FRESH port P2). The
    //     holder MUST occupy the SAME endpoint the app binds: Windows
    //     SO_EXCLUSIVEADDRUSE blocks the exact endpoint only, and a wildcard
    //     0.0.0.0 holder does NOT block a 127.0.0.1 bind (wildcard + specific
    //     coexist - verified 2027-01-01 via tmp/bindprobe: Any+Exclusive let
    //     the app move, Loopback+Exclusive blocks it). Read the app's
    //     bind_address and match the address family.
    const curNet = (await httpJSON('GET', controlBase() + '/api/v1/settings')).json?.settings?.network;
    const bindAddr = (curNet && curNet.bind_address) || '127.0.0.1';
    const dotNetIp = bindAddr === '0.0.0.0' ? 'Any' : bindAddr === '::' ? 'IPv6Any' : 'Loopback';
    const psScript = [
      '$l = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::' + dotNetIp + ', ' + P2 + ')',
      '$l.IPProperties.ExclusiveAddressUse = $true',
      '$l.Start()',
      // R3: holder lifetime = stdin block. kill() ends the process (socket
      // released by the OS); no 90s time bomb, no early exit mid-scenario.
      '[Console]::In.ReadLine() | Out-Null',
      '$l.Stop()',
    ].join('; ');
    let dotNetHolder = null;
    try {
      dotNetHolder = spawn('powershell.exe', ['-NoProfile', '-NonInteractive', '-Command', psScript], { stdio: ['pipe', 'ignore', 'ignore'] });
      steps.push(`1b exclusive holder: .NET ${dotNetIp}:${P2} (app bind=${bindAddr})`);
      // R3 ready sync: bind confirmation + consecutive settles (no blind sleep)
      const holderReady = await waitForDotNetHolder(dotNetHolder, P2, { timeoutMs: 30000 });
      if (!holderReady) {
        steps.push('1b SKIP: .NET exclusive holder not ready within 30s (powershell cold start / early exit?)');
      } else {
        const r409 = await putSettings({ network: { port: P2 } }, [P2]);
        steps.push(`1b exclusive-holder: cut=${r409.cut} status=${r409.status} code=${r409.json?.error?.code} nowOnPort=${r409.port} settingsPort=${r409.settings?.network?.port}`);
        if (!(r409.status === 409 && r409.json?.error?.code === 'port_in_use')) {
          if (r409.port === P2) {
            return fail(`exclusive holder: expected 409 port_in_use but server MOVED to ${P2} — SO_EXCLUSIVEADDRUSE did not block Go bind? (cut=${r409.cut} status=${r409.status})`);
          }
          return fail(`exclusive holder: expected 409 port_in_use, got cut=${r409.cut} status=${r409.status} ${String(r409.text || '').slice(0, 150)}`);
        }
        if (r409.settings?.network?.port !== P0) return fail(`exclusive holder: rollback failed (settings port=${r409.settings?.network?.port}, want ${P0})`);
        const stillAlive = await httpJSON('GET', `http://127.0.0.1:${P0}/api/v1/health`);
        if (stillAlive.status !== 200) return fail('exclusive holder: original listener no longer serving after 409');
        steps.push(`1b PASS: exclusive holder -> 409 port_in_use + rollback (port still ${P0}) + original listener alive`);
      }
    } catch (e) {
      steps.push('1b SKIP: .NET holder spawn failed (' + String((e && e.message) || e) + ')');
    } finally {
      if (dotNetHolder) { try { dotNetHolder.kill(); } catch { /* ignore */ } }
      // R3 reliable release: after kill, P2 belongs to nobody (409 = app never
      // moved) -> wait until the port is actually free instead of sleeping.
      const p2Freed = await waitForPortFree(P2, 8000);
      steps.push(`1b release: P2 ${p2Freed ? 'freed' : 'STILL LISTENING after 8s (app moved? holder zombie?)'}`);
    }

    // 2) observer stream on P0 must receive relisten frame
    const url0 = `http://127.0.0.1:${P0}/api/v1/events`;
    const obs = rawSSE(url0); obs.state._url = url0;
    await waitUntil(() => obs.state.hello, 6000);

    // 3) switch
    const sw = await putSettings({ network: { port: P1 } }, [P1]);
    steps.push(`switch to ${P1}: cut=${sw.cut} status=${sw.status} restart_required=${sw.json?.restart_required} note=${String(sw.json?.note || '').slice(0, 80)} nowOnPort=${sw.port}`);
    if (sw.port !== P1) return fail(`app not on ${P1} after switch (nowOn=${sw.port}, cut=${sw.cut}, status=${sw.status} ${String(sw.text || '').slice(0, 100)})`);
    await sleep(800);
    const hNew = await httpJSON('GET', `http://127.0.0.1:${P1}/api/v1/health`);
    const oldDown = !(await tcpReachable('127.0.0.1', P0, 2000));
    steps.push(`new origin health=${hNew.status}; old origin ${P0} reachable=${!oldDown ? 'YES(bad)' : 'no(good)'}`);
    if (hNew.status !== 200) return fail('health on new port failed');
    if (!oldDown) steps.push('WARN: old port still accepting connections');

    // 4) relisten frame on observer
    const gotRelisten = await waitUntil(() => obs.state.relistens.some((f) => f.data.includes(`:${P1}`)), 3000);
    steps.push(`relisten frame on old-port stream: ${gotRelisten ? 'YES ' + (obs.state.relistens[0]?.data || '') : 'NO'}`);
    if (!gotRelisten) steps.push('WARN: no relisten frame observed (client would keep dialing old port)');
    obs.destroy();

    // 5) SSE works on new port
    const nb = rawSSE(`http://127.0.0.1:${P1}/api/v1/events`);
    nb.state._url = `http://127.0.0.1:${P1}/api/v1/events`;
    const nbOk = await waitUntil(() => nb.state.hello && nb.state.snapshot, 6000);
    await sleep(3000);
    const nbLive = (nb.state.types.engine || 0) + (nb.state.types.system || 0) + (nb.state.types.throughput || 0) + (nb.state.types.requests || 0);
    nb.destroy();
    steps.push(`SSE on new port: hello+snapshot=${nbOk} liveEvents=${nbLive}`);
    if (!nbOk) return fail('SSE on new port failed');

    // 6) switch back
    const back = await putSettings({ network: { port: P0 } }, [P0]);
    steps.push(`switch back: cut=${back.cut} status=${back.status} nowOnPort=${back.port}`);
    if (back.port !== P0) return fail(`app not back on ${P0} (nowOn=${back.port})`);
    await sleep(800);
    const hBack = await httpJSON('GET', `http://127.0.0.1:${P0}/api/v1/health`);
    const p1Down = !(await tcpReachable('127.0.0.1', P1, 2000));
    steps.push(`switch back to ${P0}: health=${hBack.status}; ${P1} reachable=${!p1Down ? 'YES(bad)' : 'no(good)'}`);
    if (hBack.status !== 200) return fail('health on restored port failed');
    steps.push(`settings port after restore=${back.settings?.network?.port}`);
    if (back.settings?.network?.port !== P0) return fail(`settings port not restored: ${back.settings?.network?.port}`);

    return { result: 'PASS', detail: steps.join(' | '), data: { steps, P0, P1 } };
  });
}

async function s5_bind_switch() {
  return run('S5', 'bind-address switch (0.0.0.0 <-> 127.0.0.1)', 'REAL', async () => {
    const B0 = baseline.network.bind_address;
    const P = currentPort;
    const steps = [];
    currentSteps = steps;
    const fail = (m) => { steps.push('FAIL: ' + m); return { result: 'FAIL', detail: steps.join(' | '), data: { steps } }; };
    const lanSide = lanIp ? 'REAL' : 'UNVERIFIABLE(no LAN IP)';

    // to 127.0.0.1
    let r = await putSettings({ network: { bind_address: '127.0.0.1' } }, [P]);
    if (r.cut) steps.push('PUT bind 127.0.0.1: response CUT (relisten quirk) — applied, verified via resync, nowOn=' + r.port);
    if (r.port !== P) return fail('app unreachable after bind 127.0.0.1 (nowOn=' + r.port + ')');
    await sleep(800);
    const hLoop = await httpJSON('GET', `http://127.0.0.1:${P}/api/v1/health`);
    steps.push(`bind=127.0.0.1: loopback health=${hLoop.status}`);
    if (hLoop.status !== 200) return fail('loopback health failed after bind 127.0.0.1');
    if (lanIp) {
      const lanUp = await tcpReachable(lanIp, P, 2500);
      steps.push(`bind=127.0.0.1: LAN ${lanIp}:${P} reachable=${lanUp} (expect no)`);
      if (lanUp) steps.push('WARN: LAN IP still reachable while bound to 127.0.0.1');
    }
    steps.push(`settings bind now=${r.settings?.network?.bind_address}`);
    if (r.settings?.network?.bind_address !== '127.0.0.1') return fail('bind_address not 127.0.0.1 after PUT: ' + r.settings?.network?.bind_address);

    // back to baseline
    r = await putSettings({ network: { bind_address: B0 } }, [P]);
    if (r.cut) steps.push('PUT bind restore: response CUT (relisten quirk) — applied, nowOn=' + r.port);
    if (r.port !== P) return fail('app unreachable after bind restore (nowOn=' + r.port + ')');
    await sleep(800);
    const hLoop2 = await httpJSON('GET', `http://127.0.0.1:${P}/api/v1/health`);
    steps.push(`bind=${B0} restored: loopback health=${hLoop2.status}`);
    if (hLoop2.status !== 200) return fail('loopback health failed after restore');
    if (r.settings?.network?.bind_address !== B0) return fail('bind_address not restored: ' + r.settings?.network?.bind_address);
    if (lanIp) {
      const lanUp2 = await tcpReachable(lanIp, P, 2500);
      steps.push(`bind=${B0}: LAN ${lanIp}:${P} reachable=${lanUp2} (expect yes)`);
      if (!lanUp2) steps.push('WARN: LAN IP NOT reachable after restoring ' + B0);
    }
    return { result: 'PASS', detail: `[lan-side:${lanSide}] ` + steps.join(' | '), data: { steps, lanSide } };
  });
}

async function s6_lan_toggle() {
  return run('S6', 'LAN access off -> on (display-level lan_urls/recommended)', 'REAL', async () => {
    const LE0 = baseline.network.lan_enabled !== false; // default true
    const steps = [];
    currentSteps = steps;
    const fail = (m) => { steps.push('FAIL: ' + m); return { result: 'FAIL', detail: steps.join(' | '), data: { steps } }; };
    if (!lanIp) steps.push('note: no LAN IP discovered — TCP-level check skipped');

    // toggle OFF
    let r = await putSettings({ network: { lan_enabled: false } });
    if (r.port == null) return fail('app unreachable after lan_enabled=false PUT');
    await sleep(500);
    let s = await httpJSON('GET', controlBase() + '/api/v1/settings');
    const off = s.json?.settings?.network || {};
    const offUrls = off.lan_urls || [];
    steps.push(`LAN off: lan_enabled=${off.lan_enabled} lan_urls=${JSON.stringify(offUrls)} recommended=${off.recommended ? off.recommended.address : 'null'}`);
    if (off.lan_enabled !== false) return fail('lan_enabled not false after PUT');
    if (offUrls.length !== 0) return fail('lan_urls not emptied when LAN off');
    if (off.recommended != null) return fail('recommended not null when LAN off');
    if (lanIp) {
      const up = await tcpReachable(lanIp, currentPort, 2500);
      steps.push(`LAN off but TCP ${lanIp}:${currentPort} reachable=${up} (display-level only — listener unchanged; expected true)`);
    }

    // toggle ON
    r = await putSettings({ network: { lan_enabled: LE0 } });
    if (r.port == null) return fail('app unreachable after lan_enabled=' + LE0 + ' PUT');
    await sleep(500);
    s = await httpJSON('GET', controlBase() + '/api/v1/settings');
    const on = s.json?.settings?.network || {};
    const onUrls = on.lan_urls || [];
    steps.push(`LAN on(${LE0}): lan_urls=${onUrls.length} recommended=${on.recommended ? on.recommended.address : 'null'}`);
    if (LE0 && onUrls.length === 0) return fail('lan_urls not restored after LAN on');
    if (LE0 && on.recommended == null) return fail('recommended not restored after LAN on');

    return { result: 'PASS', detail: steps.join(' | '), data: { steps } };
  });
}

async function s7_basalt_offline() {
  return run('S7', 'Basalt offline/recovery (SIMULATED via dead engine URL)', 'SIMULATED', async () => {
    const E0 = baseline.engine.base_url;
    const DEAD = 'http://127.0.0.1:9/offline';
    const steps = [];
    currentSteps = steps;
    const fail = (m) => { steps.push('FAIL: ' + m); return { result: 'FAIL', detail: '[SIMULATED] ' + steps.join(' | '), data: { steps } }; };

    // observer SSE to watch engine events flip
    const url = controlBase() + '/api/v1/events';
    const obs = rawSSE(url); obs.state._url = url;
    await waitUntil(() => obs.state.hello, 6000);

    // go offline
    let r = await putSettings({ engine: { base_url: DEAD } });
    if (r.port == null) return fail('app unreachable after engine.base_url=DEAD PUT');
    steps.push('PUT engine.base_url=' + DEAD + (r.cut ? ' (response cut — applied)' : ` (${r.status})`));
    const wentOffline = await (async () => {
      const t0 = nowMs();
      while (nowMs() - t0 < 30000) {
        const es = await httpJSON('GET', controlBase() + '/api/v1/engine/status');
        if (es.json?.engine?.online === false) return true;
        await sleep(1000);
      }
      return false;
    })();
    const esOff = await httpJSON('GET', controlBase() + '/api/v1/engine/status');
    const offState = esOff.json?.engine || {};
    steps.push(`engine offline within 30s: ${wentOffline}; online=${offState.online} offline_since=${offState.offline_since} last_error=${String(offState.last_error || '').slice(0, 90)}`);
    if (!wentOffline) return fail('engine never reported offline within 30s');
    const hDuring = await httpJSON('GET', controlBase() + '/api/v1/health');
    steps.push(`app health during engine offline: ${hDuring.status} (expect 200)`);
    if (hDuring.status !== 200) return fail('app health broke while engine offline');
    // SSE engine event reflecting offline
    const sawOfflineEvent = await waitUntil(() => {
      const f = obs.state.frames.find((x) => x.type === 'engine' && x.data.includes('"online":false'));
      return !!f;
    }, 10000);
    steps.push(`SSE engine event online:false observed: ${sawOfflineEvent}`);
    if (!sawOfflineEvent) steps.push('WARN: no SSE engine event with online:false within 10s');

    // recover
    r = await putSettings({ engine: { base_url: E0 } });
    if (r.port == null) return fail('app unreachable after engine.base_url restore PUT');
    steps.push('PUT engine.base_url=' + E0 + (r.cut ? ' (response cut — applied)' : ` (${r.status})`));
    const t0 = nowMs();
    let recovered = false;
    while (nowMs() - t0 < 45000) {
      const es = await httpJSON('GET', controlBase() + '/api/v1/engine/status');
      if (es.json?.engine?.online === true) { recovered = true; break; }
      await sleep(1000);
    }
    const esOn = await httpJSON('GET', controlBase() + '/api/v1/engine/status');
    steps.push(`engine recovered within 45s: ${recovered} (after ${Math.round((nowMs() - t0) / 1000)}s); online=${esOn.json?.engine?.online} name=${esOn.json?.engine?.name}`);
    if (!recovered) return fail('engine never recovered within 45s');
    const sawOnlineEvent = await waitUntil(() => {
      const frames = obs.state.frames.filter((x) => x.type === 'engine');
      const last = frames[frames.length - 1];
      return !!last && last.data.includes('"online":true');
    }, 8000);
    steps.push(`SSE engine event online:true after recovery: ${sawOnlineEvent}`);
    obs.destroy();
    return { result: 'PASS', detail: '[SIMULATED — real engine :9091 was NOT stopped] ' + steps.join(' | '), data: { steps, sawOfflineEvent, sawOnlineEvent, offState } };
  });
}

async function s8_collector_hifreq() {
  return run('S8', `high-frequency collector start/stop (${args.cycles} demo_mode toggle cycles)`, 'REAL', async () => {
    const D0 = baseline.demo_mode === true;
    const steps = [];
    currentSteps = steps;
    const fail = (m) => { steps.push('FAIL: ' + m); return { result: 'FAIL', detail: steps.join(' | '), data: { steps } }; };
    const d0 = await debugStats();
    // rapid toggles
    let putFails = 0;
    for (let i = 0; i < args.cycles; i++) {
      const a = await putSettings({ demo_mode: !D0 });
      if (!a.port) putFails++;
      await sleep(120);
      const b = await putSettings({ demo_mode: D0 });
      if (!b.port) putFails++;
      const h = await httpJSON('GET', controlBase() + '/api/v1/health', undefined, 4000);
      if (!h.ok) putFails++;
      await sleep(80);
    }
    steps.push(`${args.cycles} toggle cycles done; failed requests=${putFails}`);
    if (putFails > 0) return fail(`${putFails} request failures during toggles`);

    // demo-mode SSE liveness (collector actually emits in demo mode)
    await putSettings({ demo_mode: true });
    await sleep(400);
    const url = controlBase() + '/api/v1/events';
    const ds = rawSSE(url); ds.state._url = url + ' (demo window)';
    await waitUntil(() => ds.state.hello, 6000);
    await sleep(5000);
    const demoLive = (ds.state.types.engine || 0) + (ds.state.types.system || 0) + (ds.state.types.throughput || 0) + (ds.state.types.requests || 0);
    ds.destroy();
    steps.push(`SSE during demo window: liveEvents=${demoLive} hello=${!!ds.state.hello}`);
    if (demoLive < 1) steps.push('WARN: no live SSE events during 5s demo window');
    await putSettings({ demo_mode: D0 });
    await sleep(600);

    // app alive + engine back
    const h = await httpJSON('GET', controlBase() + '/api/v1/health');
    const es = await httpJSON('GET', controlBase() + '/api/v1/engine/status');
    steps.push(`post-toggle health=${h.status} engine.online=${es.json?.engine?.online}`);
    if (h.status !== 200) return fail('health failed after toggles');
    if (es.json?.engine?.online !== true) steps.push('WARN: engine not online after toggles (demo restore?)');

    // SSE still alive after all toggling
    const post = rawSSE(url); post.state._url = url + ' (post)';
    await waitUntil(() => post.state.hello, 6000);
    await sleep(5000);
    const postLive = (post.state.types.engine || 0) + (post.state.types.system || 0) + (post.state.types.throughput || 0) + (post.state.types.requests || 0);
    const postSum = sseSummary(post.state);
    post.destroy();
    steps.push(`SSE after toggles: hello=${!!post.state.hello} liveEvents=${postLive} lastEvent age=${postSum.lastEventAgeMs}ms`);
    if (!post.state.hello || postLive < 1) return fail('SSE dead after high-frequency toggling');

    // leak heuristics (debug build only)
    let leakNote = 'debug/stats absent → goroutine/heap/sse_clients leak check UNVERIFIABLE on this build';
    let leakOk = null;
    const d1 = await debugStats();
    if (d0 && d1) {
      const gDelta = (d1.goroutines ?? 0) - (d0.goroutines ?? 0);
      const heapDelta = (d1.heap_alloc ?? 0) - (d0.heap_alloc ?? 0);
      leakOk = gDelta <= 30 && heapDelta < 50 * 1024 * 1024;
      leakNote = `goroutines ${d0.goroutines}->${d1.goroutines} (Δ${gDelta}, limit +30); heap ${Math.round((d0.heap_alloc ?? 0) / 1e6)}MB->${Math.round((d1.heap_alloc ?? 0) / 1e6)}MB (Δ${Math.round(heapDelta / 1e6)}MB, limit +50MB); sse_clients ${d0.sse_clients}->${d1.sse_clients}`;
      steps.push('leak heuristics: ' + leakNote);
    }
    if (leakOk === false) return fail('leak heuristics exceeded: ' + leakNote);
    return {
      result: 'PASS',
      detail: steps.join(' | ') + ` | ${leakNote}`,
      data: { steps, d0, d1, leakNote },
    };
  });
}

// --- browser scenarios -----------------------------------------------------

async function browserDesktop(cdp) {
  // returns summary object for S9
  const base = args.baseUrl;
  const url = base + '/overview';
  const navOk0 = await navigate(cdp, url);
  await sleep(5500); // let SSE accumulate
  const sum = await probeSummary(cdp);
  await shot(cdp, 'desktop-overview');
  // other pages
  const pages = [];
  for (const p of ['usage', 'system', 'settings']) {
    const okP = await navigate(cdp, `${base}/${p}`);
    await sleep(2200);
    const s2 = await probeSummary(cdp);
    await shot(cdp, `desktop-${p}`);
    pages.push({ page: p, navOk: okP, title: s2.title, appChildren: s2.appChildren, bodyTextLen: s2.bodyTextLen, consoleErrors: s2.consoleErrors.length });
    await navigate(cdp, `${base}/overview`); // back for consistency
    await sleep(800);
  }
  return { sum, pages, navOk0 };
}

async function s9_browser_desktop(browser) {
  return run('S9', 'browser @ 127.0.0.1 origin: SSE probe + 4 pages render', 'REAL', async () => {
    const { cdp } = browser;
    const { sum, pages, navOk0 } = await browserDesktop(cdp);
    const rec = sum.records[sum.records.length - 1];
    const expectedUrl = originOf(args.baseUrl) + '/api/v1/events';
    const problems = [];
    if (!navOk0) problems.push('overview: navigate failed (3 attempts)');
    if (!sum.baseUrl) problems.push('__TM_BASE_URL__ not injected');
    else if (sum.baseUrl !== originOf(args.baseUrl)) problems.push(`__TM_BASE_URL__=${sum.baseUrl} expected ${originOf(args.baseUrl)}`);
    if (!rec) problems.push('no EventSource constructed');
    else {
      // Non-Wails dials a RELATIVE EventSource URL (sse.ts streamUrl) that
      // resolves against the page origin; compare the RESOLVED address, not the
      // raw constructor arg (which carries no host/port for plain browsers).
      const resolvedUrl = new URL(rec.url, sum.pageOrigin).href;
      if (resolvedUrl !== expectedUrl) problems.push(`EventSource URL=${rec.url} (resolved ${resolvedUrl}) expected ${expectedUrl}`);
      if (rec.readyState !== 1) problems.push(`readyState=${rec.readyState} (want 1/OPEN)`);
      if ((rec.counts.hello || 0) < 1) problems.push('no hello event');
      if ((rec.counts.snapshot || 0) < 1) problems.push('no snapshot event');
      const live = (rec.counts.engine || 0) + (rec.counts.system || 0) + (rec.counts.throughput || 0) + (rec.counts.requests || 0);
      if (live < 1) problems.push('no live events in ~5.5s');
      if (rec.lastEventAgeMs == null || rec.lastEventAgeMs > 5000) problems.push(`lastEvent stale: ${rec.lastEventAgeMs}ms`);
    }
    if (!/TokenMonitor/.test(sum.title || '')) problems.push(`title=${sum.title}`);
    if (sum.appChildren <= 0) problems.push('#app empty (app not rendered)');
    for (const p of pages) {
      if (!p.navOk) problems.push(`${p.page}: navigate failed`);
      if (!/TokenMonitor/.test(p.title || '')) problems.push(`${p.page}: title=${p.title}`);
      if (p.appChildren <= 0) problems.push(`${p.page}: #app empty`);
    }
    const detail = problems.length ? 'ISSUES: ' + problems.join('; ') :
      `EventSource URL=${rec.url} readyState=${rec.readyState} events=${JSON.stringify(rec.counts)} lastEventAge=${rec.lastEventAgeMs}ms; __TM_BASE_URL__=${sum.baseUrl}; 4 pages rendered (title+root OK); screenshots=${screenshots.length}`;
    return {
      result: problems.length ? 'PARTIAL' : 'PASS',
      detail,
      data: { probe: rec, baseUrl: sum.baseUrl, pages, title: sum.title },
    };
  });
}

async function s10_browser_hosts(browser) {
  return run('S10', 'browser @ localhost + LAN-IP origins (different host addresses)', 'REAL', async () => {
    const { cdp } = browser;
    const results = {};
    const problems = [];
    // localhost origin
    const loUrl = `http://localhost:${currentPort}/overview`;
    const okLo = await navigate(cdp, loUrl);
    await sleep(4500);
    const loSum = await probeSummary(cdp);
    const loRec = loSum.records[loSum.records.length - 1];
    await shot(cdp, 'localhost-overview');
    results.localhost = {
      navigated: okLo, title: loSum.title, appChildren: loSum.appChildren,
      baseUrl: loSum.baseUrl, esUrl: loRec?.url, readyState: loRec?.readyState,
      hello: loRec?.counts?.hello ?? 0, snapshot: loRec?.counts?.snapshot ?? 0,
      lastEventAgeMs: loRec?.lastEventAgeMs ?? null,
    };
    if (!okLo || loSum.appChildren <= 0) problems.push('localhost: page did not render');
    if (loRec && loRec.readyState !== 1) problems.push(`localhost: ES readyState=${loRec.readyState}`);

    // LAN origin
    if (!lanIp) {
      results.lan = { skipped: 'no LAN IP discovered' };
      noteManual('LAN-IP browser origin: no LAN IP discovered on this machine — pass --lan-ip <ip> or verify manually from another device.');
    } else {
      const lanUrl = `http://${lanIp}:${currentPort}/overview`;
      const okLan = await navigate(cdp, lanUrl);
      await sleep(4500);
      const lanSum = await probeSummary(cdp);
      const lanRec = lanSum.records[lanSum.records.length - 1];
      // REST from page context (relative fetch → LAN origin)
      let healthFromPage = null;
      try {
        healthFromPage = await evalJS(cdp, `(async () => (await fetch('/api/v1/health')).status)()`);
      } catch (e) { healthFromPage = 'ERR:' + e.message; }
      await shot(cdp, 'lan-overview');
      const lanHost = new URL(lanUrl).hostname;
      // Resolve the (relative) EventSource URL against the LAN page origin so
      // esHost reflects the address the browser ACTUALLY dials. A correct app
      // keeps the page hostname here — a phone must dial its own LAN IP, never
      // the 127.0.0.1 a wildcard bind injects (new URL('/api/..') alone throws).
      const esHost = lanRec ? new URL(lanRec.url, lanSum.pageOrigin).hostname : null;
      results.lan = {
        navigated: okLan, title: lanSum.title, appChildren: lanSum.appChildren,
        healthFromPage,
        baseUrl: lanSum.baseUrl, esUrl: lanRec?.url, readyState: lanRec?.readyState,
        hello: lanRec?.counts?.hello ?? 0, snapshot: lanRec?.counts?.snapshot ?? 0,
        liveEvents: lanRec ? (lanRec.counts.engine || 0) + (lanRec.counts.system || 0) + (lanRec.counts.throughput || 0) + (lanRec.counts.requests || 0) : 0,
        lastEventAgeMs: lanRec?.lastEventAgeMs ?? null,
        esHostMatchesPageHost: esHost === lanHost,
      };
      if (!okLan || lanSum.appChildren <= 0) problems.push('LAN: page did not render');
      if (healthFromPage !== 200) problems.push(`LAN: in-page REST health=${healthFromPage}`);
      if (lanRec && lanRec.readyState !== 1) problems.push(`LAN: ES readyState=${lanRec.readyState}`);
      if (esHost !== lanHost) {
        noteFinding(`SSE base URL does not follow page origin: page ${lanUrl} got __TM_BASE_URL__=${lanSum.baseUrl} → EventSource dials ${lanRec?.url}. On a REAL remote device (phone/other PC) this dials the DEVICE's own 127.0.0.1 and SSE would fail; same-machine testing masks it. (server.go serveIndex injects baseURLFromAddr(CurrentAddr()) — wildcard bind canonicalizes to 127.0.0.1, request Host ignored.)`);
      }
    }
    const detail = `localhost: rendered=${results.localhost.navigated} ES=${results.localhost.esUrl} rs=${results.localhost.readyState} hello=${results.localhost.hello}; ` +
      (lanIp ? `LAN(${lanIp}): rendered=${results.lan.navigated} health=${results.lan.healthFromPage} ES=${results.lan.esUrl} rs=${results.lan.readyState} hello=${results.lan.hello} esHostMatchesPage=${results.lan.esHostMatchesPageHost}` : 'LAN: SKIPPED (no LAN IP)');
    return {
      result: problems.length ? 'PARTIAL' : 'PASS',
      detail: (problems.length ? 'ISSUES: ' + problems.join('; ') + ' || ' : '') + detail,
      data: results,
    };
  });
}

async function s11_mobile(browser) {
  return run('S11', 'mobile viewport 390x844 (SIMULATED — no real phone)', 'SIMULATED', async () => {
    const { cdp } = browser;
    await cdp.send('Emulation.setDeviceMetricsOverride', { width: 390, height: 844, deviceScaleFactor: 2, mobile: true, screenWidth: 390, screenHeight: 844 });
    await cdp.send('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 5 });
    const pages = ['overview', 'usage', 'system', 'settings'];
    const out = [];
    const problems = [];
    for (const p of pages) {
      const ok = await navigate(cdp, `${args.baseUrl}/${p}`);
      await sleep(p === 'overview' ? 4500 : 1800);
      const s = await probeSummary(cdp);
      const f = await shot(cdp, `mobile-${p}`);
      out.push({
        page: p, navigated: ok, title: s.title, appChildren: s.appChildren,
        scrollW: s.scrollW, innerW: s.innerW,
        horizontalOverflow: s.scrollW > s.innerW + 2,
        screenshot: f ? path.basename(f) : null,
      });
      if (!ok || s.appChildren <= 0) problems.push(`${p}: did not render`);
      if (!/TokenMonitor/.test(s.title || '')) problems.push(`${p}: title=${s.title}`);
    }
    // SSE at mobile viewport on overview
    await navigate(cdp, `${args.baseUrl}/overview`);
    await sleep(4500);
    const s = await probeSummary(cdp);
    const rec = s.records[s.records.length - 1];
    const sseOk = !!rec && rec.readyState === 1 && (rec.counts.hello || 0) >= 1;
    if (!sseOk) problems.push('SSE not healthy at mobile viewport');
    // restore desktop metrics
    await cdp.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
    await cdp.send('Emulation.setTouchEmulationEnabled', { enabled: false });
    const overflow = out.filter((o) => o.horizontalOverflow).map((o) => `${o.page}(${o.scrollW}>${o.innerW})`);
    return {
      result: problems.length ? 'PARTIAL' : 'PASS',
      detail: `[SIMULATED viewport 390x844 dsf=2 mobile — NO real phone used] pages=${out.map((o) => o.page + ':' + (o.navigated && o.appChildren > 0 ? 'rendered' : 'BROKEN')).join(',')}; ` +
        `SSE@mobile: ES=${rec?.url} rs=${rec?.readyState} hello=${rec?.counts?.hello ?? 0} live=${rec ? (rec.counts.engine || 0) + (rec.counts.system || 0) + (rec.counts.throughput || 0) + (rec.counts.requests || 0) : 0} lastEventAge=${rec?.lastEventAgeMs ?? null}ms; ` +
        (overflow.length ? `horizontal overflow: ${overflow.join(', ')}` : 'no horizontal overflow on any page'),
      data: { pages: out, sse: rec },
    };
  });
}

async function s12_browser_disconnect(browser) {
  return run('S12', 'browser SSE unexpected disconnect (Fetch.failRequest x2) + backoff recovery', 'REAL', async () => {
    const { cdp } = browser;
    // fresh document with fail budget 2
    const url = `${args.baseUrl}/overview?e2e_fail=2`;
    await cdp.send('Fetch.enable', { patterns: [{ urlPattern: '*://*/api/v1/events*', requestStage: 'Request' }] });
    let paused = 0, failed = 0, continued = 0;
    const onPaused = async (m) => {
      const { requestId, request } = m.params;
      if (!request.url.includes('/api/v1/events')) { await cdp.send('Fetch.continueRequest', { requestId }).catch(() => {}); return; }
      paused++;
      const budget = await evalJS(cdp, 'window.__E2E_SSE_FAIL__ | 0').catch(() => 0);
      if (budget > 0) {
        await evalJS(cdp, 'window.__E2E_SSE_FAIL__ = Math.max(0, (window.__E2E_SSE_FAIL__|0) - 1)').catch(() => {});
        failed++;
        await cdp.send('Fetch.failRequest', { requestId, errorReason: 'Failed' }).catch(() => {});
      } else {
        continued++;
        await cdp.send('Fetch.continueRequest', { requestId }).catch(() => {});
      }
    };
    cdp.onEvent((m) => { if (m.method === 'Fetch.requestPaused') onPaused(m); });
    await navigate(cdp, url);
    // timeline: fail → 1s backoff → fail → 2s backoff → continue → OPEN; give it room
    await sleep(11000);
    await cdp.send('Fetch.disable').catch(() => {});
    const sum = await probeSummary(cdp);
    const recs = sum.records;
    const last = recs[recs.length - 1];
    const totalErrors = recs.reduce((a, r) => a + (r.errors || 0), 0);
    await shot(cdp, 'sse-disconnect-recovered');
    const problems = [];
    if (failed < 2) problems.push(`expected 2 forced failures, CDP failed ${failed}`);
    if (recs.length < 3) problems.push(`expected >=3 EventSource instances (2 failures + recovery), got ${recs.length}`);
    if (!last || last.readyState !== 1) problems.push(`recovered ES readyState=${last?.readyState}`);
    if (!last || (last.counts.hello || 0) < 1) problems.push('recovered ES got no hello');
    if (totalErrors < 2) problems.push(`probe saw ${totalErrors} ES errors, expected >=2`);
    const live = last ? (last.counts.engine || 0) + (last.counts.system || 0) + (last.counts.throughput || 0) + (last.counts.requests || 0) : 0;
    if (live < 1) problems.push('recovered ES got no live events');
    return {
      result: problems.length ? 'PARTIAL' : 'PASS',
      detail: (problems.length ? 'ISSUES: ' + problems.join('; ') + ' || ' : '') +
        `CDP: paused=${paused} failed=${failed} continued=${continued}; ES instances=${recs.length}; errors total=${totalErrors}; ` +
        `recovered: URL=${last?.url} rs=${last?.readyState} hello=${last?.counts?.hello ?? 0} snapshot=${last?.counts?.snapshot ?? 0} live=${live} lastEventAge=${last?.lastEventAgeMs ?? null}ms; ` +
        `instances: ${recs.map((r) => `rs${r.readyState}/err${r.errors}/ev${Object.values(r.counts).reduce((a, b) => a + b, 0)}`).join(' → ')}`,
      data: { cdp: { paused, failed, continued }, records: recs.map((r) => ({ url: r.url, rs: r.readyState, errors: r.errors, counts: r.counts })) },
    };
  });
}

async function s13_browser_relisten(browser) {
  return run('S13', 'browser SSE relisten redial across port switch (both directions)', 'REAL', async () => {
    const { cdp } = browser;
    const P0 = currentPort;
    // R3: reuse S4's resolved alt port; fall back to a dynamic free port when
    // it is taken (same policy as S4 — no outright FAIL on a stale listener).
    let P1 = effectiveAltPort || args.altPort;
    if (P1 === P0 || (await tcpReachable('127.0.0.1', P1))) {
      P1 = await findFreePort([P0, P1]);
    }
    // land on a clean overview document
    const okNav = await navigate(cdp, `${args.baseUrl}/overview`);
    if (!okNav) return { result: 'FAIL', detail: `could not navigate to ${args.baseUrl}/overview (3 attempts)` };
    await sleep(3500);
    const before = await probeSummary(cdp);
    const n0 = before.records.length;
    // switch to P1 — page's ES must receive relisten and redial to :P1
    const sw = await putSettings({ network: { port: P1 } }, [P1]);
    if (sw.port !== P1) return { result: 'FAIL', detail: `PUT port switch: app not on ${P1} (nowOn=${sw.port}, cut=${sw.cut}, status=${sw.status})` };
    await sleep(4000);
    const mid = await probeSummary(cdp);
    // A port switch NAVIGATES the plain-browser page (relisten handler →
    // location.replace), which RESETS window.__E2E_SSE__.records. So read the
    // new page's LAST record, not a slice(n0) of the pre-switch array.
    const midRec = mid.records[mid.records.length - 1];
    // switch back
    const back = await putSettings({ network: { port: P0 } }, [P0]);
    if (back.port !== P0) return { result: 'FAIL', detail: `PUT switch back: app not on ${P0} (nowOn=${back.port}, cut=${back.cut}, status=${back.status})` };
    await sleep(4000);
    const after = await probeSummary(cdp);
    const afterRec = after.records[after.records.length - 1];
    const problems = [];
    // Resolve the relative EventSource URL against the (post-navigation) page
    // origin to get the address actually dialled; the raw rec.url has no port.
    const midResolved = midRec ? new URL(midRec.url, mid.pageOrigin).href : null;
    const afterResolved = afterRec ? new URL(afterRec.url, after.pageOrigin).href : null;
    const midOk = midRec && midResolved.includes(`:${P1}/`) && midRec.readyState === 1 && (midRec.counts.hello || 0) >= 1;
    const afterOk = afterRec && afterResolved.includes(`:${P0}/`) && afterRec.readyState === 1 && (afterRec.counts.hello || 0) >= 1;
    if (!midOk) problems.push(`redial to :${P1} failed: ${midRec ? midResolved + ' rs' + midRec.readyState + ' hello' + (midRec.counts.hello || 0) : 'no new ES'}`);
    if (!afterOk) problems.push(`redial back to :${P0} failed: ${afterRec ? afterResolved + ' rs' + afterRec.readyState + ' hello' + (afterRec.counts.hello || 0) : 'no new ES'}`);
    // page must still be functional (REST + render)
    if (after.appChildren <= 0) problems.push('page root empty after redials');
    await shot(cdp, 'relisten-redial');
    return {
      result: problems.length ? 'PARTIAL' : 'PASS',
      detail: (problems.length ? 'ISSUES: ' + problems.join('; ') + ' || ' : '') +
        `baseUrl now=${after.baseUrl}; redial chain: :${P0} →(relisten/navigate)→ ${midResolved} rs${midRec?.readyState} →(relisten/navigate)→ ${afterResolved} rs${afterRec?.readyState} hello=${afterRec?.counts?.hello ?? 0} live=${afterRec ? (afterRec.counts.engine || 0) + (afterRec.counts.system || 0) + (afterRec.counts.throughput || 0) + (afterRec.counts.requests || 0) : 0} lastEventAge=${afterRec?.lastEventAgeMs ?? null}ms; ES on final page=${after.records.length}`,
      data: { midRec, afterRec, baseUrlAfter: after.baseUrl, midResolved, afterResolved },
    };
  });
}

async function s14_wails() {
  return run('S14', 'Wails native window (process-level evidence; deep checks MANUAL)', 'PARTIAL', async () => {
    const steps = [];
    let pid = null;
    try {
      const out = execSync('tasklist /FI "IMAGENAME eq TokenMonitor.exe" /FO CSV /NH', { encoding: 'utf8', timeout: 8000 });
      const m = out.match(/"TokenMonitor\.exe","(\d+)"/i);
      if (m) pid = parseInt(m[1], 10);
    } catch (e) { steps.push('tasklist failed: ' + e.message); }
    steps.push(`TokenMonitor.exe process: ${pid ? 'RUNNING pid=' + pid : 'NOT FOUND'}`);
    if (!pid) {
      noteManual('Wails window: TokenMonitor.exe not running — start build\\bin\\TokenMonitor.exe (do NOT rebuild) and re-run.');
      return { result: 'FAIL', detail: steps.join(' | '), data: { steps, pid } };
    }
    // Client-side rows: remote port == currentPort ⇒ connection TO the app,
    // grouped by owning PID → process name. NOTE: WebView2's network I/O runs
    // in msedgewebview2.exe (NOT TokenMonitor.exe), so the Wails window's
    // direct-to-:9191 SSE connection shows up under msedgewebview2.exe.
    const byPid = {};
    let totalToPort = 0;
    try {
      const out = execSync('netstat -ano -p TCP', { encoding: 'utf8', timeout: 8000 });
      for (const line of out.split('\n')) {
        if (!line.includes('ESTABLISHED')) continue;
        const cols = line.trim().split(/\s+/);
        if (cols.length < 5) continue;
        const remote = cols[2];
        const pidStr = cols[4];
        const remotePort = parseInt(String(remote).split(':').pop(), 10);
        if (remotePort !== currentPort) continue;
        totalToPort++;
        byPid[pidStr] = (byPid[pidStr] || 0) + 1;
      }
    } catch (e) { steps.push('netstat failed: ' + e.message); }
    const names = {};
    try {
      const tl = execSync('tasklist /FO CSV /NH', { encoding: 'utf8', timeout: 10000 });
      for (const line of tl.split('\n')) {
        const m = line.match(/^"([^"]+)","(\d+)"/);
        if (m) names[m[2]] = m[1];
      }
    } catch { /* ignore */ }
    const breakdown = Object.entries(byPid).map(([p, n]) => `${names[p] || p}(pid ${p})x${n}`).join(', ') || '(none)';
    steps.push(`ESTABLISHED conns TO :${currentPort}: total=${totalToPort} by process: ${breakdown}`);
    const webviewConns = Object.entries(byPid)
      .filter(([p]) => /msedgewebview2/i.test(names[p] || ''))
      .reduce((a, [, n]) => a + n, 0);
    steps.push(`conns from msedgewebview2.exe (Wails WebView2 network process): ${webviewConns} ${webviewConns >= 1 ? '— consistent with the Wails window holding its direct SSE connection' : '(0 — Wails-window SSE not observable at process level; verify manually in the desktop window)'}`);
    const d = await debugStats();
    if (d) steps.push(`debug sse_clients=${d.sse_clients} (global; includes Wails window + any browser)`);
    steps.push('wails.localhost is NOT resolvable by external tools (WebView2-internal) and the assetserver has no TCP listener → external browser cannot verify the window; deep checks need the desktop (screenshot/UIA) — see phase6-e2e-wails-window evidence + report.');
    noteManual('Wails native window: verify IN THE DESKTOP WINDOW that (1) UI renders (no white screen), (2) DevTools shows page origin wails.localhost, (3) the window\'s EventSource URL is the injected ABSOLUTE http://127.0.0.1:9191/api/v1/events (not wails.localhost-relative), (4) badge updates and events flow after a port switch. Harness proves only: process alive + N self-established SSE connections.');
    return {
      result: 'PARTIAL',
      detail: steps.join(' | '),
      data: { steps, pid, totalToPort, byPid, webviewConns },
    };
  });
}

async function s15_restore() {
  return run('S15', 'restore original settings + verify', 'REAL', async () => {
    if (!baseline) return { result: 'FAIL', detail: 'no baseline captured (S1 failed?)' };
    // control plane may be on a stale port if an earlier scenario died mid-switch;
    // resyncPort health-polls the baseline port among candidates and fixes currentPort.
    const synced = await resyncPort([baseline.network.port], 8000);
    if (synced == null) return { result: 'FAIL', detail: `app unreachable on any candidate port (currentPort=${currentPort}, baseline=${baseline.network.port}) — check manually` };
    const patch = {
      demo_mode: baseline.demo_mode,
      engine: { base_url: baseline.engine.base_url },
      network: {
        port: baseline.network.port,
        bind_address: baseline.network.bind_address,
        lan_enabled: baseline.network.lan_enabled,
      },
    };
    const r = await putSettings(patch, [baseline.network.port]);
    if (r.port == null) return { result: 'FAIL', detail: 'restore PUT: app unreachable after PUT on any candidate port' };
    if (r.cut) { /* restore may itself relisten (port/bind) — cut response tolerated */ }
    await sleep(800);
    const s = { json: { settings: r.settings } };
    if (!r.settings) return { result: 'FAIL', detail: 'restore PUT: could not read settings back after PUT' };
    const n = s.json?.settings?.network || {};
    const e = s.json?.settings?.engine || {};
    const checks = [
      ['port', n.port, baseline.network.port],
      ['bind_address', n.bind_address, baseline.network.bind_address],
      ['lan_enabled', n.lan_enabled, baseline.network.lan_enabled],
      ['engine.base_url', e.base_url, baseline.engine.base_url],
      ['demo_mode', s.json?.settings?.demo_mode, baseline.demo_mode],
    ];
    const bad = checks.filter(([, got, want]) => got !== want);
    const detail = bad.length
      ? 'MISMATCH: ' + bad.map(([k, got, want]) => `${k}=${JSON.stringify(got)} want ${JSON.stringify(want)}`).join(', ') +
        ` — manual fix: PUT ${JSON.stringify(patch)}`
      : `restored + verified: port=${n.port} bind=${n.bind_address} lan_enabled=${n.lan_enabled} engine.base_url=${e.base_url} demo_mode=${s.json?.settings?.demo_mode}`;
    return { result: bad.length ? 'FAIL' : 'PASS', detail, data: { checks } };
  });
}

// ---------------------------------------------------------------------------
// evidence writer
// ---------------------------------------------------------------------------
function writeEvidence(browserInfo) {
  const lines = [];
  const L = (s = '') => lines.push(s);
  L(`# TokenMonitor Phase-6 E2E Evidence — ${TS}`);
  L('');
  L(`- Harness: \`scripts/phase6-e2e.mjs\` (Node ${process.version})`);
  L(`- Command: \`node scripts/phase6-e2e.mjs --base-url ${args.baseUrl} --alt-port ${args.altPort}${lanIp ? ' --lan-ip ' + lanIp : ''}\``);
  L(`- Base URL (data plane): ${args.baseUrl}`);
  L(`- Build under test: CURRENT (pre-fix) build as of ${iso(nowMs())} — health version ${healthVersion}`);
  L(`- LAN IP: ${lanIp || '(none discovered)'}`);
  L(`- debug/stats: ${debugAvail ? 'AVAILABLE (TOKENMONITOR_DEBUG=1)' : 'absent (expected on release builds)'}`);
  L(`- Browser: ${browserInfo || 'NOT USED (--no-browser or launch failed)'}`);
  L('');
  L('## Results');
  L('');
  L('| ID | Scenario | Result | Mode | Detail (truncated) |');
  L('|----|----------|--------|------|--------------------|');
  for (const r of results) {
    L(`| ${r.id} | ${r.name} | **${r.result}** | ${r.mode} | ${String(r.detail).replace(/\|/g, '/').replace(/\s+/g, ' ').slice(0, 220)} |`);
  }
  L('');
  const counts = {};
  for (const r of results) counts[r.result] = (counts[r.result] || 0) + 1;
  L(`Totals: ${Object.entries(counts).map(([k, v]) => `${k}=${v}`).join(', ')}`);
  L('');
  L('## Per-scenario detail');
  for (const r of results) {
    L('');
    L(`### ${r.id} — ${r.name} → **${r.result}** [${r.mode}] (${r.ms}ms)`);
    L('```');
    L(String(r.detail));
    L('```');
    if (r.data && Object.keys(r.data).length) {
      L('<details><summary>data</summary>');
      L('```json');
      L(JSON.stringify(r.data, null, 1).slice(0, 6000));
      L('```');
      L('</details>');
    }
  }
  L('');
  L('## Findings / bugs (for owners — harness does NOT fix)');
  if (!findings.length) L('- (none recorded)');
  findings.forEach((f, i) => L(`${i + 1}. ${f}`));
  L('');
  L('## Manual verification required (UNVERIFIABLE from this harness)');
  if (!manual.length) L('- (none)');
  manual.forEach((m, i) => L(`${i + 1}. ${m}`));
  L('');
  L('## Screenshots');
  if (!screenshots.length) L('- (none)');
  screenshots.forEach((s) => L(`- ${path.relative(ROOT, s.file).replace(/\\/g, '/')} — ${s.label}`));
  L('');
  L('## Re-run on the release build');
  L('```');
  L(`node scripts/phase6-e2e.mjs --base-url http://127.0.0.1:9191 --alt-port ${args.altPort}`);
  L('```');
  L('No edits needed. Options: `--lan-ip <ip>` (force LAN IP), `--no-browser` (REST-only), `--headed` (visible browser),');
  L('`--cycles N` (toggle count, default 10), `--browser <path-to-chrome|edge>`, `--keep-browser`.');
  L('Exit code 0 = no FAIL rows; 1 = at least one FAIL.');
  L('');
  L('## Honesty legend');
  L('- **REAL** — actually exercised against the running app.');
  L('- **SIMULATED** — approximated (Basalt offline via dead engine URL; mobile via CDP viewport emulation — NO real phone).');
  L('- **UNVERIFIABLE/PARTIAL** — noted per row; see Manual verification section.');
  const file = path.join(EVIDENCE_DIR, `phase6-e2e-${TS}.md`);
  fs.writeFileSync(file, lines.join('\n'), 'utf8');
  return file;
}

// ---------------------------------------------------------------------------
// main
// ---------------------------------------------------------------------------
async function main() {
  console.log(`TokenMonitor phase-6 E2E harness — ${iso(nowMs())}`);
  console.log(`base-url=${args.baseUrl} alt-port=${args.altPort} cycles=${args.cycles} browser=${args.noBrowser ? 'disabled' : (args.headed ? 'headed' : 'headless')}`);
  console.log('');

  // preflight
  const pre = await httpJSON('GET', args.baseUrl + '/api/v1/health', undefined, 5000);
  if (!pre.ok) {
    console.error(`FATAL: ${args.baseUrl}/api/v1/health → ${pre.status} ${pre.text?.slice(0, 120)}`);
    console.error('Is TokenMonitor running on :9191? Start build\\bin\\TokenMonitor.exe (do NOT rebuild), or pass --base-url.');
    process.exit(2);
  }
  currentPort = null;
  try { currentPort = new URL(args.baseUrl).port ? parseInt(new URL(args.baseUrl).port, 10) : 80; } catch { /* resolved in S1 */ }

  await s1_baseline();
  if (!baseline) {
    console.error('FATAL: baseline capture failed — cannot continue safely (settings restore depends on it).');
    const file = writeEvidence(null);
    console.error(`Evidence: ${file}`);
    process.exit(2);
  }

  await s2_sse_baseline();
  await s3_sse_disconnect();
  await s4_port_switch();
  await s5_bind_switch();
  await s6_lan_toggle();
  await s7_basalt_offline();
  await s8_collector_hifreq();

  let browser = null;
  let browserInfo = null;
  if (!args.noBrowser) {
    try {
      browser = await launchBrowser();
      await browser.cdp.send('Page.enable');
      await browser.cdp.send('Runtime.enable');
      await browser.cdp.send('Page.addScriptToEvaluateOnNewDocument', { source: PROBE_SCRIPT });
      await browser.cdp.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
      browserInfo = `self-launched Chrome/Edge (CDP), ${args.headed ? 'headed' : 'headless=new'}, profile=${path.basename(browser.ud)}`;
      console.log(`Browser launched: ${browserInfo}`);
    } catch (e) {
      browserInfo = `LAUNCH FAILED: ${e.message}`;
      noteManual(`Browser scenarios could not run: ${e.message}. Re-run with --browser <path> or --headed, or verify pages manually.`);
    }
  } else {
    browserInfo = 'disabled (--no-browser)';
    noteManual('Browser scenarios skipped (--no-browser). Re-run without the flag for S9–S13.');
  }

  if (browser) {
    try { await s9_browser_desktop(browser); } catch (e) { results.push({ id: 'S9', name: 'browser desktop', result: 'FAIL', mode: 'REAL', detail: 'EXCEPTION: ' + e.message, ms: 0 }); }
    try { await s10_browser_hosts(browser); } catch (e) { results.push({ id: 'S10', name: 'browser hosts', result: 'FAIL', mode: 'REAL', detail: 'EXCEPTION: ' + e.message, ms: 0 }); }
    try { await s11_mobile(browser); } catch (e) { results.push({ id: 'S11', name: 'mobile viewport', result: 'FAIL', mode: 'SIMULATED', detail: 'EXCEPTION: ' + e.message, ms: 0 }); }
    try { await s12_browser_disconnect(browser); } catch (e) { results.push({ id: 'S12', name: 'browser SSE disconnect', result: 'FAIL', mode: 'REAL', detail: 'EXCEPTION: ' + e.message, ms: 0 }); }
    try { await s13_browser_relisten(browser); } catch (e) { results.push({ id: 'S13', name: 'browser relisten redial', result: 'FAIL', mode: 'REAL', detail: 'EXCEPTION: ' + e.message, ms: 0 }); }
  } else {
    for (const [id, name, mode] of [['S9', 'browser @ 127.0.0.1 origin', 'REAL'], ['S10', 'browser @ localhost+LAN origins', 'REAL'], ['S11', 'mobile viewport', 'SIMULATED'], ['S12', 'browser SSE disconnect', 'REAL'], ['S13', 'browser relisten redial', 'REAL']]) {
      results.push({ id, name, result: 'SKIP', mode, detail: 'browser unavailable', ms: 0 });
    }
  }

  await s14_wails();

  // restore (always)
  await s15_restore();

  if (browser) {
    if (args.keepBrowser) {
      console.log(`Keeping browser open (profile ${browser.ud}); kill when done: taskkill /PID ${browser.proc.pid} /T /F`);
    } else {
      try { browser.cdp.close(); } catch { /* ignore */ }
      try { browser.proc.kill(); } catch { /* ignore */ }
      setTimeout(() => { try { browser.proc.kill('SIGKILL'); } catch { /* ignore */ } fs.rmSync(browser.ud, { recursive: true, force: true }); }, 1500);
    }
  }

  // evidence + summary
  const file = writeEvidence(browserInfo);
  console.log('');
  console.log('================ SUMMARY ================');
  for (const r of results) {
    console.log(`${r.result.padEnd(8)} ${r.id}  [${r.mode}]  ${r.name}`);
  }
  const fails = results.filter((r) => r.result === 'FAIL').length;
  console.log(`==========================================`);
  console.log(`Evidence: ${file}`);
  console.log(`Screenshots: ${screenshots.length} in ${EVIDENCE_DIR}`);
  if (findings.length) { console.log(''); console.log('FINDINGS:'); findings.forEach((f, i) => console.log(` ${i + 1}. ${f.slice(0, 300)}`)); }
  process.exit(fails > 0 ? 1 : 0);
}

main().catch((e) => {
  console.error('HARNESS EXCEPTION: ' + (e && e.stack || e));
  try { const f = writeEvidence(null); console.error('Evidence: ' + f); } catch { /* ignore */ }
  process.exit(2);
});
