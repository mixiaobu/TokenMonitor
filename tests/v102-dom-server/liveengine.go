// liveengine.go — v1.0.3 实时链路验收的受控假引擎（-live-engine 模式，Agent F）。
//
// 与 domFakeCollector（只驱动通道A统计）不同：本假引擎模拟 Basalt 引擎的
// HTTP 表面（/metrics + /slots + /v1/models + /props + /health），由真实
// Basalt 采集器轮询——t0–t11 序列因此走「引擎原始 → A 规范化 → SSE →
// Pinia → DOM」全真实路径。场景经 /_bench/live/* 控制端点驱动。
//
// 文档形状与 internal/collector/basalt/fixtures_test.go 同源（该文件在
// basalt 包内不可跨包导入，此处保留验收所需的最小字段集）。
package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"
)

// ---------------------------------------------------------------------------
// 假引擎状态
// ---------------------------------------------------------------------------

// liveSlotSpec 是一个槽位的受控状态（/slots 行数据源）。
type liveSlotSpec struct {
	ID           int
	Processing   bool
	State        string // idle|prefill|decoding|preempted
	TokS         *float64
	Generated    int64
	PromptTokens int64
	Reused       int64
	StartedEpoch float64 // 引擎请求起始 epoch 秒
	PromptMS     float64
	TtftS        *float64
}

// liveCompletedEntry 是一条已完成请求（requests[] 环项数据源，new→old）。
type liveCompletedEntry struct {
	ID           string
	Slot         int
	Time         float64 // 请求起始 epoch 秒
	DurationS    float64
	Finish       string
	PromptTokens int64
	Reused       int64
	OutputTokens int64
	PromptMS     float64
	DecodeTokS   *float64
	TtftS        *float64
}

// liveEngine 可控假引擎：状态全部经互斥锁保护，HTTP 表面只读快照。
type liveEngine struct {
	mu sync.Mutex

	down         bool // true = 连接重置（引擎离线）
	startedEpoch int64

	// live 段（/metrics live）。
	liveState   string // idle|generating|reading|loading|unloaded|asleep
	phase       *string
	tokS        *float64
	prefillMean *float64
	queued      int
	generated   int64
	promptTok   int64
	elapsedS    float64
	running     int // engine.running（并发锚）

	slots []liveSlotSpec

	// 通道A totals（完成时步进）。
	totalsReq, totalsPrompt, totalsReused, totalsWritten float64
	totalsPromptMS, totalsDecodeMS                       float64

	// 通道B requests[] 环（new→old，cap 12）。
	completed []liveCompletedEntry
	reqSeq    int
}

const liveEngineEpochOffsetS = 3600 // 启动锚 = now - 1h（uptime 合理）

func newLiveEngine() *liveEngine {
	return &liveEngine{
		startedEpoch: time.Now().Unix() - liveEngineEpochOffsetS,
		liveState:    "idle",
		slots: []liveSlotSpec{
			{ID: 0, State: "idle"},
			{ID: 1, State: "idle"},
			{ID: 2, State: "idle"},
		},
	}
}

func f64ptr(v float64) *float64 { return &v }

func sptr(s string) *string { return &s }

// ---------------------------------------------------------------------------
// 场景控制（t0–t11 与细粒度设置）
// ---------------------------------------------------------------------------

// scenarioStep 应用一个命名场景（t0–t11，任务书 §15）。
func (e *liveEngine) scenarioStep(step string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	f := e.f64
	switch step {
	case "t0": // 空闲 0
		e.idleLocked()
	case "t1": // 预填充
		e.idleLocked()
		e.phase = sptr("prefill")
		e.liveState = "generating"
		e.prefillMean = f(1234.5)
		e.tokS = nil
		e.promptTok = 2048
		e.generated = 0
		e.elapsedS = 0.4
		e.slots[0] = liveSlotSpec{ID: 0, Processing: true, State: "prefill", PromptTokens: 2048, StartedEpoch: e.nowEpoch()}
		e.running = 1
	case "t2", "t3", "t4", "t5": // 生成 80 / 120 / 165 / 130
		tok := map[string]float64{"t2": 80, "t3": 120, "t4": 165, "t5": 130}[step]
		e.startDecodingLocked(tok, 1)
	case "t6": // 双并发总 240
		e.startDecodingLocked(120, 2)
	case "t7": // 一请求结束剩 110
		e.completeSlotLocked(0)
		if len(e.slots) > 1 && e.slots[1].Processing {
			e.slots[1].TokS = f(110)
			e.tokS = f(110)
			e.running = 1
		}
	case "t8": // 全完成 0
		e.drainActiveLocked()
		e.idleLocked()
	case "t9": // 引擎离线
		e.down = true
	case "t10": // 恢复空闲
		e.down = false
		e.idleLocked()
	case "t11": // 再生成 150
		e.startDecodingLocked(150, 1)
	default:
		return fmt.Errorf("未知场景 %q（t0..t11）", step)
	}
	return nil
}

