<script setup lang="ts">
// 应用外壳 — spec §2:
// 桌面(≥768):顶导 56px sticky(bg-surface/border-bottom/z-50)——左 logo(内联 SVG,单色 brand)+
// 「TokenMonitor」15px/600;中 4 菜单(router-link,14px,active=brand/600/项底 2px brand 细线,
// 其余 text-2 hover text-1);右 引擎状态(StatusDot+12px text-2 文字)+ 主题切换(循环
// light→dark→system,Sun/Moon/Monitor 图标按钮)。内容区 max --content-max 居中。
// 移动(<768,useMobile):顶栏简化为 48px(左页名 route.meta.title + 右引擎点);
// 底部固定导航 56px+safe-area(4 项,lucide 22px+11px 文字,active brand 其余 text-3,触控≥44px);
// 内容区 padding-bottom = 导航高 + 16px + safe-area,末项不被遮挡;100dvh 适配动态地址栏。
// 移动顶栏已显示页名,内容区 PageHeader 移动端隐藏 h1,避免重复大标题。
// 生命周期:mounted → engine.init()(应用级 SSE 单例)+ settings.load();unmounted → engine.teardown()。
// ToastHost 经 Teleport 挂到 body(v1.0.4 §十二:脱离父容器 stacking context,useToast() 模块级单例驱动);
// useDesktopWindow 提供 isDesktopVisible:窗口隐藏时降级 Toast 入场动画。
import { computed, onMounted, onUnmounted } from 'vue'
import { useRoute } from 'vue-router'
import {
  BarChart3,
  LayoutDashboard,
  Monitor,
  MonitorCog,
  Moon,
  Settings,
  Sun,
  type LucideIcon,
} from 'lucide-vue-next'
import StatusDot from '@/components/StatusDot.vue'
import ToastHost from '@/components/ToastHost.vue'
import { useDesktopWindow } from '@/composables/useDesktopWindow'
import { useMobile } from '@/composables/useMobile'
import { useEngineStore } from '@/stores/engine'
import { useSettingsStore } from '@/stores/settings'
import type { ThemeMode } from '@/api/types'

const engine = useEngineStore()
const settings = useSettingsStore()
const isMobile = useMobile()
const route = useRoute()
// 桌面窗口可见性(托盘隐藏/显示,v1.0.4 Agent B):Toast 动画降级钩子。
const { isDesktopVisible } = useDesktopWindow()

/** 顶部/底部导航 4 项(spec §2:概览/用量/系统/设置)。 */
const navItems: { path: string; label: string; icon: LucideIcon }[] = [
  { path: '/overview', label: '概览', icon: LayoutDashboard },
  { path: '/usage', label: '用量', icon: BarChart3 },
  { path: '/system', label: '系统', icon: MonitorCog },
  { path: '/settings', label: '设置', icon: Settings },
]

/** 引擎状态点(design §2.2 + 契约 §2 流语义)。 */
const engineDot = computed<'online' | 'offline' | 'warn' | 'idle'>(() => {
  if (!engine.streamConnected) {
    // 传输层断开:曾建立过通道(SSE 已确认)→「连接断开」;从未建立 →「连接中」
    return engine.streamReady ? 'warn' : 'idle'
  }
  if (!engine.engine) return 'idle' // 通道已开但首帧未到
  return engine.engine.online ? 'online' : 'offline'
})
const engineText = computed(() => {
  switch (engineDot.value) {
    case 'online':
      return '引擎在线'
    case 'offline':
      return '引擎离线'
    case 'warn':
      return '连接断开'
    default:
      return '连接中'
  }
})

