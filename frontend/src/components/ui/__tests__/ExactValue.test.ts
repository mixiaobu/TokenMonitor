// @vitest-environment jsdom
// ExactValue 交互测试（v1.0.5 契约 §3）：悬停开/移开关/点击切换/Esc/外部 mousedown/
// 滚动关闭/视口边界翻转/水平收敛/焦点可达/触摸守卫/format 与 slot 优先级/as=button。
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createApp, h, type App } from 'vue'
import ExactValue from '../ExactValue.vue'
import { formatTokenUsage } from '@/utils/format'

type ExactValueProps = InstanceType<typeof ExactValue>['$props']

let app: App | null = null
let host: HTMLElement

function mount(props: ExactValueProps) {
  host = document.createElement('div')
  document.body.appendChild(host)
  // createApp 根 props 形参为宽松索引类型(defineProps 的 readonly 对象不满足),单点断言。
  app = createApp(ExactValue, props as unknown as Record<string, unknown>)
  app.mount(host)
}

function mountWithSlot(props: ExactValueProps, slotText: string) {
  host = document.createElement('div')
  document.body.appendChild(host)
  app = createApp({
    render: () => h(ExactValue, props, { default: () => slotText }),
  })
  app.mount(host)
}

function anchorEl(): HTMLElement {
  return host.querySelector('.exact-value') as HTMLElement
}

function popEl(): HTMLElement | null {
  return document.body.querySelector('.exact-pop')
}

/** 等待 show() 内 nextTick().then(place) 与 Vue 渲染完成。 */
const settle = (): Promise<void> =>
  new Promise((resolve) => {
    setTimeout(resolve, 0)
  })

function rect(o: Partial<DOMRect>): DOMRect {
  return {
    x: 0,
    y: 0,
    width: 0,
    height: 0,
    top: 0,
    right: 0,
    bottom: 0,
    left: 0,
    toJSON: () => ({}),
    ...o,
  } as DOMRect
}

/** 按元素类别返回固定矩形：锚点/浮层分别可控（jsdom 原生 getBoundingClientRect 全 0）。 */
function stubRects(anchorRect: DOMRect, popRect: DOMRect): void {
  vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (
    this: HTMLElement,
  ) {
    if (this.classList.contains('exact-value')) return anchorRect
    if (this.classList.contains('exact-pop')) return popRect
    return rect({})
  })
}

/** 常规锚点（视口中部偏上，浮层放上方不翻转）。 */
const midAnchor = (): DOMRect => rect({ left: 100, top: 200, width: 80, height: 16, bottom: 216, right: 180 })
const midPop = (): DOMRect => rect({ width: 160, height: 30 })

async function openByHover(): Promise<void> {
  anchorEl().dispatchEvent(new MouseEvent('mouseenter'))
  await settle()
}

beforeEach(() => {
  document.body.innerHTML = ''
})

