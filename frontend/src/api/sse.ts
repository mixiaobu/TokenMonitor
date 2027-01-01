// SSE 客户端 — docs/api-contract.md §2 / §4:GET /api/v1/events。
// EventSource 封装 + 断线指数退避重连(1s→2s→4s→…→30s 上限,架构文档 §7)。
import type {
  EngineStatus,
  RequestInfo,
  Settings,
  SystemStatus,
  TodayStats,
  LiveState,
  ThroughputPoint,
  ThroughputEvent,
  UsageUpdatedEvent,
} from './types'

export interface StreamHandlers {
  /** usage_revision:服务端当前 revision 基线(契约 v1.0.1 §2);旧后端缺省 → 0。 */
  onHello?: (d: {
    demo_mode: boolean
    engine_interval_ms: number
    hardware_interval_ms: number
    usage_revision?: number
    /** 统计日权威(主机本地时区 YYYY-MM-DD;契约 v1.0.2 §4);旧后端缺省 → 忽略。 */
    server_today?: string
    /** 服务端时钟(unix ms;契约 v1.0.5 §5 时钟偏差校正源);旧后端缺省 → 不校正。 */
    server_time?: number
    /** 请求采集间隔(ms;契约 v1.0.5 §5,requests 新鲜度阈值);旧后端缺省 → 前端兜底。 */
    slots_interval_ms?: number
  }) => void
  onSnapshot?: (d: {
    engine: EngineStatus
    requests: RequestInfo[]
    system: SystemStatus
    today: TodayStats
    live: LiveState
    throughput: ThroughputPoint[]
    /** 快照内 requests 列表的采样时刻(/slots 最近成功轮询,unix ms;契约 v1.0.5 §5);
     *  旧后端缺省 → 回退到达时刻。 */
    requests_sampled_at?: number
  }) => void
  onEngine?: (d: EngineStatus) => void
  /** requests 事件(契约 v1.0.5 §5):sampled_at = /slots 最近一次成功轮询时刻
   *  (unix ms,与内容是否变化无关);旧后端缺省 → 处理器回退到达时刻。 */
  onRequests?: (d: { items: RequestInfo[]; sampled_at?: number }) => void
  /** 吞吐事件(契约 v1.0.3 §2):环点 + sampled_at + live 快照;
   *  旧后端缺省 sampled_at/live → 处理器自行回退。 */
  onThroughput?: (d: ThroughputEvent) => void
  onSystem?: (d: SystemStatus) => void
  onSettingsChanged?: (d: { settings: Settings }) => void
  /** 统计事务提交后的用量更新事件(契约 v1.0.1 §2);驱动用量页增量刷新。 */
  onUsageUpdated?: (d: UsageUpdatedEvent) => void
  /** 扩展(可选):服务热切换监听地址(relisten)时回调。sse.ts 内部已据此更新
   *  __TM_BASE_URL__ 并重连,处理器仅供 store 做附加响应(如重置探测状态)。 */
  onRelisten?: (d: { addr?: string; base_url?: string }) => void
  /** 扩展(可选,不破坏契约):连接建立/断开通知,供 store 跟踪连接状态。 */
  onOpen?: () => void
  onClose?: () => void
}

export interface StreamConnection {
  close(): void
  /** 扩展:立即重连(忽略退避等待);visibilitychange 回前台时使用。 */
  reconnectNow(): void
  /** 扩展:当前是否已建立连接。 */
  readonly connected: boolean
}

const STREAM_URL = '/api/v1/events'
const BASE_DELAY_MS = 1000
const MAX_DELAY_MS = 30000

// ---------------------------------------------------------------------------
// Client-kind detection: Wails desktop window vs plain browser.
//
// The Wails window loads its page from the assetserver at exactly
// http://wails.localhost/ (wails v2 Windows frontend: `const
// startURL = "http://wails.localhost/"` — no port; the linux/darwin
// wails:// scheme shares the same host). A plain browser — desktop browser,
// phone/LAN — never loads the app from that hostname, so the hostname is a
// deterministic detector.
//
// window.runtime / window.events would NOT work as the detector: the
// assetserver injects them only for paths ending in "/" or "/index.html"
// (wails pkg/assetserver isRuntimeInjectionMatch), and createWebHistory
// means a hard reload at e.g. /overview gets NO injection — precisely when
// streamUrl() first runs.
// ---------------------------------------------------------------------------
const WAILS_HOSTNAME = 'wails.localhost'

