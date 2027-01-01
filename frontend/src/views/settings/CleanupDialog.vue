<script setup lang="ts">
// 清理数据对话框:清理类型 × 时间范围 → 预览(删除范围/预计删除数/统计去留)→ 确认。
// 每种清理类型附一行用户语言说明(typeDesc);「清空全部用量数据」仅对「全部时间」
// 范围合法,且需两步确认(防误触,不可恢复)。
// 清理成功后后端发布 usage_updated(SSE),各数据页自动刷新;本组件另 emit
// cleaned(result),供需要后续动作的调用方跟进。
// 仅本机回环客户端可清理(后端 403 强制);远程客户端在设置页入口即禁用。
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import SegmentedControl from '@/components/ui/SegmentedControl.vue'
import SettingRow from '@/components/settings/SettingRow.vue'
import { ApiError, getCleanupPreview, runCleanup } from '@/api/client'
import type { CleanupPreview, CleanupResult, CleanupScope, CleanupType } from '@/api/client'
import { formatExactInteger } from '@/utils/format'
import { useToast } from '@/composables/useToast'

const props = defineProps<{ open: boolean }>()

const emit = defineEmits<{
  close: []
  cleaned: [result: CleanupResult]
}>()

const TYPE_OPTIONS: { label: string; value: CleanupType }[] = [
  { label: '仅清理请求记录', value: 'requests' },
  { label: '清理历史数据', value: 'history' },
  { label: '清空全部用量数据', value: 'all' },
]
const SCOPE_OPTIONS: { label: string; value: CleanupScope }[] = [
  { label: '7天以前', value: '7d' },
  { label: '30天以前', value: '30d' },
  { label: '90天以前', value: '90d' },
  { label: '全部时间', value: 'all' },
]

const cleanupType = ref<CleanupType>('requests')
const scope = ref<CleanupScope>('7d')
const confirmArmed = ref(false)

const preview = ref<CleanupPreview | null>(null)
const previewLoading = ref(false)
const previewError = ref<string | null>(null)
const submitting = ref(false)
const cleanupError = ref<string | null>(null)

const dialogEl = ref<HTMLDivElement | null>(null)

/** 清空全部仅允许「全部时间」范围。 */
const effectiveScope = computed<CleanupScope>(() =>
  cleanupType.value === 'all' ? 'all' : scope.value,
)
const scopeOptions = computed(() =>
  SCOPE_OPTIONS.map((o) => ({
    ...o,
    disabled: cleanupType.value === 'all' && o.value !== 'all',
  })),
)

// ---------------------------------------------------------------------------
// 预览:类型/范围变化即重取;令牌丢弃过期响应(快速切换时防乱序覆盖)
// ---------------------------------------------------------------------------
let previewToken = 0

async function loadPreview(): Promise<void> {
  const token = ++previewToken
  previewLoading.value = true
  previewError.value = null
  try {
    const res = await getCleanupPreview(cleanupType.value, effectiveScope.value)
    if (token !== previewToken) return
    preview.value = res
  } catch (e) {
    if (token !== previewToken) return
    preview.value = null
    previewError.value = e instanceof ApiError ? e.message : '预览加载失败,请重试'
  } finally {
    if (token === previewToken) previewLoading.value = false
  }
}

function onTypeChange(v: string | number): void {
  cleanupType.value = v as CleanupType
  if (cleanupType.value === 'all') scope.value = 'all'
  confirmArmed.value = false
  void loadPreview()
}

function onScopeChange(v: string | number): void {
  scope.value = v as CleanupScope
  confirmArmed.value = false
  void loadPreview()
}

// ---------------------------------------------------------------------------
// 确认清理
// ---------------------------------------------------------------------------

/** 无可删数据(preview 无范围)或加载中/出错/提交中时禁用确认。 */
const confirmBlocked = computed(
  () =>
    submitting.value ||
    previewLoading.value ||
    previewError.value !== null ||
    preview.value === null ||
    preview.value.from === null,
)

/** 清理类型的用户语言说明(替代面向开发者的「基线/通道」解释)。 */
const typeDesc = computed(() => {
  switch (cleanupType.value) {
    case 'requests':
      return '保留用量统计,仅删除请求明细'
    case 'history':
      return '删除所选时间范围内的用量和请求记录'
    default:
      return '清空后将重新统计用量,软件设置保持不变'
  }
})

