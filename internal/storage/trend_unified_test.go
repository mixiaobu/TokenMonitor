// trend_unified_test.go — v1.0.5 契约 §7.3 延伸：TrendBucketsUnified
// （usage/trend 权威口径）测试。修复新装回填矛盾：趋势与 summary/daily
// 同屏必须一致；首观测之前的回填小时不得显示为真实柱；权威日内的空桶 =
// 通道A确认的真实 0（不叠加 request_log，防小时边界双计）。
//
// 全部使用 t.TempDir() 临时库，不触碰用户 %APPDATA%\TokenMonitor。
package storage

import (
	"testing"
	"time"

	"tokenmonitor/internal/model"
)

// tuAt 返回 2026-12-20 起 dayOffset 天的 hour:min 本地时刻。
func tuAt(dayOffset, hour, min int) time.Time {
	return time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local).
		AddDate(0, 0, dayOffset).
		Add(time.Duration(hour)*time.Hour + time.Duration(min)*time.Minute)
}

// tuHourStart 返回 2026-12-20 第 hour 小时的桶起点 unix ms。
func tuHourStart(hour int) int64 { return tuAt(0, hour, 0).UnixMilli() }

// tuRegister 注册引擎实例（监控覆盖边界 = first_seen_at，≈ 通道A首观测时刻）。
func tuRegister(t *testing.T, db *DB, firstSeen time.Time) {
	t.Helper()
	info := model.EngineInstanceInfo{
		InstanceID: "inst-tu", EngineSince: firstSeen.Unix(), Commit: "c",
		Started: firstSeen.Unix(), FirstSeenAt: firstSeen.UnixMilli(),
		LastSeenAt: firstSeen.UnixMilli(), TotalsRequestsAtFirstSeen: 0,
	}
	if err := db.UpsertEngineInstance(info, firstSeen); err != nil {
		t.Fatalf("UpsertEngineInstance: %v", err)
	}
}

// tuApply 是一个通道A采样。
func tuApply(t *testing.T, db *DB, at time.Time, totals ChannelATotals) ChannelADeltaResult {
	t.Helper()
	res, err := db.ApplyChannelADelta(ChannelASample{InstanceID: "inst-tu", At: at.UnixMilli(), Totals: totals})
	if err != nil {
		t.Fatalf("ApplyChannelADelta(%v): %v", at, err)
	}
	return res
}

// tuFind 在趋势点中查找指定桶起点；存在返回指针。
func tuFind(pts []model.TrendPoint, ts int64) *model.TrendPoint {
	for i := range pts {
		if pts[i].TS == ts {
			return &pts[i]
		}
	}
	return nil
}

