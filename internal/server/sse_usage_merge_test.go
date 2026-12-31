// v1.0.2 契约 §2：usage_updated 的服务端合并帧负载合并 + hello server_today。
//
// 覆盖：
//   - mergeUsageUpdated 纯函数规则（并集/全量粘滞/OR/最新值/去重）；
//   - from_revision 覆盖语义（单事件 from=rev；连续延展；缺口重置不伪装）；
//   - aggregates_changed 合并取 OR（v1.0.2 §2）；
//   - cleanup 标志直通透传 + 合并取 OR（v1.0.2 §2 追加裁定）；
//   - 慢客户端丢帧后 from_revision 暴露真缺口；
//   - Shutdown 清化合并槽（含新字段随结构体一并丢弃）；
//   - 线上帧语义：首帧直通 + 窗口内帧合并为一帧（101–104 日期不丢）；
//   - 全量失效粘滞（任一帧空数组 → 合并结果保持空数组）；
//   - hello 帧携带 server_today（主机本地 YYYY-MM-DD，与 server_time 同源）。
package server

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
)

// usageEventOf 解析 usage_updated 帧负载。
func usageEventOf(t *testing.T, frame [2]string) model.UsageUpdatedEvent {
	t.Helper()
	if frame[0] != "usage_updated" {
		t.Fatalf("frame = %q，want usage_updated", frame[0])
	}
	var ev model.UsageUpdatedEvent
	if err := json.Unmarshal([]byte(frame[1]), &ev); err != nil {
		t.Fatalf("解析 usage_updated 帧失败: %v (%s)", err, frame[1])
	}
	return ev
}

// TestMergeUsageUpdatedRules：mergeUsageUpdated 的契约 §2 规则白盒验证——
// affected_dates 并集去重升序、空数组=全量粘滞（双向）、changed_buckets
// 并集去重、request_history_changed 取或、today/completeness/revision/
// updated_at 取最新。
func TestMergeUsageUpdatedRules(t *testing.T) {
	today := model.TodayStats{TotalTokens: 7}
	other := model.TodayStats{TotalTokens: 9}

	// 并集去重 + 升序（输入乱序/含重复也必须得到确定结果）。
	pending := model.UsageUpdatedEvent{AffectedDates: []string{"2026-01-02", "2026-01-02"}}
	next := model.UsageUpdatedEvent{AffectedDates: []string{"2026-01-03", "2026-01-01"}, Today: &today}
	mergeUsageUpdated(&pending, next)
	if want := []string{"2026-01-01", "2026-01-02", "2026-01-03"}; !reflect.DeepEqual(pending.AffectedDates, want) {
		t.Errorf("affected_dates = %v，want %v（并集去重升序）", pending.AffectedDates, want)
	}

	// 全量粘滞：任一方向出现空数组 → 结果保持空数组，后续具体日期不得降级。
	pending.AffectedDates = []string{"2026-01-05"}
	mergeUsageUpdated(&pending, model.UsageUpdatedEvent{AffectedDates: []string{}})
	if len(pending.AffectedDates) != 0 {
		t.Errorf("空数组帧合入后 affected_dates = %v，want []（全量失效）", pending.AffectedDates)
	}
	mergeUsageUpdated(&pending, model.UsageUpdatedEvent{AffectedDates: []string{"2026-01-06"}})
	if len(pending.AffectedDates) != 0 {
		t.Errorf("全量失效被具体日期降级: %v，want []", pending.AffectedDates)
	}
	// 反方向：pending 为空 + next 具体 → 仍全量。
	pending.AffectedDates = []string{}
	mergeUsageUpdated(&pending, model.UsageUpdatedEvent{AffectedDates: []string{"2026-01-07"}})
	if len(pending.AffectedDates) != 0 {
		t.Errorf("pending 全量 + next 具体 = %v，want []", pending.AffectedDates)
	}

	// changed_buckets 并集去重。
	pending.ChangedBuckets = []model.UsageBucketKey{{Day: "2026-01-02", Hour: 3}, {Day: "2026-01-02", Hour: 3}}
	mergeUsageUpdated(&pending, model.UsageUpdatedEvent{
		ChangedBuckets: []model.UsageBucketKey{{Day: "2026-01-02", Hour: 3}, {Day: "2026-01-02", Hour: 4}},
	})
	wantBuckets := []model.UsageBucketKey{{Day: "2026-01-02", Hour: 3}, {Day: "2026-01-02", Hour: 4}}
	if !reflect.DeepEqual(pending.ChangedBuckets, wantBuckets) {
		t.Errorf("changed_buckets = %v，want %v（并集去重）", pending.ChangedBuckets, wantBuckets)
	}

	// request_history_changed 取或。
	pending.RequestHistoryChanged = false
	mergeUsageUpdated(&pending, model.UsageUpdatedEvent{RequestHistoryChanged: true})
	if !pending.RequestHistoryChanged {
		t.Error("request_history_changed: false OR true = false，want true")
	}
	pending.RequestHistoryChanged = true
	mergeUsageUpdated(&pending, model.UsageUpdatedEvent{RequestHistoryChanged: false})
	if !pending.RequestHistoryChanged {
		t.Error("request_history_changed: true OR false = false，want true")
	}
	pending.RequestHistoryChanged = false
	mergeUsageUpdated(&pending, model.UsageUpdatedEvent{})
	if pending.RequestHistoryChanged {
		t.Error("request_history_changed: false OR false = true，want false")
	}

	// today/completeness/revision/updated_at 取最新（next 胜）。
	pending.Today = &other
	pending.Completeness = "partial"
	pending.Revision = 101
	pending.UpdatedAt = 1001
	mergeUsageUpdated(&pending, model.UsageUpdatedEvent{
		Today: &today, Completeness: "complete", Revision: 104, UpdatedAt: 1004,
	})
	if pending.Today == nil || pending.Today.TotalTokens != 7 {
		t.Errorf("today = %+v，want 最新帧的 TotalTokens=7", pending.Today)
	}
	if pending.Completeness != "complete" || pending.Revision != 104 || pending.UpdatedAt != 1004 {
		t.Errorf("标量字段未取最新: completeness=%q rev=%d updated_at=%d",
			pending.Completeness, pending.Revision, pending.UpdatedAt)
	}
}

