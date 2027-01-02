<script setup lang="ts">
// 模型信息区 — 层级化展示(契约 §7):
// 行1:状态点 + 状态文字(干净在线不渲染文字,点即状态)+ 模型名(16px/600,长名换行不截断);
// 行2:元数据对——Basalt 及版本 / Lapilli 及版本 / 量化 / 运行时长 / 上下文 / KV 状态
//      (12px text-2;元数据对自带标签前缀,项间仅靠间距分隔,不再加「·」——减少分隔符拥挤;
//      不可得一律「—」,不虚构)。引擎版本成对展示,不再只显版本号。
// 并发请求已移入核心指标区(TodaySummary),此处不再展示(去重)。
// 新鲜度:engineStale = 引擎采样节奏(liveStale 同源:吞吐 tick 逐拍推进,
//      空闲期不误判停摆;旧后端回退 engineStateAt)+ 引擎采集间隔 + offset 校正
//      (useFreshness 内部完成;间隔热更新自动同步,无需重连 SSE)→ 过期显示「更新停摆」。
// 单位:uptime_s=秒(×1000 → formatUptimeMs);offline_since=Unix 毫秒(与当前时刻相减,
//      随 1s 时钟推进);started_at 单位跨采集器不一致,弃用。
import { computed } from 'vue'
import StatusDot from '@/components/StatusDot.vue'
import { formatTokenCapacity, formatUptimeMs } from '@/utils/format'
import { useFreshness } from '@/composables/useFreshness'
import { useNowTick } from '@/composables/useNowTick'
import { useOverviewData } from './useOverviewData'

const { engine, engineOnline } = useOverviewData()
const { engineStale } = useFreshness()
const now = useNowTick()

/** 模型名:缺失回退引擎名(name 契约非空)。长名换行展示(overflow-wrap),不截断成一串。 */
const modelName = computed(() => engine.value?.model ?? engine.value?.name ?? '')

/** 运行时长:uptime_s(秒)×1000 → formatUptimeMs(运行时长术语);不可得 →「运行时长 —」。 */
const uptimeText = computed(() => {
  const u = engine.value?.uptime_s
  if (u !== null && u !== undefined && Number.isFinite(u) && u >= 0) {
    return `运行时长 ${formatUptimeMs(u * 1000)}`
  }
  if (engine.value) return '运行时长 —'
  return ''
})

/** KV 状态:「KV 类型 · used / capacity」(1024 进制 Token 容量档),不可得 →「—」。 */
const kvText = computed(() => {
  const e = engine.value
  if (!e) return ''
  const kv = e.kv
  const usage = kv
    ? `${formatTokenCapacity(kv.used)} / ${kv.capacity !== null && kv.capacity !== undefined ? formatTokenCapacity(kv.capacity) : '—'}`
    : '—'
  return `KV ${e.kv_type ?? '—'} · ${usage}`
})

/** 连接态分类:干净在线(text=「在线」)时模板不渲染状态文字,仅点;其余态渲染彩色文字。 */
const statusView = computed(() => {
  const e = engine.value
  if (!e) return { text: '引擎状态获取中…', dot: 'idle' as const, cls: 'idle' }
  const le = e.last_error ?? ''
  if (engineOnline.value) {
    // partial 态:Online=true 但带「部分接口不可用」LastError(契约 §4)
    if (le.includes('部分接口不可用'))
      return { text: '部分可用', dot: 'warn' as const, cls: 'degraded' }
    return { text: '在线', dot: 'online' as const, cls: '' }
  }
  if (le.includes('认证失败')) return { text: '认证失败', dot: 'offline' as const, cls: 'offline' }
  if (le.includes('超时')) return { text: '超时', dot: 'offline' as const, cls: 'offline' }
  if (le.includes('接口不兼容'))
    return { text: '接口不兼容', dot: 'offline' as const, cls: 'offline' }
  if (le.includes('重连')) return { text: '重连中', dot: 'warn' as const, cls: 'degraded' }
  if (le.includes('正在连接')) return { text: '连接中', dot: 'warn' as const, cls: 'degraded' }
  return { text: '离线', dot: 'offline' as const, cls: 'offline' }
})

/** 干净在线:不渲染状态文字。 */
const showStatusText = computed(() => statusView.value.text !== '在线')

/** 离线时长:自 offline_since(Unix 毫秒)与当前时刻相减,随 1s 时钟推进。 */
const offlineText = computed(() => {
  const since = engine.value?.offline_since
  if (since === null || since === undefined) return ''
  return `离线 ${formatUptimeMs(Math.max(0, now.value - since))}`
})

/** last_error:截断 + title 完整值;空 → 不显示。 */
const lastError = computed(() => engine.value?.last_error?.trim() || '')

interface MetaItem {
  text: string
  title?: string
  warn?: boolean
}

