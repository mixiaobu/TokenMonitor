package api

import (
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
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
	// 正式栈仅在 Options.DemoDB 置位时打开 mock.db(测试/响应式服务器);
	// 常规桌面路径为 nil——该路径 DemoMode 恒 false,所有读走 RealDB。
	DB *storage.DB
	// RealDB is the production database (monitor.db) — queried when
	// DemoMode=false (real Basalt mode). May be nil in early tests,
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
	// Relisten hot-swaps the built-in HTTP listener to addr ("host:port")
	// when PUT /settings changes network.port / network.bind_address.
	// server.New wires it to Server.Relisten when nil.
	// Returning an *PortInUseError makes the handler answer 409 + code
	// port_in_use; any other error answers 500. Both roll the persisted
	// network config back to the still-active listener. Nil = no hot
	// re-listen support: port/bind changes keep the restart_required
	// semantics.
	Relisten func(addr string) error
	// CurrentAddr returns the address the service is actually listening on
	// ("host:port"; "" when unknown). server.New wires it to
	// Server.CurrentAddr when nil. Used to detect "already listening
	// there" and to report the surviving address in error messages.
	CurrentAddr func() string
	// SlowLog 是 summary/overview 全链路阶段计时记录器（v1.0.5R2 §4）：
	// handler 侧记录，GET /api/v1/debug/slowlog 经 server.Options.SlowLog
	// 读取（app 启动接线）。nil = 不记录（所有记录点 nil-safe 短路）。
	SlowLog *SlowLogRecorder
	// TodayCache 是「已提交统计快照」缓存（v1.0.5 §6 + v1.0.6 §2）：
	// overview 命中判定与发布、清理失效、SSE snapshot 的 Today 块同 revision
	// 读取；nil = 不缓存（单元测试/旧接线，overview 恒走权威 DB 路径，行为
	// 不变）。app 启动接线（与托盘共用同一实例）。
	TodayCache *collector.TodayCache
}

// demoMode reports the current data source: true = demo, false = real Basalt.
// Uses the cheap DemoMode() read — Get() would recompute the network fields
// (OS adapter enumeration) on every call, and this runs per request (directly
// and via activeDB()).
func (h *Handler) demoMode() bool { return h.deps.Cfg.DemoMode() }

// activeDB returns the database matching the current data source: mock.db in
// demo mode, monitor.db in real mode. 正式栈 DemoMode 恒 false(本就走 RealDB);
// DemoMode=true 且 DB 为 nil(防御:测试注入 DemoDB 后才可能翻转)时回退
// RealDB。无 RealDB 的接线（单元测试形态）保持用 DB 服务两种模式。
func (h *Handler) activeDB() *storage.DB {
	if h.demoMode() && h.deps.DB != nil {
		return h.deps.DB
	}
	if h.deps.RealDB != nil {
		return h.deps.RealDB
	}
	return h.deps.DB
}

// Handler serves the /api/v1 routes.
type Handler struct {
	deps Deps
	// net caches NIC-address enumeration off the request path.
	net *netCache
}

// New builds the API handler.
func New(d Deps) *Handler {
	return &Handler{
		deps: d,
		net:  newNetCache(d.Cfg),
	}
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
	// 统计内部信息（路径/schema/通道/引擎/对账）：loopback-only（v1.0.6 §3）。
	mux.HandleFunc("GET /api/v1/usage/diagnostics", h.usageDiagnostics)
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
	// async NIC-address block (manual refresh: ?refresh=1).
	mux.HandleFunc("GET /api/v1/settings/network", h.settingsNetwork)
	mux.HandleFunc("POST /api/v1/engine/test", h.engineTest)
}

// ---------------------------------------------------------------------------
// Simple endpoints
// ---------------------------------------------------------------------------

// health serves GET /api/v1/health. server_time 与 server_today 取自同一个
// now：二者永不矛盾。server_today（主机本地时区 YYYY-MM-DD）是统计日的
// 唯一权威（v1.0.2 契约 §4），SSE hello 的同名字段由 server 包同源提供。
func (h *Handler) health(w http.ResponseWriter, _ *http.Request) {
	now := time.Now()
	WriteJSON(w, http.StatusOK, healthResponse{
		Status:      "ok",
		Version:     config.Version,
		DemoMode:    h.demoMode(),
		ServerTime:  now.UnixMilli(),
		ServerToday: now.Format(dateLayout),
	})
}

