// v102_cleanup_api_test.go — v1.0.2 契约 §5 清理一致性的 API 层测试（7 场景
// 的服务端保证）+ 跨天引擎空闲场景。
//
// 前端（A）负责 seq 守卫/全量失效合并等客户端语义；本文件只钉服务端契约：
//  1. 清空全部后立即新增 → 新请求只计新增（基线未清零）；
//  2. 清理历史时查看旧分页 → 被删日期不再出现；
//  3. 清理后旧 REST 响应晚到 → 端点无副作用（只读），重发返回清理后状态；
//  4. 清理后立即断线重连 → snapshot 数据源反映清理后状态；
//  5. 连续清理两次 → 幂等；
//  6. 页面后台期间清理 → 服务端状态与客户端在否无关，事件负载为全量失效；
//  7. 被删数据不得在任何页面复活（通道A/B 补全 + 水位过滤交叉）。
//
// 另：引擎空闲/离线跨天 → usage/summary?range=today 等在新一天返回空/零。
//
// 全部 t.TempDir() 临时库；独立 sql 连接做表级计数断言（与被测代码路径分离）。
package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/mock"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// v102Env 是 v1.0.2 场景测试的完整路由环境：全端点注册 + 独立 raw 连接。
type v102Env struct {
	mux      *http.ServeMux
	db       *storage.DB
	notifier *fakeUsageNotifier
	raw      *sql.DB
}

// newV102Env 构建环境。wireNotifier=false 模拟「无订阅者」（页面后台/未连接）：
// UsageNotifier 不接线，清理事件不发布，但服务端数据状态必须与有订阅者时一致。
func newV102Env(t *testing.T, wireNotifier bool) *v102Env {
	t.Helper()
	cfg := config.NewStore(t.TempDir())
	if _, err := cfg.Load(); err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	path := filepath.Join(t.TempDir(), "monitor.db")
	db, err := storage.Open(path)
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	col := mock.New(db, 42) // 不 Start：不播种历史，计数完全由测试控制
	hub := collector.NewCollectorHub(col)
	env := &v102Env{db: db, notifier: &fakeUsageNotifier{}, raw: raw}
	deps := Deps{Cfg: cfg, DB: db, RealDB: db, Hub: hub}
	if wireNotifier {
		deps.UsageNotifier = env.notifier
	}
	h := New(deps)
	env.mux = http.NewServeMux()
	h.Register(env.mux)
	return env
}

func (e *v102Env) get(t *testing.T, target string) map[string]any {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, target, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s → %d: %s", target, w.Code, w.Body.String())
	}
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("GET %s 解析失败: %v", target, err)
	}
	return m
}

func (e *v102Env) getRaw(t *testing.T, target string) *recorderBody {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, target, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s → %d: %s", target, w.Code, w.Body.String())
	}
	return &recorderBody{body: w.Body.String()}
}

func (e *v102Env) post(t *testing.T, target, body string) map[string]any {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:1234"
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST %s → %d: %s", target, w.Code, w.Body.String())
	}
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("POST %s 解析失败: %v", target, err)
	}
	return m
}

// recorderBody 保留原始响应体（晚到响应场景：清理前的旧响应体）。
type recorderBody struct{ body string }

func (e *v102Env) count(t *testing.T, table string) int64 {
	t.Helper()
	var n int64
	if err := e.raw.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatalf("COUNT %s: %v", table, err)
	}
	return n
}

func (e *v102Env) snapshotCounts(t *testing.T) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for _, table := range countTables {
		out[table] = e.count(t, table)
	}
	return out
}

var countTables = []string{"request_log", "request_content", "daily_usage", "usage_hourly", "usage_gaps", "collector_checkpoints"}

func fmtCountMap(m map[string]int64) string {
	parts := make([]string, 0, len(countTables))
	for _, k := range countTables {
		parts = append(parts, k+"="+strconv.FormatInt(m[k], 10))
	}
	return strings.Join(parts, ";")
}

// v102 日期/种子辅助。
func v102DayStr(daysAgo int) string {
	now := time.Now()
	t := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	return t.AddDate(0, 0, -daysAgo).Format("2006-01-02")
}

func v102DayMS(daysAgo, hour int) int64 {
	now := time.Now()
	t := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local).AddDate(0, 0, -daysAgo)
	return t.Add(time.Duration(hour) * time.Hour).UnixMilli()
}

