<script setup lang="ts">
// CPU Section:名称(ellipsis+title;sockets/cores/threads 一律从数据读)
// + 处理器/物理核心/逻辑处理器磁贴 + 使用率 ProgressBar + 趋势图(缺口断线不补 0)。
// 不可得 → 「—」(不伪造 0、不附加解释);CPU 子系统采样失败时在指标位置给出简洁异常态。
// 时间范围由页面顶部统一控制。字段由父级 store.system 响应式驱动。
import { computed } from 'vue'
import Panel from '@/components/ui/Panel.vue'
import ProgressBar from '@/components/ui/ProgressBar.vue'
import MetricGrid from '@/components/ui/MetricGrid.vue'
import MetricTile from '@/components/ui/MetricTile.vue'
import MiniTrend from './MiniTrend.vue'
import { formatExactInteger, formatPercent, NA } from './na-format'
import type { TrendWindow } from './trend-utils'
import type { SystemStatus } from '@/api/types'

// stale:硬件采集新鲜度过期 → 使用率实时值「—」;静态核心/线程数保留。
const props = withDefaults(
  defineProps<{ system: SystemStatus; stale?: boolean; win: TrendWindow }>(),
  { stale: false },
)

const cpu = computed(() => props.system.cpu)

// CPU 子系统采样失败(status.cpu_ok=false)→ 指标位置简洁异常态(不伪造数值)。
const cpuFailed = computed(() => props.system.status?.cpu_ok === false)

const tiles = computed(() => [
  // sockets=插槽/封装数:标签明确化,避免「处理器 2」歧义(审查 R1-4)
  { label: '处理器插槽', value: formatExactInteger(cpu.value.sockets) },
  { label: '物理核心', value: formatExactInteger(cpu.value.cores) },
  { label: '逻辑处理器', value: formatExactInteger(cpu.value.threads) },
])
</script>

<template>
  <Panel title="CPU">
    <div class="cpu-body">
      <div class="cpu-name clip" :title="cpu.name ?? undefined">{{ cpu.name ?? NA }}</div>

      <MetricGrid :cols="3" :md-cols="3" :sm-cols="3">
        <MetricTile v-for="t in tiles" :key="t.label" :label="t.label" :value="t.value" />
      </MetricGrid>

      <div class="bar-wrap">
        <ProgressBar
          label="使用率"
          :value-text="props.stale ? '—' : formatPercent(cpu.percent)"
          :percent="props.stale ? null : cpu.percent"
        />
        <div v-if="cpuFailed" class="tile-note">CPU 数据采样失败</div>
      </div>

      <!-- 趋势图:直折线(缺口断线不补 0);时间范围由页面顶部统一控制 -->
      <div class="charts">
        <div class="charts-title">历史趋势</div>
        <MiniTrend :system="system" metric="cpu" :win="win" name="CPU 使用率" color-key="decode" />
      </div>
    </div>
  </Panel>
</template>

<style scoped>
.cpu-body {
  display: flex;
  flex-direction: column;
  gap: var(--sp-4);
  min-width: 0;
}
/* 长 CPU 名称(如「Intel(R) Xeon(R) Platinum 8168 CPU @ 2.70GHz」)单行省略
   + title 完整值(.clip 全局白名单,必须配 title) */
.cpu-name {
  font-size: var(--fs-body);
  color: var(--text-1);
  min-width: 0;
}
.bar-wrap {
  display: flex;
  flex-direction: column;
  gap: var(--sp-1);
  min-width: 0;
}
.charts {
  min-width: 0;
}
.charts-title {
  font-size: var(--fs-aux);
  color: var(--text-2);
  margin-bottom: var(--sp-2);
}
/* 异常态小字(text-3;CPU 数据采样失败等) */
.tile-note {
  font-size: var(--fs-aux);
  line-height: 1.3;
  color: var(--text-3);
  overflow-wrap: anywhere;
}
</style>
