<script setup lang="ts">
// 请求记录(契约 GET /api/v1/usage/requests + 冻结文档 §6.2/§6.4 + design-system §6):
// 桌面列序:时间/请求 ID/模型/输入 Token/输出 Token/缓存复用/[总用量]/生成速率/耗时/[首 Token 延迟]/状态
// ——规格列按规格相对顺序,扩展列(总用量、首 Token 延迟)就近保留;分页 page_size 20+服务端排序。
// 正式请求 ID(引擎 r_NNNN,带实例前缀)仅本历史表展示(契约 §7);实时请求表用槽位标签。
// Token 列紧凑值(formatTokenUsage)+ ExactValue(exactUnit=Token);
// 耗时/首 Token 延迟 → formatLatencyMs;术语(§2.4):生成速率(单请求)/首 Token 延迟;
// 正常状态(completed)不加醒目徽标(纯文本),中断/失败才加;移动卡片与桌面数据一致。
// 筛选:model、status(completed|interrupted|failed)下拉→查询参数(后端未上线该参数时
// Go 侧忽略未知参数,行为不变,筛选暂不生效——不报错)。
// 可排序列以后端 requestSorts 为准:started_at|input_tokens|output_tokens|total_tokens|
// duration_ms|cached_tokens;其余列点击提示「暂不支持排序」。
// 移动(<768,design-system §6):卡片折叠态=时间+状态;次要 KV(模型+指标)默认收起,
// <details> 行内展开(原生 details,无额外 JS)。
// 长模型名 ellipsis+title;数字 tabular-nums;不可得值「—」;TTFT=null→「—」(title 给完整 ms)。
// 刷新双信号:incrementalToken 仅「第一页 + started_at 降序」时
// 自动刷新(阅读旧记录视口稳定);forcedToken 无论页码/排序/筛选重取当前查询条件,
// 响应后钳页(超出最大页 → 最后一个有效页;total==0 → 回第 1 页+空态;已删记录不再显示)。
// 卸载安全(契约 §4):disposed + seq 双守卫,dispose 后在途响应不写 ref。
import { computed, onUnmounted, ref, watch } from 'vue'
import DataTable from '@/components/DataTable.vue'
import ExactValue from '@/components/ui/ExactValue.vue'
import Badge from '@/components/Badge.vue'
import { useMobile } from '@/composables/useMobile'
import { useToast } from '@/composables/useToast'
import { useEngineStore } from '@/stores/engine'
import { ApiError, getUsageRequests, isAbortError } from '@/api/client'
import {
  formatExactInteger,
  formatLatencyMs,
  formatThroughput,
  formatTokenUsage,
} from '@/utils/format'
import { fmtDateTime, REQUEST_STATUS_TEXT } from './format'
import { clampPageToTotal, createDedupRunner } from './refreshMerge'
import type { RequestLogItem } from '@/api/types'
import UsagePager from './UsagePager.vue'

const props = defineProps<{
  from: string
  to: string
  /** 增量刷新信号(①普通增量):仅「第一页 + started_at 降序」时自动刷新,其余保持视口。 */
  incrementalToken?: number
  /** 强制校准信号(②-⑦):无论页码/排序/筛选重取当前查询条件(保留全部条件),响应后钳页。 */
  forcedToken?: number
}>()

const PAGE_SIZE = 20
/** 后端可排序白名单(internal/api/handlers.go requestSorts);白名单外点击→提示。 */
const SORTABLE = new Set(['started_at', 'input_tokens', 'output_tokens', 'total_tokens', 'duration_ms', 'cached_tokens'])

const isMobile = useMobile()
const toast = useToast()
const engineStore = useEngineStore()

const rows = ref<RequestLogItem[]>([])
const total = ref(0)
const page = ref(1)
const sortKey = ref('started_at')
const sortOrder = ref<'asc' | 'desc'>('desc')
const loading = ref(false)
const error = ref<string | null>(null)

// §七/§九:窗口级记账字段(usage/requests 响应新增;旧后端→字段缺省→不显示)。
// recorded=同窗口通道B明细计数(不受 model/status 过滤影响);
// confirmable=同窗口通道A确认请求数;窗口未对齐/通道A无行→null→只显「已记录」。
const recorded = ref<number | null>(null)
const confirmable = ref<number | null>(null)
const recordHint = computed(() => {
  if (recorded.value === null) return ''
  const base = `已记录 ${formatExactInteger(recorded.value)}`
  return confirmable.value === null
    ? base
    : `${base} / 可确认 ${formatExactInteger(confirmable.value)}`
})
const recordHintTitle = computed(() =>
  confirmable.value === null
    ? '已记录 = 所选时间窗口内的请求明细记录数(不受上方筛选影响);可确认 = 与引擎累计核对的请求数,窗口未对齐或统计未覆盖该窗口时不显示'
    : '已记录 = 所选时间窗口内的请求明细记录数(不受上方筛选影响);可确认 = 同窗口与引擎累计核对的请求数',
)

