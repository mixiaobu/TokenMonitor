// cleanup_manual_test.go — 手动清理（契约 §3 / 任务书 §18/§23）存储层测试。
// 全部 t.TempDir() 临时库，不触碰用户 monitor.db。
package storage

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"tokenmonitor/internal/model"
)

// ---------------------------------------------------------------------------
// 测试基建
// ---------------------------------------------------------------------------

func openCleanupTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// localDayMS 返回 days 天前本地自然日 hour 点的 unix ms。
func localDayMS(days, hour int) int64 {
	now := time.Now()
	t := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local).AddDate(0, 0, -days)
	return t.Add(time.Duration(hour) * time.Hour).UnixMilli()
}

func localDayStr(days int) string {
	return time.UnixMilli(localDayMS(days, 0)).In(time.Local).Format("2006-01-02")
}

func seedRequestRow(t *testing.T, d *DB, id string, daysAgo, hour int, input, output, cached int64) {
	t.Helper()
	row := RequestLogRow{
		ID: id, EngineInstanceID: "inst-1", Model: "m1",
		StartedAt: localDayMS(daysAgo, hour), Status: "completed",
		InputTokens: input, OutputTokens: output, CachedTokens: cached,
		TotalTokens: input + output, DurationMs: 1000,
	}
	if _, err := d.UpsertRequestLog([]RequestLogRow{row}); err != nil {
		t.Fatalf("UpsertRequestLog %s: %v", id, err)
	}
	if err := d.UpsertRequestContent(RequestContentRow{ID: id, Model: "m1", OutputText: "out", CreatedAt: row.StartedAt}); err != nil {
		t.Fatalf("UpsertRequestContent %s: %v", id, err)
	}
}

func seedDailyRow(t *testing.T, d *DB, date string, total int64) {
	t.Helper()
	err := d.UpsertDailyUsage(DailyUsageRow{
		Date: date, InputTokens: total, OutputTokens: total, CachedTokens: 0,
		TotalTokens: total * 2, Requests: 1, Completeness: "complete",
	})
	if err != nil {
		t.Fatalf("UpsertDailyUsage %s: %v", date, err)
	}
}

func seedHourlyBucket(t *testing.T, d *DB, day string, hour int, total int64) {
	t.Helper()
	_, err := d.db.Exec(`INSERT INTO usage_hourly
		(day, hour, input_tokens, output_tokens, cached_tokens, total_tokens, requests, decode_ms, completeness)
		VALUES (?,?,?,?,?,?,1,0,'complete')`, day, hour, total, total, 0, total*2)
	if err != nil {
		t.Fatalf("seed usage_hourly: %v", err)
	}
}

func countTable(t *testing.T, d *DB, table string) int64 {
	t.Helper()
	var n int64
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatalf("COUNT %s: %v", table, err)
	}
	return n
}

func mustCheckpoint(t *testing.T, d *DB, instanceID string) Checkpoint {
	t.Helper()
	cp, err := d.GetCheckpoint(instanceID)
	if err != nil {
		t.Fatalf("GetCheckpoint %s: %v", instanceID, err)
	}
	return cp
}

// applySample 构造一次通道A采样并提交。
func applySample(t *testing.T, d *DB, instanceID string, at int64, totals ChannelATotals) ChannelADeltaResult {
	t.Helper()
	res, err := d.ApplyChannelADelta(ChannelASample{InstanceID: instanceID, At: at, Totals: totals})
	if err != nil {
		t.Fatalf("ApplyChannelADelta: %v", err)
	}
	return res
}

// ---------------------------------------------------------------------------
// 场景：仅删请求记录（聚合保留）
// ---------------------------------------------------------------------------

