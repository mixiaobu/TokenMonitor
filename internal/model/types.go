// Package model contains the domain types of TokenMonitor.
//
// Every struct here mirrors a TypeScript interface from docs/api-contract.md §0
// field-for-field (names, types, nullability). JSON tags are snake_case and
// must never diverge from the contract.
package model

// Phase is the lifecycle phase of an inference request (contract: Phase).
type Phase string

// Phase enum values.
const (
	PhaseWaiting      Phase = "waiting"
	PhasePrefill      Phase = "prefill"
	PhaseDecoding     Phase = "decoding"
	PhaseCompleted    Phase = "completed"
	PhaseDisconnected Phase = "disconnected"
	PhaseUnavailable  Phase = "unavailable"
)

// EngineStatus mirrors contract §0 EngineStatus.
type EngineStatus struct {
	Online       bool         `json:"online"`
	Name         string       `json:"name"`
	Model        *string      `json:"model"`
	Version      *string      `json:"version"`
	MaxContext   *int64       `json:"max_context"`
	UptimeS      *float64     `json:"uptime_s"`
	StartedAt    *int64       `json:"started_at"`
	Concurrency  *Concurrency `json:"concurrency"`
	KV           *KVStatus    `json:"kv"`
	OfflineSince *int64       `json:"offline_since"`
	LastError    *string      `json:"last_error"`
	// Phase 2 Basalt engine info — all nullable: null when the engine does
	// not report the field. NEVER filled from reference configuration.
	LapilliVersion *string `json:"lapilli_version"` // engine.lapilli (e.g. "0.17.0")
	Quant          *string `json:"quant"`           // engine.quant (e.g. "NVFP4")
	KVType         *string `json:"kv_type"`         // engine.kv (e.g. "int8")
	BatchSlots     *int    `json:"batch_slots"`     // engine.batch_slots (total slots)
	InstanceSince  *int64  `json:"instance_since"`  // totals.since (unix s): engine instance anchor — a change means the engine restarted
	Commit         *string `json:"commit"`          // engine.commit (source identity)
	Preempted      *int64  `json:"preempted"`       // cumulative preemptions since engine start
}

// Concurrency mirrors contract §0 EngineStatus.concurrency.
type Concurrency struct {
	Running int `json:"running"`
	Slots   int `json:"slots"`
	Queued  int `json:"queued"`
}

// KVStatus mirrors contract §0 EngineStatus.kv.
type KVStatus struct {
	Used     int64  `json:"used"`
	Capacity *int64 `json:"capacity"`
}

// RequestInfo mirrors contract §0 RequestInfo.
type RequestInfo struct {
	ID           string   `json:"id"`
	Phase        Phase    `json:"phase"`
	Model        string   `json:"model"`
	InputTokens  int64    `json:"input_tokens"`
	OutputTokens int64    `json:"output_tokens"`
	CachedTokens int64    `json:"cached_tokens"`
	DecodeTokS   *float64 `json:"decode_tok_s"`
	ElapsedMs    int64    `json:"elapsed_ms"`
	StartedAt    int64    `json:"started_at"`
	FinishedAt   *int64   `json:"finished_at"`
	FinishReason *string  `json:"finish_reason"`
	// Phase 2 Basalt request details — all nullable: null when the engine
	// does not report the value (e.g. no speculative decoding configured).
	SlotID        *int     `json:"slot_id"`        // serving slot number
	FirstTokenMs  *float64 `json:"first_token_ms"` // ttft (ms)
	PrefillMs     *float64 `json:"prefill_ms"`     // prompt processing time (ms)
	QueueMs       *float64 `json:"queue_ms"`       // queue wait time (ms), null when not reported
	DraftOffered  *int64   `json:"draft_offered"`  // speculative candidates offered
	DraftAccepted *int64   `json:"draft_accepted"` // speculative candidates accepted (semantics per adapter doc — NOT assumed to be user-visible output)
}

