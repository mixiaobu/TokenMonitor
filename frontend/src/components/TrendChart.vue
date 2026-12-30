<script setup lang="ts">
// TrendChart — Phase 1.5 spec §3 契约:<TrendChart :option :height? :onResize?>
// 行为契约:
// - 初始化在 nextTick 且容器有非零尺寸后;容器零尺寸(v-show 隐藏/路由未激活)时
//   延迟到 ResizeObserver 报告非零尺寸再 init,避免 0×0 canvas;
// - ResizeObserver 监听容器尺寸立即 resize(并回调 onResize);
// - 隐藏→显示(v-show/路由切回/document 恢复可见)时主动 resize + 补投暂存 option;
// - 线系列 connectNulls 未显式设置时强制 false(数据缺口不连线);
// - option 变化 → setOption(notMerge:false, lazyUpdate:true) 增量更新,刷新不整图重建;
//   series/yAxis 数量减少时对该组件 replaceMerge,防旧序列残留;
// - 绘图频率限制(v1.0.2 契约 §8):可见且已初始化时 setOption 节流 ≤500ms——
//   首次变化立即投(前沿),窗口内的后续变化只更新待投槽、窗口结束补投最新(尾部必刷,
//   不丢最后一次更新);隐藏/零尺寸期间暂存不计时,恢复(尺寸就绪/可见)立即直显最新;
// - 主题切换:父级以 computed(依赖 useChartTheme(),themeEpoch 驱动)重传新 option,
//   本组件不感知主题,colors 部分随 option 重建(spec §3「主题重取色」);
// - document.hidden 时暂停 setOption(暂存),恢复可见一次性刷新;
// - defineExpose({ resize }) 供父级在特殊时序主动调用。
import { BarChart, LineChart } from 'echarts/charts'
import { GridComponent, LegendComponent, MarkLineComponent, TooltipComponent } from 'echarts/components'
import { init, use, type ECharts, type SetOptionOpts } from 'echarts/core'
import { CanvasRenderer } from 'echarts/renderers'
import { nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'

use([LineChart, BarChart, GridComponent, TooltipComponent, LegendComponent, MarkLineComponent, CanvasRenderer])

const props = withDefaults(
  defineProps<{
    option: Record<string, any>
    height?: string
    loading?: boolean
    /** resize 完成回调(容器尺寸变化/主动 resize 后触发)。 */
    onResize?: () => void
  }>(),
  { height: '280px', loading: false },
)

const el = ref<HTMLDivElement | null>(null)

let chart: ECharts | null = null
let ro: ResizeObserver | null = null
let prevSeriesCount = 0
let prevYAxisCount = 0
let pendingOption: Record<string, any> | null = null
/** 有尚未应用到图表的 option(图表未创建或页面隐藏期间)。 */
let optionDirty = false
/** setOption 节流窗口定时器(null = 窗口空闲);窗口内新 option 只更新 pendingOption。 */
let throttleTimer: ReturnType<typeof setTimeout> | null = null
/** 节流窗口(ms):绘图频率上限 = 每窗口至多 1 次 setOption + 1 次尾部补投。 */
const THROTTLE_MS = 500

function hasSize(): boolean {
  return !!el.value && el.value.clientWidth > 0 && el.value.clientHeight > 0
}

function yAxisAsArray(o: Record<string, any>): unknown[] {
  if (Array.isArray(o.yAxis)) return o.yAxis
  return o.yAxis ? [o.yAxis] : []
}

/** 线系列缺口不连线(spec §3):调用方未显式设置 connectNulls 时强制 false。 */
function enforceConnectNulls(opt: Record<string, any>): Record<string, any> {
  if (!Array.isArray(opt.series)) return opt
  const series = opt.series.map((s: Record<string, any>) =>
    s && s.type === 'line' && s.connectNulls === undefined ? { ...s, connectNulls: false } : s,
  )
  return { ...opt, series }
}

function applyOption(opt: Record<string, any>) {
  if (!chart) return
  const prepared = enforceConnectNulls(opt)
  const series = Array.isArray(prepared.series) ? prepared.series : []
  const yAxis = yAxisAsArray(prepared)
  const replaceMerge: string[] = []
  if (series.length < prevSeriesCount) replaceMerge.push('series')
  if (yAxis.length < prevYAxisCount) replaceMerge.push('yAxis')
  prevSeriesCount = series.length
  prevYAxisCount = yAxis.length
  const setOpts: SetOptionOpts = { notMerge: false, lazyUpdate: true }
  if (replaceMerge.length > 0) setOpts.replaceMerge = replaceMerge
  chart.setOption({ ...prepared, animation: false }, setOpts)
}

/** 丢弃待投 option 与节流定时器(恢复路径立即应用最新 option 后调用,防陈旧补投)。 */
function resetOptionThrottle() {
  if (throttleTimer !== null) {
    clearTimeout(throttleTimer)
    throttleTimer = null
  }
}

/**
 * 节流提交 option:窗口空闲 → 立即应用(前沿,保首条实时性)并开启窗口;
 * 窗口内 → 仅更新待投槽,窗口结束补投最新(尾部必刷)。
 * 前置条件:图表已初始化且页面可见(否则调用方走暂存路径)。
 */
function scheduleOption(opt: Record<string, any>) {
  pendingOption = opt
  optionDirty = true
  if (throttleTimer !== null) return // 窗口进行中:尾部补投时自然取到最新待投 option
  pendingOption = null
  optionDirty = false
  applyOption(opt)
  throttleTimer = setTimeout(() => {
    throttleTimer = null
    if (!optionDirty || !pendingOption || !chart || document.hidden) return
    const opt1 = pendingOption
    pendingOption = null
    optionDirty = false
    applyOption(opt1)
  }, THROTTLE_MS)
}

/**
 * 同步图表状态:容器非零尺寸且未初始化 → init 并应用待投 option;
 * 已有 option 待投 → 应用(并丢弃节流窗口,该路径要求立即直显最新);否则 resize。
 * 每次调用后触发 onResize 回调。
 */
function syncChart() {
  if (!chart) {
    if (!hasSize()) return // 等待 ResizeObserver 报告非零尺寸
    chart = init(el.value as HTMLDivElement, undefined, { renderer: 'canvas' })
  }
  if (optionDirty) {
    resetOptionThrottle() // 立即直显最新,窗口内残余的补投不再需要
    const opt = pendingOption ?? props.option
    pendingOption = null
    optionDirty = false
    applyOption(opt)
  } else {
    chart.resize()
  }
  props.onResize?.()
}

function onVisibilityChange() {
  if (!document.hidden) {
    // 恢复可见:主动 resize + 补投暂存 option(若有)
    optionDirty = true
    syncChart()
  }
}

onMounted(async () => {
  await nextTick()
  if (!el.value) return
  optionDirty = true // 首帧 option 待投
  ro = new ResizeObserver(() => {
    syncChart()
  })
  ro.observe(el.value)
  syncChart() // 容器已有非零尺寸则立即 init+应用
  document.addEventListener('visibilitychange', onVisibilityChange)
})

watch(
  () => props.option,
  (opt) => {
    if (document.hidden) {
      pendingOption = opt
      optionDirty = true
      return
    }
    if (!chart) {
      // 容器仍零尺寸:暂存,待 ResizeObserver 非零回调时应用
      pendingOption = opt
      optionDirty = true
      return
    }
    scheduleOption(opt)
  },
)

/** 供父级主动触发 resize(特殊时序,如自定义 tab 切换)。 */
function resize() {
  syncChart()
}

defineExpose({ resize })

onBeforeUnmount(() => {
  document.removeEventListener('visibilitychange', onVisibilityChange)
  if (throttleTimer !== null) {
    clearTimeout(throttleTimer)
    throttleTimer = null
  }
  ro?.disconnect()
  ro = null
  chart?.dispose()
  chart = null
})
</script>

<template>
  <div
    ref="el"
    class="trend-chart"
    :class="{ 'is-loading': loading }"
    :style="{ height }"
    role="img"
    aria-label="趋势图"
  />
</template>

<style scoped>
.trend-chart {
  width: 100%;
  max-width: 100%;
  min-width: 0;
  transition: opacity 140ms ease;
}
.trend-chart.is-loading {
  opacity: 0.55;
}
</style>
