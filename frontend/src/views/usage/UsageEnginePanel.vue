<script setup lang="ts">
// 引擎累计 vs 监控记录(冻结文档 §4.3/§6.2/§10):
// 数据源 GET /api/v1/usage/status 的 engine 字段 + first_recorded_at。
// 两个口径并排 + 诚实解释(不夸大覆盖范围):
// - 引擎累计:引擎实例启动以来的自身总数,含引擎重启前归档,不受 12 条环形缓冲限制;
// - 监控记录:仅含监控启动后采集到的请求明细(totals.requests 引擎重启归零;
//   明细受 12 条环形窗口限制,被挤出的请求无法恢复)。两口径不一致是正常现象。
// 容错(任务验收):端点未上线(404)→ 占位文案;engine 字段缺失 → 「暂不可得」。
import { computed } from 'vue'
import EmptyState from '@/components/ui/EmptyState.vue'
import { formatExactInteger, formatTokenUsage } from '@/utils/format'
import { fmtFullDateTime } from './format'
import type { UsageStatusResponse } from '@/api/types'

const props = defineProps<{
  status: UsageStatusResponse | null
  loading: boolean
  /** 端点不可用(404/未上线):显示占位文案。 */
  unavailable: boolean
  /** 占位文案(默认:后端未上线 usage/status;调用方可传加载失败信息)。 */
  unavailableText?: string
  /** 监控记录开始时间兜底(来自 usage/summary.first_recorded_at;engine.recorded_since 优先)。 */
  firstRecordedAt?: number
}>()

const engine = computed(() => props.status?.engine ?? null)

/** Token 大数字:紧凑值 + title 完整千分位值。 */
function tok(v: number | null | undefined): { value: string; title: string } {
  return { value: formatTokenUsage(v ?? null), title: formatExactInteger(v ?? null) }
}

const engineSinceText = computed(() => {
  const s = engine.value?.since
  return s && s > 0 ? fmtFullDateTime(s) : '时间不可得'
})

const recordedSince = computed<number | undefined>(() => {
  const r = engine.value?.recorded_since
  if (r && r > 0) return r
  const f = props.firstRecordedAt
  return f && f > 0 ? f : undefined
})

const recordedSinceText = computed(() => {
  const r = recordedSince.value
  return r ? fmtFullDateTime(r) : '时间不可得'
})

// 采集与保留元信息(冻结文档 §10 行 125:用量页披露数据目录/采集/保留信息)。
const meta = computed(() => {
  const s = props.status
  if (!s) return [] as { label: string; value: string; title?: string }[]
  const out: { label: string; value: string; title?: string }[] = []
  if (s.data_dir) out.push({ label: '数据目录', value: s.data_dir, title: s.data_dir })
  if (s.monitor_db) out.push({ label: '监控数据库', value: s.monitor_db, title: s.monitor_db })
  const c = s.collector
  if (c?.mode) {
    // 正式版恒 real(v1.0.1 移除演示模式);未知模式原样显示,不吞信息。
    out.push({ label: '采集模式', value: c.mode === 'real' ? '真实' : c.mode })
  }
  if (c?.last_poll_at && c.last_poll_at > 0) {
    out.push({ label: '最后采集', value: fmtFullDateTime(c.last_poll_at) })
  }
  if (c?.last_error) out.push({ label: '最后错误', value: c.last_error, title: c.last_error })
  const r = s.retention
  if (r?.request_days) out.push({ label: '请求明细保留', value: `${r.request_days} 天` })
  if (r?.history_days) out.push({ label: '历史聚合保留', value: `${r.history_days} 天` })
  return out
})
</script>

