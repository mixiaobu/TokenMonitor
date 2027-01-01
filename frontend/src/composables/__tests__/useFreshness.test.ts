// 新鲜度判定(契约 v1.0.3 §3)+ engine store 实时链路/跨天/缺口/基线集成测试。
// node 环境:最小 DOM 桩(window/document/EventSource/fetch),假时钟,不请求真实后端。
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'

// ---------------------------------------------------------------------------
// DOM 桩(useNowTick / sse.ts / client.ts 只用到这些最小面)
// ---------------------------------------------------------------------------
const docListeners = new Set<() => void>()

class FakeEventSource {
  static instances: FakeEventSource[] = []
  closed = false
  onopen: (() => void) | null = null
  onerror: (() => void) | null = null
  private listeners = new Map<string, Set<(e: { data: string }) => void>>()
  constructor(public url: string) {
    FakeEventSource.instances.push(this)
  }
  addEventListener(name: string, fn: (e: { data: string }) => void): void {
    let set = this.listeners.get(name)
    if (!set) {
      set = new Set()
      this.listeners.set(name, set)
    }
    set.add(fn)
  }
  close(): void {
    this.closed = true
  }
  emit(name: string, data: unknown): void {
    const payload = JSON.stringify(data)
    for (const fn of this.listeners.get(name) ?? []) fn({ data: payload })
  }
  last(): FakeEventSource {
    return FakeEventSource.instances[FakeEventSource.instances.length - 1]
  }
}

let healthToday = '2026-12-30'
const fetchCalls: string[] = []

function installFetchStub(): void {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      fetchCalls.push(url)
      const json = (body: unknown) =>
        new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
      if (url.startsWith('/api/v1/overview')) {
        return json({
          demo_mode: false,
          engine: { online: true, name: 'Basalt', model: 'm', version: '1', max_context: null, uptime_s: 1, started_at: null, concurrency: null, kv: null, offline_since: null, last_error: null, lapilli_version: null, quant: null, kv_type: null, batch_slots: null, instance_since: null, commit: null, preempted: null },
          today: { total_tokens: 1, input_tokens: 1, output_tokens: 0, cached_tokens: 0, request_count: 1, avg_decode_tok_s: null },
          live: { state: 'completed', decode_tok_s: null, prefill_tok_s: null, queued: null },
        })
      }
      if (url.startsWith('/api/v1/system')) {
        return json({ demo_mode: false, system: { gpus: [], cpu: { name: null, cores: null, threads: null, percent: null }, mem: { total_mb: null, used_mb: null, available_mb: null, percent: null }, collected_at: Date.now() } })
      }
      if (url.startsWith('/api/v1/engine/requests')) return json({ demo_mode: false, items: [] })
      if (url.startsWith('/api/v1/engine/throughput')) return json({ demo_mode: false, window: '1h', points: [] })
      if (url.startsWith('/api/v1/health')) {
        return json({ status: 'ok', version: 't', demo_mode: false, server_time: Date.now(), server_today: healthToday })
      }
      return json({})
    }),
  )
}

beforeAll(() => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date('2026-12-30T12:00:00Z').getTime())
  const g = globalThis as unknown as Record<string, unknown>
  g.window = {
    location: { protocol: 'http:', hostname: 'test.local', port: '', pathname: '/', search: '', hash: '' },
    setInterval: (fn: () => void, ms: number) => setInterval(fn, ms),
    clearInterval: (id: number) => clearInterval(id),
    setTimeout: (fn: () => void, ms: number) => setTimeout(fn, ms),
    clearTimeout: (id: number) => clearTimeout(id),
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
  }
  g.document = {
    hidden: false,
    documentElement: { dataset: {} },
    addEventListener: (_t: string, fn: () => void) => docListeners.add(fn),
    removeEventListener: (_t: string, fn: () => void) => docListeners.delete(fn),
  }
  g.EventSource = FakeEventSource
  installFetchStub()
})

afterEach(() => {
  FakeEventSource.instances = []
  fetchCalls.length = 0
  healthToday = '2026-12-30'
})

