<script setup lang="ts">
// 用量页:日期范围筛选 → 汇总卡 → 今日小时趋势 → Token 趋势 → 明细(每日统计/请求记录)
// → 引擎累计 vs 监控记录口径面板。数据全部来自契约 usage 端点,前端只渲染不重算。
// 实时刷新(契约 v1.0.2 §2/§5/§6):SSE usage_updated 事件驱动——
// 合并:带最大等待(首事件定截止,后续事件只合并内容不推迟),三态失效缓冲
// (全量失效粘滞 + 具体日期累加 + historyChanged 取或);
// 资源选择:与查询范围有交集 → summary+trend+daily;含今日或全量 → hourly;
// completeness 变化 → status;request_history_changed 且请求记录 tab 激活 → requests。
// 在途:每资源同时一个请求,在途中再触发 → 置脏,完成后用最新状态补发(不重叠、不饿死)。
// revision 缺口(rev > 已应用+1)→ 除应用事件外额外一次完整校准。
// 跨天(§4):dayEpoch 变化 → 预设范围按新 serverToday 滑动重算(自定义不变)+ 全量刷新。
// 明细表按「第一页最新排序」条件自动刷新,翻页/筛选/阅读旧记录时视口稳定。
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
} from './usage/refreshMerge'

const isMobile = useMobile()

const engineStore = useEngineStore()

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
    if (my !== summarySeq) return
    summary.value = res.summary
  } catch (e) {
    if (my !== summarySeq) return
    summary.value = null
    summaryError.value = e instanceof ApiError ? e.message : '网络请求失败,请稍后重试'
  } finally {
    if (my === summarySeq) summaryLoading.value = false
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
    if (my !== trendSeq) return
    trendPoints.value = res.points
    trendGranularity.value = res.granularity
  } catch (e) {
    if (my !== trendSeq) return
    trendPoints.value = []
    trendGranularity.value = ''
    trendError.value = e instanceof ApiError ? e.message : '网络请求失败,请稍后重试'
  } finally {
    if (my === trendSeq) trendLoading.value = false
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
    if (my !== hourlySeq) return
    hourlyBuckets.value = normalizeHourly(res)
    hourlyUnavailable.value = false
    hourlyUnavailableText.value = undefined
  } catch (e) {
    if (my !== hourlySeq) return
    hourlyBuckets.value = []
    hourlyUnavailable.value = true
    // 404=端点未上线(用组件默认占位文案);其他错误→带信息的占位(事件/校准刷新自动恢复)。
    hourlyUnavailableText.value =
      e instanceof ApiError && e.status === 404
        ? undefined
        : `小时趋势加载失败:${e instanceof ApiError ? e.message : '网络请求失败'}`
  } finally {
    if (my === hourlySeq) hourlyLoading.value = false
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
    if (my !== statusSeq) return
    usageStatus.value = res
    statusCompleteness = res.completeness
    statusUnavailable.value = false
    statusUnavailableText.value = undefined
  } catch (e) {
    if (my !== statusSeq) return
    usageStatus.value = null
    statusUnavailable.value = true
    statusUnavailableText.value =
      e instanceof ApiError && e.status === 404
        ? undefined
        : `口径面板加载失败:${e instanceof ApiError ? e.message : '网络请求失败'}`
  } finally {
    if (my === statusSeq) statusLoading.value = false
  }
}

const statusRunner = createDedupRunner(loadStatus)
function triggerStatus(): void {
  void statusRunner.trigger()
}

// ---------------------------------------------------------------------------
// 事件驱动增量刷新(契约 v1.0.2 §2/§5/§6)
//
// 合并机制选型:带最大等待的合并——首事件建立计时器,后续事件只合并内容、
// 不重置截止(对比旧实现的每事件 clearTimeout+setTimeout:高频事件下截止被
// 无限推迟,刷新永远不发生)。由此保证:
// - 单事件及时更新(≤ MERGE_WINDOW_MS 后 flush);
// - 高频持续更新(每窗口一次 flush,不饿死);
// - 最后一条不丢(flush 后新事件开新窗口;隐藏期间的事件由回前台全量校准兜底);
// - 无重复累计(三态缓冲合并语义:全量粘滞、日期并集、historyChanged 取或);
// - 无重叠 HTTP 请求(每资源在途去重 runner + seq 守卫);
// - 卸载释放计时器与 runner(onUnmounted dispose)。
//
// 与查询范围有交集才重取,避免看历史日期时被无关事件打断。
// 明细表通过 refreshToken 通知:组件内仅「第一页 + 最新排序」时自动刷新,
// 翻页/筛选/阅读旧记录时保持视口(不跳页、不清筛选、不滚顶、不重置分页)。
// ---------------------------------------------------------------------------
/** 合并窗口:同轮多事件(如通道A+B 同轮)合并为一次刷新。 */
const MERGE_WINDOW_MS = 250
/** 低频校准间隔:仅兜底,不是主刷新手段;页面可见时才执行。 */
const CALIBRATION_MS = 60_000

