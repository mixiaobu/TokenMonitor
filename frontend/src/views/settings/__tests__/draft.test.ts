// 设置草稿校验/脏检测测试(v1.0.3 §12):间隔错误文案用秒(与控件一致,不暴露毫秒口径);
// 未修改不脏(SaveBar 据此不常驻展示),修改后脏,重新同步后恢复不脏。
// node 环境:最小 window 桩(theme.ts 模块级使用 matchMedia),动态导入被测模块。
import { beforeAll, beforeEach, describe, expect, it } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import type { Settings } from '@/api/types'

function makeSettings(): Settings {
  return {
    demo_mode: false,
    engine: { type: 'basalt', base_url: 'http://127.0.0.1:9091', api_key_set: false, api_key_masked: '' },
    collection: {
      engine_interval_ms: 1000,
      hardware_interval_ms: 2000,
      slots_interval_ms: 1000,
      request_retention_days: 30,
      history_retention_days: 366,
    },
    network: {
      lan_enabled: true,
      port: 7687,
      bind_address: '0.0.0.0',
      local_urls: ['http://127.0.0.1:7687'],
      lan_urls: [],
      interfaces: [],
    },
    appearance: { theme: 'system' },
    desktop: { close_to_tray: true, start_minimized: false },
    about: { name: 'TokenMonitor', version: '1.0.3', data_dir: 'C:\\Users\\test\\AppData\\Roaming\\TokenMonitor' },
  }
}

beforeAll(() => {
  const g = globalThis as unknown as Record<string, unknown>
  if (!g.window) {
    g.window = {
      // theme.ts(settings store 依赖链)模块级使用 matchMedia。
      matchMedia: (query: string) => ({
        matches: false,
        media: query,
        onchange: null,
        addEventListener: () => {},
        removeEventListener: () => {},
        addListener: () => {},
        removeListener: () => {},
        dispatchEvent: () => false,
      }),
      setTimeout: (fn: () => void, ms: number) => setTimeout(fn, ms),
      clearTimeout: (id: number) => clearTimeout(id),
      setInterval: (fn: () => void, ms: number) => setInterval(fn, ms),
      clearInterval: (id: number) => clearInterval(id),
    }
  }
  if (!g.document) {
    g.document = {
      hidden: false,
      documentElement: { dataset: {} },
      addEventListener: () => {},
      removeEventListener: () => {},
    }
  }
})

describe('间隔校验(v1.0.3 §12:文案用秒)', () => {
  it('合法范围 250–60000ms(0.25–60 秒)通过', async () => {
    const { validateIntervalMs } = await import('@/views/settings/draft')
    expect(validateIntervalMs(250, '引擎采集间隔')).toBeUndefined()
    expect(validateIntervalMs(1000, '引擎采集间隔')).toBeUndefined()
    expect(validateIntervalMs(60000, '引擎采集间隔')).toBeUndefined()
  })

  it('越界错误文案以秒表述(不暴露内部毫秒口径)', async () => {
    const { validateIntervalMs } = await import('@/views/settings/draft')
    expect(validateIntervalMs(100, '引擎采集间隔')).toBe('引擎采集间隔范围:0.25–60 秒')
    expect(validateIntervalMs(61000, '硬件采集间隔')).toBe('硬件采集间隔范围:0.25–60 秒')
  })

  it('非整数毫秒拒绝', async () => {
    const { validateIntervalMs } = await import('@/views/settings/draft')
    expect(validateIntervalMs(1500.5, '槽位采集间隔')).toBe('槽位采集间隔范围:0.25–60 秒')
  })
})

