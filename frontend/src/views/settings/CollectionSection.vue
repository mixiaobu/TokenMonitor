<script setup lang="ts">
// 数据采集分区 — Phase 1.5 §8:采集间隔以秒为主显示(0.5/1/2/3/5/10 秒预设
// SegmentedControl + 自定义输入);后端仍存毫秒(250–60000),硬件间隔/保留天数同风格。
// 保存走全页统一 SaveBar;校验错误内联(范围 250–60000ms / 1–3650 天)。
// Phase 2(契约 §1/§5):新增槽位采集间隔(slots_interval_ms,250–60000),控件同引擎/硬件间隔。
import { computed, ref, watch } from 'vue'
import Panel from '@/components/ui/Panel.vue'
import SegmentedControl from '@/components/ui/SegmentedControl.vue'
import SettingRow from '@/components/settings/SettingRow.vue'
import { collectionDraft, errors } from './draft'

defineProps<{ disabled: boolean }>()

const INTERVAL_PRESETS = [0.5, 1, 2, 3, 5, 10] as const
const CUSTOM = 'custom'

const segOptions = computed(() => [
  ...INTERVAL_PRESETS.map((s) => ({ label: `${s} 秒`, value: s })),
  { label: '自定义', value: CUSTOM },
])

/** 当前 ms 对应的分段选中值;非预设值 → 自定义。 */
function segValue(ms: number): string | number {
  const sec = ms / 1000
  return (INTERVAL_PRESETS as readonly number[]).includes(sec) ? sec : CUSTOM
}

function isCustom(ms: number): boolean {
  return segValue(ms) === CUSTOM
}

/** 秒文本格式化:去掉多余尾零(5000 → "5",750 → "0.75")。 */
function formatSec(ms: number): string {
  return String(Number((ms / 1000).toFixed(3)))
}

// --- 引擎采集间隔 ---------------------------------------------------------
const engineCustomText = ref('')

/** 自定义输入可见:用户点了「自定义」,或当前值非预设(服务端回写)。 */
const engineShowCustom = computed(
  () => collectionDraft.value.engineCustom || isCustom(collectionDraft.value.engineIntervalMs),
)

// 输入框首次显示且文本为空时,用当前 ms 填充(不打断输入中的文本)
watch(engineShowCustom, (show) => {
  if (show && engineCustomText.value === '') {
    engineCustomText.value = formatSec(collectionDraft.value.engineIntervalMs)
  }
})

function onEngineSeg(v: string | number): void {
  if (v === CUSTOM) {
    collectionDraft.value.engineCustom = true
    engineCustomText.value = formatSec(collectionDraft.value.engineIntervalMs)
    return
  }
  collectionDraft.value.engineCustom = false
  collectionDraft.value.engineIntervalMs = Math.round(Number(v) * 1000)
}

// 注意:本 Vue 构建下 vModelText 指令的内部 input 监听器晚于模板 props 监听器挂载,
// v-model + @input 同时使用时 @input 会读到未更新的旧 ref。故自定义秒输入改为
// 受控写法::value 绑定 + @input 直接读事件目标值(并同步文本 ref),不依赖 v-model。
function onEngineCustomInput(e: Event): void {
  const el = e.currentTarget as HTMLInputElement
  engineCustomText.value = el.value
  const t = el.value.trim()
  if (t === '') return
  const n = Number(t)
  if (!Number.isNaN(n)) collectionDraft.value.engineIntervalMs = Math.round(n * 1000)
}

// --- 硬件采集间隔 ---------------------------------------------------------
const hardwareCustomText = ref('')

const hardwareShowCustom = computed(
  () => collectionDraft.value.hardwareCustom || isCustom(collectionDraft.value.hardwareIntervalMs),
)

watch(hardwareShowCustom, (show) => {
  if (show && hardwareCustomText.value === '') {
    hardwareCustomText.value = formatSec(collectionDraft.value.hardwareIntervalMs)
  }
})

function onHardwareSeg(v: string | number): void {
  if (v === CUSTOM) {
    collectionDraft.value.hardwareCustom = true
    hardwareCustomText.value = formatSec(collectionDraft.value.hardwareIntervalMs)
    return
  }
  collectionDraft.value.hardwareCustom = false
  collectionDraft.value.hardwareIntervalMs = Math.round(Number(v) * 1000)
}

function onHardwareCustomInput(e: Event): void {
  const el = e.currentTarget as HTMLInputElement
  hardwareCustomText.value = el.value
  const t = el.value.trim()
  if (t === '') return
  const n = Number(t)
  if (!Number.isNaN(n)) collectionDraft.value.hardwareIntervalMs = Math.round(n * 1000)
}

// --- 槽位采集间隔 ---------------------------------------------------------
const slotsCustomText = ref('')

const slotsShowCustom = computed(
  () => collectionDraft.value.slotsCustom || isCustom(collectionDraft.value.slotsIntervalMs),
)

watch(slotsShowCustom, (show) => {
  if (show && slotsCustomText.value === '') {
    slotsCustomText.value = formatSec(collectionDraft.value.slotsIntervalMs)
  }
})

