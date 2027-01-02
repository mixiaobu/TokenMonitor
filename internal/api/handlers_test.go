package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/mock"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// testEnv wires the full handler stack (config + seeded mock DB + collector
// hub) onto a bare mux, mirroring what server.Server does for /api/v1.
type testEnv struct {
	mux *http.ServeMux
	cfg *config.Store
	db  *storage.DB
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	cfg := config.NewStore(t.TempDir())
	if _, err := cfg.Load(); err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	db, err := storage.Open(filepath.Join(t.TempDir(), "mock.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	col := mock.New(db, 42)
	col.Start(context.Background()) // seeds history so usage endpoints have data
	hub := collector.NewCollectorHub(col)
	h := New(Deps{Cfg: cfg, DB: db, Hub: hub})
	mux := http.NewServeMux()
	h.Register(mux)
	return &testEnv{mux: mux, cfg: cfg, db: db}
}

func (e *testEnv) do(t *testing.T, method, target, remoteAddr, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, target, nil)
	} else {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	return w
}

// keysOf decodes a JSON object and returns its top-level keys.
func keysOf(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("decode JSON %q: %v", string(body), err)
	}
	return m
}

func hasKeys(t *testing.T, m map[string]any, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			t.Errorf("response missing key %q (keys: %v)", k, sortedKeys(m))
		}
	}
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestEndpointSmoke checks every contract §1 endpoint: status code and the
// exact top-level JSON shape.
func TestEndpointSmoke(t *testing.T) {
	env := newTestEnv(t)
	cases := []struct {
		target string
		keys   []string
	}{
		{"/api/v1/health", []string{"status", "version", "demo_mode", "server_time", "server_today"}},
		{"/api/v1/overview", []string{"demo_mode", "engine", "today", "live", "usage_started_at", "usage_completeness", "today_gaps"}},
		{"/api/v1/engine/status", []string{"demo_mode", "engine"}},
		{"/api/v1/engine/requests", []string{"demo_mode", "items"}},
		{"/api/v1/engine/throughput?window=5m", []string{"demo_mode", "window", "points"}},
		{"/api/v1/engine/throughput?window=15m", []string{"demo_mode", "window", "points"}},
		{"/api/v1/engine/throughput?window=1h", []string{"demo_mode", "window", "points"}},
		{"/api/v1/usage/summary?range=today", []string{"demo_mode", "summary"}},
		{"/api/v1/usage/summary?range=yesterday", []string{"demo_mode", "summary"}},
		{"/api/v1/usage/summary?range=7d", []string{"demo_mode", "summary"}},
		{"/api/v1/usage/summary?range=30d", []string{"demo_mode", "summary"}},
		{"/api/v1/usage/trend?range=today", []string{"demo_mode", "granularity", "points"}},
		{"/api/v1/usage/trend?range=7d", []string{"demo_mode", "granularity", "points"}},
		{"/api/v1/usage/daily", []string{"demo_mode", "page"}},
		{"/api/v1/usage/requests", []string{"demo_mode", "page", "recorded", "confirmable"}},
		// status 拆分（v1.0.6 §3）：公开脱敏面 + loopback 诊断面。
		{"/api/v1/usage/status", []string{"demo_mode", "completeness", "first_recorded_at", "retention", "today_gaps", "recent_gaps", "daily_gaps", "counts", "collector"}},
		{"/api/v1/usage/diagnostics", []string{"data_dir", "monitor_db", "mock_db", "demo_mode", "schema_version", "collector", "first_recorded_at", "retention", "recent_gaps", "engine", "channel_a", "channel_b", "completeness", "reconciliation"}},
		{"/api/v1/usage/hourly", []string{"demo_mode", "date", "buckets"}},
		{"/api/v1/system", []string{"demo_mode", "system"}},
		{"/api/v1/system/history?metric=gpu_util&window=15m&gpu=0", []string{"demo_mode", "metric", "window", "gpu", "points"}},
		{"/api/v1/settings", []string{"settings"}},
		{"/api/v1/settings/network", []string{"demo_mode", "network", "fetched_at", "refreshing"}},
	}
	for _, c := range cases {
		w := env.do(t, http.MethodGet, c.target, "127.0.0.1:1234", "")
		if w.Code != http.StatusOK {
			t.Errorf("GET %s → %d (%s)", c.target, w.Code, w.Body.String())
			continue
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("GET %s → Content-Type %q", c.target, ct)
		}
		hasKeys(t, keysOf(t, w.Body.Bytes()), c.keys...)
	}
}

