// 公共类型契约 — 与 docs/api-contract.md §0 完全一致,前端唯一类型来源。
export type Phase = 'waiting' | 'prefill' | 'decoding' | 'completed' | 'disconnected' | 'unavailable'
export type ThemeMode = 'light' | 'dark' | 'system'

export interface EngineStatus {
  online: boolean
  name: string
  model: string | null
  version: string | null
  max_context: number | null
  uptime_s: number | null
  started_at: number | null
  concurrency: { running: number; slots: number; queued: number } | null
  kv: { used: number; capacity: number | null } | null
  offline_since: number | null
  last_error: string | null
  // —— 契约 §1(internal/model/types.go EngineStatus,全部可空,不可得→—)——
  /** Basalt/lapilli 引擎版本(实测);不可得→null→「—」。 */
  lapilli_version: string | null
  /** 量化方式(如 NVFP4);不可得→null→「—」。 */
  quant: string | null
  /** KV cache 类型(如 int8);不可得→null→「—」。 */
  kv_type: string | null
  /** 并发槽位总数(实测);不可得→null→「—」。 */
  batch_slots: number | null
  /** 引擎实例启动时间(unix ms);不可得→null。 */
  instance_since: number | null
  /** 引擎 commit(实测);不可得→null→「—」。 */
  commit: string | null
  /** 累计抢占次数;不可得→null。 */
  preempted: number | null
}

export interface RequestInfo {
  id: string
  phase: Phase
  model: string
  input_tokens: number
  output_tokens: number
  cached_tokens: number
  decode_tok_s: number | null
  elapsed_ms: number
  started_at: number
  finished_at: number | null
  finish_reason: string | null
  // —— 契约 §1(internal/model/types.go RequestInfo,全部可空)——
  /** 所属槽位编号;不可得→null→「—」。 */
  slot_id: number | null
  /** 首 token 延迟(ms);不可得→null→「—」。 */
  first_token_ms: number | null
  /** 预填充耗时(ms);不可得→null→「—」。 */
  prefill_ms: number | null
  /** 排队耗时(ms);不可得→null→「—」。 */
  queue_ms: number | null
  /** 草稿 token 提议数(投机解码);不可得→null。 */
  draft_offered: number | null
  /** 草稿 token 接受数(投机解码);不可得→null。 */
  draft_accepted: number | null
}

export interface GPUStatus {
  index: number
  name: string | null
  util: number | null
  mem_used_mb: number | null
  mem_total_mb: number | null
  temp_c: number | null
  core_clock_mhz: number | null
  mem_clock_mhz: number | null
  fan_percent: number | null
  power_w: number | null
  // —— 冻结 §4(internal/model/types.go GPUStatus 扩展,additive 可空;
  //     后端未上线时字段缺省 → 调用方按 null 处理,显示「—」)——
  /** NVML 设备 UUID(历史主身份键,冻结 §D4);不可得→null。 */
  uuid?: string | null
  /** PCI 总线 id(如 "00000000:3B:00.0");不可得→null。 */
  pci_bus_id?: string | null
  /** 驱动版本(如 "582.99");不可得→null。 */
  driver_version?: string | null
  /** 驱动模式 "TCC"|"WDDM";不可得→null(TCC 风扇恒 null,§D6)。 */
  driver_mode?: string | null
  /** 显存空闲 MB(= total − used,冻结 §D5);不可得→null。 */
  mem_free_mb?: number | null
  /** 显存容量占比 %(used/total×100,非带宽活动);不可得→null。 */
  mem_percent?: number | null
  /** 显存带宽活动利用率 %(NVML utilization.memory,与 mem_percent 相异);不可得→null。 */
  mem_util?: number | null
  /** 性能状态 "P0".."P12";不可得→null。 */
  perf_state?: string | null
  /** 单卡错误态(冻结 §D7 故障隔离;健康→null)。 */
  error?: string | null
}

export interface CPUStatus {
  name: string | null
  cores: number | null
  threads: number | null
  percent: number | null
  /** 物理处理器数(插槽;冻结 §4,双路机=2);不可得→null。 */
  sockets?: number | null
}

export interface MemStatus {
  total_mb: number | null
  used_mb: number | null
  available_mb: number | null
  percent: number | null
}

