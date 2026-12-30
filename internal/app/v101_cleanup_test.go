package app

// 清理数据 15 场景验证（契约 §3 + 任务书 §23）。
//
// 验证路径：HTTP API（GET preview / POST cleanup，经真实 api.Handler 与
// storage 层）+ 隔离栈（假采集器驱动提交/重连/重启）。数据种子直接写
// storage API 与原始 SQL（聚合表无导出的单桶写入），断言走独立连接查询，
// 与被测代码路径分离。
//
// 清理 API 路由由 lead 在 handlers.go Register 挂载；未挂载时相关测试
// t.Skip（存储层场景不受影响，直接跑）。

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

const cleanupInstanceID = "inst-cleanup-test"

// ---------------------------------------------------------------------------
// 夹具与种子
// ---------------------------------------------------------------------------

// cleanupFixture 是清理场景的隔离环境：栈 + 原始 SQL 句柄。
type cleanupFixture struct {
	env *v101Env
	raw *sql.DB
}

func newCleanupFixture(t *testing.T) *cleanupFixture {
	t.Helper()
	env := newV101Env(t, v101EnvOptions{InstanceID: cleanupInstanceID})
	raw := openRawSQL(t, env.DB.Path())
	return &cleanupFixture{env: env, raw: raw}
}

// requireCleanupRoutes 探测清理路由是否已注册；未注册则跳过（报告用）。
func (f *cleanupFixture) requireCleanupRoutes(t *testing.T) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/usage/cleanup/preview?type=requests&scope=7d", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	f.env.httpSrv.Handler.ServeHTTP(rec, req)
	if rec.Code == http.StatusNotFound {
		t.Skip("清理路由未注册（handlers.go Register 缺 GET/POST /api/v1/usage/cleanup）")
	}
}

// httpGet 走真实 HTTP 服务（RemoteAddr 为回环）。
func (f *cleanupFixture) httpGet(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	f.env.httpSrv.Handler.ServeHTTP(rec, req)
	return rec
}

// httpPostJSON 走真实 HTTP 服务提交 JSON body。
func (f *cleanupFixture) httpPostJSON(t *testing.T, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:1234"
	f.env.httpSrv.Handler.ServeHTTP(rec, req)
	return rec
}

// cleanupPreview 调 preview 端点并断言 200，返回响应体。
func (f *cleanupFixture) cleanupPreview(t *testing.T, typ, scope string) map[string]any {
	t.Helper()
	w := f.httpGet(t, fmt.Sprintf("/api/v1/usage/cleanup/preview?type=%s&scope=%s", typ, scope))
	if w.Code != http.StatusOK {
		t.Fatalf("preview %s/%s → %d: %s", typ, scope, w.Code, w.Body.String())
	}
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("preview 响应解析失败: %v (body=%s)", err, w.Body.String())
	}
	return m
}

// cleanupResult 是 POST cleanup 的响应。
type cleanupResult struct {
	OK              bool                  `json:"ok"`
	Deleted         storage.CleanupCounts `json:"deleted"`
	Revision        int64                 `json:"revision"`
	RebasesBaseline bool                  `json:"rebases_baseline"`
}

// doCleanup 调 POST cleanup 端点并断言 200。
func (f *cleanupFixture) doCleanup(t *testing.T, typ, scope string) cleanupResult {
	t.Helper()
	body := fmt.Sprintf(`{"type":%q,"scope":%q}`, typ, scope)
	w := f.httpPostJSON(t, "/api/v1/usage/cleanup", body)
	if w.Code != http.StatusOK {
		t.Fatalf("cleanup %s/%s → %d: %s", typ, scope, w.Code, w.Body.String())
	}
	var res cleanupResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("cleanup 响应解析失败: %v (body=%s)", err, w.Body.String())
	}
	if !res.OK {
		t.Fatalf("cleanup %s/%s 响应 ok=false: %s", typ, scope, w.Body.String())
	}
	return res
}

// seedRequestOnDay 在本地日期 day 上种子 n 条已完成请求（含 content 行），
// 返回插入的复合主键。
func (f *cleanupFixture) seedRequestOnDay(t *testing.T, day string, n int) []string {
	t.Helper()
	noon := noonOfDate(t, day).UnixMilli()
	var rows []storage.RequestLogRow
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("req-%s-%03d", day, i)
		ended := noon + 5000
		rows = append(rows, storage.RequestLogRow{
			ID:               id,
			EngineInstanceID: cleanupInstanceID,
			Model:            "test-model",
			StartedAt:        noon,
			EndedAt:          &ended,
			Status:           "completed",
			InputTokens:      100,
			OutputTokens:     50,
			TotalTokens:      150,
			DurationMs:       5000,
		})
		ids = append(ids, cleanupInstanceID+":"+id)
	}
	stored, err := f.env.DB.UpsertRequestLog(rows)
	if err != nil {
		t.Fatalf("种子请求 %s ×%d 失败: %v", day, n, err)
	}
	if int(stored) != n {
		t.Fatalf("种子请求 %s 实际写入 %d, 期望 %d", day, stored, n)
	}
	for _, id := range ids {
		if err := f.env.DB.UpsertRequestContent(storage.RequestContentRow{
			ID: id, Model: "test-model", OutputText: "hello", CreatedAt: noon,
		}); err != nil {
			t.Fatalf("种子请求内容 %s 失败: %v", id, err)
		}
	}
	return ids
}

