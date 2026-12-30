// 数字/时间格式化工具 — Phase 1.5 spec §1「单位统一」唯一来源。
// 约定:千分位整数;紧凑 K/M/B 最多 2 位小数去尾随零、进位升档(≥1e6 场景须以 title/点击提供完整值);
// 速度 tok/s 1 位小数;显存/内存 GiB 1 位小数(禁止 MB 轴);频率 MHz 整数;
// 温度 °C 整数;百分比 % 整数(高精度比率用 fmtRatePrecise,如 95.19%);功率 W 1 位小数;
// 时长自适应 fmtDurationAdaptive(ms/秒/分秒/时分/天);不可得值一律「—」。

/** 千分位整数(1,286,492)。 */
export function fmtInt(n: number | null | undefined): string {
  if (n === null || n === undefined || !Number.isFinite(n)) return '—'
  const r = Math.round(n)
  return (r === 0 ? 0 : r).toLocaleString('zh-CN') // -0 归一为 0(避免「-0」)
}

/** 浮点(1 位小数);null → '—'。 */
export function fmtNum1(n: number | null | undefined): string {
  if (n === null || n === undefined || !Number.isFinite(n)) return '—'
  return n.toFixed(1)
}

/** 百分比(整数,如 46%)。 */
export function fmtPct(n: number | null | undefined): string {
  if (n === null || n === undefined || !Number.isFinite(n)) return '—'
  return `${Math.round(n)}%`
}

/** 比率(0–1 分数,如缓存命中率 = Σcached/Σinput)→ 整数百分比;null → 「—」。
 *  与 fmtPct 区分:fmtPct 接收已是百分数的值(0–100,如 CPU/显卡使用率),
 *  本函数接收分数(0–1)并 ×100(缓存命中率等 API 字段返回分数)。 */
export function fmtRate(n: number | null | undefined): string {
  if (n === null || n === undefined || !Number.isFinite(n)) return '—'
  return `${Math.round(n * 100)}%`
}

/**
 * 高精度百分比(输入已是百分数 0–100):保留 2 位小数并去尾随零
 * (95.193 → "95.19%",95.20 → "95.2%",100 → "100%");null/NaN → 「—」。
 * 用途:缓存命中率等需要小数精度的比率展示(规格:如 95.19%)。
 */
export function fmtPctPrecise(n: number | null | undefined): string {
  if (n === null || n === undefined || !Number.isFinite(n)) return '—'
  return trimZeroStr(n.toFixed(2)) + '%'
}

/**
 * 高精度比率(输入 0–1 分数)→ 2 位小数百分比、去尾随零(0.95193 → "95.19%");
 * null/NaN → 「—」。与 fmtRate(整数 %)配对:需要小数精度时用本函数。
 */
export function fmtRatePrecise(n: number | null | undefined): string {
  if (n === null || n === undefined || !Number.isFinite(n)) return '—'
  return fmtPctPrecise(n * 100)
}

/** 紧凑单位(图表 Y 轴,spec §1 K/M/B):1.2K / 12.35K / 3.4M / 1.1B,最多 2 位小数去尾随零;
 *  四舍五入进位到 1000 时自动升档(999,999 → 1M,绝不出现 1000K/1000M);
 *  <1000 保留必要小数(42.5 → "42.5")。 */
export function fmtCompact(n: number): string {
  return compactTier(n, false)
}

/**
 * Token 紧凑显示(spec §1):≥1e9 → B,≥1e6 → M,≥1e3 → K,其余回退千分位整数。
 * 最多 2 位小数去尾随零(12.35K/8.93M;1.0K→1K,12.30K→12.3K);进位升档同上(绝不 1000K)。
 * 规范仅允许 ≥1e6 紧凑;调用方展示紧凑值时必须同时以 title/点击提供 fmtInt 完整值。
 */
export function fmtTokenCompact(n: number | null | undefined): string {
  if (n === null || n === undefined || !Number.isFinite(n)) return '—'
  return compactTier(n, true)
}

/** 紧凑档位共用实现:tokenFallback=true 时 <1000 回退千分位整数(fmtTokenCompact),
 *  否则原样输出(fmtCompact 图表轴)。进位保护:某档四舍五入到 2 位小数 ≥1000 时升入上一档。 */
function compactTier(n: number, tokenFallback: boolean): string {
  const abs = Math.abs(n)
  if (abs >= 1e9) return trimZeroStr((n / 1e9).toFixed(2)) + 'B'
  if (abs >= 1e6) {
    const s = trimZeroStr((n / 1e6).toFixed(2))
    return Math.abs(Number(s)) >= 1000 ? trimZeroStr((n / 1e9).toFixed(2)) + 'B' : s + 'M'
  }
  if (abs >= 1e3) {
    const s = trimZeroStr((n / 1e3).toFixed(2))
    return Math.abs(Number(s)) >= 1000 ? trimZeroStr((n / 1e6).toFixed(2)) + 'M' : s + 'K'
  }
  if (tokenFallback) return fmtInt(n)
  return Number.isInteger(n) ? String(n) : trimZeroStr(n.toFixed(2))
}

/**
 * Token 完整值显示(spec §1):千分位整数,不可得「—」。
 * 与 fmtTokenCompact 配对:紧凑值(K/M/B)旁必须提供本函数完整值(title)。
 */
export function fmtTokenFull(n: number | null | undefined): string {
  return fmtInt(n)
}

function trimZero(v: number): string {
  const s = v.toFixed(1)
  return s.endsWith('.0') ? s.slice(0, -2) : s
}

