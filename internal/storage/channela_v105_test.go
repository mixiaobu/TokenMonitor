// channela_v105_test.go — v1.0.5 契约 §7 存储层测试（Agent A）：
//
//	§7.1 ApplyChannelADelta 乱序判定表（契约必测序列原样 + 旧时间较大累计
//	     裁定 + 同时间不同累计/重复采样/不同实例/不同代次/时钟回拨/引擎真实
//	     重启/采集器重建/清理期间旧请求返回）；
//	§7.2 字段级异常（单字段重置其余增量不丢 / nil 字段未知语义 /
//	     cached>prompt 口径标记 / 计时重置不影响 Token / 2^53 精度注释）。
//
// 全部使用 t.TempDir() 临时库，不触碰用户 %APPDATA%\TokenMonitor。
package storage

import (
	"strings"
	"testing"
	"time"

	"tokenmonitor/internal/model"
)

// v105Day 是测试用的固定本地日（与 phase35_test 同一构造方式）。
func v105Day() time.Time { return time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local) }

// v105At 返回固定日内 h:m 的 unix ms 采样时刻。
func v105At(h, m int) int64 {
	return v105Day().Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute).UnixMilli()
}

// v105Totals 构造一个以 requests 为主计数器的样本总量（prompt 同步推进，
// 保证 prompt≥cached 口径正常，除非测试另有意图）。
func v105Totals(reqs int64) ChannelATotals {
	return ChannelATotals{Requests: reqs, Prompt: reqs * 10}
}

// ---------------------------------------------------------------------------
// §7.1 契约必测序列（任务书原样）
// ---------------------------------------------------------------------------

// TestV105FourSampleSequence 钉住契约 §7.1 必测序列原样：
// 10:00/100000、10:02/120000、10:01/110000、10:03/130000
// → 合法新增合计 30000（首观测基线 100000；+20000；旧采样忽略；+10000）。
// 被忽略的旧采样：不动基线、不加累计、不记 gap、不覆盖检查点快照。
func TestV105FourSampleSequence(t *testing.T) {
	db := openTestDB(t)
	seq := []struct {
		at     int64
		totals ChannelATotals
		want   string
		delta  int64 // 期望的 requests 增量（0 = 聚合无变化）
	}{
		{v105At(10, 0), v105Totals(100000), OutcomeFirstObservation, 0},
		{v105At(10, 2), v105Totals(120000), OutcomeApplied, 20000},
		{v105At(10, 1), v105Totals(110000), OutcomeStaleIgnored, 0}, // 乱序旧采样：整体忽略
		{v105At(10, 3), v105Totals(130000), OutcomeApplied, 10000},
	}
	for i, s := range seq {
		res, err := db.ApplyChannelADelta(ChannelASample{InstanceID: "inst-1", At: s.at, Totals: s.totals})
		if err != nil {
			t.Fatalf("样本 %d: %v", i, err)
		}
		if res.Outcome != s.want {
			t.Errorf("样本 %d outcome = %q, want %q", i, res.Outcome, s.want)
		}
		// delta 是原始差值（current − baseline）：被忽略的旧采样仍如实报告
		// 未应用的差值（110000−120000 = −10000），只是聚合/基线/gap 全部不动。
		wantDelta := s.delta
		if s.want == OutcomeStaleIgnored {
			wantDelta = 110000 - 120000
		}
		if res.Delta.Requests != wantDelta {
			t.Errorf("样本 %d delta.Requests = %d, want %d", i, res.Delta.Requests, wantDelta)
		}
	}
	// 合法新增合计 30000：首观测不聚合，+20000，旧采样 0，+10000。
	row, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	if row.Requests != 30000 {
		t.Errorf("daily requests = %d, want 30000（20000+10000；旧采样不得贡献）", row.Requests)
	}
	// 整体忽略的旧采样不记任何 gap（含 counter_reset——旧值不是回退）。
	if n := gapCount(t, db, "counter_reset", "2026-12-20"); n != 0 {
		t.Errorf("counter_reset gaps = %d, want 0（乱序旧采样不触发重置）", n)
	}
	if n := scalarI64(t, db, `SELECT COUNT(*) FROM usage_gaps`); n != 0 {
		t.Errorf("usage_gaps 总数 = %d, want 0（四序列全程无缺口）", n)
	}
	// 检查点：基线推进到 130000，updated_at = 10:03（忽略的旧采样不覆盖快照）。
	cp, err := db.GetCheckpoint("inst-1")
	if err != nil {
		t.Fatalf("GetCheckpoint: %v", err)
	}
	if cp.TotalsRequestsAtCheckpoint != 130000 || cp.UpdatedAt != v105At(10, 3) {
		t.Errorf("checkpoint = (基线 %d, updated %d), want (130000, %d)",
			cp.TotalsRequestsAtCheckpoint, cp.UpdatedAt, v105At(10, 3))
	}
}