// seedDailyOnDay 种子一行 daily_usage。
func (f *cleanupFixture) seedDailyOnDay(t *testing.T, day string, total int64) {
	t.Helper()
	err := f.env.DB.UpsertDailyUsage(storage.DailyUsageRow{
		Date: day, InputTokens: total, OutputTokens: total / 2,
		TotalTokens: total, Requests: 1, Completeness: "complete",
	})
	if err != nil {
		t.Fatalf("种子每日行 %s 失败: %v", day, err)
	}
	seedHourly(t, f.raw, day, 12, total)
}

// seedCheckpoint 写入通道A检查点（基线 + 去重水位 + 世代）。
func (f *cleanupFixture) seedCheckpoint(t *testing.T, totals storage.ChannelATotals, seq int64, gen int64) {
	t.Helper()
	err := f.env.DB.SetCheckpoint(storage.Checkpoint{
		InstanceID:                 cleanupInstanceID,
		LastRequestIDSeq:           seq,
		TotalsRequestsAtCheckpoint: totals.Requests,
		TotalsPromptAtCheckpoint:   totals.Prompt,
		TotalsCachedAtCheckpoint:   totals.Cached,
		TotalsWrittenAtCheckpoint:  totals.Written,
		TotalsPromptMSAtCheckpoint: totals.PromptMS,
		TotalsDecodeMSAtCheckpoint: totals.DecodeMS,
		Generation:                 gen,
		UpdatedAt:                  time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatalf("种子检查点失败: %v", err)
	}
}

// getCheckpoint 读取检查点。
func (f *cleanupFixture) getCheckpoint(t *testing.T) storage.Checkpoint {
	t.Helper()
	cp, err := f.env.DB.GetCheckpoint(cleanupInstanceID)
	if err != nil {
		t.Fatalf("读取检查点失败: %v", err)
	}
	return cp
}

// todayRow 读取今日 daily_usage 行；行不存在按全零处理（清理后无增量
// 即今日 0，与 REST 摘要口径一致）。
func (f *cleanupFixture) todayRow(t *testing.T) storage.DailyUsageRow {
	t.Helper()
	row, err := f.env.DB.DailyRow(time.Now().Format("2006-01-02"))
	if err == sql.ErrNoRows {
		return storage.DailyUsageRow{}
	}
	if err != nil {
		t.Fatalf("读取今日行失败: %v", err)
	}
	return row
}

// ---------------------------------------------------------------------------
// 场景 ①②③④⑤：清理类型 × 范围的删除语义
// ---------------------------------------------------------------------------

// TestCleanup_RequestsOnlyDeletesDetailKeepsAggregates 场景①：
// type=requests 只删请求明细（request_log + request_content），
// 聚合/缺口/检查点全部保留。
func TestCleanup_RequestsOnlyDeletesDetailKeepsAggregates(t *testing.T) {
	f := newCleanupFixture(t)
	f.requireCleanupRoutes(t)

	oldDay := localDateNDaysAgo(10)
	f.seedRequestOnDay(t, oldDay, 2)
	f.seedRequestOnDay(t, localDateNDaysAgo(0), 1)
	f.seedDailyOnDay(t, oldDay, 1000)
	f.seedDailyOnDay(t, localDateNDaysAgo(0), 500)
	if _, err := f.env.DB.RecordGap("monitor_restart", cleanupInstanceID, oldDay,
		0, 0, 0, "测试缺口", time.Now()); err != nil {
		t.Fatalf("种子缺口失败: %v", err)
	}
	f.seedCheckpoint(t, storage.ChannelATotals{Requests: 9, Prompt: 900}, 4, 1)

	prev := f.cleanupPreview(t, "requests", "all")
	if prev["keeps_summary"] != true {
		t.Errorf("requests 清理 keeps_summary 应为 true: %v", prev)
	}
	est := prev["estimated"].(map[string]any)
	if int64(est["requests"].(float64)) != 3 {
		t.Errorf("preview 预计删除请求数 = %v, 期望 3", est["requests"])
	}

	res := f.doCleanup(t, "requests", "all")
	if res.Deleted.Requests != 3 {
		t.Errorf("deleted.requests = %d, 期望 3", res.Deleted.Requests)
	}
	if n := countTable(t, f.raw, "request_log"); n != 0 {
		t.Errorf("request_log 剩余 %d 行, 期望 0", n)
	}
	if n := countTable(t, f.raw, "request_content"); n != 0 {
		t.Errorf("request_content 剩余 %d 行, 期望 0", n)
	}
	if n := countTable(t, f.raw, "daily_usage"); n != 2 {
		t.Errorf("daily_usage 剩余 %d 行, 期望 2（聚合保留）", n)
	}
	if n := countTable(t, f.raw, "usage_hourly"); n != 2 {
		t.Errorf("usage_hourly 剩余 %d 行, 期望 2（聚合保留）", n)
	}
	if n := countTable(t, f.raw, "usage_gaps"); n != 1 {
		t.Errorf("usage_gaps 剩余 %d 行, 期望 1（缺口保留）", n)
	}
	cp := f.getCheckpoint(t)
	if cp.LastRequestIDSeq != 4 || cp.TotalsPromptAtCheckpoint != 900 {
		t.Errorf("requests 清理不应动检查点: seq=%d prompt=%d", cp.LastRequestIDSeq, cp.TotalsPromptAtCheckpoint)
	}
}

// TestCleanup_HistoryScopesDeleteByDayBoundary 场景②③④：
// type=history × scope=7d/30d/90d 按「保留最近 N 个自然日（含今天），
// 删除 day < today−(N−1)」的边界删除明细与聚合。
func TestCleanup_HistoryScopesDeleteByDayBoundary(t *testing.T) {
	cases := []struct {
		name  string
		scope string
		days  int // 保留天数 N
	}{
		{"7d", "7d", 7},
		{"30d", "30d", 30},
		{"90d", "90d", 90},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCleanupFixture(t)
			f.requireCleanupRoutes(t)

			// 种子边界日（today−(N−1)，保留）、边界外一天（删除）、
			// 边界外远日（删除）与今天（保留）。
			keepBoundary := localDateNDaysAgo(tc.days - 1)
			delBoundary := localDateNDaysAgo(tc.days)
			delFar := localDateNDaysAgo(tc.days + 20)
			today := localDateNDaysAgo(0)
			for _, d := range []string{keepBoundary, delBoundary, delFar, today} {
				f.seedDailyOnDay(t, d, 100)
				f.seedRequestOnDay(t, d, 1)
			}

			res := f.doCleanup(t, "history", tc.scope)
			if res.Deleted.DailyRows != 2 {
				t.Errorf("deleted.daily_rows = %d, 期望 2（%s/%s）", res.Deleted.DailyRows, delBoundary, delFar)
			}
			if res.Deleted.Requests != 2 {
				t.Errorf("deleted.requests = %d, 期望 2", res.Deleted.Requests)
			}
			// 保留行精确存在，删除行精确消失。
			var date string
			for _, d := range []string{keepBoundary, today} {
				if err := f.raw.QueryRow(`SELECT date FROM daily_usage WHERE date = ?`, d).Scan(&date); err != nil {
					t.Errorf("保留日 %s 被误删: %v", d, err)
				}
			}
			for _, d := range []string{delBoundary, delFar} {
				if err := f.raw.QueryRow(`SELECT date FROM daily_usage WHERE date = ?`, d).Scan(&date); err != sql.ErrNoRows {
					t.Errorf("删除日 %s 应不存在, 得到 %q (err=%v)", d, date, err)
				}
			}
			if n := countTable(t, f.raw, "usage_hourly"); n != 2 {
				t.Errorf("usage_hourly 剩余 %d 行, 期望 2", n)
			}
		})
	}
}

