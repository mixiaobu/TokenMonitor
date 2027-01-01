// 单位格式化测试 — 覆盖全部示例向量与边界
// （0/999/999999/999999999/1e12/null/NaN/负数/超安全整数/截断不进位/去尾零/千位分隔），
// 以及严格向量（吞吐 <10000 直显 2 位小数截断、999999/1048576/131072 截断族）。
import { describe, expect, it } from 'vitest'
import {
  formatBytes,
  formatExactInteger,
  formatFrequency,
  formatIntervalMs,
  formatLatencyMs,
  formatMemFromMB,
  formatMemRatio,
  formatModelParams,
  formatPercent,
  formatPercentFromRatio,
  formatPower,
  formatRequestCount,
  formatThroughput,
  formatThroughputAxis,
  formatTokenCapacity,
  formatTokenUsage,
  formatTokenUsageAxis,
  formatUptimeMs,
} from '../format'

describe('formatTokenUsage（十进制 1000 进位）', () => {
  it('契约 §5 示例向量', () => {
    expect(formatTokenUsage(0)).toBe('0')
    expect(formatTokenUsage(999)).toBe('999')
    expect(formatTokenUsage(1000)).toBe('1 K')
    expect(formatTokenUsage(1024)).toBe('1.02 K')
    expect(formatTokenUsage(32768)).toBe('32.76 K')
    expect(formatTokenUsage(65536)).toBe('65.53 K')
    expect(formatTokenUsage(131072)).toBe('131.07 K')
    expect(formatTokenUsage(524288)).toBe('524.28 K')
    expect(formatTokenUsage(999999)).toBe('999.99 K') // 绝不能 1 M
    expect(formatTokenUsage(1000000)).toBe('1 M')
    expect(formatTokenUsage(1048576)).toBe('1.04 M')
    expect(formatTokenUsage(1500000)).toBe('1.5 M') // 去尾零
    expect(formatTokenUsage(12345678)).toBe('12.34 M')
    expect(formatTokenUsage(1234567890)).toBe('1.23 B')
    expect(formatTokenUsage(999999999)).toBe('999.99 M') // 绝不能 1 B
    expect(formatTokenUsage(1000000000)).toBe('1 B')
    expect(formatTokenUsage(1234567890123)).toBe('1.23 T')
  })

  it('截断不进位：向下截断而非四舍五入', () => {
    // 1150000/1e6 浮点可能得 1.1499999…；整数商余必须得 1.15（真值恰为 1.15）
    expect(formatTokenUsage(1150000)).toBe('1.15 M')
    // 真值 <1.15 才得 1.14
    expect(formatTokenUsage(1149999)).toBe('1.14 M')
    // 1.755 GHz 类场景：截断得 1.75 而非 1.76
    expect(formatTokenUsage(1755000)).toBe('1.75 M')
  })

  it('超 2^53：bigint 与字符串输入精确', () => {
    expect(formatTokenUsage(1234567890123n)).toBe('1.23 T')
    expect(formatTokenUsage('12345678901234567890')).toBe('12345678.9 T')
    expect(formatTokenUsage('999999999')).toBe('999.99 M')
  })

  it('number 超安全整数：按十进制字符串表示尽力而为', () => {
    // String(1e21) = "1e+21"，指数形式精确解析：1e21 / 1e12 = 1e9 T
    expect(formatTokenUsage(1e21)).toBe('1000000000 T')
  })

  it('null/undefined/NaN/Infinity → —；负数保留符号', () => {
    expect(formatTokenUsage(null)).toBe('—')
    expect(formatTokenUsage(undefined)).toBe('—')
    expect(formatTokenUsage(NaN)).toBe('—')
    expect(formatTokenUsage(Infinity)).toBe('—')
    expect(formatTokenUsage(-1500)).toBe('-1.5 K')
    expect(formatTokenUsage(-0)).toBe('0')
  })
})

describe('formatTokenCapacity（二进制 1024 进位）', () => {
  it('契约 §5 示例向量', () => {
    expect(formatTokenCapacity(1024)).toBe('1 K')
    expect(formatTokenCapacity(4096)).toBe('4 K')
    expect(formatTokenCapacity(32768)).toBe('32 K')
    expect(formatTokenCapacity(131072)).toBe('128 K')
    expect(formatTokenCapacity(1048576)).toBe('1 M')
    expect(formatTokenCapacity(4194304)).toBe('4 M')
    expect(formatTokenCapacity(0)).toBe('0')
    expect(formatTokenCapacity(null)).toBe('—')
    expect(formatTokenCapacity(undefined)).toBe('—')
    expect(formatTokenCapacity(NaN)).toBe('—')
  })
})

