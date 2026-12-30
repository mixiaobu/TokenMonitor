<script setup lang="ts">
// 内存 Section — design-system §5.4:总量/已用/可用/使用率四磁贴(*_mb 按 MiB 处理,
// 1024 进位)+ 使用率 ProgressBar + 180px 趋势图(缺口断线不补 0)。null → 「—」;
// 契约 MemStatus 无 swap 字段 → 不渲染 swap。字段由父级 store.system 响应式驱动。
import { computed, ref } from 'vue'
import Panel from '@/components/ui/Panel.vue'
import ProgressBar from '@/components/ui/ProgressBar.vue'
import MetricGrid from '@/components/ui/MetricGrid.vue'
import MetricTile from '@/components/ui/MetricTile.vue'
import SegmentedControl from '@/components/ui/SegmentedControl.vue'
import MiniTrend from './MiniTrend.vue'
import { formatMemFromMB, formatPercent } from './na-format'
import { WINDOW_OPTIONS, type TrendWindow } from './trend-utils'
import type { SystemStatus } from '@/api/types'

// stale:硬件采集新鲜度过期(契约 v1.0.2 §7)→ 已用/使用率实时值「—」;总量/可用保留。
const props = withDefaults(defineProps<{ system: SystemStatus; stale?: boolean }>(), { stale: false })

const mem = computed(() => props.system.mem)

// ---- 窗口分段 ----
const win = ref<TrendWindow>('15m')
function onWin(v: string | number): void {
  if (v === '5m' || v === '15m' || v === '1h') win.value = v
}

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
</style>