export interface SystemStatus {
  gpus: GPUStatus[]
  cpu: CPUStatus
  mem: MemStatus
  collected_at: number
  /** 硬件采集器健康态(冻结 §D3/§4);demo 模式(mock)→null/缺省 → 前端不显示状态条。 */
  status?: HardwareStatusInfo | null
}

/** 硬件采集器健康态(冻结 §D3/§4;internal/model HardwareStatusInfo)。
 *  各子系统独立可降级:NVML 不可用 → GPU 列表空(非零值)+ nvml_available=false;
 *  CPU/内存任一失败 → 对应 *_ok=false,另一照常(§D7)。 */
export interface HardwareStatusInfo {
  /** nvmlInit 是否成功;false → GPU 列表为空,UI 提供「重新检测」。 */
  nvml_available: boolean
  /** CPU 子系统采样是否正常。 */
  cpu_ok: boolean
  /** 内存子系统采样是否正常。 */
  mem_ok: boolean
  /** 最近一次子系统错误(健康→null)。 */
  last_error: string | null
  /** 当前硬件采集间隔(ms)。 */
  interval_ms: number
  /** 采集器启动时间(unix ms;0→尚未首次采样)。 */
  started_at: number
  /** 最近一次成功采样时间(unix ms)。 */
  last_sample_at: number
  /** 启动以来成功采样次数。 */
  samples: number
}

export interface TodayStats {
  total_tokens: number
  input_tokens: number
  output_tokens: number
  cached_tokens: number
  request_count: number
  /** 加权平均生成速率;无有效解码样本→null(Go *float64,核对修正)。 */
  avg_decode_tok_s: number | null
}

export interface LiveState {
  state: Phase
  decode_tok_s: number | null
  prefill_tok_s: number | null
  // —— 契约 §1(internal/model/types.go LiveState)——
  /** 排队请求数;不可得→null→「—」。 */
  queued: number | null
}

export interface Overview {
  demo_mode: boolean
  engine: EngineStatus
  today: TodayStats
  live: LiveState
  /** 用量统计开始记录时间(unix ms);冻结文档 §6.2 新增。后端未上线时可能缺失→可选。 */
  usage_started_at?: number
  /** 今日统计完整性(§七/§九):complete|partial|estimated_time|empty|unknown;
   *  非 complete/empty→概览显示低干扰「统计不完整」标识。后端未上线→可选。 */
  usage_completeness?: UsageCompleteness
  /** 今日缺口明细(恒为数组,无缺口→[]);「统计不完整」弹层用。后端未上线→可选。 */
  today_gaps?: UsageGap[]
  /** 权威统计查询健康度(契约 §7.3/R2 §6):省略或 true=Token 数字可信(零用量即真实 0);
   *  false=两个权威来源(通道A日行/通道B聚合)都拿不到数字,响应数字为降级结果——
   *  UI 显示「暂不可用」或保留最后有效值+过期标记,不得渲染成真实 0。旧后端缺省→视同可信。 */
  aggregates_ok?: boolean
}

export interface ThroughputPoint {
  ts: number
  decode_tok_s: number | null
  prefill_tok_s: number | null
}

/** 吞吐事件内的 live 快照(契约 §2;internal/model LiveSnapshot):
 *  采集器 liveStateLocked 修正后的快照,与环点同 tick 同源。
 *  KPI「生成吞吐率」读 decode_tok_s(与环最新非 nil 点同口径)。 */
export interface LiveSnapshot {
  state: Phase
  decode_tok_s: number | null
  prefill_tok_s: number | null
  /** 排队请求数;不可得→null→「—」。 */
  queued: number | null
  /** 当前解码中的请求数(活动解码槽位);旧后端缺省→undefined(消费方按不可得处理)。 */
  running?: number | null
}

/** throughput SSE 事件载荷(契约 §2):顶层环点字段不变,新增 sampled_at
 *  与 live 快照;旧后端(缺省两字段)→ 消费方回退(ts 作采样时刻/live 不更新)。 */
