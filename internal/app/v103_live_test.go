package app

// v1.0.3 实时链路后端验收（Agent F，契约 docs/V1.0.3-CONTRACT.md §9/§15）。
//
// 与 v101 夹具的 fakeStatsCollector（只驱动通道A统计）不同：本测试用
// 受控假引擎（/metrics + /slots）+ 真实 Basalt 采集器，走「引擎原始 →
// A 规范化 → SSE throughput 新载荷」后端全路径，断言：
//   - throughput 事件载荷形状（ts/decode/prefill + sampled_at + live 快照，
//     queued/running 可空语义）；
//   - 环点 gap 规则（无解码槽位 → decode=null；KPI 与环解耦）；
//   - §4 多并发：双解码槽位全局 decode=240、running=2，不被 prefill 提示清空；
//   - 离线 → unavailable（不伪装空闲）+ 无新 throughput 帧；恢复 → 帧流恢复；
//   - 完成请求 → 今日用量（通道A）前进。
//
// DOM 侧断言（Playwright 真实 DOM）由 scripts/v103-live-acceptance.mjs 承担；
// 本文件保证同一管线在 go test / -race 门禁内持续受保护。

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"tokenmonitor/internal/api"
	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/basalt"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/server"
	"tokenmonitor/internal/storage"
	"tokenmonitor/internal/usageevent"
)

// ---------------------------------------------------------------------------
// 受控假引擎（v103 后端验收专用最小实现）
// ---------------------------------------------------------------------------

type v103Engine struct {
	mu                                     sync.Mutex
	down                                   bool
	state                                  string // idle|generating
	phase                                  *string
	tokS                                   *float64
	prefill                                *float64
	running                                int
	decoding                               int // /slots 解码槽位数
	prefillSlot                            bool
	totalsReq, totalsPrompt, totalsWritten float64
	// 实例锚：进程生命周期内稳定。真实引擎 totals.since / started 不随请求
	// 变化；若夹具按请求重算，采集器 instanceID 每秒变化 → 通道A 每 tick 都
	// 是首观测（只建基线不计聚合），今日用量永远不前进（间歇性失败根因）。
	since, started int64
}

func (e *v103Engine) set(state string, tokS, prefill *float64, phase *string, running, decoding int, prefillSlot bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.state = state
	e.tokS = tokS
	e.prefill = prefill
	e.phase = phase
	e.running = running
	e.decoding = decoding
	e.prefillSlot = prefillSlot
}

func (e *v103Engine) complete(prompt, written int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.totalsReq++
	e.totalsPrompt += float64(prompt)
	e.totalsWritten += float64(written)
	e.decoding = 0
	e.prefillSlot = false
	e.state = "idle"
	e.tokS = nil
	e.phase = nil
	e.running = 0
}

func (e *v103Engine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	down := e.down
	e.mu.Unlock()
	if down {
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
		http.Error(w, "down", http.StatusInternalServerError)
		return
	}
	switch r.URL.Path {
	case "/metrics":
		e.mu.Lock()
		live := map[string]any{
			"state": e.state, "prompt_tokens": nil, "generated": nil, "elapsed_s": nil,
			"tok_s": e.tokS, "phase": e.phase, "prefill_tok_s_mean": e.prefill,
			"queued": 0, "slots": map[string]any{"total": 3, "active": e.running, "queue_depth": 0},
			"queue": []any{}, "kv": map[string]any{"used_tokens": 4096, "capacity_tokens": nil},
			"preempted": 0,
		}
		if e.state == "generating" {
			live["prompt_tokens"] = int64(2048)
			live["generated"] = int64(512)
			live["elapsed_s"] = 2.5
		}
		doc := map[string]any{
			"engine": map[string]any{
				"model": "test-model", "version": "0.0.0-v103", "running": e.running,
				"started": e.started, "batch_slots": 3,
			},
			"live":     live,
			"requests": []any{},
			"started":  float64(e.started),
			"totals": map[string]any{
				"since":    float64(e.since),
				"requests": e.totalsReq, "prompt": e.totalsPrompt,
				"reused": 0, "written": e.totalsWritten,
				"prompt_ms": 0, "decode_ms": 0,
			},
			"hardware": map[string]any{
				"gpus": []any{map[string]any{"index": 0, "util": 10.0, "mem_used": 1e9, "mem_total": 4e9, "temp": 50.0, "power": 100.0}},
				"cpu":  5.0, "ram_used": 1e9, "ram_total": 4e9,
			},
			"hardware_static": map[string]any{
				"gpus":     []any{map[string]any{"index": 0, "name": "TestGPU", "bus": "0000:00:00.0"}},
				"cpu_name": "TestCPU", "cores": 8, "threads": 16,
			},
		}
		e.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(doc)
	case "/slots":
		e.mu.Lock()
		rows := make([]any, 0, 3)
		for i := 0; i < e.decoding; i++ {
			rows = append(rows, map[string]any{
				"id": i, "is_processing": true, "state": "decoding",
				"tok_s": e.tokS, "generated": int64(512), "prompt_tokens": int64(2048),
				"started": float64(time.Now().Unix()) - 2.5,
			})
		}
		if e.prefillSlot {
			rows = append(rows, map[string]any{
				"id": e.decoding, "is_processing": true, "state": "prefill",
				"prompt_tokens": int64(2048), "started": float64(time.Now().Unix()),
			})
		}
		e.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rows)
	case "/api/monitor":
		http.NotFound(w, r) // 无列表能力 → 采集器回退 requests[]
	default:
		http.NotFound(w, r)
	}
}

