// polling.go — Tick-driven polling, single-flight fetches, model-info
// refresh (contract §4).
//
// Cadence (defaults from internal/config):
//   - engine_interval (default 1000ms): /metrics is fetched at most once per
//     engine interval. Two drivers may call Tick — the hub's engine-interval
//     loop (app.go wiring) and the internal loop spawned by Start (standalone
//     Mode B driving) — plus manual Tick driving in Mode A tests. All drivers
//     share the gating + single-flight state below, so they never double-fetch.
//   - slots_interval (default 1000ms, constructor Options): /slots is fetched
//     at most once per slots interval. The hub's Intervals signature only
//     carries (engineMS, hardwareMS), so a slots-interval change reaches the
//     collector via collector rebuild (main-agent ReloadCollector), not hot
//     update.
//   - hardware_interval (default 2000ms): throttles the "system" event; the
//     hardware data itself rides /metrics (contract §2: hardware section).
//
// Why /v1/status is NOT fetched (design decision, task 授权自行决定):
// uptime is derived by D from engine.started (metrics/engine.go: UptimeS =
// now − started, §2: /metrics carries no uptime field), so /v1/status's
// uptime_s is redundant; every other anchor it could feed (model, KV capacity)
// has a higher-priority engine-reported source (engine.model, engine.max_
// context). Skipping it keeps the privacy surface and failure modes minimal.
//
// Single-flight (contract §4: in-flight 完成前不发起下一次): at most one
// request per endpoint. A Tick that finds an endpoint in flight waits for its
// result (bounded by the client timeout ≤5s, ctx-cancelable) and applies it,
// then re-evaluates its own due check — so concurrent drivers (hub loop vs
// internal loop) serialize instead of racing, and every Tick that launches a
// fetch applies its result before returning (Mode A determinism: one manual
// tick → observable state).
//
// Interval gating tolerates clock-domain mixing: synthetic-clock manual ticks
// (Mode A) and wall-clock loop ticks can interleave, so `now` may jump
// backward relative to the last-fetch anchor. Backward jumps are treated as
// DUE (resync), never as "wait 98 days" — real-world clock corrections get
// the same treatment. Rate math downstream (D's SampleRate guards, mapping.go
// negative guards) never produces negative speeds from a skewed anchor.
//
// The interval-gate anchors (lastMetrics/lastSlots) live in the CALLER's
// clock domain — they are set to the Tick `now` that produced the fetch,
// NOT to fetchResult.fetchedAt (real time.Now()). Otherwise a synthetic-clock
// manual tick would compare its `now` against a real-time anchor and read
// every tick as a backward jump (resync → unconditional refetch, breaking
// frozen-clock determinism). fetchedAt remains the DATA timestamp: ring
// points, history, SystemStatus.CollectedAt (never interpolated).
package basalt

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
	"tokenmonitor/internal/usageevent"
)

// fetchResult is one completed (or failed) endpoint fetch. fetchedAt is the
// real completion timestamp — used for ring points and history (never
// interpolated).
type fetchResult struct {
	path      string
	body      []byte
	fetchedAt time.Time
	err       *FetchError
}

// fetchSync performs one client.Get on the calling goroutine and wraps the
// outcome. FetchError kinds pass through; unexpected errors become ErrNetwork.
func (c *BasaltCollector) fetchSync(ctx context.Context, path string) *fetchResult {
	body, err := c.cli.Get(ctx, path)
	res := &fetchResult{path: path, fetchedAt: time.Now()}
	if err != nil {
		var fe *FetchError
		if errors.As(err, &fe) {
			res.err = fe
		} else {
			res.err = &FetchError{Kind: ErrNetwork, Endpoint: path, Msg: "请求失败", Err: err}
		}
		return res
	}
	res.body = body
	return res
}

// dueLocked reports whether an endpoint may be fetched at `now`: the interval
// elapsed, or the clock moved backward / crossed domains (resync — see file
// header). last is zero before the first fetch (always due).
//
// allowBackwardResync=false is used by single-flight WAITERS whose `now` was
// captured BEFORE the wait: the in-flight fetch they just waited on may have
// anchored `last` to a NEWER `now` from a concurrent driver, so now.Before(last)
// then reflects the waiter's stale timestamp, not a real clock rewind. Passing
// false suppresses that phantom resync (a resync storm: every stale waiter
// re-fetching immediately — measured /metrics rate ~2× the interval under 4
// concurrent drivers, Phase 5 scenario-26 investigation). A real backward jump
// is still resynced on the next Tick that does not wait (its `now` predates a
// STABLE anchor — callers only suppress when the anchor moved during the wait).
func dueLocked(last time.Time, interval time.Duration, now time.Time, allowBackwardResync bool) bool {
	if last.IsZero() {
		return true
	}
	if now.Before(last) {
		return allowBackwardResync // backward jump / mixed clock domain → resync now
	}
	return now.Sub(last) >= interval
}

