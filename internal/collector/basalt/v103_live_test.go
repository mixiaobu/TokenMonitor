// v103_live_test.go — v1.0.3 契约 §2/§3/§4/§5/§6 后端实时链路专项：
//
//	§2 throughput 事件新载荷（ts/decode_tok_s/prefill_tok_s + sampled_at +
//	   live 快照）；环点 gap 规则（无解码槽位 → decode=nil 断线）。
//	§3 口径统一：live decode = 最新原始采样（Smoothed 覆盖已删），KPI 与
//	   环最新非 nil 点同 tick 同源。
//	§4 多并发：prefill 抑制按解码槽位数判定——A 生成 100 + B 生成 80 +
//	   C 预填充 + D 排队 → 全局 decode 反映有效解码请求，不因 C 清空。
//	§5 状态语义：在线确认空闲→0；仅预填充→0（标签 预填充）+prefill 实际值；
//	   离线→nil（—）；数据缺失→nil（unavailable ≠ 空闲）。
//	§6 sampled_at = 本 tick 采样完成真实时刻（与环点 TS 同源）。
package basalt

import (
	"encoding/json"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
)

// collectThroughputEvents drives ticks until n throughput events arrive and
// returns their decoded payloads (Mode A manual driving).
func collectThroughputEvents(t *testing.T, c collector.Collector, clk *clock, n int) []model.ThroughputEvent {
	t.Helper()
	var out []model.ThroughputEvent
	deadline := time.Now().Add(15 * time.Second)
	for {
		for _, ev := range tick(t, c, clk.Now()) {
			if ev.Type != "throughput" {
				continue
			}
			te, ok := ev.Data.(model.ThroughputEvent)
			if !ok {
				t.Fatalf("throughput event Data = %T, want model.ThroughputEvent (契约 §2 形状)", ev.Data)
			}
			out = append(out, te)
			if len(out) >= n {
				return out
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %d throughput events (got %d)", n, len(out))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestV103_ThroughputEventShape 契约 §2：data 顶层保持
// {ts, decode_tok_s, prefill_tok_s}，新增 sampled_at、processed_at 与 live
// 快照；sampled_at = ts（本 tick 采样完成真实时刻）；processed_at = 后端
// tick 处理完成时刻（v1.0.5R2 §2.5 延迟链，恒 ≥ sampled_at）；live = 修正
// 后的 liveStateLocked 快照（state/decode/prefill/queued/running）。
func TestV103_ThroughputEventShape(t *testing.T) {
	fe := newFakeEngine(t)
	start := recentEpoch(-1)
	doc := metricsDoc(
		metricsEngine(1),
		metricsLive("generating", liveBusy(120, 80, 0.8, 100.0, "decode", 5000.0)),
		[]any{},
		metricsTotals(fixtureEpoch, 0, 0, 0, 0),
		60.0,
	)
	fe.SetMetrics(doc)
	fe.SetSlots([]any{
		slotRow(0, "decoding", true, slotBusy(start, 120, 120, 80, 100.0, 0.05)),
		slotRow(1, "idle", false),
		slotRow(2, "idle", false),
	})

	db := newTestDB(t)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	evs := collectThroughputEvents(t, c, clk, 2)
	ev := evs[0]
	// 顶层环点字段不变 + sampled_at 与 ts 同源（§6：真实采样时刻）。
	if ev.TS <= 0 || ev.SampledAt != ev.TS {
		t.Errorf("ts=%d sampled_at=%d, want sampled_at == ts (real sample time, §6)", ev.TS, ev.SampledAt)
	}
	// processed_at（v1.0.5R2 §2.5）：后端 tick 处理完成时刻，恒 ≥ sampled_at。
	if ev.ProcessedAt < ev.SampledAt {
		t.Errorf("processed_at=%d < sampled_at=%d, want processed_at >= sampled_at", ev.ProcessedAt, ev.SampledAt)
	}
	// 第二帧：值不变 sampled_at 仍随采样前进（值不变 ≠ 过期，§3/§6）。
	if evs[1].SampledAt < ev.SampledAt {
		t.Errorf("sampled_at went backward: %d → %d", ev.SampledAt, evs[1].SampledAt)
	}
	// decode = 最新原始采样（live.tok_s=100，无 Smoothed 覆盖）。
	if ev.DecodeTokS == nil || absF(*ev.DecodeTokS-100.0) > 0.001 {
		t.Errorf("event decode = %v, want 100 (raw live.tok_s)", derefF(ev.DecodeTokS))
	}
	// live 快照 = 修正后的 liveStateLocked。
	if ev.Live.State != model.PhaseDecoding {
		t.Errorf("live.state = %q, want decoding", ev.Live.State)
	}
	if ev.Live.DecodeTokS == nil || absF(*ev.Live.DecodeTokS-100.0) > 0.001 {
		t.Errorf("live.decode_tok_s = %v, want 100", derefF(ev.Live.DecodeTokS))
	}
	if ev.Live.PrefillTokS == nil || absF(*ev.Live.PrefillTokS-5000.0) > 0.001 {
		t.Errorf("live.prefill_tok_s = %v, want 5000", derefF(ev.Live.PrefillTokS))
	}
	if ev.Live.Running == nil || *ev.Live.Running != 1 {
		t.Errorf("live.running = %v, want 1 (engine.running 锚)", derefInt(ev.Live.Running))
	}
	if ev.Live.Queued == nil || *ev.Live.Queued != 0 {
		t.Errorf("live.queued = %v, want 0 (live.queued)", derefInt(ev.Live.Queued))
	}
	// §3 口径统一：同帧内 KPI（live.decode）与环点 decode 同源。
	if ev.DecodeTokS == nil || ev.Live.DecodeTokS == nil || *ev.DecodeTokS != *ev.Live.DecodeTokS {
		t.Errorf("KPI/ring mismatch in one frame: ring=%v live=%v", derefF(ev.DecodeTokS), derefF(ev.Live.DecodeTokS))
	}

	// JSON 线形状（B/F 对接的字段名即此）。
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	var doc2 map[string]any
	if err := json.Unmarshal(raw, &doc2); err != nil {
		t.Fatalf("unmarshal event: %v", err)
	}
	for _, k := range []string{"ts", "decode_tok_s", "prefill_tok_s", "sampled_at", "processed_at", "live"} {
		if _, ok := doc2[k]; !ok {
			t.Errorf("event JSON missing top-level key %q: %s", k, raw)
		}
	}
	liveMap, ok := doc2["live"].(map[string]any)
	if !ok {
		t.Fatalf("event live is not an object: %s", raw)
	}
	for _, k := range []string{"state", "decode_tok_s", "prefill_tok_s", "queued", "running"} {
		if _, ok := liveMap[k]; !ok {
			t.Errorf("live JSON missing key %q: %s", k, raw)
		}
	}
	assertNoPrivacyViolations(t, fe)
}

// TestV103_IdleGapRule 空闲（在线确认）：环点 decode = nil（gap，图表断
// 线，不画 0）；live decode = 0（标签 空闲）；throughput 事件同语义。
func TestV103_IdleGapRule(t *testing.T) {
	fe := newFakeEngine(t) // 默认空闲 fixture
	c := newTestCollector(t, fe, newTestDB(t))
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	evs := collectThroughputEvents(t, c, clk, 1)
	ev := evs[0]
	if ev.DecodeTokS != nil {
		t.Errorf("idle event decode = %v, want nil (gap rule, §2)", *ev.DecodeTokS)
	}
	if ev.Live.DecodeTokS == nil || absF(*ev.Live.DecodeTokS) > 0.001 {
		t.Errorf("idle live.decode = %v, want 0 (在线确认空闲→0)", derefF(ev.Live.DecodeTokS))
	}
	if ev.Live.State != model.PhaseCompleted {
		t.Errorf("idle live.state = %q, want completed (标签 空闲)", ev.Live.State)
	}
	// 环（REST 面）同语义：decode 全 nil。
	for _, p := range c.ThroughputWindow(ringScanWindow) {
		if p.DecodeTokS != nil {
			t.Errorf("idle ring decode = %v, want nil (gap)", *p.DecodeTokS)
		}
	}
	assertNoPrivacyViolations(t, fe)
}

// TestV103_PrefillOnlySemantics 仅预填充（无解码槽位）：live decode=0 +
// state=prefill（标签 预填充）+ prefill 实际值；环点 decode=nil（gap），
// prefill 照填。
func TestV103_PrefillOnlySemantics(t *testing.T) {
	fe := newFakeEngine(t)
	start := recentEpoch(-1)
	doc := metricsDoc(
		metricsEngine(1),
		metricsLive("generating", func(live *map[string]any) {
			(*live)["prompt_tokens"] = 2048
			(*live)["generated"] = 0
			(*live)["elapsed_s"] = 0.2
			(*live)["tok_s"] = nil // 预填充：尚无 decode 速率
			(*live)["phase"] = "prefill"
			(*live)["prefill_tok_s_mean"] = 5000.0
		}),
		[]any{},
		metricsTotals(fixtureEpoch, 0, 0, 0, 0),
		30.0,
	)
	fe.SetMetrics(doc)
	prefillSlot := slotRow(0, "prefill", true)
	prefillSlot["prompt_tokens"] = 2048
	prefillSlot["prefill_done"] = 1024
	prefillSlot["started"] = start
	fe.SetSlots([]any{prefillSlot, slotRow(1, "idle", false), slotRow(2, "idle", false)})

	c := newTestCollector(t, fe, newTestDB(t))
	clk := newClock()
	startCollector(t, c)
	driveOnline(t, c, clk)

	live := c.LiveState()
	if live.State != model.PhasePrefill {
		t.Errorf("live.state = %q, want prefill (§5 标签 预填充)", live.State)
	}
	if live.DecodeTokS == nil || absF(*live.DecodeTokS) > 0.001 {
		t.Errorf("live.decode = %v, want 0 (仅预填充→0)", derefF(live.DecodeTokS))
	}
	if live.PrefillTokS == nil || absF(*live.PrefillTokS-5000.0) > 0.001 {
		t.Errorf("live.prefill = %v, want 5000 (实际值)", derefF(live.PrefillTokS))
	}

	evs := collectThroughputEvents(t, c, clk, 1)
	ev := evs[0]
	if ev.DecodeTokS != nil {
		t.Errorf("prefill-only event decode = %v, want nil (gap)", *ev.DecodeTokS)
	}
	if ev.PrefillTokS == nil || absF(*ev.PrefillTokS-5000.0) > 0.001 {
		t.Errorf("prefill-only event prefill = %v, want 5000", derefF(ev.PrefillTokS))
	}
	if ev.Live.DecodeTokS == nil || absF(*ev.Live.DecodeTokS) > 0.001 {
		t.Errorf("event live.decode = %v, want 0", derefF(ev.Live.DecodeTokS))
	}
	assertNoPrivacyViolations(t, fe)
}

// TestV103_MultiConcurrentPrefillSuppression §4 多并发（用户场景）：
// A 生成 100 + B 生成 80 + C 预填充 + D 排队 → 全局 decode 反映有效解码
// 请求之和（live.tok_s=180 全局聚合），不因 C 预填充清空——对抗形状：
// live.phase 仍报 "prefill"（旧逻辑会据此清空全局 decode）。
func TestV103_MultiConcurrentPrefillSuppression(t *testing.T) {
	fe := newFakeEngine(t)
	start := recentEpoch(-2)
	doc := metricsDoc(
		metricsEngine(3), // engine.running = 3（A/B/C 活跃，D 排队）
		metricsLive("generating", func(live *map[string]any) {
			(*live)["prompt_tokens"] = 380
			(*live)["generated"] = 160
			(*live)["elapsed_s"] = 1.0
			(*live)["tok_s"] = 180.0     // A 100 + B 80 全局聚合
			(*live)["phase"] = "prefill" // 对抗：C 在预填充 → 全局 phase 报 prefill
			(*live)["prefill_tok_s_mean"] = 4000.0
			(*live)["queued"] = 1 // D 排队
			(*live)["slots"] = map[string]any{"total": 3, "active": 3, "queue_depth": 1}
		}),
		[]any{},
		metricsTotals(fixtureEpoch, 0, 0, 0, 0),
		70.0,
	)
	fe.SetMetrics(doc)
	fe.SetSlots([]any{
		slotRow(0, "decoding", true, slotBusy(start, 100, 100, 90, 100.0, 0.05)),  // A
		slotRow(1, "decoding", true, slotBusy(start+0.3, 80, 80, 70, 80.0, 0.06)), // B
		slotRow(2, "prefill", true, slotBusy(start+0.5, 200, 60, 0, 0, nil)),      // C
	})

	c := newTestCollector(t, fe, newTestDB(t))
	clk := newClock()
	startCollector(t, c)
	driveUntil(t, c, clk, "online + 3 active", func() bool {
		return c.EngineStatus().Online && len(c.RequestList()) == 3
	})

	// §4：解码槽位 = 2（A/B）> 0 → 全局 decode 保留 180，不因 phase=prefill 清空。
	live := c.LiveState()
	if live.DecodeTokS == nil || absF(*live.DecodeTokS-180.0) > 0.001 {
		t.Errorf("live.decode = %v, want 180 (§4: 多并发下 prefill 不清空全局 decode)", derefF(live.DecodeTokS))
	}
	if live.State != model.PhaseDecoding {
		t.Errorf("live.state = %q, want decoding (有解码槽位)", live.State)
	}
	// 确定性驱动：手动 tick 每次推进 1s 合成时钟（越过间隔门）→ 每个 tick
	// 重新拉取 /metrics 追加环点。首 tick 的环点可能早于槽位计数生效
	// （gap），驱动直到环最新点 = 180 且捕获到对应的 180 事件帧。
	var ev model.ThroughputEvent
	deadline := time.Now().Add(15 * time.Second)
	for {
		clk.Advance(time.Second)
		for _, e := range tick(t, c, clk.Now()) {
			if e.Type != "throughput" {
				continue
			}
			te, ok := e.Data.(model.ThroughputEvent)
			if !ok {
				t.Fatalf("throughput event Data = %T, want model.ThroughputEvent", e.Data)
			}
			if te.DecodeTokS != nil && absF(*te.DecodeTokS-180.0) < 0.001 {
				ev = te
			}
		}
		pts := c.ThroughputWindow(ringScanWindow)
		ringOK := len(pts) > 0 && pts[len(pts)-1].DecodeTokS != nil &&
			absF(*pts[len(pts)-1].DecodeTokS-180.0) < 0.001
		if ringOK && ev.TS != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout: ring/event never settled at 180 (ringOK=%v, ev=%+v)", ringOK, ev)
		}
	}
	// §3 口径统一：环最新点 = 180（KPI 与环同源）。
	pts := c.ThroughputWindow(ringScanWindow)
	lastPt := pts[len(pts)-1]
	if lastPt.DecodeTokS == nil || absF(*lastPt.DecodeTokS-180.0) > 0.001 {
		t.Errorf("ring decode = %v, want 180 (§3: KPI 与环同源)", derefF(lastPt.DecodeTokS))
	}
	// 事件载荷：180 帧的 live 快照带并发锚（running=3 / queued=1）。
	if ev.DecodeTokS == nil || absF(*ev.DecodeTokS-180.0) > 0.001 {
		t.Errorf("event decode = %v, want 180", derefF(ev.DecodeTokS))
	}
	if ev.Live.DecodeTokS == nil || absF(*ev.Live.DecodeTokS-180.0) > 0.001 {
		t.Errorf("event live.decode = %v, want 180", derefF(ev.Live.DecodeTokS))
	}
	if ev.Live.Running == nil || *ev.Live.Running != 3 {
		t.Errorf("event live.running = %v, want 3", derefInt(ev.Live.Running))
	}
	if ev.Live.Queued == nil || *ev.Live.Queued != 1 {
		t.Errorf("event live.queued = %v, want 1", derefInt(ev.Live.Queued))
	}
	assertNoPrivacyViolations(t, fe)
}

// TestV103_OfflineAndMissingSemantics §5：离线 → live = unavailable +
// nil（—，绝不伪装空闲）；离线期间环不追加点；未采样（数据缺失）→
// unavailable ≠ 空闲。
func TestV103_OfflineAndMissingSemantics(t *testing.T) {
	fe := newFakeEngine(t)
	c := newTestCollector(t, fe, newTestDB(t))
	clk := newClock()

	// 数据缺失（从未采样）：unavailable，decode/prefill 全 nil。
	if lv := c.LiveState(); lv.State != model.PhaseUnavailable || lv.DecodeTokS != nil || lv.PrefillTokS != nil {
		t.Errorf("fresh LiveState = %+v, want unavailable + nil speeds (§5: 数据缺失≠空闲)", lv)
	}

	startCollector(t, c)
	driveOnline(t, c, clk)
	before := len(c.ThroughputWindow(ringScanWindow))

	// 引擎下线：越过退避上限驱动重连失败。
	fe.SetDown(true)
	clk.Advance(16 * time.Second)
	driveUntil(t, c, clk, "offline", func() bool { return !c.EngineStatus().Online })

	lv := c.LiveState()
	if lv.State != model.PhaseUnavailable {
		t.Errorf("offline live.state = %q, want unavailable (§5: 离线→—)", lv.State)
	}
	if lv.DecodeTokS != nil || lv.PrefillTokS != nil {
		t.Errorf("offline speeds = %v/%v, want nil/nil (—，不伪装空闲)", derefF(lv.DecodeTokS), derefF(lv.PrefillTokS))
	}
	// 离线（无 metrics）→ 不追加环点（自然断）。
	tick(t, c, clk.Now())
	if after := len(c.ThroughputWindow(ringScanWindow)); after != before {
		t.Errorf("offline ring grew %d → %d, want no new points (§2: 离线不追加点)", before, after)
	}
	assertNoPrivacyViolations(t, fe)
}
