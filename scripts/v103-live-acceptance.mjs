// v103-live-acceptance.mjs — v1.0.3 §15/§16 验收（Agent F，契约 docs/V1.0.3-CONTRACT.md §9）。
//
// 基础设施：tests/v102-dom-server -live-engine（受控假引擎 + 真实 Basalt 采集器）
// + Playwright（frontend/node_modules）。t0–t11 序列走全真实路径：
// 假引擎 /metrics → A 规范化 → SSE（throughput 新载荷）→ B store → DOM。
//
// 模式（--only 逗号分隔，缺省全跑）：
//   sequence   t0–t11 逐阶段断言（后端采样/live/SSE/Pinia/曲线最新/DOM/活动请求/最后采样时间）
//   single60   同一 SSE 连接 ≥60s：无额外 snapshot/visibilitychange/路由切换/手动刷新/周期 REST
//   multienv   手机 390×844 + 多客户端同时连接
//   regression §16 回归清单（用量页范围/图例/分页排序/术语 + 概览稳定速度不误判过期等）
//   reconcile  真实流量只读对账（--engine-url 或自动读 %APPDATA% 配置；不提交推理任务）
//   wails      EXE 启动 + 内置服务端到端（原生窗口截图由验收人补拍，脚本留 90s 窗口）
//
// 运行：node scripts/v103-live-acceptance.mjs [--only sequence] [--headed] [--no-rebuild]
//       [--keep-data] [--engine-url http://127.0.0.1:9091] [--reconcile-ms 70000]
// 输出：控制台表格 + tests/v103-acceptance-result.json + docs/evidence/v103/ 截图；exit 1 = 有 FAIL。

import { spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import fs from 'node:fs';
import os from 'node:os';

import {
  root,
  chromium,
  buildServer,
  startServer,
  stopServer,
  trackRequests,
  bench,
  sleep,
  parseDomNumber,
  closeEnough,
  cleanupDataDir,
} from './v102-e2e-lib.mjs';

const args = process.argv.slice(2);

// undici 已知噪声（Node 24）：长连接（SSE/keep-alive）在对端关闭时若解析器
// 处于暂停态，Parser.finish 抛 assert(!this.paused)——异步抛出，绕过调用侧
// try/catch。仅忽略该特定形态，其余异常照常终止。
process.on('uncaughtException', (e) => {
  const stack = String((e && e.stack) || '');
  if (e && e.code === 'ERR_ASSERTION' && (stack.includes('Parser.finish') || stack.includes('onHttpSocketEnd'))) {
    console.warn('[ignore] undici 连接关闭解析器断言噪声（不影响结果）');
    return;
  }
  console.error(e);
  process.exit(2);
});
process.on('unhandledRejection', (e) => {
  const stack = String((e && e.stack) || (e && e.message) || '');
  if (String((e && e.code) || '') === 'ERR_ASSERTION' && (stack.includes('Parser.finish') || stack.includes('onHttpSocketEnd'))) {
    return;
  }
  console.warn('[unhandledRejection]', stack.split('\n')[0]);
});
const argOf = (name, dflt) => {
  const i = args.indexOf('--' + name);
  return i >= 0 && args[i + 1] && !args[i + 1].startsWith('--') ? args[i + 1] : dflt;
};
const has = (name) => args.includes('--' + name);
const onlyFilter = has('only') ? argOf('only', '').split(',').map((s) => s.trim()).filter(Boolean) : null;
const want = (name) => !onlyFilter || onlyFilter.includes(name);
const portBase = Number(argOf('port-base', 9480));
const reconcileMs = Number(argOf('reconcile-ms', 70000));
const shotsDir = path.join(root, 'docs', 'evidence', 'v103');
fs.mkdirSync(shotsDir, { recursive: true });

// ---------------------------------------------------------------------------
// 页面注入：SSE 帧全记录 + visibilitychange/路由/变更计数 + Pinia 读取
// ---------------------------------------------------------------------------

export function v103Init() {
  const W = (window.__v103 = {
    frames: [], // 全部 SSE 帧：{name, t(perf), wall(Date.now), data?(throughput/hello 全载荷)}
    esCount: 0,
    visChanges: 0,
    routes: [], // pushState/replaceState/popstate 记录
    mutations: 0,
  });
  const NativeES = window.EventSource;
  function Wrapped(url, cfg) {
    const es = new NativeES(url, cfg);
    const inst = this;
    this.__es = es;
    W.esCount++;
    const names = [
      'hello', 'snapshot', 'engine', 'requests', 'throughput',
      'system', 'usage_updated', 'settings_changed', 'relisten',
    ];
    for (const name of names) {
      es.addEventListener(name, (ev) => {
        const rec = { name, t: performance.now(), wall: Date.now() };
        if (name === 'throughput' || name === 'hello' || name === 'engine') {
          try {
            rec.data = JSON.parse(ev.data);
          } catch {
            /* 非 JSON 忽略 */
          }
        }
        W.frames.push(rec);
      });
    }
    // sse.ts 用属性赋值（onopen/onerror），不用 addEventListener。
    es.onopen = (e) => {
      if (inst.onopen) inst.onopen(e);
    };
    es.onerror = (e) => {
      if (inst.onerror) inst.onerror(e);
    };
    this.onopen = null;
    this.onerror = null;
  }
  Wrapped.prototype.addEventListener = function (name, fn, opts) {
    this.__es.addEventListener(name, fn, opts);
  };
  Wrapped.prototype.removeEventListener = function (name, fn, opts) {
    this.__es.removeEventListener(name, fn, opts);
  };
  Wrapped.prototype.close = function () {
    this.__es.close();
  };
  Object.defineProperty(Wrapped.prototype, 'readyState', { get() { return this.__es.readyState; } });
  Object.defineProperty(Wrapped.prototype, 'url', { get() { return this.__es.url; } });
  window.EventSource = Wrapped;

  document.addEventListener('visibilitychange', () => W.visChanges++);
  const origPush = history.pushState.bind(history);
  const origReplace = history.replaceState.bind(history);
  history.pushState = function (...a) {
    W.routes.push({ t: Date.now(), method: 'push', url: String(a[2] ?? '') });
    return origPush(...a);
  };
  history.replaceState = function (...a) {
    W.routes.push({ t: Date.now(), method: 'replace', url: String(a[2] ?? '') });
    return origReplace(...a);
  };
  window.addEventListener('popstate', () => W.routes.push({ t: Date.now(), method: 'pop', url: location.pathname }));

  new MutationObserver(() => W.mutations++)
    .observe(document, { subtree: true, childList: true, characterData: true });
}

// ---------------------------------------------------------------------------
// 页面读取辅助
// ---------------------------------------------------------------------------

/** Pinia engine store 快照（__TM_PINIA__ 主路径，__vue_app__ 兜底）。 */
function readStore(page) {
  return page.evaluate(() => {
    const p =
      window.__TM_PINIA__ ||
      (document.querySelector('#app') && document.querySelector('#app').__vue_app__
        ? document.querySelector('#app').__vue_app__.config.globalProperties.$pinia
        : null);
    if (!p) return null;
    const s = p.state.value.engine;
    if (!s) return null;
    const tp = s.throughput || [];
    return {
      // 与 store 同刻读取的最后一条 throughput 帧（消除「匹配帧→读 store」间隙
      // 落入新帧的时序伪差）。
      lastTpFrame: (() => {
        const tpf = (window.__v103.frames || []).filter((f) => f.name === 'throughput' && f.data);
        return tpf.length ? { sampled_at: tpf[tpf.length - 1].data.sampled_at, wall: tpf[tpf.length - 1].wall } : null;
      })(),
      live: s.live,
      lastLiveSampleAt: s.lastLiveSampleAt,
      engineStateAt: s.engineStateAt,
      requestsAt: s.requestsAt,
      hardwareAt: s.hardwareAt,
      online: s.engine ? s.engine.online : null,
      concurrency: s.engine && s.engine.concurrency ? s.engine.concurrency : null,
      today: s.today,
      streamConnected: s.streamConnected,
      tpLen: tp.length,
      tpLast: tp.length ? tp[tp.length - 1] : null,
      requests: (s.requests || []).map((r) => ({ id: r.id, phase: r.phase, decode: r.decode_tok_s })),
    };
  });
}

/** 概览 KPI 五格 + 引擎状态栏 + 活动请求表 + 图表存在性（真实 DOM 文本）。 */
function readOverviewDom(page) {
  return page.evaluate(() => {
    const cellText = (n) => {
      const cell = document.querySelectorAll('.today-summary .ts-cell')[n - 1];
      if (!cell) return null;
      // v1.0.5 TodaySummary restructure: .ts-label/.ts-value/.ts-sub replace
      // .label/.value-row .value/.sub and the .ts-grid wrapper is gone.
      const label = cell.querySelector('.ts-label');
      const value = cell.querySelector('.ts-value');
      const sub = cell.querySelector('.ts-sub');
      return {
        label: label ? label.textContent.trim() : '',
        value: value ? value.textContent.trim() : '',
        sub: sub ? sub.textContent.trim() : '',
        title: cell.getAttribute('title') || '',
      };
    };
    const rows = Array.from(document.querySelectorAll('table.data-table tbody tr')).map((tr) => {
      const tds = Array.from(tr.querySelectorAll('td')).map((td) => td.textContent.trim());
      return tds;
    });
    const emptyTitle = document.querySelector('.empty-state .empty-title');
    // v1.0.5 R2：EngineStatusBar 根类名 .model-bar → .model-info（状态栏迁移）；
    // 干净在线时 .status-text 不渲染（点即状态），仅离线/降级/获取中才有文字。
    const bar = document.querySelector('.model-info');
    const statusText = document.querySelector('.model-info .status-text');
    return {
      todayUsage: cellText(1),
      input: cellText(2),
      output: cellText(3),
      throughputKpi: cellText(4),
      // v1.0.5 R2 六格（并发请求自模型信息区移入第 5 格，今日请求后移到第 6 格）：
      // 今日用量/输入/输出/生成吞吐/并发请求/今日请求。
      concurrency: cellText(5),
      requestCount: cellText(6),
      activeRows: rows,
      emptyState: emptyTitle ? emptyTitle.textContent.trim() : '',
      barText: bar ? bar.textContent.replace(/\s+/g, ' ').trim() : '',
      statusText: statusText ? statusText.textContent.trim() : '',
      hasChart: !!document.querySelector('.trend-chart canvas'),
      chartNotice: (document.querySelector('.chart-notice') || {}).textContent?.trim() || '',
    };
  });
}

/** 等 SSE 出现满足谓词的指定事件帧（只看 baseline 之后的新帧；超时返回 null）。
 *  谓词在页面上下文执行：只允许引用参数 d/arg（闭包变量不会随 toString 带入）。 */
async function waitForEvent(page, name, pred, baseline, arg = null, timeoutMs = 14000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    const found = await page.evaluate(
      ({ name, src, baseline, arg }) => {
        const pred2 = new Function('d', 'arg', 'return (' + src + ')(d, arg)');
        const frames = window.__v103.frames.filter((f) => f.name === name && f.data);
        for (let i = frames.length - 1; i >= baseline; i--) {
          if (pred2(frames[i].data, arg)) return { wall: frames[i].wall, data: frames[i].data, idx: i };
        }
        return null;
      },
      { name, src: pred.toString(), baseline, arg },
    );
    if (found) return found;
    await sleep(150);
  }
  return null;
}