// TestNestedShapes checks the contract §0 field names inside nested objects.
func TestNestedShapes(t *testing.T) {
	env := newTestEnv(t)

	// overview.engine / overview.today / overview.live
	w := env.do(t, http.MethodGet, "/api/v1/overview", "127.0.0.1:1", "")
	m := keysOf(t, w.Body.Bytes())
	eng := m["engine"].(map[string]any)
	hasKeys(t, eng, "online", "name", "model", "version", "max_context", "uptime_s",
		"started_at", "concurrency", "kv", "offline_since", "last_error")
	today := m["today"].(map[string]any)
	hasKeys(t, today, "total_tokens", "input_tokens", "output_tokens", "cached_tokens",
		"request_count", "avg_decode_tok_s")
	live := m["live"].(map[string]any)
	hasKeys(t, live, "state", "decode_tok_s", "prefill_tok_s")

	// summary fields
	w = env.do(t, http.MethodGet, "/api/v1/usage/summary?range=7d", "127.0.0.1:1", "")
	sum := keysOf(t, w.Body.Bytes())["summary"].(map[string]any)
	hasKeys(t, sum, "range", "from", "to", "total_tokens", "input_tokens", "output_tokens",
		"cached_tokens", "request_count", "daily_avg_tokens", "avg_decode_tok_s")
	if sum["range"] != "7d" {
		t.Errorf("summary.range = %v, want 7d", sum["range"])
	}

	// trend points
	w = env.do(t, http.MethodGet, "/api/v1/usage/trend?range=today", "127.0.0.1:1", "")
	tm := keysOf(t, w.Body.Bytes())
	if tm["granularity"] != "hour" {
		t.Errorf("today trend granularity = %v, want hour", tm["granularity"])
	}
	pts := tm["points"].([]any)
	if len(pts) == 0 {
		t.Fatalf("today trend points empty")
	}
	hasKeys(t, pts[0].(map[string]any), "ts", "input_tokens", "output_tokens",
		"cached_tokens", "total_tokens", "requests")

	// paged shapes
	w = env.do(t, http.MethodGet, "/api/v1/usage/daily?page=1&page_size=5", "127.0.0.1:1", "")
	page := keysOf(t, w.Body.Bytes())["page"].(map[string]any)
	hasKeys(t, page, "items", "total", "page", "page_size")
	items := page["items"].([]any)
	if len(items) > 0 {
		hasKeys(t, items[0].(map[string]any), "date", "input_tokens", "output_tokens",
			"total_tokens", "requests", "avg_decode_tok_s")
	}
	w = env.do(t, http.MethodGet, "/api/v1/usage/requests?page=1&page_size=5", "127.0.0.1:1", "")
	page = keysOf(t, w.Body.Bytes())["page"].(map[string]any)
	items = page["items"].([]any)
	if len(items) == 0 {
		t.Fatalf("usage/requests: seeded history should have rows")
	}
	hasKeys(t, items[0].(map[string]any), "id", "started_at", "model", "status",
		"input_tokens", "output_tokens", "cached_tokens", "total_tokens", "duration_ms", "decode_tok_s")

	// system shape
	w = env.do(t, http.MethodGet, "/api/v1/system", "127.0.0.1:1", "")
	sys := keysOf(t, w.Body.Bytes())["system"].(map[string]any)
	hasKeys(t, sys, "gpus", "cpu", "mem", "collected_at")
	gpus := sys["gpus"].([]any)
	if len(gpus) != 2 {
		t.Errorf("mock should report 2 GPUs, got %d", len(gpus))
	} else {
		hasKeys(t, gpus[0].(map[string]any), "index", "name", "util", "mem_used_mb", "mem_total_mb",
			"temp_c", "core_clock_mhz", "mem_clock_mhz", "fan_percent", "power_w")
		// GPU0 (V100): fan_percent is permanently null (Phase 1.5 §7 — V100 fan not simulated).
		g0 := gpus[0].(map[string]any)
		if g0["fan_percent"] != nil {
			t.Errorf("GPU0 fan_percent must be null: %v", g0["fan_percent"])
		}
		// GPU1 (T400): fan_percent and power_w are always null (contract).
		g1 := gpus[1].(map[string]any)
		if g1["fan_percent"] != nil || g1["power_w"] != nil {
			t.Errorf("GPU1 fan_percent/power_w must be null: %v / %v", g1["fan_percent"], g1["power_w"])
		}
	}
	hasKeys(t, sys["cpu"].(map[string]any), "name", "cores", "threads", "percent")
	hasKeys(t, sys["mem"].(map[string]any), "total_mb", "used_mb", "available_mb", "percent")

	// settings shape (masked key, never the raw key)
	w = env.do(t, http.MethodGet, "/api/v1/settings", "127.0.0.1:1", "")
	set := keysOf(t, w.Body.Bytes())["settings"].(map[string]any)
	hasKeys(t, set, "demo_mode", "engine", "collection", "network", "appearance", "about")
	engSet := set["engine"].(map[string]any)
	hasKeys(t, engSet, "type", "base_url", "api_key_set", "api_key_masked")
	if _, leak := engSet["api_key"]; leak {
		t.Errorf("settings leaked raw api_key field")
	}
	// phase 1.5 §8: structured network addresses (kind/url/label/iface).
	netSet := set["network"].(map[string]any)
	addrs, ok := netSet["addresses"].([]any)
	if !ok || len(addrs) == 0 {
		t.Errorf("settings.network.addresses missing or empty")
	} else {
		a0, isMap := addrs[0].(map[string]any)
		if !isMap {
			t.Fatalf("network.addresses[0] not an object: %v", addrs[0])
		}
		hasKeys(t, a0, "kind", "address", "url", "label", "iface", "virtual")
	}
	if _, ok := netSet["recommended"]; !ok {
		t.Errorf("settings.network.recommended key missing")
	}
}

// TestBadRequestValidation checks 400 + the contract error envelope for every
// invalid-parameter case.
func TestBadRequestValidation(t *testing.T) {
	env := newTestEnv(t)
	cases := []struct {
		target string
		code   string
	}{
		{"/api/v1/engine/throughput?window=2h", CodeBadRequest},
		{"/api/v1/usage/summary?range=year", CodeBadRequest},
		{"/api/v1/usage/summary", CodeBadRequest}, // missing range
		{"/api/v1/usage/summary?range=custom", CodeBadRequest},
		{"/api/v1/usage/summary?range=custom&from=2026-13-01&to=2026-12-01", CodeBadRequest},
		{"/api/v1/usage/summary?range=custom&from=2026-12-05&to=2026-12-01", CodeBadRequest},
		{"/api/v1/usage/trend?range=7d&granularity=hour", CodeBadRequest},
		{"/api/v1/usage/trend?range=7d&granularity=week", CodeBadRequest},
		{"/api/v1/usage/daily?from=2026-12-05&to=2026-12-01", CodeBadRequest},
		{"/api/v1/usage/daily?page=0", CodeBadRequest},
		{"/api/v1/usage/daily?page_size=101", CodeBadRequest},
		{"/api/v1/usage/daily?sort=bogus", CodeBadRequest},
		{"/api/v1/usage/daily?order=sideways", CodeBadRequest},
		{"/api/v1/usage/requests?sort=bogus", CodeBadRequest},
		{"/api/v1/usage/requests?page=abc", CodeBadRequest},
		{"/api/v1/usage/hourly?date=bogus", CodeBadRequest},
		{"/api/v1/usage/hourly?date=2026-13-01", CodeBadRequest},
		{"/api/v1/system/history?metric=bogus", CodeBadRequest},
		{"/api/v1/system/history?window=2h", CodeBadRequest},
		{"/api/v1/system/history?gpu=5", CodeBadRequest},
	}
	for _, c := range cases {
		w := env.do(t, http.MethodGet, c.target, "127.0.0.1:1", "")
		if w.Code != http.StatusBadRequest {
			t.Errorf("GET %s → %d, want 400 (%s)", c.target, w.Code, w.Body.String())
			continue
		}
		m := keysOf(t, w.Body.Bytes())
		errObj, ok := m["error"].(map[string]any)
		if !ok {
			t.Errorf("GET %s → body lacks error envelope: %s", c.target, w.Body.String())
			continue
		}
		hasKeys(t, errObj, "code", "message")
		if errObj["code"] != c.code {
			t.Errorf("GET %s → error.code = %v, want %q", c.target, errObj["code"], c.code)
		}
		if msg, _ := errObj["message"].(string); msg == "" {
			t.Errorf("GET %s → empty error message", c.target)
		}
	}
}

