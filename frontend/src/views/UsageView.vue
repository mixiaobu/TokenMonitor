<script setup lang="ts">
// 用量页:日期范围筛选 → 汇总卡 → 今日小时趋势 → Token 趋势 → 明细(每日统计/请求记录)
// → 引擎累计 vs 监控记录口径面板。数据全部来自契约 usage 端点,前端只渲染不重算。
// 实时刷新(契约 v1.0.2 §2/§3):SSE usage_updated 事件驱动,七类更新——
// 强制类(②清理失效 ③漏帧校准 ④SSE重连 ⑤服务端重启 ⑥自然日切换 ⑦回前台校准):
//   无论第几页/何种排序,重取当前查询条件的有效数据(保留日期筛选/排序/分页);
//   触发前取消待合并增量窗口(校准与增量去重),校准期间到达的事件缓冲,
//   校准完成后缓冲非空 → 一次增量 flush(禁止「立即全量 + 延迟重复增量」)。
// 增量类(①普通增量):合并窗口(带最大等待 + 三态失效缓冲 + 聚合标志),
//   明细表仅「第一页 + 默认最新排序」时自动刷新,阅读历史时视口稳定。
// 聚合门控(契约 §2):aggregates_changed=false 且非全量失效 → 不刷 summary/trend/
//   hourly/daily(仅清理请求记录不清空每日汇总);true 或全量失效 → 按日期交集刷;
//   request_history_changed → 明细刷新(独立于聚合标志);completeness 变化 → status。
// 在途:每资源同时一个请求,在途中再触发 → 置脏,完成后用最新状态补发(不重叠、不饿死);
//   卸载 dispose + seq 守卫:dispose 后在途响应不再写 ref(契约 §4)。
// 跨天(§4):dayEpoch 变化 → 预设范围按新 serverToday 滑动重算(自定义不变)+ 强制校准。
// usage/hourly 与 usage/status 端点未上线(404)→ 占位文案,不白屏不报错。
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import PageHeader from '@/components/ui/PageHeader.vue'
import Panel from '@/components/ui/Panel.vue'
import SegmentedControl from '@/components/ui/SegmentedControl.vue'
import { useMobile } from '@/composables/useMobile'
import {
  ApiError,
  getUsageHourly,
  getUsageStatus,
  getUsageSummary,
  getUsageTrend,
  normalizeHourly,
} from '@/api/client'
import { useEngineStore } from '@/stores/engine'
import type {
  HourlyBucket,
  TrendPoint,
  UsageCompleteness,
  UsageQuery,
  UsageStatusResponse,
  UsageSummary,
  UsageUpdatedEvent,
} from '@/api/types'
import UsageRangeControl from './usage/UsageRangeControl.vue'
import UsageSummaryBar from './usage/UsageSummaryBar.vue'
import UsageTrendChart from './usage/UsageTrendChart.vue'
import UsageHourlyChart from './usage/UsageHourlyChart.vue'
import UsageDailyTable from './usage/UsageDailyTable.vue'
import UsageRequestsTable from './usage/UsageRequestsTable.vue'
import UsageEnginePanel from './usage/UsageEnginePanel.vue'
import { presetRangeFor } from '@/utils/daybound'
import { todayStr, type RangeKey } from './usage/format'
import {
  createDedupRunner,
  createInvalidationBuffer,
  createMergeScheduler,
  intersectsQueryRange,
  classifyBaselineReset,
  classifyUsageEvent,
  planAggregationRefresh,
} from './usage/refreshMerge'

const isMobile = useMobile()

const engineStore = useEngineStore()

/** 卸载标志(契约 §4):dispose 后所有在途响应一律不写 ref(seq 守卫之外的第二道闸)。 */
let viewDisposed = false

const rangeKey = ref<RangeKey>('today')
const query = ref<UsageQuery>({ range: 'today' })

// ---------------------------------------------------------------------------
// 摘要 + 趋势(随范围查询变化)
// 每资源一个在途去重 runner:在途中再触发 → 置脏,完成后用最新状态补发一次
// (不取消慢请求、不重叠并发、不饿死;seq 守卫防过期响应覆盖新状态)。
// ---------------------------------------------------------------------------
const summary = ref<UsageSummary | null>(null)
const summaryLoading = ref(false)
const summaryError = ref<string | null>(null)

