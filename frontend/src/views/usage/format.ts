// 用量页私有工具:日期/范围计算与桶标签(数字格式化复用 @/utils/format)。
import { fmtHourMin, fmtMonthDay } from '@/utils/format'
import type { RequestLogItem } from '@/api/types'

const pad2 = (n: number): string => String(n).padStart(2, '0')

/** 本地时区 YYYY-MM-DD */
export function toDateStr(d: Date): string {
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`
}

/** 解析 YYYY-MM-DD 为本地零点 Date;非法返回 null */
export function parseDateStr(s: string): Date | null {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(s)
  if (!m) return null
  const d = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]))
  return Number.isNaN(d.getTime()) ? null : d
}

export function todayStr(): string {
  return toDateStr(new Date())
}

/** 日期字符串加减天数(本地时区) */
export function shiftDays(dateStr: string, days: number): string {
  const d = parseDateStr(dateStr)
  if (!d) return dateStr
  d.setDate(d.getDate() + days)
  return toDateStr(d)
}

/** 含首尾的天数跨度;非法返回 NaN */
export function daySpanInclusive(from: string, to: string): number {
  const a = parseDateStr(from)
  const b = parseDateStr(to)
  if (!a || !b) return NaN
  return Math.round((b.getTime() - a.getTime()) / 86_400_000) + 1
}

export type RangeKey = 'today' | 'yesterday' | '7d' | '30d' | 'custom'
export type PresetRange = Exclude<RangeKey, 'custom'>

/** 预设范围对应的本地日期(用于 daily/requests 端点的 from/to) */
export function presetRangeDates(range: PresetRange): { from: string; to: string } {
  const today = todayStr()
  switch (range) {
    case 'today':
      return { from: today, to: today }
    case 'yesterday': {
      const y = shiftDays(today, -1)
      return { from: y, to: y }
    }
    case '7d':
      return { from: shiftDays(today, -6), to: today }
    case '30d':
      return { from: shiftDays(today, -29), to: today }
  }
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

/** 小时 0–23 → "HH:00"(小时趋势图 X 轴标签);非法 → ''。 */
export function fmtHourLabel(hour: number | null | undefined): string {
  if (hour === null || hour === undefined || !Number.isInteger(hour) || hour < 0 || hour > 23) {
    return ''
  }
  return `${pad2(hour)}:00`
}

/** 毫秒耗时人性化:≥1000ms → "x.x s";否则 "N ms"(请求表 TTFT/耗时列共用)。
 *  保留原因(v1.0.2 §8 裁定):TTFT 需亚秒精度(1.5 s 不得取整成 2 s),
 *  formatDuration 只到整数秒,会丢信息——故不并入统一时长函数。 */
export function fmtMsHuman(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms) || ms < 0) return '—'
  if (ms >= 1000) return `${(ms / 1000).toFixed(1)} s`
  return `${Math.round(ms)} ms`
}
