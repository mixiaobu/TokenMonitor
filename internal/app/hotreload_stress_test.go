package app

// Phase 5 task 2: hot-reload stress on an ISOLATED stack (temp config dir +
// temp DBs via buildStack — the user's %APPDATA% config is never touched).
//
// The stack is the REAL production wiring (storage → DB → hub → hardware →
// SSE → server → prune), so these loops exercise the same code paths as the
// desktop app: PUT /api/v1/settings → ApplyPatch → hot Relisten / collector
// rebuild / hardware start-stop.
//
// Loops (task brief):
//   - collection intervals ×50   → no collector churn, values hot-effective
//   - demo mode toggles ×20      → collector rebuilt, mock seeding idempotent
//   - listen ports ×20           → no port residue, config == listener
//   - LAN toggle ×20             → NO relisten (display-only setting)
//   - theme ×100                 → validation + persistence only
//   - port-in-use                → 409 + rollback, recovery after release
//
// Global invariants checked around every phase: goroutine count stays flat
// (no leak per rebuild/relisten), config stays reloadable, no duplicate
// task side effects.

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
)

// stressEnabled: 热重载压力套件的发布级开关（7 个压力循环合计 ~113s）。
// 普通提交不机械重跑压力循环（契约 §7）：默认仅跑 TestStackShutdownReleasesEverything
// （秒级关停不变量）；设置 TM_STRESS=1 时运行压力循环（发布工作流经 quality.yml
// 的 run_stress 输入接线）。
const stressGateEnv = "TM_STRESS"

func stressEnabled() bool { return os.Getenv(stressGateEnv) == "1" }

// requireStress 在 TM_STRESS 未设置时跳过调用方测试。
func requireStress(t *testing.T) {
	t.Helper()
	if !stressEnabled() {
		t.Skip("热重载压力套件为发布级长套件（~113s）：设置 TM_STRESS=1 启用")
	}
}

// ---------------------------------------------------------------- harness

type stressEnv struct {
	st  *stack
	dir string

	mu       sync.Mutex
	settings model.Settings // last response body's settings
	status   int
	note     string
}

func newStressEnv(t *testing.T) *stressEnv {
	t.Helper()
	dir := t.TempDir()
	// Mirror production startup: main.go Loads the store BEFORE app.Run, and
	// buildStack reads opts.Store.Get() as the startup settings — an UNLOADED
	// store would hand the stack zero-valued settings.
	store := config.NewStore(dir)
	if _, err := store.Load(); err != nil {
		t.Fatalf("load config: %v", err)
	}
	st, err := buildStack(Options{
		Store:    store,
		Listener: netListenerForTest(t),
		// 压力套件的 demo 翻转/种子幂等断言依赖 mock.db,与正式路径
		// (不置 DemoDB → 不开 mock.db)区分。
		DemoDB: true,
	})
	if err != nil {
		t.Fatalf("buildStack: %v", err)
	}
	env := &stressEnv{st: st, dir: dir}
	t.Cleanup(env.close)
	return env
}

