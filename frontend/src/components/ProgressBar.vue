<script setup lang="ts">
// 细进度条 — Phase 1.5 spec §3 契约 + legacy 兼容:
// 新契约:<ProgressBar :label :valueText :percent :tone?>
//   label=左侧明确名称(如「利用率」「显存」,禁止无名裸条),valueText=右侧值文本,
//   percent=0–100(可 null → 「—」);布局=行1 名称左/值右,行2 细条(4–6px 圆角)。
// legacy 兼容(既有视图未迁移前):<ProgressBar :value :max :tone :label :width?>
//   label 作为条右侧文本,单行布局(行为与 Phase 1 一致)。
// 判定:传入 valueText 或 percent → 新契约两行布局;否则 legacy 单行。
// tone=auto:percent>85 danger、>70 warn、否则 brand。
import { computed } from 'vue'

const props = withDefaults(
  defineProps<{
    /** 新契约:左侧名称(明确命名,如「利用率」)。legacy:条右侧文本。 */
    label?: string
    /** 新契约:右侧值文本(如「12.3 / 31.4 GiB」)。 */
    valueText?: string
    /** 新契约:百分比 0–100;null/NaN → 空条 +「—」。 */
    percent?: number | null
    /** legacy:数值(与 max 配合计算百分比)。 */
    value?: number | null
    /** legacy:最大值(默认 100)。 */
    max?: number
    tone?: 'auto' | 'brand' | 'ok' | 'warn' | 'danger'
    /** legacy:条宽(默认撑满)。 */
    width?: string
  }>(),
  { max: 100, tone: 'auto' },
)

/** 新契约模式:valueText 或 percent 任一显式传入。 */
const modern = computed(() => props.valueText !== undefined || props.percent !== undefined)

const percent = computed<number | null>(() => {
  if (modern.value) {
    if (props.percent === null || props.percent === undefined || !Number.isFinite(props.percent)) return null
    return Math.max(0, Math.min(100, props.percent))
  }
  // legacy:value/max
  if (props.value === null || props.value === undefined || !Number.isFinite(props.value)) return null
  if (props.max <= 0) return null
  return Math.max(0, Math.min(100, (props.value / props.max) * 100))
})

const fillClass = computed(() => {
  if (props.tone !== 'auto') return props.tone
  if (percent.value === null) return 'brand'
  if (percent.value > 85) return 'danger'
  if (percent.value > 70) return 'warn'
  return 'brand'
})

/** 右侧文本:新契约=valueText;legacy=label。 */
const rightText = computed(() => (modern.value ? props.valueText : props.label))
</script>

<template>
  <!-- 新契约:名称左/值右同行 + 细条下行 -->
  <div v-if="modern" class="progress-block" :style="width ? { width } : undefined">
    <div class="progress-head">
      <span v-if="label" class="progress-name">{{ label }}</span>
      <span class="progress-value tnum" :class="{ na: percent === null && !rightText }">
        {{ rightText ?? (percent === null ? '—' : '') }}
      </span>
    </div>
    <div
      class="progress-track"
      role="progressbar"
      :aria-label="label"
      :aria-valuenow="percent ?? undefined"
      :aria-valuemin="0"
      :aria-valuemax="100"
    >
      <div
        v-if="percent !== null"
        class="progress-fill"
        :class="fillClass"
        :style="{ width: percent + '%' }"
      />
    </div>
  </div>
  <!-- legacy:单行(条 + 右侧文本) -->
  <div v-else class="progress-row" :style="width ? { width } : undefined">
    <div
      class="progress-track"
      role="progressbar"
      :aria-label="label"
      :aria-valuenow="percent ?? undefined"
      :aria-valuemin="0"
      :aria-valuemax="max"
    >
      <div
        v-if="percent !== null"
        class="progress-fill"
        :class="fillClass"
        :style="{ width: percent + '%' }"
      />
    </div>
    <span v-if="percent === null" class="progress-label tnum">—</span>
    <span v-else-if="label" class="progress-label tnum">{{ label }}</span>
  </div>
</template>

<style scoped>
/* 新契约:两行块 */
.progress-block {
  min-width: 0;
}
.progress-head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: var(--sp-2);
  margin-bottom: 4px;
  min-width: 0;
}
.progress-name {
  font-size: var(--fs-aux);
  color: var(--text-2);
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.progress-value {
  font-size: var(--fs-aux);
  color: var(--text-1);
  flex: none;
}
.progress-value.na {
  color: var(--text-3);
}
.progress-track {
  width: 100%;
  height: 5px; /* 细条 4–6px(spec §3) */
  border-radius: 3px;
  background: var(--bg-subtle);
  overflow: hidden;
}
.progress-fill {
  height: 100%;
  border-radius: 3px;
  transition: width 200ms;
}
.progress-fill.brand {
  background: var(--brand);
}
.progress-fill.ok {
  background: var(--ok);
}
.progress-fill.warn {
  background: var(--warn);
}
.progress-fill.danger {
  background: var(--danger);
}
/* legacy:单行 */
.progress-row {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  min-width: 0;
}
.progress-row .progress-track {
  flex: 1;
  min-width: 40px;
  height: 4px;
  border-radius: 2px;
}
.progress-label {
  font-size: var(--fs-aux);
  color: var(--text-3);
  flex: none;
}
</style>