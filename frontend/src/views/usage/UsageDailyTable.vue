<script setup lang="ts">
// 每日统计(契约 GET /api/v1/usage/daily + 冻结文档 §6.2/§6.4):
// 日期/输入 Token/输出 Token/缓存复用/缓存命中率/总用量/请求数/平均生成速率/完整性。
// Token 列与请求数列紧凑值(formatTokenUsage/formatRequestCount)
// + ExactValue 交互(exactUnit=Token/次);正常日期(complete)不加醒目状态徽标(纯文本),
// 异常(partial/unknown/estimated_time/empty)才加徽标;移动卡片与桌面数据一致。
// 术语(§2.4):平均生成速率 = 历史日均(加权,Σoutput/Σdecode_time 口径,后端聚合)。
// partial 行可展开:显示该日缺口明细(usage/status.recent_gaps 按 day 过滤,
// 显示 kind/note/affected_estimate;缺口=监控中断/重启/环形缓冲溢出等,
// 缺口期间的请求无法恢复,affected_estimate 为估算值——诚实披露,不夸大覆盖)。
// 桌面:DataTable;移动(<768):紧凑卡片列表(字段全保留,partial 卡片内联展开)。
// 日期范围筛选跟随页面范围控制(from/to props);数字 tabular-nums;不可得值「—」。
// 刷新双信号:incrementalToken 仅「第一页 + 按日期最新排序」时
// 自动刷新(阅读历史视口稳定);forcedToken 无论页码/排序重取当前查询条件,
// 响应后钳页(超出最大页 → 最后一个有效页;total==0 → 回第 1 页+空态)。
// 卸载安全(契约 §4):disposed + seq 双守卫,dispose 后在途响应不写 ref。
import { computed, onUnmounted, ref, watch } from 'vue'
import { ChevronDown } from 'lucide-vue-next'
import DataTable from '@/components/DataTable.vue'
import ExactValue from '@/components/ui/ExactValue.vue'
import Badge from '@/components/Badge.vue'
import { useMobile } from '@/composables/useMobile'
import { useToast } from '@/composables/useToast'
import { ApiError, getUsageDaily, isAbortError } from '@/api/client'
import {
  formatExactInteger,
  formatPercentFromRatio,
  formatRequestCount,
  formatThroughput,
  formatTokenUsage,
} from '@/utils/format'
import { completenessText, completenessTone, fmtFullDateTime, gapKindText } from './format'
import { clampPageToTotal, createDedupRunner } from './refreshMerge'
import type { DailyStat, UsageGap } from '@/api/types'
import UsagePager from './UsagePager.vue'

const props = defineProps<{
  from: string
  to: string
  /** 缺口明细(来自 usage/status.recent_gaps;端点未上线时为空数组)。 */
  gaps?: UsageGap[]
  /** usage/status 是否可用(false=端点未上线/404,gap 明细不可得)。 */
  gapsAvailable?: boolean
  /** 增量刷新信号(①普通增量):仅「第一页 + 按日期最新排序」时自动刷新,其余保持视口。 */
  incrementalToken?: number
  /** 强制校准信号(②-⑦):无论页码/排序重取当前查询条件(保留筛选/排序/分页),响应后钳页。 */
  forcedToken?: number
}>()

const PAGE_SIZE = 14
const SORTABLE = new Set(['date', 'requests', 'total_tokens', 'avg_decode_tok_s'])

const isMobile = useMobile()
const toast = useToast()

const rows = ref<DailyStat[]>([])
const total = ref(0)
const page = ref(1)
const sortKey = ref('date')
const sortOrder = ref<'asc' | 'desc'>('desc')
const loading = ref(false)
const error = ref<string | null>(null)

// partial 行展开状态(同一天只展开一个;再次点击收起)。
const expandedDay = ref<string | null>(null)

/** 卸载标志(契约 §4):dispose 后在途响应一律不写 ref。 */
let disposed = false

