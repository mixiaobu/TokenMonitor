package server

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
)

// usageUpdatedRevision 解析 usage_updated 帧的 revision 字段。
func usageUpdatedRevision(t *testing.T, frame [2]string) int64 {
	t.Helper()
	if frame[0] != "usage_updated" {
		t.Fatalf("frame = %q，want usage_updated", frame[0])
	}
	var ev model.UsageUpdatedEvent
	if err := json.Unmarshal([]byte(frame[1]), &ev); err != nil {
		t.Fatalf("解析 usage_updated 帧失败: %v (%s)", err, frame[1])
	}
	return ev.Revision
}

// TestSSEHelloCarriesUsageRevision：hello 帧携带 usage_revision
// （契约 §2：前端重连后以它为基线丢弃旧事件）。
func TestSSEHelloCarriesUsageRevision(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()
	hub.SetUsageRevisionProvider(func() int64 { return 42 })

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()

	frames := readFrames(t, bufio.NewReader(resp.Body), 1, 5*time.Second)
	if len(frames) == 0 || frames[0][0] != "hello" {
		t.Fatalf("首帧 = %v，want hello", frames)
	}
	var hello map[string]any
	if err := json.Unmarshal([]byte(frames[0][1]), &hello); err != nil {
		t.Fatalf("解析 hello: %v", err)
	}
	rev, ok := hello["usage_revision"].(float64)
	if !ok {
		t.Fatalf("hello 缺少 usage_revision: %s", frames[0][1])
	}
	if int64(rev) != 42 {
		t.Errorf("usage_revision = %v，want 42", rev)
	}
}

// TestSSEHelloUsageRevisionDefaultZero：未接 provider 时 hello 仍携带
// usage_revision=0（旧客户端忽略之；字段恒在，形状稳定）。
func TestSSEHelloUsageRevisionDefaultZero(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()

	frames := readFrames(t, bufio.NewReader(resp.Body), 1, 5*time.Second)
	if len(frames) == 0 || frames[0][0] != "hello" {
		t.Fatalf("首帧 = %v，want hello", frames)
	}
	var hello map[string]any
	if err := json.Unmarshal([]byte(frames[0][1]), &hello); err != nil {
		t.Fatalf("解析 hello: %v", err)
	}
	rev, ok := hello["usage_revision"].(float64)
	if !ok {
		t.Fatalf("hello 缺少 usage_revision: %s", frames[0][1])
	}
	if int64(rev) != 0 {
		t.Errorf("usage_revision = %v，want 0（未接 provider）", rev)
	}
}

// TestSSEUsageUpdatedCoalesceKeepsFinal：usage_updated 走既有的 250ms
// 同类型合并通道——首帧直通，窗口内的后续帧合并（最新胜出），
// 最终帧不丢失。
func TestSSEUsageUpdatedCoalesceKeepsFinal(t *testing.T) {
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

	// 排空 hello+snapshot。
	if frames := readFrames(t, br, 2, 5*time.Second); len(frames) < 2 {
		t.Fatalf("got %d frames, want hello+snapshot", len(frames))
	}

	emit := func(rev int64) {
		hub.OnCollectorEvent(collector.Event{
			Type: "usage_updated",
			Data: model.UsageUpdatedEvent{Revision: rev},
		})
	}

	// 三帧背靠背发布：首帧直通（lastEmit 未设置），后两帧落入
	// 250ms 窗口合并为最新一帧（rev 3）。连续发布避免读帧耗时
	// 挤占窗口造成 emit(2) 直通的时序抖动。
	emit(1)
	emit(2)
	emit(3)
	frames := readFrames(t, br, 2, 3*time.Second)
	if len(frames) != 2 {
		t.Fatalf("帧数 = %d，want 2（直通首帧 + 合并后的最终帧）", len(frames))
	}
	if got := usageUpdatedRevision(t, frames[0]); got != 1 {
		t.Errorf("首帧 revision = %d，want 1", got)
	}
	if got := usageUpdatedRevision(t, frames[1]); got != 3 {
		t.Errorf("最终帧 revision = %d，want 3（最新胜出，最终帧不丢失）", got)
	}
	// 之后不再有待发帧。
	if frames := readFrames(t, br, 2, 300*time.Millisecond); len(frames) != 0 {
		t.Errorf("多余帧: %v", frames)
	}
}
