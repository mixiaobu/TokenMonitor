<script setup lang="ts">
// MiniTrend — 系统页内嵌单指标趋势图(Phase 6 §5.2/§5.3/§5.4 精修):
// 180px 直折线图(animation:false),时间窗口由父级控制(同一分区多图表共用一组
// 5m/15m/1h SegmentedControl),REST 历史 + SSE 实时追加(use-metric-buffer;
// 缺口断线、不补 0,§D9)。序列身份键 uuid 优先(重枚举清缓冲,§D4)。
// option 为依赖主题色板的 computed → 换肤自动重传 TrendChart(§3)。
import { computed, onMounted, toRef, watch } from 'vue'
import TrendChart from '@/components/ui/TrendChart.vue'
import { useChartTheme } from '@/composables/useChartTheme'
import type { SystemStatus } from '@/api/types'
import { currentMetricValue, useMetricBuffer, type SystemMetric } from './use-metric-buffer'
import { buildTrendOption, type TrendOptionConfig, type TrendWindow } from './trend-utils'

const props = withDefaults(
  defineProps<{
    system: SystemStatus
    metric: SystemMetric
    /** gpu_* 指标必传(序列身份键取 uuid);cpu/mem 指标省略。 */
    gpuIndex?: number
    win: TrendWindow
    name: string
    colorKey: 'decode' | 'prefill'
    unit?: TrendOptionConfig['unit']
  }>(),
  { unit: 'pct' },
)

const palette = useChartTheme()

const metricRef = toRef(props, 'metric')
const winRef = toRef(props, 'win')
const gpuRef = computed(() => (props.metric.startsWith('gpu_') ? props.gpuIndex : undefined))
/** 序列身份键:同 index 换 UUID(重枚举)也算新序列 → 清缓冲不混串(§D4)。 */
const gpuKeyRef = computed(() => {
  if (!props.metric.startsWith('gpu_')) return 'none'
  const g = props.system.gpus.find((x) => x.index === props.gpuIndex)
  return g ? `${g.index}:${g.uuid ?? g.name ?? 'unknown'}` : 'nogpu'
})

const { points, loading, error, reload, append } = useMetricBuffer({
  metricRef,
  windowRef: winRef,
  gpuRef,
  gpuKeyRef,
})

onMounted(() => {
  void reload()
})

// SSE system 事件驱动:collected_at 推进 → 追加当前序列实时点(mergePoints 按 ts 去重)
watch(
  () => props.system.collected_at,
  (ts) => {
    if (!ts) return
    append(ts, currentMetricValue(props.system, props.metric, props.gpuIndex))
  },
)

const option = computed(() =>
  buildTrendOption(palette.value, points.value, {
    name: props.name,
    color: (p) => p[props.colorKey],
    unit: props.unit,
  }),
)
</script>

<template>
  <div class="mini-trend">
    <p v-if="error" class="mini-error">
      {{ error }}
      <button type="button" class="btn btn-secondary" @click="reload">重试</button>
    </p>
    <TrendChart :option="option" :loading="loading" height="180px" />
  </div>
</template>

<style scoped>
.mini-trend {
  min-width: 0;
}
.mini-error {
  display: flex;
  align-items: center;
  gap: var(--sp-3);
  margin: 0 0 var(--sp-2);
  font-size: var(--fs-aux);
  color: var(--danger);
}
</style>