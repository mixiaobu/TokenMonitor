// usageevent_test.go — usage_updated 发布（v1.0.1 契约 §2）采集器侧测试。
//
// 覆盖：
//   - 通道A 增量落库（OutcomeApplied）后发布：changed_buckets/affected_dates/
//     today 完整，且 today 读数发生在事务提交之后（发布顺序证明）；
//   - first_observation / no_change 无聚合变化 → 不发布；
//   - 通道B request_log 提交成功后发布：request_history_changed=true、
//     affected_dates=行所属本地日；
//   - 提交失败（事务报错）→ 不发布；
//   - 两通道同轮提交 → revision 严格单调（1、2）。
package basalt

import (
	"sync"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/basalt/metrics"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
	"tokenmonitor/internal/usageevent"
)

// usageListener 捕获 usage_updated 事件（线程安全：发布可能来自
// 手动 Tick 驱动或内部轮询循环）。
type usageListener struct {
	mu     sync.Mutex
	events []model.UsageUpdatedEvent
}

func (l *usageListener) OnCollectorEvent(ev collector.Event) {
	if ev.Type != usageevent.EventType {
		return
	}
	if data, ok := ev.Data.(model.UsageUpdatedEvent); ok {
		l.mu.Lock()
		l.events = append(l.events, data)
		l.mu.Unlock()
	}
}

func (l *usageListener) all() []model.UsageUpdatedEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]model.UsageUpdatedEvent, len(l.events))
	copy(out, l.events)
	return out
}