// staleWaiter reports whether a single-flight waiter's backward-`now` reading
// is an artifact of the wait rather than a clock rewind: waited=true means the
// waiter blocked on an in-flight fetch; anchorBefore is the gate anchor as of
// BEFORE the wait; last is the (possibly re-anchored) anchor now. The waiter's
// `now` is stale exactly when the fetch it waited on moved the anchor PAST it.
// Callers pair this with dueLocked(..., allowBackwardResync=!stale).
func staleWaiter(waited bool, anchorBefore, last, now time.Time) bool {
	return waited && last.After(anchorBefore) && now.Before(last)
}

// ---------------------------------------------------------------------------
// /metrics polling
// ---------------------------------------------------------------------------

// pollMetrics runs one /metrics poll cycle: wait out any in-flight fetch
// (single-flight), check interval+backoff eligibility, fetch synchronously,
// apply the result. Returns the events produced by the apply phase.
func (c *BasaltCollector) pollMetrics(now time.Time) []collector.Event {
	c.mu.Lock()
	anchorBefore := c.lastMetrics
	waited := false
	for c.metricsInFlight {
		waited = true
		ch := c.metricsDone
		c.mu.Unlock()
		select {
		case <-ch:
		case <-c.ctx.Done():
			c.mu.Lock()
			return nil
		}
		c.mu.Lock()
	}
	if !dueLocked(c.lastMetrics, time.Duration(c.engineMS)*time.Millisecond, now,
		!staleWaiter(waited, anchorBefore, c.lastMetrics, now)) ||
		!c.conn.metrics.eligible(now) {
		c.mu.Unlock()
		return nil
	}
	c.metricsInFlight = true
	c.metricsDone = make(chan struct{})
	c.lastPollAt = now // status reporting: last poll ATTEMPT (freeze doc §6.2)
	ctx := c.ctx
	c.mu.Unlock()

	res := c.fetchSync(ctx, "/metrics")

	// Pure body parses OUTSIDE the critical section (Phase 5 audit, Agent A):
	// mapSystemStatus and mapLiveHints are full-body json.Unmarshal passes
	// that depend on nothing but the body — running them under c.mu blocked
	// every reader (EngineStatus/Snapshot/Today) and every other driver for
	// their duration, on top of D's OnMetrics + mapCompletedRequests (which
	// need the post-apply engine state and stay in applyMetricsResultLocked).
	// preHints is only APPLIED on the accepted-body path (mapLiveHints' doc:
	// zero hints on parse failure), so pre-parsing preserves the
	// "failures keep the previous hints" rule exactly.
	var (
		preSys    *model.SystemStatus
		preSysErr error
		preHints  liveHints
	)
	if res.err == nil {
		preSys, preSysErr = mapSystemStatus(res.body, res.fetchedAt)
		preHints = mapLiveHints(res.body)
	}

	c.mu.Lock()
	c.metricsInFlight = false
	close(c.metricsDone)
	c.applyMetricsResultLocked(res, now, preSys, preSysErr, preHints)
	c.mu.Unlock()
	// 通道A 的提交在 applyMetricsResultLocked 内排队；锁外排空发布
	// （today 聚合是 DB 读，不得在 c.mu 内执行）。
	c.drainUsageEmissions()
	return nil
}