const columns = [
  { key: 'date', title: '日期', align: 'left' as const, width: '110px' },
  { key: 'input_tokens', title: '输入 Token', align: 'right' as const, numeric: true },
  { key: 'output_tokens', title: '输出 Token', align: 'right' as const, numeric: true },
  { key: 'cached_tokens', title: '缓存复用', align: 'right' as const, numeric: true },
  { key: 'cache_hit_rate', title: '缓存命中率', align: 'right' as const, numeric: true },
  { key: 'total_tokens', title: '总用量', align: 'right' as const, numeric: true },
  { key: 'requests', title: '请求数', align: 'right' as const, numeric: true },
  { key: 'avg_decode_tok_s', title: '平均生成速率', align: 'right' as const, numeric: true },
  { key: 'completeness', title: '统计状态', align: 'left' as const, width: '96px' },
]

let seq = 0
// 在途取消(hygiene):新一轮 abort 上一轮;卸载经 runner dispose→onCancel
let loadCtrl: AbortController | null = null
async function load(): Promise<void> {
  const my = ++seq
  loadCtrl?.abort()
  loadCtrl = new AbortController()
  loading.value = true
  error.value = null
  try {
    const res = await getUsageDaily({
      from: props.from,
      to: props.to,
      page: page.value,
      page_size: PAGE_SIZE,
      sort: sortKey.value,
      order: sortOrder.value,
    }, { signal: loadCtrl.signal })
    if (my !== seq || disposed) return
    total.value = res.page.total
    // 强制重取后钳页(契约 §3):页码超出最大页 → 钳到最后一个有效页并补发一次
    // (watch([page…]) 触发,task 闭包读取钳后页码);已删记录不得继续显示,
    // 钳页期间展示后端对超界页的返回(通常为空),不残留旧页数据。
    const clamped = clampPageToTotal(page.value, res.page.total, PAGE_SIZE)
    if (clamped !== page.value) {
      page.value = clamped
      return
    }
    rows.value = res.page.items
  } catch (e) {
    if (isAbortError(e)) return
    if (my !== seq || disposed) return
    rows.value = []
    total.value = 0
    error.value = e instanceof ApiError ? e.message : '网络请求失败,请稍后重试'
  } finally {
    if (my === seq && !disposed) loading.value = false
  }
}

// 在途去重(契约 §6):本资源同时只允许一个在途请求;在途中再触发
// → 置脏,完成后用最新 page/sort/from/to 补发一次(不重叠、不饿死;seq 守卫防过期覆盖)。
const runner = createDedupRunner(load, { onCancel: () => loadCtrl?.abort() })
function triggerLoad(): void {
  void runner.trigger()
}
onUnmounted(() => {
  disposed = true
  runner.dispose()
})

// 排序约定与 DataTable 组件一致:首次点击某 key → desc;重复点击同 key → 切换 asc/desc。
function onSort(key: string): void {
  if (!SORTABLE.has(key)) {
    toast.error('该列暂不支持排序')
    return
  }
  if (key === sortKey.value) {
    sortOrder.value = sortOrder.value === 'asc' ? 'desc' : 'asc'
  } else {
    sortKey.value = key
    sortOrder.value = 'desc'
  }
  // page/sortKey/sortOrder 变化均由下方 watch 触发 load;非第 1 页时先重置页码。
  if (page.value !== 1) page.value = 1
}

watch([() => props.from, () => props.to], () => {
  expandedDay.value = null
  if (page.value !== 1) page.value = 1
  else triggerLoad()
})
watch([page, sortKey, sortOrder], () => triggerLoad())

// 增量刷新信号(①):仅第一页按日期最新排序时自动刷新(保持展开行与分页);
// 翻页/阅读旧数据时保持视口(不跳页、不重置分页、不滚顶)。
watch(
  () => props.incrementalToken,
  () => {
    if (page.value !== 1) return
    if (sortKey.value !== 'date' || sortOrder.value !== 'desc') return
    triggerLoad()
  },
)

// 强制校准信号(②-⑦;契约 §3):无论页码/排序,重取当前查询条件的有效数据
// (保留日期筛选/排序/分页);响应后钳页——超出最大页钳到最后有效页,
// total==0 钳回第 1 页(空态由 rows/total 渲染)。
watch(
  () => props.forcedToken,
  () => {
    if (disposed) return
    triggerLoad()
  },
)

// partial 行点击 → 切换展开;其他完整性不可展开。
function toggleDay(date: string, completeness: string | null | undefined): void {
  if (completeness !== 'partial') return
  expandedDay.value = expandedDay.value === date ? null : date
}

