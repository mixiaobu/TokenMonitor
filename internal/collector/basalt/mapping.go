// mapping.go — raw engine JSON → model.* mapping layer (contract §3/§4).
//
// Ownership split: the metrics package's Engine maps /metrics
// engine/live/totals/requests sections into EngineStatus/LiveState/
// RequestLogRows via the frozen OnMetrics/OnSlots seam; THIS file maps what
// the collector layer itself serves:
//
//   - /metrics hardware + hardware_static → model.SystemStatus (no NVML);
//   - /metrics requests[] (completed ring, newest 12) → display RequestInfo;
//   - /metrics live.kv → EngineStatus.KV + live.phase → prefill decode
//     suppression (§3.10): the frozen seam exposes neither, and the display
//     layer owns "never fabricate a speed that has not started";
//   - /metrics engine.running / engine.batch_slots / live.queued →
//     EngineStatus.Concurrency: the frozen seam does not expose it, and the
//     display layer owns "engine.running absent → 不支持, never fabricate";
//   - /props → version (priority: props basalt.version → engine.version) +
//     total_slots (BatchSlots fallback);
//   - /v1/models → model id fallback chain.
//
// /v1/status is intentionally NOT mapped: D derives UptimeS from
// engine.started (metrics/engine.go), and cache_max_tokens/model anchors have
// higher-priority engine-reported sources (polling.go file header).
//
// §3 口径 encoded here (all confirmed):
//   - prompt_tokens 含 reused;预填充 = prompt − reused(派生,不作真理);
//   - 输入速度 = (prompt − reused) / (prompt_ms/1000),prompt_ms 单位毫秒、
//     只计新读(缓存前缀不计入);
//   - 缺失/null → null,绝不虚构;
//   - gaps/experts_map 为 null → "不支持"而非 0(判定见 consoleStatsEnabled;
//     当前冻结的 model.* 无对应字段,判定结果供能力降级文案使用)。
package basalt

import (
	"encoding/json"
	"fmt"
	"math"
	"time"

	"tokenmonitor/internal/model"
)

// recentDoneWindow mirrors the demo collector: completed requests stay in
// the request list for 60s after finishing (mock.go recentDoneWindow).
const recentDoneWindow = 60 * time.Second

// mib is the byte→MB conversion factor. The display convention (shared with
// the demo collector: 32GB V100 → 32768 "MB") is MiB; contract §9 confirms
// hardware mem/ram fields arrive as 字节 (bytes).
const mib = 1024.0 * 1024.0

// round1 rounds to one decimal place (display convention, same as mock f1).
func round1(f float64) float64 { return math.Round(f*10) / 10 }

// f1 rounds and boxes a float (nullable-preserving).
func f1(f float64) *float64 { v := round1(f); return &v }

// bytesToMB converts engine byte counts to display MB (MiB); nil stays nil.
func bytesToMB(b *float64) *float64 {
	if b == nil {
		return nil
	}
	return f1(*b / mib)
}

// ---------------------------------------------------------------------------
// /metrics display sections (hardware / hardware_static / requests ring)
// ---------------------------------------------------------------------------

// metricsDisplayDoc is the subset of GET /metrics this layer maps itself.
// The engine/live/totals sections belong to the metrics Engine (OnMetrics);
// this struct intentionally does not declare them.
type metricsDisplayDoc struct {
	Hardware       *hardwareSection       `json:"hardware"`
	HardwareStatic *hardwareStaticSection `json:"hardware_static"`
	Requests       []metricsRequest       `json:"requests"`
}

type hardwareSection struct {
	GPUs     []hardwareGPU `json:"gpus"`
	CPU      *float64      `json:"cpu"`       // percent (0-100)
	RamUsed  *float64      `json:"ram_used"`  // bytes
	RamTotal *float64      `json:"ram_total"` // bytes
}

type hardwareGPU struct {
	Index    int      `json:"index"`
	Util     *float64 `json:"util"`      // percent (telemetry convention)
	MemUsed  *float64 `json:"mem_used"`  // bytes (contract §9)
	MemTotal *float64 `json:"mem_total"` // bytes (contract §9)
	Temp     *float64 `json:"temp"`      // °C
	Power    *float64 `json:"power"`     // W
	SMClock  *float64 `json:"sm_clock"`  // MHz
	MemClock *float64 `json:"mem_clock"` // MHz
	// pcie_rx_mb/pcie_tx_mb/throttle/h2d_gbps etc. have no model.GPUStatus
	// counterpart — dropped, never fabricated.
}

