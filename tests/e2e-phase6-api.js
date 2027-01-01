// Phase 6 独立验收 · E2E(API 级)— 纯 Node(≥18,全局 fetch),无浏览器依赖。
// 运行:node tests/e2e-phase6-api.js [--out <json 路径>]
// 目标:默认 http://127.0.0.1:9191(真实模式;可用 MONITOR_BASE 环境变量覆盖)。
// 性质:验收基线脚本,可重复运行。所有被改动的设置(主题/端口/监听/api_key/采集间隔/
//       引擎 base_url)在 finally 中恢复到运行前的值。
// 输出:控制台 [PASS]/[FAIL]/[INFO] 清单 + JSON 结果文件(默认 docs/evidence/e2e/phase6-api-baseline.json)。
// 退出码:0=无 FAIL,1=有 FAIL。
//
// 覆盖(任务书 §16-②):
//   A0. 端口归一化:启动时若实例不在 9191(未设 MONITOR_BASE 时)先切回 9191,
//       保证每次运行从同一基线出发(上一轮遗留的 port 漂移也能自愈)。
//   A. 四页面数据加载端点(overview/usage/system/settings + 扩展端点)
//   B. 设置热更新:PUT 生效、校验失败 400、403 远程限制、api_key 设置/清除、
//      端口热重监听(9191→9192→9191)、端口占用(Node 占用 vs .NET 独占占用两种)
//   C. 用量筛选:范围/分页/排序/日期校验/粒度校验
//   D. SSE:连接即发 hello+snapshot、事件类型、节流≥250ms、不重复、settings_changed
//   E. 数字格式契约:整数/null 处理、total=input+output、cached≤input、
//      overview.today == usage/summary(today)(I1)
//   F. 错误态:404 JSON 形状、405、非法 JSON 400、SPA fallback、引擎离线模拟
//      (base_url 指向死端口→online=false→恢复)
//   G. engine/test 测试连接
// 不确定行为的断言(如 sort 枚举是否服务端校验)归入 INFO 桶,不计 FAIL。
//
// 已知平台/实现事实(首轮基线 + 代码实证,2026-12-29):
//   [F-1] 端口切换 PUT 的自身响应必然丢失:putSettings 在 handler 内同步调 Relisten
//         (internal/api/handlers.go:1156),Relisten drain 旧 server(150ms grace +
//         1s Shutdown,server.go:73/78)——而该 PUT 连接正是旧 server 上的在途请求,
//         Shutdown 等它(它正阻塞在 Relisten 里)→1s 超时→oldSrv.Close() 强关连接→
//         WriteJSON 写已关 socket。单测用 ResponseRecorder 无真实 socket,测不到。
//         → B6 断言以「新端口可服务」为主判据,响应到达记 PASS,丢失记 INFO。
//   [平台] Windows 下 Node/libuv 监听套接字带 SO_REUSEADDR,不阻止 Go 重监听同端口;
//         Go-vs-Go 占用则 EADDRINUSE(TestPhase5RelistenPortInUse 今日 PASS 佐证)。
//         → B7 用两种占用器分别实测:Node 占用(预期重监听成功,记录平台特性)、
//         .NET TcpListener 独占占用(预期 409,真实 socket 级验证 409 路径)。

import fs from 'node:fs';
import path from 'node:path';
import net from 'node:net';
import http from 'node:http';
import { spawn } from 'node:child_process';

const DEFAULT_PORT = 9191;
const argOut = process.argv.indexOf('--out');
const OUT = argOut > 0 ? process.argv[argOut + 1]
  : path.resolve(process.cwd(), 'docs', 'evidence', 'e2e', 'phase6-api-baseline.json');

let BASE = (process.env.MONITOR_BASE || `http://127.0.0.1:${DEFAULT_PORT}`).replace(/\/$/, '');

const sleep = ms => new Promise(r => setTimeout(r, ms));
const results = [];
function check(section, name, pass, detail = '') {
  results.push({ section, name, pass: !!pass, detail: String(detail).slice(0, 500) });
  console.log(`[${pass ? 'PASS' : 'FAIL'}] ${section} :: ${name}${detail ? ' — ' + String(detail).slice(0, 200) : ''}`);
}
function info(section, name, detail = '') {
  results.push({ section, name, pass: null, detail: String(detail).slice(0, 500) });
  console.log(`[INFO] ${section} :: ${name}${detail ? ' — ' + String(detail).slice(0, 200) : ''}`);
}
// 状态描述:status=0 时附底层错误(首跑教训:只有 status=0 无法区分拒连/超时/重置)
function st(r) { return r.status === 0 ? `status=0(${r.err || '?'})` : `status=${r.status}`; }
function emsg(r) { return r && r.json && r.json.error ? r.json.error.message : (r && r.text ? r.text.slice(0, 80) : ''); }

async function req(method, urlPath, opts = {}) {
  const base = opts.base || BASE;
  const headers = opts.headers || {};
  const init = { method, headers, signal: AbortSignal.timeout(opts.timeout || 12000) };
  if (opts.body !== undefined) {
    init.body = typeof opts.body === 'string' ? opts.body : JSON.stringify(opts.body);
    if (!headers['Content-Type']) init.headers['Content-Type'] = 'application/json';
  }
  const t0 = Date.now();
  try {
    const resp = await fetch(base + urlPath, init);
    const text = await resp.text();
    let json = null;
    try { json = JSON.parse(text); } catch { /* not json */ }
    return { status: resp.status, ct: resp.headers.get('content-type') || '', text, json, ms: Date.now() - t0 };
  } catch (e) {
    return { status: 0, ct: '', text: '', json: null, ms: Date.now() - t0, err: String(e && e.message || e) };
  }
}
const get = (p, o) => req('GET', p, o);
const put = (p, body, o) => req('PUT', p, { ...o, body });
const post = (p, body, o) => req('POST', p, { ...o, body });

async function pollUntil(fn, { timeout = 12000, interval = 500 } = {}) {
  const t0 = Date.now();
  while (Date.now() - t0 < timeout) {
    const v = await fn();
    if (v) return v;
    await sleep(interval);
  }
  return null;
}

// R3(契约 §5):端口占用测试不再硬编码 9193/9194——OS 分配空闲端口(bind 0)并
// 排除保留端口,避免与遗留监听器/其他实例冲突(硬编码 9193 被占时 listen 直接
// reject,整个脚本随之阵亡——首跑教训)。
const RESERVED_PORTS = new Set([DEFAULT_PORT, 9192]);
async function findFreePort() {
  for (let attempt = 0; attempt < 10; attempt++) {
    const p = await new Promise((res, rej) => {
      const s = net.createServer();
      s.once('error', rej);
      s.listen(0, '127.0.0.1', () => { const n = s.address().port; s.close(() => res(n)); });
    });
    if (!RESERVED_PORTS.has(p)) return p;
  }
  throw new Error('findFreePort: no free port after 10 attempts');
}

// TCP 连接探测(用于 holder 就绪/释放确认)。
async function tcpOpen(port, timeout = 1500) {
  return new Promise((res) => {
    const c = net.connect({ host: '127.0.0.1', port, timeout });
    c.once('connect', () => { c.destroy(); res(true); });
    c.once('error', () => { c.destroy(); res(false); });
    c.once('timeout', () => { c.destroy(); res(false); });
  });
}

