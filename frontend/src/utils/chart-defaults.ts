// 图表默认 option 工具 — 图表规范见 v1.0.1 契约 §5。
// 颜色在调用时从 CSS 变量实时读取(换肤后重算 option 即自动取新色),禁止硬编码色值。
import { fmtHourMin, formatMemAxis, formatTokenUsageAxis } from './format'

export interface ChartColors {
  decode: string
  prefill: string
  input: string
  output: string
  grid: string
  fillDecode: string
  text1: string
  text2: string
  text3: string
  surface: string
  border: string
  brand: string
  ok: string
  warn: string
  danger: string
  shadowPop: string
}

/** 从 documentElement 读取当前主题的图表相关 CSS 变量。 */
export function readChartColors(): ChartColors {
  const cs = getComputedStyle(document.documentElement)
  const v = (name: string): string => cs.getPropertyValue(name).trim()
  return {
    decode: v('--chart-decode'),
    prefill: v('--chart-prefill'),
    input: v('--chart-input'),
    output: v('--chart-output'),
    grid: v('--chart-grid'),
    fillDecode: v('--chart-fill-decode'),
    text1: v('--text-1'),
    text2: v('--text-2'),
    text3: v('--text-3'),
    surface: v('--bg-surface'),
    border: v('--border'),
    brand: v('--brand'),
    ok: v('--ok'),
    warn: v('--warn'),
    danger: v('--danger'),
    shadowPop: v('--shadow-pop'),
  }
}

/**
 * 折线图基础 option(可直接 spread 后改 series):
 * animation:false、仅 Y 轴 splitLine、轴标签 11px text-3、Y 轴紧凑单位、
 * tooltip axis(surface 底/border/shadow-pop/12px)。
 */
export function baseLineOption(): Record<string, any> {
  return baseOption(false)
}

/**
 * 柱状图基础 option(可直接 spread 后改 series):同 baseLineOption,
 * 但 X 轴 boundaryGap: true(柱状必需)。
 */
export function baseBarOption(): Record<string, any> {
  return baseOption(true)
}

function baseOption(isBar: boolean): Record<string, any> {
  const c = readChartColors()
  return {
    animation: false,
    textStyle: { fontFamily: 'inherit', fontSize: 11, color: c.text3 },
    grid: { left: 8, right: 16, top: 30, bottom: 4, containLabel: true },
    tooltip: {
      trigger: 'axis',
      // confine:窄屏/容器边缘时 tooltip 不溢出容器(移动端统计摘要与图表同屏必查)
      confine: true,
      backgroundColor: c.surface,
      borderColor: c.border,
      borderWidth: 1,
      padding: [8, 10],
      textStyle: { color: c.text1, fontSize: 12 },
      extraCssText: `box-shadow: ${c.shadowPop}; border-radius: var(--r-input); font-variant-numeric: tabular-nums;`,
      axisPointer: {
        type: isBar ? 'shadow' : 'line',
        lineStyle: { color: c.border, width: 1 },
        shadowStyle: { color: c.grid, opacity: 0.45 },
      },
    },
    // legend 默认隐藏;多图系列时由调用方置 show: true(顶部右侧,11px text-2,10px 圆点)
    legend: {
      show: false,
      top: 0,
      right: 0,
      itemWidth: 10,
      itemHeight: 10,
      icon: 'circle',
      itemGap: 12,
      textStyle: { color: c.text2, fontSize: 11 },
    },
    xAxis: {
      type: 'category',
      boundaryGap: isBar,
      axisLine: { lineStyle: { color: c.grid } },
      axisTick: { show: false },
      axisLabel: { color: c.text3, fontSize: 11, interval: 'auto', margin: 8, hideOverlap: true },
      splitLine: { show: false },
    },
    yAxis: {
      type: 'value',
      axisLine: { show: false },
      axisTick: { show: false },
      axisLabel: {
        color: c.text3,
        fontSize: 11,
        formatter: (val: number) => formatTokenUsageAxis(val),
      },
      splitLine: { show: true, lineStyle: { color: c.grid, width: 1, type: 'solid' } },
    },
  }
}

/**
 * 秒级点间隔时间轴的 x 轴标签 formatter(分钟边界格式化)。
 * 背景:点间隔 < 1 分钟时(如 15 分钟窗口 ~900 个秒级点),echarts 按索引等距抽标签
 * 会让相邻标签落在同一分钟,出现「21:08 21:08 21:09 21:09」重复;hideOverlap 不去重(位置不同)。
 * 方案:interval 放开(调用方置 0),formatter 仅对「整分钟」点(秒=0、毫秒=0)输出 HH:mm,
 * 其余返回空串。整分钟时间戳互异 → 任意窗口下标签分钟值必不重复;密度 ≤ 每 1 分钟一个。
 * stepMinutes > 1 时再按分钟取模抽稀(大窗口用,如 1h 窗口每 2 分钟一个标签)。
 * 适用于 time 轴(formatter 直接收到时间戳 value)与 category 轴(经 index 映射到 ts)。
 * 无状态闭包:在 computed option 中重建,主题切换重渲染不回退。
 */
