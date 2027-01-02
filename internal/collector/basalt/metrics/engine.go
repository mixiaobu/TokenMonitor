// Package metrics is the pure-computation core of the Basalt collector
// (docs/PHASE2-CONTRACT.md §4).
//
// It performs NO network I/O, touches NO database, and depends on no sibling
// files of internal/collector/basalt: inputs are raw JSON bodies ([]byte) of
// /metrics and /slots plus a timestamp; outputs are model.* types and
// storage.RequestLogRow values.
//
// Ground truth for every accounting rule: docs/PHASE2-CONTRACT.md §2 (Basalt
// interface facts), §3 (token accounting, 18 confirmed rules), §4 (collector
// design + throughput algorithms A–G), §9 (source-level conclusions).
package metrics

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// Engine holds all mutable computation state of one Basalt engine instance.
// It is safe for concurrent use: the collector goroutine feeds OnMetrics /
// OnSlots while HTTP handlers read Status / Live / Throughput / SystemHistory.
type Engine struct {
	mu sync.RWMutex

	// metricsSeen becomes true on the first successful OnMetrics and stays
	// true until Reset. Online/offline transitions (OfflineSince, LastError)
	// are owned by the collector; the engine never fabricates them.
	metricsSeen bool

	status model.EngineStatus // last engine status view
	live   model.LiveState    // last live state view
	// activeID is the canonical identity of the active-request set from the
	// latest successful /slots ("" = never polled successfully or no active
	// slots). It is trusted ONLY while slotSampledAt stays within
	// slotsFreshWindow — a stale anchor must not outlive the slots sample
	// (v1.0.5R3 §3).
	activeID string
	// slotSampledAt is the instant of the latest successful OnSlots; the
	// decode-slot count is only trusted while it stays within
	// slotsFreshWindow (v1.0.5R2 §2.3). Zero = never sampled.
	slotSampledAt time.Time
	// slotsFreshWindow bounds the decode-slot freshness: max(3×slots
	// interval, 4s), injected by the collector via SetSlotsInterval. The
	// default matches the default 1s slots cadence.
	slotsFreshWindow time.Duration
	// engineInterval is the /metrics polling cadence (injected via
	// SetEngineInterval), bounding the diff continuity window
	// max(5×interval, 15s).
	engineInterval time.Duration
	// diffBase is the live.generated cross-tick diff baseline: one object,
	// updated/invaluated as a WHOLE (v1.0.5R3 §2) — counter, identity,
	// instance anchor and timestamp always describe the same valid sample.
	diffBase diffBaseline

	counters counterSet     // cumulative totals, reset-safe diffs
	tp       throughputRing // 1h throughput ring (one point per tick)
	reqs     requestTracker // requests[] ring-window diff
	sys      systemRings    // gpu_util / gpu_mem / cpu / mem 1h rings
	// decodeSlots is the count of DECODING slots from the latest /slots
	// (v1.0.3 §2 环点 gap 规则 / §4 多并发): nil = /slots never polled
	// successfully. The ring gates its decode value on decode activity —
	// idle / prefill-only renders a gap (nil), never a fabricated 0.
	decodeSlots *int

	instanceID     string  // "<since>-<commit>-<started>" engine instance anchor (lead ruling)
	instanceSince  *int64  // totals.since (last seen)
	instanceCommit *string // engine.commit (last seen)
	lastStarted    *int64  // top-level started (server process anchor)
	lastEngineSt   *int64  // gaps.engine_start (engine process anchor)

	// lostRequests counts completions that the 12-entry requests[] ring
	// dropped between two polls (totals.requests delta > new ids observed).
	// LIMITATION: the ring only keeps the most recent 12 entries; if more
	// than 12 requests complete within one collection interval the older
	// ones are gone from the engine side and can never be recovered here.
	lostRequests int64

	// accounting latches: set by OnMetrics, consumed (return-and-
	// clear) by the collector's accounting layer via the Take* accessors.
	// They make restart/reset/overflow events visible ONCE each — a gap the
	// collector has not yet recorded cannot be re-derived later.
	countersReset     bool // a totals counter re-baselined (decrease) this tick
	serverRestartSeen bool // top-level started anchor changed this tick
}

// NewEngine returns an empty Engine. Nothing is sampled until OnMetrics /
// OnSlots are called; all accessors then report the "never seen" state
// (Online=false, nil pointers, empty rings).
func NewEngine() *Engine {
	return &Engine{
		live:             model.LiveState{State: model.PhaseUnavailable},
		slotsFreshWindow: defaultSlotsFreshWindow,
		engineInterval:   defaultEngineInterval,
	}
}