// 展开日的缺口明细(按 day 过滤;按开始时间升序)。
const expandedGaps = computed<UsageGap[]>(() => {
  const day = expandedDay.value
  if (!day) return []
  return (props.gaps ?? [])
    .filter((g) => g.day === day)
    .sort((a, b) => (a.start_ts ?? 0) - (b.start_ts ?? 0))
})

function gapRange(g: UsageGap): string {
  const start = fmtFullDateTime(g.start_ts)
  const end = g.end_ts && g.end_ts > 0 ? fmtFullDateTime(g.end_ts) : '持续中'
  return `${start} ~ ${end}`
}

triggerLoad()
</script>

<template>
  <div class="daily-block">
    <div v-if="error" class="table-error">
      <span class="table-error-msg">每日统计加载失败:{{ error }}</span>
      <button type="button" class="btn btn-secondary btn-retry" @click="load">重试</button>
    </div>

    <template v-else>
      <!-- 桌面:DataTable + 展开日缺口明细 -->
      <template v-if="!isMobile">
      <DataTable
        :columns="columns"
        :rows="rows"
        :loading="loading"
        empty="该日期范围暂无数据"
        row-key="date"
        @sort="onSort"
      >
        <template #cell-input_tokens="{ row }">
          <ExactValue :value="row.input_tokens" exact-unit="Token">
            {{ formatTokenUsage(row.input_tokens) }}
          </ExactValue>
        </template>
        <template #cell-output_tokens="{ row }">
          <ExactValue :value="row.output_tokens" exact-unit="Token">
            {{ formatTokenUsage(row.output_tokens) }}
          </ExactValue>
        </template>
        <template #cell-cached_tokens="{ row }">
          <ExactValue :value="row.cached_tokens" exact-unit="Token">
            {{ formatTokenUsage(row.cached_tokens) }}
          </ExactValue>
        </template>
        <template #cell-cache_hit_rate="{ row }">
          {{ formatPercentFromRatio(row.cache_hit_rate) }}
        </template>
        <template #cell-total_tokens="{ row }">
          <ExactValue :value="row.total_tokens" exact-unit="Token">
            {{ formatTokenUsage(row.total_tokens) }}
          </ExactValue>
        </template>
        <template #cell-requests="{ row }">
          <ExactValue :value="row.requests" exact-unit="次">
            {{ formatRequestCount(row.requests) }}
          </ExactValue>
        </template>
        <template #cell-avg_decode_tok_s="{ row }">
          {{ formatThroughput(row.avg_decode_tok_s) }}
        </template>
        <template #cell-completeness="{ row }">
          <button
            v-if="row.completeness === 'partial'"
            type="button"
            class="completeness-toggle"
            :aria-expanded="expandedDay === row.date"
            :title="`该日存在时间缺口(${formatExactInteger(row.gap_count)} 处),点击${expandedDay === row.date ? '收起' : '查看'}明细`"
            @click="toggleDay(row.date, row.completeness)"
          >
            <Badge tone="warn" text="部分" />
            <!-- 折叠 affordance:chevron 图标(展开态旋转),替代裸 ▾ 字符(审查 R1-2) -->
            <ChevronDown
              :size="12"
              :stroke-width="2"
              class="chevron"
              :class="{ open: expandedDay === row.date }"
            />
          </button>
          <!-- 正常日期(complete)不加醒目徽标:纯文本;异常才加(契约 §9) -->
          <span v-else-if="row.completeness === 'complete'" class="comp-plain">完整</span>
          <Badge
            v-else
            :tone="completenessTone(row.completeness)"
            :text="completenessText(row.completeness)"
            :title="row.completeness === 'empty' ? '该日没有请求记录' : '完整性状态未知'"
          />
        </template>
      </DataTable>

      <!-- 桌面:展开日缺口明细 -->
      <div v-if="expandedDay" class="gap-panel">
        <div class="gap-head">
          <span class="gap-title">{{ expandedDay }} 缺口明细({{ expandedGaps.length }} 处)</span>
          <button type="button" class="btn btn-ghost gap-close" @click="expandedDay = null">收起</button>
        </div>
        <p v-if="!props.gapsAvailable" class="gap-note">
          暂无统计数据(该日标记为「部分」表示存在时间缺口,缺口期间的请求无法恢复)
        </p>
        <p v-else-if="expandedGaps.length === 0" class="gap-note">
          该日暂无缺口记录(标记为「部分」表示存在时间缺口;缺口明细来自监控自身日志,可能不全)
        </p>
        <ul v-else class="gap-list">
          <li v-for="g in expandedGaps" :key="g.id" class="gap-item">
            <Badge tone="warn" :text="gapKindText(g.kind)" :title="`缺口类型:${g.kind}`" />
            <span class="gap-range">{{ gapRange(g) }}</span>
            <span class="gap-affected" :title="'受影响请求数为估算值,缺口期间的请求无法精确恢复'">
              影响约 {{ formatExactInteger(g.affected_estimate) }} 请求(估算)
            </span>
            <span v-if="g.note" class="gap-note-text" :title="g.note">{{ g.note }}</span>
          </li>
        </ul>
      </div>
      </template>

      <!-- 移动:紧凑卡片列表 -->
      <div v-else class="card-list">
        <p v-if="loading && rows.length === 0" class="list-hint">加载中…</p>
        <p v-else-if="rows.length === 0" class="list-hint">该日期范围暂无数据</p>
        <article v-for="r in rows" :key="r.date" class="day-card">
          <div class="row row-1">
            <span class="day-date">{{ r.date }}</span>
            <span class="day-total">
              总用量
              <ExactValue :value="r.total_tokens" exact-unit="Token">
                {{ formatTokenUsage(r.total_tokens) }}
              </ExactValue>
            </span>
          </div>
          <div class="row">
            <span class="kv">
              <i>输入 Token</i>
              <b>
                <ExactValue :value="r.input_tokens" exact-unit="Token">
                  {{ formatTokenUsage(r.input_tokens) }}
                </ExactValue>
              </b>
            </span>
            <span class="kv">
              <i>输出 Token</i>
              <b>
                <ExactValue :value="r.output_tokens" exact-unit="Token">
                  {{ formatTokenUsage(r.output_tokens) }}
                </ExactValue>
              </b>
            </span>
            <span class="kv">
              <i>缓存复用</i>
              <b>
                <ExactValue :value="r.cached_tokens" exact-unit="Token">
                  {{ formatTokenUsage(r.cached_tokens) }}
                </ExactValue>
              </b>
            </span>
          </div>
          <div class="row">
            <span class="kv">
              <i>缓存命中率</i>
              <b>{{ formatPercentFromRatio(r.cache_hit_rate) }}</b>
            </span>
            <span class="kv">
              <i>请求数</i>
              <b>
                <ExactValue :value="r.requests" exact-unit="次">
                  {{ formatRequestCount(r.requests) }}
                </ExactValue>
              </b>
            </span>
            <span class="kv">
              <i>平均生成速率</i>
              <b :title="formatThroughput(r.avg_decode_tok_s)">
                {{ formatThroughput(r.avg_decode_tok_s) }}
              </b>
            </span>
            <button
              v-if="r.completeness === 'partial'"
              type="button"
              class="completeness-toggle inline"
              :aria-expanded="expandedDay === r.date"
              @click="toggleDay(r.date, r.completeness)"
            >
              <Badge tone="warn" :text="`部分·${formatExactInteger(r.gap_count)}缺口`" />
              <ChevronDown
                :size="12"
                :stroke-width="2"
                class="chevron"
                :class="{ open: expandedDay === r.date }"
              />
            </button>
            <!-- 正常日期不加醒目徽标:纯文本;异常才加(契约 §9,与桌面一致) -->
            <span v-else-if="r.completeness === 'complete'" class="comp-plain">完整</span>
            <Badge
              v-else
              :tone="completenessTone(r.completeness)"
              :text="completenessText(r.completeness)"
            />
          </div>
          <!-- 移动:卡片内联展开缺口明细 -->
          <template v-if="expandedDay === r.date">
            <p v-if="!props.gapsAvailable" class="gap-note">暂无统计数据(缺口明细不可得)</p>
            <p v-else-if="expandedGaps.length === 0" class="gap-note">该日暂无缺口记录(明细来自监控自身日志,可能不全)</p>
            <ul v-else class="gap-list">
              <li v-for="g in expandedGaps" :key="g.id" class="gap-item">
                <Badge tone="warn" :text="gapKindText(g.kind)" :title="`缺口类型:${g.kind}`" />
                <span class="gap-range">{{ gapRange(g) }}</span>
                <span class="gap-affected">影响约 {{ formatExactInteger(g.affected_estimate) }} 请求(估算)</span>
                <span v-if="g.note" class="gap-note-text" :title="g.note">{{ g.note }}</span>
              </li>
            </ul>
          </template>
        </article>
      </div>

      <UsagePager
        :page="page"
        :page-size="PAGE_SIZE"
        :total="total"
        :loading="loading"
        @update:page="page = $event"
      />
    </template>
  </div>