const trendPoints = ref<TrendPoint[]>([])
const trendGranularity = ref('')
const trendLoading = ref(false)
const trendError = ref<string | null>(null)

let summarySeq = 0
async function loadSummary(): Promise<void> {
  const my = ++summarySeq
  summaryLoading.value = true
  summaryError.value = null
  try {
    const res = await getUsageSummary(query.value)
    if (my !== summarySeq || viewDisposed) return
    summary.value = res.summary
  } catch (e) {
    if (my !== summarySeq || viewDisposed) return
    summary.value = null
    summaryError.value = e instanceof ApiError ? e.message : '网络请求失败,请稍后重试'
  } finally {
    if (my === summarySeq && !viewDisposed) summaryLoading.value = false
  }
}

let trendSeq = 0
async function loadTrend(): Promise<void> {
  const my = ++trendSeq
  trendLoading.value = true
  trendError.value = null
  try {
    // 粒度不传:由后端按范围自动决定(契约 usage/trend);前端按返回 granularity 渲染。
    const res = await getUsageTrend(query.value)
    if (my !== trendSeq || viewDisposed) return
    trendPoints.value = res.points
    trendGranularity.value = res.granularity
  } catch (e) {
    if (my !== trendSeq || viewDisposed) return
    trendPoints.value = []
    trendGranularity.value = ''
    trendError.value = e instanceof ApiError ? e.message : '网络请求失败,请稍后重试'
  } finally {
    if (my === trendSeq && !viewDisposed) trendLoading.value = false
  }
}

const summaryRunner = createDedupRunner(loadSummary)
const trendRunner = createDedupRunner(loadTrend)

function triggerSummary(): void {
  void summaryRunner.trigger()
}
function triggerTrend(): void {
  void trendRunner.trigger()
}

function reloadAll(): void {
  triggerSummary()
  triggerTrend()
}

watch(query, reloadAll)

// ---------------------------------------------------------------------------
// 今日小时趋势(冻结文档 §6.2:GET /api/v1/usage/hourly?date=YYYY-MM-DD)
// 端点未上线(404)→ unavailable 占位;空数据 → 组件内「暂无数据」空态。
// date 用统计日权威 serverToday(缺失回退客户端本地日期):跨天后自动切到新的一天。
// ---------------------------------------------------------------------------
const hourlyBuckets = ref<HourlyBucket[]>([])
const hourlyLoading = ref(false)
const hourlyUnavailable = ref(false)
const hourlyUnavailableText = ref<string | undefined>(undefined)

let hourlySeq = 0
async function loadHourly(): Promise<void> {
  const my = ++hourlySeq
  hourlyLoading.value = true
  try {
    const res = await getUsageHourly(statsToday.value)
    if (my !== hourlySeq || viewDisposed) return
    hourlyBuckets.value = normalizeHourly(res)
    hourlyUnavailable.value = false
    hourlyUnavailableText.value = undefined
  } catch (e) {
    if (my !== hourlySeq || viewDisposed) return
    hourlyBuckets.value = []
    hourlyUnavailable.value = true
    // 404=端点未上线(用组件默认占位文案);其他错误→带信息的占位(事件/校准刷新自动恢复)。
    hourlyUnavailableText.value =
      e instanceof ApiError && e.status === 404
        ? undefined
        : `小时趋势加载失败:${e instanceof ApiError ? e.message : '网络请求失败'}`
  } finally {
    if (my === hourlySeq && !viewDisposed) hourlyLoading.value = false
  }
}

const hourlyRunner = createDedupRunner(loadHourly)
function triggerHourly(): void {
  void hourlyRunner.trigger()
}

// ---------------------------------------------------------------------------
// 引擎累计 vs 监控记录(usage/status;404 容错)+ 每日表 gap 明细数据源
// ---------------------------------------------------------------------------
const usageStatus = ref<UsageStatusResponse | null>(null)
const statusLoading = ref(false)
const statusUnavailable = ref(false)
const statusUnavailableText = ref<string | undefined>(undefined)
/** 当前 status 响应反映的今日完整性(事件 completeness 与之不同才重取 status,契约 §6)。 */
let statusCompleteness: UsageCompleteness | undefined = undefined

