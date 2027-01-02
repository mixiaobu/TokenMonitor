// Phase 5 tasks 2 + 4 (API side): LAN access security and the hot
// re-listen wiring of PUT /api/v1/settings.
//
// Task 2 checklist (⑩ items):
//
//	① desktop (loopback) can change ALL settings;
//	② LAN clients can VIEW everything;
//	③ LAN clients cannot change sensitive settings — enforced SERVER-side
//	   (403 forbidden_remote), not just hidden in the frontend;
//	④ the API key never leaves via GET /settings (masked only);
//	⑤ the API key never leaks through the SSE settings_changed payload;
//	⑥ error logs carry no API key;
//	⑦ error messages leak no unrelated local paths;
//	⑧ no inference request bodies (prompts) in any response;
//	⑨ no model answers / thinking text in any response;
//	⑩ a global IPv6 address is never classified as LAN (and IPv6 URLs keep
//	   their brackets).
//
// Task 4 (API side): PUT /settings with network.port / bind_address calls
// deps.Relisten, maps *PortInUseError → 409 + rolls the persisted config
// back, and keeps the phase-4 restart_required behaviour when no Relisten
// hook is wired. lan_enabled toggling never re-listens (×20 stress).
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/mock"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

const loopback = "127.0.0.1:52345"
const lanAddr = "192.168.1.50:52345"

// ---------------------------------------------------------------------------
// Env with re-listen hooks + settings-change capture.
// ---------------------------------------------------------------------------

type captureNotifier struct {
	mu    sync.Mutex
	sents []model.Settings
}

func (c *captureNotifier) NotifySettingsChanged(s model.Settings) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sents = append(c.sents, s)
}

type relistenEnv struct {
	mux *http.ServeMux
	cfg *config.Store
	db  *storage.DB
	dir string // the config store's temp dir (path-leak assertions)

	mu            sync.Mutex
	relistenAddrs []string
	relistenErr   error
	currentAddr   string
	notifier      *captureNotifier
}