// TestPutSettingsPermissions checks the contract §1 PUT /api/v1/settings rule:
// loopback clients may write everything; remote clients may only patch
// appearance.theme (anything else → 403 forbidden_remote).
func TestPutSettingsPermissions(t *testing.T) {
	env := newTestEnv(t)
	const loop = "127.0.0.1:54321"
	const loop6 = "[::1]:54321"
	const remote = "192.168.1.23:54321"

	type putCase struct {
		remote string
		body   string
		want   int
		code   string
	}
	cases := []putCase{
		// Loopback: everything allowed.
		{loop, `{"collection":{"request_retention_days":45}}`, http.StatusOK, ""},
		{loop, `{"network":{"port":9292}}`, http.StatusOK, ""},
		{loop, `{"appearance":{"theme":"dark"}}`, http.StatusOK, ""},
		{loop, `{"desktop":{"close_to_tray":false}}`, http.StatusOK, ""},
		{loop, `{"engine":{"base_url":"http://127.0.0.1:9091","api_key":"***"}}`, http.StatusOK, ""},
		// IPv6 loopback counts as loopback.
		{loop6, `{"appearance":{"theme":"light"}}`, http.StatusOK, ""},
		// Remote: theme-only patches allowed.
		{remote, `{"appearance":{"theme":"dark"}}`, http.StatusOK, ""},
		// Remote: anything else forbidden.
		{remote, `{"collection":{"request_retention_days":45}}`, http.StatusForbidden, CodeForbiddenRemote},
		{remote, `{"network":{"port":9292}}`, http.StatusForbidden, CodeForbiddenRemote},
		{remote, `{"engine":{"base_url":"http://example.com"}}`, http.StatusForbidden, CodeForbiddenRemote},
		{remote, `{"desktop":{"close_to_tray":false,"start_minimized":true}}`, http.StatusForbidden, CodeForbiddenRemote},
		{remote, `{"appearance":{"theme":"dark"},"desktop":{"start_minimized":true}}`, http.StatusForbidden, CodeForbiddenRemote},
		{remote, `{"appearance":{"theme":"dark"},"collection":{"engine_interval_ms":500}}`, http.StatusForbidden, CodeForbiddenRemote},
		{remote, `{}`, http.StatusForbidden, CodeForbiddenRemote},
	}
	for i, c := range cases {
		w := env.do(t, http.MethodPut, "/api/v1/settings", c.remote, c.body)
		if w.Code != c.want {
			t.Errorf("case %d PUT %s from %s → %d, want %d (%s)", i, c.body, c.remote, w.Code, c.want, w.Body.String())
			continue
		}
		if c.want == http.StatusForbidden {
			m := keysOf(t, w.Body.Bytes())
			errObj, ok := m["error"].(map[string]any)
			if !ok || errObj["code"] != c.code {
				t.Errorf("case %d: want error envelope with code %q, got %s", i, c.code, w.Body.String())
			}
		}
	}

	// Successful loopback writes actually persist + shape the response.
	w := env.do(t, http.MethodPut, "/api/v1/settings", loop, `{"network":{"port":9393}}`)
	m := keysOf(t, w.Body.Bytes())
	hasKeys(t, m, "settings", "restart_required", "note")
	if restart, _ := m["restart_required"].(bool); !restart {
		t.Errorf("port change must set restart_required=true")
	}
	if note, _ := m["note"].(string); note == "" {
		t.Errorf("restart_required must carry a note")
	}
	set := m["settings"].(map[string]any)
	if port := set["network"].(map[string]any)["port"]; port != float64(9393) {
		t.Errorf("settings.network.port = %v, want 9393", port)
	}
	// Theme-only patch does not require a restart.
	w = env.do(t, http.MethodPut, "/api/v1/settings", loop, `{"appearance":{"theme":"dark"}}`)
	m = keysOf(t, w.Body.Bytes())
	if restart, _ := m["restart_required"].(bool); restart {
		t.Errorf("theme patch must not set restart_required")
	}

	// Desktop 行为补丁:回环写入即生效,响应回显 desktop 块;远程 GET 可见
	// (只读无害),但远程 PUT desktop 已被上方用例拒绝。
	w = env.do(t, http.MethodPut, "/api/v1/settings", loop, `{"desktop":{"close_to_tray":false,"start_minimized":true}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("desktop PUT → %d (%s)", w.Code, w.Body.String())
	}
	m = keysOf(t, w.Body.Bytes())
	set = m["settings"].(map[string]any)
	desk, ok := set["desktop"].(map[string]any)
	if !ok {
		t.Fatalf("settings response missing desktop block: %s", w.Body.String())
	}
	if v, _ := desk["close_to_tray"].(bool); v {
		t.Errorf("settings.desktop.close_to_tray = %v, want false", v)
	}
	if v, _ := desk["start_minimized"].(bool); !v {
		t.Errorf("settings.desktop.start_minimized = %v, want true", v)
	}
	w = env.do(t, http.MethodGet, "/api/v1/settings", remote, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET settings from remote → %d", w.Code)
	}
	m = keysOf(t, w.Body.Bytes())
	set = m["settings"].(map[string]any)
	if _, ok := set["desktop"].(map[string]any); !ok {
		t.Errorf("GET /settings from remote missing desktop block: %s", w.Body.String())
	}

	// Invalid values → 400 config_invalid (loopback).
	w = env.do(t, http.MethodPut, "/api/v1/settings", loop, `{"network":{"port":80}}`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("port 80 → %d, want 400", w.Code)
	} else {
		errObj := keysOf(t, w.Body.Bytes())["error"].(map[string]any)
		if errObj["code"] != CodeConfigInvalid {
			t.Errorf("error.code = %v, want %q", errObj["code"], CodeConfigInvalid)
		}
	}
	// Malformed JSON → 400 bad_request.
	w = env.do(t, http.MethodPut, "/api/v1/settings", loop, `{"appearance":`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("malformed JSON → %d, want 400", w.Code)
	}
}

// TestEngineTestEndpointDemo checks POST /api/v1/engine/test in demo mode:
// the phase-1 behaviour is kept — probe <base_url>/health only, demo notice,
// never an inference request. NOTE: the probe target is always a test-local
// server or a closed port — never the real engine on 9091.
func TestEngineTestEndpointDemo(t *testing.T) {
	env := newTestEnv(t)
	// Demo mode must be enabled explicitly — the default is real Basalt mode.
	w := env.do(t, http.MethodPut, "/api/v1/settings", "127.0.0.1:1", `{"demo_mode":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT settings demo_mode=true → %d (%s)", w.Code, w.Body.String())
	}

	// A fake engine that answers /health.
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","model":"Qwen4-35B","version":"0.10.0"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer fake.Close()

	w = env.do(t, http.MethodPost, "/api/v1/engine/test", "127.0.0.1:1",
		`{"base_url":"`+fake.URL+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("engine/test → %d (%s)", w.Code, w.Body.String())
	}
	m := keysOf(t, w.Body.Bytes())
	hasKeys(t, m, "ok", "reachable", "demo_mode", "message", "detail")
	if ok, _ := m["ok"].(bool); !ok {
		t.Errorf("reachable fake engine → ok=false")
	}
	if reach, _ := m["reachable"].(bool); !reach {
		t.Errorf("reachable fake engine → reachable=false")
	}
	if demo, _ := m["demo_mode"].(bool); !demo {
		t.Errorf("demo mode must report demo_mode=true")
	}
	detail, _ := m["detail"].(map[string]any)
	if detail == nil || detail["status"] != "ok" || detail["model"] != "Qwen4-35B" {
		t.Errorf("detail = %v, want status/model from fake engine", m["detail"])
	}
	// Demo mode probes /health only: no capability list.
	if detail != nil {
		if caps, present := detail["capabilities"]; present && caps != nil {
			t.Errorf("demo mode must omit capabilities, got %v", caps)
		}
	}

	// Unreachable address → ok=false, reachable=false, demo message.
	closedPort := closedLocalPort(t)
	w = env.do(t, http.MethodPost, "/api/v1/engine/test", "127.0.0.1:1",
		`{"base_url":"http://127.0.0.1:`+closedPort+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("engine/test unreachable → %d", w.Code)
	}
	m = keysOf(t, w.Body.Bytes())
	if ok, _ := m["ok"].(bool); ok {
		t.Errorf("unreachable engine → ok=true")
	}
	if reach, _ := m["reachable"].(bool); reach {
		t.Errorf("unreachable engine → reachable=true")
	}
	if msg, _ := m["message"].(string); !strings.Contains(msg, "演示模式") {
		t.Errorf("message should mention demo mode: %q", msg)
	}

	// Invalid base_url → 400 config_invalid.
	w = env.do(t, http.MethodPost, "/api/v1/engine/test", "127.0.0.1:1", `{"base_url":"not a url"}`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("invalid base_url → %d, want 400", w.Code)
	}
}

// fakeBasaltEngine serves contract-shaped Basalt monitoring endpoints.
// Per-path overrides replace the default handler. Test-local only — never
// touches the real engine on 9091.
func fakeBasaltEngine(t *testing.T, overrides map[string]http.HandlerFunc) *httptest.Server {
	t.Helper()
	jsonOK := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		}
	}
	defaults := map[string]http.HandlerFunc{
		"/health": jsonOK(`{"status":"ok","model":"test-model","version":"0.10.0"}`),
		"/v1/models": jsonOK(
			`{"object":"list","data":[{"id":"test-model","object":"model"}]}`),
		"/metrics": jsonOK(`{"engine":{"version":"0.10.0","lapilli":"lapilli-0.10.0"},` +
			`"totals":{"input_tokens":100,"output_tokens":50},"live":{"generated":12}}`),
		"/slots":     jsonOK(`[{"id":0,"is_processing":false,"state":"idle"}]`),
		"/v1/status": jsonOK(`{"status":"ok","uptime_s":123}`),
		"/props":     jsonOK(`{"basalt":{"version":"0.10.0"},"build_info":{"version":"0.10.0"}}`),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fn, ok := overrides[r.URL.Path]; ok {
			fn(w, r)
			return
		}
		if fn, ok := defaults[r.URL.Path]; ok {
			fn(w, r)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestEngineTestEndpointReal checks the phase-2 probe sequence in real mode
// (demo_mode=false, the default): capability detection, failure classification
// and message wording per contract §5/§6. All targets are test-local.
func TestEngineTestEndpointReal(t *testing.T) {
	env := newTestEnv(t)
	post := func(baseURL string) map[string]any {
		t.Helper()
		w := env.do(t, http.MethodPost, "/api/v1/engine/test", "127.0.0.1:1",
			`{"base_url":"`+baseURL+`"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("engine/test → %d (%s)", w.Code, w.Body.String())
		}
		return keysOf(t, w.Body.Bytes())
	}

	t.Run("full success", func(t *testing.T) {
		srv := fakeBasaltEngine(t, nil)
		m := post(srv.URL)
		hasKeys(t, m, "ok", "reachable", "demo_mode", "message", "detail")
		if ok, _ := m["ok"].(bool); !ok {
			t.Errorf("full fake engine → ok=false (message: %v)", m["message"])
		}
		if reach, _ := m["reachable"].(bool); !reach {
			t.Errorf("full fake engine → reachable=false")
		}
		if demo, _ := m["demo_mode"].(bool); demo {
			t.Errorf("real mode must report demo_mode=false")
		}
		detail, _ := m["detail"].(map[string]any)
		if detail == nil || detail["status"] != "ok" || detail["model"] != "test-model" {
			t.Fatalf("detail = %v", m["detail"])
		}
		if detail["version"] != "0.10.0" {
			t.Errorf("version = %v, want 0.10.0 (§9.7 props basalt.version)", detail["version"])
		}
		caps, _ := detail["capabilities"].([]any)
		want := map[string]bool{
			"health": true, "models": true, "metrics": true,
			"slots": true, "status": true, "props": true,
		}
		if len(caps) != len(want) {
			t.Fatalf("capabilities = %v, want all six", caps)
		}
		for _, c := range caps {
			s, _ := c.(string)
			if !want[s] {
				t.Errorf("unexpected capability %v", c)
			}
			delete(want, s)
		}
		if len(want) != 0 {
			t.Errorf("missing capabilities: %v", want)
		}
		msg, _ := m["message"].(string)
		if !strings.Contains(msg, "连接成功") ||
			!strings.Contains(msg, "已识别实时指标和推理槽位") {
			t.Errorf("message = %q", msg)
		}
	})

	t.Run("auth failure on capability endpoints", func(t *testing.T) {
		// Engine requires "Bearer test-key" everywhere except /health.
		guard := func(next http.HandlerFunc) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer test-key" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				next(w, r)
			}
		}
		jsonOK := func(body string) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
			}
		}
		srv := fakeBasaltEngine(t, map[string]http.HandlerFunc{
			"/v1/models": guard(jsonOK(`{"data":[{"id":"test-model"}]}`)),
			"/metrics":   guard(jsonOK(`{"engine":{"version":"0.10.0"},"totals":{}}`)),
			"/slots":     guard(jsonOK(`[]`)),
			"/v1/status": guard(jsonOK(`{"status":"ok"}`)),
			"/props":     guard(jsonOK(`{"basalt":{"version":"0.10.0"}}`)),
		})
		// Configure the WRONG key → capability probes get 401.
		w := env.do(t, http.MethodPut, "/api/v1/settings", "127.0.0.1:1",
			`{"engine":{"api_key":"wrong-key"}}`)
		if w.Code != http.StatusOK {
			t.Fatalf("PUT settings api_key → %d (%s)", w.Code, w.Body.String())
		}
		t.Cleanup(func() {
			// Restore: clear the key so other subtests see a clean config.
			_ = env.do(t, http.MethodPut, "/api/v1/settings", "127.0.0.1:1",
				`{"engine":{"api_key":""}}`)
		})

		m := post(srv.URL)
		// /health is auth-exempt → health gate passes, ok=true.
		if ok, _ := m["ok"].(bool); !ok {
			t.Errorf("health exempt from auth → ok=false (message: %v)", m["message"])
		}
		msg, _ := m["message"].(string)
		if !strings.Contains(msg, "认证失败") {
			t.Errorf("message should classify auth failure: %q", msg)
		}
		detail, _ := m["detail"].(map[string]any)
		caps, _ := detail["capabilities"].([]any)
		if len(caps) != 1 || caps[0] != "health" {
			t.Errorf("capabilities = %v, want [health]", caps)
		}
	})

	t.Run("partial: metrics serves HTML", func(t *testing.T) {
		srv := fakeBasaltEngine(t, map[string]http.HandlerFunc{
			"/metrics": func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte("<html><body>not json</body></html>"))
			},
		})
		m := post(srv.URL)
		if ok, _ := m["ok"].(bool); !ok {
			t.Errorf("health ok → ok=false (message: %v)", m["message"])
		}
		msg, _ := m["message"].(string)
		if !strings.Contains(msg, "部分功能不可用") || !strings.Contains(msg, "实时指标") {
			t.Errorf("message should list unavailable features: %q", msg)
		}
		detail, _ := m["detail"].(map[string]any)
		caps, _ := detail["capabilities"].([]any)
		for _, c := range caps {
			if c == "metrics" {
				t.Errorf("metrics must not be listed as a capability: %v", caps)
			}
		}
	})

	t.Run("unreachable → network", func(t *testing.T) {
		closedPort := closedLocalPort(t)
		m := post("http://127.0.0.1:" + closedPort)
		if ok, _ := m["ok"].(bool); ok {
			t.Errorf("unreachable engine → ok=true")
		}
		if reach, _ := m["reachable"].(bool); reach {
			t.Errorf("unreachable engine → reachable=true")
		}
		if msg, _ := m["message"].(string); !strings.Contains(msg, "网络不可达") {
			t.Errorf("message should classify network failure: %q", msg)
		}
	})

	t.Run("starting → not ready", func(t *testing.T) {
		srv := fakeBasaltEngine(t, map[string]http.HandlerFunc{
			"/health": func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"status":"starting"}`))
			},
		})
		m := post(srv.URL)
		if ok, _ := m["ok"].(bool); ok {
			t.Errorf("starting engine → ok=true")
		}
		if reach, _ := m["reachable"].(bool); !reach {
			t.Errorf("starting engine responded → reachable=false")
		}
		if msg, _ := m["message"].(string); !strings.Contains(msg, "尚未就绪") {
			t.Errorf("message should say not ready: %q", msg)
		}
	})
}

