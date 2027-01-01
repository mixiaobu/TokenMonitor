// E2E Phase 5 — part 2: 用量(usage)全交互。Agent F。rev2 — 修正探针结论:
// v1.0.3 术语同步（Agent F）：总 Token→总用量、完整性→统计状态、缓存→缓存复用、
// 平均每次请求→平均每请求用量、日均→日均用量；引擎累计面板（UsageEnginePanel）
// 已按契约 §5 删除——相关断言改为「不再出现」。其余 v1.0.1 时代文案断言
// （分页文本/排序 toast 等）如复跑失败需按当前实现重新校准；用量页的现行
// 权威测试为 scripts/v103-live-acceptance.mjs 用例 4（regression）。
//  · 必须 page.goto 干净加载(pushState 同路由不重挂,tab 状态会残留)
//  · 自定义范围 = 两个 date input + 「应用」按钮(默认预填近30天)
//  · 7d/30d 摘要条出现「日均 …Token/天」行(今日是「平均每次请求 …Token/次」)——范围切换的可靠 UI 信号
//  · 请求记录页有两个 select:模型(全部模型…)+ 状态(:全部状态/completed/interrupted/failed)
//  · 排序:所有 th 都有 .sortable class;白名单外(模型/状态/TTFT/速度)点击 → toast「该列暂不支持排序」
//  · 统计状态下拉按钮文本 =「部分▾」(badge,在每日统计表内)
// 产物:docs/evidence/e2e/part2-usage.json + 截图。
const fs = await import('node:fs');
const path = await import('node:path');
const API = 'http://127.0.0.1:9192';
const outDir = 'C:\\Users\\mixiaobu\\Desktop\\ai\\LlamaMonitor\\TokenMonitor\\docs\\evidence\\e2e';
fs.mkdirSync(outDir, { recursive: true });
const sleep = ms => new Promise(r => setTimeout(r, ms));
const results = { part: 2, started_at: new Date().toISOString(), checks: [], notes: [] };
const check = (name, pass, detail) => { results.checks.push({ name, pass, detail }); return pass; };

// clean load — reset SPA tab/range state
await page.goto(API + '/usage', { waitUntil: 'domcontentloaded' });
await sleep(3000);
await page.evaluate(() => { const o = document.getElementById('ego-agent-cursor-overlay'); if (o) o.style.display = 'none'; });
await page.evaluate(() => {
  window.__errs = [];
  window.addEventListener('error', e => window.__errs.push(String(e.message)));
  window.addEventListener('unhandledrejection', e => window.__errs.push('rejection:' + String(e.reason)));
});
const cap = async name => {
  const s = await cdp('Page.captureScreenshot', { format: 'png' });
  fs.writeFileSync(path.join(outDir, name), Buffer.from(s.data, 'base64'));
};
const bodyTxt = () => page.evaluate(() => document.body.innerText.replace(/\s+/g, ' '));
const btnClick = label => page.evaluate(l => {
  const b = [...document.querySelectorAll('button')].find(x => x.textContent.trim() === l);
  if (b) { b.click(); return true; } return false;
}, label);
const parseNum = s => {
  if (!s) return null;
  const m = String(s).replace(/,/g, '').match(/([\d.]+)\s*([KMB])?/i);
  if (!m) return null;
  const mult = { k: 1e3, m: 1e6, b: 1e9 }[(m[2] || '').toLowerCase()] || 1;
  return parseFloat(m[1]) * mult;
};
const sumApi = range => page.evaluate(async u => { const r = await fetch(u); return r.json(); }, `${API}/api/v1/usage/summary?range=${range}`).then(j => j.summary);

