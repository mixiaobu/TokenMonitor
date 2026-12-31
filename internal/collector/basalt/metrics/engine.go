// Package metrics is the pure-computation core of the Basalt collector
// (docs/PHASE2-CONTRACT.md §4, Agent D ownership).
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
	// are owned by the collector (Agent C); the engine never fabricates them.
	metricsSeen bool

	status model.EngineStatus // last engine status view
	live   model.LiveState    // last live state view
	// lastGenerated tracks live.generated for the reset-guarded fallback
	// rate (only used when live.tok_s is missing while generating).
	lastGenerated int64
	// lastSampleMS is the unix ms of the last OnMetrics; 0 = never sampled.
	lastSampleMS int64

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

	// accounting latches (Phase 3): set by OnMetrics, consumed (return-and-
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
	return &Engine{live: model.LiveState{State: model.PhaseUnavailable}}
}

// ---------------------------------------------------------------------------
// Frozen C↔D seam (contract §4): the collector's metricsEngine interface.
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
	e.mu.Unlock()
	return active, nil
}

// Status returns the latest engine status view. Online is false until the
// first successful /metrics poll; OfflineSince / LastError are owned by the
// collector (Agent C) and are passed through untouched.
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
//     rule G: idle = 0 tok/s); nil when nothing was ever sampled.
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
	e.lastGenerated = 0
	e.lastSampleMS = 0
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
// engine (nil = the field was never reported — null semantics). Phase 3.5
// channel A (basalt/channela.go) feeds these into storage.ApplyChannelADelta,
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
	// 完成时采样回退（decode 与 prefill 共用前提）：仅当引擎**正在生成**时，
	// 最新已完成请求的自身速率才是合理的补样——空闲时补样会让吞吐环每 tick
	// 写入同一个过期速率（图表平线），故空闲走 case 4（idle → 0）。
	generating := doc.Live != nil &&
		(ls.State == model.PhaseDecoding || ls.State == model.PhasePrefill)

	// Input-speed fallback (§3-9): when live.prefill_tok_s_mean is absent,
	// the newest COMPLETED request's input speed (prompt − reused) /
	// (prompt_ms/1000) is the documented completion-time sample. Absent
	// everywhere → stays nil (never 0).
	if prefill == nil && generating && len(doc.Requests) > 0 {
		r := &doc.Requests[0]
		if r.PromptTokens != nil && r.Reused != nil && r.PromptMS != nil {
			if rate, ok := PrefillRate(*r.PromptTokens, *r.Reused, *r.PromptMS); ok {
				v := rate
				prefill = &v
			}
		}
	}
	ls.PrefillTokS = prefill
	e.live = ls

	// Decode rate raw sample, in priority order (v1.0.3 §3 口径统一：live
	// decode = 最新原始采样——引擎 2s 窗口聚合，引擎侧已平滑，不再叠加
	// 展示层 Smoothed 覆盖):
	//  1. live.tok_s — the engine's own 2s-window aggregate (§3-15). This is
	//     THE source. Totals diffs are FORBIDDEN for real-time speed: totals
	//     only step at request completion (§2 计数器更新时机), which would
	//     draw false peaks / plateaus (rule A).
	//  2. fallback: reset-guarded diff of live.generated across ticks when
	//     tok_s is missing while the engine is generating. live.generated is
	//     a per-request counter that zeroes at each request start (§3-10),
	//     so any decrease is a reset → skip that tick, never negative.
	//  3. fallback: the most recent COMPLETED request's decode_tok_s — a
	//     completion-time raw sample (contract §4 原始采样), never a
	//     real-time fabrication.
	var decode *float64
	switch {
	case doc.Live != nil && doc.Live.TokS != nil:
		v := *doc.Live.TokS
		decode = &v
	case doc.Live != nil && doc.Live.Generated != nil && e.lastSampleMS > 0 && *doc.Live.Generated > 0:
		dt := now.Sub(time.UnixMilli(e.lastSampleMS))
		if rate, ok := SampleRate(float64(e.lastGenerated), float64(*doc.Live.Generated), dt); ok {
			decode = &rate
		}
	}
	// Completion-time sample (case 3): the newest completed request's own
	// decode_tok_s. Applies only while generating (see generating 注释)——
	// 空闲时不补样。
	if decode == nil && generating && len(doc.Requests) > 0 && doc.Requests[0].DecodeTokS != nil {
		v := *doc.Requests[0].DecodeTokS
		decode = &v
	}
	if doc.Live != nil && doc.Live.Generated != nil {
		e.lastGenerated = *doc.Live.Generated
	}
	// v1.0.3 §2 环点 gap 规则（用户实机反馈：空闲时线断掉，不画 0）：
	// 有活动解码槽位 → 环点 decode = 最新真实采样；无解码槽位（空闲或仅
	// 预填充）→ 环点 decode = nil（gap，图表断线）；prefill 有值照填。
	// 旧 case4「在线空闲→0」只作用于 live 状态（KPI），不再写入环。
	ringDecode := decode
	if !e.hasDecodeActivityLocked(doc, ls) {
		ringDecode = nil
	}
	// live/KPI 口径（§5 状态语义）：在线确认空闲 → 0（rule G，标签 空闲）；
	// 数据缺失（无 live 段）→ nil（绝不伪装空闲）。unavailable ≠ 空闲。
	liveDecode := decode
	if liveDecode == nil && doc.Live != nil && e.metricsSeen {
		liveDecode = model.F64(0)
	}
	e.live.DecodeTokS = liveDecode

	e.tp.append(now, ringDecode, prefill)
	e.lastSampleMS = now.UnixMilli()
}

// hasDecodeActivityLocked reports whether any decode slot is active — the
// ring gap rule's authority (v1.0.3 §2/§4). Priority: the /slots decode-slot
// count (counted from the slot/request list, §4); when /slots has never been
// polled successfully the engine's own live section decides — state decoding
// (live.state="generating") with a non-prefill phase counts as decode
// activity, everything else (idle/reading/loading, or prefill-only) does not.
func (e *Engine) hasDecodeActivityLocked(doc metricsDoc, ls model.LiveState) bool {
	if e.decodeSlots != nil {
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
