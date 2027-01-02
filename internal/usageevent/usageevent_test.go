package usageevent

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"tokenmonitor/internal/api"
	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
)

// recordingListener 捕获发布的 usage_updated 事件。
type recordingListener struct {
	events []model.UsageUpdatedEvent
	types  []string
}

func (l *recordingListener) OnCollectorEvent(ev collector.Event) {
	l.types = append(l.types, ev.Type)
	if data, ok := ev.Data.(model.UsageUpdatedEvent); ok {
		l.events = append(l.events, data)
	}
}

// TestRevisionMonotonicFromOne：revision 从 1 起单调递增，
// CurrentRevision 与已发布事件的最大 revision 一致。
func TestRevisionMonotonicFromOne(t *testing.T) {
	n := NewNotifier()
	if got := n.CurrentRevision(); got != 0 {
		t.Fatalf("发布前 CurrentRevision = %d，want 0", got)
	}
	l := &recordingListener{}
	n.SetListener(l)
	for want := int64(1); want <= 3; want++ {
		n.Emit(UsageUpdatedFields{})
		if got := n.CurrentRevision(); got != want {
			t.Fatalf("第 %d 次发布后 CurrentRevision = %d，want %d", want, got, want)
		}
	}
	if len(l.events) != 3 {
		t.Fatalf("事件数 = %d，want 3", len(l.events))
	}
	for i, ev := range l.events {
		if l.types[i] != EventType {
			t.Errorf("事件 %d 类型 = %q，want %q", i, l.types[i], EventType)
		}
		if ev.Revision != int64(i+1) {
			t.Errorf("事件 %d revision = %d，want %d", i, ev.Revision, i+1)
		}
	}
}

// TestEmitWithoutListenerKeepsRevision：未接监听器时发布为空操作，
// 不消耗 revision（hello 基线与事件序列保持一致）。
func TestEmitWithoutListenerKeepsRevision(t *testing.T) {
	n := NewNotifier()
	n.Emit(UsageUpdatedFields{})
	n.Emit(UsageUpdatedFields{})
	if got := n.CurrentRevision(); got != 0 {
		t.Errorf("未接线时 CurrentRevision = %d，want 0", got)
	}
	l := &recordingListener{}
	n.SetListener(l)
	n.Emit(UsageUpdatedFields{})
	if got := n.CurrentRevision(); got != 1 {
		t.Errorf("接线后发布 CurrentRevision = %d，want 1", got)
	}
	// 解除接线后恢复空操作语义。
	n.SetListener(nil)
	n.Emit(UsageUpdatedFields{})
	if got := n.CurrentRevision(); got != 1 {
		t.Errorf("解除接线后 CurrentRevision = %d，want 1", got)
	}
	if len(l.events) != 1 {
		t.Errorf("事件数 = %d，want 1", len(l.events))
	}
}

// TestEmitFillsFields：Emit 自动填 revision/updated_at（提交完成时刻），
// from_revision 填为本帧 revision（单事件 from=rev，契约 v1.0.2 §2），
// 其余字段原样透传；nil 切片规范化为空数组（JSON 侧不出现 null）。
func TestEmitFillsFields(t *testing.T) {
	n := NewNotifier()
	l := &recordingListener{}
	n.SetListener(l)

	today := model.TodayStats{TotalTokens: 42, RequestCount: 1}
	before := time.Now().UnixMilli()
	n.Emit(UsageUpdatedFields{
		AffectedDates:         []string{"2026-12-30"},
		Today:                 &today,
		ChangedBuckets:        []model.UsageBucketKey{{Day: "2026-12-30", Hour: 14}},
		RequestHistoryChanged: true,
		AggregatesChanged:     true,
		Cleanup:               true,
		Completeness:          "complete",
	})
	after := time.Now().UnixMilli()

	if len(l.events) != 1 {
		t.Fatalf("事件数 = %d，want 1", len(l.events))
	}
	ev := l.events[0]
	if ev.Revision != 1 {
		t.Errorf("revision = %d，want 1", ev.Revision)
	}
	if ev.UpdatedAt < before || ev.UpdatedAt > after {
		t.Errorf("updated_at = %d，不在 [%d, %d] 内", ev.UpdatedAt, before, after)
	}
	if len(ev.AffectedDates) != 1 || ev.AffectedDates[0] != "2026-12-30" {
		t.Errorf("affected_dates = %v", ev.AffectedDates)
	}
	if ev.Today == nil || ev.Today.TotalTokens != 42 {
		t.Errorf("today = %+v", ev.Today)
	}
	if len(ev.ChangedBuckets) != 1 || ev.ChangedBuckets[0].Hour != 14 {
		t.Errorf("changed_buckets = %v", ev.ChangedBuckets)
	}
	if !ev.RequestHistoryChanged {
		t.Error("request_history_changed = false，want true")
	}
	if !ev.AggregatesChanged {
		t.Error("aggregates_changed = false，want true（透传）")
	}
	if !ev.Cleanup {
		t.Error("cleanup = false，want true（透传）")
	}
	if ev.FromRevision != ev.Revision {
		t.Errorf("from_revision = %d，want %d（单事件 from=rev）", ev.FromRevision, ev.Revision)
	}
	if ev.Completeness != "complete" {
		t.Errorf("completeness = %q，want complete", ev.Completeness)
	}
}

