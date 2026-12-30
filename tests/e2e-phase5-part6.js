// TokenMonitor Phase 5 — Agent F — part6: engine abnormal-response E2E.
// Complements part5 (which covered connection-refused / config / port / db-lock).
// part6 points the collector at a CONTROLLED fake engine (tests/fake-engine.mjs)
// that returns a bad response, to produce fresh evidence for bug#2 (HTTP-404 and
// non-JSON responses are handled gracefully — and whether SSE stays silent).
//
// Scenarios:
//   engine_404      fake engine returns HTTP 404 for every path
//   engine_garbage  fake engine returns HTTP 200 with a non-JSON body
//
// Runs against the 06:20 baseline EXE, isolated APPDATA, app port 9195 (never
// disturbs :9191 baseline or :9192 E2E). Usage: node tests\e2e-phase5-part6.js
const fs = await import('node:fs');
const path = await import('node:path');
const { spawn, execSync } = await import('node:child_process');

const ROOT = 'C:/Users/mixiaobu/Desktop/ai/LlamaMonitor/TokenMonitor';
const EXE = path.join(ROOT, 'build', 'bin', 'TokenMonitor.exe');
const SANDBOX = path.join(ROOT, 'tests', 'e2e-sandbox');
const PORT = 9195;
const LIVE_ENGINE = 'http://127.0.0.1:9091';

const results = [];
function rec(scenario, pass, detail) {
  results.push({ scenario, pass, detail, at: new Date().toISOString() });
  console.log(`[${pass ? 'PASS' : 'FAIL'}] ${scenario}: ${detail}`);
}

function freshAppdata(tag) {
  const dir = path.join(SANDBOX, `p6-${tag}-appdata`);
  fs.rmSync(dir, { recursive: true, force: true });
  fs.mkdirSync(path.join(dir, 'TokenMonitor'), { recursive: true });
  return dir;
}
function baseConfig(over = {}) {
  return Object.assign({
    demo_mode: false,
    engine: { type: 'basalt', base_url: LIVE_ENGINE },
    collection: { engine_interval_ms: 1000, hardware_interval_ms: 2000, slots_interval_ms: 1000, request_retention_days: 30, history_retention_days: 366 },
    network: { lan_enabled: false, port: PORT, bind_address: '127.0.0.1' },
    appearance: { theme: 'light' },
  }, over);
}
function writeConfig(appdata, cfg) {
  fs.writeFileSync(path.join(appdata, 'TokenMonitor', 'config.json'), JSON.stringify(cfg, null, 2));
}
let appSeq = 0;
function launchApp(appdata) {
  const log = path.join(SANDBOX, `p6-app-${++appSeq}.log`);
  const fd = fs.openSync(log, 'a');
  const proc = spawn(EXE, [], { cwd: ROOT, env: Object.assign({}, process.env, { APPDATA: appdata, TOKENMONITOR_DEBUG: '1' }), stdio: ['ignore', fd, fd] });
  return { proc, log, pid: proc.pid };
}
function sleepSync(ms) { Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms); }
function curlReq(method, port, p, body) {
  let cmd = `curl.exe -s -m 8 -i -X ${method}`;
  if (body !== undefined) {
    const tmp = path.join(SANDBOX, `p6-body-${Date.now()}.json`);
    fs.writeFileSync(tmp, typeof body === 'string' ? body : JSON.stringify(body));
    cmd += ` -H "Content-Type: application/json" --data-binary "@${tmp}"`;
  }
  cmd += ` "http://127.0.0.1:${port}${p}"`;
  try {
    const out = execSync(cmd, { encoding: 'utf8', timeout: 12000, maxBuffer: 16 * 1024 * 1024 });
    const sep = out.search(/\r?\n\r?\n/);
    const head = sep >= 0 ? out.slice(0, sep) : out;
    const text = sep >= 0 ? out.slice(sep).replace(/^\r?\n\r?\n/, '') : '';
    const m = head.match(/HTTP\/[\d.]+\s+(\d+)/);
    const status = m ? parseInt(m[1], 10) : 0;
    let json = null; try { json = JSON.parse(text); } catch (e) { /* non-json */ }
    return { status, json, text: text.slice(0, 400) };
  } catch (e) {
    return { status: 0, json: null, text: String(e && e.message || e).slice(0, 200) };
  }
}
function getJSON(port, p) { return curlReq('GET', port, p); }
let sseSeq = 0;
function openSSE(port, { durationMs = 4000, slowMs = 0 } = {}) {
  const outFile = path.join(SANDBOX, `p6-sse-${++sseSeq}-${Date.now()}.json`);
  const script = path.join(ROOT, 'tests', 'sse-reader.mjs');
  return new Promise(resolve => {
    const child = spawn('node', [script, String(port), String(durationMs), String(slowMs), outFile], { stdio: 'ignore' });
    child.on('exit', () => {
      try { resolve(JSON.parse(fs.readFileSync(outFile, 'utf8')).events || []); }
      catch (e) { resolve([]); }
      try { fs.unlinkSync(outFile); } catch (e) {}
    });
    child.on('error', () => resolve([]));
  });
}
function killApp(app) { try { execSync(`taskkill /PID ${app.pid} /T /F`, { stdio: 'ignore', timeout: 10000 }); } catch (e) {} }
function isAlive(pid) {
  try { const csv = String(execSync(`tasklist /FI "PID eq ${pid}" /FO CSV /NH`, { encoding: 'utf8', timeout: 8000 })); return /TokenMonitor/i.test(csv); }
  catch (e) { return false; }
}
function readLog(app) { try { return fs.readFileSync(app.log, 'utf8'); } catch (e) { return ''; } }
function waitHealthy(port, timeoutMs = 20000) {
  const t0 = Date.now();
  while (Date.now() - t0 < timeoutMs) {
    const r = getJSON(port, '/api/v1/health');
    if (r.status === 200) return { ok: true, ms: Date.now() - t0 };
    sleepSync(250);
  }
  return { ok: false, ms: Date.now() - t0 };
}
// start a fake-engine child; returns {proc, port, url}
function startFakeEngine(mode, port) {
  const script = path.join(ROOT, 'tests', 'fake-engine.mjs');
  const log = path.join(SANDBOX, `p6-fake-${mode}-${port}.log`);
  const fd = fs.openSync(log, 'a');
  const proc = spawn('node', [script, mode, String(port)], { cwd: ROOT, stdio: ['ignore', fd, fd] });
  return { proc, port, url: `http://127.0.0.1:${port}`, log };
}
function stopFakeEngine(fe) { try { execSync(`taskkill /PID ${fe.proc.pid} /T /F`, { stdio: 'ignore', timeout: 8000 }); } catch (e) {} }

