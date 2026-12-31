<script setup lang="ts">
// 用量摘要条 — design-system §6:横向六列,列间 1px 竖细分割线,padding 16px 0;每列 StatLine。
// 六列(v1.0.3 术语):总用量 / 输入 / 输出 / 缓存复用 / 请求数 / 日均用量(单日范围→平均每请求用量)。
// 口径诚实(冻结文档 §3.3/§11):
// - 缓存复用 = 输入的子集,不重复堆叠/相加;副标显示缓存命中率 = Σcached/Σinput(原始值 ×100,2 位小数),
//   Σinput=0 → null → 不显示副标;
// - 请求数/日均 = 计数语义 → 千分位整数(不走 K/M 紧凑档);0 → 「0」;
// - Token 大数字 = 紧凑档(≥1e3 K/M/B)+ title 完整千分位值;
// - summary=null(加载中/失败)→ 全部「—」,不虚构。
// 可解释性保留:统计状态徽标(complete/partial/empty)+「部分统计」徽标(数据源 /overview:
//   usage_started_at/today_gaps,点击/悬停展示统计开始时间+缺失时段)+ 实际预填充辅助位。
// 移动(<768):2 列×3 行整除,行间 1px 横分割线,列间竖分割线保留。
import { computed, ref } from 'vue'
import StatLine from '@/components/StatLine.vue'
import Badge from '@/components/Badge.vue'
import { formatExactInteger, formatPercentFromRatio, formatTokenUsage } from '@/utils/format'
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

/** Token 大数字:紧凑值(K/M/B)+ title 完整千分位值;null → 「—」。 */
function tok(v: number | null | undefined): { value: string; title: string } {
  return {
    value: formatTokenUsage(v ?? null),
    title: formatExactInteger(v ?? null),
  }
}

const totalTok = computed(() => tok(props.summary?.total_tokens))
const inputTok = computed(() => tok(props.summary?.input_tokens))
const outputTok = computed(() => tok(props.summary?.output_tokens))
const cachedTok = computed(() => tok(props.summary?.cached_tokens))

/** 缓存复用 title:强调「输入的子集」口径(不重复堆叠/相加)。 */
const cachedTitle = computed(() => {
  const v = props.summary?.cached_tokens
  return v === null || v === undefined ? '' : `缓存复用(含于输入,不重复计数):${formatExactInteger(v)}`
})

/** 缓存复用副标:缓存命中率 = Σcached/Σinput(后端 cache_hit_rate,0-1 分数,原始值 ×100);不可得 → 不显示。 */
const cachedSub = computed(() => {
  const r = props.summary?.cache_hit_rate
  return r === null || r === undefined ? undefined : `缓存命中率 ${formatPercentFromRatio(r)}`
})

/** 请求数:计数语义 → 千分位整数;0 → 「0」(不是「—」);summary=null → 「—」。 */
const requestCount = computed(() => formatExactInteger(props.summary?.request_count))

/** 单日范围的平均每请求用量 = 总用量 / 请求数(请求数 0 → null → 「—」)。 */
const avgPerReq = computed(() => {
  const s = props.summary
  return s && s.request_count > 0 ? Math.round(s.total_tokens / s.request_count) : null
})

// 「部分统计」徽标(数据源 /overview):今日统计不完整时渲染,点击固定/悬停临时展示明细。
// (范围级「统计状态」徽标已移除——同排语义重复;逐日完整性见每日统计「统计状态」列。)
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

// §七/§九:实际预填充 Token(Σ(input−cached),通道A日行聚合,与上方摘要同快照;
// legacy 行/通道B兜底→null→「—」;旧后端字段缺省→整段不显示,布局不变)。
const prefillText = computed<string | null>(() => {
  const v = props.summary?.prefill_tokens
  if (v === null || v === undefined) return null
  return formatExactInteger(v)
})

// 统计开始时间提示(任务项 2;冻结文档 §6.4 first_recorded_at):0 → 暂无记录。
const firstRecordedText = computed<string>(() => {
  const t = props.summary?.first_recorded_at
  if (!t || t <= 0) return '暂无记录'
  return fmtFullDateTime(t)
})
</script>