afterEach(() => {
  app?.unmount()
  app = null
  host?.remove()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('打开与关闭', () => {
  it('悬停打开：body 级浮层显示千位分隔精确值 + 单位', async () => {
    stubRects(midAnchor(), midPop())
    mount({ value: 156684392, exactUnit: 'Token' })
    expect(popEl()).toBeNull()
    await openByHover()
    const pop = popEl()
    expect(pop).not.toBeNull()
    expect(pop?.textContent).toBe('156,684,392 Token')
    expect(pop?.getAttribute('role')).toBe('tooltip')
  })

  it('移出关闭', async () => {
    stubRects(midAnchor(), midPop())
    mount({ value: 1000, exactUnit: '次' })
    await openByHover()
    expect(popEl()).not.toBeNull()
    anchorEl().dispatchEvent(new MouseEvent('mouseleave'))
    await settle() // v-if 移除浮层是异步渲染
    expect(popEl()).toBeNull()
  })

  it('点击切换：开 → 再点关', async () => {
    stubRects(midAnchor(), midPop())
    mount({ value: 12500, exactUnit: 'Token' })
    anchorEl().dispatchEvent(new MouseEvent('click'))
    await settle()
    expect(popEl()).not.toBeNull()
    anchorEl().dispatchEvent(new MouseEvent('click'))
    await settle()
    expect(popEl()).toBeNull()
  })

  it('Esc 关闭', async () => {
    stubRects(midAnchor(), midPop())
    mount({ value: 1 })
    await openByHover()
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await settle()
    expect(popEl()).toBeNull()
  })

  it('组件与浮层之外的 mousedown 关闭；组件内 mousedown 不关闭', async () => {
    stubRects(midAnchor(), midPop())
    mount({ value: 1 })
    await openByHover()
    document.body.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    await settle()
    expect(popEl()).toBeNull()
    // 重新打开后在锚点内按下 → 不关闭（点击切换仍可用）
    await openByHover()
    anchorEl().dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    await settle()
    expect(popEl()).not.toBeNull()
  })

  it('滚动（scroll 捕获，含内部容器）关闭；wheel 关闭', async () => {
    stubRects(midAnchor(), midPop())
    mount({ value: 1 })
    await openByHover()
    document.body.dispatchEvent(new Event('scroll'))
    await settle()
    expect(popEl()).toBeNull()
    await openByHover()
    document.body.dispatchEvent(new WheelEvent('wheel', { bubbles: true }))
    await settle()
    expect(popEl()).toBeNull()
  })

  it('聚焦打开 / 失焦关闭（键盘可达）', async () => {
    stubRects(midAnchor(), midPop())
    mount({ value: 42 })
    anchorEl().focus()
    await settle()
    expect(popEl()).not.toBeNull()
    anchorEl().blur()
    await settle()
    expect(popEl()).toBeNull()
  })

  it('span 形态 Enter/Space 键切换（button 由原生 click 承担，不重复处理）', async () => {
    stubRects(midAnchor(), midPop())
    mount({ value: 7 })
    anchorEl().dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter' }))
    await settle()
    expect(popEl()).not.toBeNull()
    anchorEl().dispatchEvent(new KeyboardEvent('keydown', { key: ' ' }))
    await settle()
    expect(popEl()).toBeNull()
  })

  it('触摸守卫：touch pointerdown 后的兼容 mouseenter 不开浮层，点按（click）才开', async () => {
    stubRects(midAnchor(), midPop())
    mount({ value: 3 })
    const down = new MouseEvent('pointerdown', { bubbles: true })
    Object.defineProperty(down, 'pointerType', { value: 'touch' })
    anchorEl().dispatchEvent(down)
    anchorEl().dispatchEvent(new MouseEvent('mouseenter'))
    await settle()
    expect(popEl()).toBeNull() // 兼容 mouseenter 被抑制
    anchorEl().dispatchEvent(new MouseEvent('click'))
    await settle()
    expect(popEl()).not.toBeNull() // 点按打开
  })

  it('卸载时清理监听：unmount 后外部 mousedown 不再报错', async () => {
    stubRects(midAnchor(), midPop())
    mount({ value: 1 })
    await openByHover()
    app?.unmount()
    app = null
    document.body.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    expect(popEl()).toBeNull()
  })
})

describe('浮层定位（视口边界）', () => {
  it('锚点上方放不下 → 翻转到下方（top = 锚点底 + 6）', async () => {
    stubRects(rect({ left: 100, top: 5, width: 80, height: 16, bottom: 21, right: 180 }), midPop())
    mount({ value: 1 })
    await openByHover()
    const pop = popEl()
    expect(pop?.classList.contains('exact-pop--bottom')).toBe(true)
    expect(pop?.style.top).toBe('27px')
  })

  it('锚点上方放得下 → 显示在上方（top = 锚点顶 - 6）', async () => {
    stubRects(midAnchor(), midPop())
    mount({ value: 1 })
    await openByHover()
    const pop = popEl()
    expect(pop?.classList.contains('exact-pop--top')).toBe(true)
    expect(pop?.style.top).toBe('194px')
  })

  it('水平收敛：浮层半宽 + 8px 间距不越出视口右缘', async () => {
    vi.stubGlobal('innerWidth', 400)
    stubRects(rect({ left: 300, top: 200, width: 80, height: 16, bottom: 216, right: 380 }), midPop())
    mount({ value: 1 })
    await openByHover()
    // 中心 340 → 上限 400 - 80 - 8 = 312
    expect(popEl()?.style.left).toBe('312px')
  })

  it('resize 时重定位（窗口收窄后仍收敛）', async () => {
    vi.stubGlobal('innerWidth', 400)
    stubRects(midAnchor(), midPop())
    mount({ value: 1 })
    await openByHover()
    expect(popEl()?.style.left).toBe('140px') // 中心 140，未触边界
    // 模拟窗口变窄后锚点移出：改 stub 并触发 resize
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (
      this: HTMLElement,
    ) {
      if (this.classList.contains('exact-value'))
        return rect({ left: 360, top: 200, width: 80, height: 16, bottom: 216, right: 440 })
      if (this.classList.contains('exact-pop')) return midPop()
      return rect({})
    })
    window.dispatchEvent(new Event('resize'))
    await settle()
    expect(popEl()?.style.left).toBe('312px')
  })
})

describe('主显示与 props API', () => {
  it('无 slot 无 format：默认 formatTokenUsage 紧凑显示', () => {
    mount({ value: 999999 })
    expect(anchorEl().textContent).toBe(formatTokenUsage(999999))
  })

  it('format 函数引用：主显示 = format(value)，浮层 = 精确值', async () => {
    stubRects(midAnchor(), midPop())
    mount({ value: 12500, format: formatTokenUsage, exactUnit: 'Token' })
    expect(anchorEl().textContent).toBe('12.5 K')
    await openByHover()
    expect(popEl()?.textContent).toBe('12,500 Token')
  })

  it('slot 优先于 format', () => {
    mountWithSlot({ value: 999999, format: formatTokenUsage }, '自定义紧凑文本')
    expect(anchorEl().textContent).toBe('自定义紧凑文本')
  })

  it('exactUnit 缺省：浮层只展示千位分隔整数', async () => {
    stubRects(midAnchor(), midPop())
    mount({ value: 1234567 })
    await openByHover()
    expect(popEl()?.textContent).toBe('1,234,567')
  })

  it('value=null → 浮层「—」', async () => {
    stubRects(midAnchor(), midPop())
    mount({ value: null })
    await openByHover()
    expect(popEl()?.textContent).toBe('—')
  })

  it('as="button"：渲染 button 且 type=button', () => {
    mount({ value: 5, as: 'button' })
    const el = anchorEl()
    expect(el.tagName).toBe('BUTTON')
    expect(el.getAttribute('type')).toBe('button')
  })

  it('as="span"（默认）：渲染 span 且 tabindex=0', () => {
    mount({ value: 5 })
    const el = anchorEl()
    expect(el.tagName).toBe('SPAN')
    expect(el.getAttribute('tabindex')).toBe('0')
  })

  it('bigint 输入：精确值不受 number 精度限制', async () => {
    stubRects(midAnchor(), midPop())
    mount({ value: 12345678901234567890n, exactUnit: 'Token' })
    await openByHover()
    expect(popEl()?.textContent).toBe('12,345,678,901,234,567,890 Token')
  })
})