// GPUStatus mirrors contract §0 GPUStatus.
type GPUStatus struct {
	Index        int      `json:"index"`
	Name         *string  `json:"name"`
	Util         *float64 `json:"util"`
	MemUsedMB    *float64 `json:"mem_used_mb"`
	MemTotalMB   *float64 `json:"mem_total_mb"`
	TempC        *float64 `json:"temp_c"`
	CoreClockMHZ *float64 `json:"core_clock_mhz"`
	MemClockMHZ  *float64 `json:"mem_clock_mhz"`
	FanPercent   *float64 `json:"fan_percent"`
	PowerW       *float64 `json:"power_w"`
	// Phase 4 (freeze §D3) — additive, all nullable. Identity/static fields
	// are cached at enumeration; dynamic fields are per-sample (null when the
	// sensor is absent or errored — never 0-filled).
	UUID          *string  `json:"uuid"`           // stable NVML device identity (primary key for history)
	PciBusID      *string  `json:"pci_bus_id"`     // e.g. "00000000:3B:00.0"
	DriverVersion *string  `json:"driver_version"` // e.g. "582.99"
	DriverMode    *string  `json:"driver_mode"`    // "TCC" | "WDDM" | null
	MemFreeMB     *float64 `json:"mem_free_mb"`    // = total - used (freeze §D9)
	MemPercent    *float64 `json:"mem_percent"`    // capacity used/total ×100 (NOT bandwidth)
	MemUtil       *float64 `json:"mem_util"`       // memory-bandwidth ACTIVITY % (NVML utilization.memory) — distinct from MemPercent
	PerfState     *string  `json:"perf_state"`     // "P0".."P12" | null
	Error         *string  `json:"error"`          // per-device error state (null when healthy)
}

// CPUStatus mirrors contract §0 CPUStatus.
type CPUStatus struct {
	Name    *string  `json:"name"`
	Cores   *int     `json:"cores"`
	Threads *int     `json:"threads"`
	Percent *float64 `json:"percent"`
	// Sockets = physical processor packages (Phase 4 freeze §D3). This box is
	// dual-socket (2× Xeon 8168), so 48 cores / 96 threads span 2 sockets.
	Sockets *int `json:"sockets"`
}

// MemStatus mirrors contract §0 MemStatus.
type MemStatus struct {
	TotalMB     *float64 `json:"total_mb"`
	UsedMB      *float64 `json:"used_mb"`
	AvailableMB *float64 `json:"available_mb"`
	Percent     *float64 `json:"percent"`
}

// SystemStatus mirrors contract §0 SystemStatus.
type SystemStatus struct {
	GPUs        []GPUStatus `json:"gpus"`
	CPU         CPUStatus   `json:"cpu"`
	Mem         MemStatus   `json:"mem"`
	CollectedAt int64       `json:"collected_at"`
	// Status describes the local hardware collector's health (Phase 4 freeze
	// §D3). Nil in demo mode (mock collector) — the UI then shows no status
	// banner. In real mode it reports per-subsystem availability + errors.
	Status *HardwareStatusInfo `json:"status,omitempty"`
}

// HardwareStatusInfo is the Phase 4 hardware-collector health block
// (freeze §D3). Every subsystem is independently nullable so the UI can show
// "GPU unavailable / CPU ok / memory ok" without guessing. NVMLAvailable=false
// means the GPU list is empty (not zero-valued) and the UI offers re-detect.
type HardwareStatusInfo struct {
	NVMLAvailable bool    `json:"nvml_available"` // true once nvmlInit succeeded
	CPUOK         bool    `json:"cpu_ok"`         // CPU subsystem sampled without error
	MemOK         bool    `json:"mem_ok"`         // memory subsystem sampled without error
	LastError     *string `json:"last_error"`     // most recent subsystem error (null when none)
	IntervalMS    int     `json:"interval_ms"`    // current hardware collection interval
	StartedAt     int64   `json:"started_at"`     // unix ms of collector start (0 before first sample)
	LastSampleAt  int64   `json:"last_sample_at"` // unix ms of the most recent successful sample
	Samples       int64   `json:"samples"`        // successful samples since start
}

