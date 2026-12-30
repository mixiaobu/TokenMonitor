// v102_cleanup_consistency_test.go — v1.0.2 清理一致性 / 跨天统计 / 历史恢复
// 存储层交叉场景测试（契约 docs/V1.0.2-CONTRACT.md §4/§5，任务书 §5/§6 语义延续）。
//
// 与 v1.0.1 既有清理测试（cleanup_manual_test.go）的分工：既有测试钉死清理
// 本身的删除语义；本文件钉死 v1.0.2 并发场景下的交叉正确性——
//   - 清理后通道A重放/引擎环形列表重投递不得让被删日期复活；
//   - 清理 + 重启（重开 monitor.db）后检查点/基线/待确认标记/水位恢复正确；
//   - 引擎空闲/离线跨天时聚合查询按查询日期返回，不残留昨日数据；
//   - 跨午夜长请求归开始日（口径不变）；日归属与 server_today 同源（主机本地时区）。
//
// 全部 t.TempDir() 临时库，不触碰用户 monitor.db。
package storage

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// carrySeq 把检查点的去重水位推进到 seq（保留基线/世代——SetCheckpoint 是
// 全行替换，必须先 GetCheckpoint 再改字段）。
func carrySeq(t *testing.T, d *DB, instanceID string, seq int64) {
	t.Helper()
	cp, err := d.GetCheckpoint(instanceID)
	if err != nil {
		t.Fatalf("GetCheckpoint: %v", err)
	}
	cp.LastRequestIDSeq = seq
	if err := d.SetCheckpoint(cp); err != nil {
		t.Fatalf("SetCheckpoint: %v", err)
	}
}

// ---------------------------------------------------------------------------
// 场景：清空全部（引擎在线重基）→ 同累计重放 no_change → 被删日期不复活；
// 新增累计只计增量。
// ---------------------------------------------------------------------------

func TestCleanupAllOnlineRebaseNoRevive(t *testing.T) {
	d := openCleanupTestDB(t)
	b0 := ChannelATotals{Requests: 1, Prompt: 100, Cached: 40, Written: 20, PromptMS: 500, DecodeMS: 800}
	b1 := ChannelATotals{Requests: 3, Prompt: 300, Cached: 120, Written: 60, PromptMS: 1500, DecodeMS: 2400}
	b2 := ChannelATotals{Requests: 5, Prompt: 550, Cached: 200, Written: 110, PromptMS: 2600, DecodeMS: 4300}

	// 昨天的累计（通道A首观测立基线 + 一次增量 → day-1 日行 = b1−b0）。
	day1 := localDayStr(1)
	applySample(t, d, "inst-1", localDayMS(1, 12), b0)
	applySample(t, d, "inst-1", localDayMS(1, 13), b1)
	// 今天的增量（day-0 日行 = b2−b1）。
	applySample(t, d, "inst-1", localDayMS(0, 9), b2)
	carrySeq(t, d, "inst-1", 3)
	if n, _ := d.DailyUsageCount(day1); n != 1 {
		t.Fatalf("前置失败: day1 日行 = %d", n)
	}

	// 清空全部：引擎在线（累计可得）→ 重基到 b2、水位推进、generation+1。
	res, err := d.CleanupUsage(CleanupTypeAll, CleanupScopeAll, time.Now(),
		CleanupOptions{EngineTotals: &b2, RequestSeqWatermark: 3})
	if err != nil {
		t.Fatalf("CleanupUsage: %v", err)
	}
	if !res.RebasedBaseline {
		t.Error("引擎累计可得时 RebasedBaseline 应为 true")
	}
	if countTable(t, d, "daily_usage") != 0 || countTable(t, d, "usage_hourly") != 0 {
		t.Error("all 清理后聚合表应为空")
	}
	cp := mustCheckpoint(t, d, "inst-1")
	if cp.TotalsPromptAtCheckpoint != b2.Prompt || cp.Generation != 1 {
		t.Errorf("重基后检查点错误（首观测 gen=0，一次清理 +1）: %+v", cp)
	}
	if cp.BaselinePendingConfirm {
		t.Error("在线重基后待确认标记应清除")
	}

	// 重放清理时刻的累计（b2）：Δ=0 → no_change，不得写任何聚合行
	//（被删的 day-1 与 day-0 都不复活）。
	r := applySample(t, d, "inst-1", time.Now().UnixMilli(), b2)
	if r.Outcome != OutcomeNoChange {
		t.Errorf("重放同累计 outcome = %s, want no_change", r.Outcome)
	}
	if countTable(t, d, "daily_usage") != 0 || countTable(t, d, "usage_hourly") != 0 {
		t.Error("no_change 重放不得写入聚合行（被删日期复活）")
	}

	// 新增累计（b3）：只计增量 b3−b2，且只落在今天。
	b3 := ChannelATotals{Requests: 6, Prompt: 650, Cached: 240, Written: 130, PromptMS: 3100, DecodeMS: 5100}
	r = applySample(t, d, "inst-1", time.Now().UnixMilli(), b3)
	if r.Outcome != OutcomeApplied {
		t.Fatalf("新增累计 outcome = %s, want applied", r.Outcome)
	}
	today := localDayStr(0)
	row, err := d.DailyRow(today)
	if err != nil {
		t.Fatalf("DailyRow(today): %v", err)
	}
	wantIn, wantOut := b3.Prompt-b2.Prompt, b3.Written-b2.Written
	if row.InputTokens != wantIn || row.OutputTokens != wantOut || row.Requests != b3.Requests-b2.Requests {
		t.Errorf("今日行应只含新增量: %+v, want in/out/reqs = %d/%d/%d", row, wantIn, wantOut, b3.Requests-b2.Requests)
	}
	if n, _ := d.DailyUsageCount(day1); n != 0 {
		t.Error("day-1 已被清理且无新归属，不得复活")
	}
}

