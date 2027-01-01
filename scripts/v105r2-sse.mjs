// v105r2-sse.mjs — SSE disconnect/recovery stability driver (Agent E, v1.0.5 R2 §3).
//
// 20 rounds in two methods (both recorded in the report):
//   RST rounds (first --rst-rounds): client-side abrupt kill. Open a raw SSE
//     stream, consume hello + a few live frames, destroy the socket (RST on
//     Windows), then open a fresh stream and require hello+snapshot+live frame.
//   RELISTEN rounds (the rest): server-side induced disconnect. Open a stream
//     on the current port, PUT /settings {network:{port: alt}} (relisten drains
//     the old listener), require the old stream to see the relisten frame or
//     close, then a fresh stream on the alt port must get hello+snapshot+live.
//     Switch back before the next round.
// If GET /api/v1/debug/sse exists (Agent B's hub counters) each round also
// records connections_total delta (must be +1 per reconnect) and dropped_frames.
//
// Usage:
//   node scripts/v105r2-sse.mjs --base-url http://127.0.0.1:9198 --rounds 20 `
//       --rst-rounds 10 --out shots/v105r2-stability/sse20.json
import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';

// Silent-death hardening: uncaught async noise (undici parser assertions on
// abrupt socket closes) must not kill the run without a trace, and the JSON
// report is rewritten after EVERY round so a mid-run death still leaves
// partial results the PS gate can inspect (round count check).
process.on('uncaughtException', (e) => {
  const stack = String((e && e.stack) || '');
  if (e && e.code === 'ERR_ASSERTION' && (stack.includes('Parser.finish') || stack.includes('onHttpSocketEnd'))) {
    console.warn('[ignore] undici connection-close parser assertion noise');
    return;
  }
  console.error('[uncaughtException]', stack.split('\n').slice(0, 3).join(' | '));
});
process.on('unhandledRejection', (e) => {
  const stack = String((e && (e.stack || e.message)) || e);
  if (String((e && e.code) || '') === 'ERR_ASSERTION' && (stack.includes('Parser.finish') || stack.includes('onHttpSocketEnd'))) return;
  console.warn('[unhandledRejection]', stack.split('\n')[0]);
});

const args = process.argv.slice(2);
const argOf = (name, dflt) => {
  const i = args.indexOf('--' + name);
  return i >= 0 && args[i + 1] && !args[i + 1].startsWith('--') ? args[i + 1] : dflt;
};
const BASE = argOf('base-url', 'http://127.0.0.1:9198');
const ROUNDS = Number(argOf('rounds', 20));
const RST_ROUNDS = Number(argOf('rst-rounds', 10));
const OUT = argOf('out', '');

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const [baseHost, basePortStr] = BASE.replace(/^http:\/\//, '').split(':');
const basePort = Number(basePortStr);
const altPort = basePort + 1;

function httpJSON(method, url, body) {
  return new Promise((resolve, reject) => {
    const u = new URL(url);
    const data = body ? JSON.stringify(body) : null;
    const req = http.request({
      hostname: u.hostname, port: u.port, path: u.pathname + u.search, method,
      headers: data ? { 'Content-Type': 'application/json', 'Content-Length': Buffer.byteLength(data) } : {},
      timeout: 10000,
    }, (res) => {
      let buf = '';
      res.on('data', (d) => (buf += d));
      res.on('end', () => {
        let json = null;
        try { json = JSON.parse(buf); } catch { /* non-json */ }
        resolve({ status: res.statusCode, json, text: buf });
      });
    });
    req.on('error', (e) => resolve({ status: 0, json: null, text: String(e.message || e), cut: true }));
    req.on('timeout', () => { req.destroy(); });
    if (data) req.write(data);
    req.end();
  });
}

// Raw SSE client: counts frames by event name, tracks hello/snapshot/relisten,
// resolves waiters. destroy() = abrupt socket kill (RST).
function openSSE(port) {
  const st = {
    port, frames: 0, byName: {}, hello: false, snapshot: false,
    relistens: 0, lastEventAt: 0, closed: false, closedReason: null, errors: 0,
    req: null,
  };
  const url = `http://127.0.0.1:${port}/api/v1/events`;
  const req = http.get(url, { timeout: 15000 }, (res) => {
    if (res.statusCode !== 200) { st.closed = true; st.closedReason = 'status=' + res.statusCode; return; }
    let buf = '';
    let eventName = 'message';
    res.setEncoding('utf8');
    res.on('data', (chunk) => {
      buf += chunk;
      let idx;
      while ((idx = buf.indexOf('\n')) >= 0) {
        const line = buf.slice(0, idx).replace(/\r$/, '');
        buf = buf.slice(idx + 1);
        if (line.startsWith('event:')) eventName = line.slice(6).trim();
        else if (line.startsWith('data:')) {
          st.frames++;
          st.byName[eventName] = (st.byName[eventName] || 0) + 1;
          st.lastEventAt = Date.now();
          if (eventName === 'hello') st.hello = true;
          if (eventName === 'snapshot') st.snapshot = true;
          if (eventName === 'relisten') st.relistens++;
          eventName = 'message';
        } else if (line === '') {
          eventName = 'message';
        }
      }
    });
    res.on('end', () => { if (!st.closed) { st.closed = true; st.closedReason = 'end'; } });
    res.on('error', (e) => { st.errors++; if (!st.closed) { st.closed = true; st.closedReason = 'err:' + String(e.message || e).slice(0, 60); } });
  });
  req.on('error', (e) => { st.errors++; if (!st.closed) { st.closed = true; st.closedReason = 'req:' + String(e.message || e).slice(0, 60); } });
  req.on('timeout', () => { req.destroy(); });
  st.req = req;
  st.destroy = () => { try { req.destroy(); } catch { /* ignore */ } st.closed = true; st.closedReason = st.closedReason || 'destroy'; };
  return st;
}

async function waitUntil(pred, timeoutMs, intervalMs = 150) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (await pred()) return true;
    await sleep(intervalMs);
  }
  return false;
}

