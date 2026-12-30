// 系统页显示格式 — 格式化函数唯一来源是 @/utils/format（本文件只做系统页再导出 + NA 常量）。
// v1.0.2：deprecated 旧别名（fmtInt/fmtNum1/fmtPct/fmtGiB/fmtGiBRatio/fmtGiBAxis/fmtMHz/fmtWatt）
// 已确认零调用方并随 format.ts 一并删除；fmtTempC 非别名（温度保留实现）继续再导出。
export {
  fmtTempC,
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