// ---------------------------------------------------------------------------
// 场景：被删数据不得复活——通道B环形列表重投递（水位过滤）× 通道A重放 ×
// 重启（重开库）交叉。
// ---------------------------------------------------------------------------

func TestCleanupDeletedDataNeverRevivesCrossChannel(t *testing.T) {
	d := openCleanupTestDB(t)
	b0 := ChannelATotals{Requests: 1, Prompt: 100, Cached: 0, Written: 50}
	b1 := ChannelATotals{Requests: 4, Prompt: 400, Cached: 0, Written: 200}

	// day-10：3 条旧明细 + 通道A日行（b1−b0）。
	seedRequestRow(t, d, "r_0001", 10, 1, 100, 50, 0)
	seedRequestRow(t, d, "r_0002", 10, 2, 100, 50, 0)
	seedRequestRow(t, d, "r_0003", 10, 3, 100, 50, 0)
	applySample(t, d, "inst-1", localDayMS(10, 12), b0)
	applySample(t, d, "inst-1", localDayMS(10, 13), b1)
	carrySeq(t, d, "inst-1", 3)

	// 清空全部：引擎在线重基到 b1；清理时刻已见最大序号 3。
	if _, err := d.CleanupUsage(CleanupTypeAll, CleanupScopeAll, time.Now(),
		CleanupOptions{EngineTotals: &b1, RequestSeqWatermark: 3}); err != nil {
		t.Fatalf("CleanupUsage: %v", err)
	}
	cp := mustCheckpoint(t, d, "inst-1")
	if cp.LastRequestIDSeq != 3 {
		t.Fatalf("水位 = %d, want 3", cp.LastRequestIDSeq)
	}

	// 通道B：引擎环形列表把旧请求（序号 1–3）与新请求（序号 4）一并重投递。
	// 采集侧规则（basalt channelb）：序号 ≤ 水位 → 过滤；此处按同一规则模拟。
	ring := []RequestLogRow{
		{ID: "r_0001", EngineInstanceID: "inst-1", Model: "m1", StartedAt: localDayMS(10, 1), Status: "completed", InputTokens: 100, OutputTokens: 50, TotalTokens: 150, DurationMs: 1},
		{ID: "r_0002", EngineInstanceID: "inst-1", Model: "m1", StartedAt: localDayMS(10, 2), Status: "completed", InputTokens: 100, OutputTokens: 50, TotalTokens: 150, DurationMs: 1},
		{ID: "r_0003", EngineInstanceID: "inst-1", Model: "m1", StartedAt: localDayMS(10, 3), Status: "completed", InputTokens: 100, OutputTokens: 50, TotalTokens: 150, DurationMs: 1},
		{ID: "r_0004", EngineInstanceID: "inst-1", Model: "m1", StartedAt: localDayMS(0, 9), Status: "completed", InputTokens: 100, OutputTokens: 50, TotalTokens: 150, DurationMs: 1},
	}
	var toWrite []RequestLogRow
	for _, r := range ring {
		if requestIDSeq(r.ID) > cp.LastRequestIDSeq {
			toWrite = append(toWrite, r)
		}
	}
	if _, err := d.UpsertRequestLog(toWrite); err != nil {
		t.Fatalf("UpsertRequestLog: %v", err)
	}
	if n := countTable(t, d, "request_log"); n != 1 {
		t.Errorf("环形重投递后应只剩新请求 1 行, 实际 %d（旧请求复活）", n)
	}

	// 通道A：重放清理时刻累计（b1）→ no_change，被删日行不复活。
	if r := applySample(t, d, "inst-1", time.Now().UnixMilli(), b1); r.Outcome != OutcomeNoChange {
		t.Errorf("重放 outcome = %s, want no_change", r.Outcome)
	}
	if n, _ := d.DailyUsageCount(localDayStr(10)); n != 0 {
		t.Error("day-10 日行不得复活")
	}

	// 重启（重开同一文件）：水位/基线保留；再次重放仍 no_change；
	// 新增累计只落今天。
	path := d.Path()
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	d2 := openTestDBAt(t, path)
	cp2, err := d2.GetCheckpoint("inst-1")
	if err != nil {
		t.Fatalf("重启后 GetCheckpoint: %v", err)
	}
	if cp2.LastRequestIDSeq != 3 || cp2.TotalsPromptAtCheckpoint != b1.Prompt {
		t.Errorf("重启后检查点恢复错误: %+v", cp2)
	}
	if r := applySample(t, d2, "inst-1", time.Now().UnixMilli(), b1); r.Outcome != OutcomeNoChange {
		t.Errorf("重启后重放 outcome = %s, want no_change", r.Outcome)
	}
	if n := countTable(t, d2, "request_log"); n != 1 {
		t.Errorf("重启后 request_log 应仍 1 行, 实际 %d", n)
	}
	b2 := ChannelATotals{Requests: 6, Prompt: 700, Cached: 0, Written: 350}
	if r := applySample(t, d2, "inst-1", time.Now().UnixMilli(), b2); r.Outcome != OutcomeApplied {
		t.Fatalf("重启后新增 outcome = %s, want applied", r.Outcome)
	}
	row, err := d2.DailyRow(localDayStr(0))
	if err != nil {
		t.Fatalf("DailyRow(today): %v", err)
	}
	if row.InputTokens != b2.Prompt-b1.Prompt || row.Requests != b2.Requests-b1.Requests {
		t.Errorf("重启后新增只应计增量: %+v", row)
	}
	if n, _ := d2.DailyUsageCount(localDayStr(10)); n != 0 {
		t.Error("重启后 day-10 仍不得复活")
	}
}