function onSlotsSeg(v: string | number): void {
  if (v === CUSTOM) {
    collectionDraft.value.slotsCustom = true
    slotsCustomText.value = formatSec(collectionDraft.value.slotsIntervalMs)
    return
  }
  collectionDraft.value.slotsCustom = false
  collectionDraft.value.slotsIntervalMs = Math.round(Number(v) * 1000)
}

// 受控写法说明同引擎间隔(见 onEngineCustomInput 注释)
function onSlotsCustomInput(e: Event): void {
  const el = e.currentTarget as HTMLInputElement
  slotsCustomText.value = el.value
  const t = el.value.trim()
  if (t === '') return
  const n = Number(t)
  if (!Number.isNaN(n)) collectionDraft.value.slotsIntervalMs = Math.round(n * 1000)
}

// --- 保留天数(数字输入,120–160px) ---------------------------------------
const requestRetentionText = computed({
  get: () => String(collectionDraft.value.requestRetentionDays),
  set: (v: string) => {
    const n = Number(v)
    collectionDraft.value.requestRetentionDays = Number.isNaN(n) ? 0 : Math.trunc(n)
  },
})
const historyRetentionText = computed({
  get: () => String(collectionDraft.value.historyRetentionDays),
  set: (v: string) => {
    const n = Number(v)
    collectionDraft.value.historyRetentionDays = Number.isNaN(n) ? 0 : Math.trunc(n)
  },
})
</script>

<template>
  <Panel title="数据采集">
    <SettingRow
      label="引擎采集间隔"
      hint="轮询引擎用量的间隔;范围 0.25–60 秒(后端存 250–60000 毫秒)"
      :error="errors.engineInterval"
      width="wide"
    >
      <div class="interval-control">
        <SegmentedControl
          :options="segOptions"
          :model-value="engineShowCustom ? CUSTOM : segValue(collectionDraft.engineIntervalMs)"
          :aria-label="`引擎采集间隔`"
          :block="false"
          @update:model-value="onEngineSeg"
        />
        <input
          v-if="engineShowCustom"
          :value="engineCustomText"
          class="input interval-custom"
          :class="{ 'input-error': errors.engineInterval }"
          type="number"
          min="0.25"
          max="60"
          step="0.05"
          placeholder="秒"
          :disabled="disabled"
          @input="onEngineCustomInput"
        />
      </div>
    </SettingRow>

    <SettingRow
      label="硬件采集间隔"
      hint="CPU/内存/显卡采样间隔;范围 0.25–60 秒(后端存 250–60000 毫秒)"
      :error="errors.hardwareInterval"
      width="wide"
    >
      <div class="interval-control">
        <SegmentedControl
          :options="segOptions"
          :model-value="hardwareShowCustom ? CUSTOM : segValue(collectionDraft.hardwareIntervalMs)"
          :aria-label="`硬件采集间隔`"
          :block="false"
          @update:model-value="onHardwareSeg"
        />
        <input
          v-if="hardwareShowCustom"
          :value="hardwareCustomText"
          class="input interval-custom"
          :class="{ 'input-error': errors.hardwareInterval }"
          type="number"
          min="0.25"
          max="60"
          step="0.05"
          placeholder="秒"
          :disabled="disabled"
          @input="onHardwareCustomInput"
        />
      </div>
    </SettingRow>

    <SettingRow
      label="槽位采集间隔"
      hint="推理槽位明细的轮询间隔;范围 0.25–60 秒(后端存 250–60000 毫秒)"
      :error="errors.slotsInterval"
      width="wide"
    >
      <div class="interval-control">
        <SegmentedControl
          :options="segOptions"
          :model-value="slotsShowCustom ? CUSTOM : segValue(collectionDraft.slotsIntervalMs)"
          :aria-label="`槽位采集间隔`"
          :block="false"
          @update:model-value="onSlotsSeg"
        />
        <input
          v-if="slotsShowCustom"
          :value="slotsCustomText"
          class="input interval-custom"
          :class="{ 'input-error': errors.slotsInterval }"
          type="number"
          min="0.25"
          max="60"
          step="0.05"
          placeholder="秒"
          :disabled="disabled"
          @input="onSlotsCustomInput"
        />
      </div>
    </SettingRow>

    <SettingRow
      label="请求记录保留天数"
      hint="请求明细在库中保留的天数;范围 1–3650 天"
      :error="errors.requestRetention"
      width="narrow"
    >
      <input
        v-model="requestRetentionText"
        class="input"
        :class="{ 'input-error': errors.requestRetention }"
        type="number"
        min="1"
        max="3650"
        step="1"
        :disabled="disabled"
      />
    </SettingRow>

    <SettingRow
      label="历史统计保留天数"
      hint="每日汇总统计保留的天数;范围 1–3650 天"
      :error="errors.historyRetention"
      width="narrow"
    >
      <input
        v-model="historyRetentionText"
        class="input"
        :class="{ 'input-error': errors.historyRetention }"
        type="number"
        min="1"
        max="3650"
        step="1"
        :disabled="disabled"
      />
    </SettingRow>
  </Panel>
</template>

<style scoped>
.interval-control {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  flex-wrap: wrap; /* 移动端分段+自定义输入可换行(spec §4) */
  min-width: 0;
}
.interval-custom {
  width: 96px;
  flex: none;
}
@media (max-width: 767px) {
  .interval-custom {
    width: 100%;
  }
}
</style>
