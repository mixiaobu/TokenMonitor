// 引擎 store — 应用级单例 SSE 连接 + 实时状态持有(design-system §6 / 架构 §5)。
// 全应用只有这一条 SSE 连接;视图组件订阅本 store,不得自行 connectStream。
// 规则(契约 §2):收到 snapshot 只对齐「当前状态」,不清空本地吞吐历史累计。
// Phase 2(契约 §5):数据源切换(demo_mode 变化)时重置吞吐环与请求列表,
// 避免演示数据混入真实曲线;SSE 单例/重连/快照恢复逻辑不变。
import { computed, markRaw, ref } from 'vue'
import { defineStore } from 'pinia'
import {
  ApiError,
  getEngineRequests,
  getOverview,
  getSystem,
  getThroughput,
} from '@/api/client'
import { connectStream, type StreamConnection } from '@/api/sse'
import type {
  Settings,
  EngineStatus,
  LiveState,
  RequestInfo,
  SystemStatus,
  TodayStats,
  ThroughputPoint,
  UsageCompleteness,
  UsageGap,
} from '@/api/types'
import { useSettingsStore } from './settings'

/** 吞吐环形缓冲容量:1h × ~1 点/秒。 */
const THROUGHPUT_MAX = 3600
const THROUGHPUT_WINDOW_MS = 3600_000

