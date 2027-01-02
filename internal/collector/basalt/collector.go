// collector.go — BasaltCollector: Basalt 引擎的 collector.Collector 实现
// (contract §4)。
//
// Ownership: this file + client/polling/reconnect/mapping. The /metrics+/slots
// JSON → state mapping lives in the metrics package
// (internal/collector/basalt/metrics) behind the frozen engineMetrics seam
// (below); this file owns the collector surface: lifecycle, connection-state
// display, enrichment, caching, DB commits and event emission.
//
// Red lines honored:
//   - Today() reads monitor.db same-day aggregates ONLY — engine cumulative
//     totals are NEVER written into today's usage (user red line).
//   - Completed requests are committed through the metrics package's OnMetrics
//     rows with
//     instance-prefixed IDs (<instance>:r_NNNN) so engine restarts cannot
//     collide with previous-instance rows.
//   - Offline: last snapshot + history are retained, never zeroed, speeds
//     never fabricated (reconnect.go state machine + LiveState filtering).
package basalt

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/url"
	"sync"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/basalt/metrics"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
	"tokenmonitor/internal/usageevent"
)

// errNoBaseURL: NewBasaltCollector wiring guard — an engine collector without
// a configured engine address fails at construction (loud), not at first fetch.
var errNoBaseURL = errors.New("basalt: 未配置引擎地址(BaseURL 为空)")

// ---------------------------------------------------------------------------
// frozen seam: consumer-side view of the metrics package
// ---------------------------------------------------------------------------

// engineMetrics is the consumer-side interface for the metrics package
// (internal/collector/basalt/metrics; exported type Engine, wired at
// integration — metrics.NewEngine() satisfies it). Method names and signatures
// are frozen; signature types are derived from internal/model/types.go,
// internal/collector/collector.go and internal/storage/sqlite.go. The metrics
// Engine is internally locked: callers never synchronize around it beyond their
// own collector lock.
type engineMetrics interface {
	// OnMetrics feeds one raw /metrics body. Returns the completed-request
	// rows for storage.CommitRequests — IDs already instance-prefixed
	// (<instance>:r_NNNN,防跨重启冲突) — and reports whether the engine
	// instance anchor changed (restart detection, contract §4).
	OnMetrics(body []byte, now time.Time) (completed []storage.RequestLogRow, instanceChanged bool, err error)

	// OnSlots feeds one raw /slots body and returns the active-request
	// display list.
	OnSlots(body []byte, now time.Time) ([]model.RequestInfo, error)

	// Status returns the engine status parsed from the latest /metrics body.
	// The collector layers connection state + enrichment on top.
	Status() model.EngineStatus

	// Live returns the live state parsed from the latest /metrics body.
	Live() model.LiveState

	// Throughput returns the local throughput ring: one real point per
	// OnMetrics (1h bounded, real timestamps, never interpolated).
	Throughput() []model.ThroughputPoint

	// SystemHistory returns the local system-history ring (gpu_util /
	// gpu_mem / cpu / mem; 1h bounded) filtered by window and gpu index —
	// the exact Collector.SystemHistory signature.
	SystemHistory(metric string, window time.Duration, gpu int) []model.HistPoint

	// Reset clears the metrics package's local state (collector rebuild against
	// a fresh engine identity).
	Reset()
}

// ---------------------------------------------------------------------------
// constructor
// ---------------------------------------------------------------------------