func v102ApplySample(t *testing.T, db *storage.DB, instanceID string, at int64, totals storage.ChannelATotals) storage.ChannelADeltaResult {
	t.Helper()
	res, err := db.ApplyChannelADelta(storage.ChannelASample{InstanceID: instanceID, At: at, Totals: totals})
	if err != nil {
		t.Fatalf("ApplyChannelADelta: %v", err)
	}
	return res
}

func v102SeedRequest(t *testing.T, db *storage.DB, id string, daysAgo, hour int, input, output int64) {
	t.Helper()
	row := storage.RequestLogRow{
		ID: id, EngineInstanceID: "inst-1", Model: "m1",
		StartedAt: v102DayMS(daysAgo, hour), Status: "completed",
		InputTokens: input, OutputTokens: output, TotalTokens: input + output, DurationMs: 1000,
	}
	if _, err := db.UpsertRequestLog([]storage.RequestLogRow{row}); err != nil {
		t.Fatalf("UpsertRequestLog %s: %v", id, err)
	}
}

func v102DoCleanup(t *testing.T, env *v102Env, typ, scope string) map[string]any {
	t.Helper()
	return env.post(t, "/api/v1/usage/cleanup", `{"type":"`+typ+`","scope":"`+scope+`"}`)
}

func v102SummaryTotals(t *testing.T, m map[string]any) (total int64, reqCount int64, completeness string) {
	t.Helper()
	sum, ok := m["summary"].(map[string]any)
	if !ok {
		t.Fatalf("响应缺少 summary: %v", m)
	}
	total = int64(sum["total_tokens"].(float64))
	reqCount = int64(sum["request_count"].(float64))
	completeness, _ = sum["completeness"].(string)
	return
}

// ---------------------------------------------------------------------------
// 场景 1：清空全部后立即新增 → 新请求只计新增（基线未清零）。
// ---------------------------------------------------------------------------

func TestCleanupAPIAllThenNewRequestOnlyDelta(t *testing.T) {
	env := newV102Env(t, true)
	db := env.db
	b0 := storage.ChannelATotals{Requests: 1, Prompt: 100, Cached: 0, Written: 50}
	b1 := storage.ChannelATotals{Requests: 3, Prompt: 300, Cached: 0, Written: 150}
	b2 := storage.ChannelATotals{Requests: 5, Prompt: 550, Cached: 0, Written: 300}
	b3 := storage.ChannelATotals{Requests: 6, Prompt: 650, Cached: 0, Written: 360}

	// 清理前：昨天两笔累计（日行 = b1−b0），今天一笔（日行 = b2−b1）。
	v102ApplySample(t, db, "inst-1", v102DayMS(1, 12), b0)
	v102ApplySample(t, db, "inst-1", v102DayMS(1, 13), b1)
	v102ApplySample(t, db, "inst-1", v102DayMS(0, 9), b2)

	before := env.get(t, "/api/v1/usage/summary?range=today")
	beforeTotal, _, _ := v102SummaryTotals(t, before)
	if beforeTotal != b2.Prompt+b2.Written-b1.Prompt-b1.Written {
		t.Fatalf("前置失败: 清理前今日 total = %d", beforeTotal)
	}

	// 清空全部（mock 采集器无引擎累计 → 离线路径：保留基线+待确认）。
	res := v102DoCleanup(t, env, "all", "all")
	if res["rebases_baseline"] != false {
		t.Errorf("引擎离线时 rebases_baseline = %v, want false", res["rebases_baseline"])
	}
	after := env.get(t, "/api/v1/usage/summary?range=today")
	afterTotal, _, comp := v102SummaryTotals(t, after)
	if afterTotal != 0 || comp != "empty" {
		t.Errorf("清理后今日应为空: total=%d comp=%q", afterTotal, comp)
	}

	// 立即新增：只计增量 b3−b2，清理前的 b2−b1 不得补回。
	v102ApplySample(t, db, "inst-1", time.Now().UnixMilli(), b3)
	got := env.get(t, "/api/v1/usage/summary?range=today")
	gotTotal, gotReqs, _ := v102SummaryTotals(t, got)
	wantTotal := b3.Prompt + b3.Written - b2.Prompt - b2.Written
	if gotTotal != wantTotal || gotReqs != b3.Requests-b2.Requests {
		t.Errorf("新增后今日 = total %d reqs %d, want %d/%d（只计新增，基线未清零）",
			gotTotal, gotReqs, wantTotal, b3.Requests-b2.Requests)
	}
	// overview.today 与 summary 同源一致。
	ov := env.get(t, "/api/v1/overview")
	todayObj, ok := ov["today"].(map[string]any)
	if !ok || int64(todayObj["total_tokens"].(float64)) != gotTotal {
		t.Errorf("overview.today = %v, 应与 summary 一致(%d)", ov["today"], gotTotal)
	}
}