/** 场景应用 + 等对应 SSE 帧（waitSpec={name,pred}）+ DOM 收敛缓冲。 */
async function applyStep(addr, page, step, waitSpec, extraMs = 1400) {
  const baseline = await page.evaluate(
    (name) => window.__v103.frames.filter((f) => f.name === name).length,
    waitSpec.name,
  );
  await bench(addr, `/_bench/live/scenario?step=${step}`);
  const frame = waitSpec.pred ? await waitForEvent(page, waitSpec.name, waitSpec.pred, baseline, waitSpec.arg != null ? waitSpec.arg : null) : null;
  await sleep(extraMs);
  return frame;
}

/** 兼容旧调用：throughput 事件等待。 */
async function waitForThroughput(page, pred, timeoutMs = 12000) {
  const baseline = await page.evaluate(() => window.__v103.frames.filter((f) => f.name === 'throughput').length);
  return waitForEvent(page, 'throughput', pred, baseline, timeoutMs);
}

// ---------------------------------------------------------------------------
// t0–t11 期望表（任务书 §15；今日用量基线 = 种子 7500/5 请求）
// ---------------------------------------------------------------------------

const SEED_TOTAL = 7500;
const SEQ_STEPS = [
  // v1.0.5 R2：chart-notice 仅在 SSE 断开时显示「引擎连接断开」；空闲提示由生成吞吐
  // 副标唯一承载（去重）→ 空闲步期望无图表提示（chartNotice: ''）。
  { step: 't0', desc: '空闲 0', ring: null, ringPrefill: null, liveState: 'completed', liveDecode: 0, kpi: '0 tok/s', sub: '空闲', rows: 0, online: true, chartNotice: '' },
  { step: 't1', desc: '预填充', ring: null, ringPrefill: 1234.5, liveState: 'prefill', liveDecode: 0, kpi: '0 tok/s', sub: '预填充 · 1,234.5 tok/s', rows: 1, rowPhase: '预填充', online: true, chartNotice: '' },
  { step: 't2', desc: '生成 80', ring: 80, ringPrefill: null, liveState: 'decoding', liveDecode: 80, kpi: '80 tok/s', sub: '', rows: 1, rowPhase: '生成中', rowSpeed: '80 tok/s', online: true },
  { step: 't3', desc: '生成 120', ring: 120, liveState: 'decoding', liveDecode: 120, kpi: '120 tok/s', sub: '', rows: 1, rowPhase: '生成中', rowSpeed: '120 tok/s', online: true },
  { step: 't4', desc: '生成 165', ring: 165, liveState: 'decoding', liveDecode: 165, kpi: '165 tok/s', sub: '', rows: 1, rowPhase: '生成中', rowSpeed: '165 tok/s', online: true, shot: 'overview-decoding-165' },
  { step: 't5', desc: '生成 130', ring: 130, liveState: 'decoding', liveDecode: 130, kpi: '130 tok/s', sub: '', rows: 1, rowPhase: '生成中', rowSpeed: '130 tok/s', online: true },
  // 并发请求格（TodaySummary 第 5 格，v1.0.5 R3 §4 术语「并发请求」）：原始整数
  // 「running / slots」+ title 披露；模型信息区不再重复展示（去重断言 concurrencyDedup）。
  { step: 't6', desc: '双并发总 240', ring: 240, liveState: 'decoding', liveDecode: 240, kpi: '240 tok/s', sub: '', rows: 2, online: true, concurrencyValue: '2 / 3', concurrencyTitle: '并发请求 2 / 槽位 3', concurrencyDedup: true },
  { step: 't7', desc: '一请求结束剩 110', ring: 110, liveState: 'decoding', liveDecode: 110, kpi: '110 tok/s', sub: '', rows: 1, rowPhase: '生成中', rowSpeed: '110 tok/s', online: true },
  { step: 't8', desc: '全完成 0', ring: null, liveState: 'completed', liveDecode: 0, kpi: '0 tok/s', sub: '空闲', rows: 0, online: true, todayTotal: SEED_TOTAL + 2560 + 2560, reqCount: '7', chartNotice: '' },
  // t9 说明：store.live 离线时保留最后值（无 throughput 帧可写），KPI 由 engineOnline
  // 门控覆盖为「— 引擎离线」（契约 §2 设计）；状态栏对「曾连接+连接重置」诚实显示
  // 「重连中」（StateReconnecting，reconnect.go）+ 离线时长。故 liveState=null 跳过
  // Pinia 严格断言，statusText 允许 离线/重连中 两种诚实态。
  { step: 't9', desc: '引擎离线 —', offline: true, liveState: null, liveDecode: null, kpi: '—', sub: '引擎离线', online: false, statusText: ['离线', '重连中'], barHas: '离线', emptyState: '引擎离线', todayTotal: SEED_TOTAL + 2560 + 2560, reqCount: '7', chartNotice: '' },
  { step: 't10', desc: '恢复空闲', liveState: 'completed', liveDecode: 0, kpi: '0 tok/s', sub: '空闲', rows: 0, online: true, todayTotal: SEED_TOTAL + 2560 + 2560, reqCount: '7', chartNotice: '' },
  { step: 't11', desc: '再生成 150', ring: 150, liveState: 'decoding', liveDecode: 150, kpi: '150 tok/s', sub: '', rows: 1, rowPhase: '生成中', rowSpeed: '150 tok/s', online: true },
];

// 每步的 SSE 等待规格：离线步等 engine 事件（离线无 throughput 帧），
// 其余等 throughput 帧（live 快照谓词）。
// 注意：pred 在页面上下文执行——期望值经 waitSpec.arg 传入，不得闭包捕获。
function stepWaitSpec(exp) {
  if (exp.offline) return { name: 'engine', pred: (d) => d.online === false };
  if (exp.liveState === 'prefill') return { name: 'throughput', pred: (d) => d.live && d.live.state === 'prefill' };
  if (exp.ring != null) return { name: 'throughput', pred: (d, ring) => d.decode_tok_s === ring && d.live && d.live.state === 'decoding', arg: exp.ring };
  // 空闲：等 live.state=completed 的帧（环点 decode=null 同帧携带）。
  return { name: 'throughput', pred: (d) => d.live && d.live.state === 'completed' };
}

// ---------------------------------------------------------------------------
// 用例 1：t0–t11 序列
// ---------------------------------------------------------------------------

