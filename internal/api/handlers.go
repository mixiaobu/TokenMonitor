package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/hardware"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// SettingsNotifier receives settings changes (implemented by the SSE hub).
type SettingsNotifier interface {
	NotifySettingsChanged(s model.Settings)
}

// Deps bundles everything the handlers need.
type Deps struct {
	Cfg *config.Store
	// DB is the demo database (mock.db) — queried when DemoMode=true.
	DB *storage.DB
	// RealDB is the production database (monitor.db) — queried when
	// DemoMode=false (phase 2 real Basalt mode). May be nil in phase-1 tests,
	// in which case DB is used for both modes.
	RealDB *storage.DB
	Hub    *collector.CollectorHub
	// SSE may be nil in unit tests.
	SSE SettingsNotifier
	// UsageNotifier 发布 usage_updated（契约 §2）：清理事务提交成功后调用。
	// 由 internal/usageevent.Notifier 实现，app 启动时接线；
	// nil = 不发布（单元测试）。
	UsageNotifier UsageNotifier
	// ReloadCollector rebuilds the active collector after a data-source or
	// engine-connection change (demo_mode / engine.base_url / engine.api_key
	// in PUT /settings). May be nil in unit tests.
	ReloadCollector func()
	// ProbeURL is the built-in service's own base URL (e.g.
	// http://127.0.0.1:7687) used by the background loopback latency probe
	// (PHASE3.5 §八: settings net_latency P50/P95). Empty = probe disabled
	// (unit tests); the settings page then shows net_latency: null.
	ProbeURL string
	// Relisten hot-swaps the built-in HTTP listener to addr ("host:port")
	// when PUT /settings changes network.port / network.bind_address
	// (phase 5 task 4). server.New wires it to Server.Relisten when nil.
	// Returning an *PortInUseError makes the handler answer 409 + code
	// port_in_use; any other error answers 500. Both roll the persisted
	// network config back to the still-active listener. Nil = no hot
	// re-listen support: port/bind changes keep the phase-4
	// restart_required semantics.
	Relisten func(addr string) error
	// CurrentAddr returns the address the service is actually listening on
	// ("host:port"; "" when unknown). server.New wires it to
	// Server.CurrentAddr when nil. Used to detect "already listening
	// there" and to report the surviving address in error messages.
	CurrentAddr func() string
}

// demoMode reports the current data source: true = demo, false = real Basalt.
// Uses the cheap DemoMode() read — Get() would recompute the network fields
// (OS adapter enumeration) on every call, and this runs per request (directly
// and via activeDB()).
func (h *Handler) demoMode() bool { return h.deps.Cfg.DemoMode() }

// activeDB returns the database matching the current data source: monitor.db
// in real mode, mock.db in demo mode. Falls back to DB when RealDB is nil.
func (h *Handler) activeDB() *storage.DB {
	if !h.demoMode() && h.deps.RealDB != nil {
		return h.deps.RealDB
	}
	return h.deps.DB
}

// Handler serves the /api/v1 routes.
type Handler struct {
	deps Deps
	// net caches NIC-address enumeration off the request path (PHASE3.5 §八).
	net *netCache
	// probe measures loopback P50/P95 in the background (PHASE3.5 §八).
	// SetProbeURL swaps it after a hot re-listen (phase 5 task 4), so all
	// access goes through currentProbe().
	probe   *latencyProbe
	probeMu sync.Mutex
}

// New builds the API handler.
func New(d Deps) *Handler {
	return &Handler{
		deps:  d,
		net:   newNetCache(d.Cfg),
		probe: newLatencyProbe(d.ProbeURL, netProbeInterval),
	}
}

// currentProbe returns the active latency probe (safe against concurrent
// SetProbeURL swaps).
func (h *Handler) currentProbe() *latencyProbe {
	h.probeMu.Lock()
	defer h.probeMu.Unlock()
	return h.probe
}

// SetProbeURL repoints the loopback latency probe at a new URL and restarts
// it (phase 5 task 4: server.New calls this after a successful Relisten so
// the settings page's net_latency measures the CURRENT port, not the port
// the process started with).
func (h *Handler) SetProbeURL(url string) {
	h.probeMu.Lock()
	defer h.probeMu.Unlock()
	h.probe.Stop()
	h.probe = newLatencyProbe(url, netProbeInterval)
	h.probe.start()
}

// Register mounts every contract §1 endpoint on the mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/health", h.health)
	mux.HandleFunc("GET /api/v1/overview", h.overview)
	mux.HandleFunc("GET /api/v1/engine/status", h.engineStatus)
	mux.HandleFunc("GET /api/v1/engine/requests", h.engineRequests)
	mux.HandleFunc("GET /api/v1/engine/throughput", h.engineThroughput)
	mux.HandleFunc("GET /api/v1/usage/summary", h.usageSummary)
	mux.HandleFunc("GET /api/v1/usage/trend", h.usageTrend)
	mux.HandleFunc("GET /api/v1/usage/daily", h.usageDaily)
	mux.HandleFunc("GET /api/v1/usage/requests", h.usageRequests)
	mux.HandleFunc("GET /api/v1/usage/status", h.usageStatus)
	mux.HandleFunc("GET /api/v1/usage/hourly", h.usageHourly)
	// 数据清理（仅 loopback 可执行，后端强制；局域网客户端只读）：
	// 预览 + 执行。type=requests|history|all，scope=7d|30d|90d|all。
	mux.HandleFunc("GET /api/v1/usage/cleanup/preview", h.usageCleanupPreview)
	mux.HandleFunc("POST /api/v1/usage/cleanup", h.usageCleanup)
	mux.HandleFunc("GET /api/v1/system", h.system)
	mux.HandleFunc("GET /api/v1/system/history", h.systemHistory)
	mux.HandleFunc("POST /api/v1/system/reinit", h.systemReinit)
	mux.HandleFunc("GET /api/v1/settings", h.getSettings)
	mux.HandleFunc("PUT /api/v1/settings", h.putSettings)
	// PHASE3.5 §八: async NIC-address block (manual refresh: ?refresh=1).
	mux.HandleFunc("GET /api/v1/settings/network", h.settingsNetwork)
	mux.HandleFunc("POST /api/v1/engine/test", h.engineTest)
}

// ---------------------------------------------------------------------------
// Simple endpoints
// ---------------------------------------------------------------------------

func (h *Handler) health(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, healthResponse{
		Status:     "ok",
		Version:    config.Version,
		DemoMode:   h.demoMode(),
		ServerTime: time.Now().UnixMilli(),
	})
}

// overview assembles the first-screen payload. `today` goes through the SAME
// channel-A-driven builder as usage/summary (PHASE3.5 §六/§七 — same source,
// same values, so overview.today == summary.today holds by construction).
// usage_completeness + today_gaps feed the low-interference "部分统计"
// marker (PHASE3.5 §九): hover/click shows 统计开始时间 (usage_started_at),
// 数据来源 (demo_mode), 缺口时间 (today_gaps), 受影响指标 (completeness).
func (h *Handler) overview(w http.ResponseWriter, _ *http.Request) {
	now := time.Now()
	todayStr := now.Format("2006-01-02")
	ur := usageRange{Kind: "today", From: todayStr, To: todayStr, Days: 1}
	fms, tme, err := rangeBounds(ur)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, CodeInternal, "今日范围计算失败: "+err.Error())
		return
	}
	summary := h.buildSummary(ur, fms, tme)
	today := model.TodayStats{
		TotalTokens:   summary.TotalTokens,
		InputTokens:   summary.InputTokens,
		OutputTokens:  summary.OutputTokens,
		CachedTokens:  summary.CachedTokens,
		RequestCount:  summary.RequestCount,
		AvgDecodeTokS: summary.AvgDecodeTokS,
	}
	resp := overviewResponse{
		DemoMode:          h.demoMode(),
		Engine:            h.deps.Hub.EngineStatus(),
		Today:             today,
		Live:              h.deps.Hub.LiveState(),
		UsageStartedAt:    summary.FirstRecordedAt,
		UsageCompleteness: summary.Completeness,
	}
	// 今日缺口明细(「部分统计」浮层用);无缺口→空数组而非 null。
	if gaps, gerr := h.activeDB().GapsForDay(todayStr); gerr == nil {
		resp.TodayGaps = gaps
	}
	if resp.TodayGaps == nil {
		resp.TodayGaps = []model.UsageGap{}
	}
	if resp.Engine.Name == "" { // collector not started yet (tests)
		resp.Engine.Name = "Basalt"
	}
	WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) engineStatus(w http.ResponseWriter, _ *http.Request) {
	st := h.deps.Hub.EngineStatus()
	if st.Name == "" {
		st.Name = "Basalt"
	}
	WriteJSON(w, http.StatusOK, engineStatusResponse{DemoMode: h.demoMode(), Engine: st})
}