// closedLocalPort binds then releases a loopback port; connecting to it is
// refused (nothing listens).
func closedLocalPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return itoa(port)
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

// TestUsageStatusAndHourly covers the two Phase 3 usage endpoints (freeze doc
// §6.2). The test env is real-mode by default (config.DemoMode=false, the
// default) but wires a MOCK collector, so demo_mode/collector.mode follow the
// config flag while the collector-side state (connected, last_poll_at) comes
// from the mock's AccountingStatus. The mock implements AccountingStatus but
// NOT EngineCumulative, so engine must be null in both modes.
func TestUsageStatusAndHourly(t *testing.T) {
	env := newTestEnv(t)

	// status 拆分（v1.0.6 §3）：公开面 + loopback 诊断面分别钉形状。
	t.Run("usage/status real-mode public shape", func(t *testing.T) {
		w := env.do(t, http.MethodGet, "/api/v1/usage/status", "127.0.0.1:1", "")
		if w.Code != http.StatusOK {
			t.Fatalf("usage/status → %d (%s)", w.Code, w.Body.String())
		}
		var resp UsageStatusPublicResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.DemoMode {
			t.Errorf("demo_mode = true, want false (test env default config is real-mode)")
		}
		if resp.Collector.Mode != "real" {
			t.Errorf("collector.mode = %q, want real", resp.Collector.Mode)
		}
		if resp.RecentGaps == nil {
			t.Errorf("recent_gaps = null, want [] (never null)")
		}
		if resp.TodayGaps == nil {
			t.Errorf("today_gaps = null, want [] (never null)")
		}
		if resp.DailyGaps == nil {
			t.Errorf("daily_gaps = null, want [] (never null)")
		}
		if resp.FirstRecordedAt <= 0 {
			t.Errorf("first_recorded_at = %d, want > 0 (mock seeds history)", resp.FirstRecordedAt)
		}
		if resp.Retention.RequestDays <= 0 || resp.Retention.HistoryDays <= 0 {
			t.Errorf("retention = %+v, want positive day counts", resp.Retention)
		}
		// Collector-side state overlaid from the mock's AccountingStatus.
		if resp.Collector.LastPollAt <= 0 {
			t.Errorf("collector.last_poll_at = %d, want > 0 (mock has ticked)", resp.Collector.LastPollAt)
		}
		// 公开面不含内部字段（契约 §3 脱敏）。
		body := w.Body.String()
		for _, leaked := range []string{"data_dir", "schema_version", "channel_a", "reconciliation"} {
			if strings.Contains(body, "\""+leaked+"\"") {
				t.Errorf("usage/status 泄漏内部字段 %q（应在 diagnostics）", leaked)
			}
		}
	})

	t.Run("usage/diagnostics real-mode internal shape", func(t *testing.T) {
		w := env.do(t, http.MethodGet, "/api/v1/usage/diagnostics", "127.0.0.1:1", "")
		if w.Code != http.StatusOK {
			t.Fatalf("usage/diagnostics → %d (%s)", w.Code, w.Body.String())
		}
		var resp model.UsageStatusResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Engine != nil {
			t.Errorf("engine = %+v, want null (mock collector has no engine cumulative)", resp.Engine)
		}
		if resp.SchemaVersion != 3 {
			t.Errorf("schema_version = %d, want 3 (PHASE3.5 v3 schema)", resp.SchemaVersion)
		}
	})

	t.Run("usage/status demo-mode shape", func(t *testing.T) {
		// Flip the data source to demo; the config-driven demo_mode/collector.mode
		// must follow, while the (still mock) collector supplies the state fields.
		tr := true
		if _, _, err := env.cfg.ApplyPatch(model.SettingsPatch{DemoMode: &tr}); err != nil {
			t.Fatalf("ApplyPatch demo_mode: %v", err)
		}
		w := env.do(t, http.MethodGet, "/api/v1/usage/status", "127.0.0.1:1", "")
		if w.Code != http.StatusOK {
			t.Fatalf("usage/status → %d (%s)", w.Code, w.Body.String())
		}
		var resp UsageStatusPublicResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if !resp.DemoMode {
			t.Errorf("demo_mode = false, want true after demo_mode patch")
		}
		if resp.Collector.Mode != "demo" {
			t.Errorf("collector.mode = %q, want demo", resp.Collector.Mode)
		}
		// 引擎累计块在诊断面：mock 无 EngineCumulative → engine 恒 null。
		dw := env.do(t, http.MethodGet, "/api/v1/usage/diagnostics", "127.0.0.1:1", "")
		if dw.Code != http.StatusOK {
			t.Fatalf("usage/diagnostics → %d (%s)", dw.Code, dw.Body.String())
		}
		var dresp model.UsageStatusResponse
		if err := json.Unmarshal(dw.Body.Bytes(), &dresp); err != nil {
			t.Fatalf("decode diagnostics: %v", err)
		}
		if dresp.Engine != nil {
			t.Errorf("engine = %+v, want null (mock collector has no engine cumulative)", dresp.Engine)
		}
	})

	t.Run("usage/hourly seeded day returns 24 buckets", func(t *testing.T) {
		yday := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
		w := env.do(t, http.MethodGet, "/api/v1/usage/hourly?date="+yday, "127.0.0.1:1", "")
		if w.Code != http.StatusOK {
			t.Fatalf("usage/hourly → %d (%s)", w.Code, w.Body.String())
		}
		var resp usageHourlyResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Date != yday {
			t.Errorf("date = %q, want %q", resp.Date, yday)
		}
		if len(resp.Buckets) != 24 {
			t.Fatalf("buckets = %d, want 24 (a seeded day is fully refreshed)", len(resp.Buckets))
		}
		// Buckets must be ordered by hour and carry the requested day.
		for i, b := range resp.Buckets {
			if b.Hour != i {
				t.Errorf("bucket[%d].hour = %d, want %d", i, b.Hour, i)
			}
			if b.Day != yday {
				t.Errorf("bucket[%d].day = %q, want %q", i, b.Day, yday)
			}
		}
		// At least one bucket must carry requests (the seed spans the day).
		var totalReqs int64
		for _, b := range resp.Buckets {
			totalReqs += b.Requests
		}
		if totalReqs <= 0 {
			t.Errorf("total requests across buckets = %d, want > 0", totalReqs)
		}
	})

	t.Run("usage/hourly missing date defaults to today", func(t *testing.T) {
		today := time.Now().Format("2006-01-02")
		w := env.do(t, http.MethodGet, "/api/v1/usage/hourly", "127.0.0.1:1", "")
		if w.Code != http.StatusOK {
			t.Fatalf("usage/hourly → %d (%s)", w.Code, w.Body.String())
		}
		var resp usageHourlyResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Date != today {
			t.Errorf("date = %q, want today %q", resp.Date, today)
		}
	})

	t.Run("usage/hourly unobserved day is empty not fabricated", func(t *testing.T) {
		w := env.do(t, http.MethodGet, "/api/v1/usage/hourly?date=2020-01-01", "127.0.0.1:1", "")
		if w.Code != http.StatusOK {
			t.Fatalf("usage/hourly → %d (%s)", w.Code, w.Body.String())
		}
		var resp usageHourlyResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Buckets) != 0 {
			t.Errorf("buckets = %d for an unobserved day, want 0 (never fabricate zeros)", len(resp.Buckets))
		}
	})
}