describe('formatThroughput', () => {
  it('契约 §8 向量：<10000 直显（最多 2 位小数向下截断、去尾零），≥10000 缩写', () => {
    expect(formatThroughput(0)).toBe('0 tok/s')
    expect(formatThroughput(85.6)).toBe('85.6 tok/s') // 去尾零
    expect(formatThroughput(156.789)).toBe('156.78 tok/s') // 向下截断，非四舍五入
    expect(formatThroughput(2184.569)).toBe('2,184.56 tok/s')
    expect(formatThroughput(1000)).toBe('1,000 tok/s')
    expect(formatThroughput(9999)).toBe('9,999 tok/s') // 整数不带小数
    expect(formatThroughput(9999.9)).toBe('9,999.9 tok/s') // 直显上限内仍带小数
    expect(formatThroughput(10000)).toBe('10 K tok/s')
    expect(formatThroughput(12567)).toBe('12.56 K tok/s')
    expect(formatThroughput(999999)).toBe('999.99 K tok/s') // 缩写族绝不进位到 M
    expect(formatThroughput(1250000)).toBe('1.25 M tok/s')
    expect(formatThroughput(null)).toBe('—')
    expect(formatThroughput(NaN)).toBe('—')
    expect(formatThroughput(Infinity)).toBe('—')
    expect(formatThroughput(-85.6)).toBe('-85.6 tok/s')
  })
})

describe('formatRequestCount / formatModelParams', () => {
  it('请求数与参数量向量', () => {
    expect(formatRequestCount(12500)).toBe('12.5 K')
    expect(formatRequestCount(999)).toBe('999')
    expect(formatModelParams(5e8)).toBe('500 M')
    expect(formatModelParams(1.5e9)).toBe('1.5 B')
    expect(formatModelParams(3.5e10)).toBe('35 B')
    expect(formatModelParams(1e12)).toBe('1 T')
    expect(formatModelParams(null)).toBe('—')
  })
})

describe('formatPower / formatFrequency', () => {
  it('功率向量', () => {
    expect(formatPower(157)).toBe('157 W')
    expect(formatPower(1200)).toBe('1.2 kW')
    expect(formatPower(0)).toBe('0 W')
    expect(formatPower(null)).toBe('—')
  })

  it('频率向量（截断不进位）', () => {
    expect(formatFrequency(405)).toBe('405 MHz')
    expect(formatFrequency(1380)).toBe('1.38 GHz')
    expect(formatFrequency(1755)).toBe('1.75 GHz') // 四舍五入会错成 1.76
    expect(formatFrequency(null)).toBe('—')
  })
})

describe('formatBytes / formatMemFromMB / formatMemRatio', () => {
  it('字节（1024 进位）', () => {
    expect(formatBytes(0)).toBe('0 B')
    expect(formatBytes(1024)).toBe('1 KiB')
    expect(formatBytes(1073741824)).toBe('1 GiB')
    expect(formatBytes(null)).toBe('—')
  })

  it('内存（输入 *_mb 按 MiB）', () => {
    expect(formatMemFromMB(32768)).toBe('32 GiB')
    expect(formatMemFromMB(262144)).toBe('256 GiB')
    expect(formatMemFromMB(1536)).toBe('1.5 GiB')
    expect(formatMemFromMB(null)).toBe('—')
  })

  it('成对统一单位', () => {
    expect(formatMemRatio(24944.64, 32768)).toBe('24.36 / 32 GiB')
    // total 不可得 → 只显示 used
    expect(formatMemRatio(1536, null)).toBe('1.5 GiB')
    expect(formatMemRatio(null, 32768)).toBe('—')
  })
})

describe('formatPercent / formatPercentFromRatio', () => {
  it('百分比（原始值计算、截断去尾零）', () => {
    expect(formatPercent(95.193)).toBe('95.19%')
    expect(formatPercent(100)).toBe('100%')
    expect(formatPercent(0)).toBe('0%')
    expect(formatPercent(95.2)).toBe('95.2%')
    expect(formatPercent(null)).toBe('—')
    expect(formatPercentFromRatio(0.95193)).toBe('95.19%')
    expect(formatPercentFromRatio(null)).toBe('—')
  })
})

