package app

// v105_tray_queries_test.go — v1.0.5 契约 §6/§12（Agent F）：托盘刷新零 DB
// 查询验证 harness。
//
// 契约 §6：建立「已提交统计快照」共享缓存后，托盘读取路径
// （Desktop.updateTooltip → tray.SetTooltip）必须零 DB/HTTP/NVML/历史重算。
// 本测试用真实 updateTooltip（含真实 Win32 托盘图标）连续驱动 100 次，
// 断言 DB.QueryCount 净增为 0，并分相归因残余查询的来源。
//
// v1.0.4 基线（§6 落地前）：updateTooltip 的 DB 成本来自 hub.Today() →
// aggregateToday（通道B Aggregate + 通道A DailyRow，2 条/刷新 → 100 次 ≈ 200
// 条）。注意 hub.Snapshot() 是 hub 层缓存快照（采集循环 cacheSnapshot 更新，
// 纯内存读）——托盘从不为采集器 col.Snapshot() 内的 aggregateToday 付费
// （那个形态属于 SSE 新客户端快照/启动种子路径）。且 Aggregate 并非 SQL 端
// SUM——rowsBetween 把窗口内全部 request_log 行读进内存再 Go 侧求和
// （sqlite.go rowsBetween/sumRows），今日行数大时每 2s 全量扫一遍
// （量级见 tests/v105-perf100k）。
//
// v1.0.5（B §6 已落地，2027-01-01 验证）：updateTooltip 改读 TodayCache
// （提交侧 usageevent sink 采纳事件 today；跨天/失效惰性刷新），A 相 = 0。
// 本测试的分相（基线 Snapshot / A 缓存热路径 / B hub 全路径 / C 失效惰性
// 刷新）把每个环节的查询成本钉死，回归时可直接定位破坏点。
//
// 判读：
//   - A 相（缓存热路径）净增必须为 0：托盘读取路径零 DB 的契约断言。
//   - A 相 >0 时按 B 相（hub 全路径）数值归因：A≈B → 缓存未生效
//     （回到 v1.0.4 形态，约 2 条/刷新）；0<A<B → 部分生效。
//   - C 相钉住失效语义：Invalidate 后首次 Get 必须走权威刷新（≥1 条），
//     其后恢复纯内存（增量保持）。
//
// 实现取舍：
//   - 采集器用复刻 Basalt Today() 查询形态的读库替身（aggregateToday 等价
//     2 条语句）；不构造真实 BasaltCollector（需引擎/硬件/采集循环全依赖链）。
//     替身的 Snapshot() 同样含 todayAgg（与 Basalt 同构），但 hub.Snapshot()
//     读 hub 缓存、不经它——基线相实测 0 条即为此架构事实的断言。
//   - TodayCache 接线复刻 app.go：refresh = hub.Today()（权威口径）；
//     种子后用 Set 模拟 usageevent 提交侧采纳（生产经 SetTodaySink）。
//   - tray.New 是包级单例（每进程仅一个 Tray）；app 包其余测试不创建托盘，
//     本用例独占成功。
//   - 刷新间隔 2ms：数据路径与生产 2s 轮询完全相同，仅提速；托盘消息线程
//     的 PostMessage 队列不至于积压。

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
	"tokenmonitor/internal/tray"
)

// ---------------------------------------------------------------------------
// 读库替身采集器：复刻 basalt.aggregateToday 的查询形态
// ---------------------------------------------------------------------------

// v105DBCollector 实现 collector.Collector：Today()/Snapshot() 与
// BasaltCollector 同构——各触发一次 aggregateToday 等价查询（通道B
// Aggregate + 通道A DailyRow，共 2 条语句）；其余字段为内存零值读。
type v105DBCollector struct {
	db *storage.DB
}

func (c *v105DBCollector) Name() string                     { return "v105-db-fake" }
func (c *v105DBCollector) Start(context.Context)            {}
func (c *v105DBCollector) Stop()                            {}
func (c *v105DBCollector) SetIntervals(collector.Intervals) {}
func (c *v105DBCollector) Tick(time.Time) []collector.Event { return nil }

