// 全局 Toast 状态(模块级单例) — v1.0.4 §十/§十一:顶部居中弹出,高度由内容撑开(ToastHost 渲染)。
// 任何组件通过 useToast() 入队,禁止 alert()。规则:
// 1) 时长:success 2500 / info 3000 / warning 4000 / error 5000ms 为基准;
//    超过 60 字符的文案按 60ms/字符延长(约对应阅读速度),封顶 10s,保证长错误/长 URL 可读。
// 2) 相同内容合并:同 kind 同 message 已存在 → 原位重置计时并重新入场,不新增条目。
// 3) 同屏最多 3 条,超出挤掉最旧(TransitionGroup 离场动画)。
// 4) error 与 ≥60 字符的长文案显示手动关闭按钮(closable 标记,渲染层决定)。
// 5) 悬停暂停/移出续计时(pauseToast/resumeToast)、每条独立 timeout,dismiss 必清定时器。
import { ref } from 'vue'

export type ToastKind = 'success' | 'info' | 'warning' | 'error'

export interface ToastItem {
  id: number
  kind: ToastKind
  message: string
  /** 是否显示手动关闭按钮(error 恒为 true,或长文案)。 */
  closable: boolean
}

/** 各 kind 基准时长(ms)。 */
const BASE_DURATION: Record<ToastKind, number> = {
  success: 2500,
  info: 3000,
  warning: 4000,
  error: 5000,
}
/** 长文案延长阈值(字符数)与每字符增量(ms):60 字符起 +60ms/字符。 */
const LONG_TEXT_THRESHOLD = 60
const LONG_TEXT_CHAR_MS = 60
/** 时长上限:再长的文案也不超过 10s(长文案另有手动关闭按钮兜底)。 */
const MAX_DURATION = 10_000
/** 同屏上限:超出挤掉最旧。 */
const MAX_VISIBLE = 3

const toasts = ref<ToastItem[]>([])
let seq = 0
/** id → 当前自动关闭定时器句柄;dismiss/合并/挤掉/卸载时必须清理。 */
const timers = new Map<number, number>()
/** id → 计时起点(Date.now),pause 时据此推算剩余时间。 */
const startTimes = new Map<number, number>()
/** id → 暂停时保存的剩余时长;仅暂停期间存在。 */
const paused = new Map<number, number>()

/** 按时长基准 + 文案长度计算自动关闭时间(封顶 MAX_DURATION)。 */
export function toastDuration(kind: ToastKind, message: string): number {
  const extra = Math.max(0, message.length - LONG_TEXT_THRESHOLD) * LONG_TEXT_CHAR_MS
  return Math.min(BASE_DURATION[kind] + extra, MAX_DURATION)
}

/** 是否提供手动关闭按钮:error 恒有关闭;长文案(≥阈值)同样给出。 */
export function toastClosable(kind: ToastKind, message: string): boolean {
  return kind === 'error' || message.length >= LONG_TEXT_THRESHOLD
}

function dismiss(id: number) {
  const timer = timers.get(id)
  if (timer !== undefined) {
    window.clearTimeout(timer)
    timers.delete(id)
  }
  paused.delete(id)
  startTimes.delete(id)
  toasts.value = toasts.value.filter((t) => t.id !== id)
}

/** 启动/重置某条的自动关闭定时器(合并重置计时也走这里)。 */
function armTimer(id: number, duration: number) {
  const timer = timers.get(id)
  if (timer !== undefined) window.clearTimeout(timer)
  startTimes.set(id, Date.now())
  timers.set(id, window.setTimeout(() => dismiss(id), duration))
}

function push(kind: ToastKind, message: string) {
  // 相同内容连续触发合并:不新增条目,换新 id 触发 TransitionGroup 重新入场(轻微视觉反馈),计时重置。
  const existing = toasts.value.find((t) => t.kind === kind && t.message === message)
  if (existing) {
    const oldId = existing.id
    existing.id = ++seq
    paused.delete(oldId)
    startTimes.delete(oldId)
    const oldTimer = timers.get(oldId)
    if (oldTimer !== undefined) {
      timers.delete(oldId)
      window.clearTimeout(oldTimer)
    }
    armTimer(existing.id, toastDuration(kind, message))
    return
  }
  const id = ++seq
  toasts.value.push({ id, kind, message, closable: toastClosable(kind, message) })
  // 超出同屏上限:挤掉最旧(dismiss 清其定时器并触发离场动画)。
  while (toasts.value.length > MAX_VISIBLE) {
    dismiss(toasts.value[0].id)
  }
  armTimer(id, toastDuration(kind, message))
}

/**
 * 悬停暂停:保存剩余时间并清除定时器(§十一)。无对应条目或已暂停时静默忽略。
 * ToastHost 在 toast mouseenter 调用;resumeToast 在 mouseleave 调用。
 */
export function pauseToast(id: number) {
  const timer = timers.get(id)
  if (timer === undefined || paused.has(id)) return
  const startedAt = startTimes.get(id)
  if (startedAt === undefined) return
  const item = toasts.value.find((t) => t.id === id)
  if (!item) return
  const elapsed = Date.now() - startedAt
  paused.set(id, Math.max(0, toastDuration(item.kind, item.message) - elapsed))
  window.clearTimeout(timer)
  timers.delete(id)
}

/** 悬停结束:按暂停时保存的剩余时间恢复自动关闭(§十一)。无暂停记录时静默忽略。 */
export function resumeToast(id: number) {
  const remaining = paused.get(id)
  if (remaining === undefined) return
  paused.delete(id)
  if (!toasts.value.some((t) => t.id === id)) return
  armTimer(id, remaining)
}

/** 组件卸载清理全部定时器与状态(ToastHost unmount 调用;测试 afterEach 复用)。 */
export function clearAllToasts() {
  for (const timer of timers.values()) window.clearTimeout(timer)
  timers.clear()
  startTimes.clear()
  paused.clear()
  toasts.value = []
}

export function useToast() {
  return {
    /** 当前 toast 列表(ToastHost 渲染用)。 */
    toasts,
    success: (message: string) => push('success', message),
    error: (message: string) => push('error', message),
    info: (message: string) => push('info', message),
    warning: (message: string) => push('warning', message),
    /** 通用入队(需要显式 kind 时使用)。 */
    push,
    /** 手动关闭(关闭按钮调用;清定时器)。 */
    dismiss,
  }
}