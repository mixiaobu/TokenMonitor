// handlers_cleanup_test.go — 手动清理 REST 端点测试（契约 §3）。
// 全部 t.TempDir() 临时库；fake notifier 验证事件发布。
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/mock"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// fakeUsageNotifier 记录发布的 usage_updated 负载（契约 §2）。
type fakeUsageNotifier struct {
	mu     sync.Mutex
	fields []UsageUpdateFields
	rev    int64
}

func (f *fakeUsageNotifier) NotifyUsageUpdated(fields UsageUpdateFields) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rev++
	f.fields = append(f.fields, fields)
	return f.rev
}

func (f *fakeUsageNotifier) calls() []UsageUpdateFields {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]UsageUpdateFields, len(f.fields))
	copy(out, f.fields)
	return out
}

// cleanupEnv 是清理端点的独立测试环境：临时库 + mock 采集器（不 Start，
// 避免种子历史污染计数）+ 手动注册的两个清理路由。
type cleanupEnv struct {
	mux      *http.ServeMux
	db       *storage.DB
	notifier *fakeUsageNotifier
}

func newCleanupEnv(t *testing.T) *cleanupEnv {
	t.Helper()
	cfg := config.NewStore(t.TempDir())
	if _, err := cfg.Load(); err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	db, err := storage.Open(filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	col := mock.New(db, 42) // 不 Start：不播种历史，计数完全由测试控制
	hub := collector.NewCollectorHub(col)
	env := &cleanupEnv{db: db, notifier: &fakeUsageNotifier{}}
	h := New(Deps{Cfg: cfg, DB: db, RealDB: db, Hub: hub, UsageNotifier: env.notifier})
	env.mux = http.NewServeMux()
	env.mux.HandleFunc("GET /api/v1/usage/cleanup/preview", h.usageCleanupPreview)
	env.mux.HandleFunc("POST /api/v1/usage/cleanup", h.usageCleanup)
	return env
}

func (e *cleanupEnv) do(t *testing.T, method, target, remoteAddr, body string) *httptest.ResponseRecorder {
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

// seedCleanupRequest 在 daysAgo 天前落一条请求明细。
func seedCleanupRequest(t *testing.T, db *storage.DB, id string, daysAgo int) {
	t.Helper()
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	started := today.AddDate(0, 0, -daysAgo).UnixMilli()
	row := storage.RequestLogRow{
		ID: id, EngineInstanceID: "inst-1", Model: "m1",
		StartedAt: started, Status: "completed",
		InputTokens: 100, OutputTokens: 50, TotalTokens: 150, DurationMs: 1000,
	}
	if _, err := db.UpsertRequestLog([]storage.RequestLogRow{row}); err != nil {
		t.Fatalf("UpsertRequestLog: %v", err)
	}
}

func decodeMap(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("decode JSON %q: %v", string(body), err)
	}
	return m
}

// ---------------------------------------------------------------------------
// 权限：loopback 200 / 远程 403（后端强制）
// ---------------------------------------------------------------------------

func TestCleanupAPIPermission(t *testing.T) {
	env := newCleanupEnv(t)

	// loopback → 200。
	w := env.do(t, http.MethodGet, "/api/v1/usage/cleanup/preview?type=requests&scope=7d", "127.0.0.1:54321", "")
	if w.Code != http.StatusOK {
		t.Errorf("loopback preview = %d, want 200", w.Code)
	}
	w = env.do(t, http.MethodPost, "/api/v1/usage/cleanup", "127.0.0.1:54321", `{"type":"requests","scope":"7d"}`)
	if w.Code != http.StatusOK {
		t.Errorf("loopback cleanup = %d, want 200", w.Code)
	}

	// 远程 → 403 + 契约错误格式。
	w = env.do(t, http.MethodGet, "/api/v1/usage/cleanup/preview?type=requests&scope=7d", "192.168.1.5:54321", "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("远程 preview = %d, want 403", w.Code)
	}
	m := decodeMap(t, w.Body.Bytes())
	errObj, ok := m["error"].(map[string]any)
	if !ok || errObj["code"] != CodeForbiddenRemote {
		t.Errorf("远程错误格式 = %v", m)
	}
	w = env.do(t, http.MethodPost, "/api/v1/usage/cleanup", "192.168.1.5:54321", `{"type":"requests","scope":"7d"}`)
	if w.Code != http.StatusForbidden {
		t.Errorf("远程 cleanup = %d, want 403", w.Code)
	}
}

// ---------------------------------------------------------------------------
// 非法组合 → 400
// ---------------------------------------------------------------------------

func TestCleanupAPIInvalidCombo(t *testing.T) {
	env := newCleanupEnv(t)
	badTargets := []string{
		"/api/v1/usage/cleanup/preview?type=all&scope=7d",
		"/api/v1/usage/cleanup/preview?type=requests&scope=14d",
		"/api/v1/usage/cleanup/preview?type=weekly&scope=all",
		"/api/v1/usage/cleanup/preview",
		"/api/v1/usage/cleanup/preview?type=&scope=",
	}
	for _, target := range badTargets {
		w := env.do(t, http.MethodGet, target, "127.0.0.1:1", "")
		if w.Code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", target, w.Code)
		}
		m := decodeMap(t, w.Body.Bytes())
		if errObj, ok := m["error"].(map[string]any); !ok || errObj["code"] != CodeBadRequest {
			t.Errorf("GET %s 错误格式 = %v", target, m)
		}
	}
	badBodies := []string{
		`{"type":"all","scope":"30d"}`,
		`{"type":"requests","scope":"14d"}`,
		`{"type":"","scope":""}`,
		`{"type":"requests"}`,
		`not json`,
	}
	for _, body := range badBodies {
		w := env.do(t, http.MethodPost, "/api/v1/usage/cleanup", "127.0.0.1:1", body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("POST %s = %d, want 400", body, w.Code)
		}
	}
}

