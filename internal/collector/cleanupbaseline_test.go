// cleanupbaseline_test.go — CollectorHub 的 CleanupBaseline 转发
// （v1.0.1 契约 §3）：采集器实现可选接口时转发，未实现（mock 形态）时
// 返回 ok=false，处理器据此回退 EngineCumulative。
package collector

import (
	"context"
	"testing"
	"time"

	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// stubCollector 实现 Collector 全接口；是否实现 CleanupBaseline 由
// baselineCollector / stubNoBaseline 两个变体类型区分。
type stubCollector struct{}

func (s *stubCollector) Name() string                                           { return "stub" }
func (s *stubCollector) Start(context.Context)                                  {}
func (s *stubCollector) Stop()                                                  {}
func (s *stubCollector) Tick(time.Time) []Event                                 { return nil }
func (s *stubCollector) Snapshot() Snapshot                                     { return Snapshot{} }
func (s *stubCollector) EngineStatus() model.EngineStatus                       { return model.EngineStatus{} }
func (s *stubCollector) RequestList() []model.RequestInfo                       { return nil }
func (s *stubCollector) SystemStatus() *model.SystemStatus                      { return nil }
func (s *stubCollector) LiveState() model.LiveState                             { return model.LiveState{} }
func (s *stubCollector) Today() model.TodayStats                                { return model.TodayStats{} }
func (s *stubCollector) ThroughputWindow(time.Duration) []model.ThroughputPoint { return nil }
func (s *stubCollector) SystemHistory(string, time.Duration, int) []model.HistPoint {
	return nil
}
func (s *stubCollector) SetIntervals(Intervals) {}

// baselineCollector 在 stubCollector 之上实现 CleanupBaselineProvider。
type baselineCollector struct{ stubCollector }

func (s *baselineCollector) CleanupBaseline() (string, storage.ChannelATotals, int64, bool) {
	return "inst-cleanup", storage.ChannelATotals{Requests: 7, Prompt: 700}, 3, true
}

// stubNoBaseline 只实现 Collector（不实现 CleanupBaselineProvider）——
// mock 采集器的形状。
type stubNoBaseline struct{ stubCollector }

func TestHubCleanupBaselineForwards(t *testing.T) {
	hub := NewCollectorHub(&baselineCollector{})
	id, totals, seq, ok := hub.CleanupBaseline()
	if !ok {
		t.Fatal("CleanupBaseline ok = false，want true（采集器已实现）")
	}
	if id != "inst-cleanup" || totals.Requests != 7 || totals.Prompt != 700 || seq != 3 {
		t.Errorf("转发结果 = (%q, %+v, %d)，want (inst-cleanup, req 7/prompt 700, 3)", id, totals, seq)
	}
}

func TestHubCleanupBaselineWithoutProvider(t *testing.T) {
	hub := NewCollectorHub(&stubNoBaseline{})
	id, totals, seq, ok := hub.CleanupBaseline()
	if ok {
		t.Error("CleanupBaseline ok = true，want false（采集器未实现可选接口）")
	}
	if id != "" || !totals.IsZero() || seq != 0 {
		t.Errorf("未实现时应返回零值，got (%q, %+v, %d)", id, totals, seq)
	}
}