// applyMetricsResultLocked processes one /metrics outcome under c.mu:
// connection state machine, D's OnMetrics (rows + instance change), hardware
// → SystemStatus cache, display mapping, row staging. It returns no events:
// throughput points ring into D (one per OnMetrics) and the connection-
// transition engine event is emitted at the Tick tail — Phase 6
// event-forwarding fix: emission (including the throughput ring scan) is a
// forward-driver concern, not a fetch concern (single signature check +
// unemitted-point scan, mock convention).
//
// preSys/preSysErr/preHints are the body parses pollMetrics performed BEFORE
// re-acquiring c.mu (pure functions of the body — see the call site).
func (c *BasaltCollector) applyMetricsResultLocked(res *fetchResult, now time.Time,
	preSys *model.SystemStatus, preSysErr error, preHints liveHints) {
	if res.err != nil {
		// Transport/shape failure → metrics endpoint unhealthy (backoff).
		c.conn.metrics.applyOutcome(false, res.err, now)
		c.conn.apply(now)
		return
	}

	wasOK := c.conn.metrics.ok

	// Hardware section → SystemStatus cache (independent of D's parse: a
	// drifted engine/live section must not blank the system panel).
	if preSysErr == nil {
		c.sysStatus = preSys
		c.lastSysAt = res.fetchedAt
	} else {
		log.Printf("basalt: %v(保留上次快照)", preSysErr)
	}

	// D's engine state machine FIRST — the display mapping below reads the
	// refreshed status (model name, instance anchor).
	completed, instanceChanged, err := c.eng.OnMetrics(res.body, res.fetchedAt)
	if err != nil {
		// Body fetched fine but structure drifted → incompatible (degrade
		// capabilities, keep last good state; never wipe history).
		fe := &FetchError{Kind: ErrIncompatible, Endpoint: "/metrics",
			Msg: "metrics 结构异常", Err: err}
		c.conn.metrics.applyOutcome(false, fe, now)
		c.conn.apply(now)
		return
	}

	c.conn.metrics.applyOutcome(true, nil, now)
	c.conn.apply(now)
	// Gate anchor in the caller's clock domain (file header): the Tick `now`
	// that produced this fetch, not fetchedAt (real time) — keeps frozen-
	// clock manual driving deterministic and backward jumps as resync.
	c.lastMetrics = now
	c.lastMetricsAt = now // status reporting: last SUCCESSFUL /metrics apply

	// Phase 3.5 channel B activity wake (contract §四): the /metrics
	// totals.requests cumulative feeds the adaptive list-poll ladder for free
	// (no extra fetch). Only touches chB state — channel A reads the same
	// counter through its own path.
	c.chBNoticeMetrics(now)

	// Display-layer live hints (live.phase prefill suppression §3.10 +
	// live.kv → EngineStatus.KV; mapping.go). Refreshed only on accepted
	// bodies — failures keep the previous hints (断线保留). Parsed by
	// pollMetrics outside c.mu; the zero-hints-on-drift rule of mapLiveHints
	// makes the pre-parse equivalent to the old in-lock call.
	c.hints = preHints

	// Connect / reconnect edge → refresh model base info (contract §4:
	// 连接成功/重连时刷新). Also arm the Phase 3.5 channel B capability probe
	// (contract §六: 连接/重连/实例变更探测 GET /api/monitor).
	if !wasOK && c.conn.metrics.ok {
		c.refreshDue = true
		if c.chBWantsList() {
			c.chB.probeDue = true
		}
	}
	if instanceChanged {
		// New engine instance: id-space anchors moved; the refresh pass
		// re-reads them. History/落库 are NOT cleared (contract §4:
		// 不清空已落库历史). Channel B re-probes (contract §六 实例变更探测);
		// chBApplyList resets the dedup trackers when the instance anchor moves.
		c.refreshDue = true
		c.reqChanged = true
		if c.chBWantsList() {
			c.chB.probeDue = true
		}
	}

	// Display mapping: instance-prefixed ids + completed ring. Model name
	// comes from D's parsed state (requests[] carries no model field).
	c.instancePrefix = c.instancePrefixLocked()
	if st := c.eng.Status(); st.Model != nil {
		c.engineName = *st.Model
	}
	c.recentDone = mapCompletedRequests(res.body, c.engineName, c.instancePrefix, res.fetchedAt)
	c.reqChanged = true

	if len(completed) > 0 {
		if c.chBWantsList() && !c.chB.listActive && !c.chB.probed {
			// Phase 3.5 channel B probe pending (contract §四 single-source
			// switch): buffer the requests[] rows instead of queueing. The
			// probe (same Tick, in pollMonitor) either discards them (list
			// confirmed → /api/monitor takes over seamlessly, deque ⊇ ring) or
			// drains them (fallback → requests[] stays the row source). Avoids
			// double-committing the same request from both sources.
			c.chB.pendingRows = append(c.chB.pendingRows, completed...)
		} else {
			c.queueRowsLocked(completed)
		}
	}

	// Phase 3 accounting (freeze doc §4): gap ledger + instance registry +
	// monitor-restart reconciliation. Runs on every accepted /metrics body;
	// DB-less / stubbed builds skip silently (accounting.go).
	c.reconcileLocked(now)

	// Phase 3.5 channel A (contract §三): sample the engine's six cumulative
	// totals and hand the delta to storage.ApplyChannelADelta (daily/hourly +
	// checkpoint baseline in one tx). Runs AFTER reconcileLocked and BEFORE the
	// Tick-tail flushLocked, so the channel-A baseline advances before the
	// Phase 3 checkpoint writer persists the request-id cursor. DB-less /
	// disabled / stubbed builds skip silently (channela.go).
	c.chATick(now)
}

