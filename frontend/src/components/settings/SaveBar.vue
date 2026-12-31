<script setup lang="ts">
// 统一保存操作条:全页一致的单入口保存(底部 sticky)。
// 规则:未修改不常驻展示;修改后展示「存在未保存内容」+ 保存按钮;校验失败禁用保存;
// 保存出错/需重启提示时保持展示;远程受限整体禁用。
// 主题即时生效不入本条;测试连接独立于本条(引擎分区 actions)。
// 移动端 bottom 避开底部导航(--mobnav-h + safe-area),保存条不遮底部导航。
import { computed } from 'vue'
import {
  isDirty,
  hasErrors,
  saving,
  saveError,
  restartNote,
  saveAll,
} from '@/views/settings/draft'

defineProps<{
  /** 远程受限:仅外观可改,保存条禁用 */
  disabled?: boolean
}>()

// 未修改且无错误/无保存后提示 → 不常驻展示(修改后才出现保存操作与状态)。
const visible = computed(
  () => isDirty.value || hasErrors.value || saving.value || saveError.value !== null || restartNote.value !== null,
)

const hintText = computed(() => {
  if (hasErrors.value) return '存在校验错误,请修正后再保存'
  if (isDirty.value) return '存在未保存内容'
  return '所有更改已保存'
})

const saveDisabled = computed(
  () => !isDirty.value || saving.value || hasErrors.value,
)
</script>

<template>
  <div v-if="visible" class="save-bar">
    <div class="save-bar-inner">
      <div class="save-bar-text">
        <span class="save-hint" :class="{ dirty: isDirty && !hasErrors }">
          {{ hintText }}
        </span>
        <span v-if="saveError" class="save-error">{{ saveError }}</span>
        <span v-else-if="restartNote" class="restart-note">{{ restartNote }}</span>
      </div>
      <button
        type="button"
        class="btn btn-primary save-btn"
        :disabled="disabled || saveDisabled"
        @click="saveAll"
      >
        {{ saving ? '保存中…' : '保存' }}
      </button>
    </div>
  </div>
</template>

<style scoped>
.save-bar {
  position: sticky;
  bottom: var(--sp-4); /* 桌面悬浮于内容底部 */
  z-index: var(--z-savebar);
  margin-top: var(--sp-5);
}
.save-bar-inner {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sp-3);
  flex-wrap: wrap;
  background: var(--bg-surface);
  border: 1px solid var(--border);
  border-radius: var(--r-container);
  box-shadow: var(--shadow-pop);
  padding: var(--sp-3) var(--sp-4);
  min-width: 0;
}
.save-bar-text {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
  flex: 1 1 auto;
}
.save-hint {
  font-size: var(--fs-aux);
  color: var(--text-3);
}
.save-hint.dirty {
  color: var(--warn);
  font-weight: 500;
}
.save-error {
  font-size: var(--fs-aux);
  color: var(--danger);
  overflow-wrap: anywhere;
}
.restart-note {
  font-size: var(--fs-aux);
  color: var(--warn);
  overflow-wrap: anywhere;
}
.save-btn {
  flex: none;
}
/* 移动:避开底部导航(fixed,高 calc(--mobnav-h + safe-area)),spec §8 */
@media (max-width: 767px) {
  .save-bar {
    bottom: calc(var(--mobnav-h) + env(safe-area-inset-bottom) + var(--sp-2));
  }
  .save-bar-inner {
    padding: var(--sp-3);
  }
  .save-btn {
    width: 100%;
  }
}
</style>
