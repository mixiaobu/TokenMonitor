<script setup lang="ts">
// 设置页(v1.0.5 契约 §8/§9):分组 Panel(推理引擎/数据采集/数据管理/网络访问/外观/桌面行为/关于);
// 容器与其余三页统一(App 内容区 --content-max/--page-pad,不再 960px 限宽);
// 宽屏(≥1100px)双列:左 58%(引擎/采集/数据管理)右 42%(网络/外观/桌面行为/关于),
// 中等与移动单列。统一保存走底部 sticky 操作条;主题即时生效(外观分区);
// 测试连接独立(引擎分区);清理数据由 CleanupDialog 承担(数据管理分区低调入口)。
// 权限:非回环客户端仅外观可改(remoteLimited → 其余分区、保存条与清理入口禁用;
// 桌面行为仅本机有意义,远程受限时整组隐藏而非只读禁用)。
import { computed, onMounted, ref, watch } from 'vue'
import PageHeader from '@/components/ui/PageHeader.vue'
import SaveBar from '@/components/settings/SaveBar.vue'
import { useSettingsStore } from '@/stores/settings'
import EngineSection from './settings/EngineSection.vue'
import CollectionSection from './settings/CollectionSection.vue'
import NetworkSection from './settings/NetworkSection.vue'
import DesktopSection from './settings/DesktopSection.vue'
import AppearanceSection from './settings/AppearanceSection.vue'
import DataSection from './settings/DataSection.vue'
import CleanupDialog from './settings/CleanupDialog.vue'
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

/** 清理数据对话框开关。 */
const cleanupOpen = ref(false)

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
    <PageHeader title="设置" />

    <p v-if="!ready && store.loading" class="load-hint">正在加载设置…</p>
    <p v-else-if="!ready && store.error" class="load-error">
      {{ store.error }}
      <button type="button" class="btn btn-secondary" @click="store.load(true)">重试</button>
    </p>

    <template v-if="ready">
      <p v-if="remoteLimited" class="remote-note">
        当前为远程访问:仅本机可修改设置,外观主题除外。
      </p>
      <div class="settings-groups">
        <!-- 左列(58%):推理引擎/数据采集/数据管理 -->
        <div class="settings-col">
          <EngineSection :disabled="remoteLimited" />
          <CollectionSection :disabled="remoteLimited" />
          <DataSection :disabled="remoteLimited" @open="cleanupOpen = true" />
        </div>
        <!-- 右列(42%):网络访问/外观/桌面行为/关于 -->
        <div class="settings-col">
          <NetworkSection :disabled="remoteLimited" />
          <AppearanceSection />
          <DesktopSection v-if="!remoteLimited" :disabled="remoteLimited" />
          <AboutSection />
        </div>
      </div>
      <SaveBar :disabled="remoteLimited" />
    </template>
    <CleanupDialog :open="cleanupOpen" @close="cleanupOpen = false" />
  </div>
</template>

<style scoped>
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
/* 分组容器:单列流(中等/移动);宽屏 ≥1100px 双列网格(§8)。 */
.settings-groups {
  display: flex;
  flex-direction: column;
  gap: var(--gap-module); /* §8 模块间距 */
  min-width: 0;
}
.settings-col {
  display: flex;
  flex-direction: column;
  gap: var(--gap-module);
  min-width: 0;
}
@media (min-width: 1100px) {
  .settings-groups {
    display: grid;
    /* 左 58% / 右 42%;align-items:start → 卡片不强制拉伸、无大面积空白 */
    grid-template-columns: minmax(0, 58fr) minmax(0, 42fr);
    align-items: start;
  }
}
@media (max-width: 767px) {
  /* SettingRow 移动 column 布局下 .row-control 会收缩为内容宽,
   * 此处覆盖保证地址/Key/端口等控件占满一行。 */
  .settings-page :deep(.setting-row .row-control) {
    width: 100%;
  }
}
</style>