func (h *Handler) engineRequests(w http.ResponseWriter, _ *http.Request) {
	items := h.deps.Hub.RequestList()
	if items == nil {
		items = []model.RequestInfo{}
	}
	WriteJSON(w, http.StatusOK, requestsResponse{DemoMode: h.demoMode(), Items: items})
}

var windowDurations = map[string]time.Duration{
	"5m":  5 * time.Minute,
	"15m": 15 * time.Minute,
	"1h":  time.Hour,
}

func (h *Handler) engineThroughput(w http.ResponseWriter, r *http.Request) {
	window := r.URL.Query().Get("window")
	if window == "" {
		window = "5m"
	}
	d, ok := windowDurations[window]
	if !ok {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "window 必须为 5m|15m|1h")
		return
	}
	points := h.deps.Hub.ThroughputWindow(d)
	if points == nil {
		points = []model.ThroughputPoint{}
	}
	WriteJSON(w, http.StatusOK, throughputResponse{DemoMode: h.demoMode(), Window: window, Points: points})
}

// ---------------------------------------------------------------------------
// Usage endpoints
// ---------------------------------------------------------------------------

// usageRange is a resolved [From, To] date range (local YYYY-MM-DD).
type usageRange struct {
	Kind string // today|yesterday|7d|30d|custom
	From string
	To   string
	Days int // inclusive day count
}

func resolveUsageRange(q url.Values, now time.Time) (usageRange, string, bool) {
	const dateLayout = "2006-01-02"
	todayStr := now.Format(dateLayout)
	switch q.Get("range") {
	case "today":
		return usageRange{Kind: "today", From: todayStr, To: todayStr, Days: 1}, "", true
	case "yesterday":
		y := now.AddDate(0, 0, -1).Format(dateLayout)
		return usageRange{Kind: "yesterday", From: y, To: y, Days: 1}, "", true
	case "7d":
		f := now.AddDate(0, 0, -6).Format(dateLayout)
		return usageRange{Kind: "7d", From: f, To: todayStr, Days: 7}, "", true
	case "30d":
		f := now.AddDate(0, 0, -29).Format(dateLayout)
		return usageRange{Kind: "30d", From: f, To: todayStr, Days: 30}, "", true
	case "custom":
		fromStr, toStr := q.Get("from"), q.Get("to")
		if fromStr == "" || toStr == "" {
			return usageRange{}, "custom 范围必须提供 from 与 to(YYYY-MM-DD)", false
		}
		f, err1 := time.ParseInLocation(dateLayout, fromStr, time.Local)
		t, err2 := time.ParseInLocation(dateLayout, toStr, time.Local)
		if err1 != nil || err2 != nil {
			return usageRange{}, "日期格式无效(应为 YYYY-MM-DD)", false
		}
		if t.Before(f) {
			return usageRange{}, "from 不能晚于 to", false
		}
		days := int(t.Sub(f).Hours()/24) + 1
		if days > 366 {
			return usageRange{}, "范围跨度不能超过 366 天", false
		}
		return usageRange{Kind: "custom", From: fromStr, To: toStr, Days: days}, "", true
	default:
		return usageRange{}, "range 必须为 today|yesterday|7d|30d|custom", false
	}
}

// resolveGranularity applies the contract §1 trend rules: today/yesterday →
// hour; 7d/30d/custom → day; hour additionally allowed for custom spans ≤2
// days; an explicit granularity must satisfy the same validity rules.
func resolveGranularity(q url.Values, ur usageRange) (string, string, bool) {
	auto := "day"
	hourOK := ur.Kind == "today" || ur.Kind == "yesterday" || (ur.Kind == "custom" && ur.Days <= 2)
	if ur.Kind == "today" || ur.Kind == "yesterday" {
		auto = "hour"
	}
	g := q.Get("granularity")
	if g == "" {
		return auto, "", true
	}
	switch g {
	case "hour":
		if hourOK {
			return "hour", "", true
		}
		return "", "hour 粒度仅支持 today/yesterday 或跨度 ≤2 天的 custom 范围", false
	case "day":
		return "day", "", true
	default:
		return "", "granularity 必须为 hour|day", false
	}
}

// rangeBounds converts a usageRange to [fromMS, toMS) request_log bounds.
func rangeBounds(ur usageRange) (int64, int64, error) {
	fms, _, err := storage.DayRangeMS(ur.From)
	if err != nil {
		return 0, 0, err
	}
	_, tme, err := storage.DayRangeMS(ur.To)
	if err != nil {
		return 0, 0, err
	}
	return fms, tme, nil
}

func (h *Handler) usageSummary(w http.ResponseWriter, r *http.Request) {
	ur, msg, ok := resolveUsageRange(r.URL.Query(), time.Now())
	if !ok {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, msg)
		return
	}
	fms, tme, err := rangeBounds(ur)
	if err != nil {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	summary := h.buildSummary(ur, fms, tme)
	WriteJSON(w, http.StatusOK, summaryResponse{DemoMode: h.demoMode(), Summary: summary})
}

// buildSummary assembles usage/summary (PHASE3.5 §六/§七):
//
//   - 通道A(daily_usage 增量聚合)为主源:窗口内存在日行时,token/请求/缓存/
//     prefill 全部取自这些行(同一快照),cache_hit_rate = Σcached/Σinput 在
//     同一行集上计算(§一:整数口径,非逐日平均)。
//   - 通道B(request_log 聚合)兜底:窗口内没有任何日行时。若通道B有行而通道A
//     未覆盖窗口 → completeness="unknown"(通道A无法背书,§二词表)。
//   - avg_decode_tok_s / decode_sample_count 恒取通道B加权聚合:daily_usage
//     不存 Σdecode_ms,加权平均无法从日行重构(契约偏差,已在报告注明)。
//
// overview.today 同样走这里,I1(overview == summary)由构造保证。
func (h *Handler) buildSummary(ur usageRange, fms, tme int64) model.UsageSummary {
	db := h.activeDB()
	summary := model.UsageSummary{Range: ur.Kind, From: ur.From, To: ur.To}
	// 通道B聚合:decode 指标与兜底路径都需要;失败按空处理(保持 200 兼容)。
	agg, aggErr := db.Aggregate(fms, tme)
	summary.AvgDecodeTokS = agg.WeightedAvgDecodeTokS()
	summary.DecodeSampleCount = agg.DecodeSampleCount()

	a, aErr := dailyWindowSum(db, ur.From, ur.To, ur.Days)
	switch {
	case aErr == nil && a.rows > 0:
		// —— 通道A驱动(契约 §七)——
		summary.TotalTokens = a.total
		summary.InputTokens = a.input
		summary.OutputTokens = a.output
		summary.CachedTokens = a.cached
		summary.RequestCount = a.requests
		summary.PrefillTokens = a.prefill
		summary.DailyAvgTokens = round1(float64(a.total) / float64(ur.Days))
		if a.input > 0 {
			rate := float64(a.cached) / float64(a.input)
			summary.CacheHitRate = &rate
		}
		summary.Completeness = windowCompleteness(a)
	case aggErr == nil:
		// —— 通道B兜底(窗口内无通道A日行)——
		summary.TotalTokens = agg.TotalTokens
		summary.InputTokens = agg.InputTokens
		summary.OutputTokens = agg.OutputTokens
		summary.CachedTokens = agg.CachedTokens
		summary.RequestCount = agg.RequestCount
		summary.PrefillTokens = nil // AggTotals 不聚合 prefill(请求明细侧字段)
		summary.DailyAvgTokens = round1(float64(agg.TotalTokens) / float64(ur.Days))
		summary.CacheHitRate = agg.CacheHitRate()
		if agg.RequestCount > 0 {
			// 通道B有数据而通道A未覆盖:完整性无法背书(§二 unknown)。
			summary.Completeness = "unknown"
		} else if comp, err := db.CompletenessForRange(ur.From, ur.To); err == nil && comp != "" {
			summary.Completeness = comp
		} else {
			summary.Completeness = "empty"
		}
	default:
		summary.Completeness = "empty"
	}
	if summary.Completeness == "" {
		summary.Completeness = "empty"
	}
	if first, err := db.FirstRecordedAt(); err == nil {
		summary.FirstRecordedAt = first
	}
	return summary
}

