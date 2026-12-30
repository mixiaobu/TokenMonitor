<script setup lang="ts">
// ToastHost — design-system §3/§6:顶部居中固定;bg surface / border / shadow-pop / 13px / 高 40px;
// 成功左 3px ok 条,失败左 3px danger 条;入场 ≤150ms opacity。数据源:useToast() 模块级单例。
import { useToast } from '@/composables/useToast'

const { toasts } = useToast()
</script>

<template>
  <div class="toast-host" role="status" aria-live="polite">
    <TransitionGroup name="toast">
      <div v-for="t in toasts" :key="t.id" class="toast" :class="`toast--${t.kind}`">
        <span class="toast-text">{{ t.message }}</span>
      </div>
    </TransitionGroup>
  </div>
</template>

<style scoped>
.toast-host {
  position: fixed;
  top: calc(var(--nav-h) + var(--sp-3));
  left: 50%;
  transform: translateX(-50%);
  z-index: 100;
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: var(--sp-2);
  pointer-events: none;
  max-width: calc(100% - var(--sp-8)); /* spec §4:禁用 100vw,用百分比 */
}
.toast {
  position: relative;
  display: flex;
  align-items: center;
  height: 40px;
  max-width: min(420px, calc(100% - var(--sp-8)));
  padding: 0 var(--sp-4) 0 calc(var(--sp-3) + 3px);
  background: var(--bg-surface);
  border: 1px solid var(--border);
  border-radius: var(--r-btn);
  box-shadow: var(--shadow-pop);
  font-size: 13px;
  color: var(--text-1);
  overflow: hidden;
}
.toast::before {
  content: '';
  position: absolute;
  left: 0;
  top: 0;
  bottom: 0;
  width: 3px;
}
.toast--success::before {
  background: var(--ok);
}
.toast--error::before {
  background: var(--danger);
}
.toast-text {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
/* 入场/离场:≤150ms opacity(design §6) */
.toast-enter-active {
  transition: opacity 140ms ease;
}
.toast-leave-active {
  transition: opacity 140ms ease;
  position: absolute;
}
.toast-enter-from,
.toast-leave-to {
  opacity: 0;
}
/* 移动端:顶栏 48px(spec §2),toast 让出顶栏高度 */
@media (max-width: 767px) {
  .toast-host {
    top: calc(48px + var(--sp-3));
  }
  .toast {
    height: 44px; /* 触控规范一致性 */
    font-size: 14px;
  }
}
</style>