func TestCleanupRequestsOnlyDeletesDetails(t *testing.T) {
	d := openCleanupTestDB(t)
	seedRequestRow(t, d, "old-1", 10, 3, 100, 50, 10) // 7d 窗口外 → 删
	seedRequestRow(t, d, "keep-1", 2, 3, 200, 80, 20) // 7d 窗口内 → 保留
	// created_at 未知（NULL）的内容行：属于被删请求 → 必须随请求删除
	//（id 子查询先于 request_log 删除才匹配得到）。
	seedRequestRow(t, d, "old-1-no-age", 10, 4, 10, 5, 0)
	if _, err := d.db.Exec(`UPDATE request_content SET created_at = NULL WHERE id = 'inst-1:old-1-no-age'`); err != nil {
		t.Fatal(err)
	}
	seedDailyRow(t, d, localDayStr(10), 500)
	seedHourlyBucket(t, d, localDayStr(10), 3, 500)
	if _, err := d.RecordGap("monitor_restart", "inst-1", localDayStr(10), 0, localDayMS(10, 4), 1, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	cp := Checkpoint{InstanceID: "inst-1", LastRequestIDSeq: 7,
		TotalsRequestsAtCheckpoint: 9, TotalsPromptAtCheckpoint: 900,
		TotalsCachedAtCheckpoint: 90, TotalsWrittenAtCheckpoint: 180,
		TotalsPromptMSAtCheckpoint: 4000, TotalsDecodeMSAtCheckpoint: 7000,
		Generation: 2, UpdatedAt: localDayMS(1, 0)}
	if err := d.SetCheckpoint(cp); err != nil {
		t.Fatal(err)
	}

	res, err := d.CleanupUsage(CleanupTypeRequests, CleanupScope7d, time.Now(), CleanupOptions{})
	if err != nil {
		t.Fatalf("CleanupUsage: %v", err)
	}
	if res.Deleted.Requests != 2 { // old-1 + old-1-no-age
		t.Errorf("requests deleted = %d, want 2", res.Deleted.Requests)
	}
	// 窗口内：log 剩 keep-1；content 剩 keep-1 的（old-1 的两条内容行都已删）。
	if countTable(t, d, "request_log") != 1 || countTable(t, d, "request_content") != 1 {
		t.Errorf("明细未只删窗口内行: log=%d content=%d", countTable(t, d, "request_log"), countTable(t, d, "request_content"))
	}
	// 聚合/缺口/检查点全部保留。
	if countTable(t, d, "daily_usage") != 1 || countTable(t, d, "usage_hourly") != 1 || countTable(t, d, "usage_gaps") != 1 {
		t.Error("requests 清理不应触碰聚合/缺口表")
	}
	got := mustCheckpoint(t, d, "inst-1")
	if got.TotalsPromptAtCheckpoint != 900 || got.Generation != 2 || got.BaselinePendingConfirm {
		t.Errorf("requests 清理不应改动基线: %+v", got)
	}
	if got.LastRequestIDSeq != 7 {
		t.Errorf("水位未知时不应变动: %d", got.LastRequestIDSeq)
	}
}

// ---------------------------------------------------------------------------
// 场景：7/30/90 天边界（保留最近 N 个自然日含今天；删 day < today−(N−1)）
// ---------------------------------------------------------------------------

func TestCleanupScopeDayBoundaries(t *testing.T) {
	cases := []struct {
		scope     string
		keepDays  int // today−(N−1) → 保留
		deleteDay int // today−N → 删除
	}{
		{CleanupScope7d, 6, 7},
		{CleanupScope30d, 29, 30},
		{CleanupScope90d, 89, 90},
	}
	for _, tc := range cases {
		t.Run(tc.scope, func(t *testing.T) {
			d := openCleanupTestDB(t)
			seedRequestRow(t, d, "keep", tc.keepDays, 1, 10, 5, 0)
			seedRequestRow(t, d, "del", tc.deleteDay, 1, 10, 5, 0)
			seedDailyRow(t, d, localDayStr(tc.keepDays), 100)
			seedDailyRow(t, d, localDayStr(tc.deleteDay), 200)

			res, err := d.CleanupUsage(CleanupTypeHistory, tc.scope, time.Now(), CleanupOptions{})
			if err != nil {
				t.Fatalf("CleanupUsage: %v", err)
			}
			if res.Deleted.Requests != 1 || res.Deleted.DailyRows != 1 {
				t.Errorf("deleted = %+v, want 1/1", res.Deleted)
			}
			// 边界日语义：today−(N−1) 保留，today−N 删除。
			var kept int
			_ = d.db.QueryRow(`SELECT COUNT(*) FROM request_log WHERE id = 'inst-1:keep'`).Scan(&kept)
			if kept != 1 {
				t.Errorf("边界日 %d 应保留", tc.keepDays)
			}
			if countRow(t, d, "daily_usage", "date = ?", localDayStr(tc.deleteDay)) != 0 {
				t.Errorf("%s 应被删除", localDayStr(tc.deleteDay))
			}
		})
	}
}

func countRow(t *testing.T, d *DB, table, where string, arg any) int64 {
	t.Helper()
	var n int64
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE `+where, arg).Scan(&n); err != nil {
		t.Fatalf("COUNT %s: %v", table, err)
	}
	return n
}

// ---------------------------------------------------------------------------
// 场景：清空全部 + 相同计数器重复采集 → 今日仍 0（基线未清零，核心）
// ---------------------------------------------------------------------------

func TestCleanupAllResampleSameTotalsStaysZero(t *testing.T) {
	d := openCleanupTestDB(t)
	base := ChannelATotals{Requests: 100, Prompt: 10000, Cached: 1000, Written: 2000, PromptMS: 5000, DecodeMS: 9000}
	// 先建立检查点基线并落一笔今日用量。
	applySample(t, d, "inst-1", localDayMS(1, 12), base) // 首观测 → 基线
	res := applySample(t, d, "inst-1", localDayMS(0, 12), ChannelATotals{Requests: 101, Prompt: 10100, Cached: 1010, Written: 2020, PromptMS: 5100, DecodeMS: 9100})
	if res.Outcome != OutcomeApplied {
		t.Fatalf("预置采样 outcome = %s", res.Outcome)
	}
	if countTable(t, d, "daily_usage") == 0 {
		t.Fatal("预置：今日应有日行")
	}

	// 清空全部，引擎累计可得 → 基线重基到当前值（不是清零）。
	cleanup, err := d.CleanupUsage(CleanupTypeAll, CleanupScopeAll, time.Now(), CleanupOptions{EngineTotals: &base})
	if err != nil {
		t.Fatalf("CleanupUsage: %v", err)
	}
	if !cleanup.RebasedBaseline {
		t.Error("引擎累计可得时 RebasedBaseline 应为 true")
	}
	for _, table := range []string{"request_log", "request_content", "daily_usage", "usage_hourly", "usage_gaps"} {
		if n := countTable(t, d, table); n != 0 {
			t.Errorf("%s 清空后仍有 %d 行", table, n)
		}
	}
	cp := mustCheckpoint(t, d, "inst-1")
	if cp.TotalsRequestsAtCheckpoint != base.Requests || cp.TotalsPromptAtCheckpoint != base.Prompt ||
		cp.TotalsWrittenAtCheckpoint != base.Written || cp.BaselinePendingConfirm {
		t.Errorf("基线应重基到清理时刻累计且无待确认标记: %+v", cp)
	}
	if cp.Generation != 1 { // 首观测 generation=0，清理重基 +1
		t.Errorf("generation 应 +1: %d", cp.Generation)
	}

	// 清空后相同计数器重复采集 → 增量 0，今日仍 0。
	again := applySample(t, d, "inst-1", time.Now().UnixMilli(), base)
	if again.Outcome != OutcomeNoChange {
		t.Fatalf("重复采集 outcome = %s, want no_change", again.Outcome)
	}
	if !again.Delta.IsZero() {
		t.Errorf("重复采集增量应为零: %+v", again.Delta)
	}
	if _, err := d.DailyRow(localDayStr(0)); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("今日不应再有日行（基线未清零）: %v", err)
	}
}

// ---------------------------------------------------------------------------
// 场景：清空后引擎新增量 → 只计新增（1000/200/800 例子）
// ---------------------------------------------------------------------------

func TestCleanupAllThenOnlyNewDeltaCounted(t *testing.T) {
	d := openCleanupTestDB(t)
	// 清理前引擎累计：prompt 1000 / written 200 / requests 5。
	old := ChannelATotals{Requests: 5, Prompt: 1000, Cached: 100, Written: 200, PromptMS: 800, DecodeMS: 1200}
	applySample(t, d, "inst-1", localDayMS(1, 12), old)

	// 清空全部：基线重基到清理时刻累计。
	if _, err := d.CleanupUsage(CleanupTypeAll, CleanupScopeAll, time.Now(), CleanupOptions{EngineTotals: &old}); err != nil {
		t.Fatalf("CleanupUsage: %v", err)
	}

	// 引擎在清理后新增：prompt +800 / written +800 / requests +3。
	fresh := ChannelATotals{Requests: 8, Prompt: 1800, Cached: 300, Written: 1000, PromptMS: 1600, DecodeMS: 2600}
	res := applySample(t, d, "inst-1", time.Now().UnixMilli(), fresh)
	if res.Outcome != OutcomeApplied {
		t.Fatalf("新增量采集 outcome = %s", res.Outcome)
	}
	row, err := d.DailyRow(localDayStr(0))
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	if row.InputTokens != 800 || row.OutputTokens != 800 || row.CachedTokens != 200 || row.Requests != 3 {
		t.Errorf("今日应只计新增量 800/800/200/3，实际 %+v", row)
	}
}

// ---------------------------------------------------------------------------
// 场景：清空后重启（重开 DB）基线持久
// ---------------------------------------------------------------------------

func TestCleanupAllBaselinePersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "monitor.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	old := ChannelATotals{Requests: 5, Prompt: 1000, Cached: 100, Written: 200, PromptMS: 800, DecodeMS: 1200}
	applySample(t, d, "inst-1", localDayMS(1, 12), old)
	// 离线清空（引擎累计不可得）→ 保留基线 + 待确认标记。
	if _, err := d.CleanupUsage(CleanupTypeAll, CleanupScopeAll, time.Now(), CleanupOptions{}); err != nil {
		t.Fatalf("CleanupUsage: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// 重开（模拟监控进程重启）：基线/待确认标记/generation 全部持久。
	d2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = d2.Close() }()
	cp := mustCheckpoint(t, d2, "inst-1")
	if cp.TotalsPromptAtCheckpoint != 1000 || cp.TotalsWrittenAtCheckpoint != 200 {
		t.Errorf("重启后基线应保留: %+v", cp)
	}
	if !cp.BaselinePendingConfirm {
		t.Error("重启后待确认标记应持久")
	}
	if cp.Generation != 1 { // 首观测 0，清理重基 +1
		t.Errorf("重启后 generation 应为 1: %d", cp.Generation)
	}
}

// ---------------------------------------------------------------------------
// 场景：引擎重启（totals 归零 → counter_reset 重基路径）
// ---------------------------------------------------------------------------

func TestCleanupAllEngineRestartCounterReset(t *testing.T) {
	d := openCleanupTestDB(t)
	old := ChannelATotals{Requests: 50, Prompt: 9000, Cached: 900, Written: 1800, PromptMS: 4000, DecodeMS: 6000}
	applySample(t, d, "inst-1", localDayMS(1, 12), old)
	applySample(t, d, "inst-1", localDayMS(1, 13), ChannelATotals{Requests: 52, Prompt: 9400, Cached: 940, Written: 1900, PromptMS: 4200, DecodeMS: 6300})
	if _, err := d.CleanupUsage(CleanupTypeAll, CleanupScopeAll, time.Now(), CleanupOptions{EngineTotals: &old}); err != nil {
		t.Fatalf("CleanupUsage: %v", err)
	}

	// 引擎重启且无存档：totals 归零后从 1 开始 → 通道A应识别为计数器回退。
	reset := applySample(t, d, "inst-1", time.Now().UnixMilli(), ChannelATotals{Requests: 1, Prompt: 100, Cached: 10, Written: 20, PromptMS: 50, DecodeMS: 60})
	if reset.Outcome != OutcomeCounterReset {
		t.Fatalf("引擎重启应走 counter_reset: %s", reset.Outcome)
	}
	gaps, err := d.RecentGaps(5)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, g := range gaps {
		if g.Kind == "counter_reset" {
			found = true
		}
	}
	if !found {
		t.Error("应记录 counter_reset 缺口")
	}
	// 不回减：聚合表不因回退出现负值（counter_reset 不写聚合 → 今日无行亦合法）。
	if row, err := d.DailyRow(localDayStr(0)); err == nil {
		if row.InputTokens < 0 || row.OutputTokens < 0 {
			t.Errorf("counter_reset 不应回减出负值: %+v", row)
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("DailyRow: %v", err)
	}
}

// ---------------------------------------------------------------------------
// 场景：引擎离线时清空（待确认标记 → 重连只补新增不补旧）
// ---------------------------------------------------------------------------

func TestCleanupOfflineThenReconnectOnlyNew(t *testing.T) {
	d := openCleanupTestDB(t)
	base := ChannelATotals{Requests: 20, Prompt: 4000, Cached: 400, Written: 800, PromptMS: 2000, DecodeMS: 3000}
	applySample(t, d, "inst-1", localDayMS(1, 12), base)
	// 落一笔旧用量（清理对象）。
	applySample(t, d, "inst-1", localDayMS(0, 10), ChannelATotals{Requests: 21, Prompt: 4200, Cached: 420, Written: 840, PromptMS: 2100, DecodeMS: 3150})

	// 引擎离线（累计不可得）→ 清空全部：保留基线 + 待确认。
	cleanup, err := d.CleanupUsage(CleanupTypeAll, CleanupScopeAll, time.Now(), CleanupOptions{})
	if err != nil {
		t.Fatalf("CleanupUsage: %v", err)
	}
	if cleanup.RebasedBaseline {
		t.Error("离线清理 RebasedBaseline 应为 false（保留基线）")
	}
	cp := mustCheckpoint(t, d, "inst-1")
	if cp.TotalsPromptAtCheckpoint != 4200 || cp.TotalsWrittenAtCheckpoint != 840 {
		t.Errorf("离线清理应保留既有基线: %+v", cp)
	}
	if !cp.BaselinePendingConfirm {
		t.Error("离线清理应置待确认标记")
	}
	if cp.Generation != 1 { // 首观测 0，清理重基 +1
		t.Errorf("离线清理 generation 也应 +1: %d", cp.Generation)
	}

	// 重连：引擎累计 = 基线 + 清理后新增（prompt +500 / written +100 / requests +1）。
	reconnect := applySample(t, d, "inst-1", time.Now().UnixMilli(), ChannelATotals{Requests: 22, Prompt: 4700, Cached: 470, Written: 940, PromptMS: 2350, DecodeMS: 3500})
	if reconnect.Outcome != OutcomeApplied {
		t.Fatalf("重连采集 outcome = %s", reconnect.Outcome)
	}
	row, err := d.DailyRow(localDayStr(0))
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	if row.InputTokens != 500 || row.OutputTokens != 100 || row.Requests != 1 {
		t.Errorf("重连后只应补新增量 500/100/1，实际 %+v（清理前累计不得补回）", row)
	}
	// 首轮通道A提交推进检查点 → 待确认标记清零。
	cp2 := mustCheckpoint(t, d, "inst-1")
	if cp2.BaselinePendingConfirm {
		t.Error("重连首轮采集后待确认标记应清零")
	}
}

// ---------------------------------------------------------------------------
// 场景：清理时有活动请求（清理后完成的请求不丢失）
// ---------------------------------------------------------------------------

func TestCleanupWithActiveRequestNotLost(t *testing.T) {
	d := openCleanupTestDB(t)
	seedRequestRow(t, d, "old", 3, 1, 100, 50, 0) // 清理对象

	// 清理（7d 窗口覆盖 old）。
	if _, err := d.CleanupUsage(CleanupTypeRequests, CleanupScope7d, time.Now(), CleanupOptions{}); err != nil {
		t.Fatalf("CleanupUsage: %v", err)
	}

	// 清理期间「活动」的请求在清理后完成落库 → 必须保留且可聚合。
	seedRequestRow(t, d, "active", 0, 12, 300, 150, 30)
	from, to, err := dayRangeMS(localDayStr(0))
	if err != nil {
		t.Fatal(err)
	}
	agg, err := d.Aggregate(from, to)
	if err != nil {
		t.Fatal(err)
	}
	if agg.RequestCount != 1 || agg.InputTokens != 300 {
		t.Errorf("活动请求应保留: %+v", agg)
	}
}

// ---------------------------------------------------------------------------
// 场景：清理后旧环形请求再次返回不复活（去重水位）
// ---------------------------------------------------------------------------

func TestCleanupRequestSeqWatermark(t *testing.T) {
	d := openCleanupTestDB(t)
	seedRequestRow(t, d, "r_0007", 10, 1, 100, 50, 0)
	err := d.SetCheckpoint(Checkpoint{InstanceID: "inst-1", LastRequestIDSeq: 7,
		TotalsRequestsAtCheckpoint: 7, TotalsPromptAtCheckpoint: 700,
		UpdatedAt: localDayMS(1, 0)})
	if err != nil {
		t.Fatal(err)
	}

	// 清理推进水位到清理时刻已见最大序号 50。
	if _, err := d.CleanupUsage(CleanupTypeRequests, CleanupScope7d, time.Now(), CleanupOptions{RequestSeqWatermark: 50}); err != nil {
		t.Fatalf("CleanupUsage: %v", err)
	}
	cp := mustCheckpoint(t, d, "inst-1")
	if cp.LastRequestIDSeq != 50 {
		t.Errorf("水位应推进到 50: %d", cp.LastRequestIDSeq)
	}

	// 旧请求（序号 ≤ 水位）再次返回：采集侧按「序号 ≤ 水位 → 跳过」过滤，
	// 已删行不复活（这里模拟采集侧过滤规则；ID 复用的 started_at 双重判断
	// 由采集侧在序号相同时补充）。
	ring := []RequestLogRow{
		{ID: "r_0007", EngineInstanceID: "inst-1", Model: "m1", StartedAt: localDayMS(10, 1), Status: "completed", InputTokens: 100, OutputTokens: 50, TotalTokens: 150, DurationMs: 1},
		{ID: "r_0051", EngineInstanceID: "inst-1", Model: "m1", StartedAt: localDayMS(0, 1), Status: "completed", InputTokens: 200, OutputTokens: 90, TotalTokens: 290, DurationMs: 1},
	}
	var toWrite []RequestLogRow
	for _, r := range ring {
		if seq := requestIDSeq(r.ID); seq > cp.LastRequestIDSeq {
			toWrite = append(toWrite, r)
		}
	}
	if _, err := d.UpsertRequestLog(toWrite); err != nil {
		t.Fatal(err)
	}
	if n := countTable(t, d, "request_log"); n != 1 {
		t.Errorf("旧环形请求不应复活: %d 行", n)
	}

	// 水位不回退：更小的水位 / 未知水位（0）都不动既有值。
	if _, err := d.CleanupUsage(CleanupTypeRequests, CleanupScope7d, time.Now(), CleanupOptions{RequestSeqWatermark: 30}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CleanupUsage(CleanupTypeRequests, CleanupScope7d, time.Now(), CleanupOptions{}); err != nil {
		t.Fatal(err)
	}
	cp = mustCheckpoint(t, d, "inst-1")
	if cp.LastRequestIDSeq != 50 {
		t.Errorf("水位不应回退: %d", cp.LastRequestIDSeq)
	}
}

// requestIDSeq 提取 r_NNNN 的序号（采集侧序号语义的测试替身）。
func requestIDSeq(id string) int64 {
	var seq int64
	for _, c := range id {
		if c < '0' || c > '9' {
			continue
		}
		seq = seq*10 + int64(c-'0')
	}
	return seq
}

// ---------------------------------------------------------------------------
// 场景：连续两次清理
// ---------------------------------------------------------------------------

func TestCleanupTwiceConsecutive(t *testing.T) {
	d := openCleanupTestDB(t)
	old := ChannelATotals{Requests: 10, Prompt: 2000, Cached: 200, Written: 400, PromptMS: 900, DecodeMS: 1400}
	applySample(t, d, "inst-1", localDayMS(1, 12), old)
	seedRequestRow(t, d, "r1", 2, 1, 100, 50, 0)
	seedRequestRow(t, d, "r2", 20, 1, 100, 50, 0)

	first, err := d.CleanupUsage(CleanupTypeAll, CleanupScopeAll, time.Now(), CleanupOptions{EngineTotals: &old, RequestSeqWatermark: 2})
	if err != nil {
		t.Fatalf("第一次清理: %v", err)
	}
	if first.Deleted.Requests != 2 {
		t.Errorf("第一次应删 2 条明细: %+v", first.Deleted)
	}
	// 第二次：无数据可删，但基线重基/水位推进仍幂等执行。
	second, err := d.CleanupUsage(CleanupTypeAll, CleanupScopeAll, time.Now(), CleanupOptions{EngineTotals: &old, RequestSeqWatermark: 2})
	if err != nil {
		t.Fatalf("第二次清理: %v", err)
	}
	if second.Deleted.Requests != 0 || len(second.AffectedDates) != 0 {
		t.Errorf("第二次应无可删: %+v", second)
	}
	cp := mustCheckpoint(t, d, "inst-1")
	if cp.Generation != 2 { // 首观测 0，两次清理各 +1
		t.Errorf("两次清理 generation 应 +2: %d", cp.Generation)
	}
	if cp.LastRequestIDSeq != 2 {
		t.Errorf("水位应稳定在 2: %d", cp.LastRequestIDSeq)
	}
}

// ---------------------------------------------------------------------------
// 场景：范围清理中途失败（注入错误）——已提交批次保留，重试续删（v1.0.6
// 契约 §1 批量清理：短事务 + 可恢复；all 路径的整事务回滚语义另由
// TestCleanupAllRollbackOnInjectedFailure 钉住）。
// ---------------------------------------------------------------------------

func TestCleanupRollbackOnInjectedFailure(t *testing.T) {
	d := openCleanupTestDB(t)
	// 数据都落在 7d 窗口外（day 10），确保删除链每一环都有行可删。
	seedRequestRow(t, d, "r1", 10, 1, 100, 50, 0)
	seedDailyRow(t, d, localDayStr(10), 300)
	seedHourlyBucket(t, d, localDayStr(10), 1, 300)
	if _, err := d.RecordGap("monitor_restart", "inst-1", localDayStr(10), 0, localDayMS(10, 2), 1, "test", time.Now()); err != nil {
		t.Fatal(err)
	}

	// 在删除链最后一环（usage_gaps）注入失败：范围清理是分批短事务，
	// 此前已提交的明细/小时桶/日行删除保留（可恢复语义），缺口删除失败。
	if _, err := d.db.Exec(`CREATE TRIGGER fail_gap_cleanup BEFORE DELETE ON usage_gaps
		BEGIN SELECT RAISE(ABORT, '注入的清理失败'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CleanupUsage(CleanupTypeHistory, CleanupScope7d, time.Now(), CleanupOptions{}); err == nil {
		t.Fatal("注入失败后 CleanupUsage 应报错")
	}
	if countTable(t, d, "request_log") != 0 || countTable(t, d, "daily_usage") != 0 ||
		countTable(t, d, "usage_hourly") != 0 || countTable(t, d, "usage_gaps") != 1 {
		t.Error("失败后状态 = 明细/聚合已删 + 缺口保留（已提交批次保留）")
	}

	// 移除注入 → 同一清理可成功（幂等重试）。
	if _, err := d.db.Exec(`DROP TRIGGER fail_gap_cleanup`); err != nil {
		t.Fatal(err)
	}
	res, err := d.CleanupUsage(CleanupTypeHistory, CleanupScope7d, time.Now(), CleanupOptions{})
	if err != nil {
		t.Fatalf("重试清理: %v", err)
	}
	// 重试时明细/聚合已空，统计只反映本轮实际删除（计数校验语义，todo §6）。
	if res.Deleted.Requests != 0 || res.Deleted.DailyRows != 0 || res.Deleted.Gaps != 1 {
		t.Errorf("重试删除统计 = %+v", res.Deleted)
	}
}

// TestCleanupAllRollbackOnInjectedFailure 钉住 all 路径的单写事务原子性
// （契约 §1「清空全量原子性」）：注入失败 → 整事务回滚，所有表原状。
func TestCleanupAllRollbackOnInjectedFailure(t *testing.T) {
	d := openCleanupTestDB(t)
	seedRequestRow(t, d, "r1", 10, 1, 100, 50, 0)
	seedDailyRow(t, d, localDayStr(10), 300)
	seedHourlyBucket(t, d, localDayStr(10), 1, 300)
	if _, err := d.RecordGap("monitor_restart", "inst-1", localDayStr(10), 0, localDayMS(10, 2), 1, "test", time.Now()); err != nil {
		t.Fatal(err)
	}

	// usage_gaps 删除位于明细/聚合之后、检查点重基之前——注入失败时
	// all 路径的整个事务回滚。
	if _, err := d.db.Exec(`CREATE TRIGGER fail_gap_cleanup BEFORE DELETE ON usage_gaps
		BEGIN SELECT RAISE(ABORT, '注入的清理失败'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CleanupUsage(CleanupTypeAll, CleanupScopeAll, time.Now(), CleanupOptions{}); err == nil {
		t.Fatal("注入失败后 CleanupUsage(all) 应报错")
	}
	if countTable(t, d, "request_log") != 1 || countTable(t, d, "daily_usage") != 1 ||
		countTable(t, d, "usage_hourly") != 1 || countTable(t, d, "usage_gaps") != 1 {
		t.Error("all 路径回滚后所有表应恢复原状")
	}

	if _, err := d.db.Exec(`DROP TRIGGER fail_gap_cleanup`); err != nil {
		t.Fatal(err)
	}
	res, err := d.CleanupUsage(CleanupTypeAll, CleanupScopeAll, time.Now(), CleanupOptions{})
	if err != nil {
		t.Fatalf("重试清理: %v", err)
	}
	if res.Deleted.Requests != 1 || res.Deleted.DailyRows != 1 || res.Deleted.Gaps != 1 {
		t.Errorf("重试删除统计 = %+v", res.Deleted)
	}
}

// ---------------------------------------------------------------------------
// 场景：preview 数字与实际删除一致
// ---------------------------------------------------------------------------

func TestCleanupPreviewMatchesActual(t *testing.T) {
	// 数据分布：day5（各 scope 都保留）、day40、day100。
	// 30d 删 day40+day100；90d 只删 day100；all 全删。
	seedMixedData := func(t *testing.T) *DB {
		t.Helper()
		d := openCleanupTestDB(t)
		seedRequestRow(t, d, "recent", 5, 1, 100, 50, 0)
		seedRequestRow(t, d, "mid", 40, 2, 100, 50, 0)
		seedRequestRow(t, d, "far", 100, 3, 100, 50, 0)
		seedDailyRow(t, d, localDayStr(5), 100)
		seedDailyRow(t, d, localDayStr(40), 200)
		seedDailyRow(t, d, localDayStr(100), 300)
		seedHourlyBucket(t, d, localDayStr(40), 2, 200)
		seedHourlyBucket(t, d, localDayStr(100), 3, 300)
		if _, err := d.RecordGap("monitor_restart", "inst-1", localDayStr(100), 0, localDayMS(100, 1), 1, "test", time.Now()); err != nil {
			t.Fatal(err)
		}
		return d
	}

	cases := []struct {
		typ, scope       string
		wantRequests     int64
		wantDaily        int64
		wantGaps         int64
		wantFrom, wantTo string // 被删日期范围（闭区间）
	}{
		{CleanupTypeRequests, CleanupScope30d, 2, 0, 0, localDayStr(100), localDayStr(40)},
		{CleanupTypeHistory, CleanupScope30d, 2, 2, 1, localDayStr(100), localDayStr(40)},
		{CleanupTypeHistory, CleanupScope90d, 1, 1, 1, localDayStr(100), localDayStr(100)},
		{CleanupTypeAll, CleanupScopeAll, 3, 3, 1, localDayStr(100), localDayStr(5)},
	}
	for _, tc := range cases {
		d := seedMixedData(t)
		preview, err := d.CleanupPreview(tc.typ, tc.scope, time.Now(), nil)
		if err != nil {
			t.Fatalf("Preview %s/%s: %v", tc.typ, tc.scope, err)
		}
		if preview.Estimated.Requests != tc.wantRequests || preview.Estimated.DailyRows != tc.wantDaily || preview.Estimated.Gaps != tc.wantGaps {
			t.Errorf("%s/%s preview = %+v, want requests=%d daily=%d gaps=%d", tc.typ, tc.scope, preview.Estimated, tc.wantRequests, tc.wantDaily, tc.wantGaps)
		}
		if preview.From == nil || preview.To == nil || *preview.From != tc.wantFrom || *preview.To != tc.wantTo {
			t.Errorf("%s/%s from/to = [%v,%v], want [%s,%s]", tc.typ, tc.scope, preview.From, preview.To, tc.wantFrom, tc.wantTo)
		}
		res, err := d.CleanupUsage(tc.typ, tc.scope, time.Now(), CleanupOptions{})
		if err != nil {
			t.Fatalf("Usage %s/%s: %v", tc.typ, tc.scope, err)
		}
		if preview.Estimated != res.Deleted {
			t.Errorf("%s/%s preview=%+v 实际=%+v", tc.typ, tc.scope, preview.Estimated, res.Deleted)
		}
		// affected_dates 与 from/to 范围一致（all 为空）。
		if tc.typ == CleanupTypeAll {
			if len(res.AffectedDates) != 0 {
				t.Errorf("all 的 affected_dates 应为空: %v", res.AffectedDates)
			}
			continue
		}
		if len(res.AffectedDates) == 0 || res.AffectedDates[0] != tc.wantFrom || res.AffectedDates[len(res.AffectedDates)-1] != tc.wantTo {
			t.Errorf("%s/%s affected_dates = %v, want 范围 [%s,%s]", tc.typ, tc.scope, res.AffectedDates, tc.wantFrom, tc.wantTo)
		}
	}
}

// TestCleanupPreviewEmptyDatabase 无数据时 preview 全零且 from/to 为 null。
func TestCleanupPreviewEmptyDatabase(t *testing.T) {
	d := openCleanupTestDB(t)
	preview, err := d.CleanupPreview(CleanupTypeAll, CleanupScopeAll, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if preview.From != nil || preview.To != nil {
		t.Errorf("无数据时 from/to 应为 null: %v %v", preview.From, preview.To)
	}
	if preview.Estimated != (CleanupCounts{}) {
		t.Errorf("无数据时统计应为零: %+v", preview.Estimated)
	}
}

// ---------------------------------------------------------------------------
// 场景：清理不触碰引擎注册表（配置/引擎设置不在用量表里）
// ---------------------------------------------------------------------------

func TestCleanupKeepsEngineRegistry(t *testing.T) {
	d := openCleanupTestDB(t)
	err := d.UpsertEngineInstance(model.EngineInstanceInfo{
		InstanceID: "inst-1", EngineSince: 1, Commit: "abc", Started: 2,
		FirstSeenAt: localDayMS(5, 0), TotalsRequestsAtFirstSeen: 3,
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	seedRequestRow(t, d, "r1", 2, 1, 100, 50, 0)
	if _, err := d.CleanupUsage(CleanupTypeAll, CleanupScopeAll, time.Now(), CleanupOptions{}); err != nil {
		t.Fatal(err)
	}
	if countTable(t, d, "engine_instances") != 1 {
		t.Error("engine_instances 是注册表（非用量统计），清理不得触碰")
	}
}

// ---------------------------------------------------------------------------
// 非法组合
// ---------------------------------------------------------------------------

func TestCleanupInvalidCombo(t *testing.T) {
	d := openCleanupTestDB(t)
	bad := []struct{ typ, scope string }{
		{CleanupTypeAll, CleanupScope7d},
		{CleanupTypeAll, CleanupScope30d},
		{CleanupTypeRequests, "14d"},
		{"weekly", CleanupScopeAll},
		{"", ""},
	}
	for _, tc := range bad {
		if _, err := d.CleanupPreview(tc.typ, tc.scope, time.Now(), nil); err == nil {
			t.Errorf("Preview(%q,%q) 应报错", tc.typ, tc.scope)
		}
		if _, err := d.CleanupUsage(tc.typ, tc.scope, time.Now(), CleanupOptions{}); err == nil {
			t.Errorf("Usage(%q,%q) 应报错", tc.typ, tc.scope)
		}
	}
}
