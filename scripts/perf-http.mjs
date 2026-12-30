// perf-http.mjs — Agent F task-4 HTTP latency benchmark (PHASE5).
// Measures per-endpoint latency percentiles (P50/P95/P99/max) against a RUNNING
// TokenMonitor app, sequential keep-alive (undici global fetch). This is the
// independent cross-check of Agent C's HTTP benchmark.
//
// Usage:
//   node perf-http.mjs bench  <port> <outJson> [N]     // warmup + N measured reqs/endpoint
//   node perf-http.mjs sustain <port> <seconds>        // continuous load (for proc sampling)
//
// Endpoints mirror internal/api/phase5_bench_test.go budgets (handlers.go:126-144).
// Writes docs/evidence/perf/perf-http.json (bench) or prints sustain stats.
import fs from 'node:fs';
import path from 'node:path';
import http from 'node:http';

// Low-overhead keep-alive HTTP client. Node's undici fetch() adds a ~13ms
// per-request floor in this environment (curl shows /health ~2ms, fetch ~15ms),
// so we use node:http with a persistent agent for accurate server-side timing.
const agent = new http.Agent({ keepAlive: true, maxSockets: 1, scheduling: 'lifo' });
function hitHttp(ep) {
  return new Promise((resolve, reject) => {
    const t0 = process.hrtime.bigint();
    const req = http.get({ host: '127.0.0.1', port: PORT, path: ep, agent, headers: { Connection: 'keep-alive' } }, (res) => {
      let bytes = 0;
      res.on('data', (c) => { bytes += c.length; });
      res.on('end', () => {
        const t1 = process.hrtime.bigint();
        resolve({ ms: Number(t1 - t0) / 1e6, status: res.statusCode, bytes });
      });
    });
    req.on('error', reject);
    req.setTimeout(8000, () => { req.destroy(new Error('timeout')); });
  });
}

const [, , mode = 'bench', portArg = '9192', arg3 = '', arg4 = ''] = process.argv;
const PORT = parseInt(portArg, 10) || 9192;
const BASE = `http://127.0.0.1:${PORT}`;
const ROOT = path.resolve(path.dirname(new URL(import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')), '..');
const EV = path.join(ROOT, 'docs', 'evidence', 'perf');
fs.mkdirSync(EV, { recursive: true });

const ENDPOINTS = [
  '/api/v1/health',
  '/api/v1/overview',
  '/api/v1/engine/status',
  '/api/v1/system',
  '/api/v1/system/history?metric=gpu_util&window=15m&gpu=0',
  '/api/v1/usage/summary?range=7d',
  '/api/v1/usage/daily',
  '/api/v1/usage/requests',
  '/api/v1/usage/status',
  '/api/v1/usage/hourly',
  '/api/v1/usage/trend?range=7d',
  '/api/v1/engine/throughput?window=1h',
  '/api/v1/settings',
  '/api/v1/settings/network',
];

function pct(sorted, p) {
  if (!sorted.length) return null;
  const idx = Math.min(sorted.length - 1, Math.ceil((p / 100) * sorted.length) - 1);
  return sorted[Math.max(0, idx)];
}
function stats(lat) {
  const s = [...lat].sort((a, b) => a - b);
  const sum = lat.reduce((a, b) => a + b, 0);
  return {
    n: lat.length,
    min_ms: +s[0].toFixed(2),
    p50_ms: +pct(s, 50).toFixed(2),
    p95_ms: +pct(s, 95).toFixed(2),
    p99_ms: +pct(s, 99).toFixed(2),
    max_ms: +s[s.length - 1].toFixed(2),
    mean_ms: +(sum / lat.length).toFixed(2),
  };
}

async function hitOnce(ep) {
  return hitHttp(ep);
}

async function bench(N) {
  const out = { mode: 'bench', port: PORT, base: BASE, n_per_endpoint: N, warmup: 5, started_at: new Date().toISOString(), endpoints: [] };
  for (const ep of ENDPOINTS) {
    // warmup (discard): primes connection pool + app caches
    for (let i = 0; i < 5; i++) { try { await hitOnce(ep); } catch {} }
    const lat = [];
    let statuses = {};
    let errors = 0;
    for (let i = 0; i < N; i++) {
      try {
        const r = await hitOnce(ep);
        lat.push(r.ms);
        statuses[r.status] = (statuses[r.status] || 0) + 1;
      } catch (e) { errors++; }
    }
    const st = stats(lat);
    out.endpoints.push({ endpoint: ep, ...st, statuses, errors });
    console.log(`  ${ep} -> p50=${st.p50_ms}ms p95=${st.p95_ms}ms p99=${st.p99_ms}ms max=${st.max_ms}ms err=${errors}`);
  }
  out.ended_at = new Date().toISOString();
  const outPath = arg3 && arg3.endsWith('.json') ? arg3 : path.join(EV, 'perf-http.json');
  fs.writeFileSync(outPath, JSON.stringify(out, null, 2), 'utf8');
  console.log(`PERF-HTTP DONE -> ${outPath}`);
}

async function sustain(seconds) {
  const out = { mode: 'sustain', port: PORT, seconds, started_at: new Date().toISOString() };
  const t0 = Date.now();
  let i = 0, count = 0, errors = 0;
  const lat = [];
  while ((Date.now() - t0) / 1000 < seconds) {
    const ep = ENDPOINTS[i % ENDPOINTS.length];
    i++;
    try {
      const r = await hitHttp(ep);
      lat.push(r.ms);
      count++;
    } catch { errors++; }
  }
  out.duration_s = +((Date.now() - t0) / 1000).toFixed(1);
  out.requests = count;
  out.errors = errors;
  out.rps = +(count / out.duration_s).toFixed(1);
  out.latency = stats(lat);
  console.log(`SUSTAIN ${out.duration_s}s reqs=${count} rps=${out.rps} p50=${out.latency.p50_ms}ms p99=${out.latency.p99_ms}ms err=${errors}`);
  const outPath = path.join(EV, 'perf-sustain.json');
  fs.writeFileSync(outPath, JSON.stringify(out, null, 2), 'utf8');
}

try {
  if (mode === 'bench') await bench(parseInt(arg4, 10) || 100);
  else if (mode === 'sustain') await sustain(parseInt(arg3, 10) || 30);
  else { console.error('unknown mode: ' + mode); process.exit(2); }
} catch (e) {
  console.error('perf-http fatal: ' + (e && e.stack || e));
  process.exit(1);
}