// channelAWindow is the daily_usage window aggregate (通道A).
type channelAWindow struct {
	rows         int // daily_usage 行数(窗口内)
	wantRows     int // 窗口应覆盖的本地日数
	input        int64
	output       int64
	cached       int64
	total        int64
	requests     int64
	prefill      *int64 // 非 NULL prefill_tokens 之和;nil=所有行都未跟踪 prefill
	anyPartial   bool
	anyEstimated bool
}

// dailyWindowSum reads every daily_usage row in [from,to]. One page of ≤400
// covers the maximal 366-day window (DailyPage has no storage-side cap).
func dailyWindowSum(db *storage.DB, from, to string, wantDays int) (*channelAWindow, error) {
	paged, err := db.DailyPage(from, to, 1, 400, "date", "asc")
	if err != nil {
		return nil, err
	}
	w := &channelAWindow{rows: int(paged.Total), wantRows: wantDays}
	for _, s := range paged.Items {
		w.input += s.InputTokens
		w.output += s.OutputTokens
		w.cached += s.CachedTokens
		w.total += s.TotalTokens
		w.requests += s.Requests
		if s.PrefillTokens != nil {
			if w.prefill == nil {
				v := int64(0)
				w.prefill = &v
			}
			*w.prefill += *s.PrefillTokens
		}
		switch s.Completeness {
		case "partial":
			w.anyPartial = true
		case "estimated_time":
			w.anyEstimated = true
		}
	}
	return w, nil
}

// windowCompleteness derives window completeness from 通道A row states
// (§二 vocabulary: complete | partial | estimated_time | empty;"unknown" is
// assigned by the caller on the 通道B-fallback path):
//
//   - 零流量 → empty;
//   - 任一 partial 行,或窗口内存在无日行的覆盖日(通道A无法背书那些天)→ partial;
//   - 任一 estimated_time 行(跨日样本按时间归属)→ estimated_time;
//   - 否则 complete。
func windowCompleteness(a *channelAWindow) string {
	if a.requests == 0 {
		if a.anyPartial {
			return "partial"
		}
		return "empty"
	}
	if a.anyPartial || a.rows < a.wantRows {
		return "partial"
	}
	if a.anyEstimated {
		return "estimated_time"
	}
	return "complete"
}

func (h *Handler) usageTrend(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ur, msg, ok := resolveUsageRange(q, time.Now())
	if !ok {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, msg)
		return
	}
	gran, msg, ok := resolveGranularity(q, ur)
	if !ok {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, msg)
		return
	}
	fms, tme, err := rangeBounds(ur)
	if err != nil {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	points, err := h.activeDB().TrendBuckets(fms, tme, gran)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, CodeInternal, "聚合失败: "+err.Error())
		return
	}
	if points == nil {
		points = []model.TrendPoint{}
	}
	WriteJSON(w, http.StatusOK, trendResponse{DemoMode: h.demoMode(), Granularity: gran, Points: points})
}

func (h *Handler) usageDaily(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	now := time.Now()
	from, to := q.Get("from"), q.Get("to")
	if to == "" {
		to = now.Format("2006-01-02")
	}
	if from == "" {
		from = now.AddDate(0, 0, -29).Format("2006-01-02")
	}
	if msg := checkDates(from, to); msg != "" {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, msg)
		return
	}
	page, msg := parseIntParam(q, "page", 1)
	if msg != "" {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, msg)
		return
	}
	pageSize, msg := parseIntParam(q, "page_size", 14)
	if msg != "" || pageSize < 1 || pageSize > 100 {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "page_size 必须在 1-100 之间")
		return
	}
	sort, order := q.Get("sort"), q.Get("order")
	if sort == "" {
		sort = "date"
	}
	if !dailySorts[sort] {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "sort 必须为 date|requests|total_tokens|avg_decode_tok_s|cached_tokens")
		return
	}
	if order == "" {
		order = "desc"
	}
	if order != "asc" && order != "desc" {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "order 必须为 asc|desc")
		return
	}
	paged, err := h.activeDB().DailyPage(from, to, page, pageSize, sort, order)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, CodeInternal, "查询失败: "+err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, dailyPageResponse{DemoMode: h.demoMode(), Page: paged})
}

var dailySorts = map[string]bool{
	"date": true, "requests": true, "total_tokens": true, "avg_decode_tok_s": true, "cached_tokens": true,
}

var requestSorts = map[string]bool{
	"started_at": true, "input_tokens": true, "output_tokens": true,
	"total_tokens": true, "duration_ms": true, "cached_tokens": true,
}

func (h *Handler) usageRequests(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	now := time.Now()
	from, to := q.Get("from"), q.Get("to")
	if to == "" {
		to = now.Format("2006-01-02")
	}
	if from == "" {
		from = now.AddDate(0, 0, -6).Format("2006-01-02")
	}
	if msg := checkDates(from, to); msg != "" {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, msg)
		return
	}
	page, msg := parseIntParam(q, "page", 1)
	if msg != "" {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, msg)
		return
	}
	pageSize, msg := parseIntParam(q, "page_size", 20)
	if msg != "" || pageSize < 1 || pageSize > 100 {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "page_size 必须在 1-100 之间")
		return
	}
	sort, order := q.Get("sort"), q.Get("order")
	if sort == "" {
		sort = "started_at"
	}
	if !requestSorts[sort] {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "sort 必须为 started_at|input_tokens|output_tokens|total_tokens|duration_ms|cached_tokens")
		return
	}
	if order == "" {
		order = "desc"
	}
	if order != "asc" && order != "desc" {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "order 必须为 asc|desc")
		return
	}
	modelFilter := q.Get("model")
	statusFilter := q.Get("status")
	if statusFilter != "" && statusFilter != "completed" && statusFilter != "interrupted" && statusFilter != "failed" {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "status 必须为 completed|interrupted|failed")
		return
	}
	paged, err := h.activeDB().RequestLogPage(from, to, page, pageSize, sort, order, modelFilter, statusFilter)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, CodeInternal, "查询失败: "+err.Error())
		return
	}
	resp := requestLogPageResponse{DemoMode: h.demoMode(), Page: paged}
	// PHASE3.5 §七:「已记录 N / 可确认 M」。recorded = 窗口内通道B明细计数
	// (不受 model/status 过滤影响);confirmable = 同窗口通道A确认请求数,
	// 仅当窗口按本地日对齐且通道A覆盖全部日行时给出,否则 null(前端隐藏)。
	fms, tme, ferr := rangeBounds(usageRange{Kind: "custom", From: from, To: to})
	if ferr == nil {
		if rec := reconForWindow(h.activeDB(), fms, tme); rec != nil {
			resp.Recorded = model.I64(rec.ChannelBRequests)
			if rec.Aligned && rec.ChannelARequests > 0 {
				resp.Confirmable = model.I64(rec.ChannelARequests)
			}
		}
	}
	WriteJSON(w, http.StatusOK, resp)
}