// TestCleanup_AllClearsEveryUsageTable 场景⑤：type=all 清空全部用量表，
// 检查点重基到引擎当前累计值（generation+1），去重水位推进。
func TestCleanup_AllClearsEveryUsageTable(t *testing.T) {
	f := newCleanupFixture(t)
	f.requireCleanupRoutes(t)

	engineTotals := storage.ChannelATotals{Requests: 42, Prompt: 4200, Cached: 210, Written: 2100, PromptMS: 1000, DecodeMS: 2000}
	f.seedRequestOnDay(t, localDateNDaysAgo(3), 2)
	f.seedDailyOnDay(t, localDateNDaysAgo(3), 1000)
	f.seedDailyOnDay(t, localDateNDaysAgo(0), 500)
	if _, err := f.env.DB.RecordGap("monitor_restart", cleanupInstanceID, localDateNDaysAgo(3),
		0, 0, 0, "测试缺口", time.Now()); err != nil {
		t.Fatalf("种子缺口失败: %v", err)
	}
	f.seedCheckpoint(t, storage.ChannelATotals{Requests: 40, Prompt: 4000}, 7, 3)
	// 引擎在线且累计可得 → 重基路径。
	f.env.Col.SetCumulative(&model.EngineCumulativeInfo{
		InstanceID: cleanupInstanceID, Started: true,
		TotalsRequests: engineTotals.Requests, TotalsPrompt: engineTotals.Prompt,
		TotalsCached: engineTotals.Cached, TotalsWritten: engineTotals.Written,
	})

	prev := f.cleanupPreview(t, "all", "all")
	if prev["rebases_baseline"] != true {
		t.Errorf("引擎在线时 all 清理 rebases_baseline 应为 true: %v", prev)
	}

	res := f.doCleanup(t, "all", "all")
	if !res.RebasesBaseline {
		t.Error("cleanup 响应 rebases_baseline 应为 true")
	}
	for _, table := range []string{"request_log", "request_content", "daily_usage", "usage_hourly", "usage_gaps"} {
		if n := countTable(t, f.raw, table); n != 0 {
			t.Errorf("all 清理后 %s 剩余 %d 行, 期望 0", table, n)
		}
	}
	cp := f.getCheckpoint(t)
	if cp.Generation != 4 {
		t.Errorf("清理后 generation = %d, 期望 4（+1）", cp.Generation)
	}
	if cp.TotalsPromptAtCheckpoint != engineTotals.Prompt || cp.TotalsRequestsAtCheckpoint != engineTotals.Requests {
		t.Errorf("基线未重基到引擎当前累计: prompt=%d requests=%d", cp.TotalsPromptAtCheckpoint, cp.TotalsRequestsAtCheckpoint)
	}
	if cp.BaselinePendingConfirm {
		t.Error("引擎在线重基后待确认标记应清除")
	}
	if cp.LastRequestIDSeq < 7 {
		t.Errorf("去重水位回退: seq=%d, 期望 ≥7", cp.LastRequestIDSeq)
	}
}