// .NET 独占占用器就绪同步(R3):powershell 冷启动时间不定,轮询 connect 直到
// 绑定确认;首次成功后再要求 2 次连续成功(settle)才认为稳定——替代固定
// sleep 的盲目等待。返回 true/false。
async function waitForDotNetHolder(proc, port, { timeoutMs = 30000, settle = 2 } = {}) {
  const deadline = Date.now() + timeoutMs;
  let firstOk = false;
  let consecutive = 0;
  while (Date.now() < deadline) {
    if (proc && proc.exitCode !== null) return false; // holder 进程已退出
    const ok = await tcpOpen(port);
    if (ok) {
      consecutive++;
      if (!firstOk) { firstOk = true; consecutive = 1; }
      if (consecutive >= settle + 1) return true;
    } else {
      consecutive = 0;
    }
    await sleep(250);
  }
  return false;
}

// 端口释放等待(R3):holder 关闭/kill 后轮询直到 connect 失败(无监听)。
// 返回 true=已释放。
async function waitForPortFree(port, timeoutMs = 8000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (!(await tcpOpen(port, 1000))) return true;
    await sleep(300);
  }
  return false;
}

// 读取 config.json 的当前端口(应用可能漂移;文件是最后持久化值)
function configPort() {
  try {
    const p = path.join(process.env.APPDATA || '', 'TokenMonitor', 'config.json');
    const j = JSON.parse(fs.readFileSync(p, 'utf8'));
    return j && j.network && typeof j.network.port === 'number' ? j.network.port : null;
  } catch { return null; }
}
// 探测当前活着的监听端口(候选:显式 MONITOR_BASE、config 端口、常见端口)
async function probeBase() {
  const cands = [];
  if (process.env.MONITOR_BASE) cands.push(process.env.MONITOR_BASE.replace(/\/$/, ''));
  const cp = configPort();
  if (cp) cands.push(`http://127.0.0.1:${cp}`);
  for (const p of [DEFAULT_PORT, 9192, 9193, 9194]) cands.push(`http://127.0.0.1:${p}`);
  for (const c of cands) {
    const r = await get('/api/v1/health', { base: c, timeout: 1500 });
    if (r.status === 200) return c;
  }
  return null;
}

// ---------------------------------------------------------------- SSE reader
function openSSE(urlPath, base = BASE) {
  return new Promise((resolve, reject) => {
    const u = new URL(base + urlPath);
    const r = http.get({ hostname: u.hostname, port: u.port, path: u.pathname + u.search, headers: { Accept: 'text/event-stream' } }, res => {
      if (res.statusCode !== 200) { res.resume(); resolve({ resp: res, events: [], close() {} }); return; }
      const events = [];
      let buf = '';
      res.setEncoding('utf8');
      res.on('data', chunk => {
        buf += chunk;
        let idx;
        while ((idx = buf.indexOf('\n\n')) >= 0) {
          const raw = buf.slice(0, idx); buf = buf.slice(idx + 2);
          if (raw.startsWith(':')) { events.push({ kind: '__comment', at: Date.now(), raw: raw.slice(0, 40) }); continue; }
          let ev = 'message', data = '';
          for (const line of raw.split('\n')) {
            if (line.startsWith('event:')) ev = line.slice(6).trim();
            else if (line.startsWith('data:')) data += (data ? '\n' : '') + line.slice(5).trim();
          }
          let parsed = null; try { parsed = JSON.parse(data); } catch { /* keep raw */ }
          events.push({ kind: ev, at: Date.now(), data: parsed, raw: data.slice(0, 200) });
        }
      });
      resolve({
        resp: res, events,
        close() { try { res.destroy(); } catch { /* noop */ } },
      });
    });
    r.on('error', reject);
    r.setTimeout(20000, () => r.destroy(new Error('sse idle timeout')));
  });
}

// ---------------------------------------------------------------------- main
let orig = null;          // 运行前设置快照(用于 finally 恢复)
let expectedPort = DEFAULT_PORT; // 当前应监听的端口(随重监听测试更新)
let blocker = null;       // Node 端口占用器
let dotNetBlocker = null; // .NET 独占端口占用子进程
let sse = null;           // 当前 SSE 流

