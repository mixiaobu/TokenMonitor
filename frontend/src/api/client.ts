// REST API 客户端 — 严格按 docs/api-contract.md §4 签名实现(C/D/E 只读调用)。
import type {
  DailyStat,
  HardwareStatusInfo,
  Overview,
  Paged,
  PagedQuery,
  RequestInfo,
  RequestLogItem,
  Settings,
  SettingsNetworkResponse,
  SettingsPatch,
  SystemStatus,
  TestResult,
  ThroughputPoint,
  TrendPoint,
  UsageDiagnosticsResponse,
  UsageQuery,
  UsageRequestsQuery,
  UsageSummary,
  UsageStatusResponse,
} from './types'

/** 非 2xx 响应错误:携带服务端 error.code 与人类可读 message。 */
export class ApiError extends Error {
  code: string
  status: number

  constructor(status: number, code: string, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
  }
}

/** 序列化查询参数:跳过 undefined/null,其余 encodeURIComponent。
 *  参数类型用 object(而非 Record<string, unknown>):契约类型是无索引签名的 interface,
 *  不可赋给 Record<string, unknown>;Object.entries 对 object 返回 [string, any][]。 */
export function qs(params: object): string {
  const sp = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null) continue
    sp.append(k, String(v))
  }
  return sp.toString()
}

/** 是否为 AbortController 取消产生的错误(fetch 拒绝 DOMException name=AbortError)。
 *  视图取消在途请求(路由切换/卸载)后,任务须识别本判定静默返回,不得写错误态。 */
export function isAbortError(e: unknown): boolean {
  return e instanceof DOMException ? e.name === 'AbortError' : (e as Error | null)?.name === 'AbortError'
}

/** 主机名 → 是否本机客户端(纯函数,可单测)。
 *  wails.localhost:桌面窗口恒载自该主机名,REST 经 assetserver 代理到内置服务,
 *  服务端视角为回环连接(与后端 isLoopback 门禁同语义)。
 *  回环族(127.0.0.1/localhost/::1/0.0.0.0):页面即从本机地址加载,服务端见回环 RemoteAddr。
 *  其余(LAN/公网 IP、域名):远程客户端,与后端 isLoopback 门禁同语义。 */
export function isLocalHostname(hostname: string): boolean {
  const h = hostname.toLowerCase()
  return (
    h === 'wails.localhost' ||
    h === 'localhost' ||
    h === '127.0.0.1' ||
    h === '0.0.0.0' ||
    h === '::1'
  )
}

/** 本客户端是否本机(回环)视角:决定「仅本机接口」(/api/v1/usage/diagnostics、
 *  清理入口等)是否请求/展示。局域网客户端(手机/其他电脑经 LAN IP 访问)恒 false,
 *  不请求仅本机接口,也不渲染本机诊断面(契约 §3:局域网不泄漏路径/调试/内部信息)。
 *  双保险:误判为本机时服务端仍 403 forbidden_remote,调用方按不可用隐藏即可。 */
export function isLocalClient(): boolean {
  return isLocalHostname(window.location.hostname)
}

/** fetch 封装:JSON 请求/响应;非 2xx 抛 ApiError(解析 {"error":{code,message}})。 */
export async function api<T>(path: string, init?: RequestInit): Promise<T> {
  const headers = new Headers(init?.headers)
  if (init?.body !== undefined && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json')
  }
  const res = await fetch(path, { ...init, headers })
  if (!res.ok) {
    let code = 'internal'
    let message = `请求失败(HTTP ${res.status})`
    try {
      const body = (await res.json()) as { error?: { code?: string; message?: string } }
      if (body.error) {
        if (body.error.code) code = body.error.code
        if (body.error.message) message = body.error.message
      }
    } catch {
      // 响应体非 JSON:保留默认错误信息
    }
    throw new ApiError(res.status, code, message)
  }
  return (await res.json()) as T
}

// ---------------------------------------------------------------------------
// 端点(与契约 §4 逐一对应)
// ---------------------------------------------------------------------------

/** GET /api/v1/health 响应(契约 §4:server_today 为新增字段,旧后端缺省 → undefined)。 */
export interface HealthResponse {
  status: string
  version: string
  demo_mode: boolean
  server_time: number
  /** 统计日权威(主机本地时区 YYYY-MM-DD);旧后端 → 缺省。 */
  server_today?: string
}

export const getHealth = (init?: RequestInit) => api<HealthResponse>('/api/v1/health', init)

export const getOverview = (init?: RequestInit) => api<Overview>('/api/v1/overview', init)

export const getEngineRequests = (init?: RequestInit) =>
  api<{ demo_mode: boolean; items: RequestInfo[] }>('/api/v1/engine/requests', init)

export const getThroughput = (window: '5m' | '15m' | '1h', init?: RequestInit) =>
  api<{ demo_mode: boolean; window: string; points: ThroughputPoint[] }>(
    `/api/v1/engine/throughput?window=${window}`,
    init,
  )

export const getUsageSummary = (q: UsageQuery, init?: RequestInit) =>
  api<{ demo_mode: boolean; summary: UsageSummary; aggregates_ok?: boolean }>(
    '/api/v1/usage/summary?' + qs(q),
    init,
  )

export const getUsageTrend = (
  q: UsageQuery & { granularity?: 'hour' | 'day' },
  init?: RequestInit,
) =>
  api<{ demo_mode: boolean; granularity: string; points: TrendPoint[] }>(
    '/api/v1/usage/trend?' + qs(q),
    init,
  )

export const getUsageDaily = (
  q: PagedQuery & { from?: string; to?: string },
  init?: RequestInit,
) =>
  api<{ demo_mode: boolean; page: Paged<DailyStat> }>('/api/v1/usage/daily?' + qs(q), init)