// ---------------------------------------------------------------------------
// 场景 2：清理历史时用户查看旧分页 → 被删日期不再出现（API 返回正确）。
// ---------------------------------------------------------------------------

func TestCleanupAPIHistoryThenOldPagesEmpty(t *testing.T) {
	env := newV102Env(t, true)
	db := env.db
	oldDay := v102DayStr(10)
	today := v102DayStr(0)

	v102SeedRequest(t, db, "old-1", 10, 1, 100, 50)
	v102SeedRequest(t, db, "keep-1", 0, 9, 200, 80)
	b0 := storage.ChannelATotals{Requests: 1, Prompt: 100, Cached: 0, Written: 50}
	b1 := storage.ChannelATotals{Requests: 2, Prompt: 260, Cached: 0, Written: 140}
	v102ApplySample(t, db, "inst-1", v102DayMS(10, 12), b0)
	v102ApplySample(t, db, "inst-1", v102DayMS(10, 13), b1) // day-10 日行+小时桶
	v102ApplySample(t, db, "inst-1", v102DayMS(0, 9), storage.ChannelATotals{Requests: 3, Prompt: 400, Cached: 0, Written: 200})

	v102DoCleanup(t, env, "history", "7d")

	// 旧分页：被删日期不再出现。
	daily := env.get(t, "/api/v1/usage/daily?from="+oldDay+"&to="+oldDay)
	page := daily["page"].(map[string]any)
	if int64(page["total"].(float64)) != 0 {
		t.Errorf("被删日 daily 分页 total = %v, want 0", page["total"])
	}
	reqs := env.get(t, "/api/v1/usage/requests?from="+oldDay+"&to="+oldDay)
	rpage := reqs["page"].(map[string]any)
	if int64(rpage["total"].(float64)) != 0 || int64(reqs["recorded"].(float64)) != 0 {
		t.Errorf("被删日 requests 分页 = total %v recorded %v, want 0/0", rpage["total"], reqs["recorded"])
	}
	sum := env.get(t, "/api/v1/usage/summary?range=custom&from="+oldDay+"&to="+oldDay)
	st, sr, sc := v102SummaryTotals(t, sum)
	if st != 0 || sr != 0 || sc != "empty" {
		t.Errorf("被删日 summary = total %d reqs %d comp %q, want 0/0/empty", st, sr, sc)
	}
	trend := env.get(t, "/api/v1/usage/trend?range=custom&from="+oldDay+"&to="+oldDay+"&granularity=day")
	pts := trend["points"].([]any)
	if len(pts) != 1 {
		t.Fatalf("被删日 trend 点数 = %d, want 1（零桶）", len(pts))
	}
	if p := pts[0].(map[string]any); int64(p["input_tokens"].(float64)) != 0 || int64(p["output_tokens"].(float64)) != 0 {
		t.Errorf("被删日 trend 点应为零: %v", p)
	}
	hourly := env.get(t, "/api/v1/usage/hourly?date="+oldDay)
	if buckets := hourly["buckets"].([]any); len(buckets) != 0 {
		t.Errorf("被删日 hourly 应为空数组, 实际 %d 桶", len(buckets))
	}

	// 保留数据不受影响：今天的行/明细/小时桶仍在。
	dailyNow := env.get(t, "/api/v1/usage/daily?from="+today+"&to="+today)
	if int64(dailyNow["page"].(map[string]any)["total"].(float64)) != 1 {
		t.Error("今天的日行应保留")
	}
	hourlyNow := env.get(t, "/api/v1/usage/hourly?date="+today)
	if len(hourlyNow["buckets"].([]any)) == 0 {
		t.Error("今天的小时桶应保留")
	}
}

