// Token 数值显示 — 单位换算统一走 @/utils/format（契约 §5）。
// 紧凑值（K/M/B）旁必须用 fmtTokenFull 提供完整千位值（title/点击）。
import { formatExactInteger, formatTokenUsage } from '@/utils/format'

/** 紧凑显示：≥1e3 起按 1000 进位缩写（1.02 K/12.34 M/1.23 B，向下截断 ≤2 位小数）；<1e3 千位整数。null → '—'。 */
export function fmtTokenCompact(n: number | null | undefined): string {
  return formatTokenUsage(n)
}

/** title 用完整千位值（紧凑显示时必带；常规值也提供，便于核对）。 */
export function fmtTokenFull(n: number | null | undefined): string {
  return formatExactInteger(n)
}