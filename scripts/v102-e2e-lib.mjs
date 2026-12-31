// v102-e2e-lib.mjs — v1.0.2 组件测试/性能核验共享基础设施（Agent D，契约 §9/§8）。
//
// 复用既有设施：tests/v102-dom-server（受控假引擎服务器）+ frontend/node_modules
// 的 Playwright（chromium 已装）。提供：服务器构建/拉起、EventSource 包装
// （帧记录 + 可控丢帧 + 实例追踪）、DOM 变更观察、跨时钟对齐、请求记录、
// 分位数统计。被 v102-components.mjs（11 例）与 v102-perf-final.mjs（§8）共用。

import { createRequire } from 'node:module';
import { spawn, spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import fs from 'node:fs';

const require = createRequire(fileURLToPath(new URL('../frontend/package.json', import.meta.url)));
export const { chromium } = require('playwright');

export const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

// go 可执行文件：优先 PATH（CI 由 setup-go 置位）；本机进程 PATH 常缺 Go
// （spawn ENOENT 陷阱），探测失败回退常见安装位置。GO_EXE 可显式覆盖。
export const goExe = (() => {
  if (process.env.GO_EXE) return process.env.GO_EXE;
  if (spawnSync('go', ['-version'], { stdio: 'ignore' }).status === 0) return 'go';
  for (const p of ['C:\\Go\\bin\\go.exe', 'C:\\Program Files\\Go\\bin\\go.exe']) {
    if (fs.existsSync(p)) return p;
  }
  return 'go';
})();

// ---------------------------------------------------------------------------
// 服务器构建与拉起
// ---------------------------------------------------------------------------

export async function buildServer(exePath) {
  await new Promise((resolve, reject) => {
    const b = spawn(goExe, ['build', '-o', exePath, './tests/v102-dom-server'], { cwd: root, stdio: 'inherit' });
    b.on('exit', (code) => (code === 0 ? resolve() : reject(new Error('go build 失败 exit=' + code))));
  });
}

/**
 * 拉起 v102-dom-server 并等待 READY。
 * opts: { port, dataDir, intervalMS, seedDays, seedRequests, seedSpread, pause, staticDir }
 */
export function startServer(exePath, opts) {
  const args = [
    '-addr', `127.0.0.1:${opts.port}`,
    '-data-dir', opts.dataDir,
    '-interval-ms', String(opts.intervalMS ?? 1000),
    '-seed-days', String(opts.seedDays ?? 7),
  ];
  if (opts.seedRequests) {
    args.push('-seed-requests', String(opts.seedRequests));
    args.push('-seed-requests-spread', String(opts.seedSpread ?? 0));
  }
  if (opts.pause) args.push('-pause');
  if (opts.staticDir) args.push('-static-dir', opts.staticDir);
  const proc = spawn(exePath, args, { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let log = '';
  proc.stdout.on('data', (d) => (log += d));
  proc.stderr.on('data', (d) => (log += d));
  const addr = `127.0.0.1:${opts.port}`;
  const waitReady = new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error(`服务器启动超时:\n${log}`)), 60000);
    const check = setInterval(() => {
      if (log.includes('READY')) {
        clearTimeout(timer);
        clearInterval(check);
        resolve(addr);
      }
    }, 200);
    proc.on('exit', (code) => {
      clearTimeout(timer);
      clearInterval(check);
      if (!log.includes('READY')) reject(new Error(`服务器提前退出(${code}):\n${log}`));
    });
  });
  return { proc, addr, waitReady, getLog: () => log };
}

export function stopServer(server) {
  try {
    server.proc.kill();
  } catch {
    /* 已退出 */
  }
}

// ---------------------------------------------------------------------------
// 页面注入：EventSource 包装（帧记录/丢帧/实例追踪）+ MutationObserver
// ---------------------------------------------------------------------------

/**
 * addInitScript 注入的初始化函数（在页面上下文序列化执行）。
 * window.__v102c:
 *   frames[]      usage_updated 帧：{rev, from, agg, hist, t, wire, delivered}
 *                 t=线路到达时刻(perf.now)；from=from_revision(null=旧后端)。
 *   allFrames[]   全部 SSE 事件名 + 到达时刻（hello 附 usage_revision）。
 *   mutations[]   DOM 变更时刻（20ms 节流，与 v102-dom-timing.mjs 同口径）。
 *   esCount/esInstances  EventSource 实例（重连计数/断线控制）。
 *   dropMode      'off' | 'every3'（每 3 个 usage_updated 丢第 3 个）。
 */
