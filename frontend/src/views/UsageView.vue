<script setup lang="ts">
// 用量页:日期范围筛选 → 汇总卡 → 今日小时趋势 → Token 趋势 → 明细(每日统计/请求记录)
// → 引擎累计 vs 监控记录口径面板。数据全部来自契约 usage 端点,前端只渲染不重算。
// 实时刷新(契约 v1.0.1 §4):SSE usage_updated 事件驱动——affected_dates 与当前查询
// 范围有交集时合并重取摘要/趋势/小时图/口径;无交集(看历史日期)不重取。
// 60s 低频校准仅兜底(页面可见时);回前台立即校准一次。明细表按「第一页最新排序」
// 条件自动刷新,翻页/筛选/阅读旧记录时视口稳定。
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
import { presetRangeDates, todayStr, type PresetRange, type RangeKey } from './usage/format'

const isMobile = useMobile()

const engineStore = useEngineStore()

const rangeKey = ref<RangeKey>('today')
const query = ref<UsageQuery>({ range: 'today' })

// ---------------------------------------------------------------------------
// 摘要 + 趋势(随范围查询变化)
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

function reloadAll(): void {
  void loadSummary()
  void loadTrend()
}

watch(query, reloadAll)

// ---------------------------------------------------------------------------
// 今日小时趋势(冻结文档 §6.2:GET /api/v1/usage/hourly?date=YYYY-MM-DD)
// 端点未上线(404)→ unavailable 占位;空数据 → 组件内「暂无数据」空态。
// date 每次加载时重算:跨午夜后自动切到新的一天。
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
    const res = await getUsageHourly(todayStr())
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

// ---------------------------------------------------------------------------
// 引擎累计 vs 监控记录(usage/status;404 容错)+ 每日表 gap 明细数据源
// ---------------------------------------------------------------------------
const usageStatus = ref<UsageStatusResponse | null>(null)
const statusLoading = ref(false)
const statusUnavailable = ref(false)
const statusUnavailableText = ref<string | undefined>(undefined)

let statusSeq = 0
async function loadStatus(): Promise<void> {
  const my = ++statusSeq
  statusLoading.value = true
  try {
    const res = await getUsageStatus()
    if (my !== statusSeq) return
    usageStatus.value = res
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

// ---------------------------------------------------------------------------
// 事件驱动增量刷新(契约 v1.0.1 §4):usage_revision 变化 → 合并窗口内的事件
// 一次性应用(affected_dates 取并集、request_history_changed 取或);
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

/** 待合并事件状态:同窗口内 affected_dates 取并集、request_history_changed 取或。 */
let pendingAffectedDates: Set<string> | null = null
let pendingHistoryChanged = false
let refreshTimer: number | undefined
let calibrationTimer: number | undefined

function scheduleIncrementalRefresh(event: UsageUpdatedEvent): void {
  if (document.hidden) return // 隐藏时跳过;回前台立即校准兜底
  pendingAffectedDates = pendingAffectedDates
    ? new Set([...pendingAffectedDates, ...event.affected_dates])
    : new Set(event.affected_dates)
  pendingHistoryChanged = pendingHistoryChanged || event.request_history_changed
  if (refreshTimer !== undefined) window.clearTimeout(refreshTimer)
  refreshTimer = window.setTimeout(flushIncrementalRefresh, MERGE_WINDOW_MS)
}

function flushIncrementalRefresh(): void {
  refreshTimer = undefined
  const affected = pendingAffectedDates ?? new Set<string>()
  const historyChanged = pendingHistoryChanged
  pendingAffectedDates = null
  pendingHistoryChanged = false
  if (document.hidden) return
  const { from, to } = effectiveDates.value
  // 日期字符串为 YYYY-MM-DD,字典序即时间序,可直接比较交集;
  // affected_dates 为空 = 全部日期受影响(清理 type=all 的契约语义,契约 v1.0.1 §3)。
  const intersects =
    affected.size === 0 || [...affected].some((day) => day >= from && day <= to)
  if (intersects) {
    void loadSummary()
    void loadTrend()
    void loadHourly()
    void loadStatus()
    dailyRefreshToken.value += 1
  }
  if (historyChanged && detailTab.value === 'requests') {
    requestsRefreshToken.value += 1
  }
}

function fullRefresh(): void {
  void loadSummary()
  void loadTrend()
  void loadHourly()
  void loadStatus()
}

// revision 变化(含 hello 基线重置:服务重启/断线重连)→ 增量刷新;
// 基线重置时无事件可依据(lastUsageEvent=null),直接全量校准。
// 隐藏时跳过(回前台的 visibilitychange 校准兜底)。
watch(
  () => engineStore.usageRevision,
  () => {
    if (document.hidden) return
    const event = engineStore.lastUsageEvent
    if (event) scheduleIncrementalRefresh(event)
    else fullRefresh()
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
  if (refreshTimer !== undefined) window.clearTimeout(refreshTimer)
  refreshTimer = undefined
  pendingAffectedDates = null
  pendingHistoryChanged = false
  document.removeEventListener('visibilitychange', onVisibilityChange)
})

// 单日判定:今日/昨日预设,或自定义起止同一天 → 摘要末项换「平均每次请求 Token」。
const isSingleDay = computed<boolean>(() => {
  const q = query.value
  if (q.range === 'today' || q.range === 'yesterday') return true
  if (q.range === 'custom' && q.from && q.to) return q.from === q.to
  return false
})

// 明细表的日期过滤:自定义用查询日期;预设用本地推算的等价区间。
const effectiveDates = computed<{ from: string; to: string }>(() => {
  const q = query.value
  if (q.range === 'custom' && q.from && q.to) return { from: q.from, to: q.to }
  return presetRangeDates(q.range as PresetRange)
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