// 筛选:''=全部。status 限定三值;model 精确匹配(选项=已见模型+引擎当前模型)。
const modelFilter = ref('')
const statusFilter = ref('')

/** 卸载标志(契约 §4):dispose 后在途响应一律不写 ref。 */
let disposed = false

// 列序(design-system §6):规格 8 列按规格相对顺序(状态在最后),扩展列就近插入。
const columns = [
  { key: 'started_at', title: '时间', align: 'left' as const, width: '170px' },
  { key: 'id', title: '请求 ID', width: '130px' },
  { key: 'model', title: '模型', align: 'left' as const, width: '200px' },
  { key: 'input_tokens', title: '输入 Token', align: 'right' as const, numeric: true },
  { key: 'output_tokens', title: '输出 Token', align: 'right' as const, numeric: true },
  { key: 'cached_tokens', title: '缓存复用', align: 'right' as const, numeric: true },
  { key: 'total_tokens', title: '总用量', align: 'right' as const, numeric: true },
  { key: 'decode_tok_s', title: '生成速率', align: 'right' as const, numeric: true },
  { key: 'duration_ms', title: '时长', align: 'right' as const, numeric: true },
  { key: 'ttft_ms', title: '首 Token 延迟', align: 'right' as const, numeric: true },
  { key: 'status', title: '状态', align: 'left' as const, width: '80px' },
]

// 已见模型累积集(跨页/跨筛选加载累计;引擎当前模型始终在列)。
const seenModels = ref<Set<string>>(new Set())
const modelOptions = computed<string[]>(() => {
  const set = new Set(seenModels.value)
  const cur = engineStore.engine?.model
  if (cur) set.add(cur)
  return [...set].sort((a, b) => a.localeCompare(b))
})

function statusTone(status: string): 'ok' | 'warn' | 'danger' | 'neutral' {
  if (status === 'completed') return 'ok'
  if (status === 'interrupted') return 'warn'
  if (status === 'failed') return 'danger'
  return 'neutral'
}

/** 状态文案(未知状态原样显示,不吞信息;DataTable 行类型为 any,需收窄索引)。 */
function statusText(status: string): string {
  return REQUEST_STATUS_TEXT[status as RequestLogItem['status']] ?? status
}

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
    const res = await getUsageRequests({
      from: props.from,
      to: props.to,
      page: page.value,
      page_size: PAGE_SIZE,
      sort: sortKey.value,
      order: sortOrder.value,
      model: modelFilter.value || undefined,
      status: statusFilter.value
        ? (statusFilter.value as 'completed' | 'interrupted' | 'failed')
        : undefined,
    }, { signal: loadCtrl.signal })
    if (my !== seq || disposed) return
    total.value = res.page.total
    // 强制重取后钳页(契约 §3):页码超出最大页 → 钳到最后一个有效页并补发一次
    // (watch([page…]) 触发,task 闭包读取钳后页码);已删记录不得继续显示。
    const clamped = clampPageToTotal(page.value, res.page.total, PAGE_SIZE)
    if (clamped !== page.value) {
      page.value = clamped
      return
    }
    rows.value = res.page.items
    recorded.value = res.recorded ?? null
    confirmable.value = res.confirmable ?? null
    for (const r of res.page.items) {
      if (r.model) seenModels.value.add(r.model)
    }
  } catch (e) {
    if (isAbortError(e)) return
    if (my !== seq || disposed) return
    rows.value = []
    total.value = 0
    recorded.value = null
    confirmable.value = null
    error.value = e instanceof ApiError ? e.message : '网络请求失败,请稍后重试'
  } finally {
    if (my === seq && !disposed) loading.value = false
  }
}

// 在途去重(契约 §6):本资源同时只允许一个在途请求;在途中再触发
// → 置脏,完成后用最新 page/sort/筛选 补发一次(不重叠、不饿死;seq 守卫防过期覆盖)。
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
  // 非第 1 页时先重置页码(watch 触发 load);否则由 [sortKey,sortOrder] watch 触发。
  if (page.value !== 1) page.value = 1
}

function clearFilters(): void {
  modelFilter.value = ''
  statusFilter.value = ''
}

watch([() => props.from, () => props.to, modelFilter, statusFilter], () => {
  if (page.value !== 1) page.value = 1
  else triggerLoad()
})
watch([page, sortKey, sortOrder], () => triggerLoad())

