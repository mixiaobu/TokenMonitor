<script setup lang="ts">
// Panel — Phase 1.5 spec §3:内容面板容器。
// 契约:props { title? };slots default + actions。
// 1px border(--border)+ --r-container 圆角;内边距桌面 16–20 / 移动 12–16(spec §3);
// 头部 title 左、actions 右,flex-wrap: 移动端操作控件自动换行不溢出(spec §4/§5)。
defineProps<{ title?: string }>()
</script>

<template>
  <section class="panel">
    <div v-if="title || $slots.actions" class="panel-head">
      <h2 v-if="title" class="panel-title">{{ title }}</h2>
      <div v-if="$slots.actions" class="panel-actions">
        <slot name="actions" />
      </div>
    </div>
    <div class="panel-body">
      <slot />
    </div>
  </section>
</template>

<style scoped>
.panel {
  background: var(--bg-surface);
  border: 1px solid var(--border);
  border-radius: var(--r-container);
  padding: var(--sp-4); /* 桌面 16px(16–20 区间) */
  min-width: 0;
}
.panel-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sp-3);
  flex-wrap: wrap; /* 移动端自动换行(spec §4) */
  min-width: 0;
}
.panel-head + .panel-body {
  margin-top: var(--sp-3);
}
.panel-title {
  font-size: var(--fs-section); /* 15–16px(spec §1 模块标题) */
  font-weight: 600;
  color: var(--text-1);
  min-width: 0;
  overflow-wrap: anywhere;
}
.panel-actions {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  flex-wrap: wrap;
  min-width: 0;
}
.panel-body {
  min-width: 0;
}
@media (max-width: 767px) {
  .panel {
    padding: var(--sp-3); /* 移动 12px(12–16 区间) */
  }
}
</style>