// ---------------------------------------------------------------------------
// Phase 3 API-level accounting invariants (freeze doc §6.3 I1–I5) and
// usage/requests filtering / paging (freeze doc §9).
// ---------------------------------------------------------------------------

// newTestEnvOnPath builds a test env backed by the SQLite file at dbPath, so a
// test can close and re-open the same file to simulate a monitor restart.
func newTestEnvOnPath(t *testing.T, dbPath string) *testEnv {
	t.Helper()
	cfg := config.NewStore(t.TempDir())
	if _, err := cfg.Load(); err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	db, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("storage.Open(%s): %v", dbPath, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	col := mock.New(db, 42)
	col.Start(context.Background())
	hub := collector.NewCollectorHub(col)
	h := New(Deps{Cfg: cfg, DB: db, Hub: hub})
	mux := http.NewServeMux()
	h.Register(mux)
	return &testEnv{mux: mux, cfg: cfg, db: db}
}

func (e *testEnv) getSummary(t *testing.T, rng string) model.UsageSummary {
	t.Helper()
	w := e.do(t, http.MethodGet, "/api/v1/usage/summary?range="+rng, "127.0.0.1:1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("summary(%s) → %d %s", rng, w.Code, w.Body.String())
	}
	var body struct {
		Summary model.UsageSummary `json:"summary"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	return body.Summary
}

func (e *testEnv) getRequestsPage(t *testing.T, target string) model.Paged[model.RequestLogItem] {
	t.Helper()
	w := e.do(t, http.MethodGet, target, "127.0.0.1:1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s → %d %s", target, w.Code, w.Body.String())
	}
	var body struct {
		Page model.Paged[model.RequestLogItem] `json:"page"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", target, err)
	}
	return body.Page
}

func (e *testEnv) getDailyPage(t *testing.T, target string) model.Paged[model.DailyStat] {
	t.Helper()
	w := e.do(t, http.MethodGet, target, "127.0.0.1:1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s → %d %s", target, w.Code, w.Body.String())
	}
	var body struct {
		Page model.Paged[model.DailyStat] `json:"page"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", target, err)
	}
	return body.Page
}

func (e *testEnv) getHourlyBuckets(t *testing.T, date string) []model.HourlyBucket {
	t.Helper()
	target := "/api/v1/usage/hourly"
	if date != "" {
		target += "?date=" + date
	}
	w := e.do(t, http.MethodGet, target, "127.0.0.1:1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s → %d %s", target, w.Code, w.Body.String())
	}
	var body usageHourlyResponse
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", target, err)
	}
	return body.Buckets
}

func f64EqPtr(a, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// TestUsageInvariantsI1ToI4 checks the API-level accounting invariants
// (freeze doc §6.3) against the seeded mock history:
//
//	I1 overview.today == usage/summary?range=today (same Aggregate).
//	I2 Σ daily == Σ hourly == summary (same-transaction recompute).
//	I3 summary.request_count == request_log rows in range (all terminal states).
//	I4 summary.avg_decode_tok_s == 持久聚合口径（usage_hourly Σoutput/Σdecode_ms，
//	   v1.0.5 契约 §7.3 来源统一后的权威定义）。
func TestUsageInvariantsI1ToI4(t *testing.T) {
	env := newTestEnv(t)
	today := time.Now().Format("2006-01-02")

	sumToday := env.getSummary(t, "today")

	// I1: overview.today == summary(today).
	w := env.do(t, http.MethodGet, "/api/v1/overview", "127.0.0.1:1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("overview → %d", w.Code)
	}
	var ov struct {
		Today model.TodayStats `json:"today"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	if ov.Today.TotalTokens != sumToday.TotalTokens || ov.Today.InputTokens != sumToday.InputTokens ||
		ov.Today.OutputTokens != sumToday.OutputTokens || ov.Today.CachedTokens != sumToday.CachedTokens ||
		ov.Today.RequestCount != sumToday.RequestCount || !f64EqPtr(ov.Today.AvgDecodeTokS, sumToday.AvgDecodeTokS) {
		t.Errorf("I1: overview.today %+v != summary(today) %+v", ov.Today, sumToday)
	}

	// I3: summary(today).request_count == requests page total (today).
	reqs := env.getRequestsPage(t, "/api/v1/usage/requests?from="+today+"&to="+today+"&page=1&page_size=100")
	if reqs.Total != sumToday.RequestCount {
		t.Errorf("I3: requests page total %d != summary.request_count %d", reqs.Total, sumToday.RequestCount)
	}

	// I4（v1.0.5 契约 §7.3 来源统一）：summary.avg_decode_tok_s == 持久聚合
	// 口径 Σoutput/(Σdecode_ms/1000)——唯一权威来源 usage_hourly；request_log
	// 聚合只用于单请求展示与 Token 兜底。demo 栈 usage_hourly.decode_ms 由
	// refreshHourlyTx 从同一批 request_log 行派生，两口径数值同源（逐桶
	// int64 截断），故以 usage_hourly 为基准做精确对比。
	hbToday, hbErr := env.db.UsageHourly(today)
	if hbErr != nil {
		t.Fatalf("I4: UsageHourly(%s): %v", today, hbErr)
	}
	var outSum, decodeMS, sampleBuckets int64
	for _, b := range hbToday {
		outSum += b.OutputTokens
		decodeMS += b.DecodeMs
		if b.DecodeMs > 0 {
			sampleBuckets++
		}
	}
	if decodeMS > 0 {
		want := storage.Round1(float64(outSum) / (float64(decodeMS) / 1000))
		if sumToday.AvgDecodeTokS == nil || *sumToday.AvgDecodeTokS != want {
			t.Errorf("I4: summary.avg_decode_tok_s %v != hourly-computed %v", sumToday.AvgDecodeTokS, want)
		}
		if sumToday.DecodeSampleCount != sampleBuckets {
			t.Errorf("I4: decode_sample_count = %d, want %d (decode_ms>0 的小时桶数)",
				sumToday.DecodeSampleCount, sampleBuckets)
		}
	}

	// I2: Σ daily(7d) == summary(7d); and Σ hourly(today) == summary(today).
	sum7 := env.getSummary(t, "7d")
	daily := env.getDailyPage(t, "/api/v1/usage/daily?from="+sum7.From+"&to="+sum7.To+"&page=1&page_size=100")
	var dailySum int64
	for _, d := range daily.Items {
		dailySum += d.TotalTokens
	}
	if dailySum != sum7.TotalTokens {
		t.Errorf("I2: Σ daily %d != summary(7d).total_tokens %d", dailySum, sum7.TotalTokens)
	}
	hb := env.getHourlyBuckets(t, today)
	var hourlySum int64
	for _, b := range hb {
		hourlySum += b.TotalTokens
	}
	if hourlySum != sumToday.TotalTokens {
		t.Errorf("I2: Σ hourly(today) %d != summary(today).total_tokens %d", hourlySum, sumToday.TotalTokens)
	}
}

// TestUsageInvariantsI5RestartPersists simulates a monitor restart (close and
// re-open the same SQLite file with a fresh handler stack) and checks the
// invariants survive: no double count, no loss (freeze doc §6.3 I5). The mock
// collector seeds idempotently (seedDayLocked skips days that already have a
// daily_usage row), so a restart must leave today's numbers unchanged.
func TestUsageInvariantsI5RestartPersists(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "shared-monitor.db")

	env1 := newTestEnvOnPath(t, dbPath)
	before := env1.getSummary(t, "today")
	if before.RequestCount <= 0 {
		t.Fatalf("precondition: seeded today should have requests, got %+v", before)
	}
	// "Restart": close the first stack, open a second on the same file.
	if err := env1.db.Close(); err != nil {
		t.Fatalf("close db1: %v", err)
	}
	env2 := newTestEnvOnPath(t, dbPath)
	after := env2.getSummary(t, "today")

	if after.TotalTokens != before.TotalTokens || after.InputTokens != before.InputTokens ||
		after.OutputTokens != before.OutputTokens || after.CachedTokens != before.CachedTokens ||
		after.RequestCount != before.RequestCount {
		t.Errorf("I5: restart changed today's numbers: before %+v after %+v", before, after)
	}
	if !f64EqPtr(after.AvgDecodeTokS, before.AvgDecodeTokS) {
		t.Errorf("I5: restart changed avg_decode_tok_s: %v → %v", before.AvgDecodeTokS, after.AvgDecodeTokS)
	}
}