// TodayStats mirrors contract §0 TodayStats.
type TodayStats struct {
	TotalTokens  int64 `json:"total_tokens"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	CachedTokens int64 `json:"cached_tokens"`
	RequestCount int64 `json:"request_count"`
	// AvgDecodeTokS is the WEIGHTED average decode speed
	// (Σoutput / Σdecode_time over rows with valid timing); nil when no
	// row has a valid decode sample (freeze doc §3.3 — never 0-filled).
	AvgDecodeTokS *float64 `json:"avg_decode_tok_s"`
}

// UsageBucketKey identifies one usage_hourly bucket: a local calendar day
// (YYYY-MM-DD) and local hour (0-23).
type UsageBucketKey struct {
	Day  string `json:"day"`
	Hour int    `json:"hour"`
}

// UsageUpdatedEvent is the SSE usage_updated payload (v1.0.1 contract §2):
// published after a statistics transaction commits, so clients can refresh
// exactly what changed without re-polling.
type UsageUpdatedEvent struct {
	// Revision is a process-local monotonically increasing counter (from 1),
	// atomically assigned by internal/usageevent. Clients apply an event only
	// when revision exceeds the highest they applied; the SSE hello frame's
	// usage_revision is the reconnect baseline.
	Revision int64 `json:"revision"`
	// FromRevision is the SMALLEST revision this frame covers (v1.0.2 §2).
	// A passthrough single event carries FromRevision == Revision. The SSE
	// hub's coalescing slot keeps coveredFrom: a next frame with
	// Revision == covered-to+1 extends coverage, otherwise coveredFrom RESETS
	// to that frame's revision — a real gap is never faked into continuity
	// by min/max. Clients compare it against their applied revision to tell
	// "merged, contiguous" from "frames actually lost".
	FromRevision int64 `json:"from_revision"`
	// UpdatedAt is the commit-completion instant in unix ms.
	UpdatedAt             int64            `json:"updated_at"`
	AffectedDates         []string         `json:"affected_dates"`
	Today                 *TodayStats      `json:"today"` // nil = unavailable
	ChangedBuckets        []UsageBucketKey `json:"changed_buckets"`
	RequestHistoryChanged bool             `json:"request_history_changed"`
	// AggregatesChanged reports whether the commit(s) behind this frame
	// modified daily_usage/usage_hourly (v1.0.2 §2): channel-A delta commits
	// and cleanup history/all = true; detail-only commits (channel-B rows,
	// cleanup requests-only) = false. Clients use it to skip aggregate
	// refreshes when only request_log moved. A coalesced frame is true when
	// ANY absorbed frame changed aggregates (OR).
	AggregatesChanged bool `json:"aggregates_changed"`
	// Cleanup marks the frame as originating from a cleanup commit (v1.0.2
	// §2 追加裁定): a cleanup transaction deletes request_log/aggregate rows,
	// which affected_dates alone cannot distinguish from ordinary channel
	// commits. Clients use it to force a full re-fetch regardless of the
	// current page/sort (已删记录不得继续显示). false carries no information
	// and is omitted; a coalesced frame is true when ANY absorbed frame was
	// a cleanup (OR, same policy as aggregates_changed).
	Cleanup bool `json:"cleanup,omitempty"`
	// Completeness is today's daily_usage completeness (complete | partial |
	// estimated_time); omitted when unavailable.
	Completeness string `json:"completeness,omitempty"`
}

// LiveState mirrors contract §0 LiveState.
type LiveState struct {
	State       Phase    `json:"state"`
	DecodeTokS  *float64 `json:"decode_tok_s"`
	PrefillTokS *float64 `json:"prefill_tok_s"`
	Queued      *int     `json:"queued"` // phase 2: live.queued (null when not reported)
}

// Overview mirrors contract §0 Overview.
type Overview struct {
	DemoMode bool         `json:"demo_mode"`
	Engine   EngineStatus `json:"engine"`
	Today    TodayStats   `json:"today"`
	Live     LiveState    `json:"live"`
}

// ThroughputPoint mirrors contract §0 ThroughputPoint.
type ThroughputPoint struct {
	TS          int64    `json:"ts"`
	DecodeTokS  *float64 `json:"decode_tok_s"`
	PrefillTokS *float64 `json:"prefill_tok_s"`
}

// ThroughputEvent is the SSE "throughput" event payload (v1.0.3 契约 §2):
// the ring point fields stay at the top level unchanged, plus the tick's
// real sampling time and the collector's corrected live snapshot. B consumes
// it in one frame: append the ring point + write store.live + set
// lastLiveSampleAt from SampledAt.
type ThroughputEvent struct {
	TS          int64    `json:"ts"`
	DecodeTokS  *float64 `json:"decode_tok_s"`
	PrefillTokS *float64 `json:"prefill_tok_s"`
	// SampledAt is the unix ms instant this tick's sampling COMPLETED — the
	// real sample time (never a heartbeat, never interpolated); identical to
	// TS by construction (the ring point timestamp IS the sample time).
	SampledAt int64 `json:"sampled_at"`
	// ProcessedAt 是后端 tick 处理完成时刻（unix ms，v1.0.5R2 §2.5 延迟链）：
	// 环点入环 + live 快照构建完成后、事件发射时取真实墙钟。ProcessedAt −
	// SampledAt = 后端处理耗时；SSE 发送时刻由 server 域承载（hub 发送侧）。
	// 恒 ≥ SampledAt。
	ProcessedAt int64        `json:"processed_at"`
	Live        LiveSnapshot `json:"live"`
}

// LiveSnapshot is the collector's liveStateLocked-corrected snapshot carried
// inside every throughput event (v1.0.3 契约 §2). Semantics (contract §2/§5):
// online-confirmed idle → DecodeTokS 0 (label 空闲); prefill-only → 0 with
// State prefill + the real prefill value; offline / data-missing → nil (—,
// never a fabricated idle).
type LiveSnapshot struct {
	State       Phase    `json:"state"`
	DecodeTokS  *float64 `json:"decode_tok_s"`
	PrefillTokS *float64 `json:"prefill_tok_s"`
	// Queued / Running are nullable: null = not reported / unsupported
	// (live.queued / engine.running anchors), never a fabricated 0.
	Queued  *int `json:"queued"`
	Running *int `json:"running"`
}

// HistPoint is one point of a system-history series (contract §1
// GET /api/v1/system/history: points:[{ts,value}]; value may be null).
type HistPoint struct {
	TS    int64    `json:"ts"`
	Value *float64 `json:"value"`
}

// UsageSummary mirrors contract §0 UsageSummary.
type UsageSummary struct {
	Range          string  `json:"range"`
	From           string  `json:"from"`
	To             string  `json:"to"`
	TotalTokens    int64   `json:"total_tokens"`
	InputTokens    int64   `json:"input_tokens"`
	OutputTokens   int64   `json:"output_tokens"`
	CachedTokens   int64   `json:"cached_tokens"`
	RequestCount   int64   `json:"request_count"`
	DailyAvgTokens float64 `json:"daily_avg_tokens"`
	// AvgDecodeTokS: 加权平均生成速率（freeze doc §3.3）。v1.0.5 契约 §7.3
	// 起权威来源 = 持久聚合（usage_hourly Σoutput/Σdecode_ms），与每日表
	// avg_decode_tok_s 同口径；nil = 窗口内无有效解码样本（暂不可用，非 0）。
	AvgDecodeTokS *float64 `json:"avg_decode_tok_s"`
	// CacheHitRate = Σcached / Σinput; nil when Σinput == 0.
	CacheHitRate *float64 `json:"cache_hit_rate"`
	// DecodeSampleCount = 贡献 AvgDecodeTokS 的小时桶数（decode_ms > 0 的
	// usage_hourly 桶；v1.0.5 契约 §7.3 持久聚合口径）。
	DecodeSampleCount int64 `json:"decode_sample_count"`
	// FirstRecordedAt = ms of the earliest request_log row (0 when empty);
	// the UI explains "usage recorded since …" with it (freeze doc §5.2).
	FirstRecordedAt int64 `json:"first_recorded_at"`
	// Completeness of the range: complete | partial | empty.
	Completeness string `json:"completeness"`
	// PrefillTokens = Σ(prompt − cached) over the range, derived from the
	// same channel-A snapshot as the token columns (PHASE3.5 §七). nil when
	// the range predates prefill tracking (daily_usage.prefill_tokens NULL)
	// — the UI renders "—" instead of 0.
	PrefillTokens *int64 `json:"prefill_tokens"`
}

// TrendPoint mirrors contract §0 TrendPoint.
type TrendPoint struct {
	TS           int64 `json:"ts"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	// CachedTokens = Σcached in the bucket (subset of input, never stacked
	// separately on the chart — shown as a tooltip row only).
	CachedTokens int64 `json:"cached_tokens"`
	// TotalTokens = input + output (tooltip 总用量;cached ⊆ input 不重复计入).
	TotalTokens int64 `json:"total_tokens"`
	// Requests = request-detail rows counted into the bucket.
	Requests int64 `json:"requests"`
}

