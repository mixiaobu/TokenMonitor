// v105r2-sse-holder.mjs — long-lived SSE connection holder for the >=2h
// background stability run (Agent E, v1.0.5 R2 §3).
//
// Holds N raw SSE connections to /api/v1/events for the whole background run.
// On close/error it reconnects after a 1s backoff and counts the reconnect.
// Writes a JSON status file every --status-sec seconds (frames, reconnects,
// errors, last-event age) so the PS sampler can read it without blocking.
// Exits after --duration-min minutes (or stays until killed; duration is a
// safety net slightly above the background run length).
//
// Usage:
//   node scripts/v105r2-sse-holder.mjs --base-url http://127.0.0.1:9199 `
//       --streams 2 --status-file tmp/v105r2-bg-sse-status.json --duration-min 130
import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';

const args = process.argv.slice(2);
const argOf = (name, dflt) => {
  const i = args.indexOf('--' + name);
  return i >= 0 && args[i + 1] && !args[i + 1].startsWith('--') ? args[i + 1] : dflt;
};
const BASE = argOf('base-url', 'http://127.0.0.1:9199');
const STREAMS = Number(argOf('streams', 2));
const STATUS_FILE = argOf('status-file', '');
const DURATION_MIN = Number(argOf('duration-min', 130));
const STATUS_SEC = Number(argOf('status-sec', 10));

const [host, portStr] = BASE.replace(/^http:\/\//, '').split(':');
const port = Number(portStr);
const startedAt = Date.now();
const deadline = startedAt + DURATION_MIN * 60 * 1000;

function makeStream(idx) {
  const st = { idx, frames: 0, reconnects: 0, errors: 0, lastEventAt: 0, connectedAt: 0, closedReason: null, req: null };
  function connect() {
    const req = http.get(`http://${host}:${port}/api/v1/events`, { timeout: 30000 }, (res) => {
      if (res.statusCode !== 200) {
        st.errors++;
        st.closedReason = 'status=' + res.statusCode;
        scheduleReconnect();
        return;
      }
      st.connectedAt = Date.now();
      st.closedReason = null;
      let buf = '';
      let eventName = 'message';
      res.setEncoding('utf8');
      res.on('data', (chunk) => {
        buf += chunk;
        let idx2;
        while ((idx2 = buf.indexOf('\n')) >= 0) {
          const line = buf.slice(0, idx2).replace(/\r$/, '');
          buf = buf.slice(idx2 + 1);
          if (line.startsWith('event:')) eventName = line.slice(6).trim();
          else if (line.startsWith('data:')) {
            st.frames++;
            st.lastEventAt = Date.now();
            eventName = 'message';
          }
        }
      });
      res.on('end', () => { scheduleReconnect('end'); });
      res.on('error', (e) => { st.errors++; scheduleReconnect('err:' + String(e.message || e).slice(0, 50)); });
    });
    req.on('error', (e) => { st.errors++; scheduleReconnect('req:' + String(e.message || e).slice(0, 50)); });
    req.on('timeout', () => { req.destroy(); });
    st.req = req;
  }
  let reconnectTimer = null;
  function scheduleReconnect(reason) {
    st.closedReason = reason || st.closedReason;
    if (Date.now() >= deadline) return;
    if (reconnectTimer) return;
    st.reconnects++;
    reconnectTimer = setTimeout(() => { reconnectTimer = null; connect(); }, 1000);
  }
  connect();
  return st;
}

const streams = [];
for (let i = 0; i < STREAMS; i++) streams.push(makeStream(i));

function writeStatus() {
  if (!STATUS_FILE) return;
  const now = Date.now();
  const out = {
    ts: now,
    uptimeMs: now - startedAt,
    streams: streams.map((s) => ({
      idx: s.idx, frames: s.frames, reconnects: s.reconnects, errors: s.errors,
      lastEventAgeMs: s.lastEventAt ? now - s.lastEventAt : -1,
      connected: !s.closedReason, closedReason: s.closedReason,
    })),
  };
  try {
    fs.mkdirSync(path.dirname(path.resolve(STATUS_FILE)), { recursive: true });
    fs.writeFileSync(path.resolve(STATUS_FILE), JSON.stringify(out));
  } catch { /* transient */ }
}

const timer = setInterval(() => {
  writeStatus();
  if (Date.now() >= deadline) {
    clearInterval(timer);
    for (const s of streams) { try { s.req && s.req.destroy(); } catch { /* ignore */ } }
    process.exit(0);
  }
}, STATUS_SEC * 1000);
writeStatus();
console.log(`sse-holder: ${STREAMS} streams -> ${BASE}, status -> ${STATUS_FILE}, duration ${DURATION_MIN}min`);