<script setup lang="ts">
// 硬件概况 — design-system §5(4):每块明确命名与标签。
// 每 GPU:名称行 + 利用率 ProgressBar + 显存 ProgressBar(成对统一单位)+ 温度;GPU 间 1px 分割。
// CPU(名称 ellipsis+title / 核心线程 / 利用率条)、内存(名称 + 已用成对条)。
// null → 「—」(不可得字段不显示伪值;风扇等详情在系统页)。
// 术语(契约 v1.0.3 §6):硬件概况/GPU 温度/物理核心/逻辑处理器。
// 头部 actions 硬件采集状态点随 SSE system 事件的 system.status 更新;
// 硬件采集独立于 Basalt 引擎——引擎离线时本卡片照常更新。
// 显存条占比优先后端 mem_percent(容量口径),缺失→used/total 派生。
// 显存条 v1.0.5(契约 §9):默认品牌色——高占用(≥95%)不渲染严重告警,仅明确异常用警告色;
// 值文本保留精确数据:formatMemRatio「31.49 / 32 GiB」+ 辅助百分比。
// 新鲜度(契约 v1.0.2 §7):硬件采集停摆超阈值 → 实时动态值(利用率/显存/温度)「—」,
// 核心数/线程数等静态信息与历史曲线不受影响。
// 全部字段由 store.system 响应式驱动(SSE system/snapshot 事件)。
import { computed } from 'vue'
import Panel from '@/components/ui/Panel.vue'
import ProgressBar from '@/components/ui/ProgressBar.vue'
import StatusDot from '@/components/StatusDot.vue'
import { formatMemRatio, formatPercent, fmtTempC } from '@/utils/format'
import { useFreshness } from '@/composables/useFreshness'
import { useOverviewData } from './useOverviewData'

const { system, status } = useOverviewData()
const { hardwareStale } = useFreshness()

/** 新鲜度门控:过期 → 动态值「—」/条留空;未过期 → 原格式化。 */
function pctText(v: number | null | undefined): string {
  return hardwareStale.value ? '—' : formatPercent(v)
}
function memText(used: number | null | undefined, total: number | null | undefined): string {
  return hardwareStale.value ? '—' : formatMemRatio(used, total)
}
/** 显存值文本:精确成对数据(formatMemRatio「31.49 / 32 GiB」)+ 辅助百分比(契约 §9)。
 *  高占用不另渲染告警——条色默认品牌色(tone=brand),仅文本/条如实呈现占比。 */
function memValueWithPct(
  used: number | null | undefined,
  total: number | null | undefined,
  pct: number | null,
): string {
  const ratio = memText(used, total)
  if (ratio === '—') return '—'
  return pct === null ? ratio : `${ratio} · ${formatPercent(pct)}`
}
function pctOrNull(v: number | null | undefined): number | null {
  return hardwareStale.value ? null : (v ?? null)
}

// ---- 硬件采集状态点(§4 SystemStatus.status;demo/旧后端→nil→不渲染)----
const hwStatus = computed(() => system.value?.status ?? null)
const hwDotState = computed<'online' | 'warn' | 'offline' | 'idle'>(() => {
  const st = hwStatus.value
  if (!st) return 'idle'
  const oks = [st.nvml_available, st.cpu_ok, st.mem_ok].filter(Boolean).length
  if (oks === 3) return 'online'
  if (oks > 0) return 'warn'
  return 'offline'
})
const hwDotTitle = computed(() => {
  const st = hwStatus.value
  if (!st) return '硬件采集状态未上报'
  const parts = [
    `GPU 采集:${st.nvml_available ? '正常' : 'NVML 不可用'}`,
    `CPU:${st.cpu_ok ? '正常' : '失败'}`,
    `内存:${st.mem_ok ? '正常' : '失败'}`,
  ]
  if (st.last_error) parts.push(`最近错误:${st.last_error}`)
  return parts.join(' · ')
})

/** 比率 → 0–100 百分比;不可得 → null(条留空、valueText「—」)。 */
function ratioPercent(used: number | null | undefined, total: number | null | undefined): number | null {
  if (used === null || used === undefined || !Number.isFinite(used)) return null
  if (total === null || total === undefined || !Number.isFinite(total) || total <= 0) return null
  return Math.max(0, Math.min(100, (used / total) * 100))
}

function utilPercent(v: number | null | undefined): number | null {
  if (v === null || v === undefined || !Number.isFinite(v)) return null
  return Math.max(0, Math.min(100, v))
}

const cpuName = computed(() => {
  const name = system.value?.cpu.name
  return name ? `CPU · ${name}` : 'CPU'
})

const cpuSub = computed(() => {
  const c = system.value?.cpu
  if (!c) return '—'
  const parts: string[] = []
  if (c.cores !== null && c.cores !== undefined) parts.push(`${c.cores} 物理核心`)
  if (c.threads !== null && c.threads !== undefined) parts.push(`${c.threads} 逻辑处理器`)
  return parts.length ? parts.join(' · ') : '—'
})

