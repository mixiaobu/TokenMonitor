<script setup lang="ts">
// Token 趋势:堆叠柱(输入深/输出浅,颜色读 spec §1 图表令牌 --chart-input/--chart-output)。
// 全部时间桶必须可见(手机也要能看到 21:00/22:00/23:00 的柱):横轴标签由 hideOverlap 抽稀,柱不裁切;
// 容器 width:100% + min-width:0,canvas 宽==容器宽由 ui TrendChart 的 ResizeObserver 保证。
// 高度:桌面 300px(design-system §4 用量趋势)/ 移动 220px(200–240)。
// 粒度由后端决定(契约 usage/trend),前端按返回 granularity 渲染轴标签。
// 契约 TrendPoint 仅含 input_tokens/output_tokens(cached ⊆ input),故为两层堆叠。
// 触摸:zrender 将 touchstart 映射为 mousemove/mousedown、touchend 映射为 mouseup(+click),
// tooltip 默认 triggerOn 即支持点按查看;confine:true 防窄屏 tooltip 溢出容器。
import { computed } from 'vue'
import TrendChart from '@/components/ui/TrendChart.vue'
import EmptyState from '@/components/ui/EmptyState.vue'
import { useMobile } from '@/composables/useMobile'
import { baseBarOption } from '@/utils/chart-defaults'
import { useChartTheme } from '@/composables/useChartTheme'
import { formatExactInteger, formatTokenUsageAxis } from '@/utils/format'
import { fmtBucketLabel } from './format'
import type { TrendPoint } from '@/api/types'

const props = defineProps<{
  points: TrendPoint[]
  granularity: string
  loading: boolean
}>()

const isMobile = useMobile()
const palette = useChartTheme()

const option = computed<Record<string, any>>(() => {
  // 引用 palette.value:主题切换 → 重算 option → TrendChart 增量 setOption
  const p = palette.value
  const base = baseBarOption()
  const labels = props.points.map((pt) => fmtBucketLabel(pt.ts, props.granularity))
  const totals = props.points.map((pt) => pt.input_tokens + pt.output_tokens)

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
      // 标签抽稀(hideOverlap/auto),柱数据全量渲染不裁切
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
        const total =
          '<div style="display:flex;align-items:center;gap:6px;min-width:150px;margin-top:4px;padding-top:4px;border-top:1px solid ' +
          p.border +
          ';">' +
          `<span style="flex:1;">合计</span>` +
          `<span style="font-variant-numeric:tabular-nums;font-weight:600;">${formatExactInteger(totals[idx] ?? 0)}</span>` +
          '</div>'
        return `<div style="font-weight:600;margin-bottom:4px;">${first.axisValue ?? ''}</div>` + rows + total
      },
    },
    series: [
      {
        name: '输入',
        type: 'bar',
        stack: 'tokens',
        barWidth: '60%',
        barMaxWidth: 28,
        data: props.points.map((pt) => pt.input_tokens),
        itemStyle: { color: p.input },
      },
      {
        name: '输出',
        type: 'bar',
        stack: 'tokens',
        barWidth: '60%',
        barMaxWidth: 28,
        data: props.points.map((pt) => pt.output_tokens),
        itemStyle: { color: p.output, borderRadius: [2, 2, 0, 0] },
      },
    ],
  }
})

const isEmpty = computed(() => !props.loading && props.points.length === 0)
const chartHeight = computed(() => (isMobile.value ? '220px' : '300px'))
</script>

<template>
  <div class="trend-wrap" :class="{ 'is-loading': props.loading && !isEmpty }">
    <TrendChart v-if="!isEmpty" :option="option" :height="chartHeight" />
    <EmptyState v-else text="暂无数据" />
  </div>
</template>

<style scoped>
.trend-wrap {
  width: 100%;
  min-width: 0;
  transition: opacity 140ms ease;
}

.trend-wrap.is-loading {
  opacity: 0.55;
}
</style>