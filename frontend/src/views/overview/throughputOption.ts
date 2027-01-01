// 实时吞吐图 option 构造 — 基于 @/utils/chart-defaults 的 baseLineOption()(fe-foundation 契约:
// 返回可直接 spread 的 option 片段,含 animation/grid/tooltip/xAxis/yAxis 默认),此处覆盖窗口
// min/max、时间轴格式、全部模式双 Y 轴与 series。颜色一律来自 useChartTheme 的 CSS 变量 palette。
import type { ThroughputPoint } from '@/api/types'
import { baseLineOption, minuteBoundaryFormatter, minuteLabelStep } from '@/utils/chart-defaults'
import { fmtTime, formatThroughput, formatTokenUsageAxis } from '@/utils/format'

/** 图表切换(契约 v1.0.3 §6):生成 / 预填充 / 全部。 */
export type ThroughputMode = 'decode' | 'prefill' | 'all'

/** useChartTheme 返回的 ChartPalette 中本图用到的字段(结构化类型,避免依赖其类型导出名)。 */
interface PaletteLike {
  decode: string
  prefill: string
  grid: string
  fillDecode: string
  text2: string
  text3: string
}

export interface ThroughputOptionArgs {
  points: ThroughputPoint[]
  mode: ThroughputMode
  palette: PaletteLike
  /** 当前时间戳(每秒推进,X 轴 max)。 */
  nowTs: number
  /** 窗口毫秒数(5m/15m/1h)。 */
  windowMs: number
}

export function buildThroughputOption(args: ThroughputOptionArgs): Record<string, any> {
  const { points, mode, palette, nowTs, windowMs } = args
  const base = baseLineOption() as Record<string, any>

  // 数据语义(v1.0.5 契约 §10):确认空闲 → 数据源给 0(实线连续,formatThroughput(0)="0 tok/s");
  // 采集失败/未知 → null(断线,connectNulls=false,Tooltip「—」);生成中 → 实际值。
  const decodeData = points.map(p => [p.ts, p.decode_tok_s])
  const prefillData = points.map(p => [p.ts, p.prefill_tok_s])

  // x 轴标签分钟边界格式化:点为秒级(间隔 < 1 分钟),'{HH}:{mm}' 模板在 echarts 抽出
  // 亚分钟级 tick 时会出现相邻同分钟重复标签(「21:08 21:08 21:09」)。formatter 仅对
  // 整分钟 tick 输出 HH:mm、其余返回空串 → 任意窗口标签分钟互不重复;
  // >30 分钟窗口按 2 分钟抽稀,密度约 1-2 分钟/标签。hideOverlap 保留作窄屏兜底。
  const xAxis = {
    type: 'time',
    min: nowTs - windowMs,
    max: nowTs,
    axisLine: { lineStyle: { color: palette.grid } },
    axisTick: { show: false },
    splitLine: { show: false },
    axisLabel: {
      fontSize: 11,
      color: palette.text3,
      formatter: minuteBoundaryFormatter(minuteLabelStep(windowMs)),
      hideOverlap: true,
    },
  }

  const yAxisBase = {
    type: 'value',
    min: 0,
    axisLine: { show: false },
    axisTick: { show: false },
    splitLine: { lineStyle: { color: palette.grid, width: 1 } },
    axisLabel: {
      fontSize: 11,
      color: palette.text3,
      formatter: (v: number) => formatTokenUsageAxis(v),
    },
  }

  // 全部模式:左轴 decode(蓝)、右轴 prefill(青),轴标签同色;单指标:单轴。
  const yAxis: unknown =
    mode === 'all'
      ? [
          { ...yAxisBase, axisLabel: { ...yAxisBase.axisLabel, color: palette.decode } },
          {
            ...yAxisBase,
            splitLine: { show: false },
            axisLabel: { ...yAxisBase.axisLabel, color: palette.prefill },
          },
        ]
      : { ...yAxisBase }

  const series: Record<string, any>[] = []
  if (mode === 'decode' || mode === 'all') {
    series.push({
      name: '生成吞吐',
      type: 'line',
      yAxisIndex: 0,
      showSymbol: false,
      smooth: false,
      connectNulls: false,
      lineStyle: { width: 2, color: palette.decode },
      itemStyle: { color: palette.decode },
      areaStyle: { color: palette.fillDecode },
      data: decodeData,
    })
  }
  if (mode === 'prefill' || mode === 'all') {
    series.push({
      name: '预填充吞吐',
      type: 'line',
      yAxisIndex: mode === 'all' ? 1 : 0,
      showSymbol: false,
      smooth: false,
      connectNulls: false,
      lineStyle: { width: 2, color: palette.prefill },
      itemStyle: { color: palette.prefill },
      data: prefillData,
    })
  }

  return {
    ...base,
    animation: false,
    grid: {
      left: 8,
      right: 12,
      top: mode === 'all' ? 30 : 12,
      bottom: 4,
      containLabel: true,
    },
    tooltip: {
      ...(typeof base.tooltip === 'object' && base.tooltip !== null ? base.tooltip : {}),
      trigger: 'axis',
      // 时间轴 Tooltip 标题语义化(HH:mm:ss),禁裸时间戳
      axisValueFormatter: (v: unknown) => (typeof v === 'number' ? fmtTime(v) : '—'),
      valueFormatter: (v: unknown) => (typeof v === 'number' ? formatThroughput(v) : '—'),
    },
    legend:
      mode === 'all'
        ? {
            show: true,
            top: 0,
            right: 0,
            icon: 'circle',
            itemWidth: 10,
            itemHeight: 10,
            itemGap: 16,
            textStyle: { fontSize: 11, color: palette.text2 },
            data: ['生成吞吐', '预填充吞吐'],
          }
        : { show: false },
    xAxis,
    yAxis,
    series,
  }
}