// TestUsageUpdatedMergeOverWire：线上语义——首帧直通，窗口内的后续帧合并为
// 一帧：被合并帧（102–104）的 affected_dates/changed_buckets 全部保留
// （v1.0.1 的「最新帧覆盖」会丢 102/103 的日期），request_history_changed
// 取或，标量字段取最新（104）。
func TestUsageUpdatedMergeOverWire(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	if frames := readFrames(t, br, 2, 5*time.Second); len(frames) < 2 {
		t.Fatalf("got %d frames, want hello+snapshot", len(frames))
	}

	today1 := model.TodayStats{TotalTokens: 1}
	today4 := model.TodayStats{TotalTokens: 4}
	emit := func(ev model.UsageUpdatedEvent) {
		hub.OnCollectorEvent(collector.Event{Type: "usage_updated", Data: ev})
	}
	// 101 直通；102–104 落入同一 250ms 窗口合并。103 与 102 共享日期与
	// 小时桶（去重验证）；103 带 request_history_changed（OR 验证）。
	emit(model.UsageUpdatedEvent{Revision: 101, UpdatedAt: 1001,
		AffectedDates: []string{"2026-01-01"}, ChangedBuckets: []model.UsageBucketKey{{Day: "2026-01-01", Hour: 1}},
		Today: &today1, Completeness: "partial"})
	emit(model.UsageUpdatedEvent{Revision: 102, UpdatedAt: 1002,
		AffectedDates: []string{"2026-01-02"}, ChangedBuckets: []model.UsageBucketKey{{Day: "2026-01-02", Hour: 2}},
		Completeness: "partial"})
	emit(model.UsageUpdatedEvent{Revision: 103, UpdatedAt: 1003,
		AffectedDates:         []string{"2026-01-02", "2026-01-03"},
		ChangedBuckets:        []model.UsageBucketKey{{Day: "2026-01-02", Hour: 2}, {Day: "2026-01-03", Hour: 3}},
		RequestHistoryChanged: true, Completeness: "complete"})
	emit(model.UsageUpdatedEvent{Revision: 104, UpdatedAt: 1004,
		AffectedDates: []string{"2026-01-04"}, ChangedBuckets: []model.UsageBucketKey{{Day: "2026-01-04", Hour: 4}},
		Today: &today4, Completeness: "complete"})

	frames := readFrames(t, br, 2, 3*time.Second)
	if len(frames) != 2 {
		t.Fatalf("帧数 = %d，want 2（直通首帧 + 合并后的最终帧）", len(frames))
	}
	// 首帧：101 原样直通。
	first := usageEventOf(t, frames[0])
	if first.Revision != 101 || len(first.AffectedDates) != 1 || first.AffectedDates[0] != "2026-01-01" {
		t.Errorf("直通帧 = %+v，want rev 101 + [2026-01-01]", first)
	}
	// 合并帧：102–104 的并集，去重，升序。
	merged := usageEventOf(t, frames[1])
	wantDates := []string{"2026-01-02", "2026-01-03", "2026-01-04"}
	if !reflect.DeepEqual(merged.AffectedDates, wantDates) {
		t.Errorf("合并帧 affected_dates = %v，want %v（被合并帧的日期不得丢失）", merged.AffectedDates, wantDates)
	}
	wantBuckets := []model.UsageBucketKey{
		{Day: "2026-01-02", Hour: 2}, {Day: "2026-01-03", Hour: 3}, {Day: "2026-01-04", Hour: 4},
	}
	if !reflect.DeepEqual(merged.ChangedBuckets, wantBuckets) {
		t.Errorf("合并帧 changed_buckets = %v，want %v（并集去重）", merged.ChangedBuckets, wantBuckets)
	}
	if !merged.RequestHistoryChanged {
		t.Error("合并帧 request_history_changed = false，want true（103 的 OR）")
	}
	if merged.Revision != 104 || merged.UpdatedAt != 1004 {
		t.Errorf("合并帧 revision/updated_at = %d/%d，want 104/1004（取最新）", merged.Revision, merged.UpdatedAt)
	}
	if merged.Today == nil || merged.Today.TotalTokens != 4 {
		t.Errorf("合并帧 today = %+v，want 最新帧（TotalTokens=4）", merged.Today)
	}
	if merged.Completeness != "complete" {
		t.Errorf("合并帧 completeness = %q，want complete（取最新）", merged.Completeness)
	}
	// 合并后不再有待发帧。
	if frames := readFrames(t, br, 2, 300*time.Millisecond); len(frames) != 0 {
		t.Errorf("多余帧: %v", frames)
	}
}