let statusSeq = 0
async function loadStatus(): Promise<void> {
  const my = ++statusSeq
  statusLoading.value = true
  try {
    const res = await getUsageStatus()
    if (my !== statusSeq || viewDisposed) return
    usageStatus.value = res
    statusCompleteness = res.completeness
    statusUnavailable.value = false
    statusUnavailableText.value = undefined
  } catch (e) {
    if (my !== statusSeq || viewDisposed) return
    usageStatus.value = null
    statusUnavailable.value = true
    statusUnavailableText.value =
      e instanceof ApiError && e.status === 404
        ? undefined
        : `口径面板加载失败:${e instanceof ApiError ? e.message : '网络请求失败'}`
  } finally {
    if (my === statusSeq && !viewDisposed) statusLoading.value = false
  }
}

const statusRunner = createDedupRunner(loadStatus)
function triggerStatus(): void {
  void statusRunner.trigger()
}

// ---------------------------------------------------------------------------
// 事件驱动刷新(契约 v1.0.2 §2/§3):七类更新 → 增量/强制两条路径。
//
// ①普通增量:合并窗口(带最大等待:首事件定截止,后续事件只合并内容不推迟)+
//   三态失效缓冲(全量粘滞/日期并集/historyChanged 取或)+ 聚合标志门控(契约 §2)。
//   与查询范围有交集才重取聚合,避免看历史日期时被无关事件打断。
// ②清理失效:明细无条件强制(含钳页,已删记录不残留);聚合/状态仍经缓冲+
//   planAggregationRefresh 门控(裁定②:requests-only 清理 aggregates_changed=false
//   → 0 聚合重取,「仅清理请求记录不清空每日汇总」的 HTTP 节省同样成立)。
// ③-⑦强制类(漏帧校准/SSE重连/服务端重启/跨天/回前台):forcedRefresh ——
//   取消待合并增量窗口(校准与增量去重,契约 §3),重取当前查询条件的全部资源
//   (保留日期筛选/排序/分页,聚合不做门控——真校准聚合大概率已变);明细表收
//   强制信号(无论页码/排序重取,内部钳页);校准期间到达的事件只缓冲不另开窗口,
//   校准完成(全部在途+脏补发结束)后缓冲非空 → 一次增量 flush。
//
// 在途去重 runner + seq 守卫 + viewDisposed:不重叠、不饿死、卸载后不写 ref。
// ---------------------------------------------------------------------------
/** 合并窗口:同轮多事件(如通道A+B 同轮)合并为一次刷新。 */
const MERGE_WINDOW_MS = 250
/** 低频校准间隔:仅兜底,不是主刷新手段;页面可见时才执行。 */
const CALIBRATION_MS = 60_000

/** 明细表双信号:incremental(组件内「第一页+默认最新排序」守卫)/ forced(无条件重取+钳页)。 */
const dailyIncrToken = ref(0)
const dailyForceToken = ref(0)
const requestsIncrToken = ref(0)
const requestsForceToken = ref(0)

/** 三态失效缓冲(全量粘滞 + 日期累加 + historyChanged 取或 + 聚合标志),见 refreshMerge.ts。 */
const invalidationBuffer = createInvalidationBuffer()
/** 窗口内最新一个带 completeness 的事件值(与 status 反映值不同才重取 status)。 */
let pendingCompleteness: UsageCompleteness | undefined = undefined
let calibrationTimer: number | undefined
/** 校准进行中:期间到达的事件只缓冲、不开新增量窗口(校准完成后统一 flush 一次)。 */
let calibrating = false
/** 上次观察到的 revision(hello 基线重置检测:重启 vs 重连的分类依据)。 */
let lastObservedRevision = 0

const scheduler = createMergeScheduler({
  windowMs: MERGE_WINDOW_MS,
  onFlush: flushIncrementalRefresh,
})

function scheduleIncrementalRefresh(event: UsageUpdatedEvent): void {
  if (document.hidden) return // 隐藏时跳过;回前台立即强制校准兜底
  invalidationBuffer.merge(event)
  if (event.completeness !== undefined) pendingCompleteness = event.completeness
  // 校准期间的事件只缓冲:校准完成后由 settleCalibration 统一开一次增量窗口(去重)。
  if (calibrating) return
  scheduler.push() // 首事件建立截止;后续事件不推迟(最大等待)
}