describe('端口/地址/保留天数校验', () => {
  beforeEach(async () => {
    setActivePinia(createPinia())
    const { useSettingsStore } = await import('@/stores/settings')
    useSettingsStore().settings = makeSettings()
    const draft = await import('@/views/settings/draft')
    draft.syncDraftFromSettings(makeSettings())
  })

  it('端口:1024–65535', async () => {
    const { validatePort, networkDraft } = await import('@/views/settings/draft')
    networkDraft.value.port = '7687'
    expect(validatePort()).toBeUndefined()
    networkDraft.value.port = '80'
    expect(validatePort()).toBe('端口范围:1024–65535')
    networkDraft.value.port = ''
    expect(validatePort()).toBe('端口范围:1024–65535')
    networkDraft.value.port = '70000'
    expect(validatePort()).toBe('端口范围:1024–65535')
  })

  it('引擎地址:http/https 校验', async () => {
    const { validateBaseUrl } = await import('@/views/settings/draft')
    expect(validateBaseUrl('http://127.0.0.1:9091')).toBeUndefined()
    expect(validateBaseUrl('https://llm.local')).toBeUndefined()
    expect(validateBaseUrl('')).toBe('请输入引擎地址')
    expect(validateBaseUrl('ftp://x')).toBe('地址需以 http:// 或 https:// 开头')
    expect(validateBaseUrl('not a url')).toBe('地址格式无效')
  })

  it('保留天数:1–3650', async () => {
    const { validateRetentionDays } = await import('@/views/settings/draft')
    expect(validateRetentionDays(30, '请求记录保留天数')).toBeUndefined()
    expect(validateRetentionDays(0, '请求记录保留天数')).toBe('请求记录保留天数范围:1–3650 天')
    expect(validateRetentionDays(3651, '历史统计保留天数')).toBe('历史统计保留天数范围:1–3650 天')
  })

  it('revalidate 汇总全部错误;全部合法时为空', async () => {
    const { revalidate, errors, hasErrors, engineDraft, networkDraft } = await import('@/views/settings/draft')
    engineDraft.value.baseUrl = ''
    networkDraft.value.port = '80'
    revalidate()
    expect(hasErrors.value).toBe(true)
    expect(errors.value.baseUrl).toBe('请输入引擎地址')
    expect(errors.value.port).toBe('端口范围:1024–65535')
    engineDraft.value.baseUrl = 'http://127.0.0.1:9091'
    networkDraft.value.port = '7687'
    revalidate()
    expect(hasErrors.value).toBe(false)
    expect(Object.keys(errors.value)).toHaveLength(0)
  })
})

describe('脏检测(SaveBar 未修改不常驻展示的依据)', () => {
  it('未修改不脏;任一草稿字段修改后脏;重新同步后不脏', async () => {
    setActivePinia(createPinia())
    const { useSettingsStore } = await import('@/stores/settings')
    const store = useSettingsStore()
    const s = makeSettings()
    store.settings = s
    const draft = await import('@/views/settings/draft')
    draft.syncDraftFromSettings(s)
    expect(draft.isDirty.value).toBe(false)

    // 网络:端口
    draft.networkDraft.value.port = '8080'
    expect(draft.isDirty.value).toBe(true)
    draft.syncDraftFromSettings(s)
    expect(draft.isDirty.value).toBe(false)

    // 网络:局域网开关
    draft.networkDraft.value.lanEnabled = false
    expect(draft.isDirty.value).toBe(true)
    draft.syncDraftFromSettings(s)

    // 引擎:API Key 输入即脏(空 = 保持不变)
    draft.engineDraft.value.apiKey = 'sk-test'
    expect(draft.isDirty.value).toBe(true)
    draft.engineDraft.value.apiKey = ''
    expect(draft.isDirty.value).toBe(false)

    // 采集:间隔
    draft.collectionDraft.value.engineIntervalMs = 2000
    expect(draft.isDirty.value).toBe(true)
    draft.syncDraftFromSettings(s)
    expect(draft.isDirty.value).toBe(false)

    // 桌面行为:两个开关
    draft.desktopDraft.value.closeToTray = false
    expect(draft.isDirty.value).toBe(true)
    draft.syncDraftFromSettings(s)
    draft.desktopDraft.value.startMinimized = true
    expect(draft.isDirty.value).toBe(true)
    draft.syncDraftFromSettings(s)
    expect(draft.isDirty.value).toBe(false)
  })

  it('草稿未初始化时不脏', async () => {
    setActivePinia(createPinia())
    const draft = await import('@/views/settings/draft')
    draft.draftInited.value = false
    draft.networkDraft.value.port = '9999'
    expect(draft.isDirty.value).toBe(false)
  })
})
