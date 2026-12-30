// TokenMonitor Phase 1.5 自动化布局检测(Playwright,系统 Chrome)
// 用法:
//   node scripts/layout-test/layout.mjs [--base=http://127.0.0.1:7765] [--quick]
//   node scripts/layout-test/layout.mjs --mobile-shots [--base=...]
// (在 frontend/ 目录下运行;playwright 解析自 frontend/node_modules)
// 检查:横向溢出(scrollWidth)、元素超视口/祖先裁切、canvas==容器宽、
//       移动端底部导航固定且不遮末项、交互元素不与导航重叠。
// 场景注入:page.route 拦截 /api/**,对 JSON 响应做字段改写;engine-offline 用
//       捕获的真实 SSE 帧模板做字符串替换后 fulfill。
// 输出:shots/layout-report.json;失败截图 shots/layout-failures/*.png。
import { chromium } from 'playwright'
import fs from 'node:fs'
import path from 'node:path'

const args = Object.fromEntries(
  process.argv.slice(2).map((a) => {
    const m = a.match(/^--([^=]+)(?:=(.*))?$/)
    if (!m) return [a, true]
    // Normalize hyphenated CLI flags to camelCase keys so --final-shots / --mobile-shots
    // match the args.finalShots / args.mobileShots reads below (was silently falling
    // through to the full matrix because "final-shots" != "finalShots").
    const key = m[1].replace(/-([a-z])/g, (_, c) => c.toUpperCase())
    return [key, m[2] ?? true]
  }),
)
const BASE = args.base ?? 'http://127.0.0.1:7765'
const QUICK = !!args.quick
const MOBILE_SHOTS = !!args.mobileShots
const FINAL_SHOTS = !!args.finalShots
const ROOT = path.resolve(import.meta.dirname, '..', '..', '..')
const FAIL_DIR = path.join(ROOT, 'shots', 'layout-failures')
const SHOT_DIR = path.join(ROOT, 'shots', 'layout-mobile')
fs.mkdirSync(FAIL_DIR, { recursive: true })
fs.mkdirSync(SHOT_DIR, { recursive: true })

const VPS = [
  [320, 568], [360, 800], [375, 812], [390, 844], [393, 852], [412, 915],
  [430, 932], [500, 900], [600, 900], [768, 1024], [820, 1180], [1024, 768],
  [1280, 720], [1366, 768], [1440, 900], [1920, 1080],
]
const QUICK_VPS = [[390, 844], [768, 1024], [1440, 900]]
const PAGES = ['/overview', '/usage', '/system', '/settings']
const PAGE_READY = {
  '/overview': 'canvas',
  // /usage 趋势图为条件渲染(UsageTrendChart: v-if="!isEmpty",空数据→EmptyState.empty-state)。
  // no-requests 场景下 canvas 仅在 loading 瞬间存在、随后被 .empty-state 取代,只等 canvas 会
  // 与"加载→空态"切换竞态而偶发超时。改等 canvas 或 .empty-state(任一即就绪),确定性且
  // 不影响其它场景(默认/长数字等 canvas 恒在,.empty-state 不出现)。
  '/usage': 'canvas, .empty-state',
  '/system': 'canvas',
  '/settings': 'input, select, button',
}

// ---------------- 场景注入 ----------------
function rewriteNumbers(obj) {
  if (Array.isArray(obj)) return obj.map(rewriteNumbers)
  if (obj && typeof obj === 'object') {
    const out = {}
    for (const [k, v] of Object.entries(obj)) {
      if (typeof v === 'number') {
        if (/total_tokens/i.test(k)) out[k] = 1234567890
        else if (/input_tokens/i.test(k)) out[k] = 987654321
        else if (/output_tokens/i.test(k)) out[k] = 123456789
        else if (/cached_tokens/i.test(k)) out[k] = 12345678
        else if (/requests|request_count/i.test(k)) out[k] = 123456
        else if (/avg|decode|tok_s/i.test(k)) out[k] = 1234.5
        else out[k] = v
      } else out[k] = rewriteNumbers(v)
    }
    return out
  }
  return obj
}
function rewriteModel(obj) {
  if (Array.isArray(obj)) return obj.map(rewriteModel)
  if (obj && typeof obj === 'object') {
    const out = {}
    for (const [k, v] of Object.entries(obj)) {
      if (typeof v === 'string' && /model/i.test(k) && v.length > 0) {
        out[k] = 'LongModelNameBenchmark-ExtremelyLongIdentifier-ForOverflowTesting-9000'
      } else out[k] = rewriteModel(v)
    }
    return out
  }
  return obj
}
function emptyLists(obj) {
  if (Array.isArray(obj)) return []
  if (obj && typeof obj === 'object') {
    const out = {}
    for (const [k, v] of Object.entries(obj)) out[k] = emptyLists(v)
    return out
  }
  return obj
}
function dualConc(obj) {
  if (Array.isArray(obj)) return obj.map(dualConc)
  if (obj && typeof obj === 'object') {
    const out = {}
    for (const [k, v] of Object.entries(obj)) {
      if (typeof v === 'number' && /concurrency|running|active/i.test(k)) out[k] = 2
      else out[k] = dualConc(v)
    }
    return out
  }
  return obj
}