/** GET /api/v1/usage/requests 响应(§七:窗口级记账字段)。
 *  recorded=窗口内通道B明细计数(不受 model/status 过滤影响);
 *  confirmable=同窗口通道A确认请求数;窗口未对齐/通道A无行→null(前端隐藏「可确认」)。 */
export interface UsageRequestsResponse {
  demo_mode: boolean
  page: Paged<RequestLogItem>
  recorded?: number | null
  confirmable?: number | null
}

export const getUsageRequests = (q: UsageRequestsQuery, init?: RequestInit) =>
  api<UsageRequestsResponse>('/api/v1/usage/requests?' + qs(q), init)

/** GET /api/v1/usage/status(v1.0.6 契约 §3:公开脱敏面,回环/局域网均可访问)。
 *  用量页唯一消费方:每日统计的缺口明细(recent_gaps)+ 完整性刷新门控。
 *  旧后端未上线→404,调用方容错(缺口明细不可得占位)。 */
export const getUsageStatus = (init?: RequestInit) =>
  api<UsageStatusResponse>('/api/v1/usage/status', init)

/** GET /api/v1/usage/diagnostics(v1.0.6 契约 §3:loopback-only 本机诊断面)。
 *  数据目录/DB 路径/schema 版本/通道A·B 内部/引擎内部/首次记录时间。
 *  调用方须先 isLocalClient() 预判(远程不请求);服务端 403 forbidden_remote 兜底。 */
export const getUsageDiagnostics = (init?: RequestInit) =>
  api<UsageDiagnosticsResponse>('/api/v1/usage/diagnostics', init)

export const getSystem = (init?: RequestInit) =>
  api<{ demo_mode: boolean; system: SystemStatus }>('/api/v1/system', init)

/** POST /api/v1/system/reinit(冻结 §D11):重新枚举 GPU(NVML Shutdown+Init、
 *  重读静态身份),保留历史环;仅 real 模式有效(demo 返回 ok + 现有 status)。
 *  前端调用后不得清空本地曲线(§D11);后端未上线→404,调用方容错提示。 */
export const reinitSystem = (init?: RequestInit) =>
  api<{ demo_mode: boolean; ok: boolean; status: HardwareStatusInfo | null }>(
    '/api/v1/system/reinit',
    { method: 'POST', ...init },
  )

export const getSystemHistory = (
  metric: 'gpu_util' | 'gpu_mem' | 'gpu_temp' | 'cpu' | 'mem',
  window: '5m' | '15m' | '1h',
  gpu?: number,
  init?: RequestInit,
) =>
  api<{ demo_mode: boolean; points: { ts: number; value: number | null }[] }>(
    `/api/v1/system/history?${qs({ metric, window, gpu })}`,
    init,
  )

export const getSettings = (init?: RequestInit) =>
  api<{ settings: Settings }>('/api/v1/settings', init)

/** GET /api/v1/settings/network(§八):异步网卡地址块+延迟探测。
 *  refresh=true→?refresh=1 手动刷新(服务端有界等待新枚举/新探测,≤3s)。 */
export const getSettingsNetwork = (refresh?: boolean, init?: RequestInit) =>
  api<SettingsNetworkResponse>(
    '/api/v1/settings/network?' + qs({ refresh: refresh ? '1' : '' }),
    init,
  )

export const putSettings = (patch: SettingsPatch, init?: RequestInit) =>
  api<{ settings: Settings; restart_required: boolean; note: string }>('/api/v1/settings', {
    method: 'PUT',
    body: JSON.stringify(patch),
    ...init,
  })

export const testEngine = (base_url?: string, init?: RequestInit) =>
  api<TestResult>('/api/v1/engine/test', {
    method: 'POST',
    body: JSON.stringify({ base_url }),
    ...init,
  })

// ---------------------------------------------------------------------------
// 数据清理(契约 §3;设置页「数据管理」入口)
// ---------------------------------------------------------------------------

/** 清理类型:仅请求明细 / 请求明细+历史统计 / 全部用量数据。 */
export type CleanupType = 'requests' | 'history' | 'all'
/** 清理范围:最近 7/30/90 个自然日(含今天)之外,或全部日期。 */
export type CleanupScope = '7d' | '30d' | '90d' | 'all'

/** 各类记录的删除数量(preview 为预计值,POST 为实际值)。 */
export interface CleanupCounts {
  requests: number
  hourly_buckets: number
  daily_rows: number
  gaps: number
}

/** GET /api/v1/usage/cleanup/preview 响应。 */
export interface CleanupPreview {
  type: CleanupType
  scope: CleanupScope
  /** 被删日期范围(本地自然日,闭区间);无数据可删 → null */
  from: string | null
  to: string | null
  estimated: CleanupCounts
  /** 是否保留汇总统计:requests=true;history/all=false */
  keeps_summary: boolean
  /** 清空全部且引擎累计可得时,基线重基到当前引擎累计值 */
  rebases_baseline: boolean
}

/** POST /api/v1/usage/cleanup 响应。 */
export interface CleanupResult {
  ok: boolean
  deleted: CleanupCounts
  /** 清理提交后的用量 revision(usage_updated 事件同源) */
  revision: number
  rebases_baseline: boolean
}

export const getCleanupPreview = (type: CleanupType, scope: CleanupScope, init?: RequestInit) =>
  api<CleanupPreview>('/api/v1/usage/cleanup/preview?' + qs({ type, scope }), init)

export const runCleanup = (type: CleanupType, scope: CleanupScope, init?: RequestInit) =>
  api<CleanupResult>('/api/v1/usage/cleanup', {
    method: 'POST',
    body: JSON.stringify({ type, scope }),
    ...init,
  })
