// E2E Phase 5 — part 3 (rev2): 系统(system)全交互。Agent F。
// rev2 修正(基于 m01009 实测 dump):
//   - API 嵌套在 body.system 下(gpus/cpu/mem/collected_at/status),cpu 使用率字段=cpu.percent,mem=mem.percent
//   - innerText 标签与值以换行分隔(「UUID\nGPU-…」「核心数\n48」),正则必须用 \s* 不能用字面空格
//   - rescan 错误检测先剔除提示文案「不代表数据错误」
const fs = await import('node:fs');
const path = await import('node:path');
const API = 'http://127.0.0.1:9192';
const outDir = 'C:\\Users\\mixiaobu\\Desktop\\ai\\LlamaMonitor\\TokenMonitor\\docs\\evidence\\e2e';
fs.mkdirSync(outDir, { recursive: true });
const sleep = ms => new Promise(r => setTimeout(r, ms));
const results = { part: 3, rev: 2, started_at: new Date().toISOString(), checks: [], notes: [] };
const check = (name, pass, detail) => { results.checks.push({ name, pass, detail }); return pass; };

await page.goto(API + '/system', { waitUntil: 'domcontentloaded' });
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
const clickBtn = l => page.evaluate(x => {
  const b = [...document.querySelectorAll('button')].find(y => y.textContent.trim() === x || y.textContent.trim().startsWith(x));
  if (b) { b.click(); return true; } return false;
}, l);
const segActive = label => page.evaluate(x => {
  const b = [...document.querySelectorAll('button.seg-item')].find(y => y.textContent.trim() === x || y.textContent.trim().startsWith(x));
  return b ? b.className.includes('active') : null;
}, label);
const gpuBtnsVisible = () => page.evaluate(() => [...document.querySelectorAll('button.seg-item')].some(b => /GPU [01]/.test(b.textContent) && b.className.includes('seg-item') && !/利用率|容量|温度/.test(b.textContent)));

// ---------- 1. renders + sampling info ----------
const s1 = await page.evaluate(() => {
  const t = document.body.innerText;
  return {
    h1: document.querySelector('h1')?.textContent.trim(),
    hint: t.includes('硬件信息为尽力而为采集') && t.includes('不代表数据错误'),
    lastSample: /最近采样 [\d:]+/.test(t),
    interval: t.match(/间隔 \d+ms/)?.[0] || null,
    sampled: t.match(/已采样 (\d+) 次/)?.[1] || null,
    rescan: !!([...document.querySelectorAll('button')].find(b => b.textContent.trim() === '重新检测')),
  };
});
check('system.renders', s1.h1 === '系统' && s1.hint && s1.lastSample && !!s1.interval && !!s1.sampled && s1.rescan, s1);

// ---------- 2. dual GPU cards ----------
const gpus = await page.evaluate(() => {
  const t = document.body.innerText;
  const uuids = [...new Set(t.match(/GPU-[0-9a-fA-F-]{36}/g) || [])];
  const pcis = t.match(/PCI 总线\s*\n?\s*[0-9A-Fa-f:.]{12,}/g) || [];
  return {
    gpu0: /GPU 0[\s\S]{0,60}Tesla V100-PCIE-32GB/.test(t) && t.includes('TCC'),
    gpu1: /GPU 1[\s\S]{0,60}NVIDIA T400 4GB/.test(t) && t.includes('WDDM'),
    uuids, pciCount: pcis.length,
    fields: ['利用率', '显存容量', '核心温度', '核心频率', '显存频率', '带宽活动', '显存空闲'].filter(f => t.includes(f)),
    gapNote: t.includes('缺口(传感器不可得/采集中断)以断线呈现'),
  };
});
check('system.dual_gpu_cards', gpus.gpu0 && gpus.gpu1 && gpus.uuids.length === 2 && gpus.pciCount >= 2, gpus);
check('system.gpu_metric_fields', gpus.fields.length === 7 && gpus.gapNote, gpus.fields);

