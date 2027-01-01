<script setup lang="ts">
// 页头:
// 桌面渲染 21px 标题(--title-page/600)+ 可选副标题(--fs-aux text-3);默认插槽为右侧操作区。
// 移动(<768,useMobile):不渲染 h1(移动顶栏已承载页名,spec §2 禁止重复大标题),
// 仅在有副标题时渲染 13px(--fs-aux)副标题行。视图不得自行渲染移动大标题。
import { useMobile } from '@/composables/useMobile'

defineProps<{
  title: string
  subtitle?: string
}>()

const isMobile = useMobile()

// 移动无 h1 时头部与内容间距收敛(spec §5:模块间距 16–20px)
function headerClass(): string {
  return isMobile.value ? 'page-header page-header--mobile' : 'page-header'
}
</script>

<template>
  <header :class="headerClass()">
    <div class="titles">
      <h1 v-if="!isMobile" class="title">{{ title }}</h1>
      <p v-if="subtitle" class="subtitle">{{ subtitle }}</p>
    </div>
    <div v-if="$slots.default" class="actions">
      <slot />
    </div>
  </header>
</template>

<style scoped>
.page-header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--sp-4);
  margin-bottom: var(--sp-5);
  flex-wrap: wrap;
  min-width: 0;
}
.page-header--mobile {
  margin-bottom: var(--sp-3);
}
.title {
  font-size: var(--title-page); /* §8 页面标题 21px */
  font-weight: 600;
  color: var(--text-1);
  line-height: 1.3;
  min-width: 0;
  overflow-wrap: anywhere;
}
.subtitle {
  margin-top: 4px;
  font-size: var(--fs-aux);
  color: var(--text-3);
  min-width: 0;
  overflow-wrap: anywhere;
}
.page-header--mobile .subtitle {
  margin-top: 0;
  font-size: 13px;
}
.actions {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  flex-wrap: wrap;
  min-width: 0;
}
</style>