// TestNotifyUsageUpdatedAdaptsAPIFields：清理发布点走 api.UsageNotifier
// 适配入口——字段转换（含小时桶键）与 revision 返回。
func TestNotifyUsageUpdatedAdaptsAPIFields(t *testing.T) {
	n := NewNotifier()
	l := &recordingListener{}
	n.SetListener(l)
	rev := n.NotifyUsageUpdated(api.UsageUpdateFields{
		AffectedDates:         []string{"2026-12-30"},
		ChangedBuckets:        []api.UsageBucketKey{{Day: "2026-12-30", Hour: 9}},
		RequestHistoryChanged: true,
		AggregatesChanged:     true,
		Cleanup:               true,
		Completeness:          "partial",
	})
	if rev != 1 {
		t.Fatalf("NotifyUsageUpdated 返回 revision = %d，want 1", rev)
	}
	if len(l.events) != 1 {
		t.Fatalf("事件数 = %d，want 1", len(l.events))
	}
	ev := l.events[0]
	if ev.Revision != 1 || ev.Revision != rev {
		t.Errorf("事件 revision = %d，want %d", ev.Revision, rev)
	}
	if len(ev.AffectedDates) != 1 || ev.AffectedDates[0] != "2026-12-30" {
		t.Errorf("affected_dates = %v", ev.AffectedDates)
	}
	if len(ev.ChangedBuckets) != 1 || ev.ChangedBuckets[0] != (model.UsageBucketKey{Day: "2026-12-30", Hour: 9}) {
		t.Errorf("changed_buckets = %v（桶键转换失败）", ev.ChangedBuckets)
	}
	if !ev.RequestHistoryChanged || ev.Completeness != "partial" {
		t.Errorf("request_history_changed/completeness = %v/%q", ev.RequestHistoryChanged, ev.Completeness)
	}
	if !ev.AggregatesChanged {
		t.Error("aggregates_changed = false，want true（api 字段转换透传）")
	}
	if !ev.Cleanup {
		t.Error("cleanup = false，want true（api 字段转换透传）")
	}
	if ev.FromRevision != ev.Revision {
		t.Errorf("from_revision = %d，want %d（单事件 from=rev）", ev.FromRevision, ev.Revision)
	}

	// 未接线 → 返回 0 且不消耗 revision。
	offline := NewNotifier()
	if got := offline.NotifyUsageUpdated(api.UsageUpdateFields{}); got != 0 {
		t.Errorf("未接线时返回 = %d，want 0", got)
	}
	if got := offline.CurrentRevision(); got != 0 {
		t.Errorf("未接线时 CurrentRevision = %d，want 0", got)
	}
}

// TestJSONShape：事件 JSON 与契约 §2 完全一致——snake_case 字段、
// 数组永不为 null、completeness 为空时省略、today 不可得时为 null。
func TestJSONShape(t *testing.T) {
	n := NewNotifier()
	l := &recordingListener{}
	n.SetListener(l)
	n.Emit(UsageUpdatedFields{})

	raw, err := json.Marshal(l.events[0])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{
		"revision", "from_revision", "updated_at", "affected_dates", "today",
		"changed_buckets", "request_history_changed", "aggregates_changed",
	} {
		if _, ok := doc[key]; !ok {
			t.Errorf("JSON 缺少字段 %q: %s", key, raw)
		}
	}
	if _, ok := doc["completeness"]; ok {
		t.Errorf("completeness 为空时应省略: %s", raw)
	}
	// cleanup omitempty：false 无意义 → 省略（v1.0.2 §2 追加裁定）。
	if _, ok := doc["cleanup"]; ok {
		t.Errorf("cleanup=false 时应省略: %s", raw)
	}
	for _, key := range []string{"affected_dates", "changed_buckets"} {
		if string(doc[key]) != "[]" {
			t.Errorf("%s = %s，want []（数组不得为 null）", key, doc[key])
		}
	}
	if string(doc["today"]) != "null" {
		t.Errorf("today = %s，want null（不可得）", doc["today"])
	}

	// cleanup=true 时必须携带（客户端按存在性消费）。
	l.events = nil
	n.Emit(UsageUpdatedFields{Cleanup: true})
	raw2, err := json.Marshal(l.events[0])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var doc2 map[string]json.RawMessage
	if err := json.Unmarshal(raw2, &doc2); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if string(doc2["cleanup"]) != "true" {
		t.Errorf("cleanup = %s，want true（清理事务必须携带）", doc2["cleanup"])
	}
}