// TestV105StaleLargerTotals 钉住「旧时间较大累计」裁定（任务书指定写清并测）：
// 10:00/100000、10:02/120000、10:01/150000、10:03/130000。
//
// 裁定：10:01/150000（旧时间、累计超基线）→ 系统时钟回拨路径：正字段增量
// 应用（+30000）、基线推进到样本值 150000、updated_at 保持 10:02 不回退。
// 后续 10:03/130000 相对新基线 150000 判定为字段级重置（counter_reset，
// 不回减聚合）——而非相对旧基线 120000 的 +10000。
func TestV105StaleLargerTotals(t *testing.T) {
	db := openTestDB(t)
	apply := func(at int64, totals ChannelATotals) ChannelADeltaResult {
		t.Helper()
		res, err := db.ApplyChannelADelta(ChannelASample{InstanceID: "inst-1", At: at, Totals: totals})
		if err != nil {
			t.Fatalf("ApplyChannelADelta(%d): %v", at, err)
		}
		return res
	}

	if res := apply(v105At(10, 0), v105Totals(100000)); res.Outcome != OutcomeFirstObservation {
		t.Fatalf("首观测 outcome = %q", res.Outcome)
	}
	if res := apply(v105At(10, 2), v105Totals(120000)); res.Outcome != OutcomeApplied {
		t.Fatalf("10:02 outcome = %q", res.Outcome)
	}
	// 旧时间较大累计：时钟回拨路径——应用 +30000、基线推进、updated_at 不回退。
	res := apply(v105At(10, 1), v105Totals(150000))
	if res.Outcome != OutcomeApplied {
		t.Fatalf("10:01/150000 outcome = %q, want applied（时钟回拨：正字段照常应用）", res.Outcome)
	}
	if res.Delta.Requests != 30000 {
		t.Errorf("10:01 delta = %d, want +30000（相对基线 120000）", res.Delta.Requests)
	}
	cp, _ := db.GetCheckpoint("inst-1")
	if cp.TotalsRequestsAtCheckpoint != 150000 {
		t.Errorf("基线 = %d, want 150000（推进到样本值）", cp.TotalsRequestsAtCheckpoint)
	}
	if cp.UpdatedAt != v105At(10, 2) {
		t.Errorf("updated_at = %d, want %d（旧采样不得回退时间）", cp.UpdatedAt, v105At(10, 2))
	}
	// 后续 10:03/130000：相对新基线 150000 回退 → 字段级重置，不回减聚合。
	res = apply(v105At(10, 3), v105Totals(130000))
	if res.Outcome != OutcomeCounterReset {
		t.Fatalf("10:03 outcome = %q, want counter_reset（相对 150000 回退，而非相对 120000 的 +10000）", res.Outcome)
	}
	row, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	if row.Requests != 50000 {
		t.Errorf("daily requests = %d, want 50000（20000+30000；重置不回减）", row.Requests)
	}
	if n := gapCount(t, db, "counter_reset", "2026-12-20"); n != 1 {
		t.Errorf("counter_reset gaps = %d, want 1", n)
	}
	cp, _ = db.GetCheckpoint("inst-1")
	if cp.TotalsRequestsAtCheckpoint != 130000 || cp.UpdatedAt != v105At(10, 3) {
		t.Errorf("重置后 checkpoint = (基线 %d, updated %d), want (130000, %d)",
			cp.TotalsRequestsAtCheckpoint, cp.UpdatedAt, v105At(10, 3))
	}
}