// TestTrendUnifiedFreshInstallBackfill 钉住缺陷主场景（新装 + ring 回填）：
//   - 首观测（12:30）之前的纯回填小时（11:00）不得出现在趋势中；
//   - 有通道A存储行的小时 = 通道A质量（回填明细不叠加）；
//   - 趋势总量 == daily_usage 行 == summary 口径（同屏一致）。
func TestTrendUnifiedFreshInstallBackfill(t *testing.T) {
	db := openTestDB(t)
	first := tuAt(0, 12, 30)
	tuRegister(t, db, first)

	// 通道A：首观测（12:30 基线）+ 两轮增量（12:35 → 12:00 桶；13:10 → 13:00 桶）。
	tuApply(t, db, first, ChannelATotals{Requests: 10, Prompt: 1000, Cached: 400, Written: 200})
	tuApply(t, db, tuAt(0, 12, 35), ChannelATotals{Requests: 15, Prompt: 1800, Cached: 700, Written: 400})
	tuApply(t, db, tuAt(0, 13, 10), ChannelATotals{Requests: 20, Prompt: 2600, Cached: 1000, Written: 600})

	// 通道B：回填环（11:05/11:40/12:05/12:25 —— 首观测前后混合）+ 13:05 行。
	rows := []RequestLogRow{
		{ID: "b1", EngineInstanceID: "inst-tu", Model: "m", StartedAt: tuAt(0, 11, 5).UnixMilli(),
			Status: "completed", InputTokens: 500, OutputTokens: 200, CachedTokens: 100, TotalTokens: 700, DurationMs: 1000},
		{ID: "b2", EngineInstanceID: "inst-tu", Model: "m", StartedAt: tuAt(0, 11, 40).UnixMilli(),
			Status: "completed", InputTokens: 500, OutputTokens: 200, CachedTokens: 100, TotalTokens: 700, DurationMs: 1000},
		{ID: "b3", EngineInstanceID: "inst-tu", Model: "m", StartedAt: tuAt(0, 12, 5).UnixMilli(),
			Status: "completed", InputTokens: 500, OutputTokens: 200, CachedTokens: 100, TotalTokens: 700, DurationMs: 1000},
		{ID: "b4", EngineInstanceID: "inst-tu", Model: "m", StartedAt: tuAt(0, 12, 25).UnixMilli(),
			Status: "completed", InputTokens: 500, OutputTokens: 200, CachedTokens: 100, TotalTokens: 700, DurationMs: 1000},
		{ID: "b5", EngineInstanceID: "inst-tu", Model: "m", StartedAt: tuAt(0, 13, 5).UnixMilli(),
			Status: "completed", InputTokens: 500, OutputTokens: 200, CachedTokens: 100, TotalTokens: 700, DurationMs: 1000},
	}
	if _, err := db.UpsertRequestLog(rows); err != nil {
		t.Fatalf("UpsertRequestLog: %v", err)
	}

	from, to, err := dayRangeMS("2026-12-20")
	if err != nil {
		t.Fatalf("dayRangeMS: %v", err)
	}
	pts, err := db.TrendBucketsUnified(from, to, "hour")
	if err != nil {
		t.Fatalf("TrendBucketsUnified: %v", err)
	}

	// ① 纯回填小时（11:00，首观测前且无存储行）不得出现。
	if p := tuFind(pts, tuHourStart(11)); p != nil {
		t.Errorf("11:00 回填小时出现在趋势中: %+v（首观测前不得作真实柱）", p)
	}
	// ② 12:00 桶 = 通道A质量（Δreq5/in800/out200），回填的 12:05/12:25 不叠加。
	p12 := tuFind(pts, tuHourStart(12))
	if p12 == nil {
		t.Fatal("12:00 桶缺失（有通道A存储行）")
	}
	if p12.Requests != 5 || p12.InputTokens != 800 || p12.OutputTokens != 200 || p12.CachedTokens != 300 {
		t.Errorf("12:00 桶 = %+v, want A 质量 (req5 in800 out200 cached300)——回填明细不得叠加", *p12)
	}
	// ③ 13:00 桶 = 通道A质量（Δreq5/in800/out200/cached300），13:05 回填行不叠加。
	p13 := tuFind(pts, tuHourStart(13))
	if p13 == nil || p13.Requests != 5 || p13.InputTokens != 800 || p13.OutputTokens != 200 {
		t.Errorf("13:00 桶 = %+v, want A 质量 (req5 in800 out200)", p13)
	}
	// ④ 趋势总量 == daily_usage 行（== summary 口径）——同屏一致的核心断言。
	daily, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	var sumTotal, sumReq int64
	for _, p := range pts {
		sumTotal += p.TotalTokens
		sumReq += p.Requests
	}
	if sumTotal != daily.TotalTokens || sumReq != daily.Requests {
		t.Errorf("趋势总量 (total %d, req %d) != daily (%d, %d)——同屏矛盾",
			sumTotal, sumReq, daily.TotalTokens, daily.Requests)
	}
	// ⑤ 稠密契约的精确边界：覆盖边界（12:30）起的小时全在（权威日空桶 = 0；
	// 12:00 桶有存储行走规则①）；边界前的小时（00:00–11:00，含回填小时与
	// 无数据小时）一律省略——未观测不得伪装成真实 0 或真实柱。
	for h := range 24 {
		ts := tuHourStart(h)
		p := tuFind(pts, ts)
		if h >= 12 {
			if p == nil {
				t.Errorf("小时桶 %02d:00 缺失（覆盖范围内稠密契约）", h)
			} else if h >= 14 && (p.Requests != 0 || p.TotalTokens != 0) {
				t.Errorf("小时桶 %02d:00 = %+v, want 权威日空桶 0", h, *p)
			}
		} else if p != nil {
			t.Errorf("小时桶 %02d:00 = %+v, want 省略（首观测前未观测）", h, *p)
		}
	}
}