// ---------------------------------------------------------------------------
// 场景 3：清理后旧 REST 响应晚到 → 端点无副作用；重发返回清理后状态。
// 前端以 seq 守卫丢弃晚到的旧响应；服务端保证读端点绝不写库。
// ---------------------------------------------------------------------------

func TestCleanupAPIEndpointsReadOnlyLateResponses(t *testing.T) {
	env := newV102Env(t, true)
	db := env.db
	oldDay := v102DayStr(10)
	v102SeedRequest(t, db, "old-1", 10, 1, 100, 50)
	// 两笔通道A样本：首观测立基线，第二笔才落 day-10 日行。
	v102ApplySample(t, db, "inst-1", v102DayMS(10, 12), storage.ChannelATotals{Requests: 1, Prompt: 60, Cached: 0, Written: 30})
	v102ApplySample(t, db, "inst-1", v102DayMS(10, 13), storage.ChannelATotals{Requests: 1, Prompt: 100, Cached: 0, Written: 50})

	readTargets := []string{
		"/api/v1/health",
		"/api/v1/overview",
		"/api/v1/usage/summary?range=7d",
		"/api/v1/usage/trend?range=7d",
		"/api/v1/usage/daily?from=" + v102DayStr(30) + "&to=" + v102DayStr(0),
		"/api/v1/usage/requests?from=" + v102DayStr(30) + "&to=" + v102DayStr(0),
		"/api/v1/usage/status",
		"/api/v1/usage/hourly?date=" + oldDay,
	}
	// 清理前的「晚到响应」：旧 daily 响应体必须含被删日期（前端据此判断过期）。
	oldDaily := env.getRaw(t, readTargets[4])
	if !strings.Contains(oldDaily.body, oldDay) {
		t.Fatalf("前置失败: 清理前 daily 响应应含 %s: %s", oldDay, oldDaily.body)
	}
	for _, target := range readTargets {
		env.get(t, target)
	}

	// 清理后：所有读端点重发，计数必须与清理后即时状态一致（端点无副作用）。
	v102DoCleanup(t, env, "history", "all")
	countsAfterCleanup := env.snapshotCounts(t)
	for _, target := range readTargets {
		env.get(t, target)
	}
	countsAfterReads := env.snapshotCounts(t)
	if fmtCountMap(countsAfterCleanup) != fmtCountMap(countsAfterReads) {
		t.Errorf("读端点有副作用: 清理后 %v → 读取后 %v", countsAfterCleanup, countsAfterReads)
	}

	// 重发的 daily 响应不再含被删日期（旧响应由前端 seq 守卫丢弃）。
	newDaily := env.getRaw(t, readTargets[4])
	if strings.Contains(newDaily.body, oldDay) {
		t.Errorf("清理后 daily 响应不应再含 %s: %s", oldDay, newDaily.body)
	}
	// status 的 first_recorded_at 归零（明细已清空）。
	st := env.get(t, "/api/v1/usage/status")
	if int64(st["first_recorded_at"].(float64)) != 0 {
		t.Errorf("清理后 first_recorded_at = %v, want 0", st["first_recorded_at"])
	}
}

// ---------------------------------------------------------------------------
// 场景 4：清理后立即断线重连 → snapshot 数据源反映清理后状态。
// 重连客户端收到 hello+snapshot；snapshot 由各只读数据源组装——本测试钉死
// 清理后所有数据源一致地报告清理后状态（无一处残留旧值）。
// ---------------------------------------------------------------------------