/** 增量 flush(①):聚合门控决定刷哪些资源(契约 §2 消费侧,planAggregationRefresh)。 */
function flushIncrementalRefresh(): void {
  const snap = invalidationBuffer.take()
  const completenessChanged =
    pendingCompleteness !== undefined && pendingCompleteness !== statusCompleteness
  pendingCompleteness = undefined
  if (document.hidden) return // 隐藏期间放弃合并;回前台强制校准兜底
  const { from, to } = effectiveDates.value
  // 交集判定:全量失效,或任一具体日期落在查询范围内(日期字符串字典序=时间序)。
  const intersects = intersectsQueryRange(snap, from, to)
  const today = statsToday.value
  const rangeHasToday = from <= today && today <= to
  const plan = planAggregationRefresh({
    aggregatesChanged: snap.aggregatesChanged,
    allInvalidated: snap.allInvalidated,
    intersects,
    rangeHasToday,
    completenessChanged,
    historyChanged: snap.historyChanged,
  })
  if (plan.refreshSummary) triggerSummary()
  if (plan.refreshTrend) triggerTrend()
  if (plan.refreshHourly) triggerHourly()
  if (plan.refreshStatus) triggerStatus()
  if (plan.refreshDaily) dailyIncrToken.value += 1
  if (plan.refreshRequests) requestsIncrToken.value += 1
}

/** 明细表强制信号(②清理 / 全量校准共用):无条件重取(保留日期筛选/排序/分页,内部钳页)。 */
function forceDetailTokens(): void {
  dailyForceToken.value += 1
  requestsForceToken.value += 1
}

/**
 * 强制校准(③④⑤⑥⑦;契约 §3):取消待合并增量窗口并取走缓冲
 * (校准前事件由本次全量重取接管),重取当前查询条件的全部资源(含聚合——
 * 真校准场景聚合大概率已变,不做门控);明细表发强制信号。
 * ②清理不走本函数(lead 裁定②):明细无条件强制,聚合仍经缓冲+门控,
 * 避免 requests-only 清理重取 summary/trend/hourly。
 */
function forcedRefresh(): void {
  if (document.hidden) return // 隐藏时跳过;回前台校准兜底
  scheduler.cancel() // 校准与增量去重:取消待合并窗口,禁止「立即全量 + 延迟重复增量」
  invalidationBuffer.take()
  pendingCompleteness = undefined
  calibrating = true
  triggerSummary()
  triggerTrend()
  triggerHourly()
  triggerStatus()
  forceDetailTokens()
  void settleCalibration()
}

/** 等待全部校准资源(含在途去重的脏补发轮)结束:复位标志;缓冲非空 → 一次增量 flush。 */
async function settleCalibration(): Promise<void> {
  try {
    await Promise.all([
      summaryRunner.whenIdle(),
      trendRunner.whenIdle(),
      hourlyRunner.whenIdle(),
      statusRunner.whenIdle(),
    ])
  } finally {
    if (viewDisposed) return
    calibrating = false
    // 校准期间到达的事件已缓冲:非空则开一次增量窗口(flush 后新事件照常开新窗口)。
    if (invalidationBuffer.hasPending) scheduler.push()
  }
}