// TestUsageUpdatedMergeFullInvalidationStickyOverWire：全量失效粘滞的线上
// 语义——窗口内任一帧 affected_dates 为空数组（=全量失效，如 all 清理），
// 合并帧保持空数组；其后到达的具体日期帧不得把它降级。
func TestUsageUpdatedMergeFullInvalidationStickyOverWire(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	if frames := readFrames(t, br, 2, 5*time.Second); len(frames) < 2 {
		t.Fatalf("got %d frames, want hello+snapshot", len(frames))
	}

	emit := func(ev model.UsageUpdatedEvent) {
		hub.OnCollectorEvent(collector.Event{Type: "usage_updated", Data: ev})
	}
	// 101 直通（具体日期）；102 全量（空数组）；103 具体日期——不得降级 102。
	emit(model.UsageUpdatedEvent{Revision: 101, AffectedDates: []string{"2026-01-01"}})
	emit(model.UsageUpdatedEvent{Revision: 102, AffectedDates: []string{}})
	emit(model.UsageUpdatedEvent{Revision: 103, AffectedDates: []string{"2026-01-03"}})

	frames := readFrames(t, br, 2, 3*time.Second)
	if len(frames) != 2 {
		t.Fatalf("帧数 = %d，want 2", len(frames))
	}
	merged := usageEventOf(t, frames[1])
	if len(merged.AffectedDates) != 0 {
		t.Errorf("合并帧 affected_dates = %v，want []（全量失效粘滞，103 不得降级）", merged.AffectedDates)
	}
	if merged.Revision != 103 {
		t.Errorf("合并帧 revision = %d，want 103（取最新）", merged.Revision)
	}
	// 线上 JSON 必须是 [] 而非 null（前端按「空数组=全量」判定）。
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(frames[1][1]), &doc); err != nil {
		t.Fatalf("解析: %v", err)
	}
	if string(doc["affected_dates"]) != "[]" {
		t.Errorf("affected_dates JSON = %s，want []", doc["affected_dates"])
	}
}