// orderedListener 线程安全地捕获 revision 序列（并发测试专用）。
type orderedListener struct {
	mu   sync.Mutex
	revs []int64
}

func (l *orderedListener) OnCollectorEvent(ev collector.Event) {
	if data, ok := ev.Data.(model.UsageUpdatedEvent); ok {
		l.mu.Lock()
		l.revs = append(l.revs, data.Revision)
		l.mu.Unlock()
	}
}

// TestConcurrentEmitKeepsBroadcastOrder：采集器的 tick 循环与轮询循环会并发
// 排空提交队列（并发 Emit）。「取号+广播」同临界区保证监听器收到的
// revision 序列严格单调递增——否则客户端会把旧 revision 当新事件丢弃。
func TestConcurrentEmitKeepsBroadcastOrder(t *testing.T) {
	n := NewNotifier()
	l := &orderedListener{}
	n.SetListener(l)
	const goroutines, perGoroutine = 8, 50
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perGoroutine; i++ {
				n.Emit(UsageUpdatedFields{})
			}
		}()
	}
	wg.Wait()
	total := goroutines * perGoroutine
	if len(l.revs) != total {
		t.Fatalf("收到 %d 帧, want %d", len(l.revs), total)
	}
	if got := n.CurrentRevision(); got != int64(total) {
		t.Errorf("CurrentRevision = %d, want %d", got, total)
	}
	for i := 1; i < len(l.revs); i++ {
		if l.revs[i] <= l.revs[i-1] {
			t.Fatalf("广播顺序非单调: %d 出现在 %d 之后（第 %d 帧）", l.revs[i], l.revs[i-1], i)
		}
	}
	if l.revs[0] != 1 || l.revs[len(l.revs)-1] != int64(total) {
		t.Errorf("revision 范围 = [%d, %d], want [1, %d]", l.revs[0], l.revs[len(l.revs)-1], total)
	}
}

// TestTodaySinkAdoptsEventToday：接线 todaySink 后，携带 today 的发布
// 同步采纳快照（契约 §6：托盘零 DB 的提交侧更新源）。today=nil 的发布
// 不触碰 sink（不可得 ≠ 0）。
func TestTodaySinkAdoptsEventToday(t *testing.T) {
	n := NewNotifier()
	type adoption struct {
		stats        model.TodayStats
		completeness string
	}
	var got []adoption
	n.SetTodaySink(func(s model.TodayStats, c string) {
		got = append(got, adoption{stats: s, completeness: c})
	})
	l := &recordingListener{}
	n.SetListener(l)

	n.Emit(UsageUpdatedFields{Today: &model.TodayStats{TotalTokens: 100, RequestCount: 2},
		Completeness: "partial"})
	n.Emit(UsageUpdatedFields{}) // today=nil：不可得，不覆盖缓存
	if len(got) != 1 {
		t.Fatalf("sink 采纳次数 = %d, want 1（today=nil 不得触碰 sink）", len(got))
	}
	if got[0].stats.TotalTokens != 100 || got[0].stats.RequestCount != 2 {
		t.Errorf("sink 采纳值 = %+v, want TotalTokens=100 RequestCount=2", got[0].stats)
	}
	if got[0].completeness != "partial" {
		t.Errorf("sink 采纳 completeness = %q, want partial（v1.0.6 §2 概览快照）", got[0].completeness)
	}
}

// TestTodaySinkWorksWithoutListener：快照缓存更新不依赖 SSE 监听器——
// 未接 listener 时 Emit 仍采纳 sink（缓存推进与客户端数量无关），
// 且 revision 保持空操作语义。
func TestTodaySinkWorksWithoutListener(t *testing.T) {
	n := NewNotifier()
	var got []model.TodayStats
	n.SetTodaySink(func(s model.TodayStats, _ string) { got = append(got, s) })

	n.Emit(UsageUpdatedFields{Today: &model.TodayStats{TotalTokens: 7}})
	if len(got) != 1 || got[0].TotalTokens != 7 {
		t.Fatalf("无监听器时 sink = %+v, want 采纳 TotalTokens=7", got)
	}
	if rev := n.CurrentRevision(); rev != 0 {
		t.Errorf("无监听器时 CurrentRevision = %d, want 0（revision 语义不变）", rev)
	}
	// 解除 sink 接线后恢复空操作。
	n.SetTodaySink(nil)
	n.Emit(UsageUpdatedFields{Today: &model.TodayStats{TotalTokens: 8}})
	if len(got) != 1 {
		t.Errorf("解除接线后 sink 采纳次数 = %d, want 1", len(got))
	}
}
