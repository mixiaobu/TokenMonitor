<script setup lang="ts">
// 关键数据摘要 — design-system §5(2):横向五列,列间 1px 竖细分割线,padding 16px 0。
// 五列:今日用量 / 输入 / 输出 / 生成吞吐 / 今日请求数;每列 StatLine。
// 今日 Token 五件套由 store.today 响应式驱动,usage_updated 事件到达即更新(契约 v1.0.1 §2)。
// v1.0.3 §5 解耦:notReady 复合门控拆分——historyReady(仅门历史统计:今日未加载
// 不得阻止实时吞吐)、liveStale/连接/离线各门实时指标(live 暂不可用不得隐藏今日累计);
// 硬件独立判定(HardwareSummary 按 hardwareStale)。
// 生成吞吐(契约 v1.0.3 §2/§3,读 store.live.decode_tok_s,与环最新非 nil 点同源):
// 生成中→最新有效吞吐(ok);仅预填充→0+副标「预填充」(+预填充实际值);
// 在线确认空闲(completed)→0+副标「空闲」;引擎离线→「— 引擎离线」;
// 数据缺失/unavailable/采样停摆→「—」(不得伪装空闲);SSE 断开→「— 已断开」。
// 移动(<768):2×2+1,最后一列(今日请求数)占满整行。
// 数字:Token 紧凑档 + title 完整千分位值;请求次数千分位整数;绝不出 undefined/NaN。
import { computed } from 'vue'
import StatLine from '@/components/StatLine.vue'
import { formatExactInteger, formatTokenUsage } from '@/utils/format'
import { useFreshness } from '@/composables/useFreshness'
import { useOverviewData } from './useOverviewData'
import CompletenessBadge from './CompletenessBadge.vue'
import { resolveThroughputKpi } from './throughputKpi'

const { today, live, engineOnline, streamConnected, statsIncomplete } = useOverviewData()
const { liveStale } = useFreshness()

/** 历史统计门控(契约 v1.0.3 §5):仅判 today 是否已加载——与引擎在线/采样状态无关,
 *  引擎离线不得抹掉已持久化的今日统计。 */
const historyReady = computed(() => today.value !== null)

function tok(value: number | null | undefined): { value: string; title: string } {
  if (!historyReady.value || value === null || value === undefined) {
    return { value: '—', title: '' }
  }
  return { value: formatTokenUsage(value), title: formatExactInteger(value) }
}

const totalTok = computed(() => tok(today.value?.total_tokens))
const inputTok = computed(() => tok(today.value?.input_tokens))
const outputTok = computed(() => tok(today.value?.output_tokens))
/** 今日请求数:计数语义 → 千分位整数,不走 Token 紧凑档。 */
const requestCount = computed(() =>
  historyReady.value ? formatExactInteger(today.value?.request_count) : '—',
)

/** 生成吞吐(契约 v1.0.3 §2/§3):状态语义判定纯函数化(throughputKpi.resolveThroughputKpi,
 *  可单测);各门控独立——today 未加载不阻塞本列,live 暂不可用不影响今日累计(Token 列)。 */
const speed = computed(() =>
  resolveThroughputKpi({
    streamConnected: streamConnected.value,
    engineOnline: engineOnline.value,
    live: live.value,
    liveStale: liveStale.value,
  }),
)
</script>

<template>
  <section class="today-summary">
    <div v-if="statsIncomplete" class="ts-badge">
      <CompletenessBadge />
    </div>
    <div class="ts-grid">
      <div class="ts-cell" :title="totalTok.title || undefined">
        <StatLine label="今日用量" :value="totalTok.value" unit="Token" />
      </div>
      <div class="ts-cell" :title="inputTok.title || undefined">
        <StatLine label="输入" :value="inputTok.value" unit="Token" />
      </div>
      <div class="ts-cell" :title="outputTok.title || undefined">
        <StatLine label="输出" :value="outputTok.value" unit="Token" />
      </div>
      <div class="ts-cell">
        <StatLine label="生成吞吐" :value="speed.value" :tone="speed.tone" :sub="speed.sub || undefined" />
      </div>
      <div class="ts-cell ts-cell-last">
        <StatLine label="今日请求数" :value="requestCount" />
      </div>
    </div>
  </section>
</template>

<style scoped>
.today-summary {
  min-width: 0;
}

.ts-badge {
  display: flex;
  justify-content: flex-end;
  margin-bottom: var(--sp-2);
}

/* 横向五列,列间 1px 竖细分割线(design-system §5);轨道 minmax(0,1fr) 防溢出 */
.ts-grid {
  display: grid;
  grid-template-columns: repeat(5, minmax(0, 1fr));
  padding: 16px 0;
  min-width: 0;
}

.ts-cell {
  min-width: 0;
  padding: 0 var(--sp-4);
}

.ts-cell + .ts-cell {
  border-left: 1px solid var(--border);
}

.ts-cell:first-child {
  padding-left: 0;
}

.ts-cell-last {
  padding-right: 0;
}

/* 移动(<768):2×2+1,最后一列占满整行;竖分割线改横分割线 */
@media (max-width: 767px) {
  .ts-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    row-gap: var(--sp-3);
  }

  .ts-cell {
    padding: 0 var(--sp-3);
  }

  .ts-cell:nth-child(odd) {
    padding-left: 0;
    border-left: none;
  }

  .ts-cell-last {
    grid-column: 1 / -1;
    border-left: none;
    border-top: 1px solid var(--border);
    padding: var(--sp-3) 0 0;
  }
}
</style>
