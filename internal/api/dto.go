// Package api implements the REST endpoints of docs/api-contract.md §1.
// Response bodies follow the contract field-for-field; every read response
// carries demo_mode to identify the active data source.
package api

import (
	"encoding/json"
	"net/http"

	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// Error codes (contract header enum).
const (
	CodeBadRequest      = "bad_request"
	CodeNotFound        = "not_found"
	CodeInternal        = "internal"
	CodeForbiddenRemote = "forbidden_remote"
	CodeConfigInvalid   = "config_invalid"
	CodePortInUse       = "port_in_use"
	CodeEngineOffline   = "engine_offline"
)

// errorEnvelope is the single error shape: {"error":{"code","message"}}.
type errorEnvelope struct {
	Error errorDetail `json:"error"`
}

// PortInUseError reports a failed hot re-listen because the target address
// is already bound. server.Relisten returns it (wrapping
// the net.Listen error); putSettings maps it to HTTP 409 + code
// port_in_use and rolls the persisted network config back to the
// still-active listener. Defined HERE (not in server) because the api
// package must classify the error without importing server — the
// server → api dependency is one-directional.
type PortInUseError struct {
	// Addr is the address that could not be bound.
	Addr string
	// Err is the underlying net.Listen error.
	Err error
}

func (e *PortInUseError) Error() string { return "listen address already in use: " + e.Addr }

// Unwrap exposes the underlying net.Listen error (errors.Is/As chain).
func (e *PortInUseError) Unwrap() error { return e.Err }

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// WriteJSON writes v as an application/json; charset=utf-8 response.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v == nil {
		return
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// WriteError writes the contract error envelope.
func WriteError(w http.ResponseWriter, status int, code, message string) {
	WriteJSON(w, status, errorEnvelope{Error: errorDetail{Code: code, Message: message}})
}

// ---------------------------------------------------------------------------
// Response envelopes (contract §1). Field names are the TS field names.
// ---------------------------------------------------------------------------

type healthResponse struct {
	Status   string `json:"status"`
	Version  string `json:"version"`
	DemoMode bool   `json:"demo_mode"`
	// ServerTime 与 ServerToday 取自同一个 time.Now()：同一时刻渲染，
	// 二者永不矛盾（v1.0.2 契约 §4）。
	ServerTime int64 `json:"server_time"`
	// ServerToday 是主机本地时区的统计日（YYYY-MM-DD）——全项目统计日的
	// 唯一权威（v1.0.2 契约 §4）：前端跨天滑动、服务端日归属都以此为准。
	ServerToday string `json:"server_today"`
}

type overviewResponse struct {
	DemoMode       bool               `json:"demo_mode"`
	Engine         model.EngineStatus `json:"engine"`
	Today          model.TodayStats   `json:"today"`
	Live           model.LiveState    `json:"live"`
	UsageStartedAt int64              `json:"usage_started_at"`
	// —— low-interference "统计不完整" marker support ——
	// UsageCompleteness: today's accounting state (complete|partial|empty|
	// unknown); the UI shows the 统计不完整 badge unless complete/empty.
	UsageCompleteness string `json:"usage_completeness"`
	// TodayGaps: today's usage_gaps rows (empty array when none) — the badge
	// popover lists them as 缺口时间 without a second request.
	TodayGaps []model.UsageGap `json:"today_gaps"`
	// —— v1.0.5 契约 §7.3 错误语义（查询失败 ≠ 真实 0）——
	// AggregatesOK: 省略或 true = 本范围 Token 数字可信（零用量即真实 0）；
	// false = 两个权威来源（通道A日行 / 通道B聚合）都拿不到数字，本响应
	// 数字为降级结果——UI 应显示「暂不可用」或保留最后有效值+过期标记，
	// 不得把失败渲染成真实 0，也不得覆盖已确认历史（v1.0.5R2 §6 粒度：
	// 单一来源失败/局部日行缺口不降级，由 completeness 与 nil 字段承载）。
	// 指针 + omitempty：向前兼容（缺失即视为可信）。
	AggregatesOK *bool `json:"aggregates_ok,omitempty"`
}

type engineStatusResponse struct {
	DemoMode bool               `json:"demo_mode"`
	Engine   model.EngineStatus `json:"engine"`
}

type requestsResponse struct {
	DemoMode bool                `json:"demo_mode"`
	Items    []model.RequestInfo `json:"items"`
}

type throughputResponse struct {
	DemoMode bool                    `json:"demo_mode"`
	Window   string                  `json:"window"`
	Points   []model.ThroughputPoint `json:"points"`
}

type summaryResponse struct {
	DemoMode bool               `json:"demo_mode"`
	Summary  model.UsageSummary `json:"summary"`
	// AggregatesOK: v1.0.5 契约 §7.3 错误语义——省略或 true = 权威统计查询
	// 全部成功（零用量即真实 0）；false = 两个权威来源（通道A日行 /
	// 通道B聚合）都拿不到数字，summary 数字为降级结果，UI 显示「暂不可用」
	// 或保留最后有效值+过期标记，不得渲染成真实 0 / 覆盖已确认历史
	// （v1.0.5R2 §6 粒度裁定，与 overview 同语义）。指针 + omitempty：向前兼容。
	AggregatesOK *bool `json:"aggregates_ok,omitempty"`
}

type trendResponse struct {
	DemoMode    bool               `json:"demo_mode"`
	Granularity string             `json:"granularity"`
	Points      []model.TrendPoint `json:"points"`
}

type dailyPageResponse struct {
	DemoMode bool                         `json:"demo_mode"`
	Page     model.Paged[model.DailyStat] `json:"page"`
}

type requestLogPageResponse struct {
	DemoMode bool                              `json:"demo_mode"`
	Page     model.Paged[model.RequestLogItem] `json:"page"`
	// —— window-level accounting (independent of page filters) ——
	// Recorded: channel-B detail rows inside [from,to) (unfiltered window
	// count — the pager's total when no filter is active).
	Recorded *int64 `json:"recorded"`
	// Confirmable: channel-A confirmed request total for the SAME window.
	// nil = windows not aligned / channel A has no rows for the window
	// (never fabricate the denominator).
	Confirmable *int64 `json:"confirmable"`
}

// settingsNetworkResponse is GET /api/v1/settings/network:
// the async NIC-address block, separated from GET /api/v1/settings so the
// settings page renders ordinary configuration immediately and fetches
// addresses/latency without blocking. Manual refresh: ?refresh=1.
type settingsNetworkResponse struct {
	DemoMode bool                `json:"demo_mode"`
	Network  model.NetworkConfig `json:"network"`
	// FetchedAt: unix ms of the enumeration this payload was built from
	// (0 = never enumerated; the UI then shows "获取中…").
	FetchedAt int64 `json:"fetched_at"`
	// Refreshing: true while a background enumeration is in flight (the UI
	// keeps showing the stale payload and polls once more).
	Refreshing bool `json:"refreshing"`
}

// usageHourlyResponse is GET /api/v1/usage/hourly (freeze doc §6.2). The
// frontend (client.ts UsageHourlyResponse) accepts `buckets` (or a `points`
// alias); we emit `buckets`. Date echoes the requested (or defaulted) local day.
type usageHourlyResponse struct {
	DemoMode bool                 `json:"demo_mode"`
	Date     string               `json:"date"`
	Buckets  []model.HourlyBucket `json:"buckets"`
}

type systemResponse struct {
	DemoMode bool               `json:"demo_mode"`
	System   model.SystemStatus `json:"system"`
}

type systemHistoryResponse struct {
	DemoMode bool              `json:"demo_mode"`
	Metric   string            `json:"metric"`
	Window   string            `json:"window"`
	GPU      int               `json:"gpu"`
	Points   []model.HistPoint `json:"points"`
}

// systemReinitResponse is POST /api/v1/system/reinit (freeze §D11). ok=false
// with err!=nil means the re-init failed (detail in Status.Status.LastError);
// demo mode always answers ok=true with a nil Status (no hardware collector).
type systemReinitResponse struct {
	DemoMode bool                `json:"demo_mode"`
	OK       bool                `json:"ok"`
	Status   *model.SystemStatus `json:"status"`
}

type settingsResponse struct {
	Settings model.Settings `json:"settings"`
}

type settingsPutResponse struct {
	Settings        model.Settings `json:"settings"`
	RestartRequired bool           `json:"restart_required"`
	Note            string         `json:"note"`
}

type engineTestRequest struct {
	BaseURL string `json:"base_url"`
}

// ---------------------------------------------------------------------------
// usage_updated 事件（契约 §2，清理发布点 3）
//
// api.UsageUpdateFields / api.UsageBucketKey 是发布侧的入参类型：
// internal/usageevent.Notifier 直接实现下方的 UsageNotifier 接口（它导入
// 本包做字段转换），权威事件类型 model.UsageUpdatedEvent 由 SSE 侧消费。
// ---------------------------------------------------------------------------

// UsageBucketKey 是一个受影响的小时桶（本地自然日 + 小时 0-23）。
type UsageBucketKey struct {
	Day  string `json:"day"`
	Hour int    `json:"hour"`
}

// UsageUpdateFields 是 usage_updated 事件的负载（revision/updated_at 由
// internal/usageevent 自动填充，不在字段内）。
type UsageUpdateFields struct {
	// AffectedDates 受影响的本地自然日（YYYY-MM-DD，升序）。
	AffectedDates []string
	// Today 提交后的今日统计；nil = 不可得（JSON null）。
	Today *model.TodayStats
	// ChangedBuckets 变化的小时桶（可为空）。
	ChangedBuckets []UsageBucketKey
	// RequestHistoryChanged request_log 是否变化（明细表需要刷新）。
	RequestHistoryChanged bool
	// AggregatesChanged 本次提交是否改动 daily_usage/usage_hourly
	// （v1.0.2 契约 §2）：清理 history/all = true；requests-only = false。
	AggregatesChanged bool
	// Cleanup 本次提交来自清理事务（v1.0.2 §2 追加裁定）：清理发布点
	// （handlers_cleanup）恒 true；客户端据此强制全量重取。
	Cleanup bool
	// Completeness 今日完整性；空 = 省略。
	Completeness string
}

// UsageNotifier 在用量统计事务成功提交后发布 usage_updated（契约 §2）。
// 由 internal/usageevent.Notifier 实现；返回本次发布的 revision
// （0 = 未接监听器，未发布）。Deps.UsageNotifier 为 nil 时不发布。
type UsageNotifier interface {
	NotifyUsageUpdated(UsageUpdateFields) int64
}

// RevisionProvider 是 UsageNotifier 的可选扩展（v1.0.6 §2 同 revision 契约）：
// 当前已发布的最大 revision。overview 的已提交快照命中判定依赖它——
// internal/usageevent.Notifier 实现；测试桩可不实现（handler 按 0 处理，
// 快照恒走权威重建路径）。
type RevisionProvider interface {
	CurrentRevision() int64
}

// ---------------------------------------------------------------------------
// status 拆分（v1.0.6 契约 §3）：/usage/status 公开脱敏面 + /usage/diagnostics
// loopback-only 面。公开面不含绝对路径/schema/通道内部/引擎内部。
// ---------------------------------------------------------------------------

// UsageStatusPublicResponse 是 GET /api/v1/usage/status 的响应体
// （v1.0.6 契约 §3 公开脱敏面：所有调用方可读，远程不再 403）。
type UsageStatusPublicResponse struct {
	DemoMode bool `json:"demo_mode"`
	// Completeness 受监控时段（first_recorded→今日）总体完整性：
	// complete | partial | estimated_time | empty | unknown。
	Completeness string `json:"completeness"`
	// FirstRecordedAt 统计开始时间（unix ms；0 = 暂无记录）。
	// 与 overview.usage_started_at 同值（优先复用 overview 字段）。
	FirstRecordedAt int64                    `json:"first_recorded_at"`
	Retention       model.UsageRetentionInfo `json:"retention"`
	// TodayGaps 今日缺口明细（与 overview.today_gaps 同源同形状；无缺口=空数组）。
	TodayGaps []model.UsageGap `json:"today_gaps"`
	// RecentGaps 最近 50 条缺口明细（兼容字段：UsageDailyTable 现行消费）。
	RecentGaps []model.UsageGap `json:"recent_gaps"`
	// DailyGaps 按日缺口汇总（first_recorded→今日；仅 gap_count>0 或
	// completeness≠complete 的日子；供每日表缺口标记，前端按 date 匹配）。
	DailyGaps []DailyGapSummary `json:"daily_gaps"`
	// Counts 计数类（公开安全：不含路径/schema/内部标识）。
	Counts UsageCounts `json:"counts"`
	// Collector 采集器公开子集（engine_url/last_error 等内部字段在 diagnostics）。
	Collector model.CollectorStatusInfo `json:"collector"`
}

// DailyGapSummary 是一个有缺口的统计日的缺口汇总（/usage/status daily_gaps）。
type DailyGapSummary struct {
	Date         string `json:"date"`
	GapCount     int64  `json:"gap_count"`
	Completeness string `json:"completeness"`
}

// UsageCounts 是公开计数面（/usage/status counts）。
type UsageCounts struct {
	// RequestsConfirmed 通道A确认请求数 = Σdaily_usage.requests（快：PK 范围扫描）。
	RequestsConfirmed int64 `json:"requests_confirmed"`
	// DailyRows daily_usage 行数（= 有聚合记录的统计日数）。
	DailyRows int64 `json:"daily_rows"`
	// GapsRecorded usage_gaps 行数（小表 COUNT）。
	GapsRecorded int64 `json:"gaps_recorded"`
}

// cleanupPreviewResponse 是 GET /api/v1/usage/cleanup/preview 的响应体
// （契约 §3，字段逐一对应）。
type cleanupPreviewResponse struct {
	Type            string                `json:"type"`
	Scope           string                `json:"scope"`
	From            *string               `json:"from"`
	To              *string               `json:"to"`
	Estimated       storage.CleanupCounts `json:"estimated"`
	KeepsSummary    bool                  `json:"keeps_summary"`
	RebasesBaseline bool                  `json:"rebases_baseline"`
}

// cleanupResultResponse 是 POST /api/v1/usage/cleanup 的响应体（契约 §3）。
type cleanupResultResponse struct {
	OK              bool                  `json:"ok"`
	Deleted         storage.CleanupCounts `json:"deleted"`
	Revision        int64                 `json:"revision"`
	RebasesBaseline bool                  `json:"rebases_baseline"`
}
