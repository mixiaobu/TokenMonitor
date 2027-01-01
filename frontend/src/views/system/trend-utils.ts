// 系统页历史图共享工具 — 窗口换算、点合并/裁剪、TrendChart option 构建。
// 依赖 @/utils/chart-defaults(baseLineOption/lineSeriesDefaults)与
// @/composables/useChartTheme(响应式色板 ChartColors),只读引用。
import type { ComputedRef } from 'vue'
import { baseLineOption, lineSeriesDefaults, dedupMinuteLabelFormatter, minuteLabelStep, gibAxisFormatter } from '@/utils/chart-defaults'
import { fmtHourMin, fmtTempC, formatPercent, formatPower, formatFrequency } from '@/utils/format'
import type { ChartColors } from '@/composables/useChartTheme'

export type TrendWindow = '5m' | '15m' | '1h'

export const WINDOW_MS: Record<TrendWindow, number> = {
  '5m': 5 * 60_000,
  '15m': 15 * 60_000,
  '1h': 60 * 60_000,
}

// 窗口分段标签用紧凑记法(5m/15m/1h):各分区头部控件窄,移动 320px 视口也单行放下;
// HistoryPanel 移除后本常量为分区内嵌图表唯一窗口控件来源。
// v1.0.5 契约 §9:时间选择文案与概览统一为「5 分钟/15 分钟/1 小时」(值不变)。
export const WINDOW_OPTIONS: { value: TrendWindow; label: string }[] = [
  { value: '5m', label: '5 分钟' },
  { value: '15m', label: '15 分钟' },
  { value: '1h', label: '1 小时' },
]

export interface HistPoint {
  ts: number
  value: number | null
}

/** 按 ts 去重合并(新点覆盖旧点)并按 ts 升序;用于 REST 历史与 SSE 实时点合并。 */
export function mergePoints(base: HistPoint[], incoming: HistPoint[]): HistPoint[] {
  const map = new Map<number, number | null>()
  for (const p of base) map.set(p.ts, p.value)
  for (const p of incoming) map.set(p.ts, p.value)
  return [...map.entries()]
    .map(([ts, value]) => ({ ts, value }))
    .sort((a, b) => a.ts - b.ts)
}

/** 丢弃早于 now - windowMs 的点(保持与所选窗口一致)。 */
export function prunePoints(points: HistPoint[], windowMs: number, now = Date.now()): HistPoint[] {
  const cutoff = now - windowMs
  let i = 0
  while (i < points.length && points[i].ts < cutoff) i += 1
  return i === 0 ? points : points.slice(i)
}

export interface TrendOptionConfig {
  /** series 名(tooltip 显示)。 */
  name: string
  /** 折线色(取色板字段,主题切换响应式)。 */
  color: (palette: ChartColors) => string
  /** Y 轴/Tooltip 单位语义(§10:Tooltip 禁裸浮点,按单位语义格式化):
   *  'pct' → 0–100 + %;'c' → °C;'watt' → W/kW;'mhz' → MHz/GHz;
   *  'gib' → MB 数据按 GiB 轴标签(spec §1 禁止 MB 轴);'none' → 默认。 */
  unit: 'pct' | 'c' | 'watt' | 'mhz' | 'gib' | 'none'
}

/**
 * 构建单折线历史图 option:spread baseLineOption()(网格/tooltip/轴默认值,颜色调用时从 CSS 变量读取),
 * 仅覆盖 series 与 Y 轴单位。xAxis 为 category:标签由调用方以 points 顺序提供 HH:mm。
 * x 轴标签去重:点间隔 < 1 分钟(如 15m 窗口 ~900 个秒级点)时,等距抽标签会出现相邻
 * 同分钟重复(「21:08 21:08 21:09」)。故 interval 放开(0)、formatter 仅输出与前一标签
 * 分钟互异的标签(大窗口按 2 分钟抽稀),保证任意窗口标签分钟互不重复且密度约 1-2 分钟/标签。
 * 必须在 computed 中调用并依赖 palette,主题切换时自动重传 TrendChart(formatter 随之重建)。
 */
export function buildTrendOption(
  palette: ChartColors,
  points: HistPoint[],
  cfg: TrendOptionConfig,
): Record<string, any> {
  const base = baseLineOption()
  const labels = points.map((p) => fmtHourMin(p.ts))
  const tss = points.map((p) => p.ts)
  const data = points.map((p) => p.value)
  // 窗口跨度(首尾点 ts 差)→ 抽稀步长:>30 分钟每 2 分钟一个标签;调用方无需传窗口
  const spanMs = points.length > 1 ? tss[points.length - 1] - tss[0] : 0
  const labelStep = minuteLabelStep(spanMs)
  const baseYAxis = (base.yAxis ?? {}) as Record<string, any>
  const baseAxisLabel = (baseYAxis.axisLabel ?? {}) as Record<string, any>
  // Tooltip 语义 formatter(§10):百分比/温度/功率/频率按各自函数格式化,null → 「—」。
  const tipFormatters: Record<string, (val: unknown) => string> = {
    pct: (val: unknown) => (typeof val === 'number' ? formatPercent(val) : '—'),
    c: (val: unknown) => (typeof val === 'number' ? fmtTempC(val) : '—'),
    watt: (val: unknown) => (typeof val === 'number' ? formatPower(val) : '—'),
    mhz: (val: unknown) => (typeof val === 'number' ? formatFrequency(val) : '—'),
  }
  let yAxis: Record<string, any>
  if (cfg.unit === 'pct') {
    yAxis = {
      ...baseYAxis,
      max: 100,
      axisLabel: { ...baseAxisLabel, formatter: '{value}%' },
    }
  } else if (cfg.unit === 'c') {
    // 温度(°C):不设 max(传感器异常高温不被裁切),轴/tooltip 带 °C 后缀
    yAxis = {
      ...baseYAxis,
      axisLabel: { ...baseAxisLabel, formatter: '{value}°C' },
    }
  } else if (cfg.unit === 'gib') {
    // 数据为 MB(与 KV 指标口径一致),轴标签/tooltip 经 gibAxisFormatter 转 GiB(1 位小数,spec §7)
    yAxis = {
      ...baseYAxis,
      axisLabel: { ...baseAxisLabel, formatter: gibAxisFormatter() },
    }
  } else {
    yAxis = { ...baseYAxis }
  }
  const baseTooltip = (base.tooltip ?? {}) as Record<string, any>
  let tooltip = baseTooltip
  const tipFormatter = tipFormatters[cfg.unit]
  if (cfg.unit === 'gib') tooltip = { ...baseTooltip, valueFormatter: gibAxisFormatter() }
  else if (tipFormatter) tooltip = { ...baseTooltip, valueFormatter: tipFormatter }
  const baseXAxis = base.xAxis as Record<string, any>
  return {
    ...base,
    tooltip,
    xAxis: {
      ...baseXAxis,
      data: labels,
      axisLabel: {
        ...((baseXAxis.axisLabel ?? {}) as Record<string, any>),
        interval: 0, // 放开按索引等距抽稀,标签密度由 formatter 控制(空串不占位)
        formatter: dedupMinuteLabelFormatter(labels, tss, labelStep),
      },
    },
    yAxis,
    series: [
      {
        name: cfg.name,
        data,
        ...lineSeriesDefaults(cfg.color(palette), { animation: false }),
      },
    ],
  }
}

/** 主题色板(响应式)——由调用方注入,保证 option computed 依赖它。 */
export type PaletteRef = ComputedRef<ChartColors>
