// v105-format-audit.mjs — v1.0.5 contract §2/§10/§12 (Agent F): displayed-
// number format audit against a RUNNING instance.
//
// Scrapes every visible text node of all four pages, then runs contract-driven
// regex audits + an API-data-driven unit-presence cross-check:
//
//   long_float            /\d+\.\d{3,}/  — bare long float (98.4170913696289 class, §10)
//   missing_unit          HIGH: a live API value appears on the page as a decimal
//                         without its unit (e.g. gpus[0].mem_free_mb=518.7 shown
//                         as "518.7" without MiB — the §2.1 formatMemFromMB defect)
//   bare_decimal_unverified  decimal without unit, not matched to any API value
//                         (low confidence — listed with context for human review)
//   mixed_abbrev_spacing  page mixes "1.5 M" and "1.5M" token abbreviations (§2)
//                         (model-name pollution like "Qwen4-35B" excluded)
//   cjk_magnitude         万/亿 magnitude tokens (contract uses K/M/B/T only)
//   mixed_duration_lang   page mixes latin durations (1d 15h / 4m — v1.0.4
//                         formatDuration) with CJK durations (N 分钟/小时/天 —
//                         v1.0.5 §2.2): migration signal + mid-mix defect
//   seconds_multi_decimal "1.234 s" — formatLatencyMs truncates to 1 decimal (§2.2)
//   request_count_raw     overview shows today's request_count raw where §2.3
//                         mandates formatRequestCount compaction
//
// Chart tooltips: hovers sweep every canvas (ECharts trigger:'axis'); tooltip
// divs are found by diffing absolute-positioned div texts against a pre-hover
// baseline (ECharts puts the tooltip div outside canvas.parentElement).
//
// API cross-check matching is drift-tolerant: GPU/memory numbers move between
// the API read and the page render, so tokens match numerically with tolerance
// max(1 last-place, 2% of value, 1.0 — 2.5 for °C), not by string equality.
//
// Usage (repo root):
//   node scripts\v105-format-audit.mjs --base-url http://127.0.0.1:9197 --tag v104b
//   node scripts\v105-format-audit.mjs --base-url http://127.0.0.1:9198 --strict
//
// Options:
//   --base-url URL   instance origin (required)
//   --out DIR        output dir (default shots/v105-format-audit)
//   --tag PREFIX     subdirectory + report name prefix
//   --strict         exit 1 when any HIGH-confidence defect exists
//   --headed         visible browser
//
// Outputs:
//   <out>/<tag>report.json   full audit (defects + inventory + screenshots list)
//   <out>/<tag><page>-<vp>.png   one screenshot per audited page

import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import fs from 'node:fs';

const require = createRequire(fileURLToPath(new URL('../frontend/package.json', import.meta.url)));
const { chromium } = require('playwright');

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

function parseArgs(argv) {
  const out = {};
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (!a.startsWith('--')) continue;
    const key = a.slice(2);
    if (key === 'strict') { out.strict = true; continue; }
    if (key === 'headed') { out.headed = true; continue; }
    out[key] = argv[++i];
  }
  return out;
}
const args = parseArgs(process.argv.slice(2));
if (!args['base-url']) {
  console.error('usage: node scripts/v105-format-audit.mjs --base-url URL [--out DIR] [--tag P] [--strict] [--headed]');
  process.exit(2);
}
const BASE = args['base-url'].replace(/\/+$/, '');
const OUT = path.resolve(repoRoot, args.out || path.join('shots', 'v105-format-audit'));
const TAG = args.tag ? args.tag + '-' : '';
const PAGES = ['overview', 'usage', 'system', 'settings'];
const VIEWPORTS = [[1440, 900], [390, 844]];
fs.mkdirSync(OUT, { recursive: true });

