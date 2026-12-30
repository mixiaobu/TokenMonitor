// Package api implements the REST endpoints of docs/api-contract.md §1.
// Response bodies follow the contract field-for-field; every read response
// carries demo_mode (phase 1 is entirely mock data).
package api

import (
	"encoding/json"
	"net/http"

	"tokenmonitor/internal/model"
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
// is already bound (phase 5 task 4). server.Relisten returns it (wrapping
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
	Status     string `json:"status"`
	Version    string `json:"version"`
	DemoMode   bool   `json:"demo_mode"`
	ServerTime int64  `json:"server_time"`
}

type overviewResponse struct {
	DemoMode       bool               `json:"demo_mode"`
	Engine         model.EngineStatus `json:"engine"`
	Today          model.TodayStats   `json:"today"`
	Live           model.LiveState    `json:"live"`
	UsageStartedAt int64              `json:"usage_started_at"`
	// —— PHASE3.5 §九: low-interference "部分统计" marker support ——
	// UsageCompleteness: today's accounting state (complete|partial|empty|
	// unknown); the UI shows the 部分统计 badge unless complete/empty.
	UsageCompleteness string `json:"usage_completeness"`
	// TodayGaps: today's usage_gaps rows (empty array when none) — the badge
	// popover lists them as 缺口时间 without a second request.
	TodayGaps []model.UsageGap `json:"today_gaps"`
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
	// —— PHASE3.5 §七: window-level accounting (independent of page filters) ——
	// Recorded: channel-B detail rows inside [from,to) (unfiltered window
	// count — the pager's total when no filter is active).
	Recorded *int64 `json:"recorded"`
	// Confirmable: channel-A confirmed request total for the SAME window.
	// nil = windows not aligned / channel A has no rows for the window
	// (PHASE3.5 §六: never fabricate the denominator).
	Confirmable *int64 `json:"confirmable"`
}

// settingsNetworkResponse is GET /api/v1/settings/network (PHASE3.5 §八):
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
	// NetLatency: latest loopback probe result (P50/P95). nil until the
	// first probe run lands — the settings page shows "测量中…" then.
	NetLatency *model.NetLatencyInfo `json:"net_latency"`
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