// instancePrefixLocked builds the DISPLAY request-id prefix
// "<since>-<commit>:" — the 2-segment engine_instance_id anchor (contract §4;
// harness displayPrefix(), normal_test.go display-id and abnormal_test.go
// restart assertions all encode this form).
//
// DB row ids are a DIFFERENT, wider anchor: D's composeInstanceID renders
// "<since>-<commit>-<started>" (metrics/engine.go:293-307) because a server
// restart keeps totals.since at the earliest archived value — row ids must not
// collide across restarts (lead ruling). The display/row split is flagged for
// lead reconciliation at integration (harness displayPrefix comment).
//
// A missing commit segment renders as "" (same rule as D); until totals.since
// has been seen D's anchor is "" (engine.go:132-134 composes only once
// instanceSince != nil), so the prefix stays "" then and display ids remain
// raw rather than fabricating an anchor.
func (c *BasaltCollector) instancePrefixLocked() string {
	st := c.eng.Status()
	if st.InstanceSince == nil {
		return ""
	}
	commit := ""
	if st.Commit != nil {
		commit = *st.Commit
	}
	return strconv.FormatInt(*st.InstanceSince, 10) + "-" + commit + ":"
}

// ---------------------------------------------------------------------------
// /slots polling
// ---------------------------------------------------------------------------

// pollSlots runs one /slots poll cycle (same single-flight + gating pattern
// as pollMetrics).
func (c *BasaltCollector) pollSlots(now time.Time) []collector.Event {
	c.mu.Lock()
	anchorBefore := c.lastSlots
	waited := false
	for c.slotsInFlight {
		waited = true
		ch := c.slotsDone
		c.mu.Unlock()
		select {
		case <-ch:
		case <-c.ctx.Done():
			c.mu.Lock()
			return nil
		}
		c.mu.Lock()
	}
	if !dueLocked(c.lastSlots, c.slotsInterval, now,
		!staleWaiter(waited, anchorBefore, c.lastSlots, now)) || !c.conn.slots.eligible(now) {
		c.mu.Unlock()
		return nil
	}
	c.slotsInFlight = true
	c.slotsDone = make(chan struct{})
	ctx := c.ctx
	c.mu.Unlock()

	res := c.fetchSync(ctx, "/slots")

	c.mu.Lock()
	c.slotsInFlight = false
	close(c.slotsDone)
	events := c.applySlotsResultLocked(res, now)
	c.mu.Unlock()
	return events
}

func (c *BasaltCollector) applySlotsResultLocked(res *fetchResult, now time.Time) []collector.Event {
	if res.err != nil {
		c.conn.slots.applyOutcome(false, res.err, now)
		c.conn.apply(now)
		return nil // partial-state change surfaces via the Tick-tail engine event
	}

	active, err := c.eng.OnSlots(res.body, res.fetchedAt)
	if err != nil {
		fe := &FetchError{Kind: ErrIncompatible, Endpoint: "/slots",
			Msg: "slots 结构异常", Err: err}
		c.conn.slots.applyOutcome(false, fe, now)
		c.conn.apply(now)
		return nil
	}

	c.conn.slots.applyOutcome(true, nil, now)
	c.conn.apply(now)
	// Gate anchor in the caller's clock domain (file header) — same rule as
	// lastMetrics above.
	c.lastSlots = now
	c.slotsActive = active
	c.reqChanged = true
	return nil
}

// ---------------------------------------------------------------------------
// model-info refresh pass (connect / reconnect / model change / instance change)
// ---------------------------------------------------------------------------