// ---------------------------------------------------------------------------
// page scrape: every text node + context (prev/current/next sibling text)
// ---------------------------------------------------------------------------
const SCRAPE_JS = `(() => {
  const sibText = (el, max) => {
    if (!el) return '';
    return (el.textContent || '').trim().replace(/\\s+/g, ' ').slice(0, max || 24);
  };
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  const nodes = [];
  let n;
  while ((n = walker.nextNode())) {
    const t = (n.textContent || '').trim();
    if (!t) continue;
    const el = n.parentElement;
    if (!el) continue;
    const cs = getComputedStyle(el);
    if (cs.display === 'none' || cs.visibility === 'hidden') continue;
    const r = el.getBoundingClientRect();
    if (r.width === 0 && r.height === 0) continue;
    // context: previous sibling (label often precedes the value) + self + next
    let prev = el.previousElementSibling, next = el.nextElementSibling;
    let hops = 0;
    while (prev && !sibText(prev) && hops < 3) { prev = prev.previousElementSibling; hops++; }
    hops = 0;
    while (next && !sibText(next) && hops < 3) { next = next.nextElementSibling; hops++; }
    const ctx = [sibText(prev, 24), t.slice(0, 120), sibText(next, 30)].filter(Boolean).join(' | ');
    nodes.push({ text: t.slice(0, 160), ctx: ctx.slice(0, 240), tag: el.tagName.toLowerCase() });
  }
  return nodes;
})()`;