/** 行2 二层分组(任务书 §概览 第一部分):运行簇(引擎+版本/量化/运行时长)与
 *  容量簇(上下文/KV)分簇展示,簇间 1px 竖分隔线;不再平铺拼接。
 *  过期标记/离线信息按状态追加到运行簇尾。 */
interface MetaCluster {
  items: MetaItem[]
}
const metaClusters = computed<MetaCluster[]>(() => {
  const e = engine.value
  if (!e) return []
  const run: MetaItem[] = []
  // 引擎名+版本成对(「Basalt 0.11.0」);后端 name 缺省回退引擎类型名(Basalt 为唯一
  // 引擎类型,契约 §9 要求名称+版本成对,不得只显版本号);版本缺失只显引擎名。
  const engineName = e.name || 'Basalt'
  const pair = [engineName, e.version].filter(Boolean).join(' ')
  if (pair) run.push({ text: pair })
  // Lapilli 版本恢复展示(运行簇内 Basalt 之后):分组不得隐藏原有核心数据(审查 R1-1)
  run.push({ text: `Lapilli ${e.lapilli_version ?? '—'}` })
  run.push({ text: `量化 ${e.quant ?? '—'}` })
  if (uptimeText.value) run.push({ text: uptimeText.value })
  // 新鲜度标记(§5):采样长时间未推进(过期判定含 offset 校正与间隔热同步)。
  if (engineStale.value) {
    run.push({
      text: '更新停摆',
      warn: true,
      title: '引擎状态长时间未更新(采样停摆);当前值为最近一次成功采样的结果',
    })
  }
  if (!engineOnline.value) {
    if (lastError.value) run.push({ text: lastError.value, title: lastError.value })
    if (offlineText.value) run.push({ text: offlineText.value })
  }
  const cap: MetaItem[] = [
    { text: `上下文 ${formatTokenCapacity(e.max_context)}` },
    { text: kvText.value },
  ]
  return [
    { items: run },
    { items: cap },
  ].filter(c => c.items.length > 0)
})
</script>

<template>
  <div class="model-info">
    <div class="mi-row1">
      <span class="mi-status">
        <StatusDot :state="statusView.dot" />
      </span>
      <span v-if="showStatusText" class="status-text" :class="statusView.cls">
        {{ statusView.text }}
      </span>
      <span v-if="engine" class="mi-model">{{ modelName }}</span>
    </div>

    <div v-if="metaClusters.length > 0" class="mi-row2">
      <template v-for="(cluster, ci) in metaClusters" :key="ci">
        <span v-if="ci > 0" class="mi-divider" aria-hidden="true"></span>
        <span class="mi-cluster">
          <template v-for="(item, i) in cluster.items" :key="i">
            <span
              class="mi-item tnum"
              :class="{ warn: item.warn }"
              :title="item.title || undefined"
            >
              {{ item.text }}
            </span>
          </template>
        </span>
      </template>
    </div>
  </div>
</template>

<style scoped>
/* 层级化两行:行1 状态+模型名;行2 元数据二簇。窄屏自然换行,不溢出。
   无 border-bottom:下方 KPI 面板自带边界,避免双重线条。 */
.model-info {
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
  padding: 0;
  min-width: 0;
}
.mi-row1 {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px 10px;
  min-width: 0;
}
.mi-status {
  display: inline-flex;
  align-items: center;
  flex: none;
}
.status-text {
  font-size: 13px;
  font-weight: 600;
  color: var(--ok);
  white-space: nowrap;
}
.status-text.offline {
  color: var(--danger);
}
.status-text.degraded {
  color: var(--warn);
}
.status-text.idle {
  color: var(--text-2);
  font-weight: 400;
}
/* 模型名:18px/600(页面标题 22 之下第一视觉层);长名合理换行,不截断 */
.mi-model {
  min-width: 0;
  font-size: 18px;
  font-weight: 600;
  color: var(--text-1);
  overflow-wrap: anywhere;
}
/* 元数据行:二簇分组,簇内项间距 12px、簇间 16px + 1px 竖分隔线;换行自然 */
.mi-row2 {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px var(--sp-4);
  font-size: var(--fs-aux);
  color: var(--text-2);
  min-width: 0;
}
.mi-cluster {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px var(--sp-3);
  min-width: 0;
}
.mi-divider {
  flex: none;
  width: 1px;
  height: 12px;
  background: var(--border-strong);
}
/* 移动:簇间换行时分隔线悬空无意义,隐藏(留间距即可) */
@media (max-width: 767px) {
  .mi-divider {
    display: none;
  }
}
.mi-item {
  min-width: 0;
  overflow-wrap: anywhere;
}
.mi-item.warn {
  color: var(--warn);
  cursor: help;
}
.tnum {
  font-variant-numeric: tabular-nums;
}
</style>