// diffBaseline is the live.generated cross-tick diff baseline (v1.0.5R3 §2).
// 整体更新、整体失效：generated/sampledAt/requestIdentity/engineInstance
// 永远描述同一次有效计数器样本，禁止混用不同采样时刻的计数器/身份/时间。
// valid=false 时其余字段只是最后一次观测的残留，不参与差分。
type diffBaseline struct {
	valid           bool
	generated       int64
	sampledAt       time.Time
	requestIdentity string // 新鲜 /slots 活动集身份（"" = 未知）
	engineInstance  string // 基线时刻的引擎实例锚（"" = 未知）
}

// ---------------------------------------------------------------------------
// Frozen seam (contract §4): the collector's metricsEngine interface.
// ---------------------------------------------------------------------------

// OnMetrics consumes one raw /metrics body. It updates every derived view
// (status, live, counters, throughput ring, system rings, requests ring) and
// returns the newly completed requests as storage rows ready for
// storage.DB.CommitRequests.
//
// instanceChanged is true when totals.since moved after having been seen
// before (new engine instance anchor); the first sight of since establishes
// the anchor without reporting a change. Rows carry EngineInstanceID =
// "<since>-<commit>-<started>" (the started segment keeps ids unique across
// server restarts — lead ruling).
//
// A malformed body (bad JSON / type mismatch) returns a non-nil error and
// leaves all state untouched (capability degradation is the caller's job).
func (e *Engine) OnMetrics(body []byte, now time.Time) (completed []storage.RequestLogRow, instanceChanged bool, err error) {
	var doc metricsDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, false, fmt.Errorf("metrics: parse: %w", err)
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	e.metricsSeen = true

	// --- three-layer restart detection (contract §4) -----------------------
	serverRestart := false

	// ① top-level `started` change = server process restarted: totals.requests
	//    zeroes (reset-tolerant diff absorbs it), requests[] clears and ids
	//    restart at r_0001. WITH a configured --totals-file/--config archive,
	//    prompt/reused/written survive and since = earliest archived value;
	//    WITHOUT one (this deployment, audit §3.2) ALL totals zero on restart
	//    and request_log is the only persistent ledger (lead ruling L7).
	if doc.Started != nil {
		s := int64(*doc.Started)
		// First observation (lastStarted == nil) is a connection, NOT a
		// restart: the latch must only fire on a CHANGE from a previously
		// observed anchor, or every first connect would record a bogus
		// engine_restart gap.
		if e.lastStarted != nil && *e.lastStarted != s {
			serverRestart = true
		}
		e.lastStarted = &s
	}
	if serverRestart {
		e.serverRestartSeen = true
	}

	// ② gaps.engine_start change = engine process restarted (server kept
	//    running): totals unchanged, best cleared. Nothing to reset here.
	if doc.Gaps != nil && doc.Gaps.EngineStart != nil {
		es := int64(*doc.Gaps.EngineStart)
		e.lastEngineSt = &es
	}

	// ③ totals.since change = instance anchor update → instanceChanged.
	if doc.Totals != nil && doc.Totals.Since != nil {
		since := int64(*doc.Totals.Since)
		if e.instanceSince != nil && *e.instanceSince != since {
			instanceChanged = true
		}
		s := since
		e.instanceSince = &s
	}
	if doc.Engine != nil && doc.Engine.Commit != nil {
		c := *doc.Engine.Commit
		e.instanceCommit = &c
	}
	if e.instanceSince != nil {
		e.instanceID = e.composeInstanceID()
	}

	// --- cumulative counters (reset-safe diffs, contract §3/§4) ------------
	deltas := e.counters.update(doc.Totals)
	if deltas.AnyReset {
		e.countersReset = true
	}

	// --- engine status ------------------------------------------------------
	e.updateStatusLocked(doc, now)

	// --- live state + one throughput ring point -----------------------------
	e.updateLiveLocked(doc, now)

	// --- system history rings (hardware section) ----------------------------
	e.sys.append(doc.Hardware, now)

	// --- requests[] ring-window diff ----------------------------------------
	rows := e.reqs.update(doc.Requests, e.instanceID, statusModel(&e.status),
		serverRestart || instanceChanged)
	if deltas.Requests > 0 {
		if lost := deltas.Requests - float64(len(rows)); lost > 0 {
			// More completions than new ids observed → the 12-entry ring
			// dropped them between polls. Recorded, never fabricated.
			e.lostRequests += int64(lost)
		}
	}

	return rows, instanceChanged, nil
}