/** 主题切换:循环 light→dark→system,经 settings store(乐观应用+PUT+失败回滚 toast)。 */
const THEME_ORDER: ThemeMode[] = ['light', 'dark', 'system']
const THEME_LABEL: Record<ThemeMode, string> = { light: '浅色', dark: '深色', system: '跟随系统' }
const themeIcon = computed(() => {
  switch (settings.themeMode) {
    case 'light':
      return Sun
    case 'dark':
      return Moon
    default:
      return Monitor
  }
})
const themeTitle = computed(() => `外观:${THEME_LABEL[settings.themeMode]}(点击切换)`)
function cycleTheme() {
  const idx = THEME_ORDER.indexOf(settings.themeMode)
  const next = THEME_ORDER[(idx + 1) % THEME_ORDER.length] as ThemeMode
  void settings.setTheme(next)
}

const pageTitle = computed(() => (route.meta.title as string | undefined) ?? 'TokenMonitor')

onMounted(() => {
  engine.init()
  void settings.load()
})
onUnmounted(() => {
  engine.teardown()
})
</script>

<template>
  <div class="app-shell">
    <!-- 桌面顶导(≥768) -->
    <header v-if="!isMobile" class="topnav">
      <div class="topnav-inner">
        <router-link to="/overview" class="brand" aria-label="TokenMonitor 首页">
          <svg
            class="brand-logo"
            width="22"
            height="22"
            viewBox="0 0 24 24"
            fill="none"
            aria-hidden="true"
          >
            <!-- 令牌/图表标记:三根递增柱(token 吞吐意象),单色 brand -->
            <rect x="3.5" y="13" width="4.4" height="7.5" rx="1.4" fill="currentColor" />
            <rect x="9.8" y="8.5" width="4.4" height="12" rx="1.4" fill="currentColor" />
            <rect x="16.1" y="4" width="4.4" height="16.5" rx="1.4" fill="currentColor" />
          </svg>
          <span class="brand-name">TokenMonitor</span>
        </router-link>
        <nav class="nav-menu" aria-label="主导航">
          <router-link v-for="item in navItems" :key="item.path" :to="item.path" class="nav-item">
            {{ item.label }}
          </router-link>
        </nav>
        <div class="nav-right">
          <StatusDot :state="engineDot" :label="engineText" />
          <button
            type="button"
            class="theme-btn"
            :title="themeTitle"
            :aria-label="themeTitle"
            @click="cycleTheme"
          >
            <component :is="themeIcon" :size="16" :stroke-width="1.75" />
          </button>
        </div>
      </div>
</header>

    <!-- 移动顶栏(<768):48px,页名 + 引擎状态点 -->
    <header v-else class="mobtop">
      <span class="mobtop-title">{{ pageTitle }}</span>
      <StatusDot :state="engineDot" />
    </header>

    <main class="content" :class="{ 'content--mobile': isMobile }">
      <!-- keep-alive(契约 §11):概览/用量/系统页缓存实例——页面切换不重初始化数据、
           不回骨架;设置页不进缓存(保持每次进入加载最新设置的现行为)。
           组件名经各视图 defineOptions 显式声明(不依赖文件名推断)。 -->
      <router-view v-slot="{ Component }">
        <keep-alive :include="['OverviewView', 'UsageView', 'SystemView']">
          <component :is="Component" />
        </keep-alive>
      </router-view>
    </main>

    <!-- 移动底部导航(<768):56px + safe-area -->
    <nav v-if="isMobile" class="mobnav" aria-label="主导航">
      <router-link
        v-for="item in navItems"
        :key="item.path"
        :to="item.path"
        class="mobnav-item"
      >
        <component :is="item.icon" :size="22" :stroke-width="1.75" />
        <span class="mobnav-label">{{ item.label }}</span>
</router-link>
    </nav>

    <!-- Toast:Teleport 到 body,脱离父容器 overflow/transform/filter/stacking context(§十二)。 -->
    <Teleport to="body">
      <ToastHost :animate="isDesktopVisible" />
    </Teleport>
  </div>
</template>

<style scoped>
.app-shell {
  min-height: 100dvh;
  background: var(--bg-page);
  color: var(--text-1);
  font-family: var(--font-ui);
}

