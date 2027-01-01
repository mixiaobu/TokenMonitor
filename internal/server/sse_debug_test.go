// SSE/slowlog 诊断端点验证(R2 §3 稳定性钩子 + §4 slowlog 接线):
//   - 连接代数:每次成功注册 connections_total +1(断线重连 = 新连接);
//   - 丢帧计数:客户端缓冲满时广播丢帧累计;
//   - GET /api/v1/debug/sse 返回 {clients, connections_total, dropped_frames};
//   - GET /api/v1/debug/slowlog:注入时 200 返回快照,未注入 501。
package server

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
)

// TestSSEStatsConnectionGeneration:两条真实 HTTP 连接先后建立/断开,
// 连接代数累计 2、存活数回到 1——验证脚本据此断言「每次重连都建立新连接」。
func TestSSEStatsConnectionGeneration(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()

	resp1, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect#1: %v", err)
	}
	readFrames(t, bufio.NewReader(resp1.Body), 1, 5*time.Second) // hello
	resp2, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect#2: %v", err)
	}
	readFrames(t, bufio.NewReader(resp2.Body), 1, 5*time.Second)

	waitForClients(t, hub, 2)
	resp1.Body.Close() // 断开第一条
	resp2.Body.Close()

	// 断开后存活数回 0:Body.Close 触发服务端连接关闭 → ServeHTTP 退出 →
	// unregister;等待收敛而非立即断言。
	waitForClients(t, hub, 0)
	if got := hub.Stats().ConnectionsTotal; got != 2 {
		t.Fatalf("connections_total = %d, want 2", got)
	}
}

// TestSSEStatsDroppedFrames:填满客户端缓冲后广播一帧直通事件,丢帧计数 +1。
func TestSSEStatsDroppedFrames(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()

	ch := make(chan []byte, sseClientBuffer)
	if !hub.register(ch) {
		t.Fatal("register 被拒绝(hub 不应已关闭)")
	}
	defer hub.unregister(ch)
	// 填满缓冲(不经 ServeHTTP,直接灌入)。
	for i := 0; i < sseClientBuffer; i++ {
		ch <- []byte("junk")
	}
	// 直通帧(新类型,不受节流合并影响)→ 广播 → 满缓冲丢弃。
	hub.OnCollectorEvent(collector.Event{Type: "fill_probe", Data: 1})

	if got := hub.Stats().DroppedFrames; got != 1 {
		t.Fatalf("dropped_frames = %d, want 1", got)
	}
}

// TestSSEDebugEndpoint:GET /api/v1/debug/sse 的 JSON 形状。
func TestSSEDebugEndpoint(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()
	mux := http.NewServeMux()
	registerSSEDebug(mux, hub)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/debug/sse")
	if err != nil {
		t.Fatalf("GET debug/sse: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, key := range []string{"clients", "connections_total", "dropped_frames"} {
		if _, ok := body[key].(float64); !ok {
			t.Fatalf("响应缺少整数字段 %s: %v", key, body)
		}
	}
}

// TestSlowLogDebugEndpoint:注入 → 200 返回快照;未注入 → 501。
func TestSlowLogDebugEndpoint(t *testing.T) {
	entries := []map[string]any{{"scope": "usage/summary", "phase": "serialize", "dur_ms": 1.5, "at_ms": 1}}
	mux := http.NewServeMux()
	registerSlowLogDebug(mux, func() any { return entries })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/debug/slowlog")
	if err != nil {
		t.Fatalf("GET slowlog: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var got []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got) != 1 || got[0]["scope"] != "usage/summary" {
		t.Fatalf("slowlog 快照形状不符: %v", got)
	}

	// 未接线 → 501。
	mux2 := http.NewServeMux()
	registerSlowLogDebug(mux2, nil)
	srv2 := httptest.NewServer(mux2)
	defer srv2.Close()
	resp2, err := http.Get(srv2.URL + "/api/v1/debug/slowlog")
	if err != nil {
		t.Fatalf("GET slowlog(nil): %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotImplemented {
		t.Fatalf("未接线 status = %d, want 501", resp2.StatusCode)
	}
}

// TestThroughputEmittedAtStamp:吞吐帧注入 emitted_at(延迟链第三跳):
// 原字段(ts/sampled_at/processed_at)原样保留,emitted_at ≥ processed_at;
// 其他事件类型不注入。
func TestThroughputEmittedAtStamp(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()

	ch := make(chan []byte, sseClientBuffer)
	if !hub.register(ch) {
		t.Fatal("register 被拒绝")
	}
	defer hub.unregister(ch)

	before := time.Now().UnixMilli()
	hub.OnCollectorEvent(collector.Event{
		Type: "throughput",
		Data: model.ThroughputEvent{
			TS:          9007199254740993, // 2^53+1:float64 不可精确表示,验证 RawMessage 原样保留
			SampledAt:   100,
			ProcessedAt: 150,
			Live:        model.LiveSnapshot{State: model.PhaseWaiting},
		},
	})
	// 非吞吐类型:不得注入。
	hub.OnCollectorEvent(collector.Event{Type: "engine", Data: model.EngineStatus{Online: true}})

	if len(ch) < 2 {
		t.Fatalf("帧数 = %d, want ≥2", len(ch))
	}
	tpFrame := <-ch
	tp := decodeFrameJSON(t, tpFrame)
	emitted, ok := tp["emitted_at"].(float64)
	if !ok {
		t.Fatalf("吞吐帧缺少 emitted_at: %v", tp)
	}
	if int64(emitted) < 150 || int64(emitted) < before {
		t.Fatalf("emitted_at = %v, want ≥ max(processed_at=150, 注入前时刻=%d)", emitted, before)
	}
	// ts 超 2^53:map[string]any 解码会丢精度,故以原始文本断言注入未破坏它。
	if !strings.Contains(string(tpFrame), `"ts":9007199254740993`) {
		t.Fatalf("ts 原始精度丢失: %q", string(tpFrame))
	}
	if sa, _ := tp["sampled_at"].(float64); int64(sa) != 100 {
		t.Fatalf("sampled_at 丢失: %v", tp["sampled_at"])
	}
	if pa, _ := tp["processed_at"].(float64); int64(pa) != 150 {
		t.Fatalf("processed_at 丢失: %v", tp["processed_at"])
	}

	engine := decodeFrameJSON(t, <-ch)
	if _, ok := engine["emitted_at"]; ok {
		t.Fatalf("engine 帧不应注入 emitted_at: %v", engine)
	}
}

// decodeFrameJSON 解析一帧 SSE("event: X\ndata: {...}\n\n")的 data JSON。
func decodeFrameJSON(t *testing.T, frame []byte) map[string]any {
	t.Helper()
	s := string(frame)
	i := strings.Index(s, "\ndata: ")
	if i < 0 {
		t.Fatalf("帧格式异常: %q", s)
	}
	body := s[i+len("\ndata: "):]
	if j := strings.LastIndex(body, "\n\n"); j >= 0 {
		body = body[:j]
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("解析帧 data: %v (%q)", err, body)
	}
	return m
}

// waitForClients 轮询直到 hub 存活连接数等于 want(上限 5s)。
func waitForClients(t *testing.T, hub *SSEHub, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if hub.Stats().Clients == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("clients 未收敛到 %d: %+v", want, hub.Stats())
}
