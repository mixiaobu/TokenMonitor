// v105-manifest-diff.mjs - v1.0.5 contract §12 (Agent F): compare two
// v105-shots.mjs manifests (baseline v1.0.4 vs integrated v1.0.5) on the
// layout audit metrics: overflowX, wrapped button groups, controls <28px,
// clipped X text, cross-page content consistency, theme resolution.
//
// Usage (repo root):
//   node scripts\v105-manifest-diff.mjs
//   node scripts\v105-manifest-diff.mjs --baseline <json> --final <json> --out <json>
//
// Output: console summary + JSON diff report (default
// shots\v105-verify\manifest-diff-v104b-vs-v105.json). ASCII only.

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

function arg(name, dflt) {
  const i = process.argv.indexOf('--' + name);
  return i > 0 ? process.argv[i + 1] : dflt;
}
const BASELINE = path.resolve(repoRoot, arg('baseline', path.join('shots', 'v105-baseline', 'manifest.json')));
const FINAL = path.resolve(repoRoot, arg('final', path.join('shots', 'v105-final', 'manifest.json')));
const OUT = path.resolve(repoRoot, arg('out', path.join('shots', 'v105-verify', 'manifest-diff-v104b-vs-v105.json')));

function load(p) {
  const m = JSON.parse(fs.readFileSync(p, 'utf8'));
  const idx = new Map();
  for (const e of m.entries || []) idx.set(`${e.vp}|${e.page}|${e.theme}`, e);
  return { meta: m, idx };
}

function summarize(doc) {
  const entries = [...doc.idx.values()];
  const s = {
    entries: entries.length,
    overflowX: 0,
    overflowList: [],
    wrapped: 0,
    wrappedList: [],
    controlsUnder28: 0,
    controlsList: [],
    clippedXSum: 0,
    clippedXEntries: 0,
    clippedXList: [],
    consistency: (doc.meta.consistency || []).length,
    themeMismatch: 0,
  };
  for (const e of entries) {
    if ((e.overflowX || 0) > 0) {
      s.overflowX++;
      s.overflowList.push({ key: `${e.vp}|${e.page}|${e.theme}`, px: e.overflowX, top: e.offenders?.[0]?.path ?? null });
    }
    if ((e.wrappedGroups || []).length > 0) {
      s.wrapped++;
      for (const g of e.wrappedGroups) {
        s.wrappedList.push({ key: `${e.vp}|${e.page}|${e.theme}`, container: g.container, buttons: g.count, rows: g.rows });
      }
    }
    if ((e.controlCount || 0) > 0 && e.minControlH !== null && e.minControlH < 28) {
      s.controlsUnder28++;
      s.controlsList.push({ key: `${e.vp}|${e.page}|${e.theme}`, minH: e.minControlH, sample: e.controls?.[0]?.path ?? null, text: e.controls?.[0]?.text ?? null });
    }
    if ((e.clippedXCount || 0) > 0) {
      s.clippedXEntries++;
      s.clippedXSum += e.clippedXCount;
      s.clippedXList.push({ key: `${e.vp}|${e.page}|${e.theme}`, count: e.clippedXCount, samples: (e.clippedX || []).slice(0, 2).map(c => c.text) });
    }
    if (e.themeAttr && e.theme && e.themeAttr !== e.theme) s.themeMismatch++;
  }
  return s;
}

const base = summarize(load(BASELINE));
const fin = summarize(load(FINAL));

const report = {
  generated_at: new Date().toISOString(),
  baseline: BASELINE,
  final: FINAL,
  baseline_summary: base,
  final_summary: fin,
  delta: {
    overflowX: fin.overflowX - base.overflowX,
    wrapped_groups: fin.wrappedList.length - base.wrappedList.length,
    controls_under_28: fin.controlsUnder28 - base.controlsUnder28,
    clippedX_sum: fin.clippedXSum - base.clippedXSum,
    clippedX_entries: fin.clippedXEntries - base.clippedXEntries,
    consistency: fin.consistency - base.consistency,
  },
  final_remaining: {
    wrapped: fin.wrappedList,
    controls_under_28: fin.controlsList,
    clippedX: fin.clippedXList,
    overflow: fin.overflowList,
  },
};

fs.mkdirSync(path.dirname(OUT), { recursive: true });
fs.writeFileSync(OUT, JSON.stringify(report, null, 1));

const line = (name, b, f) => console.log(`${name.padEnd(22)} baseline=${String(b).padEnd(6)} final=${String(f).padEnd(6)} delta=${f - b}`);
console.log('== manifest diff (baseline v1.0.4 vs final v1.0.5) ==');
line('entries', base.entries, fin.entries);
line('overflowX>0', base.overflowX, fin.overflowX);
line('wrapped entries', base.wrapped, fin.wrapped);
line('wrapped groups', base.wrappedList.length, fin.wrappedList.length);
line('controls<28 entries', base.controlsUnder28, fin.controlsUnder28);
line('clippedX entries', base.clippedXEntries, fin.clippedXEntries);
line('clippedX sum', base.clippedXSum, fin.clippedXSum);
line('consistency', base.consistency, fin.consistency);
line('theme mismatch', base.themeMismatch, fin.themeMismatch);
console.log('');
console.log('-- final remaining wrapped groups --');
for (const w of fin.wrappedList) console.log(`  ${w.key} ${w.container} ${w.buttons} btns on ${w.rows} rows`);
console.log('-- final remaining controls <28px --');
for (const c of fin.controlsList) console.log(`  ${c.key} minH=${c.minH} ${c.sample} "${c.text}"`);
console.log('-- final clippedX (remaining) --');
for (const c of fin.clippedXList) console.log(`  ${c.key} x${c.count} ${JSON.stringify(c.samples)}`);
console.log('');
console.log(`report: ${OUT}`);
