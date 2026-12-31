// v102-http-compare.mjs — 真实前端 HTTP 请求量前后对比（Agent F，契约 §11）。
//
// 同一受控会话（1Hz 事件 + 高频 burst + 全量清理事件）分别跑 v1.0.1 与当前
// 树的 frontend/dist，经 page.on('request') 按端点归类计数，输出总量与
// 分资源对比。服务端（tests/v102-dom-server 受控假引擎）两版完全一致。
//
// 运行：node scripts/v102-http-compare.mjs --label v1.0.1 --dist C:\...\tm-v101\frontend\dist
//       node scripts/v102-http-compare.mjs --label current --dist C:\...\TokenMonitor\frontend\dist

import { createRequire } from 'node:module';
import { spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import fs from 'node:fs';
import { goExe } from './v102-e2e-lib.mjs';

const require = createRequire(fileURLToPath(new URL('../frontend/package.json', import.meta.url)));
const { chromium } = require('playwright');

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const args = process.argv.slice(2);
const argOf = (name, dflt) => {
  const i = args.indexOf('--' + name);
  return i >= 0 && args[i + 1] ? args[i + 1] : dflt;
};
const label = argOf('label', 'unnamed');
const distDir = path.resolve(argOf('dist', path.join(root, 'frontend', 'dist')));
const port = Number(argOf('port', 9311));
const addr = `127.0.0.1:${port}`;

if (!fs.existsSync(path.join(distDir, 'index.html'))) {
  console.error(`dist 无效: ${distDir}`);
  process.exit(1);
}

// 构建服务器 exe（一次）。
const exePath = path.join(root, 'tests', '.v102-http-server-' + process.pid + '.exe');
await new Promise((resolve, reject) => {
  const b = spawn(goExe, ['build', '-o', exePath, './tests/v102-dom-server'], { cwd: root, stdio: 'inherit' });
  b.on('exit', code => (code === 0 ? resolve() : reject(new Error('go build 失败'))));
});

const dataDir = path.join(root, 'tests', '.v102-http-data-' + process.pid);
const server = spawn(exePath, [
  '-addr', addr, '-data-dir', dataDir, '-interval-ms', '1000', '-static-dir', distDir,
], { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
let serverLog = '';
server.stdout.on('data', d => (serverLog += d));
server.stderr.on('data', d => (serverLog += d));
await new Promise((resolve, reject) => {
  const timer = setTimeout(() => reject(new Error('服务器启动超时:\n' + serverLog)), 60000);
  const check = setInterval(() => {
    if (serverLog.includes('READY')) {
      clearTimeout(timer);
      clearInterval(check);
      resolve();
    }
  }, 200);
  server.on('exit', code => {
    clearTimeout(timer);
    reject(new Error(`服务器提前退出(${code}):\n${serverLog}`));
  });
});

// 端点归类。
const classify = p => {
  const m = {
    '/api/v1/usage/summary': 'summary',
    '/api/v1/usage/trend': 'trend',
    '/api/v1/usage/hourly': 'hourly',
    '/api/v1/usage/status': 'status',
    '/api/v1/usage/daily': 'daily',
    '/api/v1/usage/requests': 'requests',
    '/api/v1/usage/cleanup/preview': 'cleanup-preview',
    '/api/v1/overview': 'overview',
    '/api/v1/system': 'system',
    '/api/v1/system/history': 'system-history',
    '/api/v1/engine/status': 'engine-status',
    '/api/v1/engine/requests': 'engine-requests',
    '/api/v1/engine/throughput': 'engine-throughput',
    '/api/v1/health': 'health',
    '/api/v1/settings': 'settings',
  };
  return m[p] || p.replace('/api/v1/', '');
};

const counts = new Map(); // 端点 → 次数
const addCount = (k, n = 1) => counts.set(k, (counts.get(k) || 0) + n);
let sseFrames = 0;
let sessionStartCount = -1; // 首个 usage_updated 帧到达时的总请求数

const browser = await chromium.launch({ headless: true });
const page = await browser.newPage();
page.on('request', req => {
  const u = new URL(req.url());
  if (!u.pathname.startsWith('/api/v1/')) return;
  if (u.pathname === '/api/v1/events') {
    addCount('sse-connect');
    return;
  }
  addCount(classify(u.pathname));
});
await page.addInitScript(() => {
  window.__sseUsage = 0;
  window.__firstUsageAt = 0;
  const NativeES = window.EventSource;
  const Wrapped = function (...a) {
    const es = new NativeES(...a);
    es.addEventListener('usage_updated', () => {
      window.__sseUsage++;
      if (!window.__firstUsageAt) window.__firstUsageAt = performance.now();
    });
    return es;
  };
  Wrapped.prototype = NativeES.prototype;
  window.EventSource = Wrapped;
});

const total = () => [...counts.values()].reduce((a, b) => a + b, 0);
const sleep = ms => new Promise(r => setTimeout(r, ms));

try {
  await page.goto(`http://${addr}/usage`, { waitUntil: 'load' });
  await page.waitForFunction(() => window.__firstUsageAt > 0, null, { timeout: 15000 });
  sessionStartCount = total();

  // 阶段 1：1Hz 稳态 20s。
  await sleep(20000);
  // 阶段 2：高频 burst（20 连发，经 SSE 合并路径）。
  await fetch(`http://${addr}/_bench/burst?n=20`, { method: 'POST' });
  await sleep(5000);
  // 阶段 3：全量清理事件（affected_dates=[] → 全量失效）。
  await fetch(`http://${addr}/_bench/cleanup`, { method: 'POST' });
  await sleep(5000);
  // 阶段 4：清理后稳态 5s。
  await sleep(5000);

  const sseUsage = await page.evaluate(() => window.__sseUsage);
  const result = {
    label,
    dist: distDir,
    totalHTTP: total() - (counts.get('sse-connect') || 0),
    sseConnect: counts.get('sse-connect') || 0,
    sseUsageFrames: sseUsage,
    byEndpoint: Object.fromEntries([...counts.entries()].sort((a, b) => b[1] - a[1])),
    sessionOnlyHTTP: sessionStartCount >= 0 ? total() - sessionStartCount - (counts.get('sse-connect') || 0) : null,
  };
  console.log(JSON.stringify(result, null, 2));
} finally {
  await browser.close();
  server.kill();
  try { fs.rmSync(exePath, { force: true }); } catch { /* 无碍 */ }
  try { fs.rmSync(dataDir, { recursive: true, force: true }); } catch { /* 无碍 */ }
}