// OnSlots consumes one raw /slots body and returns the active-request view
// (is_processing=true slots only; contract §4 / §9.3). Idle slots keep
// residual ctx_used / drafts_* values from their previous request — those are
// never surfaced (only is_processing fields are meaningful).
func (e *Engine) OnSlots(body []byte, now time.Time) ([]model.RequestInfo, error) {
	var slots []slotEntry
	if err := json.Unmarshal(body, &slots); err != nil {
		return nil, fmt.Errorf("slots: parse: %w", err)
	}
	active := buildActiveRequests(slots, now)
	// v1.0.3 §4: the decode-slot count is the authority for "is anything
	// decoding" — the ring gap rule and the collector's prefill suppression
	// both count from it instead of trusting a global phase flag.
	n := 0
	for _, ri := range active {
		if ri.Phase == model.PhaseDecoding {
			n++
		}
	}
	e.mu.Lock()
	e.decodeSlots = &n
	// 活动请求身份（v1.0.5R3 §3 差分身份源：仅在新鲜窗口内可信，过期即
	// 身份未知）与采样时刻（v1.0.5R2 §2.3 新鲜度）：仅解析成功时推进——
	// /slots 失败不更新（调用方已提前返回）。
	e.activeID = activeIdentity(active)
	e.slotSampledAt = now
	e.mu.Unlock()
	return active, nil
}

// SetSlotsInterval wires the /slots polling cadence: the decode-slot
// freshness window is max(3×interval, 4s) (v1.0.5R2 §2.3). Optional
// injection — the collector calls it when the engine supports it (the
// frozen engineMetrics seam stays unchanged). d <= 0 restores the default.
func (e *Engine) SetSlotsInterval(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.slotsFreshWindow = defaultSlotsFreshWindow
	if w := 3 * d; d > 0 && w > defaultSlotsFreshWindow {
		e.slotsFreshWindow = w
	}
}

// SetEngineInterval wires the /metrics polling cadence: the diff continuity
// window is max(5×interval, 15s) (v1.0.5R3 §2 — 两个有效样本间隔超过窗口 =
// 连续性不可证 → 基线失效). Optional injection — the collector calls it at
// construction and on hot update. d <= 0 restores the default.
func (e *Engine) SetEngineInterval(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.engineInterval = defaultEngineInterval
	if d > 0 {
		e.engineInterval = d
	}
}

// defaultSlotsFreshWindow is the freshness floor when no slots interval is
// injected (matches the default 1s slots cadence: max(3s, 4s) = 4s).
const defaultSlotsFreshWindow = 4 * time.Second

// defaultEngineInterval matches config.DefaultEngineIntervalMS — the
// continuity-window default before the collector injects the real cadence.
const defaultEngineInterval = time.Second

// defaultContinuityFloor is the continuity-window floor: max(5×engine
// interval, 15s) never shrinks below 15s (v1.0.5R3 §2).
const defaultContinuityFloor = 15 * time.Second

// activeIdentity builds the canonical identity of the active-request set:
// one "<slot>@<startedMs>" part per processing slot, sorted, joined with
// "|". Slot reuse changes `started`, completions/additions change the part
// count — either moves the identity, which is exactly the signal the
// live.generated cross-tick diff guard needs. "" = no active slots.
func activeIdentity(active []model.RequestInfo) string {
	if len(active) == 0 {
		return ""
	}
	parts := make([]string, 0, len(active))
	for _, r := range active {
		slot := -1
		if r.SlotID != nil {
			slot = *r.SlotID
		}
		parts = append(parts, strconv.Itoa(slot)+"@"+strconv.FormatInt(r.StartedAt, 10))
	}
	sort.Strings(parts)
	return strings.Join(parts, "|")
}

// Status returns the latest engine status view. Online is false until the
// first successful /metrics poll; OfflineSince / LastError are owned by the
// collector and are passed through untouched.
func (e *Engine) Status() model.EngineStatus {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.status
}

// Live returns the latest live state view:
//   - State mapped from live.state (same Phase vocabulary the mock collector
//     exposes): generating→decoding, reading→prefill, loading→waiting,
//     idle/unloaded/asleep→completed (online-but-idle), anything else /
//     never sampled → unavailable.
//   - DecodeTokS: live.tok_s when reported; 0 when online but idle (user
//     rule G: idle = 0 tok/s); nil when generating/queued without a speed
//     sample or when nothing was ever sampled (v1.0.5R2 §2.2 八态语义：
//     零填充仅「在线确认空闲」触发，缺速度一律 nil → 前端 —).
//   - PrefillTokS: live.prefill_tok_s_mean (new-read-token accounting,
//     §3-16); nil when the engine does not report it — never 0.
//   - Queued: live.queued; nil when not reported.
func (e *Engine) Live() model.LiveState {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if !e.metricsSeen {
		return model.LiveState{State: model.PhaseUnavailable}
	}
	return e.live
}

// Throughput returns the whole buffered 1h throughput ring (one real
// timestamped point per OnMetrics tick, no interpolation) — the exact slice
// type Collector.ThroughputWindow returns.
func (e *Engine) Throughput() []model.ThroughputPoint {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.tp.points(nil)
}

