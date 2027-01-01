<script setup lang="ts">
// 核心指标六项 — v1.0.5 契约 §9:今日用量 / 输入 / 输出 / 生成吞吐 / 并发请求 / 今日请求。
// 布局:MetricGrid 网格(宽屏六列 / 中屏三列 / 移动两列三行),格子内容自定义:
// - 今日用量与生成吞吐为主指标(--fs-hero 视觉权重);其余四项 --fs-primary;
// - 并发请求自模型信息区移入本区(去重展示),保持原始整数「running / slots」(契约 §2.3);
// - 「部分统计」徽标并入「今日用量」标签行(不独占一行;悬停/点击看覆盖范围+缺失时段)。
// 紧凑值接线(契约 §2.3/§3):Token 类 → formatTokenUsage + ExactValue(exactUnit=Token);
// 今日请求 → formatRequestCount + ExactValue(exactUnit=次);标题已含含义,数字后不重复单位;
// 平均值类计算后一次性做最终精度(本页无平均指标;用量页摘要同规则)。
// 生成吞吐语义(throughputKpi.resolveThroughputKpi 纯函数):生成中→最新有效吞吐;
// 仅预填充→0+副标;在线确认空闲→0+「空闲」(全页唯一空闲提示,图表区不再重复);
// 离线/缺失/采样停摆→「—」;SSE 断开→「— 已断开」。
// 门控独立:notReady 复合门控拆分——historyReady 仅门历史统计,live 门实时指标。
// 数字 tabular-nums,变化不跳布局(§11)。
import { computed } from 'vue'
import ExactValue from '@/components/ui/ExactValue.vue'
import MetricGrid from '@/components/ui/MetricGrid.vue'
import { formatRequestCount, formatTokenUsage } from '@/utils/format'
import { useFreshness } from '@/composables/useFreshness'
import { useOverviewData } from './useOverviewData'
import CompletenessBadge from './CompletenessBadge.vue'
import { resolveThroughputKpi } from './throughputKpi'

const { today, live, engine, engineOnline, streamConnected, streamReady } = useOverviewData()
const { liveStale } = useFreshness()

/** 历史统计门控:仅判 today 是否已加载——引擎离线不得抹掉已持久化的今日统计。 */
const historyReady = computed(() => today.value !== null)

/** Token 紧凑值(null/未加载 → null,模板回退「—」)。 */
function tok(value: number | null | undefined): number | null {
  if (!historyReady.value || value === null || value === undefined) return null
  return value
}

const totalTok = computed(() => tok(today.value?.total_tokens))
const inputTok = computed(() => tok(today.value?.input_tokens))
const outputTok = computed(() => tok(today.value?.output_tokens))

/** 今日请求:计数语义 → formatRequestCount 紧凑档(12.5 K)+ ExactValue 完整值。 */
const requestCount = computed(() => (historyReady.value ? (today.value?.request_count ?? null) : null))

/** 并发请求(自模型信息区移入,契约 §9 去重):原始整数 running / slots,不换算;
 *  不可得 →「—」,绝不虚构。排队数非零时经 title 披露(不撑破格子)。 */
const concurrency = computed(() => engine.value?.concurrency ?? null)
const concurrencyText = computed(() => {
  const c = concurrency.value
  if (!c || c.slots === null || c.slots === undefined) return '—'
  return `${c.running} / ${c.slots}`
})
const concurrencyTitle = computed(() => {
  const c = concurrency.value
  if (!c) return ''
  const base = `并发请求 ${c.running} / 槽位 ${c.slots}`
  return c.queued > 0 ? `${base} · 排队 ${c.queued}` : base
})

/** 生成吞吐:状态语义判定纯函数化(可单测);各门控独立。 */
const speed = computed(() =>
  resolveThroughputKpi({
    streamConnected: streamConnected.value,
    engineOnline: engineOnline.value,
    live: live.value,
    liveStale: liveStale.value,
  }),
)

/** 首屏未就绪(连接未确认且无数据)时整区降级为「—」,不伪造。 */
const notReady = computed(() => !streamReady.value && !historyReady.value && !engine.value)
</script>

<template>
  <section class="today-summary">
    <MetricGrid :cols="{ wide: 6, medium: 3, mobile: 2 }">
      <!-- 今日用量:主指标 + 「部分统计」徽标并入标签行(不独占一行) -->
      <div class="ts-cell">
        <div class="ts-label">
          <span>今日用量</span>
          <CompletenessBadge />
        </div>
        <div class="ts-value hero">
          <ExactValue v-if="totalTok !== null && !notReady" :value="totalTok" exact-unit="Token">
            {{ formatTokenUsage(totalTok) }}
          </ExactValue>
          <span v-else>—</span>
        </div>
      </div>

      <div class="ts-cell">
        <div class="ts-label">输入</div>
        <div class="ts-value primary">
          <ExactValue v-if="inputTok !== null && !notReady" :value="inputTok" exact-unit="Token">
            {{ formatTokenUsage(inputTok) }}
          </ExactValue>
          <span v-else>—</span>
        </div>
      </div>

      <div class="ts-cell">
        <div class="ts-label">输出</div>
        <div class="ts-value primary">
          <ExactValue v-if="outputTok !== null && !notReady" :value="outputTok" exact-unit="Token">
            {{ formatTokenUsage(outputTok) }}
          </ExactValue>
          <span v-else>—</span>
        </div>
      </div>

      <!-- 生成吞吐:主指标;副标承载 空闲/预填充/排队/断开 语义(全页唯一空闲提示) -->
      <div class="ts-cell">
        <div class="ts-label">生成吞吐</div>
        <div class="ts-value hero" :class="{ ok: speed.tone === 'ok' }">{{ speed.value }}</div>
        <div v-if="speed.sub" class="ts-sub">{{ speed.sub }}</div>
      </div>

      <!-- 并发请求:原始整数(契约 §2.3 不换算);自模型信息区移入 -->
      <div class="ts-cell" :title="concurrencyTitle || undefined">
        <div class="ts-label">并发请求</div>
        <div class="ts-value primary">{{ concurrencyText }}</div>
      </div>

      <div class="ts-cell">
        <div class="ts-label">今日请求</div>
        <div class="ts-value primary">
          <ExactValue
            v-if="requestCount !== null && !notReady"
            :value="requestCount"
            exact-unit="次"
          >
            {{ formatRequestCount(requestCount) }}
          </ExactValue>
          <span v-else>—</span>
        </div>
      </div>
    </MetricGrid>
  </section>
</template>

<style scoped>
.today-summary {
  min-width: 0;
}

.ts-cell {
  min-width: 0;
}

.ts-label {
  display: flex;
  align-items: center;
  gap: var(--sp-1);
  min-width: 0;
  margin-bottom: var(--sp-1);
  font-size: var(--fs-aux);
  color: var(--text-3);
}

.ts-value {
  min-width: 0;
  font-weight: 600;
  line-height: 1.2;
  color: var(--text-1);
  font-variant-numeric: tabular-nums; /* 数字变化不跳布局(契约 §11) */
  white-space: nowrap; /* 紧凑档数值(≤8 字符)单行不断裂 */
}

/* 主指标(今日用量/生成吞吐)与其余四项的视觉权重分层(契约 §9) */
.ts-value.hero {
  font-size: var(--fs-hero);
}
.ts-value.primary {
  font-size: var(--fs-primary);
}
.ts-value.ok {
  color: var(--ok);
}

.ts-sub {
  margin-top: 2px;
  min-width: 0;
  font-size: 11px;
  color: var(--text-3);
  overflow-wrap: anywhere;
}
</style>