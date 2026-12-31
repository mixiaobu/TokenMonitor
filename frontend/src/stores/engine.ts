// 引擎 store — 应用级单例 SSE 连接 + 实时状态持有。
// 全应用只有这一条 SSE 连接;视图组件订阅本 store,不得自行 connectStream。
// snapshot 只对齐「当前状态」,不清空本地吞吐历史累计。
// usage_updated 事件按 revision 守卫应用(乱序/重复/服务重启后旧帧一律丢弃),
// REST 响应到达时若期间已收到更新的事件,统计字段不得覆盖事件数据(契约 v1.0.1 §2)。
import { markRaw, ref, watch } from 'vue'
import { defineStore } from 'pinia'
import {
  ApiError,
  getEngineRequests,
  getHealth,
  getOverview,
  getSystem,
  getThroughput,
} from '@/api/client'
import { connectStream, type StreamConnection } from '@/api/sse'
import { isDateStr } from '@/utils/daybound'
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
  UsageUpdatedEvent,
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
  // 今日用量统计元信息(REST /overview 独有;SSE snapshot 无此三字段,
  //  只在首屏/跨天 REST 结果到达时写入,后端未上线→保持 null/[])。
  /** 用量统计开始时间(unix ms;0/null→暂无记录)。 */
  const usageStartedAt = ref<number | null>(null)
  /** 今日用量完整性(complete|partial|empty|unknown|estimated_time;旧后端→null)。 */
  const usageCompleteness = ref<UsageCompleteness | null>(null)
  /** 今日缺口列表(gapKindText 展示用;旧后端→[])。 */
  const todayGaps = ref<UsageGap[]>([])
  // ---- 用量事件流(契约 v1.0.1 §2)----
  /** 已应用的最大 usage_updated revision;hello 的 usage_revision 作为基线
   *  (服务重启计数归 1 时基线随 hello 重置,避免旧高 revision 阻止新实例事件)。 */
  const usageRevision = ref(0)
  /** 最近一次应用的事件(未收到→null;用量页据此做增量刷新)。 */
  const lastUsageEvent = ref<UsageUpdatedEvent | null>(null)
  /** 最近一次事件的应用时刻(unix ms;未收到→0)。 */
  const usageUpdatedAt = ref(0)
  /** 近 1h 吞吐(旧→新,≤3600 点;断线时段不补点,图表画缺口)。 */
  const throughput = ref<ThroughputPoint[]>([])
  // ---- 统计日与跨天(契约 v1.0.2 §4)----
  /** 统计日权威(server_today,主机本地时区 YYYY-MM-DD);未收到 → null(回退客户端本地日期)。 */
  const serverToday = ref<string | null>(null)
  /** 跨天计数:serverToday 变化 +1(页面据此滑动重算预设范围;自定义范围不变)。 */
  const dayEpoch = ref(0)
  // ---- 采集间隔与新鲜度(契约 v1.0.2 §7;hello 下发,兜底默认)----
  /** 引擎采集间隔(ms;hello 的 engine_interval_ms,兜底 1000)。 */
  const engineIntervalMs = ref(1000)
  /** 硬件采集间隔(ms;hello 的 hardware_interval_ms,兜底 2000)。 */
  const hardwareIntervalMs = ref(2000)
  /** 最近一次引擎数据到达时刻(Unix ms;engine/snapshot 事件驱动;0 → 从未)。 */
  const lastEngineEventAt = ref(0)
  // ---- revision 缺口(契约 v1.0.2 §2)----
  /** 最近一个事件是否带真缺口(rev > 已应用+1 且 from_revision > 已应用+1,
   *  即覆盖起点本身在缺口之后):用量页据此触发完整校准。合并帧连续覆盖
   *  (from_revision <= 已应用+1)不算缺口。与 lastUsageEvent 同帧写入,
   *  消费方随 usageRevision watch 一并读取。 */
  const usageGapPending = ref(false)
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
  /** 跨天低频校准定时器(全应用唯一;init 建立、teardown 释放)。 */
  let dayBoundTimer: number | undefined
  const DAY_BOUND_POLL_MS = 60_000

  /** 应用 server_today:合法且变化 → 更新并 dayEpoch+1(跨天信号唯一入口)。 */
  function applyServerToday(value: string | null | undefined): void {
    if (!isDateStr(value)) return
    if (value === serverToday.value) return
    serverToday.value = value
    dayEpoch.value += 1
  }

  /** 低频 /health 校准(引擎空闲/离线/SSE 断开时同样跨天:不依赖引擎与事件流)。 */
  async function refreshServerToday(): Promise<void> {
    try {
      const res = await getHealth()
      applyServerToday(res.server_today)
    } catch {
      // 校准失败不翻转:等下一轮 / 下次 hello / 下次回前台
    }
  }

  /**
   * 跨天后的轻量刷新:重取 overview(today/engine 口径按新统计日)。
   * 与 seed 同样的事件守卫:响应到达前若已有更新的 usage_updated,统计字段不覆盖。
   */
  async function refreshForDayChange(): Promise<void> {
    const revisionAtIssue = usageRevision.value
    try {
      const ov = await getOverview()
      if (usageRevision.value > revisionAtIssue) return
      engine.value = ov.engine
      today.value = ov.today
      live.value = ov.live
      usageStartedAt.value = ov.usage_started_at ?? null
      usageCompleteness.value = ov.usage_completeness ?? null
      todayGaps.value = ov.today_gaps ?? []
    } catch {
      // 失败不翻转:页面侧 dayEpoch watch 仍会滑动重算范围并全量刷新
    }
  }

  // dayEpoch 变化(首次为 0 不计):store 重取 overview(今日/引擎轻量刷新)。
  watch(dayEpoch, (v) => {
    if (v > 0) void refreshForDayChange()
  })

  function onVisibilityChange() {
    if (document.hidden) return
    // 回前台若断线立即重连(不等退避计时)
    if (stream && !stream.connected) stream.reconnectNow()
    // 回前台立即跨天校准(休眠期间可能已跨天;不等 60s 兜底)
    void refreshServerToday()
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

  /** 首屏 REST 拉取:SSE 未确认且请求期间无更新事件到达时写入,避免旧数据覆盖新事件。 */
  async function seed() {
    status.value = 'loading'
    errorMessage.value = null
    // 请求发出时刻的 revision:响应到达前若已收到 usage_updated,响应即过期,
    // 统计类字段(today/engine/live/完整性等)不得覆盖更新的事件数据;
    // throughput 按 ts 去重合并,幂等,不受影响。
    const revisionAtIssue = usageRevision.value
    const results = await Promise.allSettled([
      getOverview(),
      getSystem(),
      getEngineRequests(),
      getThroughput('1h'),
    ])
    const staleByEvents = usageRevision.value > revisionAtIssue
    if (!streamReady.value && !staleByEvents) {
      const [ov, sys, reqs] = results
      if (ov.status === 'fulfilled') {
        if (!engine.value) engine.value = ov.value.engine
        if (!today.value) today.value = ov.value.today
        if (!live.value) live.value = ov.value.live
      }
      if (sys.status === 'fulfilled' && !system.value) system.value = sys.value.system
      if (reqs.status === 'fulfilled' && requests.value.length === 0) {
        requests.value = reqs.value.items
      }
    }
    // REST-only 字段(SSE snapshot 不含)——同样受事件守卫:事件更新时不覆盖。
    const ovRes = results[0]
    if (ovRes.status === 'fulfilled' && !staleByEvents) {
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
    if (dayBoundTimer === undefined) {
      dayBoundTimer = window.setInterval(() => {
        if (!document.hidden) void refreshServerToday()
      }, DAY_BOUND_POLL_MS)
    }
    stream = connectStream({
      onOpen() {
        streamConnected.value = true
      },
      onClose() {
        streamConnected.value = false
      },
      onHello(d) {
        streamReady.value = true
        // revision 基线:服务重启计数归 1 时基线随 hello 重置,
        // 否则旧进程的高 revision 会永久阻止新实例的事件。
        usageRevision.value = d.usage_revision ?? 0
        lastUsageEvent.value = null
        usageGapPending.value = false
        // 跨天基线(契约 §4):hello 携带 server_today;采集间隔同步(hello 唯一来源)。
        applyServerToday(d.server_today)
        if (Number.isFinite(d.engine_interval_ms) && d.engine_interval_ms > 0) {
          engineIntervalMs.value = d.engine_interval_ms
        }
        if (Number.isFinite(d.hardware_interval_ms) && d.hardware_interval_ms > 0) {
          hardwareIntervalMs.value = d.hardware_interval_ms
        }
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
        lastEngineEventAt.value = Date.now()
        if (status.value === 'loading') status.value = 'ready'
      },
      onEngine(d) {
        engine.value = d
        lastEngineEventAt.value = Date.now()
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
        useSettingsStore().applyFromServer(d.settings)
      },
      onUsageUpdated(d) {
        // 仅当 revision 大于已应用最大值才应用(乱序/重复/重启后旧帧丢弃)。
        if (d.revision <= usageRevision.value) return
        // 缺口检测(契约 v1.0.2 §2):rev > 已应用+1 说明中间帧未观测
        // (慢客户端丢帧/服务端异常)。from_revision 是本帧实际覆盖的最小
        // revision,据此区分两种情形:
        //   - from_revision <= 已应用+1:本帧覆盖延展回了缺口之前
        //     (服务端合并槽连续覆盖,from=首帧、rev=最新)→ 仅增量;
        //   - from_revision > 已应用+1:覆盖起点本身在缺口之后 → 真缺口,
        //     置校准标志(缺口不靠 min/max 伪装连续)。
        // 旧后端不发 from_revision → 按 revision 处理(单事件语义,
        // 与旧版 rev > applied+1 判定一致)。
        const fromRevision = d.from_revision ?? d.revision
        usageGapPending.value =
          d.revision > usageRevision.value + 1 && fromRevision > usageRevision.value + 1
        usageRevision.value = d.revision
        lastUsageEvent.value = d
        usageUpdatedAt.value = d.updated_at || Date.now()
        if (d.today) {
          // 事件 today 优先;其 avg_decode_tok_s 可能缺省(Go 可空字段省略序列化),
          // 回退本地既有值,避免覆盖后变 undefined。
          today.value = {
            ...d.today,
            avg_decode_tok_s: d.today.avg_decode_tok_s ?? today.value?.avg_decode_tok_s ?? null,
          }
        }
        if (d.completeness) usageCompleteness.value = d.completeness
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
    if (dayBoundTimer !== undefined) {
      window.clearInterval(dayBoundTimer)
      dayBoundTimer = undefined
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
    usageRevision.value = 0
    lastUsageEvent.value = null
    usageUpdatedAt.value = 0
    usageGapPending.value = false
    serverToday.value = null
    dayEpoch.value = 0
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
    usageRevision,
    lastUsageEvent,
    usageUpdatedAt,
    usageGapPending,
    serverToday,
    dayEpoch,
    engineIntervalMs,
    hardwareIntervalMs,
    lastEngineEventAt,
    throughput,
    streamConnected,
    streamReady,
    status,
    errorMessage,
    init,
    retry,
    teardown,
  }
})
