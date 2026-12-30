<script setup lang="ts">
// 关于分区 — Phase 1.5 §8:名称/版本/数据目录(只读);数据目录 CopyRow 可复制。
// 全部为契约 Settings.about 字段,只读展示,不可编辑,不入统一保存。
// Phase 6(任务书 §8):版本显示加 v 前缀(API 返回裸 semver,如 "1.0.0"→"v1.0.0";
// 已带 v 前缀则原样;版本值从 settings.about 读取,绝不硬编码——后端 bump 即生效)。
import { computed } from 'vue'
import Panel from '@/components/ui/Panel.vue'
import CopyRow from '@/components/ui/CopyRow.vue'
import SettingRow from '@/components/settings/SettingRow.vue'
import { useSettingsStore } from '@/stores/settings'

const store = useSettingsStore()

const about = computed(() => store.settings?.about ?? null)

/** 版本展示文本:裸 semver 补 v 前缀;缺失→「—」。 */
const versionText = computed(() => {
  const v = about.value?.version
  if (!v) return '—'
  return v.startsWith('v') ? v : `v${v}`
})
</script>

<template>
  <Panel title="关于">
    <template v-if="about">
      <SettingRow label="名称" width="auto">
        <span class="about-value">{{ about.name }}</span>
      </SettingRow>
      <SettingRow label="版本" width="auto">
        <span class="about-value tnum">{{ versionText }}</span>
      </SettingRow>
      <SettingRow label="数据目录" width="wide">
        <CopyRow :value="about.data_dir" />
      </SettingRow>
    </template>
    <p v-else class="about-empty">暂无关于信息</p>
  </Panel>
</template>

<style scoped>
.about-value {
  font-size: var(--fs-body);
  color: var(--text-1);
  overflow-wrap: anywhere;
}
.about-empty {
  font-size: var(--fs-aux);
  color: var(--text-3);
}
</style>
