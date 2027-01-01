<script setup lang="ts">
// 实时请求 — design-system §5(4):只展示 排队中/预填充/生成中;已完成请求视图层过滤
// (不改 store)。请求完成即从列表移除(store.requests 由 SSE requests 事件驱动)。
// 空闲/无进行中请求 → EmptyState 空状态(引擎离线→wifi-off;在线无请求→inbox)。
// 桌面:DataTable 六列,全部列固定宽度 → 布局稳定不跳动;阶段列 8px 状态点+文字。
// 移动(<768,useMobile):三行式卡片;不可得 →「—」,绝不虚构。
// 标识(契约 §7):主标签 = 槽位编号「槽位 N」(N=slot id);`slot-编号:时间戳` 是内部键
// (列表 key/身份判断保留,row-key=id),不展示;正式请求 ID(引擎 r_NNNN)仅在用量页
// 历史请求记录表展示,本表不出现。
// 术语(契约 §2.4):实时请求/输入 Token/输出 Token/生成速率(单请求)/耗时。
// 紧凑值:实时请求 Token → formatTokenUsage + ExactValue(exactUnit=Token);
// 耗时 → formatLatencyMs;槽位编号保持原始整数(不换算)。
// 新鲜度:requestsStale(请求采集间隔 + offset 校正,useFreshness 提供)→
// 列表有数据时头部显示「更新停摆」过期标记。
import { computed } from 'vue'
import Panel from '@/components/ui/Panel.vue'
import ExactValue from '@/components/ui/ExactValue.vue'
import DataTable from '@/components/DataTable.vue'
import EmptyState from '@/components/ui/EmptyState.vue'
import {
  formatExactInteger,
  formatLatencyMs,
  formatThroughput,
  formatTokenUsage,
} from '@/utils/format'
import { useFreshness } from '@/composables/useFreshness'
import { useMobile } from '@/composables/useMobile'
import { phaseDot, phaseLabel } from './phase'
import { useOverviewData } from './useOverviewData'

const { requests, engineOnline, status } = useOverviewData()
const isMobile = useMobile()
const { requestsStale } = useFreshness()

/** 活跃阶段白名单:排队中/预填充/生成中(已完成不得出现)。 */
const ACTIVE_PHASES = new Set<string>(['waiting', 'prefill', 'decoding'])

const rows = computed(() => (requests.value ?? []).filter(r => ACTIVE_PHASES.has(r.phase)))
const loading = computed(() => status.value === 'loading' && rows.value.length === 0)
const isEmpty = computed(() => !loading.value && rows.value.length === 0)

// 桌面六列(design-system §5(4));每列固定宽度 → 行内容变化时列宽不抖(布局稳定)。
const columns = [
  { key: 'slot_id', title: '槽位', width: '12%' },
  { key: 'phase', title: '阶段', width: '14%' },
  { key: 'input_tokens', title: '输入 Token', align: 'right' as const, numeric: true, width: '16%' },
  { key: 'output_tokens', title: '输出 Token', align: 'right' as const, numeric: true, width: '16%' },
  { key: 'decode_tok_s', title: '生成速率', align: 'right' as const, numeric: true, width: '16%' },
  { key: 'elapsed_ms', title: '耗时', align: 'right' as const, numeric: true, width: '18%' },
]

function speedText(v: unknown): string {
  return formatThroughput(typeof v === 'number' ? v : null)
}
/** 主标签:槽位 N(N=slot id);slot_id 不可得(null/undefined)→「—」。 */
function slotText(v: unknown): string {
  return typeof v === 'number' ? `槽位 ${v}` : '—'
}
/** 耗时 title:完整毫秒值(紧凑展示经 formatLatencyMs)。 */
function elapsedTitle(v: unknown): string | undefined {
  return typeof v === 'number' ? `${formatExactInteger(v)} ms` : undefined
}
</script>

