// E2E Phase 5 — part 1: 概览(overview)+ 引擎离线/恢复。Agent F。
// 运行:经 ego-browser bcdp_script 执行(page/cdp 全局)。目标实例 :9192(隔离 APPDATA+临时库)。
// 产物:docs/evidence/e2e/part1-overview.json + 截图。结果判读见 docs/PHASE5-E2E.md(lead 汇总)。
const fs = await import('node:fs');
const path = await import('node:path');
const API = 'http://127.0.0.1:9191';
const outDir = 'C:\\Users\\mixiaobu\\Desktop\\ai\\LlamaMonitor\\TokenMonitor\\docs\\evidence\\e2e'; // absolute — ego runtime cwd is not controllable
fs.mkdirSync(outDir, { recursive: true });
const sleep = ms => new Promise(r => setTimeout(r, ms));
const results = { part: 1, started_at: new Date().toISOString(), checks: [], notes: [] };
const check = (name, pass, detail) => { results.checks.push({ name, pass, detail }); return pass; };

// hide DSH overlay for clean screenshots
await page.evaluate(() => { const o = document.getElementById('ego-agent-cursor-overlay'); if (o) o.style.display = 'none'; });
// collect page errors for the whole part
await page.evaluate(() => {
  window.__errs = [];
  window.addEventListener('error', e => window.__errs.push(String(e.message)));
  window.addEventListener('unhandledrejection', e => window.__errs.push('rejection:' + String(e.reason)));
});
const goPage = async pg => {
  await page.evaluate(p => { history.pushState({}, '', '/' + p); window.dispatchEvent(new PopStateEvent('popstate', { state: {} })); }, pg);
  await sleep(1500);
};
const cap = async name => {
  const s = await cdp('Page.captureScreenshot', { format: 'png' });
  fs.writeFileSync(path.join(outDir, name), Buffer.from(s.data, 'base64'));
};
const txt = sel => page.evaluate(s => { const el = document.querySelector(s); return el ? el.textContent.trim() : null; }, sel);
const allTxt = sel => page.evaluate(s => [...document.querySelectorAll(s)].map(e => e.textContent.trim()), sel);

// ---------- 1. overview initial render ----------
await goPage('overview');
const initial = await page.evaluate(() => {
  const t = document.body.innerText;
  return {
    h1: document.querySelector('h1')?.textContent.trim(),
    hasEngineOnline: t.includes('引擎在线') || t.includes('在线'),
    todayTokens: t.match(/今日用量\s*\n?\s*([\d.,]+\s*[KMB]?)/)?.[1] || null,
    reqRows: document.querySelectorAll('table tbody tr, table tr').length,
    hwGpus: [...document.querySelectorAll('*')].filter(e => /^GPU \d ·/.test(e.textContent.trim()) && e.children.length === 0).map(e => e.textContent.trim()).slice(0, 4),
    bigNumberFormatted: /[\d.,]+\s*[KMB]\b/.test(t),
    partialBadge: t.includes('统计不完整') || t.includes('部分统计'),
  };
});
check('overview.renders', !!initial.h1 && initial.h1 === '概览', initial);
check('overview.live_speed_present', /tok\/s/.test(await page.evaluate(() => document.body.innerText)));
check('overview.current_requests_table', initial.reqRows > 1, { rows: initial.reqRows });
check('overview.hardware_summary_dual_gpu', initial.hwGpus.length >= 2, initial.hwGpus);
check('overview.big_number_formatting', initial.bigNumberFormatted, { todayTokens: initial.todayTokens });
check('overview.completeness_badge', initial.partialBadge);
await cap('01-overview-light.png');

// ---------- 2. time window switching (5m/15m/1h) ----------
// chart is a <canvas> (uPlot renderer:'canvas') — DOM signature never changes;
// hash the raster instead: toDataURL differs whenever plot data changes.
const chartSig = () => page.evaluate(() => {
  const cs = [...document.querySelectorAll('canvas')];
  if (!cs.length) return null;
  const c = cs.sort((a, b) => (b.width * b.height) - (a.width * a.height))[0];
  const d = c.toDataURL('image/png');
  return d.length + ':' + d.slice(64, 128) + ':' + d.slice(-48);
});
for (const label of ['5 分钟', '15 分钟', '1 小时']) {
  const before = await chartSig();
  const clicked = await page.evaluate(l => {
    const b = [...document.querySelectorAll('button')].find(x => x.textContent.trim() === l);
    if (b) { b.click(); return true; } return false;
  }, label);
  await sleep(1800);
  const after = await chartSig();
  const active = await page.evaluate(l => {
    const b = [...document.querySelectorAll('button')].find(x => x.textContent.trim() === l);
    return b ? (b.getAttribute('aria-pressed') || b.className) : null;
  }, label);
  check(`overview.timewindow.${label}`, clicked && before !== after, { before, after, activeState: active });
}
await cap('02-overview-1h.png');

// ---------- 3. metric switching (v1.0.3 契约 §6 冻结术语:生成/预填充/全部) ----------
for (const label of ['预填充', '全部', '生成']) {
  const before = await chartSig();
  const clicked = await page.evaluate(l => {
    const b = [...document.querySelectorAll('button')].find(x => x.textContent.trim() === l);
    if (b) { b.click(); return true; } return false;
  }, label);
  await sleep(1500);
  const after = await chartSig();
  check(`overview.metric.${label}`, clicked && before !== after, { changed: before !== after });
}