// Options configures a BasaltCollector. The main agent wires these from
// internal/config + settings; the collector never hardcodes engine facts.
type Options struct {
	// BaseURL is the configured engine base URL (e.g. the settings value
	// http://127.0.0.1:9091). Empty → fetches fail with 未配置引擎地址
	// (surfaced as 引擎不可达,never a crash).
	BaseURL string
	// APIKey, when non-empty, is sent as Authorization: Bearer + x-api-key.
	APIKey string
	// EngineIntervalMS overrides the /metrics polling period; <=0 uses
	// config.DefaultEngineIntervalMS (1000). The hub's Intervals provider
	// keeps driving the live cadence (SetIntervals).
	EngineIntervalMS int
	// HardwareIntervalMS overrides the "system" event throttle; <=0 uses
	// config.DefaultHardwareIntervalMS (2000). Hardware data itself rides
	// /metrics (contract §2: hardware section).
	HardwareIntervalMS int
	// SlotsIntervalMS overrides the /slots polling period; <=0 uses
	// config.DefaultSlotsIntervalMS (1000). The hub's Intervals provider
	// only carries (engineMS, hardwareMS), so a slots-interval change
	// reaches the collector via rebuild (main-agent ReloadCollector), not
	// hot update.
	SlotsIntervalMS int
	// ChannelA enables/disables the cumulative-totals channel (channel A,
	// contract §三: engine totals deltas → daily_usage/usage_hourly). nil →
	// enabled (the default); set to a *bool to override. Disabling stops the
	// channel-A sampling pass (chATick) but never touches channel B / display.
	ChannelA *bool
	// MonitorListEnabled selects the channel B detail source
	// (contract §四/§六): "" / "auto" (default) probe /api/monitor and use it
	// when available (fallback /metrics requests[]); "on" require it (a
	// definitive 404/401/shape failure still falls back but transient errors
	// keep probing); "off" never use it (requests[] rows only).
	MonitorListEnabled string
}

// New builds a BasaltCollector around an injected engine-metrics seam. eng is
// required (metrics.NewEngine() at integration; a stub in tests) — nil panics
// with a clear message. db may be nil for stateless use (Today → zero stats;
// commits skipped).
func New(db *storage.DB, eng engineMetrics, opts Options) *BasaltCollector {
	if eng == nil {
		panic("basalt: engineMetrics is required (metrics.Engine or a test stub)")
	}
	c := &BasaltCollector{
		db:   db,
		eng:  eng,
		cli:  NewClient(opts.BaseURL, opts.APIKey),
		conn: newConnTracker(),
	}
	c.applyOptions(opts)
	// v1.0.5R2 §2.3: /slots 新鲜度窗口注入（可选接口——测试桩可以不实现，
	// 引擎保持默认窗口；冻结的 engineMetrics seam 不因此扩张）。
	if s, ok := eng.(interface{ SetSlotsInterval(time.Duration) }); ok {
		s.SetSlotsInterval(c.slotsInterval)
	}
	// v1.0.5R3 §2: /metrics 采集间隔注入（差分连续性窗口 max(5×间隔, 15s)；
	// 同可选接口模式，热更新经 polling.go tick 的 intervals 回调转发）。
	c.engineIntervalInjected = c.engineMS
	if s, ok := eng.(interface{ SetEngineInterval(time.Duration) }); ok {
		s.SetEngineInterval(time.Duration(c.engineIntervalInjected) * time.Millisecond)
	}
	return c
}

// NewBasaltCollector is the factory-shape constructor for standalone wiring
// (tests / 独立 harness): it builds the metrics Engine itself and validates
// the configured engine URL up front (a bad URL fails at wiring time, not
// silently at fetch time). Production wiring uses New with an injected
// engine (app.go).
func NewBasaltCollector(db *storage.DB, opts Options) (collector.Collector, error) {
	if opts.BaseURL == "" {
		return nil, errNoBaseURL
	}
	if u, err := url.Parse(opts.BaseURL); err != nil || u.Host == "" {
		return nil, fmt.Errorf("basalt: 引擎地址无效 %q: %w", opts.BaseURL, err)
	}
	return New(db, metrics.NewEngine(), opts), nil
}