func newRelistenEnv(t *testing.T) *relistenEnv {
	t.Helper()
	dir := t.TempDir()
	cfg := config.NewStore(dir)
	if _, err := cfg.Load(); err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	db, err := storage.Open(filepath.Join(t.TempDir(), "mock.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	col := mock.New(db, 42)
	col.Start(context.Background())
	hub := collector.NewCollectorHub(col)

	e := &relistenEnv{cfg: cfg, db: db, dir: dir, currentAddr: "0.0.0.0:9191", notifier: &captureNotifier{}}
	h := New(Deps{
		Cfg: cfg,
		DB:  db,
		Hub: hub,
		SSE: e.notifier,
		Relisten: func(addr string) error {
			e.mu.Lock()
			e.relistenAddrs = append(e.relistenAddrs, addr)
			err := e.relistenErr
			e.mu.Unlock()
			return err
		},
		CurrentAddr: func() string {
			e.mu.Lock()
			defer e.mu.Unlock()
			return e.currentAddr
		},
	})
	mux := http.NewServeMux()
	h.Register(mux)
	e.mux = mux
	return e
}

func (e *relistenEnv) do(t *testing.T, method, target, remoteAddr, body string) *httptest.ResponseRecorder {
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

func (e *relistenEnv) calls() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, len(e.relistenAddrs))
	copy(out, e.relistenAddrs)
	return out
}

func (e *relistenEnv) setRelistenErr(err error) {
	e.mu.Lock()
	e.relistenErr = err
	e.mu.Unlock()
}

func (e *relistenEnv) setCurrentAddr(a string) {
	e.mu.Lock()
	e.currentAddr = a
	e.mu.Unlock()
}

// ---------------------------------------------------------------------------
// Task 4: hot re-listen through PUT /settings.
// ---------------------------------------------------------------------------

func TestPhase5HotRelistenSuccess(t *testing.T) {
	e := newRelistenEnv(t)
	w := e.do(t, http.MethodPut, "/api/v1/settings", loopback, `{"network":{"port":9292}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT port → %d (%s)", w.Code, w.Body.String())
	}
	m := keysOf(t, w.Body.Bytes())
	if restart, _ := m["restart_required"].(bool); restart {
		t.Errorf("hot re-listen must clear restart_required")
	}
	note, _ := m["note"].(string)
	if !strings.Contains(note, "热更新") || !strings.Contains(note, "0.0.0.0:9292") {
		t.Errorf("note = %q, want 热更新 + new addr", note)
	}
	got := e.calls()
	if len(got) != 1 || got[0] != "0.0.0.0:9292" {
		t.Errorf("Relisten calls = %v, want [0.0.0.0:9292] (default bind 0.0.0.0)", got)
	}
	// Persisted.
	settings := e.cfg.Get()
	if settings.Network.Port != 9292 {
		t.Errorf("persisted port = %d, want 9292", settings.Network.Port)
	}
}

func TestPhase5HotRelistenBindChange(t *testing.T) {
	e := newRelistenEnv(t)
	w := e.do(t, http.MethodPut, "/api/v1/settings", loopback,
		`{"network":{"bind_address":"127.0.0.1","port":9393}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT bind+port → %d (%s)", w.Code, w.Body.String())
	}
	got := e.calls()
	if len(got) != 1 || got[0] != "127.0.0.1:9393" {
		t.Errorf("Relisten calls = %v, want [127.0.0.1:9393]", got)
	}
}

func TestPhase5HotRelistenPortInUseRollsBack(t *testing.T) {
	e := newRelistenEnv(t)
	e.setRelistenErr(&PortInUseError{Addr: "0.0.0.0:9292", Err: errors.New("bind")})

	w := e.do(t, http.MethodPut, "/api/v1/settings", loopback,
		`{"network":{"bind_address":"127.0.0.1","port":9292}}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("PUT on busy port → %d (%s), want 409", w.Code, w.Body.String())
	}
	errObj := keysOf(t, w.Body.Bytes())["error"].(map[string]any)
	if errObj["code"] != CodePortInUse {
		t.Errorf("error.code = %v, want %q", errObj["code"], CodePortInUse)
	}
	msg, _ := errObj["message"].(string)
	// handlers.go:1160-1161 reports the COMPUTED new address and the address
	// kept serving (not the raw listener error's Addr, which may differ).
	if !strings.Contains(msg, "127.0.0.1:9292") || !strings.Contains(msg, "0.0.0.0:9191") {
		t.Errorf("message = %q, want both new (%q) and kept (%q) addresses",
			msg, "127.0.0.1:9292", "0.0.0.0:9191")
	}
	// ROLLBACK: the persisted config must again describe the STILL-serving
	// listener (bind 0.0.0.0 / port 9191), otherwise settings URLs lie.
	settings := e.cfg.Get()
	if settings.Network.Port != 9191 || settings.Network.BindAddress != "0.0.0.0" {
		t.Errorf("config not rolled back: port=%d bind=%q, want 9191/0.0.0.0",
			settings.Network.Port, settings.Network.BindAddress)
	}
	// And a subsequent GET /settings agrees.
	w2 := e.do(t, http.MethodGet, "/api/v1/settings", loopback, "")
	body := w2.Body.String()
	if !strings.Contains(body, `"port":9191`) || !strings.Contains(body, `"bind_address":"0.0.0.0"`) {
		t.Errorf("GET settings after rollback = %s", body)
	}
}

func TestPhase5HotRelistenGenericErrorRollsBack(t *testing.T) {
	e := newRelistenEnv(t)
	e.setRelistenErr(errors.New("bind boom"))
	w := e.do(t, http.MethodPut, "/api/v1/settings", loopback, `{"network":{"port":9292}}`)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("PUT generic re-listen failure → %d (%s), want 500", w.Code, w.Body.String())
	}
	errObj := keysOf(t, w.Body.Bytes())["error"].(map[string]any)
	if errObj["code"] != CodeInternal {
		t.Errorf("error.code = %v, want %q", errObj["code"], CodeInternal)
	}
	if e.cfg.Get().Network.Port != 9191 {
		t.Errorf("config not rolled back after generic failure")
	}
}

func TestPhase5HotRelistenSkipsWhenAlreadyThere(t *testing.T) {
	e := newRelistenEnv(t)
	// Current listener already on the target address → no Relisten call,
	// restart_required stays false.
	e.setCurrentAddr("0.0.0.0:9292")
	w := e.do(t, http.MethodPut, "/api/v1/settings", loopback, `{"network":{"port":9292}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT → %d", w.Code)
	}
	if len(e.calls()) != 0 {
		t.Errorf("Relisten called %v although already listening there", e.calls())
	}
	m := keysOf(t, w.Body.Bytes())
	if restart, _ := m["restart_required"].(bool); restart {
		t.Errorf("restart_required = true for a no-op address change")
	}
}

func TestPhase5NoRelistenDepsKeepsRestartFlag(t *testing.T) {
	// Phase-4 semantics guard: an env WITHOUT the Relisten hook (unit tests,
	// exotic embedders) must keep restart_required=true for port changes.
	env := newTestEnv(t)
	w := env.do(t, http.MethodPut, "/api/v1/settings", loopback, `{"network":{"port":9292}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT → %d", w.Code)
	}
	m := keysOf(t, w.Body.Bytes())
	if restart, _ := m["restart_required"].(bool); !restart {
		t.Errorf("restart_required = false without a Relisten hook, want true")
	}
	note, _ := m["note"].(string)
	if !strings.Contains(note, "下次启动") {
		t.Errorf("note = %q, want 下次启动 wording", note)
	}
}

func TestPhase5LANToggleStress20(t *testing.T) {
	e := newRelistenEnv(t)
	// lan_enabled changes NEVER re-listen (the bind family is unchanged) and
	// never require a restart — 20 rapid toggles must stay clean.
	for i := 0; i < 20; i++ {
		want := i%2 == 0
		body := fmt.Sprintf(`{"network":{"lan_enabled":%v}}`, want)
		w := e.do(t, http.MethodPut, "/api/v1/settings", loopback, body)
		if w.Code != http.StatusOK {
			t.Fatalf("toggle %d → %d (%s)", i, w.Code, w.Body.String())
		}
		m := keysOf(t, w.Body.Bytes())
		if restart, _ := m["restart_required"].(bool); restart {
			t.Errorf("toggle %d: restart_required = true, want false", i)
		}
	}
	if calls := e.calls(); len(calls) != 0 {
		t.Errorf("lan toggles triggered Relisten %v, want none", calls)
	}
	if got := e.cfg.Get().Network.LANEnabled; got != false { // last toggle (i=19) sets false
		t.Errorf("final LanEnabled = %v, want false", got)
	}
	// Settings still consistent after the storm.
	w := e.do(t, http.MethodGet, "/api/v1/settings", loopback, "")
	if w.Code != http.StatusOK {
		t.Errorf("GET settings after toggles → %d", w.Code)
	}
}

// ---------------------------------------------------------------------------
// Task 2: LAN access matrix (①②③).
// ---------------------------------------------------------------------------

func TestPhase5LANAccessMatrix(t *testing.T) {
	e := newRelistenEnv(t)

	// ① Desktop (loopback) may change everything sensitive.
	w := e.do(t, http.MethodPut, "/api/v1/settings", loopback, `{"engine":{"base_url":"http://127.0.0.1:9099"}}`)
	if w.Code != http.StatusOK {
		t.Errorf("① loopback PUT engine.base_url → %d (%s)", w.Code, w.Body.String())
	}
	w = e.do(t, http.MethodPut, "/api/v1/settings", loopback, `{"network":{"port":9293}}`)
	if w.Code != http.StatusOK {
		t.Errorf("① loopback PUT network.port → %d", w.Code)
	}

	// ② LAN clients may view every read endpoint.
	for _, target := range []string{
		"/api/v1/health", "/api/v1/overview", "/api/v1/engine/status",
		"/api/v1/system", "/api/v1/usage/summary?range=7d", "/api/v1/usage/daily",
		"/api/v1/settings", "/api/v1/settings/network",
	} {
		w := e.do(t, http.MethodGet, target, lanAddr, "")
		if w.Code != http.StatusOK {
			t.Errorf("② LAN GET %s → %d (%s)", target, w.Code, w.Body.String())
		}
	}

	// ③ LAN clients may NOT change sensitive settings — SERVER-side 403.
	for _, body := range []string{
		`{"engine":{"base_url":"http://evil.example"}}`,
		`{"network":{"port":9292}}`,
		`{"network":{"bind_address":"10.0.0.5"}}`,
		`{"network":{"lan_enabled":false}}`,
		`{"collection":{"engine_interval_ms":500}}`,
		`{"demo_mode":true}`,
		`{"desktop":{"close_to_tray":false}}`,
		`{"appearance":{"theme":"dark"},"desktop":{"start_minimized":true}}`, // mixed → non-theme wins
		`{"appearance":{"theme":"dark"},"engine":{"base_url":"http://x"}}`,   // mixed → sensitive wins
		`{}`,
	} {
		w := e.do(t, http.MethodPut, "/api/v1/settings", lanAddr, body)
		if w.Code != http.StatusForbidden {
			t.Errorf("③ LAN PUT %s → %d, want 403", body, w.Code)
			continue
		}
		errObj := keysOf(t, w.Body.Bytes())["error"].(map[string]any)
		if errObj["code"] != CodeForbiddenRemote {
			t.Errorf("③ LAN PUT %s → code %v, want %q", body, errObj["code"], CodeForbiddenRemote)
		}
	}
	// …but appearance.theme alone IS allowed from LAN.
	w = e.do(t, http.MethodPut, "/api/v1/settings", lanAddr, `{"appearance":{"theme":"dark"}}`)
	if w.Code != http.StatusOK {
		t.Errorf("③ LAN PUT theme → %d (%s), want 200", w.Code, w.Body.String())
	}
	// And the theme actually persisted.
	if got := e.cfg.Get().Appearance.Theme; got != "dark" {
		t.Errorf("LAN theme not persisted: %q", got)
	}
	// desktop 块对远程只读可见(GET /settings 已含,此处直接核对存储值)。
	if d := e.cfg.Get().Desktop; !d.CloseToTray || d.StartMinimized {
		t.Errorf("LAN-visible desktop = %+v, want defaults {true, false} (remote cannot write it)", d)
	}
}

// TestLANUsageStatusGated status 拆分(v1.0.6 契约 §3):usage/status 公开
// 脱敏面(完整性/按日缺口/保留天数/计数)——回环与 LAN 均 200;
// usage/diagnostics 内部面(路径/schema/通道/引擎/对账)——回环 200,
// 远程 403 forbidden_remote(与 /api/v1/debug/* 同门禁)。
func TestLANUsageStatusGated(t *testing.T) {
	e := newRelistenEnv(t)
	// 公开面:回环与 LAN 均 200。
	for _, addr := range []string{loopback, lanAddr} {
		w := e.do(t, http.MethodGet, "/api/v1/usage/status", addr, "")
		if w.Code != http.StatusOK {
			t.Errorf("GET usage/status (%s) → %d (%s)", addr, w.Code, w.Body.String())
		}
	}
	// 诊断面:回环 200,远程 403。
	w := e.do(t, http.MethodGet, "/api/v1/usage/diagnostics", loopback, "")
	if w.Code != http.StatusOK {
		t.Errorf("loopback GET usage/diagnostics → %d (%s)", w.Code, w.Body.String())
	}
	w = e.do(t, http.MethodGet, "/api/v1/usage/diagnostics", lanAddr, "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("LAN GET usage/diagnostics → %d, want 403", w.Code)
	}
	errObj := keysOf(t, w.Body.Bytes())["error"].(map[string]any)
	if errObj["code"] != CodeForbiddenRemote {
		t.Errorf("LAN usage/diagnostics code = %v, want %q", errObj["code"], CodeForbiddenRemote)
	}
}

// ---------------------------------------------------------------------------
// Task 2 ④⑤⑥: the API key never leaves the process.
// ---------------------------------------------------------------------------

const testKey = "sk-proj-abcd1234"
const maskedKey = "sk-***1234"

func TestPhase5APIKeyNeverLeaks(t *testing.T) {
	e := newRelistenEnv(t)

	// Set the key from loopback.
	w := e.do(t, http.MethodPut, "/api/v1/settings", loopback,
		fmt.Sprintf(`{"engine":{"api_key":%q}}`, testKey))
	if w.Code != http.StatusOK {
		t.Fatalf("PUT api_key → %d (%s)", w.Code, w.Body.String())
	}

	// ④ GET /settings: masked only.
	w = e.do(t, http.MethodGet, "/api/v1/settings", loopback, "")
	body := w.Body.String()
	if strings.Contains(body, testKey) {
		t.Errorf("④ GET /settings leaks the full API key: %s", body)
	}
	if !strings.Contains(body, maskedKey) {
		t.Errorf("④ GET /settings lacks mask %q: %s", maskedKey, body)
	}
	if !strings.Contains(body, `"api_key_set":true`) {
		t.Errorf("④ api_key_set missing: %s", body)
	}
	// Same for the LAN client.
	w = e.do(t, http.MethodGet, "/api/v1/settings", lanAddr, "")
	if strings.Contains(w.Body.String(), testKey) {
		t.Errorf("④ GET /settings (LAN) leaks the full API key")
	}

	// ⑤ The SSE settings_changed payload carries the masked settings only.
	e.notifier.mu.Lock()
	sents := len(e.notifier.sents)
	e.notifier.mu.Unlock()
	if sents == 0 {
		t.Fatalf("⑤ notifier never fired")
	}
	last := e.notifier.sents[sents-1]
	if !last.Engine.APIKeySet || last.Engine.APIKeyMasked != maskedKey {
		t.Errorf("⑤ notified settings key fields = set=%v masked=%q", last.Engine.APIKeySet, last.Engine.APIKeyMasked)
	}
	if data, err := json.Marshal(last); err == nil {
		if strings.Contains(string(data), testKey) {
			t.Errorf("⑤ settings_changed payload leaks the full key: %s", data)
		}
	}

	// ⑥ Error-path logs carry no key. Capture the standard logger while
	// triggering every failure mode.
	var logBuf bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(oldOut) })

	e.do(t, http.MethodPut, "/api/v1/settings", loopback, `{"network":{"port":0}}`)   // 400 invalid
	e.do(t, http.MethodPut, "/api/v1/settings", lanAddr, `{"network":{"port":9292}}`) // 403 remote
	e.setRelistenErr(&PortInUseError{Addr: "0.0.0.0:9292", Err: errors.New("bind")})
	e.do(t, http.MethodPut, "/api/v1/settings", loopback, `{"network":{"port":9292}}`) // 409 busy
	e.do(t, http.MethodPost, "/api/v1/engine/test", loopback, "")                      // engine probe fails (no engine here)
	w = e.do(t, http.MethodGet, "/api/v1/nope", loopback, "")                          // mux default 404
	_ = w

	logged := logBuf.String()
	if strings.Contains(logged, testKey) {
		t.Errorf("⑥ error logs leak the full API key:\n%s", logged)
	}
}

// ---------------------------------------------------------------------------
// Task 2 ⑦: error messages leak no unrelated local paths.
// ---------------------------------------------------------------------------

func TestPhase5NoLocalPathsInErrors(t *testing.T) {
	e := newRelistenEnv(t)
	tmp := filepath.Clean(e.dir)

	bad := func(label, body string) {
		t.Helper()
		if strings.Contains(body, tmp) || strings.Contains(body, `\`) || strings.Contains(body, "C:/") {
			t.Errorf("%s leaks a local path: %s", label, body)
		}
	}
	w := e.do(t, http.MethodPut, "/api/v1/settings", loopback, `{"network":{"port":0}}`)
	bad("400 validation", w.Body.String())
	w = e.do(t, http.MethodPut, "/api/v1/settings", lanAddr, `{"network":{"port":1}}`)
	bad("403 remote", w.Body.String())
	e.setRelistenErr(&PortInUseError{Addr: "x:1", Err: errors.New("bind")})
	w = e.do(t, http.MethodPut, "/api/v1/settings", loopback, `{"network":{"port":9292}}`)
	bad("409 port-in-use", w.Body.String())
	w = e.do(t, http.MethodGet, "/api/v1/nope", loopback, "")
	bad("404 unknown api", w.Body.String())
	// usage/diagnostics DOES expose data_dir/monitor_db/mock_db by contract
	// (v1.0.6 §3, loopback-only) — those are designed fields, not error leaks;
	// everything else stays clean. 公开面(usage/status 等)不含路径字段。
}

// ---------------------------------------------------------------------------
// Task 2 ⑧⑨: no inference payloads (prompts / answers / thinking) anywhere.
// ---------------------------------------------------------------------------

func TestPhase5NoPromptOrCompletionText(t *testing.T) {
	e := newRelistenEnv(t)
	targets := []string{
		"/api/v1/health", "/api/v1/overview", "/api/v1/engine/status",
		"/api/v1/engine/requests", "/api/v1/engine/throughput?window=1h",
		"/api/v1/usage/summary?range=7d", "/api/v1/usage/trend?range=7d",
		"/api/v1/usage/daily", "/api/v1/usage/requests", "/api/v1/usage/status",
		"/api/v1/usage/hourly", "/api/v1/system",
		"/api/v1/system/history?metric=gpu_util&window=15m&gpu=0",
		"/api/v1/settings", "/api/v1/settings/network",
	}
	markers := []string{`"prompt"`, `"completion"`, `"thinking"`, `"messages"`, `"content"`, `"text"`}
	for _, target := range targets {
		w := e.do(t, http.MethodGet, target, loopback, "")
		if w.Code != http.StatusOK {
			t.Errorf("GET %s → %d", target, w.Code)
			continue
		}
		body := w.Body.String()
		for _, mk := range markers {
			if strings.Contains(body, mk) {
				t.Errorf("⑧⑨ %s contains %s — inference payload leaked?\n%s", target, mk, truncate(body, 400))
			}
		}
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ---------------------------------------------------------------------------
// Task 2 ⑩: IPv6 classification + URL brackets.
// ---------------------------------------------------------------------------

func TestPhase5IPv6NeverLAN(t *testing.T) {
	cases := []struct {
		name string
		ip   string
		want string
	}{
		{"global v6", "2001:db8::1", config.KindIPv6},
		{"ula v6", "fd00::1", config.KindIPv6},
		{"link-local v6", "fe80::1", config.KindIPv6}, // still not lan_ipv4
		{"lan v4", "192.168.1.5", config.KindLANIPv4},
		{"private v4", "10.0.0.5", config.KindLANIPv4},
		{"loopback", "127.0.0.1", config.KindLoopback},
	}
	for _, c := range cases {
		got := config.ClassifyKind("Ethernet 2", net.ParseIP(c.ip))
		if got != c.want {
			t.Errorf("⑩ ClassifyKind(%q) = %q, want %q", c.ip, got, c.want)
		}
		// The contract point: a global IPv6 address is NEVER lan_ipv4.
		if c.ip != "192.168.1.5" && c.ip != "10.0.0.5" && got == config.KindLANIPv4 {
			t.Errorf("⑩ %s misclassified as LAN", c.ip)
		}
	}
	// VPN / virtual interfaces are not LAN either.
	if got := config.ClassifyKind("WireGuard Tunnel", net.ParseIP("10.9.0.2")); got == config.KindLANIPv4 {
		t.Errorf("⑩ VPN interface misclassified as LAN: %q", got)
	}
	if got := config.ClassifyKind("TAP Adapter", net.ParseIP("10.8.0.1")); got == config.KindLANIPv4 {
		t.Errorf("⑩ virtual adapter misclassified as LAN: %q", got)
	}
	// IPv6 URLs keep their brackets; IPv4 URLs do not gain them.
	if u := config.URLForIP(net.ParseIP("2001:db8::1"), 9191); u != "http://[2001:db8::1]:9191" {
		t.Errorf("⑩ URLForIP(v6) = %q, want bracketed form", u)
	}
	if u := config.URLForIP(net.ParseIP("192.168.1.5"), 9191); u != "http://192.168.1.5:9191" {
		t.Errorf("URLForIP(v4) = %q", u)
	}
	// ValidateBindAddress accepts the documented forms and rejects hosts.
	for _, ok := range []string{"0.0.0.0", "::", "127.0.0.1", "192.168.1.5", "::1", "2001:db8::1"} {
		if err := config.ValidateBindAddress(ok); err != nil {
			t.Errorf("ValidateBindAddress(%q) = %v, want ok", ok, err)
		}
	}
	for _, bad := range []string{"localhost", "", "0.0.0.256", ":::x"} {
		if err := config.ValidateBindAddress(bad); err == nil {
			t.Errorf("ValidateBindAddress(%q) = nil, want error", bad)
		}
	}
}