export function isWailsWindow(): boolean {
  return window.location.hostname === WAILS_HOSTNAME
}

/** Port from a JoinHostPort listen address ("1.2.3.4:9292", "[::1]:9292").
 *  Returns null when absent or malformed. Exported for unit sanity checks. */
export function portFromListenAddr(addr: string | undefined): string | null {
  if (!addr) return null
  const i = addr.lastIndexOf(':')
  if (i < 0) return null
  const port = addr.slice(i + 1)
  return /^\d+$/.test(port) ? port : null
}

/** Port from an absolute base URL ("http://127.0.0.1:9292",
 *  "http://[::1]:9292"). Returns null when absent or malformed. */
export function portFromBaseUrl(base: string | undefined): string | null {
  if (!base) return null
  const schemeEnd = base.indexOf('://')
  if (schemeEnd < 0) return null
  let rest = base.slice(schemeEnd + 3)
  const slash = rest.indexOf('/')
  if (slash >= 0) rest = rest.slice(0, slash)
  let portPart = ''
  if (rest.startsWith('[')) {
    const close = rest.indexOf(']')
    if (close < 0) return null
    portPart = rest.slice(close + 1)
    if (portPart.startsWith(':')) portPart = portPart.slice(1)
  } else {
    const i = rest.lastIndexOf(':')
    if (i >= 0) portPart = rest.slice(i + 1)
  }
  return /^\d+$/.test(portPart) ? portPart : null
}

/** New same-origin URL for a PLAIN BROWSER after relisten: KEEP this page's
 *  hostname (the address the client actually reached the service on — e.g. a
 *  phone's 192.168.102.5, never the frame's 127.0.0.1 local view) and adopt
 *  ONLY the new port from the relisten frame. The frame's addr is
 *  JoinHostPort form; location.hostname strips IPv6 brackets, so re-add them
 *  for the dial target. Returns null when the new port is unknown or equals
 *  the current one — the caller then falls back to a plain relative re-dial.
 *  Exported for unit sanity checks. */
export function buildPlainRelistTarget(
  frame: { addr?: string; base_url?: string },
  loc: { protocol: string; hostname: string; port: string; pathname: string; search: string; hash: string },
): string | null {
  const newPort = portFromListenAddr(frame.addr) ?? portFromBaseUrl(frame.base_url)
  if (!newPort || newPort === loc.port) return null
  const host = loc.hostname.includes(':') ? `[${loc.hostname}]` : loc.hostname
  return `${loc.protocol}//${host}:${newPort}${loc.pathname}${loc.search}${loc.hash}`
}

// streamUrl — the address THIS client dials for the SSE stream.
//
// Wails desktop window: the ABSOLUTE origin injected into index.html by the
// Go server (window.__TM_BASE_URL__, server.go serveIndex). The window's own
// origin (http://wails.localhost) is served by the assetserver, whose Windows
// responseWriter buffers whole responses until Finish() — an infinite SSE
// stream opened through it would never deliver anything; dialing the built-in
// service directly bypasses that layer.
//
// Plain browser (desktop browser + phone/LAN): the RELATIVE same-origin URL,
// ALWAYS — the injected global is deliberately ignored here. The page origin
// IS the address this client reached the service on: a phone on
// http://192.168.102.5:9191 dials http://192.168.102.5:9191/api/v1/events —
// never the 127.0.0.1 that a wildcard bind injects for the desktop window
// (the phone's own loopback), and never 0.0.0.0/:: (a page cannot have
// loaded from an address the client cannot reach in the first place).
// Relative also keeps `vite dev` working (its /api proxy forwards to the Go
// service). The global stays maintained (relisten handler below) purely for
// the Wails path and diagnostics.
function streamUrl(): string {
  if (!isWailsWindow()) return STREAM_URL
  const base = (window as unknown as { __TM_BASE_URL__?: string }).__TM_BASE_URL__
  return base ? base + STREAM_URL : STREAM_URL
}

