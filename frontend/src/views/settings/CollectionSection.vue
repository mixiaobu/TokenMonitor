<script setup lang="ts">
// 数据采集分区(v1.0.5 契约 §9):采集间隔以秒为主显示,紧凑下拉选择框
// (0.5/1/2/3/5/10 秒预设 + 自定义;自定义时旁侧出现秒输入框,移动端不挤行)。
// 后端存毫秒(250–60000);保存走全页统一操作条;校验错误内联。
// 数据保留行内单位(输入框旁「天」),不再单独辅助说明行。
import { computed, ref, watch } from 'vue'
import Panel from '@/components/ui/Panel.vue'
import SettingRow from '@/components/settings/SettingRow.vue'
import { collectionDraft, errors } from './draft'

defineProps<{ disabled: boolean }>()

const INTERVAL_PRESETS = [0.5, 1, 2, 3, 5, 10] as const
const CUSTOM = 'custom'

/** 当前 ms 对应的预设选中值;非预设值 → 自定义。 */
function presetValue(ms: number): string | number {
  const sec = ms / 1000
  return (INTERVAL_PRESETS as readonly number[]).includes(sec) ? sec : CUSTOM
}

function isCustom(ms: number): boolean {
  return presetValue(ms) === CUSTOM
}

/** 秒文本格式化:去掉多余尾零(5000 → "5",750 → "0.75")。 */
function formatSec(ms: number): string {
  return String(Number((ms / 1000).toFixed(3)))
}

// --- 引擎采集间隔 ---------------------------------------------------------
const engineCustomText = ref('')

/** 自定义输入可见:用户选了「自定义」,或当前值非预设(服务端回写)。 */
const engineShowCustom = computed(
  () => collectionDraft.value.engineCustom || isCustom(collectionDraft.value.engineIntervalMs),
)

// 输入框首次显示且文本为空时,用当前 ms 填充(不打断输入中的文本)
watch(engineShowCustom, (show) => {
  if (show && engineCustomText.value === '') {
    engineCustomText.value = formatSec(collectionDraft.value.engineIntervalMs)
  }
})

function onEngineSelect(e: Event): void {
  const v = (e.currentTarget as HTMLSelectElement).value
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

function onHardwareSelect(e: Event): void {
  const v = (e.currentTarget as HTMLSelectElement).value
  if (v === CUSTOM) {
    collectionDraft.value.hardwareCustom = true
    hardwareCustomText.value = formatSec(collectionDraft.value.hardwareIntervalMs)
    return
  }
  collectionDraft.value.hardwareCustom = false
  collectionDraft.value.hardwareIntervalMs = Math.round(Number(v) * 1000)
}

// 受控写法说明同引擎间隔(见 onEngineCustomInput 注释)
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

function onSlotsSelect(e: Event): void {
  const v = (e.currentTarget as HTMLSelectElement).value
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

// --- 保留天数(数字输入 + 行内单位「天」) ----------------------------------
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
    <SettingRow label="引擎采集间隔" :error="errors.engineInterval" width="auto">
      <div class="interval-control">
        <select
          class="select interval-select"
          :value="engineShowCustom ? CUSTOM : presetValue(collectionDraft.engineIntervalMs)"
          aria-label="引擎采集间隔"
          :disabled="disabled"
          @change="onEngineSelect"
        >
          <option v-for="s in INTERVAL_PRESETS" :key="s" :value="s">{{ s }} 秒</option>
          <option :value="CUSTOM">自定义</option>
        </select>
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

    <SettingRow label="硬件采集间隔" :error="errors.hardwareInterval" width="auto">
      <div class="interval-control">
        <select
          class="select interval-select"
          :value="hardwareShowCustom ? CUSTOM : presetValue(collectionDraft.hardwareIntervalMs)"
          aria-label="硬件采集间隔"
          :disabled="disabled"
          @change="onHardwareSelect"
        >
          <option v-for="s in INTERVAL_PRESETS" :key="s" :value="s">{{ s }} 秒</option>
          <option :value="CUSTOM">自定义</option>
        </select>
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

    <SettingRow label="槽位采集间隔" :error="errors.slotsInterval" width="auto">
      <div class="interval-control">
        <select
          class="select interval-select"
          :value="slotsShowCustom ? CUSTOM : presetValue(collectionDraft.slotsIntervalMs)"
          aria-label="槽位采集间隔"
          :disabled="disabled"
          @change="onSlotsSelect"
        >
          <option v-for="s in INTERVAL_PRESETS" :key="s" :value="s">{{ s }} 秒</option>
          <option :value="CUSTOM">自定义</option>
        </select>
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

    <SettingRow label="请求记录保留" :error="errors.requestRetention" width="narrow">
      <div class="retention-control">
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
        <span class="retention-unit">天</span>
      </div>
    </SettingRow>

    <SettingRow label="历史统计保留" :error="errors.historyRetention" width="narrow">
      <div class="retention-control">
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
        <span class="retention-unit">天</span>
      </div>
    </SettingRow>
  </Panel>
</template>

<style scoped>
/* 下拉 + 自定义输入同行:移动端(390px)合计约 230px,不挤到下一行。 */
.interval-control {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  min-width: 0;
}
.interval-select {
  width: 120px;
  flex: none;
}
.interval-custom {
  width: 96px;
  flex: none;
}
/* 数据保留:输入框 + 行内单位「天」。 */
.retention-control {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  min-width: 0;
}
.retention-control .input {
  flex: 1;
}
.retention-unit {
  flex: none;
  font-size: var(--fs-body);
  color: var(--text-2);
}
</style>