export function v102cInit() {
  const W = (window.__v102c = {
    frames: [],
    allFrames: [],
    mutations: [],
    esCount: 0,
    esInstances: [],
    dropMode: 'off',
  });
  const NativeES = window.EventSource;
  function Wrapped(url, cfg) {
    const es = new NativeES(url, cfg);
    const inst = this;
    this.__es = es;
    this.__usage = [];
    this.__wire = 0;
    W.esCount++;
    es.addEventListener('usage_updated', (ev) => {
      let d = null;
      try {
        d = JSON.parse(ev.data);
      } catch {
        /* 非 JSON 忽略 */
      }
      const t = performance.now();
      const wire = inst.__wire++;
      const drop = W.dropMode === 'every3' && wire % 3 === 2;
      W.frames.push({
        rev: d && d.revision != null ? d.revision : 0,
        from: d && d.from_revision != null ? d.from_revision : null,
        agg: d && d.aggregates_changed != null ? d.aggregates_changed : null,
        hist: d && d.request_history_changed != null ? d.request_history_changed : null,
        t,
        wire,
        delivered: !drop,
      });
      if (!drop) {
        for (const fn of inst.__usage.slice()) {
          try {
            fn(ev);
          } catch (e) {
            console.error('__v102c usage handler 异常', e);
          }
        }
      }
    });
    es.addEventListener('hello', (ev) => {
      let d = null;
      try {
        d = JSON.parse(ev.data);
      } catch {
        /* ignore */
      }
      W.allFrames.push({ name: 'hello', t: performance.now(), usageRevision: d ? d.usage_revision ?? null : null });
    });
    for (const name of ['snapshot', 'engine', 'system', 'requests', 'throughput', 'settings_changed', 'relisten']) {
      es.addEventListener(name, () => W.allFrames.push({ name, t: performance.now() }));
    }
    // onopen/onerror 桥接（sse.ts 用属性赋值，不用 addEventListener）。
    es.onopen = (e) => {
      if (inst.onopen) inst.onopen(e);
    };
    es.onerror = (e) => {
      if (inst.onerror) inst.onerror(e);
    };
    this.onopen = null;
    this.onerror = null;
    W.esInstances.push(this);
  }
  Wrapped.prototype.addEventListener = function (name, fn, opts) {
    if (name === 'usage_updated') {
      this.__usage.push(fn);
      return;
    }
    this.__es.addEventListener(name, fn, opts);
  };
  Wrapped.prototype.removeEventListener = function (name, fn, opts) {
    if (name === 'usage_updated') {
      const i = this.__usage.indexOf(fn);
      if (i >= 0) this.__usage.splice(i, 1);
      return;
    }
    this.__es.removeEventListener(name, fn, opts);
  };
  Wrapped.prototype.close = function () {
    this.__es.close();
  };
  Object.defineProperty(Wrapped.prototype, 'readyState', { get() { return this.__es.readyState; } });
  Object.defineProperty(Wrapped.prototype, 'url', { get() { return this.__es.url; } });
  window.EventSource = Wrapped;

  // DOM 变更观察（document 节点 subtree 覆盖全部元素）。节流可配：
  // window.__v102cThrottleMS（默认 20ms，与 v102-dom-timing.mjs 同口径；
  // 性能核验脚本用 5ms 提高 S3/S4 分段的时间分辨率）。
  const throttleMS = typeof window.__v102cThrottleMS === 'number' ? window.__v102cThrottleMS : 20;
  let lastMut = 0;
  new MutationObserver(() => {
    const now = performance.now();
    if (now - lastMut >= throttleMS) {
      lastMut = now;
      W.mutations.push(now);
    }
  }).observe(document, { subtree: true, childList: true, characterData: true, attributes: true });
}

// ---------------------------------------------------------------------------
// 请求/响应记录
// ---------------------------------------------------------------------------

/** page.on('request') 记录 /api/v1/* 请求（路径+查询+时刻）。 */
export function trackRequests(page) {
  const log = { entries: [], byPath: new Map() };
  page.on('request', (req) => {
    let u;
    try {
      u = new URL(req.url());
    } catch {
      return;
    }
    if (!u.pathname.startsWith('/api/v1/')) return;
    log.entries.push({ path: u.pathname, search: u.search, t: Date.now(), method: req.method() });
    log.byPath.set(u.pathname, (log.byPath.get(u.pathname) || 0) + 1);
  });
  return log;
}