// applyOptions seeds cadence fields from opts (<=0 → config defaults).
func (c *BasaltCollector) applyOptions(opts Options) {
	engineMS := opts.EngineIntervalMS
	if engineMS <= 0 {
		engineMS = config.DefaultEngineIntervalMS
	}
	hwMS := opts.HardwareIntervalMS
	if hwMS <= 0 {
		hwMS = config.DefaultHardwareIntervalMS
	}
	slotsMS := opts.SlotsIntervalMS
	if slotsMS <= 0 {
		slotsMS = config.DefaultSlotsIntervalMS
	}
	c.engineMS = engineMS
	c.hwMS = hwMS
	c.slotsInterval = time.Duration(slotsMS) * time.Millisecond
	// Channel A defaults to enabled (nil → true); an explicit *bool overrides.
	c.chAEnabled = opts.ChannelA == nil || *opts.ChannelA
	// channel B detail source (contract §四/§六): "" / "auto" default
	// (probe /api/monitor, fallback requests[]); "on" require; "off" never.
	switch opts.MonitorListEnabled {
	case "on", "off":
		c.chB.mode = opts.MonitorListEnabled
	default:
		c.chB.mode = "auto"
	}
}

// ---------------------------------------------------------------------------
// BasaltCollector
// ---------------------------------------------------------------------------

// BasaltCollector implements collector.Collector for the Basalt engine.
type BasaltCollector struct {
	mu sync.Mutex

	db  *storage.DB // may be nil (stateless use / tests): Today → zero, no commits
	eng engineMetrics
	cli *Client

	// intervals is the hot-update provider wired by the hub (contract §1);
	// nil until SetIntervals is called.
	intervals collector.Intervals

	// lifecycle
	started bool
	ctx     context.Context
	cancel  context.CancelFunc
	loopWg  sync.WaitGroup // internal polling loop (Start-spawned)

	// polling cadence + single-flight state (polling.go). One in-flight
	// request per endpoint: a Tick that finds one in flight waits for its
	// result (bounded by the client timeout) instead of launching a second.
	engineMS      int
	hwMS          int
	slotsInterval time.Duration
	// engineIntervalInjected 是已转发给引擎的 /metrics 采集间隔（ms；差分
	// 连续性窗口注入，v1.0.5R3 §2）。热更新仅在值变化时重注入。
	engineIntervalInjected int
	lastMetrics            time.Time // /metrics interval-gate anchor (caller Tick clock domain — polling.go header)
	lastSlots              time.Time // /slots interval-gate anchor (caller Tick clock domain — polling.go header)
	metricsInFlight        bool
	metricsDone            chan struct{} // closed when the in-flight /metrics fetch ends
	slotsInFlight          bool
	slotsDone              chan struct{}
	refreshInFlight        bool

	// connection state machine (reconnect.go)
	conn connTracker

	// model-info refresh pass (connect / reconnect / model change / instance
	// change): /v1/models + /props (mapping.go). /v1/status is NOT fetched —
	// uptime derives from engine.started (D), and every other anchor it could
	// feed has a higher-priority engine-reported source (polling.go comment).
	refreshDue      bool
	refreshNextTry  time.Time
	refreshFailures int
	lastModelName   string
	enr             enrichment

	// liveHints: display-layer live-section facts (live.phase prefill
	// suppression §3.10 + live.kv → EngineStatus.KV) refreshed from every
	// successful /metrics body (mapping.go), retained while offline.
	hints liveHints

	// cached display state — retained while offline (断线保留,不清零)
	sysStatus      *model.SystemStatus
	lastSysAt      time.Time
	recentDone     []model.RequestInfo
	slotsActive    []model.RequestInfo
	engineName     string
	instancePrefix string // display request-id prefix "<since>-<commit>:" (mapping.go)

	// event throttling
	reqChanged    bool
	lastEngineSig string
	lastHWEvent   time.Time
	// lastThroughputTs: newest ring point TS (unix ms) already emitted by a
	// forward Tick (polling.go tick tail).
	lastThroughputTs int64

	// DB commit staging (mock flushLocked pattern)
	pendingRows []storage.RequestLogRow
	dirtyDates  map[string]struct{}
	todayDate   string

	// todayCache：最后一次成功的 aggregateToday 结果（v1.0.5 契约 §7.3：
	// 查询失败保留最后有效值，禁止错误覆盖已确认统计——托盘/SSE 读路径
	// 绝不因瞬时 DB 故障显示零值）。guarded by c.mu（纯内存字段，锁内无 DB）。
	todayCache    model.TodayStats
	todayCacheSet bool

	// usageevent 发布器（v1.0.1 契约 §2）：统计事务提交后排队的
	// usage_updated 事变经它发布；nil（未接线）→ 不发布。
	// guarded by c.mu，见 polling.go 的 queue/drain。
	usageNotifier *usageevent.Notifier
	pendingUsage  []usageEmission

	// accounting (accounting.go): the last engine-instance anchor
	// registered/reconciled with the DB. "" until the first successful
	// /metrics poll that carries totals.since.
	registeredInstance string

	// channel A (channela.go): collector-side reconciliation state
	// surfaced by ChannelAStatus(). All guarded by c.mu. storage owns the
	// checkpoint baseline / delta / gap ledger; these are display-only anchors.
	chAEnabled       bool    // Options.ChannelA (nil → true): run the sampling pass
	chALastDeltaAt   int64   // unix ms of the last applied channel-A delta (0 = none)
	chALastDeltaReqs *int64  // requests in that delta (nil = never applied)
	chAGapCount      int64   // channel-A continuity gaps recorded (counter_reset)
	chALastError     *string // last ApplyChannelADelta error (nil = none)

	// channel B (channelb.go): /api/monitor detail-source state
	// (capability probe, adaptive cadence, dedup, content queue). All guarded
	// by c.mu. monitorInFlight/monitorDone single-flight the /api/monitor fetch
	// exactly like metricsInFlight does for /metrics.
	chB             channelBState
	monitorInFlight bool
	monitorDone     chan struct{}

	// status reporting (status.go): wall-clock anchors of the last
	// /metrics poll ATTEMPT and the last SUCCESSFUL /metrics apply, surfaced
	// by GET /api/v1/usage/status (freeze doc §6.2). Caller-Tick clock domain
	// (wall clock in production). Zero until the first poll.
	lastPollAt    time.Time
	lastMetricsAt time.Time

	// phaseHook 记录采集器侧阶段耗时（v1.0.5R2 §4 slowlog）：目前仅采集器
	// 互斥等待（≥ collectorPhaseThreshold 才回调）。nil = 未接线。guarded by
	// c.mu；回调持 c.mu 执行——hook 实现（slowlog recorder）只做加锁入环，
	// 无 I/O、不回调采集器。
	phaseHook func(phase string, d time.Duration)
}