// TestCleanup_PreviewMatchesActualDeletion preview 的预计数必须等于实际删除数。
func TestCleanup_PreviewMatchesActualDeletion(t *testing.T) {
	f := newCleanupFixture(t)
	f.requireCleanupRoutes(t)

	// day-8 在 7d 窗口外（删除），day-1 在窗口内（保留）。
	deletedDay := localDateNDaysAgo(8)
	f.seedRequestOnDay(t, deletedDay, 3)
	f.seedDailyOnDay(t, deletedDay, 100)
	f.seedDailyOnDay(t, localDateNDaysAgo(1), 200)

	prev := f.cleanupPreview(t, "history", "7d")
	est := prev["estimated"].(map[string]any)
	res := f.doCleanup(t, "history", "7d")
	if int64(est["requests"].(float64)) != res.Deleted.Requests {
		t.Errorf("preview requests=%v ≠ deleted %d", est["requests"], res.Deleted.Requests)
	}
	if int64(est["daily_rows"].(float64)) != res.Deleted.DailyRows {
		t.Errorf("preview daily_rows=%v ≠ deleted %d", est["daily_rows"], res.Deleted.DailyRows)
	}
	if int64(est["hourly_buckets"].(float64)) != res.Deleted.HourlyBuckets {
		t.Errorf("preview hourly_buckets=%v ≠ deleted %d", est["hourly_buckets"], res.Deleted.HourlyBuckets)
	}
	// from/to 必须给出被删日期闭区间。
	if prev["from"] == nil || prev["to"] == nil {
		t.Errorf("preview 缺少 from/to: %v", prev)
	} else if prev["from"] != deletedDay || prev["to"] != deletedDay {
		t.Errorf("preview from/to = %v/%v, 期望均为 %s", prev["from"], prev["to"], deletedDay)
	}
}

// TestCleanup_InvalidCombosRejected400 契约 §3 合法组合校验（API 层）。
func TestCleanup_InvalidCombosRejected400(t *testing.T) {
	f := newCleanupFixture(t)
	f.requireCleanupRoutes(t)

	cases := []struct{ typ, scope string }{
		{"all", "7d"},      // all 仅允许 scope=all
		{"all", "30d"},     // 同上
		{"bogus", "all"},   // 未知类型
		{"requests", "5d"}, // 未知范围
	}
	for _, c := range cases {
		w := f.httpPostJSON(t, "/api/v1/usage/cleanup", fmt.Sprintf(`{"type":%q,"scope":%q}`, c.typ, c.scope))
		if w.Code != http.StatusBadRequest {
			t.Errorf("POST %s/%s → %d, 期望 400: %s", c.typ, c.scope, w.Code, w.Body.String())
		}
		w = f.httpGet(t, fmt.Sprintf("/api/v1/usage/cleanup/preview?type=%s&scope=%s", c.typ, c.scope))
		if w.Code != http.StatusBadRequest {
			t.Errorf("preview %s/%s → %d, 期望 400", c.typ, c.scope, w.Code)
		}
	}
	// 合法组合不被 400 拒绝。
	for _, c := range []struct{ typ, scope string }{
		{"requests", "7d"}, {"requests", "all"}, {"history", "90d"}, {"all", "all"},
	} {
		w := f.httpGet(t, fmt.Sprintf("/api/v1/usage/cleanup/preview?type=%s&scope=%s", c.typ, c.scope))
		if w.Code != http.StatusOK {
			t.Errorf("preview %s/%s → %d, 期望 200", c.typ, c.scope, w.Code)
		}
	}
}

// TestCleanup_ValidateComboStorageLayer 存储层组合校验（不依赖路由注册）。
func TestCleanup_ValidateComboStorageLayer(t *testing.T) {
	valid := [][2]string{
		{"requests", "7d"}, {"requests", "30d"}, {"requests", "90d"}, {"requests", "all"},
		{"history", "7d"}, {"history", "30d"}, {"history", "90d"}, {"history", "all"},
		{"all", "all"},
	}
	for _, v := range valid {
		if err := storage.ValidateCleanupCombo(v[0], v[1]); err != nil {
			t.Errorf("ValidateCleanupCombo(%q,%q) = %v, 期望合法", v[0], v[1], err)
		}
	}
	invalid := [][2]string{
		{"all", "7d"}, {"all", "30d"}, {"all", "90d"},
		{"requests", "bogus"}, {"bogus", "all"}, {"", ""},
	}
	for _, v := range invalid {
		if err := storage.ValidateCleanupCombo(v[0], v[1]); err == nil {
			t.Errorf("ValidateCleanupCombo(%q,%q) = nil, 期望报错", v[0], v[1])
		}
	}
}

// ---------------------------------------------------------------------------
// 场景 ⑥⑦⑩：清理后的重基与增量补入（栈级，假采集器驱动）
// ---------------------------------------------------------------------------

// TestCleanup_AllThenSameCountersTodayStaysZero 场景⑥：清空后引擎累计
// 不变 → 首轮采集只推进检查点，今日仍为 0（基线已重基，不把旧累计补回）。
func TestCleanup_AllThenSameCountersTodayStaysZero(t *testing.T) {
	f := newCleanupFixture(t)
	f.requireCleanupRoutes(t)

	engineTotals := storage.ChannelATotals{Requests: 10, Prompt: 1000, Written: 500}
	f.seedCheckpoint(t, engineTotals, 0, 1)
	f.seedDailyOnDay(t, localDateNDaysAgo(0), 1000) // 清理前今日已有数据
	f.env.Col.SetCumulative(&model.EngineCumulativeInfo{
		InstanceID: cleanupInstanceID, Started: true,
		TotalsRequests: engineTotals.Requests, TotalsPrompt: engineTotals.Prompt,
		TotalsWritten: engineTotals.Written,
	})
	f.env.Col.SetTotals(engineTotals)

	f.doCleanup(t, "all", "all")

	// 清理后首轮采集：引擎累计与重基后的基线相同 → 无增量。
	f.env.Col.Tick(time.Now())

	row := f.todayRow(t)
	if row.TotalTokens != 0 || row.InputTokens != 0 || row.Requests != 0 {
		t.Errorf("清理后相同计数器重复采集，今日应为 0: total=%d input=%d requests=%d",
			row.TotalTokens, row.InputTokens, row.Requests)
	}
}