type hardwareStaticSection struct {
	GPUs    []hardwareStaticGPU `json:"gpus"`
	CPUName *string             `json:"cpu_name"`
	Cores   *int                `json:"cores"`
	Threads *int                `json:"threads"`
}

type hardwareStaticGPU struct {
	Index int     `json:"index"`
	Name  *string `json:"name"`
	Bus   *string `json:"bus"`
}

// mapSystemStatus maps /metrics hardware + hardware_static to
// model.SystemStatus (contract §4: SystemStatus ← hardware+hardware_static,
// 无需 NVML). A missing/broken hardware section is an error: callers keep
// the last good snapshot (断线保留,不清零).
func mapSystemStatus(body []byte, now time.Time) (*model.SystemStatus, error) {
	var doc metricsDisplayDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("metrics 显示段解析失败: %w", err)
	}
	if doc.Hardware == nil {
		return nil, fmt.Errorf("metrics 缺少 hardware 节")
	}
	hw := doc.Hardware

	// Static names keyed by GPU index (may be absent → Name stays null).
	names := make(map[int]*string, len(hw.GPUs))
	cores, threads, cpuName := (*int)(nil), (*int)(nil), (*string)(nil)
	if doc.HardwareStatic != nil {
		for _, g := range doc.HardwareStatic.GPUs {
			if g.Name != nil {
				names[g.Index] = g.Name
			}
		}
		cores = doc.HardwareStatic.Cores
		threads = doc.HardwareStatic.Threads
		cpuName = doc.HardwareStatic.CPUName
	}

	gpus := make([]model.GPUStatus, 0, len(hw.GPUs))
	for _, g := range hw.GPUs {
		gpus = append(gpus, model.GPUStatus{
			Index:        g.Index,
			Name:         names[g.Index],
			Util:         g.Util, // passthrough: engine telemetry reports percent
			MemUsedMB:    bytesToMB(g.MemUsed),
			MemTotalMB:   bytesToMB(g.MemTotal),
			TempC:        g.Temp,
			CoreClockMHZ: g.SMClock,
			MemClockMHZ:  g.MemClock,
			FanPercent:   nil, // engine does not report fan speed
			PowerW:       g.Power,
		})
	}

	cpu := model.CPUStatus{Name: cpuName, Cores: cores, Threads: threads, Percent: hw.CPU}

	mem := model.MemStatus{}
	if hw.RamTotal != nil && *hw.RamTotal > 0 {
		mem.TotalMB = f1(*hw.RamTotal / mib)
		if hw.RamUsed != nil {
			used := *hw.RamUsed
			mem.UsedMB = f1(used / mib)
			if avail := *hw.RamTotal - used; avail >= 0 {
				mem.AvailableMB = f1(avail / mib)
			}
			mem.Percent = f1(used / *hw.RamTotal * 100)
		}
	}

	return &model.SystemStatus{
		GPUs:        gpus,
		CPU:         cpu,
		Mem:         mem,
		CollectedAt: now.UnixMilli(),
	}, nil
}

// ---------------------------------------------------------------------------
// /metrics requests[] → display RequestInfo (completed ring)
// ---------------------------------------------------------------------------

// metricsRequest is one entry of the /metrics requests ring (contract §2:
// 环形缓冲,固定最近 12 条已完成请求,新→旧;无任何对话内容字段).
type metricsRequest struct {
	ID             string   `json:"id"` // "r_NNNN" monotonic per engine instance
	Path           string   `json:"path"`
	Slot           *int     `json:"slot"` // 0..2
	Time           float64  `json:"time"` // start, epoch seconds (fractional)
	DurationS      *float64 `json:"duration_s"`
	Finish         *string  `json:"finish"`        // e.g. "stop"
	PromptTokens   int64    `json:"prompt_tokens"` // 逻辑输入,包含 reused(§3.3)
	Reused         int64    `json:"reused"`        // 前缀缓存命中,⊆ prompt_tokens
	OutputTokens   int64    `json:"output_tokens"`
	PromptMs       *float64 `json:"prompt_ms"` // 毫秒;只计本次新读 prompt(§3.9)
	DecodeTokS     *float64 `json:"decode_tok_s"`
	DraftsOffered  *int64   `json:"drafts_offered"`
	DraftsAccepted *int64   `json:"drafts_accepted"`
	TtftS          *float64 `json:"ttft_s"`
	// hit_rate/pcie_share/ssd_share: engine reports null; no model fields.
}

