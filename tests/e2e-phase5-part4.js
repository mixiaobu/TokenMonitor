// E2E Phase 5 — part 4: 设置(settings)全交互。Agent F。
// 事实基础(m01029/m01032/m01038 实测):
//   - API: GET/PUT /api/v1/settings(PUT 返回 {settings,restart_required,note});POST /api/v1/engine/test {base_url?}→TestResult;GET /api/v1/settings/network?refresh=1
//   - 当前设置(必须原样恢复):engine_interval_ms=1000, hardware=2000, slots=1000, retention=30/366, lan=true, port=9192, bind=0.0.0.0, demo_mode=false, api_key_set=false
//   - 主题=document.documentElement.dataset.theme;复制按钮=.copy-btn(title 复制);3 组间隔 seg(引擎/硬件/槽位,各 0.5/1/2/3/5/10 秒+自定义)
//   - Vue 受控输入:原生 setter + input/change 事件
const fs = await import('node:fs');
const path = await import('node:path');
const API = 'http://127.0.0.1:9192';
const outDir = 'C:\\Users\\mixiaobu\\Desktop\\ai\\LlamaMonitor\\TokenMonitor\\docs\\evidence\\e2e';
fs.mkdirSync(outDir, { recursive: true });
const sleep = ms => new Promise(r => setTimeout(r, ms));
const results = { part: 4, started_at: new Date().toISOString(), checks: [], notes: [] };
const check = (name, pass, detail) => { results.checks.push({ name, pass, detail }); return pass; };
const cap = async name => {
  const s = await cdp('Page.captureScreenshot', { format: 'png' });
  fs.writeFileSync(path.join(outDir, name), Buffer.from(s.data, 'base64'));
};

await page.goto(API + '/settings', { waitUntil: 'domcontentloaded' });
await sleep(2500);
await page.evaluate(() => {
  const o = document.getElementById('ego-agent-cursor-overlay'); if (o) o.style.display = 'none';
  window.__errs = [];
  window.addEventListener('error', e => window.__errs.push(String(e.message)));
  window.addEventListener('unhandledrejection', e => window.__errs.push('rejection:' + String(e.reason)));
});
// helpers (re-injectable — reload wipes window state)
const H_SRC = () => {
  window.__errs = window.__errs || [];
  if (!window.__errsHooked) {
    window.__errsHooked = true;
    window.addEventListener('error', e => window.__errs.push(String(e.message)));
    window.addEventListener('unhandledrejection', e => window.__errs.push('rejection:' + String(e.reason)));
  }
  window.H = {
    setVal(sel, v) {
      const el = document.querySelector(sel); if (!el) return false;
      const proto = el.tagName === 'SELECT' ? HTMLSelectElement.prototype : HTMLInputElement.prototype;
      Object.getOwnPropertyDescriptor(proto, 'value').set.call(el, v);
      el.dispatchEvent(new Event('input', { bubbles: true }));
      el.dispatchEvent(new Event('change', { bubbles: true }));
      return true;
    },
    numInputByLabel(lbl) {
      const lab = [...document.querySelectorAll('*')].find(e => e.children.length === 0 && e.textContent.trim() === lbl);
      if (!lab) return null;
      let n = lab.parentElement;
      for (let i = 0; i < 4 && n; i++) {
        const inp = n.querySelector('input[type=number]');
        if (inp) return inp;
        n = n.parentElement;
      }
      return null;
    },
    setNum(lbl, v) {
      const inp = window.H.numInputByLabel(lbl); if (!inp) return false;
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, String(v));
      inp.dispatchEvent(new Event('input', { bubbles: true }));
      inp.dispatchEvent(new Event('change', { bubbles: true }));
      return true;
    },
    segGroups() {
      // 3 interval groups: chunk buttons with interval labels into groups of 7 in DOM order
      const labels = ['0.5 秒', '1 秒', '2 秒', '3 秒', '5 秒', '10 秒', '自定义'];
      const all = [...document.querySelectorAll('button')].filter(b => labels.includes(b.textContent.trim()));
      const groups = [];
      for (let i = 0; i + 6 < all.length; i += 7) groups.push(all.slice(i, i + 7));
      return groups;
    },
    clickSeg(groupIdx, label) {
      const g = window.H.segGroups()[groupIdx]; if (!g) return false;
      const b = g.find(x => x.textContent.trim() === label); if (!b) return false;
      b.click(); return true;
    },
    segActive(groupIdx, label) {
      const g = window.H.segGroups()[groupIdx]; if (!g) return null;
      const b = g.find(x => x.textContent.trim() === label); return b ? b.className.includes('active') : null;
    },
    bodyT() { return document.body.innerText.replace(/\s+/g, ' '); },
    statusLine() {
      const t = document.body.innerText;
      return (t.match(/所有更改已保存|有未保存的?更改|未保存[^,。\n]*/) || [null])[0];
    },
  };
};
await page.evaluate(H_SRC);

