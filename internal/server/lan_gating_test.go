// lan_gating_test.go — 局域网门禁矩阵(契约 R3 §6,发布默认):
// /api/v1/debug/* 全部 loopback-only——回环 200,远程 403
// forbidden_remote;门禁先于占位/501 逻辑。usage/status 的同类门禁在
// api 层(phase5_lan_test.go 覆盖)。
package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

const (
	gateLoopback = "127.0.0.1:54321"
	gateLAN      = "192.168.1.50:54321"
)

// doDebugGate 以指定 RemoteAddr 请求 mux,返回响应记录器。
func doDebugGate(t *testing.T, s *Server, method, target, remote, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, target, nil)
	} else {
		req = httptest.NewRequest(method, target, bytes.NewBufferString(body))
	}
	req.RemoteAddr = remote
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// assertForbiddenRemote 断言 403 + 契约错误形状(code=forbidden_remote)。
func assertForbiddenRemote(t *testing.T, target string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusForbidden {
		t.Errorf("remote %s → %d, want 403 (body %s)", target, rec.Code, rec.Body.String())
		return
	}
	var errBody map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
		t.Errorf("remote %s: invalid JSON: %v", target, err)
		return
	}
	errObj, ok := errBody["error"].(map[string]any)
	if !ok || errObj["code"] != "forbidden_remote" {
		t.Errorf("remote %s body = %v, want forbidden_remote code", target, errBody)
	}
}

// gateEnv 构造全接线的 server(窗口/slowlog 注入桩),供门禁矩阵使用。
func gateEnv(t *testing.T) *Server {
	t.Helper()
	s, err := New(Options{
		Addr:          "127.0.0.1:0",
		WindowState:   func() (string, bool) { return "visible", false },
		WindowControl: func(string) bool { return true },
		SlowLog:       func() any { return map[string]any{"entries": []any{}} },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

func TestDebugGateMatrix(t *testing.T) {
	s := gateEnv(t)

	cases := []struct {
		method string
		target string
		body   string
	}{
		{http.MethodGet, "/api/v1/debug/runtime", ""},
		{http.MethodGet, "/api/v1/debug/window", ""},
		{http.MethodPost, "/api/v1/debug/window", `{"action":"show"}`},
		{http.MethodGet, "/api/v1/debug/sse", ""},
		{http.MethodGet, "/api/v1/debug/slowlog", ""},
	}
	for _, c := range cases {
		// 回环 → 200。
		rec := doDebugGate(t, s, c.method, c.target, gateLoopback, c.body)
		if rec.Code != http.StatusOK {
			t.Errorf("loopback %s %s → %d (%s)", c.method, c.target, rec.Code, rec.Body.String())
		}
		// 远程 → 403 forbidden_remote。
		assertForbiddenRemote(t, c.target, doDebugGate(t, s, c.method, c.target, gateLAN, c.body))
	}
}

func TestDebugGateIPv6LoopbackAllowed(t *testing.T) {
	s := gateEnv(t)
	rec := doDebugGate(t, s, http.MethodGet, "/api/v1/debug/runtime", "[::1]:54321", "")
	if rec.Code != http.StatusOK {
		t.Errorf("IPv6 loopback GET runtime → %d, want 200", rec.Code)
	}
}

// TestDebugGateBeforePlaceholder 钉住门禁顺序:远程 + 未接线 → 403
// (而非 501/占位)——权限判定先于功能可用性。
func TestDebugGateBeforePlaceholder(t *testing.T) {
	s, err := New(Options{Addr: "127.0.0.1:0"}) // 无 WindowState/WindowControl/SlowLog
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	assertForbiddenRemote(t, "/api/v1/debug/slowlog",
		doDebugGate(t, s, http.MethodGet, "/api/v1/debug/slowlog", gateLAN, ""))
	assertForbiddenRemote(t, "/api/v1/debug/window",
		doDebugGate(t, s, http.MethodPost, "/api/v1/debug/window", gateLAN, `{"action":"show"}`))
	// 回环 + 未接线 → 仍是 501/占位(门禁不改变回环语义)。
	if rec := doDebugGate(t, s, http.MethodGet, "/api/v1/debug/slowlog", gateLoopback, ""); rec.Code != http.StatusNotImplemented {
		t.Errorf("loopback unwired slowlog → %d, want 501", rec.Code)
	}
}

// TestDebugStatsGate 钉住 stats 的双重门禁:TOKENMONITOR_DEBUG 控制注册
// (未设 → 404 路径不存在,远程回环同),置位后远程 403、回环 200。
func TestDebugStatsGate(t *testing.T) {
	// 未设环境变量:注册门关闭 → 回环/远程同 404(路径不存在)。
	sOff, err := New(Options{Addr: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, remote := range []string{gateLoopback, gateLAN} {
		rec := doDebugGate(t, sOff, http.MethodGet, "/api/v1/debug/stats", remote, "")
		if rec.Code != http.StatusNotFound {
			t.Errorf("stats without env (%s) → %d, want 404", remote, rec.Code)
		}
	}

	t.Setenv("TOKENMONITOR_DEBUG", "1")
	sOn := gateEnv(t)
	rec := doDebugGate(t, sOn, http.MethodGet, "/api/v1/debug/stats", gateLoopback, "")
	if rec.Code != http.StatusOK {
		t.Errorf("stats loopback with env → %d (%s)", rec.Code, rec.Body.String())
	}
	assertForbiddenRemote(t, "/api/v1/debug/stats",
		doDebugGate(t, sOn, http.MethodGet, "/api/v1/debug/stats", gateLAN, ""))
}
