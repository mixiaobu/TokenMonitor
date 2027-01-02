// 用量趋势图 option 构造 — 与 throughputOption.ts 同模式:纯函数、可单测、无组件依赖。
// 堆叠柱(输入深/输出浅);Tooltip 语义 formatter:Token → formatTokenUsage(紧凑档)、
// 请求数 → formatRequestCount、时间轴 → fmtBucketLabel。
// 指标切换(紧凑切换 全部/输入/输出/缓存复用):
// - 全部 = 输入+输出堆叠(缓存复用为输入子集,不重复计入总量/堆叠,仅 Tooltip 行);
// - 输入/输出/缓存复用 = 单系列柱(缓存复用纵轴即缓存值);单指标纵轴自适应(不设 min/max)。
// 时间语义:已发生且 0 → 0(实心柱);未来桶(桶起始晚于 now)→ 柱 null + Tooltip「未发生」,
// 不显示伪造 0;时间轴保留未来刻度。颜色一律来自调用方注入的色板(CSS 变量实时读取)。
import type { TrendPoint } from '@/api/types'
import { baseBarOption, bucketIsFuture } from '@/utils/chart-defaults'
import { formatRequestCount, formatTokenUsage, formatTokenUsageAxis } from '@/utils/format'
import { fmtBucketLabel } from './format'

/** 指标切换:全部(输入+输出堆叠)/ 输入 / 输出 / 缓存复用。 */
export type UsageTrendMetric = 'all' | 'input' | 'output' | 'cached'

/** 色板中本图用到的字段(结构化类型,避免依赖其类型导出名,同 throughputOption)。 */
interface TrendPaletteLike {
  input: string
  output: string
  border: string
  text2: string
}

export interface UsageTrendOptionArgs {
  points: TrendPoint[]
  granularity: string
  palette: TrendPaletteLike
  /** 未来桶判定时刻(unix ms,server 域);调用方经 useServerNow 提供,定时+SSE 驱动推进。 */
  now: number
  /** 当前指标;缺省「全部」。 */
  metric?: UsageTrendMetric
}

export function buildUsageTrendOption(args: UsageTrendOptionArgs): Record<string, any> {
  const { points, granularity, palette: p, now } = args
  const metric: UsageTrendMetric = args.metric ?? 'all'
  const base = baseBarOption()
  const labels = points.map((pt) => fmtBucketLabel(pt.ts, granularity))

  /** Tooltip 单行:名称 + 已格式化值(strong=合计行加粗带上边线)。 */
  const tipRow = (name: string, text: string, strong = false): string =>
    '<div style="display:flex;align-items:center;gap:6px;min-width:150px;' +
    (strong ? 'margin-top:4px;padding-top:4px;border-top:1px solid ' + p.border + ';' : '') +
    '">' +
    `<span style="flex:1;${strong ? '' : `color:${p.text2};`}">${name}</span>` +
    `<span style="font-variant-numeric:tabular-nums;${strong ? 'font-weight:600;' : ''}">${text}</span>` +
    '</div>'

  // 柱系列公共样式;未来桶 → null(不画柱,时间轴保留);已发生桶含真实 0 照常渲染。
  // 柱宽 70%/上限 34px:小时桶稀疏时不显细线,密集时不互相粘连。
  const barBase = { type: 'bar', barWidth: '70%', barMaxWidth: 34 }
  const series: Record<string, any>[] = []
  if (metric === 'all' || metric === 'input') {
    series.push({
      ...barBase,
      name: '输入 Token',
      stack: 'tokens',
      data: points.map((pt) => (bucketIsFuture(pt.ts, now) ? null : pt.input_tokens)),
      itemStyle: { color: p.input },
    })
  }
  if (metric === 'all' || metric === 'output') {
    series.push({
      ...barBase,
      name: '输出 Token',
      stack: 'tokens',
      data: points.map((pt) => (bucketIsFuture(pt.ts, now) ? null : pt.output_tokens)),
      itemStyle: { color: p.output, borderRadius: [2, 2, 0, 0] },
    })
  }
  if (metric === 'cached') {
    // 缓存复用为输入子集:单独成柱时纵轴即缓存值(不重复计入总量)。
    series.push({
      ...barBase,
      name: '缓存复用',
      data: points.map((pt) => (bucketIsFuture(pt.ts, now) ? null : pt.cached_tokens)),
      itemStyle: { color: p.input, borderRadius: [2, 2, 0, 0] },
    })
  }

  return {
    ...base,
    animation: false,
    // 图例仅「全部」模式需要(双系列);单指标系列名已由切换控件明示。
    legend:
      metric === 'all'
        ? {
            show: true,
            top: 0,
            right: 0,
            icon: 'circle',
            itemWidth: 10,
            itemHeight: 10,
            itemGap: 12,
            textStyle: { fontSize: 11, color: p.text2 },
          }
        : { show: false },
    grid: { ...(base.grid ?? {}), top: 36, left: 4, right: 8, containLabel: true },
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
      // 单指标纵轴自适应(不设 min/max);单位 Token 由轴名明示,刻度值不带单位
      name: 'Token',
      nameLocation: 'end',
      nameGap: 6,
      nameTextStyle: { color: p.text2, fontSize: 11, align: 'left' },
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
        const pt = points[idx]
        const head = `<div style="font-weight:600;margin-bottom:4px;">${first.axisValue ?? ''}</div>`
        // 未来桶:不显示伪造 0 的数值行,只提示「未发生」
        if (pt && bucketIsFuture(pt.ts, now)) {
          return head + `<div style="color:${p.text2};">未发生</div>`
        }
        const rows = arr
          .map((it) => {
            const row = it as { marker?: string; seriesName?: string; value?: number }
            return (
              '<div style="display:flex;align-items:center;gap:6px;min-width:150px;">' +
              `<span>${row.marker ?? ''}</span>` +
              `<span style="flex:1;color:${p.text2};">${row.seriesName ?? ''}</span>` +
              `<span style="font-variant-numeric:tabular-nums;">${formatTokenUsage(row.value)}</span>` +
              '</div>'
            )
          })
          .join('')
        // 附加行按指标裁剪:缓存复用(输入子集)/请求数/总用量(仅全部模式,=输入+输出)。
        let extra = ''
        if (metric === 'all' || metric === 'input') {
          extra += pt ? tipRow('缓存复用', formatTokenUsage(pt.cached_tokens)) : ''
        }
        extra += pt ? tipRow('请求数', formatRequestCount(pt.requests)) : ''
        const total =
          metric === 'all' && pt
            ? tipRow('总用量', formatTokenUsage(pt.total_tokens), true)
            : ''
        return head + rows + extra + total
      },
    },
    series,
  }
}