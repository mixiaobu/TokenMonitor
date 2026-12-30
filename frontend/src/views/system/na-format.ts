// 系统页显示格式 — 格式化函数唯一来源是 @/utils/format（本文件只做系统页再导出 + NA 常量）。
export {
  fmtInt,
  fmtNum1,
  fmtPct,
  fmtGiB,
  fmtGiBRatio,
  fmtGiBAxis,
  fmtMHz,
  fmtTempC,
  fmtWatt,
  formatExactInteger,
  formatTokenUsage,
  formatTokenCapacity,
  formatModelParams,
  formatThroughput,
  formatRequestCount,
  formatBytes,
  formatMemFromMB,
  formatMemRatio,
  formatPower,
  formatFrequency,
  formatPercent,
  formatPercentFromRatio,
  formatDuration,
} from '@/utils/format'

/** 不可得值：em dash（不可得值一律「—」，不得伪造数值）。 */
export const NA = '—'