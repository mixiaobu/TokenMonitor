// 移动端判定 — design-system §2.3:<768px 为移动。matchMedia 响应式。
import { getCurrentScope, onScopeDispose, ref, type Ref } from 'vue'

/** 返回视口是否 < breakpoint(默认 768px)的响应式 ref;组件作用域内自动清理监听。 */
export function useMobile(breakpoint = 768): Ref<boolean> {
  const mql = window.matchMedia(`(max-width: ${breakpoint - 1}px)`)
  const isMobile = ref(mql.matches)
  const onChange = (e: MediaQueryListEvent) => {
    isMobile.value = e.matches
  }
  mql.addEventListener('change', onChange)
  if (getCurrentScope()) {
    onScopeDispose(() => mql.removeEventListener('change', onChange))
  }
  return isMobile
}