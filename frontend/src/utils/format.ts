// 数字/时间格式化工具 — 全项目单位换算的唯一权威实现。
// compactCore 带基础档单位（formatBytes=B、formatMemFromMB=MiB）；时间格式按场景三函数
// formatIntervalMs/formatLatencyMs/formatUptimeMs。
//
// 核心规则:
// - 紧凑值（K/M/B/T、KiB/GiB…）一律向下截断（floor，禁止 toFixed 四舍五入提前进位：
//   999999 绝不能显示 1 M），最多 2 位小数、去尾随零、数字与单位间一个半角空格。
// - 十进制进位用 1000、二进制进位用 1024；截断用 BigInt 整数商余实现，以输入的十进制
//   字符串表示为精确依据，杜绝浮点误差（1150000 → "1.15 M"；真值 <1.15 才得 "1.14 M"）。
// - 超 2^53 支持 bigint / 数字字符串输入（精确）；number 超安全整数时按其十进制字符串
//   表示尽力而为（String() 对 <1e21 的整数精确，指数形式也可解析）。
// - null/undefined/NaN/Infinity/非法字符串 → 「—」；真实 0 → `0`（tok/s、W、MHz、B 等
//   自带单位的函数显示 `0 <单位>`）；负数按绝对值选档、保留符号（如 -1500 → "-1.5 K"）。
// - 完整整数值一律千位分隔（formatExactInteger）；紧凑值旁必须用 title/点击提供完整值。
// - 百分比用原始数值计算，禁止用格式化后的字符串反算。

/** 可接受数值输入：number/bigint/数字字符串；null/undefined → 「—」。 */
export type NumericInput = number | bigint | string | null | undefined

const EM_DASH = '—'

/** 两位补零（时间格式化内部用）。 */
function pad2(v: number): string {
  return String(v).padStart(2, '0')
}

/** 十进制单位档（下标 i 对应 base^i）。 */
const DECIMAL_TIERS = ['K', 'M', 'B', 'T'] as const
const BINARY_TIERS = ['K', 'M', 'G'] as const

// ---------------------------------------------------------------------------
// 内部：精确十进制解析（BigInt 商余的基础）
// ---------------------------------------------------------------------------

/** 精确十进制表示：value = sign × digits ÷ 10^scale（scale < 0 表示 digits × 10^-scale）。 */
interface Parsed {
  neg: boolean
  digits: bigint
  scale: number
}

/**
 * 把输入解析为精确十进制。bigint/数字字符串精确；number 用 String() 的最短往返十进制
 * 表示（含 1e+21 这类指数形式），不引入额外浮点误差。
 * null/undefined/NaN/Infinity/无法解析 → null。
 */
function parseDecimal(n: NumericInput): Parsed | null {
  if (n === null || n === undefined) return null
  if (typeof n === 'bigint') {
    return { neg: n < 0n, digits: n < 0n ? -n : n, scale: 0 }
  }
  let s: string
  if (typeof n === 'string') {
    s = n.trim()
  } else {
    if (!Number.isFinite(n)) return null
    s = String(n)
  }
  const m = /^([+-]?)(\d+)(?:\.(\d*))?(?:[eE]([+-]?\d+))?$/.exec(s)
  if (!m) return null
  const fracPart = m[3] ?? ''
  let digits = BigInt(m[2] + fracPart)
  // scale = 小数位数 − 指数；负 scale 表示整数（digits × 10^-scale）
  let scale = fracPart.length - (m[4] === undefined ? 0 : Number(m[4]))
  if (digits === 0n) return { neg: false, digits: 0n, scale: 0 }
  return { neg: m[1] === '-', digits, scale }
}

/** |value| ≥ threshold 的精确比较（threshold 为正整数）。 */
function absAtLeast(p: Parsed, threshold: bigint): boolean {
  if (p.scale >= 0) return p.digits >= threshold * 10n ** BigInt(p.scale)
  return p.digits * 10n ** BigInt(-p.scale) >= threshold
}

/** 千位分隔（输入为纯数字字符串，可带前导 '-'）。 */
function groupThousands(s: string): string {
  const neg = s.startsWith('-')
  const body = neg ? s.slice(1) : s
  return (neg ? '-' : '') + body.replace(/\B(?=(\d{3})+(?!\d))/g, ',')
}

function trimFractionZeros(s: string): string {
  return s.includes('.') ? s.replace(/0+$/, '').replace(/\.$/, '') : s
}

