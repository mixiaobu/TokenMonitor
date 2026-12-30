<script setup lang="ts">
// 用量页(Phase 1.5 spec §6 + Phase 3 冻结文档):日期范围筛选 → 汇总卡(含完整性/统计开始时间)
// → 今日小时趋势 → Token 趋势(堆叠柱)→ 明细(每日统计[含 gap 展开]/请求记录[含筛选])
// → 引擎累计 vs 监控记录口径面板。
// 数据全部来自契约 usage 端点;范围切换后摘要/图表/明细同步;一致性由后端保证,前端只渲染不重算(契约 §3)。
// 单日时摘要「日均」替换为「平均每次请求 Token」(总/请求数)。
// Phase 2(契约 §5):演示徽章仅 demo_mode=true 显示;真实模式无历史时各组件按既有
// 「暂无数据」空态渲染(数据全部来自 DB 端点,前端不伪造)。
// Phase 3 容错(任务验收):usage/hourly 与 usage/status 为新端点,后端可能尚未上线——
// 404/失败 → 占位文案(不白屏不报错);5s 轮询汇总/趋势/小时/口径(SSE 无 usage 事件→纯轮询)。
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import PageHeader from '@/components/ui/PageHeader.vue'
import Panel from '@/components/ui/Panel.vue'
import SegmentedControl from '@/components/ui/SegmentedControl.vue'
import Badge from '@/components/Badge.vue'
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
import type { HourlyBucket, TrendPoint, UsageQuery, UsageStatusResponse, UsageSummary } from '@/api/types'
import UsageRangeControl from './usage/UsageRangeControl.vue'
import UsageSummaryBar from './usage/UsageSummaryBar.vue'
import UsageTrendChart from './usage/UsageTrendChart.vue'
import UsageHourlyChart from './usage/UsageHourlyChart.vue'
import UsageDailyTable from './usage/UsageDailyTable.vue'
import UsageRequestsTable from './usage/UsageRequestsTable.vue'
import UsageEnginePanel from './usage/UsageEnginePanel.vue'
import { presetRangeDates, todayStr, type PresetRange, type RangeKey } from './usage/format'

const isMobile = useMobile()

/** 演示徽章开关:engine store 的 demoMode(settings.demo_mode 权威,hello 兜底)。 */
const engineStore = useEngineStore()
const demoMode = computed(() => engineStore.demoMode)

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
    // 404=端点未上线(用组件默认占位文案);其他错误→带信息的占位(下一轮轮询自动恢复)。
    hourlyUnavailableText.value =
      e instanceof ApiError && e.status === 404
        ? undefined
        : `小时趋势加载失败:${e instanceof ApiError ? e.message : '网络请求失败'},将自动重试`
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
        : `口径面板加载失败:${e instanceof ApiError ? e.message : '网络请求失败'},将自动重试`
  } finally {
    if (my === statusSeq) statusLoading.value = false
  }
}

// ---------------------------------------------------------------------------
// 轮询(任务项 10):汇总/趋势/小时/口径每 5s;SSE client 无 usage 事件→纯轮询,
// 不新增 SSE 事件依赖。页面隐藏时跳过本轮(回前台后下一 tick 自动恢复)。
// 明细表不轮询(范围/筛选变化与手动重试时刷新,避免打断翻页阅读)。
// ---------------------------------------------------------------------------
const POLL_MS = 5000
let pollTimer: number | undefined

function pollTick(): void {
  if (document.hidden) return
  void loadSummary()
  void loadTrend()
  void loadHourly()
  void loadStatus()
}

// 恢复可见时立即刷新(不等下一个 5s tick),与 SSE 回前台重连语义一致
function onVisibilityChange(): void {
  if (!document.hidden) pollTick()
}

onMounted(() => {
  pollTimer = window.setInterval(pollTick, POLL_MS)
  document.addEventListener('visibilitychange', onVisibilityChange)
})

onUnmounted(() => {
  if (pollTimer !== undefined) window.clearInterval(pollTimer)
  pollTimer = undefined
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
    <PageHeader title="用量">
      <Badge v-if="demoMode" tone="demo" text="演示数据" />
    </PageHeader>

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
        <span class="head-hint">输入/输出堆叠 · 缓存含于输入</span>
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
      />
      <UsageRequestsTable
        v-else
        :from="effectiveDates.from"
        :to="effectiveDates.to"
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