// ThroughputWindow returns buffered throughput points within window, measured
// back from the most recent sample. window <= 0 returns everything.
func (e *Engine) ThroughputWindow(window time.Duration) []model.ThroughputPoint {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.tp.window(window)
}

// SystemHistory returns buffered history points for a metric within window
// (metric names: MetricGPUUtil / MetricGPUMem / MetricCPU / MetricMem; gpu
// selects the GPU index for gpu_* metrics, ignored otherwise) — the exact
// signature of Collector.SystemHistory.
func (e *Engine) SystemHistory(metric string, window time.Duration, gpu int) []model.HistPoint {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.sys.history(metric, window, gpu)
}

// Reset clears every piece of state (data-source switch, engine rebuild).
// The engine forgets baselines, rings, instance anchors and known request
// ids; accessors report the "never seen" state again.
//
// NOTE: fields are cleared individually — never `*e = Engine{}`, which would
// overwrite the mutex itself while it is held ("Unlock of unlocked RWMutex").
func (e *Engine) Reset() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.metricsSeen = false
	e.status = model.EngineStatus{}
	e.live = model.LiveState{State: model.PhaseUnavailable}
	e.activeID = ""
	e.slotSampledAt = time.Time{}
	e.slotsFreshWindow = defaultSlotsFreshWindow
	e.engineInterval = defaultEngineInterval
	e.diffBase = diffBaseline{}
	e.counters = counterSet{}
	e.tp = throughputRing{}
	e.reqs = requestTracker{}
	e.sys = systemRings{}
	e.decodeSlots = nil
	e.instanceID = ""
	e.instanceSince = nil
	e.instanceCommit = nil
	e.lastStarted = nil
	e.lastEngineSt = nil
	e.lostRequests = 0
	e.countersReset = false
	e.serverRestartSeen = false
}

// InstanceID returns the current engine instance anchor
// "<since>-<commit>-<started>" ("" until totals.since has been seen).
// Request rows carry it as EngineInstanceID and prefix their IDs with it so
// ids survive restarts: the started segment moves on every server-process
// restart (§3-8: since/commit are preserved across such restarts), and an
// engine-process restart does not reset the requests[] id space at all.
func (e *Engine) InstanceID() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.instanceID
}

// LostRequests returns how many completions the 12-entry requests[] ring
// dropped between polls (informational only — those requests are gone from
// the engine side and are never fabricated).
func (e *Engine) LostRequests() int64 {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.lostRequests
}

// TakeLostRequests returns the ring-overflow count and RESETS it (the
// collector's accounting layer records each batch once as a usage gap —
// audit L2: losses must become visible, never silent).
func (e *Engine) TakeLostRequests() int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := e.lostRequests
	e.lostRequests = 0
	return n
}

// TakeCountersReset returns whether any totals counter re-baselined (a
// decrease — restart without archive, /api/totals-reset, or a preserving
// restart with a smaller archived value) since the last call, and clears the
// flag. The collector records a counter_reset gap per latch.
func (e *Engine) TakeCountersReset() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.countersReset
	e.countersReset = false
	return r
}

// TakeServerRestart returns whether the top-level `started` anchor changed
// since the last call (engine server process restarted; totals.requests
// zeroes without an archive — audit §3.2) and clears the flag. The collector
// records an engine_restart gap per latch.
func (e *Engine) TakeServerRestart() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.serverRestartSeen
	e.serverRestartSeen = false
	return r
}

// CounterBaselines returns the cumulative totals as last observed by the
// engine (nil = the field was never reported — null semantics). The
// checkpoint layer persists these for restart reconciliation. The reused /
// written baselines back the engine-cumulative view (freeze doc §6.2:
// totals_cached = reused, totals_written = written).
func (e *Engine) CounterBaselines() (requests, prompt, reused, written *float64) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.counters.requests.known {
		v := e.counters.requests.baseline
		requests = &v
	}
	if e.counters.prompt.known {
		v := e.counters.prompt.baseline
		prompt = &v
	}
	if e.counters.reused.known {
		v := e.counters.reused.baseline
		reused = &v
	}
	if e.counters.written.known {
		v := e.counters.written.baseline
		written = &v
	}
	return
}

// CounterTotals6 returns all six cumulative totals as last observed by the
// engine (nil = the field was never reported — null semantics). Channel A
// (basalt/channela.go) feeds these into storage.ApplyChannelADelta,
// which owns the checkpoint baseline / delta / gap ledger. Extends
// CounterBaselines with the two timing counters (prompt_ms / decode_ms) that
// drive the aggregate throughput fields; the same reset-safe baselines.
func (e *Engine) CounterTotals6() (requests, prompt, reused, written, promptMS, decodeMS *float64) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.counters.requests.known {
		v := e.counters.requests.baseline
		requests = &v
	}
	if e.counters.prompt.known {
		v := e.counters.prompt.baseline
		prompt = &v
	}
	if e.counters.reused.known {
		v := e.counters.reused.baseline
		reused = &v
	}
	if e.counters.written.known {
		v := e.counters.written.baseline
		written = &v
	}
	if e.counters.promptMS.known {
		v := e.counters.promptMS.baseline
		promptMS = &v
	}
	if e.counters.decodeMS.known {
		v := e.counters.decodeMS.baseline
		decodeMS = &v
	}
	return
}

