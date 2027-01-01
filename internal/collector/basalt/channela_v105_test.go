// channela_v105_test.go — v1.0.5 契约 §7 采集器侧测试（Agent A）：
//
//	§7.2 nil 字段的采集器落点：channelATotalsOf 的未知掩码翻译；核心计数器
//	     从未报告时的首观测/基线保护裁定；计时计数器缺失-恢复的窗口覆盖。
//	     （机制说明：metrics seam 的 counterField known 位粘滞——字段一旦
//	     报告过，中途缺失时 CounterTotals6 返回最后已知值而非 nil；nil 只
//	     出现于「从未报告」的字段。本文件按真实机制设计场景。）
//	§7.3 aggregateToday 来源统一（Token=通道A日行、平均生成速率=持久聚合
//	     usage_hourly 口径）与错误语义（查询失败 → (零值, ok=false)；
//	     Today() 保留最后有效值，禁止错误覆盖已确认统计）。
//
// 全部使用 t.TempDir() 临时库与 httptest 假引擎，不触碰用户数据与真实端口。
package basalt

import (
	"testing"
	"time"

	"tokenmonitor/internal/storage"
)

// ---------------------------------------------------------------------------
// §7.2 channelATotalsOf：nil → 未知掩码（纯函数，桩引擎确定性控制）
// ---------------------------------------------------------------------------

// v105StubEngine 是 channelAEngine 的最小测试桩：六个计数器逐一可控 nil。
type v105StubEngine struct {
	req, prompt, reused, written, promptMS, decodeMS *float64
}

func (s *v105StubEngine) CounterTotals6() (requests, prompt, reused, written, promptMS, decodeMS *float64) {
	return s.req, s.prompt, s.reused, s.written, s.promptMS, s.decodeMS
}

// TestV105ChannelATotalsOfMask 钉住 §7.2 null 语义的翻译层：nil → 对应掩码
// 位（不得当真实 0 参与 delta）；非 nil → 不置位；值转换 <2^53 精确。
func TestV105ChannelATotalsOfMask(t *testing.T) {
	f64 := func(v float64) *float64 { return &v }
	cases := []struct {
		name  string
		stub  *v105StubEngine
		want  storage.ChannelAKnownMask
		check func(t *testing.T, totals storage.ChannelATotals)
	}{
		{
			name: "全报告",
			stub: &v105StubEngine{req: f64(10), prompt: f64(1000), reused: f64(400), written: f64(200), promptMS: f64(500), decodeMS: f64(1000)},
			want: 0,
			check: func(t *testing.T, totals storage.ChannelATotals) {
				if totals.Requests != 10 || totals.Prompt != 1000 || totals.Cached != 400 ||
					totals.Written != 200 || totals.PromptMS != 500 || totals.DecodeMS != 1000 {
					t.Errorf("totals = %+v, want (10,1000,400,200,500,1000)", totals)
				}
			},
		},
		{
			name: "计时缺失",
			stub: &v105StubEngine{req: f64(10), prompt: f64(1000), reused: f64(400), written: f64(200)},
			want: storage.ChannelAFieldPromptMS | storage.ChannelAFieldDecodeMS,
			check: func(t *testing.T, totals storage.ChannelATotals) {
				if totals.Requests != 10 || totals.DecodeMS != 0 {
					t.Errorf("totals = %+v, want (req 10, decode 0 占位)", totals)
				}
			},
		},
		{
			name: "核心缺失",
			stub: &v105StubEngine{prompt: f64(1000), reused: f64(400), written: f64(200), promptMS: f64(500), decodeMS: f64(1000)},
			want: storage.ChannelAFieldRequests,
			check: func(t *testing.T, totals storage.ChannelATotals) {
				if totals.Requests != 0 || totals.Prompt != 1000 {
					t.Errorf("totals = %+v, want (req 0 占位, prompt 1000)", totals)
				}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			totals, unknown := channelATotalsOf(c.stub)
			if unknown != c.want {
				t.Errorf("unknown = %d, want %d", unknown, c.want)
			}
			c.check(t, totals)
		})
	}
}

