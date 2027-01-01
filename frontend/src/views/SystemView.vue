<script setup lang="ts">
// 系统页:N 个 GPU Section(v-for,key 优先 UUID,不硬编码卡数;参数网格 + 内嵌双图表)
// + CPU/内存 Section(桌面宽屏左右并排、移动上下堆叠;使用率条 + 内嵌趋势图)
// + 硬件采集状态条(HwStatusBar:仅异常态渲染,三子系统点 + 最近错误)。
// 页头下方单一工具栏:时间范围(5 分钟/15 分钟/1 小时)+ 「重新检测」同排,下发到各 Section。
// 数据流:engine store 的 system(SSE system/snapshot 驱动,全应用唯一连接,响应式);
// store 未就绪时本页 REST 种子拉取一次兜底(不重复建连)。
import { computed, onMounted, ref } from 'vue'
import PageHeader from '@/components/ui/PageHeader.vue'
import SegmentedControl from '@/components/ui/SegmentedControl.vue'
import { ApiError, getSystem, reinitSystem } from '@/api/client'
import { useEngineStore } from '@/stores/engine'
import { useToast } from '@/composables/useToast'
import { useFreshness } from '@/composables/useFreshness'
import { fmtTime } from '@/utils/format'
import type { SystemStatus } from '@/api/types'
import GpuSection from './system/GpuSection.vue'
import CpuSection from './system/CpuSection.vue'
import MemSection from './system/MemSection.vue'
import HwStatusBar from './system/HwStatusBar.vue'
import { WINDOW_OPTIONS, type TrendWindow } from './system/trend-utils'

// keep-alive include 匹配用显式组件名(App.vue 缓存清单)
defineOptions({ name: 'SystemView' })

const engineStore = useEngineStore()
const toast = useToast()
// 硬件新鲜度:采集停摆超阈值 → 各 Section 实时动态值「—」,历史曲线保留。
const { hardwareStale } = useFreshness()

const seed = ref<SystemStatus | null>(null)
const seedError = ref<string | null>(null)
const seedLoading = ref(false)

async function loadSeed(): Promise<void> {
  seedLoading.value = true
  seedError.value = null
  try {
    const res = await getSystem()
    seed.value = res.system
  } catch (e) {
    seedError.value = e instanceof ApiError ? e.message : '硬件信息加载失败'
  } finally {
    seedLoading.value = false
  }
}

onMounted(() => {
  // init 幂等(store 文档:App.vue onMounted 与各页面均可安全调用);
  // 保证即使 App 壳未初始化,本页也能建立 SSE 订阅 + 首屏拉取。
  engineStore.init()
  if (!engineStore.system) void loadSeed()
})

const system = computed<SystemStatus | null>(() => engineStore.system ?? seed.value)

// 硬件状态条仅异常态渲染(正常态不占行)。
const hwAbnormal = computed(() => {
  const st = system.value?.status
  if (!st) return false
  return !st.nvml_available || !st.cpu_ok || !st.mem_ok || !!st.last_error
})

// ---- 统一时间范围(工具栏单一控制,作用于 GPU/CPU/内存全部历史趋势图)----
const win = ref<TrendWindow>('15m')
function onWin(v: string | number): void {
  if (v === '5m' || v === '15m' || v === '1h') win.value = v
}

// ---- 重新检测:POST /api/v1/system/reinit;只合并 status,不动历史曲线 ----
const reinitBusy = ref(false)
async function onReinit(): Promise<void> {
  if (reinitBusy.value) return
  reinitBusy.value = true
  try {
    const res = await reinitSystem()
    const cur = engineStore.system ?? seed.value
    if (cur) {
      const merged: SystemStatus = { ...cur, status: res.status }
      // store 已有 system(常见)→ 直接更新 store;否则更新本页种子。
      if (engineStore.system) engineStore.system = merged
      else seed.value = merged
    }
    if (res.ok) toast.success('重新检测完成')
    else toast.error('重新检测失败')
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : '重新检测失败')
  } finally {
    reinitBusy.value = false
  }
}
</script>

