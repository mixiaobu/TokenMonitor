// v105-shots.mjs — v1.0.5 contract §12 (Agent F): layout screenshot matrix +
// measured layout audit across 11 viewports x light/dark x 4 pages.
//
// Engine: Playwright chromium from frontend/node_modules (browsers installed).
// The SPA is served over HTTP by any running instance (desktop window and
// browser share the same mux), so this drives the REAL app — no ego-browser,
// no DOM-server stub. Theme is switched through the app's own mechanism
// (PUT /api/v1/settings appearance.theme), restored on exit.
//
// Usage (repo root):
//   node scripts\v105-shots.mjs --base-url http://127.0.0.1:9197 --out shots\v105-baseline --tag v104b-
//   node scripts\v105-shots.mjs --base-url http://127.0.0.1:9198 --out shots\v105-layout
//
// Options:
//   --base-url URL     instance origin (required)
//   --out DIR          output directory (required)
//   --tag PREFIX       screenshot filename prefix (e.g. "v104b-")
//   --pages a,b,c      subset of overview,usage,system,settings (default all)
//   --viewports wH,... subset like "390x844,1440x900" (default all 11)
//   --headed           run with a visible browser
//   --keep-theme       do not restore the original appearance.theme on exit
//
// Outputs:
//   <out>/<tag>{W}x{H}-{page}-{theme}.png        viewport shots (matrix)
//   <out>/<tag>settings-full-{W}x{H}-{theme}.png settings full-page shots (4)
//   <out>/manifest.json                          every audit datum below
//
// Audit metrics are MEASURED (getBoundingClientRect / computed style), not
// inferred from scrollWidth alone:
//   overflowX        documentElement.scrollWidth - innerWidth
//   offenders        elements extending past the viewport (path + text + excess)
//   content          main.content rect + padding/max-width (cross-page consistency)
//   bigText          numeric elements with font-size >= 20px (core KPIs)
//   controls         button/input/select height < 28px (contract --ctl-h 32)
//   clippedX/Y       text-overflow-hidden / vertical clipping with samples
//   charts           canvas size vs parent client width (undersized/overflow)
//   wrappedGroups    button groups rendered on >= 2 rows (mobile segment squeeze)
//   nav              topnav/mobnav presence + mobnav item rects
// Plus post-run cross-page consistency check on main.content per viewport.

import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import fs from 'node:fs';

const require = createRequire(fileURLToPath(new URL('../frontend/package.json', import.meta.url)));
const { chromium } = require('playwright');

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

// ---------------------------------------------------------------------------
// args
// ---------------------------------------------------------------------------
function parseArgs(argv) {
  const out = {};
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (!a.startsWith('--')) continue;
    const key = a.slice(2);
    if (key === 'headed') { out.headed = true; continue; }
    if (key === 'keep-theme') { out.keepTheme = true; continue; }
    out[key] = argv[++i];
  }
  return out;
}
const args = parseArgs(process.argv.slice(2));
if (!args['base-url'] || !args.out) {
  console.error('usage: node scripts/v105-shots.mjs --base-url URL --out DIR [--tag P] [--pages ...] [--viewports ...] [--headed] [--keep-theme]');
  process.exit(2);
}
const BASE = args['base-url'].replace(/\/+$/, '');
const OUT = path.isAbsolute(args.out) ? args.out : path.join(repoRoot, args.out);
const TAG = args.tag || '';
const ALL_VIEWPORTS = [
  [320, 568], [360, 800], [375, 812], [390, 844], [430, 932],
  [768, 1024], [1024, 768], [1280, 720], [1366, 768], [1440, 900], [1920, 1080],
];
let VIEWPORTS = ALL_VIEWPORTS;
if (args.viewports) {
  const want = new Set(args.viewports.split(',').map(s => s.trim().toLowerCase()));
  VIEWPORTS = ALL_VIEWPORTS.filter(([w, h]) => want.has(`${w}x${h}`));
  if (VIEWPORTS.length === 0) { console.error('no viewport matched --viewports'); process.exit(2); }
}
const ALL_PAGES = ['overview', 'usage', 'system', 'settings'];
let PAGES = ALL_PAGES;
if (args.pages) {
  PAGES = args.pages.split(',').map(s => s.trim()).filter(p => ALL_PAGES.includes(p));
  if (PAGES.length === 0) { console.error('no page matched --pages'); process.exit(2); }
}
const THEMES = ['light', 'dark'];
const SETTLE_MS = 2000; // SSE first frames + ECharts render after load