func TestCleanupAPISnapshotSourcesReflectCleanedState(t *testing.T) {
	env := newV102Env(t, true)
	db := env.db
	v102SeedRequest(t, db, "old-1", 10, 1, 100, 50)
	v102SeedRequest(t, db, "today-1", 0, 9, 200, 80)
	v102ApplySample(t, db, "inst-1", v102DayMS(10, 12), storage.ChannelATotals{Requests: 1, Prompt: 100, Cached: 0, Written: 50})
	v102ApplySample(t, db, "inst-1", v102DayMS(0, 9), storage.ChannelATotals{Requests: 2, Prompt: 300, Cached: 0, Written: 130})
	if _, err := db.RecordGap("monitor_restart", "inst-1", v102DayStr(10), 0, v102DayMS(10, 1), 10, "test", time.Now()); err != nil {
		t.Fatal(err)
	}

	v102DoCleanup(t, env, "all", "all")

	ov := env.get(t, "/api/v1/overview")
	todayObj := ov["today"].(map[string]any)
	if int64(todayObj["total_tokens"].(float64)) != 0 || int64(todayObj["request_count"].(float64)) != 0 {
		t.Errorf("overview.today 应全零: %v", todayObj)
	}
	if gaps := ov["today_gaps"].([]any); len(gaps) != 0 {
		t.Errorf("overview.today_gaps 应为空: %v", gaps)
	}
	sum := env.get(t, "/api/v1/usage/summary?range=today")
	if st, sr, sc := v102SummaryTotals(t, sum); st != 0 || sr != 0 || sc != "empty" {
		t.Errorf("summary(today) = %d/%d/%q, want 0/0/empty", st, sr, sc)
	}
	hourly := env.get(t, "/api/v1/usage/hourly")
	if len(hourly["buckets"].([]any)) != 0 {
		t.Error("hourly(缺省今日) 应为空数组")
	}
	daily := env.get(t, "/api/v1/usage/daily")
	if int64(daily["page"].(map[string]any)["total"].(float64)) != 0 {
		t.Error("daily 分页应为空")
	}
	reqs := env.get(t, "/api/v1/usage/requests")
	if int64(reqs["page"].(map[string]any)["total"].(float64)) != 0 {
		t.Error("requests 分页应为空")
	}
	st := env.get(t, "/api/v1/usage/status")
	if int64(st["first_recorded_at"].(float64)) != 0 {
		t.Errorf("status.first_recorded_at = %v, want 0", st["first_recorded_at"])
	}
	if st["completeness"] != "empty" {
		t.Errorf("status.completeness = %v, want empty", st["completeness"])
	}
	// reconciliation 在 diagnostics（v1.0.6 §3 拆分）：无首条记录 → null。
	dg := env.get(t, "/api/v1/usage/diagnostics")
	if dg["reconciliation"] != nil {
		t.Errorf("diagnostics.reconciliation 应为 null（无首条记录）: %v", dg["reconciliation"])
	}
	if gaps := st["recent_gaps"].([]any); len(gaps) != 0 {
		t.Errorf("status.recent_gaps 应为空: %v", gaps)
	}
}

// ---------------------------------------------------------------------------
// 场景 5：连续清理两次 → 幂等（第二次无可删、状态不变、revision 递增）。
// ---------------------------------------------------------------------------

func TestCleanupAPITwiceConsecutiveIdempotent(t *testing.T) {
	env := newV102Env(t, true)
	db := env.db
	v102SeedRequest(t, db, "old-1", 10, 1, 100, 50)
	v102SeedRequest(t, db, "old-2", 40, 1, 100, 50)
	v102ApplySample(t, db, "inst-1", v102DayMS(10, 12), storage.ChannelATotals{Requests: 1, Prompt: 100, Cached: 0, Written: 50})
	v102ApplySample(t, db, "inst-1", v102DayMS(40, 12), storage.ChannelATotals{Requests: 2, Prompt: 200, Cached: 0, Written: 100})

	first := v102DoCleanup(t, env, "history", "30d")
	if first["ok"] != true {
		t.Fatalf("第一次清理 ok = %v", first["ok"])
	}
	if rev, _ := first["revision"].(float64); rev != 1 {
		t.Errorf("第一次 revision = %v, want 1", rev)
	}
	countsAfterFirst := env.snapshotCounts(t)

	second := v102DoCleanup(t, env, "history", "30d")
	if second["ok"] != true {
		t.Fatalf("第二次清理 ok = %v", second["ok"])
	}
	deleted := second["deleted"].(map[string]any)
	for _, k := range []string{"requests", "hourly_buckets", "daily_rows", "gaps"} {
		if int64(deleted[k].(float64)) != 0 {
			t.Errorf("第二次清理 %s = %v, want 0（幂等）", k, deleted[k])
		}
	}
	if rev, _ := second["revision"].(float64); rev != 2 {
		t.Errorf("第二次 revision = %v, want 2", rev)
	}
	countsAfterSecond := env.snapshotCounts(t)
	if fmtCountMap(countsAfterFirst) != fmtCountMap(countsAfterSecond) {
		t.Errorf("第二次清理改变了状态: %v → %v", countsAfterFirst, countsAfterSecond)
	}
}

