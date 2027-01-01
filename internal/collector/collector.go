// Package collector defines the collection abstraction and the CollectorHub
// that drives it (docs/architecture.md §4).
//
// Data sources sit behind the same Collector interface: the mock source
// (internal/collector/mock, demo mode) and the Basalt adapter
// (internal/collector/basalt, real engine).
package collector

import (
	"context"
	"sync"
	"time"

	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// Event is one unit of collected state pushed towards the SSE hub.
type Event struct {
	// Type is the SSE event name: "engine", "requests", "throughput", "system".
	Type string
	// Data is the payload (marshalled as JSON by the SSE hub).
	Data any
}

// Listener receives collector events (implemented by the SSE hub).
type Listener interface {
	OnCollectorEvent(ev Event)
}

// Intervals returns the current collection intervals in milliseconds. It is
// polled every loop iteration so settings changes take effect without a
// restart (contract §1 PUT /settings: collection.* hot-update).
type Intervals func() (engineMS, hardwareMS int)

// Collector is a data source (mock or Basalt adapter).
type Collector interface {
	// Name identifies the source (e.g. "mock" / "basalt").
	Name() string
	// Start begins collection. It must be non-blocking.
	Start(ctx context.Context)
	// Stop halts collection and releases resources.
	Stop()
	// Tick advances the state machine by one engine interval and returns the
	// events produced (may be empty). The hub drives the loop.
	Tick(now time.Time) []Event
	// Snapshot returns the current cached state (SSE snapshot + REST reads).
	Snapshot() Snapshot
	// Granular accessors (each REST endpoint reads only what it needs).
	EngineStatus() model.EngineStatus
	RequestList() []model.RequestInfo
	SystemStatus() *model.SystemStatus
	LiveState() model.LiveState
	Today() model.TodayStats
	// ThroughputWindow returns buffered throughput points within the window.
	ThroughputWindow(window time.Duration) []model.ThroughputPoint
	// SystemHistory returns buffered history points for a metric/gpu.
	SystemHistory(metric string, window time.Duration, gpu int) []model.HistPoint
	// SetIntervals wires the hot-update interval provider.
	SetIntervals(f Intervals)
}

// RequestsPayload is the data of the SSE "requests" event and the
// GET /api/v1/engine/requests response body (contract §1, §2).
type RequestsPayload struct {
	Items []model.RequestInfo `json:"items"`
	// SampledAt 是 /slots 最近一次成功轮询的时刻(unix ms,契约 v1.0.5 §5):
	// 与内容是否变化无关——轮询成功即推进,前端据此判定采集存活
	// (内容不变 ≠ 停摆)。0 = 尚无成功采样(mock/旧后端),前端回退到达时刻。
	SampledAt int64 `json:"sampled_at,omitempty"`
}

// AccountingStatusProvider is the OPTIONAL extension for
// GET /api/v1/usage/status (freeze doc §6.2). Collectors that track engine
// connection liveness and poll timestamps implement it; the hub forwards to
// it when available. A collector that does not implement it simply has no
// collector-side status overlay (the handler falls back to settings-derived
// values).
type AccountingStatusProvider interface {
	// AccountingStatus returns the collector-side connection/poll state.
	AccountingStatus() model.CollectorStatusInfo
}

// EngineCumulativeProvider is the OPTIONAL extension for the
// engine-cumulative block of GET /api/v1/usage/status (freeze doc §4.3/§6.2).
// The Basalt collector implements it (engine totals + instance anchor); the
// mock collector does not (no engine → engine: null).
type EngineCumulativeProvider interface {
	// EngineCumulative returns the engine's lifetime counters and instance
	// anchor, or nil when no engine instance has been observed yet.
	EngineCumulative() *model.EngineCumulativeInfo
}

// ChannelAStatusProvider is the OPTIONAL extension for the
// channel_a block of GET /api/v1/usage/status (PHASE3.5-CONTRACT §七). The
// Basalt collector implements it (live channel-A commit state); the handler
// falls back to storage-derived values (collector_checkpoints) when a
// collector does not implement it, so the JSON block is always present.
type ChannelAStatusProvider interface {
	// ChannelAStatus returns the collector-side channel-A reconciliation state.
	ChannelAStatus() model.ChannelAStatusInfo
}

// ChannelBStatusProvider is the OPTIONAL extension for the
// channel_b block of GET /api/v1/usage/status (PHASE3.5-CONTRACT §七). The
// Basalt collector implements it (live channel-B poll/record state); the
// handler falls back to storage / collector-status derived values when a
// collector does not implement it.
type ChannelBStatusProvider interface {
	// ChannelBStatus returns the collector-side channel-B recording state.
	ChannelBStatus() model.ChannelBStatusInfo
}

// CleanupBaselineProvider 是 v1.0.1 清理重基的可选扩展（契约 §3，
// 接口形状与 api.CleanupBaselineProvider 一致——结构等价即可被断言）：
// Basalt 采集器实现，hub 转发；未实现（mock/测试桩）时处理器回退
// EngineCumulative（四计数器，无序号水位）。
type CleanupBaselineProvider interface {
	// CleanupBaseline 返回清理时刻的引擎现状：实例锚、六计数器累计 totals、
	// 已见最大请求序号。ok=false = 引擎累计不可得（离线/从未报告 totals）。
	CleanupBaseline() (instanceID string, totals storage.ChannelATotals, seqWatermark int64, ok bool)
}

// HardwareSource is the hardware-collector extension (freeze §D2/§D10,
// §3.3). In REAL mode app.go registers the *hardware.HardwareCollector here;
// the hub then delegates SystemStatus/SystemHistory to it and the Start loop
// filters the collector's "system" events (single emitter). Demo mode leaves
// it nil — the mock collector supplies hardware.
//
// This interface MIRRORS hardware.HardwareSource structurally: the collector
// package cannot import internal/collector/hardware because that package
// imports collector (HardwareCollector emits collector.Event), so the
// dependency is kept one-directional (hardware → collector only).
type HardwareSource interface {
	// SystemStatus returns the latest hardware snapshot (never nil).
	SystemStatus() *model.SystemStatus
	// SystemHistory returns downsampled history points for a metric/window.
	SystemHistory(metric string, window time.Duration, gpuIdx int) []model.HistPoint
}

// HardwareReinitializer is the OPTIONAL extension for
// POST /api/v1/system/reinit (freeze §D11): re-enumerate GPU identity while
// KEEPING the history ring. *hardware.HardwareCollector implements it.
type HardwareReinitializer interface {
	// Reinit re-enumerates the GPUs; nil = success.
	Reinit() error
}

// Snapshot is the collector's cached state (contract §2 snapshot event).
type Snapshot struct {
	Engine     model.EngineStatus      `json:"engine"`
	Requests   []model.RequestInfo     `json:"requests"`
	System     *model.SystemStatus     `json:"system"`
	Today      model.TodayStats        `json:"today"`
	Live       model.LiveState         `json:"live"`
	Throughput []model.ThroughputPoint `json:"throughput"`
	// RequestsSampledAt 是快照内 Requests 列表的采样时刻(/slots 最近成功
	// 轮询,unix ms,契约 v1.0.5 §5);0 = 尚无成功采样(前端回退到达时刻)。
	RequestsSampledAt int64 `json:"requests_sampled_at,omitempty"`
}

// hubIntervalWatchdogPeriod bounds how long a collection-interval hot update
// can stay invisible to the Start loop while it is blocked on the engine
// ticker (see Start). 500ms is imperceptible for settings-driven UI updates
// and costs one timer wake-up per 500ms.
const hubIntervalWatchdogPeriod = 500 * time.Millisecond

// CollectorHub owns the collector lifecycle and forwards events to listeners
// (the SSE hub). It caches the latest snapshot so REST handlers and new SSE
// connections can read state without touching the source's internals.
type CollectorHub struct {
	mu        sync.RWMutex
	collector Collector
	// hardware is the hardware source (freeze §D2/§D10); nil in demo
	// mode. When non-nil it is the sole "system" emitter: SystemStatus/
	// SystemHistory delegate to it and the Start loop drops the collector's
	// "system" events.
	hardware  HardwareSource
	listeners []Listener
	snapshot  Snapshot
	running   bool
	cancel    context.CancelFunc
	done      chan struct{}
	// startCtx/intervals remember the Start parameters so SetCollector can
	// restart the loop with the same wiring (data-source hot swap).
	startCtx  context.Context
	intervals Intervals
	// phaseHook 是采集器侧阶段计时接线（v1.0.5R2 §4 slowlog）：转发给当前
	// 采集器，SetCollector 重建后自动重新接线。guarded by mu。
	phaseHook func(phase string, d time.Duration)
}

// NewCollectorHub creates a hub wrapping the given collector.
func NewCollectorHub(c Collector) *CollectorHub {
	return &CollectorHub{collector: c}
}

// AddListener registers an event listener (SSE hub).
func (h *CollectorHub) AddListener(l Listener) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.listeners = append(h.listeners, l)
}