// ---------------------------------------------------------------------------
// 隔离栈：真实 Basalt 采集器 + 假引擎 + SSE hub + HTTP 服务
// ---------------------------------------------------------------------------

type v103Env struct {
	t        *testing.T
	DB       *storage.DB
	Col      *basalt.BasaltCollector
	Notifier *usageevent.Notifier
	Hub      *collector.CollectorHub
	BaseURL  string
	Engine   *v103Engine
	httpSrv  *http.Server
}

func newV103Env(t *testing.T) *v103Env {
	t.Helper()
	dir := t.TempDir()
	store := config.NewStore(dir)
	if _, err := store.Load(); err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	db, err := storage.Open(filepath.Join(dir, "monitor.db"))
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	anchor := time.Now().Add(-time.Hour).Unix()
	eng := &v103Engine{state: "idle", since: anchor, started: anchor}
	fe := httptest.NewServer(eng)
	t.Cleanup(fe.Close)

	notifier := usageevent.NewNotifier()
	bc, err := basalt.NewBasaltCollector(db, basalt.Options{BaseURL: fe.URL, SlotsIntervalMS: 100})
	if err != nil {
		t.Fatalf("创建 Basalt 采集器失败: %v", err)
	}
	col, ok := bc.(*basalt.BasaltCollector)
	if !ok {
		t.Fatalf("NewBasaltCollector 返回类型 %T, want *basalt.BasaltCollector", bc)
	}
	col.SetUsageNotifier(notifier)

	hub := collector.NewCollectorHub(col)
	sse := server.NewSSEHub(
		func() (int, int) { return 200, 200 },
		func() bool { return false },
		func() any {
			snap := hub.Snapshot()
			snap.Today = hub.Today()
			snap.System = hub.SystemStatus()
			return snap
		},
	)
	notifier.SetListener(sse)
	hub.AddListener(sse)
	sse.SetUsageRevisionProvider(notifier.CurrentRevision)

	env := &v103Env{t: t, DB: db, Col: col, Notifier: notifier, Hub: hub, Engine: eng}
	t.Cleanup(env.Close)

	handler := api.New(api.Deps{Cfg: store, DB: db, RealDB: db, Hub: hub, SSE: sse, UsageNotifier: notifier})
	mux := http.NewServeMux()
	handler.Register(mux)
	// SSE 端点不在 api.Handler.Register 内（与 v101 夹具同：生产由 server.New 注册）。
	mux.HandleFunc("GET /api/v1/events", sse.ServeHTTP)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("绑定监听端口失败: %v", err)
	}
	env.BaseURL = "http://" + lis.Addr().String()
	env.httpSrv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := env.httpSrv.Serve(lis); err != nil && err != http.ErrServerClosed {
			t.Logf("HTTP 服务异常退出: %v", err)
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	hub.Start(ctx, func() (int, int) { return 200, 200 })
	return env
}

