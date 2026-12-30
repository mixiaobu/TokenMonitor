// Fixtures for the Basalt collector-level test suite (Agent F, contract §7).
//
// Every value here is synthetic and de-identified per the contract red lines:
// model "test-model", GPU "TestGPU", fictional counts/epochs/versions. No
// real business data, prompts, thinking content or API keys appear anywhere.
//
// The JSON shapes mirror the MEASURED structure of contract §2 (Agent B
// 2026-12-28 field report + Agent A source analysis):
//
//   - /metrics: 23-ish top-level keys; engine(55 keys, subset here), live(13),
//     requests[] (ring, fixed last 12 completed, new→old), totals(12),
//     history(60 points), hardware, hardware_static, best, gaps, ...
//   - /slots: flat array, 3 slots × 22 fields; idle slots retain stale
//     ctx/draft numbers from the previous request (§2 warning).
//   - /v1/models: OpenAI list format.
//   - /props: build_info + basalt{version,capabilities} (§9.7).
//   - /health: {status:"ok",...} (§9.1).
//   - /v1/status: uptime_s/concurrency/activity/last_timings (§2).
//
// /status is NEVER served by the fake engine (it carries live thinking text and
// the collector must not request it — asserted via the request log). /api/monitor
// IS served (Phase 3.5 channel B detail source) but only when a test seeds it via
// SetMonitorRecords; unseeded it 404s so the collector falls back to requests[].

package basalt

import (
	"time"
)

// Fictional constants shared by the fixtures.
const (
	fixtureModel    = "test-model"
	fixtureGPUName  = "TestGPU"
	fixtureCommit   = "0000000000" // fictional source identity
	fixtureLapilli  = "0.0.0-fixture"
	fixtureVersion  = "0.0.0-fixture"
	fixtureDriver   = "570.00"
	fixtureCUDA     = "12.0"
	fixtureAPIPath  = "/v1/chat/completions"
	fixtureTestKey  = "test-fi…-key" // fictional; never a real credential
	fixtureWrongKey = "***"
)

// fixtureEpoch is the fictional engine start anchor (totals.since == started ==
// /v1/status.started, contract §2 "引擎重启/实例检测"). Chosen as a fixed
// round unix second so instance ids are readable in test output.
var fixtureEpoch int64 = 1790000000

// ---------------------------------------------------------------------------
// /metrics sections
// ---------------------------------------------------------------------------

// metricsEngine returns the engine section (subset of the measured 55 keys —
// the ones the collector contract §4 consumes plus a few extras to exercise
// field-type degradation).
func metricsEngine(running int) map[string]any {
	return map[string]any{
		"model":                  fixtureModel,
		"version":                fixtureVersion,
		"lapilli":                fixtureLapilli,
		"commit":                 fixtureCommit,
		"quant":                  "TestQuant",
		"kv":                     "int8",
		"max_context":            262144,
		"batch_slots":            3,
		"spec":                   8,
		"mtp_max":                8,
		"kv_resident":            32768,
		"conversation_cache_mib": 1024,
		"running":                running,
		"preempted":              0,
		"preemptions":            0,
		"started":                fixtureEpoch,
		"gpu_indices":            []int{0},
		"vram_free_mib":          16384,
		"expert_total":           128,
		"info":                   map[string]any{"version": fixtureVersion},
		"spill":                  map[string]any{"experts": 0, "total": 0, "bytes": 0},
	}
}

// metricsLive returns the live section (13 measured keys). state ∈
// loading|reading|generating|unloaded|asleep|idle (§9.2). When idle, the
// per-request fields are null (§3.10: busy=False → all None).
func metricsLive(state string, opts ...func(*map[string]any)) map[string]any {
	live := map[string]any{
		"state":              state,
		"prompt_tokens":      nil,
		"generated":          nil,
		"elapsed_s":          nil,
		"tok_s":              nil,
		"phase":              nil,
		"prefill_tok_s_mean": nil,
		"queued":             0,
		"slots":              map[string]any{"total": 3, "active": 0, "queue_depth": 0},
		"queue":              []any{},
		"kv":                 map[string]any{"used_tokens": 4096, "capacity_tokens": nil}, // capacity null in the wild (§2) → collector must fall back to engine.max_context
		"preempted":          0,
	}
	for _, o := range opts {
		o(&live)
	}
	return live
}

