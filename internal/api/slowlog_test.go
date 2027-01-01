package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/mock"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/storage"
)

// TestSlowLogRecorderRing 钉住 recorder 行为：字段往返、环形有界（溢出丢
// 最旧）、nil 接收者安全。
func TestSlowLogRecorderRing(t *testing.T) {
	r := NewSlowLogRecorder()
	r.Record("overview", SlowPhaseHandlerTotal, 1500*time.Microsecond, 3)
	entries := r.Entries()
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	e := entries[0]
	if e.Scope != "overview" || e.Phase != SlowPhaseHandlerTotal || e.Rows != 3 {
		t.Fatalf("entry = %+v", e)
	}
	if e.DurMS < 1.4 || e.DurMS > 1.6 {
		t.Fatalf("dur_ms = %v, want ~1.5 (1500µs)", e.DurMS)
	}
	if e.AtMS <= 0 {
		t.Fatalf("at_ms = %d, want unix ms", e.AtMS)
	}
	// 环形有界：写入 > 容量后只保留最近 slowLogCapacity 条（最旧被覆盖）。
	for i := 0; i < slowLogCapacity+50; i++ {
		r.Record("s", "p", time.Millisecond, int64(i))
	}
	entries = r.Entries()
	if len(entries) != slowLogCapacity {
		t.Fatalf("entries = %d, want bounded %d", len(entries), slowLogCapacity)
	}
	// 最旧保留 = 第 50 次写入（前 50 条被覆盖）。
	if entries[0].Rows != 50 {
		t.Fatalf("oldest kept rows = %d, want 50 (ring overwrite)", entries[0].Rows)
	}
	if entries[len(entries)-1].Rows != int64(slowLogCapacity+49) {
		t.Fatalf("newest rows = %d, want %d", entries[len(entries)-1].Rows, slowLogCapacity+49)
	}
	// 时间升序（最旧在前）。
	for i := 1; i < len(entries); i++ {
		if entries[i].AtMS < entries[i-1].AtMS {
			t.Fatal("entries must be chronological (oldest first)")
		}
	}
	// nil 接收者安全（未接线 = 全记录点短路）。
	var nilRec *SlowLogRecorder
	nilRec.Record("s", "p", time.Second, 1)
	if got := nilRec.Entries(); got != nil {
		t.Fatalf("nil recorder Entries = %v, want nil", got)
	}
}

// slowLogEnv 是带 SlowLog 记录器的 handler 测试环境（newTestEnv 同款接线，
// 另注入 Deps.SlowLog）。
type slowLogEnv struct {
	mux *http.ServeMux
	rec *SlowLogRecorder
}

func newSlowLogEnv(t *testing.T) *slowLogEnv {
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
	col.Start(context.Background())
	hub := collector.NewCollectorHub(col)
	rec := NewSlowLogRecorder()
	h := New(Deps{Cfg: cfg, DB: db, Hub: hub, SlowLog: rec})
	mux := http.NewServeMux()
	h.Register(mux)
	return &slowLogEnv{mux: mux, rec: rec}
}

func (e *slowLogEnv) get(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	return w
}

// TestSlowLogPhasesRecorded 钉住 summary/overview 链路的阶段记录：
// handler_total + 各 DB 阶段 + serialize；overview 另有 hub_state +
// db.gaps_for_day。scope 携带范围类型。
func TestSlowLogPhasesRecorded(t *testing.T) {
	env := newSlowLogEnv(t)
	if w := env.get(t, "/api/v1/usage/summary?range=7d"); w.Code != http.StatusOK {
		t.Fatalf("summary: %d", w.Code)
	}
	phases := map[string]bool{}
	scope := ""
	for _, e := range env.rec.Entries() {
		phases[e.Phase] = true
		scope = e.Scope
	}
	if scope != "usage/summary:7d" {
		t.Fatalf("scope = %q, want usage/summary:7d", scope)
	}
	for _, p := range []string{
		SlowPhaseHandlerTotal, SlowPhaseDBAggregate, SlowPhaseDBHourlyAgg,
		SlowPhaseDBDailyWindow, SlowPhaseDBFirstRecord, SlowPhaseSerialize,
	} {
		if !phases[p] {
			t.Errorf("summary missing phase %q (recorded: %v)", p, phases)
		}
	}
}

// TestSlowLogOverviewPhases overview 链路：handler_total + hub_state +
// db.gaps_for_day + serialize + buildSummary 的 DB 阶段。
func TestSlowLogOverviewPhases(t *testing.T) {
	env := newSlowLogEnv(t)
	if w := env.get(t, "/api/v1/overview"); w.Code != http.StatusOK {
		t.Fatalf("overview: %d", w.Code)
	}
	phases := map[string]bool{}
	for _, e := range env.rec.Entries() {
		if e.Scope != "overview" {
			t.Errorf("overview scope entry = %q, want overview", e.Scope)
		}
		phases[e.Phase] = true
	}
	for _, p := range []string{
		SlowPhaseHandlerTotal, SlowPhaseHubState, SlowPhaseDBGapsForDay,
		SlowPhaseSerialize, SlowPhaseDBAggregate, SlowPhaseDBHourlyAgg,
		SlowPhaseDBDailyWindow, SlowPhaseDBFirstRecord,
	} {
		if !phases[p] {
			t.Errorf("overview missing phase %q (recorded: %v)", p, phases)
		}
	}
}

// TestSlowLogNilRecorderNoRecording Deps.SlowLog 未注入（nil）时端点照常
// 工作（记录点全部短路，无 panic）。
func TestSlowLogNilRecorderNoRecording(t *testing.T) {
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
	col.Start(context.Background())
	hub := collector.NewCollectorHub(col)
	h := New(Deps{Cfg: cfg, DB: db, Hub: hub}) // SlowLog 未注入
	mux := http.NewServeMux()
	h.Register(mux)
	for _, target := range []string{"/api/v1/overview", "/api/v1/usage/summary?range=today"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d (nil recorder must not break handlers)", target, w.Code)
		}
	}
}
