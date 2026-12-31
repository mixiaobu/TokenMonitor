# API 契约(第一阶段,唯一权威)

> 后端(A)与前端(B/C/D/E)都以本文档为准。JSON 字段名即 TS 字段名(小写下划线)。
> 时间戳一律 **Unix 毫秒**;日期一律本地时区 `YYYY-MM-DD`;Token 数为整数;速度/百分比为浮点(1 位小数)。
> 所有响应 `Content-Type: application/json; charset=utf-8`。错误响应:`HTTP 4xx/5xx` + `{"error":{"code":"...","message":"人类可读中文"}}`。
> code 枚举:`bad_request` `not_found` `internal` `forbidden_remote` `config_invalid` `port_in_use` `engine_offline`。
> 第一阶段全部为**演示数据**:每个读响应顶层带 `"demo_mode": true`。

## 0. 共享 TS 类型(B 原样落地到 `frontend/src/api/types.ts`)

```ts
export type Phase = 'waiting' | 'prefill' | 'decoding' | 'completed' | 'disconnected' | 'unavailable';
export type ThemeMode = 'light' | 'dark' | 'system';

export interface EngineStatus {
  online: boolean;
  name: string;                 // "Basalt"
  model: string | null;         // "Qwen4-35B-A3B"
  version: string | null;       // "0.10.0"
  max_context: number | null;   // 1048576
  uptime_s: number | null;
  started_at: number | null;    // unix ms
  concurrency: { running: number; slots: number; queued: number } | null;
  kv: { used: number; capacity: number | null } | null;
  offline_since: number | null; // unix ms;在线为 null
  last_error: string | null;
}

export interface RequestInfo {
  id: string;                   // "r_2237"
  phase: Phase;
  model: string;
  input_tokens: number;
  output_tokens: number;
  cached_tokens: number;        // ⊆ input_tokens
  decode_tok_s: number | null;
  elapsed_ms: number;
  started_at: number;           // unix ms
  finished_at: number | null;
  finish_reason: string | null; // "stop" | "length" | null
}

export interface GPUStatus {
  index: number;
  name: string | null;          // "Tesla V100-PCIE-32GB"
  util: number | null;          // 0-100
  mem_used_mb: number | null;
  mem_total_mb: number | null;
  temp_c: number | null;
  core_clock_mhz: number | null;
  mem_clock_mhz: number | null;
  fan_percent: number | null;   // null → 显示「—」
  power_w: number | null;
}

export interface CPUStatus { name: string | null; cores: number | null; threads: number | null; percent: number | null; }
export interface MemStatus  { total_mb: number | null; used_mb: number | null; available_mb: number | null; percent: number | null; }

export interface SystemStatus {
  gpus: GPUStatus[];
  cpu: CPUStatus;
  mem: MemStatus;
  collected_at: number;         // unix ms
}

export interface TodayStats {
  total_tokens: number; input_tokens: number; output_tokens: number;
  cached_tokens: number; request_count: number; avg_decode_tok_s: number;
}

export interface LiveState { state: Phase; decode_tok_s: number | null; prefill_tok_s: number | null; }

export interface Overview {
  demo_mode: boolean;
  engine: EngineStatus;
  today: TodayStats;
  live: LiveState;
}

export interface ThroughputPoint { ts: number; decode_tok_s: number | null; prefill_tok_s: number | null; }

// v1.0.3 契约 §2:SSE throughput 事件载荷(REST/快照仍用 ThroughputPoint)。
export interface ThroughputEvent {
  ts: number;                       // 环点时间戳(unix ms)
  decode_tok_s: number | null;      // 无活动解码槽位(空闲/仅预填充)→ null(图表断线)
  prefill_tok_s: number | null;
  sampled_at: number;               // 本 tick 采样完成时刻(unix ms,恒 = ts;心跳不参与)
  live: LiveSnapshot;               // 采集器 liveStateLocked 修正后快照
}
export interface LiveSnapshot {
  state: Phase;                     // decoding/prefill/completed/waiting/unavailable
  decode_tok_s: number | null;      // 在线确认空闲=0;仅预填充=0;离线/数据缺失=null(—)
  prefill_tok_s: number | null;
  queued: number | null;            // live.queued;null=未上报
  running: number | null;           // engine.running;null=不支持
}

export interface UsageSummary {
  range: string; from: string; to: string;
  total_tokens: number; input_tokens: number; output_tokens: number; cached_tokens: number;
  request_count: number; daily_avg_tokens: number; avg_decode_tok_s: number;
}

export interface TrendPoint { ts: number; input_tokens: number; output_tokens: number; }

export interface DailyStat {
  date: string;                 // "2026-12-27"
  input_tokens: number; output_tokens: number; total_tokens: number;
  requests: number; avg_decode_tok_s: number;
}

export interface RequestLogItem {
  id: string; started_at: number; model: string;
  status: 'completed' | 'interrupted' | 'failed';
  input_tokens: number; output_tokens: number; cached_tokens: number; total_tokens: number;
  duration_ms: number; decode_tok_s: number | null;
}

export interface Paged<T> { items: T[]; total: number; page: number; page_size: number; }

export interface Settings {
  demo_mode: boolean;
  engine: { type: 'basalt'; base_url: string; api_key_set: boolean; api_key_masked: string };
  collection: {
    engine_interval_ms: number;   // 默认 1000
    hardware_interval_ms: number; // 默认 2000
    request_retention_days: number;  // 默认 30
    history_retention_days: number;  // 默认 366
  };
  network: {
    lan_enabled: boolean;         // 默认 true
    port: number;                 // 默认 9191
    bind_address: string;         // "0.0.0.0" | "127.0.0.1" | 具体网卡 IP
    local_urls: string[];         // ["http://127.0.0.1:9191", ...]
    lan_urls: string[];           // 物理网卡地址(排除虚拟网卡;由服务端探测)
    interfaces: { name: string; address: string; virtual: boolean }[]; // 供选择监听地址
  };
  appearance: { theme: ThemeMode };
  desktop: {                    // v1.0.4 桌面行为(仅本机桌面端生效;远程只读)
    close_to_tray: boolean;     // 默认 true:关闭窗口时收起到托盘
    start_minimized: boolean;   // 默认 false:启动时不最小化
  };
  about: { name: string; version: string; data_dir: string };
}

export interface SettingsPatch {
  engine?: { base_url?: string; api_key?: string };   // api_key: 字符串=设置(""=清除);缺省=不变
  collection?: Partial<Settings['collection']>;
  network?: { lan_enabled?: boolean; port?: number; bind_address?: string };
  appearance?: { theme?: ThemeMode };
  desktop?: { close_to_tray?: boolean; start_minimized?: boolean }; // 仅本机可写;远程含 desktop → 403
}

export interface TestResult {
  ok: boolean; reachable: boolean | null; demo_mode: boolean;
  message: string;                 // 必须明确「真实采集未接入」
  detail: { status?: string; model?: string; version?: string } | null;
}
```

