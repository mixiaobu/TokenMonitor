// 统计日(server_today)纯日期逻辑 — 契约 v1.0.2 §4。
// 统计日唯一权威 = 运行 TokenMonitor 的主机本地时区(server_today,YYYY-MM-DD 字符串)。
// 本模块只做日期字符串运算(UTC 日历算术),不依赖时钟对象/本地时区/DST:
// 客户端时区不同、休眠跨天、跨午夜长请求等场景结果一致,且可被 vitest 可控时钟测试。

const DATE_RE = /^(\d{4})-(\d{2})-(\d{2})$/

/** 校验 YYYY-MM-DD 字符串(历年份范围;月/日按日历合法性校验)。非法 → false。 */
export function isDateStr(s: unknown): s is string {
  if (typeof s !== 'string') return false
  const m = DATE_RE.exec(s)
  if (!m) return false
  const y = Number(m[1])
  const mo = Number(m[2])
  const d = Number(m[3])
  if (y < 1900 || y > 9999 || mo < 1 || mo > 12 || d < 1 || d > 31) return false
  // UTC 日历合法性:构造后回读一致(如 2025-02-30 → 3 月 2 日 → 不等 → 非法)。
  const t = Date.UTC(y, mo - 1, d)
  const back = new Date(t)
  return (
    back.getUTCFullYear() === y &&
    back.getUTCMonth() === mo - 1 &&
    back.getUTCDate() === d
  )
}

/** 日期字符串加减 N 天(纯日历算术,不受本地时区/DST/系统时钟影响)。非法输入 → 原样返回。 */
export function shiftDateStr(dateStr: string, days: number): string {
  if (!isDateStr(dateStr) || !Number.isFinite(days)) return dateStr
  const m = DATE_RE.exec(dateStr) as RegExpExecArray
  const t = Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3])) + days * 86_400_000
  const back = new Date(t)
  const p = (v: number): string => String(v).padStart(2, '0')
  return `${back.getUTCFullYear()}-${p(back.getUTCMonth() + 1)}-${p(back.getUTCDate())}`
}

export type PresetRangeKey = 'today' | 'yesterday' | '7d' | '30d'

/**
 * 预设范围 → 滑动日期区间 {from,to}(含首尾)。today=serverToday 当日;
 * yesterday=前一日;7d/30d=含 serverToday 在内向前推 6/29 天。
 * custom 或非法 key → null(调用方保持自定义起止不变);serverToday 非法 → null。
 */
export function presetRangeFor(
  rangeKey: string,
  serverToday: string,
): { from: string; to: string } | null {
  if (!isDateStr(serverToday)) return null
  switch (rangeKey) {
    case 'today':
      return { from: serverToday, to: serverToday }
    case 'yesterday': {
      const y = shiftDateStr(serverToday, -1)
      return { from: y, to: y }
    }
    case '7d':
      return { from: shiftDateStr(serverToday, -6), to: serverToday }
    case '30d':
      return { from: shiftDateStr(serverToday, -29), to: serverToday }
    default:
      return null
  }
}