// idleLocked 回到在线空闲（调用方持锁）。
func (e *liveEngine) idleLocked() {
	e.liveState = "idle"
	e.phase = nil
	e.tokS = nil
	e.prefillMean = nil
	e.queued = 0
	e.generated = 0
	e.promptTok = 0
	e.elapsedS = 0
	e.running = 0
	for i := range e.slots {
		e.slots[i] = liveSlotSpec{ID: e.slots[i].ID, State: "idle"}
	}
}

// startDecodingLocked 启动 n 个解码槽位：perSlot 为每槽速率，全局
// live.tok_s = perSlot × n（引擎 live.tok_s 为全局聚合口径）。
func (e *liveEngine) startDecodingLocked(perSlot float64, n int) {
	e.liveState = "generating"
	e.phase = sptr("decode")
	e.prefillMean = nil
	e.queued = 0
	e.promptTok = 2048
	e.elapsedS = 2.5
	e.running = n
	e.tokS = e.f64(perSlot * float64(n))
	for i := range e.slots {
		if i < n {
			e.slots[i] = liveSlotSpec{
				ID: e.slots[i].ID, Processing: true, State: "decoding",
				TokS: f64ptr(perSlot), Generated: 512, PromptTokens: 2048,
				StartedEpoch: e.nowEpoch() - 2.5, PromptMS: 1660, TtftS: f64ptr(1.66),
			}
		} else {
			e.slots[i] = liveSlotSpec{ID: e.slots[i].ID, State: "idle"}
		}
	}
}

// drainActiveLocked 结束全部活动槽位（入环 + totals 步进；调用方持锁）。
func (e *liveEngine) drainActiveLocked() {
	for _, s := range e.slots {
		if s.Processing {
			e.pushCompletedLocked(s)
		}
	}
}

// completeSlotLocked 结束指定槽位（t7 用；调用方持锁）。
func (e *liveEngine) completeSlotLocked(id int) {
	for i := range e.slots {
		if e.slots[i].ID == id && e.slots[i].Processing {
			s := e.slots[i]
			e.pushCompletedLocked(s)
			e.slots[i] = liveSlotSpec{ID: s.ID, State: "idle"}
			return
		}
	}
}

// pushCompletedLocked 把一个活动槽位转为完成请求（调用方持锁）。
func (e *liveEngine) pushCompletedLocked(s liveSlotSpec) {
	e.reqSeq++
	dur := 12.0
	if s.StartedEpoch > 0 {
		dur = math.Max(0.5, e.nowEpoch()-s.StartedEpoch)
	}
	decodeMS := dur * 1000
	if s.TokS != nil && *s.TokS > 0 {
		decodeMS = float64(s.Generated) / *s.TokS * 1000
	}
	e.completed = append([]liveCompletedEntry{{
		ID:           fmt.Sprintf("r_%04d", e.reqSeq),
		Slot:         s.ID,
		Time:         s.StartedEpoch,
		DurationS:    dur,
		Finish:       "stop",
		PromptTokens: s.PromptTokens,
		Reused:       s.Reused,
		OutputTokens: s.Generated,
		PromptMS:     s.PromptMS,
		DecodeTokS:   s.TokS,
		TtftS:        s.TtftS,
	}}, e.completed...)
	if len(e.completed) > 12 {
		e.completed = e.completed[:12]
	}
	e.totalsReq++
	e.totalsPrompt += float64(s.PromptTokens)
	e.totalsReused += float64(s.Reused)
	e.totalsWritten += float64(s.Generated)
	e.totalsPromptMS += s.PromptMS
	e.totalsDecodeMS += decodeMS
}

func (e *liveEngine) nowEpoch() float64 { return float64(time.Now().UnixNano()) / 1e9 }
func (e *liveEngine) f64(v float64) *float64 {
	return &v
}