// TestTrendUnifiedAuthoritativeDayNoDoubleCount 钉住小时边界偏斜的双计防护：
// 请求 12:59 完成（B 行归 12:00 桶）、通道A增量 13:01 采样（归 13:00 桶，
// 累计总量已含该请求质量）——权威日内 12:00 桶必须是通道A确认的 0，
// 不得再叠加 B 行（否则同一请求被计两次，趋势总量 > summary）。
func TestTrendUnifiedAuthoritativeDayNoDoubleCount(t *testing.T) {
	db := openTestDB(t)
	first := tuAt(0, 12, 0)
	tuRegister(t, db, first)

	// 通道A：首观测 12:00，增量 13:01（delta 归 13:00 桶）。
	tuApply(t, db, first, ChannelATotals{Requests: 10, Prompt: 1000, Cached: 400, Written: 200})
	tuApply(t, db, tuAt(0, 13, 1), ChannelATotals{Requests: 12, Prompt: 1400, Cached: 500, Written: 300})
	// 通道B：12:59 完成的请求（started_at 在 12:00 桶）——其质量已在 A 的
	// 13:01 累计 delta 内（引擎计数器 12:00→13:01 间前进）。
	rows := []RequestLogRow{{
		ID: "skew1", EngineInstanceID: "inst-tu", Model: "m", StartedAt: tuAt(0, 12, 59).UnixMilli(),
		Status: "completed", InputTokens: 400, OutputTokens: 100, CachedTokens: 100, TotalTokens: 500, DurationMs: 1000,
	}}
	if _, err := db.UpsertRequestLog(rows); err != nil {
		t.Fatalf("UpsertRequestLog: %v", err)
	}

	from, to, _ := dayRangeMS("2026-12-20")
	pts, err := db.TrendBucketsUnified(from, to, "hour")
	if err != nil {
		t.Fatalf("TrendBucketsUnified: %v", err)
	}
	// 12:00 桶：权威日（daily 行存在）+ 无存储行 → 通道A确认的 0（B 行不叠加）。
	p12 := tuFind(pts, tuHourStart(12))
	if p12 == nil {
		t.Fatal("12:00 桶缺失")
	}
	if p12.Requests != 0 || p12.TotalTokens != 0 {
		t.Errorf("12:00 桶 = %+v, want 全 0（权威日空桶；B 的 12:59 行质量已在 A 的 13:00 delta 内）", *p12)
	}
	// 13:00 桶 = A 的 delta（req2/in400/out100）。
	p13 := tuFind(pts, tuHourStart(13))
	if p13 == nil || p13.Requests != 2 || p13.InputTokens != 400 || p13.OutputTokens != 100 {
		t.Errorf("13:00 桶 = %+v, want A delta (req2 in400 out100)", p13)
	}
	// 总量 == daily（无双计）。
	daily, _ := db.DailyRow("2026-12-20")
	var sum int64
	for _, p := range pts {
		sum += p.TotalTokens
	}
	if sum != daily.TotalTokens {
		t.Errorf("趋势总量 %d != daily %d（小时边界双计？）", sum, daily.TotalTokens)
	}
}