// ---------- 3. unsupported sensors (graceful —) ----------
const unsup = await page.evaluate(() => {
  const t = document.body.innerText.replace(/\s+/g, ' ');
  const g0 = t.split('GPU 1')[0];
  const g1 = t.split('GPU 1')[1] || '';
  return {
    fanDashTcc: /风扇 — TCC 模式无风扇传感器/.test(g0),
    powerDashNoSensor: /功率 — 无功率传感器/.test(g1),
  };
});
check('system.unsupported_fan_tcc', unsup.fanDashTcc, unsup);
check('system.unsupported_power_t400', unsup.powerDashNoSensor, unsup);

// ---------- 4. CPU + mem sections (label-before-value layout) ----------
const cm = await page.evaluate(() => {
  const t = document.body.innerText;
  return {
    cpuName: t.match(/Intel\(R\) Xeon[\s\S]{0,40}CPU @ [\d.]+GHz/)?.[0]?.replace(/\s+/g, ' ') || null,
    sockets: t.match(/处理器\s*\n?\s*(\d+)/)?.[1] || null,
    cores: t.match(/核心数\s*\n?\s*(\d+)/)?.[1] || null,
    threads: t.match(/线程数\s*\n?\s*(\d+)/)?.[1] || null,
    cpuUse: t.match(/线程数\s*\n?\s*\d+\s*\n?\s*使用率\s*\n?\s*(\d+)%/)?.[1] || null,
    memTotal: t.match(/总量\s*\n?\s*([\d.]+ GiB)/)?.[1] || null,
    memUsed: t.match(/已用\s*\n?\s*([\d.]+ GiB)/)?.[1] || null,
    memAvail: t.match(/可用\s*\n?\s*([\d.]+ GiB)/)?.[1] || null,
    memUse: t.match(/可用\s*\n?\s*[\d.]+ GiB\s*\n?\s*使用率\s*\n?\s*(\d+)%/)?.[1] || null,
  };
});
check('system.cpu_section', !!cm.cpuName && Number(cm.cores) > 0 && Number(cm.threads) >= Number(cm.cores) && Number(cm.sockets) >= 1 && !!cm.cpuUse, cm);
check('system.mem_section', !!cm.memTotal && !!cm.memUsed && !!cm.memAvail && !!cm.memUse, cm);

// ---------- 5. live sampling ----------
const n1 = await page.evaluate(() => document.body.innerText.match(/已采样 (\d+) 次/)?.[1]);
await sleep(4500);
const n2 = await page.evaluate(() => document.body.innerText.match(/已采样 (\d+) 次/)?.[1]);
check('system.sample_counter_live', Number(n2) > Number(n1), { n1, n2 });

// ---------- 6. 重新检测 ----------
const clicked = await clickBtn('重新检测');
await sleep(2500);
const rescanTxt = (await bodyTxt()).replace('不可得项以 — 显示,不代表数据错误', '');
const n3 = await page.evaluate(() => document.body.innerText.match(/已采样 (\d+) 次/)?.[1]);
check('system.rescan_no_error_and_continues', clicked && Number(n3) > Number(n2) && !/(错误|失败|Error|error)/.test(rescanTxt), { clicked, n2, n3 });

// ---------- 7. metric switching (active class + GPU-btn visibility coupling) ----------
const metricSeq = [];
for (const m of ['显存容量', 'GPU 温度', 'CPU', '内存', 'GPU 利用率']) {
  const c = await clickBtn(m);
  await sleep(900);
  const active = await segActive(m);
  const gvis = await gpuBtnsVisible();
  metricSeq.push({ m, clicked: c, active, gpuBtns: gvis });
}
check('system.metric_switch_active', metricSeq.every(x => x.clicked && x.active === true), metricSeq);
check('system.gpu_btns_coupled_to_gpu_metric', metricSeq[2].gpuBtns === false && metricSeq[3].gpuBtns === false && metricSeq[4].gpuBtns === true && metricSeq[0].gpuBtns === true && metricSeq[1].gpuBtns === true, metricSeq.map(x => x.m + ':' + x.gpuBtns));
await cap('10-system-cpu-metric.png');
await clickBtn('GPU 利用率');
await sleep(900);