const confirmLabel = computed(() => {
  if (submitting.value) return '清理中…'
  if (cleanupType.value === 'all' && !confirmArmed.value) return '确认清空'
  return '确认清理'
})

async function onConfirm(): Promise<void> {
  if (confirmBlocked.value) return
  // 清空全部不可恢复:第一步只进入确认态,第二步才执行。
  if (cleanupType.value === 'all' && !confirmArmed.value) {
    confirmArmed.value = true
    return
  }
  submitting.value = true
  cleanupError.value = null
  try {
    const res = await runCleanup(cleanupType.value, effectiveScope.value)
    useToast().success('清理完成')
    emit('cleaned', res)
    emit('close')
  } catch (e) {
    cleanupError.value = e instanceof ApiError ? e.message : '清理失败,请重试'
  } finally {
    submitting.value = false
  }
}

function requestClose(): void {
  if (submitting.value) return
  emit('close')
}

// ---------------------------------------------------------------------------
// 打开/关闭生命周期:重置状态、聚焦对话框、管理 ESC 监听
// ---------------------------------------------------------------------------

function reset(): void {
  cleanupType.value = 'requests'
  scope.value = '7d'
  confirmArmed.value = false
  preview.value = null
  previewError.value = null
  cleanupError.value = null
}

function onKeydown(e: KeyboardEvent): void {
  if (e.key === 'Escape') requestClose()
}

watch(
  () => props.open,
  (open) => {
    if (open) {
      reset()
      void loadPreview()
      void nextTick(() => dialogEl.value?.focus())
      window.addEventListener('keydown', onKeydown)
    } else {
      window.removeEventListener('keydown', onKeydown)
    }
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeydown)
})

// ---------------------------------------------------------------------------
// 预览展示文本
// ---------------------------------------------------------------------------

const rangeText = computed(() => {
  const p = preview.value
  if (!p || p.from === null || p.to === null) return '范围内暂无数据'
  return `${p.from} 至 ${p.to}`
})

const deleteSummary = computed(() => {
  const est = preview.value?.estimated
  if (!est) return ''
  return [
    `请求记录 ${formatExactInteger(est.requests)}`,
    `小时统计 ${formatExactInteger(est.hourly_buckets)}`,
    `每日统计 ${formatExactInteger(est.daily_rows)}`,
    `缺失时段 ${formatExactInteger(est.gaps)}`,
  ].join(' · ')
})

const keepsSummaryText = computed(() =>
  preview.value?.keeps_summary ? '保留小时统计与每日统计' : '小时统计与每日统计一并删除',
)
</script>

