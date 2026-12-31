<script setup lang="ts">
// 关键数字 — design-system §3:label 12px text-3;value --fs-hero/600 tabular(tone 可换色);
// unit 12px text-3(与数字间 4px);sub 11px text-3(趋势/说明)。
withDefaults(
  defineProps<{
    label: string
    value: string
    unit?: string
    tone?: 'default' | 'ok' | 'warn' | 'danger'
    sub?: string
  }>(),
  { tone: 'default' },
)
</script>

<template>
  <div class="stat-line">
    <div class="label">{{ label }}</div>
    <div class="value-row">
      <span class="value" :class="tone">{{ value }}</span>
      <span v-if="unit" class="unit">{{ unit }}</span>
    </div>
    <div v-if="sub" class="sub">{{ sub }}</div>
  </div>
</template>

<style scoped>
.stat-line {
  min-width: 0;
}
.label {
  font-size: var(--fs-aux);
  color: var(--text-3);
  margin-bottom: var(--sp-1);
}
.value-row {
  display: flex;
  align-items: baseline;
  gap: 4px;
  min-width: 0; /* 长值/窄列不撑破格子(spec §3/§4) */
  flex-wrap: wrap; /* 超窄屏(320)单位换行到次行,数值本身不断裂 */
}
.value {
  font-size: var(--fs-hero);
  font-weight: 600;
  font-variant-numeric: tabular-nums;
  color: var(--text-1);
  line-height: 1.2;
  white-space: nowrap; /* 紧凑档数值(≤8 字符)保持单行,避免「693.63 / M」式断裂 */
}
.value.ok {
  color: var(--ok);
}
.value.warn {
  color: var(--warn);
}
.value.danger {
  color: var(--danger);
}
.unit {
  font-size: var(--fs-aux);
  color: var(--text-3);
}
.sub {
  margin-top: 2px;
  font-size: 11px;
  color: var(--text-3);
}
</style>
