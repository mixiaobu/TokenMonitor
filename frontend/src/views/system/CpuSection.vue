<script setup lang="ts">
// CPU Section — design-system §5.3:名称(ellipsis+title;sockets/cores/threads 一律从数据读)
// + 处理器/核心/线程磁贴 + 使用率 ProgressBar + 180px 趋势图(缺口断线不补 0)。
// 使用率首采样无前值→null→「—」+ 原因小字(绝不补 0)。字段由父级 store.system 响应式驱动。
import { computed, ref } from 'vue'
import Panel from '@/components/ui/Panel.vue'
import ProgressBar from '@/components/ui/ProgressBar.vue'
import MetricGrid from '@/components/ui/MetricGrid.vue'
import MetricTile from '@/components/ui/MetricTile.vue'
import SegmentedControl from '@/components/ui/SegmentedControl.vue'
import MiniTrend from './MiniTrend.vue'
import { formatExactInteger, formatPercent, NA } from './na-format'
import { WINDOW_OPTIONS, type TrendWindow } from './trend-utils'
import type { SystemStatus } from '@/api/types'

// stale:硬件采集新鲜度过期(契约 v1.0.2 §7)→ 使用率实时值「—」;静态核心/线程数保留。
const props = withDefaults(defineProps<{ system: SystemStatus; stale?: boolean }>(), { stale: false })

const cpu = computed(() => props.system.cpu)

// ---- 窗口分段 ----
const win = ref<TrendWindow>('15m')
function onWin(v: string | number): void {
  if (v === '5m' || v === '15m' || v === '1h') win.value = v
}

const tiles = computed(() => [
  { label: '处理器', value: formatExactInteger(cpu.value.sockets), note: cpu.value.sockets == null ? '不可得' : undefined },
  { label: '核心数', value: formatExactInteger(cpu.value.cores), note: cpu.value.cores == null ? '不可得' : undefined },
  { label: '线程数', value: formatExactInteger(cpu.value.threads), note: cpu.value.threads == null ? '不可得' : undefined },
])

/** 使用率 null 原因:首采样无前值→ 小字说明,不伪造 0。 */
const percentNote = computed(() =>
  cpu.value.percent == null && !props.stale ? '首采样无前值' : undefined,
)
</script>

<template>
  <Panel title="CPU">
    <div class="cpu-body">
      <div class="cpu-name clip" :title="cpu.name ?? undefined">{{ cpu.name ?? NA }}</div>

      <MetricGrid :cols="3" :md-cols="3" :sm-cols="3">
        <MetricTile v-for="t in tiles" :key="t.label" :label="t.label" :value="t.value">
          <div v-if="t.note" class="tile-note">{{ t.note }}</div>
        </MetricTile>
      </MetricGrid>

      <div class="bar-wrap">
        <ProgressBar
          label="使用率"
          :value-text="props.stale ? '—' : formatPercent(cpu.percent)"
          :percent="props.stale ? null : cpu.percent"
        />
        <div v-if="percentNote" class="tile-note">{{ percentNote }}</div>
      </div>

      <!-- 趋势图:180px 直折线(缺口断线不补 0);窗口分段 5m/15m/1h -->
      <div class="charts">
        <div class="charts-head">
          <span class="charts-title">历史趋势</span>
          <SegmentedControl
            :options="WINDOW_OPTIONS"
            :model-value="win"
            aria-label="历史时间窗口"
            @update:model-value="onWin"
          />
        </div>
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
   + title 完整值(§4/§7;.clip 全局白名单,必须配 title) */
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
.charts-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sp-2) var(--sp-3);
  flex-wrap: wrap; /* 窄屏自动换行,禁止溢出 */
  min-width: 0;
  margin-bottom: var(--sp-2);
}
.charts-title {
  font-size: var(--fs-aux);
  color: var(--text-2);
}
/* null 原因小字(12px text-3;首采样无前值等) */
.tile-note {
  font-size: var(--fs-aux);
  line-height: 1.3;
  color: var(--text-3);
  overflow-wrap: anywhere;
}
</style>