// burstCompleted 合成 n 条已完成请求（burst/complete-requests 用；不要求
// 有活动槽位——通道A/B 提交只依赖 totals 与 requests[] 环）。
func (e *liveEngine) burstCompleted(n int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := 0; i < n; i++ {
		e.reqSeq++
		started := e.nowEpoch() - float64(i)*3 - 12
		e.completed = append([]liveCompletedEntry{{
			ID:           fmt.Sprintf("r_%04d", e.reqSeq),
			Slot:         i % 3,
			Time:         started,
			DurationS:    12,
			Finish:       "stop",
			PromptTokens: 100,
			Reused:       20,
			OutputTokens: 50,
			PromptMS:     80,
			DecodeTokS:   f64ptr(62.5),
			TtftS:        f64ptr(0.8),
		}}, e.completed...)
		if len(e.completed) > 12 {
			e.completed = e.completed[:12]
		}
		e.totalsReq++
		e.totalsPrompt += 100
		e.totalsReused += 20
		e.totalsWritten += 50
		e.totalsPromptMS += 80
		e.totalsDecodeMS += 800
	}
}

// completeActive 结束活动槽位：slot>=0 指定槽位，-1 = 全部。
func (e *liveEngine) completeActive(slot int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if slot >= 0 {
		e.completeSlotLocked(slot)
		return
	}
	e.drainActiveLocked()
	e.idleLocked()
}

// applySet 细粒度部分更新（/_bench/live/set）。支持字段：
// online(bool)、live_state(string)、phase(string|null)、tok_s(number|null)、
// prefill_mean(number|null)、running(int)、queued(int)、generated(int)、
// slots([{id, state, processing, tok_s?, generated?, prompt_tokens?, reused?}])。
func (e *liveEngine) applySet(patch map[string]any) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, v := range patch {
		switch k {
		case "online":
			b, _ := v.(bool)
			e.down = !b
		case "live_state":
			s, _ := v.(string)
			e.liveState = s
		case "phase":
			if s, ok := v.(string); ok && s != "" {
				e.phase = &s
			} else {
				e.phase = nil
			}
		case "tok_s":
			if n, ok := toFloat(v); ok {
				e.tokS = &n
			} else {
				e.tokS = nil
			}
		case "prefill_mean":
			if n, ok := toFloat(v); ok {
				e.prefillMean = &n
			} else {
				e.prefillMean = nil
			}
		case "running":
			n, _ := toInt(v)
			e.running = int(n)
		case "queued":
			n, _ := toInt(v)
			e.queued = int(n)
		case "generated":
			n, _ := toInt(v)
			e.generated = int64(n)
		case "slots":
			rows, _ := v.([]any)
			for _, rv := range rows {
				rm, _ := rv.(map[string]any)
				if rm == nil {
					continue
				}
				id, _ := toInt(rm["id"])
				for i := range e.slots {
					if e.slots[i].ID != id {
						continue
					}
					s := e.slots[i]
					if st, ok := rm["state"].(string); ok {
						s.State = st
					}
					if p, ok := rm["processing"].(bool); ok {
						s.Processing = p
					}
					if n, ok := toFloat(rm["tok_s"]); ok {
						s.TokS = &n
					}
					if n, ok := toInt(rm["generated"]); ok {
						s.Generated = int64(n)
					}
					if n, ok := toInt(rm["prompt_tokens"]); ok {
						s.PromptTokens = int64(n)
					}
					if n, ok := toInt(rm["reused"]); ok {
						s.Reused = int64(n)
					}
					e.slots[i] = s
				}
			}
		default:
			return fmt.Errorf("未知字段 %q", k)
		}
	}
	return nil
}

// toFloat 宽容数值转换（JSON 解码后可能是 float64/json.Number）。
func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

// toInt 宽容整数转换。
func toInt(v any) (int, bool) {
	f, ok := toFloat(v)
	if !ok {
		return 0, false
	}
	return int(f), true
}

