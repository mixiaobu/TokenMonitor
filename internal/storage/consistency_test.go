package storage

// consistency_test.go — 双通道 Token 一致性测试(Agent G 交付)。
//
// 验证双通道记账在存储层的一致性契约:
//
//	通道 A(累计):ApplyChannelADelta 把引擎 totals 差量 additive 汇入
//	              daily_usage / usage_hourly,基线持久在 collector_checkpoints;
//	              Δ<0 → usage_gaps(kind=counter_reset),不回减。
//	通道 B(明细):CommitRequests 写 request_log 并按日重算聚合(同事务)。
//
// 覆盖任务②全部 7 条关键约束(cached<=input 不被掩盖 / 不完整不标完整 /
// 状态真实值 / A-B 一致 / 重启持久 / gap 记录 / 重复快照幂等),共 19 个子场景。
// 全部使用 t.TempDir() 临时库,不触碰 monitor.db / mock.db。

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tokenmonitor/internal/model"
)

// ---------------------------------------------------------------------------
// helpers(名字带 cons 前缀,避免与既有测试 helper 冲突)
// ---------------------------------------------------------------------------

// consBatchRows 返回同一批 3 条请求(通道 B 明细)。批总量:
// input 600 / output 180 / cached 180 / total 780 / prefill 420。
// 全部落在 start 所在本地小时的 09 点段(由调用方给定 start)。
func consBatchRows(start time.Time) []RequestLogRow {
	mk := func(id string, min int, in, out, cached int64) RequestLogRow {
		st := start.Add(time.Duration(min) * time.Minute)
		return RequestLogRow{
			ID: id, EngineInstanceID: "inst-batch", Model: "m1",
			StartedAt: st.UnixMilli(),
			EndedAt:   i64Ptr(st.Add(5 * time.Second).UnixMilli()),
			Status:    "completed", InputTokens: in, OutputTokens: out, CachedTokens: cached,
			TotalTokens: in + out, DurationMs: 5000,
			DecodeTokS:   nil, // 无 decode 样本 → decode_ms/avg 两侧都为 0,便于跨通道对比
			FinishReason: strPtr("stop"),
		}
	}
	return []RequestLogRow{
		mk("r1", 10, 100, 50, 40),
		mk("r2", 20, 200, 60, 60),
		mk("r3", 30, 300, 70, 80),
	}
}

const (
	consBatchIn     int64 = 600
	consBatchOut    int64 = 180
	consBatchCached int64 = 180
	consBatchTotal  int64 = 780
	consBatchPre    int64 = 420 // Σ(input−cached) = clamp(600−180)
	consBatchReqs   int64 = 3
)

func consMustDaily(t *testing.T, db *DB, day string) DailyUsageRow {
	t.Helper()
	row, err := db.DailyRow(day)
	if err != nil {
		t.Fatalf("DailyRow(%s): %v", day, err)
	}
	return row
}

func consHourBucket(t *testing.T, db *DB, day string, hour int) model.HourlyBucket {
	t.Helper()
	buckets, err := db.UsageHourly(day)
	if err != nil {
		t.Fatalf("UsageHourly(%s): %v", day, err)
	}
	for _, b := range buckets {
		if b.Hour == hour {
			return b
		}
	}
	t.Fatalf("UsageHourly(%s): hour %d bucket not found", day, hour)
	return model.HourlyBucket{}
}

func consFindGap(t *testing.T, db *DB, kind string) model.UsageGap {
	t.Helper()
	gaps, err := db.RecentGaps(50)
	if err != nil {
		t.Fatalf("RecentGaps: %v", err)
	}
	for _, g := range gaps {
		if g.Kind == kind {
			return g
		}
	}
	t.Fatalf("no usage_gaps row with kind %q (have %d rows)", kind, len(gaps))
	return model.UsageGap{}
}

// consOpenAt 打开(必要时创建)指定路径的库;重启场景手动控制 Close/重开。
func consOpenAt(t *testing.T, path string) *DB {
	t.Helper()
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%s): %v", path, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// ============================================================================
// 约束①:cached <= input 的原始关系不被 clamp/截断掩盖
// ============================================================================

// runConsistencyDualChannel/cached_gt_input_raw_preserved:
// 引擎污染报告(cached > input)时,通道 A 聚合必须原样保留两个计数器——
// 测试断言精确原始值,绝不在断言侧 clamp 掩盖(Phase 3.5 回顾:cache_hit_rate>1)。
func runCachedGTInputRawPreserved(t *testing.T) {
	db := openTestDB(t)
	day := "2026-12-20"
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)

	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-pollute", At: t0.UnixMilli(),
		Totals: ChannelATotals{Requests: 10, Prompt: 1000, Cached: 300, Written: 200},
	}); err != nil {
		t.Fatalf("first observation: %v", err)
	}
	// Δ = {req 10, prompt 1000, cached 2200, written 400} —— cached(2200) > input(1000)。
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-pollute", At: t1.UnixMilli(),
		Totals: ChannelATotals{Requests: 20, Prompt: 2000, Cached: 2500, Written: 600},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q, want applied", res.Outcome)
	}
	if res.Delta.Cached != 2200 {
		t.Errorf("delta cached = %d, want 2200 (raw)", res.Delta.Cached)
	}

	row := consMustDaily(t, db, day)
	// 原始关系保留:cached 2200 > input 1000(hit rate 2.2),不得被截成 1000。
	if row.InputTokens != 1000 || row.CachedTokens != 2200 {
		t.Errorf("daily in/cached = %d/%d, want 1000/2200 (raw, unclamped)", row.InputTokens, row.CachedTokens)
	}
	if row.CachedTokens <= row.InputTokens {
		t.Errorf("cached<=input relation lost: cached=%d input=%d", row.CachedTokens, row.InputTokens)
	}
	if row.OutputTokens != 400 || row.Requests != 10 || row.TotalTokens != 1400 {
		t.Errorf("daily out/req/total = %d/%d/%d, want 400/10/1400", row.OutputTokens, row.Requests, row.TotalTokens)
	}
	// 小时桶同样保留原始值(通道 A 不 clamp input/cached)。
	hb := consHourBucket(t, db, day, 10)
	if hb.InputTokens != 1000 || hb.CachedTokens != 2200 {
		t.Errorf("hourly in/cached = %d/%d, want 1000/2200 (raw)", hb.InputTokens, hb.CachedTokens)
	}
	// 派生列 prefill 才允许 clamp(cached ⊆ prompt 之外的恶意报告):clamp(1000−2200)=0。
	if row.PrefillTokens == nil || *row.PrefillTokens != 0 {
		t.Errorf("prefill = %v, want 0 (derived clamp of 1000−2200)", row.PrefillTokens)
	}
}