// collectorPhaseThreshold 是采集器侧阶段计时的记录阈值：低于 1ms 的锁等待
// 属正常噪声，不进 slowlog（环形缓冲留给真正的慢阶段）。
const collectorPhaseThreshold = time.Millisecond

// SetPhaseHook 接线采集器侧阶段计时（slowlog；hub 经 SetPhaseHook 转发，
// SetCollector 重建后自动重新接线）。nil 解除接线。
func (c *BasaltCollector) SetPhaseHook(f func(phase string, d time.Duration)) {
	c.mu.Lock()
	c.phaseHook = f
	c.mu.Unlock()
}

// noteLockWait 在拿到 c.mu 后调用：记录等待时长，超过阈值才回调 hook
// （回调持 c.mu——见 phaseHook 字段注释的锁约定）。
func (c *BasaltCollector) noteLockWait(t0 time.Time) {
	if c.phaseHook == nil {
		return
	}
	if d := time.Since(t0); d >= collectorPhaseThreshold {
		c.phaseHook("collector_lock", d)
	}
}

// Name implements collector.Collector.
func (c *BasaltCollector) Name() string { return "basalt" }

// Start arms collection (idempotent, non-blocking). Two drivers may call
// Tick: the hub's engine-interval loop (app.go wiring) and an internal
// low-rate loop spawned here, so a standalone Start (collector-level Mode B
// tests) also polls on wall-clock time. Both drivers share the same interval
// gating + single-flight state, so they never double-fetch: whichever Tick
// finds the endpoint not due (or in flight) skips.
func (c *BasaltCollector) Start(ctx context.Context) {
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return
	}
	c.ctx, c.cancel = context.WithCancel(ctx)
	c.started = true
	c.loopWg.Add(1)
	c.mu.Unlock()

	go func() {
		defer c.loopWg.Done()
		// Grace: manual Tick driving (Mode A tests / hub warm-up) owns the
		// first window so an immediate manual tick never races the loop's
		// first fetch.
		select {
		case <-time.After(loopStartGrace):
		case <-c.ctx.Done():
			return
		}
		t := time.NewTicker(loopTickPeriod)
		defer t.Stop()
		for {
			select {
			case <-c.ctx.Done():
				return
			case <-t.C:
				// Events are intentionally dropped here: under hub wiring the
				// hub's own Tick forwards events to listeners; this loop only
				// keeps engine/slots state fresh (identical gating, identical
				// fixtures → identical state). tickInternal ALSO suppresses the
				// emission-anchor bookkeeping, so the hub keeps its events instead
				// of having them consumed-and-dropped here.
				_ = c.tickInternal(time.Now())
			}
		}
	}()
}

