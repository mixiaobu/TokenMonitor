<script setup lang="ts">
// 用量趋势(合并图):堆叠柱(输入深/输出浅,颜色读 spec §1 图表令牌
// --chart-input/--chart-output);缓存复用含于输入内部,不单独堆叠。
// 粒度由后端按范围自动决定(契约 usage/trend:today/yesterday/custom≤2 天→hour,
// 其余→day),前端按返回 granularity 渲染轴标签。
// 系列:输入 Token、输出 Token(指标切换 全部/输入/输出/缓存复用 由父级传入 metric);
// option 构造在 ./usageTrendOption.ts(纯函数可单测,含 formatter 接线与未来桶「未发生」策略);
// 本组件只负责容器/高度/空态。
// 未来桶判定时刻用服务器域 now(useServerNow:Date.now() − serverTimeOffsetMs;
// ≥30s 定时 + SSE 事件 + offset 重校准驱动,跨小时无新数据也推进;客户端时钟不参与)。
// 单图表单 tooltip:confine:true 防窄屏溢出,定位仅依赖本容器。
// 全部时间桶必须可见(手机也要能看到 21:00/22:00/23:00 的柱):横轴标签由 hideOverlap 抽稀,柱不裁切;
// 容器 width:100% + min-width:0,canvas 宽==容器宽由 ui TrendChart 的 ResizeObserver 保证。
// 高度:桌面 300px(design-system §4 用量趋势)/ 移动 220px(200–240)。
// 触摸:zrender 将 touchstart 映射为 mousemove/mousedown、touchend 映射为 mouseup(+click),
// tooltip 默认 triggerOn 即支持点按查看;confine:true 防窄屏 tooltip 溢出容器。
import { computed } from 'vue'
import TrendChart from '@/components/ui/TrendChart.vue'
import EmptyState from '@/components/ui/EmptyState.vue'
import { useMobile } from '@/composables/useMobile'
import { useChartTheme } from '@/composables/useChartTheme'
import { useServerNow } from '@/composables/useServerNow'
import { buildUsageTrendOption, type UsageTrendMetric } from './usageTrendOption'
import type { TrendPoint } from '@/api/types'

const props = defineProps<{
  points: TrendPoint[]
  granularity: string
  loading: boolean
  /** 指标切换:全部/输入/输出/缓存复用(父级 UsageView 持有)。 */
  metric?: UsageTrendMetric
}>()

const isMobile = useMobile()
const palette = useChartTheme()
const serverNow = useServerNow()

const option = computed<Record<string, any>>(() => {
  // 引用 palette.value / serverNow.value:主题切换或时间推进 → 重算 option → 增量 setOption
  return buildUsageTrendOption({
    points: props.points,
    granularity: props.granularity,
    palette: palette.value,
    now: serverNow.value,
    metric: props.metric,
  })
})

const isEmpty = computed(() => !props.loading && props.points.length === 0)
const chartHeight = computed(() => (isMobile.value ? '220px' : 'var(--chart-bar-h)'))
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
