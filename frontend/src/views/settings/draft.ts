// 设置页统一草稿状态:引擎/采集/网络/桌面行为四组控件绑定到这里的草稿,底部操作条单入口保存;
// 主题走 store.setTheme 即时生效,不入草稿。
// 规则:未修改 → 保存禁用;修改后 → 「存在未保存内容」;校验失败 → 保存禁用并内联报错。
// 远程受限(remoteLimited)时除外观外全部禁用,保存条同样禁用。
import { computed, ref } from 'vue'
import type { Settings, SettingsPatch } from '@/api/types'
import { useSettingsStore } from '@/stores/settings'
import { useToast } from '@/composables/useToast'
import { markRemoteLimited } from './remote-state'

export interface EngineDraft {
  baseUrl: string
  /** "" = 保持不变(契约缺省语义);非空才下发 api_key */
  apiKey: string
}

export interface CollectionDraft {
  /** 后端仍存毫秒(250–60000);UI 以秒为主显示 */
  engineIntervalMs: number
  hardwareIntervalMs: number
  /** 请求采集间隔(ms,250–60000;API 字段 slots_interval_ms,轮询槽位/请求状态) */
  slotsIntervalMs: number
  requestRetentionDays: number
  historyRetentionDays: number
  /** UI 状态:用户点了「自定义」分段(非持久化字段,不下发后端) */
  engineCustom: boolean
  hardwareCustom: boolean
  slotsCustom: boolean
}

export interface NetworkDraft {
  lanEnabled: boolean
  /** 输入框文本(校验后转 number);1024–65535 */
  port: string
  bindAddress: string
}

export interface DesktopDraft {
  /** 关闭窗口时收起到托盘(默认开)。 */
  closeToTray: boolean
  /** 启动时最小化到托盘(默认关)。 */
  startMinimized: boolean
}

export const engineDraft = ref<EngineDraft>({ baseUrl: '', apiKey: '' })
export const collectionDraft = ref<CollectionDraft>({
  engineIntervalMs: 1000,
  hardwareIntervalMs: 2000,
  slotsIntervalMs: 1000,
  requestRetentionDays: 30,
  historyRetentionDays: 366,
  engineCustom: false,
  hardwareCustom: false,
  slotsCustom: false,
})
export const networkDraft = ref<NetworkDraft>({ lanEnabled: true, port: '', bindAddress: '0.0.0.0' })
export const desktopDraft = ref<DesktopDraft>({ closeToTray: true, startMinimized: false })

export const draftInited = ref(false)
export const saving = ref(false)
export const saveError = ref<string | null>(null)
export const restartNote = ref<string | null>(null)

/** 校验错误(键 → 消息);空对象 = 全部通过。 */
export const errors = ref<Record<string, string>>({})

// ---------------------------------------------------------------------------
// 同步:服务端设置到达后初始化/重置草稿
// ---------------------------------------------------------------------------

export function syncDraftFromSettings(s: Settings): void {
  engineDraft.value = { baseUrl: s.engine.base_url, apiKey: '' }
  collectionDraft.value = {
    engineIntervalMs: s.collection.engine_interval_ms,
    hardwareIntervalMs: s.collection.hardware_interval_ms,
    slotsIntervalMs: s.collection.slots_interval_ms,
    requestRetentionDays: s.collection.request_retention_days,
    historyRetentionDays: s.collection.history_retention_days,
    engineCustom: false,
    hardwareCustom: false,
    slotsCustom: false,
  }
  networkDraft.value = {
    lanEnabled: s.network.lan_enabled,
    port: String(s.network.port),
    bindAddress: s.network.bind_address,
  }
  desktopDraft.value = {
    closeToTray: s.desktop.close_to_tray,
    startMinimized: s.desktop.start_minimized,
  }
  draftInited.value = true
  saveError.value = null
  restartNote.value = null
  errors.value = {}
}

// ---------------------------------------------------------------------------
// 脏检测 / 校验
// ---------------------------------------------------------------------------

function portNumber(): number {
  return Number(String(networkDraft.value.port ?? '').trim())
}

export const isDirty = computed((): boolean => {
  const s = useSettingsStore().settings
  if (!s || !draftInited.value) return false
  if (engineDraft.value.baseUrl !== s.engine.base_url) return true
  if (engineDraft.value.apiKey !== '') return true
  const c = collectionDraft.value
  if (c.engineIntervalMs !== s.collection.engine_interval_ms) return true
  if (c.hardwareIntervalMs !== s.collection.hardware_interval_ms) return true
  if (c.slotsIntervalMs !== s.collection.slots_interval_ms) return true
  if (c.requestRetentionDays !== s.collection.request_retention_days) return true
  if (c.historyRetentionDays !== s.collection.history_retention_days) return true
  const n = networkDraft.value
  if (n.lanEnabled !== s.network.lan_enabled) return true
  if (n.bindAddress !== s.network.bind_address) return true
  const p = portNumber()
  if (!Number.isNaN(p) && p !== s.network.port) return true
  const d = desktopDraft.value
  if (d.closeToTray !== s.desktop.close_to_tray) return true
  if (d.startMinimized !== s.desktop.start_minimized) return true
  return false
})