const (
	// loopStartGrace delays the internal loop's first Tick (see Start).
	loopStartGrace = 200 * time.Millisecond
	// loopTickPeriod is the internal loop's gating-check period; the actual
	// fetch cadence is interval-gated inside Tick (engineMS/slotsInterval).
	loopTickPeriod = 100 * time.Millisecond
)

// Stop halts collection: the internal loop exits and in-flight fetches are
// cancelled via ctx and awaited (bounded by the client timeouts ≤5s). Cached
// state is retained for final snapshots — nothing is zeroed on stop.
func (c *BasaltCollector) Stop() {
	c.mu.Lock()
	if !c.started {
		c.mu.Unlock()
		return
	}
	c.started = false
	cancel := c.cancel
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	c.loopWg.Wait()
}

// SetIntervals wires the hot-update interval provider (contract §1).
func (c *BasaltCollector) SetIntervals(f collector.Intervals) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.intervals = f
}

// EngineStatus implements collector.Collector: the metrics package's parsed
// engine state plus
// the collector-layer enrichment (connection state, version priority, model
// fallback chain, uptime derivation, KV-capacity fallback — mapping.go).
func (c *BasaltCollector) EngineStatus() model.EngineStatus {
	t0 := time.Now()
	c.mu.Lock()
	c.noteLockWait(t0)
	defer c.mu.Unlock()
	return c.enrichedStatusLocked(time.Now())
}

// enrichedStatusLocked renders EngineStatus without re-locking.
func (c *BasaltCollector) enrichedStatusLocked(now time.Time) model.EngineStatus {
	online, lastErr, offlineSinceMS := c.conn.statusFields()
	st := c.eng.Status()
	return enrichEngineStatus(st, c.enr, c.hints, online, lastErr, offlineSinceMS, now)
}

// RequestList implements collector.Collector: active slots first, then
// recently completed (mock convention: concat order, no sort; the frontend
// replaces the list per requests event).
func (c *BasaltCollector) RequestList() []model.RequestInfo {
	t0 := time.Now()
	c.mu.Lock()
	c.noteLockWait(t0)
	defer c.mu.Unlock()
	return c.requestListLocked()
}

func (c *BasaltCollector) requestListLocked() []model.RequestInfo {
	out := make([]model.RequestInfo, 0, len(c.slotsActive)+len(c.recentDone))
	out = append(out, c.slotsActive...)
	out = append(out, c.recentDone...)
	return out
}