// TestV105SameTimeAndDuplicate 钉住同时间/重复采样语义：
//   - s.At == cp.UpdatedAt 不是 stale（stale 要求严格小于）：
//     累计更大 → applied；累计更小（任一计数器）→ 合法重置 counter_reset。
//   - 同时间同累计（重复采样）→ no_change（幂等重放）。
func TestV105SameTimeAndDuplicate(t *testing.T) {
	db := openTestDB(t)
	at := v105At(10, 0)
	if _, err := db.ApplyChannelADelta(ChannelASample{InstanceID: "inst-1", At: at, Totals: v105Totals(100)}); err != nil {
		t.Fatalf("首观测: %v", err)
	}
	// 同一时刻、更大累计：正常增量（时间相等不算乱序）。
	res, err := db.ApplyChannelADelta(ChannelASample{InstanceID: "inst-1", At: at, Totals: v105Totals(150)})
	if err != nil {
		t.Fatalf("同时间更大累计: %v", err)
	}
	if res.Outcome != OutcomeApplied || res.Delta.Requests != 50 {
		t.Errorf("同时间更大累计 = (%q, Δ%d), want (applied, Δ50)", res.Outcome, res.Delta.Requests)
	}
	// 同一时刻、更小累计：合法重置（新时刻的回退是真实重置，不是乱序）。
	res, err = db.ApplyChannelADelta(ChannelASample{InstanceID: "inst-1", At: at, Totals: v105Totals(120)})
	if err != nil {
		t.Fatalf("同时间更小累计: %v", err)
	}
	if res.Outcome != OutcomeCounterReset {
		t.Errorf("同时间更小累计 outcome = %q, want counter_reset", res.Outcome)
	}
	// 重复采样（同时间同累计）：no_change，幂等。
	res, err = db.ApplyChannelADelta(ChannelASample{InstanceID: "inst-1", At: at, Totals: v105Totals(120)})
	if err != nil {
		t.Fatalf("重复采样: %v", err)
	}
	if res.Outcome != OutcomeNoChange {
		t.Errorf("重复采样 outcome = %q, want no_change", res.Outcome)
	}
	// 聚合：+50 一次（重置不回减，重复不加）。
	row, _ := db.DailyRow("2026-12-20")
	if row.Requests != 50 {
		t.Errorf("daily requests = %d, want 50", row.Requests)
	}
}

// TestV105InstanceAndGenerationIsolation 钉住实例与代次隔离：
//   - 不同 instance_id 各自 checkpoint，互不影响（含首观测）；
//   - generation 只进不退：新代次样本推进 generation；旧代次样本不拉回。
func TestV105InstanceAndGenerationIsolation(t *testing.T) {
	db := openTestDB(t)
	at := v105At(10, 0)
	// inst-1 建基线（generation 5）。
	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: at, Totals: v105Totals(100), Generation: 5,
	}); err != nil {
		t.Fatalf("inst-1 首观测: %v", err)
	}
	// inst-2  interleaved：独立首观测，不受 inst-1 影响。
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-2", At: at, Totals: v105Totals(999), Generation: 1,
	})
	if err != nil {
		t.Fatalf("inst-2 首观测: %v", err)
	}
	if res.Outcome != OutcomeFirstObservation {
		t.Errorf("inst-2 outcome = %q, want first_observation", res.Outcome)
	}
	cp2, err := db.GetCheckpoint("inst-2")
	if err != nil {
		t.Fatalf("GetCheckpoint(inst-2): %v", err)
	}
	if cp2.TotalsRequestsAtCheckpoint != 999 || cp2.Generation != 1 {
		t.Errorf("inst-2 checkpoint = (基线 %d, gen %d), want (999, 1)", cp2.TotalsRequestsAtCheckpoint, cp2.Generation)
	}
	// inst-1 旧代次样本（generation 2 < 5）：generation 不回退。
	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: v105At(10, 5), Totals: v105Totals(110), Generation: 2,
	}); err != nil {
		t.Fatalf("inst-1 旧代次样本: %v", err)
	}
	cp1, _ := db.GetCheckpoint("inst-1")
	if cp1.Generation != 5 {
		t.Errorf("inst-1 generation = %d, want 5（只进不退）", cp1.Generation)
	}
	// inst-1 新代次样本（generation 7）：推进。
	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: v105At(10, 6), Totals: v105Totals(120), Generation: 7,
	}); err != nil {
		t.Fatalf("inst-1 新代次样本: %v", err)
	}
	cp1, _ = db.GetCheckpoint("inst-1")
	if cp1.Generation != 7 {
		t.Errorf("inst-1 generation = %d, want 7", cp1.Generation)
	}
}

