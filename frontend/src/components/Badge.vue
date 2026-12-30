<script setup lang="ts">
// 小徽章 — design-system §3:高 20px,圆角 --r-badge,padding 0 6px,11px/500;禁止边框堆叠。
defineProps<{
  tone: 'neutral' | 'brand' | 'ok' | 'warn' | 'danger' | 'demo'
  text: string
}>()
</script>

<template>
  <span class="badge" :class="tone">{{ text }}</span>
</template>

<style scoped>
.badge {
  display: inline-flex;
  align-items: center;
  height: 20px;
  padding: 0 6px;
  border-radius: var(--r-badge);
  font-size: 11px;
  font-weight: 500;
  line-height: 1;
  white-space: nowrap;
  flex: none;
}
.tone-neutral {
  background: var(--bg-subtle);
  color: var(--text-2);
}
.tone-brand,
.tone-demo {
  background: var(--brand-soft);
  color: var(--brand);
}
.tone-ok {
  background: var(--ok-soft);
  color: var(--ok);
}
.tone-warn {
  background: var(--warn-soft);
  color: var(--warn);
}
.tone-danger {
  background: var(--danger-soft);
  color: var(--danger);
}
</style>