// SystemStatus implements collector.Collector: the last mapped /metrics
// hardware snapshot (hardware+hardware_static, no NVML). Nil before the first
// successful metrics fetch — null is honest, never fabricated.
func (c *BasaltCollector) SystemStatus() *model.SystemStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sysStatus
}

// LiveState implements collector.Collector. Offline → PhaseUnavailable (red
// line: never fabricate; unavailable ≠ idle). Online → the metrics package's
// live state with the collector-layer corrections below (v1.0.3 §3/§4/§5):
//   - decode = 最新原始采样（引擎 2s 窗口聚合）—— Smoothed() 覆盖已取消，
//     KPI 与环最新非 nil 点同 tick 同源（§3 口径统一）;
//   - 仅预填充（无解码槽位 + live.phase=prefill）→ decode=0、state=prefill
//     （标签 预填充）+ prefill 实际值（§5）;
//   - 在线确认空闲 → decode=0（D 的 rule-G 兜底，标签 空闲）;
//   - 数据缺失 → nil（D 的 unavailable，绝不伪装空闲）。
func (c *BasaltCollector) LiveState() model.LiveState {
	t0 := time.Now()
	c.mu.Lock()
	c.noteLockWait(t0)
	defer c.mu.Unlock()
	return c.liveStateLocked()
}

func (c *BasaltCollector) liveStateLocked() model.LiveState {
	if !c.conn.state.Online() {
		return model.LiveState{State: model.PhaseUnavailable}
	}
	st := c.eng.Live()
	// §4 多并发 prefill 抑制：按解码槽位数判定（/slots 活动列表计数），
	// 不再仅凭 phase=prefill 清空全局 decode——A 生成 100 + B 生成 80 +
	// C 预填充 + D 排队时，live.phase 可能仍报 "prefill"，但解码槽位 >0，
	// 全局 decode（引擎 live.tok_s 本即全局聚合）必须保留。
	// 仅当确无解码槽位且引擎自报 phase=prefill 时才按「仅预填充」渲染：
	// decode=0（标签 预填充），state 同步为 prefill（§5 状态语义）。
	if c.decodeSlotsLocked() == 0 && c.hints.phase == "prefill" {
		st.DecodeTokS = model.F64(0)
		st.State = model.PhasePrefill
	}
	return st
}

// decodeSlotsLocked counts the ACTIVE DECODING slots from the /slots-derived
// active list (v1.0.3 §4: the slot/request list is the count authority).
// Queued and prefill-only requests do not count. Before the first successful
// /slots poll the list is empty → 0 (the live.phase hint then carries the
// prefill-only signal through the rule above).
func (c *BasaltCollector) decodeSlotsLocked() int {
	n := 0
	for _, r := range c.slotsActive {
		if r.Phase == model.PhaseDecoding {
			n++
		}
	}
	return n
}

// liveSnapshotLocked builds the live block of a throughput event (v1.0.3
// 契约 §2): the corrected liveStateLocked snapshot + the concurrency anchors
// (queued ← live.queued, running ← engine.running via Concurrency; null when
// the engine does not report them — never a fabricated 0). Caller holds c.mu.
func (c *BasaltCollector) liveSnapshotLocked(now time.Time) model.LiveSnapshot {
	live := c.liveStateLocked()
	snap := model.LiveSnapshot{
		State:       live.State,
		DecodeTokS:  live.DecodeTokS,
		PrefillTokS: live.PrefillTokS,
		Queued:      live.Queued,
	}
	if st := c.enrichedStatusLocked(now); st.Concurrency != nil {
		r := st.Concurrency.Running
		snap.Running = &r
	}
	return snap
}