// RemoveListener removes a previously added listener.
func (h *CollectorHub) RemoveListener(l Listener) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, li := range h.listeners {
		if li == l {
			h.listeners = append(h.listeners[:i], h.listeners[i+1:]...)
			return
		}
	}
}

// Start begins the collection loop with the given interval provider. The
// engine-interval ticker is rebuilt whenever the provider reports a new
// value, so interval changes apply without stopping (hot update).
//
// While blocked on the current ticker, a watchdog timer re-reads intervals()
// every hubIntervalWatchdogPeriod, so a config change applies within ≤ that
// period instead of waiting for the OLD interval's next tick (a 60s→250ms
// change previously took up to ~60s to take effect). The watchdog
// never calls Tick and never rebuilds the ticker unless the value actually
// changed, so tick cadence/precision is untouched (PHASE4-PERF's "next-tick
// 生效" conclusion holds with the tighter bound).
func (h *CollectorHub) Start(ctx context.Context, intervals Intervals) {
	h.mu.Lock()
	if h.running {
		h.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	h.cancel = cancel
	h.running = true
	h.done = make(chan struct{})
	h.startCtx = ctx
	h.intervals = intervals
	h.mu.Unlock()

	h.mu.RLock()
	col := h.collector
	h.mu.RUnlock()
	col.SetIntervals(intervals)
	col.Start(runCtx)

	go func() {
		defer close(h.done)
		var ticker *time.Ticker
		var ch <-chan time.Time
		lastEngineMS := 0
		watchdog := time.NewTicker(hubIntervalWatchdogPeriod)
		defer watchdog.Stop()
		for {
			engineMS, _ := intervals()
			if engineMS != lastEngineMS {
				if ticker != nil {
					ticker.Stop()
				}
				d := time.Duration(engineMS) * time.Millisecond
				if d <= 0 {
					d = time.Second
				}
				ticker = time.NewTicker(d)
				ch = ticker.C
				lastEngineMS = engineMS
			}
			select {
			case <-runCtx.Done():
				if ticker != nil {
					ticker.Stop()
				}
				return
			case <-watchdog.C:
				// Interval-change watchdog: fall through to the loop top,
				// which re-reads intervals() and rebuilds the ticker only
				// when the value changed. No Tick, no cadence impact.
			case t := <-ch:
				h.mu.RLock()
				col := h.collector
				hw := h.hardware
				h.mu.RUnlock()
				events := col.Tick(t)
				if len(events) > 0 {
					h.cacheSnapshot(col.Snapshot())
				}
				h.mu.RLock()
				listeners := make([]Listener, len(h.listeners))
				copy(listeners, h.listeners)
				h.mu.RUnlock()
				for _, ev := range events {
					// §D10: with the hardware source active it is the SOLE
					// "system" emitter — drop the collector's (Basalt) system
					// events so SSE clients never double-emit. Demo mode keeps
					// hardware nil → the mock's system events flow through.
					if hw != nil && ev.Type == "system" {
						continue
					}
					for _, l := range listeners {
						l.OnCollectorEvent(ev)
					}
				}
			}
		}
	}()
}

// Stop halts collection and waits for the loop to exit.
func (h *CollectorHub) Stop() {
	h.mu.Lock()
	if !h.running {
		h.mu.Unlock()
		return
	}
	h.running = false
	cancel := h.cancel
	h.mu.Unlock()

	cancel()
	<-h.done
	h.mu.RLock()
	col := h.collector
	h.mu.RUnlock()
	col.Stop()
}

// Running reports whether the collection loop is active (the hot-reload stress
// tests assert that 50 interval changes + 20 collector rebuilds leave EXACTLY
// ONE loop running — no duplicate tasks).
func (h *CollectorHub) Running() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.running
}