<template>
  <div class="summary-wrap" :class="{ 'is-loading': props.loading }">
    <!-- 横向六列细分割线(design-system §6);轨道 minmax(0,1fr) 防溢出 -->
    <div class="us-grid">
      <div class="us-cell" :title="totalTok.title || undefined">
        <StatLine label="总用量" :value="totalTok.value" />
      </div>
      <div class="us-cell" :title="inputTok.title || undefined">
        <StatLine label="输入" :value="inputTok.value" unit="Token" />
      </div>
      <div class="us-cell" :title="outputTok.title || undefined">
        <StatLine label="输出" :value="outputTok.value" unit="Token" />
      </div>
      <div class="us-cell" :title="cachedTitle || undefined">
        <StatLine label="缓存复用" :value="cachedTok.value" unit="Token" :sub="cachedSub" />
      </div>
      <div class="us-cell">
        <StatLine label="请求数" :value="requestCount" />
      </div>
      <div class="us-cell us-cell-last">
        <StatLine
          v-if="props.singleDay"
          label="平均每请求用量"
          :value="formatExactInteger(avgPerReq)"
          unit="Token/次"
          :title="avgPerReq === null ? undefined : `平均每请求用量 ${formatExactInteger(avgPerReq)} Token(总用量 / 请求数)`"
        />
        <StatLine
          v-else
          label="日均用量"
          :value="formatExactInteger(props.summary?.daily_avg_tokens)"
          unit="Token/天"
          :title="
            props.summary?.daily_avg_tokens === null || props.summary?.daily_avg_tokens === undefined
              ? undefined
              : `日均用量 ${formatExactInteger(props.summary.daily_avg_tokens)} Token(总用量 / 天数)`
          "
        />
      </div>
    </div>

    <div v-if="props.summary" class="summary-meta">
      <span
        v-if="partialStatsVisible"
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
      <!-- 范围级「统计状态」徽标已移除(v1.0.3 §8 去重复徽标,E 协调项①):
           与「部分统计」Badge 同排语义重复;范围级逐日完整性见每日统计「统计状态」列。 -->
      <span class="meta-text" title="用量统计的开始记录时间(首条请求记录的时间);此前的请求不在统计范围内">
        用量统计自 {{ firstRecordedText }} 开始记录
      </span>
      <!-- §九:辅助位——实际预填充 Token(与摘要同快照) -->
      <span
        v-if="prefillText"
        class="meta-text"
        title="实际预填充 Token = Σ(输入 − 缓存命中),与上方摘要同一快照(通道A日行聚合)"
      >
        实际预填充 {{ prefillText }} Token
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

/* 横向六列,列间 1px 竖细分割线(design-system §6);轨道 minmax(0,1fr) 防溢出 */
.us-grid {
  display: grid;
  grid-template-columns: repeat(6, minmax(0, 1fr));
  padding: 16px 0;
  min-width: 0;
}

.us-cell {
  min-width: 0;
  padding: 0 var(--sp-4);
}

.us-cell + .us-cell {
  border-left: 1px solid var(--border);
}

.us-cell:first-child {
  padding-left: 0;
}

.us-cell-last {
  padding-right: 0;
}

.summary-meta {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--sp-2);
  margin-top: var(--sp-3);
  min-width: 0;
}

.meta-text {
  font-size: 12px;
  color: var(--text-3);
  min-width: 0;
  overflow-wrap: anywhere;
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

/* 移动(<768):2 列×3 行整除;行间 1px 横分割线;数字完整不截断(紧凑档+title 全值) */
@media (max-width: 767px) {
  .us-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    row-gap: var(--sp-3);
  }

  .us-cell {
    padding: 0 var(--sp-3);
  }

  .us-cell:nth-child(odd) {
    padding-left: 0;
    border-left: none;
  }

  .us-cell:nth-child(n + 3) {
    border-top: 1px solid var(--border);
    padding-top: var(--sp-3);
  }

  .us-cell-last {
    padding-right: 0;
  }

  .retry-btn {
    height: 36px;
    padding: 0 12px;
    font-size: 12.5px;
  }
}
</style>
