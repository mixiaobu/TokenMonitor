// 实时吞吐图 option 测试(术语 + 断线 + 纵轴 formatter)— node 环境最小 DOM 桩
// (baseLineOption 调用时读 CSS 变量,getComputedStyle/documentElement 打桩即可)。
// 覆盖:图表切换 生成/预填充/全部;series.name/legend 生成吞吐率/预填充吞吐率;
// nil decode → [ts, null] gap 标记 + connectNulls=false(断线不画 0)。
import { describe, expect, it } from 'vitest'
import { buildThroughputOption, type ThroughputMode } from '../throughputOption'
import { fmtTime, formatThroughput, formatThroughputAxis } from '@/utils/format'

// 最小 DOM 桩:readChartColors 在调用时读 documentElement 的 CSS 变量(import 无模块级 DOM 依赖)。
const g = globalThis as unknown as Record<string, unknown>
if (!g.document) g.document = { documentElement: {} }
if (!g.getComputedStyle) g.getComputedStyle = () => ({ getPropertyValue: () => '#000000' })

const palette = {
  decode: '#111111',
  prefill: '#222222',
  grid: '#333333',
  fillDecode: '#444444',
  text2: '#555555',
  text3: '#666666',
}

function points() {
  return [
    { ts: 1000, decode_tok_s: 120.5, prefill_tok_s: null },
    { ts: 2000, decode_tok_s: null, prefill_tok_s: 245.8 }, // 空闲/仅预填充 → decode gap
    { ts: 3000, decode_tok_s: 80, prefill_tok_s: null },
  ]
}

function build(mode: ThroughputMode) {
  return buildThroughputOption({
    points: points(),
    mode,
    palette,
    nowTs: 3000,
    windowMs: 5 * 60 * 1000,
  }) as Record<string, any>
}

describe('buildThroughputOption(术语与断线)', () => {
  it('生成模式:单系列「生成吞吐率」,图例隐藏,connectNulls=false', () => {
    const opt = build('decode')
    expect(opt.series.length).toBe(1)
    expect(opt.series[0].name).toBe('生成吞吐率')
    expect(opt.series[0].connectNulls).toBe(false)
    expect(opt.legend.show).toBe(false)
    expect(Array.isArray(opt.yAxis)).toBe(false) // 单轴
  })

  it('预填充模式:单系列「预填充吞吐率」', () => {
    const opt = build('prefill')
    expect(opt.series.length).toBe(1)
    expect(opt.series[0].name).toBe('预填充吞吐率')
    expect(opt.series[0].connectNulls).toBe(false)
  })

  it('全部模式:双系列「生成吞吐率/预填充吞吐率」,legend 同步,双 Y 轴 yAxisIndex 0/1', () => {
    const opt = build('all')
    expect(opt.series.length).toBe(2)
    expect(opt.series.map((s: any) => s.name)).toEqual(['生成吞吐率', '预填充吞吐率'])
    expect(opt.series[0].yAxisIndex).toBe(0)
    expect(opt.series[1].yAxisIndex).toBe(1)
    expect(opt.legend.show).toBe(true)
    expect(opt.legend.data).toEqual(['生成吞吐率', '预填充吞吐率'])
    expect(Array.isArray(opt.yAxis)).toBe(true) // 全部模式双轴
  })

  it('nil decode → [ts, null] gap 标记(图表断线,不画 0)', () => {
    const opt = build('decode')
    const data = opt.series[0].data as [number, number | null][]
    expect(data).toEqual([
      [1000, 120.5],
      [2000, null], // 无解码槽位 → gap(断线)
      [3000, 80],
    ])
    // 全部模式两条系列同样断线
    const optAll = build('all')
    expect(optAll.series[0].connectNulls).toBe(false)
    expect(optAll.series[1].connectNulls).toBe(false)
  })

  it('Tooltip valueFormatter:数值 → formatThroughput,非数值 → 「—」', () => {
    const opt = build('decode')
    const fmt = opt.tooltip.valueFormatter as (v: unknown) => string
    expect(fmt(120.5)).toBe(formatThroughput(120.5))
    expect(fmt(null)).toBe('—')
    expect(fmt(undefined)).toBe('—')
  })

  it('Tooltip 时间轴标题:fmtTime 语义化(HH:mm:ss),非数值 → 「—」', () => {
    const opt = build('decode')
    const fmt = opt.tooltip.axisValueFormatter as (v: unknown) => string
    expect(fmt(0)).toBe(fmtTime(0))
    expect(fmt('x')).toBe('—')
  })

  it('纵轴 formatter:formatThroughputAxis 无单位(阈值双侧与截断一致)', () => {
    const opt = build('decode')
    const f = (opt.yAxis as Record<string, any>).axisLabel.formatter as (v: number) => string
    expect(f(9999)).toBe('9,999') // <10000:千分位全显
    expect(f(9999.99)).toBe('9,999.99')
    expect(f(10000)).toBe('10K') // ≥10000:缩写无空格
    expect(f(12567)).toBe('12.56K')
    expect(f(1250000)).toBe('1.25M')
    expect(f(0)).toBe('0')
    // 与权威函数一致
    for (const v of [1, 999, 9999, 10000, 12567, 1250000]) {
      expect(f(v)).toBe(formatThroughputAxis(v))
    }
  })

  it('确认空闲 0 → 数据保留 0(实线连续),Tooltip「0 tok/s」;未知 null → gap 断线', () => {
    const opt = buildThroughputOption({
      points: [
        { ts: 1000, decode_tok_s: 0, prefill_tok_s: 0 }, // 确认空闲 → 0
        { ts: 2000, decode_tok_s: null, prefill_tok_s: null }, // 采集失败/未知 → null
        { ts: 3000, decode_tok_s: 66.6, prefill_tok_s: null }, // 生成中 → 实际值
      ],
      mode: 'decode',
      palette,
      nowTs: 3000,
      windowMs: 5 * 60 * 1000,
    }) as Record<string, any>
    expect(opt.series[0].data).toEqual([
      [1000, 0],
      [2000, null],
      [3000, 66.6],
    ])
    expect(opt.series[0].connectNulls).toBe(false)
    const fmt = opt.tooltip.valueFormatter as (v: unknown) => string
    expect(fmt(0)).toBe('0 tok/s')
  })
})

describe('buildThroughputOption(v1.0.6 视觉规范:纵轴单位/网格顶)', () => {
  it('纵轴单位由轴名明示 tok/s;单指标网格顶 24px、双指标 34px(轴名/图例留白)', () => {
    const base = { points: [], palette, nowTs: 3000, windowMs: 5 * 60 * 1000 }
    const single = buildThroughputOption({ ...base, mode: 'decode' }) as Record<string, any>
    expect(single.yAxis.name).toBe('tok/s')
    expect(single.grid.top).toBe(24)
    const dual = buildThroughputOption({ ...base, mode: 'all' }) as Record<string, any>
    expect(dual.grid.top).toBe(34)
    expect(Array.isArray(dual.yAxis)).toBe(true)
    expect(dual.yAxis[0].name).toBe('tok/s')
  })
})
