<script setup lang="ts">
// 紧凑表格 — design-system §3:表头 12px/500 text-3,行高 40px,行底 1px border,悬停 bg-subtle;
// numeric 列右对齐 tabular;表头可点击 emit sort(key)(内部跟踪方向:首点 desc,重复点击切换);
// 空态居中 120px;loading 时表头下边框替换为 2px 细进度条。禁止斑马纹/大圆角/阴影。
// 分页由页面自绘(组件无分页 props);移动端转列表由页面用 useMobile() 处理。
import { ArrowDown, ArrowUp } from 'lucide-vue-next'
import { ref } from 'vue'
import { formatExactInteger } from '@/utils/format'

export interface DataTableColumn {
  key: string
  title: string
  align?: 'left' | 'right'
  width?: string
  numeric?: boolean
}

const props = withDefaults(
  defineProps<{
    columns: DataTableColumn[]
    rows: Record<string, any>[]
    loading?: boolean
    empty?: string
    rowKey?: string
  }>(),
  { loading: false, empty: '暂无数据' },
)

const emit = defineEmits<{
  sort: [key: string]
}>()

// 排序方向内部跟踪(与页面约定:新 key 首点=desc,重复点击切换;页面 @sort 同规则处理 order)
const activeSortKey = ref<string | null>(null)
const activeSortDir = ref<'asc' | 'desc'>('desc')

function onSortClick(col: DataTableColumn) {
  if (activeSortKey.value === col.key) {
    activeSortDir.value = activeSortDir.value === 'desc' ? 'asc' : 'desc'
  } else {
    activeSortKey.value = col.key
    activeSortDir.value = 'desc'
  }
  emit('sort', col.key)
}

/** 默认单元格渲染:整数千分位;浮点原样(后端已 1 位小数);null/undefined →「—」。 */
function cellText(value: unknown): string {
  if (value === null || value === undefined) return '—'
  if (typeof value === 'number') {
    return Number.isInteger(value) ? formatExactInteger(value) : String(value)
  }
  return String(value)
}

function rowId(row: Record<string, any>, index: number): string | number {
  if (props.rowKey) {
    const v = row[props.rowKey]
    if (v !== null && v !== undefined) return v as string | number
  }
  return index
}
</script>

<template>
  <div class="data-table-wrap">
    <table class="data-table">
      <thead>
        <tr>
          <th
            v-for="col in columns"
            :key="col.key"
            :class="{ sortable: true, numeric: col.numeric }"
            :style="col.width ? { width: col.width } : undefined"
            @click="onSortClick(col)"
          >
            <span class="th-inner" :class="col.align ?? (col.numeric ? 'right' : 'left')">
              {{ col.title }}
              <span v-if="activeSortKey === col.key" class="sort-arrow">
                <ArrowUp v-if="activeSortDir === 'asc'" :size="12" :stroke-width="1.75" />
                <ArrowDown v-else :size="12" :stroke-width="1.75" />
              </span>
            </span>
          </th>
        </tr>
        <tr v-if="loading" class="loading-row" aria-hidden="true">
          <td :colspan="columns.length">
            <div class="loading-bar" />
          </td>
        </tr>
      </thead>
      <tbody>
        <tr v-for="(row, i) in rows" :key="rowId(row, i)">
          <td
            v-for="col in columns"
            :key="col.key"
            :class="{ numeric: col.numeric }"
            :style="col.width ? { width: col.width } : undefined"
          >
            <div class="td-inner" :class="col.align ?? (col.numeric ? 'right' : 'left')">
              <slot :name="`cell-${col.key}`" :row="row" :value="row[col.key]" :index="i">
                {{ cellText(row[col.key]) }}
              </slot>
            </div>
          </td>
        </tr>
        <tr v-if="!loading && rows.length === 0" class="empty-row">
          <td :colspan="columns.length">
            <div class="empty-cell">
              <slot name="empty">
                <span class="empty-text">{{ empty }}</span>
              </slot>
            </div>
          </td>
        </tr>
      </tbody>
    </table>
  </div>
</template>

<style scoped>
.data-table-wrap {
  width: 100%;
  overflow-x: auto;
}
.data-table {
  width: 100%;
  border-collapse: collapse;
  font-variant-numeric: tabular-nums;
}
th {
  font-size: 12px;
  font-weight: 500;
  color: var(--text-3);
  text-align: left;
  height: 32px;
  padding: 0 var(--sp-2);
  border-bottom: 1px solid var(--border);
  cursor: pointer;
  user-select: none;
  white-space: nowrap;
}
th:first-child {
  padding-left: 0;
}
th:last-child {
  padding-right: 0;
}
.th-inner {
  display: inline-flex;
  align-items: center;
  gap: 2px;
}
.th-inner.right {
  justify-content: flex-end;
  width: 100%;
}
.sort-arrow {
  display: inline-flex;
  color: var(--text-3);
}
td {
  height: 40px;
  padding: 0 var(--sp-2);
  font-size: var(--fs-body);
  color: var(--text-1);
  border-bottom: 1px solid var(--border);
}
td:first-child {
  padding-left: 0;
}
td:last-child {
  padding-right: 0;
}
.td-inner {
  display: block;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.td-inner.right {
  text-align: right;
}
tbody tr:hover td {
  background: var(--bg-subtle);
}
/* loading:细进度条替换表头下边框 */
.loading-row td {
  height: 2px;
  padding: 0;
  border-bottom: none;
  background: transparent;
}
.loading-row:hover td {
  background: transparent;
}
.loading-bar {
  height: 2px;
  background: var(--brand);
  border-radius: 1px;
  animation: dt-loading 1.2s ease-in-out infinite;
  width: 30%;
}
@keyframes dt-loading {
  0% {
    margin-left: -30%;
  }
  100% {
    margin-left: 100%;
  }
}
/* 空态:居中 text-3 13px,高 120px */
.empty-row td {
  border-bottom: none;
  height: 120px;
}
.empty-row:hover td {
  background: transparent;
}
.empty-cell {
  height: 120px;
  display: flex;
  align-items: center;
  justify-content: center;
}
.empty-text {
  font-size: 13px;
  color: var(--text-3);
}
</style>