// ---------------------------------------------------------------------------
// 场景 6：页面后台期间清理 → 服务端状态与客户端在否无关；事件负载为全量失效。
// 后台客户端重连后靠 snapshot 收敛；服务端保证：有无订阅者数据状态一致，
// 且 all 清理事件是「全量失效」语义（affected_dates 空 + today 全零）。
// ---------------------------------------------------------------------------

func TestCleanupAPIServerStateIndependentOfClients(t *testing.T) {
	seed := func(env *v102Env) {
		v102SeedRequest(t, env.db, "old-1", 10, 1, 100, 50)
		v102ApplySample(t, env.db, "inst-1", v102DayMS(10, 12), storage.ChannelATotals{Requests: 1, Prompt: 100, Cached: 0, Written: 50})
		v102ApplySample(t, env.db, "inst-1", v102DayMS(0, 9), storage.ChannelATotals{Requests: 2, Prompt: 300, Cached: 0, Written: 130})
	}
	envWith := newV102Env(t, true)     // 有订阅者
	envWithout := newV102Env(t, false) // 页面全部后台/断开
	seed(envWith)
	seed(envWithout)

	v102DoCleanup(t, envWith, "all", "all")
	v102DoCleanup(t, envWithout, "all", "all")

	// 数据状态与客户端在否无关。
	if fmtCountMap(envWith.snapshotCounts(t)) != fmtCountMap(envWithout.snapshotCounts(t)) {
		t.Errorf("有/无订阅者的清理后状态不一致: %v vs %v",
			envWith.snapshotCounts(t), envWithout.snapshotCounts(t))
	}
	cpA, err := envWith.db.GetCheckpoint("inst-1")
	if err != nil {
		t.Fatal(err)
	}
	cpB, err := envWithout.db.GetCheckpoint("inst-1")
	if err != nil {
		t.Fatal(err)
	}
	if cpA.Generation != cpB.Generation || cpA.BaselinePendingConfirm != cpB.BaselinePendingConfirm ||
		cpA.TotalsPromptAtCheckpoint != cpB.TotalsPromptAtCheckpoint {
		t.Errorf("检查点状态不一致: %+v vs %+v", cpA, cpB)
	}

	// 有订阅者侧：恰好一个全量失效力事件（后台客户端重连后据此+snapshot 收敛）。
	calls := envWith.notifier.calls()
	if len(calls) != 1 {
		t.Fatalf("notifier 收到 %d 个事件, want 1", len(calls))
	}
	f := calls[0]
	if len(f.AffectedDates) != 0 {
		t.Errorf("all 清理事件 affected_dates 应为空数组: %v", f.AffectedDates)
	}
	if f.Today == nil || *f.Today != (model.TodayStats{}) {
		t.Errorf("all 清理事件 today 应全零: %+v", f.Today)
	}
	if !f.RequestHistoryChanged {
		t.Error("all 清理事件 request_history_changed 应为 true")
	}
	if len(f.ChangedBuckets) != 0 {
		t.Errorf("all 清理事件 changed_buckets 应为空: %v", f.ChangedBuckets)
	}
}

// ---------------------------------------------------------------------------
// 场景 7：被删数据不得在任何页面复活——通道B环形重投递（水位过滤）×
// 通道A重放 × API 各页面交叉。
// ---------------------------------------------------------------------------