/** 把「百分之一单位」拆成去尾零的十进制字符串（102 → "1.02"，150 → "1.5"，100 → "1"）。 */
function hundredthsToString(h: bigint): string {
  const q = h / 100n
  const rem = h % 100n
  if (rem === 0n) return q.toString()
  return trimFractionZeros(`${q.toString()}.${rem.toString().padStart(2, '0')}`)
}

/**
 * 向下截断到最多 maxDecimals 位小数、去尾零；整数加千位分隔；符号只出现一次。
 * 截断全程用 BigInt 商余，不经过浮点除法。
 */
function truncatedDecimalString(p: Parsed, maxDecimals: number): string {
  if (p.digits === 0n) return '0'
  const sign = p.neg ? '-' : ''
  if (p.scale <= 0) {
    const intStr = p.digits.toString() + '0'.repeat(-p.scale)
    return intStr === '0' ? '0' : sign + groupThousands(intStr)
  }
  if (p.scale <= maxDecimals) {
    // 小数位不超过保留位数：原样输出（去尾零；整数部分同样千位分隔，如 9999.9 → "9,999.9"）
    const s = p.digits.toString().padStart(p.scale + 1, '0')
    const frac = s.slice(-p.scale)
    return sign + trimFractionZeros(`${groupThousands(s.slice(0, -p.scale))}.${frac}`)
  }
  // 超出保留位数：向下截断（floor）
  const unit = 10n ** BigInt(maxDecimals)
  const f = (p.digits * unit) / 10n ** BigInt(p.scale)
  const intStr = groupThousands((f / unit).toString())
  const rem = f % unit
  if (rem === 0n) return sign + intStr
  return sign + trimFractionZeros(`${intStr}.${rem.toString().padStart(maxDecimals, '0')}`)
}

/** 紧凑档主体（无单位）：floor(|value| ÷ base^tier × 100) → 去尾零十进制字符串。 */
function compactBody(p: Parsed, base: bigint, tier: number): string {
  const scaleUp = p.scale < 0 ? 10n ** BigInt(-p.scale) : 1n
  const scaleDown = p.scale > 0 ? 10n ** BigInt(p.scale) : 1n
  const numer = p.digits * 100n * scaleUp
  const denom = base ** BigInt(tier) * scaleDown
  // BigInt 整除对正数即向下取整：截断而非四舍五入，999999 ÷ 1e6 → 999.99 而非 1000
  return hundredthsToString(numer / denom)
}

/**
 * 紧凑格式化：按 base^i 选档；|value| < base（低于首档）时回退精确十进制（≤2 位截断）。
 * baseUnit：基础档单位（契约 §2.1）——formatBytes 传 'B'、formatMemFromMB 传 'MiB'，
 * 低于首档也带单位（999→"999 B"、518.7→"518.7 MiB"）；Token/请求/参数家族不传，基础档保持裸数。
 */
function compactCore(
  p: Parsed,
  base: bigint,
  tiers: readonly string[],
  separator = ' ',
  baseUnit?: string,
): string {
  if (p.digits === 0n) return '0'
  for (let tier = tiers.length; tier >= 1; tier--) {
    if (absAtLeast(p, base ** BigInt(tier))) {
      return `${p.neg ? '-' : ''}${compactBody(p, base, tier)}${separator}${tiers[tier - 1]}`
    }
  }
  const body = truncatedDecimalString(p, 2)
  return baseUnit ? `${body}${separator}${baseUnit}` : body
}

// ---------------------------------------------------------------------------
// 公开 API（契约 §5）
// ---------------------------------------------------------------------------

/**
 * Token 用量全家族（十进制 1000 进位，单位 K/M/B/T）：输入/输出/缓存/预填充用量、
 * 累计/今日/历史/思考/单请求 Token。999→"999"；1000→"1 K"；999999→"999.99 K"（绝不 1 M）；
 * 1e6→"1 M"；1048576→"1.04 M"；1500000→"1.5 M"；1234567890→"1.23 B"。
 * 紧凑值旁必须用 formatExactInteger 提供完整值（title/点击）。
 */
export function formatTokenUsage(n: NumericInput): string {
  const p = parseDecimal(n)
  return p ? compactCore(p, 1000n, DECIMAL_TIERS) : EM_DASH
}

/**
 * 上下文容量家族（二进制 1024 进位，单位 K/M/G）：上下文容量/使用量/剩余/最大输出/
 * KV 常驻/Prefill 批次容量。1024→"1 K"；4096→"4 K"；32768→"32 K"；131072→"128 K"；
 * 1048576→"1 M"；4194304→"4 M"。
 */
export function formatTokenCapacity(n: NumericInput): string {
  const p = parseDecimal(n)
  return p ? compactCore(p, 1024n, BINARY_TIERS) : EM_DASH
}

