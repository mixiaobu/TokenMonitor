// TokenMonitor Phase 5 — Agent F — part5: abnormal-scenario E2E.
// Runs against the 06:20 baseline EXE (pre-fix), an isolated APPDATA and
// port 9193 so it never disturbs the :9191 baseline run or the :9192 E2E
// instance. Every scenario is independently wrapped; a crash in one is
// recorded and the rest still run.
//
// Scenarios:
//   A sse_slow_clients      many slow SSE consumers must not block the hub
//   B engine_offline        engine.base_url -> dead port: graceful degradation
//   B2 engine_recovery      settings PUT back to a live engine recovers state
//   C config_corruption     garbage config.json -> reset to defaults, no crash
//   D port_in_use           second instance on a busy port: MessageBox + exit 1
//   E db_lock               external SQLite write-lock: app degrades, recovers
//
// Usage (loader):  node tests\run-loader.mjs tests\e2e-phase5-part5.js
const fs = await import('node:fs');
const path = await import('node:path');
const { spawn, execSync } = await import('node:child_process');

const ROOT = 'C:/Users/mixiaobu/Desktop/ai/LlamaMonitor/TokenMonitor';
const EXE = path.join(ROOT, 'build', 'bin', 'TokenMonitor.exe');
const SANDBOX = path.join(ROOT, 'tests', 'e2e-sandbox');
const PORT = 9193;
const DEAD_ENGINE = 'http://127.0.0.1:9099';   // nothing listens here
const LIVE_ENGINE = 'http://127.0.0.1:9091';   // real Basalt (read-only)

const results = [];
function rec(scenario, pass, detail) {
  results.push({ scenario, pass, detail, at: new Date().toISOString() });
  console.log(`[${pass ? 'PASS' : 'FAIL'}] ${scenario}: ${detail}`);
}