## 1. REST 端点

### `GET /api/v1/health`
→ `{"status":"ok","version":"1.0.0","demo_mode":true,"server_time":1798370000000}`

### `GET /api/v1/overview`
→ `Overview`(概览页首屏;`today` 为今日汇总,与 usage 同源同值)

### `GET /api/v1/engine/status`
→ `{"demo_mode":true,"engine":EngineStatus}`

### `GET /api/v1/engine/requests`
当前推理请求(活跃 + 最近 60s 完成)。空闲时 `items: []`。
→ `{"demo_mode":true,"items":RequestInfo[]}`

### `GET /api/v1/engine/throughput?window=5m|15m|1h`
实时吞吐历史(服务端滚动缓冲,上限 1h;缺口断线时段**不补点**,前端画缺口)。
→ `{"demo_mode":true,"window":"5m","points":ThroughputPoint[]}`(~1 点/秒)

### `GET /api/v1/usage/summary?range=today|yesterday|7d|30d|custom&from=YYYY-MM-DD&to=YYYY-MM-DD`
`custom` 必传 from/to(from≤to,跨度≤366 天),否则 400 `bad_request`。
→ `{"demo_mode":true,"summary":UsageSummary}`
`daily_avg_tokens` = 范围总 Token / 范围天数(今日=1)。

