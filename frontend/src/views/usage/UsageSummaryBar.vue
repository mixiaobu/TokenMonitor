<script setup lang="ts">
// 用量摘要 — v1.0.5 契约 §9:六项 总用量 / 输入 / 输出 / 缓存复用 / 请求数 /
// 单次平均用量(单日范围)或日均用量。MetricGrid 网格(宽屏六列/中屏三列/移动两列三行)。
// 层级(契约 §9):输入下挂「预填充」用量、缓存复用下挂「缓存命中率」(formatPercentFromRatio);
// 散落的「实际预填充」单独文字行与常驻「用量统计自 … 开始记录」长句已删——
// 覆盖范围信息并入「部分统计」徽标弹层(统计开始时间 + 缺失时段,点击固定/悬停临时)。
// 紧凑值接线(契约 §2.3/§3):Token 类 → formatTokenUsage + ExactValue(exactUnit=Token);
// 请求数 → formatRequestCount + ExactValue(exactUnit=次);标签已含含义,数字后不重复单位;
// 平均值计算后一次性做最终精度(禁先 Math.round 再缩写,契约 §2.3)。
// 口径诚实:缓存复用 = 输入的子集,不重复堆叠;命中率 Σinput=0 → 不显示副标;
// summary=null(加载中/失败)→ 全部「—」,不虚构。
import { computed, ref } from 'vue'
import ExactValue from '@/components/ui/ExactValue.vue'
import MetricGrid from '@/components/ui/MetricGrid.vue'
import Badge from '@/components/Badge.vue'
import {
  formatPercentFromRatio,
  formatRequestCount,
  formatTokenUsage,
} from '@/utils/format'
import { completenessText, fmtFullDateTime, gapKindText } from './format'
import type { UsageCompleteness, UsageGap, UsageSummary } from '@/api/types'

const props = defineProps<{
  summary: UsageSummary | null
  loading: boolean
  error: string | null
  singleDay: boolean
  /** 今日统计完整性(/overview,store 持有);partial/estimated_time/unknown → 「部分统计」徽标。 */
  overviewCompleteness?: UsageCompleteness | null
  /** 用量统计开始时间(unix ms;/overview usage_started_at)。 */
  overviewStartedAt?: number | null
  /** 今日缺口明细(/overview today_gaps;空数组=无缺口)。 */
  overviewGaps?: UsageGap[]
}>()

defineEmits<{ (e: 'retry'): void }>()

const totalTok = computed(() => props.summary?.total_tokens ?? null)
const inputTok = computed(() => props.summary?.input_tokens ?? null)
const outputTok = computed(() => props.summary?.output_tokens ?? null)
const cachedTok = computed(() => props.summary?.cached_tokens ?? null)
const requestCount = computed(() => props.summary?.request_count ?? null)

/** 实际预填充(输入下挂副标;legacy 行/通道B兜底 → null → 不显示副标,布局不变)。 */
const prefillTok = computed(() => props.summary?.prefill_tokens ?? null)

/** 缓存复用副标:缓存命中率 = Σcached/Σinput(后端 cache_hit_rate,0-1 分数);不可得 → 不显示。 */
const cachedSub = computed(() => {
  const r = props.summary?.cache_hit_rate
  return r === null || r === undefined ? null : formatPercentFromRatio(r)
})

/** 缓存复用 title:强调「输入的子集」口径(不重复堆叠/相加)。 */
const cachedTitle = computed(() =>
  cachedTok.value === null ? undefined : '缓存复用(含于输入,不重复计数)',
)

/** 单日范围的单次平均用量 = 总用量 / 请求数;计算后一次性最终精度(不先取整,契约 §2.3)。
 *  请求数 0 → null → 「—」。 */
const avgPerReq = computed(() => {
  const s = props.summary
  return s && s.request_count > 0 ? s.total_tokens / s.request_count : null
})

/** 日均用量(多日范围;后端聚合值,直接紧凑展示)。 */
const dailyAvg = computed(() => props.summary?.daily_avg_tokens ?? null)

