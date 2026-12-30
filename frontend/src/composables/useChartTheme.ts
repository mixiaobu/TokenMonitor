// 图表主题色板 — design-system §1.2/§4:ECharts 颜色从 CSS 变量读取,主题切换时重建。
// 返回 computed 色板;依赖 themeEpoch(applyTheme/prefers-color-scheme 变化时 +1),
// 图表 option 写成 computed 并引用本色板,换肤即自动重传 TrendChart。
import { computed, type ComputedRef } from 'vue'
import { readChartColors, type ChartColors } from '@/utils/chart-defaults'
import { themeEpoch } from '@/utils/theme'

export type { ChartColors }

/** 当前主题色板(响应式):decode/prefill/input/output/grid/fillDecode/text1-3/surface/border/brand/ok/warn/danger。 */
export function useChartTheme(): ComputedRef<ChartColors> {
  return computed(() => {
    // 依赖主题变更计数,换肤时重算(读取 CSS 变量本身无响应式)
    void themeEpoch.value
    return readChartColors()
  })
}