export interface ThroughputEvent {
  ts: number
  decode_tok_s: number | null
  prefill_tok_s: number | null
  /** 本 tick 采样完成时刻(unix ms);旧后端缺省→回退 ts。 */
  sampled_at?: number
  /** 后端 tick 处理完成时刻(unix ms;processed_at − sampled_at = 后端处理耗时);旧后端缺省。 */
  processed_at?: number
  /** hub 发送时刻(unix ms,server 域;emitted_at − processed_at = hub 内耗时,
   *  接收时刻 − emitted_at = SSE 发送延迟);仅 throughput 帧注入;旧后端缺省 →
   *  消费方以 processed_at 为「发送+网络」耗时上界。注:注入经 map 往返,键序为字母序。 */
  emitted_at?: number
  /** 采集器 live 快照(同 tick);旧后端缺省→store.live 保持 snapshot/REST 口径。 */
  live?: LiveSnapshot
}

/** 用量变化的最小粒度键:本地自然日 + 小时桶(契约 §2)。 */
export interface UsageBucketKey {
  day: string
  hour: number
}

/** SSE usage_updated 事件(契约 §2 / §2):统计事务成功提交后发布;
 *  revision 进程内单调递增,前端按 revision 守卫丢弃乱序/重复/重启后旧帧。 */
export interface UsageUpdatedEvent {
  revision: number
  /** 本帧覆盖的最小 revision(§2):单事件 = revision;合并帧连续覆盖时
   *  小于 revision,真实缺口时等于 revision(覆盖起点已重置,不伪装连续)。
   *  旧后端缺省 → 按 revision 处理(单事件语义)。 */
  from_revision?: number
  updated_at: number
  /** 受影响的本地自然日 YYYY-MM-DD(清理类事件可为空数组)。 */
  affected_dates: string[]
  /** 提交后的今日统计(与 GET /overview 的 today 同构);不可得 → null。 */
  today: TodayStats | null
  /** 变化的小时桶(可为空数组)。 */
  changed_buckets: UsageBucketKey[]
  /** request_log 是否变化(明细表需要刷新)。 */
  request_history_changed: boolean
  /** 本次提交是否改动 daily_usage/usage_hourly(§2):通道A 提交与
   *  清理 history/all = true;仅明细提交(通道B 行、清理 requests-only)= false;
   *  合并帧取窗口内任一帧为真即真(OR)。旧后端缺省 → 按 true 处理
   *  (保守,等价旧行为:聚合照常刷新)。 */
  aggregates_changed?: boolean
  /** 本帧是否来自清理事务(§2 追加裁定):清理删除 request_log/聚合行,
   *  affected_dates 无法与普通通道提交区分。消费规则:cleanup===true → 强制类
   *  (不论当前页/排序强制重取,已删记录不得继续显示);合并帧取窗口内任一帧
   *  为真即真(OR)。旧后端缺省 → 按 false 处理(无清理可识别)。false 省略序列化。 */
  cleanup?: boolean
  /** 今日完整性;不可得 → 缺省。 */
  completeness?: UsageCompleteness
}

export interface UsageSummary {
  range: string
  from: string
  to: string
  total_tokens: number
  input_tokens: number
  output_tokens: number
  cached_tokens: number
  request_count: number
  daily_avg_tokens: number
  /** 加权平均生成速率 = Σoutput/Σdecode_time(仅 decode_time>0 且 output>0 的行);
   *  无有效解码时段→null→「—」(冻结文档 §3.3/§6.4)。 */
  avg_decode_tok_s: number | null
  /** 缓存命中率 = Σcached/Σinput;Σinput==0→null→「—」(冻结文档 §3.3/§6.4)。 */
  cache_hit_rate: number | null
  /** 参与平均生成速率计算的样本行数(有效解码时段数)。 */
  decode_sample_count: number
  /** 用量统计开始记录时间(unix ms);0→暂无记录(冻结文档 §6.4)。 */
  first_recorded_at: number
  /** 数据完整性(冻结文档 §6.4/§11;§二扩词表:unknown=通道A未覆盖窗口,
   *  estimated_time=按时间估算)。 */
  completeness: UsageCompleteness
  /** 实际预填充 Token(§七:Σ(input−cached),通道A日行聚合,同快照;
   *  通道B兜底路径→null→「—」;后端未上线→字段缺省)。 */
  prefill_tokens?: number | null
}

export interface TrendPoint {
  ts: number
  input_tokens: number
  output_tokens: number
  /** 桶内缓存复用 Token(输入的子集,不单独堆叠,仅 Tooltip 行)。 */
  cached_tokens: number
  /** 桶内总用量 = 输入 + 输出(缓存复用不重复计入)。 */
  total_tokens: number
  /** 桶内请求数。 */
  requests: number
}

