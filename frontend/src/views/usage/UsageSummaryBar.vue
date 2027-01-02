<script setup lang="ts">
// 用量摘要三分组面板(任务书 §用量:核心指标关联分组,不平铺):
// 与概览 KPI 带同构——整体面板 + 留白细分隔线,三组:
//  ① 总用量(hero)+ 子行 输入/输出/预填充;
//  ② 缓存复用 + 子行 缓存命中率(口径=输入的子集);
//  ③ 请求数 + 子行 平均每次用量(单日)或日均用量(多日)。
// 「统计不完整」徽标并入①标签行(点击固定/悬停临时看覆盖范围),不孤立成行。
// 紧凑值接线:Token 类 → formatTokenUsage + ExactValue(exactUnit=Token);
// 请求数 → formatRequestCount + ExactValue(exactUnit=次);平均值计算后一次性最终精度。
// 口径诚实:缓存复用 = 输入的子集,不重复堆叠;命中率 Σinput=0 → 不显示副标;
// summary=null(加载中/失败)→ 全部「—」,不虚构。
// 数字不可信(aggregates_ok=false,untrusted=true):值回退「—」+ 顶部提示,不渲染成真实 0。
import { computed, ref } from 'vue'
import ExactValue from '@/components/ui/ExactValue.vue'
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
  /** 今日统计完整性(/overview,store 持有);partial/estimated_time/unknown → 「统计不完整」徽标。 */
  overviewCompleteness?: UsageCompleteness | null
  /** 用量统计开始时间(unix ms;/overview usage_started_at)。 */
  overviewStartedAt?: number | null
  /** 今日缺口明细(/overview today_gaps;空数组=无缺口)。 */
  overviewGaps?: UsageGap[]
  /** 权威统计查询失败(aggregates_ok=false):数字降级,值回退「—」。 */
  untrusted?: boolean
}>()

defineEmits<{ (e: 'retry'): void }>()

/** 数字不可信门控:所有取值计算统一过此闸(降级数字不渲染)。 */
const untrusted = computed(() => props.untrusted === true)

const totalTok = computed(() => (untrusted.value ? null : (props.summary?.total_tokens ?? null)))
const inputTok = computed(() => (untrusted.value ? null : (props.summary?.input_tokens ?? null)))
const outputTok = computed(() => (untrusted.value ? null : (props.summary?.output_tokens ?? null)))
const cachedTok = computed(() => (untrusted.value ? null : (props.summary?.cached_tokens ?? null)))
const requestCount = computed(() =>
  untrusted.value ? null : (props.summary?.request_count ?? null),
)

/** 实际预填充(①子行;legacy 行/通道B兜底 → null → 不显示)。 */
const prefillTok = computed(() =>
  untrusted.value ? null : (props.summary?.prefill_tokens ?? null),
)

/** 缓存复用副标:缓存命中率 = Σcached/Σinput(后端 cache_hit_rate,0-1 分数);不可得 → 不显示。 */
const cachedSub = computed(() => {
  if (untrusted.value) return null
  const r = props.summary?.cache_hit_rate
  return r === null || r === undefined ? null : formatPercentFromRatio(r)
})

/** 缓存复用 title:强调「输入的子集」口径(不重复堆叠/相加)。 */
const cachedTitle = computed(() =>
  cachedTok.value === null ? undefined : '缓存复用(含于输入,不重复计数)',
)

/** 单日范围的平均每次用量 = 总用量 / 请求数;计算后一次性最终精度(不先取整)。
 *  请求数 0 → null → 「—」。 */
const avgPerReq = computed(() => {
  const s = props.summary
  if (untrusted.value || !s || s.request_count <= 0) return null
  return s.total_tokens / s.request_count
})

/** 日均用量(多日范围;后端聚合值,直接紧凑展示)。 */
const dailyAvg = computed(() =>
  untrusted.value ? null : (props.summary?.daily_avg_tokens ?? null),
)