// refreshRetryDelay bounds refresh-pass retries when the engine is up but an
// enrichment endpoint keeps failing. Enrichment never blocks core data, so a
// fixed delay is used instead of the connection backoff ladder.
const refreshRetryDelay = 10 * time.Second

// pollRefresh runs the enrichment pass synchronously when due: /v1/models +
// /props (mapping.go). Failures keep the last known anchors (partial
// degradation) and retry after refreshRetryDelay; they never touch the
// connection state.
func (c *BasaltCollector) pollRefresh(now time.Time) {
	c.mu.Lock()
	if !c.refreshDue || c.refreshInFlight || now.Before(c.refreshNextTry) {
		c.mu.Unlock()
		return
	}
	c.refreshInFlight = true
	c.refreshNextTry = now.Add(refreshRetryDelay) // scheduled while running; success clears it
	ctx := c.ctx
	c.mu.Unlock()

	models := c.fetchSync(ctx, "/v1/models")
	props := c.fetchSync(ctx, "/props")

	c.mu.Lock()
	c.refreshInFlight = false
	if models.err == nil {
		if ids, err := parseModelIDs(models.body); err == nil {
			c.enr.modelIDs = ids
		} else {
			log.Printf("basalt: v1/models 解析: %v", err)
		}
	}
	if props.err == nil {
		if v, slots, err := parseProps(props.body); err == nil {
			if v != nil {
				c.enr.propsVersion = v
			}
			if slots != nil {
				c.enr.totalSlots = slots
			}
		} else {
			log.Printf("basalt: props 解析: %v", err)
		}
	}
	if models.err == nil || props.err == nil {
		// At least one anchor refreshed — the pass counts as done; the next
		// trigger (connect/model change) re-arms refreshDue.
		c.refreshDue = false
		c.refreshFailures = 0
		c.refreshNextTry = time.Time{}
	} else {
		c.refreshFailures++
		// refreshDue stays armed; retry at refreshNextTry (already scheduled).
	}
	c.mu.Unlock()
}

// refreshModelInfoLocked arms a refresh when the engine model changes between
// metrics parses (contract §4: 模型变化时刷新基础信息).
func (c *BasaltCollector) refreshModelInfoLocked(st model.EngineStatus) {
	name := ""
	if st.Model != nil {
		name = *st.Model
	}
	if name != c.lastModelName {
		c.lastModelName = name
		c.refreshDue = true
	}
}

// ---------------------------------------------------------------------------
// Tick
// ---------------------------------------------------------------------------

// Tick advances the collector by one polling round and returns the events for
// the hub. Requires Start (idempotent) first; fetches run synchronously on
// the calling goroutine under single-flight (see file header), so the hub's
// sequential loop and the internal loop both stay correct. Never panics on
// any fixture state (contract red line).
//
// Phase 6 event-forwarding fix: Tick is the FORWARD driver entry — it emits
// events AND advances the emission anchors (lastEngineSig / lastHWEvent /
// reqChanged / lastThroughputTs). The internal loop drives via tickInternal.
func (c *BasaltCollector) Tick(now time.Time) []collector.Event { return c.tick(now, true) }

// tickInternal runs one polling round for the internal low-rate loop: full
// bookkeeping (fetch gates, state machine, DB staging, throughput ring) but
// event emission is suppressed — the internal loop's events are dropped, so
// consuming the emission anchors there would silently starve the hub (the
// KNOWN_BUG root cause: engine events dead after rebuild, the startup event
// lost, throughput/requests starved whenever the internal loop won the fetch
// race — production 2000ms cadence ≈ 95% of fetches).
func (c *BasaltCollector) tickInternal(now time.Time) []collector.Event { return c.tick(now, false) }