export interface DailyStat {
  date: string
  input_tokens: number
  output_tokens: number
  /** 当日缓存 token 数(冻结文档 §6.4 新增)。 */
  cached_tokens: number
  /** 当日缓存命中率;Σinput==0→null→「—」。 */
  cache_hit_rate: number | null
  /** 当日数据完整性:complete|partial|empty;partial 表示存在时间缺口。 */
  completeness: UsageCompleteness
  /** 当日时间缺口数(gap_count>0 且 completeness=partial 时可展开看明细)。 */
  gap_count: number
  total_tokens: number
  requests: number
  /** 当日加权平均生成速率;无有效解码时段→null→「—」。 */
  avg_decode_tok_s: number | null
  /** 当日实际预填充 Token(§七:Σ(input−cached);legacy 行→null→「—」)。 */
  prefill_tokens?: number | null
}

export interface RequestLogItem {
  id: string
  started_at: number
  model: string
  status: 'completed' | 'interrupted' | 'failed'
  input_tokens: number
  output_tokens: number
  cached_tokens: number
  total_tokens: number
  duration_ms: number
  decode_tok_s: number | null
  /** 首 token 延迟(ms);不可得→null→「—」(冻结文档 §6.4)。 */
  ttft_ms: number | null
  /** 实际预填充 Token(§七:input−cached 派生;后端未上线→字段缺省)。 */
  prefill_tokens?: number | null
}

/** 数据完整性(冻结文档 §6.4;§二扩词表):complete=完整;partial=存在时间缺口;
 *  empty=无记录;unknown=通道A无法背书(窗口无日行);estimated_time=按时间估算。 */
export type UsageCompleteness = 'complete' | 'partial' | 'empty' | 'unknown' | 'estimated_time'

/** GET /api/v1/usage/hourly?date=YYYY-MM-DD 的小时桶(冻结文档 §6.2;当日数据,跨日归开始日)。 */
export interface HourlyBucket {
  /** 所属日 YYYY-MM-DD。 */
  day: string
  /** 小时 0–23。 */
  hour: number
  input_tokens: number
  output_tokens: number
  cached_tokens: number
  total_tokens: number
  requests: number
  /** 该小时解码耗时累计(ms);用于小时级平均生成速率(可缺省)。 */
  decode_ms?: number
  /** 该小时数据完整性。 */
  completeness?: UsageCompleteness
  /** 该小时实际预填充 Token(§七:stored 优先,缺失行派生 in−cached;空桶→null)。 */
  prefill_tokens?: number | null
}

/** 时间缺口明细(冻结文档 §6.2/§11):监控中断/重启/环形缓冲溢出等造成的记录缺口。 */
export interface UsageGap {
  id: number
  /** 缺口类型:monitor_restart|engine_restart|ring_overflow|counter_reset|timer_miss|unattributed。 */
  kind: string
  /** 关联实例 id(可缺省)。 */
  instance_id?: string
  /** 缺口所属日 YYYY-MM-DD。 */
  day: string
  /** 缺口开始(unix ms)。 */
  start_ts: number
  /** 缺口结束(unix ms);未结束→0 或 null(显示时容错)。 */
  end_ts: number
  /** 受影响请求的估算数(无法精确恢复→估算)。 */
  affected_estimate: number
  /** 说明文本。 */
  note: string
  /** 记录时间(unix ms)。 */
  recorded_at: number
}

/** 采集器状态(冻结文档 §6.2 usage/status.collector)。 */
export interface CollectorStatusInfo {
  /** 采集模式:demo|real。 */
  mode: string
  engine_url?: string
  connected?: boolean
  last_poll_at?: number
  last_metrics_at?: number
  last_error?: string | null
  metrics_interval_ms?: number
  slots_interval_ms?: number
}

/** 引擎累计口径(冻结文档 §4.3/§6.2):引擎自启动以来的累计计数,含归档、不受 12 条环形缓冲限制。 */
export interface EngineCumulativeInfo {
  instance_id?: string
  /** 引擎实例启动时间(unix ms)。 */
  since?: number
  commit?: string
  started?: boolean
  totals_requests?: number
  totals_prompt?: number
  totals_cached?: number
  totals_written?: number
  /** 监控记录到的请求数(仅监控启动后的明细)。 */
  recorded_requests?: number
  /** 监控记录开始时间(unix ms)。 */
  recorded_since?: number
}

