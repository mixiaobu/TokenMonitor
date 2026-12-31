<script setup lang="ts">
// 桌面行为分区(v1.0.4):关闭窗口/启动时的托盘行为,两个开关,
// 随底部操作条统一保存(与引擎/采集/网络同走 draft)。
// 仅本机桌面端显示:远程访问受限时由 SettingsView 整组隐藏(非只读禁用)。
import Panel from '@/components/ui/Panel.vue'
import SettingRow from '@/components/settings/SettingRow.vue'
import Switch from '@/components/settings/Switch.vue'
import { desktopDraft } from './draft'

defineProps<{ disabled: boolean }>()
</script>

<template>
  <Panel title="桌面行为">
    <SettingRow label="关闭窗口时收起到托盘" width="auto">
      <Switch v-model="desktopDraft.closeToTray" :disabled="disabled" />
    </SettingRow>
    <SettingRow label="启动时最小化到托盘" width="auto">
      <Switch v-model="desktopDraft.startMinimized" :disabled="disabled" />
    </SettingRow>
  </Panel>
</template>