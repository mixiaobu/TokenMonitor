// v1.0.6 Agent G 阶段3 截图矩阵(任务书 §验收 + 主代理手机规范裁定)。
// 用法:
//   node scripts/v106-ui-shots.mjs after        当前树前端(vite 7785 → 9191 真实数据)
//   node scripts/v106-ui-shots.mjs before       v1.0.5 基线(9191 内嵌前端),仅手机集重拍
// 手机规范集:360×800 / 390×844 / 412×915 主集(dsf=2);320×568 极窄边界(仅浅色);
// 768×1024 平板桶(文件名标 tablet,不混入手机集);430×932 仅 Pro Max 边界(本脚本不拍)。
// 拍前断言 window.innerWidth == 目标宽(防视口锁陷阱);manifest 记录视口/dsf/innerWidth。
// 桌面矩阵 9 档 + 1440 深色 + Windows DPI/浏览器缩放模拟(125/150/175% = 视口=1440/z、dsf=z)。
// 渲染器偶发崩溃:单 shot 3 次重试(每次新建上下文)。
import { chromium } from 'file:///C:/Users/mixiaobu/Desktop/ai/LlamaMonitor/TokenMonitor/frontend/node_modules/playwright/index.mjs'
import { writeFileSync } from 'node:fs'

const MODE = process.argv[2] === 'before' ? 'before' : 'after'
const BASE = MODE === 'before' ? 'http://127.0.0.1:9191' : 'http://localhost:7785'
const TAG = MODE
const OUT = 'C:/Users/mixiaobu/Desktop/ai/LlamaMonitor/TokenMonitor/shots/v106-ui'

const PAGES = [
  ['overview', '/overview'],
  ['usage', '/usage'],
  ['system', '/system'],
  ['settings', '/settings'],
]
const MOBILE_MAIN = [
  [360, 800],
  [390, 844],
  [412, 915],
]
const MOBILE_EDGE = [320, 568]
const TABLET = [768, 1024]
const DESKTOP_MATRIX = [
  [960, 640],
  [1024, 768],
  [1280, 720],
  [1280, 860],
  [1366, 768],
  [1440, 900],
  [1536, 864],
  [1920, 1080],
  [2560, 1440],
]
const ZOOM = [1.25, 1.5, 1.75] // Windows DPI / 浏览器缩放模拟:CSS 视口=物理/z,dsf=z

const browser = await chromium.launch({
  args: ['--disable-gpu', '--js-flags=--max-old-space-size=2048'],
})
const manifest = []

async function shootOne(path, file, w, h, dsf, dark) {
  const ctx = await browser.newContext({ viewport: { width: w, height: h }, deviceScaleFactor: dsf })
  try {
    const page = await ctx.newPage()
    if (dark) await page.emulateMedia({ colorScheme: 'dark' })
    await page.goto(BASE + path, { waitUntil: 'domcontentloaded' })
    await page.waitForTimeout(2800)
    const iw = await page.evaluate(() => window.innerWidth)
    if (iw !== w) manifest.push({ name: file, warn: `innerWidth=${iw} != target=${w}` })
    await page.screenshot({ path: `${OUT}/${file}.png`, fullPage: false })
    manifest.push({ name: file, viewport: `${w}x${h}`, dsf, innerWidth: iw })
    console.log('shot', file, 'innerWidth', iw)
  } finally {
    await ctx.close().catch(() => {})
  }
}

async function withRetry(label, fn) {
  for (let i = 0; i < 3; i++) {
    try {
      return await fn()
    } catch (e) {
      console.log('retry', label, i, String(e.message).split('\n')[0])
      await new Promise(r => setTimeout(r, 800 * (i + 1)))
    }
  }
  throw new Error('shot failed after retries: ' + label)
}

async function shoot(path, file, w, h, dsf, dark) {
  await withRetry(file, () => shootOne(path, file, w, h, dsf, dark))
}