// DailyStat mirrors contract §0 DailyStat.
type DailyStat struct {
	Date         string `json:"date"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	CachedTokens int64  `json:"cached_tokens"`
	TotalTokens  int64  `json:"total_tokens"`
	Requests     int64  `json:"requests"`
	// AvgDecodeTokS: weighted per-day average; nil = no valid decode samples.
	AvgDecodeTokS *float64 `json:"avg_decode_tok_s"`
	CacheHitRate  *float64 `json:"cache_hit_rate"`
	// Completeness: complete | partial | empty (freeze doc §5.2).
	Completeness string `json:"completeness"`
	GapCount     int64  `json:"gap_count"`
	// PrefillTokens: daily_usage.prefill_tokens (v3 column); nil = day
	// predates prefill tracking (NULL stored) — never render as 0.
	PrefillTokens *int64 `json:"prefill_tokens"`
}

// RequestLogItem mirrors contract §0 RequestLogItem.
type RequestLogItem struct {
	ID           string   `json:"id"`
	StartedAt    int64    `json:"started_at"`
	Model        string   `json:"model"`
	Status       string   `json:"status"` // completed | interrupted | failed
	InputTokens  int64    `json:"input_tokens"`
	OutputTokens int64    `json:"output_tokens"`
	CachedTokens int64    `json:"cached_tokens"`
	TotalTokens  int64    `json:"total_tokens"`
	DurationMs   int64    `json:"duration_ms"`
	DecodeTokS   *float64 `json:"decode_tok_s"`
	// TTFTMs: time-to-first-token in ms; nil when the engine did not report it.
	TTFTMs *float64 `json:"ttft_ms"`
	// PrefillTokens: request_log.prefill_tokens (v3 derived column);
	// nil = row predates prefill tracking — never render as 0.
	PrefillTokens *int64 `json:"prefill_tokens"`
}

// ---------------------------------------------------------------------------
// Phase 3 usage-accounting types (freeze doc PHASE3-ACCOUNTING-FREEZE.md §6.4)
// ---------------------------------------------------------------------------

// HourlyBucket is one local-day+hour rollup row (usage_hourly table).
type HourlyBucket struct {
	Day          string `json:"day"`
	Hour         int    `json:"hour"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	CachedTokens int64  `json:"cached_tokens"`
	TotalTokens  int64  `json:"total_tokens"`
	Requests     int64  `json:"requests"`
	DecodeMs     int64  `json:"decode_ms"`
	// Completeness: complete | partial | empty.
	Completeness string `json:"completeness"`
	// PrefillTokens: usage_hourly.prefill_tokens (v3 column); nil = bucket
	// predates prefill tracking (NULL stored) — never render as 0.
	PrefillTokens *int64 `json:"prefill_tokens"`
}