// TestV105ClockRollbackAndMixedStale 钉住时钟回拨与乱序混合两路径：
//
//	A. 纯时钟回拨（stale 且全字段超基线）：applied、updated_at 不回退、基线推进。
//	B. 乱序混合（部分字段超基线、部分低于基线）：正字段应用；回退字段保持
//	   基线（逐字段不回退）、不记 gap；后续新样本相对保持的基线计 delta——
//	   若基线曾被回退到样本值，这一步会多计 [基线, 样本] 区间（重复计数）。
func TestV105ClockRollbackAndMixedStale(t *testing.T) {
	db := openTestDB(t)
	apply := func(s ChannelASample) ChannelADeltaResult {
		t.Helper()
		res, err := db.ApplyChannelADelta(s)
		if err != nil {
			t.Fatalf("ApplyChannelADelta: %v", err)
		}
		return res
	}

	// ---- A. 纯时钟回拨 ----
	apply(ChannelASample{InstanceID: "inst-a", At: v105At(10, 2), Totals: v105Totals(100)})
	res := apply(ChannelASample{InstanceID: "inst-a", At: v105At(9, 50), Totals: ChannelATotals{
		Requests: 150, Prompt: 1500, Cached: 400, Written: 200, PromptMS: 900, DecodeMS: 800,
	}})
	if res.Outcome != OutcomeApplied {
		t.Fatalf("纯时钟回拨 outcome = %q, want applied", res.Outcome)
	}
	if res.Delta.Requests != 50 {
		t.Errorf("回拨 delta = %d, want +50（相对基线）", res.Delta.Requests)
	}
	cpA, _ := db.GetCheckpoint("inst-a")
	if cpA.UpdatedAt != v105At(10, 2) {
		t.Errorf("回拨后 updated_at = %d, want %d（不回退）", cpA.UpdatedAt, v105At(10, 2))
	}
	if cpA.TotalsRequestsAtCheckpoint != 150 {
		t.Errorf("回拨后基线 = %d, want 150（推进到样本值）", cpA.TotalsRequestsAtCheckpoint)
	}
	if n := scalarI64(t, db, `SELECT COUNT(*) FROM usage_gaps WHERE instance_id = 'inst-a'`); n != 0 {
		t.Errorf("回拨路径记录 %d 条 gap, want 0（无数据丢失，不记缺口）", n)
	}

	// ---- B. 乱序混合：回退字段保持基线，后续新样本不重复计数 ----
	// inst-b 落在次日（daily_usage 是跨实例聚合行，分日隔离才能单独断言）。
	day2 := v105Day().AddDate(0, 0, 1)
	at2 := func(h, m int) int64 {
		return day2.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute).UnixMilli()
	}
	apply(ChannelASample{InstanceID: "inst-b", At: at2(10, 2), Totals: ChannelATotals{
		Requests: 110, Prompt: 1600,
	}})
	// 旧采样：requests 超基线（+5），prompt 低于基线（−100）。
	res = apply(ChannelASample{InstanceID: "inst-b", At: at2(10, 1), Totals: ChannelATotals{
		Requests: 115, Prompt: 1500,
	}})
	if res.Outcome != OutcomeApplied {
		t.Fatalf("混合乱序 outcome = %q, want applied（正字段应用）", res.Outcome)
	}
	if res.Delta.Requests != 5 || res.Delta.Prompt != -100 {
		t.Errorf("混合乱序 delta = (req %d, prompt %d), want (5, -100)（原始差值）", res.Delta.Requests, res.Delta.Prompt)
	}
	cpB, _ := db.GetCheckpoint("inst-b")
	// 裁定核心：prompt 基线保持 1600（不回退到 1500），requests 基线推进到 115。
	if cpB.TotalsRequestsAtCheckpoint != 115 || cpB.TotalsPromptAtCheckpoint != 1600 {
		t.Errorf("混合乱序后基线 = (req %d, prompt %d), want (115, 1600)——回退字段逐字段保持基线",
			cpB.TotalsRequestsAtCheckpoint, cpB.TotalsPromptAtCheckpoint)
	}
	if cpB.UpdatedAt != at2(10, 2) {
		t.Errorf("混合乱序后 updated_at = %d, want %d", cpB.UpdatedAt, at2(10, 2))
	}
	// 后续新样本：prompt 相对保持的基线 1600 计 +100（若基线被回退到 1500，
	// 此处会多计 100 → 1600+200 的重复计数）。
	row := func() int64 {
		t.Helper()
		r, err := db.DailyRow("2026-12-21")
		if err != nil {
			t.Fatalf("DailyRow: %v", err)
		}
		return r.InputTokens
	}
	apply(ChannelASample{InstanceID: "inst-b", At: at2(10, 3), Totals: ChannelATotals{
		Requests: 120, Prompt: 1700,
	}})
	// prompt 聚合：+100（1600→1700，精确窗口质量，无重复计数）。
	if got := row(); got != 100 {
		t.Errorf("inst-b prompt 聚合 = %d, want 100（保持基线 → 无重复计数）", got)
	}
	if n := scalarI64(t, db, `SELECT COUNT(*) FROM usage_gaps WHERE instance_id = 'inst-b'`); n != 0 {
		t.Errorf("混合乱序记录 %d 条 gap, want 0（正字段无丢失，回退字段无重置）", n)
	}
}

