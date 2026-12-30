<script setup lang="ts">
// GPU Section — Phase 6 精修(design-system §5.2):
// 每 GPU 一个 Section(父级 v-for 渲染 N 张,key 优先 UUID,§D13 不硬编码卡数)。
// 标题「GPU N · 真实名称」(从数据读,长名单行截断 + title 完整值)+ TCC/WDDM Badge。
// 参数网格:桌面 6 列 KV 网格(非卡片),12 项 = §5.2 九项 + 带宽活动/显存空闲/性能状态
// (恰 6×2 整除);平板 3 列 / 移动 2 列,全断点无孤行。
// null → 「—」+ 原因小字(TCC 无风扇 / 无功率传感器 / 传感器不可得,§D6);
// 单卡 error → 红字错误行承载原因,格子不再重复(T400 无功率传感器 → error=null,
// 仅显「—」+「无功率传感器」,不显示错误,§D7)。
// 双图表并排:利用率 % | 显存使用率 %(180px 直折线,共用窗口分段 5m/15m/1h,
// 缺口断线不补 0,§D9)。UUID/PCI 总线 KVRow(长值截断 + title)。
import { computed, ref } from 'vue'
import Panel from '@/components/ui/Panel.vue'
import Badge from '@/components/Badge.vue'
import KVRow from '@/components/KVRow.vue'
import SegmentedControl from '@/components/ui/SegmentedControl.vue'
import MiniTrend from './MiniTrend.vue'
import { fmtGiB, fmtMHz, fmtPct, fmtTempC, fmtWatt, NA } from './na-format'
import { WINDOW_OPTIONS, type TrendWindow } from './trend-utils'
import type { GPUStatus, SystemStatus } from '@/api/types'

const props = defineProps<{ gpu: GPUStatus; system: SystemStatus }>()

// ---- 窗口分段(双图表共用一组,任务书 §7)----
const win = ref<TrendWindow>('15m')
function onWin(v: string | number): void {
  if (v === '5m' || v === '15m' || v === '1h') win.value = v
}

/** 标题:GPU N · 真实名称(从数据读,不写死,§5.2)。 */
const fullTitle = computed(() => `GPU ${props.gpu.index} · ${props.gpu.name ?? NA}`)

/** 显存容量占比(§D5,与带宽活动 mem_util 相异):后端 mem_percent 优先,
 *  缺失→used/total 派生;任一不可得→null。 */
const memPercent = computed<number | null>(() => {
  const g = props.gpu
  if (g.mem_percent != null && Number.isFinite(g.mem_percent)) return g.mem_percent
  const u = g.mem_used_mb
  const t = g.mem_total_mb
  if (u != null && t != null && t > 0) return (u / t) * 100
  return null
})

interface Param {
  label: string
  value: string
  note?: string
}

/** 参数格:值已是格式化字符串;null(「—」)→ 附原因小字(§D6:不伪造数值)。
 *  单卡 error 时错误行已承载完整原因,格子不重复 note(§D7)。 */
function p(label: string, value: string, kind: 'fan' | 'power' | 'generic' = 'generic'): Param {
  if (value !== NA || props.gpu.error) return { label, value }
  if (kind === 'fan' && props.gpu.driver_mode === 'TCC') return { label, value, note: 'TCC 模式无风扇传感器' }
  if (kind === 'power') return { label, value, note: '无功率传感器' }
  return { label, value, note: '传感器不可得' }
}

/** 参数网格 12 项:桌面 6 / 平板 3 / 移动 2 列,各断点整除。 */
const params = computed<Param[]>(() => {
  const g = props.gpu
  return [
    p('利用率', fmtPct(g.util)),
    p('显存已用', fmtGiB(g.mem_used_mb)),
    p('显存总量', fmtGiB(g.mem_total_mb)),
    p('显存率', fmtPct(memPercent.value)),
    p('核心温度', fmtTempC(g.temp_c)),
    p('核心频率', fmtMHz(g.core_clock_mhz)),
    p('显存频率', fmtMHz(g.mem_clock_mhz)),
    p('带宽活动', fmtPct(g.mem_util)),
    p('风扇', fmtPct(g.fan_percent), 'fan'),
    p('功耗', fmtWatt(g.power_w), 'power'),
    p('显存空闲', fmtGiB(g.mem_free_mb)),
    p('性能状态', g.perf_state ?? NA),
  ]
})
</script>