// reconForWindow computes the 通道A/通道B reconciliation for a day-aligned
// [fms,tms) window (PHASE3.5 §六). Prefers the storage implementation
// (optional interface — agent-storage's authoritative ReconciliationCoverage);
// falls back to a local computation with identical rules:
//
//   - 窗口必须本地午夜对齐;覆盖的每个本地日在 daily_usage 必须有行,
//     缺失日 → Aligned=false(覆盖率全 nil,计数仍填);
//   - 分母 = 通道A日行合计,分子 = 通道B Aggregate;分母 ≤0 → 覆盖率 nil。
func reconForWindow(db *storage.DB, fms, tms int64) *model.ReconciliationCoverage {
	if p, ok := any(db).(interface {
		ReconciliationCoverage(fromMS, toMS int64) (*model.ReconciliationCoverage, error)
	}); ok {
		rec, err := p.ReconciliationCoverage(fms, tms)
		if err != nil {
			return nil
		}
		return rec
	}
	return localReconForWindow(db, fms, tms)
}

// localReconForWindow is the fallback reconciliation computation (rules
// frozen in reconForWindow's doc). Used until storage.ReconciliationCoverage
// lands; identical semantics keep usage/requests and usage/status stable.
func localReconForWindow(db *storage.DB, fms, tms int64) *model.ReconciliationCoverage {
	loc := time.Local
	fromT := time.UnixMilli(fms).In(loc)
	toT := time.UnixMilli(tms).In(loc) // exclusive
	midnight := func(t time.Time) bool {
		z := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
		return z.Equal(t)
	}
	rec := &model.ReconciliationCoverage{FromMS: fms, ToMS: tms}
	if !midnight(fromT) || !midnight(toT) {
		return rec // Aligned=false,计数留零,覆盖率 nil
	}
	days := int(toT.Sub(fromT).Hours() / 24)
	if days < 1 {
		return rec
	}
	fromDate := fromT.Format("2006-01-02")
	toDate := toT.AddDate(0, 0, -1).Format("2006-01-02")
	a, err := dailyWindowSum(db, fromDate, toDate, days)
	if err != nil {
		return rec
	}
	rec.ChannelARequests = a.requests
	rec.ChannelAInput = a.input
	rec.ChannelAOutput = a.output
	rec.ChannelACached = a.cached
	agg, err := db.Aggregate(fms, tms)
	if err != nil {
		return rec
	}
	rec.ChannelBRequests = agg.RequestCount
	rec.ChannelBInput = agg.InputTokens
	rec.ChannelBOutput = agg.OutputTokens
	rec.ChannelBCached = agg.CachedTokens
	if a.rows < days {
		return rec // 缺失日 → 分母不可靠 → Aligned=false,覆盖率 nil
	}
	rec.Aligned = true
	coverage := func(b, denom int64) *float64 {
		if denom <= 0 {
			return nil
		}
		v := float64(b) / float64(denom)
		return &v
	}
	rec.RequestsCoverage = coverage(rec.ChannelBRequests, rec.ChannelARequests)
	rec.InputCoverage = coverage(rec.ChannelBInput, rec.ChannelAInput)
	rec.OutputCoverage = coverage(rec.ChannelBOutput, rec.ChannelAOutput)
	rec.CachedCoverage = coverage(rec.ChannelBCached, rec.ChannelACached)
	return rec
}

// continuityGapKinds are usage_gaps kinds that break 通道A's incremental
// accounting continuity (counter reset / engine or monitor restart). Used for
// the storage-derived best-effort gap count in usage/status.
var continuityGapKinds = map[string]bool{
	"counter_reset":   true,
	"engine_restart":  true,
	"monitor_restart": true,
}

// usageStatus serves GET /api/v1/usage/status (freeze doc §6.2): data-dir /
// DB paths, schema version, collector state, first-recorded anchor, retention
// config, recent gaps, and the engine-cumulative block (null when no engine
// instance is observed — demo mode, or the engine never reported totals).
func (h *Handler) usageStatus(w http.ResponseWriter, _ *http.Request) {
	db := h.activeDB()
	s := h.deps.Cfg.Get()

	schemaVersion, err := db.SchemaVersion()
	if err != nil {
		WriteError(w, http.StatusInternalServerError, CodeInternal, "查询 schema 版本失败: "+err.Error())
		return
	}
	firstRecordedAt, err := db.FirstRecordedAt()
	if err != nil {
		WriteError(w, http.StatusInternalServerError, CodeInternal, "查询首次记录时间失败: "+err.Error())
		return
	}
	gaps, err := db.RecentGaps(recentGapsLimit)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, CodeInternal, "查询缺口记录失败: "+err.Error())
		return
	}
	if gaps == nil {
		gaps = []model.UsageGap{}
	}

	demo := h.demoMode()
	mode := "real"
	if demo {
		mode = "demo"
	}
	monitorDBPath := ""
	if h.deps.RealDB != nil {
		monitorDBPath = h.deps.RealDB.Path()
	}
	resp := model.UsageStatusResponse{
		DataDir:         s.About.DataDir,
		MonitorDB:       monitorDBPath,
		MockDB:          h.deps.DB.Path(),
		DemoMode:        demo,
		SchemaVersion:   schemaVersion,
		FirstRecordedAt: firstRecordedAt,
		Retention: model.UsageRetentionInfo{
			RequestDays: s.Collection.RequestRetentionDays,
			HistoryDays: s.Collection.HistoryRetentionDays,
		},
		RecentGaps: gaps,
		Collector: model.CollectorStatusInfo{
			Mode:              mode,
			EngineURL:         s.Engine.BaseURL,
			MetricsIntervalMS: s.Collection.EngineIntervalMS,
			SlotsIntervalMS:   s.Collection.SlotsIntervalMS,
		},
	}

	// Collector-side connection/poll state (optional interface). The mock and
	// Basalt collectors both implement it; a bare test collector does not, in
	// which case demo mode is reported connected (the mock has no engine) and
	// real mode unknown (false).
	if st, ok := h.deps.Hub.AccountingStatus(); ok {
		resp.Collector.Connected = st.Connected
		resp.Collector.LastPollAt = st.LastPollAt
		resp.Collector.LastMetricsAt = st.LastMetricsAt
		resp.Collector.LastError = st.LastError
		if st.EngineURL != "" {
			resp.Collector.EngineURL = st.EngineURL
		}
	} else {
		resp.Collector.Connected = demo
	}

	// Engine-cumulative block (freeze doc §4.3): engine-side facts come from
	// the collector; monitor-side recorded facts are filled from the active DB.
	// nil → engine: null (demo mode, or no engine instance observed yet).
	var ec *model.EngineCumulativeInfo
	if e := h.deps.Hub.EngineCumulative(); e != nil {
		if n, cerr := db.CountRequestsByInstance(e.InstanceID); cerr == nil {
			e.RecordedRequests = n
		}
		if info, gerr := db.GetEngineInstance(e.InstanceID); gerr == nil {
			e.RecordedSince = info.FirstSeenAt
		}
		ec = e
		resp.Engine = e
	}

	// —— PHASE3.5 §六/§七:通道A/B状态 + 总体完整性 + 对账覆盖率 ——
	// 通道状态:采集器 hub 若实现可选 provider 接口(B/C 落盘后)以其权威
	// 状态优先;否则由存储推导(demo=mock 驱动聚合;真实模式=检查点行存在)。
	accOK, connected, lastPollAt := false, false, int64(0)
	if st, ok := h.deps.Hub.AccountingStatus(); ok {
		accOK, connected, lastPollAt = true, st.Connected, st.LastPollAt
	}
	// Direct hub calls: CollectorHub.ChannelAStatus/ChannelBStatus return
	// (status, ok). The previous type-assertion-via-single-return-interface
	// never matched (the hub methods return two values), so the fallback —
	// which never sets AdaptiveSecs/LastDeltaRequests — always won. (E §五)
	if st, ok := h.deps.Hub.ChannelAStatus(); ok {
		resp.ChannelA = st
	} else {
		resp.ChannelA = h.fallbackChannelAStatus(db, ec, gaps)
	}
	if st, ok := h.deps.Hub.ChannelBStatus(); ok {
		resp.ChannelB = st
	} else {
		resp.ChannelB = h.fallbackChannelBStatus(ec, accOK, connected, lastPollAt)
	}

	// 总体完整性与对账窗口:[首条记录日, 今日]。无记录 → empty / null。
	nowT := time.Now()
	toStr := nowT.Format("2006-01-02")
	fromStr := toStr
	if firstRecordedAt > 0 {
		fromStr = time.UnixMilli(firstRecordedAt).In(time.Local).Format("2006-01-02")
	}
	if fms, tme, rerr := rangeBounds(usageRange{Kind: "custom", From: fromStr, To: toStr}); rerr == nil {
		fT, err1 := time.ParseInLocation("2006-01-02", fromStr, time.Local)
		tT, err2 := time.ParseInLocation("2006-01-02", toStr, time.Local)
		if err1 == nil && err2 == nil {
			days := int(tT.Sub(fT).Hours()/24) + 1
			a, aErr := dailyWindowSum(db, fromStr, toStr, days)
			switch {
			case aErr == nil && a.rows > 0:
				resp.Completeness = windowCompleteness(a)
			case firstRecordedAt > 0:
				resp.Completeness = "unknown" // 通道B有记录、通道A无日行:无法背书
			default:
				resp.Completeness = "empty"
			}
		}
		if firstRecordedAt > 0 {
			resp.Reconciliation = reconForWindow(db, fms, tme)
		}
	}

	WriteJSON(w, http.StatusOK, resp)
}

