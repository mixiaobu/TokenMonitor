<script setup lang="ts">
// 内存 Section:总量/已用/可用/使用率四磁贴(*_mb 按 MiB 处理,1024 进位)
// + 使用率 ProgressBar + 180px 趋势图(缺口断线不补 0)。null → 「—」(不伪造、不解释);
// 内存子系统采样失败时在指标位置给出简洁异常态。MemStatus 无 swap 字段 → 不渲染 swap。
// 时间范围由页面顶部统一控制。字段由父级 store.system 响应式驱动。
import { computed } from 'vue'
import Panel from '@/components/ui/Panel.vue'
import ProgressBar from '@/components/ui/ProgressBar.vue'
import MetricGrid from '@/components/ui/MetricGrid.vue'
import MetricTile from '@/components/ui/MetricTile.vue'
import MiniTrend from './MiniTrend.vue'
import { formatMemFromMB, formatPercent } from './na-format'
import type { TrendWindow } from './trend-utils'
import type { SystemStatus } from '@/api/types'

// stale:硬件采集新鲜度过期 → 已用/使用率实时值「—」;总量/可用保留。
const props = withDefaults(
  defineProps<{ system: SystemStatus; stale?: boolean; win: TrendWindow }>(),
  { stale: false },
)

const mem = computed(() => props.system.mem)

// 内存子系统采样失败(status.mem_ok=false)→ 指标位置简洁异常态(不伪造数值)。
const memFailed = computed(() => props.system.status?.mem_ok === false)

const tiles = computed(() => [
  { label: '总量', value: formatMemFromMB(mem.value.total_mb) },
  { label: '已用', value: props.stale ? '—' : formatMemFromMB(mem.value.used_mb) },
  { label: '可用', value: formatMemFromMB(mem.value.available_mb) },
  { label: '使用率', value: props.stale ? '—' : formatPercent(mem.value.percent) },
])
</script>

<template>
  <Panel title="内存">
    <div class="mem-body">
      <MetricGrid :cols="4" :md-cols="4" :sm-cols="2">
        <MetricTile v-for="t in tiles" :key="t.label" :label="t.label" :value="t.value" />
      </MetricGrid>

      <ProgressBar
        label="使用率"
        :value-text="props.stale ? '—' : formatPercent(mem.percent)"
        :percent="props.stale ? null : mem.percent"
      />
      <div v-if="memFailed" class="mem-note">内存数据采样失败</div>

      <!-- 趋势图:180px 直折线(缺口断线不补 0);时间范围由页面顶部统一控制 -->
      <div class="charts">
        <div class="charts-title">历史趋势</div>
        <MiniTrend :system="system" metric="mem" :win="win" name="内存使用率" color-key="prefill" />
      </div>
    </div>
  </Panel>
</template>

<style scoped>
.mem-body {
  display: flex;
  flex-direction: column;
  gap: var(--sp-4);
  min-width: 0;
}
.mem-note {
  font-size: var(--fs-aux);
  line-height: 1.3;
  color: var(--text-3);
}
.charts {
  min-width: 0;
}
.charts-title {
  font-size: var(--fs-aux);
  color: var(--text-2);
  margin-bottom: var(--sp-2);
}
</style>
