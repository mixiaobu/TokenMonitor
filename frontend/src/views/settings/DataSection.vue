<script setup lang="ts">
// 数据管理分区:清理数据低调入口 + 本机诊断区块(契约 §3)。
// 诊断区块仅本机(loopback)渲染:GET /api/v1/usage/diagnostics 提供绝对路径/
// schema 版本/通道A·B 内部/对账覆盖率/首记录时间;远程客户端(isLocalClient()=false)
// 不请求、不渲染;误请求 403 也按不可用隐藏(不白屏不报错)。
// 诊断默认折叠,首次展开才请求(设置页不产生额外常驻请求)。
// 清理仅本机回环客户端可执行——后端以 403 强制,远程受限时直接禁用入口。
import { computed, ref } from 'vue'
import Panel from '@/components/ui/Panel.vue'
import SettingRow from '@/components/settings/SettingRow.vue'
import KVRow from '@/components/KVRow.vue'
import { ApiError, getUsageDiagnostics, isLocalClient } from '@/api/client'
import { fmtFullDateTime } from '@/views/usage/format'
import type { UsageDiagnosticsResponse } from '@/api/types'

defineProps<{ disabled: boolean }>()

const emit = defineEmits<{ open: [] }>()

const isLocal = isLocalClient()
const showDiag = ref(false)
const diag = ref<UsageDiagnosticsResponse | null>(null)
const diagError = ref<string | null>(null)
const diagLoading = ref(false)
let diagLoaded = false

async function loadDiag(): Promise<void> {
  if (diagLoaded || diagLoading.value) return
  diagLoading.value = true
  diagError.value = null
  try {
    diag.value = await getUsageDiagnostics()
    diagLoaded = true
  } catch (e) {
    diag.value = null
    diagError.value = e instanceof ApiError ? e.message : '诊断信息加载失败'
  } finally {
    diagLoading.value = false
  }
}

function toggleDiag(): void {
  showDiag.value = !showDiag.value
  if (showDiag.value && isLocal) void loadDiag()
}

/** 通道摘要行:enabled + 关键计数(不可得「—」)。 */
function channelText(
  c: { enabled: boolean; gap_count?: number; recorded_total?: number } | undefined,
): string {
  if (!c) return '—'
  if (!c.enabled) return '未启用'
  if (c.gap_count !== undefined) return `启用 · 缺口 ${c.gap_count}`
  if (c.recorded_total !== undefined) return `启用 · 记录 ${c.recorded_total}`
  return '启用'
}

/** 对账覆盖率:aligned=false 或 null → 「—」(绝不虚构 100%)。 */
const reconText = computed(() => {
  const r = diag.value?.reconciliation
  if (!r || !r.aligned || r.requests_coverage == null) return '—'
  return `${(r.requests_coverage * 100).toFixed(2)}%`
})

const firstRecordedText = computed(() => {
  const t = diag.value?.first_recorded_at
  if (!t || t <= 0) return '暂无记录'
  return fmtFullDateTime(t)
})
</script>

<template>
  <Panel title="数据管理">
    <SettingRow
      label="清理数据"
      :hint="disabled ? '仅本机可清理' : '按类型与时间范围删除'"
      width="auto"
    >
      <button type="button" class="btn btn-secondary" :disabled="disabled" @click="emit('open')">
        清理数据
      </button>
    </SettingRow>

    <!-- 本机诊断(loopback-only):默认折叠,首次展开请求 -->
    <div v-if="isLocal" class="diag-zone">
      <button
        type="button"
        class="diag-toggle"
        :aria-expanded="showDiag"
        @click="toggleDiag"
      >
        本机诊断
        <span class="chevron" :class="{ open: showDiag }">▾</span>
      </button>
      <div v-if="showDiag" class="diag-body">
        <p v-if="diagLoading" class="diag-hint">加载中…</p>
        <p v-else-if="diagError" class="diag-hint diag-error">{{ diagError }}</p>
        <template v-else-if="diag">
          <KVRow label="数据目录" :value="diag.data_dir ?? '—'" />
          <KVRow label="监控数据库" :value="diag.monitor_db ?? '—'" />
          <KVRow
            label="Schema 版本"
            :value="diag.schema_version != null ? String(diag.schema_version) : '—'"
          />
          <KVRow label="首条记录" :value="firstRecordedText" />
          <KVRow label="通道A(聚合)" :value="channelText(diag.channel_a)" />
          <KVRow label="通道B(明细)" :value="channelText(diag.channel_b)" />
          <KVRow label="对账覆盖率" :value="reconText" />
        </template>
      </div>
    </div>
  </Panel>
</template>

<style scoped>
/* 诊断区与清理行分层:上边框分隔 + 折叠入口(与系统页详情入口同语汇) */
.diag-zone {
  margin-top: var(--sp-4);
  padding-top: var(--sp-3);
  border-top: 1px solid var(--border);
  min-width: 0;
}
.diag-toggle {
  display: inline-flex;
  align-items: center;
  gap: var(--sp-1);
  border: none;
  background: transparent;
  color: var(--brand);
  font-size: var(--fs-aux);
  cursor: pointer;
  padding: var(--sp-1) 0;
  min-height: var(--ctl-h);
}
.diag-toggle:hover {
  text-decoration: underline;
}
.chevron {
  display: inline-block;
  transition: transform 150ms;
}
.chevron.open {
  transform: rotate(180deg);
}
.diag-body {
  margin-top: var(--sp-2);
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
  min-width: 0;
}
.diag-hint {
  margin: 0;
  font-size: var(--fs-aux);
  color: var(--text-3);
}
.diag-error {
  color: var(--danger);
}
/* 路径类长值:等宽字体 + 任意断行(覆盖 KVRow 的单行省略),不挤压标签列 */
.diag-body :deep(.kv-row) {
  min-width: 0;
}
.diag-body :deep(.kv-value) {
  font-family: var(--font-mono);
  font-size: var(--fs-aux);
  white-space: normal;
  overflow-wrap: anywhere;
  overflow: visible;
  text-overflow: clip;
}
</style>