### `GET /api/v1/usage/trend?range=...&from=&to=&granularity=hour|day`
粒度自动:today/yesterday→hour;7d/30d/custom→day(custom≤2 天可用 hour)。显式传 granularity 可覆盖(合法性校验同上)。
→ `{"demo_mode":true,"granularity":"hour","points":TrendPoint[]}`(输入+输出堆叠柱数据;桶起点时间戳)

### `GET /api/v1/usage/daily?from=&to=&page=1&page_size=14&sort=date&order=desc`
sort ∈ `date|requests|total_tokens|avg_decode_tok_s`;page_size ≤ 100。
→ `{"demo_mode":true,"page":Paged<DailyStat>}`

### `GET /api/v1/usage/requests?from=&to=&page=1&page_size=20&sort=started_at&order=desc`
→ `{"demo_mode":true,"page":Paged<RequestLogItem>}`

### `GET /api/v1/system`
→ `{"demo_mode":true,"system":SystemStatus}`
演示要求:GPU 0 = Tesla V100-PCIE-32GB(利用率/显存/温度/频率/功率完整,风扇恒为 null),GPU 1 = NVIDIA T400 4GB(**风扇恒为 null**,演示不可用);偶发某项 null(演示数据不可用);引擎离线期间 system 仍返回(硬件独立于引擎)但 `collected_at` 继续推进。

### `GET /api/v1/system/history?metric=gpu_util|gpu_mem|cpu|mem&window=5m|15m|1h&gpu=0`
→ `{"demo_mode":true,"metric":"gpu_util","window":"15m","gpu":0,"points":[{"ts":...,"value":number|null}]}`(~1 点/秒,上限 1h;`gpu_mem` 的 value 为显存已用 MB)

### `GET /api/v1/settings`
→ `{"settings":Settings}`(**永不**返回 API Key 明文;`api_key_masked` 形如 `sk-***1234`,未设置时为 `""`)

### `PUT /api/v1/settings`
Body = `SettingsPatch`(任意子集)。**权限(服务端强制)**:回环地址(127.0.0.1/::1)可写全部字段;非回环客户端**仅**允许只含 `appearance.theme` 的补丁(主题属个人偏好,非敏感设置),含其他字段的补丁从非回环发出 → 403 `forbidden_remote`(前端隐藏按钮只是加分项,服务端必须拒绝)。
校验:port 1024–65535;intervals 250–60000;retention 1–3650;base_url 必须 http(s) 合法 URL;theme 枚举。非法 → 400 `config_invalid` + 指明字段。
成功 → 返回更新后的完整 `Settings`(不含明文 key);写盘 `%APPDATA%\TokenMonitor\config.json`;发布 `settings_changed` SSE 事件。
`collection.*` 与 `engine.*` 热更新(采集循环下次 tick 生效);`network.port/bind_address` 需重启(响应 `restart_required: true` 字段附带的说明字符串 `note`)。
成功响应:`{"settings":Settings,"restart_required":false,"note":""}` 或 `"restart_required":true,"note":"监听端口/地址将在下次启动时生效"`。