describe('formatExactInteger', () => {
  it('千位分隔、BigInt 安全', () => {
    expect(formatExactInteger(1234567)).toBe('1,234,567')
    expect(formatExactInteger(0)).toBe('0')
    expect(formatExactInteger(12345678901234567890n)).toBe('12,345,678,901,234,567,890')
    expect(formatExactInteger('12345678901234567890')).toBe('12,345,678,901,234,567,890')
    expect(formatExactInteger(1e21)).toBe('1,000,000,000,000,000,000,000')
    expect(formatExactInteger(-1234567)).toBe('-1,234,567')
    // 超安全整数的 number：String() 表示尽力而为（9007199254740993 → "9007199254740992"）
    expect(formatExactInteger(9007199254740993)).toBe('9,007,199,254,740,992')
    expect(formatExactInteger(null)).toBe('—')
    expect(formatExactInteger(NaN)).toBe('—')
  })
})

describe('图表轴变体', () => {
  it('formatTokenUsageAxis 无空格紧凑', () => {
    expect(formatTokenUsageAxis(999999)).toBe('999.99K') // 绝不 1M
    expect(formatTokenUsageAxis(1234567890)).toBe('1.23B')
    expect(formatTokenUsageAxis(12567)).toBe('12.56K')
    expect(formatTokenUsageAxis(null)).toBe('—')
  })

  it('formatThroughputAxis 无单位:阈值双侧 + 截断与 formatThroughput 一致', () => {
    // <10000:千分位全显(≤2 位小数向下截断、去尾零)
    expect(formatThroughputAxis(0)).toBe('0')
    expect(formatThroughputAxis(999)).toBe('999')
    expect(formatThroughputAxis(2184.569)).toBe('2,184.56') // 截断非四舍五入
    expect(formatThroughputAxis(9999)).toBe('9,999')
    expect(formatThroughputAxis(9999.99)).toBe('9,999.99')
    // ≥10000:缩写无空格(K/M/B/T 同阈值同截断)
    expect(formatThroughputAxis(10000)).toBe('10K')
    expect(formatThroughputAxis(12567)).toBe('12.56K')
    expect(formatThroughputAxis(999999)).toBe('999.99K') // 绝不 1M
    expect(formatThroughputAxis(1250000)).toBe('1.25M')
    // 非法输入与符号
    expect(formatThroughputAxis(null)).toBe('—')
    expect(formatThroughputAxis(NaN)).toBe('—')
    expect(formatThroughputAxis(Infinity)).toBe('—')
    expect(formatThroughputAxis(-15000)).toBe('-15K')
    // 与 formatThroughput 主体一致(仅去单位:紧凑档去空格与 tok/s)
    for (const v of [1, 999, 9999, 10000, 12567, 1250000]) {
      expect(formatThroughputAxis(v)).toBe(
        formatThroughput(v).replace(/ (\w) tok\/s$/, '$1').replace(/ tok\/s$/, ''),
      )
    }
  })
})

// ---------------------------------------------------------------------------
// 契约 §2.4 边界测试表：每家族覆盖基础档 + 临界进位双侧 + 非法输入。
// 期望值全部为精确字符串（表驱动），任何进位/单位/分隔符回归都会在此暴露。
// ---------------------------------------------------------------------------

describe('§2.4 边界表：formatTokenUsage / formatModelParams / formatRequestCount（基础档裸数）', () => {
  // 表项：[输入, 期望]。三家族共用同一 decimal 1000 进位实现，逐值同断言。
  const TABLE: [number | bigint | string | null, string][] = [
    [0, '0'],
    [1, '1'],
    [0.5, '0.5'],
    [518.7, '518.7'],
    [999, '999'], // 基础档上侧：裸数
    [1000, '1 K'], // 临界进位：1000 → K
    [1023, '1.02 K'], // 十进制家族基础档为 <1000：1023 → 1.02 K
    [1024, '1.02 K'],
    [1536, '1.53 K'],
    [32768, '32.76 K'],
    [65536, '65.53 K'],
    [131072, '131.07 K'],
    [999999, '999.99 K'], // 绝不 1 M
    [1000000, '1 M'],
    [1048576, '1.04 M'],
    [1234567890, '1.23 B'],
    [9007199254740992n, '9007.19 T'], // 2^53 bigint
    ['12345678901234567890', '12345678.9 T'], // 超 2^53 字符串
    [null, '—'],
    [NaN, '—'],
    [Infinity, '—'],
    [-1500, '-1.5 K'],
  ]
  it.each(TABLE)('formatTokenUsage %#', (input, expected) => {
    expect(formatTokenUsage(input)).toBe(expected)
  })
  it.each(TABLE)('formatModelParams %#', (input, expected) => {
    expect(formatModelParams(input)).toBe(expected)
  })
  it.each(TABLE)('formatRequestCount %#', (input, expected) => {
    expect(formatRequestCount(input)).toBe(expected)
  })
})