func (c *v105DBCollector) EngineStatus() model.EngineStatus                       { return model.EngineStatus{} }
func (c *v105DBCollector) RequestList() []model.RequestInfo                       { return nil }
func (c *v105DBCollector) SystemStatus() *model.SystemStatus                      { return nil }
func (c *v105DBCollector) LiveState() model.LiveState                             { return model.LiveState{} }
func (c *v105DBCollector) ThroughputWindow(time.Duration) []model.ThroughputPoint { return nil }
func (c *v105DBCollector) SystemHistory(string, time.Duration, int) []model.HistPoint {
	return nil
}

func (c *v105DBCollector) Today() model.TodayStats { return c.todayAgg() }

func (c *v105DBCollector) Snapshot() collector.Snapshot {
	return collector.Snapshot{Today: c.todayAgg()}
}

// todayAgg 与 basalt.aggregateToday 逐条等价：通道B Aggregate（decode 加权
// 平均与无日行兜底）+ 通道A DailyRow（token 字段权威）。2 条语句。
func (c *v105DBCollector) todayAgg() model.TodayStats {
	now := time.Now()
	from, to := storage.TodayBounds(now)
	agg, _ := c.db.Aggregate(from, to)
	stats := model.TodayStats{AvgDecodeTokS: agg.WeightedAvgDecodeTokS()}
	if row, err := c.db.DailyRow(now.Format("2006-01-02")); err == nil {
		stats.TotalTokens = row.TotalTokens
		stats.InputTokens = row.InputTokens
		stats.OutputTokens = row.OutputTokens
		stats.CachedTokens = row.CachedTokens
		stats.RequestCount = row.Requests
		return stats
	}
	stats.TotalTokens = agg.TotalTokens
	stats.InputTokens = agg.InputTokens
	stats.OutputTokens = agg.OutputTokens
	stats.CachedTokens = agg.CachedTokens
	stats.RequestCount = agg.RequestCount
	return stats
}

// ---------------------------------------------------------------------------
// 种子数据
// ---------------------------------------------------------------------------

// seedV105TodayStats 种子今日统计：通道A 两次采样（首观测建基线，第二次
// 产生今日 daily_usage/usage_hourly 行）+ 5 条 request_log 终态行，保证
// 聚合路径读到真实数据（通道A 优先、通道B 兜底两条分支都可达）。
func seedV105TodayStats(t *testing.T, db *storage.DB) {
	t.Helper()
	now := time.Now()
	instance := "v105-tray-test"
	base := storage.ChannelATotals{
		Requests: 1000, Prompt: 500000, Cached: 120000, Written: 80000,
		PromptMS: 60000, DecodeMS: 90000,
	}
	if _, err := db.ApplyChannelADelta(storage.ChannelASample{
		InstanceID: instance, At: now.Add(-5 * time.Minute).UnixMilli(), Totals: base,
	}); err != nil {
		t.Fatalf("通道A基线采样失败: %v", err)
	}
	grown := storage.ChannelATotals{
		Requests: base.Requests + 25, Prompt: base.Prompt + 30000,
		Cached: base.Cached + 9000, Written: base.Written + 5000,
		PromptMS: base.PromptMS + 4000, DecodeMS: base.DecodeMS + 7000,
	}
	if _, err := db.ApplyChannelADelta(storage.ChannelASample{
		InstanceID: instance, At: now.UnixMilli(), Totals: grown,
	}); err != nil {
		t.Fatalf("通道A增量采样失败: %v", err)
	}
	ended := now.Add(-30 * time.Second).UnixMilli()
	decode := 42.5
	finish := "stop"
	ttft := 120.0
	rows := make([]storage.RequestLogRow, 0, 5)
	for i := 0; i < 5; i++ {
		rows = append(rows, storage.RequestLogRow{
			ID:               fmt.Sprintf("req-%03d", i),
			EngineInstanceID: instance,
			Model:            "Qwen4-35B",
			StartedAt:        now.Add(-time.Duration(i*60) * time.Second).UnixMilli(),
			EndedAt:          &ended,
			Status:           "completed",
			InputTokens:      1200, OutputTokens: 350, CachedTokens: 400,
			TotalTokens: 1550, DurationMs: 30000, DecodeTokS: &decode,
			FinishReason: &finish, TTFTMs: &ttft,
		})
	}
	if _, err := db.UpsertRequestLog(rows); err != nil {
		t.Fatalf("种子 request_log 失败: %v", err)
	}
}