// 「部分统计」徽标:今日统计不完整时渲染,点击固定/悬停临时展示覆盖范围明细。
const partialStatsVisible = computed(
  () =>
    props.overviewCompleteness === 'partial' ||
    props.overviewCompleteness === 'estimated_time' ||
    props.overviewCompleteness === 'unknown',
)
const partialPinned = ref(false)
const startedText = computed(() => {
  const t = props.overviewStartedAt
  if (!t || t <= 0) return '暂无记录(尚无请求被统计)'
  return fmtFullDateTime(t)
})
const gapLines = computed<string[]>(() => {
  const gaps = props.overviewGaps ?? []
  if (gaps.length === 0) return ['今日无缺口']
  return gaps.map((g) => {
    const from = fmtFullDateTime(g.start_ts)
    const to = g.end_ts > 0 ? fmtFullDateTime(g.end_ts) : '持续中'
    return `${gapKindText(g.kind)}:${from} ~ ${to}`
  })
})
</script>

<template>
  <div class="summary-wrap" :class="{ 'is-loading': props.loading }">
    <MetricGrid :cols="{ wide: 6, medium: 3, mobile: 2 }">
      <div class="us-cell">
        <div class="us-label">总用量</div>
        <div class="us-value hero">
          <ExactValue v-if="totalTok !== null" :value="totalTok" exact-unit="Token">
            {{ formatTokenUsage(totalTok) }}
          </ExactValue>
          <span v-else>—</span>
        </div>
      </div>

      <!-- 输入:下挂实际预填充(与摘要同快照;不可得 → 无副标) -->
      <div class="us-cell">
        <div class="us-label">输入</div>
        <div class="us-value primary">
          <ExactValue v-if="inputTok !== null" :value="inputTok" exact-unit="Token">
            {{ formatTokenUsage(inputTok) }}
          </ExactValue>
          <span v-else>—</span>
        </div>
        <div v-if="prefillTok !== null" class="us-sub">
          预填充
          <ExactValue :value="prefillTok" exact-unit="Token">
            {{ formatTokenUsage(prefillTok) }}
          </ExactValue>
        </div>
      </div>

      <div class="us-cell">
        <div class="us-label">输出</div>
        <div class="us-value primary">
          <ExactValue v-if="outputTok !== null" :value="outputTok" exact-unit="Token">
            {{ formatTokenUsage(outputTok) }}
          </ExactValue>
          <span v-else>—</span>
        </div>
      </div>

      <!-- 缓存复用:下挂缓存命中率;口径=输入的子集 -->
      <div class="us-cell" :title="cachedTitle">
        <div class="us-label">缓存复用</div>
        <div class="us-value primary">
          <ExactValue v-if="cachedTok !== null" :value="cachedTok" exact-unit="Token">
            {{ formatTokenUsage(cachedTok) }}
          </ExactValue>
          <span v-else>—</span>
        </div>
        <div v-if="cachedSub" class="us-sub">缓存命中率 {{ cachedSub }}</div>
      </div>

      <div class="us-cell">
        <div class="us-label">请求数</div>
        <div class="us-value primary">
          <ExactValue v-if="requestCount !== null" :value="requestCount" exact-unit="次">
            {{ formatRequestCount(requestCount) }}
          </ExactValue>
          <span v-else>—</span>
        </div>
      </div>

      <!-- 单日 → 单次平均用量;多日 → 日均用量(计算后一次性最终精度) -->
      <div class="us-cell us-cell-last">
        <div class="us-label">{{ props.singleDay ? '单次平均用量' : '日均用量' }}</div>
        <div class="us-value primary">
          <ExactValue
            v-if="props.singleDay ? avgPerReq !== null : dailyAvg !== null"
            :value="props.singleDay ? avgPerReq : dailyAvg"
            exact-unit="Token"
          >
            {{ formatTokenUsage(props.singleDay ? avgPerReq : dailyAvg) }}
          </ExactValue>
          <span v-else>—</span>
        </div>
      </div>
    </MetricGrid>

    <!-- 「部分统计」简洁徽标:点击固定/悬停临时看覆盖范围(统计开始时间+缺失时段)。
         常驻长句「用量统计自 … 开始记录」已删(信息并入本弹层,契约 §9)。 -->
    <div v-if="props.summary && partialStatsVisible" class="summary-meta">
      <span
        class="ps-wrap"
        :class="{ pinned: partialPinned }"
        @click="partialPinned = !partialPinned"
      >
        <Badge
          tone="warn"
          text="部分统计"
          :title="`统计状态:${completenessText(props.overviewCompleteness)} — 悬停/点击查看明细`"
        />
        <div class="ps-pop" role="tooltip">
          <div class="ps-row">
            <i>统计开始时间</i>
            <b>{{ startedText }}</b>
          </div>
          <div class="ps-row ps-gaps">
            <i>缺失时段</i>
            <b>
              <span v-for="(line, i) in gapLines" :key="i" class="ps-gap-line">{{ line }}</span>
            </b>
          </div>
        </div>
      </span>
    </div>

    <p v-if="props.error" class="summary-error">
      <span>摘要加载失败:{{ props.error }}</span>
      <button type="button" class="btn btn-ghost retry-btn" @click="$emit('retry')">重试</button>
    </p>
  </div>