function gpuTitle(gpu: { index: number; name: string | null }): string {
  return gpu.name ? `GPU ${gpu.index} · ${gpu.name}` : `GPU ${gpu.index}`
}

/** 显存条占比(§D5 容量口径):后端 mem_percent 优先,缺失→used/total 派生;均不可得→null。 */
function gpuMemPercent(gpu: {
  mem_percent?: number | null
  mem_used_mb?: number | null
  mem_total_mb?: number | null
}): number | null {
  if (gpu.mem_percent != null && Number.isFinite(gpu.mem_percent)) {
    return Math.max(0, Math.min(100, gpu.mem_percent))
  }
  return ratioPercent(gpu.mem_used_mb, gpu.mem_total_mb)
}

const loadingSkeleton = computed(() => status.value === 'loading' && !system.value)
</script>

<template>
  <Panel :title="'硬件概况'">
    <template #actions>
      <!-- 硬件采集状态点:SSE system.status 驱动(§D12:引擎离线也更新)。
           status nil(demo 模式/旧后端/尚未上报)→ 不渲染,不伪造状态(§D3)。 -->
      <span v-if="hwStatus" class="hw-dot" :title="hwDotTitle">
        <StatusDot :state="hwDotState" />
      </span>
    </template>
    <!-- 加载骨架(静态块,无循环动画) -->
    <div v-if="loadingSkeleton" class="hw-skeleton" aria-hidden="true">
      <div class="sk-line w60"></div>
      <div class="sk-bar"></div>
      <div class="sk-bar w80"></div>
      <div class="sk-line w40"></div>
      <div class="sk-line w60"></div>
      <div class="sk-bar"></div>
    </div>

    <p v-else-if="!system" class="hw-none">暂无硬件数据</p>

    <template v-else>
      <!-- GPU:每卡一块,GPU 间 1px 分割;key 优先 UUID(§D4 身份主键) -->
      <div v-for="gpu in system.gpus" :key="gpu.uuid ?? `idx-${gpu.index}`" class="hw-item">
        <div class="hw-name" :title="gpuTitle(gpu)">{{ gpuTitle(gpu) }}</div>
        <ProgressBar
          label="利用率"
          :value-text="pctText(gpu.util)"
          :percent="utilPercent(pctOrNull(gpu.util))"
          tone="auto"
        />
        <ProgressBar
          label="显存"
          :value-text="memValueWithPct(gpu.mem_used_mb, gpu.mem_total_mb, gpuMemPercent(gpu))"
          :percent="hardwareStale ? null : gpuMemPercent(gpu)"
          tone="brand"
        />
        <!-- 温度:文本行(12px text-3,design-system §5(4));不可得 →「GPU 温度 —」 -->
        <div class="hw-temp tnum">GPU 温度 {{ fmtTempC(hardwareStale ? null : gpu.temp_c) }}</div>
      </div>
      <p v-if="system.gpus.length === 0" class="hw-none">未检测到 GPU</p>

      <!-- CPU -->
      <div class="hw-item">
        <div class="hw-name" :title="system.cpu.name ?? undefined">{{ cpuName }}</div>
        <div class="hw-sub tnum">{{ cpuSub }}</div>
        <ProgressBar
          label="利用率"
          :value-text="pctText(system.cpu.percent)"
          :percent="utilPercent(pctOrNull(system.cpu.percent))"
          tone="auto"
        />
      </div>

      <!-- 内存(已用 / 总 GiB + 利用率条) -->
      <div class="hw-item">
        <div class="hw-name">内存</div>
        <ProgressBar
          label="已用"
          :value-text="memText(system.mem.used_mb, system.mem.total_mb)"
          :percent="ratioPercent(system.mem.used_mb, system.mem.total_mb)"
          tone="auto"
        />
      </div>
    </template>
  </Panel>
</template>

<style scoped>
/* 头部状态点容器:仅承载 title 提示,点本身 8px(StatusDot 契约) */
.hw-dot {
  display: inline-flex;
  align-items: center;
  min-width: 0;
}
.hw-item {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 12px 0;
  min-width: 0;
}
.hw-item + .hw-item {
  border-top: 1px solid var(--border);
}
.hw-item:first-child {
  padding-top: 0;
}
.hw-name {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-1);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}
.hw-sub {
  font-size: 12px;
  color: var(--text-3);
}
/* 温度文本行(12px text-3,design-system §5(4)) */
.hw-temp {
  font-size: 12px;
  color: var(--text-3);
}
.hw-none {
  margin: 0;
  padding: 12px 0;
  font-size: 12px;
  color: var(--text-3);
}
.tnum {
  font-variant-numeric: tabular-nums;
}

/* 加载骨架 */
.hw-skeleton {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px 0;
}
.sk-line,
.sk-bar {
  background: var(--bg-subtle);
  border-radius: 2px;
}
.sk-line {
  height: 13px;
}
.sk-bar {
  height: 4px;
}
.w40 {
  width: 40%;
}
.w60 {
  width: 60%;
}
.w80 {
  width: 80%;
}
</style>