/** 字符串去尾随零(保留至少整数位):"95.19"→"95.19","95.20"→"95.2","100.00"→"100"。 */
function trimZeroStr(s: string): string {
  return s.includes('.') ? s.replace(/\.?0+$/, '') : s
}

/** 毫秒 → 「33h 51m」/「5m 12s」/「12s」(向上取整秒)。 */
export function fmtDuration(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms) || ms < 0) return '—'
  const totalS = Math.max(1, Math.round(ms / 1000))
  const h = Math.floor(totalS / 3600)
  const m = Math.floor((totalS % 3600) / 60)
  const s = totalS % 60
  if (h > 0) return `${h}h ${m}m`
  if (m > 0) return `${m}m ${s}s`
  return `${s}s`
}

/**
 * 毫秒时长按量级自适应(运行时长/耗时通用,规格:ms/秒/分秒/时分/天):
 * <1s → 「N ms」;<1m → 「N s」;<1h → 「Nm Ns」(秒为 0 时省略);
 * <24h → 「Nh Nm」(分为 0 时省略);≥24h → 「Nd Nh」(时为 0 时省略)。
 * 负值/null/NaN/Infinity → 「—」。与 fmtDuration 区分:本函数覆盖 ms 级与天级。
 */
export function fmtDurationAdaptive(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms) || ms < 0) return '—'
  if (ms < 1000) return `${Math.round(ms)} ms`
  const totalS = Math.round(ms / 1000)
  if (totalS < 60) return `${totalS} s`
  const m = Math.floor(totalS / 60)
  if (m < 60) {
    const s = totalS % 60
    return s > 0 ? `${m}m ${s}s` : `${m}m`
  }
  const h = Math.floor(m / 60)
  if (h < 24) {
    const rm = m % 60
    return rm > 0 ? `${h}h ${rm}m` : `${h}h`
  }
  const d = Math.floor(h / 24)
  const rh = h % 24
  return rh > 0 ? `${d}d ${rh}h` : `${d}d`
}

/** Unix ms → 本地 HH:mm:ss。 */
export function fmtTime(ts: number | null | undefined): string {
  if (ts === null || ts === undefined || !Number.isFinite(ts)) return '—'
  const d = new Date(ts)
  const p = (v: number) => String(v).padStart(2, '0')
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
}

/** Unix ms → 本地 MM-DD。非法时间戳 → 空串(轴标签场景)。 */
export function fmtMonthDay(ts: number): string {
  if (!Number.isFinite(ts)) return ''
  const d = new Date(ts)
  const p = (v: number) => String(v).padStart(2, '0')
  return `${p(d.getMonth() + 1)}-${p(d.getDate())}`
}

/** Unix ms → 本地 HH:mm。非法时间戳 → 空串(轴标签场景)。 */
export function fmtHourMin(ts: number): string {
  if (!Number.isFinite(ts)) return ''
  const d = new Date(ts)
  const p = (v: number) => String(v).padStart(2, '0')
  return `${p(d.getHours())}:${p(d.getMinutes())}`
}

/** MB → 「24.1 / 32 GB」分子(1 位小数 GB)。legacy:新代码用 fmtGiB(带单位)。 */
export function mbToGb(mb: number | null | undefined): string {
  if (mb === null || mb === undefined || !Number.isFinite(mb)) return '—'
  return (mb / 1024).toFixed(1)
}

/** 显存/内存 GiB(1 位小数,spec §1;输入 MB,除以 1024)。null → 「—」。 */
export function fmtGiB(mb: number | null | undefined): string {
  if (mb === null || mb === undefined || !Number.isFinite(mb)) return '—'
  return `${(mb / 1024).toFixed(1)} GiB`
}

/** 显存/内存「已用 / 总量 GiB」(如 12.3 / 31.4 GiB);总量不可得 → 「—」。 */
export function fmtGiBRatio(usedMb: number | null | undefined, totalMb: number | null | undefined): string {
  if (usedMb === null || usedMb === undefined || !Number.isFinite(usedMb)) return '—'
  if (totalMb === null || totalMb === undefined || !Number.isFinite(totalMb)) return fmtGiB(usedMb)
  return `${(usedMb / 1024).toFixed(1)} / ${(totalMb / 1024).toFixed(1)} GiB`
}

/** GiB 坐标轴标签(系统页显存轴,spec §7:轴标签如 20 GiB,禁止 MB 轴)。输入已是 GiB 数值。 */
export function fmtGiBAxis(gib: number): string {
  if (!Number.isFinite(gib)) return '—'
  return Number.isInteger(gib) ? `${gib} GiB` : `${trimZero(gib)} GiB`
}

/** 生成速度 tok/s(1 位小数,spec §1)。null → 「—」。 */
export function fmtTokPerSec(n: number | null | undefined): string {
  if (n === null || n === undefined || !Number.isFinite(n)) return '—'
  return `${n.toFixed(1)} tok/s`
}

/** 频率 MHz(整数,spec §1)。null → 「—」。 */
export function fmtMHz(n: number | null | undefined): string {
  if (n === null || n === undefined || !Number.isFinite(n)) return '—'
  return `${Math.round(n)} MHz`
}

/** 温度 °C(整数,spec §1)。null → 「—」。 */
export function fmtTempC(n: number | null | undefined): string {
  if (n === null || n === undefined || !Number.isFinite(n)) return '—'
  return `${Math.round(n)} °C`
}

/** 功率 W(1 位小数,spec §1)。null → 「—」。 */
export function fmtWatt(n: number | null | undefined): string {
  if (n === null || n === undefined || !Number.isFinite(n)) return '—'
  return `${n.toFixed(1)} W`
}