fs.mkdirSync(OUT, { recursive: true });

// ---------------------------------------------------------------------------
// theme switching through the app's own settings API
// ---------------------------------------------------------------------------
async function apiSettings() {
  const r = await fetch(`${BASE}/api/v1/settings`);
  if (!r.ok) throw new Error(`GET /api/v1/settings -> ${r.status}`);
  return r.json();
}
async function putTheme(theme) {
  const r = await fetch(`${BASE}/api/v1/settings`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ appearance: { theme } }),
  });
  if (!r.ok) throw new Error(`PUT theme=${theme} -> ${r.status} ${await r.text()}`);
}

// ---------------------------------------------------------------------------
// in-page audit (runs inside the page; returns plain JSON)
// ---------------------------------------------------------------------------
const AUDIT_JS = `(() => {
  const sel = (el) => {
    if (!el || !el.tagName) return '?';
    let s = el.tagName.toLowerCase();
    if (el.id) return s + '#' + el.id;
    const cls = (el.className && typeof el.className === 'string') ? el.className.trim().split(/\\s+/).slice(0, 2).join('.') : '';
    if (cls) s += '.' + cls;
    return s;
  };
  const pathOf = (el) => {
    const parts = [];
    let n = el;
    while (n && n.tagName && parts.length < 4) { parts.unshift(sel(n)); n = n.parentElement; }
    return parts.join(' > ');
  };
  const vw = window.innerWidth, vh = window.innerHeight;
  const doc = document.documentElement;
  const body = document.body;

  // 1. horizontal overflow (document level)
  const overflowX = doc.scrollWidth - vw;

  // 2. offenders: elements extending past the viewport horizontally
  const offenders = [];
  const all = [...document.querySelectorAll('body *')];
  for (const el of all) {
    const r = el.getBoundingClientRect();
    if (r.width === 0 && r.height === 0) continue;
    const cs = getComputedStyle(el);
    if (cs.visibility === 'hidden' || cs.display === 'none') continue;
    const excess = Math.max(r.right - vw, -r.left);
    if (excess > 1) {
      offenders.push({ path: pathOf(el), text: (el.textContent || '').trim().slice(0, 40), excess: Math.round(excess), right: Math.round(r.right) });
    }
    if (offenders.length > 400) break;
  }
  offenders.sort((a, b) => b.excess - a.excess);

  // 3. content container box (cross-page consistency anchor)
  const main = document.querySelector('main.content');
  let content = null;
  if (main) {
    const r = main.getBoundingClientRect();
    const cs = getComputedStyle(main);
    content = {
      left: Math.round(r.left), top: Math.round(r.top), width: Math.round(r.width), height: Math.round(r.height),
      maxWidth: cs.maxWidth, paddingLeft: cs.paddingLeft, paddingRight: cs.paddingRight, marginLeft: cs.marginLeft,
    };
  }

  // 4. big numeric text (core KPI sizes)
  const bigText = [];
  for (const el of all) {
    if (el.children.length > 0) continue; // leaf nodes only
    const txt = (el.textContent || '').trim();
    if (!txt || !/[0-9]/.test(txt)) continue;
    const fs = parseFloat(getComputedStyle(el).fontSize);
    if (fs < 20) continue;
    const r = el.getBoundingClientRect();
    if (r.width === 0) continue;
    bigText.push({ path: pathOf(el), text: txt.slice(0, 30), fontSize: fs, width: Math.round(r.width), height: Math.round(r.height) });
    if (bigText.length >= 24) break;
  }
  bigText.sort((a, b) => b.fontSize - a.fontSize);

  // 5. controls smaller than 28px tall
  const controls = [];
  let minControlH = Infinity;
  for (const el of document.querySelectorAll('button, input, select, [role="button"]')) {
    const r = el.getBoundingClientRect();
    if (r.width === 0 || r.height === 0) continue;
    const cs = getComputedStyle(el);
    if (cs.display === 'none' || cs.visibility === 'hidden') continue;
    // visually-hidden inputs (checkbox/radio inside a styled label.switch,
    // opacity-0 hit areas etc.) are not visible controls — exclude them.
    if (cs.opacity === '0') continue;
    if ((el.tagName === 'INPUT') && (r.width < 4 || r.height < 4)) continue;
    minControlH = Math.min(minControlH, r.height);
    if (r.height < 28) {
      controls.push({ path: pathOf(el), tag: el.tagName.toLowerCase(), h: Math.round(r.height * 10) / 10, text: (el.textContent || el.value || '').trim().slice(0, 24) });
    }
  }
  controls.sort((a, b) => a.h - b.h);

  // 6. clipped text (horizontal + vertical)
  const clippedX = [], clippedY = [];
  for (const el of all) {
    const cs = getComputedStyle(el);
    const ox = cs.overflowX, oy = cs.overflowY;
    const hidesX = ox === 'hidden' || ox === 'clip';
    const hidesY = oy === 'hidden' || oy === 'clip';
    if (hidesX && el.scrollWidth > el.clientWidth + 2 && el.clientWidth > 0) {
      clippedX.push({ path: pathOf(el), text: (el.textContent || '').trim().slice(0, 40), scrollW: el.scrollWidth, clientW: el.clientWidth, textOverflow: cs.textOverflow, whiteSpace: cs.whiteSpace });
    }
    if (hidesY && el.scrollHeight > el.clientHeight + 2 && el.clientHeight > 0) {
      clippedY.push({ path: pathOf(el), text: (el.textContent || '').trim().slice(0, 40), scrollH: el.scrollHeight, clientH: el.clientHeight });
    }
    if (clippedX.length >= 30 && clippedY.length >= 30) break;
  }

  // 7. charts: canvas vs parent width
  const charts = [];
  for (const c of document.querySelectorAll('canvas')) {
    const r = c.getBoundingClientRect();
    if (r.width === 0) continue;
    const parent = c.parentElement;
    const pw = parent ? parent.clientWidth : 0;
    charts.push({ path: pathOf(c), width: Math.round(r.width), height: Math.round(r.height), parentWidth: pw, undersized: pw > 0 && r.width < pw - 4, overflow: pw > 0 && r.width > pw + 4 });
  }

  // 8. wrapped button groups (segmented control squeezed onto multiple rows)
  const wrappedGroups = [];
  const parents = new Map();
  for (const el of document.querySelectorAll('button, [role="button"]')) {
    const p = el.parentElement;
    if (!p) continue;
    if (!parents.has(p)) parents.set(p, []);
    parents.get(p).push(el);
  }
  for (const [p, els] of parents) {
    if (els.length < 3) continue;
    const rows = new Set();
    for (const el of els) {
      const r = el.getBoundingClientRect();
      if (r.height === 0) continue;
      rows.add(Math.round(r.top / 6)); // 6px tolerance band
    }
    if (rows.size >= 2) {
      const rects = els.map(el => { const r = el.getBoundingClientRect(); return { w: Math.round(r.width), top: Math.round(r.top) }; });
      wrappedGroups.push({ container: pathOf(p), count: els.length, rows: rows.size, items: rects.slice(0, 12) });
    }
  }

  // 9. nav
  const topnav = document.querySelector('header.topnav');
  const mobnav = document.querySelector('nav.mobnav');
  const nav = {
    topnav: !!topnav,
    mobnav: !!mobnav,
    mobnavItems: mobnav ? [...mobnav.querySelectorAll('a, button')].map(el => {
      const r = el.getBoundingClientRect();
      return { text: (el.textContent || '').trim().slice(0, 12), w: Math.round(r.width), h: Math.round(r.height) };
    }) : [],
  };

  return {
    vw, vh, overflowX,
    themeAttr: document.documentElement.dataset.theme || null,
    offenderCount: offenders.length,
    offenders: offenders.slice(0, 8),
    content,
    bigText: bigText.slice(0, 12),
    controlCount: controls.length,
    minControlH: minControlH === Infinity ? null : Math.round(minControlH * 10) / 10,
    controls: controls.slice(0, 8),
    clippedXCount: clippedX.length, clippedX: clippedX.slice(0, 6),
    clippedYCount: clippedY.length, clippedY: clippedY.slice(0, 6),
    charts,
    wrappedGroups,
    nav,
    bodyScrollHeight: body.scrollHeight,
    title: document.title,
  };
})()`;

