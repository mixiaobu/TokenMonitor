// Phase 4 响应式回归截图脚本(FREEZE §20;Agent F)
// v1.0.3 扩展:页面集 overview/system → 全四页(+usage/settings,72 张批量图)。
// 运行方式:经 ego-browser 的 bcdp_script 执行(提供 page / cdp 全局;node:fs、node:path 动态导入)。
// 产物:shots/phase4-responsive/NN-{W}x{H}-{page}-{theme}.png ×72 + S1/S2/S3 场景图 + manifest.json
// 结果判读见 docs/PHASE4-RESPONSIVE.md。
// 注意:① 用 pushState+popstate 切页(Page.navigate 在 Wails 页上曾致 ego-browser 子进程崩溃);
//       ② 开头隐藏 DSH 工具角标保证截图清洁;③ mobile 标志仅 w<768(与 App.vue isMobile 断点一致)。
const fs = await import('node:fs');
const path = await import('node:path');
const outDir = path.resolve(process.cwd(), 'shots', 'phase4-responsive');
const sleep = ms => new Promise(r => setTimeout(r, ms));
const hidOverlay = await page.evaluate(() => {
  const o = document.getElementById('ego-agent-cursor-overlay');
  if (o) { o.style.display = 'none'; return true; }
  return false;
});
const VPS = [[360,800],[390,844],[414,896],[768,1024],[1024,768],[1280,800],[1440,900],[1920,1080],[2560,1440]];
const manifest = [];
let idx = 0;
const goPage = async pg => {
  await page.evaluate(p => { history.pushState({}, '', '/' + p); window.dispatchEvent(new PopStateEvent('popstate', { state: {} })); }, pg);
  await sleep(1500);
};
const cap = async name => {
  const s = await cdp('Page.captureScreenshot', { format: 'png' });
  fs.writeFileSync(path.join(outDir, name), Buffer.from(s.data, 'base64'));
  return s.data.length;
};
for (const theme of ['light', 'dark']) {
  await page.evaluate(t => { document.documentElement.dataset.theme = t; }, theme);
  await sleep(700);
  for (const [w, h] of VPS) {
    await cdp('Emulation.setDeviceMetricsOverride', { width: w, height: h, deviceScaleFactor: 1, mobile: w < 768 });
    await sleep(450);
    // v1.0.3：覆盖全部四页（用量页 C 精简合并、设置页 D/E 重构后同样受响应式约束）。
    for (const pg of ['overview', 'usage', 'system', 'settings']) {
      idx++;
      await goPage(pg);
      const probe = await page.evaluate(() => ({
        url: location.pathname,
        mobnav: !!document.querySelector('nav.mobnav'),
        topnav: !!document.querySelector('header.topnav'),
        overflowX: document.documentElement.scrollWidth - window.innerWidth,
        title: document.title,
      }));
      const bytes = await cap(`${String(idx).padStart(2, '0')}-${w}x${h}-${pg}-${theme}.png`);
      manifest.push({ i: idx, vp: `${w}x${h}`, page: pg, theme, ...probe, bytes });
    }
  }
}
// 场景:S1 手机横屏 844×390(≥768 宽 → 桌面 topnav,按设计)
// v1.0.3 探针同步:S2 时间窗标签为紧凑记法「5m/15m/1h」(trend-utils.ts);
// S3 GPU 名称元素为 .gpu-title(GpuSection.vue,clip+title 截断)。
// 注意:S3 需要 GPU 数据——dom-server 用 -live-engine 模式(假引擎 /metrics
// hardware 段提供 GPU;dom 模式 GPUs 为空数组,探针落空)。
await page.evaluate(() => { document.documentElement.dataset.theme = 'light'; });
await cdp('Emulation.setDeviceMetricsOverride', { width: 844, height: 390, deviceScaleFactor: 1, mobile: true });
await sleep(400);
const s1 = [];
for (const pg of ['overview', 'system']) {
  await goPage(pg);
  const p = await page.evaluate(() => ({ overflowX: document.documentElement.scrollWidth - window.innerWidth, mobnav: !!document.querySelector('nav.mobnav'), topnav: !!document.querySelector('header.topnav') }));
  await cap(`S1-844x390-${pg}-landscape-light.png`);
  s1.push({ pg, ...p });
}
// 场景:S2 时间窗切换 15m → 1h(1440×900)
await cdp('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false });
await goPage('system');
await cap('S2-1440x900-system-15m-before.png');
const clicked = await page.evaluate(() => {
  const b = [...document.querySelectorAll('button')].find(x => x.textContent.trim() === '1h');
  if (b) { b.click(); return true; }
  return false;
});
await sleep(1500);
await cap('S2-1440x900-system-1h-after.png');
// 场景:S3b 超长 GPU 名称注入 .gpu-name(冻结 §20:超长名称)
await cdp('Emulation.setDeviceMetricsOverride', { width: 390, height: 844, deviceScaleFactor: 1, mobile: true });
await goPage('system');
const longName = 'Tesla V100-PCIE-32GB-ULTRA-SUPER-CALIFRAGILISTIC-EXPIALIDOCIOUS-EDITION-9999-KNIGHT-SQUARED-REVENGE-OF-THE-SITHEXTENDED-LONGNAME-TEST';
const probe = await page.evaluate(ln => {
  const el = document.querySelector('.gpu-title');
  if (!el) return { found: false };
  const cs = getComputedStyle(el);
  const info = { found: true, overflow: cs.overflow, textOverflow: cs.textOverflow, whiteSpace: cs.whiteSpace, titleAttr: (el.title || '').slice(0, 40) };
  el.textContent = ln;
  return info;
}, longName);
await sleep(400);
const overflowS3 = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
await cap('S3b-390x844-system-gpuname-long-light.png');
await cdp('Emulation.clearDeviceMetricsOverride');
fs.writeFileSync(path.join(outDir, 'manifest.json'), JSON.stringify({ hidOverlay, batch: manifest, s1, s2_windowClicked: clicked, s3: { probe, overflowX: overflowS3 } }, null, 1));
const bad = manifest.filter(m => m.overflowX > 0);
console.log(JSON.stringify({ hidOverlay, total: manifest.length, overflow: bad.map(m => `${m.vp}/${m.page}/${m.theme}: +${m.overflowX}`), s1, s2: clicked, s3: { probe, overflowS3 } }));