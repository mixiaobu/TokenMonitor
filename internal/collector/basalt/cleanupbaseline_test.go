// cleanupbaseline_test.go — CleanupBaseline（v1.0.1 契约 §3 清理重基）
// 采集器侧测试：在线返回引擎现状（实例锚/六计数器/序号水位），
// 离线或缺引擎 seam 面 → ok=false（绝不伪造）。
package basalt

import (
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/basalt/metrics"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// 编译期证明 BasaltCollector 满足清理基线可选接口（形状即
// api.CleanupBaselineProvider，hub 转发后处理器断言即生效）。
var _ collector.CleanupBaselineProvider = (*BasaltCollector)(nil)

// ---------------------------------------------------------------------------
// ① 在线：实例锚 + 六计数器 + 序号水位
// ---------------------------------------------------------------------------

func TestCleanupBaselineOnline(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	// 先入环一条终态请求（序号水位 ≥1），再整体设定 totals（SetTotals 只改
	// 计数器、保留环）。
	fe.AddCompletedRequest(metricsRequestEntry("r_0001", 0, recentEpoch(-5), 1.0, "stop",
		100, 0, 50, 0, 50, 0))
	fe.SetTotals(300, 1300, 600, 8)
	c := New(db, metrics.NewEngine(), Options{BaseURL: fe.URL()})
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	instanceID, totals, seq, ok := c.CleanupBaseline()
	if !ok {
		t.Fatal("CleanupBaseline ok = false，want true（引擎在线且已报告 totals）")
	}
	if instanceID == "" {
		t.Error("instanceID 为空，want 非空（totals.since 已观测）")
	}
	if totals.Requests != 8 || totals.Prompt != 1300 || totals.Cached != 600 || totals.Written != 300 {
		t.Errorf("totals = %+v，want (req 8, prompt 1300, cached 600, written 300)", totals)
	}
	if seq < 1 {
		t.Errorf("seqWatermark = %d，want >= 1（已见 r_0001）", seq)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// ② 离线：ok=false
// ---------------------------------------------------------------------------

func TestCleanupBaselineOffline(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	fe.SetTotals(300, 1300, 600, 8)
	c := New(db, metrics.NewEngine(), Options{BaseURL: fe.URL()})
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	// 引擎下线：连接状态机转离线后，累计现状不可得。
	fe.SetDown(true)
	clk.Advance(16 * time.Second) // 越过退避上限，驱动重连失败
	driveUntil(t, c, clk, "engine offline", func() bool { return !c.EngineStatus().Online })

	if _, _, _, ok := c.CleanupBaseline(); ok {
		t.Error("CleanupBaseline ok = true，want false（引擎离线）")
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// ③ 引擎 seam 缺 accounting/channelA 面（测试桩）：ok=false，绝不伪造
// ---------------------------------------------------------------------------

// baselineStubEngine 只实现冻结的 engineMetrics seam（无 accountingEngine /
// channelAEngine 扩展面）——CleanupBaseline 必须据此返回 ok=false。
type baselineStubEngine struct{}

func (baselineStubEngine) OnMetrics([]byte, time.Time) ([]storage.RequestLogRow, bool, error) {
	return nil, false, nil
}
func (baselineStubEngine) OnSlots([]byte, time.Time) ([]model.RequestInfo, error) { return nil, nil }
func (baselineStubEngine) Status() model.EngineStatus                             { return model.EngineStatus{} }
func (baselineStubEngine) Live() model.LiveState                                  { return model.LiveState{} }
func (baselineStubEngine) Throughput() []model.ThroughputPoint                    { return nil }
func (baselineStubEngine) Smoothed(time.Time) (*float64, *float64)                { return nil, nil }
func (baselineStubEngine) SystemHistory(string, time.Duration, int) []model.HistPoint {
	return nil
}
func (baselineStubEngine) Reset() {}

func TestCleanupBaselineStubSeams(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	// 桩引擎经假 HTTP 服务驱动到在线（OnMetrics 接受任意 body），
	// 证明 ok=false 源于 seam 缺失而非离线。
	c := New(db, baselineStubEngine{}, Options{BaseURL: fe.URL()})
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	if _, _, _, ok := c.CleanupBaseline(); ok {
		t.Error("CleanupBaseline ok = true，want false（引擎 seam 无 accounting/channelA 面）")
	}
	assertNoPrivacyViolations(t, fe)
}