<template>
  <Panel :title="'实时请求'">
    <template #actions>
      <!-- 过期标记(§5):采样长时间未推进且列表有数据时提示;空列表由空态语汇承载 -->
      <span
        v-if="requestsStale && rows.length > 0"
        class="stale-hint"
        title="请求列表长时间未更新(采样停摆);当前列表为最近一次成功采集的结果"
      >更新停摆</span>
    </template>
    <!-- 桌面:DataTable(空态/离线态用 EmptyState 替换表格) -->
    <template v-if="!isMobile">
      <DataTable
        v-if="!isEmpty"
        :columns="columns"
        :rows="rows"
        :loading="loading"
        row-key="id"
      >
        <template #cell-slot_id="{ row }">
          <span class="req-slot">{{ slotText(row.slot_id) }}</span>
        </template>
        <template #cell-phase="{ row }">
          <span class="phase">
            <span class="phase-dot" :style="{ background: phaseDot(row.phase) }"></span>
            {{ phaseLabel(row.phase) }}
          </span>
        </template>
        <template #cell-input_tokens="{ row }">
          <ExactValue
            v-if="typeof row.input_tokens === 'number'"
            :value="row.input_tokens"
            exact-unit="Token"
          >
            {{ formatTokenUsage(row.input_tokens) }}
          </ExactValue>
          <span v-else>—</span>
        </template>
        <template #cell-output_tokens="{ row }">
          <ExactValue
            v-if="typeof row.output_tokens === 'number'"
            :value="row.output_tokens"
            exact-unit="Token"
          >
            {{ formatTokenUsage(row.output_tokens) }}
          </ExactValue>
          <span v-else>—</span>
        </template>
        <template #cell-decode_tok_s="{ row }">{{ speedText(row.decode_tok_s) }}</template>
        <template #cell-elapsed_ms="{ row }">
          <span :title="elapsedTitle(row.elapsed_ms)">{{ formatLatencyMs(row.elapsed_ms) }}</span>
        </template>
      </DataTable>
      <EmptyState
        v-else-if="!engineOnline"
        icon="wifi-off"
        text="引擎离线"
      />
      <EmptyState v-else icon="inbox" text="暂无请求" />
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
            text="引擎离线"
          />
          <EmptyState v-else icon="inbox" text="暂无请求" />
        </li>
      </template>
      <template v-else>
        <li v-for="r in rows" :key="r.id" class="req-card">
          <!-- 行1:ID + 状态 -->
          <div class="req-row1">
            <span class="req-slot">{{ slotText(r.slot_id) }}</span>
            <span class="phase">
              <span class="phase-dot" :style="{ background: phaseDot(r.phase) }"></span>
              {{ phaseLabel(r.phase) }}
            </span>
          </div>
          <!-- 行2:输入 Token + 缓存复用 + 输出 Token(紧凑值 + ExactValue,与桌面一致) -->
          <div class="req-row2">
            <span class="kv-item">
              <span class="kv-label">输入 Token</span>
              <span class="kv-value tnum">
                <ExactValue
                  v-if="typeof r.input_tokens === 'number'"
                  :value="r.input_tokens"
                  exact-unit="Token"
                >
                  {{ formatTokenUsage(r.input_tokens) }}
                </ExactValue>
                <template v-else>—</template>
              </span>
            </span>
            <span class="kv-item">
              <span class="kv-label">缓存复用</span>
              <span class="kv-value tnum">
                <ExactValue
                  v-if="typeof r.cached_tokens === 'number'"
                  :value="r.cached_tokens"
                  exact-unit="Token"
                >
                  {{ formatTokenUsage(r.cached_tokens) }}
                </ExactValue>
                <template v-else>—</template>
              </span>
            </span>
            <span class="kv-item">
              <span class="kv-label">输出 Token</span>
              <span class="kv-value tnum">
                <ExactValue
                  v-if="typeof r.output_tokens === 'number'"
                  :value="r.output_tokens"
                  exact-unit="Token"
                >
                  {{ formatTokenUsage(r.output_tokens) }}
                </ExactValue>
                <template v-else>—</template>
              </span>
            </span>
          </div>
          <!-- 行3:生成速率 + 耗时(槽位已上移行1 主标签) -->
          <div class="req-row3">
            <span class="kv-item">
              <span class="kv-label">生成速率</span>
              <span class="kv-value tnum">{{ speedText(r.decode_tok_s) }}</span>
            </span>
            <span class="kv-item">
              <span class="kv-label">耗时</span>
              <span class="kv-value tnum" :title="elapsedTitle(r.elapsed_ms)">
                {{ formatLatencyMs(r.elapsed_ms) }}
              </span>
            </span>
          </div>
        </li>
      </template>
    </ul>
  </Panel>
</template>

<style scoped>
.stale-hint {
  font-size: 12px;
  color: var(--warn);
  cursor: help;
  white-space: nowrap;
}
.req-slot {
  font-size: 13px;
  font-weight: 500;
  color: var(--text-1);
  white-space: nowrap;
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
/* 布局:行2(输入/缓存复用/输出)三列;行3(生成速率/耗时)两列 */
.req-row2 {
  grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) minmax(0, 1fr);
  gap: 4px 12px;
}
.req-row3 {
  grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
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
/* ≤360px 超窄(如 320):三列网格每列仅 ~90px,值被 overflow-wrap:anywhere 逐字符
 * 折行(「67.8 tok/s」拆成 6 行)→ 改单列 + 值不折行(label 左 value 右,space-between
 * 本就适配)。390 保持三列(实测值在空格处换行,可读)。断点与 tokens 的 ≤360 修复一致。 */
@media (max-width: 360px) {
  .req-row2,
  .req-row3 {
    grid-template-columns: minmax(0, 1fr);
  }
  .kv-value {
    white-space: nowrap;
  }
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
