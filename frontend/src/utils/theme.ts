// 主题应用:documentElement[data-theme] + system 模式跟随 prefers-color-scheme。
// design-system §1.2:切换即时,无过渡动画。
import { ref } from 'vue'
import type { ThemeMode } from '@/api/types'

type ResolvedTheme = 'light' | 'dark'

const mql = window.matchMedia('(prefers-color-scheme: dark)')
let currentMode: ThemeMode = 'system'
let systemListener: ((e: MediaQueryListEvent) => void) | null = null

/** 主题变更计数器:任何 applyTheme/系统偏好变化都会 +1,供 useChartTheme 等响应式重算。 */
export const themeEpoch = ref(0)

function bumpEpoch() {
  themeEpoch.value += 1
}

export function resolveTheme(mode: ThemeMode): ResolvedTheme {
  if (mode === 'system') return mql.matches ? 'dark' : 'light'
  return mode
}

/** 主题模式本地缓存键:index.html 内联脚本据此在首帧前预设 data-theme(防 FOUC)。 */
const STORAGE_KEY = 'tm-theme'

function persistMode(mode: ThemeMode): void {
  try {
    localStorage.setItem(STORAGE_KEY, mode)
  } catch {
    /* 隐私模式/存储不可用:跳过持久化,不影响当次应用 */
  }
}

/** 应用主题模式;system 模式注册 prefers-color-scheme 监听,变化时即时切换。 */
export function applyTheme(mode: ThemeMode): void {
  currentMode = mode
  persistMode(mode)
  document.documentElement.dataset.theme = resolveTheme(mode)
  bumpEpoch()
  if (mode === 'system') {
    if (!systemListener) {
      systemListener = () => {
        document.documentElement.dataset.theme = resolveTheme('system')
        bumpEpoch()
      }
      mql.addEventListener('change', systemListener)
    }
  } else if (systemListener) {
    mql.removeEventListener('change', systemListener)
    systemListener = null
  }
}

export function getThemeMode(): ThemeMode {
  return currentMode
}