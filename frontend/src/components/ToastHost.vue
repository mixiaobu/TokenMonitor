<script setup lang="ts">
// ToastHost — v1.0.4 §十/§十一/§十二:顶部居中固定(App.vue 经 Teleport 挂到 body,
// 脱离父容器 overflow/transform/filter/stacking context);宽度随内容 fit-content
// (最大 480px),高度由内容撑开(pre-wrap 多行,文本区 40vh 上限内部滚动);
// 四类左 3px 色条;悬停暂停、手动关闭、相同内容合并、同屏上限 3(状态与计时在 useToast)。
// animate=false(窗口隐藏,App.vue 传入)时降级为无过渡动画。
import { onUnmounted } from 'vue'
import { X } from 'lucide-vue-next'
import { useToast, pauseToast, resumeToast, clearAllToasts } from '@/composables/useToast'

const props = withDefaults(defineProps<{ animate?: boolean }>(), { animate: true })

const { toasts, dismiss } = useToast()

// 组件卸载清理全部定时器(模块级单例状态,防泄漏)。
onUnmounted(clearAllToasts)
</script>

<template>
  <div class="toast-host" role="status" aria-live="polite">
    <TransitionGroup :name="props.animate ? 'toast' : ''" tag="div" class="toast-list">
      <div
        v-for="t in toasts"
        :key="t.id"
        class="toast"
        :class="`toast--${t.kind}`"
        @mouseenter="pauseToast(t.id)"
        @mouseleave="resumeToast(t.id)"
      >
        <span class="toast-text">{{ t.message }}</span>
        <button
          v-if="t.closable"
          type="button"
          class="toast-close"
          aria-label="关闭提示"
          @click="dismiss(t.id)"
        >
          <X :size="14" :stroke-width="2" />
        </button>
      </div>
    </TransitionGroup>
  </div>
</template>

<style scoped>
.toast-host {
  position: fixed;
  top: calc(var(--nav-h) + var(--sp-3) + env(safe-area-inset-top));
  left: 50%;
  transform: translateX(-50%);
  z-index: var(--z-toast);
  /* host 不阻断整页点击;单条 toast 恢复 pointer-events(关闭按钮/悬停暂停)。 */
  pointer-events: none;
  /* 宽度百分比而非 100vw:左右各留 16px,不撑出横向滚动。
     显式 width:100% 再经 max-width 收敛——fixed+left:50% 的 shrink-to-fit
     会把可用宽压成「视口−left」,导致移动端 toast 过窄。 */
  width: 100%;
  max-width: min(480px, calc(100% - var(--sp-8)));
}
.toast-list {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: var(--sp-2);
}
.toast {
  position: relative;
  display: flex;
  align-items: flex-start;
  gap: var(--sp-2);
  box-sizing: border-box;
  /* 宽度随文字自然调整,不设固定 min 宽;高度由内容撑开。 */
  width: fit-content;
  max-width: 100%;
  min-height: 40px;
  padding: 10px var(--sp-4) 10px calc(var(--sp-3) + 3px);
  background: var(--bg-surface);
  border: 1px solid var(--border);
  border-radius: var(--r-btn);
  box-shadow: var(--shadow-pop);
  font-size: var(--fs-body);
  line-height: 1.5;
  color: var(--text-1);
  pointer-events: auto;
}
/* 左 3px kind 色条:success=ok / info=brand / warning=warn / error=danger */
.toast::before {
  content: '';
  position: absolute;
  left: 0;
  top: 0;
  bottom: 0;
  width: 3px;
  border-radius: var(--r-btn) 0 0 var(--r-btn);
}
.toast--success::before {
  background: var(--ok);
}
.toast--info::before {
  background: var(--brand);
}
.toast--warning::before {
  background: var(--warn);
}
.toast--error::before {
  background: var(--danger);
}
/* 文本完整显示:保留换行符,长英文单词/URL/Windows 路径在任意位置断行;
   极端超长时限高内部滚动,不裁切主内容。 */
.toast-text {
  min-width: 0;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  word-break: normal;
  max-height: 40vh;
  overflow-y: auto;
}
.toast-close {
  flex: none;
  display: flex;
  align-items: center;
  justify-content: center;
  width: 20px;
  height: 20px;
  margin-top: 1px;
  border: none;
  background: transparent;
  border-radius: var(--r-badge);
  color: var(--text-3);
  cursor: pointer;
  transition:
    background 120ms ease,
    color 120ms ease;
}
.toast-close:hover {
  background: var(--bg-subtle);
  color: var(--text-1);
}
.toast-close:focus-visible {
  outline: 2px solid var(--brand);
  outline-offset: 1px;
}
/* 入场/离场:≤150ms opacity(design §6);leave 绝对定位避免布局跳变。 */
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
/* 移动端(<768):顶栏 48px + 安全区;字号 14/行高 1.5;高度自适应。 */
@media (max-width: 767px) {
  .toast-host {
    top: calc(48px + var(--sp-3) + env(safe-area-inset-top));
  }
  .toast {
    font-size: 14px;
    line-height: 1.5;
  }
}
/* 超窄屏(<360):左右边距收敛到 12px。 */
@media (max-width: 360px) {
  .toast-host {
    max-width: calc(100% - var(--sp-6));
  }
}
</style>