// ---------------------------------------------------------------------------
// preview 响应形状（契约 §3 字段逐一）
// ---------------------------------------------------------------------------

func TestCleanupAPIPreviewShape(t *testing.T) {
	env := newCleanupEnv(t)
	seedCleanupRequest(t, env.db, "old-1", 10)
	seedCleanupRequest(t, env.db, "old-2", 40)
	seedCleanupRequest(t, env.db, "keep", 1)
	err := env.db.UpsertDailyUsage(storage.DailyUsageRow{
		Date:        time.Now().AddDate(0, 0, -10).Format("2006-01-02"),
		InputTokens: 100, OutputTokens: 50, TotalTokens: 150, Requests: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	w := env.do(t, http.MethodGet, "/api/v1/usage/cleanup/preview?type=requests&scope=7d", "127.0.0.1:1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("preview = %d: %s", w.Code, w.Body.String())
	}
	m := decodeMap(t, w.Body.Bytes())
	for _, key := range []string{"type", "scope", "from", "to", "estimated", "keeps_summary", "rebases_baseline"} {
		if _, ok := m[key]; !ok {
			t.Errorf("preview 缺少字段 %q: %v", key, m)
		}
	}
	if m["type"] != "requests" || m["scope"] != "7d" {
		t.Errorf("preview 回显 = %v", m)
	}
	if m["keeps_summary"] != true {
		t.Error("requests 类型 keeps_summary 应为 true")
	}
	if m["rebases_baseline"] != false {
		t.Error("requests 类型 rebases_baseline 应为 false")
	}
	est, ok := m["estimated"].(map[string]any)
	if !ok || est["requests"] != float64(2) {
		t.Errorf("estimated = %v, want requests=2", m["estimated"])
	}
	if m["from"] == nil || m["to"] == nil {
		t.Errorf("有数据时 from/to 不应为 null: %v", m)
	}

	// all 类型：keeps_summary=false。
	w = env.do(t, http.MethodGet, "/api/v1/usage/cleanup/preview?type=all&scope=all", "127.0.0.1:1", "")
	m = decodeMap(t, w.Body.Bytes())
	if m["keeps_summary"] != false {
		t.Error("all 类型 keeps_summary 应为 false")
	}
}

// ---------------------------------------------------------------------------
// POST 成功：响应形状 + usage_updated 已发布（fake listener）
// ---------------------------------------------------------------------------

func TestCleanupAPISuccessPublishesEvent(t *testing.T) {
	env := newCleanupEnv(t)
	seedCleanupRequest(t, env.db, "old-1", 10)
	seedCleanupRequest(t, env.db, "keep", 1)

	w := env.do(t, http.MethodPost, "/api/v1/usage/cleanup", "127.0.0.1:1", `{"type":"requests","scope":"7d"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("cleanup = %d: %s", w.Code, w.Body.String())
	}
	m := decodeMap(t, w.Body.Bytes())
	if m["ok"] != true {
		t.Errorf("ok = %v", m["ok"])
	}
	deleted, ok := m["deleted"].(map[string]any)
	if !ok || deleted["requests"] != float64(1) {
		t.Errorf("deleted = %v, want requests=1", m["deleted"])
	}
	if m["revision"] != float64(1) {
		t.Errorf("revision = %v, want 1", m["revision"])
	}
	if m["rebases_baseline"] != false {
		t.Errorf("requests 类型 rebases_baseline = %v", m["rebases_baseline"])
	}

	// fake notifier 收到一次事件：明细变化 → request_history_changed=true，
	// affected_dates 非空，today 非 null。
	calls := env.notifier.calls()
	if len(calls) != 1 {
		t.Fatalf("notifier 收到 %d 次事件, want 1", len(calls))
	}
	f := calls[0]
	if !f.RequestHistoryChanged {
		t.Error("requests 清理事件 request_history_changed 应为 true")
	}
	if f.AggregatesChanged {
		t.Error("requests 清理事件 aggregates_changed 应为 false（仅删明细，聚合不变）")
	}
	if !f.Cleanup {
		t.Error("requests 清理事件 cleanup 应为 true（清理发布点恒 true）")
	}
	if len(f.AffectedDates) == 0 {
		t.Error("requests 清理事件 affected_dates 不应为空")
	}
	if f.Today == nil {
		t.Error("requests 清理事件 today 不应为 null")
	}
	// 数据确已删除。
	fromMS, _, err := storage.DayRangeMS(time.Now().AddDate(0, 0, -60).Format("2006-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	_, toMS, err := storage.DayRangeMS(time.Now().Format("2006-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	agg, err := env.db.Aggregate(fromMS, toMS)
	if err != nil {
		t.Fatal(err)
	}
	if agg.RequestCount != 1 {
		t.Errorf("清理后应剩 1 条明细, 实际 %d", agg.RequestCount)
	}

	// 第二次清理 → revision 递增。
	w = env.do(t, http.MethodPost, "/api/v1/usage/cleanup", "127.0.0.1:1", `{"type":"requests","scope":"all"}`)
	m = decodeMap(t, w.Body.Bytes())
	if m["revision"] != float64(2) {
		t.Errorf("第二次 revision = %v, want 2", m["revision"])
	}
}

// TestCleanupAPIHistoryTypeEventFields：history 类型同样删除 request_log 行
// （history = 明细 + 聚合），request_history_changed 必须为 true（明细表需要
// 刷新）；affected_dates 为被删日期。
func TestCleanupAPIHistoryTypeEventFields(t *testing.T) {
	env := newCleanupEnv(t)
	seedCleanupRequest(t, env.db, "old-1", 10)
	seedCleanupRequest(t, env.db, "keep", 1)

	w := env.do(t, http.MethodPost, "/api/v1/usage/cleanup", "127.0.0.1:1", `{"type":"history","scope":"7d"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("cleanup = %d: %s", w.Code, w.Body.String())
	}
	calls := env.notifier.calls()
	if len(calls) != 1 {
		t.Fatalf("notifier 收到 %d 次事件, want 1", len(calls))
	}
	f := calls[0]
	if !f.RequestHistoryChanged {
		t.Error("history 清理事件 request_history_changed 应为 true（request_log 行也被删）")
	}
	if !f.AggregatesChanged {
		t.Error("history 清理事件 aggregates_changed 应为 true（聚合行也被删）")
	}
	if !f.Cleanup {
		t.Error("history 清理事件 cleanup 应为 true")
	}
	if len(f.AffectedDates) == 0 {
		t.Error("history 清理事件 affected_dates 不应为空")
	}
	if f.Today == nil {
		t.Error("history 清理事件 today 不应为 null")
	}
}

// TestCleanupAPIAllTypeEventFields type=all：today 全零、affected_dates 空、
// request_history_changed=true；引擎离线（mock 无累计）→ 待确认基线路径。
func TestCleanupAPIAllTypeEventFields(t *testing.T) {
	env := newCleanupEnv(t)
	seedCleanupRequest(t, env.db, "r1", 2)
	err := env.db.UpsertDailyUsage(storage.DailyUsageRow{
		Date:        time.Now().Format("2006-01-02"),
		InputTokens: 999, OutputTokens: 888, TotalTokens: 1887, Requests: 5,
	})
	if err != nil {
		t.Fatal(err)
	}

	w := env.do(t, http.MethodPost, "/api/v1/usage/cleanup", "127.0.0.1:1", `{"type":"all","scope":"all"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("cleanup all = %d: %s", w.Code, w.Body.String())
	}
	calls := env.notifier.calls()
	if len(calls) != 1 {
		t.Fatalf("notifier 收到 %d 次事件", len(calls))
	}
	f := calls[0]
	if !f.RequestHistoryChanged {
		t.Error("all 清理事件 request_history_changed 应为 true")
	}
	if !f.AggregatesChanged {
		t.Error("all 清理事件 aggregates_changed 应为 true（聚合全删）")
	}
	if !f.Cleanup {
		t.Error("all 清理事件 cleanup 应为 true")
	}
	if len(f.AffectedDates) != 0 {
		t.Errorf("all 清理事件 affected_dates 应为空数组: %v", f.AffectedDates)
	}
	if f.Today == nil {
		t.Fatal("all 清理事件 today 应为全零对象而非 null")
	}
	if *f.Today != (model.TodayStats{}) {
		t.Errorf("all 清理事件 today 应全零: %+v", *f.Today)
	}
	// 离线（mock 无引擎累计）→ rebases_baseline=false（保留基线+待确认）。
	m := decodeMap(t, w.Body.Bytes())
	if m["rebases_baseline"] != false {
		t.Errorf("引擎离线时 rebases_baseline = %v, want false", m["rebases_baseline"])
	}
}

// ---------------------------------------------------------------------------
// 失败（事务回滚）：不发布事件、统计不变、返回 500
// ---------------------------------------------------------------------------

func TestCleanupAPIFailureNoPublish(t *testing.T) {
	env := newCleanupEnv(t)
	seedCleanupRequest(t, env.db, "r1", 2)

	// 关闭底层库 → 清理事务必然失败（模拟事务回滚场景的错误路径）。
	if err := env.db.Close(); err != nil {
		t.Fatal(err)
	}
	w := env.do(t, http.MethodPost, "/api/v1/usage/cleanup", "127.0.0.1:1", `{"type":"history","scope":"7d"}`)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("失败 cleanup = %d, want 500", w.Code)
	}
	m := decodeMap(t, w.Body.Bytes())
	if errObj, ok := m["error"].(map[string]any); !ok || errObj["code"] != CodeInternal {
		t.Errorf("失败错误格式 = %v", m)
	}
	if calls := env.notifier.calls(); len(calls) != 0 {
		t.Errorf("失败不应发布事件, 实际 %d 次", len(calls))
	}
}