// Today implements collector.Collector: monitor.db same-day aggregate via
// the single aggregate source (contract §3.4 + v1.0.5 契约 §7.3, same sources
// as usage/summary). Engine cumulative totals are NEVER written here (user
// red line) — only real per-request rows committed through the OnMetrics feed
// this table.
//
// The SQLite query runs with c.mu RELEASED: holding
// the collector mutex across a DB read blocked every polling driver and every
// other reader (EngineStatus/Snapshot/LiveState) for the query's duration.
// 查询失败（§7.3：失败 ≠ 真实 0）时保留最后一次成功结果——托盘/SSE 读路径
// 绝不因瞬时 DB 故障显示零值、覆盖已确认统计。
func (c *BasaltCollector) Today() model.TodayStats {
	c.mu.Lock()
	db := c.db
	c.mu.Unlock()
	stats, ok := aggregateToday(db)
	if ok {
		c.mu.Lock()
		c.todayCache, c.todayCacheSet = stats, true
		c.mu.Unlock()
		return stats
	}
	// 查询失败：保留最后有效值；从未成功过才落零值（此时调用方无从区分，
	// 与旧行为一致——错误语义的标记字段由 REST 侧 aggregates_ok 承载）。
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.todayCacheSet {
		return c.todayCache
	}
	return stats
}

// aggregateToday runs the same-day aggregate. It touches NO other collector
// state, so callers must run it without holding c.mu.
//
// SINGLE SOURCE OF TRUTH: the token fields come
// from 通道A — today's daily_usage row — which is the SAME primary source the
// REST /api/v1/usage/summary and /api/v1/overview endpoints use through
// buildSummary. The SSE overview page and the REST usage page therefore agree
// on "today" by construction (invariant I1), instead of the SSE side reading
// 通道B (request_log) while the REST side read 通道A (daily_usage) and the two
// disagreeing whenever the channels diverge.
//
// 平均生成速率（v1.0.5 契约 §7.3 来源统一）：唯一权威来源 = 持久聚合
// （usage_hourly/decode_ms 口径，UsageHourlyAgg 今日桶），与 buildSummary
// 完全同口径；request_log 聚合（Aggregate）仅用于无 daily_usage 日行的
// Token 兜底与单请求展示。旧版「AvgDecodeTokS 恒取通道B」的契约偏差就此
// 消除（daily_usage 不存 Σdecode_ms，但 usage_hourly 存——范围聚合可重构）。
//
// ok（v1.0.5 契约 §7.3 错误语义）：权威查询（通道A日行/通道B聚合/持久聚合）
// 全部成功 → true；任一失败 → false 且 stats 为降级/零值——调用方据此保留
// 最后有效值，禁止错误覆盖已确认历史。DailyRow 的 sql.ErrNoRows 是正常
// 「无日行」（走通道B兜底），不算失败。
// 聚合下推（v1.0.6 契约 §2）：通道A日行存在时 Token 字段全部来自 A，
// 通道B request_log 聚合按需执行——旧实现无条件扫描（1M 库今日范围
// ~1.6s/次，本函数每采集 tick 执行两次：drainUsageEmissions + hub 快照
// 缓存），下推后稳态路径零 request_log 扫描。ok 语义随之下推：未执行的
// 查询不参与失败判定（日行在场时通道B聚合失败不再拖垮 ok——它本来就没
// 被使用）；兜底路径执行时语义与旧版一致。
func aggregateToday(db *storage.DB) (model.TodayStats, bool) {
	if db == nil {
		return model.TodayStats{}, false
	}
	now := time.Now()
	today := now.Format("2006-01-02")
	ok := true

	// 平均生成速率：持久聚合（usage_hourly/decode_ms）唯一权威来源（§7.3）。
	stats := model.TodayStats{}
	hAgg, hErr := db.UsageHourlyAgg(today, today)
	if hErr != nil {
		log.Printf("basalt: today 持久聚合失败: %v", hErr)
		ok = false
	} else {
		stats.AvgDecodeTokS = hAgg.WeightedAvgDecodeTokS()
	}

	// 通道A (daily_usage) wins for the token fields — aligns with REST
	// buildSummary so overview.today == summary.today by construction.
	row, err := db.DailyRow(today)
	switch {
	case err == nil:
		stats.TotalTokens = row.TotalTokens
		stats.InputTokens = row.InputTokens
		stats.OutputTokens = row.OutputTokens
		stats.CachedTokens = row.CachedTokens
		stats.RequestCount = row.Requests
		return stats, ok
	case err != sql.ErrNoRows:
		log.Printf("basalt: today 通道A日行查询失败: %v", err)
		ok = false
	}
	// 通道B fallback: no daily_usage row for today yet（或通道A查询失败）。
	// 聚合按需执行（下推）；失败不再静默按空处理（§7.3）。
	from, to := storage.TodayBounds(now)
	agg, aggErr := db.Aggregate(from, to)
	if aggErr != nil {
		log.Printf("basalt: today 通道B聚合失败: %v", aggErr)
		ok = false
	} else {
		stats.TotalTokens = agg.TotalTokens
		stats.InputTokens = agg.InputTokens
		stats.OutputTokens = agg.OutputTokens
		stats.CachedTokens = agg.CachedTokens
		stats.RequestCount = agg.RequestCount
	}
	return stats, ok
}

