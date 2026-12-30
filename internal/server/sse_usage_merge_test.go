// v1.0.2 契约 §2：usage_updated 的服务端合并帧负载合并 + hello server_today。
//
// 覆盖：
//   - mergeUsageUpdated 纯函数规则（并集/全量粘滞/OR/最新值/去重）；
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