// liveBusy fills the per-request live fields for a generating request
// (§3.10: single latest-request counts, reset per request).
func liveBusy(promptTokens, generated int64, elapsedS, tokS float64, phase string, prefillTokSMean any) func(*map[string]any) {
	return func(live *map[string]any) {
		(*live)["prompt_tokens"] = promptTokens
		(*live)["generated"] = generated
		(*live)["elapsed_s"] = elapsedS
		(*live)["tok_s"] = tokS
		(*live)["phase"] = phase
		(*live)["prefill_tok_s_mean"] = prefillTokSMean
		(*live)["slots"] = map[string]any{"total": 3, "active": 1, "queue_depth": 0}
	}
}

// metricsTotals returns the totals section (12 measured keys). since is the
// engine instance anchor; requests/prompt/reused/written only step on request
// completion (§2 "计数器更新时机").
func metricsTotals(since int64, requests, prompt, reused, written int64) map[string]any {
	return map[string]any{
		"since":       since,
		"requests":    requests,
		"prompt":      prompt,
		"reused":      reused,
		"written":     written,
		"prompt_ms":   0,
		"decode_ms":   0,
		"cost_input":  0,
		"cost_output": 0,
	}
}

// metricsRequestEntry builds one requests[] entry (measured field set, §2).
// time is the request START epoch (seconds, fractional).
func metricsRequestEntry(id string, slot int, startTime float64, durationS float64, finish string,
	promptTokens, reused, outputTokens int64, promptMs, decodeTokS, ttftS float64) map[string]any {
	return map[string]any{
		"id":              id,
		"path":            fixtureAPIPath,
		"slot":            slot,
		"time":            startTime,
		"duration_s":      durationS,
		"finish":          finish,
		"prompt_tokens":   promptTokens,
		"reused":          reused,
		"output_tokens":   outputTokens,
		"prompt_ms":       promptMs,
		"decode_tok_s":    decodeTokS,
		"hit_rate":        nil, // null in the wild
		"pcie_share":      nil,
		"ssd_share":       nil,
		"drafts_offered":  0,
		"drafts_accepted": 0,
		"ttft_s":          ttftS,
		"draft_len":       0,
	}
}

// metricsHardware returns the hardware section (bytes for mem_total/ram per §2;
// GPU name is the fictional TestGPU).
func metricsHardware(gpuUtil float64) map[string]any {
	return map[string]any{
		"gpus": []any{
			map[string]any{
				"index": 0, "util": gpuUtil, "mem_used": 8 * 1024 * 1024 * 1024,
				"mem_total": 32 * 1024 * 1024 * 1024, "temp": 61.0, "power": 140.0,
				"power_limit": 250.0, "pcie_gen": 4, "pcie_width": 16,
				"pcie_rx_mb": 0.0, "pcie_tx_mb": 0.0, "sm_clock": 1300.0, "mem_clock": 877.0,
				"throttle": false, "mem_used_peak": 9 * 1024 * 1024 * 1024,
				"expert_slots": 0, "h2d_gbps": nil,
				"vram_parts": map[string]any{"experts": 4 * 1024 * 1024 * 1024, "kv": 2 * 1024 * 1024 * 1024, "other": 2 * 1024 * 1024 * 1024},
			},
		},
		"cpu":           7.0,
		"ram_used":      64 * 1024 * 1024 * 1024,
		"ram_total":     256 * 1024 * 1024 * 1024,
		"disk_read_mb":  0.0,
		"disk_write_mb": 0.0,
		"disk_hist":     make([]float64, 60),
		"cpu_ccd":       []float64{3.0},
	}
}