// ---------------------------------------------------------------------------
// 场景：引擎离线清空 → 保留基线+待确认标记；连续清理两次幂等；重启恢复；
// 重连首轮提交只清标记不补旧账。
// ---------------------------------------------------------------------------

func TestCleanupOfflineTwiceAndRestartIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "monitor.db")
	d := openTestDBAt(t, path)
	b0 := ChannelATotals{Requests: 10, Prompt: 1000, Cached: 0, Written: 500}

	// 前置：检查点（gen 1、seq 5、基线 b0 六计数器完整）+ 今日数据。
	// SetCheckpoint 是全行替换：基线六字段必须全部写明，否则未写字段
	// 以 0 入库，重放对比时多出「Written 增量」假象。
	if err := d.SetCheckpoint(Checkpoint{
		InstanceID: "inst-1", LastRequestIDSeq: 5,
		TotalsRequestsAtCheckpoint: b0.Requests, TotalsPromptAtCheckpoint: b0.Prompt,
		TotalsCachedAtCheckpoint: b0.Cached, TotalsWrittenAtCheckpoint: b0.Written,
		TotalsPromptMSAtCheckpoint: b0.PromptMS, TotalsDecodeMSAtCheckpoint: b0.DecodeMS,
		Generation: 1, UpdatedAt: localDayMS(1, 0),
	}); err != nil {
		t.Fatal(err)
	}
	seedRequestRow(t, d, "r_0009", 0, 9, 100, 50, 0)
	seedDailyRow(t, d, localDayStr(0), 300)

	// 第一次清理（引擎离线：EngineTotals nil）→ 保留基线 + 待确认标记，gen+1。
	first, err := d.CleanupUsage(CleanupTypeAll, CleanupScopeAll, time.Now(), CleanupOptions{})
	if err != nil {
		t.Fatalf("第一次清理: %v", err)
	}
	if first.RebasedBaseline {
		t.Error("引擎离线时 RebasedBaseline 应为 false（保留基线路径）")
	}
	cp := mustCheckpoint(t, d, "inst-1")
	if cp.Generation != 2 || !cp.BaselinePendingConfirm || cp.TotalsPromptAtCheckpoint != b0.Prompt || cp.LastRequestIDSeq != 5 {
		t.Fatalf("第一次清理后检查点错误: %+v", cp)
	}

	// 重启（重开库）：待确认标记/基线/水位/世代全部恢复。
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	d = openTestDBAt(t, path)
	cp = mustCheckpoint(t, d, "inst-1")
	if cp.Generation != 2 || !cp.BaselinePendingConfirm || cp.TotalsPromptAtCheckpoint != b0.Prompt || cp.LastRequestIDSeq != 5 {
		t.Fatalf("重启后检查点恢复错误: %+v", cp)
	}

	// 第二次清理（仍离线）：幂等——无数据可删、基线保留、gen 再 +1、标记仍待确认。
	second, err := d.CleanupUsage(CleanupTypeAll, CleanupScopeAll, time.Now(), CleanupOptions{})
	if err != nil {
		t.Fatalf("第二次清理: %v", err)
	}
	if second.Deleted != (CleanupCounts{}) || len(second.AffectedDates) != 0 {
		t.Errorf("第二次清理应无可删: %+v", second)
	}
	cp = mustCheckpoint(t, d, "inst-1")
	if cp.Generation != 3 || !cp.BaselinePendingConfirm || cp.TotalsPromptAtCheckpoint != b0.Prompt {
		t.Errorf("第二次清理后检查点错误: %+v", cp)
	}

	// 重连首轮通道A提交（累计仍为 b0）：no_change 但推进检查点 → 待确认标记
	// 自然清零；今日保持 0（不补清理前旧账）。
	r := applySample(t, d, "inst-1", time.Now().UnixMilli(), b0)
	if r.Outcome != OutcomeNoChange {
		t.Errorf("重连首轮 outcome = %s, want no_change", r.Outcome)
	}
	cp = mustCheckpoint(t, d, "inst-1")
	if cp.BaselinePendingConfirm {
		t.Error("重连首轮提交后待确认标记应清零")
	}
	if row, err := d.DailyRow(localDayStr(0)); err == nil && row.TotalTokens != 0 {
		t.Errorf("重连后不得补回清理前累计: 今日 total = %d", row.TotalTokens)
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("DailyRow: %v", err)
	}

	// 再新增：只计增量。
	b1 := ChannelATotals{Requests: 11, Prompt: 1100, Cached: 0, Written: 550}
	if r := applySample(t, d, "inst-1", time.Now().UnixMilli(), b1); r.Outcome != OutcomeApplied {
		t.Fatalf("新增 outcome = %s, want applied", r.Outcome)
	}
	row, err := d.DailyRow(localDayStr(0))
	if err != nil {
		t.Fatalf("DailyRow(today): %v", err)
	}
	if row.InputTokens != 100 || row.OutputTokens != 50 || row.Requests != 1 {
		t.Errorf("新增只应计增量: %+v, want 100/50/1", row)
	}
}