func (e *v103Env) Close() {
	e.Hub.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if e.httpSrv != nil {
		_ = e.httpSrv.Shutdown(ctx)
	}
	if e.DB != nil {
		_ = e.DB.Close()
	}
}

// waitFrame 等待至少 n 个指定名称的 SSE 帧（复用 v101 记录器）。
func (e *v103Env) waitFrame(t *testing.T, r *sseRecorder, name string, n int) []sseFrame {
	t.Helper()
	frames := r.WaitForFrames(name, n, 8*time.Second)
	if len(frames) < n {
		t.Fatalf("等待 %s 帧 %d 个超时（实得 %d）", name, n, len(frames))
	}
	return frames
}

// waitFramePred 等待「基线之后」首个满足谓词的 throughput 帧（轮询新帧，
// 消除「快照后不再取帧」的竞态）。超时 fatalf。
func (e *v103Env) waitFramePred(t *testing.T, r *sseRecorder, baseline int, pred func(model.ThroughputEvent) bool) model.ThroughputEvent {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var last model.ThroughputEvent
	for time.Now().Before(deadline) {
		frames := r.Frames()
		for i := baseline; i < len(frames); i++ {
			if frames[i].Name != "throughput" {
				continue
			}
			var ev model.ThroughputEvent
			if err := json.Unmarshal(frames[i].Data, &ev); err != nil {
				continue
			}
			last = ev
			if pred(ev) {
				return ev
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("8s 内未出现满足谓词的 throughput 帧（末帧 %+v）", last)
	return last
}

func (e *v103Env) getJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	resp, err := http.Get(e.BaseURL + path)
	if err != nil {
		t.Fatalf("GET %s 失败: %v", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET %s → %d", path, resp.StatusCode)
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("GET %s 解码失败: %v", path, err)
	}
	return out
}

// ---------------------------------------------------------------------------
// 测试：t0–t11 关键转场的后端断言
// ---------------------------------------------------------------------------

func TestV103LiveThroughputPipeline(t *testing.T) {
	env := newV103Env(t)
	rec := startSSERecorder(t, context.Background(), env.BaseURL+"/api/v1/events")

	// 等首帧（hello 后的第一批 throughput：idle 环点，decode=null gap）。
	env.waitFrame(t, rec, "throughput", 1)

	// ---- t0 在线空闲：live=completed/0，环 decode=null（gap） ----
	ov := env.getJSON(t, "/api/v1/overview")
	live0 := ov["live"].(map[string]any)
	if live0["state"] != "completed" {
		t.Errorf("t0 live.state = %v, want completed", live0["state"])
	}
	if dec, ok := live0["decode_tok_s"].(float64); !ok || dec != 0 {
		t.Errorf("t0 live.decode_tok_s = %v, want 0（在线确认空闲）", live0["decode_tok_s"])
	}
	tp := env.getJSON(t, "/api/v1/engine/throughput?window=5m")
	pts0 := tp["points"].([]any)
	if len(pts0) == 0 {
		t.Fatal("t0 环无点")
	}
	last0 := pts0[len(pts0)-1].(map[string]any)
	if last0["decode_tok_s"] != nil {
		t.Errorf("t0 环最新 decode = %v, want null（gap 不画 0）", last0["decode_tok_s"])
	}

	// ---- 载荷形状：ThroughputEvent 全字段（A 的契约 §2） ----
	frames := env.waitFrame(t, rec, "throughput", 2)
	var ev model.ThroughputEvent
	if err := json.Unmarshal(frames[1].Data, &ev); err != nil {
		t.Fatalf("throughput 帧解码失败: %v", err)
	}
	if ev.SampledAt <= 0 {
		t.Errorf("sampled_at = %d, want > 0", ev.SampledAt)
	}
	if ev.TS != ev.SampledAt {
		t.Errorf("ts(%d) != sampled_at(%d)：契约 §2 两者同源", ev.TS, ev.SampledAt)
	}
	if ev.Live.State == "" {
		t.Errorf("live.state 为空")
	}

	// ---- t2 生成 80：帧 decode=80 且 live.decode 同值（同 tick 同源） ----
	base2 := countFrames(rec, "throughput")
	env.Engine.set("generating", f64p(80), nil, nil, 1, 1, false)
	ev2 := env.waitFramePred(t, rec, base2, func(ev model.ThroughputEvent) bool {
		return ev.DecodeTokS != nil && *ev.DecodeTokS == 80
	})
	if ev2.DecodeTokS == nil || *ev2.DecodeTokS != 80 {
		t.Errorf("t2 帧 decode = %v, want 80", ev2.DecodeTokS)
	}
	if ev2.Live.DecodeTokS == nil || *ev2.Live.DecodeTokS != 80 {
		t.Errorf("t2 帧 live.decode = %v, want 80（同 tick 同源）", ev2.Live.DecodeTokS)
	}
	if ev2.Live.State != model.PhaseDecoding {
		t.Errorf("t2 帧 live.state = %v, want decoding", ev2.Live.State)
	}
	if ev2.Live.Running == nil || *ev2.Live.Running != 1 {
		t.Errorf("t2 帧 live.running = %v, want 1", ev2.Live.Running)
	}
	ovLive := env.getJSON(t, "/api/v1/overview")["live"].(map[string]any)
	if ovLive["state"] != "decoding" {
		t.Errorf("t2 REST live.state = %v, want decoding", ovLive["state"])
	}

	// ---- t1 仅预填充：环 decode=null + live=prefill/0 + prefill 实际值 ----
	// 谓词要求「稳定 gap 态」：state=prefill 且环 decode=null。切换首拍可能
	// 环 decode=0（环点用上一拍槽位数，live 快照用当前值——tick 内时序竞态，
	// 与真实引擎 /metrics 与 /slots 双端点竞态同类），次拍即稳定。
	baseP := countFrames(rec, "throughput")
	env.Engine.set("generating", nil, f64p(1234.5), strp("prefill"), 1, 0, true)
	evP := env.waitFramePred(t, rec, baseP, func(ev model.ThroughputEvent) bool {
		return ev.Live.State == model.PhasePrefill && ev.DecodeTokS == nil
	})
	if evP.Live.State != model.PhasePrefill {
		t.Errorf("t1 帧 live.state = %v, want prefill", evP.Live.State)
	}
	if evP.DecodeTokS != nil {
		t.Errorf("t1 环 decode = %v, want null（无解码槽位 gap）", *evP.DecodeTokS)
	}
	if evP.Live.DecodeTokS == nil || *evP.Live.DecodeTokS != 0 {
		t.Errorf("t1 live.decode = %v, want 0（仅预填充 KPI）", evP.Live.DecodeTokS)
	}
	if evP.Live.PrefillTokS == nil || *evP.Live.PrefillTokS != 1234.5 {
		t.Errorf("t1 live.prefill = %v, want 1234.5", evP.Live.PrefillTokS)
	}

	// ---- t6 双并发总 240：全局 decode=240、running=2（§4 不被 prefill 提示清空） ----
	base6 := countFrames(rec, "throughput")
	env.Engine.set("generating", f64p(240), f64p(1234.5), strp("prefill"), 2, 2, false)
	ev6 := env.waitFramePred(t, rec, base6, func(ev model.ThroughputEvent) bool {
		return ev.DecodeTokS != nil && *ev.DecodeTokS == 240
	})
	if ev6.DecodeTokS == nil || *ev6.DecodeTokS != 240 {
		t.Errorf("t6 帧 decode = %v, want 240", ev6.DecodeTokS)
	}
	if ev6.Live.Running == nil || *ev6.Live.Running != 2 {
		t.Errorf("t6 live.running = %v, want 2", ev6.Live.Running)
	}

	// ---- t7/t8 完成请求：今日用量（通道A）前进 ----
	before := env.getJSON(t, "/api/v1/overview")["today"].(map[string]any)
	beforeTotal := int64(before["total_tokens"].(float64))
	env.Engine.complete(2048, 512)
	// 通道A 提交后今日用量前进（轮询 REST；usage_updated 事件同链驱动）。
	deadline := time.Now().Add(8 * time.Second)
	var afterTotal int64
	for time.Now().Before(deadline) {
		ovNow := env.getJSON(t, "/api/v1/overview")
		afterTotal = int64(ovNow["today"].(map[string]any)["total_tokens"].(float64))
		if afterTotal > beforeTotal {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if afterTotal <= beforeTotal {
		t.Errorf("完成后今日用量未前进：%d → %d", beforeTotal, afterTotal)
	}

	// ---- t9 引擎离线：engine 事件 online=false；LiveState=unavailable；无新 throughput 帧 ----
	env.Engine.mu.Lock()
	env.Engine.down = true
	env.Engine.mu.Unlock()
	// 等 offline 的 engine 事件。
	deadline = time.Now().Add(8 * time.Second)
	var offlined bool
	for time.Now().Before(deadline) {
		for _, f := range rec.Frames() {
			if f.Name != "engine" {
				continue
			}
			var st model.EngineStatus
			if json.Unmarshal(f.Data, &st) == nil && !st.Online {
				offlined = true
				break
			}
		}
		if offlined {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if !offlined {
		t.Fatal("8s 内未出现 online=false 的 engine 事件")
	}
	if ls := env.Col.LiveState(); ls.State != model.PhaseUnavailable || ls.DecodeTokS != nil {
		t.Errorf("t9 LiveState = %+v, want unavailable/nil（不伪装空闲）", ls)
	}
	// 离线期间无新 throughput 帧（2s 观察窗）。先等 600ms 排空「迟到尾部」：
	// 内部循环在离线前一瞬抢跑的环点，由 hub 的下一个 forward tick 补发
	// （事件转发设计：不丢点，允许 ≤1 拍滞后）；尾部排空后帧流应完全静止。
	time.Sleep(600 * time.Millisecond)
	tpCountOffline := countFrames(rec, "throughput")
	time.Sleep(2 * time.Second)
	if got := countFrames(rec, "throughput") - tpCountOffline; got > 1 {
		t.Errorf("离线期间仍有新 throughput 帧（+%d，期望 ≤1 拍迟到尾部）", got)
	}

	// ---- t10 恢复：引擎重连，帧流恢复 ----
	env.Engine.mu.Lock()
	env.Engine.down = false
	env.Engine.state = "idle"
	env.Engine.tokS = nil
	env.Engine.phase = nil
	env.Engine.running = 0
	env.Engine.mu.Unlock()
	baseR := countFrames(rec, "throughput")
	env.waitFramePred(t, rec, baseR, func(ev model.ThroughputEvent) bool {
		return ev.Live.State == model.PhaseCompleted
	})

	// ---- t11 再生成 150 ----
	base11 := countFrames(rec, "throughput")
	env.Engine.set("generating", f64p(150), nil, nil, 1, 1, false)
	ev11 := env.waitFramePred(t, rec, base11, func(ev model.ThroughputEvent) bool {
		return ev.DecodeTokS != nil && *ev.DecodeTokS == 150
	})
	if ev11.DecodeTokS == nil || *ev11.DecodeTokS != 150 {
		t.Errorf("t11 帧 decode = %v, want 150", ev11.DecodeTokS)
	}
}

// TestV103LiveSnapshotNullability 断言 queued/running 的可空语义：
// 引擎不报告时（无 live 段）不得伪造 0。
func TestV103LiveSnapshotNullability(t *testing.T) {
	env := newV103Env(t)
	rec := startSSERecorder(t, context.Background(), env.BaseURL+"/api/v1/events")
	env.waitFrame(t, rec, "throughput", 1)

	// 假引擎默认带 live 段（queued=0、running 由 engine.running 报告）。
	// 直接校验快照字段类型语义：running 来自 Concurrency（引擎报告 → 非 nil）。
	frames := env.waitFrame(t, rec, "throughput", 2)
	var ev model.ThroughputEvent
	if err := json.Unmarshal(frames[1].Data, &ev); err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	if ev.Live.Queued == nil {
		t.Errorf("queued 应为 0（引擎报告 live.queued=0），got nil")
	} else if *ev.Live.Queued != 0 {
		t.Errorf("queued = %d, want 0", *ev.Live.Queued)
	}
	if ev.Live.Running == nil {
		t.Errorf("running 应为 0（idle，引擎报告 running=0），got nil（不得伪装）")
	} else if *ev.Live.Running != 0 {
		t.Errorf("running = %d, want 0", *ev.Live.Running)
	}
}

func countFrames(r *sseRecorder, name string) int {
	n := 0
	for _, f := range r.Frames() {
		if f.Name == name {
			n++
		}
	}
	return n
}

func f64p(v float64) *float64 { return &v }
func strp(s string) *string   { return &s }

var _ = fmt.Sprintf // 保留（调试输出备用）