async function ensureSystemMode(page) {
  const btn = page.locator('.theme-btn')
  if ((await btn.count()) === 0) return // 基线移动顶栏无主题按钮:靠 emulateMedia
  for (let i = 0; i < 3; i++) {
    const title = await btn.getAttribute('title').catch(() => null)
    if (title && title.includes('跟随系统')) return
    await btn.click()
    await page.waitForTimeout(300)
  }
}

if (MODE === 'after') {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 900 }, deviceScaleFactor: 1 })
  const page = await ctx.newPage()
  await page.goto(BASE + '/overview', { waitUntil: 'domcontentloaded' })
  await page.waitForTimeout(2000)
  await ensureSystemMode(page)
  await ctx.close()
  console.log('theme mode -> system')
}

if (MODE === 'before') {
  for (const [w, h] of MOBILE_MAIN) {
    for (const theme of ['light', 'dark']) {
      for (const [pname, path] of PAGES) {
        await shoot(path, `v106ui-before-${pname}-m${w}x${h}-dsf2-${theme}`, w, h, 2, theme === 'dark')
      }
    }
  }
  for (const [pname, path] of PAGES) {
    await shoot(path, `v106ui-before-${pname}-m320x568-dsf2-light`, MOBILE_EDGE[0], MOBILE_EDGE[1], 2, false)
    await shoot(path, `v106ui-before-${pname}-t768x1024-light`, TABLET[0], TABLET[1], 1, false)
  }
} else {
  for (const [w, h] of DESKTOP_MATRIX) {
    for (const [pname, path] of PAGES) {
      await shoot(path, `v106ui-after-${pname}-d${w}x${h}-light`, w, h, 1, false)
    }
  }
  for (const [pname, path] of PAGES) {
    await shoot(path, `v106ui-after-${pname}-d1440x900-dark`, 1440, 900, 1, true)
  }
  for (const z of ZOOM) {
    const w = Math.round(1440 / z)
    const h = Math.round(900 / z)
    await shoot('/overview', `v106ui-after-overview-d${w}x${h}-z${Math.round(z * 100)}`, w, h, z, false)
  }
  for (const [pname, path] of [
    ['overview', '/overview'],
    ['settings', '/settings'],
  ]) {
    await shoot(path, `v106ui-after-${pname}-land844x390-dsf2-light`, 844, 390, 2, false)
  }
  for (const [w, h] of MOBILE_MAIN) {
    for (const theme of ['light', 'dark']) {
      for (const [pname, path] of PAGES) {
        await shoot(path, `v106ui-after-${pname}-m${w}x${h}-dsf2-${theme}`, w, h, 2, theme === 'dark')
      }
    }
  }
  for (const [pname, path] of PAGES) {
    await shoot(path, `v106ui-after-${pname}-m320x568-dsf2-light`, MOBILE_EDGE[0], MOBILE_EDGE[1], 2, false)
    await shoot(path, `v106ui-after-${pname}-t768x1024-light`, TABLET[0], TABLET[1], 1, false)
  }
  // 窗口连续拖动改变大小:逐步改视口,记录横向溢出(scrollWidth > innerWidth)
  {
    const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1 })
    const page = await ctx.newPage()
    await page.goto(BASE + '/overview', { waitUntil: 'domcontentloaded' })
    await page.waitForTimeout(2500)
    const widths = [1440, 1280, 1100, 960, 820, 768, 640, 540, 430, 390, 360, 320]
    for (const w of widths) {
      await page.setViewportSize({ width: w, height: 900 })
      await page.waitForTimeout(500)
      const m = await page.evaluate(() => ({
        iw: window.innerWidth,
        sw: document.scrollingElement.scrollWidth,
      }))
      manifest.push({
        name: `resize-${w}`,
        viewport: String(w),
        innerWidth: m.iw,
        scrollWidth: m.sw,
        overflow: m.sw > m.iw,
      })
      console.log('resize', w, 'innerWidth', m.iw, 'scrollWidth', m.sw, m.sw > m.iw ? 'OVERFLOW' : 'ok')
    }
    await ctx.close()
  }
}

await browser.close()
writeFileSync(`${OUT}/manifest-${TAG}.json`, JSON.stringify(manifest, null, 2))
console.log('done', TAG, 'manifest entries', manifest.length)