// ---------- 1. renders + isolation ----------
const s1 = await page.evaluate(async () => {
  const r = await fetch('/api/v1/settings'); const j = await r.json();
  return {
    h1: document.querySelector('h1')?.textContent.trim(),
    version: (document.body.innerText.match(/版本\s*0\.1\.0/) || [])[0] || null,
    sections: ['推理引擎', '数据采集', '网络访问', '外观', '关于'].filter(s => document.body.innerText.includes(s)),
    dataDir: (document.body.innerText.match(/数据目录\s*\n?\s*([^\n]+)/) || [])[1] || null,
    apiSettings: j.settings,
  };
});
check('settings.renders', s1.h1 === '设置' && !!s1.version && s1.sections.length === 5, s1);
check('settings.datadir_isolated', !!s1.dataDir && s1.dataDir.includes('e2e-sandbox') && s1.dataDir.includes('appdata-real'), { dataDir: s1.dataDir });

// ---------- 2. dirty-state flow ----------
const statusBefore = await page.evaluate(() => window.H.statusLine());
await page.evaluate(() => window.H.setNum('请求记录保留天数', 45));
await sleep(600);
const statusDirty = await page.evaluate(() => window.H.statusLine());
check('settings.dirty_state_indicator', statusDirty !== statusBefore || /未保存/.test(String(statusDirty)), { statusBefore, statusDirty });

// ---------- 3. retain days validation ----------
await page.evaluate(() => window.H.setNum('请求记录保留天数', 0));
await sleep(700);
const val0 = await page.evaluate(() => {
  const t = window.H.bodyT();
  return { err: (t.match(/[^。\n]*(范围|1–3650|无效|必须)[^。\n]*/) || [])[0]?.slice(0, 80) || null, t: t.slice(0, 0) };
});
await page.evaluate(() => window.H.setNum('请求记录保留天数', 99999));
await sleep(700);
const valBig = await page.evaluate(() => (window.H.bodyT().match(/[^。\n]*(范围|1–3650|无效|最大|必须)[^。\n]*/) || [])[0]?.slice(0, 80) || null);
check('settings.retain_days_validation', !!(val0.err || valBig), { val0: val0.err, valBig });
await page.evaluate(() => window.H.setNum('请求记录保留天数', 30));
await sleep(400);

// ---------- 4. port validation ----------
await page.evaluate(() => window.H.setNum('端口', 80));
await sleep(700);
const portBad = await page.evaluate(() => (window.H.bodyT().match(/[^。\n]*(1024|65535|范围|无效)[^。\n]*/) || [])[0]?.slice(0, 80) || null);
await page.evaluate(() => window.H.setNum('端口', 70000));
await sleep(700);
const portBad2 = await page.evaluate(() => (window.H.bodyT().match(/[^。\n]*(1024|65535|范围|无效)[^。\n]*/) || [])[0]?.slice(0, 80) || null);
check('settings.port_validation', !!(portBad || portBad2), { portBad, portBad2 });
await page.evaluate(() => window.H.setNum('端口', 9192));
await sleep(400);