// UsageGap records an accounting coverage gap (freeze doc §4/§5.1).
type UsageGap struct {
	ID int64 `json:"id"`
	// Kind: monitor_restart | engine_restart | ring_overflow | counter_reset |
	// timer_miss | unattributed.
	Kind             string `json:"kind"`
	InstanceID       string `json:"instance_id"`
	Day              string `json:"day"`
	StartTS          int64  `json:"start_ts"`
	EndTS            int64  `json:"end_ts"`
	AffectedEstimate int64  `json:"affected_estimate"`
	Note             string `json:"note"`
	RecordedAt       int64  `json:"recorded_at"`
}

// EngineInstanceInfo identifies one engine process lifetime (freeze doc §4.1).
type EngineInstanceInfo struct {
	InstanceID                string `json:"instance_id"`
	EngineSince               int64  `json:"engine_since"`
	Commit                    string `json:"commit"`
	Started                   int64  `json:"started"`
	FirstSeenAt               int64  `json:"first_seen_at"`
	LastSeenAt                int64  `json:"last_seen_at"`
	TotalsRequestsAtFirstSeen int64  `json:"totals_requests_at_first_seen"`
	RestartCount              int    `json:"restart_count"`
}

// CollectorStatusInfo describes the running collector (freeze doc §6.2).
type CollectorStatusInfo struct {
	Mode              string  `json:"mode"` // demo | real (frontend vocabulary; collector internals are basalt/mock)
	EngineURL         string  `json:"engine_url"`
	Connected         bool    `json:"connected"`
	LastPollAt        int64   `json:"last_poll_at"`
	LastMetricsAt     int64   `json:"last_metrics_at"`
	LastError         *string `json:"last_error"`
	MetricsIntervalMS int     `json:"metrics_interval_ms"`
	SlotsIntervalMS   int     `json:"slots_interval_ms"`
}

