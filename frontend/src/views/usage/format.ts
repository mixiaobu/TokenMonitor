// 用量页私有工具:日期/范围计算与桶标签(数字格式化复用 @/utils/format;
// 日期算术复用 @/utils/daybound——UTC 日历运算唯一权威,避免本地 Date +
// 浮点毫秒除的第二套口径(DST 时区跨日误差))。
import { fmtHourMin, fmtMonthDay } from '@/utils/format'
import { isDateStr, presetRangeFor, shiftDateStr } from '@/utils/daybound'
import type { RequestLogItem } from '@/api/types'

const pad2 = (n: number): string => String(n).padStart(2, '0')

/** 本地时区 YYYY-MM-DD */
export function toDateStr(d: Date): string {
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`
}

export function todayStr(): string {
  return toDateStr(new Date())
}

/** 日期字符串加减天数(UTC 日历算术,不受本地时区/DST 影响);非法原样返回 */
export function shiftDays(dateStr: string, days: number): string {
  return shiftDateStr(dateStr, days)
}

/** 含首尾的天数跨度(UTC 日历算术,精确整数);非法返回 NaN */
export function daySpanInclusive(from: string, to: string): number {
  if (!isDateStr(from) || !isDateStr(to)) return NaN
  const a = Date.UTC(Number(from.slice(0, 4)), Number(from.slice(5, 7)) - 1, Number(from.slice(8, 10)))
  const b = Date.UTC(Number(to.slice(0, 4)), Number(to.slice(5, 7)) - 1, Number(to.slice(8, 10)))
  return (b - a) / 86_400_000 + 1
}

export type RangeKey = 'today' | 'yesterday' | '7d' | '30d' | 'custom'
export type PresetRange = Exclude<RangeKey, 'custom'>

/** 预设范围对应的本地日期(用于 daily/requests 端点的 from/to);
 *  与 UsageView.effectiveDates 同源同算术(daybound.presetRangeFor)。 */
export function presetRangeDates(range: PresetRange): { from: string; to: string } {
  return presetRangeFor(range, todayStr()) ?? { from: todayStr(), to: todayStr() }
}

/** 趋势桶 X 轴标签:hour → HH:mm;day → MM-DD */
export function fmtBucketLabel(ts: number, granularity: string): string {
  if (!Number.isFinite(ts)) return ''
  return granularity === 'hour' ? fmtHourMin(ts) : fmtMonthDay(ts)
}

/** 时间戳 → MM-DD HH:mm(请求记录时间列) */
export function fmtDateTime(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms)) return '—'
  return `${fmtMonthDay(ms)} ${fmtHourMin(ms)}`
}

export const REQUEST_STATUS_TEXT: Record<RequestLogItem['status'], string> = {
  completed: '完成',
  interrupted: '中断',
  failed: '失败',
}

/** Unix ms → 本地 YYYY-MM-DD HH:mm:ss(完整日期时间;「统计开始时间」提示等用)。
 *  0/负数/null/非法 → 「—」(first_recorded_at=0 表示暂无记录,调用方自行区分文案)。 */
export function fmtFullDateTime(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms) || ms <= 0) return '—'
  const d = new Date(ms)
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(
    d.getHours(),
  )}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`
}

/** 缺口类型 → 中文(冻结文档 §6.2 UsageGap.kind);未知类型原样返回(不吞信息)。 */
export function gapKindText(kind: string | null | undefined): string {
  if (!kind) return '未知'
  const map: Record<string, string> = {
    monitor_restart: '监控重启',
    engine_restart: '引擎重启',
    ring_overflow: '环形缓冲溢出',
    counter_reset: '计数器重置',
    timer_miss: '定时器缺失',
    unattributed: '未归因',
  }
  return map[kind] ?? kind
}

/** 完整性 → 中文(冻结文档 §6.4);缺失/未知 → 「—」。 */
export function completenessText(c: string | null | undefined): string {
  if (!c) return '—'
  const map: Record<string, string> = {
    complete: '完整',
    partial: '部分',
    empty: '无记录',
    unknown: '未知',
    estimated_time: '时间估算',
  }
  return map[c] ?? c
}

/** 完整性徽标色调:partial/estimated_time/unknown=警示(warn);complete=ok;empty/其他=neutral。 */
export function completenessTone(c: string | null | undefined): 'ok' | 'warn' | 'neutral' {
  if (c === 'partial' || c === 'estimated_time' || c === 'unknown') return 'warn'
  if (c === 'complete') return 'ok'
  return 'neutral'
}