// runConsistencyDualChannel/pre35_null_baseline_holds_unknown_mass:
// Phase 3.5 迁移形状回归:v2 检查点行(v3 基线列 NULL)+ 升级后首个样本。
// 整实例寿命 cached 不得当作一个 delta 倾泻(cached>input 污染形状);
// v2 列(requests/prompt)差量照常应用,NULL 列本窗 delta=0(保持,不捏造)。
func runPre35NullBaselineHoldsUnknownMass(t *testing.T) {
	db := openTestDB(t)
	day := "2026-12-20"
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)

	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-v2", At: t0.UnixMilli(),
		Totals: ChannelATotals{Requests: 10, Prompt: 1000, Cached: 300, Written: 200},
	}); err != nil {
		t.Fatalf("first observation: %v", err)
	}
	// 模拟 v2→v3 迁移前的行:v3 基线列回到 NULL(channel A 从未 diff 过)。
	if _, err := db.db.Exec(`UPDATE collector_checkpoints
		SET totals_cached_at_checkpoint = NULL, totals_written_at_checkpoint = NULL,
		    totals_prompt_ms_at_checkpoint = NULL, totals_decode_ms_at_checkpoint = NULL
		WHERE instance_id = 'inst-v2'`); err != nil {
		t.Fatalf("null out v3 baseline columns: %v", err)
	}
	// 样本携带整实例寿命 cached 5000:未修复形状下 delta cached = 5000−0 = 5000,
	// 对 input 200 → hit rate 25(污染);修复后 NULL 列保持为样本值 → delta 0。
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-v2", At: t1.UnixMilli(),
		Totals: ChannelATotals{Requests: 20, Prompt: 1200, Cached: 5000, Written: 100},
	})
	if err != nil {
		t.Fatalf("apply on NULL-baseline row: %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q, want applied", res.Outcome)
	}
	row := consMustDaily(t, db, day)
	// v2 列差量照常:+10 req / +200 input;NULL v3 列本窗 delta 0 → cached 0(不是 5000)。
	if row.Requests != 10 || row.InputTokens != 200 || row.CachedTokens != 0 || row.OutputTokens != 0 {
		t.Errorf("daily = req%d in%d out%d cached%d, want 10/200/0/0 (lifetime cached must not dump)",
			row.Requests, row.InputTokens, row.OutputTokens, row.CachedTokens)
	}
	// 基线已重建为真实观测值(非 NULL、非 0 寿命值)。
	cp, err := db.GetCheckpoint("inst-v2")
	if err != nil {
		t.Fatalf("GetCheckpoint: %v", err)
	}
	if cp.TotalsCachedAtCheckpoint != 5000 || cp.TotalsRequestsAtCheckpoint != 20 || cp.TotalsPromptAtCheckpoint != 1200 {
		t.Errorf("checkpoint baseline = req%d prompt%d cached%d, want 20/1200/5000",
			cp.TotalsRequestsAtCheckpoint, cp.TotalsPromptAtCheckpoint, cp.TotalsCachedAtCheckpoint)
	}
}

// ============================================================================
// 约束②:有 gap 的日/小时不得标 complete
// ============================================================================

// runConsistencyDualChannel/gap_day_marked_partial_not_complete:
// 两条聚合路径都必须 gap-aware:通道 B refresh(completenessFor)与通道 A
// daily upsert(数 usage_gaps)。有 gap 的日 → partial(绝不 complete);
// 无 gap 对照日 → complete。
func runConsistencyDualChannelGapDayNotComplete(t *testing.T) {
	db := openTestDB(t)
	day1, day2, day3 := "2026-12-20", "2026-12-21", "2026-12-22"
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.Local)
	start := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)

	// —— 通道 B 路径:先记 gap,再 CommitRequests 刷新日行。
	if _, err := db.RecordGap("engine_restart", "inst-gap", day1,
		start.UnixMilli(), start.Add(time.Hour).UnixMilli(), 500, "test gap", now); err != nil {
		t.Fatalf("RecordGap: %v", err)
	}
	if err := db.CommitRequests(consBatchRows(start), []string{day1}); err != nil {
		t.Fatalf("CommitRequests: %v", err)
	}
	row1 := consMustDaily(t, db, day1)
	if row1.Completeness != "partial" {
		t.Errorf("channel-B day with gap: completeness = %q, want partial", row1.Completeness)
	}
	if row1.GapCount != 1 {
		t.Errorf("channel-B day gap_count = %d, want 1", row1.GapCount)
	}

	// —— 通道 A 路径:gap 先行,ApplyChannelADelta 的日 upsert 必须数到它。
	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.Local)
	t1 := time.Date(2026, 12, 21, 11, 0, 0, 0, time.Local)
	if _, err := db.RecordGap("timer_miss", "inst-gapA", day2,
		t0.UnixMilli(), t1.UnixMilli(), 100, "test gap A", now); err != nil {
		t.Fatalf("RecordGap day2: %v", err)
	}
	for _, s := range []ChannelASample{
		{InstanceID: "inst-gapA", At: t0.UnixMilli(), Totals: ChannelATotals{}},
		{InstanceID: "inst-gapA", At: t1.UnixMilli(), Totals: ChannelATotals{Requests: 3, Prompt: consBatchIn, Cached: consBatchCached, Written: consBatchOut}},
	} {
		if _, err := db.ApplyChannelADelta(s); err != nil {
			t.Fatalf("ApplyChannelADelta: %v", err)
		}
	}
	row2 := consMustDaily(t, db, day2)
	if row2.Completeness != "partial" {
		t.Errorf("channel-A day with gap: completeness = %q, want partial", row2.Completeness)
	}
	if row2.Completeness == "complete" || row2.Completeness == "empty" {
		t.Errorf("gap day must never be complete/empty, got %q", row2.Completeness)
	}

	// —— 对照:无 gap 的日 → complete(证明 partial 不是无差别默认)。
	t2 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.Local)
	t3 := time.Date(2026, 12, 22, 11, 0, 0, 0, time.Local)
	for _, s := range []ChannelASample{
		{InstanceID: "inst-clean", At: t2.UnixMilli(), Totals: ChannelATotals{}},
		{InstanceID: "inst-clean", At: t3.UnixMilli(), Totals: ChannelATotals{Requests: 1, Prompt: 100, Cached: 10, Written: 20}},
	} {
		if _, err := db.ApplyChannelADelta(s); err != nil {
			t.Fatalf("ApplyChannelADelta clean: %v", err)
		}
	}
	row3 := consMustDaily(t, db, day3)
	if row3.Completeness != "complete" {
		t.Errorf("clean day completeness = %q, want complete", row3.Completeness)
	}
}

// runConsistencyDualChannel/cross_day_unattributed_estimated_time:
// 跨午夜窗口且采集器未给精确归属 → 样本日标 estimated_time(不是 complete),
// 并记 usage_gaps(kind=unattributed);小时桶保持 complete(小时级从不 partial——
// gap-aware completeness 是日表职责,phase3.go UsageHourlyLive 注释)。
func runConsistencyDualChannelCrossDayUnattributed(t *testing.T) {
	db := openTestDB(t)
	day2 := "2026-12-21"
	t23 := time.Date(2026, 12, 20, 23, 0, 0, 0, time.Local)
	t01 := time.Date(2026, 12, 21, 1, 0, 0, 0, time.Local)

	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-cross", At: t23.UnixMilli(), Totals: ChannelATotals{},
	}); err != nil {
		t.Fatalf("first observation: %v", err)
	}
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-cross", At: t01.UnixMilli(),
		Totals: ChannelATotals{Requests: 5, Prompt: 500, Cached: 100, Written: 50},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if res.Outcome != OutcomeApplied || !res.CrossDay {
		t.Fatalf("outcome/crossday = %q/%v, want applied/true", res.Outcome, res.CrossDay)
	}
	row := consMustDaily(t, db, day2)
	if row.Completeness != "estimated_time" {
		t.Errorf("unattributed cross-day: completeness = %q, want estimated_time (never complete)", row.Completeness)
	}
	if row.InputTokens != 500 || row.OutputTokens != 50 || row.CachedTokens != 100 || row.Requests != 5 {
		t.Errorf("daily = %d/%d/%d/%d, want 500/50/100/5", row.InputTokens, row.OutputTokens, row.CachedTokens, row.Requests)
	}
	g := consFindGap(t, db, "unattributed")
	if g.Day != day2 || g.InstanceID != "inst-cross" {
		t.Errorf("unattributed gap = day%q inst%q, want day%q inst%q", g.Day, g.InstanceID, day2, "inst-cross")
	}
	// 小时桶存在且为 complete(小时级语义:有数据即 complete,无 gap 降级)。
	hb := consHourBucket(t, db, day2, 1)
	if hb.Completeness != "complete" || hb.InputTokens != 500 {
		t.Errorf("hourly bucket = %q in%d, want complete in500", hb.Completeness, hb.InputTokens)
	}
}

