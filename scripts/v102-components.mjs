// v102-components.mjs — v1.0.2 组件级测试 11 例（Agent D，契约 §9）。
//
// 基础设施：Playwright（frontend/node_modules）+ tests/v102-dom-server（受控
// 假引擎）+ scripts/v102-e2e-lib.mjs（共享库）。每例独立数据目录（隔离库）、
// 独立端口；断言带依赖标注（dep: none/A/B）——A（分页强制刷新/钳页）或
// B（from_revision/aggregates_changed）行为未落地时，相应断言失败归类为
// AWAITING（待集成复跑），与真实回归失败（FAIL）区分。
//
// 运行：node scripts/v102-components.mjs [--only 1,4] [--headed] [--keep-data]
//       [--no-rebuild]（默认先 pnpm build 前端再测，保证 dist 与工作树一致）
// 输出：控制台表格 + tests/v102-components-result.json；exit 1 = 存在 FAIL。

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
  localDateStr,
  dateNDaysAgo,
  closeEnough,
  waitForUsageReady,
  setRange,
  gotoDailyPage,
  dailyDates,
  setDetailTab,
  summaryTotalDom,
  toggleDateSort,
  bench,
  cleanupDataDir,
} from './v102-e2e-lib.mjs';

const args = process.argv.slice(2);
const argOf = (name, dflt) => {
  const i = args.indexOf('--' + name);
  return i >= 0 && args[i + 1] && !args[i + 1].startsWith('--') ? args[i + 1] : dflt;
};
const has = (name) => args.includes('--' + name);
const onlyFilter = has('only')
  ? argOf('only', '').split(',').map((s) => Number(s.trim())).filter((n) => Number.isFinite(n))
  : null;
const portBase = Number(argOf('port-base', 9420));

// ---------------------------------------------------------------------------
// 用例定义
// ---------------------------------------------------------------------------