// 增量刷新信号(①):仅第一页按最新排序时允许自动插入/刷新最新记录;
// 翻页/筛选/阅读旧记录时保持视口(不跳页、不清筛选、不滚顶、不重置分页)。
watch(
  () => props.incrementalToken,
  () => {
    if (page.value !== 1) return
    if (sortKey.value !== 'started_at' || sortOrder.value !== 'desc') return
    triggerLoad()
  },
)

// 强制校准信号(②-⑦;契约 §3):无论页码/排序/筛选,重取当前查询条件的有效数据
// (保留全部条件);响应后钳页——超出最大页钳到最后有效页,
// total==0 钳回第 1 页(空态由 rows/total 渲染)。
watch(
  () => props.forcedToken,
  () => {
    if (disposed) return
    triggerLoad()
  },
)

triggerLoad()
</script>

<template>
  <div class="req-block">
    <!-- 筛选行:model / status 下拉(冻结文档 §6.2 新增查询参数) -->
    <div class="filter-row">
      <label class="filter-item">
        <span class="filter-label">模型</span>
        <select v-model="modelFilter" class="select filter-select" title="按模型名过滤(精确匹配)">
          <option value="">全部模型</option>
          <option v-for="m in modelOptions" :key="m" :value="m">{{ m }}</option>
        </select>
      </label>
      <label class="filter-item">
        <span class="filter-label">状态</span>
        <select v-model="statusFilter" class="select filter-select" title="按请求状态过滤">
          <option value="">全部状态</option>
          <option value="completed">完成</option>
          <option value="interrupted">中断</option>
          <option value="failed">失败</option>
        </select>
      </label>
      <button
        v-if="modelFilter || statusFilter"
        type="button"
        class="btn btn-ghost filter-clear"
        @click="clearFilters"
      >
        清除筛选
      </button>
      <!-- §九:「已记录 N / 可确认 M」(仅窗口一致且后端返回时显示;可确认=null→只显已记录) -->
      <span
        v-if="recordHint"
        class="record-hint"
        :title="recordHintTitle"
      >{{ recordHint }}</span>
    </div>

    <div v-if="error" class="table-error">
      <span class="table-error-msg">请求记录加载失败:{{ error }}</span>
      <button type="button" class="btn btn-secondary btn-retry" @click="load">重试</button>
    </div>

    <template v-else>
      <!-- 桌面:DataTable -->
      <template v-if="!isMobile">
        <DataTable
          :columns="columns"
          :rows="rows"
          :loading="loading"
          empty="所选范围内暂无请求记录"
          row-key="id"
          @sort="onSort"
        >
          <template #cell-started_at="{ row }">{{ fmtDateTime(row.started_at) }}</template>
          <template #cell-id="{ row }">
            <span class="ellipsis-cell" :title="row.id">{{ row.id }}</span>
          </template>
          <template #cell-model="{ row }">
            <span class="ellipsis-cell" :title="row.model">{{ row.model }}</span>
          </template>
          <template #cell-status="{ row }">
            <!-- 正常状态不加醒目徽标:纯文本;中断/失败才加(契约 §9) -->
            <span v-if="row.status === 'completed'" class="status-plain">完成</span>
            <Badge v-else :tone="statusTone(row.status)" :text="statusText(row.status)" />
          </template>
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
          <template #cell-total_tokens="{ row }">
            <ExactValue :value="row.total_tokens" exact-unit="Token">
              {{ formatTokenUsage(row.total_tokens) }}
            </ExactValue>
          </template>
          <template #cell-duration_ms="{ row }">
            <span :title="row.duration_ms === null || row.duration_ms === undefined ? '—' : `${formatExactInteger(row.duration_ms)} ms`">
              {{ formatLatencyMs(row.duration_ms) }}
            </span>
          </template>
          <template #cell-ttft_ms="{ row }">
            <span
              class="ttft-cell"
              :title="row.ttft_ms === null || row.ttft_ms === undefined ? '引擎未报告首 Token 时间' : `首 Token 时间:${formatExactInteger(row.ttft_ms)} ms`"
            >
              {{ formatLatencyMs(row.ttft_ms) }}
            </span>
          </template>
          <template #cell-decode_tok_s="{ row }">
            {{ formatThroughput(row.decode_tok_s) }}
          </template>
        </DataTable>
      </template>

      <!-- 移动:紧凑卡片列表 -->
      <div v-else class="card-list">
        <p v-if="loading && rows.length === 0" class="list-hint">加载中…</p>
        <p v-else-if="rows.length === 0" class="list-hint">所选范围内暂无请求记录</p>
        <!-- 移动卡片:折叠态=时间+状态;次要 KV(模型+指标)<details> 行内展开(design-system §6) -->
        <article v-for="r in rows" :key="r.id" class="req-card">
          <div class="row row-1">
            <span class="req-time">{{ fmtDateTime(r.started_at) }}</span>
            <!-- 正常状态不加醒目徽标:纯文本;中断/失败才加(与桌面一致) -->
            <span v-if="r.status === 'completed'" class="status-plain">完成</span>
            <Badge v-else :tone="statusTone(r.status)" :text="statusText(r.status)" />
          </div>
          <details class="req-more">
            <summary class="more-summary">更多指标</summary>
            <div class="row">
              <span class="kv">
                <i>请求 ID</i>
                <b class="id-cell" :title="r.id">{{ r.id }}</b>
              </span>
            </div>
            <div class="row">
              <span class="model-name" :title="r.model">{{ r.model }}</span>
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
              <span class="kv">
                <i>总用量</i>
                <b>
                  <ExactValue :value="r.total_tokens" exact-unit="Token">
                    {{ formatTokenUsage(r.total_tokens) }}
                  </ExactValue>
                </b>
              </span>
            </div>
            <div class="row">
              <span class="kv">
                <i>生成速率</i>
                <b :title="r.decode_tok_s === null || r.decode_tok_s === undefined ? '—' : formatThroughput(r.decode_tok_s)">
                  {{ formatThroughput(r.decode_tok_s) }}
                </b>
              </span>
              <span class="kv">
                <i>耗时</i>
                <b :title="r.duration_ms === null || r.duration_ms === undefined ? '—' : `${formatExactInteger(r.duration_ms)} ms`">
                  {{ formatLatencyMs(r.duration_ms) }}
                </b>
              </span>
              <span class="kv">
                <i>首 Token 延迟</i>
                <b :title="r.ttft_ms === null || r.ttft_ms === undefined ? '引擎未报告首 Token 时间' : `首 Token 时间:${formatExactInteger(r.ttft_ms)} ms`">
                  {{ formatLatencyMs(r.ttft_ms) }}
                </b>
              </span>
            </div>
          </details>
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
.req-block {
  min-width: 0;
}