// TestTrendUnifiedNonCoveredDayFallback 钉住通道A未覆盖日的 request_log 兜底
// （与 summary 的 B 兜底同构）：注册了实例（覆盖边界存在）但通道A从未写入
// 该日（无 daily 行）→ 该日桶 = request_log 聚合（稠密，== TrendBuckets）。
func TestTrendUnifiedNonCoveredDayFallback(t *testing.T) {
	db := openTestDB(t)
	tuRegister(t, db, tuAt(0, 0, 0)) // 覆盖边界 = 首日零点；通道A无任何写入

	// 通道B：第 1 天的行（无 daily_usage 行 → 非权威日 → B 兜底）。
	rows := []RequestLogRow{{
		ID: "fb1", EngineInstanceID: "inst-tu", Model: "m", StartedAt: tuAt(1, 9, 0).UnixMilli(),
		Status: "completed", InputTokens: 300, OutputTokens: 120, CachedTokens: 60, TotalTokens: 420, DurationMs: 1000,
	}}
	if _, err := db.UpsertRequestLog(rows); err != nil {
		t.Fatalf("UpsertRequestLog: %v", err)
	}

	from, to, _ := dayRangeMS("2026-12-21")
	unified, err := db.TrendBucketsUnified(from, to, "hour")
	if err != nil {
		t.Fatalf("TrendBucketsUnified: %v", err)
	}
	plain, err := db.TrendBuckets(from, to, "hour")
	if err != nil {
		t.Fatalf("TrendBuckets: %v", err)
	}
	if len(unified) != len(plain) {
		t.Fatalf("桶数 = %d, want %d（非权威日应稠密兜底）", len(unified), len(plain))
	}
	for i := range unified {
		if unified[i] != plain[i] {
			t.Errorf("桶 %d = %+v, want 与 TrendBuckets 一致 %+v", i, unified[i], plain[i])
		}
	}
	// 9:00 桶携带 B 行质量。
	p9 := tuFind(unified, tuAt(1, 9, 0).UnixMilli())
	if p9 == nil || p9.Requests != 1 || p9.TotalTokens != 420 {
		t.Errorf("9:00 桶 = %+v, want B 行质量 (req1 total420)", p9)
	}
}

// TestTrendUnifiedNoRegistryDense 钉住 demo/无引擎场景：无 engine_instances
// 注册 → 覆盖边界 0 = 全范围覆盖 → 行为与旧 TrendBuckets 完全一致（稠密）。
func TestTrendUnifiedNoRegistryDense(t *testing.T) {
	db := openTestDB(t)
	// 无注册、无通道A写入；仅通道B行。
	rows := []RequestLogRow{{
		ID: "nr1", EngineInstanceID: "inst-x", Model: "m", StartedAt: tuAt(0, 8, 0).UnixMilli(),
		Status: "completed", InputTokens: 100, OutputTokens: 40, CachedTokens: 10, TotalTokens: 140, DurationMs: 500,
	}}
	if _, err := db.UpsertRequestLog(rows); err != nil {
		t.Fatalf("UpsertRequestLog: %v", err)
	}
	from, to, _ := dayRangeMS("2026-12-20")
	unified, err := db.TrendBucketsUnified(from, to, "hour")
	if err != nil {
		t.Fatalf("TrendBucketsUnified: %v", err)
	}
	plain, err := db.TrendBuckets(from, to, "hour")
	if err != nil {
		t.Fatalf("TrendBuckets: %v", err)
	}
	if len(unified) != len(plain) {
		t.Fatalf("桶数 = %d, want %d（无注册 = 全范围覆盖，稠密不变）", len(unified), len(plain))
	}
	for i := range unified {
		if unified[i] != plain[i] {
			t.Errorf("桶 %d = %+v, want 与 TrendBuckets 一致 %+v", i, unified[i], plain[i])
		}
	}
	if len(unified) != 24 {
		t.Errorf("桶数 = %d, want 24", len(unified))
	}
}

