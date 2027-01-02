<script setup lang="ts">
// GPU Section:每 GPU 一个 Section(父级 v-for 渲染 N 张,key 优先 UUID)。
// 三层结构:
//   第一层核心:GPU 利用率/显存占用率/GPU 温度/GPU 功耗——显存主显「已用 / 总量」成对
//     (formatMemRatio,如 31.49 / 32 GiB)+ 辅助占用率百分比(98.41%);
//   第二层次要:核心频率/显存频率/显存控制器利用率/风扇转速/性能状态/可用显存;
//   第三层静态详情:UUID/PCI 总线/驱动版本,默认折叠(「详情」入口展开);
//     驱动版本收纳于折叠内,多卡相同驱动不每卡重复占空间。
// 两个显存指标明确区分:显存占用率 = 容量口径(已用/总量);
// 显存控制器利用率 = NVML mem_util(读写带宽活动占比,与容量无关)。
// 缺失值统一「—」+ title 提示不可用原因(不渲染「TCC 模式无风扇传感器」类推断文案行);
// 单卡 error → 红字错误行承载原因,格子不再重复。
// 标题「GPU N · 型号」(长名单行截断 + title)+ 驱动模式标识(TCC/WDDM)。
// 双图表并排:利用率 % | 显存占用率 %(直折线,时间范围由页面顶部统一控制,缺口断线不补 0)。
// 字段由父级 store.system 响应式驱动。
import { computed, ref } from 'vue'
import Panel from '@/components/ui/Panel.vue'
import Badge from '@/components/Badge.vue'
import KVRow from '@/components/KVRow.vue'
import MetricGrid from '@/components/ui/MetricGrid.vue'
import MetricTile from '@/components/ui/MetricTile.vue'
import MiniTrend from './MiniTrend.vue'
import {
  formatFrequency,
  formatMemFromMB,
  formatMemRatio,
  formatPercent,
  formatPower,
  fmtTempC,
  NA,
} from './na-format'
import type { TrendWindow } from './trend-utils'
import type { GPUStatus, SystemStatus } from '@/api/types'

// stale:硬件采集新鲜度过期 → 实时动态值全部「—」,静态身份/历史曲线保留。
const props = withDefaults(
  defineProps<{ gpu: GPUStatus; system: SystemStatus; stale?: boolean; win: TrendWindow }>(),
  { stale: false },
)
const isStale = computed(() => props.stale)

/** 标题:GPU N · 真实名称(从数据读,不写死)。 */
const fullTitle = computed(() => `GPU ${props.gpu.index} · ${props.gpu.name ?? NA}`)

/** 显存占用率(容量口径,与显存控制器利用率 mem_util 相异):后端 mem_percent 优先,
 *  缺失→used/total 派生;任一不可得→null。 */
const memPercent = computed<number | null>(() => {
  const g = props.gpu
  if (g.mem_percent != null && Number.isFinite(g.mem_percent)) return g.mem_percent
  const u = g.mem_used_mb
  const t = g.mem_total_mb
  if (u != null && t != null && t > 0) return (u / t) * 100
  return null
})

/** 第三层静态详情折叠开关(默认折叠)。 */
const showDetails = ref(false)

interface CoreTile {
  label: string
  value: string
  /** 辅助行文本(显存占用率);空不渲染。 */
  aux?: string
  /** 值为「—」时的不可用原因(title 提示;缺失不伪造数值)。 */
  naTitle?: string
  /** 指标口径提示(title;naTitle 优先)。 */
  hint?: string
  /** 细进度条(利用率/显存):0–100;null → 空条。 */
  bar?: number | null
}