// revision 变化(含 hello 基线重置):
// - 基线重置(无事件可依据,lastUsageEvent=null)→ 强制校准;
//   新基线低于旧基线 → ⑤服务端重启,否则 → ④SSE 重连(分类仅记录语义,处理相同);
// - ①增量 / ②清理:事件入缓冲+开合并窗口;②清理额外无条件强制明细(裁定②:
//   聚合仍经 planAggregationRefresh 门控,requests-only 清理 0 聚合重取);
// - ③缺口(usageGapPending,store 按 from_revision 判定)→ 事件入缓冲 + 全量强制校准。
// 隐藏时跳过(回前台的 visibilitychange 校准兜底)。
watch(
  () => engineStore.usageRevision,
  () => {
    const prevRevision = lastObservedRevision
    const revision = engineStore.usageRevision
    lastObservedRevision = revision
    if (document.hidden) return
    const event = engineStore.lastUsageEvent
    if (!event) {
      if (prevRevision <= 0) return // 首连基线(hello 首次下发):首屏加载已覆盖,不校准
      // ④SSE 重连 / ⑤服务端重启:新基线回落 → 重启(进程计数归 1),否则重连(计数延续)。
      // 两者处理路径相同(强制校准);分类为语义判定(单测覆盖 classifyBaselineReset)。
      void classifyBaselineReset(prevRevision, revision)
      forcedRefresh()
      return
    }
    // cleanup 标志(用例③裁定):窗口内发生过清理 → 强制类,无论日期是否具体
    // (第 3 页清理等场景必须无视「第一页」增量守卫);缺省 → 非清理。
    const kind = classifyUsageEvent(
      event.affected_dates,
      engineStore.usageGapPending,
      event.cleanup === true,
    )
    if (kind === 'incremental') {
      scheduleIncrementalRefresh(event)
      return
    }
    if (kind === 'cleanup') {
      // ②清理(裁定②):明细无条件强制(含钳页,已删记录不残留);
      // 聚合/状态经缓冲+门控——aggregates_changed=false(requests-only)跳过聚合,
      // true/全量失效按交集刷;不取消合并窗口(聚合 flush 仍需该窗口)。
      scheduleIncrementalRefresh(event)
      forceDetailTokens()
      return
    }
    // ③漏帧校准:事件先入缓冲(强制校准接管前不丢),再全量强制校准。
    scheduleIncrementalRefresh(event)
    forcedRefresh()
  },
)

// 跨天(契约 §4/⑥):dayEpoch 变化 → 预设范围按新 serverToday 滑动重算,
// 自定义范围保持不变;小时图/明细过滤随 effectiveDates/statsToday 同步,并强制校准。
watch(
  () => engineStore.dayEpoch,
  (v) => {
    if (v <= 0 || viewDisposed) return
    const q = query.value
    if (q.range !== 'custom') {
      // 预设范围:重设查询(触发 watch(query) 重取 summary/trend);
      // 明细表 from/to 由 effectiveDates 按新 serverToday 自动滑动。
      query.value = { range: q.range }
    }
    forcedRefresh()
  },
)

// 回前台立即校准一次(⑦;不等 60s 兜底),与 SSE 回前台重连语义一致。
function onVisibilityChange(): void {
  if (!document.hidden && !viewDisposed) forcedRefresh()
}

onMounted(() => {
  calibrationTimer = window.setInterval(() => {
    if (!document.hidden && !viewDisposed) forcedRefresh()
  }, CALIBRATION_MS)
  document.addEventListener('visibilitychange', onVisibilityChange)
})

onUnmounted(() => {
  viewDisposed = true // 在途响应到达后一律不写 ref(契约 §4)
  if (calibrationTimer !== undefined) window.clearInterval(calibrationTimer)
  calibrationTimer = undefined
  scheduler.dispose()
  invalidationBuffer.reset()
  pendingCompleteness = undefined
  summaryRunner.dispose()
  trendRunner.dispose()
  hourlyRunner.dispose()
  statusRunner.dispose()
  document.removeEventListener('visibilitychange', onVisibilityChange)
})

// 单日判定:今日/昨日预设,或自定义起止同一天 → 摘要末项换「平均每次请求 Token」。
const isSingleDay = computed<boolean>(() => {
  const q = query.value
  if (q.range === 'today' || q.range === 'yesterday') return true
  if (q.range === 'custom' && q.from && q.to) return q.from === q.to
  return false
})

/** 统计日权威:serverToday(主机本地时区,契约 §4);未收到 → 客户端本地日期。 */
const statsToday = computed<string>(() => engineStore.serverToday ?? todayStr())

// 明细表的日期过滤:自定义用查询日期;预设按 serverToday 滑动重算(纯日期函数)。
const effectiveDates = computed<{ from: string; to: string }>(() => {
  const q = query.value
  if (q.range === 'custom' && q.from && q.to) return { from: q.from, to: q.to }
  return presetRangeFor(q.range, statsToday.value) ?? { from: q.from ?? '', to: q.to ?? '' }
})