// TestTrendUnifiedDayGranularity 钉住日粒度：daily_usage 行 = 权威；无日行的
// 覆盖内日 = B 兜底；覆盖边界前的日（无日行）= 省略。
func TestTrendUnifiedDayGranularity(t *testing.T) {
	db := openTestDB(t)
	tuRegister(t, db, tuAt(0, 0, 0)) // 覆盖边界 = 首日零点

	// 通道A：第 2 天写 daily 行（首观测第 1 天 23:00 → 增量第 2 天 10:00）。
	tuApply(t, db, tuAt(1, 23, 0), ChannelATotals{Requests: 10, Prompt: 1000, Cached: 400, Written: 200})
	tuApply(t, db, tuAt(2, 10, 0), ChannelATotals{Requests: 13, Prompt: 1300, Cached: 500, Written: 260})

	// 通道B：第 0 天（覆盖边界前，无日行 → 省略）与第 1 天（无日行 → B 兜底）。
	rows := []RequestLogRow{
		{ID: "d0", EngineInstanceID: "inst-tu", Model: "m", StartedAt: tuAt(0, 9, 0).UnixMilli(),
			Status: "completed", InputTokens: 111, OutputTokens: 11, CachedTokens: 0, TotalTokens: 122, DurationMs: 500},
		{ID: "d1", EngineInstanceID: "inst-tu", Model: "m", StartedAt: tuAt(1, 9, 0).UnixMilli(),
			Status: "completed", InputTokens: 222, OutputTokens: 22, CachedTokens: 0, TotalTokens: 244, DurationMs: 500},
	}
	if _, err := db.UpsertRequestLog(rows); err != nil {
		t.Fatalf("UpsertRequestLog: %v", err)
	}

	from := tuAt(0, 0, 0).UnixMilli()
	to := tuAt(3, 0, 0).UnixMilli() // 排他右界 = 第 3 天零点
	pts, err := db.TrendBucketsUnified(from, to, "day")
	if err != nil {
		t.Fatalf("TrendBucketsUnified: %v", err)
	}
	// 第 0 天：覆盖边界前（first_seen = 第 0 天 00:00 → 桶起点 == 边界，>= 成立！）
	// ——注意：边界 = 00:00，第 0 天桶起点恰等于边界 → 属覆盖内 → 无日行 → B 兜底。
	p0 := tuFind(pts, tuAt(0, 0, 0).UnixMilli())
	if p0 == nil || p0.Requests != 1 || p0.TotalTokens != 122 {
		t.Errorf("第 0 天桶 = %+v, want B 兜底 (req1 total122)（桶起点==覆盖边界属覆盖内）", p0)
	}
	// 第 1 天：无日行（首观测不聚合）→ B 兜底。
	p1 := tuFind(pts, tuAt(1, 0, 0).UnixMilli())
	if p1 == nil || p1.Requests != 1 || p1.TotalTokens != 244 {
		t.Errorf("第 1 天桶 = %+v, want B 兜底 (req1 total244)", p1)
	}
	// 第 2 天：daily 行 = 通道A权威（Δreq3/in300/out60/cached100）。
	p2 := tuFind(pts, tuAt(2, 0, 0).UnixMilli())
	if p2 == nil || p2.Requests != 3 || p2.InputTokens != 300 || p2.OutputTokens != 60 || p2.CachedTokens != 100 {
		t.Errorf("第 2 天桶 = %+v, want daily 行 (req3 in300 out60 cached100)", p2)
	}
	if len(pts) != 3 {
		t.Errorf("桶数 = %d, want 3（第 0/1/2 天；第 3 天为排他右界外）", len(pts))
	}
}

