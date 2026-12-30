// Phase 6 布局检测(Agent E · 独立验收)
// 运行方式:经 ego-browser 的 bcdp_script 执行(提供 page / cdp 全局;node:fs 动态导入)。
//   先 bcdp_navigate(space:'p6e', url:'http://127.0.0.1:9191'),再把本文件内容作为 script 传给 bcdp_script。
// 覆盖:视口 320/360/390/414/768/1024/1440/1920 × 页面 overview/usage/system/settings × 主题 light(基线)。
// 检测项:① 横向溢出(文档级+元素级) ② 文字遮挡(mobtop 遮挡+elementFromPoint 候选) ③ 文本/数字截断(ellipsis)
//   ④ 图表(canvas 适配+SVG 轴标签重叠;canvas 轴标签需截图目检) ⑤ 表格超屏 ⑥ 移动导航遮挡
//   ⑦ 触控目标 <44px ⑧ 字号 <12px
// 产物:shots/v1.0.0/layout-baseline/NN-WxH-page.png ×32 + docs/evidence/layout/phase6-layout-baseline.json
// 经验(沿袭 scripts/responsive-regression.js):用 pushState+popstate 切页(Page.navigate 曾致子进程崩溃);
//   截图前隐藏 DSH 工具角标;mobile 标志仅 w<768(与 useMobile.ts/App.vue 断点一致)。
const fs = await import('node:fs');
const path = await import('node:path');
const sleep = ms => new Promise(r => setTimeout(r, ms));
// bcdp_script 的 process.cwd() 可能是 DSH profile 目录而非项目根——用 frontend/ 存在与否探测,
// 探测失败回退到已知项目绝对路径(项目迁移时改这里)。
const ROOT = fs.existsSync(path.resolve(process.cwd(), 'frontend'))
  ? process.cwd()
  : 'C:/Users/mixiaobu/Desktop/ai/LlamaMonitor/TokenMonitor';
const outShots = path.resolve(ROOT, 'shots', 'v1.0.0', 'layout-baseline');
const outJson = path.resolve(ROOT, 'docs', 'evidence', 'layout', 'phase6-layout-baseline.json');
fs.mkdirSync(outShots, { recursive: true });
fs.mkdirSync(path.dirname(outJson), { recursive: true });

// 确定性:强制 light 主题(页面同源 fetch,改的是应用设置存储)
const themePut = await page.evaluate(() => fetch('/api/v1/settings', {
  method: 'PUT', headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify({ appearance: { theme: 'light' } }),
}).then(r => r.status).catch(e => String(e)));

const VPS = [[320, 568], [360, 800], [390, 844], [414, 896], [768, 1024], [1024, 768], [1440, 900], [1920, 1080]];
const PAGES = ['overview', 'usage', 'system', 'settings'];

const goPage = async pg => {
  await page.evaluate(p => { history.pushState({}, '', '/' + p); window.dispatchEvent(new PopStateEvent('popstate', { state: {} })); }, pg);
  await sleep(1800); // 等数据加载+图表渲染
};

