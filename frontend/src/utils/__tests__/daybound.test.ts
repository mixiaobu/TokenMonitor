// daybound 纯日期函数测试(契约 v1.0.2 §4):可控输入,不依赖真实时钟。
// 覆盖:常规/跨月/跨年/闰年/DST/休眠跨天/跨午夜长请求/客户端时区不同。
import { describe, expect, it } from 'vitest'
import { isDateStr, presetRangeFor, shiftDateStr } from '../daybound'

describe('isDateStr', () => {
  it('接受合法 YYYY-MM-DD', () => {
    expect(isDateStr('2026-12-30')).toBe(true)
    expect(isDateStr('2024-02-29')).toBe(true) // 闰年
    expect(isDateStr('1999-12-31')).toBe(true)
  })

  it('拒绝非法日期/格式', () => {
    expect(isDateStr('2026-02-30')).toBe(false) // 2 月无 30 日
    expect(isDateStr('2025-02-29')).toBe(false) // 2025 非闰年
    expect(isDateStr('2026-13-01')).toBe(false)
    expect(isDateStr('2026-00-10')).toBe(false)
    expect(isDateStr('26-01-01')).toBe(false)
    expect(isDateStr('2026/1/1')).toBe(false)
    expect(isDateStr('')).toBe(false)
    expect(isDateStr(null)).toBe(false)
    expect(isDateStr(undefined)).toBe(false)
    expect(isDateStr(20261230)).toBe(false)
  })
})

describe('shiftDateStr', () => {
  it('常规加减天', () => {
    expect(shiftDateStr('2026-12-30', -1)).toBe('2026-12-29')
    expect(shiftDateStr('2026-12-30', 1)).toBe('2026-12-31')
    expect(shiftDateStr('2026-12-30', 0)).toBe('2026-12-30')
  })

  it('跨月/跨年(含闰年 2/29)', () => {
    expect(shiftDateStr('2026-03-01', -1)).toBe('2026-02-28') // 2026 非闰年
    expect(shiftDateStr('2024-03-01', -1)).toBe('2024-02-29') // 2024 闰年
    expect(shiftDateStr('2024-02-28', 2)).toBe('2024-03-01')
    expect(shiftDateStr('2026-12-31', 1)).toBe('2027-01-01')
    expect(shiftDateStr('2027-01-01', -1)).toBe('2026-12-31')
    expect(shiftDateStr('2100-03-01', -1)).toBe('2100-02-28') // 2100 非闰年(百年不闰)
    expect(shiftDateStr('2000-03-01', -1)).toBe('2000-02-29') // 2000 闰年(四百年再闰)
  })

  it('休眠跨天:任意天数偏移仍为纯日历算术', () => {
    expect(shiftDateStr('2026-12-30', 3)).toBe('2027-01-02')
    // 2024 为闰年(366 天):2024-01-01 + 366 = 2025-01-01,再 + 34 = 2025-02-04。
    expect(shiftDateStr('2024-01-01', 400)).toBe('2025-02-04')
  })

  it('DST 切换日不受影响(纯字符串日历,无 23/25 小时日问题)', () => {
    // 美国 2026-03-08 DST 开始(当地 23 小时日)、2026-11-01 结束(25 小时日)。
    expect(shiftDateStr('2026-03-07', 1)).toBe('2026-03-08')
    expect(shiftDateStr('2026-03-08', 1)).toBe('2026-03-09')
    expect(shiftDateStr('2026-10-31', 1)).toBe('2026-11-01')
    expect(shiftDateStr('2026-11-01', 1)).toBe('2026-11-02')
  })

  it('往返一致:+N 再 −N 回到原日期(连续 400 天含闰年)', () => {
    let d = '2024-01-01'
    for (let i = 0; i < 400; i += 1) d = shiftDateStr(d, 1)
    for (let i = 0; i < 400; i += 1) d = shiftDateStr(d, -1)
    expect(d).toBe('2024-01-01')
  })

  it('非法输入原样返回', () => {
    expect(shiftDateStr('bad', 1)).toBe('bad')
    expect(shiftDateStr('2026-02-30', 1)).toBe('2026-02-30')
  })
})