// TestV105EngineRestartAndRebuild 钉住引擎真实重启与采集器重建：
//   - 引擎真实重启（新时刻、全计数器回退）→ counter_reset 字段级重基线，
//     聚合不回减；重启后带存档的部分计数器超基线 → 超基线字段照常应用。
//   - 采集器重建（同一检查点重复采样）→ no_change 幂等，不重复记账。
func TestV105EngineRestartAndRebuild(t *testing.T) {
	db := openTestDB(t)
	apply := func(inst string, at int64, totals ChannelATotals) ChannelADeltaResult {
		t.Helper()
		res, err := db.ApplyChannelADelta(ChannelASample{InstanceID: inst, At: at, Totals: totals})
		if err != nil {
			t.Fatalf("ApplyChannelADelta(%s): %v", inst, err)
		}
		return res
	}
	// 真实重启：新时刻全计数器回退。
	apply("inst-1", v105At(10, 0), v105Totals(100))
	apply("inst-1", v105At(11, 0), v105Totals(130)) // +30
	res := apply("inst-1", v105At(12, 0), v105Totals(5))
	if res.Outcome != OutcomeCounterReset {
		t.Fatalf("重启 outcome = %q, want counter_reset", res.Outcome)
	}
	row, _ := db.DailyRow("2026-12-20")
	if row.Requests != 30 {
		t.Errorf("重启后 daily = %d, want 30（不回减）", row.Requests)
	}
	// 重启后新样本正常增量。
	apply("inst-1", v105At(13, 0), v105Totals(8)) // +3
	row, _ = db.DailyRow("2026-12-20")
	if row.Requests != 33 {
		t.Errorf("重启后增量 daily = %d, want 33", row.Requests)
	}
	// 采集器重建：同一检查点、同一总量重复采样 → no_change（幂等）。
	res = apply("inst-1", v105At(13, 30), v105Totals(8))
	if res.Outcome != OutcomeNoChange {
		t.Errorf("采集器重建重放 outcome = %q, want no_change", res.Outcome)
	}
	row, _ = db.DailyRow("2026-12-20")
	if row.Requests != 33 {
		t.Errorf("重建重放后 daily = %d, want 33（幂等）", row.Requests)
	}
}

// TestV105StaleDuringCleanup 钉住「清理期间旧请求返回」：type=all 清理把
// 检查点重基到清理时刻的引擎累计（updated_at = 清理时刻）；清理在途时发出、
// 清理后才返回的旧采样（At 早于重基时刻、总量 ≤ 重基基线）→ 整体忽略，
// 绝不被误读成计数器重置（否则重基基线会被旧值拉低，后续增量重复计数）。
func TestV105StaleDuringCleanup(t *testing.T) {
	db := openTestDB(t)
	// 清理前基线：10:00 观测 100。
	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: v105At(10, 0), Totals: v105Totals(100),
	}); err != nil {
		t.Fatalf("基线: %v", err)
	}
	// 引擎继续走到 150（尚未采样），11:00 执行 type=all 清理重基。
	if err := db.UpsertCheckpoint(Checkpoint{
		InstanceID:                 "inst-1",
		TotalsRequestsAtCheckpoint: 150,
		TotalsPromptAtCheckpoint:   1500,
		TotalsCachedAtCheckpoint:   0,
		TotalsWrittenAtCheckpoint:  0,
		UpdatedAt:                  v105At(11, 0),
	}); err != nil {
		t.Fatalf("清理重基: %v", err)
	}
	// 清理在途时发出的旧采样（10:30、总量 120 ≤ 重基基线 150）现在返回。
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: v105At(10, 30), Totals: v105Totals(120),
	})
	if err != nil {
		t.Fatalf("清理期间旧请求返回: %v", err)
	}
	if res.Outcome != OutcomeStaleIgnored {
		t.Fatalf("清理期间旧采样 outcome = %q, want stale_ignored（不得误读为重置）", res.Outcome)
	}
	cp, _ := db.GetCheckpoint("inst-1")
	if cp.TotalsRequestsAtCheckpoint != 150 || cp.UpdatedAt != v105At(11, 0) {
		t.Errorf("旧采样覆盖了清理重基: (基线 %d, updated %d), want (150, %d)",
			cp.TotalsRequestsAtCheckpoint, cp.UpdatedAt, v105At(11, 0))
	}
	if n := gapCount(t, db, "counter_reset", "2026-12-20"); n != 0 {
		t.Errorf("counter_reset gaps = %d, want 0（旧采样不是重置）", n)
	}
}

