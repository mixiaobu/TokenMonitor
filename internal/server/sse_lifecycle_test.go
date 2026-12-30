// v1.0.2 契约 §3（revision 生命周期 / hello-snapshot 间隙）与 §4（慢客户端
// 队列溢出）的服务端验证。
//
// 覆盖：
//   - revision 为进程内计数：服务重启（新 Notifier）后归 1，hello 携带当前
//     值作客户端基线——旧高 revision 不阻止新事件；
//   - hello/snapshot 间隙无丢失且无有害重复：注册后到达的提交事件进客户端
//     通道缓冲、在 snapshot 之后送达；注册前/握手中的提交在 snapshot 内；
//     rev ≤ hello 基线的重复帧被前端忽略（rev > 基线才应用）；
//   - 重连立即补齐最新完整状态（hello 基线 + snapshot 内容）；
//   - 慢客户端队列溢出（64）：满则丢帧、不阻塞 hub、不 panic；幸存客户端
//     的 revision 序列出现跳变（前端缺口校准的触发条件）。
package server

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/usageevent"
)

// helloUsageRevision 解析 hello 帧的 usage_revision。
func helloUsageRevision(t *testing.T, frame [2]string) int64 {
	t.Helper()
	if frame[0] != "hello" {
		t.Fatalf("frame = %q，want hello", frame[0])
	}
	var hello map[string]any
	if err := json.Unmarshal([]byte(frame[1]), &hello); err != nil {
		t.Fatalf("解析 hello: %v", err)
	}
	rev, ok := hello["usage_revision"].(float64)
	if !ok {
		t.Fatalf("hello 缺少 usage_revision: %s", frame[1])
	}
	return int64(rev)
}

// TestHelloRevisionResetAfterServiceRestart：契约 §3——revision 是进程内原子
// 计数（不持久化）：旧服务发布到 N 后「重启」（新 Notifier），计数从 1 重新
// 开始；hello 始终携带当前值，客户端基线随 hello 重置，旧高 revision 不阻止
// 新事件（新事件从 1 起照常单调上线）。
func TestHelloRevisionResetAfterServiceRestart(t *testing.T) {
	// —— 旧服务实例：发布 3 次后 hello 报 3。
	hub1 := newTestHub()
	defer hub1.Shutdown()
	n1 := usageevent.NewNotifier()
	n1.SetListener(hub1)
	hub1.SetUsageRevisionProvider(n1.CurrentRevision)
	srv1 := httptest.NewServer(http.HandlerFunc(hub1.ServeHTTP))
	defer srv1.Close()

	resp1, err := http.Get(srv1.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect(旧服务): %v", err)
	}
	frames := readFrames(t, bufio.NewReader(resp1.Body), 1, 5*time.Second)
	if got := helloUsageRevision(t, frames[0]); got != 0 {
		t.Errorf("未发布时 hello usage_revision = %d，want 0", got)
	}
	resp1.Body.Close()

	for i := 1; i <= 3; i++ {
		if rev := n1.Emit(usageevent.UsageUpdatedFields{AffectedDates: []string{"2026-12-30"}}); rev != int64(i) {
			t.Fatalf("第 %d 次发布 revision = %d，want %d", i, rev, i)
		}
		time.Sleep(300 * time.Millisecond) // 越过合并窗口，逐帧直通
	}
	// 重连：hello 携带当前值 3。
	resp1b, err := http.Get(srv1.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect(旧服务重连): %v", err)
	}
	frames = readFrames(t, bufio.NewReader(resp1b.Body), 1, 5*time.Second)
	if got := helloUsageRevision(t, frames[0]); got != 3 {
		t.Errorf("发布 3 次后 hello usage_revision = %d，want 3", got)
	}
	resp1b.Body.Close()

	// —— 「重启」：全新 Notifier（进程内计数不持久化）→ 从 0/1 重新计数。
	hub2 := newTestHub()
	defer hub2.Shutdown()
	n2 := usageevent.NewNotifier()
	n2.SetListener(hub2)
	hub2.SetUsageRevisionProvider(n2.CurrentRevision)
	srv2 := httptest.NewServer(http.HandlerFunc(hub2.ServeHTTP))
	defer srv2.Close()

	resp2, err := http.Get(srv2.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect(新服务): %v", err)
	}
	defer resp2.Body.Close()
	br2 := bufio.NewReader(resp2.Body)
	frames = readFrames(t, br2, 2, 5*time.Second) // hello + snapshot 一并消费
	if len(frames) < 2 {
		t.Fatalf("新服务握手帧 = %v，want hello+snapshot", frames)
	}
	if got := helloUsageRevision(t, frames[0]); got != 0 {
		t.Errorf("重启后 hello usage_revision = %d，want 0（计数不持久化，归零重计）", got)
	}
	// 客户端基线随 hello 重置为 0 → 新服务的 1/2/3 全部满足 rev > 基线。
	for i := 1; i <= 3; i++ {
		time.Sleep(300 * time.Millisecond)
		if rev := n2.Emit(usageevent.UsageUpdatedFields{AffectedDates: []string{"2026-12-31"}}); rev != int64(i) {
			t.Fatalf("重启后第 %d 次发布 revision = %d，want %d（归 1 重计）", i, rev, i)
		}
		f := readFrames(t, br2, 1, 3*time.Second)
		if len(f) == 0 {
			t.Fatalf("重启后第 %d 次发布无帧到达", i)
		}
		if got := usageEventOf(t, f[0]).Revision; got != int64(i) {
			t.Errorf("重启后第 %d 帧 revision = %d，want %d（旧高 revision 不阻止新事件）", i, got, i)
		}
	}
}

