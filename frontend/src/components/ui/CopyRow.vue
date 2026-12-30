<script setup lang="ts">
// CopyRow — Phase 1.5 spec §3:标签 + 等宽值(可换行)+ 复制按钮。
// 契约:props { label?, value };点击复制,成功/失败经 toast 提示。
// 复制优先 navigator.clipboard;非安全上下文(局域网 http)回退 textarea+execCommand。
// 注意:views/settings/CopyRow.vue 是设置页专用实现(仅 :value),与本组件并存,不冲突。
import { Copy, Check } from 'lucide-vue-next'
import { onUnmounted, ref } from 'vue'
import { useToast } from '@/composables/useToast'

const props = defineProps<{
  label?: string
  value: string
}>()

const { success, error } = useToast()
const copied = ref(false)
let resetTimer: number | undefined

async function copy() {
  const text = props.value
  if (!text) return
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text)
    } else {
      const ta = document.createElement('textarea')
      ta.value = text
      ta.setAttribute('readonly', '')
      ta.style.position = 'fixed'
      ta.style.opacity = '0'
      document.body.appendChild(ta)
      ta.select()
      const ok = document.execCommand('copy')
      document.body.removeChild(ta)
      if (!ok) throw new Error('execCommand copy failed')
    }
    success('已复制')
    copied.value = true
    window.clearTimeout(resetTimer)
    resetTimer = window.setTimeout(() => {
      copied.value = false
    }, 1600)
  } catch {
    error('复制失败')
  }
}

// 卸载时清除复位定时器,避免残留回调触达已卸载组件
onUnmounted(() => {
  if (resetTimer !== undefined) {
    window.clearTimeout(resetTimer)
    resetTimer = undefined
  }
})
</script>

<template>
  <div class="copy-row">
    <span v-if="label" class="copy-label">{{ label }}</span>
    <code class="copy-value" :title="value">{{ value }}</code>
    <button
      type="button"
      class="copy-btn"
      :aria-label="`复制${label ?? '值'}`"
      :title="copied ? '已复制' : '复制'"
      @click="copy"
    >
      <Check v-if="copied" :size="14" :stroke-width="2" />
      <Copy v-else :size="14" :stroke-width="1.75" />
    </button>
  </div>
</template>

<style scoped>
.copy-row {
  display: flex;
  align-items: flex-start;
  gap: var(--sp-2);
  min-width: 0;
}
.copy-label {
  flex: none;
  font-size: var(--fs-aux);
  color: var(--text-2);
  line-height: 24px; /* 与值行高对齐 */
}
.copy-value {
  flex: 1 1 auto;
  min-width: 0;
  font-family: var(--font-mono);
  font-size: 12.5px;
  line-height: 24px;
  color: var(--text-1);
  overflow-wrap: anywhere; /* 长值可换行(spec §3),禁止 nowrap */
}
.copy-btn {
  flex: none;
  width: 28px;
  height: 28px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border: 1px solid var(--border);
  border-radius: 6px;
  background: var(--bg-surface);
  color: var(--text-2);
  cursor: pointer;
  transition:
    color 120ms,
    border-color 120ms;
}
.copy-btn:hover {
  color: var(--text-1);
  border-color: var(--border-strong);
}
.copy-btn:active {
  background: var(--bg-subtle);
}
@media (max-width: 767px) {
  .copy-btn {
    width: var(--touch-min);
    height: var(--touch-min); /* 44px 触控目标(spec §1) */
  }
}
</style>