</template>

<style scoped>
.summary-wrap {
  min-width: 0;
}

.summary-wrap.is-loading {
  opacity: 0.55;
}

.us-cell {
  min-width: 0;
}

.us-label {
  min-width: 0;
  margin-bottom: var(--sp-1);
  font-size: var(--fs-aux);
  color: var(--text-3);
}

.us-value {
  min-width: 0;
  font-weight: 600;
  line-height: 1.2;
  color: var(--text-1);
  font-variant-numeric: tabular-nums; /* 数字变化不跳布局(契约 §11) */
  white-space: nowrap; /* 紧凑档数值单行不断裂 */
}

.us-value.hero {
  font-size: var(--fs-hero);
}
.us-value.primary {
  font-size: var(--fs-primary);
}

.us-sub {
  display: flex;
  align-items: baseline;
  gap: 4px;
  margin-top: 2px;
  min-width: 0;
  font-size: 11px;
  color: var(--text-3);
  flex-wrap: wrap;
}

.summary-meta {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--sp-2);
  margin-top: var(--sp-3);
  min-width: 0;
}

.summary-error {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--sp-2);
  margin: var(--sp-2) 0 0;
  font-size: 12px;
  color: var(--danger);
}

.retry-btn {
  height: 24px;
  padding: 0 8px;
  font-size: 12px;
}

/* 「部分统计」徽标弹出层(绝对定位小卡,不占布局;悬停/点击展示) */
.ps-wrap {
  position: relative;
  display: inline-flex;
  cursor: help;
  min-width: 0;
}

.ps-pop {
  display: none;
  position: absolute;
  z-index: var(--z-popover);
  top: calc(100% + 6px);
  left: 0;
  min-width: 260px;
  max-width: min(360px, 80vw);
  padding: var(--sp-3);
  background: var(--bg-surface);
  border: 1px solid var(--border);
  border-radius: var(--r-container);
  box-shadow: var(--shadow-pop);
  font-size: 12px;
  line-height: 1.5;
}

.ps-wrap:hover .ps-pop,
.ps-wrap.pinned .ps-pop {
  display: block;
}

.ps-row {
  display: flex;
  align-items: baseline;
  gap: var(--sp-2);
  min-width: 0;
}

.ps-row + .ps-row {
  margin-top: 4px;
}

.ps-row i {
  font-style: normal;
  color: var(--text-3);
  white-space: nowrap;
  flex: none;
}

.ps-row b {
  font-weight: 400;
  color: var(--text-1);
  min-width: 0;
  overflow-wrap: anywhere;
}

.ps-gaps b {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.ps-gap-line {
  font-variant-numeric: tabular-nums;
}

@media (max-width: 767px) {
  .retry-btn {
    height: 36px;
    padding: 0 12px;
    font-size: 12.5px;
  }
}
</style>