// ---------- 5. save + persist + reload ----------
const saveClick = await page.evaluate(() => {
  const b = [...document.querySelectorAll('button')].find(x => x.textContent.trim() === '保存');
  if (b) { b.click(); return true; } return false;
});
await sleep(1200);
const afterSave = await page.evaluate(async () => {
  const j = await (await fetch('/api/v1/settings')).json();
  return { status: window.H.statusLine(), retention: j.settings.collection.request_retention_days, port: j.settings.network.port };
});
check('settings.save_and_persist', saveClick && afterSave.retention === 30 && afterSave.port === 9192 && /已保存/.test(String(afterSave.status)), { saveClick, afterSave });
// reload page → values survive
await page.reload({ waitUntil: 'domcontentloaded' });
await sleep(2000);
await page.evaluate(H_SRC);
const afterReload = await page.evaluate(() => ({
  retention: document.querySelector('input[type=number]')?.value,
  portTxt: window.H.bodyT().includes('9192'),
}));
check('settings.config_reload_persistence', afterReload.portTxt, afterReload);

// ---------- 6. engine interval change (3s) + restore ----------
const ivSet = await page.evaluate(() => window.H.clickSeg(0, '3 秒'));
await sleep(500);
const ivActive = await page.evaluate(() => window.H.segActive(0, '3 秒'));
const ivSave = await page.evaluate(() => { [...document.querySelectorAll('button')].find(x => x.textContent.trim() === '保存')?.click(); return true; });
await sleep(1200);
const ivApi = await page.evaluate(async () => (await (await fetch('/api/v1/settings')).json()).settings.collection.engine_interval_ms);
check('settings.engine_interval_change', ivSet && ivActive === true && ivApi === 3000, { ivSet, ivActive, ivApi });
await page.evaluate(() => window.H.clickSeg(0, '1 秒'));
await sleep(400);
await page.evaluate(() => { [...document.querySelectorAll('button')].find(x => x.textContent.trim() === '保存')?.click(); });
await sleep(1000);
const ivRestore = await page.evaluate(async () => (await (await fetch('/api/v1/settings')).json()).settings.collection.engine_interval_ms);
check('settings.engine_interval_restore', ivRestore === 1000, { ivRestore });

// ---------- 7. 测试连接: success / bad url / invalid ----------
const testRes = async () => {
  await page.evaluate(() => { [...document.querySelectorAll('button')].find(x => x.textContent.trim() === '测试连接')?.click(); });
  await sleep(2500);
  return page.evaluate(() => {
    const t = window.H.bodyT();
    return (t.match(/[^。\n]*(成功|在线|失败|不可达|错误|超时|异常)[^。\n]*/g) || []).slice(0, 4).join(' | ').slice(0, 300);
  });
};
const tcOk = await testRes();
check('settings.test_connection_success', /成功|在线|正常/.test(tcOk) && !/失败|不可达/.test(tcOk), { tcOk });
// bad url (port 9099 — nothing listening)
await page.evaluate(() => {
  const inp = [...document.querySelectorAll('input[type=text]')].find(i => (i.value || '').includes('9091'));
  if (inp) { Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, 'http://127.0.0.1:9099'); inp.dispatchEvent(new Event('input', { bubbles: true })); }
});
await sleep(400);
const tcBad = await testRes();
check('settings.test_connection_bad_url_graceful', /失败|不可达|错误|拒绝|超时/.test(tcBad), { tcBad });
// invalid url string
await page.evaluate(() => {
  const inp = [...document.querySelectorAll('input[type=text]')].find(i => i.placeholder && i.placeholder.includes('9091'));
  if (inp) { Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, 'not-a-url'); inp.dispatchEvent(new Event('input', { bubbles: true })); }
});
await sleep(400);
const tcInvalid = await testRes();
results.notes.push({ note: 'settings.test_connection_invalid_input', detail: tcInvalid });
check('settings.test_connection_invalid_graceful', tcInvalid.length > 0, { tcInvalid });
// restore url + retest
await page.evaluate(() => {
  const inp = [...document.querySelectorAll('input[type=text]')].find(i => i.placeholder && i.placeholder.includes('9091'));
  if (inp) { Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, 'http://127.0.0.1:9091'); inp.dispatchEvent(new Event('input', { bubbles: true })); }
});
await sleep(400);
const tcOk2 = await testRes();
check('settings.test_connection_restore', /成功|在线|正常/.test(tcOk2), { tcOk2 });
await cap('12-settings-test-conn.png');