// TestHelloSnapshotGapNoLossNoHarmfulDuplicate：契约 §3 的 hello/snapshot
// 间隙证明——「注册后到达的提交事件在 snapshot 之后送达且与 snapshot 重复
// 无害（rev ≤ 基线被前端忽略）；注册前的提交在 snapshot 内；无丢失」。
//
// 三个相位（同一 hub，三个连接）：
//  1. 提交落在「注册之后、hello revision 读取之前」（ServeHTTP 内 register →
//     intervals() → hello 的顺序保证确定性）：事件进客户端通道缓冲、在
//     snapshot 之后送达；hello 已报提交后的 revision → 事件 rev ≤ 基线 →
//     前端忽略（无害重复）；snapshot 含提交（无丢失）。
//  2. 提交落在握手完成之后：hello 基线低于事件 rev → 前端应用；握手中的
//     snapshot 不含该提交 → 事件是唯一载体（无丢失）。
//  3. 重连：hello 基线 + snapshot 立即补齐最新完整状态。
func TestHelloSnapshotGapNoLossNoHarmfulDuplicate(t *testing.T) {
	var (
		storeMu sync.Mutex
		marker  string
	)
	getMarker := func() string {
		storeMu.Lock()
		defer storeMu.Unlock()
		return marker
	}
	setMarker := func(s string) {
		storeMu.Lock()
		defer storeMu.Unlock()
		marker = s
	}

	// 提交钩子：第一次连接握手时（register 之后、hello revision 读取之前，
	// ServeHTTP 经 intervals() 回调）触发一次提交。
	var committed atomic.Bool
	notifier := usageevent.NewNotifier()
	intervals := func() (int, int) {
		if committed.CompareAndSwap(false, true) {
			setMarker("committed-during-handshake")
			notifier.Emit(usageevent.UsageUpdatedFields{AffectedDates: []string{"2026-12-30"}})
		}
		return 1000, 2000
	}
	hub := NewSSEHub(intervals, func() bool { return false }, func() any {
		return map[string]any{"marker": getMarker()}
	})
	defer hub.Shutdown()
	notifier.SetListener(hub)
	hub.SetUsageRevisionProvider(notifier.CurrentRevision)

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()

	// —— 相位 1：握手中的提交 → hello/snapshot/事件 三帧齐备且自洽。
	resp1, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect(相位1): %v", err)
	}
	defer resp1.Body.Close()
	frames := readFrames(t, bufio.NewReader(resp1.Body), 3, 5*time.Second)
	if len(frames) != 3 {
		t.Fatalf("相位 1 帧数 = %d，want 3（hello+snapshot+usage_updated）: %v", len(frames), frames)
	}
	if frames[0][0] != "hello" || frames[1][0] != "snapshot" || frames[2][0] != "usage_updated" {
		t.Fatalf("相位 1 帧序 = [%s %s %s]，want [hello snapshot usage_updated]",
			frames[0][0], frames[1][0], frames[2][0])
	}
	helloRev := helloUsageRevision(t, frames[0])
	eventRev := usageEventOf(t, frames[2]).Revision
	// 无丢失：提交在 snapshot 内。
	var snapDoc map[string]any
	if err := json.Unmarshal([]byte(frames[1][1]), &snapDoc); err != nil {
		t.Fatalf("解析 snapshot: %v", err)
	}
	if snapDoc["marker"] != "committed-during-handshake" {
		t.Errorf("snapshot marker = %v，want committed-during-handshake（握手中的提交必须在 snapshot 内）", snapDoc["marker"])
	}
	// 无有害重复：hello 基线 ≥ 事件 revision → 前端 rev ≤ 基线忽略该帧。
	if helloRev != 1 || eventRev != 1 {
		t.Fatalf("相位 1 hello rev = %d / 事件 rev = %d，want 1/1", helloRev, eventRev)
	}
	if eventRev > helloRev {
		t.Errorf("事件 rev %d > hello 基线 %d：握手中提交的重复帧不应要求前端再应用", eventRev, helloRev)
	}

	// —— 相位 2：注册并完成握手之后的提交 → 事件在 snapshot 之后送达，
	// snapshot 不含该提交 → 事件是唯一载体（无丢失）；rev > 基线 → 前端应用。
	resp2, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect(相位2): %v", err)
	}
	defer resp2.Body.Close()
	br2 := bufio.NewReader(resp2.Body)
	frames = readFrames(t, br2, 2, 5*time.Second)
	if len(frames) < 2 || frames[0][0] != "hello" || frames[1][0] != "snapshot" {
		t.Fatalf("相位 2 首两帧 = %v，want hello+snapshot", frames)
	}
	baseline2 := helloUsageRevision(t, frames[0])
	if baseline2 != 1 {
		t.Errorf("相位 2 hello 基线 = %d，want 1（提交发生在本次握手前）", baseline2)
	}
	// 握手时的 snapshot 还是相位 1 的状态（提交尚未发生）。
	var snap2 map[string]any
	if err := json.Unmarshal([]byte(frames[1][1]), &snap2); err != nil {
		t.Fatalf("解析 snapshot: %v", err)
	}
	if snap2["marker"] != "committed-during-handshake" {
		t.Errorf("相位 2 snapshot marker = %v，want committed-during-handshake（snapshot 先于提交）", snap2["marker"])
	}

	// 提交发生在注册+握手之后：越过相位 1 事件的合并窗口后直通发布。
	time.Sleep(300 * time.Millisecond)
	setMarker("committed-after-handshake")
	rev2 := notifier.Emit(usageevent.UsageUpdatedFields{AffectedDates: []string{"2026-12-31"}})
	if rev2 != 2 {
		t.Fatalf("相位 2 发布 revision = %d，want 2", rev2)
	}
	// 事件在 snapshot 之后送达：rev 2 > 基线 1 → 前端应用（snapshot 缺它，
	// 事件补上 → 无丢失；rev 严格大于基线 → 不会被误忽略）。
	after := readFrames(t, br2, 1, 3*time.Second)
	if len(after) == 0 || after[0][0] != "usage_updated" {
		t.Fatalf("相位 2 提交事件未送达: %v", after)
	}
	ev := usageEventOf(t, after[0])
	if ev.Revision != 2 || ev.Revision <= baseline2 {
		t.Errorf("相位 2 事件 rev = %d，want 2 且 > hello 基线 %d", ev.Revision, baseline2)
	}

	// —— 相位 3：重连立即补齐最新完整状态。
	resp3, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect(相位3): %v", err)
	}
	defer resp3.Body.Close()
	frames = readFrames(t, bufio.NewReader(resp3.Body), 2, 5*time.Second)
	if len(frames) < 2 || frames[0][0] != "hello" || frames[1][0] != "snapshot" {
		t.Fatalf("相位 3 首两帧 = %v，want hello+snapshot", frames)
	}
	if got := helloUsageRevision(t, frames[0]); got != 2 {
		t.Errorf("相位 3 hello 基线 = %d，want 2（最新 revision）", got)
	}
	var snap3 map[string]any
	if err := json.Unmarshal([]byte(frames[1][1]), &snap3); err != nil {
		t.Fatalf("解析 snapshot: %v", err)
	}
	if snap3["marker"] != "committed-after-handshake" {
		t.Errorf("相位 3 snapshot marker = %v，want committed-after-handshake（重连补齐最新状态）", snap3["marker"])
	}
}

