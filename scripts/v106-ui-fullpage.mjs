// v1.0.6 Agent E 补拍:设置页整页 fullPage 浅/深 2 张(浏览器 1440×900)。
// 与 G 的视口矩阵(scripts/v106-ui-shots.mjs)互补:fullPage 覆盖整页高度。
// 主题走服务端权威:PUT /settings appearance.theme → SSE settings_changed →
// document.documentElement[data-theme];拍前 waitForFunction 等标记落定 + 2.5s 沉降。
// 用法:node scripts/v106-ui-fullpage.mjs [base](默认 http://127.0.0.1:9413)
// 输出:shots/v106-ui/native960/v106ui-settings-fullpage-d1440x900-<theme>.png
import { chromium } from 'file:///C:/Users/mixiaobu/Desktop/ai/LlamaMonitor/TokenMonitor/frontend/node_modules/playwright/index.mjs'
import { writeFileSync } from 'node:fs'

const BASE = process.argv[2] || 'http://127.0.0.1:9413'
const OUT = 'C:/Users/mixiaobu/Desktop/ai/LlamaMonitor/TokenMonitor/shots/v106-ui/native960'
const W = 1440
const H = 900

const browser = await chromium.launch({ args: ['--disable-gpu'] })
const manifest = []

async function shootTheme(theme) {
  const file = `v106ui-settings-fullpage-d${W}x${H}-${theme}.png`
  for (let attempt = 1; attempt <= 3; attempt++) {
    const ctx = await browser.newContext({ viewport: { width: W, height: H }, deviceScaleFactor: 1 })
    try {
      const page = await ctx.newPage()
      await page.goto(BASE + '/settings', { waitUntil: 'domcontentloaded' })
      // 服务端权威主题:PUT 后等 [data-theme] 落定(SSE settings_changed 驱动)
      await page.evaluate((t) => {
        return fetch('/api/v1/settings', {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ appearance: { theme: t } }),
        }).then((r) => r.ok)
      }, theme)
      await page.waitForFunction(
        (t) => document.documentElement.dataset.theme === t,
        theme,
        { timeout: 10000 },
      )
      await page.waitForTimeout(2500) // 图表/字体/SSE 沉降
      const iw = await page.evaluate(() => window.innerWidth)
      if (iw !== W) throw new Error(`innerWidth=${iw} != ${W}`)
      await page.screenshot({ path: `${OUT}/${file}`, fullPage: true })
      manifest.push({ name: file, viewport: `${W}x${H}`, fullPage: true, theme, innerWidth: iw, attempts: attempt })
      console.log('shot', file, 'innerWidth', iw, 'attempts', attempt)
      return
    } catch (e) {
      console.log('retry', file, attempt, String(e.message).split('\n')[0])
      await new Promise((r) => setTimeout(r, 800 * attempt))
    } finally {
      await ctx.close().catch(() => {})
    }
  }
  throw new Error('fullPage shot failed after retries: ' + file)
}

try {
  for (const theme of ['light', 'dark']) await shootTheme(theme)
} finally {
  await browser.close().catch(() => {})
}
writeFileSync(`${OUT}/fullpage-manifest.json`, JSON.stringify(manifest, null, 2))
console.log('done:', manifest.length, 'shots')