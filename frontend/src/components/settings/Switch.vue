<script setup lang="ts">
// 通用开关(设置页专用):轨道+滑块,可选「已开启/已关闭」状态文字。
// 桌面行为分区与网络访问分区共用;样式统一走 tokens.css 变量。
const model = defineModel<boolean>({ required: true })

withDefaults(
  defineProps<{
    disabled?: boolean
    /** 在轨道右侧显示「已开启/已关闭」状态文字 */
    showText?: boolean
  }>(),
  { disabled: false, showText: false },
)
</script>

<template>
  <label class="switch">
    <input v-model="model" type="checkbox" :disabled="disabled" />
    <span class="track" aria-hidden="true" />
    <span v-if="showText" class="switch-text">{{ model ? '已开启' : '已关闭' }}</span>
  </label>
</template>

<style scoped>
.switch {
  display: inline-flex;
  align-items: center;
  gap: var(--sp-2);
  cursor: pointer;
  min-height: var(--ctl-h); /* §8 控件统一高 */
}
/* 移动:开关触控目标 ≥44px(轨道本身 20px 高,以 label 区域补足) */
@media (max-width: 767px) {
  .switch {
    min-height: var(--touch-min);
  }
}
.switch input {
  position: absolute;
  opacity: 0;
  width: 1px;
  height: 1px;
}
.track {
  position: relative;
  width: 36px;
  height: 20px;
  border-radius: 10px;
  background: var(--border-strong);
  transition: background 150ms;
  flex: none;
}
.track::after {
  content: '';
  position: absolute;
  top: 2px;
  left: 2px;
  width: 16px;
  height: 16px;
  border-radius: 50%;
  background: var(--bg-surface);
  box-shadow: var(--shadow-sm);
  transition: transform 150ms;
}
.switch input:checked + .track {
  background: var(--brand);
}
.switch input:checked + .track::after {
  transform: translateX(16px);
}
.switch input:focus-visible + .track {
  outline: 2px solid var(--brand);
  outline-offset: 2px;
}
.switch input:disabled + .track {
  opacity: 0.5;
}
.switch-text {
  font-size: var(--fs-aux);
  color: var(--text-2);
}
</style>
