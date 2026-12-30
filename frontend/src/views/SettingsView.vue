<script setup lang="ts">
// 设置页 — Phase 1.5 §8 全量重设计:
// - 桌面主体 max-width 960px 居中(spec §8);
// - 分组:推理引擎/数据采集/网络访问/外观/关于,各组 Panel 细边框+组间留白;
// - 统一保存:底部 sticky 操作条(SaveBar),全页一致单入口;
// - 主题即时生效(外观分区),测试连接独立(引擎分区);
// - 权限:非回环客户端仅外观可改(remoteLimited → 其余分区与保存条禁用)。
// - Phase 6(任务书 §8):演示模式明确标识——PageHeader 右侧 Badge「演示数据」
//   (读 store.settings.demo_mode=已生效数据源,与概览/用量页徽章一致)。
import { computed, onMounted, watch } from 'vue'
import PageHeader from '@/components/ui/PageHeader.vue'
import Badge from '@/components/Badge.vue'
import SaveBar from '@/components/settings/SaveBar.vue'
import { useSettingsStore } from '@/stores/settings'
import EngineSection from './settings/EngineSection.vue'
import CollectionSection from './settings/CollectionSection.vue'
import NetworkSection from './settings/NetworkSection.vue'
import AppearanceSection from './settings/AppearanceSection.vue'
import AboutSection from './settings/AboutSection.vue'
import { remoteLimited } from './settings/remote-state'
import {
  draftInited,
  syncDraftFromSettings,
  revalidate,
  engineDraft,
  collectionDraft,
  networkDraft,
} from './settings/draft'

const store = useSettingsStore()

/** 演示数据标识:以服务端已生效设置为准(草稿未保存的切换不提前点亮徽章)。 */
const demoMode = computed(() => store.settings?.demo_mode ?? false)

onMounted(() => {
  void store.load()
})

const ready = computed(() => store.settings !== null)

// 服务端设置首次到达 → 初始化草稿;此后不覆盖用户未保存编辑
// (SSE settings_changed / 主题乐观更新等均不重置草稿)。
watch(
  () => store.settings,
  (s) => {
    if (s && !draftInited.value) syncDraftFromSettings(s)
  },
  { immediate: true },
)

// 任一草稿字段变更 → 重算校验(内联错误 + 保存禁用联动)
watch(
  [engineDraft, collectionDraft, networkDraft],
  () => {
    if (draftInited.value) revalidate()
  },
  { deep: true },
)
</script>

<template>
  <div class="settings-page">
    <PageHeader title="设置">
      <Badge v-if="demoMode" tone="demo" text="演示数据" />
    </PageHeader>

    <p v-if="!ready && store.loading" class="load-hint">正在加载设置…</p>
    <p v-else-if="!ready && store.error" class="load-error">
      {{ store.error }}
      <button type="button" class="btn btn-secondary" @click="store.load(true)">重试</button>
    </p>

    <template v-if="ready">
      <p v-if="remoteLimited" class="remote-note">
        当前为远程访问:仅允许修改外观主题,其余设置只读。
      </p>
      <div class="settings-groups">
        <EngineSection :disabled="remoteLimited" />
        <CollectionSection :disabled="remoteLimited" />
        <NetworkSection :disabled="remoteLimited" />
        <AppearanceSection />
        <AboutSection />
      </div>
      <SaveBar :disabled="remoteLimited" />
    </template>
  </div>
</template>

<style scoped>
.settings-page {
  max-width: 960px; /* spec §8:桌面设置主体居中 */
  margin: 0 auto;
  min-width: 0;
}
.load-hint {
  font-size: var(--fs-body);
  color: var(--text-3);
  margin-bottom: var(--sp-4);
}
.load-error {
  display: flex;
  align-items: center;
  gap: var(--sp-3);
  flex-wrap: wrap;
  font-size: var(--fs-body);
  color: var(--danger);
  margin-bottom: var(--sp-4);
}
.remote-note {
  font-size: var(--fs-aux);
  color: var(--warn);
  background: var(--warn-soft);
  border-radius: var(--r-btn);
  padding: var(--sp-2) var(--sp-3);
  margin-bottom: var(--sp-4);
}
.settings-groups {
  display: flex;
  flex-direction: column;
  gap: var(--sp-5); /* 组间留白(spec §8) */
  min-width: 0;
}
@media (max-width: 767px) {
  .settings-groups {
    gap: var(--sp-4);
  }
  /* 组件级根因(已报告 A 协调):SettingRow.vue 的 .setting-row{align-items:flex-start}
   * 在移动 column 布局下未覆盖 → .row-control 收缩为内容宽,组件内 width:100%
   * 失去参照(地址/Key/端口等控件仅内容宽)。规范修复应在 SettingRow.vue ≤767 块内加
   * .row-control{width:100%};此处先行页内 :deep 覆盖,保证两页移动呈现正确。 */
  .settings-page :deep(.setting-row .row-control) {
    width: 100%;
  }
}
</style>