/**
 * 跟踪 /api/v1/usage/summary 响应（DOM↔REST↔DB 收敛断言用）。
 * 返回 { latest(): Promise<summary|null> }——最近一次响应体的 summary 字段。
 */
export function trackSummary(page) {
  let latest = null;
  const pending = [];
  page.on('response', async (resp) => {
    const u = resp.url();
    if (!u.includes('/api/v1/usage/summary')) return;
    try {
      const body = await resp.json();
      latest = body && body.summary ? body.summary : null;
      pending.forEach((r) => r());
      pending.length = 0;
    } catch {
      /* 非 JSON/已取消 */
    }
  });
  return {
    // getter：闭包变量按值捕获进对象字面量会停在创建时的 null。
    get latest() {
      return latest;
    },
    async waitFor(minCount, timeoutMs = 8000) {
      const deadline = Date.now() + timeoutMs;
      while (latest === null && Date.now() < deadline) {
        await new Promise((r) => {
          pending.push(r);
          setTimeout(r, 200); // 兜底轮询
        });
      }
      return latest;
    },
  };
}

// ---------------------------------------------------------------------------
// 时钟对齐（§8：DB 提交→DOM 显示 跨时钟段）
// ---------------------------------------------------------------------------

/**
 * 浏览器↔服务器时钟对齐：页内多次 fetch /_bench/now，
 * offset = serverNow - pageDateNow（ms）。假设：同一台机器回环，
 * 单向延迟 < 1ms（offset 误差 ≈ RTT/2，见报告）。
 * 返回 { offsetMs, samples, maxRttMs }。
 */
export async function calibrateClock(page, addr, samples = 9) {
  return page.evaluate(async (n) => {
    const offsets = [];
    let maxRtt = 0;
    for (let i = 0; i < n; i++) {
      const t0 = Date.now();
      const resp = await fetch('/_bench/now', { cache: 'no-store' });
      const body = await resp.json();
      const t1 = Date.now();
      const rtt = t1 - t0;
      if (rtt > maxRtt) maxRtt = rtt;
      // 服务器时刻近似取 RTT 中点：server ≈ body.now_ms + rtt/2 - t1 ... 直接：
      // offset = serverNow - pageNow(响应到达)，含 +RTT 误差；取中点估计减小偏差。
      offsets.push(body.now_ms - (t0 + rtt / 2));
      await new Promise((r) => setTimeout(r, 60));
    }
    offsets.sort((a, b) => a - b);
    return { offsetMs: offsets[Math.floor(offsets.length / 2)], samples: offsets.length, maxRttMs: maxRtt };
  }, samples);
}

// ---------------------------------------------------------------------------
// 统计与日期工具
// ---------------------------------------------------------------------------

export function pct(sorted, p) {
  if (!sorted.length) return 0;
  const rank = Math.min(sorted.length - 1, Math.max(0, Math.ceil((p / 100) * sorted.length) - 1));
  return sorted[rank];
}

export function latencySummary(valuesMs) {
  const vals = valuesMs.slice().sort((a, b) => a - b);
  return {
    N: vals.length,
    P50: +pct(vals, 50).toFixed(2),
    P95: +pct(vals, 95).toFixed(2),
    max: +(vals[vals.length - 1] ?? 0).toFixed(2),
  };
}

export function localDateStr(d = new Date()) {
  const y = d.getFullYear();
  const m = String(d.getMonth() + 1).padStart(2, '0');
  const day = String(d.getDate()).padStart(2, '0');
  return `${y}-${m}-${day}`;
}

export function dateNDaysAgo(n) {
  const d = new Date();
  d.setDate(d.getDate() - n);
  return localDateStr(d);
}

export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

/** 解析 DOM 数值文本：千分位整数（formatExactInteger）或紧凑档
 *  （formatTokenUsage："8.25 K"/"1.2 M"，空格分隔）；「—」/空 → null。 */
export function parseDomNumber(text) {
  if (text == null) return null;
  const t = String(text).trim();
  if (!t || t === '—') return null;
  const plain = t.replace(/,/g, '');
  if (/^-?\d+$/.test(plain)) return Number(plain);
  const m = /^(-?\d+(?:\.\d+)?)\s*([KMBT])$/.exec(t);
  if (m) {
    const mult = { K: 1e3, M: 1e6, B: 1e9, T: 1e12 }[m[2]];
    return Number(m[1]) * mult;
  }
  return null;
}

