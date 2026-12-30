<script setup lang="ts">
// 硬件采集状态条 — Phase 4(冻结 §4/§D3/§D7):仅真实模式渲染(SystemStatus.status 非空;
// demo 模式后端置 nil → 父级不渲染本组件,两源不混)。
// 内容:三子系统状态点(GPU=NVML / CPU / 内存,§D7 各自独立可降级)+ 最近错误(last_error,
// ellipsis+title)+ 采集元信息(间隔/最近采样/次数)+「重新检测」按钮 → 父级 reinitSystem()
// (§D11:只刷新 status,不清历史曲线)。
import StatusDot from '@/components/StatusDot.vue'
import { fmtTime } from '@/utils/format'
import type { HardwareStatusInfo } from '@/api/types'

defineProps<{
  status: HardwareStatusInfo
  /** 重新检测请求进行中(按钮禁用 + 文案)。 */
  busy?: boolean
}>()

defineEmits<{ reinit: [] }>()
</script>

<template>
  <div class="hw-status" role="status">
    <div class="hw-status-dots">
      <span
        class="hw-status-item"
        :title="status.nvml_available ? 'NVML 可用,GPU 采集中' : 'NVML 不可用:GPU 列表为空(可重新检测)'"
      >
        <StatusDot :state="status.nvml_available ? 'online' : 'offline'" label="GPU" />
      </span>
      <span class="hw-status-item" :title="status.cpu_ok ? 'CPU 采样正常' : 'CPU 子系统采样失败(其余照常)'">
        <StatusDot :state="status.cpu_ok ? 'online' : 'offline'" label="CPU" />
      </span>
      <span class="hw-status-item" :title="status.mem_ok ? '内存采样正常' : '内存子系统采样失败(其余照常)'">
        <StatusDot :state="status.mem_ok ? 'online' : 'offline'" label="内存" />
      </span>
    </div>

    <p v-if="status.last_error" class="hw-status-error clip" :title="status.last_error">
      {{ status.last_error }}
    </p>

    <div class="hw-status-meta">
      <span v-if="status.last_sample_at">最近采样 {{ fmtTime(status.last_sample_at) }}</span>
      <span>间隔 {{ status.interval_ms }}ms · 已采样 {{ status.samples }} 次</span>
      <button type="button" class="btn btn-secondary" :disabled="busy" @click="$emit('reinit')">
        {{ busy ? '重新检测…' : '重新检测' }}
      </button>
    </div>
  </div>
</template>

<style scoped>
.hw-status {
  display: flex;
  align-items: center;
  flex-wrap: wrap; /* §4:窄屏自动折行,不横向溢出 */
  gap: var(--sp-2) var(--sp-3);
  min-width: 0;
  padding: var(--sp-2) var(--sp-3);
  background: var(--bg-subtle);
  border: 1px solid var(--border);
  border-radius: var(--r-input);
  font-size: var(--fs-aux);
  color: var(--text-2);
}
.hw-status-dots {
  display: flex;
  align-items: center;
  gap: var(--sp-3);
  flex: none;
}
.hw-status-item {
  display: inline-flex;
  min-width: 0;
}
/* last_error 单行省略 + title 完整值;占满剩余宽度 */
.hw-status-error {
  flex: 1 1 120px;
  min-width: 0;
  margin: 0;
  color: var(--danger);
}
.hw-status-meta {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--sp-2) var(--sp-3);
  margin-left: auto;
  min-width: 0;
  color: var(--text-3);
  font-variant-numeric: tabular-nums;
}
@media (max-width: 767px) {
  /* 移动端:元信息不右推,自然折行堆叠 */
  .hw-status-meta {
    margin-left: 0;
  }
}
</style>