// ---------------------------------------------------------------------------
// §7.2 字段级异常（存储层语义；采集器侧 nil→掩码见 basalt 包测试）
// ---------------------------------------------------------------------------

// TestV105FieldLevelResetKeepsOtherFields 钉住 §7.2 核心：单字段重置只重置
// 该字段基线，其余字段的正常增量不丢（旧 anyNegative 全量重置会丢弃它们）。
// 场景：仅 cached 回退（引擎 cached 计数器复位），其余字段正常增长。
func TestV105FieldLevelResetKeepsOtherFields(t *testing.T) {
	db := openTestDB(t)
	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: v105At(10, 0),
		Totals: ChannelATotals{Requests: 10, Prompt: 1000, Cached: 700, Written: 200},
	}); err != nil {
		t.Fatalf("首观测: %v", err)
	}
	// cached 复位到 100，其余字段增长：req +5、prompt +800、written +100。
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: v105At(11, 0),
		Totals: ChannelATotals{Requests: 15, Prompt: 1800, Cached: 100, Written: 300},
	})
	if err != nil {
		t.Fatalf("单字段重置样本: %v", err)
	}
	if res.Outcome != OutcomeCounterReset {
		t.Fatalf("outcome = %q, want counter_reset", res.Outcome)
	}
	// 其余字段的增量必须落库（旧全量重置语义会全部丢弃）。
	row, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	if row.Requests != 5 || row.InputTokens != 800 || row.OutputTokens != 100 {
		t.Errorf("daily = (req %d, in %d, out %d), want (5, 800, 100)——单字段重置不得丢失其余增量",
			row.Requests, row.InputTokens, row.OutputTokens)
	}
	// cached 增量 = 0（回退字段不应用负增量；prefill = prompt−cached 按窗口计）。
	if row.CachedTokens != 0 {
		t.Errorf("daily cached = %d, want 0（回退字段不应用负增量）", row.CachedTokens)
	}
	// gap note 列出回退字段，并注明其余字段增量已应用。
	gaps, err := db.RecentGaps(10)
	if err != nil {
		t.Fatalf("RecentGaps: %v", err)
	}
	if len(gaps) != 1 || !strings.Contains(gaps[0].Note, "cached") || !strings.Contains(gaps[0].Note, "其余字段正常增量已应用") {
		t.Errorf("gap note = %+v, want 含 cached 回退与「其余字段正常增量已应用」", gaps)
	}
	// 基线：cached 重基线到 100，其余推进到样本值。
	cp, _ := db.GetCheckpoint("inst-1")
	if cp.TotalsCachedAtCheckpoint != 100 || cp.TotalsRequestsAtCheckpoint != 15 ||
		cp.TotalsPromptAtCheckpoint != 1800 || cp.TotalsWrittenAtCheckpoint != 300 {
		t.Errorf("字段级基线 = (req %d, prompt %d, cached %d, written %d), want (15, 1800, 100, 300)",
			cp.TotalsRequestsAtCheckpoint, cp.TotalsPromptAtCheckpoint,
			cp.TotalsCachedAtCheckpoint, cp.TotalsWrittenAtCheckpoint)
	}
	// cached 重新增长后从新基线 100 计增量。
	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: v105At(12, 0),
		Totals: ChannelATotals{Requests: 16, Prompt: 1900, Cached: 150, Written: 310},
	}); err != nil {
		t.Fatalf("后续样本: %v", err)
	}
	row, _ = db.DailyRow("2026-12-20")
	if row.CachedTokens != 50 {
		t.Errorf("后续 cached 增量 = %d, want 50（相对重基线 100）", row.CachedTokens)
	}
}

