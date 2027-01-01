<script setup lang="ts">
// SegmentedControl — 分段切换控件(时间范围/指标/明细切换统一使用)。
// props { options, modelValue, block? };emits update:modelValue。
// - inline-flex + flex-wrap:wrap + gap:4px(禁止裸 nowrap 按钮行);
// - block=true 时 width:100% 且子项 flex:1 均分(移动独立成行场景);
// - 触控高:桌面 28px(整体含内边距 = --ctl-h)/移动 --touch-min;:active 触控高亮;
// - options 支持 {label,value,disabled?} 对象或裸 string|number 简写。
import { computed } from 'vue'

export interface SegmentedOption {
  label: string
  value: string | number
  disabled?: boolean
}

const props = withDefaults(
  defineProps<{
    /** 选项列表;调用方常用 `as const` 定义,故接受 readonly 数组。 */
    options: readonly (SegmentedOption | string | number)[]
    modelValue: string | number
    /** 占满独立一行:width:100%,子项 flex:1 均分。 */
    block?: boolean
    /** 无障碍分组标签。 */
    ariaLabel?: string
  }>(),
  { block: false },
)

const emit = defineEmits<{
  'update:modelValue': [value: string | number]
}>()

function normalize(option: SegmentedOption | string | number): SegmentedOption {
  if (typeof option === 'object' && option !== null) return option
  return { label: String(option), value: option }
}

const items = computed(() => props.options.map(normalize))

function select(value: string | number) {
  if (value !== props.modelValue) emit('update:modelValue', value)
}
</script>

<template>
  <div class="seg" :class="{ 'seg--block': block }" role="group" :aria-label="ariaLabel">
    <button
      v-for="item in items"
      :key="String(item.value)"
      type="button"
      class="seg-item"
      :class="{ active: item.value === modelValue }"
      :disabled="item.disabled"
      :aria-pressed="item.value === modelValue"
      @click="select(item.value)"
    >
      {{ item.label }}
    </button>
  </div>
</template>

<style scoped>
.seg {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap; /* 可换行(禁止无换行保障的 nowrap 行) */
  gap: 4px;
  background: var(--bg-subtle);
  border-radius: var(--r-btn);
  padding: 2px;
  max-width: 100%;
  min-width: 0;
}
.seg--block {
  display: flex;
  width: 100%;
}
.seg--block .seg-item {
  flex: 1 1 0;
  min-width: 0;
}
.seg-item {
  height: 28px; /* 分段整体高 = 28 + 2×2px 内边距 = --ctl-h(控件统一高) */
  padding: 0 12px;
  border: none;
  border-radius: var(--r-input);
  background: transparent;
  color: var(--text-2);
  font-size: var(--fs-aux);
  font-weight: 500;
  cursor: pointer;
  transition:
    background-color 120ms,
    color 120ms;
  white-space: nowrap;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
}
.seg-item.active {
  background: var(--bg-surface);
  color: var(--text-1);
  box-shadow: var(--shadow-sm);
}
.seg-item:hover:not(.active):not(:disabled) {
  color: var(--text-1);
}
.seg-item:active:not(:disabled) {
  background: var(--border); /* 触控高亮 */
  color: var(--text-1);
}
.seg-item:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}
@media (max-width: 767px) {
  .seg-item {
    height: var(--touch-min); /* 触控目标 */
    padding: 0 var(--sp-3);
    font-size: 13px;
  }
}
</style>
