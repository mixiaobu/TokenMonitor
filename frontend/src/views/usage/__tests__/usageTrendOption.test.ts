// 用量趋势图 option 测试 — node 环境最小 DOM 桩(同 throughputOption.test):
// 未来桶「未发生」策略、已发生 0→0、Tooltip 紧凑 formatter(formatTokenUsage/formatRequestCount)。
// 另覆盖:指标切换(全部/输入/输出/缓存复用)系列与 Tooltip 裁剪、未来桶随 now 推进的纯逻辑。
import { describe, expect, it } from 'vitest'
import { buildUsageTrendOption, type UsageTrendMetric } from '../usageTrendOption'
import { formatRequestCount, formatTokenUsage } from '@/utils/format'

const g = globalThis as unknown as Record<string, unknown>
if (!g.document) g.document = { documentElement: {} }
if (!g.getComputedStyle) g.getComputedStyle = () => ({ getPropertyValue: () => '#000000' })

const palette = { input: '#111111', output: '#222222', border: '#333333', text2: '#444444' }

function point(ts: number, input: number, output: number, cached = 0, requests = 1) {
  return {
    ts,
    input_tokens: input,
    output_tokens: output,
    cached_tokens: cached,
    total_tokens: input + output,
    requests,
  }
}

/** 固定判定时刻:本地 2026-01-01 12:00。 */
const NOW = new Date(2026, 0, 1, 12, 0, 0).getTime()
const PAST = NOW - 3600_000 // 11:00 桶(已发生)
const FUTURE = NOW + 3600_000 // 13:00 桶(未来)

function build(
  points = [point(PAST, 12500, 2500, 3000, 7), point(FUTURE, 0, 0)],
  metric?: UsageTrendMetric,
  now = NOW,
) {
  return buildUsageTrendOption({ points, granularity: 'hour', palette, now, metric }) as Record<string, any>
}

describe('buildUsageTrendOption(未来桶与断线策略,契约 §10)', () => {
  it('未来桶 → series data null(不画柱,时间轴保留);已发生真实 0 → 0', () => {
    const opt = build([point(PAST, 0, 0), point(FUTURE, 999, 999)])
    expect(opt.series[0].data).toEqual([0, null]) // 已发生 0 保留,未来 → null
    expect(opt.series[1].data).toEqual([0, null])
    expect(opt.xAxis.data.length).toBe(2) // 时间轴保留未来刻度
  })

  it('Tooltip 未来桶 → 「未发生」,不显示伪造 0 数值行', () => {
    const opt = build()
    const fmt = opt.tooltip.formatter as (p: unknown) => string
    const html = fmt([{ dataIndex: 1, axisValue: '13:00' }])
    expect(html).toContain('未发生')
    expect(html).not.toContain('总用量')
    expect(html).not.toContain('缓存复用')
  })

  it('Tooltip 已发生桶:Token → formatTokenUsage 紧凑档,请求数 → formatRequestCount', () => {
    const opt = build()
    const fmt = opt.tooltip.formatter as (p: unknown) => string
    const html = fmt([
      { dataIndex: 0, axisValue: '11:00', marker: '<i></i>', seriesName: '输入', value: 12500 },
    ])
    expect(html).toContain(formatTokenUsage(12500)) // '12.5 K'
    expect(html).toContain(formatTokenUsage(3000)) // 缓存复用 '3 K'
    expect(html).toContain(formatRequestCount(7)) // 请求数
    expect(html).toContain('总用量')
    expect(html).toContain(formatTokenUsage(15000)) // '15 K'
    expect(html).not.toContain('12,500') // 禁千位分隔裸堆(§2.3 图表主标签)
    expect(html).not.toContain('12.5 K tok/s') // 非吞吐单位
  })

  it('Y 轴 formatter:formatTokenUsageAxis 无空格紧凑', () => {
    const opt = build()
    const f = opt.yAxis.axisLabel.formatter as (v: number) => string
    expect(f(999999)).toBe('999.99K') // 绝不 1M
    expect(f(1234567890)).toBe('1.23B')
  })
})