/** GET /api/v1/usage/status 响应(v1.0.6 契约 §3:公开脱敏面,回环与局域网客户端共用)。
 *  仅含完整性/按日缺口明细/保留天数等计数字段;绝对路径/schema 版本/通道与引擎内部
 *  移入 /api/v1/usage/diagnostics(仅本机)。旧后端(未拆分)多出的字段被忽略,不破坏。 */
export interface UsageStatusResponse {
  demo_mode: boolean
  /** 受监控时段总体完整性(§七);后端未上线→字段缺省。 */
  completeness?: UsageCompleteness
  /** 最近时间缺口明细(按 day 过滤后用于每日表展开)。 */
  recent_gaps?: UsageGap[]
  retention?: { request_days?: number; history_days?: number }
  /** 今日缺口明细(契约 §3 定稿补充;老后端缺省→[])。 */
  today_gaps?: UsageGap[]
  /** 按日缺口摘要(每日表日标记;老后端缺省→[])。 */
  daily_gaps?: UsageDailyGapSummary[]
  /** 计数字段(公开面计数类;老后端缺省→隐藏对应展示)。 */
  counts?: {
    /** 通道A确认请求数。 */
    requests_confirmed: number
    /** 每日统计行数。 */
    daily_rows: number
    /** 已记录缺口数。 */
    gaps_recorded: number
  }
  /** 用量统计开始记录时间(unix ms);0→暂无记录(公开面不含路径/通道内部,时间戳可公开)。 */
  first_recorded_at?: number
}

/** 按日缺口摘要(usage/status.daily_gaps 条目;契约 §3 定稿补充)。 */
export interface UsageDailyGapSummary {
  /** 所属日 YYYY-MM-DD。 */
  date: string
  /** 该日缺口数。 */
  gap_count: number
  /** 该日完整性。 */
  completeness: UsageCompleteness
}

/** GET /api/v1/usage/diagnostics 响应(v1.0.6 契约 §3:loopback-only 本机诊断面)。
 *  绝对路径/schema 版本/通道A·B 内部/引擎内部/首次记录时间;远程客户端 403
 *  forbidden_remote——前端以 isLocalClient() 预判,远程不请求;误请求后 403 按不可用隐藏。 */
export interface UsageDiagnosticsResponse {
  demo_mode: boolean
  data_dir?: string
  monitor_db?: string
  mock_db?: string
  schema_version?: number
  /** 用量统计开始记录时间(unix ms);0→暂无记录。 */
  first_recorded_at?: number
  collector?: CollectorStatusInfo
  /** 引擎累计口径;引擎不可得→null。 */
  engine?: EngineCumulativeInfo | null
  /** 通道A状态(§七:增量聚合驱动);后端未上线→字段缺省。 */
  channel_a?: ChannelAStatusInfo
  /** 通道B状态(§七:终态请求明细);后端未上线→字段缺省。 */
  channel_b?: ChannelBStatusInfo
  /** 对账覆盖率(§六/§七:通道B明细/通道A累计,同窗口);
   *  null 或 aligned=false→UI 渲染「—」,绝不虚构 100%。后端未上线→字段缺省。 */
  reconciliation?: ReconciliationCoverage | null
}

/** 通道A状态(§七):累计计数增量驱动聚合进 daily_usage/usage_hourly。 */
export interface ChannelAStatusInfo {
  enabled: boolean
  /** 最近一次通道A提交(unix ms);0→从未提交。 */
  last_delta_at: number
  /** 最近一次增量提交的请求数;未知→null。 */
  last_delta_requests?: number | null
  /** 监控启动以来记录的连续性缺口数。 */
  gap_count: number
  last_error?: string | null
}

/** 通道B状态(§七):终态请求明细写入 request_log/request_content。 */
export interface ChannelBStatusInfo {
  enabled: boolean
  /** 最近一次引擎轮询(unix ms);0→从未。 */
  last_poll_at: number
  /** 当前引擎实例已记录明细总数。 */
  recorded_total: number
  /** 当前自适应轮询间隔(秒);未知→0。 */
  adaptive_secs: number
  last_error?: string | null
}