// UsageStatusResponse is GET /api/v1/usage/status (freeze doc §6.2).
type UsageStatusResponse struct {
	DataDir         string                `json:"data_dir"`
	MonitorDB       string                `json:"monitor_db"`
	MockDB          string                `json:"mock_db"`
	DemoMode        bool                  `json:"demo_mode"`
	SchemaVersion   int                   `json:"schema_version"`
	Collector       CollectorStatusInfo   `json:"collector"`
	FirstRecordedAt int64                 `json:"first_recorded_at"`
	Retention       UsageRetentionInfo    `json:"retention"`
	RecentGaps      []UsageGap            `json:"recent_gaps"`
	Engine          *EngineCumulativeInfo `json:"engine"`
	// —— PHASE3.5 §七 additions (all optional-consumption; older frontends
	// ignore them) ——
	// ChannelA/ChannelB: dual-channel pipeline status. Filled from the
	// collector's optional ChannelAStatus()/ChannelBStatus() providers when
	// implemented; otherwise derived from storage (checkpoints / request_log)
	// so the fields are always present.
	ChannelA ChannelAStatusInfo `json:"channel_a"`
	ChannelB ChannelBStatusInfo `json:"channel_b"`
	// Completeness: overall accounting state of the monitored span:
	// complete | partial | empty | unknown (unknown = no data source to
	// judge from, e.g. brand-new install before first record).
	Completeness string `json:"completeness"`
	// Reconciliation: channel-B detail vs channel-A confirmed totals for the
	// monitored span (same window). nil = denominator unreliable or window
	// not aligned (PHASE3.5 §六) — never a fabricated 100%.
	Reconciliation *ReconciliationCoverage `json:"reconciliation"`
}

// ChannelAStatusInfo describes channel A (cumulative-counter delta driven
// aggregation into daily_usage/usage_hourly; PHASE3.5 §一/§三). The Basalt
// collector fills it via the optional ChannelAStatusProvider interface; the
// API layer falls back to storage-derived values when the collector does not
// implement it, so the JSON block is always present.
type ChannelAStatusInfo struct {
	// Enabled: channel A is actively committing deltas (real mode with an
	// observed engine, or demo mode where the mock drives the aggregates).
	Enabled bool `json:"enabled"`
	// LastDeltaAt: unix ms of the last successful channel-A commit
	// (collector_checkpoints.updated_at); 0 = never committed.
	LastDeltaAt int64 `json:"last_delta_at"`
	// LastDeltaRequests: requests added by the most recent delta commit
	// (negative/zero deltas are reset events, not commits). nil = unknown.
	LastDeltaRequests *int64 `json:"last_delta_requests"`
	// GapCount: continuity-breaking gaps recorded since monitor start
	// (counter_reset / engine_restart / instance_change / timer_miss).
	GapCount int64 `json:"gap_count"`
	// LastError: most recent channel-A error (null = none).
	LastError *string `json:"last_error"`
}

// ChannelBStatusInfo describes channel B (terminal-state request detail
// written to request_log/request_content; PHASE3.5 §一/§四). Filled from the
// collector's optional ChannelBStatusProvider when implemented; otherwise
// storage/collector-status derived.
type ChannelBStatusInfo struct {
	// Enabled: channel B is actively polling/recording (engine connected,
	// or demo mode).
	Enabled bool `json:"enabled"`
	// LastPollAt: unix ms of the last engine poll; 0 = never.
	LastPollAt int64 `json:"last_poll_at"`
	// RecordedTotal: request_log rows recorded for the current engine
	// instance (CountRequestsByInstance); 0 when no instance observed.
	RecordedTotal int64 `json:"recorded_total"`
	// AdaptiveSecs: current adaptive poll interval in seconds (active 3s /
	// quiet 30s / idle 120s ladder, PHASE3.5 §四); 0 = unknown (collector
	// does not report it).
	AdaptiveSecs int `json:"adaptive_secs"`
	// LastError: most recent channel-B error (null = none).
	LastError *string `json:"last_error"`
}

// ReconciliationCoverage pairs the two accounting channels over ONE window
// (PHASE3.5 §六): channel B = request_log detail sums (numerator), channel A
// = daily_usage confirmed rows (denominator). Coverage = B/A per metric;
// nil coverage means the denominator is unreliable (unaligned window,
// missing daily rows, or zero denominator) — the UI must render "—" there,
// never 0% or 100%.
type ReconciliationCoverage struct {
	FromMS int64 `json:"from_ms"`
	ToMS   int64 `json:"to_ms"`
	// Aligned=false when the window is not local-midnight aligned or some
	// covered day has no daily_usage row; all coverage fields are then nil.
	Aligned bool `json:"aligned"`
	// Denominator: channel A (daily_usage rows within the window).
	ChannelARequests int64 `json:"channel_a_requests"`
	ChannelAInput    int64 `json:"channel_a_input"`
	ChannelAOutput   int64 `json:"channel_a_output"`
	ChannelACached   int64 `json:"channel_a_cached"`
	// Numerator: channel B (request_log Aggregate over the same window).
	ChannelBRequests int64 `json:"channel_b_requests"`
	ChannelBInput    int64 `json:"channel_b_input"`
	ChannelBOutput   int64 `json:"channel_b_output"`
	ChannelBCached   int64 `json:"channel_b_cached"`
	// Coverage = B/A per metric; nil when denominator ≤0 or !Aligned.
	RequestsCoverage *float64 `json:"requests_coverage"`
	InputCoverage    *float64 `json:"input_coverage"`
	OutputCoverage   *float64 `json:"output_coverage"`
	CachedCoverage   *float64 `json:"cached_coverage"`
}

