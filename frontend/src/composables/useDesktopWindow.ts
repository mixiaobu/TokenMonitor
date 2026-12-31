// 桌面窗口可见性(v1.0.4 托盘/窗口生命周期) — 模块级单例:多消费者共享一套事件订阅。
// 主信号:Go 侧 runtime.EventsEmit(ctx, "app:window-state", "visible"|"hidden"),
//   隐藏/显示转换时发;初始隐藏(start_minimized)场景 Go 会在 ~2s 后补发一次。
// 兜底:wails v2.17.4 全模块不发 window:blur/focus,而 WebView2 窗口隐藏/最小化会翻
//   document.visibilityState,故监听 visibilitychange;window blur/focus 监听保留
//   (无害,防未来版本行为变化)。
// 浏览器环境(局域网访问,无 wails 注入的 window.runtime)跳过 wails 事件订阅,
//   仅靠 DOM 兜底,ref 保持 true。
import { ref } from 'vue'
import { EventsOn } from '../../wailsjs/runtime/runtime'

/** 窗口是否可见:隐藏/最小化 false,显示 true;初始 true(浏览器调试环境亦为 true)。 */
const isDesktopVisible = ref(true)
let listening = false

function applyVisible(visible: boolean) {
  isDesktopVisible.value = visible
}

function onVisibilityChange() {
  applyVisible(document.visibilityState === 'visible')
}

function onBlur() {
  applyVisible(false)
}

function onFocus() {
  applyVisible(true)
}

function ensureListening() {
  if (listening) return
  listening = true
  // wails 桌面环境才有注入的 window.runtime;浏览器(局域网访问)没有,跳过 wails 事件。
  if (typeof window !== 'undefined' && 'runtime' in window) {
    EventsOn('app:window-state', (state: unknown) => {
      applyVisible(state === 'visible')
    })
  }
  document.addEventListener('visibilitychange', onVisibilityChange)
  window.addEventListener('blur', onBlur)
  window.addEventListener('focus', onFocus)
}

/** 返回全局共享的窗口可见性 ref(只读消费,请勿在组件内写入)。 */
export function useDesktopWindow(): { isDesktopVisible: typeof isDesktopVisible } {
  ensureListening()
  return { isDesktopVisible }
}