// waitFor 轮询直至事件数达标（提交与发布同轮但驱动节奏不定，给足期限）。
func (l *usageListener) waitFor(t *testing.T, n int) []model.UsageUpdatedEvent {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		events := l.all()
		if len(events) >= n {
			return events
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout: usage_updated 事件数 = %d，want >= %d", len(events), n)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// newUsageHarness 组装 采集器+发布器+监听器（发布器已接线）。
func newUsageHarness(t *testing.T, fe *fakeEngine, db *storage.DB) (*BasaltCollector, *usageevent.Notifier, *usageListener) {
	t.Helper()
	c := New(db, metrics.NewEngine(), Options{BaseURL: fe.URL()})
	n := usageevent.NewNotifier()
	l := &usageListener{}
	n.SetListener(l)
	c.SetUsageNotifier(n)
	return c, n, l
}

// ---------------------------------------------------------------------------
// ① 通道A：增量落库后发布，且发布发生在提交之后
// ---------------------------------------------------------------------------

func TestChannelAUsageUpdatedAfterCommit(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	fe.SetTotals(100, 500, 200, 5)
	c, n, l := newUsageHarness(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk) // first_observation：只建基线，不得发布

	if events := l.all(); len(events) != 0 {
		t.Fatalf("first_observation 后事件数 = %d，want 0（无聚合变化不发布）", len(events))
	}

	// 引擎推进 Δ(requests+3, prompt+800, reused+400, written+200) → applied。
	fe.SetTotals(300, 1300, 600, 8)
	clk.Advance(time.Second)
	driveUntil(t, c, clk, "channel-A baseline to reach 8", func() bool {
		cp, ok := channelACheckpoint(t, db)
		return ok && cp.TotalsRequestsAtCheckpoint == 8
	})

	events := l.waitFor(t, 1)
	ev := events[0]
	if ev.Revision != 1 {
		t.Errorf("revision = %d，want 1", ev.Revision)
	}
	if n.CurrentRevision() != 1 {
		t.Errorf("CurrentRevision = %d，want 1", n.CurrentRevision())
	}
	if ev.UpdatedAt <= 0 {
		t.Errorf("updated_at = %d，want >0", ev.UpdatedAt)
	}
	if ev.RequestHistoryChanged {
		t.Error("request_history_changed = true，want false（通道A 不写 request_log）")
	}
	// 通道A 提交改动了 daily_usage/usage_hourly → aggregates_changed=true
	// （v1.0.2 契约 §2）；单事件 from=rev。
	if !ev.AggregatesChanged {
		t.Error("aggregates_changed = false，want true（通道A 聚合提交）")
	}
	if ev.FromRevision != ev.Revision {
		t.Errorf("from_revision = %d，want %d（单事件 from=rev）", ev.FromRevision, ev.Revision)
	}
	today := channelAToday(clk)
	if len(ev.AffectedDates) != 1 || ev.AffectedDates[0] != today {
		t.Errorf("affected_dates = %v，want [%s]", ev.AffectedDates, today)
	}
	if len(ev.ChangedBuckets) != 1 || ev.ChangedBuckets[0].Day != today ||
		ev.ChangedBuckets[0].Hour < 0 || ev.ChangedBuckets[0].Hour > 23 {
		t.Errorf("changed_buckets = %v，want 1 个 %s 的小时桶", ev.ChangedBuckets, today)
	}
	// today 必须反映已提交的增量（读数在提交之后 → 发布顺序证明）。
	if ev.Today == nil {
		t.Fatal("today = null，want 非空（提交后的今日统计）")
	}
	if ev.Today.RequestCount != 3 || ev.Today.TotalTokens != 1000 {
		t.Errorf("today = %+v，want (requests 3, total 1000)（提交后的增量）", *ev.Today)
	}
	if ev.Completeness == "" {
		t.Error("completeness 为空，want 非空（今日 daily_usage 行存在）")
	}

	// 幂等重放（no_change）不得再发布。
	for i := 0; i < 3; i++ {
		clk.Advance(time.Second)
		tick(t, c, clk.Now())
	}
	if events := l.all(); len(events) != 1 {
		t.Errorf("重放后事件数 = %d，want 1（no_change 不发布）", len(events))
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// ② 通道B：request_log 提交成功后发布
// ---------------------------------------------------------------------------

func TestChannelBUsageUpdatedRequestHistory(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	// 一条终态请求：/api/monitor 不可用（默认 404）→ 回退 requests[] 行源。
	fe.AddCompletedRequest(metricsRequestEntry("r_0001", 0, recentEpoch(-5), 1.0, "stop",
		100, 0, 50, 0, 50, 0))
	c, _, l := newUsageHarness(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	rows := driveUntilRows(t, c, clk, db, 1)
	events := l.waitFor(t, 1)
	ev := events[0]

	if ev.Revision != 1 {
		t.Errorf("revision = %d，want 1", ev.Revision)
	}
	if !ev.RequestHistoryChanged {
		t.Error("request_history_changed = false，want true（request_log 已提交）")
	}
	// 通道B 仅明细提交（不写 daily_usage/usage_hourly）→ aggregates_changed=false
	// （v1.0.2 契约 §2）；单事件 from=rev。
	if ev.AggregatesChanged {
		t.Error("aggregates_changed = true，want false（通道B 仅明细提交）")
	}
	if ev.FromRevision != ev.Revision {
		t.Errorf("from_revision = %d，want %d（单事件 from=rev）", ev.FromRevision, ev.Revision)
	}
	if len(ev.ChangedBuckets) != 0 {
		t.Errorf("changed_buckets = %v，want 空（通道B 不写小时桶）", ev.ChangedBuckets)
	}
	// affected_dates = 请求所属本地日（以落库行的 started_at 为准）。
	wantDay := time.UnixMilli(rows[0].StartedAt).Format("2006-01-02")
	if len(ev.AffectedDates) != 1 || ev.AffectedDates[0] != wantDay {
		t.Errorf("affected_dates = %v，want [%s]", ev.AffectedDates, wantDay)
	}
	// today 反映已提交的明细行（通道B 回退聚合路径）。
	if ev.Today == nil || ev.Today.RequestCount != 1 {
		t.Fatalf("today = %+v，want request_count=1", ev.Today)
	}
	// 同一条请求不会重复提交 → 不再发布。
	for i := 0; i < 3; i++ {
		clk.Advance(time.Second)
		tick(t, c, clk.Now())
	}
	if events := l.all(); len(events) != 1 {
		t.Errorf("重放后事件数 = %d，want 1（去重后无新提交）", len(events))
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// ③ 提交失败（事务报错）→ 不发布
// ---------------------------------------------------------------------------

func TestCommitFailureDoesNotEmit(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	fe.SetTotals(100, 500, 200, 5)
	c, n, l := newUsageHarness(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	fe.SetTotals(300, 1300, 600, 8)
	clk.Advance(time.Second)
	driveUntil(t, c, clk, "channel-A baseline to reach 8", func() bool {
		cp, ok := channelACheckpoint(t, db)
		return ok && cp.TotalsRequestsAtCheckpoint == 8
	})
	l.waitFor(t, 1) // 第一次提交成功 → 1 个事件

	// 换上一个已关闭的库：ApplyChannelADelta 的事务必然失败（回滚），
	// 失败不得发布。
	broken, err := storage.Open(t.TempDir() + "/broken.db")
	if err != nil {
		t.Fatalf("open broken db: %v", err)
	}
	if err := broken.Close(); err != nil {
		t.Fatalf("close broken db: %v", err)
	}
	c.mu.Lock()
	c.db = broken
	c.mu.Unlock()

	fe.SetTotals(500, 2100, 900, 11)
	clk.Advance(time.Second)
	for i := 0; i < 5; i++ {
		tick(t, c, clk.Now())
	}
	// 给发布器一个排空窗口：若失败路径误排队，事件会在这里出现。
	time.Sleep(300 * time.Millisecond)
	for i := 0; i < 3; i++ {
		clk.Advance(time.Second)
		tick(t, c, clk.Now())
	}

	if events := l.all(); len(events) != 1 {
		t.Errorf("提交失败后事件数 = %d，want 1（回滚不发布）", len(events))
	}
	if n.CurrentRevision() != 1 {
		t.Errorf("CurrentRevision = %d，want 1（失败不消耗 revision）", n.CurrentRevision())
	}
	// 失败确实发生了（通道A 记录了错误），证明测试驱动到了失败路径。
	st := channelAStatusOf(t, c)
	if st.LastError == nil {
		t.Error("LastError = nil，want 非空（事务失败应被记录）")
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// ④ 两通道同轮提交：revision 严格单调
// ---------------------------------------------------------------------------

func TestBothChannelsRevisionMonotonic(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	fe.SetTotals(100, 500, 200, 5)
	c, n, l := newUsageHarness(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk) // 通道A 首观测基线

	// 同一轮：引擎推进（通道A applied）+ 新终态请求（通道B 提交）。
	fe.SetTotals(300, 1300, 600, 8)
	fe.AddCompletedRequest(metricsRequestEntry("r_0001", 0, recentEpoch(-5), 1.0, "stop",
		100, 0, 50, 0, 50, 0))
	clk.Advance(time.Second)
	driveUntilRows(t, c, clk, db, 1)
	events := l.waitFor(t, 2)

	revs := map[int64]bool{}
	for _, ev := range events {
		if revs[ev.Revision] {
			t.Errorf("revision %d 重复", ev.Revision)
		}
		revs[ev.Revision] = true
	}
	if len(events) != 2 || !revs[1] || !revs[2] {
		t.Fatalf("事件 = %d 个，revision 集合 = %v，want 恰为 {1,2}", len(events), revs)
	}
	var chA, chB int
	for _, ev := range events {
		if ev.RequestHistoryChanged {
			chB++
			if len(ev.ChangedBuckets) != 0 {
				t.Errorf("通道B 事件 changed_buckets = %v，want 空", ev.ChangedBuckets)
			}
		} else {
			chA++
			if len(ev.ChangedBuckets) == 0 {
				t.Error("通道A 事件 changed_buckets 为空，want 本次落库的小时桶")
			}
		}
	}
	if chA != 1 || chB != 1 {
		t.Errorf("通道A 事件 = %d，通道B 事件 = %d，want 各 1", chA, chB)
	}
	if n.CurrentRevision() != 2 {
		t.Errorf("CurrentRevision = %d，want 2", n.CurrentRevision())
	}
	assertNoPrivacyViolations(t, fe)
}