describe('buildUsageTrendOption(指标切换,契约 §7)', () => {
  const pts = [point(PAST, 12500, 2500, 3000, 7)]

  it('全部(默认):输入+输出堆叠双系列,图例显示', () => {
    const opt = build(pts)
    expect(opt.series.length).toBe(2)
    expect(opt.series.map((s: any) => s.name)).toEqual(['输入 Token', '输出 Token'])
    expect(opt.series[0].stack).toBe('tokens')
    expect(opt.series[1].stack).toBe('tokens')
    expect(opt.legend.show).toBe(true)
  })

  it('输入:单系列,纵轴数据=输入值,图例隐藏', () => {
    const opt = build(pts, 'input')
    expect(opt.series.length).toBe(1)
    expect(opt.series[0].name).toBe('输入 Token')
    expect(opt.series[0].data).toEqual([12500])
    expect(opt.legend.show).toBe(false)
  })

  it('输出:单系列,纵轴数据=输出值', () => {
    const opt = build(pts, 'output')
    expect(opt.series.length).toBe(1)
    expect(opt.series[0].name).toBe('输出 Token')
    expect(opt.series[0].data).toEqual([2500])
  })

  it('缓存复用:单系列=缓存值(输入子集,不重复计入总量)', () => {
    const opt = build(pts, 'cached')
    expect(opt.series.length).toBe(1)
    expect(opt.series[0].name).toBe('缓存复用')
    expect(opt.series[0].data).toEqual([3000])
  })

  it('Tooltip 裁剪:全部=系列行+缓存复用+请求数+总用量', () => {
    const opt = build(pts)
    const fmt = opt.tooltip.formatter as (p: unknown) => string
    const html = fmt([{ dataIndex: 0, axisValue: '11:00', seriesName: '输入 Token', value: 12500 }])
    expect(html).toContain('缓存复用')
    expect(html).toContain('请求数')
    expect(html).toContain('总用量')
  })

  it('Tooltip 裁剪:输入模式含缓存复用子集行,无总用量', () => {
    const opt = build(pts, 'input')
    const fmt = opt.tooltip.formatter as (p: unknown) => string
    const html = fmt([{ dataIndex: 0, axisValue: '11:00', seriesName: '输入 Token', value: 12500 }])
    expect(html).toContain('缓存复用')
    expect(html).toContain('请求数')
    expect(html).not.toContain('总用量')
  })

  it('Tooltip 裁剪:输出/缓存复用模式无缓存复用行与总用量', () => {
    const fmtOut = build(pts, 'output').tooltip.formatter as (p: unknown) => string
    const htmlOut = fmtOut([{ dataIndex: 0, axisValue: '11:00', seriesName: '输出 Token', value: 2500 }])
    expect(htmlOut).not.toContain('缓存复用')
    expect(htmlOut).not.toContain('总用量')
    expect(htmlOut).toContain('请求数')
    const fmtCached = build(pts, 'cached').tooltip.formatter as (p: unknown) => string
    const htmlCached = fmtCached([{ dataIndex: 0, axisValue: '11:00', seriesName: '缓存复用', value: 3000 }])
    expect(htmlCached).not.toContain('总用量')
    expect(htmlCached).toContain('请求数')
  })
})

describe('未来桶推进(纯逻辑,契约 §6)', () => {
  it('now 未越过桶起点 → null(不画柱);now 越过 → 实际值(跨小时无新数据也推进)', () => {
    const pts = [point(FUTURE, 100, 200, 50, 3)]
    // now 在桶起点之前:未来桶
    const before = build(pts, 'all', FUTURE - 1)
    expect(before.series[0].data).toEqual([null])
    expect(before.series[1].data).toEqual([null])
    // now 恰好到桶起点(ts > now 为假):已发生,渲染实际值(含真实 0 语义)
    const at = build(pts, 'all', FUTURE)
    expect(at.series[0].data).toEqual([100])
    expect(at.series[1].data).toEqual([200])
    // Tooltip 同步翻转:未发生 → 数值行
    const fmtBefore = before.tooltip.formatter as (p: unknown) => string
    expect(fmtBefore([{ dataIndex: 0, axisValue: '13:00' }])).toContain('未发生')
    const fmtAt = at.tooltip.formatter as (p: unknown) => string
    expect(fmtAt([{ dataIndex: 0, axisValue: '13:00', seriesName: '输入 Token', value: 100 }])).not.toContain('未发生')
  })
})

describe('buildUsageTrendOption(v1.0.6 视觉规范:轴名/柱宽/网格顶)', () => {
  it('纵轴单位由轴名明示 Token(刻度值不带单位)', () => {
    const opt = build()
    expect(opt.yAxis.name).toBe('Token')
    expect(opt.yAxis.nameLocation).toBe('end')
  })

  it('柱宽 70% / 上限 34px:稀疏桶不显细线、密集桶不粘连', () => {
    const opt = build()
    for (const s of opt.series) {
      expect(s.barWidth).toBe('70%')
      expect(s.barMaxWidth).toBe(34)
    }
  })

  it('网格顶部留白 36px(轴名不被裁切)', () => {
    const opt = build()
    expect(opt.grid.top).toBe(36)
  })
})