// ---------- 8. API key set/clear ----------
const keySet = await page.evaluate(() => {
  const inp = document.querySelector('input[type=password]'); if (!inp) return false;
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, 'e2e-test-key-123');
  inp.dispatchEvent(new Event('input', { bubbles: true }));
  return true;
});
await sleep(400);
await page.evaluate(() => { [...document.querySelectorAll('button')].find(x => x.textContent.trim() === '保存')?.click(); });
await sleep(1200);
const keyApi = await page.evaluate(async () => (await (await fetch('/api/v1/settings')).json()).settings.engine);
check('settings.api_key_set', keySet && keyApi.api_key_set === true, { keySet, masked: keyApi.api_key_masked, set: keyApi.api_key_set });
// clear — UI 路径:draft.ts:182 空字符串不进 patch(「留空保持不变」),UI 无法清除 key;
// 后端路径:PUT {"engine":{"api_key":""}} 清除(types.go:569)。两条路径都验证。
const keyUiClear = await page.evaluate(async () => {
  const inp = document.querySelector('input[type=password]');
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, '');
  inp.dispatchEvent(new Event('input', { bubbles: true }));
  await new Promise(r => setTimeout(r, 300));
  [...document.querySelectorAll('button')].find(x => x.textContent.trim() === '保存')?.click();
  await new Promise(r => setTimeout(r, 1200));
  return (await (await fetch('/api/v1/settings')).json()).settings.engine.api_key_set;
});
const keyApiClear = await page.evaluate(async () => {
  const r = await fetch('/api/v1/settings', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ engine: { api_key: '' } }) });
  const j = await r.json();
  return { status: r.status, set: j.settings?.engine?.api_key_set };
});
check('settings.api_key_clear_backend_path', keyApiClear.status === 200 && keyApiClear.set === false, { keyUiClear, keyApiClear });
results.notes.push({ note: 'settings.api_key_clear_ui_gap', detail: 'UI 无法清除已设置的 API Key:draft.ts:182 仅在 apiKey!==\'\' 时下发 patch 字段,提示文案「留空保持不变」;后端 types.go:569 支持 api_key:"" 清除。功能缺口(轻微),建议 lead 决定是否加「清除」按钮。UI 清除后仍 set=' + keyUiClear });

// ---------- 9. theme switch (即时生效;轮询等待 data-theme 落定,最长 4s) ----------
const themeRes = {};
const pollTheme = async (expect) => {
  for (let i = 0; i < 20; i++) {
    const t = await page.evaluate(() => document.documentElement.dataset.theme);
    if (t === expect) return t;
    await sleep(200);
  }
  return page.evaluate(() => document.documentElement.dataset.theme);
};
for (const [label, expect] of [['深色', 'dark'], ['浅色', 'light']]) {
  await page.evaluate(l => { [...document.querySelectorAll('button')].find(x => x.textContent.trim() === l)?.click(); }, label);
  themeRes[label] = await pollTheme(expect);
  themeRes[label + '_ok'] = themeRes[label] === expect;
}
// 跟随系统 then back to 浅色 (original state was light)
await page.evaluate(() => { [...document.querySelectorAll('button')].find(x => x.textContent.trim() === '跟随系统')?.click(); });
await sleep(1000);
themeRes.follow = await page.evaluate(() => document.documentElement.dataset.theme);
await page.evaluate(() => { [...document.querySelectorAll('button')].find(x => x.textContent.trim() === '浅色')?.click(); });
themeRes.restored = await pollTheme('light');
check('settings.theme_switch_immediate', themeRes['深色_ok'] && themeRes['浅色_ok'] && themeRes.restored === 'light', themeRes);

// ---------- 10. copy access address ----------
// 真实 navigator.clipboard.writeText 在遮蔽测试窗口中会挂起(环境限制,非应用 bug);
// 用 stub 验证应用链路(writeText 收到正确 URL + 按钮 title→已复制 + toast),真实剪贴板读取仅作参考。
const copyRes = await page.evaluate(async () => {
  const btn = document.querySelector('.copy-btn'); if (!btn) return { err: 'no copy-btn' };
  const orig = navigator.clipboard.writeText.bind(navigator.clipboard);
  let written = null;
  navigator.clipboard.writeText = async (t) => { written = t; };
  btn.click();
  await new Promise(r => setTimeout(r, 700));
  const title = document.querySelector('.copy-btn')?.title;
  const toast = [...document.querySelectorAll('[class*=toast],[role=status],[aria-live]')].map(c => (c.textContent || '').trim()).some(t => /已复制/.test(t));
  navigator.clipboard.writeText = orig;
  let realClip = null;
  try {
    realClip = await Promise.race([navigator.clipboard.readText(), new Promise((_, rej) => setTimeout(() => rej(new Error('hang')), 1200))]);
  } catch (e) { realClip = 'env:' + String(e).slice(0, 40); }
  return { written, title, toast, realClip };
});
check('settings.copy_address', /http:\/\/(192\.168|127\.0\.0\.1)[^\s]*/.test(String(copyRes.written)) && copyRes.title === '已复制' && copyRes.toast === true, copyRes);
results.notes.push({ note: 'settings.copy_env_caveat', detail: '真实 clipboard.writeText 在遮蔽窗口挂起(环境);stub 验证链路:written=' + copyRes.written + ', realClip=' + copyRes.realClip });