// LastRequestSeq returns the numeric sequence of the newest observed request
// id (r_NNNN → NNNN; 0 when no id has been observed). Persisted in the
// checkpoint as the request_log cursor.
func (e *Engine) LastRequestSeq() int64 {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.reqs.LastSeq()
}

// composeInstanceID builds "<since>-<commit>-<started>" (lead ruling: the
// started segment is REQUIRED — per §3-8 a server restart keeps totals.since
// at the earliest archived value with the same commit, so a since+commit-only
// anchor would collide across server restarts and REPLACE would overwrite
// the previous instance's history rows). A missing part renders as an empty
// segment — the anchor only becomes meaningful once totals.since is known.
func (e *Engine) composeInstanceID() string {
	since := ""
	if e.instanceSince != nil {
		since = fmt.Sprintf("%d", *e.instanceSince)
	}
	commit := ""
	if e.instanceCommit != nil {
		commit = *e.instanceCommit
	}
	started := ""
	if e.lastStarted != nil {
		started = fmt.Sprintf("%d", *e.lastStarted)
	}
	return since + "-" + commit + "-" + started
}

// updateStatusLocked maps the engine section onto model.EngineStatus. Every
// field the engine does not report stays nil (null semantics — never filled
// from reference configuration, contract §1).
func (e *Engine) updateStatusLocked(doc metricsDoc, now time.Time) {
	st := e.status // carry collector-owned fields (OfflineSince/LastError)
	st.Online = true
	if doc.Engine != nil {
		en := doc.Engine
		if en.Model != nil {
			st.Model = en.Model
		}
		if en.Version != nil {
			st.Version = en.Version
		}
		if en.MaxContext != nil {
			st.MaxContext = en.MaxContext
		}
		if en.Lapilli != nil {
			st.LapilliVersion = en.Lapilli
		}
		if en.Quant != nil {
			st.Quant = en.Quant
		}
		if en.KV != nil {
			st.KVType = en.KV
		}
		if en.BatchSlots != nil {
			st.BatchSlots = en.BatchSlots
		}
		if en.Commit != nil {
			st.Commit = en.Commit
		}
		// Preempted = cumulative preemptions since engine start (§2 engine
		// keys: running / preempted / preemptions). live.preempted is the
		// instantaneous count and is NOT this field.
		if en.Preemptions != nil {
			st.Preempted = en.Preemptions
		}
	}
	if e.instanceSince != nil {
		s := *e.instanceSince
		st.InstanceSince = &s
	}
	if e.lastStarted != nil {
		s := *e.lastStarted
		st.StartedAt = &s
		// uptime = now − started (§2: /metrics has no uptime field).
		if up := now.Unix() - s; up >= 0 {
			st.UptimeS = model.F64(float64(up))
		}
	}
	e.status = st
}