/* ------------------------------------------------------------ 桌面顶导 */
.topnav {
  position: sticky;
  top: 0;
  z-index: var(--z-nav);
  height: var(--nav-h);
  background: var(--bg-surface);
  border-bottom: 1px solid var(--border);
}
.topnav-inner {
  max-width: var(--content-max);
  margin: 0 auto;
  height: 100%;
  padding: 0 var(--page-pad);
  display: flex;
  align-items: center;
  gap: var(--sp-8);
}
.brand {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  color: var(--text-1);
  text-decoration: none;
  flex: none;
}
.brand-logo {
  color: var(--brand);
  display: block;
}
.brand-name {
  font-size: 15px;
  font-weight: 600;
  letter-spacing: 0.01em;
  white-space: nowrap;
}
.nav-menu {
  display: flex;
  align-items: stretch;
  gap: var(--sp-6);
  height: 100%;
  flex: 1;
  min-width: 0;
}
.nav-item {
  display: flex;
  align-items: center;
  font-size: var(--fs-nav);
  color: var(--text-2);
  text-decoration: none;
  position: relative;
  white-space: nowrap;
  transition: color 120ms ease;
}
.nav-item:hover {
  color: var(--text-1);
}
.nav-item.router-link-active {
  color: var(--brand);
  font-weight: 600;
}
/* active:项内底部 2px brand 细线 */
.nav-item.router-link-active::after {
  content: '';
  position: absolute;
  left: 0;
  right: 0;
  bottom: 0;
  height: 2px;
  border-radius: 1px;
  background: var(--brand);
}
.nav-right {
  display: flex;
  align-items: center;
  gap: var(--sp-4);
  flex: none;
}
.theme-btn {
  width: 32px;
  height: 32px;
  display: flex;
  align-items: center;
  justify-content: center;
  border: none;
  background: transparent;
  border-radius: var(--r-btn);
  color: var(--text-2);
  cursor: pointer;
  transition:
    background 120ms ease,
    color 120ms ease;
}
.theme-btn:hover {
  background: var(--bg-subtle);
  color: var(--text-1);
}
.theme-btn:focus-visible {
  outline: 2px solid var(--brand);
  outline-offset: 1px;
}

/* ------------------------------------------------------------ 内容区 */
.content {
  max-width: var(--content-max);
  margin: 0 auto;
  padding: var(--sp-6) var(--page-pad) var(--sp-10);
}
.content--mobile {
  padding: var(--sp-4) var(--page-pad)
    calc(var(--mobnav-h) + var(--sp-4) + env(safe-area-inset-bottom)); /* 导航高+16px+safe-area,末项不被遮挡 */
}

/* ------------------------------------------------------------ 移动顶栏 */
.mobtop {
  position: sticky;
  top: 0;
  z-index: var(--z-nav);
  height: 48px;
  background: var(--bg-surface);
  border-bottom: 1px solid var(--border);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sp-3);
  padding: 0 var(--sp-4);
}
.mobtop-title {
  font-size: 15px;
  font-weight: 600;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

/* ------------------------------------------------------------ 移动底部导航 */
.mobnav {
  position: fixed;
  left: 0;
  right: 0;
  bottom: 0;
  z-index: var(--z-nav);
  height: calc(var(--mobnav-h) + env(safe-area-inset-bottom));
  padding-bottom: env(safe-area-inset-bottom);
  background: var(--bg-surface);
  border-top: 1px solid var(--border);
  display: flex;
}
.mobnav-item {
  flex: 1;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 3px;
  min-height: 44px; /* 触控目标 ≥44px */
  color: var(--text-3);
  text-decoration: none;
  font-size: 11px;
  transition: color 120ms ease;
}
.mobnav-item.router-link-active {
  color: var(--brand);
}
.mobnav-label {
  line-height: 1;
}
</style>