// liveStateSnapshot 返回假引擎当前受控状态（/_bench/live/state 与对账用）。
func (e *liveEngine) liveStateSnapshot() map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	slots := make([]map[string]any, 0, len(e.slots))
	for _, s := range e.slots {
		row := map[string]any{"id": s.ID, "state": s.State, "is_processing": s.Processing}
		if s.TokS != nil {
			row["tok_s"] = *s.TokS
		}
		if s.Processing {
			row["generated"] = s.Generated
			row["prompt_tokens"] = s.PromptTokens
		}
		slots = append(slots, row)
	}
	out := map[string]any{
		"online":         !e.down,
		"live_state":     e.liveState,
		"engine_running": e.running,
		"slots":          slots,
		"completed":      len(e.completed),
	}
	if e.tokS != nil {
		out["live_tok_s"] = *e.tokS // 引擎原始吞吐（对账表「引擎原始」列）
	}
	if e.phase != nil {
		out["live_phase"] = *e.phase
	}
	if e.prefillMean != nil {
		out["live_prefill_tok_s_mean"] = *e.prefillMean
	}
	return out
}

// ---------------------------------------------------------------------------
// HTTP 表面（Basalt 引擎契约 §2 实测形状的最小可用子集）
// ---------------------------------------------------------------------------

func (e *liveEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if e.isDown() {
		// 引擎离线：不回答直接断连（与 fakeengine_test 同机制）。
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
		http.Error(w, "engine down", http.StatusInternalServerError)
		return
	}
	switch r.URL.Path {
	case "/metrics":
		writeJSON(w, e.metricsDoc())
	case "/slots":
		writeJSON(w, e.slotsDoc())
	case "/v1/models", "/models":
		writeJSON(w, liveModelsDoc())
	case "/props":
		writeJSON(w, livePropsDoc())
	case "/health", "/api/health":
		writeJSON(w, liveHealthDoc())
	case "/api/monitor":
		http.NotFound(w, r) // 无列表能力 → 采集器回退 requests[]
	default:
		http.NotFound(w, r)
	}
}

func (e *liveEngine) isDown() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.down
}

func (e *liveEngine) metricsDoc() map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()

	// live 段：idle → 每请求字段 null（§3.10 busy=False → 全 None）。
	busy := e.liveState == "generating" || e.liveState == "reading"
	live := map[string]any{
		"state":              e.liveState,
		"prompt_tokens":      nil,
		"generated":          nil,
		"elapsed_s":          nil,
		"tok_s":              nil,
		"phase":              nil,
		"prefill_tok_s_mean": nil,
		"queued":             e.queued,
		"slots":              map[string]any{"total": len(e.slots), "active": e.running, "queue_depth": e.queued},
		"queue":              []any{},
		"kv":                 map[string]any{"used_tokens": 4096, "capacity_tokens": nil},
		"preempted":          0,
	}
	if busy {
		live["prompt_tokens"] = e.promptTok
		live["generated"] = e.generated
		live["elapsed_s"] = e.elapsedS
		live["tok_s"] = e.tokS
		live["phase"] = e.phase
		live["prefill_tok_s_mean"] = e.prefillMean
	}

	requests := make([]any, 0, len(e.completed))
	for _, c := range e.completed {
		row := map[string]any{
			"id": c.ID, "path": "/v1/chat/completions", "slot": c.Slot,
			"time": c.Time, "duration_s": c.DurationS, "finish": c.Finish,
			"prompt_tokens": c.PromptTokens, "reused": c.Reused,
			"output_tokens": c.OutputTokens, "prompt_ms": c.PromptMS,
			"decode_tok_s": c.DecodeTokS, "hit_rate": nil, "pcie_share": nil,
			"ssd_share": nil, "drafts_offered": 0, "drafts_accepted": 0,
			"ttft_s": c.TtftS, "draft_len": 0,
		}
		requests = append(requests, row)
	}

	return map[string]any{
		"engine": map[string]any{
			"model": "test-model", "version": "0.0.0-live", "lapilli": "0.0.0-live",
			"commit": "0000000000", "quant": "TestQuant", "kv": "int8",
			"max_context": 262144, "batch_slots": len(e.slots),
			"running": e.running, "preempted": 0, "preemptions": 0,
			"started": e.startedEpoch, "gpu_indices": []int{0},
			"vram_free_mib": 16384, "expert_total": 128,
			"info": map[string]any{"version": "0.0.0-live"},
		},
		"live":     live,
		"requests": requests,
		"best":     map[string]any{"decode": nil, "prefill": nil},
		"gaps":     nil,
		"started":  float64(e.startedEpoch),
		"totals": map[string]any{
			"since": float64(e.startedEpoch), "requests": e.totalsReq,
			"prompt": e.totalsPrompt, "reused": e.totalsReused, "written": e.totalsWritten,
			"prompt_ms": e.totalsPromptMS, "decode_ms": e.totalsDecodeMS,
			"cost_input": 0, "cost_output": 0,
		},
		"conversation": map[string]any{"parked": 0, "bytes": 0, "evictions": 0, "restored": 0},
		"hardware": map[string]any{
			"gpus": []any{map[string]any{
				"index": 0, "util": 42.0, "mem_used": 8.0 * GiB, "mem_total": 32.0 * GiB,
				"temp": 61.0, "power": 140.0, "power_limit": 250.0,
				"pcie_gen": 4, "pcie_width": 16, "pcie_rx_mb": 0.0, "pcie_tx_mb": 0.0,
				"sm_clock": 1300.0, "mem_clock": 877.0, "throttle": false,
				"mem_used_peak": 9.0 * GiB, "expert_slots": 0, "h2d_gbps": nil,
				"vram_parts": map[string]any{"experts": 4.0 * GiB, "kv": 2.0 * GiB, "other": 2.0 * GiB},
			}},
			"cpu": 7.0, "ram_used": 64.0 * GiB, "ram_total": 256.0 * GiB,
			"disk_read_mb": 0.0, "disk_write_mb": 0.0,
		},
		"hardware_static": map[string]any{
			"gpus":     []any{map[string]any{"index": 0, "name": "TestGPU", "bus": "0000:00:00.0"}},
			"cpu_name": "TestCPU", "cores": 16, "threads": 32,
			"driver": "570.00", "cuda": "12.0",
		},
		"models":     liveModelsDoc(),
		"swap":       map[string]any{},
		"startup":    map[string]any{"state": "ready"},
		"models_rev": 0,
	}
}

