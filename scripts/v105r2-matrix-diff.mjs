// v105r2-matrix-diff.mjs - diff two v1.0.5 R2 matrix manifest-all.json runs
// (Agent E, stage-2 after-vs-before acceptance). Aligns entries by
// vp/page/theme/state and reports metric deltas: overflowX, controlCount
// (<28px controls), clippedXCount, wrappedGroups, goto errors.
//
// Usage:
//   node scripts/v105r2-matrix-diff.mjs --before shots/v105r2-matrix/manifest-all.json `
//       --after shots/v105r2-matrix-after/manifest-all.json --out shots/v105r2-matrix-after/matrix-diff.md
// ASCII output. Exit 0 always (report generator).
import fs from 'node:fs';
import path from 'node:path';

const args = process.argv.slice(2);
const argOf = (name, dflt) => {
  const i = args.indexOf('--' + name);
  return i >= 0 && args[i + 1] && !args[i + 1].startsWith('--') ? args[i + 1] : dflt;
};
const BEFORE = argOf('before', 'shots/v105r2-matrix/manifest-all.json');
const AFTER = argOf('after', 'shots/v105r2-matrix-after/manifest-all.json');
const OUT = argOf('out', '');

// PS 5.1 Out-File -Encoding utf8 writes a BOM; strip it or JSON.parse fails.
const load = (p) => JSON.parse(fs.readFileSync(p, 'utf8').replace(/^\uFEFF/, ''));
const before = load(BEFORE);
const after = load(AFTER);
const key = (e) => `${e.vp}|${e.page}|${e.theme}|${e.state}`;
const bMap = new Map(before.entries.map((e) => [key(e), e]));
const aMap = new Map(after.entries.map((e) => [key(e), e]));

const lines = [];
lines.push('# v1.0.5 R2 matrix diff: before vs after (stage 2)');
lines.push('');
lines.push(`- before: ${BEFORE} (generated ${before.generated_at || '?'}, ${before.entries.length} entries)`);
lines.push(`- after: ${AFTER} (generated ${after.generated_at || '?'}, ${after.entries.length} entries)`);
lines.push('');

// summary table
const sumOf = (m) => ({
  total: m.entries.length,
  overflow: m.entries.filter((e) => (e.overflowX || 0) > 0).length,
  wrapped: m.entries.filter((e) => (e.wrappedGroups || []).length > 0).length,
  smallCtl: m.entries.filter((e) => (e.controlCount || 0) > 0).length,
  clipped: m.entries.filter((e) => (e.clippedXCount || 0) > 0).length,
  errors: m.entries.filter((e) => e.error).length,
});
const sb = sumOf(before);
const sa = sumOf(after);
lines.push('## Summary (before -> after)');
lines.push('');
lines.push('| metric | before | after | delta |');
lines.push('| --- | --- | --- | --- |');
for (const k of ['total', 'overflow', 'wrapped', 'smallCtl', 'clipped', 'errors']) {
  lines.push(`| ${k} | ${sb[k]} | ${sa[k]} | ${sa[k] - sb[k] >= 0 ? '+' : ''}${sa[k] - sb[k]} |`);
}
lines.push('');

// missing / extra keys
const missing = before.entries.filter((e) => !aMap.has(key(e))).map((e) => key(e));
const extra = after.entries.filter((e) => !bMap.has(key(e))).map((e) => key(e));
if (missing.length) {
  lines.push(`## Missing in after (${missing.length})`);
  for (const m of missing) lines.push(`- ${m}`);
  lines.push('');
}
if (extra.length) {
  lines.push(`## Extra in after (${extra.length})`);
  for (const m of extra) lines.push(`- ${m}`);
  lines.push('');
}

// per-entry deltas
const dOverflow = [];
const dSmall = [];
const dClip = [];
const dWrap = [];
const dErrNew = [];
const dErrFixed = [];
for (const e of after.entries) {
  const b = bMap.get(key(e));
  if (!b) continue;
  if ((e.overflowX || 0) !== (b.overflowX || 0)) {
    dOverflow.push(`${key(e)}: overflowX ${b.overflowX || 0} -> ${e.overflowX || 0}`);
  }
  if ((e.controlCount || 0) !== (b.controlCount || 0)) {
    dSmall.push(`${key(e)}: controls<28 ${b.controlCount || 0} -> ${e.controlCount || 0} (minH ${b.minControlH ?? '-'} -> ${e.minControlH ?? '-'})`);
  }
  if ((e.clippedXCount || 0) !== (b.clippedXCount || 0)) {
    dClip.push(`${key(e)}: clippedX ${b.clippedXCount || 0} -> ${e.clippedXCount || 0}`);
  }
  const bw = (b.wrappedGroups || []).length;
  const aw = (e.wrappedGroups || []).length;
  if (bw !== aw) dWrap.push(`${key(e)}: wrappedGroups ${bw} -> ${aw}`);
  if (!b.error && e.error) dErrNew.push(`${key(e)}: ${String(e.error).slice(0, 100)}`);
  if (b.error && !e.error) dErrFixed.push(`${key(e)}: was "${String(b.error).slice(0, 80)}"`);
}
const section = (title, arr) => {
  lines.push(`## ${title} (${arr.length})`);
  lines.push('');
  if (!arr.length) { lines.push('- (none)'); }
  else { for (const s of arr) lines.push(`- ${s}`); }
  lines.push('');
};
section('overflowX changes', dOverflow);
section('small-control (<28px) changes', dSmall);
section('clippedX changes', dClip);
section('wrappedGroups changes', dWrap);
section('NEW goto errors in after', dErrNew);
section('FIXED goto errors (before error -> after ok)', dErrFixed);

// wrapped classification (before's known-intentional vs unexpected)
const wrapAfter = after.entries.filter((e) => (e.wrappedGroups || []).length > 0);
lines.push(`## After wrapped entries detail (${wrapAfter.length})`);
lines.push('');
for (const e of wrapAfter) {
  for (const g of e.wrappedGroups || []) {
    lines.push(`- ${key(e)}: ${g.count}b/${g.rows}r [${g.container}]`);
  }
}
lines.push('');

const out = lines.join('\n');
if (OUT) {
  fs.mkdirSync(path.dirname(OUT), { recursive: true });
  fs.writeFileSync(OUT, out, 'utf8');
  console.log(`diff written: ${OUT}`);
} else {
  console.log(out);
}
console.log(`SUMMARY before=${JSON.stringify(sb)} after=${JSON.stringify(sa)}`);