### `POST /api/v1/engine/test`
Body:`{"base_url":"http://127.0.0.1:9091"}`(可省略,缺省用已存配置)。服务端对 `{base_url}/health` 发起一次 GET(超时 3s,**不发起任何推理请求**)。
→ `TestResult`。**demo_mode 恒为 true;message 必须包含「真实采集未接入」字样**,例如:
- 可达:`"引擎地址可达(/health 返回 ok),但真实采集未接入 — 当前为演示模式,监控数据并非来自该引擎。"`
- 不可达:`"无法连接该地址,且真实采集未接入 — 当前为演示模式。"`

### 静态与页面
- `GET /` → 内嵌前端(index.html);`GET /assets/*` → 构建产物;SPA fallback:非 `/api/` 路径一律回 index.html。
- 无鉴权(第一阶段);`demo_mode` 标记一切演示数据。

## 2. SSE:`GET /api/v1/events`

`Content-Type: text/event-stream`;响应头 `Cache-Control: no-cache`、`Connection: keep-alive`、`X-Accel-Buffering: no`。连接即发:

```
event: hello
data: {"server_time":...,"demo_mode":true,"engine_interval_ms":1000,"hardware_interval_ms":2000}

event: snapshot
data: {"engine":EngineStatus,"requests":RequestInfo[],"system":SystemStatus,"today":TodayStats,"live":LiveState,"throughput":ThroughputPoint[]}
```

随后按变化推送(节流:同类事件 ≥250ms 最多一条):

| event | data | 时机 |
|---|---|---|
| `engine` | `EngineStatus` | 在线状态/并发/模型变化 |
| `requests` | `{"items":RequestInfo[]}` | 请求列表变化(新请求/阶段推进/完成) |
| `throughput` | `ThroughputEvent` | 每秒一条;有活动解码槽位发最新真实采样,**空闲/仅预填充发 decode=null**(图表断线,不画 0;prefill 有值照填),引擎断线/无 metrics 时段**不发点**(自然断)。附 `sampled_at`(采样完成时刻,值不变也前进)与 `live` 快照(KPI 口径,与环解耦:在线空闲→0、离线→—),v1.0.3 契约 §2 |
| `system` | `SystemStatus` | 每个 hardware_interval |
| `settings_changed` | `{"settings":Settings}` | 设置保存成功 |

- 心跳:每 15s 发注释行 `: ping` 防代理断连。
- 客户端重连:EventSource 原生自动重连 + 前端 `retry: 3000`;重连后服务端重发 `hello`+`snapshot`。
- **前端规则:收到 snapshot 只对齐「当前状态」,不得清空本地吞吐/硬件历史累计**(断线不重置历史)。
- 多客户端:同一 Hub 广播,采集循环与连接数无关。
- **`today` 实时性保证(2026-12-28 修复)**:snapshot 内的 `today` 恒为 `hub.Today()` 实时值(monitor.db/mock.db 单一真源),而非采集器缓存快照值。根因:`SetCollector`(设置变更/引擎切换重建采集器)后,若引擎离线或状态机稳定,采集循环不再产生 tick 事件,缓存快照停留在零值/陈旧值,SSE 会向前端推 `today:0` 覆盖 REST 首屏的正确 seed。修复:①SSE snapshot 函数实时 overlay `hub.Today()`(`app.go`);②`SetCollector` 用新采集器 `Snapshot()` 给缓存 seed(`collector.go`)。真实/demo 两种模式、任意 reload 路径下 `today` 均不归零,与 §3.4「概览 today = usage/summary(today)」一致。

## 3. 数据一致性规则(Mock 生成器必须满足,有单测)

1. `daily_usage` 每行 = 该日 `request_log` 行聚合(总和、请求数、平均 decode_tok_s)。
2. `usage/summary(range)` = 对应范围 `request_log` 聚合;`usage/trend` 桶之和 = summary。
3. `cached_tokens ≤ input_tokens`;`total_tokens = input + output`;`prefill = input - cached`(派生,不入库)。
4. 概览 `today` = `usage/summary(today)`(同一聚合函数)。
5. 历史 ≥30 天(含今天);今天数据随演示请求实时增长(每日统计/请求日志同步追加)。
6. 引擎演示离线期间:不产生新请求记录;恢复后计数继续(引擎实例 id 变化模拟重启归零——第一阶段仅演示标记,不实现真实归零逻辑)。