/**
 * 模型参数量（十进制 1000 进位，单位 K/M/B/T）：5e8→"500 M"；1.5e9→"1.5 B"；
 * 3.5e10→"35 B"；1e12→"1 T"。模型名原样保留，不拆分。
 */
export function formatModelParams(n: NumericInput): string {
  const p = parseDecimal(n)
  return p ? compactCore(p, 1000n, DECIMAL_TIERS) : EM_DASH
}

/**
 * 吞吐 tok/s（十进制 1000 进位）：<10000 直接显示（整数千位分隔，小数最多 2 位向下截断、
 * 去尾零：0→"0 tok/s"；85.6→"85.6 tok/s"；156.789→"156.78 tok/s"；2184.569→"2,184.56 tok/s"；
 * 1000→"1,000 tok/s"；9999→"9,999 tok/s"）；≥10000 缩写（10000→"10 K tok/s"；
 * 12567→"12.56 K tok/s"；1250000→"1.25 M tok/s"）。
 */
export function formatThroughput(n: NumericInput): string {
  const p = parseDecimal(n)
  if (!p) return EM_DASH
  if (p.digits === 0n) return '0 tok/s'
  const body = absAtLeast(p, 10000n)
    ? compactCore(p, 1000n, DECIMAL_TIERS)
    : truncatedDecimalString(p, 2)
  return `${body} tok/s`
}

/**
 * 请求数（十进制 1000 进位）：12500→"12.5 K"。并发/槽位/编号/版本号**不**换算，
 * 保持原始整数（如 "1 / 4"，由调用方拼接）。
 */
export function formatRequestCount(n: NumericInput): string {
  const p = parseDecimal(n)
  return p ? compactCore(p, 1000n, DECIMAL_TIERS) : EM_DASH
}

/**
 * 吞吐图表纵轴 formatter（无单位；单位由图表标题/轴名明示 tok/s）：
 * 阈值与截断规则同 formatThroughput——<10000 千分位全显（≤2 位小数向下截断、去尾零：
 * 0→"0"；9999→"9,999"；9999.99→"9,999.99"）；≥10000 缩写且无空格（10000→"10K"；
 * 12567→"12.56K"；1250000→"1.25M"）。
 */
export function formatThroughputAxis(n: number | null | undefined): string {
  const p = parseDecimal(n)
  if (!p) return EM_DASH
  if (p.digits === 0n) return '0'
  const body = absAtLeast(p, 10000n)
    ? compactCore(p, 1000n, DECIMAL_TIERS, '')
    : truncatedDecimalString(p, 2)
  return body
}

/**
 * 字节数（二进制 1024 进位，单位 B/KiB/MiB/GiB/TiB）。输入 bytes；0→"0 B"；
 * 基础档带单位（契约 §2.1 修复丢单位）：999→"999 B"、1023→"1,023 B"、1024→"1 KiB"。
 */
export function formatBytes(n: NumericInput): string {
  const p = parseDecimal(n)
  if (!p) return EM_DASH
  if (p.digits === 0n) return '0 B'
  return compactCore(p, 1024n, ['KiB', 'MiB', 'GiB', 'TiB'], ' ', 'B')
}

/**
 * 显存/内存（输入现有 API 的 *_mb 字段，按 MiB 处理；二进制 1024 进位，单位 MiB/GiB/TiB）。
 * 基础档带单位（契约 §2.1 修复丢单位）：518.7→"518.7 MiB"；999→"999 MiB"；
 * 1023→"1,023 MiB"；1024→"1 GiB"；1536→"1.5 GiB"；32768→"32 GiB"；262144→"256 GiB"。
 * 禁止把 MiB 标成 MB。
 */
export function formatMemFromMB(n: NumericInput): string {
  const p = parseDecimal(n)
  if (!p) return EM_DASH
  if (p.digits === 0n) return '0 MiB'
  return compactCore(p, 1024n, ['GiB', 'TiB'], ' ', 'MiB')
}

/**
 * 显存/内存「已用 / 总量」成对展示（输入 *_mb 字段按 MiB）：按总量选档、两值统一单位，
 * 如 "24.36 / 32 GiB"；total 不可得 → 只显示 used；都不可得 → 「—」。
 */