// UsageRetentionInfo reports the retention configuration (freeze doc §5.3).
type UsageRetentionInfo struct {
	RequestDays int `json:"request_days"`
	HistoryDays int `json:"history_days"`
}

// EngineCumulativeInfo pairs the engine's own lifetime counters with the
// monitor's recorded window so the UI can explain the difference
// (freeze doc §4.3).
type EngineCumulativeInfo struct {
	InstanceID string `json:"instance_id"`
	Since      int64  `json:"since"`
	Commit     string `json:"commit"`
	// Started reports whether the engine is CURRENTLY online (frontend
	// renders "引擎当前未运行" only when false). The server-process start
	// timestamp lives in the instance_id's third segment, not here.
	Started          bool  `json:"started"`
	TotalsRequests   int64 `json:"totals_requests"`
	TotalsPrompt     int64 `json:"totals_prompt"`
	TotalsCached     int64 `json:"totals_cached"`
	TotalsWritten    int64 `json:"totals_written"`
	RecordedRequests int64 `json:"recorded_requests"`
	RecordedSince    int64 `json:"recorded_since"`
}

// Paged mirrors contract §0 Paged<T>.
type Paged[T any] struct {
	Items    []T   `json:"items"`
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
}

// Settings mirrors contract §0 Settings.
type Settings struct {
	DemoMode   bool             `json:"demo_mode"`
	Engine     EngineSettings   `json:"engine"`
	Collection CollectionConfig `json:"collection"`
	Network    NetworkConfig    `json:"network"`
	Appearance AppearanceConfig `json:"appearance"`
	Desktop    DesktopConfig    `json:"desktop"`
	About      AboutInfo        `json:"about"`
}

// EngineSettings mirrors contract §0 Settings.engine.
type EngineSettings struct {
	Type         string `json:"type"` // engine type; "basalt" (demo-vs-real data source is Settings.DemoMode)
	BaseURL      string `json:"base_url"`
	APIKeySet    bool   `json:"api_key_set"`
	APIKeyMasked string `json:"api_key_masked"`
}

// CollectionConfig mirrors contract §0 Settings.collection.
type CollectionConfig struct {
	EngineIntervalMS     int `json:"engine_interval_ms"`
	HardwareIntervalMS   int `json:"hardware_interval_ms"`
	SlotsIntervalMS      int `json:"slots_interval_ms"` // phase 2: active-slot polling interval (basalt mode)
	RequestRetentionDays int `json:"request_retention_days"`
	HistoryRetentionDays int `json:"history_retention_days"`
}

// NetworkConfig mirrors contract §0 Settings.network.
type NetworkConfig struct {
	LANEnabled  bool         `json:"lan_enabled"`
	Port        int          `json:"port"`
	BindAddress string       `json:"bind_address"`
	LocalURLs   []string     `json:"local_urls"`
	LanURLs     []string     `json:"lan_urls"`
	Interfaces  []NetIface   `json:"interfaces"`
	Addresses   []NetAddress `json:"addresses"`
	// Recommended is the suggested LAN IPv4 access entry (nil when no
	// suitable address exists, e.g. LAN disabled or no physical NIC IP).
	Recommended *NetAddress `json:"recommended"`
}

// NetIface mirrors contract §0 Settings.network.interfaces item.
type NetIface struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	Virtual bool   `json:"virtual"`
}

// NetAddress is a structured network address entry (phase 1.5 settings §8):
// Kind classifies the address (loopback | lan_ipv4 | ipv6 | virtual | vpn),
// URL is the http access URL — "" when the listen configuration does not
// support the address family or LAN access is off (address shown without a
// link), Label/Iface name the owning interface.
type NetAddress struct {
	Kind    string `json:"kind"`
	Address string `json:"address"`
	URL     string `json:"url"`
	Label   string `json:"label"`
	Iface   string `json:"iface"`
	Virtual bool   `json:"virtual"`
}

