<script setup lang="ts">
// 系统页 — Phase 4(冻结 §4/§D3/§D11/§D13/§20)+ Phase 6 精修(§5.2–§5.4):
// N 个 GPU Section(v-for,key 优先 UUID——不硬编码卡数,§D13;标题「GPU N · 真实
// 名称」,参数网格 + 内嵌双图表)+ CPU/内存 Section(桌面宽屏 ≥1024 左右并排、
// 移动上下堆叠,§20;各含使用率 ProgressBar + 180px 内嵌趋势图)+ 硬件采集状态条
// (HwStatusBar:三子系统点 + 「重新检测」→ reinitSystem,§D11 不清曲线)。
// 各分区图表缓冲为组件本地,统一挂 .blocks 的 :key 下——demo↔real 切换整体重建
// (两源历史曲线绝不混,缓冲自然清零,§D3)。
// 数据流:engine store 的 system(SSE system/snapshot 驱动,全应用唯一连接);
// store 未就绪时本页 REST 种子拉取一次兜底(不重复建连)。
// 演示徽章仅 demo_mode=true 显示(§D3);demo↔real 切换后 HistoryPanel 以 :key
// 重建(两源历史曲线绝不混,缓冲自然清零)。
import { computed, onMounted, ref } from 'vue'
import PageHeader from '@/components/ui/PageHeader.vue'
import Badge from '@/components/Badge.vue'
import { ApiError, getSystem, reinitSystem } from '@/api/client'
import { useEngineStore } from '@/stores/engine'
import { useToast } from '@/composables/useToast'
import { fmtTime } from '@/utils/format'
import type { SystemStatus } from '@/api/types'
import GpuSection from './system/GpuSection.vue'
import CpuSection from './system/CpuSection.vue'
import MemSection from './system/MemSection.vue'
import HwStatusBar from './system/HwStatusBar.vue'

const engineStore = useEngineStore()
const toast = useToast()

/** 演示徽章开关:settings.demo_mode 权威(hello 兜底),与概览页一致。 */
const demoMode = computed(() => engineStore.demoMode)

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

// ---- 重新检测(§D11/§4):POST /api/v1/system/reinit;只合并 status,不动历史曲线 ----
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
    <PageHeader
      title="系统"
      subtitle="硬件信息为尽力而为采集,不可得项以 — 显示,不代表数据错误。"
    >
      <Badge v-if="demoMode" tone="demo" text="演示数据" />
    </PageHeader>

    <p v-if="seedError" class="load-error">
      {{ seedError }}
      <button type="button" class="btn btn-secondary" @click="loadSeed">重试</button>
    </p>
    <p v-else-if="seedLoading && !system" class="load-hint">正在加载硬件信息…</p>

    <template v-if="system">
      <!-- 硬件采集状态条:真实模式且 status 非空才渲染(§D3:demo → nil → 不显示) -->
      <HwStatusBar
        v-if="system.status"
        :status="system.status"
        :busy="reinitBusy"
        class="hw-status-bar"
        @reinit="onReinit"
      />

      <p v-if="system.gpus.length === 0" class="gpu-empty">
        暂未采集到 GPU 数据(硬件采集未接入、NVML 不可用或当前主机无可用 GPU)。
      </p>

      <!-- demo↔real 切换:key 变化 → 整块重建,各分区内嵌图表缓冲清零,两源曲线不混(§D3) -->
      <div :key="demoMode ? 'demo' : 'real'" class="blocks">
        <!-- N 个 GPU Section:key 优先 UUID(§D4 身份主键),旧后端缺 UUID 时以 index 兜底 -->
        <GpuSection
          v-for="g in system.gpus"
          :key="g.uuid ?? `idx-${g.index}`"
          :gpu="g"
          :system="system"
        />
        <!-- CPU + 内存:桌面宽屏(≥1024)左右并排,移动/中宽上下(§20) -->
        <div class="cpu-mem-row">
          <CpuSection :system="system" />
          <MemSection :system="system" />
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
.blocks {
  display: flex;
  flex-direction: column;
  gap: var(--sp-4);
  min-width: 0;
}
/* CPU 与内存:桌面宽屏(≥1024)左右并排,移动/中宽上下(§20) */
.cpu-mem-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: var(--sp-4);
  min-width: 0;
}
@media (min-width: 1024px) {
  .cpu-mem-row {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
.collect-footer {
  margin-top: var(--sp-4);
  font-size: var(--fs-aux); /* 12px text-3 一行 */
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
