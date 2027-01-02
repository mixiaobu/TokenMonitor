// 实时吞吐图 option 构造 — 基于 @/utils/chart-defaults 的 baseLineOption()(返回可直接
// spread 的 option 片段),此处覆盖窗口 min/max、时间轴格式、全部模式双 Y 轴与 series。
// 颜色一律来自 useChartTheme 的 CSS 变量 palette。
import type { ThroughputPoint } from '@/api/types'
import { baseLineOption, minuteBoundaryFormatter, minuteLabelStep } from '@/utils/chart-defaults'
import { fmtTime, formatThroughput, formatThroughputAxis } from '@/utils/format'

/** 图表切换:生成 / 预填充 / 全部。 */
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

  // 数据语义(八态,契约 §2.2):仅「在线确认空闲」给 0(实线连续,formatThroughput(0)="0 tok/s");
  // 无活动/采样无效/排队/离线/过期 → nil(断线,connectNulls=false,Tooltip「—」,不画 0);
  // 生成中采样有效 → 实际速度。环点断线设计保留:nil 点不桥接、不伪造 0。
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
    // 纵轴单位明示 tok/s(轴名,轴顶左置);刻度值本身不带单位(<10000 千分位全显,
    // ≥10000 K/M/B),避免每个刻度重复单位造成噪音。
    name: 'tok/s',
    nameLocation: 'end',
    nameGap: 6,
    nameTextStyle: { color: palette.text3, fontSize: 11, align: 'left' },
    axisLabel: {
      fontSize: 11,
      color: palette.text3,
      formatter: (v: number) => formatThroughputAxis(v),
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
      name: '生成吞吐率',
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
      name: '预填充吞吐率',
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
      // 轴名(tok/s)与双轴图例需要顶部留白
      top: mode === 'all' ? 34 : 24,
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
            data: ['生成吞吐率', '预填充吞吐率'],
          }
        : { show: false },
    xAxis,
    yAxis,
    series,
  }
}
