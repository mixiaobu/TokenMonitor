// v102-dom-timing.mjs — DOM 更新时间基准（Agent F，契约 §11）。
//
// 测量「SSE usage_updated 帧到达浏览器 → DOM 发生下一次变更」的前端
// 渲染延迟（Go 级 t4 只能测到帧接收，DOM 更新需要真实浏览器）。
//
// 流程：拉起 tests/v102-dom-server（受控假引擎，固定周期提交+发布事件）
// → Playwright 打开 /usage → 注入 EventSource 帧计时 + MutationObserver
// → 采集窗口内逐帧关联下一次 DOM 变更 → 输出 P50/P95/max。
//
// 运行：node scripts/v102-dom-timing.mjs [--seconds 30] [--interval-ms 1000]
// 依赖：frontend/node_modules 的 playwright（chromium 已安装）、Go、frontend/dist。

import { createRequire } from 'node:module';
import { spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import { goExe } from './v102-e2e-lib.mjs';

const require = createRequire(fileURLToPath(new URL('../frontend/package.json', import.meta.url)));
const { chromium } = require('playwright');

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const args = process.argv.slice(2);
const argOf = (name, dflt) => {
  const i = args.indexOf('--' + name);
  return i >= 0 && args[i + 1] ? args[i + 1] : dflt;
};
const seconds = Number(argOf('seconds', 30));
const intervalMS = Number(argOf('interval-ms', 1000));
const port = Number(argOf('port', 9310));
const addr = `127.0.0.1:${port}`;

// 1. 构建并拉起受控服务器（go build 出独立 exe：go run 的子进程在
//    Windows 上 kill 包装进程后仍存活并占着 stdio 管道，导致调用方挂起）。
const dataDir = path.join(root, 'tests', '.v102-dom-data-' + process.pid);
const exePath = path.join(root, 'tests', '.v102-dom-server-' + process.pid + '.exe');
console.error('构建 v102-dom-server …');
await new Promise((resolve, reject) => {
  const b = spawn(goExe, ['build', '-o', exePath, './tests/v102-dom-server'], { cwd: root, stdio: 'inherit' });
  b.on('exit', code => (code === 0 ? resolve() : reject(new Error('go build 失败 exit=' + code))));
});
const go = spawn(exePath, ['-addr', addr, '-data-dir', dataDir, '-interval-ms', String(intervalMS)], {
  cwd: root,
  stdio: ['ignore', 'pipe', 'pipe'],
});
let serverLog = '';
go.stdout.on('data', d => (serverLog += d));
go.stderr.on('data', d => (serverLog += d));
await new Promise((resolve, reject) => {
  const timer = setTimeout(() => reject(new Error('服务器启动超时:\n' + serverLog)), 120000);
  const check = setInterval(() => {
    if (serverLog.includes('READY')) {
      clearTimeout(timer);
      clearInterval(check);
      resolve();
    }
  }, 300);
  go.on('exit', code => {
    clearTimeout(timer);
    reject(new Error(`服务器提前退出(${code}):\n${serverLog}`));
  });
});

const pct = (sorted, p) => (sorted.length ? sorted[Math.min(sorted.length - 1, Math.ceil((p / 100) * sorted.length)) - 1] : 0);

let result;
try {
  // 2. 打开用量页并注入计时器。
  const browser = await chromium.launch({ headless: true });
  const page = await browser.newPage();
  await page.addInitScript(() => {
    window.__v102 = { frames: [], mutations: [] };
    const NativeES = window.EventSource;
    const Wrapped = function (...a) {
      const es = new NativeES(...a);
      for (const name of ['hello', 'snapshot', 'usage_updated', 'engine', 'system', 'requests', 'throughput']) {
        es.addEventListener(name, () => {
          window.__v102.frames.push({ name, t: performance.now() });
        });
      }
      return es;
    };
    Wrapped.prototype = NativeES.prototype;
    window.EventSource = Wrapped;
    // DOM 变更：节流记录（每 20ms 最多一条，避免高频图表变更淹没样本）。
    // 注意：init 脚本早于 <html> 解析，documentElement 为 null——观察
    // document 节点（Document 也是 Node，subtree 覆盖全部元素）。
    let lastMut = 0;
    new MutationObserver(muts => {
      const now = performance.now();
      if (now - lastMut >= 20) {
        lastMut = now;
        window.__v102.mutations.push(now);
      }
    }).observe(document, { subtree: true, childList: true, characterData: true, attributes: true });
  });
  // 注意：SSE 长连接使 networkidle 永不触发，用 load + 显式等待首帧。
  await page.goto(`http://${addr}/usage`, { waitUntil: 'load' });
  await page.waitForFunction(() => window.__v102 && window.__v102.frames.some(f => f.name === 'hello'), null, { timeout: 15000 });
  await page.waitForTimeout(3000); // 首屏稳定后清零
  await page.evaluate(() => {
    window.__v102.frames = [];
    window.__v102.mutations = [];
  });

  // 3. 采集窗口。
  await page.waitForTimeout(seconds * 1000);
  const data = await page.evaluate(() => window.__v102);
  await browser.close();

  // 4. 关联：每帧 usage_updated → 之后第一次 DOM 变更。
  const muts = data.mutations.slice().sort((a, b) => a - b);
  const lat = [];
  let noMutation = 0;
  for (const f of data.frames) {
    if (f.name !== 'usage_updated') continue;
    const next = muts.find(m => m >= f.t);
    if (next === undefined || next - f.t > 5000) {
      noMutation++;
    } else {
      lat.push(next - f.t);
    }
  }
  lat.sort((a, b) => a - b);
  result = {
    windowSeconds: seconds,
    intervalMS,
    usageFrames: data.frames.filter(f => f.name === 'usage_updated').length,
    domMutations: data.mutations.length,
    frameToDOM: {
      N: lat.length,
      P50ms: +pct(lat, 50).toFixed(1),
      P95ms: +pct(lat, 95).toFixed(1),
      maxMs: +(lat[lat.length - 1] ?? 0).toFixed(1),
      noFollowupMutation: noMutation,
    },
  };
} finally {
  go.kill();
  const fs = await import('node:fs');
  try { fs.rmSync(exePath, { force: true }); } catch { /* 清理失败无碍 */ }
}

console.log(JSON.stringify(result, null, 2));