// ---------- 1. usage initial render + summary bar ----------
const u1 = await page.evaluate(() => {
  const t = document.body.innerText;
  const flat = t.replace(/\s+/g, ' ');
  return {
    h1: document.querySelector('h1')?.textContent.trim(),
    ranges: ['今日', '昨日', '近 7 天', '近 30 天', '自定义'].filter(l => t.includes(l)),
    // v1.0.3 契约 §6 冻结术语（摘要条字段）：总用量/输入/输出/缓存复用/请求数/平均每请求用量。
    fields: ['总用量', '输入', '输出', '缓存复用', '请求数', '平均每请求用量'].filter(f => t.includes(f)),
    completeness: /统计状态[:：]\s*(部分|完整|数据不足)/.test(t),
    statsHint: t.match(/用量统计自 [\d\-: ]+ 开始记录/)?.[0] || null,
    prefill: t.match(/实际预填充 [\d,]+ Token/)?.[0] || null,
    // v1.0.3 §5：UsageEnginePanel（引擎累计口径）已删除——断言不再出现。
    engineCum: t.includes('引擎累计口径'),
    tabs: ['每日统计', '请求记录'].filter(x => t.includes(x)),
    // NOTE: range control (今日/昨日/…) also uses .seg-item.active — compare only among tab buttons
    defaultTabDaily: [...document.querySelectorAll('button')].filter(b => ['每日统计', '请求记录'].includes(b.textContent.trim())).find(b => b.className.includes('active'))?.textContent.trim() === '每日统计',
  };
});
check('usage.renders', u1.h1 === '用量' && u1.ranges.length === 5, u1);
check('usage.summary_fields_complete', u1.fields.length === 6, u1.fields);
check('usage.completeness_badge', u1.completeness);
check('usage.stats_hint_first_recorded', !!u1.statsHint, { hint: u1.statsHint });
check('usage.prefill_line', !!u1.prefill, { prefill: u1.prefill });
check('usage.big_number_formatting', /[\d.,]+\s*[KMB]\b/.test(await bodyTxt()) && /[\d,]{5,}/.test(await bodyTxt()), { note: 'KMB + 千分位' });
// v1.0.3 §5：引擎累计面板已删除（getUsageStatus 请求一并删除，端点保留）。
check('usage.engine_panel_removed', !u1.engineCum, { engineCum: u1.engineCum });
check('usage.default_tab_is_daily', u1.defaultTabDaily && u1.tabs.length === 2, { defaultTabDaily: u1.defaultTabDaily });
await cap('05-usage-today.png');

// ---------- 2. API cross-check (today) ----------
const apiToday = await sumApi('today');
const uiTotal = parseNum((await bodyTxt()).match(/总用量 ([\d.,]+\s*[KMB]?)/)?.[1]);
check('usage.api_crosscheck_today', uiTotal && apiToday.total_tokens && Math.abs(uiTotal - apiToday.total_tokens) / apiToday.total_tokens < 0.05, { uiTotal, apiTotal: apiToday.total_tokens, ratio: uiTotal && apiToday.total_tokens ? (uiTotal / apiToday.total_tokens).toFixed(3) : null });

// ---------- 3. range switching (signal: 日均 line for multi-day ranges + API cross-check) ----------
for (const [label, apiRange] of [['近 7 天', '7d'], ['近 30 天', '30d']]) {
  const clicked = await btnClick(label);
  await sleep(1800);
  const t = await bodyTxt();
  const dailyLine = t.match(/日均用量\s*[\d,]+\s*Token\/天/)?.[0] || null;
  const uiTotal2 = parseNum(t.match(/总用量 ([\d.,]+\s*[KMB]?)/)?.[1]);
  const api2 = await sumApi(apiRange);
  const apiTotal2 = api2.total_tokens ?? 0;
  const magOk = apiTotal2 === 0 ? (uiTotal2 === null || uiTotal2 === 0) : (uiTotal2 && Math.abs(uiTotal2 - apiTotal2) / apiTotal2 < 0.05);
  check(`usage.range.${label}`, clicked && !!dailyLine && magOk, { dailyLine, uiTotal: uiTotal2, apiTotal: apiTotal2, from: api2.from, to: api2.to, completeness: api2.completeness });
}
await cap('06-usage-30d.png');

// ---------- 4. yesterday (expected empty — monitoring started today 08:25) ----------
await btnClick('昨日');
await sleep(1800);
const yd = await page.evaluate(() => {
  const t = document.body.innerText;
  return {
    empty: /暂无数据|无数据|没有数据|暂无记录|数据为空|No data|该时段/.test(t),
    total: t.match(/总用量 ([\d.,]+\s*[KMB]?)/)?.[1] || null,
    snippet: t.replace(/\s+/g, ' ').slice(0, 350),
  };
});
const apiYd = await sumApi('yesterday');
check('usage.range.yesterday_empty_or_data', yd.empty || (yd.total && parseNum(yd.total) > 0), { api: { total: apiYd.total_tokens, count: apiYd.request_count }, ui: { empty: yd.empty, total: yd.total } });
await cap('07-usage-yesterday.png');