async function sseDebug() {
  const r = await httpJSON('GET', BASE + '/api/v1/debug/sse');
  return r.status === 200 && r.json ? r.json : null;
}

const summary = {
  base: BASE, rounds: ROUNDS, rstRounds: RST_ROUNDS, method: {
    rst: 'client-side abrupt socket destroy (RST); fresh stream must get hello+snapshot+live frame within 8s',
    relisten: 'server-side induced: PUT /settings port -> alt (old listener drained); old stream must see relisten frame or close; fresh stream on alt port must get hello+snapshot+live; switch back',
  },
  rounds: [], debugSseAvailable: false, pass: true,
};

const d0 = await sseDebug();
if (d0) summary.debugSseAvailable = true;

// The app's CURRENT port: relisten rounds move it; a failed switch-back must
// not leave the next round dialing the dead port, so track wherever the app
// actually is (re-checked by health before each round).
let currentPort = basePort;
const portUrl = (p) => `http://127.0.0.1:${p}`;
async function healthOn(p) {
  const h = await httpJSON('GET', `${portUrl(p)}/api/v1/health`);
  return h.status === 200;
}

for (let i = 1; i <= ROUNDS; i++) {
  const kind = i <= RST_ROUNDS ? 'rst' : 'relisten';
  const rec = { round: i, kind, ok: false, notes: [] };
  const dbgBefore = summary.debugSseAvailable ? await sseDebug() : null;
  // reconcile currentPort before the round (cheap; keeps rounds independent)
  if (!(await healthOn(currentPort))) {
    if (await healthOn(basePort)) currentPort = basePort;
    else if (await healthOn(altPort)) currentPort = altPort;
    else { rec.ok = false; rec.notes.push('FATAL: app unhealthy on both ports'); summary.rounds.push(rec); summary.pass = false; continue; }
  }
  const appBase = portUrl(currentPort);

  if (kind === 'rst') {
    const a = openSSE(currentPort);
    const gotHello = await waitUntil(() => a.hello, 8000);
    await waitUntil(() => a.frames >= 4, 5000);
    const framesBefore = a.frames;
    a.destroy(); // abrupt kill
    await sleep(700);
    const h = await httpJSON('GET', appBase + '/api/v1/health');
    const b = openSSE(currentPort);
    const recovered = await waitUntil(() => b.hello && b.snapshot, 8000);
    const liveOk = await waitUntil(() => b.frames > (b.byName.hello ? 1 : 0) + (b.byName.snapshot ? 1 : 0), 8000);
    await sleep(300);
    const dbgAfter = summary.debugSseAvailable ? await sseDebug() : null;
    b.destroy();
    rec.framesBefore = framesBefore;
    rec.port = currentPort;
    rec.healthAfterRst = h.status;
    rec.recovered = recovered;
    rec.liveAfterRecover = liveOk;
    rec.oldStreamClosed = a.closed;
    if (dbgBefore && dbgAfter) rec.connectionsDelta = dbgAfter.connections_total - dbgBefore.connections_total;
    rec.ok = gotHello && h.status === 200 && recovered && liveOk;
    rec.notes.push(`A:hello=${gotHello} frames=${framesBefore}; B:recovered=${recovered} live=${liveOk}; health=${h.status}`);
  } else {
    // relisten round: open on the app's CURRENT port, switch to the other
    // port, then switch back to basePort (the round's fixed reference).
    const otherPort = currentPort === basePort ? altPort : basePort;
    const a = openSSE(currentPort);
    const gotHello = await waitUntil(() => a.hello, 8000);
    await waitUntil(() => a.frames >= 3, 5000);
    const putRes = await httpJSON('PUT', appBase + '/api/v1/settings', { network: { port: otherPort } });
    // old stream: relisten frame or close (drain closes it)
    const oldNotified = await waitUntil(() => a.relistens > 0 || a.closed, 6000);
    const moved = await waitUntil(() => healthOn(otherPort), 8000, 400);
    const b = openSSE(otherPort);
    const recovered = await waitUntil(() => b.hello && b.snapshot, 8000);
    const liveOk = await waitUntil(() => b.frames > 2, 8000);
    await sleep(300);
    const dbgAfter = summary.debugSseAvailable ? await sseDebug() : null;
    b.destroy();
    // switch back to basePort (PUT goes to the CURRENT port = otherPort)
    const backRes = await httpJSON('PUT', portUrl(otherPort) + '/api/v1/settings', { network: { port: basePort } });
    const backOk = await waitUntil(() => healthOn(basePort), 8000, 400);
    const dbgEnd = summary.debugSseAvailable ? await sseDebug() : null;
    a.destroy();
    rec.putStatus = putRes.status;
    rec.putCut = !!putRes.cut;
    rec.fromPort = currentPort;
    rec.toPort = otherPort;
    rec.oldNotified = oldNotified;
    rec.oldClosedReason = a.closedReason;
    rec.movedToAlt = moved;
    rec.recovered = recovered;
    rec.liveAfterRecover = liveOk;
    rec.backStatus = backRes.status;
    rec.backOk = backOk;
    currentPort = backOk ? basePort : otherPort;
    if (dbgBefore && dbgAfter) rec.connectionsDelta = dbgAfter.connections_total - dbgBefore.connections_total;
    if (dbgEnd) rec.droppedFramesEnd = dbgEnd.dropped_frames;
    rec.ok = gotHello && oldNotified && moved && recovered && liveOk && backOk;
    rec.notes.push(`put=${putRes.status}(cut=${!!putRes.cut}) oldNotified=${oldNotified}(${a.closedReason || 'open'}) moved=${moved} recovered=${recovered} live=${liveOk} back=${backRes.status}/${backOk} port ${currentPort === basePort ? otherPort : currentPort}->${currentPort}`);
    if (!backOk) { rec.notes.push('WARN: switch-back failed; next rounds track the live port'); summary.pass = false; }
  }

  summary.rounds.push(rec);
  summary.pass = summary.pass && rec.ok;
  console.log(`  sse round ${i}/${ROUNDS} [${kind}] ${rec.ok ? 'OK' : 'FAIL'} :: ${rec.notes.join('; ')}`);
  if (OUT) {
    try {
      fs.mkdirSync(path.dirname(path.resolve(OUT)), { recursive: true });
      fs.writeFileSync(path.resolve(OUT), JSON.stringify(summary, null, 1));
    } catch { /* transient */ }
  }
}

if (OUT) {
  fs.mkdirSync(path.dirname(path.resolve(OUT)), { recursive: true });
  fs.writeFileSync(path.resolve(OUT), JSON.stringify(summary, null, 1));
  console.log('written: ' + OUT);
}
console.log(`sse: rounds=${ROUNDS} pass=${summary.pass}`);
process.exit(summary.pass ? 0 : 1);