// ---------------------------------------------------------------------------
// 纯判定函数
// ---------------------------------------------------------------------------
describe('isSampleStale(新鲜度纯判定,契约 §7)', () => {
  it('阈值 = max(3×间隔, 5s 下限)', async () => {
    const { isSampleStale } = await import('@/composables/useFreshness')
    const now = 1_000_000
    // 间隔 1000 → 阈值 5s(下限生效):4999/5000 不过期,5001 过期。
    expect(isSampleStale(now - 4999, now, 1000, 1000)).toBe(false)
    expect(isSampleStale(now - 5000, now, 1000, 1000)).toBe(false)
    expect(isSampleStale(now - 5001, now, 1000, 1000)).toBe(true)
    // 间隔 10000 → 阈值 30s(3× 生效):29999 不过期,30001 过期。
    expect(isSampleStale(now - 29_999, now, 10_000, 1000)).toBe(false)
    expect(isSampleStale(now - 30_001, now, 10_000, 1000)).toBe(true)
  })

  it('单次失败不翻转:偶发一次迟到采样(2×间隔)不过期', async () => {
    const { isSampleStale } = await import('@/composables/useFreshness')
    const now = 1_000_000
    expect(isSampleStale(now - 2000, now, 1000, 1000)).toBe(false) // 2× 间隔 < 阈值
    expect(isSampleStale(now - 6000, now, 2000, 2000)).toBe(false) // 3× 间隔,未超
    expect(isSampleStale(now - 6001, now, 2000, 2000)).toBe(true)
  })

  it('从未采样(0)/非法输入 → 不过期(加载态不误判)', async () => {
    const { isSampleStale } = await import('@/composables/useFreshness')
    expect(isSampleStale(0, 1_000_000, 1000, 1000)).toBe(false)
    expect(isSampleStale(-5, 1_000_000, 1000, 1000)).toBe(false)
    expect(isSampleStale(NaN, 1_000_000, 1000, 1000)).toBe(false)
  })

  it('新数据到达立即恢复;非法间隔用兜底默认', async () => {
    const { isSampleStale } = await import('@/composables/useFreshness')
    const now = 1_000_000
    expect(isSampleStale(now - 60_000, now, 1000, 1000)).toBe(true) // 过期
    expect(isSampleStale(now - 100, now, 1000, 1000)).toBe(false) // 新采样 → 恢复
    // 间隔非法(0/NaN)→ 兜底 1000 → 阈值 5s
    expect(isSampleStale(now - 5001, now, 0, 1000)).toBe(true)
    expect(isSampleStale(now - 4000, now, Number.NaN, 2000)).toBe(false) // 兜底 2000 → 阈值 6s
  })
})