// updateLiveLocked maps the live section and appends exactly one throughput
// ring point per tick (real timestamp, no interpolation — rule A/G).
//
// 三口径（v1.0.5R2 §2 口径统一，注释与实现一致）：
//   - 环点（throughputRing）：生成吞吐率（全局多槽合计）+ 预填充吞吐率；
//     无活动解码（空闲/仅预填充）→ decode = nil（gap，图表断线，不画 0）；
//   - live/KPI：生成吞吐率 = 同一原始采样；在线确认空闲 → 0（rule G，
//     标签 空闲）；其余缺速度一律 nil（→ 前端 —，绝不伪装 0）；
//   - 活动请求表（逐行生成速率）= /slots 每槽 tok_s（slots.go），与本处
//     全局口径互不填充。
func (e *Engine) updateLiveLocked(doc metricsDoc, now time.Time) {
	ls := model.LiveState{State: model.PhaseUnavailable}
	var prefill *float64
	if doc.Live != nil {
		ls.State = mapLiveState(doc.Live.State)
		if doc.Live.Queued != nil {
			q := *doc.Live.Queued
			ls.Queued = &q
		}
		// prefill_tok_s_mean: new-read-token accounting only (§3-16); null
		// when the engine does not report it — never 0 (degradation §3-17).
		prefill = doc.Live.PrefillTokS
	}
	// 预填充吞吐率权威源 = live.prefill_tok_s_mean（§3-16 新读 Token 口径），
	// 缺失 → nil（绝不 0）。历史完成请求的 requests[].prompt_ms 回退已删除
	// （v1.0.5R2 §2.1）：旧快新慢场景会用过期请求的速度填充当前值。
	ls.PrefillTokS = prefill
	e.live = ls

	// 生成吞吐率（全局多槽合计）原始采样优先级（v1.0.5R3 §2/§3）：
	//  1. live.tok_s — 引擎 2s 窗口聚合（§3-15），唯一权威实时源。totals
	//     差分被禁止用于实时速度：totals 只在请求完成时跳变（§2 计数器更新
	//     时机），会画出假峰/平线（rule A）。
	//  2. live.generated 跨 tick 差分回退 — 仅当基线有效且归属可证
	//     （generatedDiffLocked：整体基线 + 身份/实例/单解码槽位守卫 +
	//     最新请求非预填充守卫）。
	//  3. 否则 nil（→ 前端 —）。
	//
	// generated 存在即推进基线生命周期（即使 tok_s 在场也保持基线跟随最新
	// 计数器样本——tok_s 消失后差分才对得上最近一次有效采样）；generated
	// 缺失的 tick 不更新不失效（基线保留最后一个有效计数器样本）。
	var decode *float64
	if doc.Live != nil && doc.Live.Generated != nil {
		// v1.0.6 §5 复核：live.phase=prefill 时 live.generated 属于最新请求
		// （预填充期恒 0）——单解码槽位但存在更新的预填充请求时，差分端点
		// 归属不可证（读到的可能是预填充请求的计数器，恒 0 会画成假 0），
		// 不差分（nil）；基线照常推进。
		latestPrefill := doc.Live.Phase != nil && *doc.Live.Phase == "prefill"
		decode = e.generatedDiffLocked(now, *doc.Live.Generated, latestPrefill)
	}
	if doc.Live != nil && doc.Live.TokS != nil {
		v := *doc.Live.TokS
		decode = &v
	}
	// v1.0.3 §2 环点 gap 规则（用户实机反馈：空闲时线断掉，不画 0）：
	// 有活动解码 → 环点 decode = 最新真实采样；无活动解码（空闲或仅预填充）
	// → 环点 decode = nil（gap，图表断线）；prefill 有值照填。
	// 「在线空闲→0」只作用于 live 状态（KPI），不再写入环。
	ringDecode := decode
	if !e.hasDecodeActivityLocked(doc, ls, decode, now) {
		ringDecode = nil
	}
	// live/KPI 口径（v1.0.5R2 §2.2 八态语义）：零填充**仅**「在线确认空闲」
	// 触发（rule G，标签 空闲）；正在生成/排队但速度暂缺 → nil（—）；
	// 数据缺失（无 live 段）→ nil（绝不伪装空闲）。unavailable ≠ 空闲。
	liveDecode := decode
	if liveDecode == nil && doc.Live != nil && ls.State == model.PhaseCompleted {
		liveDecode = model.F64(0)
	}
	e.live.DecodeTokS = liveDecode

	e.tp.append(now, ringDecode, prefill)
}

// ---------------------------------------------------------------------------
// live.generated 跨 tick 差分（v1.0.5R3 §2 基线对象 / §3 身份判定）
// ---------------------------------------------------------------------------