// ---------------------------------------------------------------------------
// 契约 §6 验证
// ---------------------------------------------------------------------------

// TestV105TrayRefreshZeroDBQueries 驱动真实托盘刷新路径 100 次，断言该路径
// DB 语句净增为 0（契约 §6「托盘读取路径零 DB」）。落地前以基线值失败属预期。
func TestV105TrayRefreshZeroDBQueries(t *testing.T) {
	dir := t.TempDir()
	store := config.NewStore(dir)
	if _, err := store.Load(); err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	db, err := storage.Open(filepath.Join(dir, "monitor.db"))
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	seedV105TodayStats(t, db)

	col := &v105DBCollector{db: db}
	hub := collector.NewCollectorHub(col)
	// TodayCache 接线复刻 app.go：权威口径 = hub.Today()；提交侧 Set 模拟
	// usageevent sink 采纳（本测试种子后直接 Set 等价值）。
	todayCache := collector.NewTodayCache(func(time.Time) model.TodayStats {
		return hub.Today()
	})
	todayCache.Set(todayStatsOf(t, db), time.Now())
	desktop := newDesktop(store, hub, newWindowSession(dir), todayCache)

	tr, err := tray.New(tray.Callbacks{
		Open:    func() {},
		Browser: func() {},
		Exit:    func() {},
	})
	if err != nil {
		t.Fatalf("创建托盘失败（app 包测试进程应独占单例）: %v", err)
	}
	t.Cleanup(tr.Remove)
	desktop.tray = tr

	const refreshes = 100

	// ---- 基线相：hub.Snapshot() 单独的每刷新成本（诊断，不断言）----
	// hub.Snapshot() 是 hub 层缓存快照（采集循环 cacheSnapshot 更新），
	// 预期纯内存读 = 0 条。若 >0，说明 hub 快照改为直接委托采集器
	// （架构变更）——A 相残余首先查这里。
	snapBefore := db.QueryCount()
	for i := 0; i < 10; i++ {
		_ = hub.Snapshot()
	}
	snapPerRefresh := float64(db.QueryCount()-snapBefore) / 10
	t.Logf("基线 hub.Snapshot() 单独成本: %.2f 条/次（hub 层缓存快照，预期 0）", snapPerRefresh)

	// ---- A 相：缓存热路径（契约断言相）----
	// 预热一次：触发任何惰性初始化（此时缓存已 Set，预期 0 条）。
	desktop.updateTooltip()
	before := db.QueryCount()
	start := time.Now()
	for i := 0; i < refreshes; i++ {
		desktop.updateTooltip()
		time.Sleep(2 * time.Millisecond)
	}
	elapsed := time.Since(start)
	trayDelta := db.QueryCount() - before
	perRefresh := float64(trayDelta) / float64(refreshes)
	t.Logf("A相 托盘刷新 ×%d（缓存热路径）: DB 语句净增 %d（%.2f 条/刷新），"+
		"总耗时 %v（%.2f ms/刷新）", refreshes, trayDelta, perRefresh,
		elapsed.Round(time.Millisecond), float64(elapsed.Microseconds())/1000.0/float64(refreshes))

	// ---- B 相：hub 全路径归因（诊断，不断言）----
	// v1.0.4 托盘形态的成本上界 = hub.Today() 一次 aggregateToday（2 条/刷新；
	// Snapshot 为 hub 缓存 0 条）。
	hubBefore := db.QueryCount()
	for i := 0; i < refreshes; i++ {
		_ = hub.Snapshot()
		_ = hub.Today()
	}
	hubDelta := db.QueryCount() - hubBefore
	t.Logf("B相 hub.Snapshot()+hub.Today() ×%d: 语句净增 %d（%.2f 条/刷新）——"+
		"v1.0.4 托盘成本上界归因（A≈B → 缓存未生效；A≈0 → §6 达成）",
		refreshes, hubDelta, float64(hubDelta)/float64(refreshes))

	// ---- C 相：失效惰性刷新（契约 §6 跨天/失效语义）----
	// 断言相对 Snapshot 基线：首刷必须超出基线（权威刷新确实发生），
	// 后续刷新不得超过基线（缓存重新稳定，无持续 miss）。
	todayCache.Invalidate()
	cBefore := db.QueryCount()
	desktop.updateTooltip() // 失效后首刷：必须走权威刷新（hub.Today → aggregateToday）
	cFirst := db.QueryCount() - cBefore
	for i := 0; i < refreshes-1; i++ {
		desktop.updateTooltip()
	}
	cRest := db.QueryCount() - cBefore - cFirst
	t.Logf("C相 Invalidate 后首刷 %d 条（权威刷新），随后 %d 次净增 %d 条（%.2f 条/刷新）",
		cFirst, refreshes-1, cRest, float64(cRest)/float64(refreshes-1))
	snapSingle := int64(snapPerRefresh) // 基线为整数语句数（本替身形态下恒整）
	if cFirst <= snapSingle {
		t.Errorf("C相: Invalidate 后首次刷新未超出 Snapshot 基线（首刷 %d 条 ≤ 基线 %d 条/次）——"+
			"失效语义失效（跨天后托盘将读到旧一天的统计）", cFirst, snapSingle)
	}
	cRestPerRefresh := float64(cRest) / float64(refreshes-1)
	if cRestPerRefresh > snapPerRefresh+0.01 {
		t.Errorf("C相: 失效刷新后缓存未稳定——首刷之后 %.2f 条/刷新 > Snapshot 基线 %.2f 条/刷新"+
			"（惰性刷新结果未回写，或每刷仍持续打 DB）", cRestPerRefresh, snapPerRefresh)
	}

	// ---- 契约断言：A 相零 DB ----
	if trayDelta != 0 {
		t.Errorf("托盘读取路径非零 DB：A 相 %d 次刷新产生 %d 条语句（%.1f 条/刷新）；"+
			"Snapshot 基线 %.1f 条/次，B 相 hub 全路径 %.1f 条/刷新。"+
			"v1.0.4 基线约 2 条/刷新（hub.Today → aggregateToday）；契约 §6 目标 A 相 = 0。"+
			"A≈B 的典型成因：TodayCache 未生效（Get 未命中/未接线/日键不符）；"+
			"基线>0 则另查 hub.Snapshot 是否改为委托采集器。",
			refreshes, trayDelta, perRefresh, snapPerRefresh, float64(hubDelta)/float64(refreshes))
	}
}

// todayStatsOf 从 DB 读今日统计（模拟 usageevent 提交侧将事件 today 交给
// SetTodaySink 的值——与权威 aggregateToday 同源同口径）。
func todayStatsOf(t *testing.T, db *storage.DB) model.TodayStats {
	t.Helper()
	row, err := db.DailyRow(time.Now().Format("2006-01-02"))
	if err != nil {
		t.Fatalf("读取今日 daily_usage 行失败（种子数据缺失？）: %v", err)
	}
	return model.TodayStats{
		TotalTokens:  row.TotalTokens,
		InputTokens:  row.InputTokens,
		OutputTokens: row.OutputTokens,
		CachedTokens: row.CachedTokens,
		RequestCount: row.Requests,
	}
}