export function formatMemRatio(usedMb: NumericInput, totalMb: NumericInput): string {
  const used = parseDecimal(usedMb)
  const total = parseDecimal(totalMb)
  if (!used) return EM_DASH
  if (!total || total.digits === 0n) return formatMemFromMB(usedMb)
  const ref = absAtLeast(total, 1024n) ? total : used
  let tier = 0
  for (let i = 2; i >= 1; i--) {
    if (absAtLeast(ref, 1024n ** BigInt(i))) {
      tier = i
      break
    }
  }
  const unit = tier === 0 ? 'MiB' : tier === 1 ? 'GiB' : 'TiB'
  const fmt = (p: Parsed): string =>
    p.digits === 0n ? '0' : tier === 0 ? truncatedDecimalString(p, 2) : compactBody(p, 1024n, tier)
  return `${fmt(used)} / ${fmt(total)} ${unit}`
}

/**
 * 功率（输入 W；十进制 1000 进位，单位 W/kW/MW）：157→"157 W"；1200→"1.2 kW"。
 * NVML mW→W 转换只在 Go 采集层做一次（provider_nvml.go ÷1000），此处不再换算。
 */
export function formatPower(n: NumericInput): string {
  const p = parseDecimal(n)
  if (!p) return EM_DASH
  if (p.digits === 0n) return '0 W'
  if (!absAtLeast(p, 1000n)) return `${truncatedDecimalString(p, 2)} W`
  return compactCore(p, 1000n, ['kW', 'MW'])
}

/**
 * 频率（输入 MHz；十进制 1000 进位，单位 MHz/GHz）：405→"405 MHz"；1380→"1.38 GHz"；
 * 1755→"1.75 GHz"（截断不进位，不得显示 1.76）。
 */
export function formatFrequency(n: NumericInput): string {
  const p = parseDecimal(n)
  if (!p) return EM_DASH
  if (p.digits === 0n) return '0 MHz'
  if (!absAtLeast(p, 1000n)) return `${truncatedDecimalString(p, 2)} MHz`
  return compactCore(p, 1000n, ['GHz'])
}

/**
 * 百分比（输入已是百分数原始值 0–100；最多 2 位小数向下截断、去尾零）：
 * 95.193→"95.19%"；100→"100%"；0→"0%"。0–1 比率（如缓存命中率）用 formatPercentFromRatio。
 */
export function formatPercent(n: NumericInput): string {
  const p = parseDecimal(n)
  return p ? percentFromParsed(p) : EM_DASH
}

/** 百分比核心（输入已解析的精确十进制）：最多 2 位小数向下截断、去尾零。 */
function percentFromParsed(p: Parsed): string {
  if (p.digits === 0n) return '0%'
  if (p.scale <= 0) return `${p.neg ? '-' : ''}${p.digits}%`
  const f = (p.digits * 100n) / 10n ** BigInt(p.scale) // floor(value × 100)：截断
  return `${p.neg ? '-' : ''}${hundredthsToString(f)}%`
}

/** 比率（0–1 分数，如缓存命中率 = Σcached/Σinput）→ 百分比（最多 2 位小数截断去尾零）。 */
export function formatPercentFromRatio(n: NumericInput): string {
  const p = parseDecimal(n)
  if (!p) return EM_DASH
  return percentFromParsed({ neg: p.neg, digits: p.digits * 100n, scale: p.scale })
}

/**
 * 完整整数值：千位分隔（1234567→"1,234,567"），BigInt 安全。
 * 输入 number/bigint/整数字符串；number 超 MAX_SAFE_INTEGER 时按其十进制字符串表示
 * 尽力而为（String() 对 <1e21 整数精确，指数形式也精确解析）。小数输入向下截断到整数。
 * 紧凑值（K/M/B）旁必须用本函数提供完整值（title/点击）。
 */
export function formatExactInteger(n: NumericInput): string {
  const p = parseDecimal(n)
  if (!p) return EM_DASH
  if (p.digits === 0n) return '0'
  let intStr: string
  if (p.scale <= 0) {
    intStr = p.digits.toString() + '0'.repeat(-p.scale)
  } else {
    intStr = (p.digits / 10n ** BigInt(p.scale)).toString() // 小数部分向下截断
  }
  if (intStr === '0') return '0'
  return `${p.neg ? '-' : ''}${groupThousands(intStr)}`
}

/** 毫秒 → 1 位小数向下截断、去尾零的十进制字符串（整数运算，不经浮点除法）。 */
function tenthsToDecimalString(ms: number): string {
  const tenths = Math.floor(ms / 100) // 十分位个数（整数）
  const whole = Math.floor(tenths / 10)
  const frac = tenths % 10
  return frac === 0 ? String(whole) : `${whole}.${frac}`
}

/**
 * 采集配置间隔（契约 §2.2；设置页引擎/硬件/槽位采集间隔，合法范围 250–60000ms）：
 * <1s → 1 位截断去尾零 + 「秒」（500→"0.5 秒"）；≥1s → 秒同规则（2000→"2 秒"、
 * 2500→"2.5 秒"、60000→"60 秒"）。负值/null/NaN/Infinity → 「—」。
 */