// TestV105TimingResetKeepsTokens 钉住 §7.2：prompt_ms/decode_ms 重置不影响
// Token 累计——计时字段回退只重基线计时字段，Token 增量照常落库。
func TestV105TimingResetKeepsTokens(t *testing.T) {
	db := openTestDB(t)
	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: v105At(10, 0),
		Totals: ChannelATotals{Requests: 10, Prompt: 1000, Cached: 400, Written: 200, PromptMS: 5000, DecodeMS: 3000},
	}); err != nil {
		t.Fatalf("首观测: %v", err)
	}
	// decode_ms 复位到 500（计时重置），Token 正常增长。
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: v105At(11, 0),
		Totals: ChannelATotals{Requests: 12, Prompt: 1300, Cached: 500, Written: 260, PromptMS: 5200, DecodeMS: 500},
	})
	if err != nil {
		t.Fatalf("计时重置样本: %v", err)
	}
	if res.Outcome != OutcomeCounterReset {
		t.Fatalf("outcome = %q, want counter_reset（decode_ms 回退）", res.Outcome)
	}
	row, _ := db.DailyRow("2026-12-20")
	// Token 累计不受计时重置影响：req +2、prompt +300、written +60、cached +100。
	if row.Requests != 2 || row.InputTokens != 300 || row.OutputTokens != 60 || row.CachedTokens != 100 {
		t.Errorf("计时重置后 daily = (req %d, in %d, out %d, cached %d), want (2, 300, 60, 100)",
			row.Requests, row.InputTokens, row.OutputTokens, row.CachedTokens)
	}
	// usage_hourly decode_ms：回退字段不应用负增量 → 仍为首观测后无写入...
	// 首观测不聚合，本次 decode 增量 0（回退）→ 小时桶 decode_ms 无本字段贡献；
	// 但 Token 列照常写入。
	hb, err := db.UsageHourly("2026-12-20")
	if err != nil {
		t.Fatalf("UsageHourly: %v", err)
	}
	var h11 *model.HourlyBucket
	for i := range hb {
		if hb[i].Hour == 11 {
			h11 = &hb[i]
		}
	}
	if h11 == nil || h11.InputTokens != 300 || h11.OutputTokens != 60 {
		t.Errorf("hour 11 = %+v, want in300 out60（Token 照常落库）", h11)
	}
	if h11 != nil && h11.DecodeMs != 0 {
		t.Errorf("hour 11 decode_ms = %d, want 0（decode_ms 回退不应用负增量）", h11.DecodeMs)
	}
}

// TestV105UnknownFieldSemantics 钉住 §7.2 nil 语义在存储层的落点：
// 掩码标记的字段不产 delta、基线保持；引擎再次报告时相对旧基线计 delta
// （累计总量下覆盖整个缺失窗口，精确无重复）。
func TestV105UnknownFieldSemantics(t *testing.T) {
	db := openTestDB(t)
	// 首观测：cached 未知（掩码标记）——基线 cached 仍以样本值 0 落库
	// （检查点列无法表达 NULL 之外的未知；采集器门控保证核心字段不缺失，
	// 计时字段缺失时本测试验证存储层语义）。
	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: v105At(10, 0),
		Totals:  ChannelATotals{Requests: 10, Prompt: 1000, Cached: 300, Written: 200, DecodeMS: 1000},
		Unknown: ChannelAFieldCached,
	}); err != nil {
		t.Fatalf("首观测: %v", err)
	}
	// 第二轮：cached 仍未知但引擎 cached 已涨到 800——不得以 0 参与 delta
	// （旧行为：delta = 0−300 = −300 → 伪 counter_reset + 基线拉低）。
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: v105At(11, 0),
		Totals:  ChannelATotals{Requests: 12, Prompt: 1300, Cached: 800, Written: 240, DecodeMS: 1500},
		Unknown: ChannelAFieldCached,
	})
	if err != nil {
		t.Fatalf("未知字段样本: %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q, want applied（未知字段不得触发伪重置）", res.Outcome)
	}
	if res.Delta.Cached != 0 {
		t.Errorf("未知字段 delta.Cached = %d, want 0", res.Delta.Cached)
	}
	// cached 基线保持 300（不以 0 重基）。
	cp, _ := db.GetCheckpoint("inst-1")
	if cp.TotalsCachedAtCheckpoint != 300 {
		t.Errorf("cached 基线 = %d, want 300（未知字段保持基线）", cp.TotalsCachedAtCheckpoint)
	}
	// cached 恢复报告（900）：delta = 900−300 = +600，覆盖整个缺失窗口。
	res, err = db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: v105At(12, 0),
		Totals: ChannelATotals{Requests: 13, Prompt: 1400, Cached: 900, Written: 260, DecodeMS: 1600},
	})
	if err != nil {
		t.Fatalf("恢复报告样本: %v", err)
	}
	if res.Delta.Cached != 600 {
		t.Errorf("恢复后 delta.Cached = %d, want 600（相对旧基线 300，覆盖缺失窗口）", res.Delta.Cached)
	}
	row, _ := db.DailyRow("2026-12-20")
	if row.CachedTokens != 600 {
		t.Errorf("daily cached = %d, want 600", row.CachedTokens)
	}
}