// overview assembles the first-screen payload. `today` goes through the SAME
// channel-A-driven builder as usage/summary (same source,
// same values, so overview.today == summary.today holds by construction).
// usage_completeness + today_gaps feed the low-interference "统计不完整"
// marker: hover/click shows 统计开始时间 (usage_started_at),
// 数据来源 (demo_mode), 缺口时间 (today_gaps), 受影响指标 (completeness).
//
// v1.0.6 §2 已提交快照缓存：权威重建成功后发布概览级快照
// （TodayCache.PublishSnapshot，携带构建前读取的 revision）；后续请求
// 命中条件 = 完整发布 + 日键相符 + revision 与当前一致 → 纯内存响应
// （零 DB）。提交（usageevent sink → Adopt）或清理（Invalidate）作
// 完整发布标记的作废，下一次请求惰性重建——「提交成功后才发布」由 Adopt
// 的作废语义保证（禁止提交前更新对外缓存）。SSE snapshot 的 Today 块经
// 同一缓存（collector.TodayCache.GetSnapshot）保持同 revision。
func (h *Handler) overview(w http.ResponseWriter, _ *http.Request) {
	rec := h.deps.SlowLog
	t0 := time.Now()
	defer func() { rec.Record(slowScopeOverview, SlowPhaseHandlerTotal, time.Since(t0), 0) }()
	now := time.Now()
	todayStr := now.Format(dateLayout)
	// 快照命中：完整发布且 revision 一致 → 零 DB 纯内存响应。
	if snap, ok := h.publishedTodaySnapshot(now); ok {
		rec.Record(slowScopeOverview, SlowPhaseSnapshotHit, 0, int64(len(snap.TodayGaps)))
		h.writeOverview(w, snap.Today, snap.Completeness, snap.TodayGaps,
			snap.FirstRecordedAt, snap.AggregatesOK)
		return
	}
	ur := usageRange{Kind: "today", From: todayStr, To: todayStr, Days: 1}
	fms, tme, err := rangeBounds(ur)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, CodeInternal, "今日范围计算失败: "+err.Error())
		return
	}
	// revision 在构建前读取：构建期间落地的提交会把 current 推到 rev+1，
	// 发布快照标记 rev——下一次请求 revision 不符即重建（禁止把提交后
	// 的 revision 冒充到含提交的数据上）。
	rev := h.currentUsageRevision()
	summary, statsOK := h.buildSummary(slowScopeOverview, ur, fms, tme)
	today := todayStatsFromSummary(summary)
	// 今日缺口明细(「统计不完整」浮层用);无缺口→空数组而非 null。
	gaps := h.todayGaps(todayStr)
	// 权威重建完成 → 发布概览级已提交快照（提交成功后才发布的读侧对应面）。
	if h.deps.TodayCache != nil {
		h.deps.TodayCache.PublishSnapshot(collector.UsageSnapshot{
			Revision:        rev,
			Day:             todayStr,
			Today:           today,
			Completeness:    summary.Completeness,
			TodayGaps:       gaps,
			FirstRecordedAt: summary.FirstRecordedAt,
			AggregatesOK:    statsOK,
			PublishedAtMS:   time.Now().UnixMilli(),
		})
	}
	h.writeOverview(w, today, summary.Completeness, gaps, summary.FirstRecordedAt, statsOK)
}

// writeOverview 组装 overview 响应体（快照命中与权威重建共用；hub 状态
// 为纯内存读取，两路径同价）。
func (h *Handler) writeOverview(w http.ResponseWriter, today model.TodayStats, completeness string,
	gaps []model.UsageGap, firstRecordedAt int64, aggregatesOK bool) {
	// hub_state：采集器状态读取合计（含采集器锁等待——慢时另有
	// scope=collector 的 collector_lock 条目精确归因）。
	tHub := time.Now()
	engine := h.deps.Hub.EngineStatus()
	live := h.deps.Hub.LiveState()
	h.deps.SlowLog.Record(slowScopeOverview, SlowPhaseHubState, time.Since(tHub), 0)
	resp := overviewResponse{
		DemoMode:          h.demoMode(),
		Engine:            engine,
		Today:             today,
		Live:              live,
		UsageStartedAt:    firstRecordedAt,
		UsageCompleteness: completeness,
		AggregatesOK:      aggregatesOKPtr(aggregatesOK),
		TodayGaps:         gaps,
	}
	if resp.TodayGaps == nil {
		resp.TodayGaps = []model.UsageGap{}
	}
	if resp.Engine.Name == "" { // collector not started yet (tests)
		resp.Engine.Name = "Basalt"
	}
	writeJSONMeasured(w, http.StatusOK, resp, h.deps.SlowLog, slowScopeOverview)
}