export const useEngineStore = defineStore('engine', () => {
  // ---------------------------------------------------------------- state
  const engine = ref<EngineStatus | null>(null)
  const requests = ref<RequestInfo[]>([])
  const system = ref<SystemStatus | null>(null)
  const today = ref<TodayStats | null>(null)
  const live = ref<LiveState | null>(null)
  // Phase 3.5 §九:今日用量统计元信息(REST /overview 独有;SSE snapshot 无此三字段,
  //  只在 seed()/resetForDataSourceSwitch() 的 REST 结果到达时写入,后端未上线→保持 null/[])。
  /** 用量统计开始时间(unix ms;0/null→暂无记录)。 */
  const usageStartedAt = ref<number | null>(null)
  /** 今日用量完整性(complete|partial|empty|unknown|estimated_time;旧后端→null)。 */
  const usageCompleteness = ref<UsageCompleteness | null>(null)
  /** 今日缺口列表(gapKindText 展示用;旧后端→[])。 */
  const todayGaps = ref<UsageGap[]>([])
  /** 近 1h 吞吐(旧→新,≤3600 点;断线时段不补点,图表画缺口)。 */
  const throughput = ref<ThroughputPoint[]>([])
  /**
   * 数据源标志(原始值:overview/hello 写入)。对外暴露的 demoMode 是
   * computed:settings store 加载完成后以 GET /settings 的 demo_mode 为权威
   * (规避 SSE hello 帧历史硬编码 demo_mode:true 的污染);未加载时回退原始值。
   */
  const demoModeRaw = ref(false)
  const settingsStore = useSettingsStore()
  const demoMode = computed<boolean>(() =>
    settingsStore.settings ? settingsStore.settings.demo_mode : demoModeRaw.value,
  )
  /** SSE 传输层连接状态(onopen/onclose 驱动)。 */
  const streamConnected = ref(false)
  /** 已收到 hello/snapshot(SSE 通道确认有效)。 */
  const streamReady = ref(false)
  /** 首屏加载状态(供页面 error 态 + 重试)。 */
  const status = ref<'loading' | 'ready' | 'error'>('loading')
  const errorMessage = ref<string | null>(null)

  // ------------------------------------------------------------ internals
  let stream: StreamConnection | null = null
  let initialized = false
  let visibilityBound = false

  function onVisibilityChange() {
    // 回前台若断线立即重连(不等退避计时)
    if (!document.hidden && stream && !stream.connected) {
      stream.reconnectNow()
    }
  }

  function bindVisibility() {
    if (visibilityBound) return
    visibilityBound = true
    document.addEventListener('visibilitychange', onVisibilityChange)
  }

  // 吞吐点为只读快照(仅按 ts 排序/过滤消费,无逐点响应式需求):
  // markRaw 避免 ≤3600 个对象被深度响应式代理,降低每秒 push 的代理开销;
  // 数组本身的变更(push/splice/重赋值)仍正常触发 computed 重算。
  function appendThroughput(raw: ThroughputPoint) {
    const p = markRaw(raw)
    const arr = throughput.value
    const last = arr[arr.length - 1]
    if (last && last.ts === p.ts) {
      arr[arr.length - 1] = p
    } else if (!last || p.ts > last.ts) {
      arr.push(p)
    } else {
      // 乱序到达(罕见):按 ts 序插入
      let i = arr.length - 1
      while (i >= 0 && arr[i].ts > p.ts) i -= 1
      arr.splice(i + 1, 0, p)
    }
    trimThroughput()
  }

  function trimThroughput() {
    const arr = throughput.value
    if (arr.length === 0) return
    const cutoff = arr[arr.length - 1].ts - THROUGHPUT_WINDOW_MS
    const firstKept = arr.findIndex((p) => p.ts >= cutoff)
    if (firstKept > 0) arr.splice(0, firstKept)
    if (arr.length > THROUGHPUT_MAX) arr.splice(0, arr.length - THROUGHPUT_MAX)
  }

  /** snapshot/首屏 throughput 合并:按 ts 去重,保留本地累计(不清空历史)。 */
  function mergeThroughput(points: ThroughputPoint[]) {
    if (points.length === 0) return
    const byTs = new Map<number, ThroughputPoint>()
    for (const p of throughput.value) byTs.set(p.ts, p)
    for (const p of points) byTs.set(p.ts, markRaw(p))
    const merged = [...byTs.values()].sort((a, b) => a.ts - b.ts)
    throughput.value = merged
    trimThroughput()
  }

  /**
   * 数据源切换(demo_mode 变化)后的重置(契约 §5):吞吐环与请求列表立即清空
   * (旧数据源数据不得混入新曲线),再以 REST 重拉当前状态对齐新数据源。
   * SSE 连接不重建(单例/重连/快照恢复逻辑不变);新客户端趋势缓存由服务端
   * ThroughputWindow 提供(mergeThroughput 语义不变)。
   */
  async function resetForDataSourceSwitch() {
    throughput.value = []
    requests.value = []
    const results = await Promise.allSettled([
      getOverview(),
      getSystem(),
      getEngineRequests(),
      getThroughput('1h'),
    ])
    const [ov, sys, reqs, tp] = results
    if (ov.status === 'fulfilled') {
      demoModeRaw.value = ov.value.demo_mode
      engine.value = ov.value.engine
      today.value = ov.value.today
      live.value = ov.value.live
      usageStartedAt.value = ov.value.usage_started_at ?? null
      usageCompleteness.value = ov.value.usage_completeness ?? null
      todayGaps.value = ov.value.today_gaps ?? []
    }
    if (sys.status === 'fulfilled') system.value = sys.value.system
    if (reqs.status === 'fulfilled') requests.value = reqs.value.items
    if (tp.status === 'fulfilled') mergeThroughput(tp.value.points)
  }

  /** 首屏 REST 拉取:SSE 未确认前写入对应字段,避免旧数据覆盖新事件。 */
  async function seed() {
    status.value = 'loading'
    errorMessage.value = null
    const results = await Promise.allSettled([
      getOverview(),
      getSystem(),
      getEngineRequests(),
      getThroughput('1h'),
    ])
    if (!streamReady.value) {
      const [ov, sys, reqs] = results
      if (ov.status === 'fulfilled') {
        demoModeRaw.value = ov.value.demo_mode
        if (!engine.value) engine.value = ov.value.engine
        if (!today.value) today.value = ov.value.today
        if (!live.value) live.value = ov.value.live
      }
      if (sys.status === 'fulfilled' && !system.value) system.value = sys.value.system
      if (reqs.status === 'fulfilled' && requests.value.length === 0) {
        requests.value = reqs.value.items
      }
    }
    // Phase 3.5 §九:REST-only 字段(SSE snapshot 不含)——REST 成功即写入,不受 streamReady 守卫。
    const ovRes = results[0]
    if (ovRes.status === 'fulfilled') {
      usageStartedAt.value = ovRes.value.usage_started_at ?? null
      usageCompleteness.value = ovRes.value.usage_completeness ?? null
      todayGaps.value = ovRes.value.today_gaps ?? []
    }

    const tp = results[3]
    if (tp.status === 'fulfilled') mergeThroughput(tp.value.points)

    const rejected = results.filter((r) => r.status === 'rejected')
    if (rejected.length > 0 && !streamReady.value) {
      const first = rejected[0] as PromiseRejectedResult
      errorMessage.value =
        first.reason instanceof ApiError ? first.reason.message : '网络请求失败,请检查连接'
      status.value = 'error'
    } else {
      status.value = 'ready'
    }
  }

  // -------------------------------------------------------------- actions
  /** 幂等:建立应用级 SSE 连接 + 首屏拉取。App.vue onMounted 与各页面均可安全调用。 */
  function init() {
    if (initialized) return
    initialized = true
    bindVisibility()
    stream = connectStream({
      onOpen() {
        streamConnected.value = true
      },
      onClose() {
        streamConnected.value = false
      },
      onHello(d) {
        streamReady.value = true
        demoModeRaw.value = d.demo_mode
        if (status.value === 'loading') status.value = 'ready'
      },
      onSnapshot(d) {
        streamReady.value = true
        // 只对齐「当前状态」,不清空本地吞吐/硬件历史累计(契约 §2)
        engine.value = d.engine
        requests.value = d.requests
        system.value = d.system
        today.value = d.today
        live.value = d.live
        mergeThroughput(d.throughput)
        if (status.value === 'loading') status.value = 'ready'
      },
      onEngine(d) {
        engine.value = d
        streamReady.value = true
      },
      onRequests(d) {
        requests.value = d.items
      },
      onThroughput(p) {
        appendThroughput(p)
      },
      onSystem(d) {
        system.value = d
      },
      onSettingsChanged(d: { settings: Settings }) {
        const prevDemo = demoMode.value // 应用前的有效值
        const nextDemo = d.settings.demo_mode
        useSettingsStore().applyFromServer(d.settings)
        // 数据源切换:重置吞吐环与请求列表,避免演示数据混入真实曲线(契约 §5)
        if (nextDemo !== prevDemo) void resetForDataSourceSwitch()
      },
    })
    void seed()
  }

  /** 重新执行首屏拉取(SSE 连接不重建)。 */
  function retry() {
    void seed()
  }

  /** 断开 SSE + 清理监听并复位(应用卸载/HMR;正常生命周期由 App.vue 管理)。 */
  function teardown() {
    stream?.close()
    stream = null
    if (visibilityBound) {
      document.removeEventListener('visibilitychange', onVisibilityChange)
      visibilityBound = false
    }
    initialized = false
    streamConnected.value = false
    streamReady.value = false
    status.value = 'loading'
    errorMessage.value = null
    engine.value = null
    requests.value = []
    system.value = null
    today.value = null
    live.value = null
    throughput.value = []
  }

  return {
    engine,
    requests,
    system,
    today,
    live,
    usageStartedAt,
    usageCompleteness,
    todayGaps,
    throughput,
    demoMode,
    streamConnected,
    streamReady,
    status,
    errorMessage,
    init,
    retry,
    teardown,
  }
})
