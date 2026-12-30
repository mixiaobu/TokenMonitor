<script setup lang="ts">
// 状态点 — design-system §3:8px 圆点 + 可选 12px 标签。禁止发光;仅离线态 2s 呼吸(幅度≤透明度)。
defineProps<{
  state: 'online' | 'offline' | 'warn' | 'idle'
  label?: string
}>()
</script>

<template>
  <span class="status-dot">
    <span class="dot" :class="state" aria-hidden="true" />
    <span v-if="label" class="label">{{ label }}</span>
  </span>
</template>

<style scoped>
.status-dot {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  flex: none;
}
.dot.online {
  background: var(--ok);
}
.dot.offline {
  background: var(--danger);
  animation: dot-breathe 2s ease-in-out infinite;
}
.dot.warn {
  background: var(--warn);
}
.dot.idle {
  background: var(--text-3);
}
.label {
  font-size: var(--fs-aux);
  color: var(--text-2);
  white-space: nowrap;
}
@keyframes dot-breathe {
  0%,
  100% {
    opacity: 1;
  }
  50% {
    opacity: 0.4;
  }
}
</style>