// ---------------------------------------------------------------------------
// computed 翻转/恢复(useFreshness + useNowTick 1s 判定 tick)
// ---------------------------------------------------------------------------
describe('useFreshness computed', () => {
  it('实时吞吐过期翻转与采样恢复(契约 v1.0.3 §3:lastLiveSampleAt 判定)', async () => {
    const { useFreshness } = await import('@/composables/useFreshness')
    const { useEngineStore } = await import('@/stores/engine')
    setActivePinia(createPinia())
    const store = useEngineStore()
    const t0 = Date.now()
    store.lastLiveSampleAt = t0 - 60_000 // 60s 前采样,间隔 1000 → 阈值 5s → 过期
    const { liveStale } = useFreshness()
    vi.advanceTimersByTime(1000) // 判定 tick:now 对齐
    expect(liveStale.value).toBe(true)
    // 采样恢复(新数据到达)→ 立即解除过期
    store.lastLiveSampleAt = Date.now()
    vi.advanceTimersByTime(1000)
    expect(liveStale.value).toBe(false)
  })

  it('引擎状态没变但采样正常 → 不误判过期(契约 v1.0.3 §3 根因)', async () => {
    const { useFreshness } = await import('@/composables/useFreshness')
    const { useEngineStore } = await import('@/stores/engine')
    setActivePinia(createPinia())
    const store = useEngineStore()
    const t0 = Date.now()
    // 引擎状态事件 60s 未发(状态未迁移;engine 事件仅迁移/签名变化时发射)——
    // 旧实现按引擎事件到达判定,会误判过期。
    store.engineStateAt = t0 - 60_000
    // 但吞吐采样每秒正常推进 → 实时值可用。
    store.lastLiveSampleAt = Date.now()
    const { liveStale } = useFreshness()
    vi.advanceTimersByTime(1000)
    expect(liveStale.value).toBe(false)
  })

  it('从未采样(0)→ 回退引擎状态时刻判定;两者皆 0 → 加载态不判过期', async () => {
    const { useFreshness } = await import('@/composables/useFreshness')
    const { useEngineStore } = await import('@/stores/engine')
    setActivePinia(createPinia())
    const store = useEngineStore()
    const t0 = Date.now()
    // lastLiveSampleAt=0(从未采样)→ 回退 engineStateAt(60s 前)→ 过期
    store.engineStateAt = t0 - 60_000
    const { liveStale } = useFreshness()
    vi.advanceTimersByTime(1000)
    expect(liveStale.value).toBe(true)
    // 两者皆 0(首屏未到达)→ 加载态,不误判。
    store.engineStateAt = 0
    vi.advanceTimersByTime(1000)
    expect(liveStale.value).toBe(false)
  })

  it('硬件过期翻转与恢复(hardwareAt 判定);与实时吞吐判定互不影响', async () => {
    const { useFreshness } = await import('@/composables/useFreshness')
    const { useEngineStore } = await import('@/stores/engine')
    setActivePinia(createPinia())
    const store = useEngineStore()
    const t0 = Date.now()
    store.lastLiveSampleAt = t0 // 实时吞吐新鲜
    const sys = {
      gpus: [],
      cpu: { name: null, cores: null, threads: null, percent: null },
      mem: { total_mb: null, used_mb: null, available_mb: null, percent: null },
      collected_at: t0 - 30_000, // 硬件 30s 前采样,间隔 2000 → 阈值 6s → 过期
    }
    store.system = sys
    store.hardwareAt = sys.collected_at
    const { liveStale, hardwareStale } = useFreshness()
    vi.advanceTimersByTime(1000)
    expect(hardwareStale.value).toBe(true) // 硬件过期
    expect(liveStale.value).toBe(false) // 实时吞吐不受影响(独立判定)
    // 新采样到达(hardwareAt 推进即恢复)
    store.system = { ...sys, collected_at: Date.now() }
    store.hardwareAt = Date.now()
    vi.advanceTimersByTime(1000)
    expect(hardwareStale.value).toBe(false)
  })

  it('活动请求判定:requestsAt 停摆翻转与恢复', async () => {
    const { useFreshness } = await import('@/composables/useFreshness')
    const { useEngineStore } = await import('@/stores/engine')
    setActivePinia(createPinia())
    const store = useEngineStore()
    store.requestsAt = Date.now() - 60_000 // 60s 前,间隔 1000 → 阈值 5s → 过期
    const { requestsStale } = useFreshness()
    vi.advanceTimersByTime(1000)
    expect(requestsStale.value).toBe(true)
    store.requestsAt = Date.now()
    vi.advanceTimersByTime(1000)
    expect(requestsStale.value).toBe(false)
  })

  it('从未收到引擎数据(0)→ 不误判过期', async () => {
    const { useFreshness } = await import('@/composables/useFreshness')
    const { useEngineStore } = await import('@/stores/engine')
    setActivePinia(createPinia())
    const store = useEngineStore()
    const { liveStale } = useFreshness()
    vi.advanceTimersByTime(10_000)
    expect(liveStale.value).toBe(false) // lastLiveSampleAt/engineStateAt=0 → 加载态,不判过期
    expect(store.lastLiveSampleAt).toBe(0)
    expect(store.engineStateAt).toBe(0)
  })
})