// mapCompletedRequests maps the requests ring to display RequestInfo for
// entries finished within recentDoneWindow (mock convention). Nulls stay
// null. modelName is the engine's current model (requests[] carries none).
// instancePrefix is the "<since>-<commit>:" display anchor (contract §4:
// ID=<instance>:r_NNNN) — empty before the first totals.since anchor; DB rows
// keep the metrics package's wider "<since>-<commit>-<started>" row ids
// (polling.go comment).
func mapCompletedRequests(body []byte, modelName string, instancePrefix string, now time.Time) []model.RequestInfo {
	var doc metricsDisplayDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil
	}
	cutoff := float64(now.Add(-recentDoneWindow).Unix())
	out := make([]model.RequestInfo, 0, len(doc.Requests))
	for _, r := range doc.Requests {
		startedMS := int64(r.Time * 1000)
		// Finish anchor: start + duration when reported; otherwise the
		// start time (a completed ring entry always has one — but never
		// fabricate a duration).
		finishAnchor := r.Time
		if r.DurationS != nil {
			finishAnchor = r.Time + *r.DurationS
		}
		if finishAnchor < cutoff {
			continue // outside the 60s display window
		}
		info := model.RequestInfo{
			ID:            instancePrefix + r.ID,
			Phase:         model.PhaseCompleted,
			Model:         modelName,
			InputTokens:   r.PromptTokens, // 含 reused(§3 已确认口径)
			CachedTokens:  r.Reused,
			OutputTokens:  r.OutputTokens,
			DecodeTokS:    r.DecodeTokS, // null → nil(绝不虚构)
			StartedAt:     startedMS,
			FinishReason:  r.Finish,
			SlotID:        r.Slot,
			PrefillMs:     r.PromptMs, // 单位毫秒(§3.9 已确认)
			QueueMs:       nil,        // requests[] 不上报排队时间 → null
			DraftOffered:  r.DraftsOffered,
			DraftAccepted: r.DraftsAccepted,
		}
		if r.TtftS != nil {
			info.FirstTokenMs = f1(*r.TtftS * 1000) // ttft_s×1000 → ms
		}
		if r.DurationS != nil {
			info.ElapsedMs = int64(*r.DurationS * 1000)
			info.FinishedAt = model.I64(startedMS + info.ElapsedMs)
		} else {
			info.ElapsedMs = 0
			info.FinishedAt = nil
		}
		out = append(out, info)
	}
	return out
}

// ---------------------------------------------------------------------------
// /props, /v1/models, /v1/status (connection-time enrichment)
// ---------------------------------------------------------------------------

// propsRespDoc is the subset of GET /props this layer reads.
type propsRespDoc struct {
	TotalSlots *int `json:"total_slots"`
	Basalt     *struct {
		Version      *string  `json:"version"`
		Capabilities []string `json:"capabilities"`
	} `json:"basalt"`
	// build_info shape varies (§9.7: an object carrying the BUILD.json fields,
	// or a plain string in some builds) — RawMessage tolerates both; only the
	// object form feeds the version fallback (buildInfoVersion), a string is
	// ignored rather than failing the whole parse.
	BuildInfo json.RawMessage `json:"build_info"`
}

// parseProps extracts the version anchor (priority: props basalt.version →
// engine.version, contract §9.7) and the authoritative slot count.
func parseProps(body []byte) (version *string, totalSlots *int, err error) {
	var doc propsRespDoc
	if err = json.Unmarshal(body, &doc); err != nil {
		return nil, nil, fmt.Errorf("props 解析失败: %w", err)
	}
	if doc.Basalt != nil && doc.Basalt.Version != nil && *doc.Basalt.Version != "" {
		version = doc.Basalt.Version
	} else if v := buildInfoVersion(doc.BuildInfo); v != "" {
		version = &v // BUILD.json fallback shape (contract §9 engine.info.version)
	}
	return version, doc.TotalSlots, nil
}

