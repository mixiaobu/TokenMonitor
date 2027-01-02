<script setup lang="ts">
// 细进度条 — <ProgressBar :label :valueText :percent :tone?>
//   label=左侧明确名称(如「利用率」「显存」,禁止无名裸条),valueText=右侧值文本,
//   percent=0–100(可 null → 「—」);布局=行1 名称左/值右,行2 细条(4–6px 圆角)。
// tone=auto:percent>90 warn(高水位警告)、否则 brand。负载类条不用红——
// 红色语义保留给错误/危险(danger tone 显式传入),避免「99% 利用率=故障」误读。
import { computed } from 'vue'

const props = withDefaults(
  defineProps<{
    /** 左侧名称(明确命名,如「利用率」)。 */
    label?: string
    /** 右侧值文本(如「12.3 / 31.4 GiB」)。 */
    valueText?: string
    /** 百分比 0–100;null/NaN → 空条 +「—」。 */
    percent?: number | null
    tone?: 'auto' | 'brand' | 'ok' | 'warn' | 'danger'
  }>(),
  { tone: 'auto' },
)

const percent = computed<number | null>(() => {
  if (props.percent === null || props.percent === undefined || !Number.isFinite(props.percent)) return null
  return Math.max(0, Math.min(100, props.percent))
})

const fillClass = computed(() => {
  if (props.tone !== 'auto') return props.tone
  if (percent.value === null) return 'brand'
  if (percent.value > 90) return 'warn'
  return 'brand'
})
</script>

<template>
  <!-- 名称左/值右同行 + 细条下行 -->
  <div class="progress-block">
    <div class="progress-head">
      <span v-if="label" class="progress-name">{{ label }}</span>
      <span class="progress-value tnum" :class="{ na: percent === null && !valueText }">
        {{ valueText ?? (percent === null ? '—' : '') }}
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
</template>

<style scoped>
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
  height: 5px; /* 细条 4–6px */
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
  background: var(--warn-bar);
}
.progress-fill.danger {
  background: var(--danger);
}
</style>