func (c *BasaltCollector) tick(now time.Time, forward bool) []collector.Event {
	c.mu.Lock()
	// Hot-update intervals (contract §1: collection.* hot update).
	if c.intervals != nil {
		if e, h := c.intervals(); e > 0 || h > 0 {
			if e > 0 {
				c.engineMS = e
			}
			if h > 0 {
				c.hwMS = h
			}
		}
	}
	if !c.started {
		c.mu.Unlock()
		return nil
	}
	prevOnline := c.conn.state.Online()
	// Date rollover → refresh daily_usage for yesterday+today (mock
	// convention: a request started before midnight but completed after it
	// keeps summary/trend/daily consistent across the boundary).
	c.checkRolloverLocked(now)
	c.mu.Unlock()

	var events []collector.Event
	events = append(events, c.pollMetrics(now)...)
	events = append(events, c.pollSlots(now)...)
	c.pollRefresh(now)
	// Phase 3.5 channel B (contract §四): /api/monitor detail source. Runs
	// AFTER pollMetrics (the connect/instance edges it needs are already set)
	// and BEFORE the flushLocked below, so the first Tick's probe resolves and
	// the buffered/switched rows commit in the same round. Channel-B failures
	// are isolated (never touch the connection state machine or channel A).
	c.pollMonitor(now)

	c.mu.Lock()
	// Model-change detection (refresh anchors on 模型变化).
	if c.conn.metrics.ok {
		c.refreshModelInfoLocked(c.eng.Status())
	}
	// Event emission is gated on the FORWARD driver (Phase 6 event-forwarding
	// fix): the internal loop shares all bookkeeping but drops its events, so
	// it must not consume the emission anchors either — doing so silently
	// killed the hub's events (KNOWN_BUG). The forward driver emits on its
	// own cadence and picks up everything the internal loop accumulated in
	// between (persistent reqChanged / throughput ring scan).
	if forward {
		// System event: throttled by hardware interval; hardware data rides
		// /metrics (contract §1 /system: hardware runs regardless of engine
		// state — emitted whenever a fresh snapshot exists).
		if c.sysStatus != nil && c.hwMS > 0 &&
			(c.lastHWEvent.IsZero() || now.Sub(c.lastHWEvent) >= time.Duration(c.hwMS)*time.Millisecond) {
			c.lastHWEvent = now
			events = append(events, collector.Event{Type: "system", Data: *c.sysStatus})
		}
		// Engine event: connection transition or observable signature change
		// (mock convention: uptime is NOT part of the signature so it does not
		// fire every second; speeds ARE part of it——见 engineSigLocked 注释).
		// 速度取原始采样（v1.0.3 §3 口径统一：Smoothed 展示层覆盖已删除，
		// 签名与 live/环同源）。
		st := c.enrichedStatusLocked(now)
		lv := c.eng.Live()
		if sig := engineSigLocked(st, lv.DecodeTokS, lv.PrefillTokS); c.conn.state.Online() != prevOnline || sig != c.lastEngineSig {
			c.lastEngineSig = sig
			events = append(events, collector.Event{Type: "engine", Data: st})
		}
		// Requests event: active slots + recently completed changed.
		// sampled_at = /slots 最近一次成功轮询时刻（applySlotsResultLocked 的
		// c.lastSlots，契约 v1.0.5 §5）：与内容是否变化无关，轮询成功即推进；
		// 内部循环提交的 reqChanged 由前向驱动补发时，时刻仍取轮询真值。
		if c.reqChanged {
			c.reqChanged = false
			var sampledAt int64
			if !c.lastSlots.IsZero() {
				sampledAt = c.lastSlots.UnixMilli()
			}
			events = append(events, collector.Event{Type: "requests",
				Data: collector.RequestsPayload{Items: c.requestListLocked(), SampledAt: sampledAt}})
		}
		// Throughput event: emit every ring point a forward Tick has not
		// emitted yet (one event per point — wire shape v1.0.3 契约 §2: Data
		// is a single model.ThroughputEvent, ring point + sampled_at + live
		// 快照). The ring is ts-ascending (D's buffer); points fetched by the
		// INTERNAL loop are picked up here instead of being lost. Strict `>`:
		// same-millisecond points (frozen-clock Mode A driving) emit once —
		// ring/REST still carry every point.
		//
		// sampled_at = 环点 TS = 本 tick 采样完成时刻（OnMetrics 的
		// fetchedAt，真实 time.Now()）——§6：心跳/补发不参与，值不变仍逐
		// tick 前进。live 快照取发射时刻的修正 liveStateLocked（契约 §2：
		// B 按帧写 store.live，latest-wins，最新帧即最新采样口径）。
		if pts := c.eng.Throughput(); len(pts) > 0 {
			var liveSnap *model.LiveSnapshot
			for _, pt := range pts {
				if pt.TS > c.lastThroughputTs {
					c.lastThroughputTs = pt.TS
					if liveSnap == nil {
						snap := c.liveSnapshotLocked(now)
						liveSnap = &snap
					}
					events = append(events, collector.Event{Type: "throughput",
						Data: model.ThroughputEvent{
							TS:          pt.TS,
							DecodeTokS:  pt.DecodeTokS,
							PrefillTokS: pt.PrefillTokS,
							SampledAt:   pt.TS,
							Live:        *liveSnap,
						}})
				}
			}
		}
	}
	// Flush finalized rows + affected daily_usage in one transaction
	// (contract §3.1, mock flushLocked pattern). Runs on BOTH drivers: the
	// DB bookkeeping is the internal loop's reason to exist.
	c.flushLocked(now)
	c.mu.Unlock()

	// 通道B 的提交在 flushLocked 内排队；锁外排空发布（两个驱动都经
	// 此处，内部循环的提交同样发布——发布直达监听器，不依赖事件转发）。
	c.drainUsageEmissions()

	return events
}