async function installScenario(page, scenario, sseTemplate) {
  if (scenario === 'engine-offline') {
    await page.route('**/api/**/events**', async (route) => {
      const body = sseTemplate ? sseTemplate.replaceAll('"online":true', '"online":false') : ''
      await route.fulfill({
        status: 200,
        headers: { 'content-type': 'text/event-stream', 'cache-control': 'no-cache' },
        body,
      })
    })
    return
  }
  if (!scenario || scenario === 'default') return
  const fn = {
    'long-numbers': rewriteNumbers,
    'long-model': rewriteModel,
    'no-requests': emptyLists,
    'dual-concurrency': dualConc,
  }[scenario]
  if (!fn) return
  await page.route('**/api/**', async (route) => {
    const req = route.request()
    if (req.url().includes('/events')) return route.continue()
    const resp = await fetch(req.url(), { headers: { accept: req.headers().accept ?? '*/*' } })
    const ct = resp.headers.get('content-type') ?? ''
    if (!ct.includes('json')) return route.continue()
    try {
      const json = await resp.json()
      await route.fulfill({ status: 200, headers: { 'content-type': ct }, body: JSON.stringify(fn(json)) })
    } catch {
      await route.continue()
    }
  })
}

// ---------------- 页内检测 ----------------
const AUDIT_JS = `(() => {
  const de = document.documentElement
  const issues = []
  const vw = window.innerWidth, vh = window.innerHeight
  const push = (kind, el, extra) => {
    let p = [], n = el
    while (n && n !== document.body && p.length < 4) {
      const id = n.id ? '#' + n.id : ''
      const cl = (typeof n.className === 'string' ? n.className.split(' ')[0] : '') ? '.' + n.className.split(' ')[0] : ''
      p.unshift(n.tagName.toLowerCase() + id + cl)
      n = n.parentElement
    }
    issues.push({ kind, selector: p.join(' > '), ...(extra || {}) })
  }
  // 1. 文档级横向溢出
  const ov = {
    docScroll: de.scrollWidth, docClient: de.clientWidth,
    bodyScroll: document.body.scrollWidth, innerWidth: vw,
  }
  if (de.scrollWidth > de.clientWidth + 1 || document.body.scrollWidth > de.clientWidth + 1) {
    push('document-overflow', de, { scrollWidth: de.scrollWidth, clientWidth: de.clientWidth })
    // 找出最宽的元素
    let widest = null
    for (const el of document.querySelectorAll('*')) {
      const r = el.getBoundingClientRect()
      if (r.width > de.clientWidth + 1 && (!widest || r.width > widest.w)) widest = { el, w: r.width }
    }
    if (widest) {
      const r = widest.el.getBoundingClientRect()
      push('widest-element', widest.el, { width: r.width, clientWidth: de.clientWidth })
    }
  }
  // 2. 元素超视口 + 祖先裁切
  const keySel = 'canvas, button, a, input, select, table, th, td, [class*="metric"], [class*="segment"], [class*="panel"], [class*="chart"], [class*="tile"], [class*="row"], [class*="nav"]'
  for (const el of document.querySelectorAll(keySel)) {
    const r = el.getBoundingClientRect()
    if (r.width === 0 || r.height === 0) continue
    const cs = getComputedStyle(el)
    if (cs.visibility === 'hidden' || cs.display === 'none') continue
    if (r.right > vw + 1 || r.left < -1) {
      push('viewport-overflow', el, { right: Math.round(r.right), left: Math.round(r.left), vw })
    }
    let n = el.parentElement
    while (n && n !== document.body) {
      const ncs = getComputedStyle(n)
      if (/(hidden|clip)/.test(ncs.overflowX)) {
        const nr = n.getBoundingClientRect()
        if (r.right > nr.right + 1 || r.left < nr.left - 1) {
          push('ancestor-clipped', el, { elRight: Math.round(r.right), ancRight: Math.round(nr.right) })
          break
        }
      }
      n = n.parentElement
    }
  }
  // 3. canvas 与容器宽度
  for (const cv of document.querySelectorAll('canvas')) {
    const cr = cv.getBoundingClientRect()
    const parent = cv.parentElement
    if (!parent) continue
    const pw = parent.clientWidth
    if (Math.abs(cr.width - pw) > 2 && cr.width > 0) {
      push('canvas-width-mismatch', cv, { canvas: Math.round(cr.width), parent: pw })
    }
  }
  // 4. 移动端底部导航
  const nav = document.querySelector('.mobnav')
  if (nav && vw < 768) {
    const nr = nav.getBoundingClientRect()
    if (nr.bottom > vh + 1 || nr.top < 0 || nr.height < 40) push('mobnav-bad-position', nav, { top: Math.round(nr.top), bottom: Math.round(nr.bottom), vh })
    // 滚到最底后末项不被遮挡
    window.scrollTo(0, document.body.scrollHeight)
    const main = document.querySelector('main')
    if (main && main.lastElementChild) {
      const lr = main.lastElementChild.getBoundingClientRect()
      if (lr.bottom > nr.top + 1) push('content-under-nav', main.lastElementChild, { lastBottom: Math.round(lr.bottom), navTop: Math.round(nr.top) })
    }
    // 交互元素不与导航重叠
    for (const el of document.querySelectorAll('button, a, input, select')) {
      if (el.closest('.mobnav')) continue
      const r = el.getBoundingClientRect()
      if (r.width === 0) continue
      if (r.bottom > nr.top + 1 && r.top < nr.bottom - 1 && r.right > nr.left && r.left < nr.right) {
        push('overlap-nav', el, { top: Math.round(r.top), navTop: Math.round(nr.top) })
      }
    }
    window.scrollTo(0, 0)
  }
  return { vw, vh, scroll: ov, issues: issues.slice(0, 40) }
})()`