// TestUsageRequestsFilteringAndPaging exercises usage/requests status/model
// filters, sort order and paging boundaries (freeze doc §9 "filtering /
// paging").
func TestUsageRequestsFilteringAndPaging(t *testing.T) {
	env := newTestEnv(t)
	today := time.Now().Format("2006-01-02")
	from := time.Now().AddDate(0, 0, -30).Format("2006-01-02") // full seeded window
	base := "/api/v1/usage/requests?from=" + from + "&to=" + today

	all := env.getRequestsPage(t, base+"&page=1&page_size=100")
	if all.Total <= 0 {
		t.Fatal("precondition: seeded mock should have requests")
	}

	// Status partition: completed + interrupted + failed == total (I3).
	var statusTotal int64
	for _, st := range []string{"completed", "interrupted", "failed"} {
		p := env.getRequestsPage(t, base+"&status="+st+"&page=1&page_size=100")
		statusTotal += p.Total
		for _, it := range p.Items {
			if it.Status != st {
				t.Errorf("status=%s filter returned item with status %q", st, it.Status)
			}
		}
	}
	if statusTotal != all.Total {
		t.Errorf("status partition %d != unfiltered total %d", statusTotal, all.Total)
	}

	// Model filter: every returned item carries the requested model.
	if len(all.Items) > 0 {
		m := all.Items[0].Model
		p := env.getRequestsPage(t, base+"&model="+m+"&page=1&page_size=100")
		if p.Total <= 0 || p.Total > all.Total {
			t.Errorf("model=%q filter total %d, want 0 < n <= %d", m, p.Total, all.Total)
		}
		for _, it := range p.Items {
			if it.Model != m {
				t.Errorf("model filter returned item with model %q, want %q", it.Model, m)
			}
		}
	}

	// Sort order.
	asc := env.getRequestsPage(t, base+"&sort=started_at&order=asc&page=1&page_size=100")
	for i := 1; i < len(asc.Items); i++ {
		if asc.Items[i].StartedAt < asc.Items[i-1].StartedAt {
			t.Fatalf("sort=started_at&order=asc not ascending at %d", i)
		}
	}
	desc := env.getRequestsPage(t, base+"&sort=started_at&order=desc&page=1&page_size=100")
	for i := 1; i < len(desc.Items); i++ {
		if desc.Items[i].StartedAt > desc.Items[i-1].StartedAt {
			t.Fatalf("sort=started_at&order=desc not descending at %d", i)
		}
	}

	// Paging boundaries.
	one := env.getRequestsPage(t, base+"&page=1&page_size=1")
	if len(one.Items) != 1 {
		t.Errorf("page_size=1 returned %d items, want 1", len(one.Items))
	}
	two := env.getRequestsPage(t, base+"&page=2&page_size=1")
	if len(two.Items) != 1 {
		t.Errorf("page=2&page_size=1 returned %d items, want 1", len(two.Items))
	} else if all.Total >= 2 && two.Items[0].ID == one.Items[0].ID {
		t.Errorf("page 2 repeated page 1's item %q", two.Items[0].ID)
	}
	far := env.getRequestsPage(t, base+"&page=999999&page_size=20")
	if len(far.Items) != 0 {
		t.Errorf("far page returned %d items, want 0", len(far.Items))
	}
	if far.Total != all.Total {
		t.Errorf("far page total %d != %d", far.Total, all.Total)
	}

	// Validation errors.
	for _, bad := range []string{
		base + "&page_size=0",
		base + "&page_size=101",
		base + "&sort=bogus",
		base + "&order=sideways",
		base + "&status=exploded",
	} {
		w := env.do(t, http.MethodGet, bad, "127.0.0.1:1", "")
		if w.Code != http.StatusBadRequest {
			t.Errorf("GET %s → %d, want 400", bad, w.Code)
		}
	}
}

