// v105r2-audit-lib.mjs - in-page layout audit shared by the v1.0.5 R2 matrix
// (extracted verbatim from scripts/v105-shots.mjs AUDIT_JS so the round-1 and
// round-2 matrices measure identical metrics; do not edit one without the
// other unless the metric change is intentional).
export const AUDIT_JS = `(() => {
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