async function readyPage(page, route) {
  const sel = PAGE_READY[route]
  await page.waitForSelector(`main ${sel}`, { timeout: 15000 })
  await page.waitForTimeout(1200)
  await page.waitForFunction(() => {
    const cvs = [...document.querySelectorAll('canvas')]
    return cvs.length === 0 || cvs.every((c) => c.getBoundingClientRect().width > 0)
  }, { timeout: 8000 }).catch(() => {})
}

async function setTheme(page, theme) {
  // Set data-theme directly on <html>: robust across all viewports. The header
  // theme button can be hidden/collapsed on narrow screens, and the layout audit
  // only needs the dark/light CSS token set applied (tokens.css keys off
  // [data-theme]); clicking through the UI is verified separately in acceptance.
  await page.evaluate((t) => document.documentElement.setAttribute('data-theme', t), theme)
  await page.waitForTimeout(250)
  const cur = await page.evaluate(() => document.documentElement.getAttribute('data-theme') ?? 'light')
  return cur === theme
}

// ---------------- 主流程 ----------------
const browser = await chromium.launch({ headless: true })
const report = { base: BASE, startedAt: new Date().toISOString(), results: [], notRun: [] }

// 捕获 SSE 帧模板(供 engine-offline 场景):读首个数据块后即中止。
// SSE 流不会结束,page.goto+body() 会一直等到 load 超时而拿不到模板;
// 改用 Node fetch + ReadableStream reader 读到第一块(含完整 hello+snapshot)即 cancel。
let sseTemplate = ''
{
  const ctrl = new AbortController()
  const timer = setTimeout(() => ctrl.abort(), 8000)
  try {
    const resp = await fetch(`${BASE}/api/v1/events`, { signal: ctrl.signal })
    const reader = resp.body.getReader()
    const { value } = await reader.read()
    if (value) sseTemplate = new TextDecoder().decode(value)
    await reader.cancel().catch(() => {})
  } catch { /* 流未结束/超时:放弃模板 */ } finally {
    clearTimeout(timer)
  }
}
if (!sseTemplate) report.notRun.push('engine-offline 场景:SSE 帧模板捕获失败')

const vps = QUICK ? QUICK_VPS : VPS
const scenarios = QUICK ? ['default', 'long-numbers'] : ['default', 'long-numbers', 'long-model', 'no-requests', 'dual-concurrency', 'engine-offline']