// TestDemoIsolation checks the freeze-doc §9 demo-isolation invariant: demo
// writes land in mock.db and never touch monitor.db, and toggling demo_mode
// switches the API's read database. The app wires mock.New(mockDB) in demo and
// basalt.New(monitorDB) in real (app.go newCollector); activeDB() picks the
// read DB from demo_mode (handlers.go:49). Here the mock collector seeds
// mock.db while monitor.db stays empty, so real mode must see nothing.
func TestDemoIsolation(t *testing.T) {
	dir := t.TempDir()
	mockDB, err := storage.Open(filepath.Join(dir, "mock.db"))
	if err != nil {
		t.Fatalf("open mock.db: %v", err)
	}
	t.Cleanup(func() { _ = mockDB.Close() })
	monitorDB, err := storage.Open(filepath.Join(dir, "monitor.db"))
	if err != nil {
		t.Fatalf("open monitor.db: %v", err)
	}
	t.Cleanup(func() { _ = monitorDB.Close() })

	cfg := config.NewStore(t.TempDir())
	if _, err := cfg.Load(); err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	// Demo collector seeds mock.db (31 days of history), mirroring app wiring.
	col := mock.New(mockDB, 42)
	col.Start(context.Background())
	hub := collector.NewCollectorHub(col)
	h := New(Deps{Cfg: cfg, DB: mockDB, RealDB: monitorDB, Hub: hub})
	mux := http.NewServeMux()
	h.Register(mux)
	env := &testEnv{mux: mux, cfg: cfg, db: mockDB}

	today := time.Now().Format("2006-01-02")
	from := time.Now().AddDate(0, 0, -30).Format("2006-01-02")
	target := "/api/v1/usage/requests?from=" + from + "&to=" + today + "&page=1&page_size=100"

	// Demo mode → reads hit mock.db, which the collector seeded.
	tr := true
	if _, _, err := cfg.ApplyPatch(model.SettingsPatch{DemoMode: &tr}); err != nil {
		t.Fatalf("apply demo_mode=true: %v", err)
	}
	demoPage := env.getRequestsPage(t, target)
	if demoPage.Total <= 0 {
		t.Fatalf("demo mode: expected seeded requests in mock.db, got total=%d", demoPage.Total)
	}
	if demoSum := env.getSummary(t, "today"); demoSum.TotalTokens <= 0 {
		t.Errorf("demo mode: expected positive today total in mock.db, got %d", demoSum.TotalTokens)
	}

	// Real mode → reads hit monitor.db, which demo writes must have left empty.
	fa := false
	if _, _, err := cfg.ApplyPatch(model.SettingsPatch{DemoMode: &fa}); err != nil {
		t.Fatalf("apply demo_mode=false: %v", err)
	}
	if realPage := env.getRequestsPage(t, target); realPage.Total != 0 {
		t.Errorf("real mode: monitor.db should hold no demo requests (isolation), got total=%d", realPage.Total)
	}
	if realSum := env.getSummary(t, "today"); realSum.TotalTokens != 0 {
		t.Errorf("real mode: monitor.db today total should be 0 (isolation), got %d", realSum.TotalTokens)
	}
	// Direct proof: monitor.db's own aggregate is empty over the whole window.
	tme := time.Now()
	tfm := tme.AddDate(0, 0, -31)
	mAgg, err := monitorDB.Aggregate(tfm.UnixMilli(), tme.UnixMilli())
	if err != nil {
		t.Fatalf("monitorDB.Aggregate: %v", err)
	}
	if mAgg.RequestCount != 0 || mAgg.TotalTokens != 0 {
		t.Errorf("monitor.db aggregate not empty: requests=%d tokens=%d", mAgg.RequestCount, mAgg.TotalTokens)
	}
}