// ---------------------------------------------------------------------------
// v1.0.5 §5:engineStale / requests 间隔口径 / 时钟偏差校正 / 间隔热同步
// ---------------------------------------------------------------------------
describe('useFreshness(v1.0.5 §5)', () => {
  async function freshStore() {
    setActivePinia(createPinia())
    const { useEngineStore } = await import('@/stores/engine')
    const store = useEngineStore()
    store.init()
    await vi.advanceTimersByTimeAsync(0) // 冲刷 seed() 的微任务
    return store
  }

  function lastEs(): FakeEventSource {
    return FakeEventSource.instances[FakeEventSource.instances.length - 1]
  }

  it('engineStale:引擎事件停发但采样推进 → 不停摆;采样也停摆 → 停摆', async () => {
    const { useFreshness } = await import('@/composables/useFreshness')
    const store = await freshStore()
    const t0 = Date.now()
    // 引擎状态事件 60s 未发(无状态迁移),但吞吐采样逐 tick 推进 → 引擎信息区存活。
    store.engineStateAt = t0 - 60_000
    store.lastLiveSampleAt = t0
    const { engineStale } = useFreshness()
    vi.advanceTimersByTime(1000)
    expect(engineStale.value).toBe(false)
    // 采样同步停摆(采集器死)→ 引擎信息区判停摆。
    store.lastLiveSampleAt = t0 - 60_000
    vi.advanceTimersByTime(1000)
    expect(engineStale.value).toBe(true)
    store.teardown()
  })

  it('requestsStale 用请求采集间隔(slots),不借引擎间隔', async () => {
    const { useFreshness } = await import('@/composables/useFreshness')
    const store = await freshStore()
    store.engineIntervalMs = 1000 // 引擎间隔阈值 5s
    store.slotsIntervalMs = 10_000 // 请求采集间隔阈值 30s
    store.requestsAt = Date.now() - 20_000 // 20s 前:引擎口径会误判,请求口径不过期
    const { requestsStale } = useFreshness()
    vi.advanceTimersByTime(1000)
    expect(requestsStale.value).toBe(false)
    // 超过请求采集间隔阈值 → 停摆。
    store.requestsAt = Date.now() - 40_000
    vi.advanceTimersByTime(1000)
    expect(requestsStale.value).toBe(true)
    store.teardown()
  })

  it('时钟偏差校正:server_time 快 5s → sampled_at 换算本地域后再判定', async () => {
    const { useFreshness } = await import('@/composables/useFreshness')
    const store = await freshStore()
    const t = Date.now()
    lastEs().emit('hello', {
      demo_mode: false,
      engine_interval_ms: 1000,
      hardware_interval_ms: 2000,
      usage_revision: 1,
      server_time: t + 5000, // 服务端时钟快 5s
    })
    await vi.advanceTimersByTimeAsync(0)
    expect(store.serverTimeOffsetMs).toBe(5000)
    // 服务端时钟 500ms 前的采样 → 本地域 = ts − 5000(5.5s 前)→ 超阈值 5s → 过期。
    // 无校正时 elapsed 仅 1.5s 会漏判。
    const ts = t - 500
    lastEs().emit('throughput', { ts, decode_tok_s: 1, prefill_tok_s: null, sampled_at: ts })
    expect(store.lastLiveSampleAt).toBe(ts - 5000)
    const { liveStale } = useFreshness()
    vi.advanceTimersByTime(1000)
    expect(liveStale.value).toBe(true)
    store.teardown()
  })

  it('hello slots_interval_ms → store.slotsIntervalMs;requests sampled_at → requestsAt', async () => {
    const store = await freshStore()
    lastEs().emit('hello', {
      demo_mode: false,
      engine_interval_ms: 1000,
      hardware_interval_ms: 2000,
      slots_interval_ms: 2500,
      usage_revision: 1,
    })
    expect(store.slotsIntervalMs).toBe(2500)
    const t = Date.now()
    lastEs().emit('requests', { items: [], sampled_at: t })
    expect(store.requestsAt).toBe(t) // 无偏差(hello 未带 server_time)→ 原值
    store.teardown()
  })

  it('settings_changed 热同步三路采集间隔(无需重连 SSE)', async () => {
    const store = await freshStore()
    lastEs().emit('settings_changed', {
      settings: {
        demo_mode: false,
        engine: { type: 'basalt', base_url: 'http://x', api_key_set: false, api_key_masked: '' },
        collection: { engine_interval_ms: 3000, hardware_interval_ms: 4000, slots_interval_ms: 5000, request_retention_days: 30, history_retention_days: 90 },
        network: { lan_enabled: false, port: 9292, bind_address: '127.0.0.1', local_urls: [], lan_urls: [], interfaces: [] },
        appearance: { theme: 'system' },
        desktop: { close_to_tray: true, start_minimized: false },
        about: { name: 'TokenMonitor', version: '1.0.5', data_dir: '.' },
      },
    })
    await vi.advanceTimersByTimeAsync(0) // settings watch 冲刷
    expect(store.engineIntervalMs).toBe(3000)
    expect(store.hardwareIntervalMs).toBe(4000)
    expect(store.slotsIntervalMs).toBe(5000)
    store.teardown()
  })

  it('时区不同不影响新鲜度判定(判定只看 unix ms,server_today 渲染差异无关)', async () => {
    const { useFreshness } = await import('@/composables/useFreshness')
    const store = await freshStore()
    const t = Date.now()
    // 同一时刻在两个时区渲染成不同统计日(server_today 不同):跨天信号照常,
    // 但新鲜度判定只依赖 unix 毫秒——时区差异不得翻转任何一路的判定。
    lastEs().emit('hello', {
      demo_mode: false,
      engine_interval_ms: 1000,
      hardware_interval_ms: 2000,
      usage_revision: 1,
      server_time: t,
      server_today: '2026-12-31', // 与默认桩(12-30)不同 → 模拟另一时区渲染
    })
    await vi.advanceTimersByTimeAsync(0)
    expect(store.serverToday).toBe('2026-12-31')
    // 三路采样都在本地域 1s 内 → 全部新鲜;时区不同的 server_today 不干扰。
    store.requestsAt = t - 1000
    store.hardwareAt = t - 1000
    store.lastLiveSampleAt = t - 1000
    const { liveStale, hardwareStale, requestsStale } = useFreshness()
    vi.advanceTimersByTime(1000)
    expect(liveStale.value).toBe(false)
    expect(hardwareStale.value).toBe(false)
    expect(requestsStale.value).toBe(false)
    store.teardown()
  })
})