<template>
  <div v-if="open" class="cleanup-overlay" @click.self="requestClose">
    <div
      ref="dialogEl"
      class="cleanup-dialog"
      role="dialog"
      aria-modal="true"
      aria-labelledby="cleanup-dialog-title"
      tabindex="-1"
    >
      <div class="dialog-head">
        <h2 id="cleanup-dialog-title" class="dialog-title">清理数据</h2>
        <button
          type="button"
          class="btn btn-ghost dialog-close"
          aria-label="关闭"
          :disabled="submitting"
          @click="requestClose"
        >
          ✕
        </button>
      </div>

      <div class="dialog-body">
        <SettingRow label="清理类型" width="fill">
          <SegmentedControl
            :options="TYPE_OPTIONS"
            :model-value="cleanupType"
            aria-label="清理类型"
            :block="true"
            @update:model-value="onTypeChange"
          />
        </SettingRow>
        <p class="type-desc">{{ typeDesc }}</p>

        <SettingRow label="时间范围" width="fill">
          <SegmentedControl
            :options="scopeOptions"
            :model-value="effectiveScope"
            aria-label="时间范围"
            :block="true"
            @update:model-value="onScopeChange"
          />
        </SettingRow>

        <div class="preview">
          <p v-if="previewLoading" class="preview-hint">正在计算预览…</p>
          <div v-else-if="previewError" class="preview-error">
            <span>{{ previewError }}</span>
            <button type="button" class="btn btn-ghost preview-retry" @click="loadPreview">
              重试
            </button>
          </div>
          <template v-else-if="preview">
            <div class="preview-row">
              <span class="preview-label">影响时间范围</span>
              <span class="preview-value">{{ rangeText }}</span>
            </div>
            <div class="preview-row">
              <span class="preview-label">预计删除</span>
              <span class="preview-value">{{ deleteSummary }}</span>
            </div>
            <div class="preview-row">
              <span class="preview-label">汇总统计</span>
              <span class="preview-value">{{ keepsSummaryText }}</span>
            </div>
            <p v-if="cleanupType === 'all'" class="clear-all-warning">
              将删除全部用量记录(请求明细、小时统计、每日统计、缺失时段),此操作不可恢复。
            </p>
            <p v-else-if="preview.from === null" class="preview-hint">范围内暂无可删除的数据。</p>
          </template>
          <p v-if="cleanupError" class="preview-error">{{ cleanupError }}</p>
        </div>
      </div>

      <div class="dialog-foot">
        <button type="button" class="btn btn-secondary" :disabled="submitting" @click="requestClose">
          取消
        </button>
        <button
          type="button"
          class="btn"
          :class="cleanupType === 'all' && confirmArmed ? 'btn-danger' : 'btn-primary'"
          :disabled="confirmBlocked"
          @click="onConfirm"
        >
          {{ confirmLabel }}
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.cleanup-overlay {
  position: fixed;
  inset: 0;
  z-index: var(--z-overlay);
  display: flex;
  align-items: center;
  justify-content: center;
  padding: var(--sp-4);
  background: color-mix(in srgb, var(--text-1) 35%, transparent);
}
.cleanup-dialog {
  width: 100%;
  max-width: 520px;
  max-height: calc(100vh - var(--sp-8));
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  background: var(--bg-surface);
  border: 1px solid var(--border);
  border-radius: var(--r-container);
  box-shadow: var(--shadow-pop);
  outline: none;
}
.dialog-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sp-3);
  padding: var(--sp-4) var(--sp-4) 0;
}
.dialog-title {
  font-size: var(--title-module);
  font-weight: 600;
  color: var(--text-1);
}
.dialog-close {
  flex: none;
  width: var(--ctl-h);
  height: var(--ctl-h);
  padding: 0;
  font-size: var(--fs-body);
  color: var(--text-3);
}
.dialog-body {
  display: flex;
  flex-direction: column;
  gap: var(--sp-4);
  padding: var(--sp-4);
}
.preview {
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
  background: var(--bg-subtle);
  border-radius: var(--r-input);
  padding: var(--sp-3);
  min-width: 0;
}
.preview-row {
  display: flex;
  align-items: baseline;
  gap: var(--sp-3);
  min-width: 0;
}
.preview-label {
  flex: none;
  width: 88px;
  font-size: var(--fs-aux);
  color: var(--text-3);
}
.preview-value {
  flex: 1 1 auto;
  min-width: 0;
  font-size: var(--fs-aux);
  color: var(--text-2);
  font-variant-numeric: tabular-nums;
  overflow-wrap: anywhere;
}
.preview-hint {
  font-size: var(--fs-aux);
  color: var(--text-3);
}
.type-desc {
  margin: calc(var(--sp-2) * -1) 0 0;
  font-size: var(--fs-aux);
  color: var(--text-3);
  line-height: 1.5;
}
.preview-error {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  flex-wrap: wrap;
  font-size: var(--fs-aux);
  color: var(--danger);
  overflow-wrap: anywhere;
}
.preview-retry {
  height: 26px;
  padding: 0 10px;
  font-size: var(--fs-aux);
  flex: none;
}
.clear-all-warning {
  font-size: var(--fs-aux);
  color: var(--warn);
  background: var(--warn-soft);
  border-radius: var(--r-input);
  padding: var(--sp-2) var(--sp-3);
  line-height: 1.5;
}
.dialog-foot {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: var(--sp-3);
  padding: 0 var(--sp-4) var(--sp-4);
}
@media (max-width: 767px) {
  .cleanup-overlay {
    padding: var(--sp-3);
    /* 底部升起时避开 home indicator 安全区 */
    padding-bottom: calc(var(--sp-3) + env(safe-area-inset-bottom));
    align-items: flex-end; /* 移动端从底部升起,避开键盘遮挡 */
  }
  .cleanup-dialog {
    max-height: calc(100dvh - var(--sp-6));
  }
  .dialog-foot .btn {
    min-height: var(--touch-min);
    flex: 1;
  }
}
</style>