// fallbackChannelAStatus derives 通道A state from storage (used while the
// hub doesn't report it): enabled = demo mode (mock drives aggregation) or a
// checkpoint row exists for the observed engine instance; LastDeltaAt =
// checkpoint UpdatedAt; GapCount = continuity-kind gaps among the recent gaps
// (best effort, capped by recentGapsLimit).
func (h *Handler) fallbackChannelAStatus(db *storage.DB, ec *model.EngineCumulativeInfo, gaps []model.UsageGap) model.ChannelAStatusInfo {
	st := model.ChannelAStatusInfo{}
	if h.demoMode() {
		st.Enabled = true
		return st
	}
	for _, g := range gaps {
		if continuityGapKinds[g.Kind] {
			st.GapCount++
		}
	}
	if ec != nil && ec.InstanceID != "" {
		if cp, err := db.GetCheckpoint(ec.InstanceID); err == nil {
			st.Enabled = true
			st.LastDeltaAt = cp.UpdatedAt
		}
	}
	return st
}

// fallbackChannelBStatus derives 通道B state (request_log 明细路径):
// enabled = 引擎在线(轮询 /monitor)或 demo;LastPollAt 取采集器轮询状态;
// RecordedTotal = 观测实例的已记录明细行数。AdaptiveSecs 保持 0,待采集器
// 上报可选接口后由权威值覆盖。
func (h *Handler) fallbackChannelBStatus(ec *model.EngineCumulativeInfo, accOK, connected bool, lastPollAt int64) model.ChannelBStatusInfo {
	st := model.ChannelBStatusInfo{}
	st.Enabled = h.demoMode() || (accOK && connected)
	st.LastPollAt = lastPollAt
	if ec != nil {
		st.RecordedTotal = ec.RecordedRequests
	}
	return st
}

// recentGapsLimit caps the recent_gaps list returned by usage/status (the
// daily table filters gaps per-day client-side; 50 newest is plenty).
const recentGapsLimit = 50

// usageHourly serves GET /api/v1/usage/hourly?date=YYYY-MM-DD (freeze doc
// §6.2): one local day's 24 hourly buckets. Reads the stored usage_hourly
// rollup; falls back to live request_log aggregation when the rollup has no
// rows for the day (pre-migration history / not-yet-refreshed date). Missing
// date defaults to today; an invalid date is a 400.
func (h *Handler) usageHourly(w http.ResponseWriter, r *http.Request) {
	db := h.activeDB()
	date := r.URL.Query().Get("date")
	if date == "" {
		date = time.Now().Format("2006-01-02")
	}
	if _, _, err := storage.DayRangeMS(date); err != nil {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "date 必须为 YYYY-MM-DD")
		return
	}
	buckets, err := db.UsageHourly(date)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, CodeInternal, "查询小时桶失败: "+err.Error())
		return
	}
	if len(buckets) == 0 {
		// Rollup never refreshed for this day → aggregate live from request_log.
		buckets, err = db.UsageHourlyLive(date)
		if err != nil {
			WriteError(w, http.StatusInternalServerError, CodeInternal, "聚合小时桶失败: "+err.Error())
			return
		}
	}
	if buckets == nil {
		buckets = []model.HourlyBucket{}
	}
	WriteJSON(w, http.StatusOK, usageHourlyResponse{DemoMode: h.demoMode(), Date: date, Buckets: buckets})
}

// ---------------------------------------------------------------------------
// System endpoints
// ---------------------------------------------------------------------------

func (h *Handler) system(w http.ResponseWriter, _ *http.Request) {
	sys := h.deps.Hub.SystemStatus()
	if sys == nil {
		sys = &model.SystemStatus{GPUs: []model.GPUStatus{}}
	}
	WriteJSON(w, http.StatusOK, systemResponse{DemoMode: h.demoMode(), System: *sys})
}

// isGPUMetric reports whether the metric is sampled per GPU (freeze §3.3):
// only those honour the `gpu` query param; cpu/mem ignore it.
func isGPUMetric(metric string) bool {
	return strings.HasPrefix(metric, "gpu_")
}

func (h *Handler) systemHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	metric := q.Get("metric")
	if metric == "" {
		metric = "gpu_util"
	}
	// Freeze §3.3: single source of truth for valid metrics — the hardware
	// package's frozen constant set (gpu_util|gpu_mem|gpu_temp|cpu|mem).
	if !hardware.IsValidMetric(metric) {
		WriteError(w, http.StatusBadRequest, CodeBadRequest,
			"metric 必须为 "+strings.Join(hardware.HistoryMetrics, "|"))
		return
	}
	window := q.Get("window")
	if window == "" {
		window = "15m"
	}
	d, ok := windowDurations[window]
	if !ok {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "window 必须为 5m|15m|1h")
		return
	}
	gpu := 0
	if gs := q.Get("gpu"); gs != "" {
		v, err := strconv.Atoi(gs)
		if err != nil || v < 0 {
			WriteError(w, http.StatusBadRequest, CodeBadRequest, "gpu 必须为非负整数")
			return
		}
		// Freeze §D4: validate against the CURRENT enumeration count — dynamic,
		// NOT hardcoded 0|1. Real mode counts the hardware source's GPUs, demo
		// mode the mock's. N==0 (NVML absent / not yet sampled) is lenient: the
		// history query resolves to no points rather than rejecting the request.
		// cpu/mem metrics ignore `gpu` entirely (no range check).
		if isGPUMetric(metric) {
			if n := h.gpuCount(); n > 0 && v >= n {
				WriteError(w, http.StatusBadRequest, CodeBadRequest,
					"gpu 必须为 0.."+strconv.Itoa(n-1))
				return
			}
		}
		gpu = v
	}
	points := h.deps.Hub.SystemHistory(metric, d, gpu)
	if points == nil {
		points = []model.HistPoint{}
	}
	WriteJSON(w, http.StatusOK, systemHistoryResponse{DemoMode: h.demoMode(), Metric: metric, Window: window, GPU: gpu, Points: points})
}

