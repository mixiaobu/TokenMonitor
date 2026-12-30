// 单位格式化测试 — 覆盖 v1.0.1 契约 §5 全部示例向量与边界
// （0/999/999999/999999999/1e12/null/NaN/负数/超安全整数/截断不进位/去尾零/千位分隔），
// 以及 v1.0.2 契约 §8 严格向量（吞吐 <10000 直显 2 位小数截断、999999/1048576/131072 截断族）。
import { describe, expect, it } from 'vitest'
import {
  formatBytes,
  formatDuration,
  formatExactInteger,
  formatFrequency,
  formatMemFromMB,
  formatMemRatio,
  formatModelParams,
  formatPercent,
  formatPercentFromRatio,
  formatPower,
  formatRequestCount,
  formatThroughput,
  formatTokenCapacity,
  formatTokenUsage,
  formatTokenUsageAxis,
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

describe('formatDuration', () => {
  it('自适应时长与边界', () => {
    expect(formatDuration(500)).toBe('500 ms')
    expect(formatDuration(65000)).toBe('1m 5s')
    expect(formatDuration(-1)).toBe('—')
    expect(formatDuration(null)).toBe('—')
  })
})

describe('图表轴变体', () => {
  it('formatTokenUsageAxis 无空格紧凑', () => {
    expect(formatTokenUsageAxis(999999)).toBe('999.99K') // 绝不 1M
    expect(formatTokenUsageAxis(1234567890)).toBe('1.23B')
    expect(formatTokenUsageAxis(12567)).toBe('12.56K')
    expect(formatTokenUsageAxis(null)).toBe('—')
  })
})
