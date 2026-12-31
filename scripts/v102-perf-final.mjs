// v102-perf-final.mjs — v1.0.2 性能最终核验（Agent D，契约 §8）。
//
// 统一事件 ID（revision）关联采样，四段计时：
//   S1 DB 提交 → SSE 产生   （t2 提交观测点 → t3 帧写出，均为服务器时钟）
//   S2 SSE 产生 → 浏览器接收（t3 服务器时钟 → t4 页面接收，跨时钟经偏移对齐）
//   S3 浏览器接收 → DOM 变化 （t4 → 其后第一次 DOM 变更，页面时钟）
//   S4 DB 提交 → DOM 显示   （t2 → DOM 变更，跨时钟经偏移对齐）
//
// 四项验证：
//   V1 停留不切菜单及时更新（30s @1Hz，S4 P50/P95）
//   V2 高频不饥饿（暂停 1Hz → 50ms burst 驱动 10s，帧间隔有界 + rev 收敛）
//   V3 正常合并不触发重复全量查询（burst 20 连发，全量校准次数 == 0）
//   V4 真漏帧后恢复正确统计（每 3 帧丢 1 → 真缺口校准 → DOM ≈ REST）
//
// 记录：各段 P50/P95/max + HTTP 数量（按端点）+ SQLite 查询数量（querycount 钩子净增）。
//
// 时钟假设（报告注明）：本机回环单机器——服务器与浏览器共享系统时钟；
// 页面↔服务器偏移用 /_bench/now 多次采样取中值（RTT 中点估计，本地回环
// RTT <1ms → 偏移误差 <1ms）；performance.now() 与 Date.now() 的页面内
// 偏移在采样时刻换算（漂移 <1ms/采集窗口）。S3 受 DOM 变更节流（5ms）
// 量化，S4 含跨时钟误差（<2ms）。
//
// 运行：node scripts/v102-perf-final.mjs [--seconds 30] [--port 9440] [--headed]

import { spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import fs from 'node:fs';

import {
  root,
  chromium,
  buildServer,
  startServer,
  stopServer,
  v102cInit,
  trackRequests,
  trackSummary,
  calibrateClock,
  latencySummary,
  sleep,
  bench,
  cleanupDataDir,
} from './v102-e2e-lib.mjs';

const args = process.argv.slice(2);
const argOf = (name, dflt) => {
  const i = args.indexOf('--' + name);
  return i >= 0 && args[i + 1] && !args[i + 1].startsWith('--') ? args[i + 1] : dflt;
};
const has = (name) => args.includes('--' + name);
const dwellSeconds = Number(argOf('seconds', 30));
const port = Number(argOf('port', 9440));
const addr = `127.0.0.1:${port}`;

const exePath = path.join(root, 'tests', `.v102perf-server-${process.pid}.exe`);
const dataDir = path.join(root, 'tests', `.v102perf-data-${process.pid}`);
cleanupDataDir(dataDir);

console.log('构建 v102-dom-server …');
await buildServer(exePath);
const server = startServer(exePath, {
  port,
  dataDir,
  intervalMS: 1000,
  seedDays: 7,
  staticDir: path.join(root, 'frontend', 'dist'),
});

const result = {
  generatedAt: new Date().toISOString(),
  clockAssumption: '本机回环单机器；偏移=_bench/now 中值（RTT 中点估计）；误差 <1ms；S3 节流量化 5ms',
  dwellSeconds,
};

let browser = null;
try {
  const readyAddr = await server.waitReady;
  browser = await chromium.launch({ headless: !has('headed') });
  const context = await browser.newContext({ viewport: { width: 1400, height: 900 } });
  const page = await context.newPage();
  // 突变记录节流 5ms（提高 S3/S4 分辨率）——必须先于 v102cInit 注册。
  await page.addInitScript(() => {
    window.__v102cThrottleMS = 5;
  });
  await page.addInitScript(v102cInit);
  const reqLog = trackRequests(page);
  const summaryTracker = trackSummary(page);
  const pageErrors = [];
  page.on('pageerror', (e) => pageErrors.push(String(e && e.message ? e.message : e)));

  await page.goto(`http://${readyAddr}/usage`, { waitUntil: 'load' });
  await page.waitForFunction(() => window.__v102c && window.__v102c.allFrames.some((f) => f.name === 'hello'), null, { timeout: 20000 });
  await page.waitForTimeout(3000); // 首屏稳定

  // ---- 时钟对齐 ----
  const clock = await calibrateClock(page, readyAddr, 9);
  result.clock = clock;
  // 页面内 perf → Date 偏移（采样时刻换算，采集窗口内漂移 <1ms）。
  const pageEpoch = await page.evaluate(() => Date.now() - performance.now());

  // ---- V1：停留不切菜单 30s @1Hz ----
  console.log(`V1 停留 ${dwellSeconds}s @1Hz …`);
  await bench(readyAddr, '/_bench/querycount/reset', 'POST');
  const v1MarkReq = reqLog.entries.length;
  const v1StartRev = (await bench(readyAddr, '/_bench/state', 'GET')).revision;
  await page.evaluate(() => {
    window.__v102c.frames = [];
    window.__v102c.mutations = [];
  });
  await page.waitForTimeout(dwellSeconds * 1000);
  const v1EndReq = reqLog.entries.length; // V1 窗口右界（防止 V2-V4 请求泄漏进 V1 统计）
  const v1State = await bench(readyAddr, '/_bench/state', 'GET');
  const v1Data = await page.evaluate(() => ({
    frames: window.__v102c.frames.slice(),
    mutations: window.__v102c.mutations.slice(),
  }));
  const v1Commits = (await bench(readyAddr, '/_bench/commits', 'GET')).stamps;
  const v1Writes = (await bench(readyAddr, '/_bench/framewrites', 'GET')).writes;
  const v1QueryCount = (await bench(readyAddr, '/_bench/querycount', 'GET')).count;

  // ---- V3：正常合并不触发重复全量查询（挂 requests tab 作校准标记）----
  console.log('V3 合并窗校准探测 …');
  await bench(readyAddr, '/_bench/pause', 'POST'); // 停 1Hz，burst 独占事件源
  await page.locator('button.seg-item', { hasText: '请求记录' }).first().click();
  await sleep(800);
  const v3Mark = reqLog.entries.length;
  await bench(readyAddr, '/_bench/burst?n=20', 'POST');
  await page.waitForTimeout(2500);
  const v3Reqs = reqLog.entries.slice(v3Mark);
  const v3ReqRefetch = v3Reqs.filter((e) => e.path === '/api/v1/usage/requests').length;
  // 全量校准突发 = 150ms 窗口内 ≥5 个不同 usage 端点（含 requests 才可能是强制路径）。
  const usageReqs3 = v3Reqs.filter((e) => e.path.startsWith('/api/v1/usage/'));
  const groups = [];
  for (const e of usageReqs3) {
    const g = groups.find((x) => e.t - x.t0 <= 150);
    if (g) {
      g.paths.add(e.path);
      g.t1 = e.t;
    } else {
      groups.push({ t0: e.t, t1: e.t, paths: new Set([e.path]) });
    }
  }
  const fullBursts = groups.filter((g) => g.paths.size >= 5).length;

  // ---- V2：高频不饥饿（50ms burst 驱动 10s）----
  console.log('V2 高频不饥饿（50ms × 200）…');
  await page.evaluate(() => {
    window.__v102c.frames = [];
  });
  const v2Start = Date.now();
  const v2Bursts = 200;
  for (let i = 0; i < v2Bursts; i++) {
    await bench(readyAddr, '/_bench/burst?n=1', 'POST');
    await sleep(50);
  }
  const v2EndRev = (await bench(readyAddr, '/_bench/state', 'GET')).revision;
  await page.waitForFunction(
    (rev) => {
      const us = window.__v102c.frames.filter((f) => f.delivered);
      return us.length > 0 && us[us.length - 1].rev >= rev;
    },
    v2EndRev,
    { timeout: 8000 },
  ).catch(() => {});
  const v2Data = await page.evaluate(() => window.__v102c.frames.filter((f) => f.delivered));
  const v2Gaps = [];
  for (let i = 1; i < v2Data.length; i++) v2Gaps.push(v2Data[i].t - v2Data[i - 1].t);
  v2Gaps.sort((a, b) => a - b);

  // ---- V4：真漏帧后恢复正确统计 ----
  console.log('V4 真漏帧恢复 …');
  await page.evaluate(() => {
    window.__v102c.dropMode = 'every3';
    window.__v102c.frames = [];
  });
  const v4Mark = reqLog.entries.length;
  for (let i = 0; i < 15; i++) {
    await bench(readyAddr, '/_bench/burst?n=1', 'POST');
    await sleep(320);
  }
  await page.evaluate(() => {
    window.__v102c.dropMode = 'off';
  });
  await bench(readyAddr, '/_bench/burst?n=1', 'POST'); // 末段被丢的 rev 重新送达
  await page.waitForTimeout(2500);
  const v4Frames = await page.evaluate(() => window.__v102c.frames);
  const v4Delivered = v4Frames.filter((f) => f.delivered);
  const v4State = await bench(readyAddr, '/_bench/state', 'GET');
  const v4Dom = await page
    .locator('.summary-wrap .us-cell')
    .first()
    .locator('.stat-line .value')
    .textContent();
  const v4Rest = await page.evaluate(async () => {
    const r = await fetch('/api/v1/usage/summary?range=today');
    const b = await r.json();
    return b.summary ? b.summary.total_tokens : null;
  });
  // 恢复后全量校准是否发生（V4 窗口内 requests 重取 ≥1 = 缺口触发过校准）。
  const v4ReqRefetch = reqLog.entries.slice(v4Mark).filter((e) => e.path === '/api/v1/usage/requests').length;

  // ---- 服务端关联：S1/S2/S4（按 revision 对齐）----
  // t2(rev)：/_bench/commits；t3(rev)：/_bench/framewrites（usage_updated 首写）。
  const t3ByRev = new Map();
  for (const w of v1Writes) {
    if (w.name === 'usage_updated' && w.rev > 0 && !t3ByRev.has(w.rev)) t3ByRev.set(w.rev, w.t3);
  }
  const deliveredByRev = new Map();
  for (const f of v1Data.frames) {
    if (f.delivered && !deliveredByRev.has(f.rev)) deliveredByRev.set(f.rev, f);
  }
  const muts = v1Data.mutations.slice().sort((a, b) => a - b);
  const s1 = [];
  const s2 = [];
  const s3 = [];
  const s4 = [];
  const clockErrSamples = [];
  for (const [rev, f] of deliveredByRev) {
    const t2 = v1Commits[String(rev)];
    const t3 = t3ByRev.get(rev);
    if (t2 == null || t3 == null) continue;
    const t4Server = f.t + pageEpoch + clock.offsetMs; // 页面 perf → 服务器 ms
    const firstMut = muts.find((m) => m >= f.t);
    s1.push(t3 - t2);
    if (firstMut !== undefined) {
      const mutServer = firstMut + pageEpoch + clock.offsetMs;
      s2.push(t4Server - t3);
      s3.push(firstMut - f.t);
      s4.push(mutServer - t2);
    }
  }
  // 时钟误差观测：S2 的理论下界 ≈ 回环 RTT/2 + 序列化（亚毫秒）；负值即误差证据。
  for (const x of s2) clockErrSamples.push(x);

  const v1ReqSlice = reqLog.entries.slice(v1MarkReq, v1EndReq);
  const httpByPath = {};
  for (const e of v1ReqSlice) httpByPath[e.path] = (httpByPath[e.path] || 0) + 1;

  result.V1_dwell = {
    windowSeconds: dwellSeconds,
    commits: v1State.revision - v1StartRev,
    deliveredFrames: deliveredByRev.size,
    httpTotal: v1ReqSlice.length,
    httpByPath,
    sqliteQueryCount: v1QueryCount,
    S1_commitToSSE_ms: latencySummary(s1),
    S2_sSEToBrowser_ms: latencySummary(s2),
    S3_browserToDOM_ms: latencySummary(s3),
    S4_commitToDOM_ms: latencySummary(s4),
    S2_negativeSamples: clockErrSamples.filter((x) => x < 0).length,
  };
  result.V3_merge = {
    burstCommits: 20,
    requestsRefetch: v3ReqRefetch, // 强制校准标记：期望 0（无假缺口）
    fullBurstGroups: fullBursts, // ≥5 端点/150ms 的组：期望 0
    totalUsageReqs: usageReqs3.length,
  };
  result.V2_highFreq = {
    bursts: v2Bursts,
    intervalMS: 50,
    deliveredFrames: v2Data.length,
    maxFrameGapMS: v2Gaps.length ? +v2Gaps[v2Gaps.length - 1].toFixed(1) : null,
    p95FrameGapMS: v2Gaps.length ? +latencySummary(v2Gaps).P95.toFixed(1) : null,
    finalRev: v2EndRev,
    lastDeliveredRev: v2Data.length ? v2Data[v2Data.length - 1].rev : null,
    converged: v2Data.length > 0 && v2Data[v2Data.length - 1].rev >= v2EndRev,
  };
  const v4TrueGaps = (() => {
    let applied = 0;
    let gaps = 0;
    for (const f of v4Delivered) {
      if (applied > 0 && f.rev > applied + 1 && (f.from == null || f.from > applied + 1)) gaps++;
      applied = Math.max(applied, f.rev);
    }
    return gaps;
  })();
  result.V4_missedFrames = {
    delivered: v4Delivered.length,
    dropped: v4Frames.filter((f) => !f.delivered).length,
    trueGaps: v4TrueGaps,
    requestsRefetchTotal: v4ReqRefetch,
    domTotal: v4Dom,
    restTotal: v4Rest,
    lastDeliveredRev: v4Delivered.length ? v4Delivered[v4Delivered.length - 1].rev : null,
    serverRev: v4State.revision,
    converged:
      v4Delivered.length > 0 && v4Delivered[v4Delivered.length - 1].rev === v4State.revision,
  };
  result.pageErrors = pageErrors;

  // ---- 结论 ----
  const conclusions = [];
  conclusions.push(
    `V1 停留及时更新：S4(commit→DOM) P50=${result.V1_dwell.S4_commitToDOM_ms.P50}ms P95=${result.V1_dwell.S4_commitToDOM_ms.P95}ms max=${result.V1_dwell.S4_commitToDOM_ms.max}ms`,
  );
  conclusions.push(
    `V2 高频不饥饿：${v2Bursts} 连发(50ms) → ${v2Data.length} 帧，最大间隔 ${result.V2_highFreq.maxFrameGapMS}ms，收敛=${result.V2_highFreq.converged}`,
  );
  conclusions.push(
    `V3 合并不触发重复全量查询：requests 重取 ${v3ReqRefetch} 次（期望 0），全量突发组 ${fullBursts}（期望 0）`,
  );
  conclusions.push(
    `V4 真漏帧恢复：真缺口 ${v4TrueGaps} 次，DOM=${v4Dom} REST=${v4Rest}，rev 收敛=${result.V4_missedFrames.converged}`,
  );
  result.conclusions = conclusions;

  console.log('\n===== v1.0.2 性能核验结果 =====');
  console.log(JSON.stringify(result, null, 2));
  const outPath = path.join(root, 'tests', 'v102-perf-final-result.json');
  fs.writeFileSync(outPath, JSON.stringify(result, null, 2), 'utf8');
  console.log(`\n结果已写入 ${outPath}`);
} finally {
  if (browser) await browser.close().catch(() => {});
  stopServer(server);
  cleanupDataDir(dataDir);
  try {
    fs.rmSync(exePath, { force: true });
  } catch {
    /* 无碍 */
  }
}