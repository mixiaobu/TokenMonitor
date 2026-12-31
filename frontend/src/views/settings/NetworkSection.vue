<script setup lang="ts">
// 网络访问分区:局域网访问开关 / 监听地址 / 服务端口 / 推荐访问地址(复制)/ 其他地址折叠。
// - 推荐 LAN IPv4(服务端从实际网卡+监听地址+默认路由选出)CopyRow 展示;
// - 其余地址折叠「其他网络地址(N)」,按 本机/局域网IPv4/IPv6/虚拟网卡/VPN 分类;
// - 无 URL 的条目(监听地址族不支持/虚拟/VPN)只展示地址,不给链接;
// - 旧版服务无 addresses 字段时回落 local_urls/lan_urls 兼容展示。
// 端口/监听地址热生效(服务端 restart_required/note 由操作条展示)。
// 网卡地址异步化:本分区挂载后调 GET /api/v1/settings/network(服务端网卡缓存,
// 普通配置不等枚举;后台仍在枚举时 1.5s 后补取一次)。
import { computed, onMounted, onUnmounted, ref } from 'vue'
import Panel from '@/components/ui/Panel.vue'
import CopyRow from '@/components/ui/CopyRow.vue'
import SettingRow from '@/components/settings/SettingRow.vue'
import { useSettingsStore } from '@/stores/settings'
import { ApiError, getSettingsNetwork } from '@/api/client'
import type { SettingsNetworkResponse } from '@/api/types'
import { networkDraft, errors } from './draft'
import { networkExt, groupByKind, kindLabel, type NetAddress } from './network-types'

defineProps<{ disabled: boolean }>()

const store = useSettingsStore()

const showOthers = ref(false)

const ext = computed(() => networkExt(store.settings))

// ---------------------------------------------------------------------------
// 异步网卡地址(/api/v1/settings/network)
// ---------------------------------------------------------------------------
const netInfo = ref<SettingsNetworkResponse | null>(null)
const netError = ref<string | null>(null)
let netRetryTimer: number | undefined

async function loadNetwork(): Promise<void> {
  netError.value = null
  try {
    const res = await getSettingsNetwork(false)
    netInfo.value = res
    // 服务端仍在后台枚举且尚无缓存 → 1.5s 后补取一次。
    if (res.fetched_at === 0 && res.refreshing) {
      netRetryTimer = window.setTimeout(() => void loadNetwork(), 1500)
    }
  } catch (e) {
    netError.value = e instanceof ApiError ? e.message : '网络请求失败'
  }
}

onMounted(() => {
  void loadNetwork()
})
onUnmounted(() => {
  if (netRetryTimer !== undefined) window.clearTimeout(netRetryTimer)
})

/** api/types NetAddress(label/iface/virtual 可缺省)→ 本分区展示用本地形状。 */
function toLocalNetAddress(a: {
  kind: string
  address: string
  url: string
  label?: string
  iface?: string
  virtual?: boolean
}): NetAddress {
  return {
    kind: a.kind,
    address: a.address,
    url: a.url,
    label: a.label ?? a.iface ?? a.address,
    iface: a.iface ?? '',
    virtual: a.virtual ?? false,
  }
}

/** 结构化地址列表(新服务);空 = 旧服务回落模式。
 *  /settings 的 addresses 缺省(旧后端)时,以异步到达的 /settings/network 缓存补齐。 */
const addresses = computed<NetAddress[]>(() => {
  const fromSettings = ext.value?.addresses ?? []
  if (fromSettings.length > 0) return fromSettings
  return (netInfo.value?.network.addresses ?? []).map(toLocalNetAddress)
})
const hasStructured = computed(() => addresses.value.length > 0)

const recommended = computed<NetAddress | null>(() => {
  const r = ext.value?.recommended ?? netInfo.value?.network.recommended ?? null
  return r ? toLocalNetAddress(r) : null
})