// ---------------------------------------------------------------------------
// throughput 事件实时链路(契约 v1.0.3 §2 P0 根因修复)+ 独立时间戳(§3)
// ---------------------------------------------------------------------------
describe('engine store(实时链路 §2 / 时间戳 §3)', () => {
  async function freshStore() {
    setActivePinia(createPinia())
    const { useEngineStore } = await import('@/stores/engine')
    const store = useEngineStore()
    store.init()
    await vi.advanceTimersByTimeAsync(0) // 冲刷 seed() 的微任务
    return store
  }

  function lastEs(): FakeEventSource {
    return FakeEventSource.instances[FakeEventSource.instances.length - 1]
  }

  it('P0:onThroughput 同 tick 写 live + lastLiveSampleAt + 环点(根因修复)', async () => {
    const store = await freshStore()
    const t0 = Date.now()
    lastEs().emit('throughput', {
      ts: t0,
      decode_tok_s: 120.5,
      prefill_tok_s: null,
      sampled_at: t0,
      live: { state: 'decoding', decode_tok_s: 120.5, prefill_tok_s: null, queued: 0, running: 1 },
    })
    await vi.advanceTimersByTimeAsync(0)
    // live 同步更新(旧实现从不同步 → KPI 停旧值)
    expect(store.live?.state).toBe('decoding')
    expect(store.live?.decode_tok_s).toBe(120.5)
    expect(store.live?.running).toBe(1)
    // 采样时间戳 = sampled_at
    expect(store.lastLiveSampleAt).toBe(t0)
    // 环点追加(曲线数据)
    const pts = store.throughput.filter((p) => p.ts === t0)
    expect(pts.length).toBe(1)
    expect(pts[0].decode_tok_s).toBe(120.5)
    store.teardown()
  })

  it('旧后端载荷(缺省 sampled_at/live)→ live 保持既有口径,lastLiveSampleAt 回退 ts', async () => {
    const store = await freshStore()
    // seed 的 overview live 为 completed(桩数据);旧吞吐事件不带 live/sampled_at。
    const before = store.live
    const t0 = Date.now()
    lastEs().emit('throughput', { ts: t0, decode_tok_s: 80, prefill_tok_s: null })
    await vi.advanceTimersByTimeAsync(0)
    expect(store.live).toBe(before) // 不伪装:保持 snapshot/REST 口径
    expect(store.lastLiveSampleAt).toBe(t0) // 回退环点 ts
    expect(store.throughput.some((p) => p.ts === t0 && p.decode_tok_s === 80)).toBe(true)
    store.teardown()
  })

  it('相同数值连续采样仍更新 lastLiveSampleAt(值不变≠过期);采样恢复立即解除过期', async () => {
    const store = await freshStore()
    const live = { state: 'decoding', decode_tok_s: 50, prefill_tok_s: null, queued: 0, running: 1 }
    let ts = Date.now()
    lastEs().emit('throughput', { ts, decode_tok_s: 50, prefill_tok_s: null, sampled_at: ts, live })
    expect(store.lastLiveSampleAt).toBe(ts)
    // 数值完全相同的后续采样:时间戳必须推进(新鲜度判定依赖它)。
    ts += 1000
    lastEs().emit('throughput', { ts, decode_tok_s: 50, prefill_tok_s: null, sampled_at: ts, live })
    expect(store.lastLiveSampleAt).toBe(ts)
    // 采样停摆 → 过期;恢复 → 立即解除(事件驱动,无额外轮询)。
    const { useFreshness } = await import('@/composables/useFreshness')
    const { liveStale } = useFreshness()
    vi.advanceTimersByTime(7000) // now=ts+7000;now-last=6000 > 阈值 5000
    expect(liveStale.value).toBe(true)
    lastEs().emit('throughput', { ts: ts + 8000, decode_tok_s: 50, prefill_tok_s: null, sampled_at: ts + 8000, live })
    expect(liveStale.value).toBe(false) // 恢复即解除(无需等判定 tick)
    store.teardown()
  })

  it('独立时间戳:engine/requests/system 事件各更各自;ping 注释行不派发', async () => {
    const store = await freshStore()
    const t0 = Date.now()
    lastEs().emit('engine', { online: true, name: 'Basalt', model: 'm', version: '1', max_context: null, uptime_s: 1, started_at: null, concurrency: null, kv: null, offline_since: null, last_error: null, lapilli_version: null, quant: null, kv_type: null, batch_slots: null, instance_since: null, commit: null, preempted: null })
    expect(store.engineStateAt).toBeGreaterThan(0)
    lastEs().emit('requests', { items: [] })
    expect(store.requestsAt).toBeGreaterThan(0)
    lastEs().emit('system', { gpus: [], cpu: { name: null, cores: null, threads: null, percent: null }, mem: { total_mb: null, used_mb: null, available_mb: null, percent: null }, collected_at: t0 })
    // hardwareAt = 事件 collected_at(采集器真实采样时间)
    expect(store.hardwareAt).toBe(t0)
    // 无关事件(settings_changed)不更新任何时间戳。SSE ping 为注释行(": ping"),
    // EventSource 不派发注释行 → 结构上不可能触碰时间戳(sse.ts 仅 bind 命名事件)。
    const snap = {
      engineStateAt: store.engineStateAt,
      lastLiveSampleAt: store.lastLiveSampleAt,
      requestsAt: store.requestsAt,
      hardwareAt: store.hardwareAt,
    }
    lastEs().emit('settings_changed', {
      settings: {
        demo_mode: false,
        engine: { type: 'basalt', base_url: 'http://x', api_key_set: false, api_key_masked: '' },
        collection: { engine_interval_ms: 1000, hardware_interval_ms: 2000, slots_interval_ms: 1000, request_retention_days: 30, history_retention_days: 90 },
        network: { lan_enabled: false, port: 9292, bind_address: '127.0.0.1', local_urls: [], lan_urls: [], interfaces: [] },
        appearance: { theme: 'system' },
        desktop: { close_to_tray: true, start_minimized: false },
        about: { name: 'TokenMonitor', version: '1.0.3', data_dir: '.' },
      },
    })
    expect(store.engineStateAt).toBe(snap.engineStateAt)
    expect(store.lastLiveSampleAt).toBe(snap.lastLiveSampleAt)
    expect(store.requestsAt).toBe(snap.requestsAt)
    expect(store.hardwareAt).toBe(snap.hardwareAt)
    store.teardown()
  })

  it('snapshot 补盖全部时间戳;teardown 复位为 0', async () => {
    const store = await freshStore()
    const t0 = Date.now()
    // 先清零:证明 snapshot(而非 seed)补盖了全部时间戳。
    store.engineStateAt = 0
    store.lastLiveSampleAt = 0
    store.requestsAt = 0
    store.hardwareAt = 0
    lastEs().emit('snapshot', {
      engine: { online: true, name: 'Basalt', model: 'm', version: '1', max_context: null, uptime_s: 1, started_at: null, concurrency: null, kv: null, offline_since: null, last_error: null, lapilli_version: null, quant: null, kv_type: null, batch_slots: null, instance_since: null, commit: null, preempted: null },
      requests: [],
      system: { gpus: [], cpu: { name: null, cores: null, threads: null, percent: null }, mem: { total_mb: null, used_mb: null, available_mb: null, percent: null }, collected_at: t0 },
      today: { total_tokens: 1, input_tokens: 1, output_tokens: 0, cached_tokens: 0, request_count: 1, avg_decode_tok_s: null },
      live: { state: 'completed', decode_tok_s: null, prefill_tok_s: null, queued: null },
      throughput: [],
    })
    await vi.advanceTimersByTimeAsync(0)
    expect(store.engineStateAt).toBeGreaterThan(0)
    expect(store.requestsAt).toBeGreaterThan(0)
    expect(store.hardwareAt).toBe(t0)
    expect(store.lastLiveSampleAt).toBeGreaterThan(0) // 无环点 → 回退到达时刻
    store.teardown()
    expect(store.engineStateAt).toBe(0)
    expect(store.lastLiveSampleAt).toBe(0)
    expect(store.requestsAt).toBe(0)
    expect(store.hardwareAt).toBe(0)
  })
})

