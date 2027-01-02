<script setup lang="ts">
// 核心指标三分组面板(任务书 §概览 第二部分):
// 整体面板 + 留白细分隔线(比较过「三块独立卡片」:卡片套娃+留白碎片化,弃用)。
// 三主格:今日用量(子行 输入/输出)/ 生成吞吐率(子行 八态语义)/ 并发请求(子行 今日请求+排队)。
// 关联数据挂主格子行,不隐藏原有六项;主格 28px、子行 12.5px text-3。
// 紧凑值接线:Token 类 → formatTokenUsage + ExactValue(exactUnit=Token);
// 今日请求数 → formatRequestCount + ExactValue(exactUnit=次)。
// 生成吞吐率八态语义(throughputKpi.resolveThroughputKpi 纯函数,契约 §2.2):
// 生成中且采样有效→最新真实速度;速度暂缺→「—」+「生成中」;仅预填充→0+「预填充 · N tok/s」;
// 在线确认空闲→0+「空闲」(全页唯一空闲提示);排队/离线/过期/不可用→「—」+对应标签;
// SSE 断开→「— 已断开」。
// 门控独立:notReady 复合门控拆分——historyReady 仅门历史统计,live 门实时指标。
// 数字 tabular-nums(body 级),变化不跳布局(§11)。
import { computed } from 'vue'
import ExactValue from '@/components/ui/ExactValue.vue'
import { formatRequestCount, formatTokenUsage } from '@/utils/format'
import { useFreshness } from '@/composables/useFreshness'
import { useOverviewData } from './useOverviewData'
import CompletenessBadge from './CompletenessBadge.vue'
import { resolveThroughputKpi } from './throughputKpi'

const {
  today,
  live,
  engine,
  engineOnline,
  streamConnected,
  streamReady,
  overviewAggregatesOk,
} = useOverviewData()
const { liveStale } = useFreshness()

/** 历史统计门控:仅判 today 是否已加载——引擎离线不得抹掉已持久化的今日统计。 */
const historyReady = computed(() => today.value !== null)

/** 权威统计查询失败(aggregates_ok=false):Token 数字为降级结果,不得渲染成真实 0。 */
const statsUntrusted = computed(() => overviewAggregatesOk.value === false)

/** Token 紧凑值(null/未加载/数字不可信 → null,模板回退「—」)。 */
function tok(value: number | null | undefined): number | null {
  if (!historyReady.value || statsUntrusted.value) return null
  if (value === null || value === undefined) return null
  return value
}

const totalTok = computed(() => tok(today.value?.total_tokens))
const inputTok = computed(() => tok(today.value?.input_tokens))
const outputTok = computed(() => tok(today.value?.output_tokens))

/** 今日请求数:计数语义 → formatRequestCount 紧凑档(12.5 K)+ ExactValue 完整值。 */
const requestCount = computed(() =>
  historyReady.value && !statsUntrusted.value ? (today.value?.request_count ?? null) : null,
)

/** 并发请求:原始整数 running / slots,不换算;不可得 →「—」,绝不虚构。 */
const concurrency = computed(() => engine.value?.concurrency ?? null)
const concurrencyText = computed(() => {
  const c = concurrency.value
  if (!c || c.slots === null || c.slots === undefined) return '—'
  return `${c.running} / ${c.slots}`
})
const queuedCount = computed(() => concurrency.value?.queued ?? 0)