// todayGaps 读取今日缺口明细（查询失败 → 空数组：缺口明细是装饰面，
// 不让瞬时 DB 故障打挂 overview 主体；权威数字的失败语义由 aggregates_ok 承载）。
func (h *Handler) todayGaps(todayStr string) []model.UsageGap {
	rec := h.deps.SlowLog
	timer := beginDBPhase(rec, slowScopeOverview, SlowPhaseDBGapsForDay, h.activeDB())
	gaps, gerr := h.activeDB().GapsForDay(todayStr)
	if gerr != nil {
		timer.end(0)
		return []model.UsageGap{}
	}
	timer.end(int64(len(gaps)))
	if gaps == nil {
		gaps = []model.UsageGap{}
	}
	return gaps
}

// publishedTodaySnapshot 报告 overview 的已提交快照是否命中（v1.0.6 §2
// 同 revision 契约）：完整发布（PublishSnapshot 后无新提交作废）+ 日键
// 相符 + 快照 revision 与当前 usage revision 一致。
func (h *Handler) publishedTodaySnapshot(now time.Time) (collector.UsageSnapshot, bool) {
	if h.deps.TodayCache == nil {
		return collector.UsageSnapshot{}, false
	}
	snap, ok := h.deps.TodayCache.GetPublishedSnapshot(now)
	if !ok {
		return snap, false
	}
	return snap, snap.Revision == h.currentUsageRevision()
}

