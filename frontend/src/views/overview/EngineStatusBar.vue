<script setup lang="ts">
// 引擎状态行 — Phase 6 任务书 §5 / design-system §5(1):单行(min-height 44px,底 1px border)。
// 在线:StatusDot online + 模型名 16px/600(截断+tooltip,不撑破布局)+ 「·」+ 引擎名/版本 13px text-2
//        + (真实模式实测:lapilli/量化/上下文)+ 「运行 33h 51m」+ 「并发 1/2」(读 engine.concurrency,不硬编码);
//        右侧:KV 容量 12px text-3。干净在线不渲染状态文字(点即状态);
//        降级/离线态(部分可用/重连中/连接中/认证失败/超时/接口不兼容)显示彩色状态文字。
// 离线:StatusDot offline + 「引擎离线」(danger)+ last_error(12px text-3 截断+tooltip)+ 自 offline_since 的离线时长。
// 单位考证:uptime_s=秒(各采集器一致,×1000→fmtDuration);offline_since=Unix 毫秒(直接相减);
//           started_at 单位跨采集器不一致(basalt 路径=秒,mock=毫秒),弃用。
// 演示模式:保持 Phase 1.5/2 视觉基线(无 lapilli/量化/上下文/KV 类型;右侧「演示数据」chip)。
import { computed } from 'vue'
import StatusDot from '@/components/StatusDot.vue'
import { fmtDuration, fmtInt } from '@/utils/format'
import { useNowTick } from './useNowTick'
import { useOverviewData } from './useOverviewData'

const { engine, engineOnline, demoMode } = useOverviewData()
const now = useNowTick()

/** 模型名:title 截断提示用;缺失回退引擎名(name 契约非空)。 */
const modelName = computed(() => engine.value?.model ?? engine.value?.name ?? '')

/** 引擎名/版本(「Basalt · 0.1.0」);版本缺失只显引擎名。 */
const engineLabel = computed(() => {
  const e = engine.value
  if (!e) return ''
  return [e.name, e.version].filter(Boolean).join(' · ')
})

/**
 * 运行时长:uptime_s(秒)×1000 → fmtDuration(「运行 33h 51m」)。
 * 真实模式:不可得 →「运行 —」(契约 §5);演示模式:不可得 → 不渲染(Phase 2 基线)。
 */
const uptimeText = computed(() => {
  const u = engine.value?.uptime_s
  if (u !== null && u !== undefined && Number.isFinite(u) && u >= 0) {
    return `运行 ${fmtDuration(u * 1000)}`
  }
  if (engine.value && !demoMode.value) return '运行 —'
  return ''
})

/** 并发 running/slots(不硬编码,从数据读);不可得 →「并发 —」,绝不虚构。 */
const concurrencyText = computed(() => {
  const c = engine.value?.concurrency
  if (!c || c.slots === null || c.slots === undefined) return '并发 —'
  return `并发 ${c.running}/${c.slots}`
})

/** 并发 title:运行/槽位 + 排队数非零时披露(不撑破单行)。 */
const concurrencyTitle = computed(() => {
  const c = engine.value?.concurrency
  if (!c) return ''
  const base = `运行中 ${c.running} / 槽位 ${c.slots}`
  return c.queued > 0 ? `${base} · 排队 ${c.queued}` : base
})

/** KV 容量:演示=「KV used / capacity」(无 capacity→「KV —」);真实=「KV 类型 · used / capacity」,不可得→「—」。 */
const kvText = computed(() => {
  const kv = engine.value?.kv
  if (demoMode.value) {
    if (!kv || kv.capacity === null || kv.capacity === undefined) return 'KV —'
    return `KV ${fmtInt(kv.used)} / ${fmtInt(kv.capacity)}`
  }
  const type = engine.value?.kv_type ?? '—'
  const usage = kv
    ? `${fmtInt(kv.used)} / ${kv.capacity !== null && kv.capacity !== undefined ? fmtInt(kv.capacity) : '—'}`
    : '—'
  return `KV ${type} · ${usage}`
})

/** lapilli 版本(真实模式;实测字段,不可得 → —)。 */
const lapilliText = computed(() => `lapilli ${engine.value?.lapilli_version ?? '—'}`)
/** 量化方式(真实模式;实测字段,不可得 → —)。 */
const quantText = computed(() => `量化 ${engine.value?.quant ?? '—'}`)
/** 上下文长度(真实模式;实测字段,不可得 → —)。 */
const contextText = computed(() => {
  const v = engine.value?.max_context
  return `上下文 ${v !== null && v !== undefined ? fmtInt(v) : '—'}`
})

