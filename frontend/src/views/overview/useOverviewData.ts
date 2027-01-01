// 概览页数据层 — 对 engine store 的薄封装。
// 所有 store 字段访问集中于此:store API 若有微调,只需改本文件。
import { computed } from 'vue'
import { storeToRefs } from 'pinia'
import { useEngineStore } from '@/stores/engine'

export function useOverviewData() {
  const store = useEngineStore()
  const {
    engine,
    requests,
    system,
    today,
    live,
    usageStartedAt,
    usageCompleteness,
    todayGaps,
    overviewAggregatesOk,
    streamConnected,
    streamReady,
    throughput,
    status,
    errorMessage,
    // 独立时间戳(契约 §3):新鲜度判定经 useFreshness 消费,此处透出备查。
    engineStateAt,
    lastLiveSampleAt,
    requestsAt,
    hardwareAt,
  } = storeToRefs(store)

  /** 引擎在线(SSE engine 事件驱动;离线→恢复自动反映)。 */
  const engineOnline = computed(() => engine.value?.online === true)

  /** §九:今日用量统计不完整(partial/estimated_time/unknown)→显示「统计不完整」标识。
   *  complete/empty/null(旧后端无字段)→不显示(向后兼容)。 */
  const statsIncomplete = computed(
    () =>
      usageCompleteness.value === 'partial' ||
      usageCompleteness.value === 'estimated_time' ||
      usageCompleteness.value === 'unknown',
  )

  return {
    // 响应式状态
    engine,
    requests,
    system,
    today,
    live,
    usageStartedAt,
    usageCompleteness,
    todayGaps,
    overviewAggregatesOk,
    streamConnected,
    streamReady,
    throughput,
    status,
    errorMessage,
    engineStateAt,
    lastLiveSampleAt,
    requestsAt,
    hardwareAt,
    engineOnline,
    statsIncomplete,
    // 动作
    init: () => store.init(),
    retry: () => store.retry(),
  }
}