func TestCleanupAPIDeletedDataNeverRevives(t *testing.T) {
	env := newV102Env(t, true)
	db := env.db
	oldDay := v102DayStr(10)
	today := v102DayStr(0)

	// 清理前：day-10 三条明细 + 日行；检查点水位 3。
	v102SeedRequest(t, db, "r_0001", 10, 1, 100, 50)
	v102SeedRequest(t, db, "r_0002", 10, 2, 100, 50)
	v102SeedRequest(t, db, "r_0003", 10, 3, 100, 50)
	b0 := storage.ChannelATotals{Requests: 1, Prompt: 100, Cached: 0, Written: 50}
	b1 := storage.ChannelATotals{Requests: 4, Prompt: 400, Cached: 0, Written: 200}
	v102ApplySample(t, db, "inst-1", v102DayMS(10, 12), b0)
	v102ApplySample(t, db, "inst-1", v102DayMS(10, 13), b1)
	cp, err := db.GetCheckpoint("inst-1")
	if err != nil {
		t.Fatal(err)
	}
	cp.LastRequestIDSeq = 3
	if err := db.SetCheckpoint(cp); err != nil {
		t.Fatal(err)
	}

	// 清空全部（引擎离线：保留基线 b1 + 待确认；水位未知 → 保持 3）。
	v102DoCleanup(t, env, "all", "all")
	cp, err = db.GetCheckpoint("inst-1")
	if err != nil {
		t.Fatal(err)
	}
	if cp.LastRequestIDSeq != 3 || cp.TotalsPromptAtCheckpoint != b1.Prompt || !cp.BaselinePendingConfirm {
		t.Fatalf("清理后检查点错误: %+v", cp)
	}

	// 通道B：环形列表重投递旧请求（序号 1–3）与新请求（序号 4）——
	// 采集侧规则：序号 ≤ 水位过滤。
	ring := []struct {
		id  string
		seq int64
		at  int64
	}{
		{"r_0001", 1, v102DayMS(10, 1)},
		{"r_0002", 2, v102DayMS(10, 2)},
		{"r_0003", 3, v102DayMS(10, 3)},
		{"r_0004", 4, v102DayMS(0, 9)},
	}
	var toWrite []storage.RequestLogRow
	for _, r := range ring {
		if r.seq > cp.LastRequestIDSeq {
			toWrite = append(toWrite, storage.RequestLogRow{
				ID: r.id, EngineInstanceID: "inst-1", Model: "m1", StartedAt: r.at,
				Status: "completed", InputTokens: 100, OutputTokens: 50, TotalTokens: 150, DurationMs: 1,
			})
		}
	}
	if _, err := db.UpsertRequestLog(toWrite); err != nil {
		t.Fatal(err)
	}

	// 通道A：重放基线累计 b1 → no_change（被删日行不复活）；再落一笔今日新增。
	if r := v102ApplySample(t, db, "inst-1", time.Now().UnixMilli(), b1); r.Outcome != storage.OutcomeNoChange {
		t.Errorf("重放基线 outcome = %s, want no_change", r.Outcome)
	}
	b2 := storage.ChannelATotals{Requests: 6, Prompt: 700, Cached: 0, Written: 350}
	if r := v102ApplySample(t, db, "inst-1", time.Now().UnixMilli(), b2); r.Outcome != storage.OutcomeApplied {
		t.Fatalf("今日新增 outcome = %s, want applied", r.Outcome)
	}

	// 任何页面都不得出现被删的 day-10。
	daily := env.get(t, "/api/v1/usage/daily?from="+v102DayStr(30)+"&to="+today)
	for _, item := range daily["page"].(map[string]any)["items"].([]any) {
		if item.(map[string]any)["date"] == oldDay {
			t.Error("daily 分页复活了被删的 day-10")
		}
	}
	reqs := env.get(t, "/api/v1/usage/requests?from="+v102DayStr(30)+"&to="+today)
	if int64(reqs["page"].(map[string]any)["total"].(float64)) != 1 {
		t.Errorf("requests 分页应只剩新请求 1 条: %v", reqs["page"])
	}
	hourlyOld := env.get(t, "/api/v1/usage/hourly?date="+oldDay)
	if len(hourlyOld["buckets"].([]any)) != 0 {
		t.Error("hourly(day-10) 复活了")
	}
	trend := env.get(t, "/api/v1/usage/trend?range=custom&from="+oldDay+"&to="+today+"&granularity=day")
	for _, p := range trend["points"].([]any) {
		pt := p.(map[string]any)
		ts := int64(pt["ts"].(float64))
		if time.UnixMilli(ts).Format("2006-01-02") == oldDay {
			if int64(pt["input_tokens"].(float64)) != 0 || int64(pt["output_tokens"].(float64)) != 0 {
				t.Error("trend 的 day-10 桶复活了")
			}
		}
	}
	// 今日页面：通道A新增量 + 新明细并存（通道B不写聚合，聚合只含通道A增量）。
	sum := env.get(t, "/api/v1/usage/summary?range=today")
	st, sr, _ := v102SummaryTotals(t, sum)
	if st != b2.Prompt+b2.Written-b1.Prompt-b1.Written || sr != b2.Requests-b1.Requests {
		t.Errorf("今日 summary = %d/%d, want %d/%d（通道A增量）", st, sr,
			b2.Prompt+b2.Written-b1.Prompt-b1.Written, b2.Requests-b1.Requests)
	}
}

