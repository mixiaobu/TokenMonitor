// v105r3-theme-latency.mjs — measure the PUT theme -> SSE settings_changed chain
// latency for a running TokenMonitor instance (Agent E, R3 native-shot forensics).
//
// Why this exists: the R2 native capture script labeled shots by the theme it
// had JUST PUT, never verifying what the page rendered. To separate "theme is
// applied asynchronously / too slowly" from "the script never set the theme",
// we measure the server->client propagation: open one SSE stream, PUT dark,
// time the settings_changed arrival, PUT light, time again.
//
// Usage: node v105r3-theme-latency.mjs <port> [initialTheme]
// Prints one JSON line: {ok, darkLatencyMs, lightLatencyMs, events, note}
// Exit 0 = both latencies measured; 1 = SSE never delivered settings_changed.
const port = Number(process.argv[2]);
const initial = process.argv[3] || 'light';
if (!Number.isInteger(port) || port <= 0) {
  console.log(JSON.stringify({ ok: false, note: 'usage: v105r3-theme-latency.mjs <port>' }));
  process.exit(2);
}
const BASE = `http://127.0.0.1:${port}`;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

const res = await fetch(`${BASE}/api/v1/events`, { headers: { Accept: 'text/event-stream' } });
if (res.status !== 200) {
  console.log(JSON.stringify({ ok: false, note: `SSE status ${res.status}` }));
  process.exit(1);
}
const reader = res.body.getReader();
const dec = new TextDecoder();
let buf = '';
const events = []; // {name, at}
let putAt = 0;
let pending = null; // theme name awaiting settings_changed
let resolvePending = null;
(function pump() {
  return reader.read().then(({ done, value }) => {
    if (done) return;
    buf += dec.decode(value, { stream: true });
    let idx;
    while ((idx = buf.indexOf('\n\n')) >= 0) {
      const raw = buf.slice(0, idx); buf = buf.slice(idx + 2);
      if (raw.startsWith(':')) continue;
      let name = 'message';
      for (const line of raw.split('\n')) if (line.startsWith('event:')) name = line.slice(6).trim();
      const at = Date.now();
      events.push({ name, at });
      if (name === 'settings_changed' && pending && resolvePending) {
        const r = resolvePending; resolvePending = null;
        r({ latencyMs: at - putAt, theme: pending, dataTheme: safeDataTheme(raw) });
        pending = null;
      }
    }
    return pump();
  }).catch(() => { /* stream closed */ });
})();
function safeDataTheme(raw) {
  try {
    const m = raw.match(/data:(.*)/);
    if (!m) return null;
    const j = JSON.parse(m[1]);
    return j?.settings?.appearance?.theme ?? null;
  } catch { return null; }
}
async function putTheme(theme, timeoutMs = 8000) {
  pending = theme;
  putAt = Date.now();
  const p = new Promise((r) => { resolvePending = r; setTimeout(() => { if (resolvePending === r) { resolvePending = null; r(null); } }, timeoutMs); });
  await fetch(`${BASE}/api/v1/settings`, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ appearance: { theme } }) });
  return p;
}

// settle on the initial theme, then measure both directions
await putTheme(initial, 10000);
await sleep(300);
const dark = await putTheme('dark');
await sleep(300);
const light = await putTheme('light');
reader.cancel().catch(() => {});

const out = {
  ok: !!(dark && light),
  darkLatencyMs: dark ? dark.latencyMs : null,
  lightLatencyMs: light ? light.latencyMs : null,
  darkEventTheme: dark ? dark.dataTheme : null,
  lightEventTheme: light ? light.dataTheme : null,
  events: events.filter((e) => e.name === 'settings_changed').length,
  note: dark && light ? 'PUT->settings_changed chain measured' : 'settings_changed not observed within timeout',
};
console.log(JSON.stringify(out));
process.exit(out.ok ? 0 : 1);