describe('§2.4 边界表：formatTokenCapacity（1024 进位，基础档裸数）', () => {
  const TABLE: [number | bigint | string | null, string][] = [
    [0, '0'],
    [1, '1'],
    [0.5, '0.5'],
    [518.7, '518.7'],
    [999, '999'],
    [1000, '1,000'], // <1024：裸数千位分隔
    [1023, '1,023'],
    [1024, '1 K'], // 临界进位
    [1536, '1.5 K'],
    [32768, '32 K'],
    [65536, '64 K'],
    [131072, '128 K'],
    [999999, '976.56 K'],
    [1000000, '976.56 K'],
    [1048576, '1 M'],
    [1234567890, '1.14 G'],
    [9007199254740992n, '8388608 G'], // 2^53 / 2^30 = 2^23
    [null, '—'],
    [NaN, '—'],
    [Infinity, '—'],
    [-1500, '-1.46 K'], // 1500/1024 = 1.4648 截断
  ]
  it.each(TABLE)('formatTokenCapacity %#', (input, expected) => {
    expect(formatTokenCapacity(input)).toBe(expected)
  })
})

describe('§2.4 边界表：formatThroughput', () => {
  const TABLE: [number | bigint | string | null, string][] = [
    [0, '0 tok/s'],
    [1, '1 tok/s'],
    [0.5, '0.5 tok/s'],
    [518.7, '518.7 tok/s'],
    [999, '999 tok/s'],
    [1000, '1,000 tok/s'],
    [1023, '1,023 tok/s'],
    [1024, '1,024 tok/s'],
    [1536, '1,536 tok/s'],
    [32768, '32.76 K tok/s'], // ≥10000 缩写
    [65536, '65.53 K tok/s'],
    [131072, '131.07 K tok/s'],
    [999999, '999.99 K tok/s'],
    [1000000, '1 M tok/s'],
    [1048576, '1.04 M tok/s'],
    [1234567890, '1.23 B tok/s'],
    [9007199254740992n, '9007.19 T tok/s'],
    [null, '—'],
    [NaN, '—'],
    [Infinity, '—'],
    [-1500, '-1,500 tok/s'], // <10000 直显带千位分隔
  ]
  it.each(TABLE)('formatThroughput %#', (input, expected) => {
    expect(formatThroughput(input)).toBe(expected)
  })
})

describe('§2.4 边界表：formatBytes（基础档 B，修复丢单位）', () => {
  const TABLE: [number | bigint | string | null, string][] = [
    [0, '0 B'],
    [1, '1 B'],
    [0.5, '0.5 B'],
    [518.7, '518.7 B'],
    [999, '999 B'], // 契约修复向量：缺单位 → 999 B
    [1000, '1,000 B'],
    [1023, '1,023 B'], // 基础档上侧
    [1024, '1 KiB'], // 临界进位
    [1536, '1.5 KiB'],
    [32768, '32 KiB'],
    [65536, '64 KiB'],
    [131072, '128 KiB'],
    [999999, '976.56 KiB'],
    [1000000, '976.56 KiB'],
    [1048576, '1 MiB'],
    [1234567890, '1.14 GiB'],
    [9007199254740992n, '8192 TiB'], // 2^53 / 2^40 = 2^13
    [null, '—'],
    [NaN, '—'],
    [Infinity, '—'],
    [-1500, '-1.46 KiB'],
  ]
  it.each(TABLE)('formatBytes %#', (input, expected) => {
    expect(formatBytes(input)).toBe(expected)
  })
})