</template>

<style scoped>
.daily-block {
  min-width: 0;
}

.table-error {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--sp-3);
  padding: var(--sp-4) 0;
  min-width: 0;
}

.table-error-msg {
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

.completeness-toggle {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  /* 触控可达性：内容高度仅 ~20px，补足控件最小高度（审计阈值 28px） */
  min-height: 28px;
  padding: 0;
  border: none;
  background: none;
  cursor: pointer;
  color: var(--text-2);
}

/* 正常日期完整性纯文本(不占徽标视觉权重,契约 §9) */
.comp-plain {
  font-size: 12px;
  color: var(--text-3);
  white-space: nowrap;
}

/* chevron 为 lucide SVG 图标(折叠 affordance):垂直居中 + 展开态旋转 */
.completeness-toggle .chevron {
  display: inline-block;
  font-size: 11px;
  transition: transform 140ms ease;
  vertical-align: middle;
  flex: none;
  color: var(--text-3);
}

.completeness-toggle .chevron.open {
  transform: rotate(180deg);
}

.gap-panel {
  margin-top: var(--sp-3);
  padding: var(--sp-3);
  background: var(--bg-subtle);
  border: 1px solid var(--border);
  border-radius: var(--r-container);
  min-width: 0;
}

.gap-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sp-3);
  min-width: 0;
}