// currentUsageRevision 返回当前 usage revision（快照命中判定；
// UsageNotifier 未实现 RevisionProvider 或为 nil → 0：无事件流的接线
// （单元测试/旧接线）下完整发布恒视为命中，快照新鲜度由 Adopt/Invalidate
// 作废机制维持）。
func (h *Handler) currentUsageRevision() int64 {
	if p, ok := h.deps.UsageNotifier.(RevisionProvider); ok {
		return p.CurrentRevision()
	}
	return 0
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

// resolveGranularity applies the contract §1 trend rules: today/yesterday/
// custom spans ≤2 days → hour; 7d/30d/custom multi-day → day. An explicit
// granularity must satisfy the same validity rules (hour only where hour is
// the automatic choice's window).
func resolveGranularity(q url.Values, ur usageRange) (string, string, bool) {
	hourOK := ur.Kind == "today" || ur.Kind == "yesterday" || (ur.Kind == "custom" && ur.Days <= 2)
	auto := "day"
	if hourOK {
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
	rec := h.deps.SlowLog
	t0 := time.Now()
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
	scope := slowScopeSummaryPrefix + ur.Kind // usage/summary:<range>
	defer func() { rec.Record(scope, SlowPhaseHandlerTotal, time.Since(t0), 0) }()
	summary, statsOK := h.buildSummary(scope, ur, fms, tme)
	writeJSONMeasured(w, http.StatusOK, summaryResponse{DemoMode: h.demoMode(), Summary: summary, AggregatesOK: aggregatesOKPtr(statsOK)}, rec, scope)
}

// buildSummary assembles usage/summary(v1.0.5 契约 §七 + §7.3 来源统一):
//
//   - 通道A(daily_usage 增量聚合)为主源:窗口内存在日行时,token/请求/缓存/
//     prefill 全部取自这些行(同一快照),cache_hit_rate = Σcached/Σinput 在
//     同一行集上计算(§一:整数口径,非逐日平均)。
//   - 通道B(request_log 聚合)仅作 Token 兜底:窗口内没有任何日行时。若通道B
//     有行而通道A未覆盖窗口 → completeness="unknown"(通道A无法背书,§二词表)。
//   - 平均生成速率(avg_decode_tok_s/decode_sample_count)唯一权威来源 = 持久
//     聚合(usage_hourly/decode_ms 口径,UsageHourlyAgg);request_log 聚合只用
//     于单请求展示与 Token 兜底(§7.3——解决旧版「加权平均恒取通道B」的契约
//     偏差)。持久聚合对明细缺失/环形溢出/仅清理请求/明细过期/长期历史稳健。
//
// 返回的 ok 报告本范围 Token 数字是否可信(v1.0.5R2 §6 粒度裁定):
// 仅当「两个权威来源都拿不到数字」才 false——通道A(daily_usage)失败且
// 通道B(request_log 聚合)也失败(或 A 无日行且 B 失败)。单一来源失败
// 不整体降级:A 失败时 B 接管数字(completeness=unknown 承载 A 缺口);
// B 失败时 A 驱动(B 结果未被使用);持久聚合(usage_hourly)失败只影响
// 平均生成速率(AvgDecodeTokS=nil 承载)。局部缺口(日行缺失)由
// completeness 逐日/逐范围承载,不进 ok。查询失败 ≠ 真实 0(v1.0.5 §7.3)
// ——ok=false 时 UI 显示暂不可用或保留最后有效值+过期标记,绝不把失败
// 渲染成真实 0,也不覆盖已确认历史。
// overview.today 同样走这里,I1(overview == summary)由构造保证。
func (h *Handler) buildSummary(scope string, ur usageRange, fms, tme int64) (model.UsageSummary, bool) {
	db := h.activeDB()
	rec := h.deps.SlowLog
	summary := model.UsageSummary{Range: ur.Kind, From: ur.From, To: ur.To}
	ok := true

	// 平均生成速率:持久聚合(usage_hourly/decode_ms)唯一权威来源(§7.3)。
	timer := beginDBPhase(rec, scope, SlowPhaseDBHourlyAgg, db)
	hAgg, hErr := db.UsageHourlyAgg(ur.From, ur.To)
	timer.end(hAgg.Rows)
	switch {
	case hErr != nil:
		log.Printf("usage/summary 持久聚合失败: %v", hErr)
	default:
		summary.AvgDecodeTokS = hAgg.WeightedAvgDecodeTokS()
		summary.DecodeSampleCount = hAgg.DecodeBuckets
	}

	timer = beginDBPhase(rec, scope, SlowPhaseDBDailyWindow, db)
	a, aErr := dailyWindowSum(db, ur.From, ur.To, ur.Days)
	dailyRows := int64(0)
	if a != nil {
		dailyRows = int64(a.rows)
	}
	timer.end(dailyRows)
	if aErr != nil {
		log.Printf("usage/summary 通道A日行查询失败: %v", aErr)
	}
	// 通道B聚合(v1.0.6 §2 聚合下推):request_log 扫描仅作 Token 兜底——
	// 窗口内通道A已有日行时数字全部来自 A,聚合跳过(1M 库全年扫描实测
	// ~4s,今日 ~1.6s,均为纯浪费);仅在 A 失败或无日行(需要 B 兜底)时
	// 执行;§7.3 语义不变(ok 仅双权威来源全灭才 false)。
	var agg storage.AggTotals
	var aggErr error
	if aErr != nil || a.rows == 0 {
		timer = beginDBPhase(rec, scope, SlowPhaseDBAggregate, db)
		agg, aggErr = db.Aggregate(fms, tme)
		timer.end(agg.RequestCount)
		if aggErr != nil {
			log.Printf("usage/summary 通道B聚合失败: %v", aggErr)
		}
	}
	switch {
	case aErr == nil && a.rows > 0:
		// —— 通道A驱动(契约 §七)——数字来自 A,可信(单源失败不降级)——
		summary.TotalTokens = a.total
		summary.InputTokens = a.input
		summary.OutputTokens = a.output
		summary.CachedTokens = a.cached
		summary.RequestCount = a.requests
		summary.PrefillTokens = a.prefill
		summary.DailyAvgTokens = storage.Round1(float64(a.total) / float64(ur.Days))
		if a.input > 0 {
			rate := float64(a.cached) / float64(a.input)
			summary.CacheHitRate = &rate
		}
		summary.Completeness = windowCompleteness(a)
	case aErr == nil && aggErr == nil:
		// —— 通道B兜底(窗口内无通道A日行)——数字来自 B,可信——
		summary.TotalTokens = agg.TotalTokens
		summary.InputTokens = agg.InputTokens
		summary.OutputTokens = agg.OutputTokens
		summary.CachedTokens = agg.CachedTokens
		summary.RequestCount = agg.RequestCount
		summary.PrefillTokens = nil // AggTotals 不聚合 prefill(请求明细侧字段)
		summary.DailyAvgTokens = storage.Round1(float64(agg.TotalTokens) / float64(ur.Days))
		summary.CacheHitRate = agg.CacheHitRate()
		if agg.RequestCount > 0 {
			// 通道B有数据而通道A未覆盖:完整性无法背书(§二 unknown)。
			summary.Completeness = "unknown"
		} else {
			timer = beginDBPhase(rec, scope, SlowPhaseDBCompleteness, db)
			comp, cerr := db.CompletenessForRange(ur.From, ur.To)
			timer.end(0)
			if cerr == nil && comp != "" {
				summary.Completeness = comp
			} else {
				summary.Completeness = "empty"
			}
		}
	case aErr != nil && aggErr == nil:
		// 通道A查询失败但通道B可用:Token 仍走B兜底(B 数字可信,ok 保持
		// true),通道A无法背书覆盖率 → unknown(不伪装成「无记录」)。
		summary.TotalTokens = agg.TotalTokens
		summary.InputTokens = agg.InputTokens
		summary.OutputTokens = agg.OutputTokens
		summary.CachedTokens = agg.CachedTokens
		summary.RequestCount = agg.RequestCount
		summary.PrefillTokens = nil
		summary.DailyAvgTokens = storage.Round1(float64(agg.TotalTokens) / float64(ur.Days))
		summary.CacheHitRate = agg.CacheHitRate()
		summary.Completeness = "unknown"
	default:
		// 通道A与通道B双双失败(或 A 无日行且 B 失败):Token 数字两个权威
		// 来源都拿不到 → 零值 + ok=false(v1.0.5R2 §6:ok 仅此情形为 false)——
		// handler 发 aggregates_ok=false,UI 显示「暂不可用」
		// (绝不伪装真实 0/无记录,也不隐藏真实缺口)。
		ok = false
		summary.Completeness = "empty"
	}
	if summary.Completeness == "" {
		summary.Completeness = "empty"
	}
	// FirstRecordedAt 是装饰性锚点(「统计开始时间」):失败不进 ok,
	// 保持 0(UI 不展示),与数字权威性解耦。
	timer = beginDBPhase(rec, scope, SlowPhaseDBFirstRecord, db)
	if first, err := db.FirstRecordedAt(); err == nil {
		summary.FirstRecordedAt = first
	}
	timer.end(0)
	return summary, ok
}

// aggregatesOKPtr 把查询成功标记转成 DTO 指针(v1.0.5 契约 §7.3):
// true → nil(字段省略,向前兼容——老客户端忽略,缺失即视为可信);
// false → &false(至少一个权威查询失败,数字不可信)。
func aggregatesOKPtr(ok bool) *bool {
	if ok {
		return nil
	}
	v := false
	return &v
}

// todayStatsFromSummary 把日汇总投影为今日快照字段。overview.today 与
// usage_updated 事件的 today（handlers_cleanup.go）共用同一投影，
// overview.today == summary.today 由构造保证（单一事实源）。
func todayStatsFromSummary(s model.UsageSummary) model.TodayStats {
	return model.TodayStats{
		TotalTokens:   s.TotalTokens,
		InputTokens:   s.InputTokens,
		OutputTokens:  s.OutputTokens,
		CachedTokens:  s.CachedTokens,
		RequestCount:  s.RequestCount,
		AvgDecodeTokS: s.AvgDecodeTokS,
	}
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
	w, _, err := dailyWindowItems(db, from, to, wantDays)
	return w, err
}

// dailyWindowItems 是 dailyWindowSum 的明细变体:除窗口聚合外同时返回
// 日行 DTO 列表(usage/status 的按日缺口汇总 gap_count/completeness 消费,
// 避免二次读取)。
func dailyWindowItems(db *storage.DB, from, to string, wantDays int) (*channelAWindow, []model.DailyStat, error) {
	paged, err := db.DailyPage(from, to, 1, 400, "date", "asc")
	if err != nil {
		return nil, nil, err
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
	return w, paged.Items, nil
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
	// 趋势权威口径(v1.0.5 契约 §7.3 延伸):通道A持久聚合优先、request_log
	// 兜底仅限监控覆盖窗口内的无存储行桶、首观测前的回填桶省略——趋势与
	// summary/daily 同屏一致(新装回填矛盾修复,详见 TrendBucketsUnified)。
	points, err := h.activeDB().TrendBucketsUnified(fms, tme, gran)
	if err != nil {
		// 用户文案不透传 SQL/堆栈;内部错误进日志。
		log.Printf("usage/trend 聚合失败: %v", err)
		WriteError(w, http.StatusInternalServerError, CodeInternal, "用量趋势加载失败,请稍后重试")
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
		to = now.Format(dateLayout)
	}
	if from == "" {
		from = now.AddDate(0, 0, -29).Format(dateLayout)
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
	if !storage.IsValidDailySort(sort) {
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
		log.Printf("usage/daily 查询失败: %v", err)
		WriteError(w, http.StatusInternalServerError, CodeInternal, "每日统计加载失败,请稍后重试")
		return
	}
	WriteJSON(w, http.StatusOK, dailyPageResponse{DemoMode: h.demoMode(), Page: paged})
}

func (h *Handler) usageRequests(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	now := time.Now()
	from, to := q.Get("from"), q.Get("to")
	if to == "" {
		to = now.Format(dateLayout)
	}
	if from == "" {
		from = now.AddDate(0, 0, -6).Format(dateLayout)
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
	if !storage.IsValidRequestSort(sort) {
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
		log.Printf("usage/requests 查询失败: %v", err)
		WriteError(w, http.StatusInternalServerError, CodeInternal, "请求记录加载失败,请稍后重试")
		return
	}
	resp := requestLogPageResponse{DemoMode: h.demoMode(), Page: paged}
	//「已记录 N / 可确认 M」。recorded = 窗口内通道B明细计数
	// (不受 model/status 过滤影响);confirmable = 同窗口通道A确认请求数,
	// 仅当窗口按本地日对齐且通道A覆盖全部日行时给出,否则 null(前端隐藏)。
	// v1.0.6 §2:RequestsReconciliation 轻量版(覆盖索引 COUNT 替代全量
	// 聚合,1M 库 7d 窗口 ~3s → ~16ms)——本端点只消费请求计数。
	fms, tme, ferr := rangeBounds(usageRange{Kind: "custom", From: from, To: to})
	if ferr == nil {
		if rec, rerr := h.activeDB().RequestsReconciliation(fms, tme); rerr == nil && rec != nil {
			resp.Recorded = model.I64(rec.ChannelBRequests)
			if rec.Aligned && rec.ChannelARequests > 0 {
				resp.Confirmable = model.I64(rec.ChannelARequests)
			}
		}
	}
	WriteJSON(w, http.StatusOK, resp)
}

// reconForWindow computes the 通道A/通道B reconciliation for a day-aligned
// [fms,tms) window. storage.ReconciliationCoverage 是权威实现：
// 窗口必须本地午夜对齐且覆盖的每个本地日在 daily_usage 有行，缺失日 →
// Aligned=false（覆盖率全 nil，计数仍填）；分母 ≤0 → 覆盖率 nil。
func reconForWindow(db *storage.DB, fms, tms int64) *model.ReconciliationCoverage {
	rec, err := db.ReconciliationCoverage(fms, tms)
	if err != nil {
		return nil
	}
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

// usageStatus serves GET /api/v1/usage/status — 公开脱敏面（v1.0.6 契约 §3）：
// completeness、按日缺口（first_recorded→今日）、今日缺口明细、保留天数、
// 计数类、采集器公开子集。不含绝对路径/schema/通道内部/引擎内部——
// 所有调用方（含局域网）可读，不再 403。
//
// 内部详细信息（路径/schema/通道A·B 内部/引擎累计/对账覆盖率）在
// GET /api/v1/usage/diagnostics（loopback-only）。
func (h *Handler) usageStatus(w http.ResponseWriter, _ *http.Request) {
	db := h.activeDB()
	s := h.deps.Cfg.Get()

	// 内部查询错误进日志,用户文案统一为可理解的加载失败提示(不透传 SQL)。
	firstRecordedAt, err := db.FirstRecordedAt()
	if err != nil {
		log.Printf("usage/status 查询首次记录时间失败: %v", err)
		WriteError(w, http.StatusInternalServerError, CodeInternal, "统计数据加载失败,请稍后重试")
		return
	}
	recentGaps, err := db.RecentGaps(recentGapsLimit)
	if err != nil {
		log.Printf("usage/status 查询缺口记录失败: %v", err)
		WriteError(w, http.StatusInternalServerError, CodeInternal, "统计数据加载失败,请稍后重试")
		return
	}
	if recentGaps == nil {
		recentGaps = []model.UsageGap{}
	}
	todayGaps := h.todayGaps(time.Now().Format(dateLayout))

	demo := h.demoMode()
	mode := "real"
	if demo {
		mode = "demo"
	}
	collectorPub := model.CollectorStatusInfo{
		Mode:              mode,
		MetricsIntervalMS: s.Collection.EngineIntervalMS,
		SlotsIntervalMS:   s.Collection.SlotsIntervalMS,
	}
	// 采集器连接/轮询公开子集（engine_url/last_error 属内部面，在 diagnostics）。
	if st, ok := h.deps.Hub.AccountingStatus(); ok {
		collectorPub.Connected = st.Connected
		collectorPub.LastPollAt = st.LastPollAt
		collectorPub.LastMetricsAt = st.LastMetricsAt
	} else {
		collectorPub.Connected = demo
	}

	// 总体完整性/按日缺口汇总/计数：[首条记录日, 今日] 全量日行窗口
	// （一次 DailyPage 读取，≤366 行；公开面不触发 request_log 聚合）。
	nowT := time.Now()
	toStr := nowT.Format(dateLayout)
	fromStr := toStr
	if firstRecordedAt > 0 {
		fromStr = time.UnixMilli(firstRecordedAt).In(time.Local).Format(dateLayout)
	}
	completeness := "empty"
	var dailyGaps []DailyGapSummary
	var counts UsageCounts
	fT, err1 := time.ParseInLocation(dateLayout, fromStr, time.Local)
	tT, err2 := time.ParseInLocation(dateLayout, toStr, time.Local)
	if err1 == nil && err2 == nil {
		days := int(tT.Sub(fT).Hours()/24) + 1
		a, items, aErr := dailyWindowItems(db, fromStr, toStr, days)
		switch {
		case aErr == nil && a.rows > 0:
			completeness = windowCompleteness(a)
			counts.RequestsConfirmed = a.requests
			counts.DailyRows = int64(a.rows)
			for _, it := range items {
				if it.GapCount > 0 || it.Completeness != "complete" {
					dailyGaps = append(dailyGaps, DailyGapSummary{
						Date: it.Date, GapCount: it.GapCount, Completeness: it.Completeness,
					})
				}
			}
		case firstRecordedAt > 0:
			completeness = "unknown" // 通道B有记录、通道A无日行:无法背书
		}
	}
	if n, cerr := db.CountUsageGaps(); cerr == nil {
		counts.GapsRecorded = n
	}
	if dailyGaps == nil {
		dailyGaps = []DailyGapSummary{}
	}

	WriteJSON(w, http.StatusOK, UsageStatusPublicResponse{
		DemoMode:        demo,
		Completeness:    completeness,
		FirstRecordedAt: firstRecordedAt,
		Retention: model.UsageRetentionInfo{
			RequestDays: s.Collection.RequestRetentionDays,
			HistoryDays: s.Collection.HistoryRetentionDays,
		},
		TodayGaps:  todayGaps,
		RecentGaps: recentGaps,
		DailyGaps:  dailyGaps,
		Counts:     counts,
		Collector:  collectorPub,
	})
}

// usageDiagnostics serves GET /api/v1/usage/diagnostics — loopback-only
// （v1.0.6 契约 §3）：data-dir / DB 路径、schema 版本、采集器全量状态、
// first_recorded、保留配置、最近缺口、引擎累计块与通道A/B 内部状态、
// 总体完整性与对账覆盖率。远程调用方 403 forbidden_remote（与拆分前
// usage/status 的远程行为一致）——局域网 UI 不再请求本端点。
//
// 响应形状 = 拆分前 /api/v1/usage/status 的完整 UsageStatusResponse
// （向后兼容：本机前端诊断区块直接渲染旧形状字段）。
func (h *Handler) usageDiagnostics(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		WriteError(w, http.StatusForbidden, CodeForbiddenRemote, "仅允许从本机(127.0.0.1)访问统计数据内部信息")
		return
	}
	db := h.activeDB()
	s := h.deps.Cfg.Get()

	// 内部查询错误进日志,用户文案统一为可理解的加载失败提示(不透传 SQL)。
	schemaVersion, err := db.SchemaVersion()
	if err != nil {
		log.Printf("usage/diagnostics 查询 schema 版本失败: %v", err)
		WriteError(w, http.StatusInternalServerError, CodeInternal, "统计数据加载失败,请稍后重试")
		return
	}
	firstRecordedAt, err := db.FirstRecordedAt()
	if err != nil {
		log.Printf("usage/diagnostics 查询首次记录时间失败: %v", err)
		WriteError(w, http.StatusInternalServerError, CodeInternal, "统计数据加载失败,请稍后重试")
		return
	}
	gaps, err := db.RecentGaps(recentGapsLimit)
	if err != nil {
		log.Printf("usage/diagnostics 查询缺口记录失败: %v", err)
		WriteError(w, http.StatusInternalServerError, CodeInternal, "统计数据加载失败,请稍后重试")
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
	// mock_db 同款守卫：正式栈 Deps.DB 恒 nil（仅 Options.DemoDB 置位时打开
	// mock.db），nil 接收者调 Path() 会 panic（net/http 按连接 recover——
	// 端点每次请求都失败但进程不死）。缺省语义：空串 = 无 demo 库。
	mockDBPath := ""
	if h.deps.DB != nil {
		mockDBPath = h.deps.DB.Path()
	}
	resp := model.UsageStatusResponse{
		DataDir:         s.About.DataDir,
		MonitorDB:       monitorDBPath,
		MockDB:          mockDBPath,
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
	// real mode unknown (false). 读取一次,下方通道B fallback 复用(accSt/accOK)。
	accSt, accOK := h.deps.Hub.AccountingStatus()
	if accOK {
		resp.Collector.Connected = accSt.Connected
		resp.Collector.LastPollAt = accSt.LastPollAt
		resp.Collector.LastMetricsAt = accSt.LastMetricsAt
		resp.Collector.LastError = accSt.LastError
		if accSt.EngineURL != "" {
			resp.Collector.EngineURL = accSt.EngineURL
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

	// —— 通道A/B状态 + 总体完整性 + 对账覆盖率 ——
	// 通道状态：采集器 hub 的权威上报优先；hub 不上报（测试桩等）时由存储推导。
	// accSt/accOK 复用上方采集器连接状态的同一次读取（不重复调用）。
	var connected bool
	var lastPollAt int64
	if accOK {
		connected, lastPollAt = accSt.Connected, accSt.LastPollAt
	}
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
	toStr := nowT.Format(dateLayout)
	fromStr := toStr
	if firstRecordedAt > 0 {
		fromStr = time.UnixMilli(firstRecordedAt).In(time.Local).Format(dateLayout)
	}
	if fms, tme, rerr := rangeBounds(usageRange{Kind: "custom", From: fromStr, To: toStr}); rerr == nil {
		fT, err1 := time.ParseInLocation(dateLayout, fromStr, time.Local)
		tT, err2 := time.ParseInLocation(dateLayout, toStr, time.Local)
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
		date = time.Now().Format(dateLayout)
	}
	if _, _, err := storage.DayRangeMS(date); err != nil {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "date 必须为 YYYY-MM-DD")
		return
	}
	buckets, err := db.UsageHourly(date)
	if err != nil {
		log.Printf("usage/hourly 查询小时桶失败: %v", err)
		WriteError(w, http.StatusInternalServerError, CodeInternal, "小时统计加载失败,请稍后重试")
		return
	}
	if len(buckets) == 0 {
		// Rollup never refreshed for this day → aggregate live from request_log.
		buckets, err = db.UsageHourlyLive(date)
		if err != nil {
			log.Printf("usage/hourly 聚合小时桶失败: %v", err)
			WriteError(w, http.StatusInternalServerError, CodeInternal, "小时统计加载失败,请稍后重试")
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
// Helpers
// ---------------------------------------------------------------------------

// dateLayout 是本地日期字符串（YYYY-MM-DD）的唯一布局：health 的
// server_today、各用量端点的今日缺省、日期参数解析共用同一常量。
const dateLayout = "2006-01-02"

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
	f, err1 := time.ParseInLocation(dateLayout, from, time.Local)
	t, err2 := time.ParseInLocation(dateLayout, to, time.Local)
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