// runConsistencyDualChannel/cross_day_exact_attribution_splits_days:
// 同一跨午夜窗口,采集器给出精确 Attribution → 不记 unattributed gap,
// 两天各自 complete,token 质量按归属拆分(对照上一条的 estimated_time)。
func runConsistencyDualChannelCrossDayExactAttribution(t *testing.T) {
	db := openTestDB(t)
	day1, day2 := "2026-12-20", "2026-12-21"
	t23 := time.Date(2026, 12, 20, 23, 0, 0, 0, time.Local)
	t01 := time.Date(2026, 12, 21, 1, 0, 0, 0, time.Local)

	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-split", At: t23.UnixMilli(), Totals: ChannelATotals{},
	}); err != nil {
		t.Fatalf("first observation: %v", err)
	}
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-split", At: t01.UnixMilli(),
		Totals: ChannelATotals{Requests: 5, Prompt: 500, Cached: 100, Written: 50},
		Attribution: []ChannelAAttribution{
			{Day: day1, Hour: 23, Totals: ChannelATotals{Requests: 2, Prompt: 200, Cached: 40, Written: 20}},
			{Day: day2, Hour: 1, Totals: ChannelATotals{Requests: 3, Prompt: 300, Cached: 60, Written: 30}},
		},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q, want applied", res.Outcome)
	}
	// 无 unattributed gap(精确归属)。
	gaps, err := db.RecentGaps(50)
	if err != nil {
		t.Fatalf("RecentGaps: %v", err)
	}
	for _, g := range gaps {
		if g.Kind == "unattributed" {
			t.Errorf("exact attribution must not record unattributed gap, got %+v", g)
		}
	}
	r1 := consMustDaily(t, db, day1)
	r2 := consMustDaily(t, db, day2)
	if r1.Completeness != "complete" || r2.Completeness != "complete" {
		t.Errorf("exact-split days completeness = %q/%q, want complete/complete", r1.Completeness, r2.Completeness)
	}
	if r1.Requests != 2 || r1.InputTokens != 200 || r1.CachedTokens != 40 || r1.OutputTokens != 20 {
		t.Errorf("day1 row = req%d in%d cached%d out%d, want 2/200/40/20", r1.Requests, r1.InputTokens, r1.CachedTokens, r1.OutputTokens)
	}
	if r2.Requests != 3 || r2.InputTokens != 300 || r2.CachedTokens != 60 || r2.OutputTokens != 30 {
		t.Errorf("day2 row = req%d in%d cached%d out%d, want 3/300/60/30", r2.Requests, r2.InputTokens, r2.CachedTokens, r2.OutputTokens)
	}
}

// runConsistencyDualChannel/empty_hours_never_complete:
// 小时级的「不完整不标完整」:通道 B refresh 写满 24 桶,无请求的小时必须是
// empty(绝不 complete),有请求的小时才是 complete。
func runConsistencyDualChannelEmptyHoursNeverComplete(t *testing.T) {
	db := openTestDB(t)
	day := "2026-12-20"
	start := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	if err := db.CommitRequests(consBatchRows(start), []string{day}); err != nil {
		t.Fatalf("CommitRequests: %v", err)
	}
	buckets, err := db.UsageHourly(day)
	if err != nil {
		t.Fatalf("UsageHourly: %v", err)
	}
	if len(buckets) != 24 {
		t.Fatalf("refresh must write all 24 buckets, got %d", len(buckets))
	}
	for _, b := range buckets {
		switch {
		case b.Requests > 0 && b.Completeness != "complete":
			t.Errorf("hour %d: reqs=%d but completeness=%q, want complete", b.Hour, b.Requests, b.Completeness)
		case b.Requests == 0 && b.Completeness != "empty":
			t.Errorf("hour %d: no requests but completeness=%q, want empty (never complete)", b.Hour, b.Completeness)
		}
	}
	h9 := consHourBucket(t, db, day, 9)
	if h9.InputTokens != consBatchIn || h9.OutputTokens != consBatchOut || h9.CachedTokens != consBatchCached ||
		h9.TotalTokens != consBatchTotal || h9.Requests != consBatchReqs {
		t.Errorf("hour 9 = in%d out%d cached%d total%d req%d, want 600/180/180/780/3",
			h9.InputTokens, h9.OutputTokens, h9.CachedTokens, h9.TotalTokens, h9.Requests)
	}
	// 无 gap → 日行 complete(对照:上一条 gap 日必须 partial)。
	if row := consMustDaily(t, db, day); row.Completeness != "complete" {
		t.Errorf("clean day completeness = %q, want complete", row.Completeness)
	}
}

// ============================================================================
// 约束③:channel_a / channel_b 状态携带真实值(非 0/null)
// 说明:adaptive_secs 与 last_delta_requests 的采集器侧权威值由
// channela_test.go / channelb_test.go 断言(单返回接口 bug 的修复点);
// 本文件钉住状态 API 背后的存储侧持久化真实值:
//   - channel_a.last_delta_at ← checkpoint.UpdatedAt(fallbackChannelAStatus);
//   - channel_a delta 提交真实增量 ← res.Delta + 基线列;
//   - channel_b.recorded_total ← CountRequestsByInstance;
//   - engine.recorded_since ← GetEngineInstance.FirstSeenAt。
// ============================================================================