describe('§2.4 边界表：formatMemFromMB（基础档 MiB，修复丢单位）', () => {
  const TABLE: [number | bigint | string | null, string][] = [
    [0, '0 MiB'],
    [1, '1 MiB'], // 契约：1→1 MiB
    [0.5, '0.5 MiB'],
    [518.7, '518.7 MiB'], // 契约修复向量：原返回 518.7 缺单位
    [999, '999 MiB'],
    [1000, '1,000 MiB'],
    [1023, '1,023 MiB'], // 契约：1023→1,023 MiB
    [1024, '1 GiB'], // 契约：1024→1 GiB
    [1536, '1.5 GiB'], // 契约：1536→1.5 GiB
    [32768, '32 GiB'], // 契约：32768→32 GiB
    [65536, '64 GiB'],
    [131072, '128 GiB'],
    [999999, '976.56 GiB'],
    [1000000, '976.56 GiB'],
    [1048576, '1 TiB'],
    [1234567890, '1177.37 TiB'],
    [262144, '256 GiB'], // 契约：262144→256 GiB
    [9007199254740992n, '8589934592 TiB'], // 2^53 / 2^20 = 2^33
    [null, '—'],
    [NaN, '—'],
    [Infinity, '—'],
    [-1500, '-1.46 GiB'],
  ]
  it.each(TABLE)('formatMemFromMB %#', (input, expected) => {
    expect(formatMemFromMB(input)).toBe(expected)
  })
})

describe('§2.4 边界表：formatPower / formatFrequency / formatPercent', () => {
  const POWER_TABLE: [number | null, string][] = [
      [0, '0 W'],
      [1, '1 W'],
      [0.5, '0.5 W'],
      [518.7, '518.7 W'],
      [999, '999 W'],
      [1000, '1 kW'], // 临界进位
      [1023, '1.02 kW'],
      [1024, '1.02 kW'],
      [1536, '1.53 kW'], // 1.536 向下截断
      [32768, '32.76 kW'],
      [999999, '999.99 kW'], // 绝不 1 MW
      [1000000, '1 MW'],
      [1048576, '1.04 MW'],
      [1234567890, '1234.56 MW'],
      [null, '—'],
      [NaN, '—'],
    [-1500, '-1.5 kW'],
  ]
  it.each(POWER_TABLE)('formatPower %#', (input, expected) => {
    expect(formatPower(input)).toBe(expected)
  })

  const FREQ_TABLE: [number | null, string][] = [
      [0, '0 MHz'],
      [1, '1 MHz'],
      [0.5, '0.5 MHz'],
      [518.7, '518.7 MHz'],
      [999, '999 MHz'],
      [1000, '1 GHz'], // 临界进位
      [1023, '1.02 GHz'],
      [1024, '1.02 GHz'],
      [1536, '1.53 GHz'],
      [32768, '32.76 GHz'],
      [999999, '999.99 GHz'],
      [1000000, '1000 GHz'],
      [1048576, '1048.57 GHz'],
      [1234567890, '1234567.89 GHz'],
      [null, '—'],
      [NaN, '—'],
    [-1500, '-1.5 GHz'],
  ]
  it.each(FREQ_TABLE)('formatFrequency %#', (input, expected) => {
    expect(formatFrequency(input)).toBe(expected)
  })

  const PERCENT_TABLE: [number | null, string][] = [
      [0, '0%'],
      [1, '1%'],
      [0.5, '0.5%'],
      [518.7, '518.7%'],
      [999, '999%'],
      [1000, '1000%'],
      [1023, '1023%'],
      [1024, '1024%'],
      [1536, '1536%'],
      [32768, '32768%'],
      [999999, '999999%'],
      [1000000, '1000000%'],
      [1048576, '1048576%'],
      [1234567890, '1234567890%'],
      [98.4170913696289, '98.41%'], // 契约 §10：禁裸浮点
      [null, '—'],
      [NaN, '—'],
    [-1500, '-1500%'],
  ]
  it.each(PERCENT_TABLE)('formatPercent %#', (input, expected) => {
    expect(formatPercent(input)).toBe(expected)
  })
})

