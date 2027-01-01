// 服务器域当前时间（Date.now() − store.serverTimeOffsetMs）——用量趋势未来桶判定专用。
// 客户端时钟仅作传输，业务时刻一律 server 域（手机时钟快慢/时区差异不影响未来桶）。
// 推进驱动（跨小时无新数据也要推进）：
// - ≥30s 定时（页面隐藏时不空转）；
// - SSE 事件（usageRevision 变化即推进）；
// - offset 重校准响应（hello/health 到达 → serverTimeOffsetMs 变化即生效；
//   休眠恢复/重连的校准由 store 负责：visibilitychange→/health、重连→hello）；
// - 回前台立即对齐。
import { onScopeDispose, ref, watch, type Ref } from 'vue'
import { useEngineStore } from '@/stores/engine'

/** 定时推进间隔（ms；契约要求 ≥30s）。 */
const SERVER_NOW_TICK_MS = 30_000

/** 返回服务器域当前时间戳 ref（ms）。调用方须在组件/effect 作用域内使用。 */
export function useServerNow(): Ref<number> {
  const store = useEngineStore()
  const serverNow = ref(Date.now() - store.serverTimeOffsetMs)

  function sync(): void {
    serverNow.value = Date.now() - store.serverTimeOffsetMs
  }

  const timer = window.setInterval(() => {
    if (!document.hidden) sync()
  }, SERVER_NOW_TICK_MS)
  // SSE 事件驱动 + offset 重校准响应（两者都是响应式 ref，变化即重算）。
  const stopEvent = watch(() => store.usageRevision, sync)
  const stopOffset = watch(() => store.serverTimeOffsetMs, sync)

  function onVisibility(): void {
    if (!document.hidden) sync()
  }
  document.addEventListener('visibilitychange', onVisibility)

  onScopeDispose(() => {
    window.clearInterval(timer)
    stopEvent()
    stopOffset()
    document.removeEventListener('visibilitychange', onVisibility)
  })

  return serverNow
}