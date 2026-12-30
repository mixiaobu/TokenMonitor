// Standalone SSE reader for the part5 abnormal-scenario harness.
// Uses Node's global (undici) fetch, which truly streams a text/event-stream
// body via res.body.getReader() — unlike the ego-browser fetch.browser bridge,
// which buffers and never resolves for an open-ended SSE connection.
//
// Usage: node sse-reader.mjs <port> <durationMs> <slowMs> <outFile>
//   slowMs>0 simulates a slow consumer (sleeps between reads so the hub's
//   per-client channel buffer fills and broadcastLocked drops frames).
// Writes { port, dur, slowMs, count, events:[{event,t,dataLen}] } to outFile.
const [, , portArg, durArg, slowArg, outFile] = process.argv;
const port = parseInt(portArg, 10);
const dur = parseInt(durArg, 10);
const slowMs = parseInt(slowArg, 10) || 0;

const fs = await import('node:fs');
const ctrl = new AbortController();
const killer = setTimeout(() => ctrl.abort(), dur);
const t0 = Date.now();
const events = [];
let status = 0;
let err = '';

try {
  const res = await fetch(`http://127.0.0.1:${port}/api/v1/events`, {
    signal: ctrl.signal,
    headers: { Accept: 'text/event-stream' },
  });
  status = res.status;
  const reader = res.body.getReader();
  const dec = new TextDecoder();
  let buf = '';
  // eslint-disable-next-line no-constant-condition
  while (true) {
    const { value, done } = await reader.read();
    if (done) break;
    buf += dec.decode(value, { stream: true });
    let idx;
    while ((idx = buf.indexOf('\n\n')) >= 0) {
      const raw = buf.slice(0, idx);
      buf = buf.slice(idx + 2);
      const ev = { event: 'message', data: '' };
      for (const line of raw.split('\n')) {
        if (line.startsWith('event:')) ev.event = line.slice(6).trim();
        else if (line.startsWith('data:')) ev.data += line.slice(5).replace(/^\s/, '');
      }
      events.push({ event: ev.event, t: Date.now() - t0, dataLen: ev.data.length });
    }
    if (slowMs) await new Promise(r => setTimeout(r, slowMs));
  }
} catch (e) {
  err = String(e && e.message || e).slice(0, 120); // AbortError on timeout is expected
}

clearTimeout(killer);
const payload = { port, dur, slowMs, status, count: events.length, err, events };
fs.writeFileSync(outFile, JSON.stringify(payload));