/** DOM 紧凑显示有舍入（"8.25 K" ← 8250..8254 都可能）：收敛断言用容差比较
 *  （0.6% + 2 个绝对单位，覆盖 2 位小数档位的最坏舍入）。 */
export function closeEnough(dom, rest) {
  if (dom == null || rest == null) return false;
  return Math.abs(dom - rest) <= Math.max(2, Math.abs(rest) * 0.006);
}

// ---------------------------------------------------------------------------
// 页面操作辅助（用量页）
// ---------------------------------------------------------------------------

/** 等待用量页首屏稳定：hello + 首帧 + 表格渲染。 */
export async function waitForUsageReady(page, extraMs = 0) {
  await page.waitForFunction(() => window.__v102c && window.__v102c.allFrames.some((f) => f.name === 'hello'), null, {
    timeout: 20000,
  });
  await page.waitForSelector('table.data-table, .card-list', { timeout: 15000 });
  if (extraMs > 0) await page.waitForTimeout(extraMs);
}

/** 点击范围控件预设/自定义；custom 需填日期并应用。 */
export async function setRange(page, label, from, to) {
  await page.locator('button.seg-item', { hasText: label }).first().click();
  if (label === '自定义') {
    const inputs = page.locator('.range-control input[type="date"]');
    await inputs.nth(0).fill(from);
    await inputs.nth(1).fill(to);
    await page.locator('.range-control .apply-btn').click();
  }
  await page.waitForTimeout(500); // 等查询重取落定
}

/** 每日表翻到指定页（点下一页按钮，等 loading 结束）。 */
export async function gotoDailyPage(page, target) {
  for (let i = 1; i < target; i++) {
    const btns = page.locator('.pager .pager-btn');
    await btns.nth(1).click(); // 第二个 = 下一页
    await waitTableIdle(page);
  }
  const txt = await page.locator('.pager-page').first().textContent();
  return txt;
}

/** 每日表当前行日期列表（桌面表格口径；排除空态占位行 .empty-row）。 */
export async function dailyDates(page) {
  return page.$$eval('table.data-table tbody tr:not(.empty-row) td:first-child', (tds) =>
    tds.map((td) => td.textContent.trim()),
  );
}

/** 明细 tab 切换（每日统计/请求记录）。 */
export async function setDetailTab(page, tab) {
  const label = tab === 'daily' ? '每日统计' : '请求记录';
  await page.locator('button.seg-item', { hasText: label }).first().click();
  await page.waitForTimeout(400);
}

/** 摘要「总 Token」单元格当前 DOM 值（紧凑档/千分位解析为数字）。 */
export async function summaryTotalDom(page) {
  const txt = await page.locator('.summary-wrap .us-cell').first().locator('.stat-line .value').textContent();
  return parseDomNumber(txt);
}

/** 排序：点击每日表「日期」表头（默认 desc，点一次 → asc）。 */
export async function toggleDateSort(page) {
  await page.locator('table.data-table th', { hasText: '日期' }).first().click();
  await waitTableIdle(page);
}

/** 服务端 _bench / 业务 API 调用（Node 侧 fetch，不受浏览器离线影响）。
 *  body 非空 → JSON POST。 */
export async function bench(addr, path, method = 'POST', body = null) {
  const init = { method };
  if (body != null) {
    init.headers = { 'Content-Type': 'application/json' };
    init.body = JSON.stringify(body);
  }
  const resp = await fetch(`http://${addr}${path}`, init);
  if (!resp.ok) throw new Error(`bench ${path} → ${resp.status}: ${await resp.text()}`);
  return resp.json();
}

/** 等待表格 loading 行消失（点击后先短暂等待其出现，再等消失；竞态容忍）。 */
export async function waitTableIdle(page, timeoutMs = 8000) {
  await sleep(120);
  await page
    .waitForFunction(() => !document.querySelector('.data-table .loading-row'), null, { timeout: timeoutMs })
    .catch(() => {});
  await sleep(200);
}

export function cleanupDataDir(dir) {
  try {
    fs.rmSync(dir, { recursive: true, force: true });
  } catch {
    /* 清理失败无碍 */
  }
}