// ---------------------------------------------------------------------------
// engine store 集成:hello 基线 / revision 缺口 / serverToday 跨天 / 60s 单定时器
// ---------------------------------------------------------------------------
describe('engine store(跨天 §4 / 缺口 §2 / 基线 §3)', () => {
  async function freshStore() {
    setActivePinia(createPinia())
    const { useEngineStore } = await import('@/stores/engine')
    const store = useEngineStore()
    store.init()
    await vi.advanceTimersByTimeAsync(0) // 冲刷 seed() 的微任务
    return store
  }

  function lastEs(): FakeEventSource {
    return FakeEventSource.instances[FakeEventSource.instances.length - 1]
  }

  it('hello:revision 基线 + serverToday 首次应用(dayEpoch=1)+ 采集间隔', async () => {
    const store = await freshStore()
    lastEs().emit('hello', {
      demo_mode: false,
      engine_interval_ms: 1500,
      hardware_interval_ms: 2500,
      usage_revision: 100,
      server_today: '2026-12-30',
    })
    await vi.advanceTimersByTimeAsync(0)
    expect(store.usageRevision).toBe(100)
    expect(store.serverToday).toBe('2026-12-30')
    expect(store.dayEpoch).toBe(1)
    expect(store.engineIntervalMs).toBe(1500)
    expect(store.hardwareIntervalMs).toBe(2500)
    store.teardown()
  })

  it('服务重启:hello 低 revision 重置基线,旧高 revision 不阻止新事件', async () => {
    const store = await freshStore()
    lastEs().emit('hello', { demo_mode: false, engine_interval_ms: 1000, hardware_interval_ms: 2000, usage_revision: 100, server_today: '2026-12-30' })
    lastEs().emit('usage_updated', { revision: 101, updated_at: 1, affected_dates: [], today: null, changed_buckets: [], request_history_changed: false })
    expect(store.usageRevision).toBe(101)
    // 服务重启 → 新实例 hello 计数归 1:基线随 hello 重置
    lastEs().emit('hello', { demo_mode: false, engine_interval_ms: 1000, hardware_interval_ms: 2000, usage_revision: 1, server_today: '2026-12-30' })
    expect(store.usageRevision).toBe(1)
    expect(store.lastUsageEvent).toBeNull()
    expect(store.usageGapPending).toBe(false)
    // 新实例事件不被旧基线阻止
    lastEs().emit('usage_updated', { revision: 2, updated_at: 2, affected_dates: [], today: null, changed_buckets: [], request_history_changed: false })
    expect(store.usageRevision).toBe(2)
    store.teardown()
  })

  it('revision 缺口:rev > 已应用+1 置位;连续 +1 不置位;重复/乱序忽略', async () => {
    const store = await freshStore()
    lastEs().emit('hello', { demo_mode: false, engine_interval_ms: 1000, hardware_interval_ms: 2000, usage_revision: 100, server_today: '2026-12-30' })
    // 连续 +1:只走增量
    lastEs().emit('usage_updated', { revision: 101, updated_at: 1, affected_dates: ['2026-12-30'], today: null, changed_buckets: [], request_history_changed: false })
    expect(store.usageGapPending).toBe(false)
    // 缺口:103 > 101+1 → 102 未观测(无 from_revision 的旧后端按 rev 判定)
    lastEs().emit('usage_updated', { revision: 103, updated_at: 2, affected_dates: ['2026-12-29'], today: null, changed_buckets: [], request_history_changed: false })
    expect(store.usageGapPending).toBe(true)
    expect(store.usageRevision).toBe(103)
    // 连续 +1 → 不再置位
    lastEs().emit('usage_updated', { revision: 104, updated_at: 3, affected_dates: [], today: null, changed_buckets: [], request_history_changed: false })
    expect(store.usageGapPending).toBe(false)
    // 重复帧(≤ 已应用)忽略,不置位
    lastEs().emit('usage_updated', { revision: 104, updated_at: 3, affected_dates: [], today: null, changed_buckets: [], request_history_changed: false })
    lastEs().emit('usage_updated', { revision: 99, updated_at: 0, affected_dates: [], today: null, changed_buckets: [], request_history_changed: false })
    expect(store.usageRevision).toBe(104)
    expect(store.usageGapPending).toBe(false)
    store.teardown()
  })

  it('from_revision 缺口判定:合并帧连续覆盖不校准;覆盖起点在缺口后才校准(契约 v1.0.2 §2)', async () => {
    const store = await freshStore()
    lastEs().emit('hello', { demo_mode: false, engine_interval_ms: 1000, hardware_interval_ms: 2000, usage_revision: 100, server_today: '2026-12-30' })
    // 基线 applied=100。合并帧 rev=104 但 from_revision=101:覆盖 [101..104]
    // 连续延展回了缺口之前(服务端合并槽 from=首帧、rev=最新)→ 仅增量,不校准。
    // (旧规则 rev > applied+1 会误判为缺口。)
    lastEs().emit('usage_updated', { revision: 104, from_revision: 101, updated_at: 1, affected_dates: ['2026-12-30'], today: null, changed_buckets: [], request_history_changed: false, aggregates_changed: true })
    expect(store.usageGapPending).toBe(false)
    expect(store.usageRevision).toBe(104)
    expect(store.lastUsageEvent?.aggregates_changed).toBe(true)
    // 真缺口:rev=107 且 from_revision=107——覆盖起点本身在已应用(104)之后,
    // 105/106 丢失且未被覆盖 → 置校准标志。
    lastEs().emit('usage_updated', { revision: 107, from_revision: 107, updated_at: 2, affected_dates: [], today: null, changed_buckets: [], request_history_changed: false, aggregates_changed: false })
    expect(store.usageGapPending).toBe(true)
    expect(store.usageRevision).toBe(107)
    // 缺口后恢复连续:rev=108 且 from_revision=101(覆盖含缺口段)→ 不再置位。
    lastEs().emit('usage_updated', { revision: 108, from_revision: 101, updated_at: 3, affected_dates: [], today: null, changed_buckets: [], request_history_changed: false, aggregates_changed: true })
    expect(store.usageGapPending).toBe(false)
    // 边界:from_revision == applied+1(覆盖恰从缺口后第一帧开始)→ 不算缺口。
    lastEs().emit('usage_updated', { revision: 110, from_revision: 109, updated_at: 4, affected_dates: [], today: null, changed_buckets: [], request_history_changed: false })
    expect(store.usageGapPending).toBe(false)
    // 边界:from_revision == applied+2(覆盖从缺口后第二帧开始,applied=110,
    // from=112 > 111)→ 真缺口。
    lastEs().emit('usage_updated', { revision: 112, from_revision: 112, updated_at: 5, affected_dates: [], today: null, changed_buckets: [], request_history_changed: false })
    expect(store.usageGapPending).toBe(true)
    store.teardown()
  })

  it('跨天:60s /health 单定时器发现新统计日 → dayEpoch+1;同值不增', async () => {
    const store = await freshStore()
    lastEs().emit('hello', { demo_mode: false, engine_interval_ms: 1000, hardware_interval_ms: 2000, usage_revision: 1, server_today: '2026-12-30' })
    await vi.advanceTimersByTimeAsync(0)
    expect(store.dayEpoch).toBe(1)
    // 同一统计日的 hello 不重复计数
    lastEs().emit('hello', { demo_mode: false, engine_interval_ms: 1000, hardware_interval_ms: 2000, usage_revision: 1, server_today: '2026-12-30' })
    expect(store.dayEpoch).toBe(1)
    // 60s 低频 /health:统计日推进(休眠跨天场景——引擎空闲也照样发现)
    healthToday = '2026-12-31'
    fetchCalls.length = 0
    await vi.advanceTimersByTimeAsync(60_000)
    expect(fetchCalls.some((u) => u.startsWith('/api/v1/health'))).toBe(true)
    expect(store.serverToday).toBe('2026-12-31')
    expect(store.dayEpoch).toBe(2)
    // 再一轮 /health 同值 → 不增
    await vi.advanceTimersByTimeAsync(60_000)
    expect(store.dayEpoch).toBe(2)
    store.teardown()
  })

  it('visibilitychange 回前台:立即 /health 校准(不等 60s)', async () => {
    const store = await freshStore()
    lastEs().emit('hello', { demo_mode: false, engine_interval_ms: 1000, hardware_interval_ms: 2000, usage_revision: 1, server_today: '2026-12-30' })
    await vi.advanceTimersByTimeAsync(0)
    healthToday = '2026-12-31'
    fetchCalls.length = 0
    for (const fn of docListeners) fn() // 派发 visibilitychange
    await vi.advanceTimersByTimeAsync(0)
    expect(fetchCalls.some((u) => u.startsWith('/api/v1/health'))).toBe(true)
    expect(store.serverToday).toBe('2026-12-31')
    expect(store.dayEpoch).toBe(2)
    store.teardown()
  })

  it('跨天后 store 重取 overview(轻量刷新)', async () => {
    const store = await freshStore()
    lastEs().emit('hello', { demo_mode: false, engine_interval_ms: 1000, hardware_interval_ms: 2000, usage_revision: 1, server_today: '2026-12-30' })
    await vi.advanceTimersByTimeAsync(0)
    fetchCalls.length = 0
    healthToday = '2026-12-31'
    await vi.advanceTimersByTimeAsync(60_000) // /health 发现跨天 → dayEpoch+1 → watch 重取 overview
    await vi.advanceTimersByTimeAsync(0)
    expect(fetchCalls.some((u) => u.startsWith('/api/v1/overview'))).toBe(true)
    store.teardown()
  })

  it('teardown:释放定时器与监听;唯一 EventSource 关闭', async () => {
    const listenersBefore = docListeners.size // useNowTick 的监听可能已注册(模块单例)
    const store = await freshStore()
    const es = lastEs()
    expect(FakeEventSource.instances.length).toBe(1) // 禁止重复建连
    store.teardown()
    expect(es.closed).toBe(true)
    expect(docListeners.size).toBe(listenersBefore) // engine store 的监听已移除
    // 定时器释放后推进不再有 /health 请求
    fetchCalls.length = 0
    healthToday = '2027-01-01'
    await vi.advanceTimersByTimeAsync(120_000)
    expect(fetchCalls.some((u) => u.startsWith('/api/v1/health'))).toBe(false)
    expect(store.serverToday).toBeNull() // teardown 复位
  })
})
