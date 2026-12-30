<script setup lang="ts">
// 空态/离线态 — Phase 1.5 spec §3 契约:<EmptyState :text :icon?>
// text=主文案(居中简洁);icon=字符串名('inbox'|'wifi-off'|'database'|'info')或 lucide 组件;
// hint=可选辅助行(legacy 扩展)。legacy 兼容:title 作为 text 别名(text 优先)。
import { Database, Inbox, Info, WifiOff, type LucideIcon } from 'lucide-vue-next'
import { computed, type Component } from 'vue'

const props = withDefaults(
  defineProps<{
    /** 主文案(spec §3 契约)。 */
    text?: string
    /** legacy:text 的别名(text 优先)。 */
    title?: string
    hint?: string
    /** 图标:内置名称或 lucide 组件。 */
    icon?: 'inbox' | 'wifi-off' | 'database' | 'info' | Component
  }>(),
  { icon: 'inbox' },
)

const iconMap: Record<string, LucideIcon> = {
  inbox: Inbox,
  'wifi-off': WifiOff,
  database: Database,
  info: Info,
}

const iconComponent = computed<Component>(() => {
  if (typeof props.icon !== 'string') return props.icon
  return iconMap[props.icon] ?? Inbox
})

const mainText = computed(() => props.text ?? props.title ?? '')
</script>

<template>
  <div class="empty-state">
    <component :is="iconComponent" :size="28" :stroke-width="1.75" class="empty-icon" />
    <div class="empty-title">{{ mainText }}</div>
    <div v-if="hint" class="empty-hint">{{ hint }}</div>
    <slot />
  </div>
</template>

<style scoped>
.empty-state {
  min-height: 160px;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: var(--sp-2);
  text-align: center;
  padding: var(--sp-4);
  min-width: 0;
}
.empty-icon {
  color: var(--text-3);
  flex: none;
}
.empty-title {
  font-size: 14px;
  color: var(--text-2);
  min-width: 0;
  overflow-wrap: anywhere;
}
.empty-hint {
  font-size: var(--fs-aux);
  color: var(--text-3);
  min-width: 0;
  overflow-wrap: anywhere;
}
</style>