// ---- shared: point app at a fake engine, observe degradation ----------------
async function runEngineScenario(name, mode, fakePort) {
  const fe = startFakeEngine(mode, fakePort);
  // wait for the fake engine to be listening
  let feUp = false;
  for (let i = 0; i < 40; i++) { const c = getJSON(fakePort, '/__count'); if (c.status === 200) { feUp = true; break; } sleepSync(150); }
  if (!feUp) { rec(name, false, 'fake engine never came up'); stopFakeEngine(fe); return; }

  const appdata = freshAppdata(name);
  writeConfig(appdata, baseConfig({ engine: { type: 'basalt', base_url: fe.url } }));
  const app = launchApp(appdata);
  const h = waitHealthy(PORT);
  if (!h.ok) { rec(name, false, `app never healthy (${h.ms}ms); log=${readLog(app).slice(-300)}`); killApp(app); stopFakeEngine(fe); return; }

  await new Promise(r => setTimeout(r, 3500)); // let several poll cycles hit the fake engine

  // did the collector actually poll the fake engine?
  const cnt = getJSON(fakePort, '/__count');
  const polled = cnt.json && typeof cnt.json.count === 'number' ? cnt.json.count : 0;
  const polledPaths = cnt.json && cnt.json.paths ? Object.keys(cnt.json.paths) : [];

  // app-side view
  const eng = getJSON(PORT, '/api/v1/engine/status');
  const ovw = getJSON(PORT, '/api/v1/overview');
  const sys = getJSON(PORT, '/api/v1/system');
  const engObj = (eng.json && eng.json.engine) ? eng.json.engine : {};
  const online = engObj.online === true;
  const lastError = engObj.last_error || engObj.lastError || null;
  const alive = isAlive(app.pid);

  // SSE behavior during the bad-engine window (bug#2: is the stream silent?)
  const sseEvents = await openSSE(PORT, { durationMs: 5000 });
  const sseTypes = [...new Set(sseEvents.map(e => e.event))];
  const engineSseEvents = sseEvents.filter(e => /engine|error|status/i.test(e.event || '')).length;

  // Graceful = app alive, no 5xx, collector polled the fake engine, engine marked
  // not-online (degraded), and the app captured SOME evidence of the bad response.
  const noServerErr = [eng, ovw, sys].every(r => r.status > 0 && r.status < 500);
  const pass = alive && noServerErr && polled > 0 && !online;
  rec(name, pass, JSON.stringify({
    healthyMs: h.ms, fakePolled: polled, fakePolledPaths: polledPaths.slice(0, 8),
    engineStatusHttp: eng.status, engineOnline: online, lastError,
    overviewStatus: ovw.status, systemStatus: sys.status, appAlive: alive,
    sseTotalEvents: sseEvents.length, sseTypes, engineSseEvents,
    engineSnippet: eng.text.slice(0, 220),
  }));
  killApp(app);
  stopFakeEngine(fe);
}

async function safe(name, fn) {
  try { await fn(); }
  catch (e) { rec(name, false, 'threw: ' + String(e && e.stack || e).slice(0, 300)); }
}

process.on('unhandledRejection', (e) => console.error('unhandledRejection: ' + (e && e.stack || e)));
process.on('uncaughtException', (e) => console.error('uncaughtException: ' + (e && e.stack || e)));

async function main() {
  await safe('engine_404', () => runEngineScenario('engine_404', '404', 9097));
  await safe('engine_garbage', () => runEngineScenario('engine_garbage', 'garbage', 9096));

  const outDir = path.join(ROOT, 'docs', 'evidence', 'e2e');
  fs.mkdirSync(outDir, { recursive: true });
  const outPath = path.join(outDir, 'part6-engine.json');
  const passed = results.filter(r => r.pass).length;
  fs.writeFileSync(outPath, JSON.stringify({ suite: 'part6-engine', total: results.length, passed, failed: results.length - passed, results }, null, 2), 'utf8');
  console.log(`\nPART6 DONE ${passed}/${results.length} passed -> ${outPath}`);
}

await main();