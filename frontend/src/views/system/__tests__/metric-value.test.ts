// 系统页 MiniTrend 实时取值测试(v1.0.3 §11):gpu_mem 为显存占用率(容量口径,
// mem_percent 优先、used/total 派生);不可得 → null(断档,不补 0);单卡缺失 → null。
// node 环境:最小 window 桩(use-metric-buffer → trend-utils → useChartTheme → theme.ts
// 模块级使用 matchMedia),动态导入被测模块。
import { beforeAll, describe, expect, it } from 'vitest'
import type { SystemStatus } from '@/api/types'

function makeSystem(gpuOverrides: Partial<SystemStatus['gpus'][number]> = {}): SystemStatus {
  return {
    gpus: [
      {
        index: 0,
        name: 'Tesla V100',
        util: 42,
        mem_used_mb: 8192,
        mem_total_mb: 32768,
        temp_c: 65,
        core_clock_mhz: 1380,
        mem_clock_mhz: 877,
        fan_percent: 38,
        power_w: 135.5,
        ...gpuOverrides,
      },
    ],
    cpu: { name: 'CPU', cores: 8, threads: 16, percent: 12 },
    mem: { total_mb: 65536, used_mb: 32768, available_mb: 32768, percent: 50 },
    collected_at: Date.now(),
  }
}

beforeAll(() => {
  const g = globalThis as unknown as Record<string, unknown>
  if (!g.window) {
    g.window = {
      matchMedia: (query: string) => ({
        matches: false,
        media: query,
        onchange: null,
        addEventListener: () => {},
        removeEventListener: () => {},
        addListener: () => {},
        removeListener: () => {},
        dispatchEvent: () => false,
      }),
      setTimeout: (fn: () => void, ms: number) => setTimeout(fn, ms),
      clearTimeout: (id: number) => clearTimeout(id),
    }
  }
})

describe('currentMetricValue(系统页趋势实时点)', () => {
  it('gpu_util / gpu_temp 直接取对应字段', async () => {
    const { currentMetricValue } = await import('@/views/system/use-metric-buffer')
    const sys = makeSystem()
    expect(currentMetricValue(sys, 'gpu_util', 0)).toBe(42)
    expect(currentMetricValue(sys, 'gpu_temp', 0)).toBe(65)
  })

  it('gpu_mem 优先 mem_percent(容量占用率,非带宽活动)', async () => {
    const { currentMetricValue } = await import('@/views/system/use-metric-buffer')
    const sys = makeSystem({ mem_percent: 25 })
    expect(currentMetricValue(sys, 'gpu_mem', 0)).toBe(25)
  })

  it('gpu_mem 缺 mem_percent 时由 used/total 派生', async () => {
    const { currentMetricValue } = await import('@/views/system/use-metric-buffer')
    const sys = makeSystem({ mem_percent: null })
    // 8192 / 32768 × 100 = 25
    expect(currentMetricValue(sys, 'gpu_mem', 0)).toBe(25)
  })

  it('gpu_mem used/total 任一不可得 → null(断档,不补 0)', async () => {
    const { currentMetricValue } = await import('@/views/system/use-metric-buffer')
    const sys = makeSystem({ mem_percent: null, mem_used_mb: null })
    expect(currentMetricValue(sys, 'gpu_mem', 0)).toBeNull()
  })

  it('单卡缺失(重枚举/错误态)→ null', async () => {
    const { currentMetricValue } = await import('@/views/system/use-metric-buffer')
    const sys = makeSystem()
    expect(currentMetricValue(sys, 'gpu_util', 7)).toBeNull()
  })

  it('cpu/mem 取 percent;不可得 → null', async () => {
    const { currentMetricValue } = await import('@/views/system/use-metric-buffer')
    const sys = makeSystem()
    expect(currentMetricValue(sys, 'cpu')).toBe(12)
    expect(currentMetricValue(sys, 'mem')).toBe(50)
    sys.cpu.percent = null
    sys.mem.percent = null
    expect(currentMetricValue(sys, 'cpu')).toBeNull()
    expect(currentMetricValue(sys, 'mem')).toBeNull()
  })
})