<script setup lang="ts">
// 键值行 — design-system §3:label 13px text-2(桌面固定宽 120px),value 13.5px text-1 tabular;
// 行高 32px;tone=muted 时 value 显示「—」。
const props = withDefaults(
  defineProps<{
    label: string
    value: string
    tone?: 'default' | 'ok' | 'warn' | 'danger' | 'muted'
  }>(),
  { tone: 'default' },
)
</script>

<template>
  <div class="kv-row">
    <span class="kv-label">{{ label }}</span>
    <span class="kv-value" :class="tone">
      {{ tone === 'muted' ? '—' : props.value }}
    </span>
  </div>
</template>

<style scoped>
.kv-row {
  display: flex;
  align-items: center;
  min-height: 32px;
  gap: var(--sp-3);
}
.kv-label {
  width: 120px;
  flex: none;
  font-size: 13px;
  color: var(--text-2);
}
.kv-value {
  font-size: var(--fs-body);
  color: var(--text-1);
  font-variant-numeric: tabular-nums;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.kv-value.ok {
  color: var(--ok);
}
.kv-value.warn {
  color: var(--warn);
}
.kv-value.danger {
  color: var(--danger);
}
@media (max-width: 767px) {
  .kv-label {
    width: 96px;
  }
}
</style>