/** 「其他网络地址(N)」= 除推荐条目外的全部地址。 */
const others = computed(() => {
  if (!recommended.value) return addresses.value
  return addresses.value.filter(
    (a) => !(a.kind === recommended.value!.kind && a.address === recommended.value!.address),
  )
})
const groups = computed(() => groupByKind(others.value))

/** 旧服务回落:local_urls / lan_urls。 */
const localUrls = computed(() => store.settings?.network.local_urls ?? [])
const lanUrls = computed(() => store.settings?.network.lan_urls ?? [])

const bindOptions = computed(() => {
  const opts: { value: string; label: string }[] = [
    { value: '0.0.0.0', label: '所有网卡(0.0.0.0)' },
    { value: '127.0.0.1', label: '仅本机(127.0.0.1)' },
  ]
  const s = store.settings
  if (s) {
    for (const itf of s.network.interfaces) {
      opts.push({
        value: itf.address,
        label: `${itf.name}(${itf.address})·${itf.virtual ? '虚拟' : '物理'}`,
      })
    }
  }
  // 当前绑定地址不在网卡列表时(如网卡已消失)补一项,避免显示丢失
  const bind = networkDraft.value.bindAddress
  if (bind && !opts.some((o) => o.value === bind)) {
    opts.push({ value: bind, label: bind })
  }
  return opts
})
</script>

<template>
  <Panel title="网络访问">
    <SettingRow label="局域网访问" width="fill">
      <label class="switch">
        <input v-model="networkDraft.lanEnabled" type="checkbox" :disabled="disabled" />
        <span class="track" aria-hidden="true" />
        <span class="switch-text">{{ networkDraft.lanEnabled ? '已开启' : '已关闭' }}</span>
      </label>
    </SettingRow>

    <SettingRow label="监听地址" width="wide">
      <select v-model="networkDraft.bindAddress" class="select" :disabled="disabled">
        <option v-for="o in bindOptions" :key="o.value" :value="o.value">{{ o.label }}</option>
      </select>
    </SettingRow>

    <SettingRow
      label="服务端口"
      hint="1024–65535"
      :error="errors.port"
      width="narrow"
    >
      <input
        v-model="networkDraft.port"
        class="input"
        :class="{ 'input-error': errors.port }"
        type="number"
        min="1024"
        max="65535"
        step="1"
        :disabled="disabled"
      />
    </SettingRow>

    <!-- 推荐访问地址(新服务:结构化 recommended) -->
    <template v-if="hasStructured">
      <div v-if="recommended && recommended.url" class="addr-block">
        <div class="addr-block-label">推荐访问地址</div>
        <CopyRow :label="recommended.label" :value="recommended.url" />
      </div>
      <div v-else class="addr-block">
        <div class="addr-block-label">推荐访问地址</div>
        <p class="addr-empty">暂无可用局域网地址(检查监听地址与局域网访问设置)</p>
      </div>

      <!-- 其他网络地址(N):折叠,按分类展示 -->
      <div class="others">
        <button
          type="button"
          class="others-toggle"
          :aria-expanded="showOthers"
          @click="showOthers = !showOthers"
        >
          其他网络地址({{ others.length }})
          <span class="chevron" :class="{ open: showOthers }">▾</span>
        </button>
        <div v-if="showOthers" class="others-body">
          <div v-for="g in groups" :key="g.kind" class="addr-group">
            <div class="addr-group-label">{{ kindLabel(g.kind) }}</div>
            <template v-for="a in g.items" :key="a.kind + a.address">
              <CopyRow v-if="a.url" :label="a.label" :value="a.url" />
              <div v-else class="addr-plain">
                <span class="addr-plain-label">{{ a.label }}</span>
                <code class="addr-plain-value">{{ a.address }}</code>
              </div>
            </template>
          </div>
          <p v-if="groups.length === 0" class="addr-empty">暂无其他网络地址</p>
        </div>
      </div>
    </template>

    <!-- 旧服务回落:仅字符串 URL 列表 -->
    <template v-else>
      <div class="addr-block">
        <div class="addr-block-label">本机地址</div>
        <CopyRow v-for="u in localUrls" :key="u" :value="u" />
        <p v-if="localUrls.length === 0" class="addr-empty">暂无本机地址</p>
      </div>
      <div class="addr-block">
        <div class="addr-block-label">局域网地址</div>
        <CopyRow v-for="u in lanUrls" :key="u" :value="u" />
        <p v-if="lanUrls.length === 0" class="addr-empty">
          {{ networkDraft.lanEnabled ? '暂无局域网地址' : '未开启局域网访问' }}
        </p>
      </div>
    </template>

    <p v-if="netError" class="addr-empty net-error">网络地址加载失败:{{ netError }}</p>
  </Panel>