// TestPassthroughDrainsPendingSlotFirst：直通路径必须先清空已有待合并槽、
// 再广播自己的帧。槽内帧比直通帧旧：若留待自身窗口到期才送达，会造成
// 类型内乱序（旧帧后到），且流停止后留下滞后于直通帧的过期尾帧
// （F 的流停止后尾延迟观测：末帧 rev 落后 1）。
//
// 白盒推进窗口锚点（lastEmit 推回过去）确定性地制造「带槽直通」，
// 不依赖 sleep 与 250ms 边界的竞态。
func TestPassthroughDrainsPendingSlotFirst(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	if frames := readFrames(t, br, 2, 5*time.Second); len(frames) < 2 {
		t.Fatalf("got %d frames, want hello+snapshot", len(frames))
	}

	// usage_updated 路径：rev1 直通、rev2 入合并槽、rev3 直通（锚点推回）
	// → 送达顺序必须为 rev1, rev2, rev3，且无残留尾帧。
	hub.OnCollectorEvent(collector.Event{Type: "usage_updated", Data: model.UsageUpdatedEvent{Revision: 1}})
	hub.OnCollectorEvent(collector.Event{Type: "usage_updated", Data: model.UsageUpdatedEvent{
		Revision: 2, AffectedDates: []string{"2026-01-02"},
	}})
	hub.mu.Lock()
	hub.lastEmit["usage_updated"] = time.Now().Add(-time.Second)
	hub.mu.Unlock()
	hub.OnCollectorEvent(collector.Event{Type: "usage_updated", Data: model.UsageUpdatedEvent{Revision: 3}})

	frames := readFrames(t, br, 3, 3*time.Second)
	if len(frames) != 3 {
		t.Fatalf("帧数 = %d，want 3（rev1 直通 + rev2 槽排空 + rev3 直通）: %v", len(frames), frames)
	}
	for i, want := range []int64{1, 2, 3} {
		if got := usageEventOf(t, frames[i]).Revision; got != want {
			t.Errorf("第 %d 帧 revision = %d，want %d（槽内旧帧必须先于直通帧送达）", i, got, want)
		}
	}
	// 槽已被直通排空：300ms 内不得再有任何尾帧。
	if frames := readFrames(t, br, 2, 300*time.Millisecond); len(frames) != 0 {
		t.Errorf("直通排空后残留尾帧: %v", frames)
	}

	// engine（通用路径）：同一语义——v1 直通、v2 入槽、v3 直通排空。
	emitEngine := func(name string) {
		hub.OnCollectorEvent(collector.Event{Type: "engine", Data: model.EngineStatus{Online: true, Name: name}})
	}
	emitEngine("v1")
	emitEngine("v2")
	hub.mu.Lock()
	hub.lastEmit["engine"] = time.Now().Add(-time.Second)
	hub.mu.Unlock()
	emitEngine("v3")

	frames = readFrames(t, br, 3, 3*time.Second)
	if len(frames) != 3 {
		t.Fatalf("engine 帧数 = %d，want 3: %v", len(frames), frames)
	}
	for i, want := range []string{"v1", "v2", "v3"} {
		if !strings.Contains(frames[i][1], `"name":"`+want+`"`) {
			t.Errorf("engine 第 %d 帧 = %s，want name=%s（槽内旧帧必须先于直通帧送达）", i, frames[i][1], want)
		}
	}
}