// ThroughputWindow implements collector.Collector: filters the local 1h ring
// by window. One point per tick, real timestamps, never interpolated; offline
// gaps are simply absent.
func (c *BasaltCollector) ThroughputWindow(window time.Duration) []model.ThroughputPoint {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.throughputWindowLocked(window)
}

func (c *BasaltCollector) throughputWindowLocked(window time.Duration) []model.ThroughputPoint {
	cutoff := time.Now().Add(-window).UnixMilli()
	pts := c.eng.Throughput()
	out := make([]model.ThroughputPoint, 0, len(pts))
	for _, p := range pts {
		if p.TS >= cutoff {
			out = append(out, p)
		}
	}
	return out
}

// SystemHistory implements collector.Collector: delegates to the local
// accumulation ring (frozen seam — D rings gpu_util/gpu_mem/cpu/mem from the
// hardware section, one point per OnMetrics, 1h bounded). Nil → empty slice
// (frontend expects an array, never null).
func (c *BasaltCollector) SystemHistory(metric string, window time.Duration, gpu int) []model.HistPoint {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.eng.SystemHistory(metric, window, gpu)
	if out == nil {
		out = []model.HistPoint{}
	}
	return out
}

// Snapshot implements collector.Collector (SSE snapshot for new clients +
// REST reads). Throughput uses the 1h ring (mock convention).
//
// The Today aggregate query runs AFTER c.mu is released:
// every other field is a pure in-memory read, so the DB round-trip no longer
// serializes against the polling drivers. Snapshot slices (Requests,
// Throughput) are freshly allocated per call and *sysStatus is replaced (never
// mutated in place), so the returned struct is safe to share.
func (c *BasaltCollector) Snapshot() collector.Snapshot {
	t0 := time.Now()
	c.mu.Lock()
	c.noteLockWait(t0)
	snap := collector.Snapshot{
		Engine:     c.enrichedStatusLocked(time.Now()),
		Requests:   c.requestListLocked(),
		System:     c.sysStatus,
		Live:       c.liveStateLocked(),
		Throughput: c.throughputWindowLocked(time.Hour),
	}
	// 快照内 requests 的采样时刻 = /slots 最近成功轮询（契约 v1.0.5 §5）。
	if !c.lastSlots.IsZero() {
		snap.RequestsSampledAt = c.lastSlots.UnixMilli()
	}
	db := c.db
	c.mu.Unlock()
	if snap.Requests == nil {
		snap.Requests = []model.RequestInfo{}
	}
	// 今日统计与 Today() 同语义：查询失败保留最后有效值（§7.3）。
	today, ok := aggregateToday(db)
	if ok {
		c.mu.Lock()
		c.todayCache, c.todayCacheSet = today, true
		c.mu.Unlock()
	} else {
		c.mu.Lock()
		if c.todayCacheSet {
			today = c.todayCache
		}
		c.mu.Unlock()
	}
	snap.Today = today
	return snap
}