// Lapilli live.generated 跟踪语义（源码证据：lapilli serve/service_status.py
// run_state()）：live.generated = **最新一个在途请求**（live_reqs 按开始顺序
// 插入，取 values()[-1]）的 generated 计数器；请求开始时归零
// （service_raw.py st.update(..., generated=0, ...)），非 busy 时为 null。
// live.tok_s 则是全部在途请求速率之和（_tok_s 逐请求求和）——全局口径。
// 因此多并发时 live.generated 只属于「最新请求」：被其他在途请求跟踪的
// 计数器歧义存在。归属可证的充分条件 = 新鲜 /slots 恰好一个活动解码槽位
// （唯一解码请求即唯一归属候选；契约 §3 裁定）。已接受限制：
//   - 同槽同毫秒连续短请求 → slot@startedMs 身份串碰撞（ started 精度
//     毫秒级），差分可能跨两个请求——接受；
//   - 单解码槽位但存在更新的预填充/排队请求时，Lapilli 仍跟踪最新请求
//     （其 generated 在预填充期为 0），差分读到的可能是它的计数器——
//     契约裁定以「解码槽位数 == 1」为准，残余歧义接受（live.tok_s 权威）。
//
// generatedDiffLocked 推进基线对象生命周期并返回本 tick 的差分速度
// （nil = 不可差分）。调用方持 e.mu；每个 generated 存在的 tick 都调用。
// latestPrefill = 最新请求处于预填充期（live.phase=prefill）：live.generated
// 属于该请求且预填充期恒 0——即使解码槽位数 == 1，差分端点也可能读到预填充
// 请求的计数器（v1.0.6 §5 归属复核），本 tick 不差分但基线照常推进。
func (e *Engine) generatedDiffLocked(now time.Time, gen int64, latestPrefill bool) *float64 {
	id := e.freshIdentityLocked(now)
	inst := e.instanceID
	b := &e.diffBase

	// 失效条件（仅 generated 存在的 tick 评估；缺失 tick 不更新不失效）：
	// 身份未知/变化、实例未知/变化、时钟回拨、dt ≤ 0（重复时间戳）、
	// 长时间未采样（连续性不可证）。Engine.Reset / 采集器重建在 Reset()
	// 中整体清空基线。
	if b.valid {
		if id != b.requestIdentity ||
			inst != b.engineInstance ||
			now.Before(b.sampledAt) ||
			!now.After(b.sampledAt) ||
			now.Sub(b.sampledAt) > e.continuityWindowLocked() {
			b.valid = false
		}
	}

	// 差分：两个有效样本 + 归属可证 + 最新请求非预填充。b.valid 蕴含
	// id/inst 与基线一致（否则上面已失效）；gen 下降 = 计数器重置 →
	// 不差分（下面重基线）。
	var rate *float64
	if b.valid && gen >= b.generated && !latestPrefill &&
		e.freshDecodeSlotCountLocked(now) == 1 {
		if r, ok := SampleRate(float64(b.generated), float64(gen), now.Sub(b.sampledAt)); ok {
			rate = &r
		}
	}

	// 整体更新 / 整体失效：generated 存在 且 身份已知 且 实例已知 → 整体
	// 更新为 (gen, now, id, inst)；身份或实例未知 → 整体失效（旧身份不得
	// 长期保留）。同身份 gen 下降（重置/新请求复用槽位）→ 重基线但本 tick
	// 不差分（差分分支已被 gen >= b.generated 挡住）。
	if id != "" && inst != "" {
		b.valid = true
		b.generated = gen
		b.sampledAt = now
		b.requestIdentity = id
		b.engineInstance = inst
	} else {
		b.valid = false
	}
	return rate
}

// freshIdentityLocked returns the active-request identity provable at this
// moment (v1.0.5R3 §3）：最新成功 /slots 的活动集身份（slot@startedMs 规范
// 串），仅当 slotSampledAt 在新鲜窗口内；否则 "" = 未知（从未轮询 / 采样
// 过期 / 无活动槽位）。requests[] 环头回退已删除——已完成请求环的环头
// 稳定不能证明活跃请求身份稳定。
//
// 身份源锚点 = /slots 活动集（slot id + startedMs）；startedMs 同毫秒
// 连续短请求的碰撞是已接受限制（见 generatedDiffLocked 注释）。
func (e *Engine) freshIdentityLocked(now time.Time) string {
	if e.slotSampledAt.IsZero() || now.Sub(e.slotSampledAt) > e.slotsFreshWindow {
		return ""
	}
	return e.activeID
}

// freshDecodeSlotCountLocked returns the decoding-slot count from the fresh
// /slots sample; -1 = unknown (never sampled / expired). 差分归属守卫：
// 仅 == 1 时 live.generated 的归属可证（§3 多并发裁定）。
func (e *Engine) freshDecodeSlotCountLocked(now time.Time) int {
	if e.decodeSlots == nil || e.slotSampledAt.IsZero() ||
		now.Sub(e.slotSampledAt) > e.slotsFreshWindow {
		return -1
	}
	return *e.decodeSlots
}

// continuityWindowLocked is the diff continuity bound: 两个有效计数器样本
// 的真实时间差超过 max(5×engine 间隔, 15s) → 中间 tick 缺失不可证 →
// 基线失效（v1.0.5R3 §2）。调用方持 e.mu。
func (e *Engine) continuityWindowLocked() time.Duration {
	w := 5 * e.engineInterval
	if w < defaultContinuityFloor {
		w = defaultContinuityFloor
	}
	return w
}

// hasDecodeActivityLocked reports whether decode activity exists — the ring
// gap rule's authority (v1.0.3 §2/§4, v1.0.5R2 §2.3). Judgment order:
//
//  1. 安全条款：存在有效 decode 采样（>0）→ 活动判定为真。/slots 误报 0
//     不得长期压制曲线（引擎真实速度采样是更强的证据）。
//  2. /slots 解码槽位计数，仅当 slotSampledAt 在新鲜窗口内
//     （≤ max(3×slots 间隔, 4s)）；/slots 失败不更新采样时刻。
//  3. 采样过期/从未 → 回退引擎 live 自报判定：state=generating 且
//     phase≠prefill 记为活动；其余（idle/reading/loading、仅预填充）不记。
func (e *Engine) hasDecodeActivityLocked(doc metricsDoc, ls model.LiveState, decode *float64, now time.Time) bool {
	if decode != nil && *decode > 0 {
		return true
	}
	if e.decodeSlots != nil && !e.slotSampledAt.IsZero() &&
		now.Sub(e.slotSampledAt) <= e.slotsFreshWindow {
		return *e.decodeSlots > 0
	}
	if ls.State != model.PhaseDecoding {
		return false
	}
	if doc.Live != nil && doc.Live.Phase != nil && *doc.Live.Phase == "prefill" {
		return false // 仅预填充（live.phase 佐证）
	}
	return true
}