// runConsistencyDualChannel/channel_a_status_values_real:
// delta 提交后,检查点基线与采样时间全部为真实非零值,返回的 Delta 携带真实增量。
func runConsistencyDualChannelChannelAStatusValuesReal(t *testing.T) {
	db := openTestDB(t)
	day := "2026-12-20"
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	totals := ChannelATotals{Requests: 10, Prompt: 1000, Cached: 300, Written: 200, PromptMS: 500, DecodeMS: 800}

	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-realA", At: t0.UnixMilli(), Totals: ChannelATotals{},
	}); err != nil {
		t.Fatalf("first observation: %v", err)
	}
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-realA", At: t1.UnixMilli(), Totals: totals,
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q, want applied", res.Outcome)
	}
	// 返回的 delta 是真实增量(非 0)。
	if res.Delta != totals {
		t.Errorf("res.Delta = %+v, want %+v (real delta, not zero)", res.Delta, totals)
	}
	if len(res.Days) != 1 || res.Days[0] != day {
		t.Errorf("res.Days = %v, want [%s]", res.Days, day)
	}
	// 检查点:采样时间与六项基线全部为真实值(状态 API 的 last_delta_at 来源)。
	cp, err := db.GetCheckpoint("inst-realA")
	if err != nil {
		t.Fatalf("GetCheckpoint: %v", err)
	}
	if cp.UpdatedAt != t1.UnixMilli() {
		t.Errorf("checkpoint UpdatedAt = %d, want %d (real sample time)", cp.UpdatedAt, t1.UnixMilli())
	}
	if cp.TotalsRequestsAtCheckpoint != totals.Requests || cp.TotalsPromptAtCheckpoint != totals.Prompt ||
		cp.TotalsCachedAtCheckpoint != totals.Cached || cp.TotalsWrittenAtCheckpoint != totals.Written ||
		cp.TotalsPromptMSAtCheckpoint != totals.PromptMS || cp.TotalsDecodeMSAtCheckpoint != totals.DecodeMS {
		t.Errorf("checkpoint baseline = %+v, want the observed totals %+v", cp, totals)
	}
	// 聚合行同样是非零真实值(不是 fabricated zeros)。
	row := consMustDaily(t, db, day)
	if row.Requests != 10 || row.InputTokens != 1000 || row.CachedTokens != 300 || row.OutputTokens != 200 {
		t.Errorf("daily = req%d in%d cached%d out%d, want 10/1000/300/200", row.Requests, row.InputTokens, row.CachedTokens, row.OutputTokens)
	}
}

// runConsistencyDualChannel/channel_b_status_values_real:
// 通道 B 明细计数与引擎实例锚点为真实值:CountRequestsByInstance 提交前后
// 0→N;FirstRecordedAt = 最早 started_at;engine_instances 锚点跨 upsert 保持。
func runConsistencyDualChannelChannelBStatusValuesReal(t *testing.T) {
	db := openTestDB(t)
	day := "2026-12-20"
	start := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	rows := consBatchRows(start)

	n, err := db.CountRequestsByInstance("inst-batch")
	if err != nil {
		t.Fatalf("CountRequestsByInstance: %v", err)
	}
	if n != 0 {
		t.Errorf("count before commit = %d, want 0", n)
	}
	if err := db.CommitRequests(rows, []string{day}); err != nil {
		t.Fatalf("CommitRequests: %v", err)
	}
	n, err = db.CountRequestsByInstance("inst-batch")
	if err != nil {
		t.Fatalf("CountRequestsByInstance: %v", err)
	}
	if n != consBatchReqs {
		t.Errorf("count after commit = %d, want %d (real recorded_total)", n, consBatchReqs)
	}
	fra, err := db.FirstRecordedAt()
	if err != nil {
		t.Fatalf("FirstRecordedAt: %v", err)
	}
	if fra != rows[0].StartedAt {
		t.Errorf("FirstRecordedAt = %d, want %d (earliest started_at)", fra, rows[0].StartedAt)
	}

	// 引擎实例锚点:首见值保留,跨 upsert 不回退。
	now1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	info := model.EngineInstanceInfo{
		InstanceID: "inst-eng", EngineSince: now1.Add(-2 * time.Hour).UnixMilli(),
		Commit: "abc123", Started: now1.Add(-2 * time.Hour).UnixMilli(),
		FirstSeenAt: rows[0].StartedAt, TotalsRequestsAtFirstSeen: 42, RestartCount: 0,
	}
	if err := db.UpsertEngineInstance(info, now1); err != nil {
		t.Fatalf("UpsertEngineInstance: %v", err)
	}
	got, err := db.GetEngineInstance("inst-eng")
	if err != nil {
		t.Fatalf("GetEngineInstance: %v", err)
	}
	if got.FirstSeenAt != info.FirstSeenAt || got.TotalsRequestsAtFirstSeen != 42 || got.Commit != "abc123" {
		t.Errorf("instance anchor = first_seen%d totals%d commit%q, want %d/42/abc123",
			got.FirstSeenAt, got.TotalsRequestsAtFirstSeen, got.Commit, info.FirstSeenAt)
	}
	now2 := now1.Add(time.Hour)
	info.RestartCount = 1
	if err := db.UpsertEngineInstance(info, now2); err != nil {
		t.Fatalf("UpsertEngineInstance again: %v", err)
	}
	got, err = db.GetEngineInstance("inst-eng")
	if err != nil {
		t.Fatalf("GetEngineInstance again: %v", err)
	}
	if got.FirstSeenAt != info.FirstSeenAt || got.TotalsRequestsAtFirstSeen != 42 {
		t.Errorf("anchor regressed on re-upsert: first_seen%d totals%d", got.FirstSeenAt, got.TotalsRequestsAtFirstSeen)
	}
	if got.LastSeenAt != now2.UnixMilli() || got.RestartCount != 1 {
		t.Errorf("last_seen/restarts = %d/%d, want %d/%d", got.LastSeenAt, got.RestartCount, now2.UnixMilli(), 1)
	}
}

// ============================================================================
// 约束④:通道 A(累计)vs 通道 B(明细)一致
// 同一批 3 请求:day1 走通道 B(CommitRequests),day2 走通道 A
// (首观测零基线 + 一次 delta = 批总量)。两侧的日/小时聚合必须逐项一致。
// (分日而非同日:两通道对同一日行的写法不同——B 重算替换、A additive——
//  一致性指「同一批请求经两通道得到相同总量」,不是同日内叠加。)
// ============================================================================

func consSeedBothChannels(t *testing.T, db *DB) {
	t.Helper()
	dayB := "2026-12-20"
	startB := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	if err := db.CommitRequests(consBatchRows(startB), []string{dayB}); err != nil {
		t.Fatalf("CommitRequests: %v", err)
	}
	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.Local)
	t1 := time.Date(2026, 12, 21, 10, 30, 0, 0, time.Local)
	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-consA", At: t0.UnixMilli(), Totals: ChannelATotals{},
	}); err != nil {
		t.Fatalf("first observation: %v", err)
	}
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-consA", At: t1.UnixMilli(),
		Totals: ChannelATotals{Requests: consBatchReqs, Prompt: consBatchIn, Cached: consBatchCached, Written: consBatchOut},
	})
	if err != nil {
		t.Fatalf("ApplyChannelADelta: %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q, want applied", res.Outcome)
	}
}

func consAssertRowEqual(t *testing.T, which string, a, b DailyUsageRow) {
	t.Helper()
	if a.InputTokens != b.InputTokens || a.OutputTokens != b.OutputTokens ||
		a.CachedTokens != b.CachedTokens || a.TotalTokens != b.TotalTokens || a.Requests != b.Requests {
		t.Errorf("%s: channel rows differ: B(in%d out%d cached%d total%d req%d) vs A(in%d out%d cached%d total%d req%d)",
			which, b.InputTokens, b.OutputTokens, b.CachedTokens, b.TotalTokens, b.Requests,
			a.InputTokens, a.OutputTokens, a.CachedTokens, a.TotalTokens, a.Requests)
	}
	if (a.PrefillTokens == nil) != (b.PrefillTokens == nil) ||
		(a.PrefillTokens != nil && *a.PrefillTokens != *b.PrefillTokens) {
		t.Errorf("%s: prefill B=%v A=%v, want equal", which, a.PrefillTokens, b.PrefillTokens)
	}
}