// ---------- 11. other network addresses expand ----------
const otherRes = await page.evaluate(async () => {
  const b = [...document.querySelectorAll('button')].find(x => x.textContent.includes('其他网络地址'));
  if (!b) return { err: 'no button' };
  const before = document.body.innerText.length;
  b.click();
  await new Promise(r => setTimeout(r, 800));
  const after = document.body.innerText.length;
  return { before, after, expanded: after > before };
});
check('settings.other_addresses_expand', otherRes.expanded === true, otherRes);

// ---------- 12. NIC latency refresh ----------
const nicRes = await page.evaluate(async () => {
  const t0 = (window.H.bodyT().match(/P50 [\d.]+ ms · P95 [\d.]+ ms[^)]*\)/) || [])[0] || null;
  const b = [...document.querySelectorAll('button')].find(x => x.textContent.trim() === '刷新');
  if (!b) return { err: 'no refresh' };
  b.click();
  await new Promise(r => setTimeout(r, 3500));
  const t1 = (window.H.bodyT().match(/P50 [\d.]+ ms · P95 [\d.]+ ms[^)]*\)/) || [])[0] || null;
  return { t0, t1, ok: !!t0 && !!t1 };
});
check('settings.nic_latency_refresh', nicRes.ok, nicRes);

// ---------- 13. LAN toggle (restart_required note) ----------
const lanRes = await page.evaluate(async () => {
  const cb = document.querySelector('input[type=checkbox]'); if (!cb) return { err: 'no checkbox' };
  cb.click();
  await new Promise(r => setTimeout(r, 400));
  [...document.querySelectorAll('button')].find(x => x.textContent.trim() === '保存')?.click();
  await new Promise(r => setTimeout(r, 1200));
  const j = await (await fetch('/api/v1/settings')).json();
  const t = window.H.bodyT();
  const off = j.settings.network.lan_enabled;
  // back on
  cb.click();
  await new Promise(r => setTimeout(r, 400));
  [...document.querySelectorAll('button')].find(x => x.textContent.trim() === '保存')?.click();
  await new Promise(r => setTimeout(r, 1200));
  const j2 = await (await fetch('/api/v1/settings')).json();
  return { off, on: j2.settings.network.lan_enabled, restartHint: /重启/.test(t) };
});
check('settings.lan_toggle', lanRes.off === false && lanRes.on === true, lanRes);

// ---------- 14. demo mode toggle (数据来源) + cross-page effect ----------
const demoRes = await page.evaluate(async () => {
  [...document.querySelectorAll('button')].find(x => x.textContent.trim() === 'Basalt 演示')?.click();
  await new Promise(r => setTimeout(r, 400));
  [...document.querySelectorAll('button')].find(x => x.textContent.trim() === '保存')?.click();
  await new Promise(r => setTimeout(r, 1500));
  const j = await (await fetch('/api/v1/settings')).json();
  const h = await (await fetch('/api/v1/health')).json();
  return { demo: j.settings.demo_mode, healthDemo: h.demo_mode };
});
await page.goto(API + '/', { waitUntil: 'domcontentloaded' });
await sleep(2500);
const demoOverview = await page.evaluate(() => {
  const t = document.body.innerText;
  return { demoBadge: /演示/.test(t.slice(0, 600)), len: t.length };
});
await cap('13-settings-demo-mode-overview.png');
// back to real
await page.goto(API + '/settings', { waitUntil: 'domcontentloaded' });
await sleep(2000);
await page.evaluate(H_SRC);
const demoBack = await page.evaluate(async () => {
  [...document.querySelectorAll('button')].find(x => x.textContent.trim() === 'Basalt 真实')?.click();
  await new Promise(r => setTimeout(r, 400));
  [...document.querySelectorAll('button')].find(x => x.textContent.trim() === '保存')?.click();
  await new Promise(r => setTimeout(r, 1500));
  const j = await (await fetch('/api/v1/settings')).json();
  return { demo: j.settings.demo_mode };
});
check('settings.demo_mode_toggle', demoRes.demo === true && demoRes.healthDemo === true && demoBack.demo === false, { demoRes, demoOverview, demoBack });