// TestTrendUnifiedLazyRequestLogLoad 钉住 v1.0.6 惰性 request_log 加载（B 审计）：
// 持久行全覆盖时趋势零 request_log 读取（语句数 = 覆盖边界 1 + 权威日 1 +
// 存储行 1 = 3）；存在兜底桶时按连续段读取（删日行后：9:00 仍有 hourly 行
// 走规则①，其余 23 个覆盖内桶分 [0..8] 与 [10..23] 两个连续段 → +2 = 5）。
func TestTrendUnifiedLazyRequestLogLoad(t *testing.T) {
	db := openTestDB(t)
	day := tuAt(0, 0, 0)
	tuRegister(t, db, day)

	// 通道A：首观测 + 一轮增量 → daily 行 + 9:00 hourly 行（权威日）。
	tuApply(t, db, day, ChannelATotals{Requests: 10, Prompt: 1000, Cached: 400, Written: 200})
	tuApply(t, db, tuAt(0, 9, 5), ChannelATotals{Requests: 12, Prompt: 1400, Cached: 500, Written: 300})

	// 通道B：14:00 明细行（被读取时会体现在语句计数与桶值上）。
	rows := []RequestLogRow{{
		ID: "lz1", EngineInstanceID: "inst-tu", Model: "m", StartedAt: tuAt(0, 14, 0).UnixMilli(),
		Status: "completed", InputTokens: 300, OutputTokens: 120, CachedTokens: 60, TotalTokens: 420, DurationMs: 1000,
	}}
	if _, err := db.UpsertRequestLog(rows); err != nil {
		t.Fatalf("UpsertRequestLog: %v", err)
	}

	from, to, err := dayRangeMS("2026-12-20")
	if err != nil {
		t.Fatalf("dayRangeMS: %v", err)
	}

	// ① 健康：权威日全覆盖 → 零 request_log 读取。
	db.ResetQueryCount()
	pts, err := db.TrendBucketsUnified(from, to, "hour")
	if err != nil {
		t.Fatalf("TrendBucketsUnified: %v", err)
	}
	if n := db.QueryCount(); n != 3 {
		t.Errorf("健康趋势语句数 = %d, want 3（覆盖边界1+权威日1+存储行1；request_log 零读取）", n)
	}
	// 值仍为通道A质量：14:00 = 权威日空桶 0（B 行未被读取）。
	if p14 := tuFind(pts, tuAt(0, 14, 0).UnixMilli()); p14 == nil || p14.Requests != 0 || p14.TotalTokens != 0 {
		t.Errorf("14:00 桶 = %+v, want 权威日空桶 0（B 行未读）", p14)
	}

	// ② 兜底：删 daily 行（通道A不再覆盖该日）→ 覆盖内桶除 9:00（hourly 行
	// 仍权威）外均为规则③ → 两个连续段各一次查询（3+2=5），值为 B 质量。
	if _, err := db.db.Exec(`DELETE FROM daily_usage WHERE date = '2026-12-20'`); err != nil {
		t.Fatalf("delete daily: %v", err)
	}
	db.ResetQueryCount()
	pts2, err := db.TrendBucketsUnified(from, to, "hour")
	if err != nil {
		t.Fatalf("TrendBucketsUnified(fallback): %v", err)
	}
	if n := db.QueryCount(); n != 5 {
		t.Errorf("兜底趋势语句数 = %d, want 5（存储3 + 连续段2：[0..8] 与 [10..23]）", n)
	}
	if p14 := tuFind(pts2, tuAt(0, 14, 0).UnixMilli()); p14 == nil || p14.Requests != 1 || p14.TotalTokens != 420 {
		t.Errorf("14:00 桶（兜底）= %+v, want B 行质量 (req1 total420)", p14)
	}
	// 9:00 桶：hourly 行仍在 → 规则① 优先于兜底（通道A质量 req2）。
	if p9 := tuFind(pts2, tuAt(0, 9, 0).UnixMilli()); p9 == nil || p9.Requests != 2 || p9.InputTokens != 400 {
		t.Errorf("9:00 桶（兜底）= %+v, want 通道A质量 (req2 in400，hourly 行仍权威)", p9)
	}
}

// TestTrendUnifiedPreCoverageDayOmitted 钉住「覆盖边界前的日（无日行）省略」：
// 边界在第 1 天中午，第 0 天有 B 行但无日行 → 第 0 天桶省略（回填日不作真实柱）。
func TestTrendUnifiedPreCoverageDayOmitted(t *testing.T) {
	db := openTestDB(t)
	tuRegister(t, db, tuAt(1, 12, 0)) // 边界 = 第 1 天 12:00

	rows := []RequestLogRow{
		{ID: "pd0", EngineInstanceID: "inst-tu", Model: "m", StartedAt: tuAt(0, 9, 0).UnixMilli(),
			Status: "completed", InputTokens: 111, OutputTokens: 11, CachedTokens: 0, TotalTokens: 122, DurationMs: 500},
	}
	if _, err := db.UpsertRequestLog(rows); err != nil {
		t.Fatalf("UpsertRequestLog: %v", err)
	}
	from := tuAt(0, 0, 0).UnixMilli()
	to := tuAt(2, 0, 0).UnixMilli()
	pts, err := db.TrendBucketsUnified(from, to, "day")
	if err != nil {
		t.Fatalf("TrendBucketsUnified: %v", err)
	}
	if p := tuFind(pts, tuAt(0, 0, 0).UnixMilli()); p != nil {
		t.Errorf("第 0 天（覆盖边界前、无日行）出现在趋势中: %+v", p)
	}
	// 第 1 天：桶起点 00:00 < 边界 12:00 且无日行 → 省略。
	if p := tuFind(pts, tuAt(1, 0, 0).UnixMilli()); p != nil {
		t.Errorf("第 1 天（桶起点早于边界、无日行）出现在趋势中: %+v", p)
	}
}
