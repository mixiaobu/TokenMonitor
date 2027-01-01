<script setup lang="ts">
// 推理引擎分区:引擎地址 / API Key;保存走全页统一操作条(本区无保存按钮)。
// 「测试连接」独立于保存:结果内联 + toast 双通道,message 逐字显示服务端文案。
// 地址/Key 输入 320–440px,移动占满。
import { computed, ref } from 'vue'
import { Eye, EyeOff } from 'lucide-vue-next'
import Panel from '@/components/ui/Panel.vue'
import StatusDot from '@/components/StatusDot.vue'
import SettingRow from '@/components/settings/SettingRow.vue'
import { ApiError, testEngine } from '@/api/client'
import { useSettingsStore } from '@/stores/settings'
import { useToast } from '@/composables/useToast'
import type { TestResult } from '@/api/types'
import { engineDraft, errors } from './draft'

defineProps<{ disabled: boolean }>()

const store = useSettingsStore()

const showKey = ref(false)

const testing = ref(false)
const testResult = ref<TestResult | null>(null)
const testError = ref<string | null>(null)

// 已设置 → hint 显示掩码;未设置 → 无 hint(「未设置」仅由 placeholder 承载一次,不重复)。
const keyHint = computed(() => {
  const s = store.settings
  if (!s?.engine.api_key_set) return ''
  return `已设置(${s.engine.api_key_masked})`
})
const keyPlaceholder = computed(() =>
  store.settings?.engine.api_key_set ? '留空保持不变' : '未设置',
)

async function runTest(): Promise<void> {
  testing.value = true
  testResult.value = null
  testError.value = null
  try {
    const r = await testEngine(engineDraft.value.baseUrl.trim())
    testResult.value = r
    // 结果内联 + toast 双通道:message 逐字;ok=可达且接口兼容
    // (实测:不兼容地址 reachable=true/ok=false)。
    if (r.ok) useToast().success(r.message)
    else useToast().error(r.message)
  } catch (e) {
    testError.value = e instanceof ApiError ? e.message : '测试请求失败,请检查连接'
    useToast().error(testError.value)
  } finally {
    testing.value = false
  }
}

const dotState = computed<'online' | 'offline' | 'warn' | 'idle'>(() => {
  const r = testResult.value
  if (!r) return 'idle'
  if (r.reachable === true) return 'online'
  if (r.reachable === false) return 'offline'
  return 'idle'
})

const detailLine = computed(() => {
  const d = testResult.value?.detail
  if (!d) return ''
  return [d.status, d.model, d.version].filter(Boolean).join(' · ')
})

/** 探测到的能力列表(detail.capabilities);服务端消息已含失败分类,此处仅列出已识别能力。 */
const CAP_LABELS: Record<string, string> = {
  health: '健康检查',
  models: '模型列表',
  metrics: '实时指标',
  slots: '推理槽位',
  status: '服务状态',
  props: '引擎参数',
}
const capabilityLabels = computed(() => {
  const caps = testResult.value?.detail?.capabilities
  if (!caps || caps.length === 0) return []
  return caps.map((c) => CAP_LABELS[c] ?? c)
})
</script>

<template>
  <Panel title="推理引擎">
    <template #actions>
      <button
        type="button"
        class="btn btn-secondary"
        :disabled="testing || disabled"
        @click="runTest"
      >
        {{ testing ? '测试中…' : '测试连接' }}
      </button>
    </template>

    <SettingRow label="引擎地址" :error="errors.baseUrl" width="wide">
      <input
        v-model="engineDraft.baseUrl"
        class="input input-mono"
        :class="{ 'input-error': errors.baseUrl }"
        type="url"
        placeholder="http://127.0.0.1:9091"
        autocomplete="off"
        :disabled="disabled"
      />
    </SettingRow>

    <SettingRow label="API Key" :hint="keyHint || undefined" width="wide">
      <div class="key-row">
        <input
          v-model="engineDraft.apiKey"
          class="input input-mono"
          :type="showKey ? 'text' : 'password'"
          :placeholder="keyPlaceholder"
          autocomplete="off"
          :disabled="disabled"
        />
        <button
          type="button"
          class="btn btn-ghost key-toggle"
          :aria-label="showKey ? '隐藏 API Key' : '显示 API Key'"
          :title="showKey ? '隐藏' : '显示'"
          @click="showKey = !showKey"
        >
          <Eye v-if="!showKey" :size="16" :stroke-width="1.75" />
          <EyeOff v-else :size="16" :stroke-width="1.75" />
        </button>
      </div>
    </SettingRow>

    <div v-if="testResult || testError" class="test-result">
      <div class="test-line">
        <StatusDot v-if="testResult" :state="dotState" />
        <span :class="{ err: !!testError }">{{ testResult ? testResult.message : testError }}</span>
      </div>
      <div v-if="detailLine" class="test-detail">{{ detailLine }}</div>
      <div v-if="capabilityLabels.length" class="test-caps">
        已识别能力:{{ capabilityLabels.join(' · ') }}
      </div>
    </div>
  </Panel>
</template>

<style scoped>
.key-row {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  min-width: 0;
}
.key-row .input {
  flex: 1;
  min-width: 0;
}
.key-toggle {
  flex: none;
  padding: 0 8px;
}
.test-result {
  margin-top: var(--sp-4);
  font-size: var(--fs-aux);
  color: var(--text-2);
}
.test-line {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  min-width: 0;
}
.test-line .err {
  color: var(--danger);
  overflow-wrap: anywhere;
}
.test-detail {
  margin-top: 2px;
  font-size: var(--fs-aux);
  color: var(--text-3);
  overflow-wrap: anywhere;
}
.test-caps {
  margin-top: 2px;
  font-size: var(--fs-aux);
  color: var(--text-3);
  overflow-wrap: anywhere;
}
</style>