// gpuCount returns the current GPU count for dynamic `gpu` param validation:
// the hub's SystemStatus() delegates to the hardware source in real mode and
// to the collector (mock) in demo mode — never nil per the interface contract.
func (h *Handler) gpuCount() int {
	if st := h.deps.Hub.SystemStatus(); st != nil {
		return len(st.GPUs)
	}
	return 0
}

// systemReinit serves POST /api/v1/system/reinit (freeze §D11): re-enumerate
// GPU static identity (NVML re-init) and CPU info, resample immediately, and
// KEEP the history ring. Demo mode has no hardware collector → ok with nil
// status (the mock supplies hardware and needs no re-init).
func (h *Handler) systemReinit(w http.ResponseWriter, _ *http.Request) {
	if h.demoMode() {
		WriteJSON(w, http.StatusOK, systemReinitResponse{DemoMode: true, OK: true})
		return
	}
	// err != nil is NOT an HTTP error: the response contract is
	// {demo_mode, ok, status} — the failure detail rides along in
	// Status.Status.LastError (HardwareStatusInfo); ok=false signals failure.
	ok, err := h.deps.Hub.ReinitHardware()
	if err != nil {
		ok = false
	}
	WriteJSON(w, http.StatusOK, systemReinitResponse{DemoMode: false, OK: ok, Status: h.deps.Hub.SystemStatus()})
}

// ---------------------------------------------------------------------------
// Settings endpoints
// ---------------------------------------------------------------------------

// netManualWait bounds the synchronous wait of the manual
// GET /api/v1/settings/network?refresh=1 enumeration/probe (PHASE3.5 §八:
// 手动刷新;冷枚举 ~733ms,给足余量但绝不允许无限挂起请求)。
const netManualWait = 3 * time.Second

// getSettings serves GET /api/v1/settings (PHASE3.5 §八): ordinary config
// comes from the cheap Cfg.Get() — the request path NEVER enumerates OS
// adapters (the old cold endpoint cost ~733ms). NIC-address fields are
// overlaid from the background-maintained cache; a missing/stale snapshot
// triggers an async refresh. The settings page renders ordinary config
// immediately; addresses and latency arrive via GET /api/v1/settings/network.
func (h *Handler) getSettings(w http.ResponseWriter, _ *http.Request) {
	s := h.deps.Cfg.Get()
	s = h.net.overlay(s)
	h.net.ensureFresh(h.deps.Cfg)
	// Lazy probe start: the listener is only reachable once serving, so the
	// first settings read is the earliest safe point to probe loopback.
	h.currentProbe().start()
	s.NetLatency = h.currentProbe().Result()
	WriteJSON(w, http.StatusOK, settingsResponse{Settings: s})
}

// settingsNetwork serves GET /api/v1/settings/network (PHASE3.5 §八): the
// async NIC-address block + loopback latency probe result.
//
//   - 默认(无参数):新鲜缓存直接返回;过期/缺失→后台刷新(refreshing=true),
//     同时返回现有快照(可能为过期值,UI 标注"更新中")。
//   - ?refresh=1:手动刷新——单次飞行地等待一次全新枚举(上限 netManualWait),
//     超时则回退 stale 快照并置 refreshing=true;同时触发一次新的延迟探测并
//     等待新结果。
func (h *Handler) settingsNetwork(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh") == "1" || r.URL.Query().Get("refresh") == "true"
	h.currentProbe().start()
	var (
		snap     *netSnap
		fresh    bool
		timedOut bool
		latency  *model.NetLatencyInfo
	)
	if refresh {
		prevAt := int64(0)
		if cur := h.currentProbe().Result(); cur != nil {
			prevAt = cur.MeasuredAt
		}
		h.currentProbe().RefreshNow()
		snap, fresh, timedOut = h.net.refreshNow(h.deps.Cfg, netManualWait)
		latency = h.currentProbe().WaitFreshResult(prevAt, netManualWait)
	} else {
		s, f := h.net.snapshot()
		snap, fresh = s, f
		if !fresh {
			h.net.ensureFresh(h.deps.Cfg)
		}
		latency = h.currentProbe().Result()
	}
	resp := settingsNetworkResponse{
		DemoMode:   h.demoMode(),
		Refreshing: timedOut || (!fresh && h.net.isRefreshing()),
		NetLatency: latency,
	}
	if snap != nil {
		resp.Network = snap.net
		resp.FetchedAt = snap.fetchedAt
	}
	WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) putSettings(w http.ResponseWriter, r *http.Request) {
	var patch model.SettingsPatch
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&patch); err != nil {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "请求体不是合法 JSON")
		return
	}
	// Permission (contract §1 PUT /settings, enforced server-side): loopback
	// clients may write everything; remote clients may only change
	// appearance.theme.
	if !isLoopback(r) {
		themeOnly := patch.Appearance != nil && patch.Appearance.Theme != nil &&
			patch.Engine == nil && patch.Collection == nil && patch.Network == nil && patch.DemoMode == nil
		if !themeOnly {
			WriteError(w, http.StatusForbidden, CodeForbiddenRemote, "仅允许从本机(127.0.0.1)修改除外观主题外的设置")
			return
		}
	}
	// Phase 5 task 4: capture the pre-patch listen identity BEFORE
	// ApplyPatch mutates+persists the config, so a failed hot re-listen
	// can roll the persisted network block back to the address that is
	// STILL being served (config == listener invariant). Get() is the cheap
	// read (no NIC enumeration).
	prev := h.deps.Cfg.Get()
	settings, restart, err := h.deps.Cfg.ApplyPatch(patch)
	if err != nil {
		var ve *config.ValidationError
		if errors.As(err, &ve) {
			WriteError(w, http.StatusBadRequest, CodeConfigInvalid, ve.Field+": "+ve.Message)
			return
		}
		WriteError(w, http.StatusBadRequest, CodeConfigInvalid, "配置无效: "+err.Error())
		return
	}
	// Phase 5 task 4: safe hot re-listen for network.port / network.bind_address.
	// ApplyPatch's restart flag is true exactly when the effective listen
	// address changed (Agent E's ApplyPatchEx effect.Relisten is the same
	// condition once it lands — see PHASE5 report §6). Flow: config
	// validated+persisted by ApplyPatch → bind the NEW listener → swap →
	// SSE relisten frame + desktop-proxy hook + probe follow → drain the
	// old generation. On ANY failure the old listener keeps serving and the
	// config rolls back: a busy port never tears the process down.
	hotAddr := ""
	if restart && patch.Network != nil && h.deps.Relisten != nil &&
		(patch.Network.Port != nil || patch.Network.BindAddress != nil) {
		newAddr := net.JoinHostPort(settings.Network.BindAddress, strconv.Itoa(settings.Network.Port))
		cur := ""
		if h.deps.CurrentAddr != nil {
			cur = h.deps.CurrentAddr()
		}
		switch {
		case cur == "":
			// No listener identity (unit-test env / not serving yet):
			// keep the phase-4 restart_required semantics.
		case cur == newAddr:
			restart = false // already listening there (concurrent identical patch)
		default:
			if rerr := h.deps.Relisten(newAddr); rerr != nil {
				h.rollbackListenConfig(prev)
				var pierr *PortInUseError
				if errors.As(rerr, &pierr) {
					WriteError(w, http.StatusConflict, CodePortInUse,
						"监听地址 "+newAddr+" 已被占用,已保留原监听地址 "+cur)
					return
				}
				WriteError(w, http.StatusInternalServerError, CodeInternal, "监听切换失败: "+rerr.Error())
				return
			}
			restart = false
			hotAddr = newAddr
		}
	}
	// PHASE3.5 §八: attach the latest probe result and keep the NIC-address
	// cache consistent — seed it with the freshly enumerated block ApplyPatch
	// just computed (no second enumeration); unrelated patches leave the
	// cached snapshot valid (ensureFresh is a no-op while fresh).
	h.probe.start()
	settings.NetLatency = h.probe.Result()
	if patch.Network != nil {
		h.net.seed(settings.Network)
	} else {
		h.net.ensureFresh(h.deps.Cfg)
	}
	if h.deps.SSE != nil {
		h.deps.SSE.NotifySettingsChanged(settings)
	}
	// Data-source / engine-connection changes rebuild the collector (phase 2).
	// Interval changes need no rebuild — the hub re-reads them every loop.
	// Slots interval is the exception: the Basalt collector binds it at build
	// time (C's Options), so a real-mode slots change also triggers a rebuild;
	// the mock collector ignores it (no rebuild needed in demo mode).
	connChanged := patch.DemoMode != nil ||
		(patch.Engine != nil && (patch.Engine.BaseURL != nil || patch.Engine.APIKey != nil)) ||
		(patch.Collection != nil && patch.Collection.SlotsIntervalMS != nil && !h.demoMode())
	if connChanged && h.deps.ReloadCollector != nil {
		h.deps.ReloadCollector()
	}
	note := ""
	if hotAddr != "" {
		note = "监听地址已热更新: http://" + hotAddr
	} else if restart {
		note = "监听端口/地址将在下次启动时生效"
	}
	if connChanged {
		if note != "" {
			note += ";"
		}
		note += "采集器已按新设置重建"
	}
	WriteJSON(w, http.StatusOK, settingsPutResponse{Settings: settings, RestartRequired: restart, Note: note})
}