/** 对账覆盖率(§六):同一窗口两条记账通道对比;coverage=B/A,
 *  分母不可靠(未对齐/缺日行/分母≤0)→null→UI「—」。 */
export interface ReconciliationCoverage {
  from_ms: number
  to_ms: number
  aligned: boolean
  channel_a_requests: number
  channel_a_input: number
  channel_a_output: number
  channel_a_cached: number
  channel_b_requests: number
  channel_b_input: number
  channel_b_output: number
  channel_b_cached: number
  requests_coverage: number | null
  input_coverage: number | null
  output_coverage: number | null
  cached_coverage: number | null
}

/** 结构化网络地址条目(internal/model NetAddress;§8)。 */
export interface NetAddress {
  /** loopback|lan_ipv4|ipv6|virtual|vpn。 */
  kind: string
  address: string
  /** http 访问 URL;监听配置不支持该地址族或 LAN 关闭→""(显示地址无链接)。 */
  url: string
  label?: string
  iface?: string
  virtual?: boolean
}

/** GET /api/v1/settings/network 响应(§八):异步网卡地址块。
 *  fetched_at=0→从未枚举(UI「获取中…」);refreshing=true→后台枚举中(UI 保持旧值并稍后重取)。 */
export interface SettingsNetworkResponse {
  demo_mode: boolean
  network: Settings['network']
  fetched_at: number
  refreshing: boolean
}

export interface Paged<T> {
  items: T[]
  total: number
  page: number
  page_size: number
}

export interface Settings {
  demo_mode: boolean
  engine: { type: 'basalt'; base_url: string; api_key_set: boolean; api_key_masked: string }
  collection: {
    engine_interval_ms: number
    hardware_interval_ms: number
    /** 槽位采集间隔(ms,250–60000;契约 §1/§5)。 */
    slots_interval_ms: number
    request_retention_days: number
    history_retention_days: number
  }
  network: {
    lan_enabled: boolean
    port: number
    bind_address: string
    local_urls: string[]
    lan_urls: string[]
    interfaces: { name: string; address: string; virtual: boolean }[]
    /** 结构化地址条目(§8;后端未上线→字段缺省)。 */
    addresses?: NetAddress[]
    /** 建议的局域网 IPv4 访问入口;不适用→null。 */
    recommended?: NetAddress | null
  }
  appearance: { theme: ThemeMode }
  /** 桌面行为(仅本机桌面端生效;远程只读)。 */
  desktop: {
    /** 关闭窗口时收起到托盘(默认 true)。 */
    close_to_tray: boolean
    /** 启动时最小化到托盘(默认 false)。 */
    start_minimized: boolean
  }
  about: { name: string; version: string; data_dir: string }
}

export interface SettingsPatch {
  /** 数据源切换(true=Basalt 演示,false=Basalt 真实[默认];契约 §1/§5)。 */
  demo_mode?: boolean
  engine?: { base_url?: string; api_key?: string }
  collection?: Partial<Settings['collection']>
  network?: { lan_enabled?: boolean; port?: number; bind_address?: string }
  appearance?: { theme?: ThemeMode }
  /** 桌面行为补丁(仅本机可写;远程含 desktop → 403 forbidden_remote)。 */
  desktop?: { close_to_tray?: boolean; start_minimized?: boolean }
}

export interface TestResult {
  ok: boolean
  reachable: boolean | null
  demo_mode: boolean
  message: string
  detail: { status?: string; model?: string; version?: string; capabilities?: string[] } | null
}

export interface UsageQuery {
  range: 'today' | 'yesterday' | '7d' | '30d' | 'custom'
  from?: string
  to?: string
}

export interface PagedQuery {
  page?: number
  page_size?: number
  sort?: string
  order?: 'asc' | 'desc'
}

/** GET /api/v1/usage/requests 查询参数(冻结文档 §6.2:新增 model、status 过滤)。 */
export interface UsageRequestsQuery extends PagedQuery {
  from?: string
  to?: string
  /** 按模型名过滤(精确匹配;空→全部)。 */
  model?: string
  /** 按状态过滤:completed|interrupted|failed(空→全部)。 */
  status?: 'completed' | 'interrupted' | 'failed' | ''
}