// TestSSEHelloCarriesServerToday：hello 帧携带 server_today（契约 §4，B 侧）
// ——主机本地时区 YYYY-MM-DD，与 server_time 同一时刻渲染。C 在 /health 提供
// 同名字段，两处语义一致。
func TestSSEHelloCarriesServerToday(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()
	before := time.Now()
	resp, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()
	after := time.Now()

	frames := readFrames(t, bufio.NewReader(resp.Body), 1, 5*time.Second)
	if len(frames) == 0 || frames[0][0] != "hello" {
		t.Fatalf("首帧 = %v，want hello", frames)
	}
	var hello map[string]any
	if err := json.Unmarshal([]byte(frames[0][1]), &hello); err != nil {
		t.Fatalf("解析 hello: %v", err)
	}
	got, ok := hello["server_today"].(string)
	if !ok {
		t.Fatalf("hello 缺少 server_today: %s", frames[0][1])
	}
	// 跨午夜竞态容忍：取值落在 [before, after] 的日期之一即正确。
	if got != before.Format("2006-01-02") && got != after.Format("2006-01-02") {
		t.Errorf("server_today = %q，want %q 或 %q",
			got, before.Format("2006-01-02"), after.Format("2006-01-02"))
	}
	// 与 server_time 同源：同一 hello 内两字段不得来自不同日历日。
	serverTimeMS, ok := hello["server_time"].(float64)
	if !ok {
		t.Fatalf("hello 缺少 server_time: %s", frames[0][1])
	}
	if day := time.UnixMilli(int64(serverTimeMS)).Format("2006-01-02"); day != got {
		t.Errorf("server_time 的日历日 %q ≠ server_today %q（必须同源）", day, got)
	}
}

// ---------------------------------------------------------------------------
// from_revision 覆盖语义 + aggregates_changed（v1.0.2 契约 §2）
// ---------------------------------------------------------------------------

// TestMergeUsageUpdatedFromRevisionAndAggregates：mergeUsageUpdated 的
// from_revision / aggregates_changed 规则白盒验证——
//   - next.Revision == 当前+1 → 覆盖延展（coveredFrom 不变）；
//   - 否则（真实缺口）→ coveredFrom 重置为 next.Revision，缺口不伪装连续；
//   - aggregates_changed 取 OR（双向任一为真即真）。
func TestMergeUsageUpdatedFromRevisionAndAggregates(t *testing.T) {
	// 连续延展：coveredFrom 保持首帧起点。
	pending := model.UsageUpdatedEvent{Revision: 5, FromRevision: 5}
	mergeUsageUpdated(&pending, model.UsageUpdatedEvent{Revision: 6, FromRevision: 6})
	if pending.FromRevision != 5 || pending.Revision != 6 {
		t.Errorf("连续合并 from/rev = %d/%d，want 5/6（延展，coveredFrom 不变）",
			pending.FromRevision, pending.Revision)
	}

	// 真实缺口（跳过 7、8）：coveredFrom 重置为新帧，不用 min/max 伪装连续。
	mergeUsageUpdated(&pending, model.UsageUpdatedEvent{Revision: 9, FromRevision: 9})
	if pending.FromRevision != 9 || pending.Revision != 9 {
		t.Errorf("缺口合并 from/rev = %d/%d，want 9/9（覆盖起点重置，缺口不伪装）",
			pending.FromRevision, pending.Revision)
	}

	// aggregates_changed 取 OR：先 B（false）后 A（true）与反向都必须为真；
	// 全 false 才为 false。
	pending.AggregatesChanged = false
	mergeUsageUpdated(&pending, model.UsageUpdatedEvent{Revision: 10, AggregatesChanged: true})
	if !pending.AggregatesChanged {
		t.Error("aggregates_changed: false OR true = false，want true（窗口内任一帧改聚合即真）")
	}
	mergeUsageUpdated(&pending, model.UsageUpdatedEvent{Revision: 11, AggregatesChanged: false})
	if !pending.AggregatesChanged {
		t.Error("aggregates_changed: true OR false = false，want true（先 A 后 B 不得丢失聚合变化）")
	}
	pending.AggregatesChanged = false
	mergeUsageUpdated(&pending, model.UsageUpdatedEvent{Revision: 12, AggregatesChanged: false})
	if pending.AggregatesChanged {
		t.Error("aggregates_changed: false OR false = true，want false")
	}
}