<template>
  <div class="engine-panel" :class="{ 'is-loading': props.loading && !props.status && !props.unavailable }">
    <EmptyState
      v-if="props.unavailable"
      :text="
        props.unavailableText ??
        '口径面板暂不可用:后端尚未提供 usage/status 端点(引擎累计与监控记录对比需新版后端)'
      "
    />
    <template v-else>
      <div class="caliber-grid">
        <section class="caliber">
          <h3 class="caliber-title">引擎累计口径</h3>
          <p class="caliber-sub" title="引擎实例启动时间(usage/status.engine.since)">自 {{ engineSinceText }} 起累计</p>
          <div class="caliber-rows">
            <div class="kv">
              <i>请求数</i>
              <b :title="formatExactInteger(engine?.totals_requests ?? null)">{{ formatExactInteger(engine?.totals_requests ?? null) }}</b>
            </div>
            <div class="kv">
              <i>输入 Prompt</i>
              <b :title="tok(engine?.totals_prompt).title">{{ tok(engine?.totals_prompt).value }}</b>
            </div>
            <div class="kv">
              <i>缓存 Token</i>
              <b :title="tok(engine?.totals_cached).title">{{ tok(engine?.totals_cached).value }}</b>
            </div>
            <div class="kv">
              <i>输出 Token</i>
              <b :title="tok(engine?.totals_written).title">{{ tok(engine?.totals_written).value }}</b>
            </div>
          </div>
          <p v-if="!engine" class="caliber-note">引擎累计暂不可得(引擎未连接,或后端字段未上线)</p>
          <p v-else-if="engine.started === false" class="caliber-note">引擎当前未运行;以下为其实例存续期的累计计数</p>
        </section>

        <section class="caliber">
          <h3 class="caliber-title">监控记录口径</h3>
          <p class="caliber-sub" title="监控开始记录请求明细的时间(usage/status.engine.recorded_since 或 first_recorded_at)">
            自 {{ recordedSinceText }} 起记录
          </p>
          <div class="caliber-rows">
            <div class="kv">
              <i>已记录请求数</i>
              <b :title="formatExactInteger(engine?.recorded_requests ?? null)">{{ formatExactInteger(engine?.recorded_requests ?? null) }}</b>
            </div>
          </div>
          <p class="caliber-note">明细受 12 条环形缓冲窗口限制,窗口外的历史请求无法恢复</p>
        </section>
      </div>

      <p class="explain" title="两口径不一致属正常:引擎累计含引擎重启前归档、重启后归零;监控记录仅含监控启动后采集的明细,环形窗口外的请求无法恢复。">
        两口径不一致属正常现象,本页不混用
      </p>

      <dl v-if="meta.length > 0" class="meta-row">
        <div v-for="m in meta" :key="m.label" class="meta-item" :title="m.title">
          <dt>{{ m.label }}</dt>
          <dd>{{ m.value }}</dd>
        </div>
      </dl>
    </template>
  </div>
</template>

<style scoped>
.engine-panel {
  min-width: 0;
  transition: opacity 140ms ease;
}

.engine-panel.is-loading {
  opacity: 0.55;
}

.caliber-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: var(--sp-4);
  min-width: 0;
}

.caliber {
  min-width: 0;
  background: var(--bg-subtle);
  border: 1px solid var(--border);
  border-radius: var(--r-container);
  padding: var(--sp-3);
}

.caliber-title {
  margin: 0 0 2px;
  font-size: 13px;
  font-weight: 600;
  color: var(--text-1);
}

.caliber-sub {
  margin: 0 0 var(--sp-3);
  font-size: 12px;
  color: var(--text-3);
  overflow-wrap: anywhere;
}

.caliber-rows {
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
}

.kv {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: var(--sp-3);
  min-width: 0;
  font-size: 12.5px;
}

.kv i {
  font-style: normal;
  color: var(--text-3);
  white-space: nowrap;
}

.kv b {
  font-weight: 500;
  color: var(--text-1);
  font-variant-numeric: tabular-nums;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.caliber-note {
  margin: var(--sp-3) 0 0;
  font-size: 12px;
  color: var(--text-3);
  overflow-wrap: anywhere;
}

.explain {
  margin: var(--sp-3) 0 0;
  font-size: 12px;
  line-height: 1.6;
  color: var(--text-2);
  overflow-wrap: anywhere;
}

.meta-row {
  display: flex;
  flex-wrap: wrap;
  gap: var(--sp-2) var(--sp-4);
  margin: var(--sp-3) 0 0;
  padding-top: var(--sp-3);
  border-top: 1px solid var(--border);
  min-width: 0;
}

.meta-item {
  display: flex;
  align-items: baseline;
  gap: 6px;
  min-width: 0;
  font-size: 12px;
}

.meta-item dt {
  color: var(--text-3);
  white-space: nowrap;
}

.meta-item dd {
  margin: 0;
  color: var(--text-2);
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

@media (max-width: 767px) {
  .caliber-grid {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