// SetCollector replaces the active collector — used when the data source or
// engine connection changes (demo ↔ Basalt; contract §1 PUT /settings note
// "采集器已按新设置重建"). The old collector is stopped, the cached snapshot
// is re-seeded from the NEW collector (old-source state must not survive a
// switch, but a zeroed cache must not either: an offline/steady collector
// emits no tick events, so a zeroed snapshot would be served to SSE clients
// with `today: 0` until the engine reconnects). The loop is restarted with
// the same Start parameters when the hub was running.
func (h *CollectorHub) SetCollector(c Collector) {
	h.mu.Lock()
	running := h.running
	cancel := h.cancel
	done := h.done
	h.running = false
	h.mu.Unlock()

	if running && cancel != nil {
		cancel()
		<-done
	}

	h.mu.Lock()
	old := h.collector
	h.collector = c
	hook := h.phaseHook
	// Seed from the new collector's current state — its Snapshot() reads the
	// DB-backed today live, so the cache is correct immediately. Safe under
	// h.mu: collectors never call hub methods while holding their own mutex.
	h.snapshot = c.Snapshot()
	h.mu.Unlock()
	if hook != nil {
		// 重建后的采集器重新接线阶段计时（数据源热切换不丢 slowlog 接线）。
		if p, ok := c.(phaseHookSetter); ok {
			p.SetPhaseHook(hook)
		}
	}
	if old != nil {
		old.Stop()
	}

	h.mu.RLock()
	ctx, intervals := h.startCtx, h.intervals
	h.mu.RUnlock()
	if running && ctx != nil && intervals != nil {
		h.Start(ctx, intervals)
	}
}