// 「统计不完整」徽标:今日统计不完整时渲染,点击固定/悬停临时展示覆盖范围明细。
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
    <p v-if="untrusted" class="us-untrusted">
      统计数字暂不可用(权威统计查询失败,非真实 0);下次成功刷新后自动恢复
    </p>

    <div class="summary-band" aria-label="用量摘要">
      <!-- 组1:总用量(子行 输入/输出/预填充)+ 完整性徽标并入标签行 -->
      <div class="us-cell">
        <div class="us-label">
          <span>总用量</span>
          <span
            v-if="props.summary && partialStatsVisible"
            class="ps-wrap"
            :class="{ pinned: partialPinned }"
            @click="partialPinned = !partialPinned"
          >
            <Badge
              tone="warn"
              text="统计不完整"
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
        <div class="us-value hero">
          <ExactValue v-if="totalTok !== null" :value="totalTok" exact-unit="Token">
            {{ formatTokenUsage(totalTok) }}
          </ExactValue>
          <span v-else>—</span>
        </div>
        <div class="us-sub tnum">
          <span class="us-sub-item">
            输入
            <ExactValue v-if="inputTok !== null" :value="inputTok" exact-unit="Token">
              {{ formatTokenUsage(inputTok) }}
            </ExactValue>
            <template v-else>—</template>
          </span>
          <span class="us-sub-item">
            输出
            <ExactValue v-if="outputTok !== null" :value="outputTok" exact-unit="Token">
              {{ formatTokenUsage(outputTok) }}
            </ExactValue>
            <template v-else>—</template>
          </span>
          <span v-if="prefillTok !== null" class="us-sub-item">
            预填充
            <ExactValue :value="prefillTok" exact-unit="Token">
              {{ formatTokenUsage(prefillTok) }}
            </ExactValue>
          </span>
        </div>
      </div>

      <!-- 组2:缓存复用(子行 命中率) -->
      <div class="us-cell" :title="cachedTitle">
        <div class="us-label"><span>缓存复用</span></div>
        <div class="us-value primary">
          <ExactValue v-if="cachedTok !== null" :value="cachedTok" exact-unit="Token">
            {{ formatTokenUsage(cachedTok) }}
          </ExactValue>
          <span v-else>—</span>
        </div>
        <div v-if="cachedSub" class="us-sub tnum">命中率 {{ cachedSub }}</div>
      </div>

      <!-- 组3:请求数(子行 平均每次/日均) -->
      <div class="us-cell">
        <div class="us-label"><span>请求数</span></div>
        <div class="us-value primary">
          <ExactValue v-if="requestCount !== null" :value="requestCount" exact-unit="次">
            {{ formatRequestCount(requestCount) }}
          </ExactValue>
          <span v-else>—</span>
        </div>
        <div class="us-sub tnum">
          <span class="us-sub-item">
            {{ props.singleDay ? '平均每次' : '日均' }}
            <ExactValue
              :value="props.singleDay ? avgPerReq : dailyAvg"
              exact-unit="Token"
            >
              {{ formatTokenUsage(props.singleDay ? avgPerReq : dailyAvg) }}
            </ExactValue>
          </span>
        </div>
      </div>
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

/* 与概览 KPI 带同构:整体面板 + 细分隔线 */
.summary-band {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  background: var(--bg-surface);
  border: 1px solid var(--border);
  border-radius: var(--r-container);
  min-width: 0;
}

.us-cell {
  min-width: 0;
  padding: var(--sp-5) var(--sp-6);
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
}

.us-cell + .us-cell {
  border-left: 1px solid var(--border);
}

.us-label {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  min-width: 0;
  font-size: var(--fs-aux);
  color: var(--text-3);
}

.us-value {
  min-width: 0;
  font-weight: 600;
  line-height: 1.2;
  color: var(--text-1);
  white-space: nowrap; /* 紧凑档数值单行不断裂 */
}

.us-value.hero {
  font-size: var(--fs-hero);
}
.us-value.primary {
  font-size: var(--fs-primary);
}

/* 关联子行:12.5px text-3;项间 16px 留白分隔 */
.us-sub {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 2px var(--sp-4);
  min-width: 0;
  font-size: var(--fs-aux);
  color: var(--text-3);
}

.us-sub-item {
  display: inline-flex;
  align-items: baseline;
  gap: var(--sp-1);
  min-width: 0;
  overflow-wrap: anywhere;
}

.tnum {
  font-variant-numeric: tabular-nums;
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

/* 数字不可信提示(aggregates_ok=false):警示色整行,不占指标网格 */
.us-untrusted {
  margin: 0 0 var(--sp-2);
  font-size: 12px;
  color: var(--warn);
  overflow-wrap: anywhere;
}

/* 「统计不完整」徽标弹出层(绝对定位小卡,不占布局;悬停/点击展示) */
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
  /* 移动:单列堆叠,分隔线转横线 */
  .summary-band {
    grid-template-columns: minmax(0, 1fr);
  }
  .us-cell {
    padding: var(--sp-4);
  }
  .us-cell + .us-cell {
    border-left: none;
    border-top: 1px solid var(--border);
  }
}
</style>