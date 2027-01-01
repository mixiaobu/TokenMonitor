// chart-defaults 纯函数测试(v1.0.3 Agent E):
// - 断线渲染:lineSeriesDefaults/enforceLineConnectNulls + ECharts SSR 实渲染验证;
// - 轴标签抽稀:minuteBoundaryFormatter/minuteLabelStep/dedupMinuteLabelFormatter;
// - Y 轴单位:gibAxisFormatter。
import { describe, expect, it } from 'vitest'
import { GridComponent } from 'echarts/components'
import { LineChart } from 'echarts/charts'
import { init, use } from 'echarts/core'
import { SVGRenderer } from 'echarts/renderers'
import {
  dedupMinuteLabelFormatter,
  enforceLineConnectNulls,
  gibAxisFormatter,
  lineSeriesDefaults,
  minuteBoundaryFormatter,
  minuteLabelStep,
  bucketIsFuture,
} from '../chart-defaults'

use([LineChart, GridComponent, SVGRenderer])

/** 本地时区构造时间戳(与 fmtHourMin 的本地取值一致,断言与时区无关)。 */
function at(hour: number, minute: number, second = 0): number {
  return new Date(2026, 0, 1, hour, minute, second, 0).getTime()
}

/** SSR SVG 中指定 stroke 的折线路径(断线验证用)。 */
function renderLinePaths(connectNulls: boolean): string[] {
  const chart = init(null, null, { renderer: 'svg', ssr: true, width: 400, height: 200 })
  chart.setOption({
    animation: false,
    xAxis: { type: 'category', data: ['0', '1', '2', '3'] },
    yAxis: { type: 'value' },
    series: [
      {
        type: 'line',
        data: [1, null, null, 2],
        connectNulls,
        showSymbol: false,
        lineStyle: { color: '#ff0000', width: 1.5 },
      },
    ],
  })
  const svg = chart.renderToSVGString()
  chart.dispose()
  const re = /<path d="([^"]+)"[^>]*stroke="([^"]+)"/g
  const out: string[] = []
  let m: RegExpExecArray | null
  while ((m = re.exec(svg)) !== null) {
    if (m[2] === '#ff0000') out.push(m[1])
  }
  return out
}

describe('lineSeriesDefaults', () => {
  it('折线公共样式:直折线/无符号点/缺口断线/1.5px', () => {
    const d = lineSeriesDefaults('#123456')
    expect(d.type).toBe('line')
    expect(d.connectNulls).toBe(false)
    expect(d.showSymbol).toBe(false)
    expect(d.smooth).toBe(false)
    expect(d.lineStyle).toEqual({ width: 1.5, color: '#123456' })
    expect(d.itemStyle).toEqual({ color: '#123456' })
  })

  it('extra 覆盖优先(调用方可显式改断线/线宽)', () => {
    const d = lineSeriesDefaults('#123456', {
      connectNulls: true,
      lineStyle: { width: 2, color: '#123456' },
    })
    expect(d.connectNulls).toBe(true)
    expect(d.lineStyle.width).toBe(2)
  })
})

describe('enforceLineConnectNulls', () => {
  it('未显式设置的 line series 强制 connectNulls=false,且不变更原对象', () => {
    const opt: Record<string, any> = {
      series: [{ type: 'line', data: [1] }, { type: 'bar', data: [2] }],
    }
    const out = enforceLineConnectNulls(opt)
    expect(out.series[0].connectNulls).toBe(false)
    expect(out.series[0]).not.toBe(opt.series[0])
    expect(opt.series[0].connectNulls).toBeUndefined() // 原对象不被变更
    expect(out.series[1]).toBe(opt.series[1]) // 非 line 透传
  })

  it('显式设置(含 true)尊重调用方', () => {
    const opt: Record<string, any> = { series: [{ type: 'line', data: [1], connectNulls: true }] }
    const out = enforceLineConnectNulls(opt)
    expect(out.series[0].connectNulls).toBe(true)
  })

  it('series 缺失时原样返回', () => {
    const opt = { xAxis: { type: 'value' } }
    expect(enforceLineConnectNulls(opt)).toBe(opt)
  })
})

describe('ECharts SSR 实渲染:gap 断线', () => {
  it('connectNulls=false 时 nil 缺口拆成多段子路径(不桥接)', () => {
    const paths = renderLinePaths(false)
    expect(paths.length).toBe(1)
    // 两段子路径 = 两个 M 命令(缺口两侧各一段)
    expect((paths[0].match(/M/g) ?? []).length).toBe(2)
  })

  it('connectNulls=true 时单段桥接 nil 缺口', () => {
    const paths = renderLinePaths(true)
    expect(paths.length).toBe(1)
    expect((paths[0].match(/M/g) ?? []).length).toBe(1)
  })
})

describe('minuteBoundaryFormatter', () => {
  it('仅整分钟点输出 HH:mm,亚分钟点返回空串', () => {
    const f = minuteBoundaryFormatter(1)
    expect(f(at(10, 5))).toBe('10:05')
    expect(f(at(10, 5, 30))).toBe('')
  })

  it('stepMinutes>1 按分钟取模抽稀', () => {
    const f = minuteBoundaryFormatter(2)
    expect(f(at(10, 4))).toBe('10:04')
    expect(f(at(10, 5))).toBe('')
  })
})

describe('minuteLabelStep', () => {
  it('≤30 分钟每 1 分钟;>30 分钟每 2 分钟', () => {
    expect(minuteLabelStep(30 * 60_000)).toBe(1)
    expect(minuteLabelStep(30 * 60_000 + 1)).toBe(2)
    expect(minuteLabelStep(60 * 60_000)).toBe(2)
  })
})

describe('dedupMinuteLabelFormatter', () => {
  it('相邻同分钟标签去重(仅首个输出)', () => {
    const labels = ['10:00', '10:00', '10:01']
    const tss = [0, 1000, 2000]
    const f = dedupMinuteLabelFormatter(labels, tss, 1)
    expect(f(labels[0], 0)).toBe('10:00')
    expect(f(labels[1], 1)).toBe('')
    expect(f(labels[2], 2)).toBe('10:01')
  })

  it('stepMinutes 取模抽稀 + 去重叠加', () => {
    const labels = ['10:05', '10:06', '10:07']
    const tss = [at(10, 5), at(10, 6), at(10, 7)]
    const f = dedupMinuteLabelFormatter(labels, tss, 2)
    expect(f(labels[0], 0)).toBe('') // 5 % 2 = 1 → 抽稀
    expect(f(labels[1], 1)).toBe('10:06')
    expect(f(labels[2], 2)).toBe('') // 7 % 2 = 1 → 抽稀
  })
})

describe('gibAxisFormatter', () => {
  it('MB 按 MiB 转 GiB 轴标签;null → 「—」', () => {
    const f = gibAxisFormatter()
    expect(f(32768)).toBe('32 GiB')
    expect(f(1536)).toBe('1.5 GiB')
    expect(f(null as unknown as number)).toBe('—')
  })
})

describe('bucketIsFuture(用量趋势未来桶判定,契约 v1.0.5 §10)', () => {
  it('桶起始晚于 now → 未来桶;等于/早于 now → 已发生(进行中桶照常显示)', () => {
    expect(bucketIsFuture(1001, 1000)).toBe(true)
    expect(bucketIsFuture(1000, 1000)).toBe(false) // 当前进行中桶属已发生
    expect(bucketIsFuture(999, 1000)).toBe(false)
  })
})