// TestV105ScopeAnomalyMarker 钉住 §7.2 cached > prompt 口径标记：不得静默
// clamp——记 usage_gaps(kind=scope_anomaly)（note 写明口径与 clamp 结果），
// prefill 按 clamp 落库，该日 completeness 经 gap_count 变为 partial。
func TestV105ScopeAnomalyMarker(t *testing.T) {
	db := openTestDB(t)
	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: v105At(10, 0),
		Totals: ChannelATotals{Requests: 10, Prompt: 1000, Cached: 400, Written: 200},
	}); err != nil {
		t.Fatalf("首观测: %v", err)
	}
	// 窗口增量 cached(+500) > prompt(+300)：口径异常（prompt 含 cached 被破坏）。
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: v105At(11, 0),
		Totals: ChannelATotals{Requests: 11, Prompt: 1300, Cached: 900, Written: 220},
	})
	if err != nil {
		t.Fatalf("异常窗口样本: %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q, want applied（口径异常不阻断增量）", res.Outcome)
	}
	gaps, _ := db.RecentGaps(10)
	if len(gaps) != 1 || gaps[0].Kind != "scope_anomaly" {
		t.Fatalf("gaps = %+v, want 1 条 scope_anomaly", gaps)
	}
	if !strings.Contains(gaps[0].Note, "prompt 含 cached") || !strings.Contains(gaps[0].Note, "clamp") {
		t.Errorf("scope_anomaly note = %q, want 写明口径（prompt 含 cached）与 clamp 结果", gaps[0].Note)
	}
	if gaps[0].AffectedEstimate != 200 {
		t.Errorf("affected_estimate = %d, want 200（cached−prompt 超出量）", gaps[0].AffectedEstimate)
	}
	// prefill 按 clamp 落库：窗口 prompt−cached = −200 → 0。
	row, _ := db.DailyRow("2026-12-20")
	if row.PrefillTokens == nil || *row.PrefillTokens != 0 {
		t.Errorf("daily prefill = %v, want 0（clamp 兜底）", row.PrefillTokens)
	}
	// gap_count > 0 → 该日 completeness = partial（可解释标记进入完整性词表）。
	if row.Completeness != "partial" {
		t.Errorf("completeness = %q, want partial（scope_anomaly 计入 gap_count）", row.Completeness)
	}
}

// TestV105UsageHourlyAgg 钉住 §7.3 权威聚合查询：UsageHourlyAgg 的
// 加权和/有效桶数/行数与加权平均口径（Σoutput/(Σdecode_ms/1000)，Round1）。
func TestV105UsageHourlyAgg(t *testing.T) {
	db := openTestDB(t)
	// 直接写两个小时桶（绕过通道A，纯查询语义）。
	if _, err := db.db.Exec(`INSERT INTO usage_hourly
		(day, hour, input_tokens, output_tokens, cached_tokens, total_tokens, requests, decode_ms, completeness)
		VALUES ('2026-12-20', 9, 1000, 500, 400, 1500, 2, 2500, 'complete'),
		      ('2026-12-20', 10, 2000, 300, 800, 2300, 3, 0, 'complete')`); err != nil {
		t.Fatalf("seed usage_hourly: %v", err)
	}
	agg, err := db.UsageHourlyAgg("2026-12-20", "2026-12-20")
	if err != nil {
		t.Fatalf("UsageHourlyAgg: %v", err)
	}
	if agg.OutputTokens != 800 || agg.DecodeMS != 2500 || agg.DecodeBuckets != 1 || agg.Rows != 2 {
		t.Errorf("agg = (out %d, decode %d, buckets %d, rows %d), want (800, 2500, 1, 2)",
			agg.OutputTokens, agg.DecodeMS, agg.DecodeBuckets, agg.Rows)
	}
	// 800 / 2.5s = 320.0 tok/s。
	avg := agg.WeightedAvgDecodeTokS()
	if avg == nil || *avg != 320.0 {
		t.Errorf("avg = %v, want 320.0", avg)
	}
	// 无解码样本 → nil（绝不 0 填充）。
	if _, err := db.db.Exec(`UPDATE usage_hourly SET decode_ms = 0 WHERE day = '2026-12-20'`); err != nil {
		t.Fatalf("zero decode: %v", err)
	}
	agg2, _ := db.UsageHourlyAgg("2026-12-20", "2026-12-20")
	if agg2.WeightedAvgDecodeTokS() != nil {
		t.Errorf("无解码样本 avg = %v, want nil", *agg2.WeightedAvgDecodeTokS())
	}
	// 范围外 → 零值 + Rows=0（窗口无持久数据 ≠ 查询失败）。
	agg3, err := db.UsageHourlyAgg("2026-12-01", "2026-12-02")
	if err != nil {
		t.Fatalf("范围外聚合: %v", err)
	}
	if agg3.Rows != 0 || agg3.WeightedAvgDecodeTokS() != nil {
		t.Errorf("范围外 agg = %+v, want 零值", agg3)
	}
}