// TestUsageStatusNilMockDBGuard 钉住 v1.0.4 活 bug 修复（F 发现）：正式栈
// real 模式下 Deps.DB 恒 nil（mock.db 仅在 Options.DemoDB 置位时打开），
// mock_db 路径字段若无 nil 守卫，会在 nil 接收者上调 Path() panic——
// net/http 按连接 recover，进程不死但端点每次请求都失败。
// 修复后：200 + mock_db 空串（= 无 demo 库的缺省语义）。
// v1.0.6 §3 拆分后 monitor_db/mock_db 在 diagnostics（loopback 门禁），
// 本测试改打 /api/v1/usage/diagnostics。
func TestUsageStatusNilMockDBGuard(t *testing.T) {
	dir := t.TempDir()
	mockDB, err := storage.Open(filepath.Join(dir, "mock.db"))
	if err != nil {
		t.Fatalf("open mock.db: %v", err)
	}
	t.Cleanup(func() { _ = mockDB.Close() })
	monitorDB, err := storage.Open(filepath.Join(dir, "monitor.db"))
	if err != nil {
		t.Fatalf("open monitor.db: %v", err)
	}
	t.Cleanup(func() { _ = monitorDB.Close() })

	cfg := config.NewStore(t.TempDir())
	if _, err := cfg.Load(); err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	// 正式栈 real 模式接线：Deps.DB = nil（无 demo 库），读取走 RealDB。
	// hub 挂 mock 采集器仅为提供 collector 状态（与 Deps.DB 无关）。
	col := mock.New(mockDB, 42)
	col.Start(context.Background())
	hub := collector.NewCollectorHub(col)
	h := New(Deps{Cfg: cfg, RealDB: monitorDB, Hub: hub}) // DB 字段缺省 = nil
	mux := http.NewServeMux()
	h.Register(mux)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/usage/diagnostics", nil)
	// usage/diagnostics 是 loopback 门禁端点(契约 v1.0.6 §3):httptest 默认
	// RemoteAddr 非回环,须显式置位才进门控后的处理逻辑。
	req.RemoteAddr = "127.0.0.1:1"
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("usage/diagnostics（Deps.DB=nil）→ %d (%s)", w.Code, w.Body.String())
	}
	var resp model.UsageStatusResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.MockDB != "" {
		t.Errorf("mock_db = %q, want 空串（Deps.DB=nil → 无 demo 库）", resp.MockDB)
	}
	if resp.MonitorDB != monitorDB.Path() {
		t.Errorf("monitor_db = %q, want %q", resp.MonitorDB, monitorDB.Path())
	}
}

// TestTrendGranularityRules 契约 §9 用量趋势自动粒度规则:
// today/yesterday/custom 跨度 ≤2 天 → hour;7d/30d/custom 多日 → day;
// 显式 granularity 须满足同样的合法性规则(不合法 → 400)。
func TestTrendGranularityRules(t *testing.T) {
	env := newTestEnv(t)
	cases := []struct {
		target string
		want   string
	}{
		{"/api/v1/usage/trend?range=today", "hour"},
		{"/api/v1/usage/trend?range=yesterday", "hour"},
		{"/api/v1/usage/trend?range=custom&from=2026-12-01&to=2026-12-01", "hour"},
		{"/api/v1/usage/trend?range=custom&from=2026-12-01&to=2026-12-02", "hour"},
		{"/api/v1/usage/trend?range=custom&from=2026-12-01&to=2026-12-03", "day"},
		{"/api/v1/usage/trend?range=7d", "day"},
		{"/api/v1/usage/trend?range=30d", "day"},
		{"/api/v1/usage/trend?range=7d&granularity=day", "day"},
		{"/api/v1/usage/trend?range=today&granularity=hour", "hour"},
	}
	for _, c := range cases {
		w := env.do(t, http.MethodGet, c.target, "127.0.0.1:1", "")
		if w.Code != http.StatusOK {
			t.Errorf("GET %s → %d (%s)", c.target, w.Code, w.Body.String())
			continue
		}
		m := keysOf(t, w.Body.Bytes())
		if m["granularity"] != c.want {
			t.Errorf("GET %s granularity = %v, want %s", c.target, m["granularity"], c.want)
		}
	}
}
