// 数据新鲜度判定(契约 v1.0.3 §3)——按子系统独立判定;用量事件驱动天然新鲜,不判定。
// 规则:now − 最近采样 > 3 × 采集间隔 且下限 5s → 该子系统实时动态值不可用(「—」语汇),
// 历史累计保留,其他子系统不受影响。单次失败不翻转(须持续超阈值);新数据到达立即恢复
// (computed 依赖 store 的采样时间戳 ref,事件驱动重算)。
// v1.0.3 §2 根因:实时吞吐新鲜度以 lastLiveSampleAt(吞吐采样节奏)判定——引擎状态事件
// 仅在状态迁移时发射,若按引擎事件到达时刻判定,「状态没变但采样正常」会被误判过期。
// SSE ping 心跳为注释行,EventSource 不派发处理器,故不更新任何时间戳。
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
  /** 实时吞吐过期(lastLiveSampleAt 停摆;引擎离线由既有离线语汇承载,不在此判定)。 */
  liveStale: ComputedRef<boolean>
  /** 硬件实时动态值过期(hardwareAt 停摆;采集器存活信号 collected_at 驱动)。 */
  hardwareStale: ComputedRef<boolean>
  /** 活动请求列表久未变化(requestsAt 停摆;requests 事件按变化驱动,
   *  空闲期长时间无事件属正常——UI 不据此门控,空态/离线语汇承载)。 */
  requestsStale: ComputedRef<boolean>
}

/** 应用级新鲜度判定(组件作用域内自动随 useNowTick 引用计数停表)。 */
export function useFreshness(): FreshnessState {
  const store = useEngineStore()
  const now = useNowTick()

  // 实时吞吐(契约 v1.0.3 §3):采样节奏为准——lastLiveSampleAt 由每个 throughput
  // 事件推进(相同数值连续采样仍推进,值不变≠过期;采样恢复立即解除过期)。
  // 从未采样(0,旧后端/无 metrics)→ 回退引擎状态事件时刻;两者皆 0 → 加载态不判过期。
  const liveStale = computed<boolean>(() => {
    const at = store.lastLiveSampleAt > 0 ? store.lastLiveSampleAt : store.engineStateAt
    return isSampleStale(at, now.value, store.engineIntervalMs, DEFAULT_ENGINE_INTERVAL_MS)
  })

  const hardwareStale = computed<boolean>(() =>
    isSampleStale(
      store.hardwareAt,
      now.value,
      store.hardwareIntervalMs,
      DEFAULT_HARDWARE_INTERVAL_MS,
    ),
  )

  // 活动请求:借用引擎采集间隔作节奏参考(requests 事件随引擎轮询的槽位变化发射)。
  const requestsStale = computed<boolean>(() =>
    isSampleStale(store.requestsAt, now.value, store.engineIntervalMs, DEFAULT_ENGINE_INTERVAL_MS),
  )

  return { liveStale, hardwareStale, requestsStale }
}