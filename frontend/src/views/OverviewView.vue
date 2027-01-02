<script setup lang="ts">
// 概览页 — design-system §5 + 契约 §7:
// PageHeader(ui;移动隐藏 h1,顶栏承载页名)→ 模型信息区(层级化两行)→ 核心指标六项
// (今日用量/输入 Token/输出 Token/生成吞吐率/并发请求/今日请求数;宽屏六列/中屏三列/移动两列三行)
// → 实时吞吐(Panel)→ 双列区(实时请求 1.6fr | 硬件概况 1fr,gap 24px;移动单列)。
// 模块间距 16px;模型区上方留白收敛(PageHeader margin 归零,仅 gap)。
// 状态:init 幂等(首屏 REST + SSE,store 常驻,unmount 不 close);status=error → EmptyState+重试。
// 标题用「概览」,与导航菜单及 §5 节名一致;清除「总览」字样(本边界内)。
import { onMounted } from 'vue'
import PageHeader from '@/components/ui/PageHeader.vue'

// keep-alive include 匹配用显式组件名(App.vue 缓存清单)
defineOptions({ name: 'OverviewView' })
import EmptyState from '@/components/ui/EmptyState.vue'
import CurrentRequestsSection from './overview/CurrentRequestsSection.vue'
import EngineStatusBar from './overview/EngineStatusBar.vue'
import HardwareSummary from './overview/HardwareSummary.vue'
import ThroughputSection from './overview/ThroughputSection.vue'
import TodaySummary from './overview/TodaySummary.vue'
import { useOverviewData } from './overview/useOverviewData'

const { status, errorMessage, init, retry } = useOverviewData()

onMounted(() => {
  // 幂等:SSE 连接 + 首屏 REST 拉取由 store 单例管理;store 常驻,视图卸载不关闭。
  init()
})
</script>

<template>
  <div class="overview-page">
    <PageHeader title="概览" />

    <!-- 整页错误:SSE 未确认且首屏 REST 失败(store.status=error) -->
    <template v-if="status === 'error'">
      <EmptyState icon="wifi-off" :text="errorMessage ?? '请检查引擎连接后重试'" />
      <div class="retry-row">
        <button type="button" class="btn btn-primary" @click="retry()">重试</button>
      </div>
    </template>

    <!-- 加载/就绪:各区块自带加载骨架与「—」降级,不伪造数据 -->
    <template v-else>
      <div class="header-zone">
        <EngineStatusBar />
        <TodaySummary />
      </div>

      <ThroughputSection />

      <div class="two-col">
        <CurrentRequestsSection />
        <HardwareSummary />
      </div>
    </template>
  </div>
</template>

<style scoped>
.overview-page {
  display: flex;
  flex-direction: column;
  /* 模块间距 20px(规范 --gap-module);PageHeader 自带 margin-bottom 与本 gap 叠加,
     收敛为仅 gap 间距(契约 §9:模型区上方留白收敛) */
  gap: var(--gap-module);
  min-width: 0;
}
.overview-page :deep(.page-header) {
  margin-bottom: 0;
}
.header-zone {
  display: flex;
  flex-direction: column;
  min-width: 0;
}
/* 桌面双列:实时请求 1.6fr / 硬件概况 1fr,gap 24px(design-system §5(4)) */
.two-col {
  display: grid;
  grid-template-columns: minmax(0, 1.6fr) minmax(0, 1fr);
  gap: var(--sp-6);
  align-items: start;
}
.retry-row {
  display: flex;
  justify-content: center;
  margin-top: var(--sp-4);
}
@media (max-width: 767px) {
  .two-col {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