// ---------- 4. engine offline (dead base_url) ----------
const putSettings = async body => page.evaluate(async ([u, b]) => {
  const r = await fetch(u + '/api/v1/settings', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(b) });
  return { status: r.status, body: await r.json().catch(() => null) };
}, [API, body]);
const getJson = async u => page.evaluate(async url => { const r = await fetch(url); return { status: r.status, body: await r.json().catch(() => null) }; }, u);

// SSE engine-event listener for the offline/transition window
await page.evaluate(() => {
  window.__engEvents = [];
  window.__engEs = new EventSource('/api/v1/events');
  window.__engEs.addEventListener('engine', e => { const d = JSON.parse(e.data); d.__t = Date.now(); window.__engEvents.push(d); });
});
await page.evaluate(() => { window.__putDeadT = Date.now(); });
const p1 = await putSettings({ engine: { base_url: 'http://127.0.0.1:9999' } });
check('settings.put_dead_engine_url_accepted', p1.status === 200, p1);
await sleep(15000); // collector rebuild → StateUnavailable (probe: err at t+1s)
const offApi = await getJson(API + '/api/v1/overview');
const offEs = await getJson(API + '/api/v1/engine/status');
const offUi = await page.evaluate(() => {
  const t = document.body.innerText;
  return { offline: t.includes('离线'), online: t.includes('引擎在线'), topbar: document.querySelector('header')?.innerText.replace(/\s+/g, ' ').slice(0, 80) };
});
check('overview.offline.api_reports_offline', offApi.body?.engine?.online === false, { online: offApi.body?.engine?.online, err: offApi.body?.engine?.last_error });
check('overview.offline.engine_status_last_error', /引擎不可达|重连|超时|认证/.test(offEs.body?.engine?.last_error || ''), { last_error: offEs.body?.engine?.last_error });
// KNOWN BUG (docs/evidence/e2e/probe-offline-engine-events.md): the collector rebuild
// (PUT settings) masks the online→offline transition — the new collector starts at
// StateConnecting/everOnline=false, so no engine SSE event fires and the UI stays
// 引擎在线. These checks assert the documented baseline behavior; flip the expected
// values when the fix lands.
check('overview.offline.ui_shows_offline', offUi.offline, { topbar: offUi.topbar, note: 'KNOWN-BUG: UI stays online — no engine event on rebuild path' });
const engOfflineDetail = await page.evaluate(() => ({
  n: window.__engEvents.filter(e => e.__t >= window.__putDeadT).length,
  payloads: window.__engEvents.filter(e => e.__t >= window.__putDeadT).map(e => ({ online: e.online, offline_since: e.offline_since, last_error: e.last_error, uptime_s: e.uptime_s, running: e.concurrency && e.concurrency.running }))
}));
check('overview.offline.no_engine_event_KNOWN_BUG', engOfflineDetail.n === 0, { engineEvents: engOfflineDetail.n, payloads: engOfflineDetail.payloads, note: 'expected 0 on baseline EXE (transition masked by collector rebuild)' });
check('overview.offline.offline_since_zero_KNOWN_BUG', (offEs.body?.engine?.offline_since || 0) === 0, { offline_since: offEs.body?.engine?.offline_since, note: 'everOnline=false after rebuild → no offline anchor (reconnect.go:146)' });
await cap('03-overview-offline.png');
// while offline, other endpoints still work (graceful degradation)
const sysOff = await getJson(API + '/api/v1/system');
check('overview.offline.system_still_ok', sysOff.status === 200 && sysOff.body?.system?.status?.nvml_available === true, { status: sysOff.status });
const usageOff = await getJson(API + '/api/v1/usage/summary?range=today');
check('overview.offline.usage_still_ok', usageOff.status === 200, { status: usageOff.status });

// ---------- 5. recovery (back to real engine) ----------
await page.evaluate(() => { window.__putRestoreT = Date.now(); });
const p2 = await putSettings({ engine: { base_url: 'http://127.0.0.1:9091' } });
check('settings.put_restore_engine_url', p2.status === 200, p2);
let recovered = false;
for (let i = 0; i < 10; i++) {
  await sleep(3000);
  const ov = await getJson(API + '/api/v1/overview');
  if (ov.body?.engine?.online === true) { recovered = true; break; }
}
const recUi = await page.evaluate(() => document.body.innerText.includes('引擎在线') || document.body.innerText.includes('在线'));
check('overview.recovery.api_online', recovered);
check('overview.recovery.ui_online', recUi);
const engRestoreDetail = await page.evaluate(() => {
  window.__engEs.close();
  const w = window.__engEvents.filter(e => e.__t >= window.__putRestoreT);
  return { n: w.length, payloads: w.map(e => ({ online: e.online, offline_since: e.offline_since, last_error: e.last_error, uptime_s: e.uptime_s })) };
});
check('overview.recovery.engine_event_fires', engRestoreDetail.n > 0, { before: engOfflineDetail.n, after: engRestoreDetail.n, payloads: engRestoreDetail.payloads, note: 'connecting→online is a real transition → event fires' });
await sleep(2500);
await cap('04-overview-recovered.png');

// ---------- 6. page errors ----------
const errs = await page.evaluate(() => window.__errs || []);
check('overview.no_page_errors', errs.length === 0, errs);

results.ended_at = new Date().toISOString();
results.passed = results.checks.filter(c => c.pass).length;
results.failed = results.checks.length - results.passed;
fs.writeFileSync(path.join(outDir, 'part1-overview.json'), JSON.stringify(results, null, 1));
console.log(JSON.stringify({ passed: results.passed, failed: results.failed, failures: results.checks.filter(c => !c.pass) }));