// AppearanceConfig mirrors contract §0 Settings.appearance.
type AppearanceConfig struct {
	Theme string `json:"theme"` // light | dark | system
}

// DesktopConfig mirrors contract §0 Settings.desktop (桌面行为,仅本机桌面端
// 生效;远程网页客户端只读)。
type DesktopConfig struct {
	// CloseToTray:关闭窗口时收起到托盘而非退出(默认 true)。
	CloseToTray bool `json:"close_to_tray"`
	// StartMinimized:启动时最小化到托盘(默认 false)。
	StartMinimized bool `json:"start_minimized"`
}

// AboutInfo mirrors contract §0 Settings.about.
type AboutInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	DataDir string `json:"data_dir"`
}

// SettingsPatch mirrors contract §0 SettingsPatch (nil = leave unchanged).
type SettingsPatch struct {
	// DemoMode switches the data source (phase 2): true = demo data,
	// false = real Basalt engine. nil = leave unchanged. Switching rebuilds
	// the collector; only loopback clients may change it (server-enforced).
	DemoMode   *bool               `json:"demo_mode,omitempty"`
	Engine     *PatchEngine        `json:"engine,omitempty"`
	Collection *PatchCollection    `json:"collection,omitempty"`
	Network    *PatchNetwork       `json:"network,omitempty"`
	Appearance *PatchAppearance    `json:"appearance,omitempty"`
	Desktop    *DesktopPatchConfig `json:"desktop,omitempty"`
}

// PatchEngine mirrors contract §0 SettingsPatch.engine.
type PatchEngine struct {
	BaseURL *string `json:"base_url,omitempty"`
	APIKey  *string `json:"api_key,omitempty"` // "" clears the key
}

// PatchCollection mirrors contract §0 SettingsPatch.collection.
type PatchCollection struct {
	EngineIntervalMS     *int `json:"engine_interval_ms,omitempty"`
	HardwareIntervalMS   *int `json:"hardware_interval_ms,omitempty"`
	SlotsIntervalMS      *int `json:"slots_interval_ms,omitempty"`
	RequestRetentionDays *int `json:"request_retention_days,omitempty"`
	HistoryRetentionDays *int `json:"history_retention_days,omitempty"`
}

// PatchNetwork mirrors contract §0 SettingsPatch.network.
type PatchNetwork struct {
	LANEnabled  *bool   `json:"lan_enabled,omitempty"`
	Port        *int    `json:"port,omitempty"`
	BindAddress *string `json:"bind_address,omitempty"`
}

// PatchAppearance mirrors contract §0 SettingsPatch.appearance.
type PatchAppearance struct {
	Theme *string `json:"theme,omitempty"`
}

// DesktopPatchConfig mirrors contract §0 SettingsPatch.desktop(nil = 不变;
// 仅本机桌面端可写,远程补丁含 desktop → 403 forbidden_remote)。
type DesktopPatchConfig struct {
	CloseToTray    *bool `json:"close_to_tray,omitempty"`
	StartMinimized *bool `json:"start_minimized,omitempty"`
}

// TestResult mirrors contract §0 TestResult.
type TestResult struct {
	OK        bool        `json:"ok"`
	Reachable *bool       `json:"reachable"`
	DemoMode  bool        `json:"demo_mode"`
	Message   string      `json:"message"`
	Detail    *TestDetail `json:"detail"`
}

// TestDetail mirrors contract §0 TestResult.detail.
type TestDetail struct {
	Status  string `json:"status,omitempty"`
	Model   string `json:"model,omitempty"`
	Version string `json:"version,omitempty"`
	// Phase 2: which monitoring capabilities the engine actually serves
	// (e.g. ["health","models","metrics","slots","status"]). Empty/omitted
	// in demo mode.
	Capabilities []string `json:"capabilities,omitempty"`
}

// Helpers for nullable fields.

// F64 returns a pointer to v.
func F64(v float64) *float64 { return &v }

// I64 returns a pointer to v.
func I64(v int64) *int64 { return &v }

// I returns a pointer to v.
func I(v int) *int { return &v }

// S returns a pointer to v.
func S(v string) *string { return &v }

// B returns a pointer to v.
func B(v bool) *bool { return &v }

// DerefF64 dereferences a nullable float, returning 0 for nil.
func DerefF64(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

// DerefI64 dereferences a nullable int64, returning 0 for nil.
func DerefI64(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}