// ---------------------------------------------------------------------------
// DB staging + flush (mock pattern)
// ---------------------------------------------------------------------------

// engineSigLocked 引擎事件签名：连接/模型/并发/KV/实例锚/槽位/last_error + 实时速度。
//
// last_error 入签名：Online() 不变的状态转换（如在线↔部分可用、离线态内错误类型
// 变化）也必须到达客户端——UI 的部分可用横幅与失败原因只存在于 EngineStatus；
// 稳态静默保持（client.go 错误文本无时变成分，重复失败签名不动）。
// 速度入签名是「采集到即更新」的要求：稳定生成期间状态与槽位不变而速度逐 tick
// 变化，签名不含速度则不发射 engine 事件，前端顶部速度会停留在过期值；空闲时
// 速度恒定（idle → 0），签名不变，不产生事件风暴。1 位小数与显示精度一致，
// 避免亚精度抖动。
func engineSigLocked(st model.EngineStatus, dec, pre *float64) string {
	part := func(s *string) string {
		if s == nil {
			return "-"
		}
		return *s
	}
	kvUsed := int64(-1)
	if st.KV != nil {
		kvUsed = st.KV.Used / 1024
	}
	conc := "-"
	if st.Concurrency != nil {
		conc = fmt.Sprintf("%d/%d/%d", st.Concurrency.Running, st.Concurrency.Slots, st.Concurrency.Queued)
	}
	instSince := int64(-1)
	if st.InstanceSince != nil {
		instSince = *st.InstanceSince
	}
	speed := func(v *float64) string {
		if v == nil {
			return "-"
		}
		return fmt.Sprintf("%.1f", *v)
	}
	return fmt.Sprintf("%v|%s|%s|%s|kv%d|%d|%v|%s|sp%s/%s",
		st.Online, part(st.Model), part(st.Version), conc, kvUsed,
		instSince, st.BatchSlots != nil, part(st.LastError), speed(dec), speed(pre))
}

// queueRowsLocked stages completed-request rows for the flush. Dirty dates
// cover every calendar day the rows touch (started/ended), so daily usage
// stays consistent across midnight (contract §3.1).
func (c *BasaltCollector) queueRowsLocked(rows []storage.RequestLogRow) {
	if c.dirtyDates == nil {
		c.dirtyDates = map[string]struct{}{}
	}
	for _, r := range rows {
		c.pendingRows = append(c.pendingRows, r)
		c.dirtyDates[time.UnixMilli(r.StartedAt).Format("2006-01-02")] = struct{}{}
		if r.EndedAt != nil {
			c.dirtyDates[time.UnixMilli(*r.EndedAt).Format("2006-01-02")] = struct{}{}
		}
	}
}

// checkRolloverLocked tracks the calendar-day boundary. Phase 3.5 (contract
// §三 增量归属): channel A attributes each totals delta to the SAMPLE-TIME
// local day/hour, so daily_usage/usage_hourly need no request_log recompute on
// rollover — the old RefreshDailyUsage recompute (Phase 3) would overwrite the
// additive channel-A rows and then double-count against the next delta, so it
// is deliberately gone. Only the day anchor is kept here.
func (c *BasaltCollector) checkRolloverLocked(now time.Time) {
	todayKey := now.Format("2006-01-02")
	if c.todayDate == todayKey {
		return
	}
	c.todayDate = todayKey
}