// ---------------------------------------------------------------------------
// §7.2 首包计时字段从未报告：未知掩码 → 首观测建基线，恢复时覆盖缺失窗口
// ---------------------------------------------------------------------------

// TestV105TimingNeverReportedThenRecovered 钉住：decode_ms 首包即缺失
// （从未报告 → nil → 掩码）→ 首观测建基线（计时字段以 0 落库——记录在案的
// 退化残差）→ 恢复报告时相对 0 基线计入全部已报告质量（覆盖缺失窗口），
// 全程无伪 counter_reset。旧行为（nil→0 直接参与 delta）在恢复轮同样是
// +3000，但缺失轮若基线非 0 会产生伪重置——存储层语义见 channela_v105_test。
func TestV105TimingNeverReportedThenRecovered(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	fe.SetTotals(200, 1000, 400, 10) // written, prompt, reused, requests
	fe.CorruptMetricsField("totals.prompt_ms", 500)
	fe.CorruptMetricsField("totals.decode_ms", nil) // 首包即缺失：从未报告
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk) // first_observation（计时字段基线 0）

	today := channelAToday(clk)
	cp, ok := channelACheckpoint(t, db)
	if !ok {
		t.Fatal("首观测后无 checkpoint——chATick 未运行")
	}
	if cp.TotalsRequestsAtCheckpoint != 10 || cp.TotalsDecodeMSAtCheckpoint != 0 {
		t.Errorf("首观测基线 = (req %d, decode %d), want (10, 0)（计时缺失以 0 落库，残差已注释）",
			cp.TotalsRequestsAtCheckpoint, cp.TotalsDecodeMSAtCheckpoint)
	}

	// 恢复轮：decode_ms 报告 3000（含缺失窗口全部质量），核心增长。
	fe.SetTotals(260, 1300, 500, 12)
	fe.CorruptMetricsField("totals.decode_ms", 3000)
	clk.Advance(time.Second)
	driveUntil(t, c, clk, "恢复轮落库", func() bool {
		return channelADaily(t, db, today).Requests == 2
	})
	if gaps := gapsOfKind(t, db, "counter_reset"); len(gaps) != 0 {
		t.Errorf("全程 counter_reset = %d, want 0（计时缺失-恢复不是重置）", len(gaps))
	}
	hb, err := db.UsageHourly(today)
	if err != nil {
		t.Fatalf("UsageHourly: %v", err)
	}
	var decodeSum int64
	for _, b := range hb {
		decodeSum += b.DecodeMs
	}
	if decodeSum != 3000 {
		t.Errorf("Σdecode_ms = %d, want 3000（恢复时相对 0 基线计入全部质量——已注释的退化残差）", decodeSum)
	}
	got := channelADaily(t, db, today)
	if got.Requests != 2 || got.Input != 300 || got.Output != 60 || got.Cached != 100 {
		t.Errorf("daily = %+v, want (req2 in300 out60 cached100)", got)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// §7.2 核心计数器从未报告：首观测照常建立（缺字段 0），已有基线时跳过保护
// ---------------------------------------------------------------------------

// TestV105CoreNeverReportedFirstObservation 钉住核心缺失的裁定分支一：
// 无检查点时首观测照常建立（缺失字段以 0 落库——记录在案的残差），核心
// 恢复后相对 0 基线计入；其余字段（cached/written）由首观测正确建基线，
// 不得在恢复轮被全量 dump。若首观测被跳过而由 flush 的 writeCheckpointLocked
// 先锚定（v3 列写 0），恢复轮会 dump cached/written 全量质量——本测试防回归。
func TestV105CoreNeverReportedFirstObservation(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	fe.SetTotals(200, 1000, 400, 0) // requests 首包缺失（下方 corrupt 为 nil）
	fe.CorruptMetricsField("totals.requests", nil)
	fe.CorruptMetricsField("totals.prompt_ms", 500)
	fe.CorruptMetricsField("totals.decode_ms", 1000)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	today := channelAToday(clk)
	cp, ok := channelACheckpoint(t, db)
	if !ok {
		t.Fatal("首观测后无 checkpoint——核心缺失不得阻止首观测建立（无基线时）")
	}
	// cached/written 必须由首观测正确建基线（400/200），而不是 flush 的 0。
	if cp.TotalsCachedAtCheckpoint != 400 || cp.TotalsWrittenAtCheckpoint != 200 {
		t.Errorf("首观测 v3 基线 = (cached %d, written %d), want (400, 200)——防止 flush 半基线 dump",
			cp.TotalsCachedAtCheckpoint, cp.TotalsWrittenAtCheckpoint)
	}
	if cp.TotalsRequestsAtCheckpoint != 0 {
		t.Errorf("requests 基线 = %d, want 0（从未报告 → 0 占位，残差已注释）", cp.TotalsRequestsAtCheckpoint)
	}
	if got := channelADaily(t, db, today); got != (channelADailyRow{}) {
		t.Errorf("首观测不应聚合: %+v", got)
	}

	// 恢复轮：requests 报告 12（相对 0 基线 → +12 dump，已注释残差）；
	// cached/written 正常增量（不得重复 dump 首观测已建基线的质量）。
	fe.SetTotals(260, 1300, 500, 12)
	fe.CorruptMetricsField("totals.requests", 12)
	clk.Advance(time.Second)
	driveUntil(t, c, clk, "恢复轮落库", func() bool {
		return channelADaily(t, db, today).Requests == 12
	})
	got := channelADaily(t, db, today)
	if got.Requests != 12 || got.Input != 300 || got.Output != 60 || got.Cached != 100 {
		t.Errorf("恢复轮 daily = %+v, want (req12 in300 out60 cached100)——cached 增量 = 500−400 = 100，非 500",
			got)
	}
	if gaps := gapsOfKind(t, db, "counter_reset"); len(gaps) != 0 {
		t.Errorf("全程 counter_reset = %d, want 0", len(gaps))
	}
	assertNoPrivacyViolations(t, fe)
}

// TestV105CoreNilProtectsEstablishedBaseline 钉住核心缺失的裁定分支二：
// 检查点已存在（上一监控会话留下的基线）+ 核心计数器从未报告 → chATick
// 整体跳过，基线受保护（不被 0 拉低、不产生伪重置、聚合不变）。
func TestV105CoreNilProtectsEstablishedBaseline(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	fe.SetTotals(200, 1000, 400, 0)
	fe.CorruptMetricsField("totals.requests", nil) // 从未报告
	fe.CorruptMetricsField("totals.prompt_ms", 500)
	fe.CorruptMetricsField("totals.decode_ms", 1000)

	// 预置上一会话的检查点基线（instanceID 由 fixture 锚决定：
	// started == fixtureEpoch，fixtures_test.go 的锚构造）。
	fixtureInst := instanceID(fixtureEpoch, fixtureCommit, fixtureEpoch)
	if err := db.UpsertCheckpoint(storage.Checkpoint{
		InstanceID:                 fixtureInst,
		TotalsRequestsAtCheckpoint: 10,
		TotalsPromptAtCheckpoint:   1000,
		TotalsCachedAtCheckpoint:   400,
		TotalsWrittenAtCheckpoint:  200,
		TotalsPromptMSAtCheckpoint: 500,
		TotalsDecodeMSAtCheckpoint: 1000,
		UpdatedAt:                  int64(recentEpoch(-120) * 1000),
	}); err != nil {
		t.Fatalf("seed checkpoint: %v", err)
	}

	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk) // chATick：核心缺失 + 基线存在 → 整体跳过

	// 引擎侧核心继续增长（requests 仍不可见）：chATick 基线必须受保护。
	// 注意 flush 的 writeCheckpointLocked 仍会同步 v2 锚点（设计行为：
	// prompt 已知 → 基线推进到 1600；requests nil → 保持 10；v3 列不动）。
	fe.SetTotals(320, 1600, 600, 99)
	fe.CorruptMetricsField("totals.requests", nil) // SetTotals 会重写 requests，重新置 nil
	clk.Advance(time.Second)
	driveUntil(t, c, clk, "保护轮被取回", func() bool {
		return c.EngineStatus().Online
	})
	time.Sleep(50 * time.Millisecond) // 等内部采集周期落地

	cp, ok := channelACheckpoint(t, db)
	if !ok {
		t.Fatal("checkpoint 丢失")
	}
	// requests 基线受保护（10，不被 0 拉低）；v3 列原样；prompt 由 flush 同步。
	if cp.TotalsRequestsAtCheckpoint != 10 ||
		cp.TotalsCachedAtCheckpoint != 400 || cp.TotalsWrittenAtCheckpoint != 200 {
		t.Errorf("基线被核心缺失样本污染 = (req %d, cached %d, written %d), want (10, 400, 200)",
			cp.TotalsRequestsAtCheckpoint, cp.TotalsCachedAtCheckpoint, cp.TotalsWrittenAtCheckpoint)
	}
	if gaps := gapsOfKind(t, db, "counter_reset"); len(gaps) != 0 {
		t.Errorf("counter_reset = %d, want 0（核心缺失不是重置）", len(gaps))
	}
	if got := channelADaily(t, db, channelAToday(clk)); got != (channelADailyRow{}) {
		t.Errorf("保护轮不应落聚合: %+v", got)
	}

	// requests 恢复报告（99）：增量相对受保护的基线计算——req +89、
	// cached +200、written +120（保护期间推迟的增量一次性应用，不丢）。
	fe.CorruptMetricsField("totals.requests", 99)
	clk.Advance(time.Second)
	driveUntil(t, c, clk, "恢复轮落库", func() bool {
		return channelADaily(t, db, channelAToday(clk)).Requests == 89
	})
	got := channelADaily(t, db, channelAToday(clk))
	if got.Requests != 89 || got.Output != 120 || got.Cached != 200 {
		t.Errorf("恢复轮 daily = %+v, want (req89 out120 cached200)——推迟的增量不丢", got)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// §7.3 aggregateToday：来源统一 + 错误语义
// ---------------------------------------------------------------------------

// TestV105AggregateTodaySourceUnification 钉住 §7.3 来源统一：
//   - Token 字段 = 通道A日行（daily_usage）；
//   - 平均生成速率 = 持久聚合（usage_hourly Σoutput/Σdecode_ms 口径），
//     不再取 request_log 加权聚合——request_log 追加行（通道B单独写入）
//     不得改变 today 的平均生成速率。
func TestV105AggregateTodaySourceUnification(t *testing.T) {
	db := newTestDB(t)
	today := time.Now().Format("2006-01-02")
	startMs := int64(recentEpoch(-60) * 1000)

	// 通道A+B 同批提交：daily_usage/usage_hourly 与 request_log 同源。
	// 一行带 decode 样本：output=500, speed=50 → 隐含 decode 时间 10s。
	rows1 := []storage.RequestLogRow{{
		ID: "ra-1", EngineInstanceID: "inst-a", Model: "m",
		StartedAt: startMs, Status: "completed",
		InputTokens: 1000, OutputTokens: 500, CachedTokens: 200,
		TotalTokens: 1500, DurationMs: 10000, DecodeTokS: v105F64(50),
	}}
	if err := db.CommitRequests(rows1, []string{today}); err != nil {
		t.Fatalf("CommitRequests: %v", err)
	}
	// 通道B单独追加（UpsertRequestLog 不刷新聚合）：output=5000, speed=1000
	// → 隐含 decode 时间 5s。request_log 口径的平均速度会被它拉高，
	// 持久聚合口径（usage_hourly）不受影响。
	rows2 := []storage.RequestLogRow{{
		ID: "rb-1", EngineInstanceID: "inst-a", Model: "m",
		StartedAt: startMs, Status: "completed",
		InputTokens: 100, OutputTokens: 5000, CachedTokens: 0,
		TotalTokens: 5100, DurationMs: 5000, DecodeTokS: v105F64(1000),
	}}
	if _, err := db.UpsertRequestLog(rows2); err != nil {
		t.Fatalf("UpsertRequestLog: %v", err)
	}

	stats, ok := aggregateToday(db)
	if !ok {
		t.Fatal("aggregateToday ok = false, want true（查询全部成功）")
	}
	// Token 字段 = 通道A日行（不含 rb-1）。
	if stats.TotalTokens != 1500 || stats.InputTokens != 1000 ||
		stats.OutputTokens != 500 || stats.CachedTokens != 200 || stats.RequestCount != 1 {
		t.Errorf("today token 字段 = %+v, want 通道A日行 (1500/1000/500/200/1)", stats)
	}
	// 平均生成速率 = 持久聚合口径：Σoutput/(Σdecode_ms/1000) = 500/10 = 50。
	// request_log 口径会是 (500+5000)/(10+5)s ≈ 366.7——不得采用。
	if stats.AvgDecodeTokS == nil || *stats.AvgDecodeTokS != 50 {
		t.Errorf("AvgDecodeTokS = %v, want 50（usage_hourly 持久聚合口径，不受通道B追加行影响）",
			stats.AvgDecodeTokS)
	}
}

// TestV105AggregateTodayQueryFailure 钉住 §7.3 错误语义：
//   - aggregateToday 查询失败 → (零值, ok=false)，绝不表现为可信的真实 0；
//   - BasaltCollector.Today() 失败时保留最后有效值（禁止错误覆盖已确认统计）。
func TestV105AggregateTodayQueryFailure(t *testing.T) {
	db := newTestDB(t)
	today := time.Now().Format("2006-01-02")
	startMs := int64(recentEpoch(-60) * 1000)
	rows := []storage.RequestLogRow{{
		ID: "ra-1", EngineInstanceID: "inst-a", Model: "m",
		StartedAt: startMs, Status: "completed",
		InputTokens: 100, OutputTokens: 50, CachedTokens: 0,
		TotalTokens: 150, DurationMs: 1000,
	}}
	if err := db.CommitRequests(rows, []string{today}); err != nil {
		t.Fatalf("CommitRequests: %v", err)
	}

	// 正常路径：ok=true 且有真实数据。
	stats, ok := aggregateToday(db)
	if !ok || stats.TotalTokens == 0 {
		t.Fatalf("正常路径 = (%+v, %v), want (非零, true)", stats, ok)
	}

	// 关闭 DB：全部查询失败 → (零值, false)。
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	zero, ok := aggregateToday(db)
	if ok {
		t.Error("查询失败 ok = true, want false（§7.3：查询失败 ≠ 真实 0）")
	}
	if zero.TotalTokens != 0 || zero.RequestCount != 0 || zero.AvgDecodeTokS != nil {
		t.Errorf("失败路径 = %+v, want 零值", zero)
	}

	// Today() 缓存：成功一次后 DB 关闭 → 保留最后有效值（不清零）。
	fe := newFakeEngine(t)
	db2 := newTestDB(t)
	fe.SetTotals(200, 1000, 400, 10) // 首观测基线 (req 10)
	c2 := newTestCollector(t, fe, db2)
	clk := newClock()
	startCollector(t, c2)
	driveOnline(t, c2, clk)
	fe.SetTotals(260, 1300, 500, 12) // Δreq +2
	clk.Advance(time.Second)
	driveUntil(t, c2, clk, "通道A增量落库", func() bool {
		return channelADaily(t, db2, channelAToday(clk)).Requests == 2
	})
	good := c2.Today()
	if err := db2.Close(); err != nil {
		t.Fatalf("Close db2: %v", err)
	}
	stale := c2.Today()
	if stale.TotalTokens != good.TotalTokens || stale.RequestCount != good.RequestCount {
		t.Errorf("DB 关闭后 Today() = %+v, want 保留最后有效值 %+v（禁止错误覆盖）", stale, good)
	}
}

// v105F64 测试辅助：float64 指针（v105 前缀避免与既有 helper 重名）。
func v105F64(v float64) *float64 { return &v }