.filter-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--sp-3);
  padding-bottom: var(--sp-3);
  min-width: 0;
}

.filter-item {
  display: inline-flex;
  align-items: center;
  gap: var(--sp-2);
  min-width: 0;
}

.filter-label {
  font-size: 12.5px;
  color: var(--text-3);
  white-space: nowrap;
}

.filter-select {
  max-width: 220px;
  min-width: 0;
  text-overflow: ellipsis;
}

.filter-clear {
  height: 30px;
  padding: 0 10px;
  font-size: 12.5px;
}

.record-hint {
  margin-left: auto;
  font-size: 12px;
  color: var(--text-3);
  white-space: nowrap;
  font-variant-numeric: tabular-nums;
  min-width: 0;
}

@media (max-width: 767px) {
  .record-hint {
    margin-left: 0;
    width: 100%;
    white-space: normal;
    overflow-wrap: anywhere;
  }
}

@media (max-width: 767px) {
  .filter-row {
    gap: var(--sp-2);
    padding-bottom: var(--sp-2);
  }

  .filter-select {
    max-width: 160px;
  }

  .filter-clear {
    height: 40px;
    padding: 0 12px;
    font-size: 13px;
  }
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

.ellipsis-cell {
  display: block;
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

/* 移动卡片请求 ID:单行省略(title 给完整值) */
.id-cell {
  display: block;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.ttft-cell {
  font-variant-numeric: tabular-nums;
  cursor: help;
}

/* 正常状态纯文本(不占徽标视觉权重,契约 §9) */
.status-plain {
  font-size: 12px;
  color: var(--text-2);
  white-space: nowrap;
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

.req-card {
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

.req-time {
  font-size: 12.5px;
  color: var(--text-2);
  font-variant-numeric: tabular-nums;
}

.model-name {
  display: block;
  min-width: 0;
  font-size: 13px;
  font-weight: 500;
  color: var(--text-1);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.kv {
  display: flex;
  align-items: baseline;
  gap: 4px;
  flex: 1 1 0;
  min-width: 0;
  font-size: 12px;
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

/* 移动:<details> 次要指标展开区(design-system §6) */
.req-more {
  min-width: 0;
}

.more-summary {
  font-size: 12px;
  color: var(--text-3);
  cursor: pointer;
  user-select: none;
  list-style: none;
  width: fit-content;
}

.more-summary::-webkit-details-marker {
  display: none;
}

.more-summary::before {
  content: '▸ ';
}

details[open] > .more-summary::before {
  content: '▾ ';
}

.req-more .row {
  margin-top: 6px;
}

@media (max-width: 767px) {
  .req-more .row {
    flex-wrap: wrap;
    row-gap: 2px;
  }

  .req-more .row .kv {
    flex: 0 1 auto;
    min-width: 44%;
  }
}
</style>