func metricsHardwareStatic() map[string]any {
	return map[string]any{
		"gpus": []any{
			map[string]any{"index": 0, "name": fixtureGPUName, "bus": "0000:00:00.0"},
		},
		"cpu_name": "TestCPU", "cores": 16, "threads": 32,
		"driver": fixtureDriver, "cuda": fixtureCUDA,
	}
}

// metricsHistory returns the 60-point rolling history section (§2).
func metricsHistory(tokS float64) map[string]any {
	toks := make([]float64, 60)
	for i := range toks {
		toks[i] = tokS
	}
	return map[string]any{
		"tok_s":              toks,
		"prefill_tok_s_mean": make([]float64, 60),
		"slot_tok_s":         [][]float64{make([]float64, 60), make([]float64, 60), make([]float64, 60)},
		"gpus":               []any{map[string]any{"util": make([]float64, 60), "power": make([]float64, 60), "temp": make([]float64, 60), "mem_used": make([]float64, 60), "pcie_rx_mb": make([]float64, 60), "pcie_tx_mb": make([]float64, 60)}},
		"cpu":                make([]float64, 60),
		"disk_read_mb":       make([]float64, 60),
		"disk_write_mb":      make([]float64, 60),
	}
}

// metricsDoc assembles a full /metrics document (top-level keys per §9.2 list;
// HTTP /metrics does NOT include the slots key).
func metricsDoc(engine map[string]any, live map[string]any, requests []any, totals map[string]any, hwUtil float64) map[string]any {
	return map[string]any{
		"engine":          engine,
		"live":            live,
		"requests":        requests,
		"best":            map[string]any{"decode": nil, "prefill": nil},
		"gaps":            nil, // null until the first XGAP line (§3.17: null = unsupported, never 0)
		"started":         fixtureEpoch,
		"totals":          totals,
		"conversation":    map[string]any{"parked": 0, "bytes": 0, "evictions": 0, "restored": 0},
		"experts_map":     nil,
		"experts_live":    nil,
		"experts":         map[string]any{},
		"hardware":        metricsHardware(hwUtil),
		"hardware_static": metricsHardwareStatic(),
		"history":         metricsHistory(0),
		"models":          modelsDoc(),
		"swap":            map[string]any{},
		"startup":         map[string]any{"state": "ready"},
		"extra_fields":    map[string]any{"loaded_models": []any{fixtureModel}, "queue_limits": map[string]any{}, "paused": false},
		"images":          map[string]any{},
		"models_rev":      0,
		"update":          map[string]any{},
		"voice":           map[string]any{},
		"conversations":   []any{},
		"galerie":         map[string]any{},
	}
}

// ---------------------------------------------------------------------------
// /slots, /v1/models, /props, /health, /v1/status
// ---------------------------------------------------------------------------

// slotRow builds one slot row (22 measured fields, §2). state ∈
// idle|prefill|decoding|preempted (§9.3). Per the §2 warning, idle slots
// retain stale generated/prompt/reused/ctx_used/drafts numbers from the
// previous request — idleRow models exactly that.
func slotRow(id int, state string, processing bool, opts ...func(map[string]any)) map[string]any {
	row := map[string]any{
		"id": id, "n_ctx": 262144, "is_processing": processing, "state": state,
		"api": fixtureAPIPath, "model": fixtureModel,
		"tok_s": 0.0, "generated": 0, "max_tokens": 0, "prompt_tokens": 0,
		"prefill_done": 0, "reused": 0, "ttft_s": nil, "draft_len": 0.0,
		"ctx_used": 0, "drafts_offered": 0, "drafts_accepted": 0,
		"started": nil, "path": fixtureAPIPath, "prompt_ms": 0.0,
		"accept_pos": []any{}, "accept_hist": make([]float64, 60), "hit": false,
	}
	for _, o := range opts {
		o(row)
	}
	return row
}