// buildInfoVersion extracts the version fallback from build_info — the object
// form only ({"version": "..."}). A string/absent/other build_info yields ""
// (tolerated shape, never fabricate a version from an unstructured string).
func buildInfoVersion(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return ""
	}
	if v, ok := obj["version"].(string); ok && v != "" {
		return v
	}
	return ""
}

// modelsRespDoc is the OpenAI-shaped GET /v1/models response.
type modelsRespDoc struct {
	Data []struct {
		ID string `json:"id"`
	} `json:"data"`
}

// parseModelIDs returns the model ids in served order (first = current).
func parseModelIDs(body []byte) ([]string, error) {
	var doc modelsRespDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("v1/models 解析失败: %w", err)
	}
	ids := make([]string, 0, len(doc.Data))
	for _, d := range doc.Data {
		if d.ID != "" {
			ids = append(ids, d.ID)
		}
	}
	return ids, nil
}

// ---------------------------------------------------------------------------
// EngineStatus enrichment (applied on top of the metrics Engine.Status())
// ---------------------------------------------------------------------------

// liveHints carries the live-section facts the display layer needs that D's
// frozen seam does not expose:
//
//   - phase: live.phase ("prefill"/"decode"/…). §3.10 — during prefill no
//     decode has started, so a decode speed (even a rule-G idle 0) would be
//     fabricated; liveStateLocked suppresses it. D maps live.state, which for
//     an engine reporting state="generating" + phase="prefill" is not enough
//     to tell prefill from decode.
//   - kv: live.kv.used_tokens / live.kv.capacity_tokens → EngineStatus.KV.
//     D does not map live.kv at all; capacity_tokens is null in the wild (§2)
//     → enrichEngineStatus falls back to engine.max_context (an engine-
//     reported anchor, never a fabricated one).
//   - running/batchSlots/queued: engine.running (load anchor, §2/§9
//     concurrency.running=active−preempted), engine.batch_slots (slot
//     capacity) and live.queued → EngineStatus.Concurrency. The frozen seam
//     exposes none of them; running absent → Concurrency stays nil (不支持).
//
// Hints are refreshed from every successful /metrics body and RETAINED while
// offline (断线保留最后快照,不清零).
type liveHints struct {
	phase  string // "" when the section/field is absent
	kvUsed *int64 // nil = missing/null → KV stays unsupported (§3.14)
	kvCap  *int64 // nil = null in the wild → max_context fallback
	// Concurrency anchors (the frozen seam exposes neither; see struct doc):
	running    *int64 // engine.running — nil → Concurrency stays nil (never fabricate)
	batchSlots *int64 // engine.batch_slots — Concurrency.Slots preference
	queued     *int64 // live.queued — Concurrency.Queued (same source as LiveState.Queued)
}

// liveHintsDoc is the subset of GET /metrics liveHints needs.
type liveHintsDoc struct {
	Engine *struct {
		Running    *int64 `json:"running"`     // 并发锚:活跃请求数(§2 engine 节实测键)
		BatchSlots *int64 `json:"batch_slots"` // 槽容量(§2 实测 =3)
	} `json:"engine"`
	Live *struct {
		Phase  *string `json:"phase"`
		Queued *int64  `json:"queued"` // 排队请求数(§2 live 节实测键)
		KV     *struct {
			UsedTokens     *int64 `json:"used_tokens"`
			CapacityTokens *int64 `json:"capacity_tokens"`
		} `json:"kv"`
	} `json:"live"`
}

// mapLiveHints extracts the display-layer live hints from one /metrics body.
// An unparseable body yields zero hints (the caller only reaches this on a
// body D accepted, so a parse failure here means structural drift — zero
// hints degrade KV/phase to "unsupported", never fabricate).
func mapLiveHints(body []byte) liveHints {
	var doc liveHintsDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return liveHints{}
	}
	h := liveHints{}
	if doc.Engine != nil {
		h.running = doc.Engine.Running
		h.batchSlots = doc.Engine.BatchSlots
	}
	if doc.Live == nil {
		return h
	}
	if doc.Live.Phase != nil {
		h.phase = *doc.Live.Phase
	}
	h.queued = doc.Live.Queued
	if kv := doc.Live.KV; kv != nil {
		h.kvUsed = kv.UsedTokens
		h.kvCap = kv.CapacityTokens
	}
	return h
}