// rollbackListenConfig restores the pre-patch listen address after a failed
// hot re-listen (phase 5 task 4: 「原配置保持有效」— the persisted config
// must keep describing the listener that is still serving). The compensating
// patch carries values that were valid moments ago, so validation cannot
// fail; a persistence error here is logged, not surfaced (the response
// already explains the re-listen failure).
func (h *Handler) rollbackListenConfig(prev model.Settings) {
	port, bind := prev.Network.Port, prev.Network.BindAddress
	if _, _, err := h.deps.Cfg.ApplyPatch(model.SettingsPatch{
		Network: &model.PatchNetwork{Port: &port, BindAddress: &bind},
	}); err != nil {
		log.Printf("回滚监听配置失败(新配置保留,重启后生效): %v", err)
	}
}

// ---------------------------------------------------------------------------
// Engine test (phase 2: connectivity probe only, never an inference request)
// ---------------------------------------------------------------------------

// probeTimeout bounds each individual probe endpoint (§6: 3s each).
const probeTimeout = 3 * time.Second

// maxProbeBody caps how much of a probe response is read (1 MiB).
const maxProbeBody = 1 << 20

// probeEndpoints are the read-only GET probes, in order (§6). "health" is the
// gate (ok/reachable); the remaining endpoints identify capabilities.
var probeEndpoints = []struct{ name, path string }{
	{"health", "/health"},
	{"models", "/v1/models"},
	{"metrics", "/metrics"},
	{"slots", "/slots"},
	{"status", "/v1/status"},
	{"props", "/props"},
}

// capLabel maps capability names to the Chinese feature labels used in the
// partial-capability message (§5: state which features are unavailable).
var capLabel = map[string]string{
	"models":  "模型列表",
	"metrics": "实时指标",
	"slots":   "推理槽位",
	"status":  "服务状态",
	"props":   "引擎参数",
}

// probeOutcome is the result of one probe.
type probeOutcome struct {
	name string
	ok   bool   // 2xx + JSON + expected shape
	kind string // "" when ok; else "net"|"timeout"|"auth"|"incompatible"|"http"
	code int
	body []byte // raw body when the response was 2xx (≤ maxProbeBody)
}

func (h *Handler) engineTest(w http.ResponseWriter, r *http.Request) {
	var req engineTestRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			WriteError(w, http.StatusBadRequest, CodeBadRequest, "请求体不是合法 JSON")
			return
		}
	}
	baseURL := strings.TrimSpace(req.BaseURL)
	if baseURL == "" {
		baseURL = h.deps.Cfg.Get().Engine.BaseURL
	}
	if err := config.ValidateBaseURL(baseURL); err != nil {
		WriteError(w, http.StatusBadRequest, CodeConfigInvalid, "base_url: "+err.Error())
		return
	}
	if h.demoMode() {
		h.engineTestDemo(w, r, baseURL)
		return
	}
	h.engineTestReal(w, r, baseURL)
}

// engineTestDemo keeps the phase-1 behaviour for demo_mode=true (§6: demo
// mode keeps existing behaviour — probe /health only, demo notice).
func (h *Handler) engineTestDemo(w http.ResponseWriter, r *http.Request, baseURL string) {
	result := model.TestResult{DemoMode: true}
	target := strings.TrimRight(baseURL, "/") + "/health"
	client := &http.Client{Timeout: probeTimeout}
	httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
	if err != nil {
		WriteError(w, http.StatusBadRequest, CodeConfigInvalid, "base_url 无效: "+err.Error())
		return
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		result.OK = false
		result.Reachable = model.B(false)
		result.Message = "无法连接该地址。当前为演示模式,监控数据并非来自该引擎。"
		WriteJSON(w, http.StatusOK, result)
		return
	}
	defer resp.Body.Close()
	result.OK = resp.StatusCode == http.StatusOK
	result.Reachable = model.B(true)
	if resp.StatusCode == http.StatusOK {
		result.Message = "引擎地址可达(/health 返回 ok)。当前为演示模式,监控数据并非来自该引擎。"
		var body struct {
			Status  string `json:"status"`
			Model   string `json:"model"`
			Version string `json:"version"`
		}
		if json.NewDecoder(resp.Body).Decode(&body) == nil {
			result.Detail = &model.TestDetail{Status: body.Status, Model: body.Model, Version: body.Version}
		}
	} else {
		result.Message = "引擎地址有响应(HTTP " + strconv.Itoa(resp.StatusCode) + ")。当前为演示模式。"
	}
	WriteJSON(w, http.StatusOK, result)
}