/**
 * 连接态分类(契约 §4/§5;Phase 2 statusFields 文案):
 * 干净在线(text=「在线」)时模板不渲染状态文字,仅点;其余态渲染彩色文字。
 */
const statusView = computed(() => {
  const e = engine.value
  if (!e) return { text: '引擎状态获取中…', dot: 'idle' as const, cls: 'idle' }
  if (demoMode.value) {
    return engineOnline.value
      ? { text: '在线', dot: 'online' as const, cls: '' }
      : { text: '引擎离线', dot: 'offline' as const, cls: 'offline' }
  }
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

/** 干净在线(含演示在线):不渲染状态文字。 */
const showStatusText = computed(() => statusView.value.text !== '在线')

/** 离线时长:自 offline_since(Unix 毫秒,直接相减),随 1s 时钟推进。 */
const offlineText = computed(() => {
  const since = engine.value?.offline_since
  if (since === null || since === undefined) return ''
  return `离线 ${fmtDuration(Math.max(0, now.value - since))}`
})

/** last_error:12px text-3,截断+tooltip;空 → 不显示。 */
const lastError = computed(() => engine.value?.last_error?.trim() || '')
</script>

<template>
  <div class="model-bar">
    <span class="item status-item">
      <StatusDot :state="statusView.dot" />
      <span v-if="showStatusText" class="status-text" :class="statusView.cls">
        {{ statusView.text }}
      </span>
    </span>

    <template v-if="engine">
      <span class="item model" :title="modelName">{{ modelName }}</span>
      <template v-if="engineLabel">
        <span class="item sep" aria-hidden="true">·</span>
        <span class="item sub tnum">{{ engineLabel }}</span>
      </template>
      <!-- 真实模式实测引擎信息(契约 §5):不可得一律 —;演示模式不渲染(Phase 1.5 视觉基线) -->
      <template v-if="!demoMode">
        <span class="item sub tnum">{{ lapilliText }}</span>
        <span class="item sub tnum">{{ quantText }}</span>
        <span class="item sub tnum">{{ contextText }}</span>
      </template>
      <span v-if="uptimeText" class="item sub tnum">{{ uptimeText }}</span>
      <span class="item sub tnum" :title="concurrencyTitle || undefined">{{ concurrencyText }}</span>
      <span v-if="!engineOnline && lastError" class="item error" :title="lastError">
        {{ lastError }}
      </span>
      <span v-if="offlineText" class="item sub tnum">{{ offlineText }}</span>
    </template>

    <span class="item kv tnum">{{ kvText }}</span>
    <span v-if="demoMode" class="item demo-chip">演示数据</span>
  </div>
</template>

<style scoped>
/* 单行(min-height 44px,底 1px border,design-system §5(1));窄屏自然换行,不溢出 */
.model-bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 14px;
  min-height: 44px;
  padding: 6px 0 8px;
  border-bottom: 1px solid var(--border);
  min-width: 0;
}
.item {
  min-width: 0;
}
.status-item {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex: none;
}
.status-text {
  font-size: 13px;
  font-weight: 600;
  color: var(--ok);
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
/* 模型名:16px/600;可截断(ellipsis + title),不撑破容器 */
.model {
  font-size: 16px;
  font-weight: 600;
  color: var(--text-1);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  max-width: 100%;
  flex: 0 1 auto;
}
.sep {
  font-size: 13px;
  color: var(--text-3);
  flex: none;
}
.sub {
  font-size: 13px;
  color: var(--text-2);
}
.kv {
  font-size: 12px;
  color: var(--text-3);
  margin-left: auto;
}
/* 长错误信息:可截断 + title 完整值 */
.error {
  font-size: 12px;
  color: var(--text-3);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  flex: 0 1 auto;
}
.demo-chip {
  flex: none;
  font-size: 12px;
  color: var(--brand);
  background: var(--brand-soft);
  border-radius: var(--r-badge);
  padding: 2px 8px;
}
.tnum {
  font-variant-numeric: tabular-nums;
}
/* 窄屏:KV 不再 margin-left:auto 独占,跟随自然换行 */
@media (max-width: 767px) {
  .kv {
    margin-left: 0;
  }
}
</style>