// runConsistencyDualChannel/a_vs_b_daily_totals_consistent:同一批请求经两通道,
// 日聚合五项总量 + prefill 逐项一致,且 cached<=input 原始关系两侧都成立。
func runConsistencyDualChannelAVsBDaily(t *testing.T) {
	db := openTestDB(t)
	consSeedBothChannels(t, db)
	rowB := consMustDaily(t, db, "2026-12-20")
	rowA := consMustDaily(t, db, "2026-12-21")
	// 先钉住批总量本身(防止「两侧一致地错」)。
	for _, r := range []DailyUsageRow{rowB, rowA} {
		if r.InputTokens != consBatchIn || r.OutputTokens != consBatchOut || r.CachedTokens != consBatchCached ||
			r.TotalTokens != consBatchTotal || r.Requests != consBatchReqs {
			t.Errorf("row = in%d out%d cached%d total%d req%d, want 600/180/180/780/3",
				r.InputTokens, r.OutputTokens, r.CachedTokens, r.TotalTokens, r.Requests)
		}
		if r.PrefillTokens == nil || *r.PrefillTokens != consBatchPre {
			t.Errorf("prefill = %v, want %d", r.PrefillTokens, consBatchPre)
		}
		if r.CachedTokens > r.InputTokens {
			t.Errorf("cached<=input violated: cached%d input%d", r.CachedTokens, r.InputTokens)
		}
	}
	consAssertRowEqual(t, "daily", rowA, rowB)
}

// runConsistencyDualChannel/a_vs_b_hourly_totals_consistent:同一批请求经两通道,
// 对应小时桶的 token 五项一致(两侧均无 decode 样本 → decode_ms 皆 0)。
func runConsistencyDualChannelAVsBHourly(t *testing.T) {
	db := openTestDB(t)
	consSeedBothChannels(t, db)
	hB := consHourBucket(t, db, "2026-12-20", 9)  // 通道 B:批落在 09 点段
	hA := consHourBucket(t, db, "2026-12-21", 10) // 通道 A:采样在 10:30
	if hB.InputTokens != hA.InputTokens || hB.OutputTokens != hA.OutputTokens ||
		hB.CachedTokens != hA.CachedTokens || hB.TotalTokens != hA.TotalTokens || hB.Requests != hA.Requests {
		t.Errorf("hourly buckets differ: B(in%d out%d cached%d total%d req%d) vs A(in%d out%d cached%d total%d req%d)",
			hB.InputTokens, hB.OutputTokens, hB.CachedTokens, hB.TotalTokens, hB.Requests,
			hA.InputTokens, hA.OutputTokens, hA.CachedTokens, hA.TotalTokens, hA.Requests)
	}
	if hB.InputTokens != consBatchIn || hA.InputTokens != consBatchIn {
		t.Errorf("hourly input = B%d A%d, want both %d", hB.InputTokens, hA.InputTokens, consBatchIn)
	}
	if hB.DecodeMs != 0 || hA.DecodeMs != 0 {
		t.Errorf("decode_ms = B%d A%d, want both 0 (no decode samples)", hB.DecodeMs, hA.DecodeMs)
	}
}

// ============================================================================
// 约束⑤:重启持久 —— 通道 A 从 collector_checkpoints 基线恢复增量
// ============================================================================

// runConsistencyDualChannel/restart_recovers_checkpoint_baseline:
// 关库重开(模拟监控重启)后:重放旧快照 → no_change(不重复累计);
// 新快照 → delta 只对基线算一次,日聚合等于累计真值(不是两倍)。
func runConsistencyDualChannelRestartRecoversBaseline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "restart.db")
	day := "2026-12-20"
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	t2 := time.Date(2026, 12, 20, 11, 0, 0, 0, time.Local)

	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-restart", At: t0.UnixMilli(), Totals: ChannelATotals{},
	}); err != nil {
		t.Fatalf("first observation: %v", err)
	}
	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-restart", At: t1.UnixMilli(),
		Totals: ChannelATotals{Requests: 10, Prompt: 1000, Cached: 300, Written: 200},
	}); err != nil {
		t.Fatalf("apply t1: %v", err)
	}
	if err := db.Close(); err != nil { // 模拟重启:落盘关闭
		t.Fatalf("Close: %v", err)
	}

	db2 := consOpenAt(t, path) // 重开:基线只能来自 collector_checkpoints
	// 重放重启前的最后一份快照 → 必须 no_change,不得再累计一次。
	res, err := db2.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-restart", At: t1.UnixMilli(),
		Totals: ChannelATotals{Requests: 10, Prompt: 1000, Cached: 300, Written: 200},
	})
	if err != nil {
		t.Fatalf("replay after restart: %v", err)
	}
	if res.Outcome != OutcomeNoChange {
		t.Errorf("replay outcome = %q, want no_change", res.Outcome)
	}
	row := consMustDaily(t, db2, day)
	if row.Requests != 10 || row.InputTokens != 1000 || row.CachedTokens != 300 || row.OutputTokens != 200 {
		t.Errorf("daily after replay = req%d in%d cached%d out%d, want 10/1000/300/200 (no double count)",
			row.Requests, row.InputTokens, row.CachedTokens, row.OutputTokens)
	}
	// 新快照:delta 只对 t1 基线算一次。
	res, err = db2.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-restart", At: t2.UnixMilli(),
		Totals: ChannelATotals{Requests: 15, Prompt: 1500, Cached: 450, Written: 300},
	})
	if err != nil {
		t.Fatalf("apply t2 after restart: %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q, want applied", res.Outcome)
	}
	wantDelta := ChannelATotals{Requests: 5, Prompt: 500, Cached: 150, Written: 100}
	if res.Delta != wantDelta {
		t.Errorf("res.Delta = %+v, want %+v", res.Delta, wantDelta)
	}
	row = consMustDaily(t, db2, day)
	if row.Requests != 15 || row.InputTokens != 1500 || row.CachedTokens != 450 || row.OutputTokens != 300 || row.TotalTokens != 1800 {
		t.Errorf("daily after t2 = req%d in%d cached%d out%d total%d, want 15/1500/450/300/1800 (cumulative truth, not doubled)",
			row.Requests, row.InputTokens, row.CachedTokens, row.OutputTokens, row.TotalTokens)
	}
}

// runConsistencyDualChannel/replay_same_snapshot_ten_times:
// 同一快照连续重放 10 次(重启重放形状):delta 只计一次,日聚合不变。
func runConsistencyDualChannelReplayTenTimes(t *testing.T) {
	db := openTestDB(t)
	day := "2026-12-20"
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	totals := ChannelATotals{Requests: 10, Prompt: 1000, Cached: 300, Written: 200}

	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-replay", At: t0.UnixMilli(), Totals: ChannelATotals{},
	}); err != nil {
		t.Fatalf("first observation: %v", err)
	}
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-replay", At: t1.UnixMilli(), Totals: totals,
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q, want applied", res.Outcome)
	}
	for i := 0; i < 9; i++ { // 共 10 次投递同一快照
		res, err := db.ApplyChannelADelta(ChannelASample{
			InstanceID: "inst-replay", At: t1.UnixMilli(), Totals: totals,
		})
		if err != nil {
			t.Fatalf("replay %d: %v", i, err)
		}
		if res.Outcome != OutcomeNoChange {
			t.Fatalf("replay %d outcome = %q, want no_change", i, res.Outcome)
		}
	}
	row := consMustDaily(t, db, day)
	if row.Requests != 10 || row.InputTokens != 1000 || row.CachedTokens != 300 || row.OutputTokens != 200 {
		t.Errorf("daily after 10x replay = req%d in%d cached%d out%d, want 10/1000/300/200 (counted exactly once)",
			row.Requests, row.InputTokens, row.CachedTokens, row.OutputTokens)
	}
}