const CASES = [
  // -------------------------------------------------------------------------
  {
    id: 1,
    title: '第 3 页清理：强制重取当前页 + total==0 钳回第 1 页空态',
    server: { seedDays: 45, pause: true },
    async run(ctx) {
      const { page, addr } = ctx;
      await setRange(page, '自定义', dateNDaysAgo(44), localDateStr());
      const pager0 = await gotoDailyPage(page, 3);
      const checks = [];
      checks.push({
        name: '清理前：45 天 → 4 页，位于第 3 页',
        dep: 'none',
        pass: /^3 \/ 4$/.test(pager0 ?? ''),
        expect: '3 / 4',
        got: pager0,
      });
      const dates3 = await dailyDates(page);
      checks.push({
        name: '第 3 页初始 14 行（today-28..today-41）',
        dep: 'none',
        pass: dates3.length === 14 && dates3[0] === dateNDaysAgo(28) && dates3[13] === dateNDaysAgo(41),
        expect: '14 行，首行 today-28',
        got: `${dates3.length} 行，首行 ${dates3[0] ?? '?'}`,
      });
      const mark = ctx.markReq();
      const resp = await bench(addr, '/api/v1/usage/cleanup', 'POST', { type: 'all', scope: 'all' });
      await page.waitForTimeout(2000); // 强制路径即时 + 重取 + 钳页补发
      const dailyReqs = ctx.reqsSince(mark).filter((e) => e.path === '/api/v1/usage/daily');
      checks.push({
        name: '强制重取发生在第 3 页（daily?page=3 请求）',
        dep: 'A',
        pass: dailyReqs.some((e) => e.search.includes('page=3')),
        expect: '≥1 个 page=3 请求',
        got: JSON.stringify(dailyReqs.map((e) => e.search)),
      });
      const pager = await page.locator('.pager-page').first().textContent();
      checks.push({
        name: 'total==0 钳回第 1 页（1 / 1）',
        dep: 'none',
        pass: /^1 \/ 1$/.test((pager ?? '').trim()),
        expect: '1 / 1',
        got: pager,
      });
      const emptyVisible = await page
        .locator('.data-table .empty-text')
        .first()
        .isVisible()
        .catch(() => false);
      checks.push({
        name: '空态显示（该日期范围暂无数据）',
        dep: 'none',
        pass: emptyVisible,
        expect: '可见',
        got: String(emptyVisible),
      });
      checks.push({ name: '清理响应 revision>0', dep: 'none', pass: (resp?.revision ?? 0) > 0, expect: '>0', got: String(resp?.revision) });
      return checks;
    },
  },

  // -------------------------------------------------------------------------
  {
    id: 2,
    title: '升序排序清理：强制重取绕过排序守卫、保留升序',
    server: { seedDays: 45, pause: true },
    async run(ctx) {
      const { page, addr } = ctx;
      await setRange(page, '自定义', dateNDaysAgo(44), localDateStr());
      await toggleDateSort(page); // date desc → asc（第 1 页 = 最旧 14 天）
      const dates0 = await dailyDates(page);
      const checks = [];
      checks.push({
        name: '升序第 1 页 = 最旧 14 天（today-44 起）',
        dep: 'none',
        pass: dates0.length === 14 && dates0[0] === dateNDaysAgo(44),
        expect: '首行 today-44',
        got: `首行 ${dates0[0] ?? '?'}`,
      });
      const mark = ctx.markReq();
      await bench(addr, '/api/v1/usage/cleanup', 'POST', { type: 'all', scope: 'all' });
      await page.waitForTimeout(2000);
      const dailyReqs = ctx.reqsSince(mark).filter((e) => e.path === '/api/v1/usage/daily');
      checks.push({
        name: '强制重取保留升序（order=asc 请求；旧实现升序守卫会跳过）',
        dep: 'A',
        pass: dailyReqs.some((e) => e.search.includes('order=asc')),
        expect: '≥1 个 order=asc 请求',
        got: JSON.stringify(dailyReqs.map((e) => e.search)),
      });
      const dates = await dailyDates(page);
      const emptyVisible = await page
        .locator('.data-table .empty-text')
        .first()
        .isVisible()
        .catch(() => false);
      checks.push({
        name: '清理后第 1 页空态',
        dep: 'none',
        pass: dates.length === 0 && emptyVisible,
        expect: '0 行 + 空态',
        got: `${dates.length} 行`,
      });
      return checks;
    },
  },

  // -------------------------------------------------------------------------
  {
    id: 3,
    title: '清理后当前页不存在：历史 30d 清理 → 第 4 页钳到第 3 页',
    server: { seedDays: 45, pause: true },
    async run(ctx) {
      const { page, addr } = ctx;
      await setRange(page, '自定义', dateNDaysAgo(44), localDateStr());
      const pager0 = await gotoDailyPage(page, 4);
      const checks = [];
      checks.push({
        name: '清理前：45 天 → 4 页，位于第 4 页（3 行）',
        dep: 'none',
        pass: /^4 \/ 4$/.test(pager0 ?? ''),
        expect: '4 / 4',
        got: pager0,
      });
      const mark = ctx.markReq();
      // history scope=30d：保留最近 30 个自然日（含今天），删 day < today-29
      // → 删 today-30..today-44（15 天）→ 剩 30 天 → 3 页。
      await bench(addr, '/api/v1/usage/cleanup', 'POST', { type: 'history', scope: '30d' });
      await page.waitForTimeout(2500);
      const dailyReqs = ctx.reqsSince(mark).filter((e) => e.path === '/api/v1/usage/daily');
      // 带日期的清理（history/requests scope）→ affected 非空 → 当前实现归类
      // 增量（dailyIncrToken，第≠1 页守卫跳过）；契约 §3 要求清理失效属强制类。
      checks.push({
        name: '日期特定清理触发第 4 页重取（daily?page=4）',
        dep: 'A',
        pass: dailyReqs.some((e) => e.search.includes('page=4')),
        expect: '≥1 个 page=4 请求（清理失效 = 强制类）',
        got: JSON.stringify(dailyReqs.map((e) => e.search)),
      });
      const pager = (await page.locator('.pager-page').first().textContent()) ?? '';
      checks.push({
        name: '钳到最后有效页（剩 30 天 → 3 页，当前页 3）',
        dep: 'A',
        pass: /^3 \/ 3$/.test(pager.trim()),
        expect: '3 / 3',
        got: pager,
      });
      const dates = await dailyDates(page);
      checks.push({
        name: '第 3 页仅余 2 行（today-28/today-29；已删 15 天不残留）',
        dep: 'A', // 钳页后才有新内容；无强制重取时停留在旧第 4 页
        pass:
          dates.length === 2 &&
          dates[0] === dateNDaysAgo(28) &&
          dates[1] === dateNDaysAgo(29),
        expect: '2 行：today-28, today-29',
        got: `${dates.length} 行：${dates.join(',')}`,
      });
      return checks;
    },
  },

  // -------------------------------------------------------------------------
  {
    id: 4,
    title: '清空全部旧请求不再显示 + 仅清理请求记录不清空每日汇总',
    server: { seedDays: 7, seedRequests: 45, seedSpread: 0, pause: true },
    async run(ctx) {
      const { page, addr } = ctx;
      await setDetailTab(page, 'requests');
      const pager0 = (await page.locator('.pager-page').first().textContent()) ?? '';
      const checks = [];
      checks.push({
        name: '清理前：请求表 45 行 → 3 页',
        dep: 'none',
        pass: /^1 \/ 3$/.test(pager0.trim()),
        expect: '1 / 3',
        got: pager0,
      });
      await gotoDailyPage(page, 2);
      const mark = ctx.markReq();
      const summaryBefore = await summaryTotalDom(page);
      await bench(addr, '/api/v1/usage/cleanup', 'POST', { type: 'all', scope: 'all' });
      await page.waitForTimeout(2200);
      const reqReqs = ctx.reqsSince(mark).filter((e) => e.path === '/api/v1/usage/requests');
      checks.push({
        name: '强制重取发生在第 2 页（requests?page=2）',
        dep: 'A',
        pass: reqReqs.some((e) => e.search.includes('page=2')),
        expect: '≥1 个 page=2 请求',
        got: JSON.stringify(reqReqs.map((e) => e.search)),
      });
      const pager = (await page.locator('.pager-page').first().textContent()) ?? '';
      checks.push({
        name: 'total==0 钳回第 1 页 + 旧请求不再显示',
        dep: 'none',
        pass: /^1 \/ 1$/.test(pager.trim()),
        expect: '1 / 1',
        got: pager,
      });
      const emptyVisible = await page
        .locator('.empty-text')
        .first()
        .isVisible()
        .catch(() => false);
      checks.push({
        name: '请求表空态',
        dep: 'none',
        pass: emptyVisible,
        expect: '可见',
        got: String(emptyVisible),
      });
      const summaryAfter = await summaryTotalDom(page);
      checks.push({
        name: '汇总随全量清理归零（强制路径，与聚合标志无关）',
        dep: 'none',
        pass: summaryAfter === 0,
        expect: '0',
        got: String(summaryAfter),
      });

      // ---- ④b：仅清理请求记录（requests scope 7d）→ 聚合不刷、明细刷 ----
      // 自定义 30d 范围 + 45 条跨 30 天分布的明细：requests 清理只删明细行，
      // 聚合（每日汇总）必须保留（契约 §2「仅清理请求记录不清空每日汇总」）。
      await setRange(page, '自定义', dateNDaysAgo(29), localDateStr());
      await bench(addr, '/_bench/seed-requests?n=45&spread=30', 'POST');
      await bench(addr, '/_bench/complete-requests?n=1', 'POST'); // 触发事件让表加载新种子
      await page.waitForTimeout(1800);
      const frames = await page.evaluate(() => window.__v102c.frames.slice());
      const lastFrame = frames[frames.length - 1];
      const markB = ctx.markReq();
      const summaryBeforeB = await summaryTotalDom(page);
      await bench(addr, '/api/v1/usage/cleanup', 'POST', { type: 'requests', scope: '7d' });
      await page.waitForTimeout(2200);
      const sinceB = ctx.reqsSince(markB);
      const aggReqs = sinceB.filter((e) =>
        ['/api/v1/usage/summary', '/api/v1/usage/trend', '/api/v1/usage/hourly'].includes(e.path),
      );
      const reqTableReqs = sinceB.filter((e) => e.path === '/api/v1/usage/requests');
      checks.push({
        name: '④b requests 清理事件 aggregates_changed=false',
        dep: 'B',
        pass: lastFrame != null && lastFrame.agg === false,
        expect: 'aggregates_changed=false',
        got: lastFrame ? String(lastFrame.agg) : '无帧',
      });
      checks.push({
        name: '④b 聚合资源不重取（summary/trend/hourly = 0 次）',
        dep: 'B',
        pass: aggReqs.length === 0,
        expect: '0 次（每日汇总保留）',
        got: JSON.stringify(aggReqs.map((e) => e.path)),
      });
      checks.push({
        name: '④b 请求明细表重取（request_history_changed）',
        dep: 'none',
        pass: reqTableReqs.length >= 1,
        expect: '≥1 次',
        got: String(reqTableReqs.length),
      });
      const summaryAfterB = await summaryTotalDom(page);
      checks.push({
        name: '④b 汇总 DOM 值不变',
        dep: 'none',
        pass: summaryAfterB === summaryBeforeB,
        expect: String(summaryBeforeB),
        got: String(summaryAfterB),
      });
      return checks;
    },
  },

  // -------------------------------------------------------------------------
  {
    id: 5,
    title: '快速连续完成多请求：合并刷新、明细完整、不丢行',
    server: { seedDays: 7, seedRequests: 45, seedSpread: 0, pause: true },
    async run(ctx) {
      const { page, addr } = ctx;
      await setDetailTab(page, 'requests');
      const checks = [];
      const mark = ctx.markReq();
      await bench(addr, '/_bench/complete-requests?n=12', 'POST');
      await page.waitForTimeout(2200);
      const total = await page
        .evaluate(() => {
          const el = document.querySelector('.pager-page');
          return el ? el.textContent.trim() : '';
        })
        .catch(() => '');
      // 45 + 12 = 57 行 → 3 页（20/20/17）；第 1 页最新在前。
      // 新完成行特征值：input=120/total=180（种子行 100/150）——started_at
      // desc 下置顶，避免时钟分钟边界的文本匹配竞态。
      // 请求表列序：时间(0)/模型(1)/输入(2)/输出(3)/缓存(4)/总Token(5)…
      const firstRowCells = await page
        .evaluate(() => {
          const tr = document.querySelector('table.data-table tbody tr');
          if (!tr) return [];
          return Array.from(tr.querySelectorAll('td')).map((td) => td.textContent.trim());
        })
        .catch(() => []);
      checks.push({
        name: '12 条快速完成后总数 57（3 页）',
        dep: 'none',
        pass: /^1 \/ 3$/.test(total),
        expect: '1 / 3（57 行）',
        got: total,
      });
      checks.push({
        name: '新完成请求置顶（第 1 行 input=120 / total=180）',
        dep: 'none',
        pass: firstRowCells[2] === '120' && firstRowCells[5] === '180',
        expect: 'input=120, total=180',
        got: `input=${firstRowCells[2] ?? '?'}, total=${firstRowCells[5] ?? '?'}`,
      });
      const reqReqs = ctx.reqsSince(mark).filter((e) => e.path === '/api/v1/usage/requests');
      checks.push({
        name: '刷新次数有界（12 事件服务端合并 + 客户端窗口 ≤ 4 次）',
        dep: 'none',
        pass: reqReqs.length <= 4,
        expect: '≤4',
        got: String(reqReqs.length),
      });
      checks.push({
        name: '无页面错误',
        dep: 'none',
        pass: ctx.pageErrors.length === 0,
        expect: '0',
        got: ctx.pageErrors.join(' | ').slice(0, 200),
      });
      return checks;
    },
  },

  // -------------------------------------------------------------------------
  {
    id: 6,
    title: '后端正常合并连续 revision：合并不触发假缺口校准',
    server: { seedDays: 7, pause: true },
    async run(ctx) {
      const { page, addr } = ctx;
      const checks = [];
      // 挂上请求记录 tab：requests 重取只发生在校准（强制）路径——
      // 「合并帧不触发假缺口」的可观测标记（增量 historyChanged=false 不刷 requests）。
      await setDetailTab(page, 'requests');
      // 预热：新库首次提交是「首观测基线提交」（affected_dates=[] → 全量失效
      // → 强制校准，生产正确行为），会污染测量窗的断言。先用一次性 burst 建立
      // 检查点，并越过服务端 250ms 合并窗与客户端窗口后再测量。
      await bench(addr, '/_bench/burst?n=1', 'POST');
      await page.waitForTimeout(700);
      const revBase = (await bench(addr, '/_bench/state', 'GET')).revision;
      const mark = ctx.markReq();
      await bench(addr, '/_bench/burst?n=20', 'POST');
      await page.waitForTimeout(2000);
      const frames = await page.evaluate(() => window.__v102c.frames.filter((f) => f.delivered));
      const t0 = frames.length ? frames[0].t : 0;
      console.log(
        'DEBUG case6: frames=' +
          JSON.stringify(frames.map((f) => ({ rev: f.rev, from: f.from, dt: Math.round(f.t - t0) }))),
      );
      checks.push({
        name: '20 连发合并为少量帧（≤4）',
        dep: 'none',
        pass: frames.length > 0 && frames.length <= 4,
        expect: '1..4 帧',
        got: String(frames.length),
      });
      const last = frames.length ? frames[frames.length - 1] : null;
      checks.push({
        name: `末帧 rev = 预热基线+20（基线 ${revBase}）`,
        dep: 'none',
        pass: last != null && last.rev === revBase + 20,
        expect: String(revBase + 20),
        got: last ? String(last.rev) : '无帧',
      });
      const first = frames[0];
      checks.push({
        name: '直通首帧 from_revision = rev（单事件语义，B 落地探测）',
        dep: 'B',
        pass: first != null && first.from != null && first.from === first.rev,
        expect: `from=rev（${first ? first.rev : '?'}）`,
        got: first ? `from=${first.from} rev=${first.rev}` : '无帧',
      });
      checks.push({
        name: '合并帧覆盖起点贴近缺口前（末帧 from ≤ 预热基线+2）',
        dep: 'B',
        pass: last != null && last.from != null && last.from <= revBase + 2,
        expect: `≤${revBase + 2}`,
        got: last ? String(last.from) : '无帧',
      });
      const reqReqs = ctx.reqsSince(mark).filter((e) => e.path === '/api/v1/usage/requests');
      checks.push({
        name: '无假缺口：burst 不触发 requests 重取（校准才触发；旧实现 rev 跳变会误判）',
        dep: 'B',
        pass: reqReqs.length === 0,
        expect: '0 次',
        got: `${reqReqs.length} 次 ${JSON.stringify(reqReqs.map((e) => ({ dt: e.t - mark.t, s: e.search })))}`,
      });
      const summaryDom = await summaryTotalDom(page);
      const summaryRest = ctx.summaryTracker.latest;
      checks.push({
        name: '汇总收敛（DOM ≈ 最近 summary REST）',
        dep: 'none',
        pass: closeEnough(summaryDom, summaryRest?.total_tokens),
        expect: String(summaryRest?.total_tokens),
        got: String(summaryDom),
      });
      return checks;
    },
  },

  // -------------------------------------------------------------------------
  {
    id: 7,
    title: '客户端真实漏失 revision：真缺口触发校准、统计恢复正确',
    server: { seedDays: 7, pause: true },
    async run(ctx) {
      const { page, addr } = ctx;
      await setDetailTab(page, 'requests'); // requests 重取 = 校准标记（增量不刷 requests）
      const helloRev = await page.evaluate(() => {
        const h = window.__v102c.allFrames.find((f) => f.name === 'hello');
        return h ? h.usageRevision : null;
      });
      await page.evaluate(() => {
        window.__v102c.dropMode = 'every3';
      });
      const mark = ctx.markReq();
      for (let i = 0; i < 15; i++) {
        await bench(addr, '/_bench/burst?n=1', 'POST');
        await sleep(320); // > 250ms 合并窗 → 全部直通（丢帧 = 纯客户端缺口）
      }
      await page.evaluate(() => {
        window.__v102c.dropMode = 'off';
      });
      // 关闭丢帧后再提交一次：让末段被丢弃的 revision 重新送达（否则客户端
      // 永远停在最后送达帧，rev 收敛断言不成立）。
      await bench(addr, '/_bench/burst?n=1', 'POST');
      await page.waitForTimeout(2500);
      const frames = await page.evaluate(() => window.__v102c.frames);
      const delivered = frames.filter((f) => f.delivered);
      const dropped = frames.filter((f) => !f.delivered);
      const checks = [];
      checks.push({
        name: `丢帧生效（15 提交 → 送达 ${delivered.length} / 丢弃 ${dropped.length}）`,
        dep: 'none',
        pass: dropped.length >= 4 && delivered.length >= 8,
        expect: '丢弃 ≥4',
        got: `丢 ${dropped.length} 送 ${delivered.length}`,
      });
      // 真缺口：某送达帧 rev > 上一送达 rev+1 且 from > 上一送达+1（B 语义）。
      let applied = helloRev ?? 0;
      let trueGaps = 0;
      let falseMergeGaps = 0;
      for (const f of delivered) {
        if (f.rev > applied + 1) {
          if (f.from != null && f.from <= applied + 1) falseMergeGaps++;
          else trueGaps++;
        }
        applied = Math.max(applied, f.rev);
      }
      checks.push({
        name: '真缺口被识别（≥3 次 rev 跳变 + from>applied+1）',
        dep: 'B',
        pass: trueGaps >= 3,
        expect: '≥3',
        got: `真缺口 ${trueGaps}，合并覆盖 ${falseMergeGaps}`,
      });
      const reqReqs = ctx.reqsSince(mark).filter((e) => e.path === '/api/v1/usage/requests');
      checks.push({
        name: '真缺口触发校准（requests 重取 ≥ 真缺口次数的一半）',
        dep: 'none',
        pass: reqReqs.length >= Math.max(1, Math.ceil(trueGaps / 2)),
        expect: `≥${Math.max(1, Math.ceil(trueGaps / 2))}`,
        got: String(reqReqs.length),
      });
      // 最终收敛：DOM ≈ REST == 末帧 rev == 最终提交 rev。
      const summaryDom = await summaryTotalDom(page);
      const summaryRest = ctx.summaryTracker.latest;
      const state = await bench(addr, '/_bench/state', 'GET');
      const lastDelivered = delivered[delivered.length - 1];
      checks.push({
        name: '统计恢复正确：DOM ≈ REST 且末帧 rev == 提交 rev',
        dep: 'none',
        pass:
          closeEnough(summaryDom, summaryRest?.total_tokens) &&
          lastDelivered != null &&
          lastDelivered.rev === state.revision,
        expect: `DOM≈REST 且末帧 rev==${state.revision}`,
        got: `DOM=${summaryDom} REST=${summaryRest?.total_tokens} 末帧=${lastDelivered?.rev} 提交=${state.revision}`,
      });
      return checks;
    },
  },

  // -------------------------------------------------------------------------
  {
    id: 8,
    title: '断线后恢复历史分页：重连强制校准、第 2 页数据更新',
    server: { seedDays: 45, intervalMS: 1000 },
    async run(ctx) {
      const { page, context, addr } = ctx;
      await setRange(page, '自定义', dateNDaysAgo(44), localDateStr());
      const pager0 = await gotoDailyPage(page, 2);
      const checks = [];
      checks.push({
        name: '断线前：第 2 页（4 页中）',
        dep: 'none',
        pass: /^2 \/ 4$/.test(pager0 ?? ''),
        expect: '2 / 4',
        got: pager0,
      });
      const esBefore = await page.evaluate(() => window.__v102c.esCount);
      const helloCountBefore = await page.evaluate(
        () => window.__v102c.allFrames.filter((f) => f.name === 'hello').length,
      );
      const revBefore = await bench(addr, '/_bench/state', 'GET');
      // mark 必须在 drop 之前：重连 hello 触发的强制校准（daily?page=2）发生在
      // hello 到达时刻，晚取 mark 会漏掉它。断线窗口内无事件 → 无增量刷新请求，
      // mark 后的 daily?page=2 请求只能来自重连强制校准。
      const mark = ctx.markReq();
      // 服务端断开 SSE（下次 Write 报错 → hub 退出 → 客户端 EOF → 退避重连）。
      // 比浏览器离线模拟更确定：无需等 TCP 重传超时才发现断连。
      const dropped = await bench(addr, '/_bench/drop-sse', 'POST');
      if (!dropped || dropped.dropped < 1) {
        checks.push({ name: 'drop-sse 断开了至少 1 条连接', dep: 'none', pass: false, expect: '≥1', got: JSON.stringify(dropped) });
        return checks;
      }
      // 断线窗口内改写第 2 页某日数据（today-20 ∈ 第 2 页 today-14..today-27）。
      // 必须在重连完成前写入（退避 ≥1s）：重连 hello 基线重置触发的强制校准
      // 才会带上该数据——此后的增量事件因「第≠1页」守卫不会重取每日表。
      await sleep(200);
      await bench(addr, '/_bench/upsert-daily?date=' + dateNDaysAgo(20) + '&total=999999', 'POST');
      await sleep(1300);
      // 等重连成功：新 hello 到达（esCount 含失败重试计数，hello 才是连接成功证据）。
      await page.waitForFunction(
        (n) => window.__v102c.allFrames.filter((f) => f.name === 'hello').length > n,
        helloCountBefore,
        { timeout: 25000 },
      );
      await page.waitForTimeout(3000); // 强制校准 → 重取落定
      const esAfter = await page.evaluate(() => window.__v102c.esCount);
      checks.push({
        name: 'SSE 重连（新 hello 到达）',
        dep: 'none',
        pass: esAfter > esBefore,
        expect: `>${esBefore}`,
        got: String(esAfter),
      });
      const revAfter = await bench(addr, '/_bench/state', 'GET');
      checks.push({
        name: '断线期间提交未丢失（revision 前进）',
        dep: 'none',
        pass: revAfter.revision > revBefore.revision,
        expect: `>${revBefore.revision}`,
        got: String(revAfter.revision),
      });
      const dailyReqs = ctx.reqsSince(mark).filter((e) => e.path === '/api/v1/usage/daily');
      checks.push({
        name: '重连强制校准重取第 2 页（daily?page=2；契约 §3 ④）',
        dep: 'A',
        pass: dailyReqs.some((e) => e.search.includes('page=2')),
        expect: '≥1 个 page=2 请求',
        got: JSON.stringify(dailyReqs.map((e) => e.search)),
      });
      const dates = await dailyDates(page);
      const upsertDate = dateNDaysAgo(20);
      const totalCell = await page
        .evaluate((targetDate) => {
          const trs = document.querySelectorAll('table.data-table tbody tr');
          for (const tr of trs) {
            const tds = tr.querySelectorAll('td');
            if (tds[0] && tds[0].textContent.trim() === targetDate) {
              return tds[5] ? tds[5].textContent.trim() : '';
            }
          }
          return '';
        }, upsertDate)
        .catch(() => '');
      checks.push({
        name: '第 2 页显示断线期间更新的数据（today-20 = 999,999）',
        dep: 'A',
        pass: dates.includes(upsertDate) && totalCell.replace(/,/g, '') === '999999',
        expect: 'today-20 行总 Token = 999,999',
        got: `行含 today-20=${dates.includes(upsertDate)}，总 Token=${totalCell || '?'}`,
      });
      const summaryDom = await summaryTotalDom(page);
      const summaryRest = ctx.summaryTracker.latest;
      checks.push({
        name: '恢复后汇总收敛（DOM ≈ REST）',
        dep: 'none',
        pass: closeEnough(summaryDom, summaryRest?.total_tokens),
        expect: String(summaryRest?.total_tokens),
        got: String(summaryDom),
      });
      return checks;
    },
  },

  // -------------------------------------------------------------------------
  {
    id: 9,
    title: '卸载时仍有在途 HTTP：响应晚到不写 ref、不报错、无残留请求',
    server: { seedDays: 7, pause: true },
    async run(ctx) {
      const { page, addr } = ctx;
      const checks = [];
      let delaySummary = false;
      await page.route('**/api/v1/usage/summary**', async (route) => {
        if (!delaySummary) {
          await route.continue();
          return;
        }
        await sleep(1200);
        await route.continue();
      });
      const mark = ctx.markReq();
      delaySummary = true;
      await bench(addr, '/_bench/burst?n=5', 'POST'); // 事件 → flush → summary 在途 1.2s
      await page.waitForTimeout(400); // 确认请求已发出
      const inFlight = ctx.reqsSince(mark).filter((e) => e.path === '/api/v1/usage/summary');
      checks.push({
        name: 'summary 请求已发出（在途）',
        dep: 'none',
        pass: inFlight.length >= 1,
        expect: '≥1',
        got: String(inFlight.length),
      });
      // 卸载用量页（SPA 路由切换 → UsageView unmount）。
      const unmountAt = Date.now();
      await page.locator('a.nav-item', { hasText: '概览' }).first().click();
      await page.waitForFunction(() => document.title.startsWith('概览'), null, { timeout: 8000 }).catch(() => {});
      await sleep(2200); // 晚到响应（unmount 后 ~1s）落地
      checks.push({
        name: '卸载后无页面错误（晚到响应不写 ref）',
        dep: 'none',
        pass: ctx.pageErrors.length === 0,
        expect: '0',
        got: ctx.pageErrors.join(' | ').slice(0, 300),
      });
      const usageReqsAfter = ctx
        .reqsSince(mark)
        .filter((e) => e.path.startsWith('/api/v1/usage/') && e.t > unmountAt + 300);
      // 晚到响应本身不再发请求；残留计时器/微任务会再发。宽限 300ms 排除在途收尾。
      checks.push({
        name: '卸载后无残留 usage 请求（≤1 次收尾）',
        dep: 'none',
        pass: usageReqsAfter.length <= 1,
        expect: '≤1',
        got: JSON.stringify(usageReqsAfter.map((e) => e.path)),
      });
      const overviewTitle = await page.evaluate(() => document.title);
      checks.push({
        name: '概览页正常渲染（路由标题）',
        dep: 'none',
        pass: overviewTitle.startsWith('概览') && ctx.pageErrors.length === 0,
        expect: '概览 · TokenMonitor',
        got: overviewTitle,
      });
      return checks;
    },
  },

  // -------------------------------------------------------------------------
  {
    id: 10,
    title: '快速切换四菜单：无错误、SSE 不重建、无请求风暴',
    server: { seedDays: 7, intervalMS: 500 },
    async run(ctx) {
      const { page } = ctx;
      const checks = [];
      const routes = [
        { label: '概览', path: '/overview' },
        { label: '用量', path: '/usage' },
        { label: '系统', path: '/system' },
        { label: '设置', path: '/settings' },
      ];
      const esBefore = await page.evaluate(() => window.__v102c.esCount);
      const mark = ctx.markReq();
      for (let round = 0; round < 2; round++) {
        for (const r of routes) {
          await page.locator('a.nav-item', { hasText: r.label }).first().click();
          await sleep(250);
        }
      }
      await page.locator('a.nav-item', { hasText: '用量' }).first().click();
      await page.waitForTimeout(1500);
      checks.push({
        name: '8 次快速切换无页面错误',
        dep: 'none',
        pass: ctx.pageErrors.length === 0,
        expect: '0',
        got: ctx.pageErrors.join(' | ').slice(0, 300),
      });
      const esAfter = await page.evaluate(() => window.__v102c.esCount);
      checks.push({
        name: 'SSE 连接不随视图切换重建（≤ +1 容差）',
        dep: 'none',
        pass: esAfter <= esBefore + 1,
        expect: `≤${esBefore + 1}`,
        got: `${esBefore} → ${esAfter}`,
      });
      const totalReqs = ctx.reqsSince(mark).length;
      checks.push({
        name: '请求总量有界（<250，无风暴）',
        dep: 'none',
        pass: totalReqs < 250,
        expect: '<250',
        got: String(totalReqs),
      });
      const summaryDom = await summaryTotalDom(page);
      const summaryRest = ctx.summaryTracker.latest;
      checks.push({
        name: '回到用量页渲染完整（DOM ≈ REST）',
        dep: 'none',
        pass: closeEnough(summaryDom, summaryRest?.total_tokens),
        expect: String(summaryRest?.total_tokens),
        got: String(summaryDom),
      });
      return checks;
    },
  },

  // -------------------------------------------------------------------------
  {
    id: 11,
    title: '多客户端同看用量页：广播一致、各自收敛',
    server: { seedDays: 7, intervalMS: 1000 },
    async run(ctx) {
      const checks = [];
      const pages = ctx.extraPages; // harness 预建的 2 个附加页面（含主页面共 3）
      const all = [ctx.page, ...pages];
      // 等首屏 + 稳定。
      for (const p of all) {
        await waitForUsageReady(p, 1500);
      }
      // 同步起点：暂停 → 恢复，三页面接收完全相同的帧流（消除连接时序差异）。
      await bench(ctx.addr, '/_bench/pause', 'POST');
      await sleep(600);
      const writesBeforeAll = (await bench(ctx.addr, '/_bench/framewrites', 'GET')).writes;
      const writesBefore = writesBeforeAll.length;
      // usage 口径差值必须用 usage 计数做被减数（writesBefore 总数含 hello/ping）。
      const usageBefore = writesBeforeAll.filter((w) => w.name === 'usage_updated').length;
      await bench(ctx.addr, '/_bench/resume', 'POST');
      // 清空帧计数：只统计测量窗内的帧（页面在暂停前已连接并接收了首屏帧）。
      for (const p of all) {
        await p.evaluate(() => {
          window.__v102c.frames = [];
        });
      }
      const runMs = 12000;
      await sleep(runMs);
      // 暂停采集 + 等末帧 flush：DOM 追平最后一帧后再读数（消除收敛竞态）。
      await bench(ctx.addr, '/_bench/pause', 'POST');
      await sleep(1000);
      const writesAfter = (await bench(ctx.addr, '/_bench/framewrites', 'GET')).writes;
      // 写出计数按连接累加（每帧 × 连接数）：与「各客户端帧数之和」对比。
      const usageWritesAll = writesAfter.filter((w) => w.name === 'usage_updated');
      const usageWrites = usageWritesAll.length - usageBefore;
      const perPage = [];
      for (const p of all) {
        const frames = await p.evaluate(() => window.__v102c.frames.filter((f) => f.delivered).length);
        const esCount = await p.evaluate(() => window.__v102c.esCount);
        const dom = await summaryTotalDom(p);
        const rest = await p.evaluate(async () => {
          const r = await fetch('/api/v1/usage/summary?range=today');
          const b = await r.json();
          return b.summary ? b.summary.total_tokens : null;
        });
        perPage.push({ frames, esCount, dom, rest });
      }
      console.log(
        'DEBUG case11: writesBefore=' + writesBefore + ' writesAfterTotal=' + writesAfter.length +
          ' usageDelta=' + usageWrites + ' perPage=' + JSON.stringify(perPage.map((x) => ({ f: x.frames, es: x.esCount }))),
      );
      // rev 级对比：窗口内服务端 usage 写出 rev（按时间切片）vs 客户端接收 rev。
      const windowWrites = usageWritesAll.slice(usageWritesAll.length - usageWrites);
      const serverRevs = [...new Set(windowWrites.map((w) => w.rev))].sort((a, b) => a - b);
      const clientRevs = await all[0].evaluate(() =>
        [...new Set(window.__v102c.frames.filter((f) => f.delivered).map((f) => f.rev))].sort((a, b) => a - b),
      );
      console.log('DEBUG case11 revs: server=' + JSON.stringify(serverRevs) + ' client0=' + JSON.stringify(clientRevs));
      const counts = perPage.map((x) => x.frames);
      const lo = Math.min(...counts);
      const hi = Math.max(...counts);
      checks.push({
        name: `各客户端帧数接近（极差 ≤2：${counts.join('/')}）`,
        dep: 'none',
        pass: hi - lo <= 2 && lo >= 5,
        expect: '极差 ≤2 且 ≥5 帧',
        got: counts.join('/'),
      });
      checks.push({
        name: `服务端广播 1:1（窗口写出总数 ≈ 各客户端接收之和：${usageWrites} vs ${counts.join('+')}）`,
        dep: 'none',
        pass:
          writesAfter.length > 0 &&
          Math.abs(usageWrites - counts.reduce((a, b) => a + b, 0)) <= 4,
        expect: '差 ≤4',
        got: `写出 ${usageWrites}，接收和 ${counts.reduce((a, b) => a + b, 0)}`,
      });
      const doms = perPage.map((x) => x.dom);
      const rests = perPage.map((x) => x.rest);
      checks.push({
        name: '各客户端 DOM ≈ 自身 REST ≈ 跨客户端一致',
        dep: 'none',
        pass:
          doms.every((d) => d != null) &&
          rests.every((r) => r != null) &&
          doms.every((d, i) => closeEnough(d, rests[i])) &&
          closeEnough(rests[0], rests[1]) &&
          closeEnough(rests[1], rests[2]),
        expect: '三端一致',
        got: `DOM=${doms.join('/')} REST=${rests.join('/')}`,
      });
      checks.push({
        name: '多客户端无页面错误',
        dep: 'none',
        pass: ctx.pageErrors.length === 0,
        expect: '0',
        got: ctx.pageErrors.join(' | ').slice(0, 300) || '0',
      });
      return checks;
    },
  },
];

