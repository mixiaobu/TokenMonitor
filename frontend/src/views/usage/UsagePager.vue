<script setup lang="ts">
// 明细分页器:桌面 30px 紧凑控件;移动按钮 ≥44px(触控目标)、控件 flex-wrap 可换行、
// 信息文字居中独立一行。禁用/加载态统一置灰。
import { computed } from 'vue'
import { formatExactInteger } from '@/utils/format'

const props = defineProps<{
  page: number
  pageSize: number
  total: number
  loading?: boolean
}>()

const emit = defineEmits<{ (e: 'update:page', page: number): void }>()

const totalPages = computed(() => Math.max(1, Math.ceil(props.total / props.pageSize)))
const rangeText = computed(() => {
  if (props.total === 0) return '暂无数据'
  const start = (props.page - 1) * props.pageSize + 1
  const end = Math.min(props.page * props.pageSize, props.total)
  return `第 ${formatExactInteger(start)}–${formatExactInteger(end)} 条,共 ${formatExactInteger(props.total)} 条`
})

function go(p: number): void {
  if (props.loading) return
  emit('update:page', p)
}
</script>

<template>
  <div class="pager">
    <span class="pager-info">{{ rangeText }}</span>
    <div class="pager-controls">
      <button
        type="button"
        class="btn btn-secondary pager-btn"
        :disabled="props.page <= 1 || props.loading"
        @click="go(props.page - 1)"
      >
        上一页
      </button>
      <span class="pager-page">{{ props.page }} / {{ totalPages }}</span>
      <button
        type="button"
        class="btn btn-secondary pager-btn"
        :disabled="props.page >= totalPages || props.loading"
        @click="go(props.page + 1)"
      >
        下一页
      </button>
    </div>
  </div>
</template>

<style scoped>
.pager {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--sp-3);
  padding: var(--sp-3) 0 0;
  min-width: 0;
}

.pager-info {
  font-size: 12.5px;
  color: var(--text-3);
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.pager-controls {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  min-width: 0;
}

.pager-page {
  font-size: 12.5px;
  color: var(--text-2);
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.pager-btn {
  height: 30px;
  padding: 0 12px;
  font-size: 12.5px;
}

@media (max-width: 767px) {
  .pager {
    flex-direction: column;
    align-items: center;
    gap: var(--sp-2);
  }

  .pager-controls {
    width: 100%;
    justify-content: space-between;
    flex-wrap: wrap;
  }

  .pager-btn {
    height: 44px;
    min-height: 44px;
    padding: 0 16px;
    font-size: 13.5px;
  }
}
</style>