/** 第一层核心指标(4 项):移动端两列(MetricGrid sm-cols=2)。 */
const coreTiles = computed<CoreTile[]>(() => {
  const g = props.gpu
  // 新鲜度门控:过期 → 动态值一律「—」(沿用不可得语汇,不新增标签)。
  const dv = (s: string): string => (isStale.value ? NA : s)
  return [
    {
      label: 'GPU 利用率',
      value: dv(formatPercent(g.util)),
      naTitle: g.util == null ? '利用率数据不可得' : undefined,
      bar: isStale.value || g.util == null ? null : Math.max(0, Math.min(100, g.util)),
    },
    {
      label: '显存占用率',
      value: dv(formatMemRatio(g.mem_used_mb, g.mem_total_mb)),
      aux: isStale.value || memPercent.value == null ? undefined : formatPercent(memPercent.value),
      naTitle: g.mem_used_mb == null ? '显存数据不可得' : undefined,
      hint: '已用显存容量占总量的比例',
      bar: isStale.value || memPercent.value == null ? null : memPercent.value,
    },
    {
      label: 'GPU 温度',
      value: dv(fmtTempC(g.temp_c)),
      naTitle: g.temp_c == null ? '温度数据不可得' : undefined,
    },
    {
      label: 'GPU 功耗',
      value: dv(formatPower(g.power_w)),
      naTitle: g.power_w == null ? '无功率传感器' : undefined,
    },
  ]
})

interface Param {
  label: string
  value: string
  /** 值为「—」时的不可用原因(title 提示)。 */
  naTitle?: string
  /** 指标口径提示(title;naTitle 优先)。 */
  hint?: string
}

/** 第二层次要参数(6 项):缺失统一「—」+ title 原因(TCC 风扇/功率传感器等具体原因入提示)。
 *  频率语义:采集层已将活动 GPU 的瞬时 0 MHz 视为无效采样置 null(0 对活动 GPU 永非真实
 *  时钟);展示层直通——null → 「—」,真实 0 → 「0 MHz」,不伪造、不静默吞 0。 */
const params = computed<Param[]>(() => {
  const g = props.gpu
  const dv = (s: string): string => (isStale.value ? NA : s)
  return [
    {
      label: '核心频率',
      value: dv(formatFrequency(g.core_clock_mhz)),
      naTitle: g.core_clock_mhz == null ? '频率数据不可得' : undefined,
    },
    {
      label: '显存频率',
      value: dv(formatFrequency(g.mem_clock_mhz)),
      naTitle: g.mem_clock_mhz == null ? '频率数据不可得' : undefined,
    },
    {
      label: '显存控制器利用率',
      value: dv(formatPercent(g.mem_util)),
      naTitle: g.mem_util == null ? '控制器利用率数据不可得' : undefined,
      hint: '显存读写带宽的活动占比(与容量占用无关)',
    },
    {
      label: '风扇转速',
      value: dv(formatPercent(g.fan_percent)),
      naTitle:
        g.fan_percent == null
          ? g.driver_mode === 'TCC'
            ? 'TCC 模式无风扇传感器'
            : '风扇数据不可得'
          : undefined,
    },
    {
      label: '性能状态',
      value: g.perf_state ?? NA,
      naTitle: g.perf_state == null ? '性能状态不可得' : undefined,
    },
    {
      label: '可用显存',
      value: dv(formatMemFromMB(g.mem_free_mb)),
      naTitle: g.mem_free_mb == null ? '可用显存数据不可得' : undefined,
    },
  ]
})
</script>