// ---------- 15. custom interval input appears ----------
const customRes = await page.evaluate(async () => {
  const g0before = window.H.segGroups()[0]?.length;
  window.H.clickSeg(0, '自定义');
  await new Promise(r => setTimeout(r, 700));
  const numInputs = [...document.querySelectorAll('input[type=number]')].length;
  const customActive = window.H.segActive(0, '自定义');
  // invalid custom value 0.1 (below 0.25s)
  const nums = [...document.querySelectorAll('input[type=number]')];
  const custom = nums.find(n => n.value === '' || Number(n.value) < 0.25 || !['30', '366', '9192'].includes(n.value));
  let invalMsg = null;
  if (custom) {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(custom, '0.1');
    custom.dispatchEvent(new Event('input', { bubbles: true }));
    custom.dispatchEvent(new Event('change', { bubbles: true }));
    await new Promise(r => setTimeout(r, 600));
    invalMsg = (window.H.bodyT().match(/[^。\n]*(0\.25|范围|无效|最小)[^。\n]*/) || [])[0]?.slice(0, 80) || null;
  }
  // restore: back to 1 秒
  window.H.clickSeg(0, '1 秒');
  await new Promise(r => setTimeout(r, 400));
  [...document.querySelectorAll('button')].find(x => x.textContent.trim() === '保存')?.click();
  await new Promise(r => setTimeout(r, 1000));
  const iv = await (await (await fetch('/api/v1/settings')).json()).settings.collection.engine_interval_ms;
  return { numInputs, customActive, invalMsg, restoredIv: iv };
});
results.notes.push({ note: 'settings.custom_interval_behavior', detail: customRes });
check('settings.custom_interval_appears_and_restores', customRes.customActive === true && customRes.restoredIv === 1000, customRes);
await cap('14-settings-final.png');

// ---------- 16. final state == original ----------
const finalState = await page.evaluate(async () => {
  const j = await (await fetch('/api/v1/settings')).json();
  const c = j.settings.collection, n = j.settings.network, e = j.settings.engine;
  return {
    intervals: [c.engine_interval_ms, c.hardware_interval_ms, c.slots_interval_ms],
    retention: [c.request_retention_days, c.history_retention_days],
    net: [n.lan_enabled, n.port, n.bind_address],
    engine: [e.type, e.base_url, e.api_key_set],
    demo: j.settings.demo_mode,
    theme: document.documentElement.dataset.theme,
  };
});
check('settings.final_state_restored',
  JSON.stringify(finalState.intervals) === '[1000,2000,1000]' &&
  JSON.stringify(finalState.retention) === '[30,366]' &&
  finalState.net[0] === true && finalState.net[1] === 9192 && finalState.net[2] === '0.0.0.0' &&
  finalState.engine[0] === 'basalt' && finalState.engine[1] === 'http://127.0.0.1:9091' && finalState.engine[2] === false &&
  finalState.demo === false && finalState.theme === 'light', finalState);

// ---------- 17. no page errors ----------
const errs = await page.evaluate(() => window.__errs || []);
check('settings.no_page_errors', errs.length === 0, errs);

results.ended_at = new Date().toISOString();
results.passed = results.checks.filter(c => c.pass).length;
results.failed = results.checks.length - results.passed;
fs.writeFileSync(path.join(outDir, 'part4-settings.json'), JSON.stringify(results, null, 1));
console.log(JSON.stringify({ passed: results.passed, failed: results.failed, failures: results.checks.filter(c => !c.pass).map(c => ({ n: c.name, d: JSON.stringify(c.detail).slice(0, 400) })) }));