export function minuteBoundaryFormatter(stepMinutes = 1): (ts: number) => string {
  return (ts: number) => {
    const d = new Date(ts)
    if (d.getSeconds() !== 0 || d.getMilliseconds() !== 0) return ''
    if (stepMinutes > 1 && d.getMinutes() % stepMinutes !== 0) return ''
    return fmtHourMin(ts)
  }
}

/** 按窗口时长选标签抽稀步长(分钟):≤30 分钟 → 每 1 分钟;>30 分钟 → 每 2 分钟(密度约 1-2 分钟/标签)。 */
export function minuteLabelStep(windowMs: number): number {
  return windowMs > 30 * 60_000 ? 2 : 1
}

/**
 * 用量趋势未来桶判定(v1.0.5 契约 §10):桶起始时刻 ts 晚于当前时刻 → 未来桶(未发生)。
 * 消费规则:未来桶不画柱(series data → null)且 Tooltip 显示「未发生」而非伪造 0;
 * 当前进行中桶(ts ≤ now < 桶末)属已发生,照常显示实际值(含真实 0);
 * 已发生但缺失的桶由数据层给 null(断线/不画柱)。时间轴保留未来刻度。
 */
export function bucketIsFuture(ts: number, now: number): boolean {
  return ts > now
}

/**
 * 内存/GiB 类图表 Y 轴 formatter(禁止 MB 轴)。
 * 输入单位 MB(与 *_mb 指标口径一致,按 MiB 处理),输出如 "32 GiB"(≤2 位小数向下截断);
 * null/NaN 统一处理为「—」。用法:option.yAxis.axisLabel.formatter = gibAxisFormatter()。
 */
export function gibAxisFormatter(): (val: number) => string {
  return (val: number) => formatMemAxis(val)
}

/**
 * category 轴(数据为预格式化 HH:mm 字符串)的 x 轴标签去重 formatter。
 * 适用:点来自 SSE collected_at 等秒级任意时间戳、无法用整分钟边界判定的时序
 * (如系统页历史图)。点间隔 < 1 分钟时相邻点常落同一分钟,interval:'auto' 等距抽标签
 * 会显示「21:08 21:08 21:09」重复。
 * 方案:调用方置 axisLabel.interval = 0(放开抽稀),本 formatter 仅在当前标签与
 * 前一标签(同一分钟的后续点)不同时输出 → 标签分钟值互不重复(ts 升序时严格递增);
 * stepMinutes > 1 时按分钟取模抽稀控制大窗口密度。
 * 无状态闭包(捕获不可变 labels/tss 数组),computed option 中重建,主题切换重渲染安全。
 */
export function dedupMinuteLabelFormatter(
  labels: string[],
  tss: number[],
  stepMinutes = 1,
): (value: string, index: number) => string {
  return (_value: string, index: number) => {
    const cur = labels[index]
    if (cur == null) return ''
    const ts = tss[index]
    if (ts != null && stepMinutes > 1) {
      if (new Date(ts).getMinutes() % stepMinutes !== 0) return ''
    }
    if (index > 0 && labels[index - 1] === cur) return ''
    return cur
  }
}

/** 折线 series 公共样式(1.5px 直折线、无符号点、缺口留白),供调用方合并。 */
export function lineSeriesDefaults(color: string, extra?: Record<string, any>): Record<string, any> {
  return {
    type: 'line',
    showSymbol: false,
    smooth: false,
    connectNulls: false,
    lineStyle: { width: 1.5, color },
    itemStyle: { color },
    ...extra,
  }
}

/**
 * 线系列缺口不连线(契约 v1.0.3 §2):调用方未显式设置 connectNulls 的 line series
 * 强制 false(数据缺口不桥接直线;nil 点即断线)。显式设置(含 true)尊重调用方。
 * 纯函数:TrendChart 应用 option 前调用;可单测。
 */
export function enforceLineConnectNulls(opt: Record<string, any>): Record<string, any> {
  if (!Array.isArray(opt.series)) return opt
  const series = opt.series.map((s: Record<string, any>) =>
    s && s.type === 'line' && s.connectNulls === undefined ? { ...s, connectNulls: false } : s,
  )
  return { ...opt, series }
}
