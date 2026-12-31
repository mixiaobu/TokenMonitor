// 应用级单例 1s 时钟 — 图表 X 轴推进 / 窗口切片 / 离线时长与运行时长显示。
// 设计系统 §6:document.hidden 时彻底停表(不再每秒唤醒回调),恢复可见时立即对齐。
// 引用计数:最后一个消费者(概览组件)卸载时停表并移除监听,避免路由离开后仍保留旧页面任务。
import { ref, onScopeDispose, getCurrentScope, type Ref } from 'vue'

const now = ref(Date.now())
let timerId: number | null = null
let subscribers = 0
let visibilityListenerAdded = false

function tick(): void {
  if (!document.hidden) now.value = Date.now()
}

function stopTimer(): void {
  if (timerId !== null) {
    window.clearInterval(timerId)
    timerId = null
  }
}

function startTimer(): void {
  if (timerId === null && !document.hidden) timerId = window.setInterval(tick, 1000)
}

function onVisibilityChange(): void {
  if (document.hidden) {
    // 窗口最小化/不可见:停掉定时器,避免后台每秒无谓唤醒。
    stopTimer()
  } else {
    // 恢复可见:立即对齐最新时间并重启节拍。
    now.value = Date.now()
    startTimer()
  }
}

function ensureTimer(): void {
  if (!visibilityListenerAdded) {
    document.addEventListener('visibilitychange', onVisibilityChange)
    visibilityListenerAdded = true
  }
  startTimer() // 已隐藏则等 visibilitychange 再启动
}

/** 返回共享的当前时间戳 ref(每秒更新;页面隐藏时停表,恢复可见立即对齐;无消费者时自动停表)。 */
export function useNowTick(): Ref<number> {
  subscribers++
  ensureTimer()
  // 守卫:作用域外调用(如单元测试直接调 useFreshness)时 onScopeDispose 会告警,
  // 且无作用域可挂载回调——跳过注册即可;生产调用点均在组件作用域内。
  if (getCurrentScope()) {
    onScopeDispose(() => {
      subscribers--
      if (subscribers <= 0) {
        subscribers = 0
        stopTimer()
        if (visibilityListenerAdded) {
          document.removeEventListener('visibilitychange', onVisibilityChange)
          visibilityListenerAdded = false
        }
      }
    })
  }
  return now
}
