<script setup lang="ts">
// ExactValue — 紧凑数值的精确值交互（唯一实现）。
// 主显示 = 紧凑值：slot 优先，其次 format 函数引用（如 formatTokenUsage），默认 formatTokenUsage。
// 桌面悬停/聚焦、手机点击弹出 body 级 fixed 浮层，展示 formatExactInteger(value) + 单位
// （如 "156,684,392 Token"）。浮层 Teleport 到 body：不受父容器 overflow/transform 裁切；
// 按浮层实测宽高做视口边界翻转与水平收敛；点击其他区域/滚动/Esc 关闭；深浅主题适配
//（全部 CSS 变量）。禁止用 title 属性冒充移动端支持。
// 虚线收敛：默认无下划线（正文干净）；hover/focus-visible 才显示点线下划线 + help 光标；
// 下划线用透明边框占位，出现/消失不引发布局位移。tabindex/键盘可达保留。
import { computed, nextTick, onBeforeUnmount, ref } from 'vue'
import { formatExactInteger, formatTokenUsage, type NumericInput } from '@/utils/format'

const props = withDefaults(
  defineProps<{
    /** 原始数值（number/bigint/数字字符串；null → —）。 */
    value: NumericInput
    /** 紧凑显示函数引用（formatTokenUsage 等）；未提供 slot 时用它计算主显示。默认 formatTokenUsage。 */
    format?: (n: NumericInput) => string
    /** 精确值单位后缀（如 Token / 次）；空串只展示千位分隔整数。 */
    exactUnit?: string
    /** 渲染元素：span（默认）或 button（原生键盘可达）。 */
    as?: 'span' | 'button'
  }>(),
  { format: undefined, exactUnit: '', as: 'span' },
)

/** 浮层文本：千位分隔整数 + 单位（如 "156,684,392 Token"）。 */
const exactText = computed(() => {
  const base = formatExactInteger(props.value)
  if (base === '—') return '—'
  return props.exactUnit ? `${base} ${props.exactUnit}` : base
})

/** 未提供 slot 时的主显示兜底：format 函数 → 默认 formatTokenUsage。 */
const fallbackText = computed(() => (props.format ?? formatTokenUsage)(props.value))

const anchor = ref<HTMLElement | null>(null)
const pop = ref<HTMLElement | null>(null)
const open = ref(false)
const pos = ref({ x: 0, y: 0, place: 'top' as 'top' | 'bottom' })

let cleanup: (() => void) | null = null
/** 最近一次触摸 pointerdown 时刻：移动端浏览器会补发兼容 mouseenter/leave，
 *  不抑制则点按 = mouseenter 开 + click 关相互抵消，浮层永远不显示。 */
let lastTouchAt = 0

const TOUCH_GUARD_MS = 700
/** 浮层与视口边缘的最小间距。 */
const EDGE_GAP = 8

function isFromTouch(): boolean {
  return Date.now() - lastTouchAt < TOUCH_GUARD_MS
}

/**
 * 按浮层实测宽高定位：上方放不下（锚点顶到视口顶）→ 翻到下方；
 * 水平以锚点中心对齐，收敛到视口内（留 EDGE_GAP）。浮层 transform: translateX(-50%)，
 * left 即中心点。极窄视口（浮层比视口宽）时退化为锚点中心与最小间距的较大者。
 */
function place() {
  const a = anchor.value
  if (!a) return
  const r = a.getBoundingClientRect()
  const pr = pop.value?.getBoundingClientRect()
  const w = pr?.width ?? 0
  const h = pr?.height ?? 0
  const vw = window.innerWidth
  const halfW = w / 2
  const minX = halfW + EDGE_GAP
  const maxX = Math.max(vw - halfW - EDGE_GAP, minX)
  const x = Math.min(Math.max(r.left + r.width / 2, minX), maxX)
  const below = r.top - h - EDGE_GAP < 0
  pos.value = { x, y: below ? r.bottom + 6 : r.top - 6, place: below ? 'bottom' : 'top' }
}