// cacheSnapshot stores the latest snapshot for readers.
func (h *CollectorHub) cacheSnapshot(s Snapshot) {
	h.mu.Lock()
	h.snapshot = s
	h.mu.Unlock()
}

// Snapshot returns the cached snapshot (zero value if never started).
func (h *CollectorHub) Snapshot() Snapshot {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.snapshot
}

// SetSnapshot replaces the cached snapshot (startup seeding, tests).
func (h *CollectorHub) SetSnapshot(s Snapshot) {
	h.mu.Lock()
	h.snapshot = s
	h.mu.Unlock()
}

// phaseHookSetter 是采集器侧阶段计时接线的可选接口（BasaltCollector 实现；
// mock/测试桩无需实现——hub 经类型断言转发，未实现即无采集器侧阶段记录）。
type phaseHookSetter interface {
	SetPhaseHook(f func(phase string, d time.Duration))
}

// SetPhaseHook 接线采集器侧阶段计时（v1.0.5R2 §4 slowlog）：hook 转发给
// 当前采集器，并在 SetCollector 重建后自动重新接线。nil 解除接线。
// 接线方式与 SetIntervals/SetUsageNotifier 一致（启动阶段调用一次）。
func (h *CollectorHub) SetPhaseHook(f func(phase string, d time.Duration)) {
	h.mu.Lock()
	h.phaseHook = f
	col := h.collector
	h.mu.Unlock()
	if p, ok := col.(phaseHookSetter); ok {
		p.SetPhaseHook(f)
	}
}

// col returns the current collector under the read lock (SetCollector-safe).
func (h *CollectorHub) col() Collector {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.collector
}

// ThroughputWindow delegates to the collector.
func (h *CollectorHub) ThroughputWindow(window time.Duration) []model.ThroughputPoint {
	return h.col().ThroughputWindow(window)
}

// SystemHistory delegates to the hardware source when one is registered
// (real mode, freeze §D2/§D10), else to the collector (demo → mock).
func (h *CollectorHub) SystemHistory(metric string, window time.Duration, gpu int) []model.HistPoint {
	h.mu.RLock()
	hw := h.hardware
	h.mu.RUnlock()
	if hw != nil {
		return hw.SystemHistory(metric, window, gpu)
	}
	return h.col().SystemHistory(metric, window, gpu)
}

// EngineStatus delegates to the collector (live engine state).
func (h *CollectorHub) EngineStatus() model.EngineStatus {
	return h.col().EngineStatus()
}

// RequestList delegates to the collector (live request list).
func (h *CollectorHub) RequestList() []model.RequestInfo {
	return h.col().RequestList()
}

// SystemStatus delegates to the hardware source when one is registered
// (real mode, freeze §D2/§D10), else to the collector (demo → mock).
func (h *CollectorHub) SystemStatus() *model.SystemStatus {
	h.mu.RLock()
	hw := h.hardware
	h.mu.RUnlock()
	if hw != nil {
		return hw.SystemStatus()
	}
	return h.col().SystemStatus()
}

// SetHardwareProvider registers (or clears, hw=nil) the hardware
// source (freeze §D2/§D10). When non-nil, SystemStatus/SystemHistory delegate
// to it and the Start loop filters the collector's "system" events. Real mode
// wires the HardwareCollector at startup; the demo↔real toggle registers or
// clears it alongside the collector swap (app.go).
func (h *CollectorHub) SetHardwareProvider(hw HardwareSource) {
	h.mu.Lock()
	h.hardware = hw
	h.mu.Unlock()
}