</template>

<style scoped>
.switch {
  display: inline-flex;
  align-items: center;
  gap: var(--sp-2);
  cursor: pointer;
  min-height: 34px;
}
/* 移动:开关触控目标 ≥44px(轨道本身 20px 高,以 label 区域补足) */
@media (max-width: 767px) {
  .switch {
    min-height: var(--touch-min);
  }
}
.switch input {
  position: absolute;
  opacity: 0;
  width: 1px;
  height: 1px;
}
.track {
  position: relative;
  width: 36px;
  height: 20px;
  border-radius: 10px;
  background: var(--border-strong);
  transition: background 150ms;
  flex: none;
}
.track::after {
  content: '';
  position: absolute;
  top: 2px;
  left: 2px;
  width: 16px;
  height: 16px;
  border-radius: 50%;
  background: var(--bg-surface);
  box-shadow: var(--shadow-sm);
  transition: transform 150ms;
}
.switch input:checked + .track {
  background: var(--brand);
}
.switch input:checked + .track::after {
  transform: translateX(16px);
}
.switch input:focus-visible + .track {
  outline: 2px solid var(--brand);
  outline-offset: 2px;
}
.switch input:disabled + .track {
  opacity: 0.5;
}
.switch-text {
  font-size: var(--fs-aux);
  color: var(--text-2);
}
.addr-block {
  margin-top: var(--sp-4);
  min-width: 0;
}
.addr-block-label {
  font-size: var(--fs-aux);
  color: var(--text-3);
  margin-bottom: var(--sp-2);
}
.addr-block :deep(.copy-row) + .copy-row {
  margin-top: var(--sp-2);
}
.addr-empty {
  font-size: var(--fs-aux);
  color: var(--text-3);
}
.others {
  margin-top: var(--sp-4);
  min-width: 0;
}
.others-toggle {
  display: inline-flex;
  align-items: center;
  gap: var(--sp-1);
  border: none;
  background: transparent;
  color: var(--brand);
  font-size: var(--fs-aux);
  cursor: pointer;
  padding: var(--sp-1) 0;
  min-height: 32px;
}
.others-toggle:hover {
  text-decoration: underline;
}
.chevron {
  display: inline-block;
  transition: transform 150ms;
}
.chevron.open {
  transform: rotate(180deg);
}
.others-body {
  margin-top: var(--sp-2);
  display: flex;
  flex-direction: column;
  gap: var(--sp-3);
  min-width: 0;
}
.addr-group-label {
  font-size: var(--fs-aux);
  color: var(--text-3);
  margin-bottom: var(--sp-1);
}
.addr-group :deep(.copy-row) + .copy-row {
  margin-top: var(--sp-2);
}
.addr-plain {
  display: flex;
  align-items: baseline;
  gap: var(--sp-2);
  min-width: 0;
}
.addr-plain + .addr-plain {
  margin-top: var(--sp-2);
}
.addr-plain-label {
  flex: none;
  font-size: var(--fs-aux);
  color: var(--text-2);
}
.addr-plain-value {
  flex: 1 1 auto;
  min-width: 0;
  font-family: var(--font-mono);
  font-size: 12.5px;
  color: var(--text-2);
  overflow-wrap: anywhere; /* 长地址完整可见 */
}
@media (max-width: 767px) {
  .others-toggle {
    min-height: var(--touch-min); /* 触控目标 */
  }
}
.net-error {
  margin-top: var(--sp-4);
}
</style>
