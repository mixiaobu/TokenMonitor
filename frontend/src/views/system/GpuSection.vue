<script setup lang="ts">
// GPU Section:每 GPU 一个 Section(父级 v-for 渲染 N 张,key 优先 UUID,不硬编码卡数)。
// 标题「GPU N · 型号」(长名单行截断 + title)+ 驱动模式 Badge。
// 参数网格:桌面 6 列 / 平板 3 列 / 移动 2 列,全断点整除;
// null → 「—」(不反复解释;仅 TCC 无风扇 / 无功率传感器两类具体原因附小字);
// 单卡 error → 红字错误行承载原因,格子不再重复。
// 双图表并排:利用率 % | 显存占用率 %(180px 直折线,时间范围由页面顶部统一控制,缺口断线不补 0)。
// 身份区 KVRow:UUID / PCI总线 / 驱动(长值截断 + title)。字段由父级 store.system 响应式驱动。
import { computed } from 'vue'
import Panel from '@/components/ui/Panel.vue'
import Badge from '@/components/Badge.vue'
import KVRow from '@/components/KVRow.vue'
import MiniTrend from './MiniTrend.vue'
import { formatFrequency, formatMemFromMB, formatPercent, formatPower, fmtTempC, NA } from './na-format'
import type { TrendWindow } from './trend-utils'
import type { GPUStatus, SystemStatus } from '@/api/types'

// stale:硬件采集新鲜度过期 → 实时动态值全部「—」,静态身份/历史曲线保留。
const props = withDefaults(
  defineProps<{ gpu: GPUStatus; system: SystemStatus; stale?: boolean; win: TrendWindow }>(),
  { stale: false },
)
const isStale = computed(() => props.stale)

/** 标题:GPU N · 真实名称(从数据读,不写死,§5.2)。 */
const fullTitle = computed(() => `GPU ${props.gpu.index} · ${props.gpu.name ?? NA}`)

/** 显存占用率(容量口径,与显存读写利用率 mem_util 相异):后端 mem_percent 优先,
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

/** 参数格:值已是格式化字符串;null(「—」)→ 不伪造数值、不泛化解释;
 *  仅两类具体原因附小字(TCC 无风扇 / 无功率传感器)。
 *  单卡 error 时错误行已承载完整原因,格子不重复 note。 */
function p(label: string, value: string, kind: 'fan' | 'power' | 'generic' = 'generic'): Param {
  if (value !== NA || props.gpu.error) return { label, value }
  if (kind === 'fan' && props.gpu.driver_mode === 'TCC') return { label, value, note: 'TCC 模式无风扇传感器' }
  if (kind === 'power') return { label, value, note: '无功率传感器' }
  return { label, value }
}

/** 参数网格 12 项:桌面 6 / 平板 3 / 移动 2 列,各断点整除。
 *  术语按契约 §6 硬件部分:显存占用率/已用显存/总显存/可用显存/GPU温度/
 *  实时功率/风扇转速/显存读写利用率(NVML memory utilization,容量占用率与之相异)。 */
const params = computed<Param[]>(() => {
  const g = props.gpu
  // 新鲜度门控:过期 → 动态值一律「—」(沿用不可得语汇,不新增标签)。
  const dv = (s: string): string => (isStale.value ? NA : s)
  return [
    p('利用率', dv(formatPercent(g.util))),
    p('已用显存', dv(formatMemFromMB(g.mem_used_mb))),
    p('总显存', dv(formatMemFromMB(g.mem_total_mb))),
    p('显存占用率', dv(formatPercent(memPercent.value))),
    p('GPU温度', dv(fmtTempC(g.temp_c))),
    p('核心频率', dv(formatFrequency(g.core_clock_mhz))),
    p('显存频率', dv(formatFrequency(g.mem_clock_mhz))),
    p('显存读写利用率', dv(formatPercent(g.mem_util))),
    p('风扇转速', dv(formatPercent(g.fan_percent)), 'fan'),
    p('实时功率', dv(formatPower(g.power_w)), 'power'),
    p('可用显存', dv(formatMemFromMB(g.mem_free_mb))),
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

    <!-- 单卡错误态(故障隔离):红字一行,其余卡不受影响 -->
    <p v-if="gpu.error" class="gpu-error" :title="gpu.error">{{ gpu.error }}</p>

    <!-- 身份区:UUID/PCI 总线/驱动,长值截断 + title 完整值 -->
    <div class="gpu-kv">
      <KVRow label="UUID" :value="gpu.uuid ?? NA" />
      <KVRow label="PCI总线" :value="gpu.pci_bus_id ?? NA" />
      <KVRow label="驱动" :value="gpu.driver_version ?? NA" />
    </div>

    <!-- 参数网格:桌面 6 列 KV 网格(非卡片);null → 「—」 -->
    <div class="param-grid">
      <div v-for="pm in params" :key="pm.label" class="param-cell">
        <span class="param-label">{{ pm.label }}</span>
        <span class="param-value tnum">{{ pm.value }}</span>
        <span v-if="pm.note" class="param-note">{{ pm.note }}</span>
      </div>
    </div>

    <!-- 双图表并排:利用率 % | 显存占用率 %(时间范围由页面顶部统一控制;缺口断线不补 0) -->
    <div class="charts">
      <div class="charts-title">历史趋势</div>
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
          <div class="chart-caption">显存占用率</div>
          <MiniTrend
            :system="system"
            metric="gpu_mem"
            :gpu-index="gpu.index"
            :win="win"
            name="显存占用率"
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
.charts-title {
  font-size: var(--fs-aux);
  color: var(--text-2);
  margin-bottom: var(--sp-2);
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
