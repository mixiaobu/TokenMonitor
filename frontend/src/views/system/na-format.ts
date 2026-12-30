// 系统页显示格式 — Phase 1.5 §1/§9:格式化函数唯一来源是 @/utils/format(A 维护,只调用不修改)。
// 本文件仅做系统页局部再导出 + 补 NA 常量(「—」,spec §1 不可得值),不新增格式化实现。
export { fmtInt, fmtNum1, fmtPct, fmtGiB, fmtGiBRatio, fmtGiBAxis, fmtMHz, fmtTempC, fmtWatt } from '@/utils/format'

/** 不可得值:em dash(spec §1:一律「—」,不得伪造数值)。 */
export const NA = '—'