export function validateIntervalMs(ms: number, label: string): string | undefined {
  // UI 以秒显示/输入,错误文案同样用秒(与控件一致,不暴露内部毫秒口径)。
  if (!Number.isInteger(ms) || ms < 250 || ms > 60000) return `${label}范围:0.25–60 秒`
  return undefined
}

export function validateRetentionDays(d: number, label: string): string | undefined {
  if (!Number.isInteger(d) || d < 1 || d > 3650) return `${label}范围:1–3650 天`
  return undefined
}

export function validateBaseUrl(v: string): string | undefined {
  const t = v.trim()
  if (!t) return '请输入引擎地址'
  try {
    const u = new URL(t)
    if (u.protocol !== 'http:' && u.protocol !== 'https:') return '地址需以 http:// 或 https:// 开头'
  } catch {
    return '地址格式无效'
  }
  return undefined
}

export function validatePort(): string | undefined {
  const v = String(networkDraft.value.port ?? '').trim()
  const n = Number(v)
  if (!v || !Number.isInteger(n) || n < 1024 || n > 65535) return '端口范围:1024–65535'
  return undefined
}

/** 重新计算全部校验错误(控件变更时由视图调用)。 */
export function revalidate(): void {
  const e: Record<string, string> = {}
  const urlErr = validateBaseUrl(engineDraft.value.baseUrl)
  if (urlErr) e.baseUrl = urlErr
  const ei = validateIntervalMs(collectionDraft.value.engineIntervalMs, '引擎采集间隔')
  if (ei) e.engineInterval = ei
  const hi = validateIntervalMs(collectionDraft.value.hardwareIntervalMs, '硬件采集间隔')
  if (hi) e.hardwareInterval = hi
  const si = validateIntervalMs(collectionDraft.value.slotsIntervalMs, '请求采集间隔')
  if (si) e.slotsInterval = si
  const rr = validateRetentionDays(collectionDraft.value.requestRetentionDays, '请求记录保留天数')
  if (rr) e.requestRetention = rr
  const hr = validateRetentionDays(collectionDraft.value.historyRetentionDays, '历史统计保留天数')
  if (hr) e.historyRetention = hr
  const pe = validatePort()
  if (pe) e.port = pe
  errors.value = e
}

export const hasErrors = computed(() => Object.keys(errors.value).length > 0)

// ---------------------------------------------------------------------------
// 统一保存
// ---------------------------------------------------------------------------

export async function saveAll(): Promise<void> {
  if (saving.value) return
  revalidate()
  if (hasErrors.value) return
  const store = useSettingsStore()
  saving.value = true
  saveError.value = null
  restartNote.value = null
  const enginePatch: NonNullable<SettingsPatch['engine']> = {
    base_url: engineDraft.value.baseUrl.trim(),
  }
  if (engineDraft.value.apiKey !== '') enginePatch.api_key = engineDraft.value.apiKey
  const patch: SettingsPatch = {
    collection: {
      engine_interval_ms: collectionDraft.value.engineIntervalMs,
      hardware_interval_ms: collectionDraft.value.hardwareIntervalMs,
      slots_interval_ms: collectionDraft.value.slotsIntervalMs,
      request_retention_days: collectionDraft.value.requestRetentionDays,
      history_retention_days: collectionDraft.value.historyRetentionDays,
    },
    network: {
      lan_enabled: networkDraft.value.lanEnabled,
      port: portNumber(),
      bind_address: networkDraft.value.bindAddress,
    },
    desktop: {
      close_to_tray: desktopDraft.value.closeToTray,
      start_minimized: desktopDraft.value.startMinimized,
    },
  }
  patch.engine = enginePatch
  const res = await store.patch(patch)
  saving.value = false
  if (res.ok) {
    useToast().success('设置已保存')
    engineDraft.value.apiKey = '' // 已持久化,清空输入
    if (res.restart_required) restartNote.value = res.note || '部分设置将在下次启动时生效'
    else if (res.note) restartNote.value = res.note // 如「采集设置已生效」
    // 用服务端回写值重置草稿(消除舍入/规范化差异)
    if (store.settings) syncDraftFromSettings(store.settings)
  } else {
    markRemoteLimited(res.code)
    saveError.value = res.message
    // 失败恢复:内联 saveError(SaveBar)+ toast 双通道;
    // 403 forbidden_remote 已由 store.patch toast,不重复弹。
    if (res.code !== 'forbidden_remote') useToast().error(res.message)
  }
}