// ---------------------------------------------------------------------------
// unit / pattern tables
// ---------------------------------------------------------------------------
// longest-first alternation so multi-char units win; any match = "has unit".
const UNIT_TOKENS = [
  'tok/s', 'KiB', 'MiB', 'GiB', 'TiB', 'GHz', 'MHz', 'kW', 'MW', '°C', 'ms',
  'W', 'K', 'M', 'B', 'T', 'G', '%',
  '秒', '分钟', '小时', '天',
];
const UNIT_ALT = UNIT_TOKENS.map(u => u.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|');
const UNIT_RE = new RegExp('^(?:\\s*(?:' + UNIT_ALT + ')|\\s*[mhd]\\b|\\s*s\\b)');
const LONG_FLOAT_RE = /\d+\.\d{3,}(?!\d)/g;
const DECIMAL_RE = /\d[\d,]*\.\d{1,6}(?!\d)/g;
// IPv4 dotted quads are structural, not measured decimals ("192.168.102.5"
// would otherwise yield "192.168" long-float hits). Blank them before sweeps.
const IPV4_RE = /\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b/g;
function blankIPs(text) { return text.replace(IPV4_RE, (m) => ' '.repeat(m.length)); }
// tight abbreviations must NOT be glued inside an identifier (Qwen4-35B → "5B")
const ABBREV_SPACED_RE = /\d\s+[KMBT]\b/g;
const ABBREV_TIGHT_RE = /(?<![A-Za-z0-9-])\d[KMBT]\b/g;
const CJK_MAG_RE = /\d+\s*[万亿]/g;
const LATIN_DUR_RE = /\b\d+(?:\.\d+)?\s*[mhd]\b(?:\s*\d+(?:\.\d+)?\s*[mhd]\b)?/g;
const CJK_DUR_RE = /\d+(?:\.\d+)?\s*(?:分钟|小时|天|秒)/g;
const SEC_DEC_RE = /\b\d+\.\d{2,}\s*s\b/g;
const HHMMSS_RE = /\b\d{1,2}:\d{2}:\d{2}\b/g;
const HHMM_RE = /\b\d{1,2}:\d{2}\b(?!:)/g;
const WINDOW_LABELS = new Set(['5m', '15m', '1h', '30d', '7d']);
// PCI bus / UUID-ish nodes (hex digits + colons/dashes/dots) carry no units.
const HEXID_RE = /^[\da-fA-F:.-]+$/;
// version TRIPLES ("0.11.0", "v1.0.4", "0.18.0") — §2.3 keeps versions exact;
// their decimals never need units. Skip whole nodes containing them.
const VERSION_TRIPLE_RE = /v?\d+(?:\.\d+){2,}/;
// pure version-like node ("582.99") with a version-ish label nearby.
const VERSION_NODE_RE = /^\d{1,4}(?:\.\d{1,3}){1,2}$/;
const VERSION_LABEL_RE = /版本|version|驱动|driver|firmware/i;
// "31.49 / 32 GiB" — first half of a ratio pair takes the unit at the end.
const RATIO_FIRST_RE = /^\s*\/\s*\d[\d,]*(?:\.\d+)?\s*(?:KiB|MiB|GiB|TiB|[KMBT])/;

// ---------------------------------------------------------------------------
// v1.0.5 expected-value engine (local reimplementation of contract §2 rules:
// floor truncation, <=2 decimals, trailing-zero strip, one half-width space,
// base tier WITH unit). Only proposes the expected display + numeric value for
// the drift-tolerant API cross-check.
// ---------------------------------------------------------------------------
function floorStr(num, dec) {
  const f = Math.floor(num * Math.pow(10, dec)) / Math.pow(10, dec);
  let s = f.toFixed(dec);
  if (s.includes('.')) s = s.replace(/0+$/, '').replace(/\.$/, '');
  return s;
}
function groupInt(s) { return s.replace(/\B(?=(\d{3})+(?!\d))/g, ','); }
function compactToken(v) { // formatTokenUsage / formatRequestCount / formatModelParams
  if (v === null || v === undefined || !Number.isFinite(v)) return null;
  const a = Math.abs(v);
  const tiers = [[1e12, 'T'], [1e9, 'B'], [1e6, 'M'], [1e3, 'K']];
  for (const [base, unit] of tiers) {
    if (a >= base) return { display: `${floorStr(v / base, 2)} ${unit}`, num: v / base, unit };
  }
  return { display: groupInt(floorStr(v, 2)), num: v, unit: '' };
}
function compactMem(mb) { // formatMemFromMB (v1.0.5: base tier KEEPS MiB)
  if (mb === null || mb === undefined || !Number.isFinite(mb)) return null;
  const a = Math.abs(mb);
  if (a >= 1024 ** 2) return { display: `${floorStr(mb / 1024 ** 2, 2)} TiB`, num: mb / 1024 ** 2, unit: 'TiB' };
  if (a >= 1024) return { display: `${floorStr(mb / 1024, 2)} GiB`, num: mb / 1024, unit: 'GiB' };
  return { display: `${groupInt(floorStr(mb, 2))} MiB`, num: mb, unit: 'MiB' };
}
function pct(v) {
  if (v === null || v === undefined || !Number.isFinite(v)) return null;
  return { display: `${floorStr(v, 2)}%`, num: v, unit: '%' };
}

// ---------------------------------------------------------------------------
// decimal token extraction with unit-adjacency + false-positive filters
// ---------------------------------------------------------------------------
function extractDecimalTokens(nodes) {
  const tokens = [];
  for (const n of nodes) {
    const text = blankIPs(n.text);
    const ctx = n.ctx;
    // node-level exclusions: hex IDs (PCI/UUID), version triples, version-like
    if (text.includes(':') && HEXID_RE.test(text.replace(/\s/g, ''))) continue;
    if (VERSION_TRIPLE_RE.test(text)) continue;
    for (const m of text.matchAll(DECIMAL_RE)) {
      const tok = m[0];
      const num = parseFloat(tok.replace(/,/g, ''));
      if (!Number.isFinite(num)) continue;
      const after = text.slice(m.index + tok.length);
      const before = ctx.slice(0, Math.max(0, ctx.indexOf(tok)));
      // version-like pure number with a version label in context
      if (VERSION_NODE_RE.test(text) && VERSION_LABEL_RE.test(before)) continue;
      // first half of a ratio pair ("31.49 / 32 GiB") — unit sits at the end
      if (RATIO_FIRST_RE.test(after)) continue;
      const hasUnit = UNIT_RE.test(after);
      tokens.push({ num, tok, hasUnit, text, ctx, node: n });
    }
  }
  return tokens;
}

// Integer tokens (apiCheck matching ONLY — the bare sweep stays decimal-only,
// integers are everywhere and too noisy for it): temps, MHz, integer GiB,
// request counts. Same node-level exclusions + unit adjacency.
function extractIntegerTokens(nodes) {
  const tokens = [];
  for (const n of nodes) {
    const text = blankIPs(n.text);
    if (text.includes(':') && HEXID_RE.test(text.replace(/\s/g, ''))) continue;
    if (VERSION_TRIPLE_RE.test(text)) continue;
    // blank out decimals first so "31.49" does not also yield integer "31"
    const stripped = text.replace(/\d[\d,]*\.\d+(?!\d)/g, (m) => ' '.repeat(m.length));
    for (const m of stripped.matchAll(/\d[\d,]*(?!\d)/g)) {
      const tok = m[0];
      const num = parseInt(tok.replace(/,/g, ''), 10);
      if (!Number.isFinite(num)) continue;
      const after = stripped.slice(m.index + tok.length);
      tokens.push({ num, tok, hasUnit: UNIT_RE.test(after), text, ctx: n.ctx, node: n });
    }
  }
  return tokens;
}

// ---------------------------------------------------------------------------
// audits
// ---------------------------------------------------------------------------
function auditNodes(nodes, tokens) {
  const defects = [];
  const fullText = nodes.map(n => n.text).join('\n');
  const scanText = nodes.map(n => blankIPs(n.text)).join('\n');

  // 1. long floats (IPs blanked: "192.168" is structural, not measured)
  const longFloats = new Set();
  for (const m of scanText.matchAll(LONG_FLOAT_RE)) longFloats.add(m[0]);
  for (const v of longFloats) {
    defects.push({ kind: 'long_float', severity: 'high', value: v, evidence: contextOf(fullText, v) });
  }

  // 2. decimals without a following unit (filters already applied)
  let bareCount = 0;
  for (const t of tokens) {
    if (t.hasUnit) continue;
    bareCount++;
    if (bareCount <= 60) {
      defects.push({
        kind: 'bare_decimal_unverified', severity: 'low', value: t.tok,
        evidence: (t.node.tag + ': ' + t.ctx).slice(0, 160),
      });
    }
  }

  // 3. abbreviation spacing consistency
  const spaced = (fullText.match(ABBREV_SPACED_RE) || []).length;
  const tight = (fullText.match(ABBREV_TIGHT_RE) || []).length;
  if (spaced > 0 && tight > 0) {
    defects.push({
      kind: 'mixed_abbrev_spacing', severity: 'high',
      evidence: `"N M" style ×${spaced} vs "NM" style ×${tight} on one page (DOM text; axis canvas exempt)`,
      samples: {
        spaced: (fullText.match(ABBREV_SPACED_RE) || []).slice(0, 5),
        tight: (fullText.match(ABBREV_TIGHT_RE) || []).slice(0, 5),
      },
    });
  }

  // 4. CJK magnitude (contract: K/M/B/T only)
  const cjkMag = [...new Set((fullText.match(CJK_MAG_RE) || []))];
  if (cjkMag.length > 0) {
    defects.push({ kind: 'cjk_magnitude', severity: 'high', evidence: cjkMag.slice(0, 8).join(', ') });
  }

  // 5. duration language mix (latin vs CJK), excluding time-window labels
  const latinRaw = [...new Set((fullText.match(LATIN_DUR_RE) || []).map(s => s.trim()))]
    .filter(s => !WINDOW_LABELS.has(s.toLowerCase()));
  const cjkDur = [...new Set((fullText.match(CJK_DUR_RE) || []).map(s => s.trim()))];
  const withCtx = (list) => list.slice(0, 8).map(s => s + '  «' + contextOf(fullText, s).slice(0, 40) + '»');
  const inventory = {
    latinDurations: withCtx(latinRaw),
    cjkDurations: withCtx(cjkDur),
  };
  if (latinRaw.length > 0 && cjkDur.length > 0) {
    defects.push({
      kind: 'mixed_duration_lang', severity: 'high',
      evidence: `latin (${latinRaw.slice(0, 4).join(', ')}) + CJK (${cjkDur.slice(0, 4).join(', ')}) on one page`,
    });
  }

  // 6. seconds with >=2 decimals
  const secMulti = [...new Set((fullText.match(SEC_DEC_RE) || []).map(s => s.trim()))];
  if (secMulti.length > 0) {
    defects.push({ kind: 'seconds_multi_decimal', severity: 'medium', evidence: secMulti.slice(0, 6).join(', ') });
  }

  // 7. time inventory
  const clocks = {
    hms: [...new Set((fullText.match(HHMMSS_RE) || []))].slice(0, 8),
    hm: [...new Set((fullText.match(HHMM_RE) || []))].slice(0, 8),
  };

  return { defects, inventory: { ...inventory, clocks, abbrevSpaced: spaced, abbrevTight: tight } };
}

function contextOf(text, value) {
  const i = text.indexOf(value);
  if (i < 0) return value;
  return text.slice(Math.max(0, i - 30), i + value.length + 30).replace(/\n/g, ' ');
}

// ---------------------------------------------------------------------------
// API-driven cross-check: does each live number appear on the page WITH a unit?
// Drift-tolerant numeric matching (values move between API read and render).
// ---------------------------------------------------------------------------
function apiCrossCheck(pg, api, tokens, intTokens) {
  const checks = [];
  const push = (field, rawValue, expected, opts = {}) => {
    if (rawValue === null || rawValue === undefined || !Number.isFinite(rawValue)) return;
    if (!expected) return;
    const dec = (expected.num.toString().split('.')[1] || '').length;
    const tolPct = opts.tolPct !== undefined ? opts.tolPct : 0.02;
    const tol = Math.max(Math.pow(10, -dec), Math.abs(expected.num) * tolPct, opts.tempTight ? 2.5 : 1.0);
    const tolRaw = Math.max(1.0, Math.abs(rawValue) * tolPct);
    // BEST match within tolerance — first-match would grab a neighbouring KPI
    // (e.g. "31.49" for expected "32" at tol 1). Preference order:
    // (1) unit-adjacent tokens before unitless ones (a bare "48" core count
    //     must not win over a real "49.6 W"), (2) smallest |diff|.
    // Expected-display numeric first; then the raw API value (a page showing
    // the raw MB figure instead of the GiB tier still gets named).
    const best = (cand, target, t) => {
      let m = null, bd = Infinity, bu = -1;
      for (const x of cand) {
        const d = Math.abs(x.num - target);
        if (d > t) continue;
        const u = x.hasUnit ? 1 : 0;
        if (u > bu || (u === bu && d < bd)) { bu = u; bd = d; m = x; }
      }
      return m;
    };
    let match = best([...tokens, ...intTokens], expected.num, tol);
    if (!match) match = best([...tokens, ...intTokens], rawValue, tolRaw);
    if (!match) {
      checks.push({ field, value: rawValue, expected: expected.display, found: false, note: 'value not visible on this page (informational)' });
      return;
    }
    const entry = {
      field, value: rawValue, expected: expected.display, found: true,
      unitPresent: match.hasUnit, pageToken: match.tok,
      around: match.ctx.replace(/\n/g, ' ').slice(0, 90),
    };
    if (!match.hasUnit && opts.requireUnit !== false) {
      entry.defect = {
        kind: 'missing_unit', severity: 'high', value: match.tok,
        evidence: `${field}=${rawValue} → expected "${expected.display}"; page shows "${match.tok}" without unit (ctx: ${entry.around})`,
      };
    }
    checks.push(entry);
  };

  if (pg === 'overview' || pg === 'usage') {
    const t = api.overview?.today;
    if (t) {
      push('overview.today.total_tokens', t.total_tokens, compactToken(t.total_tokens));
      push('overview.today.input_tokens', t.input_tokens, compactToken(t.input_tokens));
      push('overview.today.output_tokens', t.output_tokens, compactToken(t.output_tokens));
      push('overview.today.cached_tokens', t.cached_tokens, compactToken(t.cached_tokens));
      push('overview.today.request_count', t.request_count, compactToken(t.request_count), { requireUnit: false });
    }
  }
  if (pg === 'system') {
    const gpus = api.system?.system?.gpus || [];
    gpus.forEach((g, i) => {
      push(`gpus[${i}].mem_used_mb`, g.mem_used_mb, compactMem(g.mem_used_mb));
      push(`gpus[${i}].mem_free_mb`, g.mem_free_mb, compactMem(g.mem_free_mb));
      push(`gpus[${i}].mem_total_mb`, g.mem_total_mb, compactMem(g.mem_total_mb));
      push(`gpus[${i}].mem_percent`, g.mem_percent, pct(g.mem_percent));
      push(`gpus[${i}].temp_c`, g.temp_c,
        g.temp_c === null ? null : { display: `${Math.round(g.temp_c)} °C`, num: g.temp_c, unit: '°C' },
        { tempTight: true });
      push(`gpus[${i}].power_w`, g.power_w,
        g.power_w === null ? null : { display: `${floorStr(g.power_w, 2)} W`, num: g.power_w, unit: 'W' },
        { tolPct: 0.15 }); // GPU power swings hard under load changes between reads
      push(`gpus[${i}].mem_clock_mhz`, g.mem_clock_mhz,
        g.mem_clock_mhz === null ? null
          : (g.mem_clock_mhz >= 1000
            ? { display: `${floorStr(g.mem_clock_mhz / 1000, 2)} GHz`, num: g.mem_clock_mhz / 1000, unit: 'GHz' }
            : { display: `${floorStr(g.mem_clock_mhz, 2)} MHz`, num: g.mem_clock_mhz, unit: 'MHz' }));
    });
    const cpu = api.system?.system?.cpu;
    if (cpu) push('system.cpu.percent', cpu.percent, pct(cpu.percent));
    const mem = api.system?.system?.mem;
    if (mem) {
      push('system.mem.used_mb', mem.used_mb, compactMem(mem.used_mb));
      push('system.mem.available_mb', mem.available_mb, compactMem(mem.available_mb));
      push('system.mem.percent', mem.percent, pct(mem.percent));
    }
  }
  return checks;
}

// ---------------------------------------------------------------------------
// main
// ---------------------------------------------------------------------------
(async () => {
  const report = {
    generated_at: new Date().toISOString(),
    base_url: BASE,
    tag: args.tag || '',
    viewports: VIEWPORTS.map(([w, h]) => `${w}x${h}`),
    pages: [],
  };

  // API snapshot for the cross-check (one read; values drift — matching is loose)
  const api = {};
  try {
    api.overview = await (await fetch(`${BASE}/api/v1/overview`)).json();
    api.system = await (await fetch(`${BASE}/api/v1/system`)).json();
  } catch (e) {
    console.error('API snapshot failed (cross-check degraded):', e.message);
  }

  const browser = await chromium.launch({ headless: !args.headed });
  const context = await browser.newContext({ deviceScaleFactor: 1 });
  const page = await context.newPage();
  page.setDefaultTimeout(20000);

  const absDivTexts = () => page.evaluate(() => {
    const out = [];
    for (const d of document.querySelectorAll('div')) {
      const cs = getComputedStyle(d);
      if ((cs.position === 'absolute' || cs.position === 'fixed') &&
          cs.display !== 'none' && cs.visibility !== 'hidden' && cs.opacity !== '0') {
        const t = (d.textContent || '').trim();
        if (t.length > 2) out.push(t.slice(0, 220));
      }
    }
    return out;
  });

  try {
    for (const [w, h] of VIEWPORTS) {
      await page.setViewportSize({ width: w, height: h });
      for (const pg of PAGES) {
        await page.goto(`${BASE}/${pg}`, { waitUntil: 'load' });
        await page.waitForFunction(() => {
          const m = document.querySelector('main.content');
          return !!m && m.children.length > 0 && (document.body.innerText || '').length > 40;
        }, null, { timeout: 15000 }).catch(() => {});
        await page.evaluate(() => document.fonts.ready);
        await new Promise(r => setTimeout(r, 2200));

        const nodes = await page.evaluate(SCRAPE_JS);
        const tokens = extractDecimalTokens(nodes);
        const intTokens = extractIntegerTokens(nodes);
        const { defects, inventory } = auditNodes(nodes, tokens);

        // chart tooltip sweep: hover canvases; tooltip divs = absolute-div
        // texts that appear/change vs the pre-hover baseline (ECharts renders
        // the tooltip OUTSIDE canvas.parentElement).
        const tooltipTexts = [];
        if (pg === 'system' || pg === 'usage') {
          const baseline = new Set(await absDivTexts());
          const canvases = await page.$$('canvas');
          for (const c of canvases) {
            const box = await c.boundingBox();
            if (!box || box.width < 50) continue;
            for (let i = 1; i <= 12; i++) {
              await page.mouse.move(box.x + (box.width * i) / 13, box.y + box.height * 0.55);
              await new Promise(r => setTimeout(r, 70));
              for (const t of await absDivTexts()) {
                if (!baseline.has(t) && /[0-9]/.test(t) && !tooltipTexts.includes(t)) tooltipTexts.push(t);
              }
            }
          }
        }
        const tipTokens = extractDecimalTokens(tooltipTexts.map(t => ({ text: t, ctx: t, tag: 'tooltip' })));
        const tipAudit = auditNodes(tooltipTexts.map(t => ({ text: t, ctx: t, tag: 'tooltip' })), tipTokens);
        for (const d of tipAudit.defects) d.kind = 'tooltip.' + d.kind;
        defects.push(...tipAudit.defects);
        // tooltip percent-series without %: "GPU 利用率95" (ECharts default
        // tooltip renders raw series values; §10 mandates formatPercent etc.)
        const PERCENT_SERIES_RE = /(利用率|占用率|命中率|覆盖率|比率|率)\s*(-?\d[\d,]*)\b(?!\s*%)/g;
        const pctNoUnit = new Set();
        for (const t of tooltipTexts) {
          for (const m of t.matchAll(PERCENT_SERIES_RE)) pctNoUnit.add(m[0].replace(/\s+/g, ' ').trim());
        }
        if (pctNoUnit.size > 0) {
          defects.push({
            kind: 'tooltip.percent_no_unit', severity: 'medium',
            evidence: [...pctNoUnit].slice(0, 6).join(' ; ') + ' — percent series values without % in chart tooltip (§10 semantic formatter)',
          });
        }

        // API-driven unit-presence cross-check
        const apiChecks = apiCrossCheck(pg, api, tokens, intTokens);
        for (const c of apiChecks) {
          if (c.defect) defects.push(c.defect);
        }

        // overview-specific: request_count compaction (§2.3)
        if (pg === 'overview' && api.overview?.today) {
          const rc = api.overview.today.request_count;
          if (typeof rc === 'number' && rc >= 1000) {
            const full = rc.toLocaleString('en-US');
            const compact = compactToken(rc);
            const bodyText = nodes.map(n => n.text).join(' ');
            const hasCompact = compact && new RegExp(
              compact.display.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).test(bodyText);
            const hasRaw = bodyText.includes(full) || new RegExp(`\\b${rc}\\b`).test(bodyText);
            if (hasRaw && !hasCompact) {
              defects.push({
                kind: 'request_count_raw', severity: 'high',
                evidence: `today.request_count=${rc}: page shows raw "${full}" without compact "${compact.display}" (§2.3 formatRequestCount)`,
              });
            }
          }
        }

        const shotName = `${TAG}${pg}-${w}x${h}.png`;
        await page.screenshot({ path: path.join(OUT, shotName) });
        report.pages.push({
          page: pg, viewport: `${w}x${h}`, screenshot: shotName,
          textNodeCount: nodes.length,
          defectCount: defects.length,
          defects, inventory, tooltipCount: tooltipTexts.length,
          tooltips: tooltipTexts.slice(0, 6),
          apiChecks,
        });
        const high = defects.filter(d => d.severity === 'high').length;
        console.log(`  ${pg} ${w}x${h}: nodes=${nodes.length} defects=${defects.length} (high=${high}) tooltips=${tooltipTexts.length} -> ${shotName}`);
      }
    }
  } finally {
    await browser.close();
  }

  const allDefects = report.pages.flatMap(p => p.defects.map(d => ({ ...d, page: p.page, vp: p.viewport })));
  report.summary = {
    totalDefects: allDefects.length,
    high: allDefects.filter(d => d.severity === 'high').length,
    medium: allDefects.filter(d => d.severity === 'medium').length,
    low: allDefects.filter(d => d.severity === 'low').length,
    byKind: allDefects.reduce((acc, d) => { acc[d.kind] = (acc[d.kind] || 0) + 1; return acc; }, {}),
  };
  const reportPath = path.join(OUT, `${TAG}report.json`);
  fs.writeFileSync(reportPath, JSON.stringify(report, null, 1));
  console.log('');
  console.log('== v105-format-audit summary ==');
  console.log(JSON.stringify(report.summary, null, 1));
  console.log('report: ' + reportPath);
  if (args.strict && report.summary.high > 0) process.exit(1);
})().catch(err => { console.error('FATAL:', err); process.exit(1); });