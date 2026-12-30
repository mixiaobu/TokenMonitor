<script setup lang="ts">
// 关键数据摘要 — design-system §5(2):横向五列,列间 1px 竖细分割线,padding 16px 0。
// 五列:今日 Token 总量 / 输入 / 输出 / 当前生成速度 / 今日请求数;每列 StatLine。
// 今日 Token 五件套由 store.today 响应式驱动,usage_updated 事件到达即更新(契约 v1.0.1 §2)。
// 生成速度 tone:生成中 ok;空闲(completed/unavailable)显示 0 + 副标「空闲」;
// 引擎离线→「— 引擎离线」;统计未就绪→「— 统计未就绪」;SSE 断开→「— 已断开」;等待/预填充→「—」+对应副标。
// 移动(<768):2×2+1,最后一列(今日请求数)占满整行。
// 数字:Token 紧凑档 + title 完整千分位值;请求次数千分位整数;绝不出 undefined/NaN。
import { computed } from 'vue'
import StatLine from '@/components/StatLine.vue'
import { formatExactInteger, formatThroughput, formatTokenUsage } from '@/utils/format'
import { useFreshness } from '@/composables/useFreshness'
import { useOverviewData } from './useOverviewData'
import CompletenessBadge from './CompletenessBadge.vue'

const { today, live, engineOnline, streamConnected, statsIncomplete } = useOverviewData()
const { engineStale } = useFreshness()

/** 统计未就绪(加载中/离线/未流式):Token 数字一律「—」。 */
const notReady = computed(() => !engineOnline.value || !live.value || !today.value)

function tok(value: number | null | undefined): { value: string; title: string } {
  if (notReady.value || value === null || value === undefined) {
    return { value: '—', title: '' }
  }
  return { value: formatTokenUsage(value), title: formatExactInteger(value) }
}

const totalTok = computed(() => tok(today.value?.total_tokens))
const inputTok = computed(() => tok(today.value?.input_tokens))
const outputTok = computed(() => tok(today.value?.output_tokens))
/** 今日请求数:计数语义 → 千分位整数,不走 Token 紧凑档。 */
const requestCount = computed(() => (notReady.value ? '—' : formatExactInteger(today.value?.request_count)))

/** 当前生成速度:生成中 ok 色;空闲 0+副标「空闲」;
 *  引擎数据停摆(新鲜度过期,契约 v1.0.2 §7)→ 实时速度「—」,历史累计保留;
 *  SSE 断开/离线/未就绪/等待/预填充 → 「—」+副标说明(断线时实时值不可用,历史 Token 保留)。 */
const speed = computed<{ value: string; tone: 'default' | 'ok'; sub: string }>(() => {
  if (!streamConnected.value) return { value: '—', tone: 'default', sub: '已断开' }
  if (!engineOnline.value) return { value: '—', tone: 'default', sub: '引擎离线' }
  if (!live.value || !today.value) return { value: '—', tone: 'default', sub: '统计未就绪' }
  // 引擎事件停摆超阈值(契约 §7):实时速度不可用 →「—」;历史累计不受影响。
  if (engineStale.value) return { value: '—', tone: 'default', sub: '' }
  const state = live.value.state
  if (state === 'decoding') {
    const v = live.value.decode_tok_s
    return { value: formatThroughput(v), tone: 'ok', sub: '' }
  }
  if (state === 'waiting') return { value: '—', tone: 'default', sub: '排队中' }
  if (state === 'prefill') return { value: '—', tone: 'default', sub: '预填充中' }
  if (state === 'disconnected') return { value: '—', tone: 'default', sub: '引擎已断开' }
  if (state === 'completed' || state === 'unavailable') {
    return { value: formatThroughput(0), tone: 'default', sub: '空闲' }
  }
  return { value: '—', tone: 'default', sub: '' }
})
</script>

<template>
  <section class="today-summary">
    <div v-if="statsIncomplete" class="ts-badge">
      <CompletenessBadge />
    </div>
    <div class="ts-grid">
      <div class="ts-cell" :title="totalTok.title || undefined">
        <StatLine label="今日 Token 总量" :value="totalTok.value" />
      </div>
      <div class="ts-cell" :title="inputTok.title || undefined">
        <StatLine label="输入" :value="inputTok.value" unit="Token" />
      </div>
      <div class="ts-cell" :title="outputTok.title || undefined">
        <StatLine label="输出" :value="outputTok.value" unit="Token" />
      </div>
      <div class="ts-cell">
        <StatLine label="当前生成速度" :value="speed.value" :tone="speed.tone" :sub="speed.sub || undefined" />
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