/** 生成吞吐率:八态判定纯函数化(可单测);各门控独立。 */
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
  <section class="kpi-band" aria-label="核心指标">
    <!-- 主格1:今日用量(子行 输入/输出) -->
    <div class="kpi-cell">
      <div class="kpi-label">
        <span>今日用量</span>
        <CompletenessBadge />
        <span
          v-if="statsUntrusted"
          class="kpi-untrusted"
          title="权威统计查询失败(通道A日行与通道B聚合同窗口均不可得),今日数字暂不可用;恢复后自动回填"
        >
          暂不可用
        </span>
      </div>
      <div class="kpi-value hero">
        <ExactValue v-if="totalTok !== null && !notReady" :value="totalTok" exact-unit="Token">
          {{ formatTokenUsage(totalTok) }}
        </ExactValue>
        <span v-else>—</span>
      </div>
      <div class="kpi-sub tnum">
        <span class="kpi-sub-item">
          输入
          <ExactValue v-if="inputTok !== null" :value="inputTok" exact-unit="Token">
            {{ formatTokenUsage(inputTok) }}
          </ExactValue>
          <template v-else>—</template>
        </span>
        <span class="kpi-sub-item">
          输出
          <ExactValue v-if="outputTok !== null" :value="outputTok" exact-unit="Token">
            {{ formatTokenUsage(outputTok) }}
          </ExactValue>
          <template v-else>—</template>
        </span>
      </div>
    </div>

    <!-- 主格2:生成吞吐率(子行 八态语义) -->
    <div class="kpi-cell">
      <div class="kpi-label"><span>生成吞吐率</span></div>
      <div class="kpi-value hero" :class="{ ok: speed.tone === 'ok' }">{{ speed.value }}</div>
      <div v-if="speed.sub" class="kpi-sub tnum">{{ speed.sub }}</div>
    </div>

    <!-- 主格3:并发请求(子行 今日请求 + 排队) -->
    <div class="kpi-cell">
      <div class="kpi-label"><span>并发请求</span></div>
      <div class="kpi-value hero tnum">{{ concurrencyText }}</div>
      <div class="kpi-sub tnum">
        <span class="kpi-sub-item">
          今日请求
          <ExactValue
            v-if="requestCount !== null"
            :value="requestCount"
            exact-unit="次"
          >
            {{ formatRequestCount(requestCount) }}
          </ExactValue>
          <template v-else>—</template>
        </span>
        <span v-if="queuedCount > 0" class="kpi-sub-item">排队 {{ queuedCount }}</span>
      </div>
    </div>
  </section>
</template>

<style scoped>
/* 整体面板 + 细分隔线:单一容器层次,分隔线弱于卡片边界 */
.kpi-band {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  background: var(--bg-surface);
  border: 1px solid var(--border);
  border-radius: var(--r-container);
  min-width: 0;
}

.kpi-cell {
  min-width: 0;
  padding: var(--sp-5) var(--sp-6);
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
}

.kpi-cell + .kpi-cell {
  border-left: 1px solid var(--border);
}

.kpi-label {
  display: flex;
  align-items: center;
  gap: var(--sp-1);
  min-width: 0;
  font-size: var(--fs-aux);
  color: var(--text-3);
}

.kpi-value {
  min-width: 0;
  font-weight: 600;
  line-height: 1.2;
  color: var(--text-1);
  white-space: nowrap; /* 紧凑档数值(≤8 字符)单行不断裂 */
}

.kpi-value.hero {
  font-size: var(--fs-hero);
}

.kpi-value.ok {
  color: var(--ok);
}

/* 关联子行:12.5px text-3;项间 16px 留白分隔(不堆胶囊) */
.kpi-sub {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 2px var(--sp-4);
  min-width: 0;
  font-size: var(--fs-aux);
  color: var(--text-3);
}

.kpi-sub-item {
  display: inline-flex;
  align-items: baseline;
  gap: var(--sp-1);
  min-width: 0;
  overflow-wrap: anywhere;
}

.tnum {
  font-variant-numeric: tabular-nums;
}

/* 权威查询失败标记:警示色短标签,并入标签行不独占一行 */
.kpi-untrusted {
  font-size: 11px;
  color: var(--warn);
  cursor: help;
  white-space: nowrap;
}

/* 移动:单列堆叠,分隔线转横线 */
@media (max-width: 767px) {
  .kpi-band {
    grid-template-columns: minmax(0, 1fr);
  }
  .kpi-cell {
    padding: var(--sp-4);
  }
  .kpi-cell + .kpi-cell {
    border-left: none;
    border-top: 1px solid var(--border);
  }
}
</style>