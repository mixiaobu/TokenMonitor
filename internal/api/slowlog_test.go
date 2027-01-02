package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/mock"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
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
	db  *storage.DB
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
	return &slowLogEnv{mux: mux, rec: rec, db: db}
}

func (e *slowLogEnv) get(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	return w
}

// TestSlowLogPhasesRecorded 钉住 summary/overview 链路的阶段记录：
// handler_total + 各 DB 阶段 + serialize。db.aggregate 受聚合下推
// （v1.0.6 §2）条件约束：窗口无通道A日行（兜底路径）才执行——本测试
// 双向钉住（有日行 → 缺席；无日行 → 在场）。scope 携带范围类型。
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
		SlowPhaseHandlerTotal, SlowPhaseDBHourlyAgg,
		SlowPhaseDBDailyWindow, SlowPhaseDBFirstRecord, SlowPhaseSerialize,
	} {
		if !phases[p] {
			t.Errorf("summary missing phase %q (recorded: %v)", p, phases)
		}
	}
	// 聚合下推双向断言（v1.0.6 §2）。
	assertAggregatePushdown(t, env.rec.Entries(), env.db, "usage/summary:7d", 7)
}

// TestSlowLogOverviewPhases overview 链路：handler_total + hub_state +
// db.gaps_for_day + serialize + buildSummary 的 DB 阶段（db.aggregate
// 受聚合下推条件约束，见 assertAggregatePushdown）。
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
		SlowPhaseSerialize, SlowPhaseDBHourlyAgg,
		SlowPhaseDBDailyWindow, SlowPhaseDBFirstRecord,
	} {
		if !phases[p] {
			t.Errorf("overview missing phase %q (recorded: %v)", p, phases)
		}
	}
	assertAggregatePushdown(t, env.rec.Entries(), env.db, "overview", 1)
}

// assertAggregatePushdown 钉住聚合下推（v1.0.6 §2）：db.aggregate 阶段
// 与「窗口内通道A日行」互斥——日行在场（A 驱动）时 aggregate 缺席
// （纯浪费的 request_log 扫描被下推消除）；日行缺席（B 兜底）时在场。
func assertAggregatePushdown(t *testing.T, entries []SlowLogEntry, db *storage.DB, scope string, days int) {
	t.Helper()
	from := time.Now().AddDate(0, 0, -(days - 1)).Format(dateLayout)
	to := time.Now().Format(dateLayout)
	paged, err := db.DailyPage(from, to, 1, 1, "date", "asc")
	if err != nil {
		t.Fatalf("DailyPage: %v", err)
	}
	hasAgg := false
	for _, e := range entries {
		if e.Scope == scope && e.Phase == SlowPhaseDBAggregate {
			hasAgg = true
		}
	}
	if paged.Total > 0 && hasAgg {
		t.Errorf("scope %q: 通道A日行在场但 db.aggregate 仍执行（聚合下推失效）", scope)
	}
	if paged.Total == 0 && !hasAgg {
		t.Errorf("scope %q: 窗口无通道A日行但 db.aggregate 缺席（B 兜底丢失）", scope)
	}
}

// TestSlowLogOverviewSnapshotHit 钉住 overview 已提交快照缓存（v1.0.6 §2）：
// 首次请求权威重建（发布快照），第二次请求命中——snapshot_hit 在场、
// DB 阶段全部缺席、响应与权威路径一致（同 revision 契约的读侧保证）。
func TestSlowLogOverviewSnapshotHit(t *testing.T) {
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
	cache := collector.NewTodayCache(func(time.Time) model.TodayStats { return model.TodayStats{} })
	h := New(Deps{Cfg: cfg, DB: db, Hub: hub, SlowLog: rec, TodayCache: cache})
	mux := http.NewServeMux()
	h.Register(mux)

	// 首次：权威重建（无快照命中）。
	w1 := httptest.NewRecorder()
	mux.ServeHTTP(w1, httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil))
	if w1.Code != http.StatusOK {
		t.Fatalf("overview#1: %d", w1.Code)
	}
	// 第二次：同 revision（无提交源）→ 必须命中。
	rec.Reset()
	w2 := httptest.NewRecorder()
	mux.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil))
	if w2.Code != http.StatusOK {
		t.Fatalf("overview#2: %d", w2.Code)
	}
	phases := map[string]bool{}
	for _, e := range rec.Entries() {
		phases[e.Phase] = true
	}
	if !phases[SlowPhaseSnapshotHit] {
		t.Errorf("第二次 overview 缺少 snapshot_hit（recorded: %v）", phases)
	}
	for _, p := range []string{
		SlowPhaseDBAggregate, SlowPhaseDBHourlyAgg, SlowPhaseDBDailyWindow,
		SlowPhaseDBFirstRecord, SlowPhaseDBGapsForDay,
	} {
		if phases[p] {
			t.Errorf("命中路径仍记录 DB 阶段 %q（快照缓存未生效）", p)
		}
	}
	// 响应一致性：两次 overview 的快照字段相同（同 revision 数据源）。
	// 只比对统计字段——engine.uptime_s 等实时字段随墙钟前进，不属快照面。
	type overviewSnapFields struct {
		Today             model.TodayStats `json:"today"`
		UsageCompleteness string           `json:"usage_completeness"`
		UsageStartedAt    int64            `json:"usage_started_at"`
	}
	var f1, f2 overviewSnapFields
	if err := json.Unmarshal(w1.Body.Bytes(), &f1); err != nil {
		t.Fatalf("overview#1 JSON: %v", err)
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &f2); err != nil {
		t.Fatalf("overview#2 JSON: %v", err)
	}
	// 指针字段（AvgDecodeTokS）解引用比较——两次解码的指针必不同。
	avgPtr := func(s *float64) any {
		if s == nil {
			return nil
		}
		return *s
	}
	if !reflect.DeepEqual(f1.Today.TotalTokens, f2.Today.TotalTokens) ||
		!reflect.DeepEqual(f1.Today.InputTokens, f2.Today.InputTokens) ||
		!reflect.DeepEqual(f1.Today.OutputTokens, f2.Today.OutputTokens) ||
		!reflect.DeepEqual(f1.Today.CachedTokens, f2.Today.CachedTokens) ||
		!reflect.DeepEqual(f1.Today.RequestCount, f2.Today.RequestCount) ||
		!reflect.DeepEqual(avgPtr(f1.Today.AvgDecodeTokS), avgPtr(f2.Today.AvgDecodeTokS)) ||
		f1.UsageCompleteness != f2.UsageCompleteness ||
		f1.UsageStartedAt != f2.UsageStartedAt {
		t.Errorf("快照命中响应与权威重建不一致（同 revision 契约破坏）: %+v vs %+v", f1, f2)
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
