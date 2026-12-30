// 设置 store — load 一次、patch(PUT 局部更新)、主题应用、403 forbidden_remote 提示。
// design-system §5.4/§5.5:外观分段切换立即生效;远程访问仅允许修改外观主题。
import { computed, ref } from 'vue'
import { defineStore } from 'pinia'
import { ApiError, getSettings, putSettings } from '@/api/client'
import type { Settings, SettingsPatch, ThemeMode } from '@/api/types'
import { applyTheme } from '@/utils/theme'
import { useToast } from '@/composables/useToast'

export type PatchResult =
  | { ok: true; restart_required: boolean; note: string }
  | { ok: false; code: string; message: string }

export const useSettingsStore = defineStore('settings', () => {
  const settings = ref<Settings | null>(null)
  const loaded = ref(false)
  const loading = ref(false)
  const error = ref<string | null>(null)

  /** 当前主题模式(未加载时回落 system)。 */
  const themeMode = computed<ThemeMode>(() => settings.value?.appearance.theme ?? 'system')

  /** 拉取设置(幂等;force 强制重拉)。成功后立即应用主题。 */
  async function load(force = false): Promise<void> {
    if (loading.value) return
    if (loaded.value && !force) return
    loading.value = true
    try {
      const { settings: s } = await getSettings()
      applyFromServer(s)
      error.value = null
    } catch (e) {
      error.value = e instanceof ApiError ? e.message : '设置加载失败'
      // 加载失败不阻断应用:保持 index.html 默认主题
    } finally {
      loading.value = false
    }
  }

  /** 由服务端数据(SSE settings_changed / load / patch 成功)更新本地状态并应用主题。 */
  function applyFromServer(s: Settings) {
    settings.value = s
    loaded.value = true
    applyTheme(s.appearance.theme)
  }

  /**
   * PUT 局部更新。永不 throw:
   * - 403 forbidden_remote(远程访问改非外观字段)→ toast「远程访问仅允许修改外观主题」
   * - 其他 ApiError(400 config_invalid 等)→ 返回 ok:false + 服务端 message(视图决定内联展示)
   * - 成功 → 更新本地 settings + 应用主题
   */
  async function patch(p: SettingsPatch): Promise<PatchResult> {
    try {
      const res = await putSettings(p)
      applyFromServer(res.settings)
      return { ok: true, restart_required: res.restart_required, note: res.note }
    } catch (e) {
      if (e instanceof ApiError) {
        if (e.code === 'forbidden_remote') {
          useToast().error('远程访问仅允许修改外观主题')
        }
        return { ok: false, code: e.code, message: e.message }
      }
      return { ok: false, code: 'network', message: '网络请求失败,请检查连接' }
    }
  }

  /**
   * 切换外观主题:立即生效(乐观应用 + 写服务端),失败回滚并 toast。
   * SettingsView 外观分段切换直接调用,无需保存按钮。
   */
  async function setTheme(mode: ThemeMode): Promise<boolean> {
    const prevSettings = settings.value
    const prevTheme = prevSettings?.appearance.theme ?? themeMode.value
    // 乐观应用
    if (prevSettings) {
      settings.value = { ...prevSettings, appearance: { ...prevSettings.appearance, theme: mode } }
    }
    applyTheme(mode)
    const res = await patch({ appearance: { theme: mode } })
    if (!res.ok) {
      if (prevSettings) settings.value = prevSettings
      applyTheme(prevTheme)
      if (res.code !== 'forbidden_remote') useToast().error(res.message)
      return false
    }
    return true
  }

  return {
    settings,
    loaded,
    loading,
    error,
    themeMode,
    load,
    patch,
    setTheme,
    applyFromServer,
  }
})