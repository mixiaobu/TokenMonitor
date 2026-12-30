<script setup lang="ts">
// 今日小时趋势(Phase 3 冻结文档 §6.2):GET /api/v1/usage/hourly?date=YYYY-MM-DD。
// 堆叠柱(输入/输出,颜色令牌与 Token 趋势一致 --chart-input/--chart-output);
// cached ⊆ input,不单独堆叠(tooltip 内单列缓存值,避免重复计数)。
// 容错(任务验收):后端端点尚未上线(404)→ unavailable 占位文案;空数据 → 「暂无数据」;
// 不白屏、不抛错。实现方式与 UsageTrendChart 一致(ui/TrendChart + baseBarOption + useChartTheme)。
import { computed } from 'vue'
import TrendChart from '@/components/ui/TrendChart.vue'
import EmptyState from '@/components/ui/EmptyState.vue'
import { useMobile } from '@/composables/useMobile'
import { baseBarOption } from '@/utils/chart-defaults'
import { useChartTheme } from '@/composables/useChartTheme'
import { formatExactInteger, formatTokenUsageAxis } from '@/utils/format'
import { fmtHourLabel } from './format'
import type { HourlyBucket } from '@/api/types'

const props = defineProps<{
  buckets: HourlyBucket[]
  loading: boolean
  /** 端点不可用(404/未上线):显示占位文案,不渲染图表。 */
  unavailable: boolean
  /** 占位文案(默认:后端未上线 usage/hourly)。 */
  unavailableText?: string
}>()

const isMobile = useMobile()
const palette = useChartTheme()

const option = computed<Record<string, any>>(() => {
  // 引用 palette.value:主题切换 → 重算 option → TrendChart 增量 setOption
  const p = palette.value
  const base = baseBarOption()
  const labels = props.buckets.map((b) => fmtHourLabel(b.hour))
  const totals = props.buckets.map((b) => b.input_tokens + b.output_tokens)

  return {
    ...base,
    animation: false,
    legend: {
      show: true,
      top: 0,
      right: 0,
      icon: 'circle',
      itemWidth: 10,
      itemHeight: 10,
      itemGap: 12,
      textStyle: { fontSize: 11, color: p.text2 },
    },
    grid: { ...(base.grid ?? {}), top: 32, left: 4, right: 8, containLabel: true },
    xAxis: {
      ...(base.xAxis ?? {}),
      type: 'category',
      boundaryGap: true,
      data: labels,
      axisLabel: {
        ...(base.xAxis?.axisLabel ?? {}),
        interval: 'auto',
        hideOverlap: true,
      },
    },
    yAxis: {
      ...(base.yAxis ?? {}),
      type: 'value',
      axisLabel: {
        ...(base.yAxis?.axisLabel ?? {}),
        formatter: (v: number) => formatTokenUsageAxis(v),
      },
    },
    tooltip: {
      ...(base.tooltip ?? {}),
      trigger: 'axis',
      confine: true,
      triggerOn: 'mousemove|click|mousewheel',
      formatter: (params: unknown) => {
        const arr = Array.isArray(params) ? params : [params]
        if (arr.length === 0) return ''
        const first = arr[0] as { dataIndex?: number; axisValue?: string }
        const idx = first.dataIndex ?? 0
        const b = props.buckets[idx]
        const rows = arr
          .map((it) => {
            const row = it as { marker?: string; seriesName?: string; value?: number }
            return (
              '<div style="display:flex;align-items:center;gap:6px;min-width:150px;">' +
              `<span>${row.marker ?? ''}</span>` +
              `<span style="flex:1;color:${p.text2};">${row.seriesName ?? ''}</span>` +
              `<span style="font-variant-numeric:tabular-nums;">${formatExactInteger(row.value)}</span>` +
              '</div>'
            )
          })
          .join('')
        // 附加行:缓存(输入子集)/请求数/合计——缓存不堆叠进柱,避免重复计数。
        const extra =
          b === undefined
            ? ''
            : '<div style="display:flex;align-items:center;gap:6px;min-width:150px;margin-top:4px;">' +
              `<span style="flex:1;color:${p.text2};">缓存(含于输入)</span>` +
              `<span style="font-variant-numeric:tabular-nums;">${formatExactInteger(b.cached_tokens)}</span>` +
              '</div>' +
              '<div style="display:flex;align-items:center;gap:6px;min-width:150px;">' +
              `<span style="flex:1;color:${p.text2};">请求数</span>` +
              `<span style="font-variant-numeric:tabular-nums;">${formatExactInteger(b.requests)}</span>` +
              '</div>'
        const total =
          '<div style="display:flex;align-items:center;gap:6px;min-width:150px;margin-top:4px;padding-top:4px;border-top:1px solid ' +
          p.border +
          ';">' +
          `<span style="flex:1;">合计</span>` +
          `<span style="font-variant-numeric:tabular-nums;font-weight:600;">${formatExactInteger(totals[idx] ?? 0)}</span>` +
          '</div>'
        return `<div style="font-weight:600;margin-bottom:4px;">${first.axisValue ?? ''}</div>` + rows + extra + total
      },
    },
    series: [
      {
        name: '输入',
        type: 'bar',
        stack: 'tokens',
        barWidth: '60%',
        barMaxWidth: 28,
        data: props.buckets.map((b) => b.input_tokens),
        itemStyle: { color: p.input },
      },
      {
        name: '输出',
        type: 'bar',
        stack: 'tokens',
        barWidth: '60%',
        barMaxWidth: 28,
        data: props.buckets.map((b) => b.output_tokens),
        itemStyle: { color: p.output, borderRadius: [2, 2, 0, 0] },
      },
    ],
  }
})

const isEmpty = computed(() => !props.loading && !props.unavailable && props.buckets.length === 0)
const chartHeight = computed(() => (isMobile.value ? '220px' : '280px'))
</script>

<template>
  <div class="hourly-wrap" :class="{ 'is-loading': props.loading && !isEmpty && !props.unavailable }">
    <EmptyState
      v-if="props.unavailable"
      :text="props.unavailableText ?? '小时趋势暂不可用:后端尚未提供 usage/hourly 端点'"
    />
    <TrendChart v-else-if="!isEmpty" :option="option" :height="chartHeight" />
    <EmptyState v-else text="今日暂无小时数据" />
  </div>
</template>

<style scoped>
.hourly-wrap {
  width: 100%;
  min-width: 0;
  transition: opacity 140ms ease;
}

.hourly-wrap.is-loading {
  opacity: 0.55;
}
</style>