describe('presetRangeFor', () => {
  it('常规:今日/昨日/近7天/近30天(含首尾)', () => {
    const t = '2026-12-30'
    expect(presetRangeFor('today', t)).toEqual({ from: '2026-12-30', to: '2026-12-30' })
    expect(presetRangeFor('yesterday', t)).toEqual({ from: '2026-12-29', to: '2026-12-29' })
    expect(presetRangeFor('7d', t)).toEqual({ from: '2026-12-24', to: '2026-12-30' })
    expect(presetRangeFor('30d', t)).toEqual({ from: '2026-12-01', to: '2026-12-30' })
  })

  it('23:59:59→00:00:00:统计日推进一天,预设范围整体滑动一天', () => {
    // 同一预设在不同 serverToday 下独立重算(无客户端时钟参与)。
    const before = presetRangeFor('today', '2026-12-30')
    const after = presetRangeFor('today', '2026-12-31')
    expect(before).toEqual({ from: '2026-12-30', to: '2026-12-30' })
    expect(after).toEqual({ from: '2026-12-31', to: '2026-12-31' })
    const y7Before = presetRangeFor('7d', '2026-12-30')
    const y7After = presetRangeFor('7d', '2026-12-31')
    expect(y7Before?.from).toBe('2026-12-24')
    expect(y7After?.from).toBe('2026-12-25')
  })

  it('跨月:月初的昨日/近7天回退到上月', () => {
    expect(presetRangeFor('yesterday', '2026-03-01')).toEqual({ from: '2026-02-28', to: '2026-02-28' })
    expect(presetRangeFor('7d', '2026-03-01')).toEqual({ from: '2026-02-23', to: '2026-03-01' })
    expect(presetRangeFor('yesterday', '2024-03-01')).toEqual({ from: '2024-02-29', to: '2024-02-29' })
  })

  it('跨年:元旦的昨日/近7天回退到上一年', () => {
    expect(presetRangeFor('yesterday', '2027-01-01')).toEqual({ from: '2026-12-31', to: '2026-12-31' })
    expect(presetRangeFor('7d', '2027-01-01')).toEqual({ from: '2026-12-26', to: '2027-01-01' })
    expect(presetRangeFor('30d', '2027-01-01')).toEqual({ from: '2026-12-03', to: '2027-01-01' })
  })

  it('闰年 2/29:近7天窗口跨越闰日', () => {
    const r = presetRangeFor('7d', '2024-03-01')
    expect(r).toEqual({ from: '2024-02-24', to: '2024-03-01' })
    expect(r !== null && r.from <= '2024-02-29' && '2024-02-29' <= r.to).toBe(true)
    // 2/29 当天:昨日=2/28,近7天含 2/23–2/29
    expect(presetRangeFor('yesterday', '2024-02-29')).toEqual({ from: '2024-02-28', to: '2024-02-28' })
    expect(presetRangeFor('7d', '2024-02-29')).toEqual({ from: '2024-02-23', to: '2024-02-29' })
  })

  it('DST 切换:日期字符串结果与切换无关', () => {
    // 美国 DST:2026-03-08(春进)/2026-11-01(秋退)。纯日期函数不受小时数影响。
    expect(presetRangeFor('7d', '2026-03-08')).toEqual({ from: '2026-03-02', to: '2026-03-08' })
    expect(presetRangeFor('7d', '2026-11-01')).toEqual({ from: '2026-10-26', to: '2026-11-01' })
  })

  it('休眠跨天:serverToday 跳变多日后范围正确重算', () => {
    // 客户端休眠 3 天:统计日从 2026-12-30 跳到 2027-01-02。
    expect(presetRangeFor('today', '2027-01-02')).toEqual({ from: '2027-01-02', to: '2027-01-02' })
    expect(presetRangeFor('7d', '2027-01-02')).toEqual({ from: '2026-12-27', to: '2027-01-02' })
  })

  it('跨午夜长请求:范围锚定 serverToday,与请求开始时刻无关', () => {
    // 请求 23:59 开始、00:01 结束 → started_at 归开始日(后端口径);
    // 前端范围只依赖 serverToday 字符串,函数签名无时钟入参。
    expect(presetRangeFor('today', '2026-12-30')).toEqual({ from: '2026-12-30', to: '2026-12-30' })
    expect(presetRangeFor).toHaveLength(2)
  })

  it('客户端/服务端时区不同:一律用 server_today(函数不读本地时钟)', () => {
    // 同一 serverToday 在任何客户端时区下结果相同——函数不依赖 Date.now/时区。
    const a = presetRangeFor('yesterday', '2026-12-30')
    const b = presetRangeFor('yesterday', '2026-12-30')
    expect(a).toEqual(b)
    expect(a).toEqual({ from: '2026-12-29', to: '2026-12-29' })
  })

  it('custom/未知 key/非法 serverToday → null(自定义范围保持不变)', () => {
    expect(presetRangeFor('custom', '2026-12-30')).toBeNull()
    expect(presetRangeFor('nope', '2026-12-30')).toBeNull()
    expect(presetRangeFor('today', 'bad')).toBeNull()
    expect(presetRangeFor('today', '2026-02-30')).toBeNull()
    expect(presetRangeFor('today', '')).toBeNull()
  })
})