// mapLiveState maps the engine's live.state vocabulary onto the Phase enum
// (the vocabulary the mock collector exposes, so the frontend needs no
// Basalt-specific branch).
func mapLiveState(s *string) model.Phase {
	if s == nil {
		return model.PhaseUnavailable
	}
	switch *s {
	case "generating":
		return model.PhaseDecoding
	case "reading":
		return model.PhasePrefill
	case "loading":
		return model.PhaseWaiting
	case "idle", "unloaded", "asleep":
		return model.PhaseCompleted // online-but-idle (mock convention)
	default:
		return model.PhaseUnavailable
	}
}

func statusModel(st *model.EngineStatus) string {
	if st.Model != nil {
		return *st.Model
	}
	return ""
}

// ---------------------------------------------------------------------------
// /metrics JSON document (tolerant: every section optional, null = missing).
// Structure per contract §2; only fields the metrics package needs are typed.
// ---------------------------------------------------------------------------

type metricsDoc struct {
	Engine   *engineSection `json:"engine"`
	Live     *liveSection   `json:"live"`
	Requests []requestEntry `json:"requests"`
	Totals   *totalsSection `json:"totals"`
	Started  *float64       `json:"started"`
	Gaps     *gapsSection   `json:"gaps"`
	Hardware *hardwareDoc   `json:"hardware"`
	// Best / history / experts* / conversation are intentionally not typed:
	// history.tok_s[] is a backup raw-sample source but carries no per-point
	// timestamps (ring points need real timestamps — rule G), best is
	// display-only, and gaps/experts degradation is handled by null
	// semantics in counter.go / slots.go (§3-17).
}

type engineSection struct {
	Model       *string `json:"model"`
	Version     *string `json:"version"`
	Lapilli     *string `json:"lapilli"`
	Commit      *string `json:"commit"`
	Quant       *string `json:"quant"`
	KV          *string `json:"kv"`
	MaxContext  *int64  `json:"max_context"`
	BatchSlots  *int    `json:"batch_slots"`
	Preemptions *int64  `json:"preemptions"`
	Running     *int    `json:"running"`
}

type liveSection struct {
	State        *string  `json:"state"`
	PromptTokens *int64   `json:"prompt_tokens"`
	Generated    *int64   `json:"generated"`
	ElapsedS     *float64 `json:"elapsed_s"`
	TokS         *float64 `json:"tok_s"`
	PrefillTokS  *float64 `json:"prefill_tok_s_mean"`
	Queued       *int     `json:"queued"`
	// Phase is live.phase ("prefill"/"decode"/…) — the metrics package reads
	// it ONLY as the /slots-unknown fallback of the ring gap rule (v1.0.3
	// §4). The display layer parses the same field in mapping.go (liveHints);
	// the two readers serve different packages and stay independent.
	Phase *string `json:"phase"`
}

type totalsSection struct {
	Since    *float64 `json:"since"`
	Requests *float64 `json:"requests"`
	Prompt   *float64 `json:"prompt"`
	Reused   *float64 `json:"reused"`
	Written  *float64 `json:"written"`
	PromptMS *float64 `json:"prompt_ms"`
	DecodeMS *float64 `json:"decode_ms"`
}

type gapsSection struct {
	// engine_start is float-tolerant: Basalt v0.10.0 sends epoch seconds with
	// a fractional part (observed live 2026-12-28); float64 accepts integers
	// too. Truncated to int64 at the use site (equality-anchored, safe).
	EngineStart *float64 `json:"engine_start"`
}

type hardwareDoc struct {
	GPUs     []hardwareGPU `json:"gpus"`
	CPU      *float64      `json:"cpu"`       // percent, as reported
	RAMUsed  *float64      `json:"ram_used"`  // bytes
	RAMTotal *float64      `json:"ram_total"` // bytes
}

type hardwareGPU struct {
	Index   *int     `json:"index"`
	Util    *float64 `json:"util"`     // as reported by the engine (passed through unchanged)
	MemUsed *float64 `json:"mem_used"` // bytes
	TempC   *float64 `json:"temp"`
	PowerW  *float64 `json:"power"`
}
