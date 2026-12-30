// v101-responsive.mjs — v1.0.1 响应式回归（8 档分辨率 × 浅/深主题 × 4 页面）。
//
// 检查项（每个组合）：
//   1. 无横向溢出：documentElement.scrollWidth ≤ innerWidth；
//   2. 底栏不挡内容（移动档）：内容滚动到底后，最底部内容元素不得伸入
//      nav.mobnav（.content 的 padding-bottom 设计保证这一点）；
//   3. 页面真实渲染（main.content 存在且有子元素）。
// 产物：shots/v1.0.1-responsive/ 下每组合一张截图 + report.json。
//
// 前置：responsive-server 已运行（默认 http://127.0.0.1:9299，可用
// TM_RESPONSIVE_BASE 覆盖）。退出码 0 = 全部通过，1 = 有失败。
import { createRequire } from 'node:module';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(__dirname, '..');
const require = createRequire(path.join(ROOT, 'frontend', 'package.json'));
const { chromium } = require('playwright');

const BASE = process.env.TM_RESPONSIVE_BASE || 'http://127.0.0.1:9299';
const OUT = path.join(ROOT, 'shots', 'v1.0.1-responsive');
const VPS = [
  [320, 568], [360, 800], [390, 844], [430, 932],
  [768, 1024], [1366, 768], [1440, 900], [1920, 1080],
];
const PAGES = ['overview', 'usage', 'system', 'settings'];
const THEMES = ['light', 'dark'];

fs.mkdirSync(OUT, { recursive: true });

// 页面内探针：溢出 / 底栏遮挡 / 渲染状态。
function probePage() {
  const doc = document.documentElement;
  const overflowX = doc.scrollWidth - window.innerWidth;
  const nav = document.querySelector('nav.mobnav');
  const navRect = nav && nav.getClientRects().length ? nav.getBoundingClientRect() : null;
  const main = document.querySelector('main.content');

  // 找到实际滚动容器并滚到底（验证底栏下方内容可达）。
  // 本页布局无独立滚动容器（overflow 均 visible），滚动发生在窗口层；
  // 兜底 main.content 自身可滚的情形。
  if (main && main.scrollHeight > main.clientHeight + 4) {
    main.scrollTop = main.scrollHeight;
  } else if (doc.scrollHeight > window.innerHeight + 4) {
    window.scrollTo(0, doc.scrollHeight);
  }

  let lastBottom = 0;
  let lastTag = '';
  if (main) {
    for (const el of main.querySelectorAll('*')) {
      const r = el.getBoundingClientRect();
      if (r.height > 4 && r.bottom > lastBottom) {
        lastBottom = r.bottom;
        lastTag = el.tagName + '.' + String(el.className || '').slice(0, 30);
      }
    }
  }

  return {
    overflowX,
    navPresent: !!navRect,
    navTop: navRect ? Math.round(navRect.top) : null,
    lastContentBottom: Math.round(lastBottom),
    lastTag,
    navCovered: navRect ? lastBottom > navRect.top + 2 : false,
    rendered: !!main && main.children.length > 0,
    scrollHeight: doc.scrollHeight,
    innerHeight: window.innerHeight,
  };
}

const results = [];
let failures = 0;

const browser = await chromium.launch();
try {
  const context = await browser.newContext({ deviceScaleFactor: 1 });
  const page = await context.newPage();

  for (const theme of THEMES) {
    for (const [w, h] of VPS) {
      await page.setViewportSize({ width: w, height: h });
      for (const pg of PAGES) {
        // SSE 长连接使 networkidle 永不触发 → 用 load + 固定稳定等待。
        await page.goto(`${BASE}/${pg}`, { waitUntil: 'load', timeout: 20000 });
        await page.waitForSelector('main.content', { timeout: 10000 });
        await page.evaluate((t) => { document.documentElement.dataset.theme = t; }, theme);
        await page.waitForTimeout(1200); // 图表渲染 + SSE 快照落地

        const probe = await page.evaluate(probePage);
        const shotName = `${w}x${h}-${pg}-${theme}.png`;
        await page.screenshot({ path: path.join(OUT, shotName), fullPage: false });

        const pass = probe.rendered && probe.overflowX <= 0 && !probe.navCovered;
        if (!pass) failures++;
        results.push({ vp: `${w}x${h}`, page: pg, theme, pass, shot: shotName, ...probe });
        console.log(`${pass ? 'PASS' : 'FAIL'} ${w}x${h} ${pg} ${theme} ` +
          `overflowX=${probe.overflowX} navCovered=${probe.navCovered} rendered=${probe.rendered}`);
      }
    }
  }
} finally {
  await browser.close();
}

fs.writeFileSync(path.join(OUT, 'report.json'), JSON.stringify({ base: BASE, total: results.length, failures, results }, null, 1));
console.log(`\n总计 ${results.length} 组合，失败 ${failures}。报告: ${path.join(OUT, 'report.json')}`);
process.exit(failures === 0 ? 0 : 1);