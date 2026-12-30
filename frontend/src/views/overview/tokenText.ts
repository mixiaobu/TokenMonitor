// Token 数值显示 — spec §1/§5:千分位整数;≥1e6 允许紧凑 K/M/B,但必须 title 提供完整数字。
// utils/format.ts 由 A 维护(不可改),故紧凑 Token 格式化放在概览页边界内;主代理如需可上移。
import { fmtInt } from '@/utils/format'

function trimZero(v: number): string {
  const s = v.toFixed(1)
  return s.endsWith('.0') ? s.slice(0, -2) : s
}

/** 紧凑显示:≥1e9 → 1.2B;≥1e6 → 12.3M;<1e6 千分位整数(431,393)。null → '—'。 */
export function fmtTokenCompact(n: number | null | undefined): string {
  if (n === null || n === undefined || !Number.isFinite(n)) return '—'
  const abs = Math.abs(n)
  if (abs >= 1e9) return trimZero(n / 1e9) + 'B'
  if (abs >= 1e6) return trimZero(n / 1e6) + 'M'
  return fmtInt(n)
}

/** title 用完整千分位值(紧凑显示时必带;常规值也提供,便于核对)。 */
export function fmtTokenFull(n: number | null | undefined): string {
  return fmtInt(n)
}