<template>
  <div class="system-page">
    <PageHeader title="系统" />

    <p v-if="seedError" class="load-error">
      {{ seedError }}
      <button type="button" class="btn btn-secondary" @click="loadSeed">重试</button>
    </p>
    <p v-else-if="seedLoading && !system" class="load-hint">正在加载硬件信息…</p>

    <template v-if="system">
      <!-- 硬件采集状态条:真实模式且 status 非空才渲染 -->
      <HwStatusBar
        v-if="system.status && hwAbnormal"
        :status="system.status"
        class="hw-status-bar"
      />

      <p v-if="system.gpus?.length === 0" class="gpu-empty">
        未检测到 GPU
      </p>

      <!-- 统一工具栏:时间范围 + 重新检测同排;ghost 次级动作权重,窄屏自然换行 -->
      <div class="win-row">
        <span class="win-label">时间范围</span>
        <SegmentedControl
          :options="WINDOW_OPTIONS"
          :model-value="win"
          aria-label="历史时间窗口"
          @update:model-value="onWin"
        />
        <button
          type="button"
          class="btn btn-ghost win-reinit"
          :disabled="reinitBusy"
          @click="onReinit"
        >
          {{ reinitBusy ? '重新检测…' : '重新检测' }}
        </button>
      </div>

      <div class="blocks">
        <!-- N 个 GPU Section:key 优先 UUID(身份主键),旧后端缺 UUID 时以 index 兜底 -->
        <GpuSection
          v-for="g in system.gpus"
          :key="g.uuid ?? `idx-${g.index}`"
          :gpu="g"
          :system="system"
          :stale="hardwareStale"
          :win="win"
        />
        <!-- CPU + 内存:桌面宽屏(≥1024)左右并排,移动/中宽上下 -->
        <div class="cpu-mem-row">
          <CpuSection :system="system" :stale="hardwareStale" :win="win" />
          <MemSection :system="system" :stale="hardwareStale" :win="win" />
        </div>
      </div>

      <footer class="collect-footer">硬件数据采集于 {{ fmtTime(system.collected_at) }}</footer>
    </template>
  </div>
</template>

<style scoped>
.hw-status-bar {
  margin-bottom: var(--sp-4);
}
.win-row {
  display: flex;
  align-items: center;
  gap: var(--sp-3);
  flex-wrap: wrap;
  margin-bottom: var(--sp-4);
  min-width: 0;
}
.win-label {
  font-size: var(--fs-aux);
  color: var(--text-2);
}
/* 重新检测按钮:ghost 次级动作权重(与卡片内次级动作一致,非主 CTA)。
   桌面与时间范围同排靠右;窄屏放不下时自然换行(不强制占满整行)。 */
.win-reinit {
  margin-left: auto;
}
/* 移动工具栏动作按钮收紧水平内边距(全局 .btn 移动的 16px 面向常规按钮):
   390px 宽按钮得以与时间范围同排;360/320 空间仍不足则自然换行。 */
@media (max-width: 767px) {
  .win-reinit {
    padding: 0 var(--sp-2);
  }
}
.blocks {
  display: flex;
  flex-direction: column;
  gap: var(--gap-module);
  min-width: 0;
}
/* CPU 与内存:桌面宽屏(≥1024)左右并排,移动/中宽上下 */
.cpu-mem-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: var(--gap-module);
  min-width: 0;
}
@media (min-width: 1024px) {
  .cpu-mem-row {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
.collect-footer {
  margin-top: var(--sp-4);
  font-size: var(--fs-aux);
  color: var(--text-3);
}
.load-error {
  display: flex;
  align-items: center;
  gap: var(--sp-3);
  font-size: var(--fs-body);
  color: var(--danger);
  margin-bottom: var(--sp-4);
}
.load-hint {
  font-size: var(--fs-body);
  color: var(--text-3);
  margin-bottom: var(--sp-4);
}
.gpu-empty {
  font-size: var(--fs-body);
  color: var(--text-3);
  margin-bottom: var(--sp-4);
}
</style>