.gap-title {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text-1);
  min-width: 0;
  overflow-wrap: anywhere;
}

.gap-close {
  height: 24px;
  padding: 0 8px;
  font-size: 12px;
}

.gap-note {
  margin: var(--sp-2) 0 0;
  font-size: 12px;
  color: var(--text-3);
  overflow-wrap: anywhere;
}

.gap-list {
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
  margin: var(--sp-2) 0 0;
  padding: 0;
  list-style: none;
  min-width: 0;
}

.gap-item {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 6px var(--sp-3);
  font-size: 12px;
  color: var(--text-2);
  min-width: 0;
}

.gap-range {
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.gap-affected {
  color: var(--warn);
  white-space: nowrap;
}

.gap-note-text {
  color: var(--text-3);
  overflow-wrap: anywhere;
  min-width: 0;
}

.card-list {
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
  min-width: 0;
}

.list-hint {
  margin: 0;
  padding: var(--sp-4) 0;
  text-align: center;
  font-size: 13px;
  color: var(--text-3);
}

.day-card {
  display: flex;
  flex-direction: column;
  gap: 6px;
  background: var(--bg-surface);
  border: 1px solid var(--border);
  border-radius: var(--r-container);
  padding: 10px var(--sp-3);
  min-width: 0;
}

.row {
  display: flex;
  align-items: baseline;
  gap: var(--sp-3);
  min-width: 0;
}

.row-1 {
  justify-content: space-between;
}

.day-date {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-1);
  font-variant-numeric: tabular-nums;
}

.day-total {
  font-size: 13px;
  font-weight: 600;
  color: var(--brand);
  font-variant-numeric: tabular-nums;
}

.kv {
  display: flex;
  align-items: baseline;
  gap: 6px;
  flex: 1 1 0;
  min-width: 0;
  font-size: 12.5px;
}

.kv i {
  font-style: normal;
  color: var(--text-3);
  white-space: nowrap;
}

.kv b {
  font-weight: 500;
  color: var(--text-1);
  font-variant-numeric: tabular-nums;
  min-width: 0;
  /* 紧凑值较短,超窄屏允许换行而非省略截断(数据与桌面一致,契约 §9) */
  overflow-wrap: anywhere;
}
</style>