<template>
  <Panel>
    <!-- 标题:GPU N · 真实名称(长名单行截断 + title 完整值)+ 驱动模式徽章 -->
    <div class="gpu-head">
      <h2 class="gpu-title clip" :title="fullTitle">{{ fullTitle }}</h2>
      <Badge v-if="gpu.driver_mode" tone="neutral" :text="gpu.driver_mode" />
    </div>

    <!-- 单卡错误态(§D7 故障隔离):红字一行,其余卡不受影响 -->
    <p v-if="gpu.error" class="gpu-error" :title="gpu.error">{{ gpu.error }}</p>

    <!-- 身份区:UUID/PCI 总线,长值截断 + title 完整值 -->
    <div class="gpu-kv">
      <KVRow label="UUID" :value="gpu.uuid ?? NA" />
      <KVRow label="PCI 总线" :value="gpu.pci_bus_id ?? NA" />
    </div>

    <!-- 参数网格:桌面 6 列 KV 网格(非卡片);null → 「—」+ 原因小字 -->
    <div class="param-grid">
      <div v-for="pm in params" :key="pm.label" class="param-cell">
        <span class="param-label">{{ pm.label }}</span>
        <span class="param-value tnum">{{ pm.value }}</span>
        <span v-if="pm.note" class="param-note">{{ pm.note }}</span>
      </div>
    </div>

    <!-- 双图表并排:利用率 % | 显存使用率 %(共用窗口分段;缺口断线不补 0,§D9) -->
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
      <div class="charts-row">
        <div class="chart-cell">
          <div class="chart-caption">利用率</div>
          <MiniTrend
            :system="system"
            metric="gpu_util"
            :gpu-index="gpu.index"
            :win="win"
            name="GPU 利用率"
            color-key="decode"
          />
        </div>
        <div class="chart-cell">
          <div class="chart-caption">显存使用率</div>
          <MiniTrend
            :system="system"
            metric="gpu_mem"
            :gpu-index="gpu.index"
            :win="win"
            name="显存使用率"
            color-key="prefill"
          />
        </div>
      </div>
    </div>
  </Panel>
</template>

<style scoped>
.gpu-head {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  min-width: 0;
  margin-bottom: var(--sp-3);
}
.gpu-title {
  font-size: var(--fs-section);
  font-weight: 600;
  color: var(--text-1);
  flex: 0 1 auto;
  min-width: 0;
}
.gpu-error {
  margin: 0 0 var(--sp-3);
  font-size: var(--fs-aux);
  color: var(--danger);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-width: 0;
}
.gpu-kv {
  display: flex;
  flex-direction: column;
  min-width: 0;
  margin-bottom: var(--sp-3);
}
/* 参数网格:桌面 6 列(≥1024)/ 平板 3 列(768–1023)/ 移动 2 列(<768),全断点整除 */
.param-grid {
  display: grid;
  grid-template-columns: repeat(6, minmax(0, 1fr));
  gap: var(--sp-3) var(--sp-4);
  min-width: 0;
}
.param-cell {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 0 var(--sp-2);
  min-width: 0;
}
.param-label {
  font-size: var(--fs-aux);
  color: var(--text-2);
  white-space: nowrap;
}
.param-value {
  font-size: var(--fs-body);
  font-weight: 600;
  color: var(--text-1);
  min-width: 0;
  overflow-wrap: anywhere;
}
/* null 原因小字(「—」下方,12px text-3;不伪造数值,§D6) */
.param-note {
  flex-basis: 100%;
  font-size: var(--fs-aux);
  line-height: 1.3;
  color: var(--text-3);
  overflow-wrap: anywhere;
}
.charts {
  margin-top: var(--sp-4);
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
.charts-row {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: var(--sp-3) var(--sp-4);
  min-width: 0;
}
.chart-caption {
  font-size: var(--fs-aux);
  color: var(--text-2);
  margin-bottom: 4px;
}
@media (max-width: 1023px) {
  .param-grid {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }
}
@media (max-width: 767px) {
  .param-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: var(--sp-3);
  }
  /* 移动:双图表上下堆叠(320px 视口单图全宽) */
  .charts-row {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>