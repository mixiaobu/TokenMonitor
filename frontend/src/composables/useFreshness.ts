// 数据新鲜度判定(契约 v1.0.2 §7)——引擎/硬件两类独立判定;用量事件驱动天然新鲜,不判定。
// 规则:now − 最近采样 > 3 × 采集间隔 且下限 5s → 该子系统实时动态值不可用(「—」语汇),
// 历史累计保留,其他子系统不受影响。单次失败不翻转(须持续超阈值);新数据到达立即恢复
// (computed 依赖 store 的采样时间戳 ref,事件驱动重算)。
// 判定 tick 用应用级单例 useNowTick(1s;页面隐藏停表,恢复可见立即对齐)。
import { computed, type ComputedRef } from 'vue'
import { useEngineStore } from '@/stores/engine'
import { useNowTick } from './useNowTick'

/** 新鲜度阈值下限(ms):间隔再小也不低于 5s 才判过期(单次失败不翻转)。 */
const STALE_FLOOR_MS = 5_000

/** 间隔兜底默认(契约 §7:hello 缺省时用 1000/2000)。 */
export const DEFAULT_ENGINE_INTERVAL_MS = 1000
export const DEFAULT_HARDWARE_INTERVAL_MS = 2000

/**
 * 纯判定函数(可单测):最近采样是否过期。
 * lastSampleAt ≤ 0(从未采样)→ 不过期(加载态由调用方自行处理,不误判)。
 * now − lastSampleAt > max(3 × intervalMs, 5s) → 过期。
 */
export function isSampleStale(
  lastSampleAt: number,
  now: number,
  intervalMs: number,
  fallbackIntervalMs: number,
): boolean {
  if (!Number.isFinite(lastSampleAt) || lastSampleAt <= 0) return false
  const interval =
    Number.isFinite(intervalMs) && intervalMs > 0 ? intervalMs : fallbackIntervalMs
  const threshold = Math.max(3 * interval, STALE_FLOOR_MS)
  return now - lastSampleAt > threshold
}

export interface FreshnessState {
  /** 引擎实时动态值过期(engine 事件节奏停摆;引擎离线时由既有离线语汇承载)。 */
  engineStale: ComputedRef<boolean>
  /** 硬件实时动态值过期(SystemStatus.collected_at / status.last_sample_at 停摆)。 */
  hardwareStale: ComputedRef<boolean>
}

/** 应用级新鲜度判定(组件作用域内自动随 useNowTick 引用计数停表)。 */
export function useFreshness(): FreshnessState {
  const store = useEngineStore()
  const now = useNowTick()

  const engineStale = computed<boolean>(() =>
    isSampleStale(
      store.lastEngineEventAt,
      now.value,
      store.engineIntervalMs,
      DEFAULT_ENGINE_INTERVAL_MS,
    ),
  )

  const hardwareStale = computed<boolean>(() => {
    const sys = store.system
    if (!sys) return false
    // 双时间戳取较新者:collected_at 为快照时间,status.last_sample_at 为采集器节奏
    // (旧后端 collected_at 可能滞后;任一推进即视为有采样)。
    const last = Math.max(sys.collected_at ?? 0, sys.status?.last_sample_at ?? 0)
    return isSampleStale(
      last,
      now.value,
      store.hardwareIntervalMs,
      DEFAULT_HARDWARE_INTERVAL_MS,
    )
  })

  return { engineStale, hardwareStale }
}