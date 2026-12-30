<script setup lang="ts">
// 实时推理趋势 — spec §5:Panel 包裹;头部桌面=标题左、时间范围+指标切换右;
// 移动两行:行1 标题+时间范围,行2 指标切换(独立成行,子项均分)。
// 切换控件一律 SegmentedControl(ui 契约,可换行、触控达标),禁止裸 nowrap 按钮行。
// TrendChart(ui):高度桌面 280px(design-system §4 概览主图)/ 移动 220px(200–240);
// 增量 setOption 不整图重建;缺口不连线(connectNulls:false 在 option 与组件双保险)。
// 数据流:窗口切换 GET /engine/throughput 拉历史点;SSE throughput 每秒推点入 store 环形缓冲,按 ts 去重合并。
import { computed, onMounted, ref, watch } from 'vue'
import Panel from '@/components/ui/Panel.vue'
import SegmentedControl from '@/components/ui/SegmentedControl.vue'
import TrendChart from '@/components/ui/TrendChart.vue'
import { useMobile } from '@/composables/useMobile'
import { getThroughput } from '@/api/client'
import type { ThroughputPoint } from '@/api/types'
import { useChartTheme } from '@/composables/useChartTheme'
import { buildThroughputOption, type ThroughputMode } from './throughputOption'
import { useNowTick } from '@/composables/useNowTick'
import { useOverviewData } from './useOverviewData'

const WINDOWS = [
  { label: '5 分钟', value: '5m', ms: 5 * 60 * 1000 },
  { label: '15 分钟', value: '15m', ms: 15 * 60 * 1000 },
  { label: '1 小时', value: '1h', ms: 60 * 60 * 1000 },
] as const
type WindowKey = (typeof WINDOWS)[number]['value']

const windowOptions = WINDOWS.map(w => ({ label: w.label, value: w.value }))
const modeOptions = [
  { label: '生成速度', value: 'decode' },
  { label: '输入速度', value: 'prefill' },
  { label: '对比', value: 'compare' },
]

const { throughput, engineOnline, live, streamConnected } = useOverviewData()
const palette = useChartTheme()
const now = useNowTick()
const isMobile = useMobile()

const windowKey = ref<WindowKey>('5m')
const mode = ref<ThroughputMode>('decode')
/** 当前窗口的 REST 历史点(补充 store 实时流;合并时按 ts 去重,store 点优先)。 */
const fetched = ref<ThroughputPoint[]>([])

const windowMs = computed(
  () => WINDOWS.find(w => w.value === windowKey.value)?.ms ?? 5 * 60 * 1000,
)

async function fetchWindow(): Promise<void> {
  const key = windowKey.value
  try {
    const res = await getThroughput(key)
    if (windowKey.value === key) fetched.value = res.points
  } catch {
    // 子拉取失败不阻塞整页:SSE 流是主数据源,图表退化为纯实时增量
    if (windowKey.value === key) fetched.value = []
  }
}

onMounted(fetchWindow)
watch(windowKey, fetchWindow)

/** 窗口切片:store 实时点(优先)+ REST 历史点补充,按 ts 去重升序。 */
const points = computed<ThroughputPoint[]>(() => {
  const cutoff = now.value - windowMs.value
  const fromStore = (throughput.value ?? []).filter(p => p.ts >= cutoff)
  const seen = new Set<number>(fromStore.map(p => p.ts))
  const extra = (fetched.value ?? []).filter(p => p.ts >= cutoff && !seen.has(p.ts))
  return [...fromStore, ...extra].sort((a, b) => a.ts - b.ts)
})

const option = computed(() =>
  buildThroughputOption({
    points: points.value,
    mode: mode.value,
    palette: palette.value,
    nowTs: now.value,
    windowMs: windowMs.value,
  }),
)

const chartHeight = computed(() => (isMobile.value ? '220px' : '280px'))

/** 空闲:引擎在线且不在 生成/预填充/排队(零吞吐直线 + 「当前空闲」)。 */
const idle = computed(() => {
  if (!engineOnline.value) return false
  const s = live.value?.state
  return s === 'completed' || s === 'unavailable'
})

/** 断线:SSE 连接断开;图表保留最后数据画缺口。 */
const disconnected = computed(() => !streamConnected.value)
</script>

<template>
  <Panel>
    <div class="trend-head">
      <h2 class="trend-title">实时推理趋势</h2>
      <SegmentedControl
        class="win-ctrl"
        :options="windowOptions"
        :model-value="windowKey"
        aria-label="时间窗口"
        @update:model-value="windowKey = ($event as WindowKey)"
      />
      <SegmentedControl
        class="mode-ctrl"
        :options="modeOptions"
        :model-value="mode"
        :block="isMobile"
        aria-label="吞吐指标"
        @update:model-value="mode = ($event as ThroughputMode)"
      />
    </div>

    <p v-if="disconnected" class="chart-notice danger-notice">引擎连接断开</p>
    <p v-else-if="idle" class="chart-notice">当前空闲</p>
    <TrendChart :option="option" :height="chartHeight" />
  </Panel>
</template>

<style scoped>
/* 头部:flex 可换行;桌面时间范围+指标靠右,移动指标切换独立成行 */
.trend-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px 12px;
  margin-bottom: 12px;
  min-width: 0;
}
.trend-title {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
  color: var(--text-1);
  flex: none;
}
/* 桌面:时间范围靠右,指标切换紧随其后成组;空间不足时指标切换自然换行独立成行 */
.win-ctrl {
  margin-left: auto;
}
@media (max-width: 767px) {
  /* 行1 标题+时间范围;行2 指标切换独立成行(子项均分由 SegmentedControl 契约保证) */
  .mode-ctrl {
    flex-basis: 100%;
  }
}
.chart-notice {
  margin: 0 0 6px;
  font-size: 12px;
  color: var(--text-3);
}
.danger-notice {
  color: var(--danger);
}
</style>