if (FINAL_SHOTS) {
  // 终审交付:四页 × 390×844 / 768×1024 / 1440×900(浅色)+ 390/1440 深色概览
  const OUT = path.join(ROOT, 'shots', 'phase1.5')
  fs.mkdirSync(OUT, { recursive: true })
  const jobs = []
  for (const [w, h] of [[390, 844], [768, 1024], [1440, 900]]) {
    for (const route of PAGES) jobs.push([w, h, route, 'light'])
  }
  jobs.push([390, 844, '/overview', 'dark'], [1440, 900, '/overview', 'dark'])
  for (const [w, h, route, theme] of jobs) {
    const ctx = await browser.newContext({ viewport: { width: w, height: h } })
    const page = await ctx.newPage()
    await page.goto(BASE + route, { waitUntil: 'domcontentloaded' })
    await readyPage(page, route)
    await setTheme(page, theme)
    const name = `${w}x${h}${route.replace('/', '-')}-${theme}`
    await page.screenshot({ path: path.join(OUT, `${name}.png`), fullPage: true })
    console.log('shot', name)
    await ctx.close()
  }
  console.log('final shots done ->', OUT)
  await browser.close()
  process.exit(0)
}

if (MOBILE_SHOTS) {
  for (const [w, h] of [[390, 844]]) {
    for (const route of PAGES) {
      for (const theme of ['light', 'dark']) {
        const ctx = await browser.newContext({ viewport: { width: w, height: h } })
        const page = await ctx.newPage()
        await page.goto(BASE + route, { waitUntil: 'domcontentloaded' })
        await readyPage(page, route)
        await setTheme(page, theme)
        const name = `m-${w}x${h}${route.replace('/', '-')}-${theme}`
        await page.screenshot({ path: path.join(SHOT_DIR, `${name}-1-firstview.png`) })
        await page.evaluate(() => window.scrollTo(0, Math.round((document.body.scrollHeight - window.innerHeight) / 2)))
        await page.waitForTimeout(400)
        await page.screenshot({ path: path.join(SHOT_DIR, `${name}-2-mid.png`) })
        await page.evaluate(() => window.scrollTo(0, document.body.scrollHeight))
        await page.waitForTimeout(400)
        await page.screenshot({ path: path.join(SHOT_DIR, `${name}-3-bottom.png`) })
        await page.evaluate(() => window.scrollTo(0, 0))
        await page.waitForTimeout(200)
        await page.screenshot({ path: path.join(SHOT_DIR, `${name}-4-full.png`), fullPage: true })
        await ctx.close()
      }
    }
  }
  console.log('mobile shots done ->', SHOT_DIR)
  await browser.close()
  process.exit(0)
}

let run = 0
for (const [w, h] of vps) {
  for (const route of PAGES) {
    for (const theme of QUICK ? ['light'] : ['light', 'dark']) {
      for (const scenario of scenarios) {
        if (scenario === 'engine-offline' && !sseTemplate) continue
        if (route === '/settings' && scenario !== 'default' && scenario !== 'long-model') continue
        run++
        const ctx = await browser.newContext({ viewport: { width: w, height: h } })
        const page = await ctx.newPage()
        const consoleErrors = []
        page.on('console', (m) => { if (m.type() === 'error') consoleErrors.push(m.text()) })
        page.on('pageerror', (e) => consoleErrors.push(String(e)))
        await installScenario(page, scenario, sseTemplate)
        const tag = `${w}x${h}${route.replace('/', '-')}${theme}${scenario === 'default' ? '' : '-' + scenario}`
        try {
          await page.goto(BASE + route, { waitUntil: 'domcontentloaded' })
          await readyPage(page, route)
          const themeOk = await setTheme(page, theme)
          const audit = await page.evaluate(AUDIT_JS)
          const bad = audit.issues.length > 0 || consoleErrors.length > 0 || !themeOk
          report.results.push({ tag, ...audit, consoleErrors, themeOk, ok: !bad })
          if (bad) {
            await page.screenshot({ path: path.join(FAIL_DIR, `${tag}.png`), fullPage: true })
            console.log(`FAIL ${tag}: issues=${audit.issues.length} consoleErrors=${consoleErrors.length} themeOk=${themeOk}`)
            for (const i of audit.issues.slice(0, 6)) console.log('   ', i.kind, i.selector, JSON.stringify(Object.fromEntries(Object.entries(i).filter(([k]) => k !== 'kind' && k !== 'selector'))))
          } else {
            console.log(`ok   ${tag}`)
          }
        } catch (err) {
          report.results.push({ tag, ok: false, error: String(err) })
          console.log(`FAIL ${tag}: ${err}`)
          await page.screenshot({ path: path.join(FAIL_DIR, `${tag}-err.png`) }).catch(() => {})
        }
        await ctx.close()
      }
    }
  }
}
report.finishedAt = new Date().toISOString()
report.summary = {
  total: report.results.length,
  passed: report.results.filter((r) => r.ok).length,
  failed: report.results.filter((r) => !r.ok).length,
}
fs.writeFileSync(path.join(ROOT, 'shots', 'layout-report.json'), JSON.stringify(report, null, 2))
console.log(JSON.stringify(report.summary), '-> shots/layout-report.json')
await browser.close()