func (e *liveEngine) slotsDoc() []any {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]any, 0, len(e.slots))
	for _, s := range e.slots {
		row := map[string]any{
			"id": s.ID, "n_ctx": 262144, "is_processing": s.Processing, "state": s.State,
			"api": "/v1/chat/completions", "model": "test-model",
			"tok_s": 0.0, "generated": 0, "max_tokens": 0, "prompt_tokens": 0,
			"prefill_done": 0, "reused": 0, "ttft_s": nil, "draft_len": 0.0,
			"ctx_used": 0, "drafts_offered": 0, "drafts_accepted": 0,
			"started": nil, "path": "/v1/chat/completions", "prompt_ms": 0.0,
			"accept_pos": []any{}, "accept_hist": make([]float64, 60), "hit": false,
		}
		if s.Processing {
			row["tok_s"] = s.TokS
			row["generated"] = s.Generated
			row["max_tokens"] = 4096
			row["prompt_tokens"] = s.PromptTokens
			row["prefill_done"] = s.PromptTokens
			row["started"] = s.StartedEpoch
			row["ttft_s"] = s.TtftS
			row["ctx_used"] = s.PromptTokens + s.Generated
			row["prompt_ms"] = s.PromptMS
			row["reused"] = s.Reused
		}
		out = append(out, row)
	}
	return out
}

const liveGiB = 1024 * 1024 * 1024

// GiB 以 float64 常量形式提供（避免整型溢出歧义）。
const GiB = float64(liveGiB)

func liveModelsDoc() map[string]any {
	return map[string]any{
		"object": "list",
		"data": []any{map[string]any{
			"id": "test-model", "object": "model", "created": 1790000000,
			"owned_by": "basalt",
			"status":   map[string]any{"value": "loaded", "parked_mib": 0, "running": 0, "queued": 0},
		}},
	}
}

func livePropsDoc() map[string]any {
	return map[string]any{
		"total_slots": 3,
		"build_info":  "basalt 0.0.0-live",
		"basalt": map[string]any{
			"version":      "0.0.0-live",
			"capabilities": []any{"answer_now", "logprobs", "documents"},
		},
		"default": map[string]any{"temperature": 0.7, "max_tokens": 4096},
	}
}

func liveHealthDoc() map[string]any {
	return map[string]any{
		"status": "ok", "max_context": 262144, "model": "test-model",
		"images": false, "api_key": false, "loaded": true, "loading": false,
		"service": "basalt", "percent": 100, "swap": map[string]any{},
		"extra_fields": map[string]any{},
	}
}