// 页面内探针(全部检测项)
const PROBE = () => {
  try {
    const issues = [];
    const add = (type, detail) => issues.push({ type, detail });
    const vw = window.innerWidth, vh = window.innerHeight;
    const vis = el => { const r = el.getBoundingClientRect(); const cs = getComputedStyle(el); return r.width > 0 && r.height > 0 && cs.display !== 'none' && cs.visibility !== 'hidden'; };
    const sel = el => { if (!el) return '?'; let s = el.tagName.toLowerCase(); if (el.id) s += '#' + el.id; if (el.className && typeof el.className === 'string' && el.className.trim()) s += '.' + el.className.trim().split(/\s+/).slice(0, 2).join('.'); return s; };
    const inScroller = el => { let n = el.parentElement; while (n && n !== document.body) { const o = getComputedStyle(n).overflowX; if (o === 'auto' || o === 'scroll') return true; n = n.parentElement; } return false; };

    // ① 横向溢出
    const docOverflow = document.documentElement.scrollWidth - document.documentElement.clientWidth;
    if (docOverflow > 1) add('overflow-x', `document scrollWidth 超视口 +${docOverflow}px`);
    const offenders = [];
    for (const el of document.querySelectorAll('body *')) {
      if (!vis(el)) continue;
      const r = el.getBoundingClientRect();
      if ((r.right > vw + 1 || r.left < -1) && !inScroller(el)) {
        offenders.push(`${sel(el)} right=${Math.round(r.right)} left=${Math.round(r.left)}`);
        if (offenders.length >= 5) break;
      }
    }
    if (offenders.length) add('overflow-elements', offenders.join('; '));

    // ② 文字遮挡
    // 2a. 移动顶栏遮挡主内容首块
    const mobtop = document.querySelector('header.mobtop');
    if (mobtop) {
      const t = mobtop.getBoundingClientRect();
      const first = document.querySelector('main.content > *');
      if (first) { const fr = first.getBoundingClientRect(); if (fr.top < t.bottom - 1) add('nav-occlusion', `主内容首块被 mobtop 遮挡: content.top=${Math.round(fr.top)} < mobtop.bottom=${Math.round(t.bottom)}`); }
    }
    // 2b. 叶子文本元素中心被更高层元素覆盖(elementFromPoint 启发式,候选需人工复核)
    const occl = [];
    for (const el of document.querySelectorAll('body *')) {
      if (occl.length >= 5) break;
      if (!vis(el)) continue;
      const hasText = [...el.childNodes].some(n => n.nodeType === 3 && n.textContent.trim());
      if (!hasText) continue;
      const r = el.getBoundingClientRect();
      const cx = r.left + r.width / 2, cy = r.top + r.height / 2;
      if (cx < 0 || cy < 0 || cx > vw || cy > vh) continue; // 视口外(可滚动到达)不算
      if (inScroller(el)) continue; // 滚动容器内滚走属正常
      const top = document.elementFromPoint(cx, cy);
      if (top && top !== el && !el.contains(top) && !top.contains(el)) {
        const cs = getComputedStyle(top);
        if (cs.position === 'fixed' || cs.position === 'absolute' || cs.position === 'sticky' || cs.zIndex !== 'auto') {
          occl.push(`"${el.textContent.trim().slice(0, 16)}" 被 ${sel(top)}(${cs.position}/z${cs.zIndex}) 覆盖`);
        }
      }
    }
    if (occl.length) add('text-occlusion', occl.join('; '));

    // ③ 文本/数字截断(ellipsis 且内容溢出)
    const trunc = [];
    for (const el of document.querySelectorAll('body *')) {
      if (!vis(el)) continue;
      const cs = getComputedStyle(el);
      if (cs.textOverflow === 'ellipsis' && el.scrollWidth > el.clientWidth + 1) {
        const txt = (el.textContent || '').trim();
        trunc.push(`${sel(el)} "${txt.slice(0, 24)}" title=${el.title ? '有' : '无'}`);
        if (trunc.length >= 8) break;
      }
    }
    if (trunc.length) add('truncated', `${trunc.length}+ 处: ` + trunc.join('; '));

    // ④ 图表
    const charts = [...document.querySelectorAll('canvas')].filter(vis).map(c => {
      const r = c.getBoundingClientRect();
      return { w: Math.round(r.width), h: Math.round(r.height), fitsVp: r.right <= vw + 1 && r.left >= -1 };
    });
    charts.forEach((c, i) => { if (!c.fitsVp) add('chart-overflow', `canvas#${i} ${c.w}×${c.h} 超出视口`); });
    const svgOverlaps = [];
    for (const svg of document.querySelectorAll('svg')) {
      const texts = [...svg.querySelectorAll('text')].filter(vis);
      for (let i = 0; i < texts.length; i++) for (let j = i + 1; j < texts.length; j++) {
        const a = texts[i].getBoundingClientRect(), b = texts[j].getBoundingClientRect();
        if (a.left < b.right - 1 && b.left < a.right - 1 && a.top < b.bottom - 1 && b.top < a.bottom - 1) {
          svgOverlaps.push(`"${(texts[i].textContent || '').slice(0, 12)}"×"${(texts[j].textContent || '').slice(0, 12)}"`);
          if (svgOverlaps.length >= 5) break;
        }
      }
    }
    if (svgOverlaps.length) add('svg-label-overlap', svgOverlaps.join('; '));
    const chartInfo = charts.length ? `canvas×${charts.length}(轴标签为 canvas 渲染,重叠与否见截图目检)` : '无 canvas 图表';

    // ⑤ 表格
    const tableInfo = [...document.querySelectorAll('table')].filter(vis).map(t => {
      const r = t.getBoundingClientRect();
      let n = t.parentElement, scrollable = false;
      while (n && n !== document.body) { const o = getComputedStyle(n).overflowX; if (o === 'auto' || o === 'scroll') { scrollable = true; break; } n = n.parentElement; }
      return { w: Math.round(r.width), overflowsVp: r.width > vw + 1, scrollable };
    });
    tableInfo.forEach((t, i) => { if (t.overflowsVp && !t.scrollable) add('table-overflow', `table#${i} 宽 ${t.w}px 超视口 ${vw}px 且无横向滚动容器`); });

    // ⑥ 移动导航
    const mobnav = document.querySelector('nav.mobnav');
    let navInfo = null;
    if (mobnav) {
      const r = mobnav.getBoundingClientRect();
      const content = document.querySelector('main.content');
      const cs = content ? getComputedStyle(content) : null;
      navInfo = { navH: Math.round(r.height), navInsideVp: r.bottom <= vh + 1 && r.top >= -1, contentPadBottom: cs ? cs.paddingBottom : '?' };
      if (!navInfo.navInsideVp) add('mobnav-outside', `mobnav 超出视口: top=${Math.round(r.top)} bottom=${Math.round(r.bottom)} vh=${vh}`);
      const navItems = [...mobnav.querySelectorAll('a,button')].filter(vis);
      const tinyNav = navItems.filter(x => { const rr = x.getBoundingClientRect(); return rr.width < 44 || rr.height < 44; });
      if (tinyNav.length) add('mobnav-targets', `${tinyNav.length}/${navItems.length} 个导航目标 <44px`);
    }

    // ⑦ 触控目标 <44px
    const small = [];
    for (const el of document.querySelectorAll('a,button,input,select,textarea,[role="button"]')) {
      if (!vis(el)) continue;
      const r = el.getBoundingClientRect();
      if (r.width < 44 || r.height < 44) small.push(`${sel(el)} ${Math.round(r.width)}×${Math.round(r.height)}`);
    }

    // ⑧ 字号 <12px
    const tiny = [];
    for (const el of document.querySelectorAll('body *')) {
      if (!vis(el)) continue;
      const hasText = [...el.childNodes].some(n => n.nodeType === 3 && n.textContent.trim());
      if (!hasText) continue;
      const fz = parseFloat(getComputedStyle(el).fontSize);
      if (fz < 12) tiny.push(`${sel(el)} ${fz}px`);
    }

    // 页面渲染健康
    const main = document.querySelector('main.content');
    const mainTextLen = main ? (main.textContent || '').trim().length : 0;
    if (mainTextLen < 50) add('page-maybe-blank', `main.content 文本长度仅 ${mainTextLen}`);

    return {
      url: location.pathname, theme: document.documentElement.dataset.theme || '?',
      docOverflow, issues, chartInfo, charts, svgOverlapCount: svgOverlaps.length, tableInfo, navInfo,
      smallTargets: small.slice(0, 8), smallTargetCount: small.length,
      tinyFonts: [...new Set(tiny)].slice(0, 8), tinyFontCount: tiny.length,
      mainTextLen,
    };
  } catch (e) { return { probeError: String(e && e.message || e) }; }
};