// ============================================================================
// 约束⑥:gap 记录 —— 计数器归零/负 delta 记 usage_gaps,聚合不被污染
// ============================================================================

// runConsistencyDualChannel/counter_reset_records_gap:
// 计数器回退 → outcome counter_reset + usage_gaps(kind=counter_reset)行,
// gap 携带实例/日/区间/回退明细;RecentGaps 与 GapsForDay 都能读到。
func runConsistencyDualChannelCounterResetRecordsGap(t *testing.T) {
	db := openTestDB(t)
	day := "2026-12-20"
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	t2 := time.Date(2026, 12, 20, 11, 0, 0, 0, time.Local)

	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-reset", At: t0.UnixMilli(), Totals: ChannelATotals{},
	}); err != nil {
		t.Fatalf("first observation: %v", err)
	}
	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-reset", At: t1.UnixMilli(),
		Totals: ChannelATotals{Requests: 100, Prompt: 1000, Cached: 300, Written: 200},
	}); err != nil {
		t.Fatalf("apply t1: %v", err)
	}
	// 引擎重启,计数器归零后重新计数(全部回退)。
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-reset", At: t2.UnixMilli(),
		Totals: ChannelATotals{Requests: 50, Prompt: 500, Cached: 100, Written: 50},
	})
	if err != nil {
		t.Fatalf("apply reset sample: %v", err)
	}
	if res.Outcome != OutcomeCounterReset {
		t.Fatalf("outcome = %q, want counter_reset", res.Outcome)
	}
	g := consFindGap(t, db, "counter_reset")
	if g.InstanceID != "inst-reset" || g.Day != day {
		t.Errorf("gap = inst%q day%q, want inst%q day%q", g.InstanceID, g.Day, "inst-reset", day)
	}
	if g.StartTS != t1.UnixMilli() || g.EndTS != t2.UnixMilli() {
		t.Errorf("gap interval = %d..%d, want %d..%d", g.StartTS, g.EndTS, t1.UnixMilli(), t2.UnixMilli())
	}
	if !strings.Contains(g.Note, "requests 100→50") {
		t.Errorf("gap note = %q, want it to list the regressed counters (requests 100→50)", g.Note)
	}
	dayGaps, err := db.GapsForDay(day)
	if err != nil {
		t.Fatalf("GapsForDay: %v", err)
	}
	if len(dayGaps) != 1 {
		t.Errorf("GapsForDay rows = %d, want 1", len(dayGaps))
	}
}

// runConsistencyDualChannel/counter_reset_no_decrement_then_rebases:
// 回退日聚合不回减(保持 reset 前真值);基线 rebaseline 到当前 totals,
// 下一个正常样本只对新基线算 delta;有 gap 的日不标 complete。
func runConsistencyDualChannelCounterResetNoDecrementThenRebases(t *testing.T) {
	db := openTestDB(t)
	day := "2026-12-20"
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	t2 := time.Date(2026, 12, 20, 11, 0, 0, 0, time.Local)
	t3 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.Local)

	for _, s := range []ChannelASample{
		{InstanceID: "inst-res2", At: t0.UnixMilli(), Totals: ChannelATotals{}},
		{InstanceID: "inst-res2", At: t1.UnixMilli(), Totals: ChannelATotals{Requests: 100, Prompt: 1000, Cached: 300, Written: 200}},
	} {
		if _, err := db.ApplyChannelADelta(s); err != nil {
			t.Fatalf("setup: %v", err)
		}
	}
	// 回退:聚合必须原样保留(不回减)。
	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-res2", At: t2.UnixMilli(),
		Totals: ChannelATotals{Requests: 50, Prompt: 500, Cached: 100, Written: 50},
	}); err != nil {
		t.Fatalf("reset sample: %v", err)
	}
	row := consMustDaily(t, db, day)
	if row.Requests != 100 || row.InputTokens != 1000 || row.CachedTokens != 300 || row.OutputTokens != 200 || row.TotalTokens != 1200 {
		t.Errorf("daily after reset = req%d in%d cached%d out%d total%d, want 100/1000/300/200/1200 (no decrement)",
			row.Requests, row.InputTokens, row.CachedTokens, row.OutputTokens, row.TotalTokens)
	}
	// 新基线之上的正常样本:delta = {10,200,50,30},日聚合 = 旧值 + delta。
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-res2", At: t3.UnixMilli(),
		Totals: ChannelATotals{Requests: 60, Prompt: 700, Cached: 150, Written: 80},
	})
	if err != nil {
		t.Fatalf("apply t3: %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q, want applied", res.Outcome)
	}
	wantDelta := ChannelATotals{Requests: 10, Prompt: 200, Cached: 50, Written: 30}
	if res.Delta != wantDelta {
		t.Errorf("res.Delta = %+v, want %+v (delta vs re-based baseline)", res.Delta, wantDelta)
	}
	row = consMustDaily(t, db, day)
	if row.Requests != 110 || row.InputTokens != 1200 || row.CachedTokens != 350 || row.OutputTokens != 230 || row.TotalTokens != 1430 {
		t.Errorf("daily after t3 = req%d in%d cached%d out%d total%d, want 110/1200/350/230/1430",
			row.Requests, row.InputTokens, row.CachedTokens, row.OutputTokens, row.TotalTokens)
	}
	// 该日有 counter_reset gap → 不标 complete。
	if row.Completeness == "complete" {
		t.Errorf("day with counter_reset gap marked complete (gap_count=%d)", row.GapCount)
	}
	if row.GapCount < 1 {
		t.Errorf("gap_count = %d, want >= 1", row.GapCount)
	}
}

// ============================================================================
// 约束⑦:重复快照幂等(ring-diff 按 request id 去重)
// ============================================================================

// runConsistencyDualChannel/duplicate_channel_a_snapshot_idempotent:
// 通道 A:同一快照应用两次 → 第二次 no_change,聚合与基线不重复推进。
func runConsistencyDualChannelDuplicateChannelASnapshot(t *testing.T) {
	db := openTestDB(t)
	day := "2026-12-20"
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	sample := ChannelASample{
		InstanceID: "inst-dupA", At: t1.UnixMilli(),
		Totals: ChannelATotals{Requests: 7, Prompt: 700, Cached: 210, Written: 140},
	}
	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-dupA", At: t0.UnixMilli(), Totals: ChannelATotals{},
	}); err != nil {
		t.Fatalf("first observation: %v", err)
	}
	if res, err := db.ApplyChannelADelta(sample); err != nil || res.Outcome != OutcomeApplied {
		t.Fatalf("first apply = %v/%v, want applied", res.Outcome, err)
	}
	res, err := db.ApplyChannelADelta(sample) // 同一快照再来一次
	if err != nil {
		t.Fatalf("duplicate apply: %v", err)
	}
	if res.Outcome != OutcomeNoChange {
		t.Errorf("duplicate outcome = %q, want no_change", res.Outcome)
	}
	row := consMustDaily(t, db, day)
	if row.Requests != 7 || row.InputTokens != 700 || row.CachedTokens != 210 || row.OutputTokens != 140 {
		t.Errorf("daily after duplicate = req%d in%d cached%d out%d, want 7/700/210/140",
			row.Requests, row.InputTokens, row.CachedTokens, row.OutputTokens)
	}
	cp, err := db.GetCheckpoint("inst-dupA")
	if err != nil {
		t.Fatalf("GetCheckpoint: %v", err)
	}
	if cp.TotalsRequestsAtCheckpoint != 7 || cp.TotalsCachedAtCheckpoint != 210 {
		t.Errorf("checkpoint = req%d cached%d, want 7/210 (baseline not re-advanced)", cp.TotalsRequestsAtCheckpoint, cp.TotalsCachedAtCheckpoint)
	}
}