// slotBusy fills the活跃 fields of a processing slot.
func slotBusy(startedEpoch float64, promptTokens, prefillDone, generated int64, tokS float64, ttft any) func(map[string]any) {
	return func(row map[string]any) {
		row["is_processing"] = true
		row["tok_s"] = tokS
		row["generated"] = generated
		row["max_tokens"] = 4096
		row["prompt_tokens"] = promptTokens
		row["prefill_done"] = prefillDone
		row["started"] = startedEpoch
		row["ttft_s"] = ttft
		row["ctx_used"] = promptTokens + generated
	}
}

// modelsDoc returns the OpenAI-format /v1/models body (§2: data[] and models[]
// duplicate content — collectors take one).
func modelsDoc() map[string]any {
	return map[string]any{
		"object": "list",
		"data": []any{
			map[string]any{
				"id": fixtureModel, "object": "model", "created": fixtureEpoch,
				"owned_by": "basalt",
				"status":   map[string]any{"value": "loaded", "parked_mib": 0, "running": 0, "queued": 0},
			},
		},
	}
}

// propsDoc returns the /props body (§9.7: build_info + basalt.version +
// capabilities; version priority /props > /metrics engine).
func propsDoc() map[string]any {
	return map[string]any{
		"total_slots": 3,
		"build_info":  "basalt " + fixtureVersion,
		"basalt": map[string]any{
			"version":      fixtureVersion,
			"capabilities": []any{"answer_now", "logprobs", "documents"},
		},
		"default": map[string]any{"temperature": 0.7, "max_tokens": 4096},
	}
}

// healthDoc returns the /health body (§9.1 — the one unauthenticated endpoint,
// preferred for connection tests).
func healthDoc() map[string]any {
	return map[string]any{
		"status": "ok", "max_context": 262144, "model": fixtureModel,
		"images": false, "api_key": false, "loaded": true, "loading": false,
		"service": "basalt", "percent": 100, "swap": map[string]any{},
		"extra_fields": map[string]any{},
	}
}

// v1StatusDoc returns the /v1/status body (§2/§9.4). uptime_s lives ONLY here.
func v1StatusDoc(uptimeS float64, running, queued int, lastTimings map[string]any) map[string]any {
	if lastTimings == nil {
		lastTimings = map[string]any{}
	}
	return map[string]any{
		"service": "basalt", "model": fixtureModel,
		"loaded": true, "loading": false, "asleep": false, "auto_load": true,
		"engine": fixtureVersion, "started": fixtureEpoch,
		"uptime_s":         uptimeS,
		"cache_max_tokens": 262144,
		"context":          map[string]any{"native": 262144, "max_positions": 262144},
		"concurrency":      map[string]any{"serving": running, "requested": running, "running": running, "queued": queued, "preempted": 0, "preemptions": 0},
		"dialects":         []any{},
		"vision":           map[string]any{"enabled": false, "available": false},
		"activity":         map[string]any{"requests": 0, "in_flight": running, "last_request_at": nil},
		"last_timings":     lastTimings,
		"vram":             map[string]any{},
		"machine": map[string]any{
			"gpu": map[string]any{"name": fixtureGPUName, "used_mib": 8192, "total_mib": 32768, "util_pct": 5.0, "temp_c": 61.0, "power_w": 140.0},
			"ram": map[string]any{"used_gib": 64.0, "total_gib": 256.0},
		},
		"models":  modelsDoc(),
		"startup": map[string]any{"state": "ready"},
	}
}

// recentEpoch returns an epoch-seconds timestamp offsetS from the REAL current
// time. requests[] entries and slot started values must carry real-time
// timestamps: the collector's 60s completed-request display window and the
// same-day aggregation (TodayBounds(time.Now())) are wall-clock based — engine
// timestamps are wall-clock in production, and fictional epochs would be
// filtered out of the display window (or DB rows out of Today), silently
// turning assertions into false passes.
func recentEpoch(offsetS float64) float64 {
	return float64(time.Now().UnixNano())/1e9 + offsetS
}