// engineTestReal runs the full probe sequence (§6). /health gates ok and
// reachable; the other endpoints identify capabilities. Failures are
// classified per contract §5: 网络不可达 / 超时 / 认证失败 / 接口不兼容.
func (h *Handler) engineTestReal(w http.ResponseWriter, r *http.Request, baseURL string) {
	baseURL = strings.TrimRight(baseURL, "/")
	apiKey := strings.TrimSpace(h.deps.Cfg.APIKey())
	client := &http.Client{Timeout: probeTimeout}

	outcomes := make([]probeOutcome, 0, len(probeEndpoints))
	byName := make(map[string]probeOutcome, len(probeEndpoints))
	for _, ep := range probeEndpoints {
		o := probeEngine(r.Context(), client, baseURL, ep.name, ep.path, apiKey)
		outcomes = append(outcomes, o)
		byName[o.name] = o
	}

	result := model.TestResult{DemoMode: false}
	hl := byName["health"]

	// --- health gate -------------------------------------------------------
	switch hl.kind {
	case "net":
		result.OK, result.Reachable = false, model.B(false)
		result.Message = "网络不可达:无法连接 " + baseURL + "。请检查引擎地址,并确认引擎已启动。"
		WriteJSON(w, http.StatusOK, result)
		return
	case "timeout":
		result.OK, result.Reachable = false, model.B(false)
		result.Message = "超时:引擎未在 " + probeTimeout.String() + " 内响应。引擎可能正在加载模型,请稍后重试。"
		WriteJSON(w, http.StatusOK, result)
		return
	case "incompatible":
		result.OK, result.Reachable = false, model.B(true)
		result.Message = "接口不兼容:" + baseURL + " 的 /health 响应不是 Basalt 监控接口的 JSON 结构。"
		WriteJSON(w, http.StatusOK, result)
		return
	case "auth":
		result.OK, result.Reachable = false, model.B(true)
		result.Message = "认证失败:引擎拒绝了探测请求(401/403)。若引擎配置了 API Key,请在设置中核对。"
		WriteJSON(w, http.StatusOK, result)
		return
	case "http":
		result.OK, result.Reachable = false, model.B(true)
		if hl.code == http.StatusServiceUnavailable {
			result.Message = "服务尚未就绪(HTTP 503):引擎可能正在加载模型,请稍后重试。"
		} else {
			result.Message = "引擎有响应(HTTP " + strconv.Itoa(hl.code) + "),但 /health 未返回 status=ok。"
		}
		WriteJSON(w, http.StatusOK, result)
		return
	}
	// /health ok → ok=true, reachable=true (§6).
	result.OK = true
	result.Reachable = model.B(true)

	// --- capabilities ------------------------------------------------------
	detail := &model.TestDetail{Status: "ok", Capabilities: []string{"health"}}
	var missing []string
	authFailed := false
	for _, o := range outcomes[1:] { // everything after health
		if o.ok {
			detail.Capabilities = append(detail.Capabilities, o.name)
			continue
		}
		if o.kind == "auth" {
			authFailed = true
			continue
		}
		if label, known := capLabel[o.name]; known {
			missing = append(missing, label)
		}
	}

	// --- detail fields -----------------------------------------------------
	if hb := probeJSONObject(hl.body); hb != nil {
		if s, _ := hb["model"].(string); s != "" {
			detail.Model = s
		}
		if v, _ := hb["version"].(string); v != "" {
			detail.Version = v
		}
	}
	if detail.Model == "" {
		if mo := byName["models"]; mo.ok {
			detail.Model = firstModelID(mo.body)
		}
	}
	// §9.7 version priority: /props basalt.version → /metrics engine.version
	// → engine.lapilli.
	if p := byName["props"]; p.ok {
		if v := nestedString(p.body, "basalt", "version"); v != "" {
			detail.Version = v
		}
	}
	if detail.Version == "" {
		if me := byName["metrics"]; me.ok {
			detail.Version = firstNonEmpty(
				nestedString(me.body, "engine", "version"),
				nestedString(me.body, "engine", "lapilli"),
			)
		}
	}

	// --- message (§5/§6) ---------------------------------------------------
	parts := []string{"连接成功 · Basalt"}
	if detail.Model != "" {
		parts = append(parts, detail.Model)
	}
	switch {
	case authFailed:
		parts = append(parts, "认证失败:部分接口返回 401/403,请在设置中核对 API Key")
	case len(missing) == 0:
		parts = append(parts, "已识别实时指标和推理槽位")
	default:
		parts = append(parts, "部分功能不可用:"+strings.Join(missing, "、"))
	}
	result.Message = strings.Join(parts, " · ")
	result.Detail = detail
	WriteJSON(w, http.StatusOK, result)
}

// probeEngine issues one read-only GET probe and classifies the outcome.
func probeEngine(ctx context.Context, client *http.Client, baseURL, name, path, apiKey string) probeOutcome {
	o := probeOutcome{name: name}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
	if err != nil {
		o.kind = "net"
		return o
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		o.kind = classifyProbeError(err)
		return o
	}
	defer resp.Body.Close()
	o.code = resp.StatusCode

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		o.kind = "auth"
		return o
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		o.kind = "http"
		return o
	}
	// 2xx: require JSON, then verify the endpoint's expected shape.
	if ct := resp.Header.Get("Content-Type"); ct != "" && !strings.Contains(ct, "application/json") {
		o.kind = "incompatible"
		return o
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxProbeBody))
	if readErr != nil {
		o.kind = "net"
		return o
	}
	o.body = body
	if !json.Valid(body) {
		o.kind = "incompatible"
		return o
	}
	if name == "health" {
		// Shape ok iff it carries a status string; ok requires status=="ok".
		var hb struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(body, &hb) != nil || hb.Status == "" {
			o.kind = "incompatible"
			return o
		}
		o.ok = hb.Status == "ok"
		if !o.ok {
			o.kind = "http" // 2xx but status != ok
		}
		return o
	}
	o.ok = probeShapeOK(name, body)
	if !o.ok {
		o.kind = "incompatible"
	}
	return o
}

// probeShapeOK checks the per-endpoint JSON shape (§6 capability detection).
func probeShapeOK(name string, body []byte) bool {
	switch name {
	case "models":
		var m map[string]json.RawMessage
		if json.Unmarshal(body, &m) != nil {
			return false
		}
		if m["data"] != nil {
			var data []json.RawMessage
			return json.Unmarshal(m["data"], &data) == nil
		}
		if m["models"] != nil {
			var models []json.RawMessage
			return json.Unmarshal(m["models"], &models) == nil
		}
		return false
	case "metrics":
		// Expect the Basalt metrics document: an "engine" section plus
		// either "totals" or "live".
		var m map[string]json.RawMessage
		if json.Unmarshal(body, &m) != nil {
			return false
		}
		_, hasEngine := m["engine"]
		_, hasTotals := m["totals"]
		_, hasLive := m["live"]
		return hasEngine && (hasTotals || hasLive)
	case "slots":
		var arr []json.RawMessage
		if json.Unmarshal(body, &arr) == nil {
			return true
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(body, &m) == nil && m["slots"] != nil {
			var inner []json.RawMessage
			return json.Unmarshal(m["slots"], &inner) == nil
		}
		return false
	case "status", "props":
		var m map[string]json.RawMessage
		return json.Unmarshal(body, &m) == nil
	}
	return false
}

// classifyProbeError maps a transport error onto a probe failure kind.
func classifyProbeError(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	return "net"
}

// probeJSONObject decodes a probe body as a JSON object (nil when impossible).
func probeJSONObject(body []byte) map[string]any {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return nil
	}
	return m
}

// nestedString walks map→map by key chain and returns the string at the leaf.
func nestedString(body []byte, keys ...string) string {
	m := probeJSONObject(body)
	if m == nil {
		return ""
	}
	var cur any = m
	for _, k := range keys {
		cm, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = cm[k]
	}
	s, _ := cur.(string)
	return s
}

// firstModelID extracts the first model id from a /v1/models body
// ({"data":[{"id":...}]} or {"models":[{"id":...}]}).
func firstModelID(body []byte) string {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return ""
	}
	for _, key := range []string{"data", "models"} {
		arr, ok := m[key].([]any)
		if !ok || len(arr) == 0 {
			continue
		}
		if first, ok := arr[0].(map[string]any); ok {
			if id, _ := first["id"].(string); id != "" {
				return id
			}
		}
	}
	return ""
}

// firstNonEmpty returns the first non-empty string.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// isLoopback reports whether the request came from 127.0.0.1/::1.
func isLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func checkDates(from, to string) string {
	f, err1 := time.ParseInLocation("2006-01-02", from, time.Local)
	t, err2 := time.ParseInLocation("2006-01-02", to, time.Local)
	if err1 != nil || err2 != nil {
		return "日期格式无效(应为 YYYY-MM-DD)"
	}
	if t.Before(f) {
		return "from 不能晚于 to"
	}
	return ""
}

func parseIntParam(q url.Values, key string, def int) (int, string) {
	s := q.Get(key)
	if s == "" {
		return def, ""
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, key + " 必须为整数"
	}
	if v < 1 {
		return 0, key + " 必须 ≥1"
	}
	return v, ""
}

func round1(v float64) float64 {
	return float64(int64(v*10+0.5)) / 10
}