describe('§2.4 边界表：formatExactInteger / formatMemRatio', () => {
  const EXACT_TABLE: [number | bigint | string | null, string][] = [
      [0, '0'],
      [1, '1'],
      [0.5, '0'],
      [518.7, '518'],
      [999, '999'],
      [1000, '1,000'],
      [1023, '1,023'],
      [1024, '1,024'],
      [1536, '1,536'],
      [32768, '32,768'],
      [65536, '65,536'],
      [131072, '131,072'],
      [999999, '999,999'],
      [1000000, '1,000,000'],
      [1048576, '1,048,576'],
      [1234567890, '1,234,567,890'],
      [9007199254740992n, '9,007,199,254,740,992'],
      ['12345678901234567890', '12,345,678,901,234,567,890'],
      [null, '—'],
      [NaN, '—'],
      [Infinity, '—'],
    [-1500, '-1,500'],
  ]
  it.each(EXACT_TABLE)('formatExactInteger %#', (input, expected) => {
    expect(formatExactInteger(input)).toBe(expected)
  })

  it('formatMemRatio（按总量选档、统一单位；基础档 MiB）', () => {
    expect(formatMemRatio(518.7, 999)).toBe('518.7 / 999 MiB')
    expect(formatMemRatio(999, 1023)).toBe('999 / 1,023 MiB')
    expect(formatMemRatio(518.7, 1024)).toBe('0.5 / 1 GiB') // 总量进位 → GiB 统一档
    expect(formatMemRatio(24944.64, 32768)).toBe('24.36 / 32 GiB')
    expect(formatMemRatio(0, 32768)).toBe('0 / 32 GiB')
    expect(formatMemRatio(null, null)).toBe('—')
  })
})

describe('§2.2 时间三函数', () => {
  it('formatIntervalMs（采集配置间隔）', () => {
    expect(formatIntervalMs(500)).toBe('0.5 秒') // 契约示例
    expect(formatIntervalMs(2000)).toBe('2 秒') // 契约示例
    expect(formatIntervalMs(2500)).toBe('2.5 秒') // 契约示例
    expect(formatIntervalMs(250)).toBe('0.2 秒')
    expect(formatIntervalMs(999)).toBe('0.9 秒') // 1 位向下截断
    expect(formatIntervalMs(0)).toBe('0 秒')
    expect(formatIntervalMs(60000)).toBe('60 秒') // 合法范围上限
    expect(formatIntervalMs(-1)).toBe('—')
    expect(formatIntervalMs(null)).toBe('—')
    expect(formatIntervalMs(NaN)).toBe('—')
    expect(formatIntervalMs(Infinity)).toBe('—')
  })

  it('formatLatencyMs（请求延迟/耗时）', () => {
    expect(formatLatencyMs(156)).toBe('156 ms') // 契约示例
    expect(formatLatencyMs(0)).toBe('0 ms')
    expect(formatLatencyMs(999)).toBe('999 ms')
    expect(formatLatencyMs(1000)).toBe('1 s') // 去尾零
    expect(formatLatencyMs(1200)).toBe('1.2 s') // 契约示例
    expect(formatLatencyMs(1250)).toBe('1.2 s') // 1 位向下截断
    expect(formatLatencyMs(59999)).toBe('59.9 s')
    expect(formatLatencyMs(60000)).toBe('1m') // 秒 0 省略
    expect(formatLatencyMs(205000)).toBe('3m 25s') // 契约示例
    expect(formatLatencyMs(3599999)).toBe('59m 59s')
    expect(formatLatencyMs(3600000)).toBe('1h')
    expect(formatLatencyMs(5400000)).toBe('1h 30m')
    expect(formatLatencyMs(7200000)).toBe('2h') // 分 0 省略
    expect(formatLatencyMs(-5)).toBe('—')
    expect(formatLatencyMs(null)).toBe('—')
    expect(formatLatencyMs(NaN)).toBe('—')
    expect(formatLatencyMs(Infinity)).toBe('—')
  })

  it('formatUptimeMs（运行时长）', () => {
    expect(formatUptimeMs(0)).toBe('0 分钟') // 真实 0 保留
    expect(formatUptimeMs(500)).toBe('0 分钟')
    expect(formatUptimeMs(3540000)).toBe('59 分钟')
    expect(formatUptimeMs(3600000)).toBe('1 小时') // 分 0 省略
    expect(formatUptimeMs(5400000)).toBe('1 小时 30 分钟')
    expect(formatUptimeMs(7200000)).toBe('2 小时')
    expect(formatUptimeMs(86340000)).toBe('23 小时 59 分钟')
    expect(formatUptimeMs(86400000)).toBe('1 天') // 小时 0 省略
    expect(formatUptimeMs(129600000)).toBe('1 天 12 小时') // 契约示例（36h）
    expect(formatUptimeMs(-1)).toBe('—')
    expect(formatUptimeMs(null)).toBe('—')
    expect(formatUptimeMs(NaN)).toBe('—')
    expect(formatUptimeMs(Infinity)).toBe('—')
  })
})