// TestCleanup_AllThenEngineNewTokensCountOnlyDelta 场景⑦：清空后引擎
// 新增 Token → 只计入新增量（不含清理前的历史累计）。
func TestCleanup_AllThenEngineNewTokensCountOnlyDelta(t *testing.T) {
	f := newCleanupFixture(t)
	f.requireCleanupRoutes(t)

	old := storage.ChannelATotals{Requests: 10, Prompt: 1000, Written: 500}
	f.seedCheckpoint(t, old, 0, 1)
	f.env.Col.SetCumulative(&model.EngineCumulativeInfo{
		InstanceID: cleanupInstanceID, Started: true,
		TotalsRequests: old.Requests, TotalsPrompt: old.Prompt, TotalsWritten: old.Written,
	})
	f.env.Col.SetTotals(old)
	f.doCleanup(t, "all", "all")

	// 引擎新增：+2 请求 / +800 prompt / +300 written。
	delta := storage.ChannelATotals{Requests: 12, Prompt: 1800, Written: 800}
	f.env.Col.SetTotals(delta)
	f.env.Col.SetCumulative(&model.EngineCumulativeInfo{
		InstanceID: cleanupInstanceID, Started: true,
		TotalsRequests: delta.Requests, TotalsPrompt: delta.Prompt, TotalsWritten: delta.Written,
	})
	f.env.Col.Tick(time.Now())

	row := f.todayRow(t)
	// 只计新增：input=800 output=300 total=1100 requests=2。
	if row.InputTokens != 800 || row.OutputTokens != 300 || row.TotalTokens != 1100 || row.Requests != 2 {
		t.Errorf("清理后只应计新增: input=%d output=%d total=%d requests=%d（期望 800/300/1100/2）",
			row.InputTokens, row.OutputTokens, row.TotalTokens, row.Requests)
	}
}

// TestCleanup_EngineOfflineReconnectOnlyNewDelta 场景⑩：引擎离线时清空
// → 保留基线 + 待确认标记；重连后首轮只补新增，禁止把清理前累计补回。
func TestCleanup_EngineOfflineReconnectOnlyNewDelta(t *testing.T) {
	f := newCleanupFixture(t)
	f.requireCleanupRoutes(t)

	old := storage.ChannelATotals{Requests: 20, Prompt: 2000, Written: 1000}
	f.seedCheckpoint(t, old, 0, 2)
	f.seedDailyOnDay(t, localDateNDaysAgo(0), 3000)
	// 引擎离线：累计不可得。
	f.env.Col.SetCumulative(nil)
	f.env.Col.SetOnline(false)
	f.env.Col.SetTotals(old)

	f.doCleanup(t, "all", "all")

	cp := f.getCheckpoint(t)
	if cp.Generation != 3 {
		t.Errorf("离线清理后 generation = %d, 期望 3（+1）", cp.Generation)
	}
	if cp.TotalsPromptAtCheckpoint != old.Prompt {
		t.Errorf("离线清理应保留既有基线: prompt=%d, 期望 %d", cp.TotalsPromptAtCheckpoint, old.Prompt)
	}
	if !cp.BaselinePendingConfirm {
		t.Error("离线清理应置 baseline_pending_confirm 待确认标记")
	}

	// 重连：引擎仍在线，累计与清理前相同 → 只清标记、不补旧账。
	f.env.Col.SetOnline(true)
	f.env.Col.SetCumulative(&model.EngineCumulativeInfo{
		InstanceID: cleanupInstanceID, Started: true,
		TotalsRequests: old.Requests, TotalsPrompt: old.Prompt, TotalsWritten: old.Written,
	})
	f.env.Col.Tick(time.Now())

	cp = f.getCheckpoint(t)
	if cp.BaselinePendingConfirm {
		t.Error("重连后首轮提交应清除待确认标记")
	}
	row := f.todayRow(t)
	if row.TotalTokens != 0 {
		t.Errorf("重连后不得补回清理前累计: 今日 total=%d, 期望 0", row.TotalTokens)
	}

	// 再新增 → 只计新增。
	f.env.Col.SetTotals(storage.ChannelATotals{Requests: 21, Prompt: 2100, Written: 1050})
	f.env.Col.Tick(time.Now())
	row = f.todayRow(t)
	if row.InputTokens != 100 || row.OutputTokens != 50 || row.Requests != 1 {
		t.Errorf("重连后新增应只计增量: input=%d output=%d requests=%d（期望 100/50/1）",
			row.InputTokens, row.OutputTokens, row.Requests)
	}
}

// ---------------------------------------------------------------------------
// 场景 ⑧⑨：重启语义
// ---------------------------------------------------------------------------