// runConsistencyDualChannel/duplicate_channel_b_commit_idempotent:
// 通道 B:同一批行(同 id)提交两次 → request_log 按 id 去重,日聚合不翻倍;
// 新 id 才增加计数;空行+刷新日 → 正常重算不报错。
func runConsistencyDualChannelDuplicateChannelBCommit(t *testing.T) {
	db := openTestDB(t)
	day := "2026-12-20"
	start := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	rows := consBatchRows(start)

	if err := db.CommitRequests(rows, []string{day}); err != nil {
		t.Fatalf("first commit: %v", err)
	}
	if err := db.CommitRequests(rows, []string{day}); err != nil { // 重复快照(ring 重放同一批)
		t.Fatalf("duplicate commit: %v", err)
	}
	n, err := db.CountRequestsByInstance("inst-batch")
	if err != nil {
		t.Fatalf("CountRequestsByInstance: %v", err)
	}
	if n != consBatchReqs {
		t.Errorf("request_log rows = %d, want %d (dedup by request id)", n, consBatchReqs)
	}
	row := consMustDaily(t, db, day)
	if row.Requests != consBatchReqs || row.InputTokens != consBatchIn || row.OutputTokens != consBatchOut {
		t.Errorf("daily after duplicate commit = req%d in%d out%d, want 3/600/180 (not doubled)",
			row.Requests, row.InputTokens, row.OutputTokens)
	}
	// 新 id 的第 4 条 → 计数与聚合都增加(证明去重只针对同 id)。
	r4 := RequestLogRow{
		ID: "r4", EngineInstanceID: "inst-batch", Model: "m1",
		StartedAt: start.Add(40 * time.Minute).UnixMilli(), Status: "completed",
		InputTokens: 100, OutputTokens: 10, CachedTokens: 0, TotalTokens: 110, DurationMs: 1000,
	}
	if err := db.CommitRequests([]RequestLogRow{r4}, []string{day}); err != nil {
		t.Fatalf("commit r4: %v", err)
	}
	n, _ = db.CountRequestsByInstance("inst-batch")
	if n != 4 {
		t.Errorf("count after r4 = %d, want 4", n)
	}
	row = consMustDaily(t, db, day)
	if row.Requests != 4 || row.InputTokens != consBatchIn+100 {
		t.Errorf("daily after r4 = req%d in%d, want 4/%d", row.Requests, row.InputTokens, consBatchIn+100)
	}
	// 空行 + 刷新日:正常重算,无错误,聚合不变。
	if err := db.CommitRequests(nil, []string{day}); err != nil {
		t.Fatalf("empty commit with refresh: %v", err)
	}
	row = consMustDaily(t, db, day)
	if row.Requests != 4 || row.InputTokens != consBatchIn+100 {
		t.Errorf("daily after empty refresh = req%d in%d, want 4/%d", row.Requests, row.InputTokens, consBatchIn+100)
	}
}

// ============================================================================
// 元数据一致性 + 锚点保持 + 入参校验
// ============================================================================

// runConsistencyDualChannel/schema_and_meta_consistent:
// schema v3;FirstRecordedAt 空库为 0、有明细后 = 最早 started_at;
// RecentGaps 新→旧排序;GapsForDay 与 RecentGaps 同账本。
func runConsistencyDualChannelSchemaAndMeta(t *testing.T) {
	db := openTestDB(t)
	if v, err := db.SchemaVersion(); err != nil || v != 3 {
		t.Fatalf("SchemaVersion = %d (err %v), want 3", v, err)
	}
	fra, err := db.FirstRecordedAt()
	if err != nil {
		t.Fatalf("FirstRecordedAt: %v", err)
	}
	if fra != 0 {
		t.Errorf("FirstRecordedAt on empty db = %d, want 0", fra)
	}
	day := "2026-12-20"
	start := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	if err := db.CommitRequests(consBatchRows(start), []string{day}); err != nil {
		t.Fatalf("CommitRequests: %v", err)
	}
	fra, err = db.FirstRecordedAt()
	if err != nil {
		t.Fatalf("FirstRecordedAt: %v", err)
	}
	if fra != start.Add(10*time.Minute).UnixMilli() {
		t.Errorf("FirstRecordedAt = %d, want earliest started_at %d", fra, start.Add(10*time.Minute).UnixMilli())
	}
	now1 := time.Date(2026, 12, 20, 11, 0, 0, 0, time.Local)
	now2 := now1.Add(time.Second)
	if _, err := db.RecordGap("timer_miss", "inst-meta", day, now1.UnixMilli(), now2.UnixMilli(), 10, "g1", now1); err != nil {
		t.Fatalf("RecordGap g1: %v", err)
	}
	if _, err := db.RecordGap("ring_overflow", "inst-meta", day, now1.UnixMilli(), now2.UnixMilli(), 20, "g2", now2); err != nil {
		t.Fatalf("RecordGap g2: %v", err)
	}
	gaps, err := db.RecentGaps(50)
	if err != nil {
		t.Fatalf("RecentGaps: %v", err)
	}
	if len(gaps) != 2 {
		t.Fatalf("RecentGaps len = %d, want 2", len(gaps))
	}
	if gaps[0].RecordedAt < gaps[1].RecordedAt {
		t.Errorf("RecentGaps not newest-first: %d then %d", gaps[0].RecordedAt, gaps[1].RecordedAt)
	}
	if gaps[0].Kind != "ring_overflow" || gaps[1].Kind != "timer_miss" {
		t.Errorf("gap kinds = %q/%q, want ring_overflow/timer_miss (newest first)", gaps[0].Kind, gaps[1].Kind)
	}
	dayGaps, err := db.GapsForDay(day)
	if err != nil {
		t.Fatalf("GapsForDay: %v", err)
	}
	if len(dayGaps) != 2 {
		t.Errorf("GapsForDay len = %d, want 2 (same ledger as RecentGaps)", len(dayGaps))
	}
}