<template>
  <Panel>
    <!-- 标题:GPU N · 真实名称(长名单行截断 + title 完整值)+ 驱动模式标识 -->
    <div class="gpu-head">
      <h2 class="gpu-title clip" :title="fullTitle">{{ fullTitle }}</h2>
      <Badge v-if="gpu.driver_mode" tone="neutral" :text="gpu.driver_mode" />
    </div>

    <!-- 单卡错误态(故障隔离):红字一行,其余卡不受影响 -->
    <p v-if="gpu.error" class="gpu-error" :title="gpu.error">{{ gpu.error }}</p>

    <!-- 第一层:核心指标(与 CPU/内存 Section 同一 MetricTile 视觉风格;移动两列;
         利用率/显存附细进度条——4px、圆角、蓝/橙水位,不过粗不过鲜艳) -->
    <MetricGrid :cols="{ wide: 4, medium: 4, mobile: 2 }">
      <MetricTile
        v-for="t in coreTiles"
        :key="t.label"
        :label="t.label"
        :value="t.value"
        emphasis="primary"
        :title="t.naTitle ?? t.hint"
      >
        <span v-if="t.aux" class="core-aux tnum">{{ t.aux }}</span>
        <div v-if="t.bar !== undefined" class="tile-bar" aria-hidden="true">
          <div
            class="tile-bar-fill"
            :class="{ warn: (t.bar ?? 0) > 90 }"
            :style="{ width: (t.bar ?? 0) + '%' }"
          />
        </div>
      </MetricTile>
    </MetricGrid>

    <!-- 第二层:次要参数(桌面 6 列单行 / 平板 3 列 / 移动 2 列,全断点整除) -->
    <div class="param-grid">
      <div v-for="pm in params" :key="pm.label" class="param-cell" :title="pm.naTitle ?? pm.hint">
        <span class="param-label">{{ pm.label }}</span>
        <span class="param-value tnum">{{ pm.value }}</span>
      </div>
    </div>

    <!-- 第四层:设备详情(UUID/PCI 总线/驱动版本)+ 历史趋势,默认折叠 -->
    <div class="gpu-details">
      <button
        type="button"
        class="details-toggle"
        :aria-expanded="showDetails"
        @click="showDetails = !showDetails"
      >
        设备详情与历史趋势
        <span class="chevron" :class="{ open: showDetails }">▾</span>
      </button>
      <div v-if="showDetails" class="details-body">
        <KVRow label="UUID" :value="gpu.uuid ?? NA" />
        <KVRow label="PCI 总线" :value="gpu.pci_bus_id ?? NA" />
        <KVRow label="驱动版本" :value="gpu.driver_version ?? NA" />
        <!-- 双图表并排:利用率 % | 显存占用率 %(时间范围由页面顶部统一控制;缺口断线不补 0) -->
        <div class="charts">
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
  /* 与 Panel 标题→内容间距一致(--sp-3),三类卡片标题处理统一 */
  margin-bottom: var(--sp-3);
}
.gpu-title {
  font-size: var(--title-module);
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
/* 参数网格:容器驱动列数(任务书 §响应式)——flex wrap + 项最小宽 160px,
   宽屏自然 6 列单行、宽度收敛时自动 3→2 列,不靠固定媒体查询改列数;
   项内 label/value 基线对齐,放不下时值换行不挤压标签。 */
.param-grid {
  display: flex;
  flex-wrap: wrap;
  gap: var(--sp-3) var(--sp-4);
  margin-top: var(--sp-4);
  min-width: 0;
}
.param-cell {
  flex: 1 1 160px;
  min-width: 160px;
  max-width: 100%;
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 0 var(--sp-2);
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
/* 核心指标细进度条:4px 圆角,track=bg-subtle;>90% 橙水位,其余品牌蓝 */
.tile-bar {
  margin-top: var(--sp-2);
  height: 4px;
  border-radius: 2px;
  background: var(--bg-subtle);
  overflow: hidden;
  min-width: 0;
}
.tile-bar-fill {
  height: 100%;
  border-radius: 2px;
  background: var(--brand);
  transition: width 200ms;
}
.tile-bar-fill.warn {
  background: var(--warn-bar);
}

/* 核心指标辅助行(显存占用率 %):值下方 12.5px text-3 */
.core-aux {
  flex-basis: 100%;
  margin-top: var(--sp-1);
  font-size: var(--fs-aux);
  color: var(--text-3);
  min-width: 0;
}
/* 第三层:静态详情折叠入口 */
.gpu-details {
  margin-top: var(--sp-4);
  min-width: 0;
}
.details-toggle {
  display: inline-flex;
  align-items: center;
  gap: var(--sp-1);
  border: none;
  background: transparent;
  color: var(--brand);
  font-size: var(--fs-aux);
  cursor: pointer;
  padding: var(--sp-1) 0;
  min-height: var(--ctl-h); /* 控件统一高 */
}
.details-toggle:hover {
  text-decoration: underline;
}
.chevron {
  display: inline-block;
  transition: transform 150ms;
}
.chevron.open {
  transform: rotate(180deg);
}
.details-body {
  margin-top: var(--sp-2);
  min-width: 0;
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
  margin-bottom: var(--sp-1);
}
@media (max-width: 767px) {
  .param-grid {
    gap: var(--sp-3);
  }
  /* 移动:双图表上下堆叠(320px 视口单图全宽) */
  .charts-row {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