// TestUsageFramesDroppedWhenClientChannelFull：契约 §4 任务书——客户端通道
// 满（64）丢帧：不阻塞 hub、不 panic、待合并槽状态保持一致；丢帧是客户端
// revision 跳变的服务端成因（前端缺口校准 rev > 已应用+1 触发完整校准，
// 契约 §2 客户端规则覆盖未观测区间）。
//
// 丢帧语义在 hub 层确定性验证：HTTP 路径上还有 relay/TCP 缓冲吸收帧
// （连接级「不阻塞」由 TestPhase5SlowClientDoesNotBlockHub 覆盖），通道
// 满溢的确切时机依赖缓冲尺寸链，不适合做端到端断言。本测试直接注册一个
// 无消费者的满通道（等价于停滞客户端：ServeHTTP 停在 Flush、通道是唯一
// 缓冲），逐帧验证 直通丢 → 合并丢 → 槽清理 → 恢复接收 的完整链路。
func TestUsageFramesDroppedWhenClientChannelFull(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()

	// 与生产同尺寸的客户端通道，注册但无 ServeHTTP 消费者（停滞客户端）。
	ch := make(chan []byte, sseClientBuffer)
	if !hub.register(ch) {
		t.Fatal("register 失败")
	}
	defer hub.unregister(ch)
	for i := 0; i < sseClientBuffer; i++ {
		ch <- []byte("x") // 填满：64 帧
	}

	// rev 1 直通广播 → 撞满通道被丢。hub 不得阻塞、不得 panic（跑完即证）。
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.OnCollectorEvent(collector.Event{Type: "usage_updated", Data: model.UsageUpdatedEvent{
			Revision: 1, AffectedDates: []string{"2026-01-01"},
		}})
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("hub 向满通道广播时阻塞（select+default 丢帧失效）")
	}
	if len(ch) != sseClientBuffer {
		t.Errorf("广播后通道长度 = %d，want %d（应丢帧而非入队）", len(ch), sseClientBuffer)
	}

	// rev 2/3 落入合并窗口；窗口耗尽后的合并帧同样撞满通道被丢。
	hub.OnCollectorEvent(collector.Event{Type: "usage_updated", Data: model.UsageUpdatedEvent{
		Revision: 2, AffectedDates: []string{"2026-01-02"},
	}})
	hub.OnCollectorEvent(collector.Event{Type: "usage_updated", Data: model.UsageUpdatedEvent{
		Revision: 3, AffectedDates: []string{"2026-01-03"},
	}})
	// 直接推进窗口锚点并 flush（确定性，替代等待 250ms 真实窗口）。
	hub.mu.Lock()
	hub.pendAt["usage_updated"] = time.Now().Add(-time.Second)
	hub.mu.Unlock()
	hub.flushPending()
	if len(ch) != sseClientBuffer {
		t.Errorf("合并帧 flush 后通道长度 = %d，want %d（合并帧应被丢）", len(ch), sseClientBuffer)
	}
	// 被丢的 flush 必须清空待合并槽：窗口已消费，不得复活重发。
	hub.mu.Lock()
	pendUsageCleared := hub.pendUsage == nil
	_, pendAtLeft := hub.pendAt["usage_updated"]
	hub.mu.Unlock()
	if !pendUsageCleared || pendAtLeft {
		t.Errorf("被丢的合并 flush 后待合并槽未清理: pendUsage==nil %v, pendAt 残留 %v",
			pendUsageCleared, pendAtLeft)
	}

	// 客户端追赶：排空通道。被丢的 rev 1/2/3 永远消失——客户端 usage 序列
	// 从基线直接跳到下一帧（rev 跳变的成因；A 的缺口校准据此触发完整刷新）。
	drained := 0
	for len(ch) > 0 {
		<-ch
		drained++
	}
	if drained != sseClientBuffer {
		t.Errorf("排空帧数 = %d，want %d", drained, sseClientBuffer)
	}

	// rev 4：把窗口锚点推回过去（等价于已耗尽真实的 250ms 窗口，免真实
	// sleep——flushPending 会刷新 lastEmit，rev 4 距上次 flush 不足窗口时
	// 会再次落入合并）。通道已有空位 → 直通接收。客户端看到 usage rev 从
	// 基线直接到 4（4 > 已应用+1 当基线 < 3）→ 触发完整校准覆盖被丢区间。
	hub.mu.Lock()
	hub.lastEmit["usage_updated"] = time.Now().Add(-time.Second)
	hub.mu.Unlock()
	hub.OnCollectorEvent(collector.Event{Type: "usage_updated", Data: model.UsageUpdatedEvent{
		Revision: 4, AffectedDates: []string{"2026-01-04"},
	}})
	select {
	case frame := <-ch:
		text := string(frame)
		if !strings.Contains(text, "event: usage_updated") || !strings.Contains(text, `"revision":4`) {
			t.Errorf("rev 4 帧 = %s，want usage_updated + revision 4", text)
		}
	default:
		t.Fatal("rev 4 未入通道（通道有空位仍被丢？）")
	}

	// hub 健康：停滞通道仍在册（连接未断），Shutdown 正常收尾。
	if n := hub.ClientCount(); n != 1 {
		t.Errorf("ClientCount = %d，want 1（停滞客户端仍连接）", n)
	}
}