const dailyRefreshToken = ref(0)
const requestsRefreshToken = ref(0)

/** 三态失效缓冲(全量粘滞 + 日期累加 + historyChanged 取或),见 refreshMerge.ts。 */
const invalidationBuffer = createInvalidationBuffer()
/** 窗口内最新一个带 completeness 的事件值(与 status 反映值不同才重取 status)。 */
let pendingCompleteness: UsageCompleteness | undefined = undefined
let calibrationTimer: number | undefined

const scheduler = createMergeScheduler({
  windowMs: MERGE_WINDOW_MS,
  onFlush: flushIncrementalRefresh,
})

function scheduleIncrementalRefresh(event: UsageUpdatedEvent): void {
  if (document.hidden) return // 隐藏时跳过;回前台立即全量校准兜底
  invalidationBuffer.merge(event)
  if (event.completeness !== undefined) pendingCompleteness = event.completeness
  scheduler.push() // 首事件建立截止;后续事件不推迟(最大等待)
}

function flushIncrementalRefresh(): void {
  const snap = invalidationBuffer.take()
  const completenessChanged =
    pendingCompleteness !== undefined && pendingCompleteness !== statusCompleteness
  pendingCompleteness = undefined
  if (document.hidden) return // 隐藏期间放弃合并;回前台全量校准兜底
  const { from, to } = effectiveDates.value
  // 交集判定:全量失效,或任一具体日期落在查询范围内(日期字符串字典序=时间序)。
  const intersects = intersectsQueryRange(snap, from, to)
  const today = statsToday.value
  const rangeHasToday = from <= today && today <= to
  if (intersects) {
    triggerSummary()
    triggerTrend()
    if (snap.allInvalidated || rangeHasToday) triggerHourly()
    if (snap.allInvalidated || completenessChanged) triggerStatus()
    dailyRefreshToken.value += 1
  } else if (snap.allInvalidated || completenessChanged) {
    // 全量失效/completeness 变化与范围无关:口径面板与完整性徽标仍需刷新。
    triggerStatus()
  }
  if (snap.historyChanged && detailTab.value === 'requests') {
    requestsRefreshToken.value += 1
  }
}

/** 完整校准:四资源 + 明细表刷新信号(回前台/跨天/缺口/兜底轮询共用)。 */
function fullRefresh(): void {
  triggerSummary()
  triggerTrend()
  triggerHourly()
  triggerStatus()
  dailyRefreshToken.value += 1
  requestsRefreshToken.value += 1
}

// revision 变化(含 hello 基线重置:服务重启/断线重连)→ 增量刷新;
// 基线重置时无事件可依据(lastUsageEvent=null),直接全量校准。
// 缺口(rev > 已应用+1,store 检测)→ 除应用事件外额外一次完整校准(契约 §2)。
// 隐藏时跳过(回前台的 visibilitychange 校准兜底)。
watch(
  () => engineStore.usageRevision,
  () => {
    if (document.hidden) return
    const event = engineStore.lastUsageEvent
    if (!event) {
      fullRefresh()
      return
    }
    scheduleIncrementalRefresh(event)
    if (engineStore.usageGapPending) fullRefresh()
  },
)

// 跨天(契约 §4):dayEpoch 变化 → 预设范围按新 serverToday 滑动重算,
// 自定义范围保持不变;小时图/明细过滤随 effectiveDates/statsToday 同步,并全量刷新。
watch(
  () => engineStore.dayEpoch,
  (v) => {
    if (v <= 0) return
    const q = query.value
    if (q.range !== 'custom') {
      // 预设范围:重设查询(触发 watch(query) 重取 summary/trend);
      // 明细表 from/to 由 effectiveDates 按新 serverToday 自动滑动。
      query.value = { range: q.range }
    }
    fullRefresh()
  },
)

// 回前台立即校准一次(不等 60s 兜底),与 SSE 回前台重连语义一致。
function onVisibilityChange(): void {
  if (!document.hidden) fullRefresh()
}

onMounted(() => {
  calibrationTimer = window.setInterval(() => {
    if (!document.hidden) fullRefresh()
  }, CALIBRATION_MS)
  document.addEventListener('visibilitychange', onVisibilityChange)
})

onUnmounted(() => {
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
        :refresh-token="dailyRefreshToken"
      />
      <UsageRequestsTable
        v-else
        :from="effectiveDates.from"
        :to="effectiveDates.to"
        :refresh-token="requestsRefreshToken"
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