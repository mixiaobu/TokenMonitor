// 用量趋势图 option 构造 — 与 throughputOption.ts 同模式:纯函数、可单测、无组件依赖。
// 堆叠柱(输入深/输出浅);Tooltip 语义 formatter(v1.0.5 契约 §10):
// Token → formatTokenUsage(紧凑档)、请求数 → formatRequestCount、时间轴 → fmtBucketLabel。
// 时间语义:已发生且 0 → 0(实心柱);未来桶(桶起始晚于 now)→ 柱 null + Tooltip「未发生」,
// 不显示伪造 0;时间轴保留未来刻度。颜色一律来自调用方注入的色板(CSS 变量实时读取)。
import type { TrendPoint } from '@/api/types'
import { baseBarOption, bucketIsFuture } from '@/utils/chart-defaults'
import { formatRequestCount, formatTokenUsage, formatTokenUsageAxis } from '@/utils/format'
import { fmtBucketLabel } from './format'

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
  /** 未来桶判定时刻(unix ms);调用方在 computed 中取 Date.now(),数据刷新即推进。 */
  now: number
}

export function buildUsageTrendOption(args: UsageTrendOptionArgs): Record<string, any> {
  const { points, granularity, palette: p, now } = args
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
        // 附加行:缓存复用(输入子集,不堆叠)/请求数/总用量(同源 TrendPoint 扩展字段)。
        const extra = pt
          ? tipRow('缓存复用', formatTokenUsage(pt.cached_tokens)) +
            tipRow('请求数', formatRequestCount(pt.requests))
          : ''
        const total = tipRow('总用量', formatTokenUsage(pt?.total_tokens ?? 0), true)
        return head + rows + extra + total
      },
    },
    series: [
      {
        name: '输入',
        type: 'bar',
        stack: 'tokens',
        barWidth: '60%',
        barMaxWidth: 28,
        // 未来桶 → null(不画柱,时间轴保留);已发生桶含真实 0 照常渲染
        data: points.map((pt) => (bucketIsFuture(pt.ts, now) ? null : pt.input_tokens)),
        itemStyle: { color: p.input },
      },
      {
        name: '输出',
        type: 'bar',
        stack: 'tokens',
        barWidth: '60%',
        barMaxWidth: 28,
        data: points.map((pt) => (bucketIsFuture(pt.ts, now) ? null : pt.output_tokens)),
        itemStyle: { color: p.output, borderRadius: [2, 2, 0, 0] },
      },
    ],
  }
}