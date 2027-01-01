// 数据新鲜度判定(契约 v1.0.3 §3 / v1.0.5 §5)——按子系统独立判定;用量事件驱动天然新鲜,不判定。
// 规则:now − 最近采样 > 3 × 采集间隔 且下限 5s → 该子系统实时动态值不可用(「—」语汇),
// 历史累计保留,其他子系统不受影响。单次失败不翻转(须持续超阈值);新数据到达立即恢复
// (computed 依赖 store 的采样时间戳 ref,事件驱动重算)。
// 每路用自己的采样时刻与自己的间隔(requests 用请求采集间隔 slots_interval_ms,
// 契约 v1.0.5 §5);store 时间戳已换算为本地时钟域,判定不再裸比服务端时钟。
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
/** 请求采集间隔兜底默认(hello/settings 缺省时;配置默认值 1000ms)。 */
export const DEFAULT_SLOTS_INTERVAL_MS = 1000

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
  /** 引擎信息区更新停摆(与 liveStale 同源:引擎采样节奏;engineStateAt 仅回退)。 */
  engineStale: ComputedRef<boolean>
  /** 硬件实时动态值过期(hardwareAt 停摆;采集器存活信号 collected_at 驱动)。 */
  hardwareStale: ComputedRef<boolean>
  /** 活动请求采集停摆(requestsAt 停摆:/slots 成功轮询时刻超过请求采集间隔
   *  阈值未推进;内容不变不触发——sampled_at 随轮询成功推进,契约 v1.0.5 §5)。 */
  requestsStale: ComputedRef<boolean>
}

/** 应用级新鲜度判定(组件作用域内自动随 useNowTick 引用计数停表)。 */
export function useFreshness(): FreshnessState {
  const store = useEngineStore()
  const now = useNowTick()

  // 引擎状态管线的存活信号:engine 事件仅在状态迁移/签名变化时发射
  // (polling.go),空闲期 engineStateAt 停摆属正常——以引擎采样节奏(吞吐 tick,
  // 空闲仍逐 tick 推进)为准,engineStateAt 仅作旧后端无吞吐事件时的回退。
  // 从未采样(0)→ 回退;两者皆 0 → 加载态不判过期。
  const engineSampleStale = computed<boolean>(() => {
    const at = store.lastLiveSampleAt > 0 ? store.lastLiveSampleAt : store.engineStateAt
    return isSampleStale(at, now.value, store.engineIntervalMs, DEFAULT_ENGINE_INTERVAL_MS)
  })
  // liveStale(吞吐 KPI)与 engineStale(引擎信息区)同源:消费同一存活信号,
  // 分开命名保留语义演进空间(后端将来可为引擎事件加独立心跳)。
  const liveStale = engineSampleStale
  const engineStale = engineSampleStale

  const hardwareStale = computed<boolean>(() =>
    isSampleStale(
      store.hardwareAt,
      now.value,
      store.hardwareIntervalMs,
      DEFAULT_HARDWARE_INTERVAL_MS,
    ),
  )

  // 活动请求(契约 v1.0.5 §5):用请求采集间隔(slots_interval_ms)判定,
  // 不借引擎间隔;sampled_at 随 /slots 成功轮询推进,内容不变不停摆。
  const requestsStale = computed<boolean>(() =>
    isSampleStale(store.requestsAt, now.value, store.slotsIntervalMs, DEFAULT_SLOTS_INTERVAL_MS),
  )

  return { liveStale, engineStale, hardwareStale, requestsStale }
}
