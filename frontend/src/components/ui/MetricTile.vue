<script setup lang="ts">
// MetricTile — Phase 1.5 spec §3:KPI 指标块(MetricGrid 的格子)。
// 契约:props { label, value, unit?, emphasis?: 'hero'|'primary'|'default', title? }。
// - value 用 tabular-nums(spec §1 数字);hero 26–30/移动 22–26、primary 24/22、default 数据字号;
// - title:紧凑数值(K/M/B、GiB 等)时调用方必须传完整值字符串(spec §1);
// - 长值 overflow-wrap:anywhere 兜底(spec §3),禁止溢出格子。
withDefaults(
  defineProps<{
    label: string
    value: string | number
    unit?: string
    /** 视觉层级:hero=首要指标(最大),primary=次要大数,default=常规数据。 */
    emphasis?: 'hero' | 'primary' | 'default'
    /** 完整值提示(紧凑数字必传,title 原生悬浮)。 */
    title?: string
  }>(),
  { emphasis: 'default' },
)
</script>

<template>
  <div class="metric-tile" :class="`emph-${emphasis}`" :title="title">
    <div class="mt-label">{{ label }}</div>
    <div class="mt-value-row">
      <span class="mt-value tnum">{{ value }}</span>
      <span v-if="unit" class="mt-unit">{{ unit }}</span>
    </div>
    <slot />
  </div>
</template>

<style scoped>
.metric-tile {
  min-width: 0; /* spec §3:格子内容不撑破列 */
}
.mt-label {
  font-size: var(--fs-aux); /* 12–13px(spec §1 数据标签) */
  color: var(--text-2);
  margin-bottom: var(--sp-1);
  min-width: 0;
  overflow-wrap: anywhere;
}
.mt-value-row {
  display: flex;
  align-items: baseline;
  gap: 4px;
  min-width: 0;
}
.mt-value {
  font-weight: 600;
  color: var(--text-1);
  line-height: 1.2;
  font-variant-numeric: tabular-nums; /* spec §1 */
  min-width: 0;
  overflow-wrap: anywhere; /* spec §3 长值兜底 */
}
.emph-hero .mt-value {
  font-size: var(--fs-hero); /* 28px,移动 24 */
}
.emph-primary .mt-value {
  font-size: var(--fs-primary); /* 24px,移动 22 */
}
.emph-default .mt-value {
  font-size: var(--fs-data); /* 17px */
}
.mt-unit {
  font-size: var(--fs-aux);
  color: var(--text-3);
  flex: none;
}
</style>