const results = [];
let idx = 0;
for (const [w, h] of VPS) {
  await cdp('Emulation.setDeviceMetricsOverride', { width: w, height: h, deviceScaleFactor: 1, mobile: w < 768 });
  await sleep(500);
  for (const pg of PAGES) {
    idx++;
    await goPage(pg);
    const p = await page.evaluate(PROBE);
    // 截图前再隐藏一次 DSH 角标(工具 pill 可能重现)
    await page.evaluate(() => { const o = document.getElementById('ego-agent-cursor-overlay'); if (o) o.style.display = 'none'; });
    const s = await cdp('Page.captureScreenshot', { format: 'png' });
    const fname = `${String(idx).padStart(2, '0')}-${w}x${h}-${pg}.png`;
    fs.writeFileSync(path.join(outShots, fname), Buffer.from(s.data, 'base64'));
    results.push({ vp: `${w}x${h}`, page: pg, shot: fname, ...p });
  }
}
await cdp('Emulation.clearDeviceMetricsOverride');

const payload = { run_at: new Date().toISOString(), theme_put_status: themePut, vps: VPS, pages: PAGES, results };
fs.writeFileSync(outJson, JSON.stringify(payload, null, 1));

// 汇总:每视口每页问题计数
const summary = results.map(r => ({
  vp: r.vp, page: r.page,
  issues: r.probeError ? ['PROBE_ERROR: ' + r.probeError] : r.issues.map(i => `${i.type}: ${i.detail}`),
  small: r.smallTargetCount, tiny: r.tinyFontCount,
}));
const issueTotals = {};
for (const r of summary) for (const i of r.issues) { const t = i.split(':')[0]; issueTotals[t] = (issueTotals[t] || 0) + 1; }
console.log(JSON.stringify({ themePut: themePut, total: summary.length, issueTotals, shots: outShots, json: outJson, summary }, null, 1));