// PublishEvent forwards an externally produced event to all listeners.
// Hardware-collector use (freeze §D10): the hardware collector's own goroutine
// emits "system"
// snapshots OUTSIDE the hub's tick loop, so app.go wires its emit callback
// here. A "system" event also refreshes the cached snapshot's System block so
// SSE snapshot frames and REST reads see fresh hardware state without waiting
// for the next collector tick.
func (h *CollectorHub) PublishEvent(ev Event) {
	if ev.Type == "system" {
		var sys *model.SystemStatus
		switch d := ev.Data.(type) {
		case *model.SystemStatus:
			sys = d
		case model.SystemStatus:
			sys = &d
		}
		if sys != nil {
			h.mu.Lock()
			h.snapshot.System = sys
			h.mu.Unlock()
		}
	}
	h.mu.RLock()
	listeners := make([]Listener, len(h.listeners))
	copy(listeners, h.listeners)
	h.mu.RUnlock()
	for _, l := range listeners {
		l.OnCollectorEvent(ev)
	}
}

// ReinitHardware re-enumerates the GPU identity through the hardware source
// when it implements HardwareReinitializer (freeze §D11: NVML re-init + static
// identity re-read, history ring KEPT). ok=false when no hardware source is
// registered (demo mode / not yet wired) — the handler maps that to a no-op.
func (h *CollectorHub) ReinitHardware() (ok bool, err error) {
	h.mu.RLock()
	hw := h.hardware
	h.mu.RUnlock()
	if hw == nil {
		return false, nil
	}
	p, is := hw.(HardwareReinitializer)
	if !is {
		return false, nil
	}
	return true, p.Reinit()
}

// LiveState delegates to the collector (live generation state).
func (h *CollectorHub) LiveState() model.LiveState {
	return h.col().LiveState()
}

// Today delegates to the collector (today's stats, DB-backed).
func (h *CollectorHub) Today() model.TodayStats {
	return h.col().Today()
}

// AccountingStatus forwards to the collector when it implements
// AccountingStatusProvider; ok=false when it does not (mock in tests, or a
// collector without the extension). The usage/status handler uses ok
// to decide whether to overlay collector-side connection state.
func (h *CollectorHub) AccountingStatus() (st model.CollectorStatusInfo, ok bool) {
	p, is := h.col().(AccountingStatusProvider)
	if !is {
		return model.CollectorStatusInfo{}, false
	}
	return p.AccountingStatus(), true
}

// EngineCumulative forwards to the collector when it implements
// EngineCumulativeProvider; nil when it does not or when no engine instance
// has been observed (→ engine: null in usage/status).
func (h *CollectorHub) EngineCumulative() *model.EngineCumulativeInfo {
	p, is := h.col().(EngineCumulativeProvider)
	if !is {
		return nil
	}
	return p.EngineCumulative()
}

// ChannelAStatus forwards to the collector when it implements
// ChannelAStatusProvider; ok=false when it does not (the usage/status handler
// then derives channel_a from storage checkpoints instead).
func (h *CollectorHub) ChannelAStatus() (st model.ChannelAStatusInfo, ok bool) {
	p, is := h.col().(ChannelAStatusProvider)
	if !is {
		return model.ChannelAStatusInfo{}, false
	}
	return p.ChannelAStatus(), true
}

// ChannelBStatus forwards to the collector when it implements
// ChannelBStatusProvider; ok=false when it does not (the usage/status handler
// then derives channel_b from storage / collector status instead).
func (h *CollectorHub) ChannelBStatus() (st model.ChannelBStatusInfo, ok bool) {
	p, is := h.col().(ChannelBStatusProvider)
	if !is {
		return model.ChannelBStatusInfo{}, false
	}
	return p.ChannelBStatus(), true
}

// CleanupBaseline forwards to the collector when it implements
// CleanupBaselineProvider (v1.0.1 契约 §3：all 清理的基线重基与去重水位)。
// ok=false 当采集器未实现（mock）或引擎累计不可得——处理器据此回退
// EngineCumulative。
func (h *CollectorHub) CleanupBaseline() (instanceID string, totals storage.ChannelATotals, seqWatermark int64, ok bool) {
	p, is := h.col().(CleanupBaselineProvider)
	if !is {
		return "", storage.ChannelATotals{}, 0, false
	}
	return p.CleanupBaseline()
}
