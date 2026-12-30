<script setup lang="ts">
// 当前请求 — Phase 6 任务书 §5(4)/ design-system §5(4):只展示 等待中/预填充/生成中;
// 已完成请求视图层过滤(不改 store)。空闲/无活跃请求 → EmptyState 空状态
// (引擎离线→wifi-off;在线无请求→inbox)。
// 桌面:DataTable 六列(请求 ID/阶段/输入/已生成/速度/已运行,design-system §5(4) 列规格);
// 全部列固定宽度 → 布局稳定不跳动(配合 DataTable 固定行高 + row-key);阶段列 8px 状态点+文字(禁彩色 Badge)。
// 移动(<768,useMobile):三行式卡片(字段多于桌面:保留 Phase 2 的 槽位/缓存);
// 不可得 →「—」,绝不虚构。
import { computed } from 'vue'
import Panel from '@/components/ui/Panel.vue'
import DataTable from '@/components/DataTable.vue'
import EmptyState from '@/components/ui/EmptyState.vue'
import { fmtDuration, fmtInt, fmtNum1 } from '@/utils/format'
import { useMobile } from '@/composables/useMobile'
import { phaseDot, phaseLabel } from './phase'
import { useOverviewData } from './useOverviewData'

const { requests, engineOnline, status } = useOverviewData()
const isMobile = useMobile()

/** 活跃阶段白名单:等待中/预填充/生成中(已完成不得出现)。 */
const ACTIVE_PHASES = new Set<string>(['waiting', 'prefill', 'decoding'])

const rows = computed(() => (requests.value ?? []).filter(r => ACTIVE_PHASES.has(r.phase)))
const loading = computed(() => status.value === 'loading' && rows.value.length === 0)
const isEmpty = computed(() => !loading.value && rows.value.length === 0)

// 桌面六列(design-system §5(4));每列固定宽度 → 行内容变化时列宽不抖(布局稳定)。
const columns = [
  { key: 'id', title: '请求 ID', width: '24%' },
  { key: 'phase', title: '阶段', width: '14%' },
  { key: 'input_tokens', title: '输入', align: 'right' as const, numeric: true, width: '14%' },
  { key: 'output_tokens', title: '已生成', align: 'right' as const, numeric: true, width: '14%' },
  { key: 'decode_tok_s', title: '速度(tok/s)', align: 'right' as const, numeric: true, width: '16%' },
  { key: 'elapsed_ms', title: '已运行', align: 'right' as const, numeric: true, width: '18%' },
]

function speedText(v: unknown): string {
  return typeof v === 'number' ? fmtNum1(v) : '—'
}
function speedTextUnit(v: unknown): string {
  return typeof v === 'number' ? `${fmtNum1(v)} tok/s` : '—'
}
/** 槽位编号:#N;slot_id 不可得(null/undefined)→「—」。 */
function slotText(v: unknown): string {
  return typeof v === 'number' ? `#${v}` : '—'
}
</script>