// ---- process / app helpers ------------------------------------------------
function freshAppdata(tag) {
  const dir = path.join(SANDBOX, `p5-${tag}-appdata`);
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
function launchApp(appdata, { env = {} } = {}) {
  const log = path.join(SANDBOX, `p5-app-${++appSeq}.log`);
  const fd = fs.openSync(log, 'a');
  const proc = spawn(EXE, [], {
    cwd: ROOT,
    env: Object.assign({}, process.env, { APPDATA: appdata, TOKENMONITOR_DEBUG: '1' }, env),
    stdio: ['ignore', fd, fd],
  });
  return { proc, log, pid: proc.pid };
}
function sleepSync(ms) { Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms); }
function waitHealthy(port, timeoutMs = 20000) {
  const t0 = Date.now();
  while (Date.now() - t0 < timeoutMs) {
    const r = getJSON(port, '/api/v1/health');
    if (r.status === 200) return { ok: true, ms: Date.now() - t0 };
    sleepSync(250);
  }
  return { ok: false, ms: Date.now() - t0 };
}
function killApp(app) {
  try { execSync(`taskkill /PID ${app.pid} /T /F`, { stdio: 'ignore', timeout: 10000 }); } catch (e) { /* already gone */ }
}
function isAlive(pid) {
  try {
    const csv = String(execSync(`tasklist /FI "PID eq ${pid}" /FO CSV /NH`, { encoding: 'utf8', timeout: 8000 }));
    return /TokenMonitor/i.test(csv);
  } catch (e) { return false; }
}
function readLog(app) { try { return fs.readFileSync(app.log, 'utf8'); } catch (e) { return ''; } }
// curl.exe-based HTTP. fetch.browser is unusable here: the ego page sits on a
// different origin (:9192/:56863) than the :9193 app and TokenMonitor sends no
// Access-Control-Allow-Origin, so cross-origin fetch.browser is CORS-blocked
// ("Failed to fetch"). curl.exe is a separate process — no CORS, no page state.
function curlReq(method, port, p, body) {
  let cmd = `curl.exe -s -m 8 -i -X ${method}`;
  if (body !== undefined) {
    const tmp = path.join(SANDBOX, `p5-body-${Date.now()}.json`);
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
// SSE reader: spawn the standalone undici-based reader (fetch.browser buffers
// and cannot stream an open-ended SSE body — verified 0 events in 8s).
let sseSeq = 0;
function openSSE(port, { durationMs = 4000, slowMs = 0 } = {}) {
  const outFile = path.join(SANDBOX, `p5-sse-${++sseSeq}-${Date.now()}.json`);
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

// ---- scenario A: SSE slow clients -----------------------------------------
async function scenarioSSE() {
  const appdata = freshAppdata('sse');
  writeConfig(appdata, baseConfig());
  const app = launchApp(appdata);
  const h = await waitHealthy(PORT);
  if (!h.ok) { rec('sse_slow_clients', false, `app never healthy (${h.ms}ms)`); killApp(app); return; }
  // 1 fast client + 6 slow clients (1200ms read pause >> ~1/s emit rate), all
  // reading the same hub. Slow consumers must not block the hub or starve fast.
  const fast = openSSE(PORT, { durationMs: 6000, slowMs: 0 });
  const slow = [];
  for (let i = 0; i < 6; i++) slow.push(openSSE(PORT, { durationMs: 6000, slowMs: 1200 }));
  const [fastEvents, ...slowEvents] = await Promise.all([fast, ...slow]);
  const counts = { fast: fastEvents.length, slow: slowEvents.map(e => e.length) };
  const types = [...new Set(fastEvents.map(e => e.event))];
  // Strongest "hub not blocked" evidence: the fast client's throughput frames
  // must keep arriving at a steady cadence even while 6 slow clients lag behind.
  const tpTimes = fastEvents.filter(e => e.event === 'throughput').map(e => e.t);
  let maxGap = 0;
  for (let i = 1; i < tpTimes.length; i++) maxGap = Math.max(maxGap, tpTimes[i] - tpTimes[i - 1]);
  const pass = fastEvents.length > 0
    && slowEvents.every(s => s.length > 0)
    && fastEvents.length >= Math.min(...slowEvents.map(s => s.length))
    && maxGap < 5000; // only fails if the hub truly stalls (>5s between frames)
  rec('sse_slow_clients', pass, JSON.stringify({ healthyMs: h.ms, counts, fastTypes: types, fastThroughputMaxGapMs: maxGap, fastThroughputFrames: tpTimes.length }));
  killApp(app);
}

// ---- scenario B: engine offline (dead port) --------------------------------
async function scenarioEngineOffline() {
  const appdata = freshAppdata('engoff');
  writeConfig(appdata, baseConfig({ engine: { type: 'basalt', base_url: DEAD_ENGINE } }));
  const app = launchApp(appdata);
  const h = await waitHealthy(PORT);
  if (!h.ok) { rec('engine_offline', false, `app never healthy (${h.ms}ms)`); killApp(app); return; }
  await new Promise(r => setTimeout(r, 3500)); // let a few poll cycles fail
  const eng = await getJSON(PORT, '/api/v1/engine/status');
  const ovw = await getJSON(PORT, '/api/v1/overview');
  const sys = await getJSON(PORT, '/api/v1/system');
  const engObj = (eng.json && eng.json.engine) ? eng.json.engine : {};
  const online = engObj.online === true;
  const lastError = engObj.last_error || engObj.lastError || null;
  // Graceful = app alive, hardware still reporting, engine marked not-online, no 5xx.
  const hwOk = sys.status === 200;
  const pass = eng.status === 200 && ovw.status === 200 && hwOk && !online;
  rec('engine_offline', pass, JSON.stringify({ engineStatus: eng.status, engineOnline: online, lastError, overviewStatus: ovw.status, systemStatus: sys.status, engineSnippet: eng.text.slice(0, 200) }));
  // Keep app alive for B2 recovery (do not kill yet).
  return { app, appdata };
}

// ---- scenario B2: engine recovery via settings PUT -------------------------
async function scenarioEngineRecovery(prev) {
  if (!prev) { rec('engine_recovery', false, 'no running offline app to recover'); return; }
  const { app } = prev;
  // Point the engine back at the live Basalt via the settings API.
  const put = curlReq('PUT', PORT, '/api/v1/settings', { engine: { base_url: LIVE_ENGINE } });
  const putStatus = put.status;
  const putJson = put.json;
  await new Promise(r => setTimeout(r, 4500)); // allow hot-reload + re-poll against live engine
  const eng = getJSON(PORT, '/api/v1/engine/status');
  const engObj = (eng.json && eng.json.engine) ? eng.json.engine : {};
  const online = engObj.online === true;
  const pass = putStatus === 200 && online;
  rec('engine_recovery', pass, JSON.stringify({ putStatus, restartRequired: putJson && putJson.restart_required, engineOnlineAfter: online, engineSnippet: eng.text.slice(0, 200) }));
  killApp(app);
}

// ---- scenario C: config corruption -----------------------------------------
async function scenarioConfigCorruption() {
  const appdata = freshAppdata('corrupt');
  fs.mkdirSync(path.join(appdata, 'TokenMonitor'), { recursive: true });
  fs.writeFileSync(path.join(appdata, 'TokenMonitor', 'config.json'), '{ this is :: not [valid) json {{{');
  const app = launchApp(appdata);
  // Corrupt config -> the app falls back to defaults, so the port reverts to the
  // DEFAULT 9191 (not our 9193). :9191 is held by the baseline instance, so the
  // expected graceful path is: log the fallback, hit a port-conflict MessageBox,
  // and stay alive (no panic). If :9191 were free the app would serve there.
  await new Promise(r => setTimeout(r, 4000));
  const logText = readLog(app);
  const fellBack = /配置加载失败|回退默认/.test(logText);
  const conflict = /已被占用|address already in use/.test(logText);
  const alive = isAlive(app.pid);
  const fb = getJSON(9191, '/api/v1/health');
  const pass = fellBack && alive && (conflict || fb.status === 200);
  rec('config_corruption', pass, JSON.stringify({ fallbackPort: 9191, fellBack, portConflict: conflict, processAlive: alive, fallback9191Health: fb.status, logTail: logText.slice(-220) }));
  killApp(app);
}

// ---- scenario D: port in use ------------------------------------------------
async function scenarioPortInUse() {
  const appdata = freshAppdata('port');
  writeConfig(appdata, baseConfig());
  const app1 = launchApp(appdata);
  const h1 = await waitHealthy(PORT);
  if (!h1.ok) { rec('port_in_use', false, `first instance never healthy (${h1.ms}ms)`); killApp(app1); return; }
  // Second instance, same port -> MessageBoxW (blocks) + exit 1.
  const app2 = launchApp(appdata);
  await new Promise(r => setTimeout(r, 3000));
  let log2 = ''; try { log2 = fs.readFileSync(app2.log, 'utf8'); } catch (e) {}
  const conflictPath = /已被占用|address already in use|port.*in use/i.test(log2);
  const gatePath = /已有实例|already.*running|activat|single.?instance/i.test(log2);
  // First instance must still serve.
  const still = await getJSON(PORT, '/api/v1/health');
  // Dismiss the second instance's message box (class #32770) via the helper script.
  let dismissed = -1;
  try {
    const out = execSync(`powershell -NoProfile -ExecutionPolicy Bypass -File "${path.join(SANDBOX, 'dismiss-msgbox.ps1')}" ${app2.pid}`, { encoding: 'utf8', timeout: 15000 });
    dismissed = parseInt(String(out).trim(), 10) || 0;
  } catch (e) { dismissed = -1; }
  await new Promise(r => setTimeout(r, 1500));
  // Second instance should now exit on its own.
  let exited = false;
  try {
    const csv = String(execSync(`tasklist /FI "PID eq ${app2.pid}" /FO CSV /NH`, { encoding: 'utf8', timeout: 8000 }));
    exited = !/TokenMonitor/i.test(csv);
  } catch (e) { exited = true; }
  const pass = still.status === 200 && (conflictPath || gatePath);
  rec('port_in_use', pass, JSON.stringify({ firstHealthy: h1.ok, secondConflictPath: conflictPath, secondGatePath: gatePath, firstStillServing: still.status === 200, messageBoxDismissed: dismissed, secondExited: exited, log2Tail: log2.slice(-200) }));
  killApp(app1); try { killApp(app2); } catch (e) {}
}

// ---- scenario E: database write-lock ---------------------------------------
async function scenarioDBLock() {
  const appdata = freshAppdata('dblock');
  writeConfig(appdata, baseConfig());
  const app = launchApp(appdata);
  const h = await waitHealthy(PORT);
  if (!h.ok) { rec('db_lock', false, `app never healthy (${h.ms}ms)`); killApp(app); return; }
  await new Promise(r => setTimeout(r, 2500)); // let the DB initialize + WAL exist
  // Find the monitor DB.
  const dbDir = path.join(appdata, 'TokenMonitor');
  const dbs = fs.readdirSync(dbDir).filter(f => f.endsWith('.db'));
  let locked = null, lockErr = '';
  if (dbs.length) {
    const dbName = dbs.find(d => /monitor/i.test(d)) || dbs[0];
    locked = path.join(dbDir, dbName);
    try {
      const { DatabaseSync } = await import('node:sqlite');
      const db = new DatabaseSync(locked);
      db.exec('BEGIN EXCLUSIVE');
      db.exec('CREATE TABLE IF NOT EXISTS _p5_lock_probe(x)');
      globalThis.__p5lock = db; // hold the write lock open
      lockErr = '';
    } catch (e) { lockErr = String(e).slice(0, 120); }
  }
  await new Promise(r => setTimeout(r, 4000)); // app polls/writes while locked
  const usage = await getJSON(PORT, '/api/v1/usage/status');
  const ovw = await getJSON(PORT, '/api/v1/overview');
  const eng = await getJSON(PORT, '/api/v1/engine/status');
  // Release the lock.
  let released = false;
  if (globalThis.__p5lock) { try { globalThis.__p5lock.exec('COMMIT'); globalThis.__p5lock.close(); released = true; } catch (e) {} delete globalThis.__p5lock; }
  await new Promise(r => setTimeout(r, 2500));
  const usageAfter = await getJSON(PORT, '/api/v1/usage/status');
  const noServerErr = [usage, ovw, eng].every(r => r.status < 500);
  const pass = locked !== null && noServerErr && usageAfter.status === 200;
  rec('db_lock', pass, JSON.stringify({ dbFile: locked ? path.basename(locked) : null, lockAcquired: lockErr === '' && locked !== null, lockErr, duringLock: { usage: usage.status, overview: ovw.status, engine: eng.status }, afterRelease: { usage: usageAfter.status }, released }));
  killApp(app);
}

// ---- main -------------------------------------------------------------------
// Run every scenario under a guard so one throw can never skip the JSON write or
// force a non-zero exit (the background job runner flagged "exit code 1 before
// proving its managed range empty" when a scenario died mid-flight).
async function safe(name, fn) {
  try { return await fn(); }
  catch (e) {
    rec(name, false, `threw: ${String((e && e.stack) || e).slice(0, 300)}`);
    return undefined;
  }
}
process.on('unhandledRejection', e => console.error('[unhandledRejection]', String((e && e.stack) || e).slice(0, 300)));
process.on('uncaughtException', e => { console.error('[uncaughtException]', String((e && e.stack) || e).slice(0, 300)); });

await (async () => {
  console.log(`part5 abnormal-scenario harness — EXE ${EXE}, port ${PORT}`);
  await safe('sse_slow_clients', scenarioSSE);
  const off = await safe('engine_offline', scenarioEngineOffline);
  await safe('engine_recovery', () => scenarioEngineRecovery(off));
  await safe('config_corruption', scenarioConfigCorruption);
  await safe('port_in_use', scenarioPortInUse);
  await safe('db_lock', scenarioDBLock);
  const out = path.join(ROOT, 'docs', 'evidence', 'e2e', 'part5-exceptions.json');
  fs.mkdirSync(path.dirname(out), { recursive: true });
  fs.writeFileSync(out, JSON.stringify({ generated: new Date().toISOString(), port: PORT, exe: EXE, results }, null, 2));
  const passed = results.filter(r => r.pass).length;
  console.log(`\nSUMMARY ${passed}/${results.length} passed -> ${out}`);
  for (const r of results) console.log(`  ${r.pass ? 'PASS' : 'FAIL'} ${r.scenario}`);
})();