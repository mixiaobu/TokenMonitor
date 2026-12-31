// v103_mock_test.go — v1.0.3 契约 §2/§5 的 mock（演示模式）同步：
// throughput 事件新形状（环点 + sampled_at + live 快照）、环点 gap 规则
// （无解码槽位 → decode=nil）、live 状态语义（在线空闲→0 / 仅预填充→0+
// prefill / 离线→unavailable）。
package mock

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"tokenmonitor/internal/model"
)

// TestV103_MockThroughputEventShapeAndGap 直接驱动 throughputEventLocked：
// 仅预填充 → decode=nil（gap）+ prefill 实际值；有解码槽位 → decode=聚合；
// 空闲 → decode=nil + live 0；事件带 sampled_at 与 live 快照（JSON tag 同步）。
func TestV103_MockThroughputEventShapeAndGap(t *testing.T) {
	db := openTestDB(t)
	m := New(db, 42)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.Start(ctx)
	defer m.Stop()

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.Local)
	emit := func(active []*liveReq) *model.ThroughputEvent {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.lastTP = now.Add(-2 * time.Second) // 越过 1s 发射门
		m.active = active
		return m.throughputEventLocked(now)
	}

	// ① 仅预填充：gap 规则——decode=nil，prefill 照填；live decode=0 + state=prefill。
	ev := emit([]*liveReq{{id: "r_1", phase: model.PhasePrefill, prefillSpeed: 3000}})
	if ev == nil {
		t.Fatal("event = nil")
	}
	if ev.TS != now.UnixMilli() || ev.SampledAt != ev.TS {
		t.Errorf("ts=%d sampled_at=%d, want equal real sample time (§6)", ev.TS, ev.SampledAt)
	}
	if ev.DecodeTokS != nil {
		t.Errorf("prefill-only decode = %v, want nil (gap rule)", *ev.DecodeTokS)
	}
	if ev.PrefillTokS == nil || model.DerefF64(ev.PrefillTokS) < 2999 || model.DerefF64(ev.PrefillTokS) > 3001 {
		t.Errorf("prefill-only prefill = %v, want ≈3000", ev.PrefillTokS)
	}
	if ev.Live.State != model.PhasePrefill {
		t.Errorf("live.state = %q, want prefill (§5 标签 预填充)", ev.Live.State)
	}
	if ev.Live.DecodeTokS == nil || model.DerefF64(ev.Live.DecodeTokS) != 0 {
		t.Errorf("live.decode = %v, want 0 (在线确认态)", ev.Live.DecodeTokS)
	}

	// ② 有解码槽位：decode = 聚合采样（120±jitter）；live.state=decoding。
	ev = emit([]*liveReq{{id: "r_2", phase: model.PhaseDecoding, decodeSpeed: 120}})
	if ev.DecodeTokS == nil || model.DerefF64(ev.DecodeTokS) < 110 || model.DerefF64(ev.DecodeTokS) > 130 {
		t.Errorf("decode = %v, want ≈120 (解码槽位聚合)", ev.DecodeTokS)
	}
	if ev.Live.State != model.PhaseDecoding {
		t.Errorf("live.state = %q, want decoding", ev.Live.State)
	}
	if ev.Live.Running == nil || *ev.Live.Running != 1 {
		t.Errorf("live.running = %v, want 1", derefMockInt(ev.Live.Running))
	}

	// ③ 空闲：decode=nil（gap），live decode=0 + state=completed（标签 空闲）。
	ev = emit(nil)
	if ev.DecodeTokS != nil {
		t.Errorf("idle decode = %v, want nil (gap, 不画 0)", *ev.DecodeTokS)
	}
	if ev.Live.State != model.PhaseCompleted || ev.Live.DecodeTokS == nil || model.DerefF64(ev.Live.DecodeTokS) != 0 {
		t.Errorf("idle live = %+v, want completed + decode 0 (§5)", ev.Live)
	}

	// ④ JSON 线形状与 basalt 一致（B/F 单一对接口径）。
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, k := range []string{"ts", "decode_tok_s", "prefill_tok_s", "sampled_at", "live"} {
		if _, ok := doc[k]; !ok {
			t.Errorf("mock event JSON missing %q: %s", k, raw)
		}
	}
	liveMap, ok := doc["live"].(map[string]any)
	if !ok {
		t.Fatalf("mock event live is not an object: %s", raw)
	}
	for _, k := range []string{"state", "decode_tok_s", "prefill_tok_s", "queued", "running"} {
		if _, ok := liveMap[k]; !ok {
			t.Errorf("mock live JSON missing %q: %s", k, raw)
		}
	}
}

// TestV103_MockOfflineSemantics 离线 → live unavailable（—），不伪装空闲。
func TestV103_MockOfflineSemantics(t *testing.T) {
	db := openTestDB(t)
	m := New(db, 7)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.Start(ctx)
	defer m.Stop()

	m.mu.Lock()
	m.online = false
	m.offlineSince = time.Now()
	m.mu.Unlock()

	lv := m.LiveState()
	if lv.State != model.PhaseUnavailable || lv.DecodeTokS != nil || lv.PrefillTokS != nil {
		t.Errorf("offline live = %+v, want unavailable + nil speeds (§5)", lv)
	}
}

func derefMockInt(p *int) int {
	if p == nil {
		return -1
	}
	return *p
}