<template>
  <Panel :title="'当前请求'">
    <!-- 桌面:DataTable(空态/离线态用 EmptyState 替换表格) -->
    <template v-if="!isMobile">
      <DataTable
        v-if="!isEmpty"
        :columns="columns"
        :rows="rows"
        :loading="loading"
        row-key="id"
      >
        <template #cell-id="{ row }">
          <span class="req-id" :title="row.id">{{ row.id }}</span>
        </template>
        <template #cell-phase="{ row }">
          <span class="phase">
            <span class="phase-dot" :style="{ background: phaseDot(row.phase) }"></span>
            {{ phaseLabel(row.phase) }}
          </span>
        </template>
        <template #cell-input_tokens="{ row }">{{ fmtInt(row.input_tokens) }}</template>
        <template #cell-output_tokens="{ row }">{{ fmtInt(row.output_tokens) }}</template>
        <template #cell-decode_tok_s="{ row }">{{ speedText(row.decode_tok_s) }}</template>
        <template #cell-elapsed_ms="{ row }">{{ fmtDuration(row.elapsed_ms) }}</template>
      </DataTable>
      <EmptyState
        v-else-if="!engineOnline"
        icon="wifi-off"
        text="引擎离线,无请求数据"
      />
      <EmptyState v-else icon="inbox" text="暂无进行中的请求" />
    </template>

    <!-- 移动:三行式卡片 -->
    <ul v-else class="req-list">
      <template v-if="loading">
        <li class="req-loading">加载请求…</li>
      </template>
      <template v-else-if="isEmpty">
        <li class="req-empty">
          <EmptyState
            v-if="!engineOnline"
            icon="wifi-off"
            text="引擎离线,无请求数据"
          />
          <EmptyState v-else icon="inbox" text="暂无进行中的请求" />
        </li>
      </template>
      <template v-else>
        <li v-for="r in rows" :key="r.id" class="req-card">
          <!-- 行1:ID + 状态 -->
          <div class="req-row1">
            <span class="req-id" :title="r.id">{{ r.id }}</span>
            <span class="phase">
              <span class="phase-dot" :style="{ background: phaseDot(r.phase) }"></span>
              {{ phaseLabel(r.phase) }}
            </span>
          </div>
          <!-- 行2:输入 + 缓存 + 已生成 -->
          <div class="req-row2">
            <span class="kv-item">
              <span class="kv-label">输入</span>
              <span class="kv-value tnum">{{ fmtInt(r.input_tokens) }}</span>
            </span>
            <span class="kv-item">
              <span class="kv-label">缓存</span>
              <span class="kv-value tnum">{{ fmtInt(r.cached_tokens) }}</span>
            </span>
            <span class="kv-item">
              <span class="kv-label">已生成</span>
              <span class="kv-value tnum">{{ fmtInt(r.output_tokens) }}</span>
            </span>
          </div>
          <!-- 行3:槽位 + 速度 + 运行时间 -->
          <div class="req-row3">
            <span class="kv-item">
              <span class="kv-label">槽位</span>
              <span class="kv-value tnum">{{ slotText(r.slot_id) }}</span>
            </span>
            <span class="kv-item">
              <span class="kv-label">速度</span>
              <span class="kv-value tnum">{{ speedTextUnit(r.decode_tok_s) }}</span>
            </span>
            <span class="kv-item">
              <span class="kv-label">运行</span>
              <span class="kv-value tnum">{{ fmtDuration(r.elapsed_ms) }}</span>
            </span>
          </div>
        </li>
      </template>
    </ul>
  </Panel>
</template>

<style scoped>
.req-id {
  font-size: 13px;
  color: var(--text-1);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  display: block;
  max-width: 100%;
  min-width: 0;
}
.phase {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  color: var(--text-2);
  white-space: nowrap;
  flex: none;
}
.phase-dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  flex: none;
}
.tnum {
  font-variant-numeric: tabular-nums;
}

/* 移动端三行式卡片 */
.req-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 8px;
  min-width: 0;
}
.req-card {
  background: var(--bg-surface);
  border: 1px solid var(--border);
  border-radius: var(--r-container);
  padding: 12px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
}
.req-row1,
.req-row2,
.req-row3 {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
  gap: 4px 16px;
  align-items: baseline;
  min-width: 0;
}
/* Phase 2:行2(输入/缓存/已生成)与行3(槽位/速度/运行)为三列 */
.req-row2,
.req-row3 {
  grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) minmax(0, 1fr);
  gap: 4px 12px;
}
.req-row1 {
  grid-template-columns: minmax(0, 1fr) auto;
}
.kv-item {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 8px;
  min-width: 0;
}
.kv-label {
  font-size: 12px;
  color: var(--text-3);
  white-space: nowrap;
}
.kv-value {
  font-size: 13px;
  color: var(--text-1);
  overflow-wrap: anywhere;
}
.req-loading,
.req-empty {
  list-style: none;
  font-size: 13px;
  color: var(--text-3);
  text-align: center;
  padding: 16px 0;
}
.req-loading {
  padding: 24px 0;
}
</style>