## 4. 前端 API 客户端签名(B 实现于 `frontend/src/api/client.ts`,C/D/E 只读调用)

```ts
export function api<T>(path: string, init?: RequestInit): Promise<T>;   // 非 2xx 抛 ApiError(含 code/message)
export class ApiError extends Error { code: string; status: number; }
export const getOverview = () => api<Overview>('/api/v1/overview');
export const getEngineStatus = () => api<{demo_mode:boolean;engine:EngineStatus}>('/api/v1/engine/status');
export const getEngineRequests = () => api<{demo_mode:boolean;items:RequestInfo[]}>('/api/v1/engine/requests');
export const getThroughput = (window: '5m'|'15m'|'1h') => api<{demo_mode:boolean;window:string;points:ThroughputPoint[]}>(`/api/v1/engine/throughput?window=${window}`);
export const getUsageSummary = (q: UsageQuery) => api<{demo_mode:boolean;summary:UsageSummary}>('/api/v1/usage/summary?' + qs(q));
export const getUsageTrend = (q: UsageQuery & {granularity?: 'hour'|'day'}) => api<{demo_mode:boolean;granularity:string;points:TrendPoint[]}>('/api/v1/usage/trend?' + qs(q));
export const getUsageDaily = (q: PagedQuery & {from?:string;to?:string}) => api<{demo_mode:boolean;page:Paged<DailyStat>}>('/api/v1/usage/daily?' + qs(q));
export const getUsageRequests = (q: PagedQuery & {from?:string;to?:string}) => api<{demo_mode:boolean;page:Paged<RequestLogItem>}>('/api/v1/usage/requests?' + qs(q));
export const getSystem = () => api<{demo_mode:boolean;system:SystemStatus}>('/api/v1/system');
export const getSystemHistory = (metric:'gpu_util'|'gpu_mem'|'cpu'|'mem', window:'5m'|'15m'|'1h', gpu?:number) => api<{demo_mode:boolean;points:{ts:number;value:number|null}[]}>(`/api/v1/system/history?${qs({metric,window,gpu})}`);
export const getSettings = () => api<{settings:Settings}>('/api/v1/settings');
export const putSettings = (patch: SettingsPatch) => api<{settings:Settings;restart_required:boolean;note:string}>('/api/v1/settings', {method:'PUT', body: JSON.stringify(patch)});
export const testEngine = (base_url?: string) => api<TestResult>('/api/v1/engine/test', {method:'POST', body: JSON.stringify({base_url})});
export interface UsageQuery { range: 'today'|'yesterday'|'7d'|'30d'|'custom'; from?: string; to?: string; }
export interface PagedQuery { page?: number; page_size?: number; sort?: string; order?: 'asc'|'desc'; }
```

SSE 客户端(B 实现,`frontend/src/api/sse.ts`):

```ts
export interface StreamHandlers {
  onHello?: (d: {demo_mode:boolean; engine_interval_ms:number; hardware_interval_ms:number}) => void;
  onSnapshot?: (d: {engine:EngineStatus; requests:RequestInfo[]; system:SystemStatus; today:TodayStats; live:LiveState; throughput:ThroughputPoint[]}) => void;
  onEngine?: (d: EngineStatus) => void;
  onRequests?: (d: {items:RequestInfo[]}) => void;
  onThroughput?: (d: ThroughputEvent) => void;   // v1.0.3 §2:环点+sampled_at+live 快照
  onSystem?: (d: SystemStatus) => void;
  onSettingsChanged?: (d: {settings:Settings}) => void;
}
export function connectStream(h: StreamHandlers): { close(): void };  // 内部 EventSource + 重连退避;页面隐藏时不关闭但降频处理由调用方(stores)负责
```