// TestUsageUpdatedFromRevisionOverWire：线上 from_revision 语义——直通帧
// from=rev；窗口内连续帧合并为一帧，from=首帧（覆盖起点）、rev=最新；
// aggregates_changed 取 OR（窗口内先 false 后 true → 合并帧 true）。
func TestUsageUpdatedFromRevisionOverWire(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	if frames := readFrames(t, br, 2, 5*time.Second); len(frames) < 2 {
		t.Fatalf("got %d frames, want hello+snapshot", len(frames))
	}

	emit := func(ev model.UsageUpdatedEvent) {
		hub.OnCollectorEvent(collector.Event{Type: "usage_updated", Data: ev})
	}
	// 101 直通；102–104 连续落入同一窗口合并。102 仅明细（aggregates
	// false）、103 改聚合（true）、104 仅明细（false）→ 合并帧必须为 true。
	// 101 直通带 cleanup=true（直通原样透传）；104 带 cleanup=true（槽内
	// false | true → 合并帧 cleanup OR 为 true）。
	emit(model.UsageUpdatedEvent{Revision: 101, FromRevision: 101, UpdatedAt: 1001,
		AffectedDates: []string{"2026-01-01"}, AggregatesChanged: true, Cleanup: true})
	emit(model.UsageUpdatedEvent{Revision: 102, FromRevision: 102, UpdatedAt: 1002,
		AffectedDates: []string{"2026-01-02"}, AggregatesChanged: false})
	emit(model.UsageUpdatedEvent{Revision: 103, FromRevision: 103, UpdatedAt: 1003,
		AffectedDates: []string{"2026-01-03"}, AggregatesChanged: true})
	emit(model.UsageUpdatedEvent{Revision: 104, FromRevision: 104, UpdatedAt: 1004,
		AffectedDates: []string{"2026-01-04"}, AggregatesChanged: false, Cleanup: true})

	frames := readFrames(t, br, 2, 3*time.Second)
	if len(frames) != 2 {
		t.Fatalf("帧数 = %d，want 2（直通首帧 + 合并帧）", len(frames))
	}
	// 直通帧：from=rev（单事件覆盖即自身）。
	first := usageEventOf(t, frames[0])
	if first.Revision != 101 || first.FromRevision != 101 {
		t.Errorf("直通帧 rev/from = %d/%d，want 101/101", first.Revision, first.FromRevision)
	}
	if !first.Cleanup {
		t.Error("直通帧 cleanup = false，want true（单事件原样透传）")
	}
	// 合并帧：from=覆盖起点（首合并帧 102）、rev=最新（104）；
	// aggregates_changed=OR（102 false | 103 true | 104 false → true）。
	merged := usageEventOf(t, frames[1])
	if merged.FromRevision != 102 || merged.Revision != 104 {
		t.Errorf("合并帧 from/rev = %d/%d，want 102/104（连续覆盖：from=首帧、rev=最新）",
			merged.FromRevision, merged.Revision)
	}
	if !merged.AggregatesChanged {
		t.Error("合并帧 aggregates_changed = false，want true（窗口内 103 改过聚合，OR）")
	}
	if !merged.Cleanup {
		t.Error("合并帧 cleanup = false，want true（窗口内 104 是清理事务，OR）")
	}
	// 线上 JSON 必须携带两字段（前端按存在性消费）。
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(frames[1][1]), &doc); err != nil {
		t.Fatalf("解析: %v", err)
	}
	for _, key := range []string{"from_revision", "aggregates_changed", "cleanup"} {
		if _, ok := doc[key]; !ok {
			t.Errorf("JSON 缺少字段 %q: %s", key, frames[1][1])
		}
	}
}

// TestMergeUsageUpdatedCleanupOR：cleanup 标志的合并 OR（与
// aggregates_changed 同策略，v1.0.2 §2 追加裁定）——窗口内任一帧来自
// 清理事务，合并帧即 cleanup=true；双向任一为真即真，全 false 才 false。
func TestMergeUsageUpdatedCleanupOR(t *testing.T) {
	pending := model.UsageUpdatedEvent{Revision: 5, FromRevision: 5}
	// 先普通后清理 → true。
	mergeUsageUpdated(&pending, model.UsageUpdatedEvent{Revision: 6, Cleanup: true})
	if !pending.Cleanup {
		t.Error("cleanup: false OR true = false，want true（窗口内有清理事务即真）")
	}
	// 先清理后普通 → 仍 true（最新值策略会误报 false）。
	pending.Cleanup = true
	mergeUsageUpdated(&pending, model.UsageUpdatedEvent{Revision: 7, Cleanup: false})
	if !pending.Cleanup {
		t.Error("cleanup: true OR false = false，want true")
	}
	// 全 false → false。
	pending.Cleanup = false
	mergeUsageUpdated(&pending, model.UsageUpdatedEvent{Revision: 8, Cleanup: false})
	if pending.Cleanup {
		t.Error("cleanup: false OR false = true，want false")
	}
}

