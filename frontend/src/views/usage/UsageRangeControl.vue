<script setup lang="ts">
// 用量范围控制:SegmentedControl[今日|昨日|近 7 天|近 30 天|自定义]+ 自定义起止日期。
// 校验(契约 UsageQuery):from≤to、跨度≤366 天;越界 → FormField error 态 + toast.error,不发请求。
// 移动:block=true 分段控件占满独立一行、子项均分(触控高 ≥44 由组件保证)。
// 320 挤行修复:超窄屏不缩小字号硬塞,而是布局收敛——分段控件五项按 3+2 两行均分
// (flex-basis 30% 强制换行,标签完整不 ellipsis),日期字段整行堆叠,应用按钮整行。
import { computed, ref } from 'vue'
import SegmentedControl from '@/components/ui/SegmentedControl.vue'
import FormField from '@/components/FormField.vue'
import { useToast } from '@/composables/useToast'
import { useEngineStore } from '@/stores/engine'
import type { UsageQuery } from '@/api/types'
import { daySpanInclusive, presetRangeDates, todayStr, type RangeKey } from './format'

const props = defineProps<{ modelValue: RangeKey }>()
const emit = defineEmits<{
  (e: 'update:modelValue', v: RangeKey): void
  (e: 'apply', q: UsageQuery): void
}>()

const toast = useToast()
const engineStore = useEngineStore()

const OPTIONS: { label: string; value: RangeKey }[] = [
  { label: '今日', value: 'today' },
  { label: '昨日', value: 'yesterday' },
  { label: '近 7 天', value: '7d' },
  { label: '近 30 天', value: '30d' },
  { label: '自定义', value: 'custom' },
]

const initCustom = presetRangeDates('30d')
const customFrom = ref(initCustom.from)
const customTo = ref(initCustom.to)
// 自定义日期上限:统计日权威 serverToday(跨天后自动推进;未收到→本地日期)。
const maxDate = computed(() => engineStore.serverToday ?? todayStr())

const fromError = computed<string>(() => {
  if (!customFrom.value) return '请选择开始日期'
  if (customTo.value && customFrom.value > customTo.value) return '开始日期不能晚于结束日期'
  return ''
})

const toError = computed<string>(() => {
  if (!customTo.value) return '请选择结束日期'
  const span = daySpanInclusive(customFrom.value, customTo.value)
  if (Number.isNaN(span) || span <= 0) return ''
  if (span > 366) return '日期跨度不能超过 366 天'
  return ''
})

function onPick(v: string | number): void {
  const key = v as RangeKey
  if (key === 'custom') {
    emit('update:modelValue', 'custom')
    return
  }
  emit('update:modelValue', key)
  emit('apply', { range: key })
}

function applyCustom(): void {
  const msg = fromError.value || toError.value
  if (msg) {
    toast.error(msg)
    return
  }
  emit('apply', { range: 'custom', from: customFrom.value, to: customTo.value })
}
</script>

<template>
  <div class="range-control">
    <!-- 不传 block:移动下让分段控件自然换行,五个标签完整可见(320px 实测 block 模式会 ellipsis 截断「近 7 天/近 30 天」) -->
    <SegmentedControl
      :options="OPTIONS"
      :model-value="props.modelValue"
      @update:model-value="onPick"
    />

    <template v-if="props.modelValue === 'custom'">
      <FormField label="开始" label-width="40px" :error="fromError" class="range-field">
        <input
          v-model="customFrom"
          type="date"
          class="input"
          :class="{ 'input-error': !!fromError }"
          :max="maxDate"
        />
      </FormField>
      <FormField label="至" label-width="24px" :error="toError" class="range-field">
        <input
          v-model="customTo"
          type="date"
          class="input"
          :class="{ 'input-error': !!toError }"
          :max="maxDate"
        />
      </FormField>
      <button type="button" class="btn btn-primary apply-btn" @click="applyCustom">应用</button>
    </template>
  </div>
</template>

<style scoped>
.range-control {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-start;
  gap: var(--sp-3);
  min-width: 0;
}

.range-field {
  flex: 0 1 260px;
  min-width: 0;
}

.range-control :deep(.input) {
  width: 100%;
}

.apply-btn {
  height: 34px;
  padding: 0 14px;
}

@media (max-width: 767px) {
  .range-field {
    flex: 1 1 100%;
  }

  .apply-btn {
    height: 44px;
    width: 100%;
  }
}

/* 320 超窄:分段控件 3+2 两行均分(布局收敛,不靠缩小字号);字段/按钮保持整行。 */
@media (max-width: 360px) {
  .range-control {
    gap: var(--sp-2);
  }

  .range-control :deep(.seg) {
    width: 100%;
  }

  .range-control :deep(.seg-item) {
    flex: 1 1 30%;
  }
}
</style>
