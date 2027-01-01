// runtime_debug_test.go — shape assertions for the v1.0.4 runtime debug
// endpoints (Agent E). The window state/control functions are injected fakes
// here; the real app-layer wiring (tray state machine) is Agent B's job —
// see the wiring contract in runtime_debug.go.
package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// newRuntimeDebugServer builds a server with injected window fakes.
func newRuntimeDebugServer(t *testing.T, state func() (string, bool), control func(string) bool) *Server {
	t.Helper()
	s, err := New(Options{
		Addr:          "127.0.0.1:0",
		WindowState:   state,
		WindowControl: control,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

func TestRuntimeDebugRuntimeShape(t *testing.T) {
	s := newRuntimeDebugServer(t, nil, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/debug/runtime", nil)
	req.RemoteAddr = "127.0.0.1:1" // loopback 门禁端点(契约 R3 §6)
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	for _, key := range []string{"goroutines", "heap_alloc_bytes", "sys_bytes", "num_cgo_calls"} {
		if _, ok := body[key]; !ok {
			t.Errorf("missing field %q", key)
		}
	}
	// Real runtime values must be non-zero / plausible.
	if g, _ := body["goroutines"].(float64); g < 1 {
		t.Errorf("goroutines = %v, want >= 1", body["goroutines"])
	}
	if h, _ := body["heap_alloc_bytes"].(float64); h <= 0 {
		t.Errorf("heap_alloc_bytes = %v, want > 0", body["heap_alloc_bytes"])
	}
	if sy, _ := body["sys_bytes"].(float64); sy <= 0 {
		t.Errorf("sys_bytes = %v, want > 0", body["sys_bytes"])
	}
}

func TestRuntimeDebugWindowPlaceholderWithoutInjection(t *testing.T) {
	s := newRuntimeDebugServer(t, nil, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/debug/window", nil)
	req.RemoteAddr = "127.0.0.1:1"
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	// Placeholder shape: exactly {"state":"unknown"} until app wiring lands.
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if len(body) != 1 || body["state"] != "unknown" {
		t.Errorf("placeholder body = %v, want exactly {state:unknown}", body)
	}
}

func TestRuntimeDebugWindowWithInjection(t *testing.T) {
	s := newRuntimeDebugServer(t, func() (string, bool) { return "hidden", true }, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/debug/window", nil)
	req.RemoteAddr = "127.0.0.1:1"
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if body["state"] != "hidden" || body["minimized"] != true {
		t.Errorf("body = %v, want {state:hidden, minimized:true}", body)
	}
}

func TestRuntimeDebugWindowControl(t *testing.T) {
	var got []string
	s := newRuntimeDebugServer(t, nil, func(action string) bool {
		got = append(got, action)
		return action != "reject-me"
	})
	post := func(body string, remote string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/debug/window", bytes.NewBufferString(body))
		if remote != "" {
			req.RemoteAddr = remote
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Valid actions reach the injected control func and report ok.
	for _, action := range []string{"show", "hide", "toggle"} {
		rec := post(`{"action":"`+action+`"}`, "127.0.0.1:54321")
		if rec.Code != http.StatusOK {
			t.Fatalf("action %s: status = %d, want 200 (body %s)", action, rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if body["ok"] != true || body["action"] != action {
			t.Errorf("action %s: body = %v, want ok=true", action, body)
		}
	}
	if len(got) != 3 || got[0] != "show" || got[1] != "hide" || got[2] != "toggle" {
		t.Errorf("control received %v, want [show hide toggle]", got)
	}

	// Control func returning false surfaces as ok=false (state machine rejected).
	got = nil
	s2 := newRuntimeDebugServer(t, nil, func(string) bool { return false })
	req := httptest.NewRequest(http.MethodPost, "/api/v1/debug/window", bytes.NewBufferString(`{"action":"show"}`))
	req.RemoteAddr = "127.0.0.1:1"
	rec := httptest.NewRecorder()
	s2.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["ok"] != false {
		t.Errorf("body = %v, want ok=false", body)
	}

	// Unknown action / malformed JSON → 400 bad_request.
	rec = post(`{"action":"spin"}`, "127.0.0.1:1")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unknown action: status = %d, want 400", rec.Code)
	}
	rec = post(`not json`, "127.0.0.1:1")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bad JSON: status = %d, want 400", rec.Code)
	}

	// Non-loopback remote → 403 forbidden_remote (same rule as PUT /settings).
	rec = post(`{"action":"show"}`, "192.168.1.50:54321")
	if rec.Code != http.StatusForbidden {
		t.Errorf("remote POST: status = %d, want 403", rec.Code)
	}
	var errBody map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &errBody)
	if errObj, ok := errBody["error"].(map[string]any); !ok || errObj["code"] != "forbidden_remote" {
		t.Errorf("remote POST body = %v, want forbidden_remote code", errBody)
	}

	// Not wired → 501 (loopback so the permission gate passes first).
	s3 := newRuntimeDebugServer(t, nil, nil)
	req3 := httptest.NewRequest(http.MethodPost, "/api/v1/debug/window",
		bytes.NewBufferString(`{"action":"show"}`))
	req3.RemoteAddr = "127.0.0.1:1"
	rec = httptest.NewRecorder()
	s3.Handler().ServeHTTP(rec, req3)
	if rec.Code != http.StatusNotImplemented {
		t.Errorf("unwired POST: status = %d, want 501", rec.Code)
	}
}