export function connectStream(h: StreamHandlers): StreamConnection {
  let es: EventSource | null = null
  let closedByCaller = false
  let attempt = 0
  let retryTimer: ReturnType<typeof setTimeout> | null = null
  let isOpen = false

  function bind<T>(name: string, fn: ((d: T) => void) | undefined) {
    if (!fn || !es) return
    es.addEventListener(name, (e: Event) => {
      const data = (e as MessageEvent).data
      if (typeof data !== 'string' || data.length === 0) return
      try {
        fn(JSON.parse(data) as T)
      } catch {
        // 事件数据非合法 JSON:忽略该条(服务端契约固定,不应发生)
      }
    })
  }

  function open() {
    if (closedByCaller) return
    if (retryTimer !== null) {
      clearTimeout(retryTimer)
      retryTimer = null
    }
    es?.close()
    const source = new EventSource(streamUrl())
    es = source
    source.onopen = () => {
      isOpen = true
      attempt = 0
      h.onOpen?.()
    }
    source.onerror = () => {
      isOpen = false
      // 关闭原生重连,改由本客户端做指数退避控制
      source.close()
      if (es === source) es = null
      h.onClose?.()
      if (closedByCaller) return
      scheduleReconnect()
    }
    bind<Parameters<NonNullable<StreamHandlers['onHello']>>[0]>('hello', h.onHello)
    bind<Parameters<NonNullable<StreamHandlers['onSnapshot']>>[0]>('snapshot', h.onSnapshot)
    bind<EngineStatus>('engine', h.onEngine)
    bind<{ items: RequestInfo[] }>('requests', h.onRequests)
    bind<ThroughputEvent>('throughput', h.onThroughput)
    bind<SystemStatus>('system', h.onSystem)
    bind<{ settings: Settings }>('settings_changed', h.onSettingsChanged)
    bind<UsageUpdatedEvent>('usage_updated', h.onUsageUpdated)
    // relisten: the built-in service is moving to a new origin (port/bind
    // change). This stream is on the address being drained — handled here
    // (not via bind()) because it must mutate connection state
    // (es/isOpen/attempt) and re-open. The new listener is already bound
    // when this frame arrives (server relistens first, then notifies), so
    // recovery lands with no gap.
    //
    // Wails window: re-dial the frame's ABSOLUTE base_url (this machine —
    // the canonical local view is correct; REST keeps flowing through the
    // assetserver proxy, which app.go's OnRelisten repoints at the new port).
    //
    // Plain browser: the frame's base_url is the LOCAL view (wildcard bind →
    // 127.0.0.1) and would be WRONG for a phone/LAN client — keep this page's
    // hostname and adopt only the new port, then NAVIGATE to the new origin:
    // relative REST calls (client.ts) would otherwise keep dialing the dead
    // old port forever, and one navigation restores REST + SSE at once,
    // same-origin, no CORS involved. Same port / unparseable frame → plain
    // relative re-dial.
    //
    // No-duplicate invariant: the current EventSource is closed BEFORE any
    // re-dial/navigation; open() clears the pending retry timer and closes a
    // stale es first; a closed EventSource fires no further onerror, so no
    // phantom scheduleReconnect can pile up. Exactly one live EventSource
    // and at most one timer exist at any moment.
    source.addEventListener('relisten', (e: Event) => {
      const data = (e as MessageEvent).data
      if (typeof data !== 'string' || data.length === 0) return
      let d: { addr?: string; base_url?: string }
      try {
        d = JSON.parse(data)
      } catch {
        return
      }
      if (d.base_url) {
        ;(window as unknown as { __TM_BASE_URL__?: string }).__TM_BASE_URL__ = d.base_url
      }
      h.onRelisten?.(d)
      if (es !== source) return // a newer stream already took over
      source.close()
      es = null
      isOpen = false
      attempt = 0
      if (!isWailsWindow()) {
        const target = buildPlainRelistTarget(d, window.location)
        if (target) {
          // Full navigation to the new origin: REST and SSE both resume
          // there. The old EventSource is closed, so nothing leaks across
          // the navigation; the new page starts a single fresh stream.
          window.location.replace(target)
          return
        }
      }
      open()
    })
  }

  function scheduleReconnect() {
    if (closedByCaller || retryTimer !== null) return
    const delay = Math.min(MAX_DELAY_MS, BASE_DELAY_MS * 2 ** attempt)
    attempt += 1
    retryTimer = setTimeout(open, delay)
  }

  open()

  return {
    close() {
      closedByCaller = true
      if (retryTimer !== null) {
        clearTimeout(retryTimer)
        retryTimer = null
      }
      es?.close()
      es = null
      isOpen = false
    },
    reconnectNow() {
      if (closedByCaller || isOpen) return
      attempt = 0
      open()
    },
    get connected() {
      return isOpen
    },
  }
}
