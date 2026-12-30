<script setup lang="ts">
// 数据管理分区:清理数据的低调入口(页面底部,不做视觉重点)。
// 具体交互由 CleanupDialog 承担;清理仅本机回环客户端可执行——
// 后端以 403 强制,远程受限时这里直接禁用入口。
import Panel from '@/components/ui/Panel.vue'
import SettingRow from '@/components/settings/SettingRow.vue'

defineProps<{ disabled: boolean }>()

const emit = defineEmits<{ open: [] }>()
</script>

<template>
  <Panel title="数据管理">
    <SettingRow
      label="清理数据"
      :hint="disabled ? '仅本机可清理' : '按类型与时间范围删除请求记录或历史统计'"
      width="auto"
    >
      <button type="button" class="btn btn-secondary" :disabled="disabled" @click="emit('open')">
        清理数据…
      </button>
    </SettingRow>
  </Panel>
</template>