// TestUsageUpdatedGapResetsCoverageOverWire：缺口不伪装连续——窗口内
// 102 建槽后直接到达 105（103、104 缺失）→ 合并帧 from 重置为 105；
// 随后的 106（=105+1）延展覆盖，from 保持 105。客户端据 from > applied+1
// 判定真缺口（而非被 min/max 伪装成连续）。
func TestUsageUpdatedGapResetsCoverageOverWire(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	if frames := readFrames(t, br, 2, 5*time.Second); len(frames) < 2 {
		t.Fatalf("got %d frames, want hello+snapshot", len(frames))
	}

	emit := func(ev model.UsageUpdatedEvent) {
		hub.OnCollectorEvent(collector.Event{Type: "usage_updated", Data: ev})
	}
	emit(model.UsageUpdatedEvent{Revision: 201, FromRevision: 201, UpdatedAt: 2001,
		AffectedDates: []string{"2026-01-01"}})
	// 202 建槽（coveredFrom=202）；205 跳过 203/204 → 重置 coveredFrom=205；
	// 206 = 205+1 → 延展（coveredFrom 保持 205）。
	emit(model.UsageUpdatedEvent{Revision: 202, FromRevision: 202, UpdatedAt: 2002,
		AffectedDates: []string{"2026-01-02"}})
	emit(model.UsageUpdatedEvent{Revision: 205, FromRevision: 205, UpdatedAt: 2005,
		AffectedDates: []string{"2026-01-05"}})
	emit(model.UsageUpdatedEvent{Revision: 206, FromRevision: 206, UpdatedAt: 2006,
		AffectedDates: []string{"2026-01-06"}})

	frames := readFrames(t, br, 2, 3*time.Second)
	if len(frames) != 2 {
		t.Fatalf("帧数 = %d，want 2", len(frames))
	}
	merged := usageEventOf(t, frames[1])
	if merged.FromRevision != 205 || merged.Revision != 206 {
		t.Errorf("合并帧 from/rev = %d/%d，want 205/206（缺口后覆盖起点重置，延展不再变）",
			merged.FromRevision, merged.Revision)
	}
	if len(merged.AffectedDates) != 3 {
		t.Errorf("合并帧 affected_dates = %v，want 3 个日期（202/205/206 并集）", merged.AffectedDates)
	}
}

// parseRawFrame 解析直接读自客户端 channel 的原始帧（绕过 HTTP，
// 用于慢客户端丢帧的确定性测试）。
func parseRawFrame(t *testing.T, raw string) model.UsageUpdatedEvent {
	t.Helper()
	var data string
	for _, line := range strings.Split(raw, "\n") {
		if s, ok := strings.CutPrefix(line, "data: "); ok {
			data = s
		}
	}
	if data == "" {
		t.Fatalf("帧无 data 行: %q", raw)
	}
	var ev model.UsageUpdatedEvent
	if err := json.Unmarshal([]byte(data), &ev); err != nil {
		t.Fatalf("解析帧失败: %v (%q)", err, raw)
	}
	return ev
}