export function formatIntervalMs(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms) || ms < 0) return EM_DASH
  return `${tenthsToDecimalString(ms)} 秒`
}

/**
 * 请求延迟/耗时（契约 §2.2）：<1s → 「156ms」（整数向下截断）；<60s →
 * 「1.2s」（1 位截断去尾零，1000→"1s"）；<60m → 「3m 25s」（秒为 0 省略）；
 * 其余 → 「Nh Nm」（分为 0 省略）。单位紧贴数值（ms/s 无空格），分/时组合用空格，
 * 全表统一不混排。负值/null/NaN/Infinity → 「—」。
 */
export function formatLatencyMs(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms) || ms < 0) return EM_DASH
  if (ms < 1000) return `${Math.floor(ms)}ms`
  if (ms < 60_000) return `${tenthsToDecimalString(ms)}s`
  if (ms < 3_600_000) {
    const m = Math.floor(ms / 60_000)
    const s = Math.floor((ms % 60_000) / 1000)
    return s > 0 ? `${m}m ${s}s` : `${m}m`
  }
  const h = Math.floor(ms / 3_600_000)
  const m = Math.floor((ms % 3_600_000) / 60_000)
  return m > 0 ? `${h}h ${m}m` : `${h}h`
}

/**
 * 引擎运行时长（契约 §2.2）：<60m → 「N 分钟」（向下取整，0→"0 分钟"）；
 * <24h → 「N 小时 M 分钟」（M 为 0 省略，如 7200000→"2 小时"）；
 * ≥24h → 「N 天 N 小时」（小时为 0 省略，如 129600000→"1 天 12 小时"）。
 * 负值/null/NaN/Infinity → 「—」。
 */
export function formatUptimeMs(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms) || ms < 0) return EM_DASH
  if (ms < 3_600_000) return `${Math.floor(ms / 60_000)} 分钟`
  const h = Math.floor(ms / 3_600_000)
  if (h < 24) {
    const m = Math.floor((ms % 3_600_000) / 60_000)
    return m > 0 ? `${h} 小时 ${m} 分钟` : `${h} 小时`
  }
  const d = Math.floor(h / 24)
  const rh = h % 24
  return rh > 0 ? `${d} 天 ${rh} 小时` : `${d} 天`
}

// ---------------------------------------------------------------------------
// 图表轴/Tooltip 辅助（坐标轴/Tooltip 与正文用同一套函数；轴标签用去空格变体）
// ---------------------------------------------------------------------------

/**
 * Token/请求数图表 Y 轴 formatter：紧凑、带单位、**无空格**（"1.2K"/"999.99K"/"1.23B"），
 * 截断规则同 formatTokenUsage。内存/GiB 轴用 formatMemAxis（禁止 MB 轴）。
 */
export function formatTokenUsageAxis(n: number | null | undefined): string {
  const p = parseDecimal(n)
  if (!p) return EM_DASH
  return compactCore(p, 1000n, DECIMAL_TIERS, '')
}

/**
 * 内存类图表 Y 轴 formatter（输入 MB，按 MiB 处理；输出如 "32 GiB"，禁止 MB 轴）。
 * 供 chart-defaults 的 gibAxisFormatter 使用。
 */
export function formatMemAxis(mb: number | null | undefined): string {
  return formatMemFromMB(mb)
}

// ---------------------------------------------------------------------------
// 时间/温度格式化（非单位换算家族，保留原实现）
// ---------------------------------------------------------------------------

/** Unix ms → 本地 HH:mm:ss。 */
export function fmtTime(ts: number | null | undefined): string {
  if (ts === null || ts === undefined || !Number.isFinite(ts)) return EM_DASH
  const d = new Date(ts)
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`
}

/** Unix ms → 本地 MM-DD。非法时间戳 → 空串（轴标签场景）。 */
export function fmtMonthDay(ts: number): string {
  if (!Number.isFinite(ts)) return ''
  const d = new Date(ts)
  return `${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`
}

/** Unix ms → 本地 HH:mm。非法时间戳 → 空串（轴标签场景）。 */
export function fmtHourMin(ts: number): string {
  if (!Number.isFinite(ts)) return ''
  const d = new Date(ts)
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}`
}

/** 温度 °C（整数）。温度不属于单位换算家族，无新等价函数。 */
export function fmtTempC(n: number | null | undefined): string {
  if (n === null || n === undefined || !Number.isFinite(n)) return EM_DASH
  return `${Math.round(n)} °C`
}