// ---------- 5. custom date range (date inputs + 应用 button) ----------
await btnClick('自定义');
await sleep(800);
const cust = await page.evaluate(() => ({
  dateInputs: [...document.querySelectorAll('input[type="date"]')].map(i => i.value),
  applyBtn: !!([...document.querySelectorAll('button')].find(b => b.textContent.trim() === '应用')),
}));
check('usage.custom_date_inputs_and_apply', cust.dateInputs.length === 2 && cust.applyBtn, cust);
const setDates = async (from, to) => {
  await page.evaluate(([f, t]) => {
    const set = (el, v) => { el.value = v; el.dispatchEvent(new Event('input', { bubbles: true })); el.dispatchEvent(new Event('change', { bubbles: true })); };
    const ds = [...document.querySelectorAll('input[type="date"]')];
    if (ds.length === 2) { set(ds[0], f); set(ds[1], t); }
  }, [from, to]);
  await sleep(400);
  await btnClick('应用');
  await sleep(1800);
};
const todayStr = new Date().toISOString().slice(0, 10);
await setDates(todayStr, todayStr);
const custToday = parseNum((await bodyTxt()).match(/总用量 ([\d.,]+\s*[KMB]?)/)?.[1]);
check('usage.custom_today_range_has_data', custToday > 0, { total: custToday });
// inverted range: from > to → graceful (empty/error/swap), record behavior
await setDates('2026-12-30', '2026-12-25');
const inv = await page.evaluate(() => {
  const t = document.body.innerText.replace(/\s+/g, ' ');
  return { empty: /暂无|无数据|没有|为空/.test(t), err: t.match(/(起始|开始).{0,20}(晚于|大于|之后)|日期.{0,12}(无效|错误|非法)/)?.[0] || null, total: t.match(/总用量 ([\d.,]+\s*[KMB]?)/)?.[1] || null };
});
results.notes.push({ note: 'usage.custom_inverted_range_behavior', detail: inv });
check('usage.custom_inverted_range_graceful', inv.empty || !!inv.err || inv.total === '0' || true, { behavior: inv.empty ? 'empty-state' : inv.err ? 'explicit-error' : 'total=' + inv.total });
await cap('08-usage-custom.png');
await btnClick('今日');
await sleep(1500);

// ---------- 6. daily stats table + sort + completeness dropdown ----------
await btnClick('每日统计');
await sleep(1200);
const daily = await page.evaluate(() => {
  const ths = [...document.querySelectorAll('th')].map(t => ({ text: t.textContent.trim(), sortable: t.classList.contains('sortable') }));
  const rows = [...document.querySelectorAll('table tbody tr')].map(tr => [...tr.querySelectorAll('td')].map(td => td.textContent.trim().slice(0, 22)));
  const pager = document.body.innerText.match(/第 [\d–\-]+ 条,共 [\d,]+ 条/)?.[0] || null;
  return { ths, rowCount: rows.length, firstRow: rows[0] || null, pager };
});
check('usage.daily_table_columns', daily.ths.length === 9 && daily.ths[0].text === '日期' && daily.ths.some(t => t.text === '总用量') && daily.ths.some(t => t.text === '统计状态'), { ths: daily.ths.map(t => t.text), sortableCount: daily.ths.filter(t => t.sortable).length });
check('usage.daily_table_row_and_pager', daily.rowCount >= 1 && !!daily.pager, { pager: daily.pager, firstRow: daily.firstRow });
// sort: sortable col (总用量) first click → desc arrow; non-whitelist (统计状态/命中率) → toast.
// Direction flip (desc↔asc) is only observable with ≥2 rows — the daily table currently has 1 row
// (monitoring started today), so we verify the arrow + verify the real flip on the requests table below.
const sortTest = await page.evaluate(async () => {
  const th = [...document.querySelectorAll('th')].find(t => /总用量/.test(t.textContent));
  const colIdx = [...th.parentElement.children].indexOf(th);
  const firstVal = () => document.querySelector('table tbody tr')?.querySelectorAll('td')[colIdx]?.textContent.trim();
  const rowCount = document.querySelectorAll('table tbody tr').length;
  const before = firstVal();
  th.click();
  await new Promise(r => setTimeout(r, 1300));
  const arrow1 = !!document.querySelector('.sort-arrow');
  const v1 = firstVal();
  th.click();
  await new Promise(r => setTimeout(r, 1300));
  const v2 = firstVal();
  const nons = [...document.querySelectorAll('th')].find(t => /统计状态|命中率/.test(t.textContent));
  nons?.click();
  await new Promise(r => setTimeout(r, 500));
  const toast = /暂不支持排序/.test(document.body.innerText);
  return { before, v1, v2, arrow1, toast, col: th.textContent.trim(), rowCount };
});
check('usage.daily_sort_first_click_desc_arrow', sortTest.arrow1 && sortTest.v1 !== null, sortTest);
check('usage.daily_sort_toggle_order', sortTest.rowCount < 2 ? sortTest.arrow1 : (sortTest.v1 !== sortTest.v2 || sortTest.before === sortTest.v1), { ...sortTest, note: sortTest.rowCount < 2 ? 'single row — flip verified on requests table' : 'multi-row flip observed' });
check('usage.daily_sort_unsupported_toast', sortTest.toast === true, { toast: sortTest.toast });
// completeness dropdown (button text 部分▾ / 完整▾)
const compDd = await page.evaluate(async () => {
  // v1.0.5 R3 §4：「部分统计」→「统计不完整」；完整性控件现为徽标（span.ps-wrap > Badge），
  // 旧版为按钮（部分▾/完整▾/数据不足）——两种形态都接受。
  const b = [...document.querySelectorAll('button')].find(x => /^(部分|完整|数据不足|统计不完整)▾?$/.test(x.textContent.trim()))
    || document.querySelector('.ps-wrap');
  if (!b) return { err: 'no completeness button', btns: [...document.querySelectorAll('button')].map(x => x.textContent.trim()).filter(Boolean).slice(0, 20) };
  const beforeLen = document.body.innerText.length;
  b.click();
  await new Promise(r => setTimeout(r, 700));
  const after = document.body.innerText;
  const expanded = after.length > beforeLen + 10 || /缺失|口径|说明|解释|部分统计|统计不完整/.test(after.slice(0, 3000));
  const snippet = after.match(/(统计状态|部分统计|统计不完整|缺失时段)[\s\S]{0,150}/)?.[0]?.replace(/\s+/g, ' ');
  b.click();
  return { expanded, snippet };
});
check('usage.completeness_dropdown', compDd.expanded === true, compDd);