const granularityHint = computed(() => {
  if (trendGranularity.value === 'hour') return '按小时'
  if (trendGranularity.value === 'day') return '按天'
  return ''
})

// ---------------------------------------------------------------------------
// 明细分段切换(宽度不足时 Panel 头部自动换行独立成行;移动 block 均分)
// ---------------------------------------------------------------------------
const DETAIL_TABS = [
  { label: '每日统计', value: 'daily' },
  { label: '请求记录', value: 'requests' },
]
const detailTab = ref<'daily' | 'requests'>('daily')

function onDetailTab(v: string | number): void {
  if (v === 'daily' || v === 'requests') detailTab.value = v
}

function onRangeApply(q: UsageQuery): void {
  rangeKey.value = q.range
  query.value = q
}

reloadAll()
void loadHourly()
void loadStatus()
</script>

<template>
  <div class="usage-view">
    <PageHeader title="用量" />

    <div class="range-row">
      <UsageRangeControl v-model="rangeKey" @apply="onRangeApply" />
    </div>

    <UsageSummaryBar
      :summary="summary"
      :loading="summaryLoading"
      :error="summaryError"
      :single-day="isSingleDay"
      @retry="loadSummary"
    />

    <Panel title="今日小时趋势" class="block-panel">
      <template #actions>
        <span class="head-hint" title="输入/输出堆叠柱;缓存为输入的子集,不重复计数">缓存含于输入</span>
      </template>
      <UsageHourlyChart
        :buckets="hourlyBuckets"
        :loading="hourlyLoading"
        :unavailable="hourlyUnavailable"
        :unavailable-text="hourlyUnavailableText"
      />
    </Panel>

    <Panel title="Token 趋势" class="block-panel">
      <template #actions>
        <span v-if="granularityHint" class="head-hint">{{ granularityHint }}</span>
      </template>
      <div v-if="trendError" class="block-error">
        <span class="block-error-msg">趋势加载失败:{{ trendError }}</span>
        <button type="button" class="btn btn-secondary btn-retry" @click="loadTrend">重试</button>
      </div>
      <UsageTrendChart
        v-else
        :points="trendPoints"
        :granularity="trendGranularity"
        :loading="trendLoading"
      />
    </Panel>

    <Panel title="明细" class="block-panel">
      <template #actions>
        <SegmentedControl
          :options="DETAIL_TABS"
          :model-value="detailTab"
          :block="isMobile"
          @update:model-value="onDetailTab"
        />
      </template>

      <UsageDailyTable
        v-if="detailTab === 'daily'"
        :from="effectiveDates.from"
        :to="effectiveDates.to"
        :gaps="usageStatus?.recent_gaps ?? []"
        :gaps-available="!statusUnavailable"
        :incremental-token="dailyIncrToken"
        :forced-token="dailyForceToken"
      />
      <UsageRequestsTable
        v-else
        :from="effectiveDates.from"
        :to="effectiveDates.to"
        :incremental-token="requestsIncrToken"
        :forced-token="requestsForceToken"
      />
    </Panel>

    <Panel title="引擎累计 vs 监控记录" class="block-panel">
      <UsageEnginePanel
        :status="usageStatus"
        :loading="statusLoading"
        :unavailable="statusUnavailable"
        :unavailable-text="statusUnavailableText"
        :first-recorded-at="summary?.first_recorded_at"
      />
    </Panel>
  </div>
</template>

<style scoped>
.usage-view {
  display: flex;
  flex-direction: column;
  gap: var(--sp-4);
  min-width: 0;
}

.range-row {
  min-width: 0;
}

.head-hint {
  font-size: 12px;
  color: var(--text-3);
  white-space: nowrap;
}

.block-error {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--sp-3);
  padding: var(--sp-4) 0;
  min-width: 0;
}

.block-error-msg {
  font-size: 12.5px;
  color: var(--danger);
  overflow-wrap: anywhere;
}

.btn-retry {
  height: 30px;
  padding: 0 12px;
  font-size: 12.5px;
}

@media (max-width: 767px) {
  .btn-retry {
    height: 40px;
    padding: 0 14px;
    font-size: 13px;
  }
}
</style>