function show() {
  if (open.value) return
  open.value = true
  // 浮层渲染后再实测定位（jsdom/SSR 下 getBoundingClientRect 为 0 也不报错）。
  void nextTick().then(() => {
    if (open.value) place()
  })
  // 外部关闭：指针按下于组件与浮层之外、滚动（含内部容器捕获）、Esc；resize 时重定位。
  const onDown = (e: MouseEvent) => {
    const t = e.target as Element | null
    if (t && (t.closest('.exact-value') || t.closest('.exact-pop'))) return
    hide()
  }
  const onScroll = () => hide()
  const onKey = (e: KeyboardEvent) => {
    if (e.key === 'Escape') hide()
  }
  const onResize = () => {
    if (open.value) place()
  }
  window.addEventListener('mousedown', onDown, true)
  window.addEventListener('wheel', onScroll, { passive: true, capture: true })
  window.addEventListener('scroll', onScroll, { passive: true, capture: true })
  window.addEventListener('keydown', onKey)
  window.addEventListener('resize', onResize)
  cleanup = () => {
    window.removeEventListener('mousedown', onDown, true)
    window.removeEventListener('wheel', onScroll, { capture: true })
    window.removeEventListener('scroll', onScroll, { capture: true })
    window.removeEventListener('keydown', onKey)
    window.removeEventListener('resize', onResize)
  }
}

function hide() {
  if (!open.value) return
  open.value = false
  cleanup?.()
  cleanup = null
}

function toggle() {
  if (open.value) hide()
  else show()
}

function onMouseEnter() {
  if (!isFromTouch()) show()
}

function onMouseLeave() {
  if (!isFromTouch()) hide()
}

function onPointerDown(e: PointerEvent) {
  if (e.pointerType === 'touch') lastTouchAt = Date.now()
}

function onKeydown(e: KeyboardEvent) {
  // span 无原生激活键，Enter/Space 手动切换；button 原生触发 click，避免双触发。
  if (props.as !== 'button' && (e.key === 'Enter' || e.key === ' ')) {
    e.preventDefault()
    toggle()
  }
}

onBeforeUnmount(hide)
</script>

<template>
  <component
    :is="props.as"
    ref="anchor"
    class="exact-value"
    :type="props.as === 'button' ? 'button' : undefined"
    tabindex="0"
    @pointerdown="onPointerDown"
    @mouseenter="onMouseEnter"
    @mouseleave="onMouseLeave"
    @focus="show"
    @blur="hide"
    @click="toggle"
    @keydown="onKeydown"
  >
    <slot>{{ fallbackText }}</slot>
  </component>
  <Teleport to="body">
    <div
      v-if="open"
      ref="pop"
      class="exact-pop"
      :class="`exact-pop--${pos.place}`"
      :style="{ left: `${pos.x}px`, top: `${pos.y}px` }"
      role="tooltip"
    >
      {{ exactText }}
    </div>
  </Teleport>
</template>

<style scoped>
.exact-value {
  /* 默认无下划线、无 help 光标；透明下边框占位，hover/focus 显现时不位移布局 */
  border-bottom: 1px solid transparent;
}
.exact-value:hover,
.exact-value:focus-visible {
  cursor: help;
  border-bottom: 1px dotted var(--text-3);
}
.exact-value:focus-visible {
  outline: 2px solid var(--brand);
  outline-offset: 2px;
  border-radius: var(--r-btn, 4px);
}
/* as="button" 时重置按钮默认外观，保持与 span 一致的紧凑文本样式。 */
button.exact-value {
  font: inherit;
  color: inherit;
  padding: 0;
  background: none;
}
</style>

<style>
/* 浮层 Teleport 到 body：必须全局样式（scoped 不作用到 body 子树）。 */
.exact-pop {
  position: fixed;
  z-index: var(--z-toast, 100);
  max-width: 260px;
  transform: translateX(-50%);
  padding: 6px 10px;
  background: var(--bg-surface);
  color: var(--text-1);
  border: 1px solid var(--border);
  border-radius: var(--r-btn, 4px);
  box-shadow: var(--shadow-pop);
  font-size: var(--fs-aux, 12.5px);
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
  pointer-events: none;
}
.exact-pop--top {
  transform: translate(-50%, -100%);
}
.exact-pop--bottom {
  transform: translate(-50%, 0);
}
</style>
