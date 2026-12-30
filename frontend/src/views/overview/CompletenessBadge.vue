<script setup lang="ts">
// Phase 3.5 §九:低干扰「部分统计」标识 — 仅在今日用量统计不完整时渲染
// (partial/estimated_time/unknown;complete/empty/旧后端无字段 → 不渲染,向后兼容)。
// 悬停或点击展示:统计开始时间 / 数据来源 / 缺口时间 / 受影响指标。
// 不重设计 UI:复用 Badge(design-system §3),弹出层为绝对定位小卡,不占布局空间。
import { computed, ref } from 'vue'
import Badge from '@/components/Badge.vue'
import { completenessText, fmtFullDateTime, gapKindText } from '../usage/format'
import { useOverviewData } from './useOverviewData'

const { usageCompleteness, usageStartedAt, todayGaps, demoMode } = useOverviewData()

/** 点击固定弹出(再点收起);悬停临时展示由 CSS :hover 处理。 */
const pinned = ref(false)

const startedText = computed(() => {
  const t = usageStartedAt.value
  if (!t || t <= 0) return '暂无记录(尚无请求被统计)'
  return fmtFullDateTime(t)
})

const sourceText = computed(() => (demoMode.value ? '演示数据(demo)' : '真实引擎(live)'))

const gapLines = computed<string[]>(() => {
  const gaps = todayGaps.value
  if (!gaps || gaps.length === 0) return ['今日无缺口']
  return gaps.map((g) => {
    const from = fmtFullDateTime(g.start_ts)
    const to = g.end_ts > 0 ? fmtFullDateTime(g.end_ts) : '持续中'
    return `${gapKindText(g.kind)}:${from} ~ ${to}`
  })
})

const affectedText = computed(() => {
  switch (usageCompleteness.value) {
    case 'partial':
      return '今日 Token/请求统计存在时间缺口,缺口期间的请求无法恢复'
    case 'estimated_time':
      return '今日统计按时间估算(无完整明细背书),数值为估算值'
    case 'unknown':
      return "通道A未覆盖今日窗口,无法背书完整性,数值以通道B明细为准"
    default:
      return '—'
  }
})
</script>

<template>
  <span
    v-if="usageCompleteness === 'partial' || usageCompleteness === 'estimated_time' || usageCompleteness === 'unknown'"
    class="cb-wrap"
    :class="{ pinned }"
    @click="pinned = !pinned"
  >
    <Badge
      tone="warn"
      text="部分统计"
      :title="`完整性:${completenessText(usageCompleteness)} — 悬停/点击查看明细`"
    />
    <div class="cb-pop" role="tooltip">
      <div class="cb-row">
        <i>统计开始时间</i>
        <b>{{ startedText }}</b>
      </div>
      <div class="cb-row">
        <i>数据来源</i>
        <b>{{ sourceText }}</b>
      </div>
      <div class="cb-row cb-gaps">
        <i>缺口时间</i>
        <b>
          <span v-for="(line, i) in gapLines" :key="i" class="cb-gap-line">{{ line }}</span>
        </b>
      </div>
      <div class="cb-row">
        <i>受影响指标</i>
        <b>{{ affectedText }}</b>
      </div>
    </div>
  </span>
</template>

<style scoped>
.cb-wrap {
  position: relative;
  display: inline-flex;
  cursor: help;
  min-width: 0;
}

.cb-pop {
  display: none;
  position: absolute;
  z-index: 30;
  top: calc(100% + 6px);
  left: 0;
  min-width: 260px;
  max-width: min(360px, 80vw);
  padding: var(--sp-3);
  background: var(--bg-surface);
  border: 1px solid var(--border);
  border-radius: var(--r-container);
  box-shadow: var(--shadow-pop);
  font-size: 12px;
  line-height: 1.5;
}

.cb-wrap:hover .cb-pop,
.cb-wrap.pinned .cb-pop {
  display: block;
}

.cb-row {
  display: flex;
  align-items: baseline;
  gap: var(--sp-2);
  min-width: 0;
}

.cb-row + .cb-row {
  margin-top: 4px;
}

.cb-row i {
  font-style: normal;
  color: var(--text-3);
  white-space: nowrap;
  flex: none;
}

.cb-row b {
  font-weight: 400;
  color: var(--text-1);
  min-width: 0;
  overflow-wrap: anywhere;
}

.cb-gaps b {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.cb-gap-line {
  font-variant-numeric: tabular-nums;
}

@media (max-width: 767px) {
  .cb-pop {
    min-width: 220px;
    max-width: min(320px, calc(100vw - 32px));
  }
}
</style>