// enrichment holds connection-time facts cached from the refresh pass.
type enrichment struct {
	modelIDs     []string // /v1/models served order
	propsVersion *string  // /props basalt.version (priority anchor)
	totalSlots   *int     // /props total_slots
}

// enrichEngineStatus applies the collector-layer rules on top of the engine
// state D parsed from the last /metrics body:
//
//  1. connection state (Online/LastError/OfflineSince) — owned by reconnect.go;
//  2. version priority: /props basalt.version → engine.version (kept as-is;
//     engine.lapilli is exposed separately by D as LapilliVersion);
//  3. model fallback: engine.model → /v1/models first id;
//  4. uptime: when D could not compute it, derive from the started anchor;
//  5. KV: live.kv.used_tokens → KV.Used (D does not map live.kv); capacity
//     null in the wild (§2) → engine.max_context fallback, otherwise nil
//     ("不支持", §3.14 — a fabricated 0 is never acceptable). used_tokens
//     missing/null keeps KV nil entirely (KVStatus.Used is non-nullable).
//  6. Concurrency: engine.running is the load anchor (§2 engine 节实测键;
//     §9 concurrency.running=active−preempted). engine.running missing →
//     Concurrency stays nil ("不支持", never fabricate). Slots ← the resolved
//     BatchSlots chain (engine.batch_slots → /props total_slots, rule below);
//     Queued ← live.queued (same source as LiveState.Queued).
//
// Never clears retained values while offline (断线保留最后快照).
func enrichEngineStatus(st model.EngineStatus, en enrichment, hints liveHints, online bool,
	lastError *string, offlineSinceMS int64, now time.Time) model.EngineStatus {
	kvUsed, kvCap := hints.kvUsed, hints.kvCap
	// 1. connection state is authoritative from the state machine.
	st.Online = online
	st.LastError = lastError
	if offlineSinceMS > 0 {
		st.OfflineSince = model.I64(offlineSinceMS)
	} else {
		st.OfflineSince = nil
	}

	// 2. version priority (contract §9.7).
	if en.propsVersion != nil {
		st.Version = en.propsVersion
	}

	// 3. model fallback chain.
	if st.Model == nil || *st.Model == "" {
		if len(en.modelIDs) > 0 {
			st.Model = model.S(en.modelIDs[0])
		}
	}

	// 4. uptime from the started anchor (unix ms) when not otherwise known.
	if st.UptimeS == nil && st.StartedAt != nil && online {
		if up := float64(now.UnixMilli()-*st.StartedAt) / 1000.0; up >= 0 {
			st.UptimeS = f1(up)
		}
	}

	// 5. KV: live.kv (mapping layer — the frozen seam does not expose it) +
	//    capacity
	//    fallback chain.
	if st.KV == nil && kvUsed != nil {
		st.KV = &model.KVStatus{Used: *kvUsed, Capacity: kvCap}
	}
	if st.KV != nil && st.KV.Capacity == nil {
		if st.MaxContext != nil {
			st.KV.Capacity = st.MaxContext
		}
	}

	// BatchSlots: /props total_slots is the authoritative slot count when
	// engine.batch_slots is absent (never hardcoded — engine-reported only).
	if st.BatchSlots == nil && en.totalSlots != nil {
		st.BatchSlots = en.totalSlots
	}

	// 6. Concurrency (mapping layer — the frozen seam does not expose it).
	//    Applied
	//    AFTER the BatchSlots chain so Slots can reuse the resolved value.
	if st.Concurrency == nil && hints.running != nil {
		conc := model.Concurrency{Running: int(*hints.running)}
		if st.BatchSlots != nil {
			conc.Slots = *st.BatchSlots
		}
		if hints.queued != nil {
			conc.Queued = int(*hints.queued)
		}
		st.Concurrency = &conc
	}

	return st
}