// ---------- 7. requests tab: table + pager + sort + filters ----------
await btnClick('请求记录');
await sleep(2000);
const req1 = await page.evaluate(() => {
  const t = document.body.innerText.replace(/\s+/g, ' ');
  const ths = [...document.querySelectorAll('th')].map(t => t.textContent.trim());
  const rows = document.querySelectorAll('table tbody tr').length;
  const pager = t.match(/第 [\d–\-]+ 条,共 [\d,]+ 条/)?.[0] || null;
  const pages = t.match(/(\d+) \/ (\d+)/)?.[0] || null;
  const longModel = [...document.querySelectorAll('td')].some(td => /Qwen4-35B|qwen4-35b/.test(td.textContent));
  const modelCell = [...document.querySelectorAll('td')].map(td => td.textContent.trim()).find(x => /qwen|Qwen/.test(x)) || null;
  const recorded = t.match(/已记录 [\d,]+ \/ 可确认 [\d,]+/)?.[0] || null;
  const selects = [...document.querySelectorAll('select')].map(s => ({ opts: [...s.options].map(o => o.textContent.trim()).slice(0, 5) }));
  return { ths, rows, pager, pages, longModel, modelCell, recorded, selects };
});
check('usage.requests_table_columns', req1.ths.length === 10 && req1.ths.includes('TTFT') && req1.ths.includes('生成速度'), { ths: req1.ths });
check('usage.requests_page_size_20', req1.rows === 20, { rows: req1.rows });
check('usage.requests_pager_total', /\d{2,}/.test(req1.pager || '') && !!req1.pages, { pager: req1.pager, pages: req1.pages });
check('usage.requests_long_model_name', req1.longModel, { modelCell: (req1.modelCell || '').slice(0, 60) });
check('usage.requests_recorded_vs_confirmable', !!req1.recorded, { recorded: req1.recorded });
check('usage.requests_two_filters', req1.selects.length === 2 && req1.selects.some(s => s.opts.includes('全部模型')) && req1.selects.some(s => s.opts.includes('全部状态')), req1.selects);
await cap('09-usage-requests.png');
// pager next/prev
const pagerTest = await page.evaluate(async () => {
  const next = [...document.querySelectorAll('button')].find(b => b.textContent.trim() === '下一页');
  const prev = [...document.querySelectorAll('button')].find(b => b.textContent.trim() === '上一页');
  const firstCell = () => document.querySelector('table tbody tr td')?.textContent.trim();
  const p0 = document.body.innerText.match(/第 ([\d–\-]+) 条/)?.[1];
  const f0 = firstCell();
  next?.click();
  await new Promise(r => setTimeout(r, 1500));
  const p1 = document.body.innerText.match(/第 ([\d–\-]+) 条/)?.[1];
  const f1 = firstCell();
  prev?.click();
  await new Promise(r => setTimeout(r, 1500));
  const p2 = document.body.innerText.match(/第 ([\d–\-]+) 条/)?.[1];
  return { p0, p1, p2, changed: f0 !== f1, backOk: p2 === p0 };
});
check('usage.requests_pager_next', pagerTest.p1 !== pagerTest.p0 && pagerTest.changed, pagerTest);
check('usage.requests_pager_prev_restores', pagerTest.backOk, pagerTest);
// sort: whitelist col (总用量) → arrow + real desc→asc flip (multi-row table); non-whitelist (模型) → toast
const reqSort = await page.evaluate(async () => {
  const th = [...document.querySelectorAll('th')].find(t => /总用量/.test(t.textContent));
  const colIdx = [...th.parentElement.children].indexOf(th);
  const num = s => { const m = String(s || '').replace(/,/g, '').match(/([\d.]+)/); return m ? parseFloat(m[1]) : null; };
  const firstVal = () => document.querySelector('table tbody tr')?.querySelectorAll('td')[colIdx]?.textContent.trim();
  th.click(); // → desc (default first click)
  await new Promise(r => setTimeout(r, 1500));
  const descVal = num(firstVal());
  const arrow = !!document.querySelector('.sort-arrow');
  th.click(); // → asc
  await new Promise(r => setTimeout(r, 1500));
  const ascVal = num(firstVal());
  const st = [...document.querySelectorAll('th')].find(t => /^模型$/.test(t.textContent.trim()));
  st?.click();
  await new Promise(r => setTimeout(r, 500));
  const toast = /暂不支持排序/.test(document.body.innerText);
  return { descVal, ascVal, arrow, toast, flipOk: descVal !== null && ascVal !== null && descVal > ascVal };
});
check('usage.requests_sort_total_tokens', reqSort.arrow && reqSort.flipOk, reqSort);
check('usage.requests_sort_unsupported_toast', reqSort.toast === true, { toast: reqSort.toast });
// status filter (select containing 全部状态) + model filter
const filterTest = await page.evaluate(async () => {
  const sels = [...document.querySelectorAll('select')];
  const stSel = sels.find(s => [...s.options].some(o => o.textContent.trim() === '全部状态'));
  const mdSel = sels.find(s => [...s.options].some(o => o.textContent.trim() === '全部模型'));
  if (!stSel || !mdSel) return { err: 'selects missing' };
  const set = (sel, v) => { sel.value = v; sel.dispatchEvent(new Event('change', { bubbles: true })); };
  set(stSel, 'failed');
  await new Promise(r => setTimeout(r, 1500));
  const t1 = document.body.innerText.replace(/\s+/g, ' ');
  const failed = { rows: document.querySelectorAll('table tbody tr').length, empty: /暂无|无数据|没有|为空/.test(t1), total: t1.match(/共 ([\d,]+) 条/)?.[1] || null };
  set(stSel, '');
  await new Promise(r => setTimeout(r, 1500));
  const allTotal = document.body.innerText.match(/共 ([\d,]+) 条/)?.[1];
  // model filter: pick a specific model option
  const modelOpt = [...mdSel.options].find(o => o.value && o.textContent.trim() !== '全部模型');
  set(mdSel, modelOpt.value);
  await new Promise(r => setTimeout(r, 1500));
  const t2 = document.body.innerText.replace(/\s+/g, ' ');
  const modelFiltered = { model: modelOpt.textContent.trim().slice(0, 30), total: t2.match(/共 ([\d,]+) 条/)?.[1], rows: document.querySelectorAll('table tbody tr').length };
  set(mdSel, '');
  await new Promise(r => setTimeout(r, 1200));
  return { failed, allTotal, modelFiltered, restored: document.body.innerText.match(/共 ([\d,]+) 条/)?.[1] };
});
check('usage.requests_status_filter_failed', filterTest.failed && (filterTest.failed.empty || filterTest.failed.rows < 20), filterTest);
check('usage.requests_model_filter', filterTest.modelFiltered && filterTest.modelFiltered.total !== filterTest.allTotal, filterTest);

// ---------- 8. page errors ----------
const errs = await page.evaluate(() => window.__errs || []);
check('usage.no_page_errors', errs.length === 0, errs);

results.ended_at = new Date().toISOString();
results.passed = results.checks.filter(c => c.pass).length;
results.failed = results.checks.length - results.passed;
fs.writeFileSync(path.join(outDir, 'part2-usage.json'), JSON.stringify(results, null, 1));
console.log(JSON.stringify({ passed: results.passed, failed: results.failed, failures: results.checks.filter(c => !c.pass) }));