// ---------------------------------------------------------------------------
// 场景：历史恢复矩阵——requests / history 清理后重开 monitor.db，
// 该保留的保留、该消失的消失，检查点原样恢复。
// ---------------------------------------------------------------------------

func TestCleanupRestartRecoveryMatrix(t *testing.T) {
	// A：requests 清理（只删明细）+ 重启 → 聚合/缺口/检查点全保留。
	func() {
		path := filepath.Join(t.TempDir(), "monitor.db")
		d := openTestDBAt(t, path)
		seedRequestRow(t, d, "old-1", 10, 1, 100, 50, 0)
		seedDailyRow(t, d, localDayStr(10), 150)
		seedHourlyBucket(t, d, localDayStr(10), 1, 150)
		if _, err := d.RecordGap("monitor_restart", "inst-1", localDayStr(10), 0, localDayMS(10, 2), 1, "test", time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := d.SetCheckpoint(Checkpoint{InstanceID: "inst-1", LastRequestIDSeq: 5,
			TotalsRequestsAtCheckpoint: 5, TotalsPromptAtCheckpoint: 500,
			Generation: 2, UpdatedAt: localDayMS(1, 0)}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.CleanupUsage(CleanupTypeRequests, CleanupScope7d, time.Now(), CleanupOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		d2 := openTestDBAt(t, path)
		if countTable(t, d2, "request_log") != 0 || countTable(t, d2, "request_content") != 0 {
			t.Error("A: 重启后明细应仍为空")
		}
		if countTable(t, d2, "daily_usage") != 1 || countTable(t, d2, "usage_hourly") != 1 || countTable(t, d2, "usage_gaps") != 1 {
			t.Error("A: requests 清理的聚合/缺口应跨重启保留")
		}
		cp, err := d2.GetCheckpoint("inst-1")
		if err != nil || cp.LastRequestIDSeq != 5 || cp.Generation != 2 || cp.TotalsPromptAtCheckpoint != 500 {
			t.Errorf("A: 重启后检查点应原样恢复: %+v err=%v", cp, err)
		}
	}()

	// B：history 7d 清理（删 day-10 明细+聚合，保留今天）+ 重启 → 边界保持。
	func() {
		path := filepath.Join(t.TempDir(), "monitor.db")
		d := openTestDBAt(t, path)
		seedRequestRow(t, d, "old-1", 10, 1, 100, 50, 0)
		seedRequestRow(t, d, "keep-1", 0, 1, 200, 80, 0)
		seedDailyRow(t, d, localDayStr(10), 150)
		seedDailyRow(t, d, localDayStr(0), 280)
		if _, err := d.CleanupUsage(CleanupTypeHistory, CleanupScope7d, time.Now(), CleanupOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		d2 := openTestDBAt(t, path)
		if n, _ := d2.DailyUsageCount(localDayStr(10)); n != 0 {
			t.Error("B: 重启后 day-10 日行应仍不存在")
		}
		if n, _ := d2.DailyUsageCount(localDayStr(0)); n != 1 {
			t.Error("B: 重启后今天日行应保留")
		}
		if countTable(t, d2, "request_log") != 1 {
			t.Error("B: 重启后应只剩今天的明细")
		}
	}()
}

// ---------------------------------------------------------------------------
// 跨天：跨午夜长请求归开始日（口径不变）；日归属与 server_today 同源
// （主机本地时区）；引擎空闲/离线时新一天不残留昨日数据。
// ---------------------------------------------------------------------------

// TestCrossMidnightLongRequestBelongsToStartDay 钉死口径：request_log 按
// started_at 归日——23:50 开始、00:10 结束的长请求计入开始日，结束日不受影响。
func TestCrossMidnightLongRequestBelongsToStartDay(t *testing.T) {
	d := openCleanupTestDB(t)
	now := time.Now()
	day1 := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local).AddDate(0, 0, -1)
	day2 := day1.AddDate(0, 0, 1)
	started := day1.Add(23*time.Hour + 50*time.Minute).UnixMilli()
	ended := day2.Add(10 * time.Minute).UnixMilli()
	row := RequestLogRow{
		ID: "cross-1", EngineInstanceID: "inst-1", Model: "m1",
		StartedAt: started, EndedAt: &ended, Status: "completed",
		InputTokens: 100, OutputTokens: 50, TotalTokens: 150, DurationMs: ended - started,
	}
	if _, err := d.UpsertRequestLog([]RequestLogRow{row}); err != nil {
		t.Fatal(err)
	}
	day1Str, day2Str := day1.Format("2006-01-02"), day2.Format("2006-01-02")
	if err := d.RefreshDailyUsage([]string{day1Str, day2Str}); err != nil {
		t.Fatal(err)
	}

	r1, err := d.DailyRow(day1Str)
	if err != nil {
		t.Fatalf("DailyRow(day1): %v", err)
	}
	if r1.Requests != 1 || r1.InputTokens != 100 {
		t.Errorf("开始日应计入长请求: %+v", r1)
	}
	r2, err := d.DailyRow(day2Str)
	if err != nil {
		t.Fatalf("DailyRow(day2): %v", err)
	}
	if r2.Requests != 0 || r2.TotalTokens != 0 {
		t.Errorf("结束日不得计入（归开始日）: %+v", r2)
	}
	f1, t1, _ := dayRangeMS(day1Str)
	agg1, _ := d.Aggregate(f1, t1)
	if agg1.RequestCount != 1 {
		t.Errorf("day1 Aggregate = %+v, want 1 条", agg1)
	}
	f2, t2, _ := dayRangeMS(day2Str)
	agg2, _ := d.Aggregate(f2, t2)
	if agg2.RequestCount != 0 {
		t.Errorf("day2 Aggregate = %+v, want 0 条", agg2)
	}
	// 小时桶同样按 started_at 归日：day1 的 23 点桶有值，day2 全空。
	h1, err := d.UsageHourly(day1Str)
	if err != nil {
		t.Fatal(err)
	}
	if len(h1) != 24 || h1[23].Requests != 1 {
		t.Errorf("day1 小时桶 23 点应含该请求: %+v", h1[23])
	}
	h2, err := d.UsageHourly(day2Str)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range h2 {
		if b.Requests != 0 {
			t.Errorf("day2 小时桶应全空: hour=%d reqs=%d", b.Hour, b.Requests)
		}
	}
}

// TestEngineIdleDayBoundaryNoStaleYesterday 钉死「引擎空闲/离线跨天」语义：
// 只有昨日数据时，新一天的聚合查询返回空/零，绝不残留昨日值。
func TestEngineIdleDayBoundaryNoStaleYesterday(t *testing.T) {
	d := openCleanupTestDB(t)
	// 只种子昨天的数据（通道A + 明细）。
	b0 := ChannelATotals{Requests: 1, Prompt: 100, Cached: 0, Written: 50}
	b1 := ChannelATotals{Requests: 2, Prompt: 250, Cached: 0, Written: 120}
	applySample(t, d, "inst-1", localDayMS(1, 12), b0)
	applySample(t, d, "inst-1", localDayMS(1, 13), b1)
	seedRequestRow(t, d, "y_0001", 1, 12, 150, 70, 0)
	yesterday := localDayStr(1)
	today := localDayStr(0)

	// 新一天的各聚合入口全部为空/零。
	fms, tms := TodayBounds(time.Now())
	agg, err := d.Aggregate(fms, tms)
	if err != nil {
		t.Fatal(err)
	}
	if agg.RequestCount != 0 || agg.TotalTokens != 0 {
		t.Errorf("今日 Aggregate 应零值（引擎空闲不残留昨日）: %+v", agg)
	}
	if _, err := d.DailyRow(today); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("今日日行应不存在: err=%v", err)
	}
	hb, err := d.UsageHourly(today)
	if err != nil {
		t.Fatal(err)
	}
	if len(hb) != 0 {
		t.Errorf("今日小时桶 rollup 应为空（未刷新）: %d 行", len(hb))
	}
	live, err := d.UsageHourlyLive(today)
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 0 {
		t.Errorf("今日小时桶 live 兜底应为空（无明细）: %d 行", len(live))
	}
	comp, err := d.CompletenessForRange(today, today)
	if err != nil {
		t.Fatal(err)
	}
	if comp != "empty" {
		t.Errorf("今日完整性 = %q, want empty", comp)
	}
	pts, err := d.TrendBuckets(fms, tms, "day")
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != 1 || pts[0].InputTokens != 0 || pts[0].OutputTokens != 0 {
		t.Errorf("今日趋势应为单个零桶: %+v", pts)
	}
	maxDate, err := d.MaxDailyDate()
	if err != nil {
		t.Fatal(err)
	}
	if maxDate != yesterday {
		t.Errorf("MaxDailyDate = %q, want %q（昨日是最新数据日）", maxDate, yesterday)
	}
}

// TestDayAttributionUsesHostLocalZone 钉死日归属与 server_today 同源：
// 全部换算走 time.Local（主机本地时区）。
func TestDayAttributionUsesHostLocalZone(t *testing.T) {
	// 本地午夜边界：午夜前 1ms 属昨日，午夜起属今日。
	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	midnightMS := midnight.UnixMilli()
	todayStr := midnight.Format("2006-01-02")
	yesterdayStr := midnight.AddDate(0, 0, -1).Format("2006-01-02")
	if got := localDateMS(midnightMS - 1); got != yesterdayStr {
		t.Errorf("本地午夜前 1ms 归属 = %q, want %q", got, yesterdayStr)
	}
	if got := localDateMS(midnightMS); got != todayStr {
		t.Errorf("本地午夜归属 = %q, want %q", got, todayStr)
	}
	// dayRangeMS 边界 == 本地时区构造的日界（AddDate 跨 DST 安全）。
	fms, tms, err := dayRangeMS(todayStr)
	if err != nil {
		t.Fatal(err)
	}
	if fms != midnightMS || tms != midnight.AddDate(0, 0, 1).UnixMilli() {
		t.Errorf("dayRangeMS(%s) = [%d,%d), want 本地日界", todayStr, fms, tms)
	}
	// 通道A日归属取采样时刻的本地日：午夜后 30 分钟的样本落今日。
	d := openCleanupTestDB(t)
	b0 := ChannelATotals{Requests: 1, Prompt: 10, Cached: 0, Written: 5}
	applySample(t, d, "inst-1", midnightMS+30*60*1000, b0) // 首观测
	applySample(t, d, "inst-1", midnightMS+60*60*1000, ChannelATotals{Requests: 2, Prompt: 20, Cached: 0, Written: 10})
	if n, _ := d.DailyUsageCount(todayStr); n != 1 {
		t.Errorf("午夜后样本应落今日 %s, 日行数 = %d", todayStr, n)
	}
	if n, _ := d.DailyUsageCount(yesterdayStr); n != 0 {
		t.Errorf("昨日不应被写入: %d 行", n)
	}
}