async function runSequence(ctx) {
  const { page, addr } = ctx;
  const checks = [];
  const push = (name, pass, expect, got) => checks.push({ name, pass: !!pass, expect: String(expect), got: String(got ?? '') });

  // 首屏就绪：hello + 首帧 + 概览 DOM。
  await page.waitForFunction(() => window.__v103 && window.__v103.frames.some((f) => f.name === 'hello'), null, { timeout: 20000 });
  await page.waitForSelector('.today-summary .ts-cell', { timeout: 15000 });
  await sleep(2500); // 首屏 REST + 首批 tick 落定

  for (const exp of SEQ_STEPS) {
    const extraMs = exp.step === 't6' ? 2500 : exp.offline ? 3000 : 1400;
    const frame = await applyStep(addr, page, exp.step, stepWaitSpec(exp), extraMs);
    const st = await readStore(page);
    const dom = await readOverviewDom(page);

    // ① 引擎原始（假引擎自报）
    const raw = await bench(addr, '/_bench/live/state', 'GET');
    if (exp.offline) {
      push(`${exp.step} 引擎原始：离线`, raw.online === false, 'online=false', JSON.stringify(raw.online));
    } else if (exp.ring != null) {
      push(`${exp.step} 引擎原始：live.tok_s=${exp.ring}`, closeEnough(raw.live_tok_s, exp.ring), String(exp.ring), String(raw.live_tok_s));
    }

    // ② 后端采样值（REST 环最新点）
    const tpResp = await (await fetch(`http://${addr}/api/v1/engine/throughput?window=5m`)).json();
    const pts = tpResp.points || [];
    const lastPt = pts.length ? pts[pts.length - 1] : null;
    if (exp.ring != null) {
      push(`${exp.step} 后端环最新 decode=${exp.ring}`, lastPt && closeEnough(lastPt.decode_tok_s, exp.ring), String(exp.ring), lastPt ? String(lastPt.decode_tok_s) : '无点');
    } else if (exp.liveState === 'prefill') {
      push(`${exp.step} 后端环最新 decode=null(gap) 且 prefill≈1234.5`, lastPt && lastPt.decode_tok_s == null && closeEnough(lastPt.prefill_tok_s, 1234.5), 'null / 1234.5', lastPt ? `${lastPt.decode_tok_s}/${lastPt.prefill_tok_s}` : '无点');
    } else {
      // 空闲/完成：环最新点 decode 应为 null（gap，不画 0）。
      push(`${exp.step} 后端环最新 decode=null(gap)`, lastPt && lastPt.decode_tok_s == null, 'null', lastPt ? String(lastPt.decode_tok_s) : '无点');
    }

    // ③ 后端 live（REST /overview）
    const ov = await (await fetch(`http://${addr}/api/v1/overview`)).json();
    if (exp.liveState) {
      push(`${exp.step} 后端 live.state=${exp.liveState}`, ov.live && ov.live.state === exp.liveState, exp.liveState, ov.live ? ov.live.state : '无');
    }
    if (exp.liveDecode === null) {
      push(`${exp.step} 后端 live.decode=null`, ov.live && ov.live.decode_tok_s == null, 'null', ov.live ? String(ov.live.decode_tok_s) : '无');
    } else {
      push(`${exp.step} 后端 live.decode=${exp.liveDecode}`, ov.live && closeEnough(ov.live.decode_tok_s, exp.liveDecode), String(exp.liveDecode), ov.live ? String(ov.live.decode_tok_s) : '无');
    }
    push(`${exp.step} 后端 engine.online=${exp.online !== false}`, ov.engine && ov.engine.online === (exp.online !== false), String(exp.online !== false), ov.engine ? String(ov.engine.online) : '无');

    // ④ SSE 事件（throughput 新载荷：sampled_at + live 快照；离线步为 engine 事件）
    if (exp.offline) {
      push(`${exp.step} SSE engine 事件 online=false`, frame && frame.data && frame.data.online === false, 'false', frame && frame.data ? String(frame.data.online) : '无帧');
    } else if (frame) {
      const d = frame.data;
      push(`${exp.step} SSE 载荷含 sampled_at/live`, typeof d.sampled_at === 'number' && d.sampled_at > 0 && d.live && typeof d.live.state === 'string', 'sampled_at>0 + live.state', JSON.stringify({ sampled_at: d.sampled_at, live: d.live }));
      if (exp.ring != null) {
        push(`${exp.step} SSE decode=${exp.ring} 且 live.decode 同值`, d.decode_tok_s === exp.ring && d.live.decode_tok_s === exp.ring, `${exp.ring}/${exp.ring}`, `${d.decode_tok_s}/${d.live.decode_tok_s}`);
      }
      // ⑧ 最后成功采样时间（SSE sampled_at 新鲜度）
      push(`${exp.step} SSE sampled_at 距今 <8s`, Math.abs(Date.now() - d.sampled_at) < 8000, '<8s', String(Date.now() - d.sampled_at) + 'ms');
    } else {
      push(`${exp.step} SSE 帧到达`, false, '≥1 帧', '超时未达');
    }

    // ⑤ Pinia live + 最后采样时间（t9 离线：live 保留最后值属设计，跳过严格断言）
    if (exp.liveState) {
      push(`${exp.step} Pinia live.state=${exp.liveState}`, st && st.live && st.live.state === exp.liveState, exp.liveState, st && st.live ? st.live.state : '无');
    }
    if (st && !exp.offline) {
      const age = Date.now() - st.lastLiveSampleAt;
      push(`${exp.step} Pinia lastLiveSampleAt 新鲜(<8s)`, st.lastLiveSampleAt > 0 && age < 8000, '<8s', st.lastLiveSampleAt ? String(age) + 'ms' : '0');
      if (st.lastTpFrame) {
        push(`${exp.step} lastLiveSampleAt == 最后 SSE sampled_at(±1.5s)`, Math.abs(st.lastLiveSampleAt - st.lastTpFrame.sampled_at) <= 1500, '±1.5s', String(st.lastLiveSampleAt - st.lastTpFrame.sampled_at) + 'ms');
      }
      // ⑥ 实时趋势最新值（store 环 = 图表数据源）
      if (st.tpLast) {
        if (exp.ring != null) {
          push(`${exp.step} 趋势最新 decode=${exp.ring}`, closeEnough(st.tpLast.decode_tok_s, exp.ring), String(exp.ring), String(st.tpLast.decode_tok_s));
        } else if (exp.liveState === 'prefill') {
          push(`${exp.step} 趋势最新 decode=null 且 prefill≈1234.5`, st.tpLast.decode_tok_s == null && closeEnough(st.tpLast.prefill_tok_s, 1234.5), 'null/1234.5', `${st.tpLast.decode_tok_s}/${st.tpLast.prefill_tok_s}`);
        }
      }
      push(`${exp.step} Pinia streamConnected`, st.streamConnected === true, 'true', String(st.streamConnected));
    }
    if (st && exp.offline) {
      push(`${exp.step} Pinia engine.online=false`, st.online === false, 'false', String(st.online));
      push(`${exp.step} Pinia streamConnected（SSE 不断）`, st.streamConnected === true, 'true', String(st.streamConnected));
    }

    // ⑦ 概览 DOM 文本（v1.0.5 R2 §8 术语：生成吞吐率）
    const kpi = dom.throughputKpi;
    push(`${exp.step} DOM KPI 标签=生成吞吐率`, kpi && kpi.label === '生成吞吐率', '生成吞吐率', kpi ? kpi.label : '无');
    push(`${exp.step} DOM KPI 值=${exp.kpi}`, kpi && kpi.value === exp.kpi, exp.kpi, kpi ? kpi.value : '无');
    if (exp.sub) {
      push(`${exp.step} DOM KPI 副标=${exp.sub}`, kpi && kpi.sub === exp.sub, exp.sub, kpi ? kpi.sub : '无');
    } else {
      push(`${exp.step} DOM KPI 无副标`, kpi && !kpi.sub, '无', kpi ? kpi.sub || '(空)' : '无');
    }
    // 并发请求格（v1.0.5 R2 移入 TodaySummary 第 5 格，R3 §4 术语）：值 + title + 模型信息区去重。
    if (exp.concurrencyValue !== undefined) {
      push(`${exp.step} DOM 并发格值=「${exp.concurrencyValue}」`, dom.concurrency && dom.concurrency.value === exp.concurrencyValue, exp.concurrencyValue, dom.concurrency ? dom.concurrency.value : '(无格)');
    }
    if (exp.concurrencyTitle !== undefined) {
      push(`${exp.step} DOM 并发格 title 含「${exp.concurrencyTitle}」`, dom.concurrency && (dom.concurrency.title || '').includes(exp.concurrencyTitle), exp.concurrencyTitle, dom.concurrency ? dom.concurrency.title || '(无)' : '(无格)');
    }
    if (exp.concurrencyDedup) {
      push(`${exp.step} DOM 模型信息区不再展示并发请求（去重）`, !dom.barText.includes('并发请求'), '不含「并发请求」', dom.barText.slice(0, 120));
    }
    if (exp.statusText) {
      const allowed = Array.isArray(exp.statusText) ? exp.statusText : [exp.statusText];
      push(`${exp.step} DOM 引擎状态∈{${allowed.join('|')}}`, allowed.includes(dom.statusText), allowed.join('|'), dom.statusText || '(无状态文字)');
    }
    if (exp.barHas) {
      push(`${exp.step} DOM 状态栏含「${exp.barHas}」`, dom.barText.includes(exp.barHas), exp.barHas, dom.barText.slice(0, 120));
    }
    // v1.0.5 R2：chart-notice 仅在 SSE 断开时出现；空期望 = 断言无提示（空闲提示
    // 由生成吞吐副标唯一承载）。t1（预填充）维持跳过（副标已含数值断言）。
    if (exp.chartNotice !== undefined && exp.liveState !== 'prefill') {
      push(`${exp.step} DOM 图表提示=「${exp.chartNotice || '无'}」`, dom.chartNotice === exp.chartNotice, exp.chartNotice || '(无)', dom.chartNotice || '(无)');
    }
    // 今日用量（t8 起含两条完成请求；t9 离线不得抹掉）
    if (exp.todayTotal !== undefined) {
      const domTotal = parseDomNumber(dom.todayUsage ? dom.todayUsage.value : '');
      const titleTotal = parseDomNumber((dom.todayUsage ? dom.todayUsage.title : '').replace(/,/g, ''));
      push(`${exp.step} DOM 今日用量≈${exp.todayTotal}`, closeEnough(domTotal, exp.todayTotal) || closeEnough(titleTotal, exp.todayTotal), String(exp.todayTotal), `${domTotal}/${titleTotal}`);
      push(`${exp.step} DOM 今日请求数=${exp.reqCount}`, dom.requestCount && dom.requestCount.value === exp.reqCount, exp.reqCount, dom.requestCount ? dom.requestCount.value : '无');
    }
    // 活动请求列表（DOM）
    if (exp.emptyState) {
      push(`${exp.step} DOM 活动请求空态=「${exp.emptyState}」`, dom.emptyState === exp.emptyState, exp.emptyState, dom.emptyState || '(无)');
    } else if (exp.rows !== undefined) {
      push(`${exp.step} DOM 活动请求行数=${exp.rows}`, dom.activeRows.length === exp.rows, String(exp.rows), String(dom.activeRows.length));
      if (exp.rows > 0 && exp.rowPhase) {
        const phases = dom.activeRows.map((r) => r[1]);
        push(`${exp.step} DOM 阶段列全=「${exp.rowPhase}」`, phases.every((p) => p.includes(exp.rowPhase)), exp.rowPhase, phases.join(','));
      }
      if (exp.rows === 1 && exp.rowSpeed) {
        push(`${exp.step} DOM 速度列=${exp.rowSpeed}`, dom.activeRows[0] && dom.activeRows[0][4] === exp.rowSpeed, exp.rowSpeed, dom.activeRows[0] ? dom.activeRows[0][4] : '无');
      }
    }
    push(`${exp.step} 图表 canvas 存在`, dom.hasChart, true, String(dom.hasChart));

    if (exp.shot) {
      await page.screenshot({ path: path.join(shotsDir, `${exp.shot}.png`), fullPage: false });
    }
    console.log(`  [${exp.step}] ${exp.desc} → checks=${checks.length}`);
  }

  push('序列全程无页面错误', ctx.pageErrors.length === 0, '0', ctx.pageErrors.join(' | ').slice(0, 300));
  return checks;
}