// netListenerForTest binds an ephemeral loopback listener for the stack
// (buildStack takes ownership: shutdownStack/srv.Shutdown closes it; the
// cleanup close is then a harmless no-op error).
func netListenerForTest(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func (e *stressEnv) close() {
	shutdownStack(e.st)
	// Give drained listener generations a moment to release their sockets so
	// later phases (and other tests) never see a half-closed port.
	time.Sleep(200 * time.Millisecond)
}

// put sends a settings patch through the REAL handler and records the answer.
func (e *stressEnv) put(t *testing.T, patch model.SettingsPatch) {
	t.Helper()
	body, err := json.Marshal(patch)
	if err != nil {
		t.Fatalf("marshal patch: %v", err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/settings", strings.NewReader(string(body)))
	req.RemoteAddr = "127.0.0.1:54321" // loopback → full write permission
	rec := httptest.NewRecorder()
	e.st.srv.Handler().ServeHTTP(rec, req)

	e.mu.Lock()
	defer e.mu.Unlock()
	e.status = rec.Code
	e.note = ""
	if rec.Code == http.StatusOK {
		var resp struct {
			Settings        model.Settings `json:"settings"`
			RestartRequired bool           `json:"restart_required"`
			Note            string         `json:"note"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode settings response: %v (body=%s)", err, rec.Body.String())
		}
		e.settings = resp.Settings
		e.note = resp.Note
	} else {
		// Error envelope: surface .error.message as the note so tests can
		// assert on it (e.g. the 409 port_in_use occupancy explanation).
		var errResp struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err == nil {
			e.note = errResp.Error.Message
		}
	}
}

func (e *stressEnv) last() (model.Settings, int, string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.settings, e.status, e.note
}

// persisted returns the config as a FRESH Store sees it on disk — the
// "config corruption / reload" probe: if the file were damaged by a patch
// storm, Load here would fail or fall back to defaults.
func (e *stressEnv) persisted(t *testing.T) model.Settings {
	t.Helper()
	fresh := config.NewStore(e.dir)
	if _, err := fresh.Load(); err != nil {
		t.Fatalf("reload persisted config: %v", err)
	}
	return fresh.Get()
}

// goroutines reports the current goroutine count (runtime is the source of
// truth; the hub keeps its own task counter in sync with it — see hub).
func goroutines() int { return runtime.NumGoroutine() }

// todayCount returns today's request count in mock.db — the seeding
// idempotency probe: duplicate seeding across collector rebuilds would
// multiply this number, live demo ticks only grow it slowly.
func (e *stressEnv) todayCount() (int64, error) {
	agg, err := e.st.mockDB.DailyAggregate(time.Now().Format("2006-01-02"))
	if err != nil {
		return 0, err
	}
	return agg.RequestCount, nil
}

// dialOK reports whether addr accepts a TCP connection right now.
func dialOK(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func portOf(t *testing.T, addr string) int {
	t.Helper()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("split host port %q: %v", addr, err)
	}
	var p int
	if _, err := fmt.Sscanf(port, "%d", &p); err != nil {
		t.Fatalf("parse port %q: %v", port, err)
	}
	return p
}

// ---------------------------------------------------------------- phases

// TestStressHotReload_Intervals50 changes BOTH collection intervals 50 times
// (each PUT carries engine+hardware intervals). Intervals are re-read by the
// hub every tick, so nothing may be rebuilt and no goroutine may appear.
func TestStressHotReload_Intervals50(t *testing.T) {
	requireStress(t)
	env := newStressEnv(t)
	time.Sleep(300 * time.Millisecond) // let the first ticks land
	base := goroutines()

	for i := range 50 {
		engineMS := 1000 + (i%7)*250 // 1000..2500, all valid (≥250)
		hwMS := 250 + (i%13)*100     // 250..1450, all valid
		env.put(t, model.SettingsPatch{
			Collection: &model.PatchCollection{EngineIntervalMS: &engineMS, HardwareIntervalMS: &hwMS},
		})
		if s, code, _ := env.last(); code != http.StatusOK {
			t.Fatalf("iteration %d: status %d", i, code)
		} else {
			if s.Collection.EngineIntervalMS != engineMS ||
				s.Collection.HardwareIntervalMS != hwMS {
				t.Fatalf("iteration %d: persisted intervals %+v", i, s.Collection)
			}
		}
		if i%10 == 9 {
			time.Sleep(120 * time.Millisecond) // let ticks run between bursts
		}
	}

	// Exactly ONE collection loop remains: interval changes never rebuild,
	// so the hub task count must not grow (default config = REAL mode → the
	// hardware collector is up alongside the hub).
	if !env.st.hub.Running() {
		t.Errorf("hub not running after interval stress (loop died?)")
	}
	if !env.st.hardwareRunning() {
		t.Errorf("hardware collector missing after interval stress (real mode)")
	}
	if delta := goroutines() - base; delta > 6 || delta < -6 {
		t.Errorf("goroutine drift after interval stress: %+d (base %d, now %d)", delta, base, goroutines())
	}
	// Values are hot-effective AND persisted.
	p := env.persisted(t)
	if p.Collection.EngineIntervalMS == 0 || p.Collection.HardwareIntervalMS == 0 {
		t.Errorf("intervals not persisted: %+v", p.Collection)
	}
}

// TestStressHotReload_DemoMode20 flips demo mode 20 times. Every flip is a
// genuine connection change → the collector is rebuilt each time, but the
// mock history seeding is idempotent (per-day "already seeded?" check), so
// request rows must NOT multiply with rebuilds.
func TestStressHotReload_DemoMode20(t *testing.T) {
	requireStress(t)
	env := newStressEnv(t)
	time.Sleep(300 * time.Millisecond)
	base := goroutines()

	// Pre-arm demo mode so the 31-day seed lands BEFORE the baseline: the
	// no-duplicate-accumulation probe then measures rebuilds only, not the
	// initial seeding. (Default config = REAL mode → mock.db starts empty.)
	demoOn := true
	env.put(t, model.SettingsPatch{DemoMode: &demoOn})
	time.Sleep(250 * time.Millisecond) // let the demo collector seed + tick
	rowsMid, err := env.todayCount()
	if err != nil {
		t.Fatalf("request count baseline: %v", err)
	}
	if rowsMid == 0 {
		t.Fatalf("demo seeding produced no rows today — baseline meaningless")
	}

	for i := range 20 {
		want := i%2 == 1 // pre-armed demo → first flip goes to real
		env.put(t, model.SettingsPatch{DemoMode: &want})
		if s, code, note := env.last(); code != http.StatusOK {
			t.Fatalf("iteration %d: status %d", i, code)
		} else {
			if s.DemoMode != want {
				t.Fatalf("iteration %d: demo mode %v, want %v", i, s.DemoMode, want)
			}
			if !strings.Contains(note, "重建") {
				t.Errorf("iteration %d: note missing rebuild marker: %q", i, note)
			}
		}
		time.Sleep(60 * time.Millisecond) // let the new collector tick once
	}

	// Back to the pre-armed state (20 flips = even → demo again).
	if s, _, _ := env.last(); !s.DemoMode {
		t.Errorf("final demo mode = false, want true after even number of flips")
	}
	// No duplicate accumulation: seeding is idempotent, live demo rows keep
	// trickling in regardless (~10 demo ticks in the loop), so allow a small
	// margin but forbid the multiplication duplicate seeding would cause.
	rows1, err := env.todayCount()
	if err != nil {
		t.Fatalf("request count after stress: %v", err)
	}
	if rows1 > rowsMid+300 {
		t.Errorf("request rows exploded across 20 rebuilds: %d -> %d (duplicate seeding?)", rowsMid, rows1)
	}
	// Exactly ONE collection loop remains; hardware is stopped in demo mode
	// (NVML released 10× each way across the flips — no leak, no crash).
	if !env.st.hub.Running() {
		t.Errorf("hub not running after demo stress (loop died?)")
	}
	if delta := goroutines() - base; delta > 8 || delta < -8 {
		t.Errorf("goroutine drift after demo stress: %+d (base %d, now %d)", delta, base, goroutines())
	}
	// Hardware must be STOPPED in demo and RESTARTED in real (task 3's
	// NVML release/acquire path, exercised 10× each way).
	if env.st.hardwareRunning() {
		t.Errorf("hardware running while in demo mode")
	}
}

// TestStressHotReload_Ports20 cycles the listen port 20 times across two
// ephemeral ranges. Each successful Relisten must: swap the listener, keep
// config == listener, leave NO socket behind on the old port, and not leak
// goroutines (old http.Server generations are drained).
func TestStressHotReload_Ports20(t *testing.T) {
	requireStress(t)
	env := newStressEnv(t)
	time.Sleep(200 * time.Millisecond)
	base := goroutines()

	// A free port per call: port 0 lets the OS assign an ephemeral port.
	freePort := func() int {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("probe listen: %v", err)
		}
		p := portOf(t, l.Addr().String())
		_ = l.Close()
		return p
	}

	startAddr := env.st.srv.CurrentAddr()
	oldPorts := []int{portOf(t, startAddr)}

	for i := range 20 {
		p := freePort()
		env.put(t, model.SettingsPatch{Network: &model.PatchNetwork{Port: &p}})
		s, code, note := env.last()
		if code != http.StatusOK {
			t.Fatalf("iteration %d: status %d (note=%q)", i, code, note)
		}
		if s.Network.Port != p {
			t.Fatalf("iteration %d: persisted port %d, want %d", i, s.Network.Port, p)
		}
		if !strings.Contains(note, "热更新") {
			t.Errorf("iteration %d: note missing hot-update marker: %q", i, note)
		}
		// The listener identity must follow immediately.
		got := portOf(t, env.st.srv.CurrentAddr())
		if got != p {
			t.Fatalf("iteration %d: server addr %s, want port %d", i, env.st.srv.CurrentAddr(), p)
		}
		// The NEW port answers; the previous one is dead (no residue).
		newAddr := fmt.Sprintf("127.0.0.1:%d", p)
		if !dialOK(newAddr) {
			t.Fatalf("iteration %d: %s not accepting after relisten", i, newAddr)
		}
		oldPorts = append(oldPorts, portOf(t, env.st.srv.CurrentAddr()))
		time.Sleep(320 * time.Millisecond) // ≥ relisten drain grace (C: ≥300ms)
	}

	// Every previously used port (except the current one) must refuse.
	current := portOf(t, env.st.srv.CurrentAddr())
	seen := map[int]bool{}
	for _, p := range oldPorts {
		if seen[p] || p == current {
			continue
		}
		seen[p] = true
		if dialOK(fmt.Sprintf("127.0.0.1:%d", p)) {
			t.Errorf("port %d still accepting after 20 relistens (listener residue)", p)
		}
	}

	// Config on disk agrees with the live listener.
	if p := env.persisted(t); p.Network.Port != current {
		t.Errorf("persisted port %d != listening port %d", p.Network.Port, current)
	}
	if delta := goroutines() - base; delta > 8 || delta < -8 {
		t.Errorf("goroutine drift after port stress: %+d (base %d, now %d)", delta, base, goroutines())
	}
	// A health request through the NEW listener proves the whole stack works
	// after 20 listener generations (shared mux, no duplicate handlers).
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/api/v1/health", current)) //nolint:noctx
	if err != nil {
		t.Fatalf("health on new port: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("health status %d on new port", resp.StatusCode)
	}
}

// TestStressHotReload_PortInUse holds a foreign listener on the target port:
// the PUT must answer 409 port_in_use, ROLL BACK the persisted port (the
// config keeps describing the listener that is still serving) and keep the
// old listener alive. Releasing the port then makes the same PUT succeed.
func TestStressHotReload_PortInUse(t *testing.T) {
	requireStress(t)
	env := newStressEnv(t)
	time.Sleep(200 * time.Millisecond)

	// Align the CONFIGURED port with the injected listener's ephemeral port:
	// newStressEnv binds 127.0.0.1:0 while the config still carries the
	// default port, so "persisted == served" only holds after one deliberate
	// re-listen (production never diverges — the server binds the config).
	// This PUT also moves the listener onto the CONFIGURED bind host, which
	// is what the foreign block below must match.
	alignPort := portOf(t, env.st.srv.CurrentAddr())
	env.put(t, model.SettingsPatch{Network: &model.PatchNetwork{Port: &alignPort}})
	if s, code, _ := env.last(); code != http.StatusOK || s.Network.Port != alignPort {
		t.Fatalf("align PUT: status %d", code)
	}

	// The foreign listener must occupy the EXACT endpoint the app will
	// re-listen to: Windows allows OVERLAPPING binds (a 127.0.0.1:P holder
	// does NOT block a 0.0.0.0:P bind — only an identical endpoint does),
	// and the re-listen target host comes from the CONFIGURED bind address.
	// Block the configured host, not an arbitrary one.
	bindHost := env.st.store.Get().Network.BindAddress
	block, err := net.Listen("tcp", net.JoinHostPort(bindHost, "0"))
	if err != nil {
		t.Fatalf("block listen: %v", err)
	}
	defer func() { _ = block.Close() }()
	blocked := portOf(t, block.Addr().String())

	env.put(t, model.SettingsPatch{Network: &model.PatchNetwork{Port: &blocked}})
	_, code, note := env.last()
	if code != http.StatusConflict {
		t.Fatalf("port-in-use PUT: status %d, want 409 (note=%q)", code, note)
	}
	if !strings.Contains(note, "占用") {
		t.Errorf("409 note missing occupancy explanation: %q", note)
	}
	// Old listener still serving, config rolled back to it. Dial the
	// loopback form — the listener host may be the wildcard address.
	cur := portOf(t, env.st.srv.CurrentAddr())
	if !dialOK(fmt.Sprintf("127.0.0.1:%d", cur)) {
		t.Errorf("old listener dead after failed relisten")
	}
	if p := env.persisted(t); p.Network.Port != cur {
		t.Errorf("persisted port %d != still-serving port %d (rollback failed)", p.Network.Port, cur)
	}

	// Release the foreign listener → the same PUT now hot-swaps.
	_ = block.Close()
	env.put(t, model.SettingsPatch{Network: &model.PatchNetwork{Port: &blocked}})
	if s, code, _ := env.last(); code != http.StatusOK || s.Network.Port != blocked {
		t.Fatalf("recovery PUT: status %d, port %+v", code, s.Network)
	}
	if !dialOK(fmt.Sprintf("127.0.0.1:%d", blocked)) {
		t.Errorf("recovered port %d not accepting", blocked)
	}
}

// TestStressHotReload_LAN20 toggles lan_enabled 20 times. LAN is a DISPLAY
// setting (it only shapes the URLs handed to the UI/basalt), never a socket
// one — so no relisten may happen, the port must stay put, and the toggle
// must still be persisted and echoed.
func TestStressHotReload_LAN20(t *testing.T) {
	requireStress(t)
	env := newStressEnv(t)
	time.Sleep(200 * time.Millisecond)
	base := goroutines()
	addrBefore := env.st.srv.CurrentAddr()

	lastWant := false
	for i := range 20 {
		want := i%2 == 0
		lastWant = want
		env.put(t, model.SettingsPatch{Network: &model.PatchNetwork{LANEnabled: &want}})
		s, code, note := env.last()
		if code != http.StatusOK {
			t.Fatalf("iteration %d: status %d", i, code)
		}
		if s.Network.LANEnabled != want {
			t.Fatalf("iteration %d: LANEnabled %v, want %v", i, s.Network.LANEnabled, want)
		}
		if strings.Contains(note, "热更新") {
			t.Errorf("iteration %d: LAN toggle must NOT relisten, note=%q", i, note)
		}
		if got := env.st.srv.CurrentAddr(); got != addrBefore {
			t.Fatalf("iteration %d: address moved %s → %s on a LAN toggle", i, addrBefore, got)
		}
		time.Sleep(30 * time.Millisecond)
	}

	// The persisted value must equal the LAST iteration's want (i=19 → false),
	// not "20 is even" — the loop ends on the 19th toggle's value.
	if p := env.persisted(t); p.Network.LANEnabled != lastWant {
		t.Errorf("final persisted LANEnabled = %v, want %v (last iteration's value)", p.Network.LANEnabled, lastWant)
	}
	if delta := goroutines() - base; delta > 4 || delta < -4 {
		t.Errorf("goroutine drift after LAN stress: %+d", delta)
	}
}

// TestStressHotReload_Theme100 flips the theme 100 times. Theme is pure
// validation + persistence + SSE notification — the fastest path, and the
// one most exposed to config-write amplification.
func TestStressHotReload_Theme100(t *testing.T) {
	requireStress(t)
	env := newStressEnv(t)
	base := goroutines()
	themes := []string{"light", "dark", "system"}

	for i := range 100 {
		th := themes[i%3]
		env.put(t, model.SettingsPatch{Appearance: &model.PatchAppearance{Theme: &th}})
		if s, code, _ := env.last(); code != http.StatusOK {
			t.Fatalf("iteration %d: status %d", i, code)
		} else if s.Appearance.Theme != th {
			t.Fatalf("iteration %d: theme %q, want %q", i, s.Appearance.Theme, th)
		}
	}
	if p := env.persisted(t); p.Appearance.Theme != themes[99%3] {
		t.Errorf("final persisted theme %q, want %q", p.Appearance.Theme, themes[99%3])
	}
	// Invalid theme must be rejected WITHOUT corrupting the config.
	bad := "sepia"
	env.put(t, model.SettingsPatch{Appearance: &model.PatchAppearance{Theme: &bad}})
	if _, code, _ := env.last(); code != http.StatusBadRequest {
		t.Errorf("invalid theme: status %d, want 400", code)
	}
	if p := env.persisted(t); p.Appearance.Theme != themes[99%3] {
		t.Errorf("rejected theme changed persisted config: %q", p.Appearance.Theme)
	}
	if delta := goroutines() - base; delta > 4 || delta < -4 {
		t.Errorf("goroutine drift after theme stress: %+d", delta)
	}
}

// TestStressHotReload_Mixed interleaves all patch families in one storm —
// the realistic "user frantically edits the settings page" pattern. No
// invariant may break when the families interleave.
func TestStressHotReload_Mixed(t *testing.T) {
	requireStress(t)
	env := newStressEnv(t)
	time.Sleep(200 * time.Millisecond)
	base := goroutines()

	engineMS := 1500
	hwMS := 1000
	port := portOf(t, env.st.srv.CurrentAddr())
	demo := false
	theme := "dark"
	lan := false

	for i := range 60 {
		switch i % 5 {
		case 0:
			engineMS = 1000 + (i%5)*250
			hwMS = 500 + (i%3)*250
			env.put(t, model.SettingsPatch{
				Collection: &model.PatchCollection{EngineIntervalMS: &engineMS, HardwareIntervalMS: &hwMS},
			})
		case 1:
			demo = !demo
			env.put(t, model.SettingsPatch{DemoMode: &demo})
		case 2:
			port = 19000 + (i % 500) // deterministic, likely-free range
			env.put(t, model.SettingsPatch{Network: &model.PatchNetwork{Port: &port}})
		case 3:
			theme = []string{"light", "dark", "system"}[i%3]
			env.put(t, model.SettingsPatch{Appearance: &model.PatchAppearance{Theme: &theme}})
		case 4:
			lan = !lan
			env.put(t, model.SettingsPatch{Network: &model.PatchNetwork{LANEnabled: &lan}})
		}
		if _, code, _ := env.last(); code != http.StatusOK && code != http.StatusConflict {
			t.Fatalf("mixed iteration %d: status %d", i, code)
		}
		time.Sleep(40 * time.Millisecond)
	}

	// Whatever the final state, it must be self-consistent: config reloads,
	// listener answers on the persisted address, task count is stable.
	p := env.persisted(t)
	wantAddr := fmt.Sprintf("127.0.0.1:%d", p.Network.Port)
	if got := env.st.srv.CurrentAddr(); got != wantAddr && !strings.Contains(got, fmt.Sprintf(":%d", p.Network.Port)) {
		t.Errorf("final addr %s does not match persisted port %d", got, p.Network.Port)
	}
	if !dialOK(wantAddr) {
		t.Errorf("final address %s not accepting", wantAddr)
	}
	// Final state after 12 demo flips (even) = REAL mode: one hub loop +
	// the hardware collector, no leaks from 12 rebuilds + 12 relistens.
	if !env.st.hub.Running() {
		t.Errorf("hub not running after mixed stress")
	}
	if !env.st.hardwareRunning() {
		t.Errorf("hardware collector missing after mixed stress (final mode = real)")
	}
	if delta := goroutines() - base; delta > 10 || delta < -10 {
		t.Errorf("goroutine drift after mixed stress: %+d", delta)
	}
}

// TestStackShutdownReleasesEverything proves the ordered shutdown releases
// every resource the stack owns: HTTP listener (port), collector tasks,
// hardware goroutines, and both DB files.
func TestStackShutdownReleasesEverything(t *testing.T) {
	dir := t.TempDir()
	st, err := buildStack(Options{
		Store:    config.NewStore(dir),
		Listener: netListenerForTest(t),
		// 本测试断言 mock.db 与 monitor.db 双文件落盘,需要演示库。
		DemoDB: true,
	})
	if err != nil {
		t.Fatalf("buildStack: %v", err)
	}
	addr := st.srv.CurrentAddr()
	time.Sleep(300 * time.Millisecond)
	if !dialOK(addr) {
		t.Fatalf("server not up on %s", addr)
	}
	before := goroutines()

	shutdownStack(st)

	// Port released.
	deadline := time.Now().Add(3 * time.Second)
	for dialOK(addr) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if dialOK(addr) {
		t.Errorf("port %s still accepting after shutdown", addr)
	}
	// Tasks + hardware stopped.
	if st.hub.Running() {
		t.Errorf("hub still running after shutdown")
	}
	if st.hardwareRunning() {
		t.Errorf("hardware still running after shutdown")
	}
	// DB files still writable after close (they exist and were committed).
	for _, name := range []string{"mock.db", "monitor.db"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("db file %s missing after shutdown: %v", name, err)
		}
	}
	// Goroutines drain back toward the baseline (grace for stragglers).
	deadline2 := time.Now().Add(3 * time.Second)
	for goroutines() > before+6 && time.Now().Before(deadline2) {
		time.Sleep(100 * time.Millisecond)
	}
	if delta := goroutines() - before; delta > 6 {
		t.Errorf("goroutines after shutdown: %+d over baseline (leak?)", delta)
	}
}

// TestStackProductionPathHasNoMockDB 验证正式路径(不置 DemoDB)不再创建
// mock.db:临时目录里只有 monitor.db;demo_mode 补丁仍被接受(兼容保留),
// 但没有演示库可切换,采集器保持 Basalt。
func TestStackProductionPathHasNoMockDB(t *testing.T) {
	dir := t.TempDir()
	store := config.NewStore(dir)
	if _, err := store.Load(); err != nil {
		t.Fatalf("load config: %v", err)
	}
	st, err := buildStack(Options{
		Store:    store,
		Listener: netListenerForTest(t),
	})
	if err != nil {
		t.Fatalf("buildStack: %v", err)
	}
	defer shutdownStack(st)
	time.Sleep(200 * time.Millisecond) // 让首轮 prune/tick 落盘

	if st.mockDB != nil {
		t.Errorf("mockDB opened although DemoDB is not set")
	}
	if _, err := os.Stat(filepath.Join(dir, "mock.db")); err == nil {
		t.Errorf("mock.db should NOT exist on the production path")
	} else if !os.IsNotExist(err) {
		t.Errorf("stat mock.db: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "monitor.db")); err != nil {
		t.Errorf("monitor.db should exist: %v", err)
	}
	// demo_mode 补丁兼容保留:200 接受且持久化,但无演示库 → 采集器不切换。
	env := &stressEnv{st: st, dir: dir}
	demo := true
	env.put(t, model.SettingsPatch{DemoMode: &demo})
	if s, code, _ := env.last(); code != http.StatusOK || !s.DemoMode {
		t.Errorf("demo_mode patch: status %d, demo_mode %v", code, s.DemoMode)
	}
}
