<script setup lang="ts">
// 硬件采集状态条:仅异常态渲染——
// 正常态由父级 v-if 判定后不占行(不重复状态圆点);
// 异常态(任一子系统失败或存在最近错误)展示:三子系统状态点
// (异常者 title 给出简洁原因)+ 最近错误(last_error,ellipsis+title)。
// 「重新检测」位于系统页时间范围工具栏(正常态亦可用),本条不承载按钮。
import StatusDot from '@/components/StatusDot.vue'
import type { HardwareStatusInfo } from '@/api/types'

defineProps<{
  status: HardwareStatusInfo
}>()
</script>

<template>
  <div class="hw-status" role="status">
    <div class="hw-status-dots">
      <span
        class="hw-status-item"
        :title="status.nvml_available ? undefined : '未获取到 GPU 数据,可重新检测'"
      >
        <StatusDot :state="status.nvml_available ? 'online' : 'offline'" label="GPU" />
      </span>
      <span class="hw-status-item" :title="status.cpu_ok ? undefined : 'CPU 数据采样失败'">
        <StatusDot :state="status.cpu_ok ? 'online' : 'offline'" label="CPU" />
      </span>
      <span class="hw-status-item" :title="status.mem_ok ? undefined : '内存数据采样失败'">
        <StatusDot :state="status.mem_ok ? 'online' : 'offline'" label="内存" />
      </span>
    </div>

    <p v-if="status.last_error" class="hw-status-error clip" :title="status.last_error">
      {{ status.last_error }}
    </p>
  </div>
</template>

<style scoped>
.hw-status {
  display: flex;
  align-items: center;
  flex-wrap: wrap; /* 窄屏自动折行,不横向溢出 */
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
</style>