// TestSlowClientDroppedFramesExposeGap：慢客户端丢帧后 from_revision 暴露
// 真缺口。直接注册客户端 channel（容量 sseClientBuffer，无 HTTP/relay 的
// 二次缓冲 → 丢帧完全确定）：灌满 64 个直通帧后，rev 65–70 的帧被丢弃；
// 客户端读完后收到 rev 71 的直通帧——from=71 > applied(64)+1，覆盖起点
// 本身在缺口之后，前端据此判定真缺口（旧规则只看 rev 无法区分合并覆盖
// 与真实丢帧）。
func TestSlowClientDroppedFramesExposeGap(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()

	ch := make(chan []byte, sseClientBuffer)
	if !hub.register(ch) {
		t.Fatal("hub 已关闭，register 失败")
	}
	defer hub.unregister(ch)

	// 白盒推回窗口锚点：每个事件都直通（不产生合并槽，丢帧语义纯）。
	forcePassthrough := func() {
		hub.mu.Lock()
		hub.lastEmit["usage_updated"] = time.Now().Add(-time.Second)
		hub.mu.Unlock()
	}
	emit := func(rev int64) {
		forcePassthrough()
		hub.OnCollectorEvent(collector.Event{Type: "usage_updated", Data: model.UsageUpdatedEvent{
			Revision: rev, FromRevision: rev, UpdatedAt: rev,
			AffectedDates: []string{"2026-01-01"},
		}})
	}

	// 灌满客户端 channel（64 帧）；rev 65–70 无缓冲可用 → 被丢弃。
	for rev := int64(1); rev <= 64; rev++ {
		emit(rev)
	}
	for rev := int64(65); rev <= 70; rev++ {
		emit(rev)
	}
	if got := len(ch); got != sseClientBuffer {
		t.Fatalf("channel 帧数 = %d，want %d（前 64 帧必须全部入列）", got, sseClientBuffer)
	}

	// 慢客户端排空：最后应用到 rev 64。
	var last model.UsageUpdatedEvent
	for i := 0; i < sseClientBuffer; i++ {
		raw, ok := <-ch
		if !ok {
			t.Fatalf("channel 提前关闭（第 %d 帧）", i)
		}
		last = parseRawFrame(t, string(raw))
	}
	if last.Revision != 64 || last.FromRevision != 64 {
		t.Fatalf("最后一帧 rev/from = %d/%d，want 64/64", last.Revision, last.FromRevision)
	}

	// 新帧到达：rev 71 直通。65–70 已丢 → from=71 > applied(64)+1：
	// 覆盖起点在缺口之后，真缺口可被前端判定。
	emit(71)
	raw, ok := <-ch
	if !ok {
		t.Fatal("channel 已关闭")
	}
	ev := parseRawFrame(t, string(raw))
	if ev.Revision != 71 || ev.FromRevision != 71 {
		t.Errorf("新帧 rev/from = %d/%d，want 71/71（from 暴露 65–70 的真实缺口）",
			ev.Revision, ev.FromRevision)
	}
}

// TestShutdownDropsMergedSlotWithNewFields：Shutdown 清化合并槽——含
// from_revision/aggregates_changed 的新字段随结构体一并丢弃，排空后的
// 槽不得再被序列化（契约 §2「排空/Shutdown 清理同步」）。
func TestShutdownDropsMergedSlotWithNewFields(t *testing.T) {
	hub := newTestHub()

	// 制造待合并槽：rev1 直通（建立窗口锚点），rev2 在 250ms 窗口内 → 入槽。
	hub.OnCollectorEvent(collector.Event{Type: "usage_updated", Data: model.UsageUpdatedEvent{
		Revision: 1, FromRevision: 1, AffectedDates: []string{"2026-01-01"},
	}})
	hub.OnCollectorEvent(collector.Event{Type: "usage_updated", Data: model.UsageUpdatedEvent{
		Revision: 2, FromRevision: 2, AffectedDates: []string{"2026-01-02"},
		AggregatesChanged: true,
	}})
	hub.mu.Lock()
	slot := hub.pendUsage
	hub.mu.Unlock()
	if slot == nil || slot.FromRevision != 2 || !slot.AggregatesChanged {
		t.Fatalf("前置条件失败：合并槽 = %+v，want from=2 且 aggregates_changed=true", slot)
	}

	hub.Shutdown()

	hub.mu.Lock()
	defer hub.mu.Unlock()
	if hub.pendUsage != nil {
		t.Errorf("Shutdown 后合并槽未清理: %+v", *hub.pendUsage)
	}
	if _, ok := hub.pendAt["usage_updated"]; ok {
		t.Errorf("Shutdown 后 pendAt 残留 usage_updated")
	}
}