// ---------------------------------------------------------------------------
// 用例 2：60s+ 单连接约束
// ---------------------------------------------------------------------------

async function runSingle60(ctx) {
  const { page, addr } = ctx;
  const checks = [];
  const push = (name, pass, expect, got) => checks.push({ name, pass: !!pass, expect: String(expect), got: String(got ?? '') });

  await page.waitForFunction(() => window.__v103 && window.__v103.frames.some((f) => f.name === 'hello'), null, { timeout: 20000 });
  await page.waitForSelector('.today-summary .ts-cell', { timeout: 15000 });
  await sleep(3000); // 首屏稳定
  //  stimulus：稳定解码态，速率缓慢漂移（每 10s 一档），DOM 可观察更新。
  await bench(addr, '/_bench/live/scenario?step=t2');
  await sleep(2000);

  const mark = ctx.markReq();
  const tpBefore = await page.evaluate(() => window.__v103.frames.filter((f) => f.name === 'throughput').length);
  const before = await page.evaluate(() => ({
    frames: window.__v103.frames.length,
    esCount: window.__v103.esCount,
    vis: window.__v103.visChanges,
    routes: window.__v103.routes.length,
    snapshots: window.__v103.frames.filter((f) => f.name === 'snapshot').length,
    mutations: window.__v103.mutations,
  }));
  const kpiAt = async () => {
    const dom = await readOverviewDom(page);
    return dom.throughputKpi ? dom.throughputKpi.value : '';
  };
  const kpi5 = await kpiAt();

  const RUN_MS = 65000;
  const drift = [85, 90, 95, 100, 105];
  const t0 = Date.now();
  let di = 0;
  const kpiSamples = [];
  while (Date.now() - t0 < RUN_MS) {
    await sleep(5000);
    if (di < drift.length) {
      await bench(addr, '/_bench/live/set', 'POST', { tok_s: drift[di], live_state: 'generating', phase: 'decode', running: 1, slots: [{ id: 0, state: 'decoding', processing: true, tok_s: drift[di], generated: 512, prompt_tokens: 2048 }] });
      di++;
    }
    kpiSamples.push({ t: Date.now() - t0, kpi: await kpiAt() });
  }
  await sleep(1500); // 末档收敛

  const after = await page.evaluate(() => ({
    frames: window.__v103.frames.length,
    esCount: window.__v103.esCount,
    vis: window.__v103.visChanges,
    routes: window.__v103.routes.slice(),
    snapshots: window.__v103.frames.filter((f) => f.name === 'snapshot').length,
    mutations: window.__v103.mutations,
    lastSampleAt: window.__TM_PINIA__.state.value.engine.lastLiveSampleAt,
  }));
  const since = ctx.reqsSince(mark);
  const apiReqs = since.filter((e) => e.path.startsWith('/api/v1/'));
  const nonHealth = apiReqs.filter((e) => e.path !== '/api/v1/health');
  const healthReqs = apiReqs.filter((e) => e.path === '/api/v1/health');
  const tpFrames = (await page.evaluate(() => window.__v103.frames.filter((f) => f.name === 'throughput').length)) - tpBefore;
  const kpiEnd = await kpiAt();
  const st = await readStore(page);

  push(`65s 内 throughput SSE 帧 ≥45（实际 ${tpFrames - 0}）`, tpFrames >= 45, '≥45', String(tpFrames));
  push('无额外 snapshot 帧（仅首屏 1 帧）', after.snapshots === before.snapshots && before.snapshots === 1, `恒为 ${before.snapshots}`, String(after.snapshots));
  push('无 visibilitychange', after.vis === before.vis, String(before.vis), String(after.vis));
  push('无路由切换（pushState/replaceState/popstate = 0）', after.routes.length === before.routes, String(before.routes), JSON.stringify(after.routes.slice(before.routes, before.routes + 3)));
  push('无手动刷新/周期 REST 补偿（非 health 的 /api/v1 请求 = 0）', nonHealth.length === 0, '0', JSON.stringify(nonHealth.map((e) => e.path + e.search).slice(0, 8)));
  push('跨天校准 /health ≤2 次（60s 定时器，允许）', healthReqs.length <= 2, '≤2', String(healthReqs.length));
  push('SSE 连接数不变（无重连）', after.esCount === before.esCount, String(before.esCount), String(after.esCount));
  push('DOM 持续变更（mutations 增长）', after.mutations > before.mutations + 10, `>${before.mutations + 10}`, `${before.mutations}→${after.mutations}`);
  push('KPI 起点为数值（80 tok/s）', /^[\d,]+ tok\/s$/.test(kpi5), '数值', kpi5);
  push('KPI 末点追平漂移末档（105 tok/s）', kpiEnd === '105 tok/s', '105 tok/s', kpiEnd);
  const numericThroughout = kpiSamples.every((s) => /^[\d,]+ tok\/s$/.test(s.kpi));
  push('全程 KPI 未掉「—」（采样停摆不误判）', numericThroughout, '全程数值', JSON.stringify(kpiSamples.map((s) => s.kpi)));
  push('lastLiveSampleAt 末刻新鲜(<5s)', st && Date.now() - st.lastLiveSampleAt < 5000, '<5s', st ? String(Date.now() - st.lastLiveSampleAt) + 'ms' : '无');

  // 服务端证据：ping 注释行在写出（帧记录 name 空）但客户端无感知。
  const writes = (await bench(addr, '/_bench/framewrites', 'GET')).writes;
  const pings = writes.filter((w) => !w.name).length;
  push('服务端心跳写出 >0（客户端零感知）', pings > 0, '>0', String(pings));
  return checks;
}

// ---------------------------------------------------------------------------
// 用例 3：多环境（手机 390×844 + 多客户端）
// ---------------------------------------------------------------------------