// ---------------------------------------------------------------------------
// 跨天：引擎空闲/离线，新一天 usage/summary?range=today 等返回空/零而非昨日值。
// ---------------------------------------------------------------------------

func TestDayBoundaryAPIEngineIdleTodayReturnsZero(t *testing.T) {
	env := newV102Env(t, true)
	db := env.db
	// 只有昨天的数据（引擎整夜空闲/离线）。
	yesterday := v102DayStr(1)
	today := v102DayStr(0)
	v102SeedRequest(t, db, "y_0001", 1, 12, 150, 70)
	// 两笔通道A样本：首观测立基线，第二笔才落昨日日行（含 1 笔请求）。
	v102ApplySample(t, db, "inst-1", v102DayMS(1, 12), storage.ChannelATotals{Requests: 1, Prompt: 90, Cached: 0, Written: 40})
	v102ApplySample(t, db, "inst-1", v102DayMS(1, 13), storage.ChannelATotals{Requests: 2, Prompt: 150, Cached: 0, Written: 70})

	health := env.get(t, "/api/v1/health")
	serverToday, _ := health["server_today"].(string)
	if serverToday != today {
		t.Fatalf("前置失败: server_today = %q, want %q", serverToday, today)
	}

	// summary?range=today：空/零，不是昨日值。
	sum := env.get(t, "/api/v1/usage/summary?range=today")
	s := sum["summary"].(map[string]any)
	if s["from"] != today || s["to"] != today {
		t.Errorf("summary range=today 的 from/to = %v/%v, want %q", s["from"], s["to"], today)
	}
	if st, sr, sc := v102SummaryTotals(t, sum); st != 0 || sr != 0 || sc != "empty" {
		t.Errorf("新一天 summary(today) = %d/%d/%q, want 0/0/empty（不得残留昨日）", st, sr, sc)
	}

	// hourly 缺省日期 = 今日，桶为空数组。
	hourly := env.get(t, "/api/v1/usage/hourly")
	if hourly["date"] != serverToday {
		t.Errorf("hourly 缺省 date = %v, want %q", hourly["date"], serverToday)
	}
	if len(hourly["buckets"].([]any)) != 0 {
		t.Error("新一天 hourly 应为空数组（不得残留昨日桶）")
	}

	// overview.today 全零。
	ov := env.get(t, "/api/v1/overview")
	todayObj := ov["today"].(map[string]any)
	if int64(todayObj["total_tokens"].(float64)) != 0 || int64(todayObj["request_count"].(float64)) != 0 {
		t.Errorf("新一天 overview.today 应全零: %v", todayObj)
	}

	// trend?range=today：24 个零小时桶。
	trend := env.get(t, "/api/v1/usage/trend?range=today")
	pts := trend["points"].([]any)
	if len(pts) != 24 {
		t.Fatalf("trend(today) 点数 = %d, want 24", len(pts))
	}
	for _, p := range pts {
		pt := p.(map[string]any)
		if int64(pt["input_tokens"].(float64)) != 0 || int64(pt["output_tokens"].(float64)) != 0 {
			t.Errorf("新一天 trend 出现非零桶（残留昨日）: %v", pt)
		}
	}

	// daily 默认窗口：只有昨日行，今日缺席。
	daily := env.get(t, "/api/v1/usage/daily")
	items := daily["page"].(map[string]any)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["date"] != yesterday {
		t.Errorf("daily 应只含昨日行: %v", items)
	}

	// requests 今日窗口：空。
	reqs := env.get(t, "/api/v1/usage/requests?from="+today+"&to="+today)
	if int64(reqs["page"].(map[string]any)["total"].(float64)) != 0 {
		t.Error("新一天 requests(today) 应为空")
	}

	// status：首条记录锚定昨日；对账窗口 [昨日,今日] 缺今日日行 → partial
	// （通道A无法背书缺失日，既有口径）。
	st := env.get(t, "/api/v1/usage/status")
	if st["completeness"] != "partial" {
		t.Errorf("status.completeness = %v, want partial（窗口缺今日日行）", st["completeness"])
	}
}
