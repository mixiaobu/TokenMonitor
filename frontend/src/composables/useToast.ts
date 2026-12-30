// 全局 Toast 状态(模块级单例) — design-system §3:顶部居中弹出,2.6s 自动消失。
// ToastHost.vue 在 App.vue 挂载渲染;任何组件通过 useToast() 入队。禁止 alert()。
import { ref } from 'vue'

export interface ToastItem {
  id: number
  kind: 'success' | 'error'
  message: string
}

const DURATION_MS = 2600
const toasts = ref<ToastItem[]>([])
let seq = 0

function dismiss(id: number) {
  toasts.value = toasts.value.filter((t) => t.id !== id)
}

function push(kind: ToastItem['kind'], message: string) {
  const id = ++seq
  toasts.value.push({ id, kind, message })
  window.setTimeout(() => dismiss(id), DURATION_MS)
}

export function useToast() {
  return {
    /** 当前 toast 列表(ToastHost 渲染用)。 */
    toasts,
    success: (message: string) => push('success', message),
    error: (message: string) => push('error', message),
  }
}