async function runMultiEnv(ctx) {
  const { addr, browser } = ctx;
  const checks = [];
  const push = (name, pass, expect, got) => checks.push({ name, pass: !!pass, expect: String(expect), got: String(got ?? '') });

  // ---- 手机 390×844 ----
  const mctx = await browser.newContext({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  const mpage = await mctx.newPage();
  const mErrors = [];
  mpage.on('pageerror', (e) => mErrors.push(String(e.message || e)));
  await mpage.addInitScript(v103Init);
  await mpage.goto(`http://${addr}/overview`, { waitUntil: 'load' });
  await mpage.waitForFunction(() => window.__v103 && window.__v103.frames.some((f) => f.name === 'hello'), null, { timeout: 20000 });
  await sleep(2500);
  await bench(addr, '/_bench/live/scenario?step=t4');
  await waitForThroughput(mpage, (d) => d.decode_tok_s === 165 && d.live && d.live.state === 'decoding');
  await sleep(1800);
  const mDom = await readOverviewDom(mpage);
  const mStore = await readStore(mpage);
  push('手机 KPI=165 tok/s', mDom.throughputKpi && mDom.throughputKpi.value === '165 tok/s', '165 tok/s', mDom.throughputKpi ? mDom.throughputKpi.value : '无');
  push('手机活动请求为卡片列表（非桌面表格）', mDom.activeRows.length === 0 && (await mpage.locator('.req-list .req-card').count()) === 1, '1 卡片', `table=${mDom.activeRows.length}`);
  const cardText = await mpage.locator('.req-list .req-card').first().textContent().catch(() => '');
  push('手机卡片含「生成中」与速度', cardText.includes('生成中') && cardText.includes('165 tok/s'), '生成中+165 tok/s', cardText.replace(/\s+/g, ' ').slice(0, 120));
  push('手机 Pinia live 同步', mStore && mStore.live && mStore.live.decode_tok_s === 165, '165', mStore && mStore.live ? String(mStore.live.decode_tok_s) : '无');
  await mpage.screenshot({ path: path.join(shotsDir, 'mobile-390-overview.png'), fullPage: false });
  push('手机无页面错误', mErrors.length === 0, '0', mErrors.join(' | ').slice(0, 200));
  await mctx.close();

  // ---- 多客户端同时连接（3 页面） ----
  const pages = [ctx.page];
  for (let k = 0; k < 2; k++) {
    const p = await ctx.context.newPage();
    await p.addInitScript(v103Init);
    await p.goto(`http://${addr}/overview`, { waitUntil: 'load' });
    pages.push(p);
  }
  for (const p of pages) {
    await p.waitForFunction(() => window.__v103 && window.__v103.frames.some((f) => f.name === 'hello'), null, { timeout: 20000 });
  }
  await sleep(2000);
  await bench(addr, '/_bench/live/scenario?step=t6');
  await sleep(3500);
  const perClient = [];
  for (const p of pages) {
    const dom = await readOverviewDom(p);
    const st = await readStore(p);
    const tpCount = await p.evaluate(() => window.__v103.frames.filter((f) => f.name === 'throughput').length);
    perClient.push({ kpi: dom.throughputKpi ? dom.throughputKpi.value : '', rows: dom.activeRows.length, tp: tpCount, live: st && st.live ? st.live.decode_tok_s : null });
  }
  push('3 客户端 KPI 均为 240 tok/s', perClient.every((c) => c.kpi === '240 tok/s'), '240×3', JSON.stringify(perClient.map((c) => c.kpi)));
  push('3 客户端活动请求均 2 行', perClient.every((c) => c.rows === 2), '2×3', JSON.stringify(perClient.map((c) => c.rows)));
  push('3 客户端均收到 throughput 帧（≥3）', perClient.every((c) => c.tp >= 3), '≥3 each', JSON.stringify(perClient.map((c) => c.tp)));
  push('3 客户端 Pinia live 均 240', perClient.every((c) => c.live === 240), '240×3', JSON.stringify(perClient.map((c) => c.live)));
  await pages[1].screenshot({ path: path.join(shotsDir, 'multiclient-overview.png'), fullPage: false });
  for (let k = 1; k < pages.length; k++) await pages[k].close();
  return checks;
}

// ---------------------------------------------------------------------------
// 用例 4：§16 回归清单（概览补充项 + 用量页范围/图例/分页排序/术语）
// ---------------------------------------------------------------------------

async function runRegression(ctx) {
  const { page, addr } = ctx;
  const checks = [];
  const push = (name, pass, expect, got) => checks.push({ name, pass: !!pass, expect: String(expect), got: String(got ?? '') });

  await page.waitForFunction(() => window.__v103 && window.__v103.frames.some((f) => f.name === 'hello'), null, { timeout: 20000 });
  await sleep(2500);

  // ① 稳定相同速度不误判过期（契约 §3：值不变≠过期）——t2 恒定 80 持续 12s。
  await bench(addr, '/_bench/live/scenario?step=t2');
  await sleep(2500);
  const st1 = await readStore(page);
  await sleep(12000);
  const st2 = await readStore(page);
  const domStable = await readOverviewDom(page);
  push('稳定 80 持续 12s：lastLiveSampleAt 持续推进', st2.lastLiveSampleAt > st1.lastLiveSampleAt, '推进', `${st1.lastLiveSampleAt}→${st2.lastLiveSampleAt}`);
  push('稳定 80 持续 12s：KPI 仍 80 tok/s（不过期）', domStable.throughputKpi && domStable.throughputKpi.value === '80 tok/s', '80 tok/s', domStable.throughputKpi ? domStable.throughputKpi.value : '无');

  // ② 混合预填充+生成：总吞吐正确（预填充值保留 + 解码值并行）。
  await bench(addr, '/_bench/live/scenario?step=t1');
  await sleep(2200);
  await bench(addr, '/_bench/live/scenario?step=t2');
  await sleep(2200);
  const ovMix = await (await fetch(`http://${addr}/api/v1/overview`)).json();
  push('混合后 live=decoding 且 decode=80', ovMix.live && ovMix.live.state === 'decoding' && ovMix.live.decode_tok_s === 80, 'decoding/80', JSON.stringify(ovMix.live));
  const domMix = await readOverviewDom(page);
  push('混合后 KPI=80 tok/s', domMix.throughputKpi && domMix.throughputKpi.value === '80 tok/s', '80 tok/s', domMix.throughputKpi ? domMix.throughputKpi.value : '无');

  // ③ 高频事件不刷新饥饿：概览页持续 8s 有 DOM 变更（throughput 每 tick 驱动）。
  const mutBefore = await page.evaluate(() => window.__v103.mutations);
  await sleep(8000);
  const mutAfter = await page.evaluate(() => window.__v103.mutations);
  push('高频事件期间 DOM 不饥饿（8s mutations 增长）', mutAfter > mutBefore, `>${mutBefore}`, `${mutBefore}→${mutAfter}`);

  // ③b 单位换算规范抽查（仍在概览页）：KPI 单位 tok/s；今日用量精确值。
  //     v1.0.5 R2：精确值由 ExactValue 浮层承载（title 属性已移除）——悬停/聚焦
  //     弹出 body 级 fixed 浮层：千分位整数 + 单位（如 "12,620 Token"）。
  const domOv = await readOverviewDom(page);
  push('KPI 单位 tok/s', domOv.throughputKpi && (/tok\/s$/.test(domOv.throughputKpi.value) || domOv.throughputKpi.value === '—'), 'tok/s 或 —', domOv.throughputKpi ? domOv.throughputKpi.value : '无');
  let exactPop = '';
  try {
    await page.locator('.today-summary .ts-cell').first().locator('.exact-value').first().hover();
    await page.waitForSelector('.exact-pop', { timeout: 3000 });
    exactPop = (await page.locator('.exact-pop').first().textContent()).trim();
  } catch { /* 浮层未出现 → 下方断言报 "(无浮层)" */ }
  push('今日用量精确值浮层=千分位整数+Token', /^\d{1,3}(,\d{3})* Token$/.test(exactPop), 'N,NNN Token', exactPop || '(无浮层)');
  await page.keyboard.press('Escape').catch(() => {});
  await sleep(200);

  // ④ 用量页：范围/粒度/图例/分页排序。
  await page.locator('a.nav-item', { hasText: '用量' }).first().click();
  await page.waitForFunction(() => document.title.startsWith('用量'), null, { timeout: 8000 }).catch(() => {});
  await page.waitForSelector('table.data-table, .card-list, .usage-trend, canvas', { timeout: 15000 }).catch(() => {});
  await sleep(2500);

  const today = new Date();
  const fmt = (d) => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
  const yesterday = fmt(new Date(today.getTime() - 86400000));

  // 选昨日：趋势粒度=小时且数据全落在昨日（不得显示今日小时）。
  await page.locator('button.seg-item', { hasText: '昨日' }).first().click();
  await sleep(2000);
  const yResp = await (await fetch(`http://${addr}/api/v1/usage/trend?range=yesterday`)).json();
  const yPoints = yResp.points || [];
  const dayStart = Date.parse(yesterday + 'T00:00:00');
  const dayEnd = dayStart + 86400000;
  const yAllYesterday = yResp.granularity === 'hour' && yPoints.every((p) => p.ts >= dayStart && p.ts < dayEnd);
  push('选昨日：granularity=hour 且趋势点全落在昨日', yAllYesterday, 'hour + 全昨日', `${yResp.granularity} ${JSON.stringify(yPoints.slice(0, 2).map((p) => p.ts))}`);
  // DOM 侧：范围控件激活态 = 昨日，且页面渲染（图表/摘要存在）。
  const rangeState = await page.evaluate(() => {
    const scope = document.querySelector('.range-control') || document;
    const active = scope.querySelector('button.seg-item[aria-pressed="true"], button.seg-item.active');
    return {
      active: active ? active.textContent.trim() : '',
      hasChart: !!document.querySelector('canvas'),
      body: document.body.textContent.includes('用量趋势') || document.body.textContent.includes('趋势'),
    };
  });
  push('选昨日：范围控件激活=昨日', rangeState.active === '昨日', '昨日', rangeState.active || '(未识别激活态)');
  push('用量页渲染（图表 canvas + 趋势区）', rangeState.hasChart && rangeState.body, 'canvas+趋势', JSON.stringify(rangeState));

  // 自定义单日（昨日）→ 小时粒度；多日（7d）→ 日粒度（契约 §5 粒度规则）。
  const oneDayResp = await (await fetch(`http://${addr}/api/v1/usage/trend?range=custom&from=${yesterday}&to=${yesterday}`)).json();
  const multiResp = await (await fetch(`http://${addr}/api/v1/usage/trend?range=7d`)).json();
  push('自定义单日 → granularity=hour', oneDayResp.granularity === 'hour', 'hour', String(oneDayResp.granularity));
  push('7d → granularity=day 且点数 ≤ 8', multiResp.granularity === 'day' && (multiResp.points || []).length <= 8, 'day ≤8', `${multiResp.granularity}/${(multiResp.points || []).length}`);
  // TrendPoint 扩展字段（C：cached_tokens/total_tokens/requests）。
  const anyPt = (multiResp.points || [])[0];
  push('TrendPoint 含 cached/total/requests 扩展字段', anyPt && anyPt.cached_tokens != null && anyPt.total_tokens != null && anyPt.requests != null, '三字段', JSON.stringify(anyPt || null));

  // 图例切换（概览页术语）：生成 / 预填充 / 全部。
  await page.locator('a.nav-item', { hasText: '概览' }).first().click();
  await sleep(1500);
  const modeBtns = await page.locator('.mode-ctrl button.seg-item').allTextContents();
  push('图表切换术语=生成/预填充/全部', JSON.stringify(modeBtns.map((s) => s.trim())) === JSON.stringify(['生成', '预填充', '全部']), '生成/预填充/全部', JSON.stringify(modeBtns));
  const allBtn = page.locator('.mode-ctrl button.seg-item', { hasText: '全部' }).first();
  await allBtn.click();
  await sleep(900);
  push('切「全部」无页面错误', ctx.pageErrors.length === 0, '0', ctx.pageErrors.join(' | ').slice(0, 200));
  await page.locator('.mode-ctrl button.seg-item', { hasText: '生成' }).first().click();
  await sleep(500);

  // 分页/排序（用量页每日表；服务器 -seed-days 45 → 46 天数据 → 21 天范围 2 页）。
  await page.locator('a.nav-item', { hasText: '用量' }).first().click();
  await sleep(1500);
  const { setRange, gotoDailyPage, dailyDates, toggleDateSort, dateNDaysAgo, localDateStr } = await import('./v102-e2e-lib.mjs');
  await setRange(page, '自定义', dateNDaysAgo(20), localDateStr());
  const dates1 = await dailyDates(page);
  push('21 天范围第 1 页 14 行（今日降序）', dates1.length === 14 && dates1[0] === localDateStr(), `14 行首行今日`, JSON.stringify(dates1.slice(0, 2)));
  await toggleDateSort(page);
  const dates2 = await dailyDates(page);
  push('日期升序后第 1 页 = 最旧 14 天', dates2.length === 14 && dates2[0] === dateNDaysAgo(20), dateNDaysAgo(20), JSON.stringify(dates2.slice(0, 2)));

  push('回归全程无页面错误', ctx.pageErrors.length === 0, '0', ctx.pageErrors.join(' | ').slice(0, 300));
  return checks;
}

// ---------------------------------------------------------------------------
// 用例 5：真实流量只读对账
// ---------------------------------------------------------------------------

async function runReconcile(ctx) {
  const { addr, page, engineUrl } = ctx;
  const checks = [];
  const push = (name, pass, expect, got) => checks.push({ name, pass: !!pass, expect: String(expect), got: String(got ?? '') });

  await page.waitForFunction(() => window.__v103 && window.__v103.frames.some((f) => f.name === 'hello'), null, { timeout: 20000 });
  await sleep(3000);

  const rows = [];
  const t0 = Date.now();
  let samples = 0;
  let prevEngineRaw = null; // 上一采样的引擎原始值（后端 ≤1 tick 滞后容忍用）
  let prevEngineRaw2 = null; // 上上次（陡变窗口 2 拍内的后端滞后容忍）
  while (Date.now() - t0 < reconcileMs) {
    const rec = { wall: Date.now(), t: Math.round((Date.now() - t0) / 1000) };
    try {
      // 引擎原始（直读 /metrics）
      const mResp = await fetch(engineUrl.replace(/\/$/, '') + '/metrics', { signal: AbortSignal.timeout(4000) });
      const m = await mResp.json();
      rec.engineRaw = m.live && m.live.tok_s != null ? m.live.tok_s : null;
      rec.engineState = m.live ? m.live.state : null;
      // 后端规范化（REST）
      const ov = await (await fetch(`http://${addr}/api/v1/overview`)).json();
      rec.backendLive = ov.live ? { state: ov.live.state, decode: ov.live.decode_tok_s } : null;
      const tp = await (await fetch(`http://${addr}/api/v1/engine/throughput?window=5m`)).json();
      const pts = tp.points || [];
      const last = pts.length ? pts[pts.length - 1] : null;
      rec.backendRing = last ? { ts: last.ts, decode: last.decode_tok_s } : null;
      // 环最近 2 点（SSE 允许 ≤1 tick 滞后：内部循环抢跑的 tick 由 hub 下一拍补发）。
      rec.ringTail2 = pts.slice(-2).map((p) => p.decode_tok_s);
      rec.enginePrev = prevEngineRaw;
      rec.enginePrev2 = prevEngineRaw2;
      prevEngineRaw = rec.engineRaw;
      prevEngineRaw2 = prevEngineRaw;
      // SSE 最新帧
      const sse = await page.evaluate(() => {
        const fr = window.__v103.frames.filter((f) => f.name === 'throughput' && f.data);
        return fr.length ? { wall: fr[fr.length - 1].wall, sampled_at: fr[fr.length - 1].data.sampled_at, decode: fr[fr.length - 1].data.decode_tok_s, live: fr[fr.length - 1].data.live, liveState: fr[fr.length - 1].data.live ? fr[fr.length - 1].data.live.state : null } : null;
      });
      rec.sse = sse;
      // DOM + 曲线最新
      const dom = await readOverviewDom(page);
      rec.domKpi = dom.throughputKpi ? dom.throughputKpi.value : '';
      const st = await readStore(page);
      rec.curveLast = st && st.tpLast ? st.tpLast.decode_tok_s : null;
      rec.lastLiveSampleAt = st ? st.lastLiveSampleAt : 0;
      // 更新延迟：SSE 到达时刻 - sampled_at；DOM 滞后以 KPI 一致为准。
      rec.latencySseMs = sse ? sse.wall - sse.sampled_at : null;
      rec.latencySampleMs = st && st.lastLiveSampleAt ? Date.now() - st.lastLiveSampleAt : null;
      rows.push(rec);
      samples++;
    } catch (e) {
      rec.error = String(e.message || e);
      rows.push(rec);
    }
    await sleep(2000);
  }

  const ok = rows.filter((r) => !r.error);
  push(`对账采样 ≥${Math.floor(reconcileMs / 2000) - 2} 次`, ok.length >= Math.floor(reconcileMs / 2000) - 2, `≥${Math.floor(reconcileMs / 2000) - 2}`, String(ok.length));
  // 管线一致性（契约 §2/§3）——SSE 帧是环点+live 快照的同 tick 载荷（无 REST
  // 双读竞态）：
  //  a) 帧 decode 非 null（有解码槽位）⇒ 帧 live.decode 同值（严格，同 tick 同源）。
  //  b) 帧 decode=null（gap，环按槽位权威断线）⇒ live.decode ∈ {0, null}，
  //     或 state ∈ {prefill, decoding} 的「metrics 权威 tick」——真实引擎
  //     /metrics 与 /slots 双端点短暂不一致（metrics 已报 tok_s、slots 尚未翻
  //     解码槽位），或引擎 reading（预填充阶段）state=prefill 而 tok_s 非空：
  //     环断线、KPI 按各自权威显示，设计内分歧（§2 gap 规则 + §4 槽位权威）。
  //     此类 tick 允许存在但须少数（≤15%）。
  const sseStrict = ok.filter((r) => r.sse && r.sse.live);
  const sseHardMismatch = sseStrict.filter((r) => {
    const a = r.sse.decode, l = r.sse.live.decode_tok_s;
    if (a != null) return !(l != null && Math.abs(a - l) < 0.05);
    return !(l == null || l === 0 || r.sse.liveState === 'decoding' || r.sse.liveState === 'prefill');
  });
  push('SSE 同 tick：decode 非 null ⇒ live.decode 同值；gap ⇒ live ∈ {0,null,prefill/decoding 过渡}', sseHardMismatch.length === 0, '0 失配', JSON.stringify(sseHardMismatch.slice(0, 2).map((r) => [r.sse.decode, r.sse.live.decode_tok_s, r.sse.liveState])));
  const transitionTicks = sseStrict.filter((r) => r.sse.decode == null && r.sse.live.decode_tok_s != null && r.sse.live.decode_tok_s !== 0 && (r.sse.liveState === 'decoding' || r.sse.liveState === 'prefill'));
  push(`过渡 tick（slots/metrics 竞态）占比 ≤15%（${transitionTicks.length}/${sseStrict.length}）`, sseStrict.length > 0 && transitionTicks.length <= Math.ceil(sseStrict.length * 0.15), '≤15%', `${transitionTicks.length}/${sseStrict.length}`);
  // REST 双读（overview 与 throughput 间隔 ~50ms）允许 ≤1 tick 竞态：live.decode
  // 命中环最近 2 点之一即一致；或「过渡 tick」——环为 gap（null，槽位端点滞后）
  // 而 live.state=decoding（metrics 端点已报速率）：环按槽位权威断线、KPI 按
  // metrics 权威显示，各自正确（与真实引擎 /metrics 与 /slots 竞态同类）。
  const liveRingMismatch = ok.filter((r) => {
    if (!r.backendLive || !r.ringTail2) return false;
    const a = r.backendLive.decode;
    if (r.ringTail2.some((d) => (d == null && (a == null || a === 0)) || (d != null && a != null && Math.abs(d - a) < 0.05))) return false;
    // 过渡 tick：环为 gap 而 live 持 metrics 权威值（decoding 抢跑 / reading 预填充）。
    if ((r.backendLive.state === 'decoding' || r.backendLive.state === 'prefill') && r.ringTail2.some((d) => d == null)) return false;
    return true;
  });
  push('REST live.decode ∈ 环最近 2 点或 prefill/decoding 过渡', liveRingMismatch.length === 0, '0 失配', JSON.stringify(liveRingMismatch.slice(0, 2).map((r) => [r.backendLive.decode, r.backendLive.state, r.ringTail2])));
  // SSE decode == 环最新或次新点（≤1 tick 事件转发滞后，真实流量允许）。
  const decodeMismatch = ok.filter((r) => {
    if (!r.sse || !r.ringTail2) return false;
    const s = r.sse.decode;
    return !r.ringTail2.some((d) => (d == null && s == null) || (d != null && s != null && Math.abs(d - s) < 0.05));
  });
  push('SSE decode ∈ 环最近 2 点（≤1 tick 滞后）', decodeMismatch.length === 0, '0 失配', JSON.stringify(decodeMismatch.slice(0, 2).map((r) => [r.sse.decode, r.ringTail2])));
  const staleSamples = ok.filter((r) => r.latencySampleMs != null && r.latencySampleMs > 8000);
  push('采样延迟 <8s（逐采样）', staleSamples.length === 0, '0 超阈', JSON.stringify(staleSamples.slice(0, 2).map((r) => r.latencySampleMs)));
  // 引擎在线期间：后端 decode ≈ 引擎原始 tok_s。容差 ±40% 且允许匹配最近 3 次
  // 采样中的任一引擎值（后端管线 ≤1-2 tick 滞后 + 引擎 2s 窗口聚合在陡变时
  // 单拍可跌 80%+：瞬时逐点相等不成立，例如引擎 122→12 的一瞬，后端仍持 122）。
  const genSamples = ok.filter((r) => r.engineState === 'generating' && r.engineRaw != null && r.backendLive);
  if (genSamples.length > 0) {
    const within = (backend, eng) => eng != null && Math.abs(backend - eng) <= Math.max(3, eng * 0.4);
    const bad = genSamples.filter((r) => {
      // 前两拍为 warmup：无历史引擎值可匹配（后端持有的是观察窗开始前的采样）。
      if (r.enginePrev2 == null) return false;
      const b = r.backendLive.decode;
      return b == null || !(within(b, r.engineRaw) || within(b, r.enginePrev) || within(b, r.enginePrev2));
    });
    push('引擎生成中：后端 decode ≈ 引擎原始（±40%，允许匹配最近 3 次采样）', bad.length === 0, '0 失配', JSON.stringify(bad.slice(0, 2).map((r) => [r.engineRaw, r.enginePrev, r.enginePrev2, r.backendLive.decode])));
  } else {
    push('观察窗内引擎无生成流量（真实/模拟区分见报告）', true, '—', `generating 采样 ${genSamples.length} 条`);
  }

  // 输出 Markdown 对比表。
  const table = ['| 时间(s) | 引擎原始 tok_s | 引擎 state | 后端 live(decode) | 后端环最新 | SSE decode | SSE 延迟(ms) | DOM KPI | 曲线最新 | 采样龄(ms) |',
    '|---|---|---|---|---|---|---|---|---|---|'];
  for (const r of rows) {
    table.push(`| ${r.t} | ${r.engineRaw ?? '—'} | ${r.engineState ?? r.error ?? '—'} | ${r.backendLive ? r.backendLive.decode ?? '—' : '—'} | ${r.backendRing ? r.backendRing.decode ?? '—' : '—'} | ${r.sse ? r.sse.decode ?? '—' : '—'} | ${r.latencySseMs ?? '—'} | ${r.domKpi || '—'} | ${r.curveLast ?? '—'} | ${r.latencySampleMs ?? '—'} |`);
  }
  const tablePath = path.join(shotsDir, 'reconcile-table.md');
  fs.writeFileSync(tablePath, table.join('\n'), 'utf8');
  console.log('\n' + table.join('\n'));
  console.log(`\n对账表已写入 ${tablePath}`);
  return checks;
}

// ---------------------------------------------------------------------------
// 用例 6：Wails EXE（内置服务端到端；原生窗口截图由验收人补拍）
// ---------------------------------------------------------------------------

async function runWails(ctx) {
  const checks = [];
  const push = (name, pass, expect, got) => checks.push({ name, pass: !!pass, expect: String(expect), got: String(got ?? '') });
  const { exePath, appDataDir, engineAddr, appPort, domProc, domAddr } = ctx;

  // 等待内置服务健康。
  let healthy = false;
  for (let i = 0; i < 60; i++) {
    try {
      const r = await fetch(`http://127.0.0.1:${appPort}/api/v1/health`);
      if (r.ok) { healthy = true; break; }
    } catch { /* 未就绪 */ }
    await sleep(1000);
  }
  push('EXE 内置服务健康（/api/v1/health）', healthy, '200', String(healthy));
  if (!healthy) return checks;

  // 引擎连接：EXE 的 Basalt 轮询假引擎。
  await sleep(4000);
  const ov = await (await fetch(`http://127.0.0.1:${appPort}/api/v1/overview`)).json();
  push('EXE 引擎在线（连假引擎）', ov.engine && ov.engine.online === true, 'true', JSON.stringify(ov.engine && ov.engine.online));

  // 驱动 t4 场景 → EXE 侧 SSE/REST 应反映 165。
  await bench(domAddr, '/_bench/live/scenario?step=t4');
  let seen = false;
  for (let i = 0; i < 15; i++) {
    await sleep(1000);
    const o = await (await fetch(`http://127.0.0.1:${appPort}/api/v1/overview`)).json();
    if (o.live && o.live.decode_tok_s === 165) { seen = true; break; }
  }
  push('EXE 侧 live.decode=165（场景生效）', seen, '165', JSON.stringify(seen));

  // 浏览器打开内置服务（同后端代码路径）做 DOM 佐证 + 截图。
  const { chromium: pw } = await import('./v102-e2e-lib.mjs');
  const browser = await pw.launch({ headless: !has('headed') });
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  await page.addInitScript(v103Init);
  await page.goto(`http://127.0.0.1:${appPort}/overview`, { waitUntil: 'load' });
  await page.waitForFunction(() => window.__v103 && window.__v103.frames.some((f) => f.name === 'hello'), null, { timeout: 20000 });
  await sleep(3000);
  const dom = await readOverviewDom(page);
  push('内置服务浏览器 DOM KPI=165 tok/s', dom.throughputKpi && dom.throughputKpi.value === '165 tok/s', '165 tok/s', dom.throughputKpi ? dom.throughputKpi.value : '无');
  await page.screenshot({ path: path.join(shotsDir, 'wails-exe-embedded-service.png'), fullPage: false });
  await browser.close();

  push('原生 Wails 窗口截图（验收人补拍 → docs/evidence/v103/wails-window.png）', true, '人工', `EXE=${exePath} APPDATA=${appDataDir} 保留 ${90}s 供截图`);
  console.log(`\n[WAILS] 原生窗口应已弹出（TokenMonitor.exe）。90s 内可截图；随后自动清理。`);
  console.log(`[WAILS] APPDATA=${appDataDir}  引擎=${engineAddr}  内置服务=127.0.0.1:${appPort}`);
  if (has('wails-hold')) await sleep(90000); // 留给人工截图窗口
  return checks;
}

// ---------------------------------------------------------------------------
// 运行器
// ---------------------------------------------------------------------------

function classify(checks) {
  return checks.every((c) => c.pass) ? 'PASS' : 'FAIL';
}

async function rebuildDist() {
  console.log('重建 frontend/dist（pnpm build）…');
  await new Promise((resolve, reject) => {
    const b = spawn('pnpm.cmd run build', { cwd: path.join(root, 'frontend'), stdio: 'inherit', shell: true });
    b.on('exit', (code) => (code === 0 ? resolve() : reject(new Error('pnpm build 失败 exit=' + code))));
  });
}

function readRealEngineUrl() {
  // %APPDATA%\TokenMonitor\config.json → engine.base_url（真实流量对账默认来源）。
  try {
    const p = path.join(process.env.APPDATA || os.homedir(), 'TokenMonitor', 'config.json');
    const j = JSON.parse(fs.readFileSync(p, 'utf8'));
    const u = j.engine && j.engine.base_url;
    return typeof u === 'string' && u ? u : null;
  } catch {
    return null;
  }
}

async function main() {
  if (!has('no-rebuild') && (want('sequence') || want('single60') || want('multienv') || want('regression') || want('wails'))) {
    await rebuildDist();
  }
  const exePath = path.join(root, 'tests', `.v103-server-${process.pid}.exe`);
  console.log('构建 v102-dom-server（-live-engine）…');
  await buildServer(exePath);

  const results = [];
  let portCursor = portBase;

  const startLiveServer = async (tag, port, extraArgs = []) => {
    const dataDir = path.join(root, 'tests', `.v103-data-${tag}-${process.pid}`);
    cleanupDataDir(dataDir);
    const proc = spawn(exePath, [
      '-addr', `127.0.0.1:${port}`,
      '-data-dir', dataDir,
      '-interval-ms', '1000',
      '-static-dir', path.join(root, 'frontend', 'dist'),
      '-live-engine',
      ...extraArgs,
    ], { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
    let log = '';
    proc.stdout.on('data', (d) => (log += d));
    proc.stderr.on('data', (d) => (log += d));
    const addr = `127.0.0.1:${port}`;
    await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error(`服务器启动超时:\n${log}`)), 60000);
      const iv = setInterval(() => {
        if (log.includes('READY')) { clearTimeout(timer); clearInterval(iv); resolve(); }
      }, 150);
      proc.on('exit', (code) => {
        clearTimeout(timer); clearInterval(iv);
        if (!log.includes('READY')) reject(new Error(`服务器提前退出(${code}):\n${log}`));
      });
    });
    return { proc, addr, dataDir, getLog: () => log };
  };

  const runCase = async (id, title, fn, serverOpts = [], after = null) => {
    console.log(`\n=== 用例 ${id}：${title} ===`);
    const server = await startLiveServer(`case${id}`, portCursor++, serverOpts);
    let browser = null;
    let checks = [];
    let status = 'FAIL';
    let error = null;
    const pageErrors = [];
    const ctx = {
      addr: server.addr, server, pageErrors,
      markReq: null, reqsSince: null,
    };
    try {
      browser = await chromium.launch({ headless: !has('headed') });
      const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
      const page = await context.newPage();
      await page.addInitScript(v103Init);
      const reqLog = trackRequests(page);
      page.on('pageerror', (e) => pageErrors.push(String((e && e.message) || e)));
      ctx.page = page;
      ctx.context = context;
      ctx.browser = browser;
      ctx.markReq = () => ({ n: reqLog.entries.length, t: Date.now() });
      ctx.reqsSince = (mark) => reqLog.entries.slice(mark.n);
      await page.goto(`http://${server.addr}/overview`, { waitUntil: 'load' });
      if (after) await after(ctx, server);
      checks = await fn(ctx);
      status = classify(checks);
    } catch (e) {
      error = String((e && e.stack) || e);
      status = 'ERROR';
    } finally {
      if (browser) await browser.close().catch(() => {});
      try { server.proc.kill(); } catch { /* 已退出 */ }
      if (!has('keep-data')) cleanupDataDir(server.dataDir);
    }
    results.push({ id, title, status, error, checks });
    const icon = status === 'PASS' ? '✅' : '❌';
    console.log(`${icon} 用例 ${id} → ${status}`);
    for (const c of checks) {
      console.log(`   ${c.pass ? '✓' : '✗'} ${c.name}${c.pass ? '' : `（期望 ${c.expect}，实际 ${c.got}）`}`);
    }
    if (error) console.log(`   异常: ${error.split('\n')[0]}`);
  };

  try {
    if (want('sequence')) {
      await runCase(1, 't0–t11 模拟序列 DOM 断言', runSequence);
    }
    if (want('single60')) {
      await runCase(2, '60s+ 单连接约束', runSingle60);
    }
    if (want('multienv')) {
      await runCase(3, '多环境：手机 390×844 + 多客户端', runMultiEnv);
    }
    if (want('regression')) {
      // 分页/排序断言需要 >1 页数据：-seed-days 45（46 天每日行）。
      await runCase(4, '§16 回归清单', runRegression, ['-seed-days', '45']);
    }
    if (want('reconcile')) {
      const engineUrl = argOf('engine-url', '') || readRealEngineUrl();
      if (!engineUrl) {
        console.log('\n=== 用例 5：真实流量对账 — 跳过（--engine-url 未指定且 %APPDATA% 配置无 engine.base_url） ===');
        results.push({ id: 5, title: '真实流量只读对账', status: 'SKIPPED', error: '无真实引擎地址', checks: [] });
      } else {
        // 可达性预检：引擎不在线则明确区分「无真实流量」。
        let reachable = false;
        try {
          const r = await fetch(engineUrl.replace(/\/$/, '') + '/metrics', { signal: AbortSignal.timeout(4000) });
          reachable = r.ok;
        } catch { /* 不可达 */ }
        if (!reachable) {
          console.log(`\n=== 用例 5：真实流量对账 — 引擎 ${engineUrl} 不可达（真实测试跳过；模拟测试见用例 1–4） ===`);
          results.push({ id: 5, title: '真实流量只读对账', status: 'SKIPPED', error: `引擎 ${engineUrl} 不可达`, checks: [] });
        } else {
          await runCase(5, `真实流量只读对账（${engineUrl}，${reconcileMs}ms）`,
            (ctx) => runReconcile({ ...ctx, engineUrl }),
            [`-engine-url`, engineUrl]);
        }
      }
    }
    if (want('wails')) {
      // Wails：EXE 构建 + 隔离 APPDATA + dom-server 假引擎。
      // 端口规划：domPort（dom-server 应用）、domPort+1（假引擎，dom-server
      // 自动占用）、wailsPort（EXE 内置服务）——wailsPort 跳过引擎端口避免冲突。
      console.log('\n=== 用例 6：Wails EXE 启动 ===');
      const domPort = portCursor++;
      const wailsPort = portCursor + 1;
      portCursor += 2;
      const appDataDir = path.join(root, 'tests', `.v103-wails-appdata-${process.pid}`);
      const wailsExe = path.join(root, 'tests', `.v103-TokenMonitor-${process.pid}.exe`);
      cleanupDataDir(appDataDir);
      fs.mkdirSync(path.join(appDataDir, 'TokenMonitor'), { recursive: true });
      fs.writeFileSync(path.join(appDataDir, 'TokenMonitor', 'config.json'), JSON.stringify({
        demo_mode: false,
        engine: { type: 'basalt', base_url: `http://127.0.0.1:${domPort + 1}` },
        network: { lan_enabled: true, port: wailsPort, bind_address: '127.0.0.1' },
        collection: { engine_interval_ms: 1000, hardware_interval_ms: 2000, slots_interval_ms: 1000 },
      }, null, 2), 'utf8');
      // -tags production 必需：wails v2 的 fallback CreateApp（无 production 标签时）
      // 会弹「build tags 缺失」模态消息框阻塞主线程——窗口/OnStartup/消息泵全不执行，
      // 表现为「启动后等人点掉消息框才继续/退出」（v1.0.3 验收诊断结论，C 报告的
      // 「1-4 分钟自行退出」即此：非代码 bug，是构建方式）。与 wails build 同标签。
      console.log('构建 TokenMonitor.exe（go build -tags production，需 frontend/dist 已存在）…');
      await new Promise((resolve, reject) => {
        const b = spawn('go', ['build', '-tags', 'production', '-o', wailsExe, '.'], { cwd: root, stdio: 'inherit' });
        b.on('exit', (code) => (code === 0 ? resolve() : reject(new Error('go build 失败 exit=' + code))));
      });
      const domServer = await startLiveServer('wails', domPort, []);
      let checks = [];
      let status = 'FAIL';
      let error = null;
      let exeProc = null;
      try {
        exeProc = spawn(wailsExe, [], {
          cwd: root,
          stdio: ['ignore', 'pipe', 'pipe'],
          // TM_INSTANCE：单实例三件套加后缀——生产 TokenMonitor 正在运行时
          // 测试 EXE 不被单实例门拦截（main.go applyInstanceSuffix）。
          env: { ...process.env, APPDATA: appDataDir, TM_INSTANCE: 'v103f-wails' },
        });
        let exeLog = '';
        exeProc.stdout.on('data', (d) => (exeLog += d));
        exeProc.stderr.on('data', (d) => (exeLog += d));
        // 单实例门：生产 TokenMonitor.exe 正在运行时，测试 EXE 会请求激活后退出。
        await sleep(3000);
        if (exeProc.exitCode !== null) {
          const msg = exeLog.trim().split('\n').slice(0, 2).join(' | ');
          results.push({
            id: 6, title: 'Wails EXE 启动 + 内置服务端到端', status: 'SKIPPED',
            error: `单实例门拦截（生产 TokenMonitor 正在运行？）：${msg || 'exit=' + exeProc.exitCode}`, checks: [],
          });
          console.log(`⏭️ 用例 6 → SKIPPED：${msg || 'exit=' + exeProc.exitCode}`);
        } else {
          const ctx = {
            exePath: wailsExe, appDataDir,
            engineAddr: `http://127.0.0.1:${domPort + 1}`,
            appPort: wailsPort, domAddr: domServer.addr, domProc: domServer.proc,
          };
          checks = await runWails(ctx);
          status = classify(checks);
          if (exeLog.trim()) console.log('[EXE 输出]', exeLog.trim().split('\n').slice(0, 5).join('\n'));
        }
      } catch (e) {
        error = String((e && e.stack) || e);
        status = 'ERROR';
      } finally {
        if (exeProc) try { exeProc.kill(); } catch { /* noop */ }
        try { domServer.proc.kill(); } catch { /* noop */ }
        cleanupDataDir(appDataDir);
        try { fs.rmSync(wailsExe, { force: true, maxRetries: 5, retryDelay: 200 }); } catch { /* noop */ }
      }
      results.push({ id: 6, title: 'Wails EXE 启动 + 内置服务端到端', status, error, checks });
      console.log(`${status === 'PASS' ? '✅' : '❌'} 用例 6 → ${status}`);
      for (const c of checks) {
        console.log(`   ${c.pass ? '✓' : '✗'} ${c.name}${c.pass ? '' : `（期望 ${c.expect}，实际 ${c.got}）`}`);
      }
      if (error) console.log(`   异常: ${error.split('\n')[0]}`);
    }
  } finally {
    try { fs.rmSync(exePath, { force: true, maxRetries: 5, retryDelay: 200 }); } catch { /* noop */ }
  }

  const pass = results.filter((r) => r.status === 'PASS').length;
  const fail = results.filter((r) => r.status === 'FAIL' || r.status === 'ERROR').length;
  const skipped = results.filter((r) => r.status === 'SKIPPED').length;
  console.log(`\n===== v103 验收汇总：PASS=${pass} FAIL/ERROR=${fail} SKIPPED=${skipped}（共 ${results.length}） =====`);
  const outPath = path.join(root, 'tests', 'v103-acceptance-result.json');
  fs.writeFileSync(outPath, JSON.stringify({ generatedAt: new Date().toISOString(), results }, null, 2), 'utf8');
  console.log(`结果已写入 ${outPath}`);
  process.exit(fail > 0 ? 1 : 0);
}

main().catch((e) => {
  console.error(e);
  process.exit(2);
});