// runConsistencyDualChannel/checkpoint_anchor_bidirectional:
// 双向锚点保持(writeCheckpointLocked 全行替换 bug 的两面):
// (a) 通道 A 推进基线时保留通道 B 的 LastRequestIDSeq;
// (b) 通道 B Get→改 seq→Set 全行替换时保留通道 A 的 v3 基线列。
func runConsistencyDualChannelCheckpointAnchorBidirectional(t *testing.T) {
	db := openTestDB(t)
	day := "2026-12-20"
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)

	// 模拟通道 B 已推进的锚点 + 通道 A 基线共存于一行。
	if err := db.SetCheckpoint(Checkpoint{
		InstanceID: "inst-anchor", LastRequestIDSeq: 7,
		TotalsRequestsAtCheckpoint: 100, TotalsPromptAtCheckpoint: 1000,
		TotalsCachedAtCheckpoint: 300, TotalsWrittenAtCheckpoint: 200,
		TotalsPromptMSAtCheckpoint: 50, TotalsDecodeMSAtCheckpoint: 60,
		Generation: 1, UpdatedAt: t0.UnixMilli(),
	}); err != nil {
		t.Fatalf("SetCheckpoint: %v", err)
	}
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-anchor", At: t1.UnixMilli(),
		Totals: ChannelATotals{Requests: 150, Prompt: 2000, Cached: 800, Written: 400, PromptMS: 150, DecodeMS: 260},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q, want applied", res.Outcome)
	}
	cp, err := db.GetCheckpoint("inst-anchor")
	if err != nil {
		t.Fatalf("GetCheckpoint: %v", err)
	}
	// (a) 通道 A 推进不得丢掉通道 B 的 seq 锚点。
	if cp.LastRequestIDSeq != 7 {
		t.Errorf("LastRequestIDSeq after channel-A advance = %d, want 7 (preserved)", cp.LastRequestIDSeq)
	}
	if cp.TotalsRequestsAtCheckpoint != 150 || cp.TotalsCachedAtCheckpoint != 800 || cp.UpdatedAt != t1.UnixMilli() {
		t.Errorf("baseline after advance = req%d cached%d at%d, want 150/800/%d",
			cp.TotalsRequestsAtCheckpoint, cp.TotalsCachedAtCheckpoint, cp.UpdatedAt, t1.UnixMilli())
	}
	row := consMustDaily(t, db, day)
	if row.Requests != 50 || row.InputTokens != 1000 || row.CachedTokens != 500 || row.OutputTokens != 200 {
		t.Errorf("daily = req%d in%d cached%d out%d, want 50/1000/500/200",
			row.Requests, row.InputTokens, row.CachedTokens, row.OutputTokens)
	}
	// (b) 通道 B 式全行替换:Get → 只改 seq → Set,v3 基线列必须原样保留。
	cp.LastRequestIDSeq = 9
	if err := db.SetCheckpoint(cp); err != nil {
		t.Fatalf("SetCheckpoint after seq bump: %v", err)
	}
	cp2, err := db.GetCheckpoint("inst-anchor")
	if err != nil {
		t.Fatalf("GetCheckpoint after seq bump: %v", err)
	}
	if cp2.LastRequestIDSeq != 9 {
		t.Errorf("LastRequestIDSeq = %d, want 9", cp2.LastRequestIDSeq)
	}
	if cp2.TotalsCachedAtCheckpoint != 800 || cp2.TotalsRequestsAtCheckpoint != 150 ||
		cp2.TotalsPromptMSAtCheckpoint != 150 || cp2.TotalsDecodeMSAtCheckpoint != 260 {
		t.Errorf("v3 baseline lost on full-row replace: req%d cached%d pms%d dms%d, want 150/800/150/260",
			cp2.TotalsRequestsAtCheckpoint, cp2.TotalsCachedAtCheckpoint, cp2.TotalsPromptMSAtCheckpoint, cp2.TotalsDecodeMSAtCheckpoint)
	}
}

// runConsistencyDualChannel/validation_rejects_bad_samples:
// 入参校验:空 InstanceID / At<=0 / 非法 Attribution 一律报错,不写库。
func runConsistencyDualChannelValidationRejectsBadSamples(t *testing.T) {
	db := openTestDB(t)
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local).UnixMilli()
	cases := []struct {
		name string
		s    ChannelASample
	}{
		{"empty instance id", ChannelASample{InstanceID: "", At: at, Totals: ChannelATotals{Requests: 1}}},
		{"zero At", ChannelASample{InstanceID: "i", At: 0, Totals: ChannelATotals{Requests: 1}}},
		{"negative At", ChannelASample{InstanceID: "i", At: -5, Totals: ChannelATotals{Requests: 1}}},
		{"bad attribution date", ChannelASample{InstanceID: "i", At: at,
			Attribution: []ChannelAAttribution{{Day: "2026-13-99", Hour: 1, Totals: ChannelATotals{Requests: 1}}}}},
		{"attribution hour 24", ChannelASample{InstanceID: "i", At: at,
			Attribution: []ChannelAAttribution{{Day: "2026-12-20", Hour: 24, Totals: ChannelATotals{Requests: 1}}}}},
		{"attribution negative count", ChannelASample{InstanceID: "i", At: at,
			Attribution: []ChannelAAttribution{{Day: "2026-12-20", Hour: 1, Totals: ChannelATotals{Requests: -1}}}}},
	}
	for _, c := range cases {
		res, err := db.ApplyChannelADelta(c.s)
		if err == nil {
			t.Errorf("%s: err = nil, want rejection (outcome %q)", c.name, res.Outcome)
		}
	}
	// 校验失败不得留下任何检查点行。
	if _, err := db.GetCheckpoint("i"); err == nil {
		t.Errorf("rejected samples must not create checkpoint rows, but GetCheckpoint(i) succeeded")
	}
}

// runConsistencyDualChannel 顶层入口:把 19 个子场景编进一个可 -run 的测试。
// 子测试各自持有 t.TempDir() 临时库(或独立 path),互不污染。
func TestConsistencyDualChannel(t *testing.T) {
	t.Run("cached_gt_input_raw_preserved", runCachedGTInputRawPreserved)
	t.Run("pre35_null_baseline_holds_unknown_mass", runPre35NullBaselineHoldsUnknownMass)
	t.Run("gap_day_marked_partial_not_complete", runConsistencyDualChannelGapDayNotComplete)
	t.Run("cross_day_unattributed_estimated_time", runConsistencyDualChannelCrossDayUnattributed)
	t.Run("cross_day_exact_attribution_splits_days", runConsistencyDualChannelCrossDayExactAttribution)
	t.Run("empty_hours_never_complete", runConsistencyDualChannelEmptyHoursNeverComplete)
	t.Run("channel_a_status_values_real", runConsistencyDualChannelChannelAStatusValuesReal)
	t.Run("channel_b_status_values_real", runConsistencyDualChannelChannelBStatusValuesReal)
	t.Run("a_vs_b_daily_totals_consistent", runConsistencyDualChannelAVsBDaily)
	t.Run("a_vs_b_hourly_totals_consistent", runConsistencyDualChannelAVsBHourly)
	t.Run("restart_recovers_checkpoint_baseline", runConsistencyDualChannelRestartRecoversBaseline)
	t.Run("replay_same_snapshot_ten_times", runConsistencyDualChannelReplayTenTimes)
	t.Run("counter_reset_records_gap", runConsistencyDualChannelCounterResetRecordsGap)
	t.Run("counter_reset_no_decrement_then_rebases", runConsistencyDualChannelCounterResetNoDecrementThenRebases)
	t.Run("duplicate_channel_a_snapshot_idempotent", runConsistencyDualChannelDuplicateChannelASnapshot)
	t.Run("duplicate_channel_b_commit_idempotent", runConsistencyDualChannelDuplicateChannelBCommit)
	t.Run("schema_and_meta_consistent", runConsistencyDualChannelSchemaAndMeta)
	t.Run("checkpoint_anchor_bidirectional", runConsistencyDualChannelCheckpointAnchorBidirectional)
	t.Run("validation_rejects_bad_samples", runConsistencyDualChannelValidationRejectsBadSamples)
}