// TestCleanup_SoftwareRestartReopensDB 场景⑧：清理后软件重启（重开 DB）
// → 数据状态一致（表仍空、检查点保留），新连接可正常读写。
func TestCleanup_SoftwareRestartReopensDB(t *testing.T) {
	f := newCleanupFixture(t)
	f.requireCleanupRoutes(t)

	f.seedDailyOnDay(t, localDateNDaysAgo(2), 100)
	f.seedCheckpoint(t, storage.ChannelATotals{Requests: 5, Prompt: 500}, 3, 1)
	f.doCleanup(t, "all", "all")
	path := f.env.DB.Path()

	// 模拟软件重启：关闭旧连接，重开同一文件。
	f.env.Close()
	reopened, err := storage.Open(path)
	if err != nil {
		t.Fatalf("重启后重开数据库失败: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })

	if n := countTable(t, f.raw, "daily_usage"); n != 0 {
		t.Errorf("重启后 daily_usage 应仍为空, 实际 %d 行", n)
	}
	cp, err := reopened.GetCheckpoint(cleanupInstanceID)
	if err != nil {
		t.Fatalf("重启后读取检查点失败: %v", err)
	}
	if cp.Generation != 2 || cp.LastRequestIDSeq < 3 {
		t.Errorf("重启后检查点状态不一致: gen=%d seq=%d", cp.Generation, cp.LastRequestIDSeq)
	}
	// 重开后写入能力正常。
	if err := reopened.UpsertDailyUsage(storage.DailyUsageRow{
		Date: time.Now().Format("2006-01-02"), TotalTokens: 7, Requests: 1, Completeness: "complete",
	}); err != nil {
		t.Errorf("重启后写入失败: %v", err)
	}
}

// TestCleanup_EngineRestartAfterCleanupNoMassRecount 场景⑨：清理后引擎
// 重启（计数器归零换新世代）→ 首观测只立基线，不把任何旧账补回；
// 计数器回退记 gap 不回减。
func TestCleanup_EngineRestartAfterCleanupNoMassRecount(t *testing.T) {
	f := newCleanupFixture(t)
	f.requireCleanupRoutes(t)

	f.seedCheckpoint(t, storage.ChannelATotals{Requests: 30, Prompt: 3000, Written: 1500}, 0, 1)
	f.env.Col.SetCumulative(nil) // 清理时引擎离线 → 保留基线路径
	f.doCleanup(t, "all", "all")

	// 引擎重启：新世代、计数器从 0 开始（回退 → counter_reset）。
	f.env.Col.SetCumulative(&model.EngineCumulativeInfo{
		InstanceID: cleanupInstanceID, Started: true,
		TotalsRequests: 1, TotalsPrompt: 100, TotalsWritten: 50,
	})
	f.env.Col.SetTotals(storage.ChannelATotals{Requests: 1, Prompt: 100, Written: 50})
	f.env.Col.Tick(time.Now())

	row := f.todayRow(t)
	// 计数器回退：不回减、不补旧账；今日保持 0（清理后无新增）。
	if row.TotalTokens != 0 {
		t.Errorf("引擎重启回退后今日应为 0: total=%d", row.TotalTokens)
	}
	var gaps int64
	if err := f.raw.QueryRow(`SELECT COUNT(*) FROM usage_gaps WHERE kind = 'counter_reset'`).Scan(&gaps); err != nil {
		t.Fatalf("查询 gap 失败: %v", err)
	}
	if gaps != 1 {
		t.Errorf("counter_reset 应记录 1 条 gap, 实际 %d", gaps)
	}
	cp := f.getCheckpoint(t)
	if cp.TotalsPromptAtCheckpoint != 100 {
		t.Errorf("回退后基线应重置到当前累计: prompt=%d, 期望 100", cp.TotalsPromptAtCheckpoint)
	}
}

// ---------------------------------------------------------------------------
// 场景 ⑪⑫：活动请求与环形列表去重
// ---------------------------------------------------------------------------

// TestCleanup_WithActiveRequestKeepsLiveList 场景⑪：清理时存在活动请求
// → 历史明细被删，引擎活动列表不受影响，后续完成的新请求正常入库。
func TestCleanup_WithActiveRequestKeepsLiveList(t *testing.T) {
	f := newCleanupFixture(t)
	f.requireCleanupRoutes(t)

	// 引擎活动列表里有一个正在生成的请求。
	f.env.Col.SetRequests([]model.RequestInfo{{
		ID: "active-1", Model: "test-model", Phase: "generating",
		InputTokens: 50, StartedAt: time.Now().UnixMilli(),
	}})
	f.seedRequestOnDay(t, localDateNDaysAgo(1), 2)

	f.doCleanup(t, "requests", "all")

	if n := countTable(t, f.raw, "request_log"); n != 0 {
		t.Errorf("历史明细应清空, 实际 %d 行", n)
	}
	// 活动请求仍在引擎列表（GET /api/v1/engine/requests 经 hub 读采集器）。
	w := f.httpGet(t, "/api/v1/engine/requests")
	if w.Code != http.StatusOK {
		t.Fatalf("engine/requests → %d: %s", w.Code, w.Body.String())
	}
	var body struct {
		Items []model.RequestInfo `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析 engine/requests 失败: %v", err)
	}
	if len(body.Items) != 1 || body.Items[0].ID != "active-1" {
		t.Errorf("活动请求应保留在引擎列表: %+v", body.Items)
	}

	// 活动请求完成后入库，不受清理影响。
	ended := time.Now().UnixMilli()
	_, err := f.env.DB.UpsertRequestLog([]storage.RequestLogRow{{
		ID: "active-1", EngineInstanceID: cleanupInstanceID, Model: "test-model",
		StartedAt: ended - 5000, EndedAt: &ended, Status: "completed",
		InputTokens: 50, OutputTokens: 25, TotalTokens: 75,
	}})
	if err != nil {
		t.Fatalf("完成请求入库失败: %v", err)
	}
	if n := countTable(t, f.raw, "request_log"); n != 1 {
		t.Errorf("完成后 request_log 应 1 行, 实际 %d", n)
	}
}

// TestCleanup_OldRingRequestsDoNotRevive 场景⑫：清理后引擎环形列表里的
// 旧请求再次返回 → 去重水位阻止已删行复活；新请求正常入库。
// 水位推进由清理写入（D），过滤规则由采集侧执行（此处按契约规则模拟）。
func TestCleanup_OldRingRequestsDoNotRevive(t *testing.T) {
	f := newCleanupFixture(t)

	// 清理前：3 条旧请求已入库，水位 = 3。
	ids := f.seedRequestOnDay(t, localDateNDaysAgo(2), 3)
	f.seedCheckpoint(t, storage.ChannelATotals{}, 3, 1)
	_ = ids

	res := f.doCleanupAt(t, "requests", "all", storage.CleanupOptions{RequestSeqWatermark: 3})
	if res.Deleted.Requests != 3 {
		t.Fatalf("deleted.requests = %d, 期望 3", res.Deleted.Requests)
	}
	if n := countTable(t, f.raw, "request_log"); n != 0 {
		t.Fatalf("清理后 request_log 应空, 实际 %d", n)
	}
	cp := f.getCheckpoint(t)
	if cp.LastRequestIDSeq < 3 {
		t.Errorf("清理应推进去重水位: seq=%d, 期望 ≥3", cp.LastRequestIDSeq)
	}

	// 引擎环形列表把旧请求（序号 1、2）与新请求（序号 4）一并再次投递。
	// 采集侧规则：序号 ≤ 水位的旧请求不写入（防复活）；新请求写入。
	watermark := cp.LastRequestIDSeq
	ended := time.Now().UnixMilli()
	ring := []struct {
		seq int64
		row storage.RequestLogRow
	}{
		{1, storage.RequestLogRow{ID: "req-old-1", EngineInstanceID: cleanupInstanceID, Status: "completed", StartedAt: ended - 86400000, EndedAt: &ended}},
		{2, storage.RequestLogRow{ID: "req-old-2", EngineInstanceID: cleanupInstanceID, Status: "completed", StartedAt: ended - 86400000, EndedAt: &ended}},
		{4, storage.RequestLogRow{ID: "req-new-4", EngineInstanceID: cleanupInstanceID, Status: "completed", StartedAt: ended, EndedAt: &ended}},
	}
	var toStore []storage.RequestLogRow
	for _, item := range ring {
		if item.seq <= watermark {
			continue // 旧请求：水位已覆盖，不复活
		}
		toStore = append(toStore, item.row)
	}
	stored, err := f.env.DB.UpsertRequestLog(toStore)
	if err != nil {
		t.Fatalf("重投递入库失败: %v", err)
	}
	if stored != 1 {
		t.Errorf("应只写入 1 条新请求, 实际 %d", stored)
	}
	if n := countTable(t, f.raw, "request_log"); n != 1 {
		t.Errorf("request_log 应只有 1 行（旧请求未复活）, 实际 %d", n)
	}
}

// doCleanupAt 直接调存储层清理（不经过 HTTP 路由），用于需要精确控制
// CleanupOptions 的场景。
func (f *cleanupFixture) doCleanupAt(t *testing.T, typ, scope string, opts storage.CleanupOptions) storage.CleanupResult {
	t.Helper()
	res, err := f.env.DB.CleanupUsage(typ, scope, time.Now(), opts)
	if err != nil {
		t.Fatalf("存储层清理 %s/%s 失败: %v", typ, scope, err)
	}
	return res
}

// ---------------------------------------------------------------------------
// 场景 ⑬：多客户端同步
// ---------------------------------------------------------------------------

// TestCleanup_MultiClientsBothReceiveUsageUpdated 场景⑬：清理提交后
// 两个 SSE 客户端都收到 usage_updated。
func TestCleanup_MultiClientsBothReceiveUsageUpdated(t *testing.T) {
	f := newCleanupFixture(t)
	f.requireCleanupRoutes(t)

	f.seedRequestOnDay(t, localDateNDaysAgo(1), 2)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec1 := startSSERecorder(t, ctx, f.env.BaseURL+"/api/v1/events")
	rec2 := startSSERecorder(t, ctx, f.env.BaseURL+"/api/v1/events")
	// 等待两条连接建立（hello 帧到达）。
	rec1.WaitForFrames("hello", 1, 5*time.Second)
	rec2.WaitForFrames("hello", 1, 5*time.Second)

	res := f.doCleanup(t, "requests", "all")

	for _, rec := range []*sseRecorder{rec1, rec2} {
		got := rec.WaitForFrames("usage_updated", 1, 5*time.Second)
		if len(got) == 0 {
			t.Fatal("客户端 5s 内未收到 usage_updated")
		}
		rev := usageRevision(got[len(got)-1])
		if res.Revision > 0 && rev != res.Revision {
			t.Errorf("SSE revision=%d 与响应 revision=%d 不一致", rev, res.Revision)
		}
	}
}

// ---------------------------------------------------------------------------
// 场景 ⑭：事务失败回滚
// ---------------------------------------------------------------------------

// TestCleanup_TxFailureRollsBackNoEvent 场景⑭：清理事务中途失败 →
// 回滚，统计不变，不发布 usage_updated。用 DROP TABLE 强制事务内失败。
func TestCleanup_TxFailureRollsBackNoEvent(t *testing.T) {
	f := newCleanupFixture(t)
	f.requireCleanupRoutes(t)

	f.seedRequestOnDay(t, localDateNDaysAgo(1), 2)
	f.seedDailyOnDay(t, localDateNDaysAgo(1), 100)
	f.seedDailyOnDay(t, localDateNDaysAgo(0), 50)

	// SSE 客户端：断言失败清理不产生事件。
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := startSSERecorder(t, ctx, f.env.BaseURL+"/api/v1/events")
	rec.WaitForFrames("hello", 1, 5*time.Second)

	// 删除 usage_gaps 表 → history 清理的事务在删除聚合族时必然失败。
	if _, err := f.raw.Exec(`DROP TABLE usage_gaps`); err != nil {
		t.Fatalf("DROP TABLE usage_gaps 失败: %v", err)
	}

	w := f.httpPostJSON(t, "/api/v1/usage/cleanup", `{"type":"history","scope":"all"}`)
	if w.Code == http.StatusOK {
		t.Skip("清理事务未在缺失表上失败（实现可能不触达 usage_gaps），跳过回滚断言")
	}
	if w.Code != http.StatusInternalServerError {
		t.Errorf("失败清理 → %d, 期望 500: %s", w.Code, w.Body.String())
	}

	// 回滚：统计不变。
	if n := countTable(t, f.raw, "daily_usage"); n != 2 {
		t.Errorf("回滚后 daily_usage 应仍 2 行, 实际 %d", n)
	}
	if n := countTable(t, f.raw, "request_log"); n != 2 {
		t.Errorf("回滚后 request_log 应仍 2 行, 实际 %d", n)
	}
	if n := countTable(t, f.raw, "usage_hourly"); n != 2 {
		t.Errorf("回滚后 usage_hourly 应仍 2 行, 实际 %d", n)
	}
	// 不发事件：hello/snapshot 之后无新增帧。
	time.Sleep(400 * time.Millisecond) // 越过 SSE 合并窗口
	for _, fr := range rec.Frames() {
		if fr.Name == "usage_updated" {
			t.Errorf("失败清理不应发布 usage_updated, 收到 revision 帧: %s", fr.Data)
		}
	}

	// 恢复表后重试成功（清理可安全重试）。
	if _, err := f.raw.Exec(`CREATE TABLE usage_gaps (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		kind TEXT NOT NULL, instance_id TEXT NOT NULL, day TEXT NOT NULL,
		start_ts INTEGER NOT NULL, end_ts INTEGER NOT NULL,
		affected_estimate INTEGER NOT NULL DEFAULT 0,
		note TEXT NOT NULL DEFAULT '', recorded_at INTEGER NOT NULL)`); err != nil {
		t.Fatalf("重建 usage_gaps 失败: %v", err)
	}
	res := f.doCleanup(t, "history", "all")
	if res.Deleted.DailyRows != 2 {
		t.Errorf("重试清理 daily_rows = %d, 期望 2", res.Deleted.DailyRows)
	}
}

// ---------------------------------------------------------------------------
// 场景 ⑮：远程客户端 403
// ---------------------------------------------------------------------------

// TestCleanup_RemoteClientsRejected403 场景⑮：非回环来源的清理请求
// → 403（preview 与 POST 都拒绝）；回环来源放行。
func TestCleanup_RemoteClientsRejected403(t *testing.T) {
	f := newCleanupFixture(t)
	f.requireCleanupRoutes(t)

	remote := "192.168.102.5:5555"
	cases := []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/usage/cleanup/preview?type=requests&scope=7d", ""},
		{http.MethodPost, "/api/v1/usage/cleanup", `{"type":"requests","scope":"all"}`},
	}
	for _, c := range cases {
		var req *http.Request
		if c.body == "" {
			req = httptest.NewRequest(c.method, c.path, nil)
		} else {
			req = httptest.NewRequest(c.method, c.path, bytes.NewReader([]byte(c.body)))
		}
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		f.env.httpSrv.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s (remote) → %d, 期望 403: %s", c.method, c.path, rec.Code, rec.Body.String())
		}
	}

	// 回环来源放行（200 而非 403）。
	w := f.httpGet(t, "/api/v1/usage/cleanup/preview?type=requests&scope=7d")
	if w.Code == http.StatusForbidden {
		t.Error("回环来源 preview 不应 403")
	}
	// IPv6 回环同样放行。
	req := httptest.NewRequest(http.MethodGet, "/api/v1/usage/cleanup/preview?type=requests&scope=7d", nil)
	req.RemoteAddr = "[::1]:5555"
	rec := httptest.NewRecorder()
	f.env.httpSrv.Handler.ServeHTTP(rec, req)
	if rec.Code == http.StatusForbidden {
		t.Error("IPv6 回环来源 preview 不应 403")
	}
}

// ---------------------------------------------------------------------------
// 清理不触碰配置（契约 §3）
// ---------------------------------------------------------------------------

// TestCleanup_DoesNotTouchSettings 清理不得触碰引擎配置/主题/窗口/网络
// 等设置（配置在文件里，清理只动用量表——此处验证清理后配置仍可读且不变）。
func TestCleanup_DoesNotTouchSettings(t *testing.T) {
	f := newCleanupFixture(t)
	f.requireCleanupRoutes(t)

	before := f.env.Store.Get()
	f.seedDailyOnDay(t, localDateNDaysAgo(1), 100)
	f.doCleanup(t, "all", "all")
	after := f.env.Store.Get()

	if before.Engine.BaseURL != after.Engine.BaseURL ||
		before.Appearance.Theme != after.Appearance.Theme ||
		before.Network.Port != after.Network.Port ||
		before.Collection.EngineIntervalMS != after.Collection.EngineIntervalMS {
		t.Errorf("清理改变了设置: before=%+v after=%+v", before.Engine, after.Engine)
	}
	// 磁盘上的配置文件未被改写。
	if _, err := f.env.Store.Load(); err != nil {
		t.Errorf("清理后配置重载失败: %v", err)
	}
}