// ---------- 8. GPU selection ----------
const gpuSel = await page.evaluate(async () => {
  const btns = [...document.querySelectorAll('button.seg-item')].filter(b => /GPU [01]/.test(b.textContent) && !/利用率|容量|温度/.test(b.textContent));
  if (btns.length !== 2) return { err: 'gpu btns missing', n: btns.length };
  const b1 = btns.find(b => /GPU 1/.test(b.textContent));
  b1.click();
  await new Promise(r => setTimeout(r, 1200));
  const a1 = b1.className.includes('active');
  const b0 = btns.find(b => /GPU 0/.test(b.textContent));
  const a0After = b0.className.includes('active');
  b0.click();
  await new Promise(r => setTimeout(r, 1200));
  const a0 = b0.className.includes('active');
  return { a1, a0After, a0 };
});
check('system.gpu_selection_switch', gpuSel.a1 === true && gpuSel.a0After === false && gpuSel.a0 === true, gpuSel);

// ---------- 9. time range ----------
const tr = [];
for (const t of ['5 分钟', '1 小时', '15 分钟']) {
  const c = await clickBtn(t);
  await sleep(900);
  tr.push({ t, clicked: c, active: await segActive(t) });
}
check('system.timerange_switch', tr.every(x => x.clicked && x.active === true), tr);

// ---------- 10. section tabs (GPU/CPU/内存) behavior ----------
const tabTest = await page.evaluate(async () => {
  const tabs = [...document.querySelectorAll('button.seg-item')].filter(b => ['GPU', 'CPU', '内存'].includes(b.textContent.trim()));
  const y0 = window.scrollY;
  tabs.find(b => b.textContent.trim() === 'CPU')?.click();
  await new Promise(r => setTimeout(r, 900));
  const y1 = window.scrollY;
  const cpuSec = [...document.querySelectorAll('*')].find(e => e.children.length === 0 && e.textContent.trim() === 'CPU' && !e.className.includes('seg'));
  const inView = cpuSec ? cpuSec.getBoundingClientRect().top < window.innerHeight : null;
  return { tabCount: tabs.length, scrolled: y1 !== y0, y0, y1, cpuInView: inView };
});
results.notes.push({ note: 'system.section_tab_behavior', detail: tabTest });
check('system.section_tabs_present', tabTest.tabCount >= 1, tabTest);

// ---------- 11. API cross-check (body.system.* shape) ----------
const apiSys = await page.evaluate(async () => { const r = await fetch('/api/v1/system'); return { status: r.status, body: await r.json() }; });
const sys = apiSys.body.system || {};
const uiCpuUse = Number((await bodyTxt()).match(/线程数\s*\d+\s*使用率\s*(\d+)%/)?.[1]);
const apiCpuUse = sys.cpu?.percent ?? null;
const apiMemTotalGiB = sys.mem ? (sys.mem.total_mb / 1024) : null;
check('system.api_crosscheck',
  apiSys.status === 200 && sys.status?.nvml_available === true && (sys.gpus || []).length === 2 &&
  sys.cpu?.cores > 0 && sys.mem?.total_mb > 0 &&
  uiCpuUse != null && apiCpuUse != null && Math.abs(uiCpuUse - apiCpuUse) <= 15,
  { status: apiSys.status, nvml: sys.status?.nvml_available, gpus: (sys.gpus || []).length, uiCpuUse, apiCpuUse, apiMemTotalGiB });

// ---------- 12. no page errors ----------
const errs = await page.evaluate(() => window.__errs || []);
check('system.no_page_errors', errs.length === 0, errs);
await cap('11-system-gpu.png');

results.ended_at = new Date().toISOString();
results.passed = results.checks.filter(c => c.pass).length;
results.failed = results.checks.length - results.passed;
fs.writeFileSync(path.join(outDir, 'part3-system.json'), JSON.stringify(results, null, 1));
console.log(JSON.stringify({ passed: results.passed, failed: results.failed, failures: results.checks.filter(c => !c.pass) }));