// ---------------------------------------------------------------------------
// 运行器
// ---------------------------------------------------------------------------

function classifyChecks(checks) {
  const failed = checks.filter((c) => !c.pass);
  if (failed.length === 0) return 'PASS';
  if (failed.some((c) => c.dep === 'none')) return 'FAIL';
  return 'AWAITING';
}

async function rebuildDist() {
  console.log('重建 frontend/dist（pnpm build）…');
  await new Promise((resolve, reject) => {
    // Windows：pnpm.cmd 是批处理包装，spawn .cmd 必须 shell:true（否则 EINVAL）。
    const b = spawn('pnpm.cmd run build', { cwd: path.join(root, 'frontend'), stdio: 'inherit', shell: true });
    b.on('exit', (code) => (code === 0 ? resolve() : reject(new Error('pnpm build 失败 exit=' + code))));
  });
}

async function main() {
  if (!has('no-rebuild')) {
    await rebuildDist();
  }
  const exePath = path.join(root, 'tests', `.v102c-server-${process.pid}.exe`);
  console.log('构建 v102-dom-server …');
  await buildServer(exePath);

  const selected = onlyFilter ? CASES.filter((c) => onlyFilter.includes(c.id)) : CASES;
  const results = [];
  for (let i = 0; i < selected.length; i++) {
    const def = selected[i];
    const port = portBase + i;
    const dataDir = path.join(root, 'tests', `.v102c-data-${def.id}-${process.pid}`);
    cleanupDataDir(dataDir);
    console.log(`\n=== 用例 ${def.id}：${def.title}（端口 ${port}） ===`);
    const server = startServer(exePath, { port, dataDir, staticDir: path.join(root, 'frontend', 'dist'), ...def.server });
    let browser = null;
    let checks = [];
    let status = 'FAIL';
    let error = null;
    const consoleErrors = [];
    try {
      const addr = await server.waitReady;
      browser = await chromium.launch({ headless: !has('headed') });
      const context = await browser.newContext({ viewport: { width: 1400, height: 900 } });
      const page = await context.newPage();
      await page.addInitScript(v102cInit);
      const reqLog = trackRequests(page);
      const pageErrors = [];
      page.on('pageerror', (e) => pageErrors.push(String(e && e.message ? e.message : e)));
      page.on('console', (m) => {
        if (m.type() === 'error') consoleErrors.push(m.text());
      });
      const summaryTracker = trackSummary(page);
      const ctx = {
        page,
        context,
        addr,
        server,
        reqLog,
        pageErrors,
        consoleErrors,
        summaryTracker,
        markReq: () => ({ n: reqLog.entries.length, t: Date.now() }),
        reqsSince: (mark) => reqLog.entries.slice(mark.n),
        errorsFor: (p) => (p === page ? pageErrors : []),
        extraPages: [],
      };
      // 用例 11：预建附加页面（同 context，共享登录态/源）。
      if (def.id === 11) {
        for (let k = 0; k < 2; k++) {
          const p = await context.newPage();
          await p.addInitScript(v102cInit);
          trackRequests(p);
          p.on('pageerror', (e) => pageErrors.push(`[p${k}] ${e}`));
          await p.goto(`http://${addr}/usage`, { waitUntil: 'load' });
          ctx.extraPages.push(p);
        }
      }
      await page.goto(`http://${addr}/usage`, { waitUntil: 'load' });
      await waitForUsageReady(page, 2500);
      checks = await def.run(ctx);
      status = classifyChecks(checks);
    } catch (e) {
      error = String((e && e.stack) || e);
      status = 'ERROR';
    } finally {
      if (browser) await browser.close().catch(() => {});
      stopServer(server);
      if (!has('keep-data')) cleanupDataDir(dataDir);
    }
    const consoleErrNote = consoleErrorsSafe(consoleErrors);
    results.push({
      id: def.id,
      title: def.title,
      status,
      error,
      consoleErrors: consoleErrNote,
      checks: checks.map((c) => ({ ...c })),
    });
    const icon = status === 'PASS' ? '✅' : status === 'AWAITING' ? '⏳' : '❌';
    console.log(`${icon} 用例 ${def.id} → ${status}`);
    for (const c of checks) {
      console.log(`   ${c.pass ? '✓' : '✗'} [${c.dep}] ${c.name}${c.pass ? '' : `（期望 ${c.expect}，实际 ${c.got}）`}`);
    }
    if (error) console.log(`   异常: ${error.split('\n')[0]}`);
    if (consoleErrNote.length) console.log(`   console.error: ${consoleErrNote.slice(0, 2).join(' | ').slice(0, 200)}`);
  }

  try {
    fs.rmSync(exePath, { force: true });
  } catch {
    /* 无碍 */
  }

  // 汇总。
  const pass = results.filter((r) => r.status === 'PASS').length;
  const awaiting = results.filter((r) => r.status === 'AWAITING').length;
  const fail = results.filter((r) => r.status === 'FAIL' || r.status === 'ERROR').length;
  console.log(`\n===== 汇总：PASS=${pass} AWAITING=${awaiting} FAIL/ERROR=${fail}（共 ${results.length}） =====`);
  const outPath = path.join(root, 'tests', 'v102-components-result.json');
  fs.writeFileSync(outPath, JSON.stringify({ generatedAt: new Date().toISOString(), results }, null, 2), 'utf8');
  console.log(`结果已写入 ${outPath}`);
  process.exit(fail > 0 ? 1 : 0);
}

// console 噪声过滤（已知良性：favicon/404 资源等）。
function consoleErrorsSafe(errors) {
  return errors.filter((t) => !/favicon|net::ERR_CONNECTION_REFUSED.*\.ico/i.test(t));
}

main().catch((e) => {
  console.error(e);
  process.exit(2);
});