// ---------------------------------------------------------------------------
// main
// ---------------------------------------------------------------------------
(async () => {
  const orig = await apiSettings();
  const origTheme = orig?.settings?.appearance?.theme ?? 'system';
  console.log(`base=${BASE} out=${OUT} theme(original)=${origTheme} viewports=${VIEWPORTS.length} pages=${PAGES.join(',')}`);

  const browser = await chromium.launch({ headless: !args.headed });
  const context = await browser.newContext({ deviceScaleFactor: 1 });
  const page = await context.newPage();
  page.setDefaultTimeout(20000);

  const manifest = {
    generated_at: new Date().toISOString(),
    base_url: BASE,
    tag: TAG,
    original_theme: origTheme,
    viewports: VIEWPORTS.map(([w, h]) => `${w}x${h}`),
    pages: PAGES,
    themes: THEMES,
    entries: [],
    consistency: [],
  };

  try {
    for (const theme of THEMES) {
      await putTheme(theme);
      // let the settings store settle + inline-script theme take effect on reload
      await new Promise(r => setTimeout(r, 400));
      for (const [w, h] of VIEWPORTS) {
        await page.setViewportSize({ width: w, height: h });
        for (const pg of PAGES) {
          const url = `${BASE}/${pg}`;
          await page.goto(url, { waitUntil: 'load' });
          await page.waitForFunction(() => {
            const m = document.querySelector('main.content');
            return !!m && m.children.length > 0 && (document.body.innerText || '').length > 40;
          }, null, { timeout: 15000 }).catch(() => {});
          await page.evaluate(() => document.fonts.ready);
          await new Promise(r => setTimeout(r, SETTLE_MS));

          const audit = await page.evaluate(AUDIT_JS);
          const name = `${TAG}${w}x${h}-${pg}-${theme}.png`;
          await page.screenshot({ path: path.join(OUT, name) });
          manifest.entries.push({ file: name, vp: `${w}x${h}`, page: pg, theme, ...audit });
          const flag = audit.overflowX > 0 ? ` OVERFLOW+${audit.overflowX}` : '';
          console.log(`  ${name} content.left=${audit.content?.left} w=${audit.content?.width} bigText=${audit.bigText.length} ctl<28=${audit.controlCount} clipX=${audit.clippedXCount} wrap=${audit.wrappedGroups.length}${flag}`);

          // settings full-page extra (contract §12: settings full x2 per theme)
          if (pg === 'settings' && ((w === 1280 && h === 720) || (w === 390 && h === 844))) {
            const fullName = `${TAG}settings-full-${w}x${h}-${theme}.png`;
            await page.screenshot({ path: path.join(OUT, fullName), fullPage: true });
            console.log(`  ${fullName} (fullPage)`);
          }
        }
      }
    }

    // cross-page content-box consistency per viewport (contract §8: same container)
    for (const vp of manifest.viewports) {
      for (const theme of THEMES) {
        const rows = manifest.entries.filter(e => e.vp === vp && e.theme === theme && e.content);
        if (rows.length < 2) continue;
        const lefts = rows.map(r => r.content.left);
        const widths = rows.map(r => r.content.width);
        const dLeft = Math.max(...lefts) - Math.min(...lefts);
        const dWidth = Math.max(...widths) - Math.min(...widths);
        if (dLeft > 2 || dWidth > 2) {
          manifest.consistency.push({ vp, theme, dLeft, dWidth, pages: rows.map(r => r.page) });
        }
      }
    }
  } finally {
    if (!args.keepTheme) {
      try { await putTheme(origTheme); } catch (e) { console.error('theme restore failed:', e.message); }
    }
    await browser.close();
  }

  fs.writeFileSync(path.join(OUT, 'manifest.json'), JSON.stringify(manifest, null, 1));

  // summary
  const total = manifest.entries.length;
  const overflow = manifest.entries.filter(e => e.overflowX > 0);
  const wrap = manifest.entries.filter(e => e.wrappedGroups.length > 0);
  const clip = manifest.entries.filter(e => e.clippedXCount > 0);
  console.log('');
  console.log(`== v105-shots summary == entries=${total} overflowX>0: ${overflow.length} wrappedGroups>0: ${wrap.length} clippedX>0: ${clip.length} contentInconsistent: ${manifest.consistency.length}`);
  for (const e of overflow.slice(0, 12)) console.log(`  OVERFLOW ${e.vp}/${e.page}/${e.theme}: +${e.overflowX}px top=${e.offenders[0]?.path ?? '?'} (${e.offenders[0]?.text ?? ''})`);
  for (const g of wrap.slice(0, 8)) console.log(`  WRAPPED  ${g.vp}/${g.page}/${g.theme}: ${g.wrappedGroups[0].count} btns on ${g.wrappedGroups[0].rows} rows @ ${g.wrappedGroups[0].container}`);
  for (const c of manifest.consistency) console.log(`  CONTENT  ${c.vp}/${c.theme}: dLeft=${c.dLeft} dWidth=${c.dWidth} pages=${c.pages.join(',')}`);
  console.log(`manifest: ${path.join(OUT, 'manifest.json')}`);
})().catch(err => { console.error('FATAL:', err); process.exit(1); });