// flushLocked commits queued request_log rows and refreshes every affected
// daily_usage row in one transaction (contract §3.1), then persists the
// Phase 3 reconciliation checkpoint (accounting.go).
func (c *BasaltCollector) flushLocked(now time.Time) {
	if c.db == nil {
		return
	}
	if len(c.pendingRows) > 0 {
		rows := c.pendingRows
		dirty := c.dirtyDates
		c.pendingRows = nil
		c.dirtyDates = map[string]struct{}{}
		stored, err := c.db.UpsertRequestLog(rows)
		if err != nil {
			log.Printf("basalt: UpsertRequestLog(%d rows): %v", len(rows), err)
			// Re-queue so a transient DB failure does not drop history;
			// the dirty dates go back with the rows so the eventual
			// success still reports every affected day.
			c.pendingRows = append(rows, c.pendingRows...)
			c.dirtyDates = dirty
			return
		}
		if stored > 0 {
			// 通道B 提交成功：request_log 变化 → usage_updated
			// （request_history_changed=true，affected_dates=行所属本地日）。
			c.queueUsageEmission(usageEmission{
				days:       sortedDayKeys(dirty),
				reqHistory: true,
			})
		}
	}
	// Checkpoint AFTER the commit succeeded: the anchor must never claim
	// rows that are not in request_log. It also advances on empty flushes —
	// the first connection against engine history commits zero rows, yet the
	// instance anchor + totals must be checkpointed then, or a later monitor
	// restart could not bound the unobservable window.
	c.writeCheckpointLocked(now)
}

// ---------------------------------------------------------------------------
// usage_updated 发布（v1.0.1 契约 §2）
// ---------------------------------------------------------------------------

// usageEmission 是一次已提交的用量变更的排队记录。提交侧（持 c.mu）只登记
// 事实；排空侧（锁外）补 today/completeness 后经 usageevent 发布——
// today 聚合是 DB 读，监听器广播也不应持 c.mu。
//
// aggregatesChanged（v1.0.2 契约 §2）标记本次提交是否改动
// daily_usage/usage_hourly：通道A 增量提交 = true；通道B 仅明细提交 = false
// （零值，构造点无需显式设置）。from_revision 不在此处：Notifier.Emit
// 统一填单事件 from=rev，合并覆盖由 SSE hub 槽维护（Notifier 不感知槽）。
type usageEmission struct {
	days              []string
	buckets           []model.UsageBucketKey
	reqHistory        bool
	aggregatesChanged bool
}

// SetUsageNotifier 接线 usage_updated 发布器（启动阶段调用一次）；
// nil 解除接线。注入风格与 SetIntervals 一致。
func (c *BasaltCollector) SetUsageNotifier(n *usageevent.Notifier) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.usageNotifier = n
}

// queueUsageEmission 登记一次已提交的用量变更，等待下一次排空发布。
// 调用方持 c.mu；未接线发布器时为空操作。
func (c *BasaltCollector) queueUsageEmission(e usageEmission) {
	if c.usageNotifier == nil {
		return
	}
	c.pendingUsage = append(c.pendingUsage, e)
}

// drainUsageEmissions 在 c.mu 之外发布排队的事变。同一批只算一次
// today（批内提交均已完成，今日统计即当前真值；SSE 同类型合并后
// 前端只会看到最新一帧）。未接线或队列为空时不产生任何 DB 读。
func (c *BasaltCollector) drainUsageEmissions() {
	c.mu.Lock()
	n := c.usageNotifier
	queue := c.pendingUsage
	c.pendingUsage = nil
	db := c.db
	c.mu.Unlock()
	if n == nil || len(queue) == 0 {
		return
	}
	var today *model.TodayStats
	var completeness string
	if db != nil {
		// 查询失败（§7.3：失败 ≠ 真实 0）→ today=nil（事件契约：null =
		// 不可得，前端保留上一次值），绝不发布零值覆盖已确认统计。
		stats, ok := aggregateToday(db)
		if ok {
			today = &stats
		}
		if row, err := db.DailyRow(time.Now().Format("2006-01-02")); err == nil {
			completeness = row.Completeness
		}
	}
	for _, e := range queue {
		n.Emit(usageevent.UsageUpdatedFields{
			AffectedDates:         e.days,
			Today:                 today,
			ChangedBuckets:        e.buckets,
			RequestHistoryChanged: e.reqHistory,
			AggregatesChanged:     e.aggregatesChanged,
			Completeness:          completeness,
		})
	}
}

// sortedDayKeys 把脏日期集合渲染为升序数组（事件的 affected_dates）。
func sortedDayKeys(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for day := range set {
		out = append(out, day)
	}
	sort.Strings(out)
	return out
}
