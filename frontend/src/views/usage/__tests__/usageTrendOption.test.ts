// 用量趋势图 option 测试(v1.0.5 契约 §10)— node 环境最小 DOM 桩(同 throughputOption.test):
// 未来桶「未发生」策略、已发生 0→0、Tooltip 紧凑 formatter(formatTokenUsage/formatRequestCount)。
import { describe, expect, it } from 'vitest'
import { buildUsageTrendOption } from '../usageTrendOption'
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

function build(points = [point(PAST, 12500, 2500, 3000, 7), point(FUTURE, 0, 0)]) {
  return buildUsageTrendOption({ points, granularity: 'hour', palette, now: NOW }) as Record<string, any>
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
