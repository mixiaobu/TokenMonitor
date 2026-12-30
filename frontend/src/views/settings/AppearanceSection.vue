<script setup lang="ts">
// 外观分区 — Phase 1.5 §8:三态 SegmentedControl(浅色/深色/跟随系统),选择即时生效
// (settings store setTheme:乐观应用 + PUT appearance.theme,失败回滚并 toast;不入统一保存)。
// 主题是非回环客户端唯一允许修改的字段,故本节不受远程限制禁用。
import Panel from '@/components/ui/Panel.vue'
import SegmentedControl from '@/components/ui/SegmentedControl.vue'
import SettingRow from '@/components/settings/SettingRow.vue'
import { useSettingsStore } from '@/stores/settings'
import type { ThemeMode } from '@/api/types'

const store = useSettingsStore()

const OPTIONS: { label: string; value: ThemeMode }[] = [
  { value: 'light', label: '浅色' },
  { value: 'dark', label: '深色' },
  { value: 'system', label: '跟随系统' },
]

function onTheme(v: string | number): void {
  void store.setTheme(v as ThemeMode)
}
</script>

<template>
  <Panel title="外观">
    <SettingRow label="主题" hint="选择即生效,无需保存" width="auto">
      <SegmentedControl
        :options="OPTIONS"
        :model-value="store.themeMode"
        aria-label="主题"
        @update:model-value="onTheme"
      />
    </SettingRow>
  </Panel>
</template>