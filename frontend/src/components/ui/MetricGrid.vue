<script setup lang="ts">
// MetricGrid — Phase 1.5 spec §3:KPI 指标网格。
// 契约:props { cols?; mdCols?(默认 3); smCols?(默认 2) }。
// cols 双形态(与概览代理 TodaySummary 对齐):
// - number:宽屏(≥1280)列数,中/移动取 mdCols/smCols;
// - { wide, medium, mobile } 对象:三断点列数一次给齐(此时忽略 mdCols/smCols)。
// - grid 轨道一律 repeat(n, minmax(0, 1fr)),每格 min-width:0(spec §4);
// - 禁止奇数孤行:格数不被列数整除时由调用方补占位或选整除列数
//   (概览/用量 6 指标:宽 6=1 行、中 3=2 行、移动 2=3 行,全断点整除);
// - 断点列数经 CSS 变量传入,媒体查询切换。
import { computed } from 'vue'

export interface MetricGridCols {
  /** 宽屏(≥1280)列数。 */
  wide: number
  /** 中屏(768–1279)列数。 */
  medium: number
  /** 移动(<768)列数。 */
  mobile: number
}

const props = withDefaults(
  defineProps<{
    /** 宽屏(≥1280)列数;或三断点列数对象 { wide, medium, mobile }。 */
    cols?: number | MetricGridCols
    /** 中屏(768–1279)列数,默认 3(cols 为对象时被忽略)。 */
    mdCols?: number
    /** 移动(<768)列数,默认 2(cols 为对象时被忽略)。 */
    smCols?: number
  }>(),
  { cols: 6, mdCols: 3, smCols: 2 },
)

const gridVars = computed<Record<string, string>>(() => {
  const c = props.cols
  if (typeof c === 'object' && c !== null) {
    return {
      '--mg-cols': String(c.wide),
      '--mg-cols-md': String(c.medium),
      '--mg-cols-sm': String(c.mobile),
    }
  }
  return {
    '--mg-cols': String(c),
    '--mg-cols-md': String(props.mdCols),
    '--mg-cols-sm': String(props.smCols),
  }
})
</script>

<template>
  <div class="metric-grid" :style="gridVars">
    <slot />
  </div>
</template>

<style scoped>
.metric-grid {
  display: grid;
  grid-template-columns: repeat(var(--mg-cols, 6), minmax(0, 1fr));
  gap: var(--sp-4);
  min-width: 0;
}
.metric-grid > * {
  min-width: 0; /* 每格 min-width:0(spec §3/§4) */
}
@media (max-width: 1279px) {
  .metric-grid {
    grid-template-columns: repeat(var(--mg-cols-md, 3), minmax(0, 1fr));
  }
}
@media (max-width: 767px) {
  .metric-grid {
    grid-template-columns: repeat(var(--mg-cols-sm, 2), minmax(0, 1fr));
    gap: var(--sp-3);
  }
}
</style>