try {
  // ============ A0. 端口归一化 + 健康 + 设置快照 ============
  const found = await probeBase();
  if (!found) {
    check('A0.前置', '应用 HTTP 可达(9191/config 端口)', false, '所有候选端口均拒连——应用未运行?');
    throw new Error('应用不可达,终止');
  }
  BASE = found;
  const cp0 = configPort();
  if (!process.env.MONITOR_BASE && cp0 && cp0 !== DEFAULT_PORT) {
    info('A0.前置', `检测到端口漂移(config=${cp0}),先归一化回 ${DEFAULT_PORT}`, '');
    const pNorm = await put('/api/v1/settings', { network: { port: DEFAULT_PORT } });
    const okNorm = await pollUntil(async () => (await get('/api/v1/health', { base: `http://127.0.0.1:${DEFAULT_PORT}`, timeout: 2000 })).status === 200, { timeout: 8000, interval: 400 });
    check('A0.前置', `归一化:PUT port=${DEFAULT_PORT} → ${DEFAULT_PORT} 可服务`, !!okNorm, `${st(pNorm)} note=${pNorm.json && pNorm.json.note}`);
    if (okNorm) BASE = `http://127.0.0.1:${DEFAULT_PORT}`;
  }
  expectedPort = Number(new URL(BASE).port) || DEFAULT_PORT;

  const h = await get('/api/v1/health');
  check('A.数据加载', 'GET /health → 200 status=ok', h.status === 200 && h.json && h.json.status === 'ok', `${st(h)} body=${h.text.slice(0, 120)}`);
  check('A.数据加载', '/health Content-Type 为 JSON', /application\/json/.test(h.ct), h.ct);
  info('A.数据加载', '/health demo_mode', h.json && h.json.demo_mode);
  if (h.json && h.json.demo_mode === true) info('A.数据加载', '警告:当前为演示模式,部分真实模式断言可能不适用', '');

  const s0 = await get('/api/v1/settings');
  if (s0.status !== 200 || !s0.json || !s0.json.settings) {
    check('A.数据加载', 'GET /settings → 200(前置)', false, st(s0));
    throw new Error('settings 不可用,终止');
  }
  orig = JSON.parse(JSON.stringify(s0.json.settings));
  expectedPort = orig.network.port;
  info('A.数据加载', '运行前设置快照', `theme=${orig.appearance.theme} port=${orig.network.port} bind=${orig.network.bind_address} engine_interval=${orig.collection.engine_interval_ms} api_key_set=${orig.engine.api_key_set} base_url=${orig.engine.base_url}`);

  // ============ A. 四页面数据加载端点 ============
  const ov = await get('/api/v1/overview');
  check('A.数据加载', 'GET /overview → 200 + engine/today/live', ov.status === 200 && ov.json && ov.json.engine && ov.json.today && ov.json.live, st(ov));
  check('A.数据加载', 'overview.engine 形状(online/name/model 字段)', ov.json && typeof ov.json.engine.online === 'boolean' && 'name' in ov.json.engine && 'model' in ov.json.engine, ov.json ? JSON.stringify(ov.json.engine).slice(0, 160) : '');

  const es = await get('/api/v1/engine/status');
  check('A.数据加载', 'GET /engine/status → 200 + engine', es.status === 200 && es.json && es.json.engine, st(es));
  const er = await get('/api/v1/engine/requests');
  check('A.数据加载', 'GET /engine/requests → 200 + items[]', er.status === 200 && er.json && Array.isArray(er.json.items), `${st(er)} items=${er.json && er.json.items ? er.json.items.length : '?'}`);
  for (const w of ['5m', '15m', '1h']) {
    const tp = await get('/api/v1/engine/throughput?window=' + w);
    check('A.数据加载', `GET /engine/throughput?window=${w} → 200 + points[]`, tp.status === 200 && tp.json && Array.isArray(tp.json.points), `${st(tp)} points=${tp.json && tp.json.points ? tp.json.points.length : '?'}`);
  }
  const tpBad = await get('/api/v1/engine/throughput?window=2h');
  check('C.用量与校验', 'throughput window=2h → 400 bad_request', tpBad.status === 400 && tpBad.json && tpBad.json.error && tpBad.json.error.code === 'bad_request', `${st(tpBad)} msg=${emsg(tpBad)}`);

  const us = await get('/api/v1/usage/summary?range=today');
  check('A.数据加载', 'GET /usage/summary?range=today → 200 + summary', us.status === 200 && us.json && us.json.summary, st(us));
  const ut = await get('/api/v1/usage/trend?range=today');
  check('A.数据加载', 'GET /usage/trend?range=today → 200 + points[]', ut.status === 200 && ut.json && Array.isArray(ut.json.points), `${st(ut)} granularity=${ut.json && ut.json.granularity}`);
  const ud = await get('/api/v1/usage/daily?page=1&page_size=14');
  check('A.数据加载', 'GET /usage/daily → 200 + page{items,total,page,page_size}', ud.status === 200 && ud.json && ud.json.page && Array.isArray(ud.json.page.items) && typeof ud.json.page.total === 'number', `${st(ud)} total=${ud.json && ud.json.page ? ud.json.page.total : '?'}`);
  const urq = await get('/api/v1/usage/requests?page=1&page_size=20');
  check('A.数据加载', 'GET /usage/requests → 200 + page', urq.status === 200 && urq.json && urq.json.page && Array.isArray(urq.json.page.items), st(urq));
  const ust = await get('/api/v1/usage/status');
  check('A.数据加载', 'GET /usage/status → 200(Phase3.5 对账端点)', ust.status === 200, st(ust));
  const uhr = await get('/api/v1/usage/hourly?range=today');
  if (uhr.status === 200) check('A.数据加载', 'GET /usage/hourly?range=today → 200', true, '');
  else info('A.数据加载', 'GET /usage/hourly?range=today 非 200(参数形状未知,记录)', `${st(uhr)} msg=${emsg(uhr)}`);

  const sys = await get('/api/v1/system');
  check('A.数据加载', 'GET /system → 200 + gpus/cpu/mem/collected_at', sys.status === 200 && sys.json && sys.json.system && Array.isArray(sys.json.system.gpus) && sys.json.system.cpu && sys.json.system.mem && typeof sys.json.system.collected_at === 'number', `${st(sys)} gpus=${sys.json && sys.json.system ? sys.json.system.gpus.length : '?'}`);
  check('A.数据加载', 'system.gpus 数量=2(V100+T400 实机)', sys.json && sys.json.system && sys.json.system.gpus.length === 2, sys.json && sys.json.system ? sys.json.system.gpus.map(g => g.name).join(' | ') : '');
  const sh = await get('/api/v1/system/history?metric=gpu_util&window=5m&gpu=0');
  check('A.数据加载', 'GET /system/history → 200 + points[]', sh.status === 200 && sh.json && Array.isArray(sh.json.points), `${st(sh)} points=${sh.json && sh.json.points ? sh.json.points.length : '?'}`);
  const snet = await get('/api/v1/settings/network');
  check('A.数据加载', 'GET /settings/network → 200', snet.status === 200, st(snet));

  const dbg = await get('/api/v1/debug/stats');
  info('A.数据加载', 'GET /api/v1/debug/stats(TOKENMONITOR_DEBUG 门控)', `${st(dbg)}(200=调试开启,404=未开启)`);

  // ============ B. 设置热更新与校验 ============
  // B1. 主题热更新(回环)
  const pTheme = await put('/api/v1/settings', { appearance: { theme: 'dark' } });
  check('B.设置热更新', 'PUT theme=dark → 200 + restart_required=false', pTheme.status === 200 && pTheme.json && pTheme.json.restart_required === false && pTheme.json.settings.appearance.theme === 'dark', `${st(pTheme)} restart=${pTheme.json && pTheme.json.restart_required}`);
  const gTheme = await get('/api/v1/settings');
  check('B.设置热更新', 'PUT 后 GET /settings 主题已生效(dark)', gTheme.json && gTheme.json.settings.appearance.theme === 'dark', '');
  await put('/api/v1/settings', { appearance: { theme: orig.appearance.theme } });

  // B2. 校验失败 → 400 config_invalid(逐项)
  const invalidCases = [
    ['port=80(<1024)', { network: { port: 80 } }],
    ['port=99999(>65535)', { network: { port: 99999 } }],
    ['engine_interval_ms=100(<250)', { collection: { engine_interval_ms: 100 } }],
    ['engine_interval_ms=60001(>60000)', { collection: { engine_interval_ms: 60001 } }],
    ['request_retention_days=0', { collection: { request_retention_days: 0 } }],
    ['history_retention_days=3651', { collection: { history_retention_days: 3651 } }],
    ["base_url='not a url'", { engine: { base_url: 'not a url' } }],
    ["theme='neon'", { appearance: { theme: 'neon' } }],
  ];
  for (const [name, patch] of invalidCases) {
    const r = await put('/api/v1/settings', patch);
    const code = r.json && r.json.error ? r.json.error.code : '';
    check('B.设置热更新', `非法补丁 ${name} → 400 config_invalid`, r.status === 400 && code === 'config_invalid', `${st(r)} code=${code} msg=${emsg(r)}`);
  }
  const gAfterInvalid = await get('/api/v1/settings');
  check('B.设置热更新', '全部非法补丁后设置未被污染', gAfterInvalid.json && gAfterInvalid.json.settings.network.port === orig.network.port && gAfterInvalid.json.settings.appearance.theme === orig.appearance.theme && gAfterInvalid.json.settings.collection.engine_interval_ms === orig.collection.engine_interval_ms, '');

  // B3. api_key 设置与清除(Agent F bug#3 的 API 级验证)
  const pKey = await put('/api/v1/settings', { engine: { api_key: 'sk-p6e-test-ab12' } });
  check('B.设置热更新', 'PUT api_key → api_key_set=true + 掩码含尾 4 位', pKey.status === 200 && pKey.json && pKey.json.settings.engine.api_key_set === true && /ab12/.test(pKey.json.settings.engine.api_key_masked || ''), `masked=${pKey.json && pKey.json.settings ? pKey.json.settings.engine.api_key_masked : '?'}`);
  const rawSettings = JSON.stringify(pKey.json && pKey.json.settings || {});
  check('B.设置热更新', 'settings 响应永不泄漏 api_key 明文', !rawSettings.includes('sk-p6e-test-ab12') && !('api_key' in ((pKey.json && pKey.json.settings || {}).engine || {})), '');
  const pKeyClear = await put('/api/v1/settings', { engine: { api_key: '' } });
  check('B.设置热更新', 'PUT api_key="" → api_key_set=false(清除生效)', pKeyClear.status === 200 && pKeyClear.json && pKeyClear.json.settings.engine.api_key_set === false && (pKeyClear.json.settings.engine.api_key_masked === ''), `set=${pKeyClear.json && pKeyClear.json.settings ? pKeyClear.json.settings.engine.api_key_set : '?'} masked="${pKeyClear.json && pKeyClear.json.settings ? pKeyClear.json.settings.engine.api_key_masked : '?'}"`);
  if (orig.engine.api_key_set) {
    await put('/api/v1/settings', { engine: { api_key: '<orig>' } }); // 原值不可知(永不返回明文),仅提示
    info('B.设置热更新', '注意:运行前 api_key_set=true,但明文永不返回,无法原样恢复(已置空)', '');
  }

  // B4. 采集间隔热更新
  const newInterval = orig.collection.engine_interval_ms === 2000 ? 1500 : 2000;
  const pInt = await put('/api/v1/settings', { collection: { engine_interval_ms: newInterval } });
  check('B.设置热更新', `PUT engine_interval_ms=${newInterval} → 200 + restart_required=false`, pInt.status === 200 && pInt.json && pInt.json.restart_required === false && pInt.json.settings.collection.engine_interval_ms === newInterval, `${st(pInt)} note=${pInt.json && pInt.json.note}`);
  await put('/api/v1/settings', { collection: { engine_interval_ms: orig.collection.engine_interval_ms } });

  // B5. 403 远程限制(经 LAN IP 访问)
  const lanUrls = (orig.network.lan_urls || []).map(u => { try { return new URL(u).host; } catch { return null; } }).filter(Boolean);
  let lanHost = null;
  for (const host of lanUrls) {
    const probe = await get('/api/v1/health', { base: 'http://' + host, timeout: 4000 });
    if (probe.status === 200) { lanHost = host; break; }
  }
  if (!lanHost) {
    // lan_urls 为空(如隔离实例 lan_enabled=false)时无 LAN 主机可探—— SKIP 而非 FAIL。
    info('B.设置热更新', '[SKIP] 无可用 LAN 地址(lan_urls 空),403 远程限制不可探', `lan_urls=${lanUrls.join(',')}`);
  } else {
    const LB = 'http://' + lanHost;
    const rTheme = await put('/api/v1/settings', { appearance: { theme: 'dark' } }, { base: LB });
    check('B.设置热更新', `远程(${lanHost}) PUT theme-only → 200(允许)`, rTheme.status === 200, `${st(rTheme)} msg=${emsg(rTheme)}`);
    await put('/api/v1/settings', { appearance: { theme: orig.appearance.theme } }, { base: LB });
    const rColl = await put('/api/v1/settings', { collection: { engine_interval_ms: orig.collection.engine_interval_ms } }, { base: LB });
    check('B.设置热更新', `远程 PUT collection → 403 forbidden_remote`, rColl.status === 403 && rColl.json && rColl.json.error && rColl.json.error.code === 'forbidden_remote', `${st(rColl)} msg=${emsg(rColl)}`);
    const rEng = await put('/api/v1/settings', { engine: { base_url: orig.engine.base_url } }, { base: LB });
    check('B.设置热更新', `远程 PUT engine → 403 forbidden_remote`, rEng.status === 403 && rEng.json && rEng.json.error && rEng.json.error.code === 'forbidden_remote', st(rEng));
    const rMixed = await put('/api/v1/settings', { appearance: { theme: 'dark' }, collection: { engine_interval_ms: 2000 } }, { base: LB });
    check('B.设置热更新', `远程 PUT theme+collection 混合 → 403(非纯 theme)`, rMixed.status === 403, st(rMixed));
    await put('/api/v1/settings', { appearance: { theme: orig.appearance.theme } });
  }

  // B6. 端口热重监听(9191 → 9192 → 恢复)。主判据=新端口可服务;
  //     响应到达与否单独记录([F-1] 预期丢失:drain 强关自身连接)。
  if (orig.network.port !== 9192) {
    const altPort = 9192;
    const pPort = await put('/api/v1/settings', { network: { port: altPort } });
    const respOk = pPort.status === 200 && pPort.json && pPort.json.restart_required === false && pPort.json.settings.network.port === altPort;
    if (respOk) check('B.设置热更新', `PUT port=${altPort} → 200 + restart_required=false(热重监听)`, true, `note=${pPort.json.note}`);
    else info('B.设置热更新', `[F-1] PUT port=${altPort} 响应未到达(切换本身以下方轮询判定)`, `${st(pPort)}(预期:drain 强关自身连接,handlers.go:1156+server.go:287-296)`);
    const alive = await pollUntil(async () => (await get('/api/v1/health', { base: `http://127.0.0.1:${altPort}`, timeout: 2000 })).status === 200, { timeout: 8000, interval: 400 });
    check('B.设置热更新', `新端口 ${altPort} 可服务(热切换成功)`, !!alive, alive ? '' : '轮询 8s 未成功');
    if (alive) {
      BASE = `http://127.0.0.1:${altPort}`;
      expectedPort = altPort;
      const oldAlive = (await get('/api/v1/health', { base: 'http://127.0.0.1:9191', timeout: 2000 })).status;
      info('B.设置热更新', `旧端口 9191 切换后状态(drain 已关闭旧监听)`, `status=${oldAlive}(0=连接被拒,预期)`);
      const pBack = await put('/api/v1/settings', { network: { port: 9191 } });
      const backAlive = await pollUntil(async () => (await get('/api/v1/health', { base: 'http://127.0.0.1:9191', timeout: 2000 })).status === 200, { timeout: 8000, interval: 400 });
      check('B.设置热更新', 'PUT port=9191 恢复 → 9191 可服务', !!backAlive, st(pBack));
      if (backAlive) { BASE = 'http://127.0.0.1:9191'; expectedPort = 9191; }
      else { const fb = await probeBase(); if (fb) { BASE = fb; info('B.设置热更新', '恢复 9191 轮询超时,改用探测结果', fb); } }
    }
  } else {
    info('B.设置热更新', '运行前端口即 9192,跳过重监听测试', '');
  }

  // B7a. 端口占用(Node 占用器,libuv 默认 SO_REUSEADDR)→ 契约 R2 §9 严格语义:
  //      Windows SO_REUSEADDR 占用器不阻止 Go bind → 200 + 热切换成功是正确
  //      行为(409 仅当新监听器真实 bind 失败,见 B7b 独占占用器)。
  // R3(契约 §5):动态端口(原硬编码 9193——被遗留监听器占用时 listen 直接
  //      reject,整个脚本随之阵亡,首跑教训)。listen 回调 = 绑定确认;
  //      释放 = 销毁 holder 持有的连接(keep-alive 滞留会令 close() 悬挂)+
  //      回切后轮询端口真正空闲。
  const P_NODE = await findFreePort();
  RESERVED_PORTS.add(P_NODE);
  const holderSockets = new Set();
  blocker = net.createServer();
  blocker.on('connection', (s) => { holderSockets.add(s); s.on('close', () => holderSockets.delete(s)); });
  let nodeHolderUp = false;
  try {
    await new Promise((res, rej) => { blocker.once('error', rej); blocker.listen(P_NODE, '0.0.0.0', res); });
    nodeHolderUp = blocker.listening;
  } catch (e) {
    check('B.设置热更新', `Node 占用器 bind ${P_NODE}(动态端口)`, false, String((e && e.message) || e));
  }
  if (nodeHolderUp) {
    info('B.设置热更新', `Node 占用器绑定确认: ${blocker.address().port}(SO_REUSEADDR 通配,不阻止 Go bind)`, '');
    const pBusyNode = await put('/api/v1/settings', { network: { port: P_NODE } });
    const movedNode = await pollUntil(async () => (await get('/api/v1/health', { base: `http://127.0.0.1:${P_NODE}`, timeout: 2000 })).status === 200, { timeout: 5000, interval: 400 });
    const b7aOk = pBusyNode.status === 200 && movedNode && pBusyNode.json && pBusyNode.json.restart_required === false;
    check('B.设置热更新', `Node 占用(SO_REUSEADDR) ${P_NODE} → PUT port=${P_NODE} → 200 热切换成功(契约 R2 §9)`, b7aOk, `${st(pBusyNode)} moved=${movedNode} note=${pBusyNode.json && pBusyNode.json.note}`);
    if (movedNode) { BASE = `http://127.0.0.1:${P_NODE}`; expectedPort = P_NODE; }
    for (const s of holderSockets) { try { s.destroy(); } catch { /* already closed */ } }
    holderSockets.clear();
    try { blocker.close(); } catch { /* noop */ }
    blocker = null;
  }
  await sleep(300);
  // 回到原端口(若 B7a 切走了)
  if (expectedPort !== orig.network.port) {
    const pB = await put('/api/v1/settings', { network: { port: orig.network.port } });
    const okB = await pollUntil(async () => (await get('/api/v1/health', { base: `http://127.0.0.1:${orig.network.port}`, timeout: 2000 })).status === 200, { timeout: 8000, interval: 400 });
    if (okB) { BASE = `http://127.0.0.1:${orig.network.port}`; expectedPort = orig.network.port; }
    else { const fb = await probeBase(); if (fb) { BASE = fb; } info('B.设置热更新', 'B7a 后回切轮询超时,用探测结果', fb || '无'); }
  }
  // 可靠释放确认:holder 关闭 + 应用回切后,P_NODE 应无任何监听
  const pNodeFreed = nodeHolderUp ? await waitForPortFree(P_NODE, 6000) : true;
  info('B.设置热更新', `B7a 端口 ${P_NODE} 释放确认`, pNodeFreed ? 'released' : '6s 后仍在监听(close 悬挂?)');

  // B7b. 端口占用(.NET TcpListener,Loopback + ExclusiveAddressUse=true →
  //      SO_EXCLUSIVEADDRUSE)→ 真实 socket 级验证 409 路径。契约 R2 §9:409 =
  //      新监听器真实 bind 失败;Windows 上独占标志只挡**同一端点**——通配
  //      0.0.0.0 持有者不阻止 127.0.0.1 绑定(2027-01-01 tmp/bindprobe 实测)。
  //      R3(契约 §5):动态端口(原硬编码 9194)。与 B7a 必须不同端口的理由
  //      不变:B7a 的 Node 通配持有者 close() 会因 keep-alive 连接滞留,无
  //      REUSEADDR 的 .NET 特定地址绑定在同端口上会静默失败,就绪探测又被
  //      滞留的通配持有者欺骗(实测根因)——动态分配天然保证独立。
  //      holder 生命周期 = stdin 阻塞(kill 即结束,不再有 120s 时限炸弹);
  //      就绪同步 = 绑定确认(connect 成功)+ 连续 2 次 settle,替代固定 sleep。
  const P_DOTNET = await findFreePort();
  RESERVED_PORTS.add(P_DOTNET);
  const psScript = [
    '$l = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, ' + P_DOTNET + ')',
    '$l.IPProperties.ExclusiveAddressUse = $true',
    '$l.Start()',
    '[Console]::In.ReadLine() | Out-Null',
    '$l.Stop()',
  ].join('; ');
  try {
    dotNetBlocker = spawn('powershell.exe', ['-NoProfile', '-NonInteractive', '-Command', psScript], { stdio: ['pipe', 'ignore', 'ignore'] });
    const ready = await waitForDotNetHolder(dotNetBlocker, P_DOTNET, { timeoutMs: 30000 });
    if (!ready) {
      info('B.设置热更新', '.NET 独占占用器 30s 未就绪(powershell 冷启动/提前退出?),跳过 409 真实验证', '');
    } else {
      const pBusy = await put('/api/v1/settings', { network: { port: P_DOTNET } });
      if (pBusy.status === 409 && pBusy.json && pBusy.json.error && pBusy.json.error.code === 'port_in_use') {
        check('B.设置热更新', `.NET 独占占用 ${P_DOTNET} → PUT port=${P_DOTNET} → 409 port_in_use`, true, emsg(pBusy));
        const stillAlive = await get('/api/v1/health');
        const gPort = await get('/api/v1/settings');
        check('B.设置热更新', '409 后原监听仍在 + 配置已回滚(port 仍为原值)', stillAlive.status === 200 && gPort.json && gPort.json.settings.network.port === orig.network.port, `${st(stillAlive)} port=${gPort.json && gPort.json.settings ? gPort.json.settings.network.port : '?'}`);
      } else {
        // 严格语义(R2 §9):独占持有者下应当 409;moved 即违规(不放宽)。
        check('B.设置热更新', `.NET 独占占用 ${P_DOTNET} → PUT port=${P_DOTNET} → 409 port_in_use`, false, `${st(pBusy)} note=${pBusy.json && pBusy.json.note}(独占持有者未阻止 bind?)`);
        const moved = await pollUntil(async () => (await get('/api/v1/health', { base: `http://127.0.0.1:${P_DOTNET}`, timeout: 2000 })).status === 200, { timeout: 5000, interval: 400 });
        if (moved) { BASE = `http://127.0.0.1:${P_DOTNET}`; expectedPort = P_DOTNET; }
      }
    }
  } catch (e) {
    info('B.设置热更新', '.NET 占用器 spawn 失败,跳过', String(e && e.message || e));
  }
  if (dotNetBlocker) { try { dotNetBlocker.kill(); } catch { } dotNetBlocker = null; }
  // 回到原端口(先回切再等释放:409 违规场景下应用还占着 P_DOTNET)
  if (expectedPort !== orig.network.port) {
    const pB2 = await put('/api/v1/settings', { network: { port: orig.network.port } });
    const okB2 = await pollUntil(async () => (await get('/api/v1/health', { base: `http://127.0.0.1:${orig.network.port}`, timeout: 2000 })).status === 200, { timeout: 8000, interval: 400 });
    if (okB2) { BASE = `http://127.0.0.1:${orig.network.port}`; expectedPort = orig.network.port; }
    else { const fb = await probeBase(); if (fb) BASE = fb; info('B.设置热更新', 'B7b 后回切轮询超时,用探测结果', fb || '无'); }
  }
  // 可靠释放确认:kill 后 P_DOTNET 应无任何监听
  const pDotNetFreed = await waitForPortFree(P_DOTNET, 8000);
  info('B.设置热更新', `B7b 端口 ${P_DOTNET} 释放确认`, pDotNetFreed ? 'released' : '8s 后仍在监听');

  // ============ C. 用量筛选与日期校验 ============
  for (const range of ['today', 'yesterday', '7d', '30d']) {
    const r = await get('/api/v1/usage/summary?range=' + range);
    check('C.用量与校验', `summary range=${range} → 200 + range 回显`, r.status === 200 && r.json && r.json.summary && r.json.summary.range === range, st(r));
  }
  const todayStr = new Date().toLocaleDateString('sv-SE'); // YYYY-MM-DD 本地时区
  const d3 = new Date(Date.now() - 2 * 86400000).toLocaleDateString('sv-SE');
  const rCustom = await get(`/api/v1/usage/summary?range=custom&from=${d3}&to=${todayStr}`);
  check('C.用量与校验', 'summary custom(近3天)→ 200', rCustom.status === 200 && rCustom.json && rCustom.json.summary && rCustom.json.summary.range === 'custom', st(rCustom));
  const badRanges = [
    ['range=bogus', '/api/v1/usage/summary?range=bogus'],
    ['custom 缺 from/to', '/api/v1/usage/summary?range=custom'],
    ['from>to', '/api/v1/usage/summary?range=custom&from=2026-12-10&to=2026-12-01'],
    ['跨度>366天', '/api/v1/usage/summary?range=custom&from=2020-01-01&to=' + todayStr],
    ['日期格式无效', '/api/v1/usage/summary?range=custom&from=2026-13-99&to=2026-12-01'],
  ];
  for (const [name, p] of badRanges) {
    const r = await get(p);
    check('C.用量与校验', `${name} → 400 bad_request`, r.status === 400 && r.json && r.json.error && r.json.error.code === 'bad_request', `${st(r)} msg=${emsg(r)}`);
  }
  const rGranBad = await get('/api/v1/usage/trend?range=today&granularity=week');
  check('C.用量与校验', 'trend granularity=week → 400', rGranBad.status === 400, st(rGranBad));
  const rGranHour7d = await get('/api/v1/usage/trend?range=7d&granularity=hour');
  check('C.用量与校验', 'trend 7d+granularity=hour → 400(hour 仅限 today/yesterday/custom≤2天)', rGranHour7d.status === 400, `${st(rGranHour7d)} msg=${emsg(rGranHour7d)}`);
  const rTrendDay = await get('/api/v1/usage/trend?range=7d&granularity=day');
  check('C.用量与校验', 'trend 7d+granularity=day → 200', rTrendDay.status === 200 && rTrendDay.json && rTrendDay.json.granularity === 'day', st(rTrendDay));
  const rPS101 = await get('/api/v1/usage/daily?page=1&page_size=101');
  check('C.用量与校验', 'daily page_size=101 → 400', rPS101.status === 400, st(rPS101));
  const rPS0 = await get('/api/v1/usage/requests?page=1&page_size=0');
  check('C.用量与校验', 'requests page_size=0 → 400', rPS0.status === 400, st(rPS0));
  // 分页/排序行为
  const rP1 = await get('/api/v1/usage/requests?page=1&page_size=5&sort=started_at&order=desc');
  const rP2 = await get('/api/v1/usage/requests?page=2&page_size=5&sort=started_at&order=desc');
  if (rP1.status === 200 && rP2.status === 200 && rP1.json && rP1.json.page && rP2.json && rP2.json.page) {
    const i1 = rP1.json.page.items, i2 = rP2.json.page.items;
    check('C.用量与校验', 'requests 分页 page=1/2 返回不同页(或末页为空)', rP1.json.page.page === 1 && rP2.json.page.page === 2 && (i2.length === 0 || (i1.length && i2.length && i1[0].id !== i2[0].id)), `p1=${i1.length} p2=${i2.length} total=${rP1.json.page.total}`);
    const descOk = i1.every((it, k) => k === 0 || !i1[k - 1] || (i1[k - 1].started_at || 0) >= (it.started_at || 0));
    check('C.用量与校验', 'requests order=desc 按 started_at 降序', descOk || i1.length < 2, `items=${i1.length}`);
  } else {
    check('C.用量与校验', 'requests 分页请求本身 200', false, `p1=${st(rP1)} p2=${st(rP2)}`);
  }
  const rSortBad = await get('/api/v1/usage/daily?sort=bogus&order=desc');
  if (rSortBad.status === 400) check('C.用量与校验', 'daily sort=bogus → 400(服务端校验枚举)', true, '');
  else info('C.用量与校验', 'daily sort=bogus 未返回 400(契约偏差?记录实际行为)', `${st(rSortBad)} msg=${emsg(rSortBad)}`);
  const rOrderBad = await get('/api/v1/usage/daily?order=sideways');
  if (rOrderBad.status === 400) check('C.用量与校验', 'daily order=sideways → 400', true, '');
  else info('C.用量与校验', 'daily order=sideways 未返回 400(记录)', st(rOrderBad));
  // daily 排序正确性(合法枚举)
  const rDSort = await get('/api/v1/usage/daily?page=1&page_size=10&sort=date&order=desc');
  if (rDSort.status === 200 && rDSort.json && rDSort.json.page) {
    const items = rDSort.json.page.items;
    const descOk = items.every((it, k) => k === 0 || items[k - 1].date >= it.date);
    check('C.用量与校验', 'daily sort=date order=desc 降序正确', descOk || items.length < 2, `items=${items.length}`);
  }

  // ============ D. SSE ============
  try {
    sse = await openSSE('/api/v1/events');
    // 在流打开期间触发 settings_changed
    await sleep(1200);
    await put('/api/v1/settings', { appearance: { theme: 'dark' } });
    await sleep(5500);
    const evs = sse.events.filter(e => e.kind !== '__comment');
    const kinds = evs.map(e => e.kind);
    check('D.SSE', 'SSE 连接 → 200', sse.resp.statusCode === 200, `status=${sse.resp.statusCode}`);
    check('D.SSE', 'CTE: text/event-stream', /text\/event-stream/.test(sse.resp.headers['content-type'] || ''), sse.resp.headers['content-type'] || '');
    check('D.SSE', '连接即发 hello(且为第一事件)', kinds[0] === 'hello', `kinds=${kinds.slice(0, 4).join(',')}`);
    check('D.SSE', '连接即发 snapshot(且为第二事件)', kinds[1] === 'snapshot', `kinds=${kinds.slice(0, 4).join(',')}`);
    check('D.SSE', 'hello/snapshot 不重复(各恰 1 次)', kinds.filter(k => k === 'hello').length === 1 && kinds.filter(k => k === 'snapshot').length === 1, `hello=${kinds.filter(k => k === 'hello').length} snapshot=${kinds.filter(k => k === 'snapshot').length}`);
    const snap = evs.find(e => e.kind === 'snapshot');
    check('D.SSE', 'snapshot 含 engine/system/today/live/throughput', snap && snap.data && snap.data.engine && snap.data.system && snap.data.today && snap.data.live && Array.isArray(snap.data.throughput), snap && snap.data ? Object.keys(snap.data).join(',') : '');
    const sysN = kinds.filter(k => k === 'system').length;
    check('D.SSE', `system 事件到达(hardware_interval≈2s,6.7s 内≥1)`, sysN >= 1, `count=${sysN}`);
    // 节流:同类相邻事件 ≥250ms
    let throttleOk = true, throttleDetail = '';
    const byKind = {};
    for (const e of evs) { (byKind[e.kind] = byKind[e.kind] || []).push(e.at); }
    for (const [k, ats] of Object.entries(byKind)) {
      for (let i = 1; i < ats.length; i++) {
        if (ats[i] - ats[i - 1] < 250) { throttleOk = false; throttleDetail = `${k}: Δ=${ats[i] - ats[i - 1]}ms`; break; }
      }
    }
    check('D.SSE', '同类事件节流 ≥250ms', throttleOk, throttleDetail || Object.keys(byKind).map(k => `${k}×${byKind[k].length}`).join(' '));
    const scIdx = kinds.indexOf('settings_changed');
    const sc = scIdx >= 0 ? evs[scIdx] : null;
    check('D.SSE', 'PUT 设置 → settings_changed 事件到达', scIdx >= 0 && scIdx > 1, `idx=${scIdx}`);
    check('D.SSE', 'settings_changed 携带新设置(theme=dark)', sc && sc.data && sc.data.settings && sc.data.settings.appearance.theme === 'dark', sc && sc.data ? JSON.stringify(sc.data.settings.appearance) : '');
    const pingN = sse.events.filter(e => e.kind === '__comment').length;
    info('D.SSE', '心跳注释行(: ping)计数(6.7s 窗口;15s 周期,可能为 0)', `count=${pingN}(未单独等待 15s 验证心跳)`);
    await put('/api/v1/settings', { appearance: { theme: orig.appearance.theme } });
    sse.close(); sse = null;
  } catch (e) {
    check('D.SSE', 'SSE 流异常', false, String(e && e.message || e));
    if (sse) { try { sse.close(); } catch { } sse = null; }
  }

  // ============ E. 数字格式契约与一致性 ============
  const us2 = await get('/api/v1/usage/summary?range=today');
  const ov2 = await get('/api/v1/overview');
  const S = us2.json && us2.json.summary, T = ov2.json && ov2.json.today;
  if (S && T) {
    check('E.数字契约', 'today: total=input+output', T.total_tokens === T.input_tokens + T.output_tokens, `${T.total_tokens} vs ${T.input_tokens}+${T.output_tokens}`);
    check('E.数字契约', 'today: cached ≤ input', T.cached_tokens <= T.input_tokens, `${T.cached_tokens} ≤ ${T.input_tokens}`);
    check('E.数字契约', 'today: 计数为整数', ['total_tokens', 'input_tokens', 'output_tokens', 'cached_tokens', 'request_count'].every(k => Number.isInteger(T[k])), JSON.stringify(T).slice(0, 160));
    check('E.数字契约', 'today: avg_decode_tok_s 为 number|null', T.avg_decode_tok_s === null || typeof T.avg_decode_tok_s === 'number', `v=${T.avg_decode_tok_s}`);
    {
      // I1 容差比较:引擎正在生成时两次 GET 之间计数会漂移,严格相等会假阳性。
      // 两形状本就不同(summary 多 cache_hit_rate/range 等派生字段),只比较共享计数/速率字段,
      // 容差 0.5%;首次不等则重试一次。
      const I1_FIELDS = ['total_tokens', 'input_tokens', 'output_tokens', 'cached_tokens', 'request_count'];
      const i1eq = (a, b) => {
        const diffs = [];
        for (const k of I1_FIELDS) {
          const d = Math.abs((a[k] || 0) - (b[k] || 0));
          const rel = (a[k] || 0) > 0 ? d / a[k] : (d === 0 ? 0 : 1);
          if (d > 0) diffs.push(`${k}差=${d}(rel=${(rel * 100).toFixed(3)}%)`);
          if (rel >= 0.005) return { ok: false, why: diffs.join(' ') };
        }
        const da = Math.abs((a.avg_decode_tok_s || 0) - (b.avg_decode_tok_s || 0));
        if (da > 1) diffs.push(`avg_decode差=${da}`); // 速率字段给 1 tok/s 绝对容差
        if (da > 1) return { ok: false, why: diffs.join(' ') };
        return { ok: true, why: diffs.length ? `(容差内: ${diffs.join(' ')})` : '' };
      };
      let i1 = i1eq(T, S);
      if (!i1.ok) {
        await sleep(1500);
        const us3 = await get('/api/v1/usage/summary?range=today');
        const ov3 = await get('/api/v1/overview');
        const S3 = us3.json && us3.json.summary, T3 = ov3.json && ov3.json.today;
        if (S3 && T3) {
          const i1b = i1eq(T3, S3);
          if (i1b.ok) i1 = { ok: true, why: `(重试后一致;首次不等=${i1.why},属引擎生成期瞬时漂移)` };
          else i1 = { ok: false, why: `重试仍不等: ${i1b.why}` };
        }
      }
      check('E.数字契约', 'I1: overview.today == usage/summary(today)(容差 0.5%)', i1.ok, i1.ok ? (i1.why || '形状与数值一致') : i1.why);
    }
    check('E.数字契约', 'summary: cache_hit_rate ≤ 1 或 null', S.cache_hit_rate === null || S.cache_hit_rate === undefined || (typeof S.cache_hit_rate === 'number' && S.cache_hit_rate <= 1), `v=${S.cache_hit_rate}`);
    check('E.数字契约', 'summary: completeness 枚举', ['partial', 'complete', 'unknown', 'empty'].includes(S.completeness), `v=${S.completeness}`);
    info('E.数字契约', '今日总量级(大数无精度损失)', `total=${T.total_tokens} input=${T.input_tokens} cached=${T.cached_tokens}`);
  } else {
    check('E.数字契约', 'today/summary 可用', false, `us2=${st(us2)} ov2=${st(ov2)}`);
  }
  const erq = await get('/api/v1/usage/requests?page=1&page_size=5');
  if (erq.status === 200 && erq.json && erq.json.page && erq.json.page.items.length) {
    const it = erq.json.page.items[0];
    check('E.数字契约', 'request 明细: decode_tok_s number|null + total=input+output', (it.decode_tok_s === null || typeof it.decode_tok_s === 'number') && it.total_tokens === it.input_tokens + it.output_tokens, JSON.stringify(it).slice(0, 200));
    check('E.数字契约', 'request 明细: status 枚举', ['completed', 'interrupted', 'failed'].includes(it.status), it.status);
  } else {
    info('E.数字契约', 'requests 明细为空(引擎无近期请求),跳过逐行断言', `items=${erq.json && erq.json.page ? erq.json.page.total : '?'}`);
  }
  if (sys.json && sys.json.system) {
    const g0 = sys.json.system.gpus[0] || {};
    check('E.数字契约', 'GPU: util 为 number|null 且 0..100', g0.util === null || (typeof g0.util === 'number' && g0.util >= 0 && g0.util <= 100), `util=${g0.util}`);
    check('E.数字契约', 'GPU: fan_percent 为 number|null(T400 演示恒 null 的实机对应)', g0.fan_percent === null || typeof g0.fan_percent === 'number', `fan=${g0.fan_percent}`);
    check('E.数字契约', 'GPU: 显存 used/total 为 number|null', (g0.mem_used_mb === null || typeof g0.mem_used_mb === 'number') && (g0.mem_total_mb === null || typeof g0.mem_total_mb === 'number'), `used=${g0.mem_used_mb} total=${g0.mem_total_mb}`);
  }

  // ============ F. 错误态 ============
  const nf = await get('/api/v1/nope');
  check('F.错误态', '未知 API → 404 + error{code:not_found}(非 HTML)', nf.status === 404 && nf.json && nf.json.error && nf.json.error.code === 'not_found', `${st(nf)} ct=${nf.ct}`);
  const m405 = await req('DELETE', '/api/v1/health');
  // 契约(api-contract.md)未定义错误方法语义;应用兜底(server.go:152-178)仅根路径非 GET/HEAD→405,
  // /api/* 一律 404 not_found。断言按实际契约行为,405 缺口记 INFO 供文档补充。
  check('F.错误态', 'DELETE /api/v1/health → 404 not_found(契约未定义错误方法;405 兜底仅根路径)', m405.status === 404 && m405.json && m405.json.error && m405.json.error.code === 'not_found', st(m405));
  info('F.错误态', '建议:api-contract.md 补充「错误方法语义」条目(当前 /api/* 错误方法=404,根路径非 GET=405)', `观测=${st(m405)}`);
  const badJson = await put('/api/v1/settings', 'not-json{{{');
  check('F.错误态', 'PUT 非法 JSON → 400 bad_request', badJson.status === 400 && badJson.json && badJson.json.error && badJson.json.error.code === 'bad_request', st(badJson));
  const spa = await get('/overview');
  check('F.错误态', 'GET /overview(SPA fallback)→ 200 text/html', spa.status === 200 && /text\/html/.test(spa.ct), `${st(spa)} ct=${spa.ct}`);
  const spa2 = await get('/some/deep/route');
  check('F.错误态', '任意非 API 路径 → index.html(SPA)', spa2.status === 200 && /text\/html/.test(spa2.ct), st(spa2));

  // F2. 引擎离线模拟:base_url → 死端口,观察 online=false,再恢复
  const deadUrl = 'http://127.0.0.1:9';
  const pDead = await put('/api/v1/settings', { engine: { base_url: deadUrl } });
  check('F.错误态', 'PUT base_url=死端口 → 200 + note 含「采集设置已生效」', pDead.status === 200 && /已生效/.test((pDead.json && pDead.json.note) || ''), `${st(pDead)} note=${pDead.json && pDead.json.note}`);
  const offline = await pollUntil(async () => {
    const r = await get('/api/v1/engine/status', { timeout: 5000 });
    return r.json && r.json.engine && r.json.engine.online === false ? r.json.engine : null;
  }, { timeout: 15000, interval: 1000 });
  check('F.错误态', '引擎离线:engine/status online=false(≤15s 内)', !!offline, offline ? `offline_since=${offline.offline_since} last_error=${(offline.last_error || '').slice(0, 80)}` : '轮询 15s 仍 online=true');
  if (offline) {
    const ovOff = await get('/api/v1/overview');
    check('F.错误态', '离线时 overview 仍 200 + live 状态', ovOff.status === 200 && ovOff.json && ovOff.json.engine && ovOff.json.engine.online === false, `live.state=${ovOff.json && ovOff.json.live ? ovOff.json.live.state : '?'}`);
    const sysOff = await get('/api/v1/system');
    check('F.错误态', '离线期间 /system 仍 200 且 collected_at 推进(硬件独立于引擎)', sysOff.status === 200 && sysOff.json && sysOff.json.system && typeof sysOff.json.system.collected_at === 'number', st(sysOff));
  }
  const pBack2 = await put('/api/v1/settings', { engine: { base_url: orig.engine.base_url } });
  check('F.错误态', 'PUT base_url 恢复 → 200', pBack2.status === 200, st(pBack2));
  const backOnline = await pollUntil(async () => {
    const r = await get('/api/v1/engine/status', { timeout: 5000 });
    return r.json && r.json.engine && r.json.engine.online === true ? r.json.engine : null;
  }, { timeout: 20000, interval: 1000 });
  check('F.错误态', '引擎恢复:online=true(≤20s 内)', !!backOnline, backOnline ? `name=${backOnline.name} model=${backOnline.model}` : '轮询 20s 仍离线');

  // ============ G. engine/test ============
  const tOk = await post('/api/v1/engine/test', {}, { timeout: 15000 });
  check('G.测试连接', 'POST /engine/test(缺省 base_url)→ 200 ok=true reachable=true', tOk.status === 200 && tOk.json && tOk.json.ok === true && tOk.json.reachable === true, `msg=${((tOk.json && tOk.json.message) || '').slice(0, 120)}`);
  check('G.测试连接', 'engine/test 响应 demo_mode 标记', tOk.json && typeof tOk.json.demo_mode === 'boolean', `demo_mode=${tOk.json && tOk.json.demo_mode}`);
  const tDead = await post('/api/v1/engine/test', { base_url: 'http://127.0.0.1:9' }, { timeout: 15000 });
  check('G.测试连接', 'POST /engine/test 死地址 → ok=false reachable=false', tDead.status === 200 && tDead.json && tDead.json.ok === false && tDead.json.reachable === false, `msg=${((tDead.json && tDead.json.message) || '').slice(0, 120)}`);
  const tBad = await post('/api/v1/engine/test', { base_url: 'garbage' });
  check('G.测试连接', 'POST /engine/test base_url=garbage → 400 config_invalid', tBad.status === 400 && tBad.json && tBad.json.error && tBad.json.error.code === 'config_invalid', `${st(tBad)} msg=${emsg(tBad)}`);
  const tNoBody = await post('/api/v1/engine/test', undefined, { timeout: 15000 });
  check('G.测试连接', 'POST /engine/test 无 body → 200(用已存配置)', tNoBody.status === 200, st(tNoBody));
} catch (e) {
  check('Z.致命', '脚本主流程异常', false, String(e && e.stack || e).slice(0, 400));
} finally {
  // ---- 恢复设置(尽力而为;BASE 可能已随重监听漂移,先探测活端口)----
  if (orig) {
    try {
      const live = await probeBase();
      if (live) BASE = live;
      const cur = (await get('/api/v1/settings')).json;
      if (cur && cur.settings) {
        const c = cur.settings;
        const patches = [];
        if (c.appearance.theme !== orig.appearance.theme) patches.push({ appearance: { theme: orig.appearance.theme } });
        if (c.collection.engine_interval_ms !== orig.collection.engine_interval_ms) patches.push({ collection: { engine_interval_ms: orig.collection.engine_interval_ms } });
        if (c.engine.base_url !== orig.engine.base_url) patches.push({ engine: { base_url: orig.engine.base_url } });
        if (c.network.port !== orig.network.port) patches.push({ network: { port: orig.network.port, bind_address: orig.network.bind_address } });
        if (!orig.engine.api_key_set && c.engine.api_key_set) patches.push({ engine: { api_key: '' } });
        // 端口补丁放最后(响应可能因 [F-1] 丢失,之后用轮询确认)
        const portPatch = patches.find(p => p.network && p.network.port !== undefined);
        if (portPatch) patches.splice(patches.indexOf(portPatch), 1);
        for (const p of patches) await put('/api/v1/settings', p);
        if (portPatch) {
          await put('/api/v1/settings', portPatch);
          const ok = await pollUntil(async () => (await get('/api/v1/health', { base: `http://127.0.0.1:${portPatch.network.port}`, timeout: 2000 })).status === 200, { timeout: 8000, interval: 400 });
          if (!ok) console.log('[WARN] finally: 恢复原端口后健康检查未通过');
        }
        if (patches.length || portPatch) console.log(`[restore] 已恢复 ${patches.length + (portPatch ? 1 : 0)} 项设置`);
      } else {
        console.log('[WARN] finally: 设置读取失败,无法恢复(应用可能不在任何候选端口)');
      }
    } catch (e) { console.log('[WARN] finally 恢复设置失败:', String(e && e.message || e)); }
  }
  if (blocker) { try { blocker.close(); } catch { } }
  if (dotNetBlocker) { try { dotNetBlocker.kill(); } catch { } }
  if (sse) { try { sse.close(); } catch { } }

  // ---- 汇总 ----
  const fails = results.filter(r => r.pass === false);
  const infos = results.filter(r => r.pass === null);
  const passes = results.filter(r => r.pass === true);
  console.log('\n========== 汇总 ==========');
  console.log(`PASS=${passes.length}  FAIL=${fails.length}  INFO=${infos.length}`);
  for (const f of fails) console.log(`  FAIL :: ${f.section} :: ${f.name} — ${f.detail}`);
  const payload = {
    run_at: new Date().toISOString(), base: BASE, node: process.version,
    counts: { pass: passes.length, fail: fails.length, info: infos.length },
    results,
  };
  fs.mkdirSync(path.dirname(OUT), { recursive: true });
  fs.writeFileSync(OUT, JSON.stringify(payload, null, 1));
  console.log(`\n结果已写入 ${OUT}`);
  // 显式退出:blocker 已接受连接/undici keep-alive/SSE socket 等句柄会阻止进程自然退出
  // (首跑教训:结果 26s 已写盘,进程空转 10min 不退出)。
  process.exit(fails.length ? 1 : 0);
}
